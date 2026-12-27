package sitechecker

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// TestNightOutage runs the scheduler rules and the dispatcher through a night
// when one server with many sites is down, and counts what reaches the phone.
func TestNightOutage(t *testing.T) {
	const (
		sites = 8
		down  = 8 * time.Hour
	)
	for name, test := range map[string]struct {
		takenAfter time.Duration
		want       []string
	}{
		"nobody answers":    {0, []string{"outage 8", "reminder 8", "reminder 8", "reminder 8", "reminder 8", "reminder 8", "recovery 8"}},
		"somebody is on it": {5 * time.Minute, []string{"outage 8", "recovery 8"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := NewMonitorStore(NewNetworkPolicy(testCheckerConfig(t)))
				repo := NewInMemoryMonitorRepositoryFromStore(store)
				policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 3, Cooldown: defaultAlertCooldown}
				for index := range sites {
					if _, err := store.Create(MonitorInput{URL: fmt.Sprintf("http://1.1.1.1/%d", index), IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200}); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Minute / sites) // the checks spread over the minute
				}
				var messages []string
				var firstMessage time.Duration
				start := time.Now()
				sender := groupFunc(func(events []AlertOutboxEvent) error {
					topic := map[alertTopic]string{alertTopicOutage: "outage", alertTopicReminder: "reminder", alertTopicRecovery: "recovery"}[events[0].Payload.topic()]
					messages = append(messages, fmt.Sprintf("%s %d", topic, len(events)))
					if firstMessage == 0 {
						firstMessage = time.Since(start)
					}
					return nil
				})
				cfg := Config{AlertDispatchBatchSize: 50, AlertLeaseTimeout: time.Minute, AlertDeliveryTimeout: time.Second, AlertMaxAttempts: 3}
				metrics := NewMetrics("test", "test", "test", 0)
				taken := test.takenAfter == 0
				for time.Since(start) < down+5*time.Minute {
					for _, job := range store.ClaimDueJobs(100, time.Now(), time.Minute) {
						lease, err := store.MarkJobProcessing(job.MonitorID, job.ID, job.Attempt+1, time.Now(), time.Minute)
						if err != nil {
							t.Fatal(err)
						}
						record := CheckRecord{JobID: job.ID, MonitorID: job.MonitorID, Success: time.Since(start) >= down, CheckedAt: time.Now().UTC()}
						if _, err := store.AddCheckWithAlerts(record, lease, policy); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := dispatchAlertBatch(t.Context(), repo, sender, cfg, metrics, slog.New(slog.DiscardHandler)); err != nil {
						t.Fatal(err)
					}
					if !taken && time.Since(start) >= test.takenAfter {
						taken = true
						if got, _, err := repo.AcknowledgeOutages(t.Context(), time.Now(), ""); err != nil || len(got) != sites {
							t.Fatalf("taken = %d, error = %v", len(got), err)
						}
					}
					time.Sleep(10 * time.Second)
				}
				if !slices.Equal(messages, test.want) {
					t.Errorf("messages = %q\nwant       %q", messages, test.want)
				}
				if firstMessage > 3*time.Minute+20*time.Second {
					t.Errorf("the first message took %s", firstMessage)
				}
			})
		})
	}
}

type groupFunc func(events []AlertOutboxEvent) error

func (f groupFunc) Send(_ context.Context, events ...AlertOutboxEvent) error { return f(events) }

func TestAlertsToHold(t *testing.T) {
	now := time.Date(2026, time.December, 26, 2, 7, 0, 0, time.UTC)
	waiting := func(id string, number int, age time.Duration) waitingAlert {
		return waitingAlert{ID: id, CreatedAt: now.Add(-age), Payload: AlertPayload{
			EventType: alertEventIncidentFailure, IncidentID: "of-" + id, AlertNumber: number, ConsecutiveFailures: 3, StartedAt: now.Add(-2 * time.Minute),
		}}
	}
	recovery := waiting("back", 0, time.Second)
	recovery.Payload.EventType = alertEventIncidentRecovery
	open := func(change func(*openOutage)) openOutage {
		outage := openOutage{Interval: time.Minute, Timeout: 5 * time.Second, Incident: Incident{
			ID: "other", FailureCount: 2, FirstFailureAt: now.Add(-90 * time.Second), LastFailureAt: now.Add(-30 * time.Second),
		}}
		if change != nil {
			change(&outage)
		}
		return outage
	}
	known := func(outage *openOutage) { outage.AlertCount = 1 }

	for name, test := range map[string]struct {
		waiting waitingAlert
		open    []openOutage
		held    bool
	}{
		"one site":                        {waiting("a", 1, 0), nil, false},
		"its own incident":                {waiting("a", 1, 0), []openOutage{open(func(o *openOutage) { o.ID = "of-a" })}, false},
		"another site fails too":          {waiting("a", 1, 0), []openOutage{open(nil)}, true},
		"waited long enough":              {waiting("a", 1, alertGatherTime), []openOutage{open(nil)}, false},
		"the other one is checked rarely": {waiting("a", 1, 0), []openOutage{open(func(o *openOutage) { o.Interval = time.Hour })}, false},
		"the other one has just begun":    {waiting("a", 1, 0), []openOutage{open(func(o *openOutage) { o.FailureCount = 1 })}, false},
		"the other one is old news":       {waiting("a", 1, 0), []openOutage{open(known)}, false},
		"reminder with others":            {waiting("a", 2, 0), []openOutage{open(known)}, true},
		"reminder, the other is taken":    {waiting("a", 2, 0), []openOutage{open(func(o *openOutage) { o.AlertCount, o.AcknowledgedAt = 1, now })}, false},
		"back with others":                {recovery, []openOutage{open(known)}, true},
		"back, the other fell long ago":   {recovery, []openOutage{open(func(o *openOutage) { o.AlertCount, o.FirstFailureAt = 1, now.Add(-time.Hour) })}, false},
	} {
		if held := alertsToHold([]waitingAlert{test.waiting}, test.open, now); (len(held) == 1) != test.held {
			t.Errorf("%s: held = %q, want held = %t", name, held, test.held)
		}
	}
}

func TestReminderPause(t *testing.T) {
	policy := AlertPolicy{Cooldown: 10 * time.Minute}
	for sent, want := range map[int]time.Duration{
		0: 10 * time.Minute, 1: 10 * time.Minute, 2: 20 * time.Minute, 5: 160 * time.Minute, 9: maxReminderPause, 1000: maxReminderPause,
	} {
		if got := policy.reminderPause(sent); got != want {
			t.Errorf("pause after %d messages = %s, want %s", sent, got, want)
		}
	}
	if got := (AlertPolicy{}).reminderPause(100); got != 0 {
		t.Errorf("pause without a cooldown = %s", got)
	}
}
