package sitechecker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var ErrStaleAlertLease = errors.New("alert outbox lease is no longer active")

const (
	alertEventIncidentFailure  = "incident.failure"
	alertEventIncidentRecovery = "incident.recovery"
	alertEventTest             = "test"

	alertEventCertificateExpiring = "certificate.expiring"
	alertEventDomainExpiring      = "domain.expiring"
	alertEventResponseSlow        = "response.slow"
	alertEventResponseRecovery    = "response.recovery"
	alertEventAccessLost          = "access.lost"
	alertEventAccessRestored      = "access.restored"

	alertChannelWebhook  = "webhook"
	alertChannelTelegram = "telegram"

	maxAlertRetryAfter = 24 * time.Hour
)

type AlertDeliveryError struct {
	Channel    string
	StatusCode int
	Reason     string
	Permanent  bool
	RetryAfter time.Duration
}

func (e *AlertDeliveryError) Error() string {
	message := fmt.Sprintf("alert %s returned status %d", cmp.Or(e.Channel, alertChannelWebhook), e.StatusCode)
	if e.Reason != "" {
		message += ": " + e.Reason
	}
	return message
}

type AlertPolicy struct {
	Enabled          bool
	Channels         []string
	FailureThreshold int
	Cooldown         time.Duration
}

func NewAlertPolicy(cfg Config) AlertPolicy {
	channels := cfg.AlertChannels()
	return AlertPolicy{
		Enabled:          len(channels) > 0,
		Channels:         channels,
		FailureThreshold: cfg.AlertFailureThreshold,
		Cooldown:         cfg.AlertCooldown,
	}
}

func (p AlertPolicy) channels() []string {
	if len(p.Channels) == 0 {
		return []string{alertChannelWebhook}
	}
	return p.Channels
}

type AlertPayload struct {
	EventType           string    `json:"event_type"`
	IncidentID          string    `json:"incident_id,omitempty"`
	MonitorID           string    `json:"monitor_id"`
	URL                 string    `json:"url"`
	StatusCode          int       `json:"status_code"`
	Error               string    `json:"error,omitempty"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	AlertNumber         int       `json:"alert_number,omitempty"`
	CheckedAt           time.Time `json:"checked_at"`
	StartedAt           time.Time `json:"started_at,omitzero"`
	ResolvedAt          time.Time `json:"resolved_at,omitzero"`
	Domain              string    `json:"domain,omitempty"`
	ExpiresAt           time.Time `json:"expires_at,omitzero"`
	LatencyMS           int64     `json:"latency_ms,omitempty"`
	SlowAfterMS         int       `json:"slow_after_ms,omitempty"`
	// Elsewhere is how the site looks from other places.
	Elsewhere []PlaceAnswer `json:"elsewhere,omitempty"`
}

type AlertOutboxEvent struct {
	ID             string
	IdempotencyKey string
	IncidentID     string
	MonitorID      string
	Channel        string
	Payload        AlertPayload
	AttemptCount   int
	LeaseToken     string
}

type AlertOutboxRepository interface {
	ClaimAlerts(ctx context.Context, limit int, leaseTimeout time.Duration, maxAttempts int) ([]AlertOutboxEvent, error)
	MarkAlertDelivered(ctx context.Context, id, leaseToken string) error
	MarkAlertFailed(ctx context.Context, id, leaseToken, lastError string, retryDelay time.Duration, dead bool) error
}

// AlertDeliverer sends events to one place. Several events are about the same
// thing and make one message.
type AlertDeliverer interface {
	Send(ctx context.Context, events ...AlertOutboxEvent) error
}

// AlertChannels sends each event to the channel that it was created for.
type AlertChannels map[string]AlertDeliverer

// NewAlertChannels takes the monitors for the pictures in Telegram. They can be nil.
func NewAlertChannels(cfg Config, client *http.Client, monitors *MonitorService) AlertChannels {
	channels := make(AlertChannels)
	if cfg.AlertWebhookURL != "" {
		channels[alertChannelWebhook] = NewAlertSender(cfg.AlertWebhookURL, cfg.UserAgent, client)
	}
	if cfg.TelegramBotToken != "" {
		sender := NewTelegramSender(cfg.TelegramBotToken, cfg.TelegramChatID, cfg.PanelURL, NewTelegramClient(cfg.UserAgent, client))
		sender.monitors = monitors
		if monitors != nil {
			sender.settings = monitors.bot
		}
		channels[alertChannelTelegram] = sender
	}
	return channels
}

func (c AlertChannels) Send(ctx context.Context, events ...AlertOutboxEvent) error {
	if len(events) == 0 {
		return nil
	}
	channel, configured := c[events[0].Channel]
	if !configured {
		return &UnknownAlertChannelError{Channel: events[0].Channel}
	}
	return channel.Send(ctx, events...)
}

// LiveAlertChannels are channels that can change while the program runs.
type LiveAlertChannels struct {
	current atomic.Pointer[AlertChannels]
}

func (l *LiveAlertChannels) Set(channels AlertChannels) {
	l.current.Store(&channels)
}

func (l *LiveAlertChannels) Get() AlertChannels {
	if channels := l.current.Load(); channels != nil {
		return *channels
	}
	return nil
}

func (l *LiveAlertChannels) Send(ctx context.Context, events ...AlertOutboxEvent) error {
	return l.Get().Send(ctx, events...)
}

// UnknownAlertChannelError means that an event waits for a channel that this
// process has no settings for, for example after the channel was turned off.
type UnknownAlertChannelError struct {
	Channel string
}

func (e *UnknownAlertChannelError) Error() string {
	return fmt.Sprintf("alert channel %q is not configured", e.Channel)
}

type AlertSender struct {
	webhookURL string
	userAgent  string
	client     *http.Client
}

func NewAlertSender(webhookURL, userAgent string, client *http.Client) *AlertSender {
	return &AlertSender{
		webhookURL: webhookURL,
		userAgent:  userAgent,
		client:     withoutRedirects(client),
	}
}

func withoutRedirects(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	alertClient := *client
	alertClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &alertClient
}

func (s *AlertSender) Send(ctx context.Context, events ...AlertOutboxEvent) error {
	for _, event := range events {
		if err := s.post(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

func (s *AlertSender) post(ctx context.Context, event AlertOutboxEvent) error {
	body, err := json.Marshal(event.Payload)
	if err != nil {
		return fmt.Errorf("encode alert payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create alert request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Idempotency-Key", event.IdempotencyKey)

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("send alert: %w", alertTransportCause(err))
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 4*1024)

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &AlertDeliveryError{
			Channel:    alertChannelWebhook,
			StatusCode: resp.StatusCode,
			Permanent:  isPermanentAlertStatus(resp.StatusCode),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), resp.Header.Get("Date")),
		}
	}
	return nil
}

func alertTransportCause(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

func isPermanentAlertStatus(statusCode int) bool {
	if statusCode < http.StatusBadRequest || statusCode >= http.StatusInternalServerError {
		return false
	}
	switch statusCode {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	default:
		return true
	}
}

func parseRetryAfter(value, responseDate string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds >= int64(maxAlertRetryAfter/time.Second) {
			return maxAlertRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	retryAt, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	serverTime, err := http.ParseTime(responseDate)
	if err != nil || !retryAt.After(serverTime) {
		return 0
	}
	delay := retryAt.Sub(serverTime)
	if delay > maxAlertRetryAfter {
		return maxAlertRetryAfter
	}
	return delay
}

func RunAlertDispatcher(ctx context.Context, repo AlertOutboxRepository, sender AlertDeliverer, cfg Config, metrics *Metrics, logger *slog.Logger) {
	ticker := time.NewTicker(cfg.AlertDispatchInterval)
	defer ticker.Stop()

	for {
		dispatched, err := dispatchAlertBatch(ctx, repo, sender, cfg, metrics, logger)
		if err != nil && ctx.Err() == nil {
			logger.Warn("Failed to dispatch alert batch", "error", err)
		}
		if ctx.Err() != nil {
			logger.Info("Alert dispatcher stopped")
			return
		}
		if dispatched == cfg.AlertDispatchBatchSize {
			continue
		}

		select {
		case <-ctx.Done():
			logger.Info("Alert dispatcher stopped")
			return
		case <-ticker.C:
		}
	}
}

func dispatchAlertBatch(ctx context.Context, repo AlertOutboxRepository, sender AlertDeliverer, cfg Config, metrics *Metrics, logger *slog.Logger) (int, error) {
	events, err := repo.ClaimAlerts(ctx, cfg.AlertDispatchBatchSize, cfg.AlertLeaseTimeout, cfg.AlertMaxAttempts)
	if err != nil {
		return 0, err
	}

	var wg sync.WaitGroup
	for _, group := range alertGroups(events) {
		wg.Go(func() { dispatchAlerts(ctx, repo, sender, group, cfg, metrics, logger) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return len(events), ctx.Err()
	}
	return len(events), nil
}

// dispatchAlerts sends one message and stores what happened to each of its
// events.
func dispatchAlerts(ctx context.Context, repo AlertOutboxRepository, sender AlertDeliverer, events []AlertOutboxEvent, cfg Config, metrics *Metrics, logger *slog.Logger) {
	deliveryCtx, cancel := context.WithTimeout(ctx, cfg.AlertDeliveryTimeout)
	deliveryErr := sender.Send(deliveryCtx, events...)
	cancel()
	if deliveryErr != nil && ctx.Err() != nil {
		return
	}
	// Leases of all the events run out together, so none waits for another.
	var wg sync.WaitGroup
	for _, event := range events {
		wg.Go(func() { finishAlert(ctx, repo, event, deliveryErr, cfg, metrics, logger) })
	}
	wg.Wait()
}

func finishAlert(ctx context.Context, repo AlertOutboxRepository, event AlertOutboxEvent, deliveryErr error, cfg Config, metrics *Metrics, logger *slog.Logger) {
	if deliveryErr == nil {
		if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
			if !errors.Is(err, ErrStaleAlertLease) {
				logger.Warn("Failed to mark alert as delivered", "event_id", event.ID, "error", err)
			}
			return
		}
		metrics.RecordAlertDelivered()
		return
	}

	var responseError *AlertDeliveryError
	var unknownChannel *UnknownAlertChannelError
	permanent := errors.As(deliveryErr, &responseError) && responseError.Permanent
	dead := permanent || errors.As(deliveryErr, &unknownChannel) || event.AttemptCount >= cfg.AlertMaxAttempts
	retryDelay := alertRetryDelay(event.AttemptCount, cfg.AlertRetryInitialBackoff, cfg.AlertRetryMaxBackoff)
	if responseError != nil && responseError.RetryAfter > retryDelay {
		retryDelay = responseError.RetryAfter
	}
	if err := repo.MarkAlertFailed(ctx, event.ID, event.LeaseToken, deliveryErr.Error(), retryDelay, dead); err != nil {
		if !errors.Is(err, ErrStaleAlertLease) {
			logger.Warn("Failed to persist alert delivery failure", "event_id", event.ID, "error", err)
		}
		return
	}
	metrics.RecordAlertFailure(dead)
	logger.Warn("Alert delivery failed", "event_id", event.ID, "attempt", event.AttemptCount, "dead", dead, "error", deliveryErr)
}

func alertRetryDelay(attempt int, initial, maximum time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := initial
	for i := 1; i < attempt && delay < maximum; i++ {
		if delay > maximum/2 {
			return maximum
		}
		delay *= 2
	}
	if delay > maximum {
		return maximum
	}
	return delay
}
