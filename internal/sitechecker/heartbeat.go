package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// A server that stopped cannot say so. While the checks run, it calls an
// address of another service, such as Healthchecks.io, which writes to the
// person when the calls stay away.

const (
	heartbeatInterval = time.Minute
	heartbeatFirst    = 15 * time.Second
	heartbeatTimeout  = 15 * time.Second
	// Checks that are this late did not just wait for a free worker.
	checksPatience = 5 * time.Minute
)

var errInvalidHeartbeat = errors.New("the address must look like https://hc-ping.com/ and the code after it")

type storedHeartbeat struct {
	URL string `json:"url"`
}

// Heartbeat calls the address as long as the checks run.
type Heartbeat struct {
	path      string
	policy    *NetworkPolicy
	client    *http.Client
	userAgent string
	// inTime tells whether every site gets its checks.
	inTime  func(now time.Time) bool
	logger  *slog.Logger
	changed chan struct{}

	mu      sync.Mutex
	address string
	sentAt  time.Time
	trouble string
}

// HeartbeatStatus is what the panel shows. The address itself is a secret:
// whoever knows it can pretend that the server is fine.
type HeartbeatStatus struct {
	Service string     `json:"service,omitempty"`
	SentAt  *time.Time `json:"sent_at,omitempty"`
	Error   string     `json:"error,omitempty"`
}

func NewHeartbeat(path string, policy *NetworkPolicy, client *http.Client, userAgent string, inTime func(time.Time) bool, logger *slog.Logger) *Heartbeat {
	heartbeat := &Heartbeat{
		path: path, policy: policy, client: withoutRedirects(client), userAgent: userAgent,
		inTime: inTime, logger: logger, changed: make(chan struct{}, 1),
	}
	heartbeat.reload()
	return heartbeat
}

// reload reads the address again after something else changed the settings.
func (b *Heartbeat) reload() {
	settings, err := readSettings(b.path)
	if err != nil {
		b.logger.Error("The address for signals cannot be read", "error", err)
		return
	}
	address := ""
	if settings.Heartbeat != nil {
		address = settings.Heartbeat.URL
	}
	b.mu.Lock()
	changed := b.address != address
	if changed {
		b.address, b.sentAt, b.trouble = address, time.Time{}, ""
	}
	b.mu.Unlock()
	if changed {
		nudge(b.changed)
	}
}

func (b *Heartbeat) Status() HeartbeatStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	status := HeartbeatStatus{Error: b.trouble}
	if address, err := url.Parse(b.address); err == nil {
		status.Service = address.Hostname()
	}
	if !b.sentAt.IsZero() {
		sentAt := b.sentAt
		status.SentAt = &sentAt
	}
	return status
}

// Connect calls the address first and saves it only if somebody answers there.
func (b *Heartbeat) Connect(ctx context.Context, address string) error {
	if validateHTTPURLShape(address) != nil || b.policy.ValidateURL(address) != nil {
		return errInvalidHeartbeat
	}
	if err := b.call(ctx, address); err != nil {
		return err
	}
	return b.save(address, time.Now().UTC())
}

func (b *Heartbeat) Disconnect() error {
	return b.save("", time.Time{})
}

func (b *Heartbeat) save(address string, sentAt time.Time) error {
	if err := changeSettings(b.path, func(settings *storedSettings) {
		settings.Heartbeat = nil
		if address != "" {
			settings.Heartbeat = &storedHeartbeat{URL: address}
		}
	}); err != nil {
		return fmt.Errorf("%w: %w", errSettingsNotSaved, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.address, b.sentAt, b.trouble = address, sentAt, ""
	return nil
}

var errSettingsNotSaved = errors.New("the settings were not saved")

// Run sends the signals until the context ends.
func (b *Heartbeat) Run(ctx context.Context) {
	timer := time.NewTimer(heartbeatFirst)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.changed:
			// The sites changed together with the address. They get their first
			// checks before anybody hears that all is well.
			timer.Reset(heartbeatFirst)
			continue
		case <-timer.C:
		}
		b.beat(ctx)
		timer.Reset(heartbeatInterval)
	}
}

func (b *Heartbeat) beat(ctx context.Context) {
	b.mu.Lock()
	address := b.address
	b.mu.Unlock()
	if address == "" {
		return
	}
	trouble := ""
	if !b.inTime(time.Now()) {
		trouble = "the checks stand still, so no signal goes out"
	} else if err := b.call(ctx, address); err != nil {
		if ctx.Err() != nil {
			return
		}
		trouble = err.Error()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.address != address {
		return
	}
	if trouble == "" {
		b.sentAt = time.Now().UTC()
	}
	if trouble != b.trouble {
		if trouble == "" {
			b.logger.Info("The signals that the server is fine arrive again")
		} else {
			b.logger.Warn("No signal that the server is fine", "error", trouble)
		}
	}
	b.trouble = trouble
}

// call never puts the address into an error, because the address is a secret.
func (b *Heartbeat) call(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errInvalidHeartbeat
	}
	request.Header.Set("User-Agent", b.userAgent)
	response, err := b.client.Do(request)
	if err != nil {
		return fmt.Errorf("reach %s: %w", request.URL.Hostname(), alertTransportCause(err))
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("%s answered with status %d", request.URL.Hostname(), response.StatusCode)
	}
	return nil
}

// ChecksInTime reports whether no site waits for its check much longer than it
// should.
func (r *InMemoryMonitorRepository) ChecksInTime(now time.Time) bool {
	r.store.mu.RLock()
	defer r.store.mu.RUnlock()
	for _, monitor := range r.store.byID {
		if monitor.Enabled && now.Sub(monitor.NextCheckAt) > checksPatience {
			return false
		}
	}
	return true
}
