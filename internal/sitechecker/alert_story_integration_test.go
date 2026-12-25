//go:build integration

package sitechecker

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestPostgresAlertStory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	assertAlertStory(t, ctx, publicationTestRepository(t, ctx))
}

type alertTestRepository interface {
	MonitorRepository
	AlertOutboxRepository
	AlertTroubleRepository
}

// assertAlertStory follows one outage from the first failed check to the
// recovery, in both channels. It runs against PostgreSQL, which stores alerts.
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
	disabled := false
	if _, err := repo.Update(ctx, monitor.ID, MonitorPatch{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if events := claim(); len(events) != 0 {
		t.Fatalf("a pause created messages: %+v", events)
	}
}
