package sitechecker

import (
	"slices"
	"time"
)

// A server that stops takes all its sites with it, and they fail within a
// minute of each other. People need one message about that, not twenty, so a
// message waits a little while other sites are about to join it.

const (
	alertGatherTime  = 75 * time.Second
	sameOutageWithin = 5 * time.Minute
	maxReminderPause = 24 * time.Hour
)

// alertTopic separates messages that must not be mixed: news about a site that
// went down would get lost among reminders about the others.
type alertTopic int

const (
	alertTopicOutage alertTopic = iota
	alertTopicReminder
	alertTopicRecovery
	alertTopicCertificate
	alertTopicDomain
	alertTopicSlow
	alertTopicFast
	alertTopicOnlyHere
	alertTopicOpensAgain
)

// warning tells that no site is down. Such a message can wait for others.
func (t alertTopic) warning() bool {
	return t >= alertTopicCertificate
}

func (p AlertPayload) topic() alertTopic {
	switch p.EventType {
	case alertEventIncidentRecovery:
		return alertTopicRecovery
	case alertEventCertificateExpiring:
		return alertTopicCertificate
	case alertEventDomainExpiring:
		return alertTopicDomain
	case alertEventResponseSlow:
		return alertTopicSlow
	case alertEventResponseRecovery:
		return alertTopicFast
	case alertEventAccessLost:
		return alertTopicOnlyHere
	case alertEventAccessRestored:
		return alertTopicOpensAgain
	}
	if p.AlertNumber > 1 {
		return alertTopicReminder
	}
	return alertTopicOutage
}

// waitingAlert is a message for a chat that nobody has tried to send yet.
type waitingAlert struct {
	ID        string
	Payload   AlertPayload
	CreatedAt time.Time
}

// openOutage is an open incident with the rhythm of its checks.
type openOutage struct {
	Incident
	Interval time.Duration
	Timeout  time.Duration
}

// alertsToHold returns the messages that should wait for others. A message
// about an outage of a single site never waits.
func alertsToHold(waiting []waitingAlert, open []openOutage, now time.Time) []string {
	topics := make(map[alertTopic][]waitingAlert)
	for _, alert := range waiting {
		topics[alert.Payload.topic()] = append(topics[alert.Payload.topic()], alert)
	}
	held := []string{}
	for topic, alerts := range topics {
		first := slices.MinFunc(alerts, func(a, b waitingAlert) int { return a.CreatedAt.Compare(b.CreatedAt) })
		deadline := first.CreatedAt.Add(alertGatherTime)
		joins := func(outage openOutage) bool { return outage.joins(topic, alerts, deadline) }
		if !now.Before(deadline) || !(topic.warning() || slices.ContainsFunc(open, joins)) {
			continue
		}
		for _, alert := range alerts {
			held = append(held, alert.ID)
		}
	}
	return held
}

// joins predicts whether this outage gets a message of the same kind before
// the deadline.
func (o openOutage) joins(topic alertTopic, alerts []waitingAlert, deadline time.Time) bool {
	if slices.ContainsFunc(alerts, func(alert waitingAlert) bool { return alert.Payload.IncidentID == o.ID }) {
		return false
	}
	switch topic {
	case alertTopicOutage:
		// The first message about a site names the failures that make an outage.
		needed := alerts[0].Payload.ConsecutiveFailures
		for _, alert := range alerts {
			needed = min(needed, alert.Payload.ConsecutiveFailures)
		}
		left := time.Duration(max(1, needed-o.FailureCount))
		return o.AlertCount == 0 && !o.LastFailureAt.Add(left*o.Interval+o.Timeout).After(deadline)
	case alertTopicRecovery:
		return o.AlertCount > 0 && slices.ContainsFunc(alerts, func(alert waitingAlert) bool {
			return o.FirstFailureAt.Sub(alert.Payload.StartedAt).Abs() <= sameOutageWithin
		})
	default:
		return o.AlertCount > 0 && o.AcknowledgedAt.IsZero()
	}
}

// alertGroups puts events about the same thing into one message for a chat. A
// webhook leads to a program, which gets each event by itself.
func alertGroups(events []AlertOutboxEvent) [][]AlertOutboxEvent {
	groups := make([][]AlertOutboxEvent, 0, len(events))
	position := make(map[alertTopic]int)
	for _, event := range events {
		index, started := position[event.Payload.topic()]
		if event.Channel == alertChannelTelegram && started {
			groups[index] = append(groups[index], event)
			continue
		}
		if event.Channel == alertChannelTelegram {
			position[event.Payload.topic()] = len(groups)
		}
		groups = append(groups, []AlertOutboxEvent{event})
	}
	return groups
}

// reminderPause doubles after each message. A long outage needs fewer
// reminders, not one every ten minutes until the morning.
func (p AlertPolicy) reminderPause(alertsSent int) time.Duration {
	pause := p.Cooldown
	for sent := 1; sent < alertsSent && pause < maxReminderPause; sent++ {
		pause = min(pause*2, maxReminderPause)
	}
	return pause
}

// remindsAgain reports whether an open incident is due for another message.
func (p AlertPolicy) remindsAgain(incident Incident, now time.Time) bool {
	return incident.FailureCount >= p.FailureThreshold && incident.AcknowledgedAt.IsZero() &&
		(incident.LastAlertedAt.IsZero() || now.Sub(incident.LastAlertedAt) >= p.reminderPause(incident.AlertCount))
}
