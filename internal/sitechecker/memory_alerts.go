package sitechecker

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"
)

const (
	alertStatusPending    = "pending"
	alertStatusProcessing = "processing"
	alertStatusDelivered  = "delivered"
	alertStatusDead       = "dead"

	finishedAlertRetention = 7 * 24 * time.Hour
)

// storedAlert is one message about an incident for one channel. The store keeps
// messages in the order in which they were created.
type storedAlert struct {
	ID           string       `json:"id"`
	Key          string       `json:"key"`
	IncidentID   string       `json:"incident_id"` // empty for a warning
	MonitorID    string       `json:"monitor_id"`
	Channel      string       `json:"channel"`
	Payload      AlertPayload `json:"payload"`
	Status       string       `json:"status"`
	AttemptCount int          `json:"attempt_count"`
	AvailableAt  time.Time    `json:"available_at"`
	LeaseToken   string       `json:"-"`
	LockedUntil  time.Time    `json:"-"`
	LastError    string       `json:"last_error,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

func (a *storedAlert) waiting() bool {
	return a.Status == alertStatusPending || a.Status == alertStatusProcessing
}

func (a *storedAlert) finish(status, lastError string, now time.Time) {
	a.Status, a.LastError, a.UpdatedAt = status, lastError, now
	a.LeaseToken, a.LockedUntil = "", time.Time{}
}

func (r *InMemoryMonitorRepository) ClaimAlerts(_ context.Context, limit int, leaseTimeout time.Duration, maxAttempts int) ([]AlertOutboxEvent, error) {
	return r.store.ClaimAlerts(limit, time.Now().UTC(), leaseTimeout, maxAttempts), nil
}

func (r *InMemoryMonitorRepository) MarkAlertDelivered(_ context.Context, id, leaseToken string) error {
	return r.store.finishAlert(id, leaseToken, func(alert *storedAlert, now time.Time) {
		alert.finish(alertStatusDelivered, "", now)
	})
}

func (r *InMemoryMonitorRepository) MarkAlertFailed(_ context.Context, id, leaseToken, lastError string, retryDelay time.Duration, dead bool) error {
	return r.store.finishAlert(id, leaseToken, func(alert *storedAlert, now time.Time) {
		status := alertStatusPending
		if dead {
			status = alertStatusDead
		}
		alert.finish(status, truncateAlertError(lastError), now)
		alert.AvailableAt = now.Add(max(retryDelay, 0))
	})
}

func (r *InMemoryMonitorRepository) AlertTrouble(_ context.Context, channels []string) (*AlertTrouble, error) {
	return r.store.AlertTrouble(channels, time.Now().UTC()), nil
}

// alertAboutIncidentLocked decides whether people hear about a change of an
// incident. The rules are the same as in PostgreSQL storage.
func (s *MonitorStore) alertAboutIncidentLocked(incident Incident, record CheckRecord, monitorURL string, policy AlertPolicy, now time.Time) {
	if !policy.Enabled {
		return
	}
	payload := AlertPayload{
		IncidentID:          incident.ID,
		MonitorID:           incident.MonitorID,
		URL:                 monitorURL,
		StatusCode:          record.StatusCode,
		ConsecutiveFailures: incident.FailureCount,
		CheckedAt:           record.CheckedAt.UTC(),
		StartedAt:           incident.FirstFailureAt.UTC(),
	}
	if incident.Status == incidentStatusResolved {
		if incident.AlertCount == 0 {
			return
		}
		payload.EventType, payload.ResolvedAt = alertEventIncidentRecovery, incident.ResolvedAt.UTC()
		s.enqueueAlertLocked(payload, policy, incident.ID+":recovery", now)
		return
	}
	if !policy.remindsAgain(incident, now) {
		return
	}
	payload.Elsewhere = incident.Elsewhere
	payload.EventType, payload.Error, payload.AlertNumber = alertEventIncidentFailure, incident.LastError, incident.AlertCount+1
	s.enqueueAlertLocked(payload, policy, incident.ID+":failure:"+strconv.Itoa(incident.FailureCount), now)
	incident.AlertCount++
	incident.LastAlertedAt = now
	s.incidents[incident.ID] = incident
}

// watchSiteLocked looks for trouble that is not an outage.
func (s *MonitorStore) watchSiteLocked(monitor Monitor, record CheckRecord, policy AlertPolicy, now time.Time) Monitor {
	var usualLatency int64
	if monitor.slowTurnPossible(record) {
		checks := s.checks[monitor.ID]
		first := len(checks)
		for first > 0 && now.Sub(checks[first-1].CheckedAt) < monitor.slowWindow() {
			first--
		}
		usualLatency, _ = monitor.slowTurn(checks[first:], now)
		s.byID[monitor.ID] = monitor
	}
	if policy.Enabled {
		sent := s.sent[monitor.ID]
		for _, warning := range warnAboutSite(monitor, record, usualLatency, &sent, now) {
			s.enqueueAlertLocked(warning.Payload, policy, warning.Key, now)
		}
		s.sent[monitor.ID] = sent
	}
	return monitor
}

func (s *MonitorStore) enqueueAlertLocked(payload AlertPayload, policy AlertPolicy, key string, now time.Time) {
	for _, channel := range policy.channels() {
		channelKey := key
		if channel != alertChannelWebhook {
			channelKey += ":" + channel
		}
		s.alerts = append(s.alerts, &storedAlert{
			ID: newID("alert"), Key: channelKey, IncidentID: payload.IncidentID, MonitorID: payload.MonitorID,
			Channel: channel, Payload: payload, Status: alertStatusPending,
			AvailableAt: now, CreatedAt: now, UpdatedAt: now,
		})
	}
}

func (s *MonitorStore) ClaimAlerts(limit int, now time.Time, leaseTimeout time.Duration, maxAttempts int) []AlertOutboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.alerts = slices.DeleteFunc(s.alerts, func(alert *storedAlert) bool {
		return !alert.waiting() && now.Sub(alert.UpdatedAt) > finishedAlertRetention
	})
	if leaseTimeout <= 0 {
		leaseTimeout = time.Minute
	}
	held := s.alertsToHoldLocked(now)
	var events []AlertOutboxEvent
	busy := make(map[string]bool)
	for _, alert := range s.alerts {
		if !alert.waiting() {
			continue
		}
		if alert.AttemptCount >= maxAttempts && (alert.Status == alertStatusPending || !alert.LockedUntil.After(now)) {
			lastError := alert.LastError
			if lastError == "" {
				lastError = "maximum delivery attempts reached after lease expiry"
			}
			alert.finish(alertStatusDead, lastError, now)
			continue
		}
		// Messages about one incident arrive in order in each channel.
		line := cmp.Or(alert.IncidentID, alert.ID) + ":" + alert.Channel
		due := (alert.Status == alertStatusPending && !alert.AvailableAt.After(now)) ||
			(alert.Status == alertStatusProcessing && !alert.LockedUntil.After(now))
		if due && !busy[line] && len(events) < limit && !slices.Contains(held, alert.ID) {
			alert.Status, alert.LeaseToken, alert.LockedUntil = alertStatusProcessing, newID("lease"), now.Add(leaseTimeout)
			alert.AttemptCount++
			alert.UpdatedAt = now
			events = append(events, AlertOutboxEvent{
				ID: alert.ID, IdempotencyKey: alert.Key, IncidentID: alert.IncidentID, MonitorID: alert.MonitorID,
				Channel: alert.Channel, Payload: alert.Payload, AttemptCount: alert.AttemptCount, LeaseToken: alert.LeaseToken,
			})
		}
		busy[line] = true
	}
	return events
}

func (s *MonitorStore) alertsToHoldLocked(now time.Time) []string {
	var waiting []waitingAlert
	for _, alert := range s.alerts {
		if alert.Channel == alertChannelTelegram && alert.Status == alertStatusPending && alert.AttemptCount == 0 {
			waiting = append(waiting, waitingAlert{ID: alert.ID, Payload: alert.Payload, CreatedAt: alert.CreatedAt})
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	open := make([]openOutage, 0, len(s.openIncidentByMonitor))
	for monitorID, incidentID := range s.openIncidentByMonitor {
		monitor := s.byID[monitorID]
		open = append(open, openOutage{
			Incident: s.incidents[incidentID],
			Interval: time.Duration(monitor.IntervalSeconds) * time.Second,
			Timeout:  time.Duration(monitor.TimeoutSeconds) * time.Second,
		})
	}
	return alertsToHold(waiting, open, now)
}

func (s *MonitorStore) finishAlert(id, leaseToken string, finish func(alert *storedAlert, now time.Time)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, alert := range s.alerts {
		if alert.ID == id && alert.Status == alertStatusProcessing && alert.LeaseToken == leaseToken {
			finish(alert, time.Now().UTC())
			return nil
		}
	}
	return ErrStaleAlertLease
}

func (s *MonitorStore) AlertTrouble(channels []string, now time.Time) *AlertTrouble {
	s.mu.RLock()
	defer s.mu.RUnlock()

	lastDelivered := make(map[string]time.Time)
	for _, alert := range s.alerts {
		if alert.Status == alertStatusDelivered && alert.UpdatedAt.After(lastDelivered[alert.Channel]) {
			lastDelivered[alert.Channel] = alert.UpdatedAt
		}
	}
	var (
		trouble AlertTrouble
		latest  time.Time
	)
	for _, alert := range s.alerts {
		late := alert.waiting() && now.Sub(alert.CreatedAt) > alertStuckAfter
		lost := alert.Status == alertStatusDead && now.Sub(alert.UpdatedAt) <= alertTroubleWindow &&
			!lastDelivered[alert.Channel].After(alert.UpdatedAt)
		if !slices.Contains(channels, alert.Channel) || (!late && !lost) {
			continue
		}
		trouble.Count++
		if trouble.Since.IsZero() || alert.CreatedAt.Before(trouble.Since) {
			trouble.Since = alert.CreatedAt
		}
		if alert.LastError != "" && !alert.UpdatedAt.Before(latest) {
			trouble.LastError, latest = alert.LastError, alert.UpdatedAt
		}
	}
	if trouble.Count == 0 {
		return nil
	}
	return &trouble
}
