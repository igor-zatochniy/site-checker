package sitechecker

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestInMemorySharedOutage(t *testing.T) {
	assertSharedOutage(t, t.Context(), NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t))))
}

func TestInMemoryAlertStory(t *testing.T) {
	assertAlertStory(t, t.Context(), NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t))))
}

type alertTestRepository interface {
	MonitorRepository
	AlertOutboxRepository
	AlertTroubleRepository
	AcknowledgementRepository
}

// assertAlertStory follows one outage from the first failed check to the
// recovery, in both channels. Every storage tells the same story.
func assertAlertStory(t *testing.T, ctx context.Context, repo alertTestRepository) {
	t.Helper()
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram, alertChannelWebhook}, FailureThreshold: 2, Cooldown: 0}
	monitor, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/story", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	check := func(success bool) {
		t.Helper()
		addTestCheck(t, ctx, repo, monitor, success, 20, policy)
	}
	claim := func() []AlertOutboxEvent {
		t.Helper()
		events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(events, func(a, b AlertOutboxEvent) int { return compareString(a.Channel, b.Channel) })
		return events
	}

	check(false)
	check(true)
	if events := claim(); len(events) != 0 {
		t.Fatalf("a short glitch created messages: %+v", events)
	}

	check(false)
	check(false)
	check(false)
	check(true)
	down := claim()
	if len(down) != 2 || down[0].Channel != alertChannelTelegram || down[1].Channel != alertChannelWebhook {
		t.Fatalf("first claim must hold one message per channel: %+v", down)
	}
	for _, event := range down {
		if event.Payload.EventType != alertEventIncidentFailure || event.Payload.AlertNumber != 1 || event.Payload.StartedAt.IsZero() {
			t.Fatalf("first message = %+v", event.Payload)
		}
	}
	if events := claim(); len(events) != 0 {
		t.Fatalf("a later message overtook one in delivery: %+v", events)
	}

	// Telegram refuses for a while; the webhook goes on without it.
	if err := repo.MarkAlertFailed(ctx, down[0].ID, down[0].LeaseToken, "temporary", 150*time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkAlertDelivered(ctx, down[1].ID, down[1].LeaseToken); err != nil {
		t.Fatal(err)
	}
	next := claim()
	if len(next) != 1 || next[0].Channel != alertChannelWebhook || next[0].Payload.AlertNumber != 2 {
		t.Fatalf("webhook must continue with its second message: %+v", next)
	}
	if err := repo.MarkAlertDelivered(ctx, next[0].ID, next[0].LeaseToken); err != nil {
		t.Fatal(err)
	}

	time.Sleep(200 * time.Millisecond)
	var telegram, webhook []string
	for range 5 {
		for _, event := range claim() {
			if event.Channel == alertChannelTelegram {
				telegram = append(telegram, event.Payload.EventType)
			} else {
				webhook = append(webhook, event.Payload.EventType)
			}
			if event.Payload.EventType == alertEventIncidentRecovery && !event.Payload.ResolvedAt.After(event.Payload.StartedAt) {
				t.Fatalf("recovery times = %+v", event.Payload)
			}
			if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := []string{alertEventIncidentFailure, alertEventIncidentFailure, alertEventIncidentRecovery}; !slices.Equal(telegram, want) {
		t.Fatalf("Telegram messages = %v, want %v", telegram, want)
	}
	if want := []string{alertEventIncidentRecovery}; !slices.Equal(webhook, want) {
		t.Fatalf("remaining webhook messages = %v, want %v", webhook, want)
	}

	// Pausing a site closes its incident without a message.
	check(false)
	check(false)
	for _, event := range claim() {
		if event.Channel == alertChannelTelegram {
			err = repo.MarkAlertFailed(ctx, event.ID, event.LeaseToken, "bot was blocked by the user", 0, true)
		} else {
			err = repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// A message that reached nobody stays visible until a later one arrives.
	trouble, err := repo.AlertTrouble(ctx, []string{alertChannelTelegram, alertChannelWebhook})
	if err != nil || trouble == nil || trouble.Count != 1 || trouble.LastError != "bot was blocked by the user" || trouble.Since.IsZero() {
		t.Fatalf("trouble = %+v, error = %v", trouble, err)
	}
	if trouble, err := repo.AlertTrouble(ctx, []string{alertChannelWebhook}); err != nil || trouble != nil {
		t.Fatalf("webhook trouble = %+v, error = %v", trouble, err)
	}
	check(false)
	for _, event := range claim() {
		if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
			t.Fatal(err)
		}
	}
	if trouble, err := repo.AlertTrouble(ctx, []string{alertChannelTelegram}); err != nil || trouble != nil {
		t.Fatalf("trouble after a delivered message = %+v, error = %v", trouble, err)
	}
	assertAcknowledgement(t, ctx, repo, check, claim)
	disabled := false
	if _, err := repo.Update(ctx, monitor.ID, MonitorPatch{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if events := claim(); len(events) != 0 {
		t.Fatalf("a pause created messages: %+v", events)
	}
}

// assertAcknowledgement starts during an outage that people have heard about.
func assertAcknowledgement(t *testing.T, ctx context.Context, repo alertTestRepository, check func(success bool), claim func() []AlertOutboxEvent) {
	t.Helper()
	open, _, err := repo.ListIncidents(ctx, incidentStatusOpen, 0, 10)
	if err != nil || len(open) != 1 {
		t.Fatalf("open incidents = %+v, error = %v", open, err)
	}
	id := open[0].ID
	if _, err := repo.AcknowledgeIncident(ctx, "inc_missing", ""); !errors.Is(err, ErrIncidentNotFound) {
		t.Fatalf("unknown incident: %v", err)
	}
	if taken, earlier, err := repo.AcknowledgeOutages(ctx, open[0].FirstFailureAt.Add(-time.Second), "Igor"); err != nil || len(taken)+len(earlier) != 0 {
		t.Fatalf("an old message took a new outage: %+v, %+v, %v", taken, earlier, err)
	}

	// A reminder that still waits is out of date as soon as somebody is on it.
	check(false)
	taken, earlier, err := repo.AcknowledgeOutages(ctx, time.Now().Add(time.Second), "Igor")
	if err != nil || len(earlier) != 0 || len(taken) != 1 || taken[0].ID != id || taken[0].AcknowledgedBy != "Igor" || taken[0].AcknowledgedAt.IsZero() {
		t.Fatalf("taken = %+v, earlier = %+v, error = %v", taken, earlier, err)
	}
	check(false)
	if events := claim(); len(events) != 0 {
		t.Fatalf("reminders after \"I am on it\": %+v", events)
	}
	if taken, earlier, err := repo.AcknowledgeOutages(ctx, time.Now().Add(time.Second), "Olena"); err != nil || len(taken) != 0 || len(earlier) != 1 || earlier[0].AcknowledgedBy != "Igor" {
		t.Fatalf("second tap: taken = %+v, earlier = %+v, error = %v", taken, earlier, err)
	}
	if incident, err := repo.AcknowledgeIncident(ctx, id, "Olena"); err != nil || incident.AcknowledgedBy != "Igor" {
		t.Fatalf("the first person must stay: %+v, %v", incident, err)
	}
	overview, _, err := repo.(OverviewRepository).Overview(ctx, time.Now().Add(-time.Hour), 5, 0, 10)
	if err != nil || overview[0].OpenIncident == nil || overview[0].OpenIncident.AcknowledgedBy != "Igor" {
		t.Fatalf("overview = %+v, error = %v", overview, err)
	}

	if incident, err := repo.UnacknowledgeIncident(ctx, id); err != nil || !incident.AcknowledgedAt.IsZero() || incident.AcknowledgedBy != "" {
		t.Fatalf("taken back: %+v, %v", incident, err)
	}
	check(false)
	if events := claim(); len(events) != 2 {
		t.Fatalf("reminders must go on: %+v", events)
	} else {
		for _, event := range events {
			if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
				t.Fatal(err)
			}
		}
	}

	first, err := repo.AcknowledgeIncident(ctx, id, "")
	if err != nil || first.AcknowledgedAt.IsZero() {
		t.Fatalf("taken without a name: %+v, %v", first, err)
	}
	if named, err := repo.AcknowledgeIncident(ctx, id, "Olena"); err != nil || named.AcknowledgedBy != "Olena" || !named.AcknowledgedAt.Equal(first.AcknowledgedAt) {
		t.Fatalf("a name can follow, and the moment stays: %+v, %v", named, err)
	}
	check(true)
	events := claim()
	if len(events) != 2 || events[0].Payload.EventType != alertEventIncidentRecovery {
		t.Fatalf("whoever is on it still hears that the site is back: %+v", events)
	}
	for _, event := range events {
		if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.AcknowledgeIncident(ctx, id, ""); !errors.Is(err, ErrIncidentResolved) {
		t.Fatalf("closed incident: %v", err)
	}
	check(false)
	check(false)
	for _, event := range claim() {
		if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
			t.Fatal(err)
		}
	}
}

// assertSharedOutage lets three sites of one server fail within a minute, as
// every storage sees it.
func assertSharedOutage(t *testing.T, ctx context.Context, repo alertTestRepository) {
	t.Helper()
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram, alertChannelWebhook}, FailureThreshold: 2, Cooldown: time.Hour}
	var monitors []Monitor
	for _, address := range []string{"http://1.1.1.1/one", "http://1.1.1.1/two", "http://1.1.1.1/three"} {
		monitor, err := repo.Create(ctx, MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		monitors = append(monitors, monitor)
	}
	claim := func(channel string) []AlertOutboxEvent {
		t.Helper()
		events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(events, func(event AlertOutboxEvent) bool { return event.Channel != channel })
	}
	for _, success := range []bool{false, true} {
		if !success {
			for _, monitor := range monitors {
				addTestCheck(t, ctx, repo, monitor, false, 20, policy)
			}
		}
		addTestCheck(t, ctx, repo, monitors[0], success, 20, policy)
		addTestCheck(t, ctx, repo, monitors[1], success, 20, policy)
		if events := claim(alertChannelTelegram); len(events) != 0 {
			t.Fatalf("the message did not wait for the third site: %+v", events)
		}
		addTestCheck(t, ctx, repo, monitors[2], success, 20, policy)
		events := claim(alertChannelTelegram)
		if len(events) != 3 || len(alertGroups(events)) != 1 {
			t.Fatalf("messages about one server = %+v", events)
		}
		for _, event := range events {
			if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
				t.Fatal(err)
			}
		}
	}
}
