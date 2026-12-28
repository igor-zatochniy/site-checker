package sitechecker

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrMonitorNotFound      = errors.New("monitor not found")
	ErrMonitorExists        = errors.New("monitor already exists")
	ErrInvalidMonitor       = errors.New("invalid monitor")
	ErrJobIDRequired        = errors.New("check job id is required")
	ErrDuplicateJob         = errors.New("check job already processed")
	ErrStaleJob             = errors.New("check job is no longer active")
	ErrJobAlreadyProcessing = errors.New("check job is already processing")
)

const (
	monitorStatusActive          = "active"
	monitorStatusDisabled        = "disabled"
	incidentStatusOpen           = "open"
	incidentStatusResolved       = "resolved"
	checkJobStatusScheduled      = "scheduled"
	checkJobStatusQueued         = "queued"
	checkJobStatusProcessing     = "processing"
	checkJobStatusCompleted      = "completed"
	checkJobStatusFailed         = "failed"
	checkJobStatusDead           = "dead"
	checkJobKindScheduled        = "scheduled"
	checkJobKindManual           = "manual"
	minMonitorTimeoutSeconds     = 1
	maxMonitorTimeoutSeconds     = 60
	maxMonitorURLLength          = 8192
	maxChecksPerMonitor          = 500
	maxProcessedJobIDs           = 10_000
	maxRetainedCheckJobs         = 10_000
	maxRetainedResolvedIncidents = 10_000
)

type Monitor struct {
	ID              string    `json:"id"`
	URL             string    `json:"url"`
	IntervalSeconds int       `json:"interval_seconds"`
	TimeoutSeconds  int       `json:"timeout_seconds"`
	ExpectedStatus  int       `json:"expected_status"`
	Status          string    `json:"status"`
	Enabled         bool      `json:"enabled"`
	NextCheckAt     time.Time `json:"next_check_at"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	LastStatusCode  int       `json:"last_status_code,omitempty"`
	LastLatencyMS   int64     `json:"last_latency_ms,omitempty"`
	LastCheckedAt   time.Time `json:"last_checked_at,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	// ClientLanguage is the language of the notes and reports about this site.
	// It is empty until somebody chooses one.
	ClientLanguage string `json:"client_language,omitempty"`
	// ExpectedText has to be on the page. Empty means that any page is fine.
	ExpectedText string `json:"expected_text,omitempty"`
	// SlowAfterMS is the longest answer that is still fast enough. With zero
	// nobody hears about slow answers.
	SlowAfterMS int `json:"slow_after_ms"`
	// SlowSince is set while the site answers slowly.
	SlowSince            time.Time `json:"slow_since,omitzero"`
	CertificateIssuedAt  time.Time `json:"certificate_issued_at,omitzero"`
	CertificateExpiresAt time.Time `json:"certificate_expires_at,omitzero"`
	// Domain is the registered name behind the address, such as example.co.uk.
	Domain string `json:"domain,omitempty"`
	// DomainExpiresAt is unset if the registry does not tell the date.
	DomainExpiresAt time.Time `json:"domain_expires_at,omitzero"`
	DomainCheckedAt time.Time `json:"domain_checked_at,omitzero"`
	// OnlyHereSince is set while other places open the site and this program
	// does not. OnlyHereError says what happens from here.
	OnlyHereSince time.Time `json:"only_here_since,omitzero"`
	OnlyHereError string    `json:"only_here_error,omitempty"`
	// ResumeAt is set during a pause that ends by itself.
	ResumeAt time.Time `json:"resume_at,omitzero"`
	// Signal is set if this is not a site but a program that reports by itself.
	Signal *MonitorSignal `json:"signal,omitempty"`
}

type CheckRecord struct {
	ID         string    `json:"id"`
	JobID      string    `json:"job_id,omitempty"`
	MonitorID  string    `json:"monitor_id"`
	StatusCode int       `json:"status_code"`
	LatencyMS  int64     `json:"latency_ms"`
	Error      string    `json:"error,omitempty"`
	Success    bool      `json:"success"`
	CheckedAt  time.Time `json:"checked_at"`
	// Certificate is empty if the site answered without HTTPS.
	Certificate SiteCertificate `json:"-"`
	// Elsewhere tells that the answer came to other places, not to this program.
	Elsewhere bool          `json:"elsewhere,omitempty"`
	ErrorHere string        `json:"-"`
	Places    []PlaceAnswer `json:"-"`
	// FailingSince is set if the trouble is older than the check that found it.
	FailingSince time.Time `json:"-"`
}

type CheckJobRecord struct {
	ID                  string
	MonitorID           string
	Kind                string
	ScheduledFor        time.Time
	Status              string
	Attempt             int
	AvailableAt         time.Time
	PublishedAt         time.Time
	ProcessingStartedAt time.Time
	LeaseExpiresAt      time.Time
	LeaseToken          string
	PublicationToken    string
	CompletedAt         time.Time
	LastError           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type ProcessingLease struct {
	JobID      string
	MonitorID  string
	Attempt    int
	LeaseToken string
}

type PublicationClaim struct {
	JobID     string
	MonitorID string
	Attempt   int
	Token     string
}

func (job CheckJobRecord) PublicationClaim() PublicationClaim {
	return PublicationClaim{JobID: job.ID, MonitorID: job.MonitorID, Attempt: job.Attempt, Token: job.PublicationToken}
}

type ManualCheckJobReceipt struct {
	JobID        string    `json:"job_id"`
	MonitorID    string    `json:"monitor_id"`
	Kind         string    `json:"kind"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	Deduplicated bool      `json:"deduplicated"`
}

type Incident struct {
	ID             string    `json:"id"`
	MonitorID      string    `json:"monitor_id"`
	Status         string    `json:"status"`
	FailureCount   int       `json:"failure_count"`
	FirstFailureAt time.Time `json:"first_failure_at"`
	LastFailureAt  time.Time `json:"last_failure_at"`
	ResolvedAt     time.Time `json:"resolved_at,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	LastAlertedAt  time.Time `json:"last_alerted_at,omitempty"`
	AlertCount     int       `json:"alert_count"`
	// Somebody takes care of this incident, so reminders about it stop.
	AcknowledgedAt time.Time `json:"acknowledged_at,omitzero"`
	AcknowledgedBy string    `json:"acknowledged_by,omitempty"`
	// Elsewhere is how the site looked from other places during the incident.
	Elsewhere []PlaceAnswer `json:"elsewhere,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

type MonitorStats struct {
	MonitorID          string    `json:"monitor_id"`
	UptimePercent      float64   `json:"uptime_percent"`
	AverageLatencyMS   float64   `json:"average_latency_ms"`
	ChecksTotal        int       `json:"checks_total"`
	SuccessfulChecks   int       `json:"successful_checks"`
	FailedChecks       int       `json:"failed_checks"`
	LastCheckedAt      time.Time `json:"last_checked_at,omitempty"`
	LastStatusCode     int       `json:"last_status_code,omitempty"`
	ConsecutiveFailure int       `json:"consecutive_failures"`
}

type MonitorInput struct {
	URL             string `json:"url"`
	IntervalSeconds int    `json:"interval_seconds"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	ExpectedStatus  int    `json:"expected_status"`
	Enabled         *bool  `json:"enabled,omitempty"`
	ClientLanguage  string `json:"client_language,omitempty"`
	ExpectedText    string `json:"expected_text,omitempty"`
	SlowAfterMS     *int   `json:"slow_after_ms,omitempty"`
}

func (input MonitorInput) slowAfterMS() int {
	if input.SlowAfterMS == nil {
		return defaultSlowAfterMS
	}
	return *input.SlowAfterMS
}

type MonitorPatch struct {
	URL             *string `json:"url,omitempty"`
	IntervalSeconds *int    `json:"interval_seconds,omitempty"`
	TimeoutSeconds  *int    `json:"timeout_seconds,omitempty"`
	ExpectedStatus  *int    `json:"expected_status,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
	ClientLanguage  *string `json:"client_language,omitempty"`
	ExpectedText    *string `json:"expected_text,omitempty"`
	SlowAfterMS     *int    `json:"slow_after_ms,omitempty"`
	// PauseMinutes stops the checks, and they go on by themselves afterwards.
	PauseMinutes *int `json:"pause_minutes,omitempty"`
}

// longestPause is a week. Whoever needs more turns the checks off.
const longestPause = 7 * 24 * 60

// apply returns the monitor with the changes and says whether its checks now
// mean something else. Then what is known about the site no longer counts.
func (patch MonitorPatch) apply(monitor Monitor, policy *NetworkPolicy) (updated Monitor, semanticsChanged bool, err error) {
	updated = monitor
	if patch.URL != nil {
		updated.URL = *patch.URL
	}
	if patch.IntervalSeconds != nil {
		updated.IntervalSeconds = *patch.IntervalSeconds
	}
	if patch.TimeoutSeconds != nil {
		updated.TimeoutSeconds = *patch.TimeoutSeconds
	}
	if patch.ExpectedStatus != nil {
		updated.ExpectedStatus = *patch.ExpectedStatus
	}
	if patch.Enabled != nil {
		updated.Enabled, updated.ResumeAt = *patch.Enabled, time.Time{}
	}
	if patch.PauseMinutes != nil {
		if *patch.PauseMinutes < 1 || *patch.PauseMinutes > longestPause {
			return Monitor{}, false, fmt.Errorf("%w: pause_minutes must be between 1 and %d", ErrInvalidMonitor, longestPause)
		}
		if patch.Enabled != nil && *patch.Enabled {
			return Monitor{}, false, fmt.Errorf("%w: pause_minutes and enabled do not go together", ErrInvalidMonitor)
		}
		updated.Enabled, updated.ResumeAt = false, time.Now().UTC().Add(time.Duration(*patch.PauseMinutes)*time.Minute)
	}
	if monitor.Signal != nil {
		updated, err = patch.applyToSignal(updated)
		return updated, false, err
	}
	if patch.ClientLanguage != nil {
		updated.ClientLanguage = *patch.ClientLanguage
	}
	if patch.ExpectedText != nil {
		updated.ExpectedText = cleanExpectedText(*patch.ExpectedText)
	}
	if patch.SlowAfterMS != nil {
		updated.SlowAfterMS = *patch.SlowAfterMS
	}
	if err := validateMonitorInput(MonitorInput{
		URL:             updated.URL,
		IntervalSeconds: updated.IntervalSeconds,
		TimeoutSeconds:  updated.TimeoutSeconds,
		ExpectedStatus:  updated.ExpectedStatus,
		Enabled:         &updated.Enabled,
		ClientLanguage:  updated.ClientLanguage,
		ExpectedText:    updated.ExpectedText,
		SlowAfterMS:     &updated.SlowAfterMS,
	}, policy); err != nil {
		return Monitor{}, false, err
	}
	if updated.URL != monitor.URL {
		updated.CertificateIssuedAt, updated.CertificateExpiresAt = time.Time{}, time.Time{}
		updated.Domain, updated.DomainExpiresAt, updated.DomainCheckedAt = "", time.Time{}, time.Time{}
	}
	if updated.URL != monitor.URL || !updated.Enabled {
		updated.OnlyHereSince, updated.OnlyHereError = time.Time{}, ""
	}
	if updated.URL != monitor.URL || updated.SlowAfterMS != monitor.SlowAfterMS || !updated.Enabled {
		updated.SlowSince = time.Time{}
	}
	semanticsChanged = updated.URL != monitor.URL ||
		updated.TimeoutSeconds != monitor.TimeoutSeconds ||
		updated.ExpectedStatus != monitor.ExpectedStatus ||
		updated.ExpectedText != monitor.ExpectedText
	return updated, semanticsChanged, nil
}

// after returns the messages that still count once a person changed the site.
func (w sentWarnings) after(previous, updated Monitor) sentWarnings {
	if updated.URL != previous.URL {
		return sentWarnings{}
	}
	if updated.SlowSince.IsZero() && !previous.SlowSince.IsZero() {
		w.SlowSince = time.Time{}
	}
	if updated.OnlyHereSince.IsZero() && !previous.OnlyHereSince.IsZero() {
		w.OnlyHereSince = time.Time{}
	}
	return w
}

type MonitorStore struct {
	mu                    sync.RWMutex
	policy                *NetworkPolicy
	byID                  map[string]Monitor
	byURL                 map[string]string
	checks                map[string][]CheckRecord
	checkJobs             map[string]CheckJobRecord
	activeJobByMonitor    map[string]string
	terminalJobOrder      []string
	terminalJobHead       int
	incidents             map[string]Incident
	openIncidentByMonitor map[string]string
	resolvedIncidentOrder []string
	resolvedIncidentHead  int
	processedJobs         map[string]struct{}
	processedJobOrder     []string
	processedJobHead      int
	alerts                []*storedAlert
	sent                  map[string]sentWarnings
	domainLookups         map[string]time.Time // when to ask the registry again
	historyLimit          int
}

func NewMonitorStore(policy *NetworkPolicy) *MonitorStore {
	return &MonitorStore{
		policy:                policy,
		byID:                  make(map[string]Monitor),
		byURL:                 make(map[string]string),
		checks:                make(map[string][]CheckRecord),
		checkJobs:             make(map[string]CheckJobRecord),
		activeJobByMonitor:    make(map[string]string),
		terminalJobOrder:      make([]string, 0, maxRetainedCheckJobs),
		incidents:             make(map[string]Incident),
		openIncidentByMonitor: make(map[string]string),
		resolvedIncidentOrder: make([]string, 0, maxRetainedResolvedIncidents),
		processedJobs:         make(map[string]struct{}),
		processedJobOrder:     make([]string, 0, maxProcessedJobIDs),
		sent:                  make(map[string]sentWarnings),
		domainLookups:         make(map[string]time.Time),
		historyLimit:          maxChecksPerMonitor,
	}
}

func SeedMonitorStore(links []string, cfg Config, policy *NetworkPolicy) (*MonitorStore, error) {
	store := NewMonitorStore(policy)
	for _, link := range links {
		_, err := store.Create(MonitorInput{
			URL:             link,
			IntervalSeconds: int(cfg.CheckInterval.Seconds()),
			TimeoutSeconds:  int(cfg.HTTPTimeout.Seconds()),
			ExpectedStatus:  200,
		})
		if err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *MonitorStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byID)
}

func (s *MonitorStore) Create(input MonitorInput) (Monitor, error) {
	input.ExpectedText = cleanExpectedText(input.ExpectedText)
	if err := validateMonitorInput(input, s.policy); err != nil {
		return Monitor{}, err
	}

	now := time.Now().UTC()
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	status := monitorStatusActive
	if !enabled {
		status = monitorStatusDisabled
	}

	monitor := Monitor{
		ID:              newMonitorID(),
		URL:             input.URL,
		IntervalSeconds: input.IntervalSeconds,
		TimeoutSeconds:  input.TimeoutSeconds,
		ExpectedStatus:  input.ExpectedStatus,
		Status:          status,
		Enabled:         enabled,
		NextCheckAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		ClientLanguage:  input.ClientLanguage,
		ExpectedText:    input.ExpectedText,
		SlowAfterMS:     input.slowAfterMS(),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byURL[monitor.URL]; exists {
		return Monitor{}, ErrMonitorExists
	}

	s.byID[monitor.ID] = monitor
	s.byURL[monitor.URL] = monitor.ID
	return monitor, nil
}

func (s *MonitorStore) List(offset, limit int) ([]Monitor, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	monitors := make([]Monitor, 0, len(s.byID))
	for _, monitor := range s.byID {
		monitors = append(monitors, monitor)
	}
	slices.SortFunc(monitors, func(a, b Monitor) int {
		if a.CreatedAt.Equal(b.CreatedAt) {
			return compareString(a.ID, b.ID)
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		return 1
	})

	total := len(monitors)
	if offset > total {
		return []Monitor{}, total
	}
	end := min(offset+limit, total)
	return append([]Monitor(nil), monitors[offset:end]...), total
}

func (s *MonitorStore) Get(id string) (Monitor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	monitor, exists := s.byID[id]
	if !exists {
		return Monitor{}, ErrMonitorNotFound
	}
	return monitor, nil
}

func (s *MonitorStore) Update(id string, patch MonitorPatch) (Monitor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	monitor, exists := s.byID[id]
	if !exists {
		return Monitor{}, ErrMonitorNotFound
	}

	updated, checkSemanticsChanged, err := patch.apply(monitor, s.policy)
	if err != nil {
		return Monitor{}, err
	}
	intervalChanged := updated.IntervalSeconds != monitor.IntervalSeconds
	enabledChanged := updated.Enabled != monitor.Enabled

	if existingID, exists := s.byURL[updated.URL]; exists && existingID != id {
		return Monitor{}, ErrMonitorExists
	}
	if updated.URL != monitor.URL {
		delete(s.byURL, monitor.URL)
		s.byURL[updated.URL] = id
	}

	now := time.Now().UTC()
	updated.UpdatedAt = now
	if updated.Enabled {
		updated.Status = monitorStatusActive
		if enabledChanged {
			updated.resumed(now)
		}
		switch {
		case checkSemanticsChanged || (enabledChanged && !monitor.Enabled):
			updated.NextCheckAt = now
		case intervalChanged:
			updated.NextCheckAt = nextCheckAfterIntervalChange(monitor.LastCheckedAt, now, updated.IntervalSeconds)
		case updated.NextCheckAt.IsZero() || updated.NextCheckAt.Before(now):
			updated.NextCheckAt = now
		}
	} else {
		updated.Status = monitorStatusDisabled
		s.finishActiveJobLocked(id, checkJobStatusDead, "monitor disabled", now)
		s.resolveOpenIncidentLocked(id, now)
	}
	if checkSemanticsChanged {
		updated.LastStatusCode = 0
		updated.LastLatencyMS = 0
		updated.LastCheckedAt = time.Time{}
		updated.LastError = ""
		s.resolveOpenIncidentLocked(id, now)
		if updated.Enabled {
			s.finishActiveJobLocked(id, checkJobStatusDead, "monitor configuration changed", now)
		}
	}

	s.byID[id] = updated
	s.sent[id] = s.sent[id].after(monitor, updated)
	if updated.URL != monitor.URL {
		delete(s.domainLookups, id)
	}
	return updated, nil
}

func nextCheckAfterIntervalChange(lastCheckedAt, now time.Time, intervalSeconds int) time.Time {
	now = now.UTC()
	if lastCheckedAt.IsZero() {
		return now
	}
	nextCheckAt := lastCheckedAt.UTC().Add(time.Duration(intervalSeconds) * time.Second)
	if !nextCheckAt.After(now) {
		return now
	}
	return nextCheckAt
}

func (s *MonitorStore) resolveOpenIncidentLocked(monitorID string, now time.Time) {
	incidentID, exists := s.openIncidentByMonitor[monitorID]
	if !exists {
		return
	}
	incident, exists := s.incidents[incidentID]
	if !exists {
		delete(s.openIncidentByMonitor, monitorID)
		return
	}
	incident.Status = incidentStatusResolved
	incident.ResolvedAt = now.UTC()
	incident.UpdatedAt = now.UTC()
	s.incidents[incidentID] = incident
	delete(s.openIncidentByMonitor, monitorID)
	s.rememberResolvedIncidentLocked(incidentID)
}

func (s *MonitorStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	monitor, exists := s.byID[id]
	if !exists {
		return ErrMonitorNotFound
	}
	delete(s.byID, id)
	delete(s.byURL, monitor.URL)
	delete(s.checks, id)
	delete(s.sent, id)
	delete(s.domainLookups, id)
	if jobID, exists := s.activeJobByMonitor[id]; exists {
		delete(s.checkJobs, jobID)
		delete(s.activeJobByMonitor, id)
	}
	for jobID, job := range s.checkJobs {
		if job.MonitorID == id {
			delete(s.checkJobs, jobID)
		}
	}
	delete(s.openIncidentByMonitor, id)
	for incidentID, incident := range s.incidents {
		if incident.MonitorID == id {
			delete(s.incidents, incidentID)
		}
	}
	s.alerts = slices.DeleteFunc(s.alerts, func(alert *storedAlert) bool { return alert.MonitorID == id })
	return nil
}

func (s *MonitorStore) ClaimDueJobs(limit int, now time.Time, leaseTimeout time.Duration) []CheckJobRecord {
	return s.ClaimDueJobsWithMaxAttempts(limit, now, leaseTimeout, defaultMaxJobAttempts)
}

func (s *MonitorStore) ClaimDueJobsWithMaxAttempts(limit int, now time.Time, leaseTimeout time.Duration, maxAttempts int) []CheckJobRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	now = now.UTC()
	if limit <= 0 {
		return nil
	}
	if leaseTimeout <= 0 {
		leaseTimeout = time.Minute
	}
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxJobAttempts
	}

	for id, monitor := range s.byID {
		if !monitor.Enabled && !monitor.ResumeAt.IsZero() && !monitor.ResumeAt.After(now) {
			monitor.Enabled, monitor.Status, monitor.ResumeAt = true, monitorStatusActive, time.Time{}
			monitor.NextCheckAt, monitor.UpdatedAt = now, now
			monitor.resumed(now)
			s.byID[id] = monitor
		}
	}

	for jobID, job := range s.checkJobs {
		processingExpired := job.Status == checkJobStatusProcessing &&
			!job.LeaseExpiresAt.IsZero() && !job.LeaseExpiresAt.After(now)
		failedExhausted := job.Status == checkJobStatusFailed &&
			!job.AvailableAt.After(now) && job.Attempt >= maxAttempts
		if !processingExpired && !failedExhausted {
			continue
		}
		if job.Attempt >= maxAttempts {
			recoveryError := "maximum processing attempts reached"
			if processingExpired {
				recoveryError = "processing lease expired"
			}
			s.finishExhaustedJobLocked(jobID, job, recoveryError, now)
			continue
		}
		job.Status = checkJobStatusFailed
		job.AvailableAt = now
		job.ProcessingStartedAt = time.Time{}
		job.LeaseExpiresAt = time.Time{}
		job.LeaseToken = ""
		job.LastError = "processing lease expired"
		job.UpdatedAt = now
		s.checkJobs[jobID] = job
	}

	candidates := make([]CheckJobRecord, 0, len(s.checkJobs))
	for _, job := range s.checkJobs {
		if job.Status != checkJobStatusScheduled && job.Status != checkJobStatusFailed {
			continue
		}
		if job.Attempt >= maxAttempts {
			continue
		}
		if job.AvailableAt.After(now) {
			continue
		}
		if !job.LeaseExpiresAt.IsZero() && job.LeaseExpiresAt.After(now) {
			continue
		}
		candidates = append(candidates, job)
	}
	slices.SortFunc(candidates, func(left, right CheckJobRecord) int {
		if order := left.AvailableAt.Compare(right.AvailableAt); order != 0 {
			return order
		}
		if order := left.ScheduledFor.Compare(right.ScheduledFor); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})

	claimed := make([]CheckJobRecord, 0, limit)
	for _, job := range candidates {
		if len(claimed) >= limit {
			break
		}
		job.Status = checkJobStatusScheduled
		job.LeaseExpiresAt = now.Add(leaseTimeout)
		job.PublicationToken = newID("publish")
		job.UpdatedAt = now
		s.checkJobs[job.ID] = job
		claimed = append(claimed, job)
	}
	if len(claimed) >= limit {
		return claimed
	}

	monitors := make([]Monitor, 0, len(s.byID))
	for _, monitor := range s.byID {
		monitors = append(monitors, monitor)
	}
	slices.SortFunc(monitors, func(left, right Monitor) int {
		if order := left.NextCheckAt.Compare(right.NextCheckAt); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})

	for _, monitor := range monitors {
		if len(claimed) >= limit {
			break
		}
		if !monitor.Enabled || monitor.NextCheckAt.After(now) {
			continue
		}
		if _, exists := s.activeJobByMonitor[monitor.ID]; exists {
			continue
		}

		job := CheckJobRecord{
			ID:               NewCheckJobID(monitor.ID, monitor.NextCheckAt),
			MonitorID:        monitor.ID,
			Kind:             checkJobKindScheduled,
			ScheduledFor:     monitor.NextCheckAt.UTC(),
			Status:           checkJobStatusScheduled,
			AvailableAt:      now,
			LeaseExpiresAt:   now.Add(leaseTimeout),
			PublicationToken: newID("publish"),
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		s.checkJobs[job.ID] = job
		s.activeJobByMonitor[monitor.ID] = job.ID
		claimed = append(claimed, job)
	}
	return claimed
}

func (s *MonitorStore) finishExhaustedJobLocked(jobID string, job CheckJobRecord, recoveryError string, now time.Time) {
	job.Status = checkJobStatusDead
	job.CompletedAt = now
	job.ProcessingStartedAt = time.Time{}
	job.LeaseExpiresAt = time.Time{}
	job.LeaseToken = ""
	job.LastError = recoveryError + "; maximum attempts reached"
	job.UpdatedAt = now
	s.checkJobs[jobID] = job
	if s.activeJobByMonitor[job.MonitorID] == jobID {
		delete(s.activeJobByMonitor, job.MonitorID)
	}
	s.rememberTerminalJobLocked(jobID)

	if job.Kind != checkJobKindScheduled {
		return
	}
	monitor, exists := s.byID[job.MonitorID]
	if !exists {
		return
	}
	monitor.NextCheckAt = now.Add(time.Duration(monitor.IntervalSeconds) * time.Second)
	monitor.UpdatedAt = now
	s.byID[job.MonitorID] = monitor
}

func (s *MonitorStore) CreateManualJob(id string, now time.Time) (CheckJobRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.byID[id]; !exists {
		return CheckJobRecord{}, false, ErrMonitorNotFound
	}
	if jobID, exists := s.activeJobByMonitor[id]; exists {
		job, jobExists := s.checkJobs[jobID]
		if jobExists {
			return job, false, nil
		}
		delete(s.activeJobByMonitor, id)
	}

	now = now.UTC()
	job := CheckJobRecord{
		ID:           newID("job"),
		MonitorID:    id,
		Kind:         checkJobKindManual,
		ScheduledFor: now,
		Status:       checkJobStatusScheduled,
		AvailableAt:  now,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.checkJobs[job.ID] = job
	s.activeJobByMonitor[id] = job.ID
	return job, true, nil
}

func (s *MonitorStore) MarkJobPublished(claim PublicationClaim, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	job, err := s.publicationJobLocked(claim)
	if err != nil {
		return err
	}
	if job.Status != checkJobStatusScheduled {
		return nil
	}
	now = now.UTC()
	if job.Attempt != claim.Attempt || job.LeaseExpiresAt.IsZero() || !job.LeaseExpiresAt.After(now) {
		return ErrStaleJob
	}
	job.Status = checkJobStatusQueued
	job.PublishedAt = now
	job.LeaseExpiresAt = time.Time{}
	job.UpdatedAt = now
	s.checkJobs[claim.JobID] = job
	return nil
}

func (s *MonitorStore) ReleaseJobPublish(claim PublicationClaim, lastError string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	job, err := s.publicationJobLocked(claim)
	if err != nil {
		return err
	}
	if job.Status != checkJobStatusScheduled {
		return nil
	}
	if job.Attempt != claim.Attempt || job.LeaseExpiresAt.IsZero() || !job.LeaseExpiresAt.After(now) {
		return ErrStaleJob
	}
	job.LeaseExpiresAt = time.Time{}
	job.PublicationToken = ""
	job.LastError = lastError
	job.UpdatedAt = now.UTC()
	s.checkJobs[claim.JobID] = job
	return nil
}

func (s *MonitorStore) publicationJobLocked(claim PublicationClaim) (CheckJobRecord, error) {
	if _, exists := s.byID[claim.MonitorID]; !exists {
		return CheckJobRecord{}, ErrMonitorNotFound
	}
	job, exists := s.checkJobs[claim.JobID]
	if !exists || job.MonitorID != claim.MonitorID || claim.Token == "" || job.PublicationToken != claim.Token {
		return CheckJobRecord{}, ErrStaleJob
	}
	return job, nil
}

func (s *MonitorStore) RecoverQueuedJobsAfterTopologyLoss(now time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	now = now.UTC()
	var recovered int64
	for jobID, job := range s.checkJobs {
		if job.Status != checkJobStatusScheduled && job.Status != checkJobStatusQueued {
			continue
		}
		job.Status = checkJobStatusFailed
		job.AvailableAt = now
		job.PublishedAt = time.Time{}
		job.ProcessingStartedAt = time.Time{}
		job.LeaseExpiresAt = time.Time{}
		job.LeaseToken = ""
		job.PublicationToken = ""
		job.LastError = "rabbitmq queue topology was lost"
		job.UpdatedAt = now
		s.checkJobs[jobID] = job
		recovered++
	}
	return recovered
}

func (s *MonitorStore) MarkJobProcessing(id, jobID string, attempt int, now time.Time, leaseTimeout time.Duration) (ProcessingLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	job, err := s.activeJobLocked(id, jobID)
	if err != nil {
		return ProcessingLease{}, err
	}
	now = now.UTC()
	switch job.Status {
	case checkJobStatusScheduled, checkJobStatusQueued:
		if attempt <= job.Attempt {
			return ProcessingLease{}, ErrStaleJob
		}
	case checkJobStatusProcessing:
		// Only the scheduler can recover an expired processing attempt.
		return ProcessingLease{}, ErrJobAlreadyProcessing
	default:
		return ProcessingLease{}, ErrStaleJob
	}
	if leaseTimeout <= 0 {
		leaseTimeout = time.Minute
	}
	job.Status = checkJobStatusProcessing
	job.Attempt = max(job.Attempt, max(attempt, 1))
	job.ProcessingStartedAt = now
	job.LeaseExpiresAt = now.Add(leaseTimeout)
	job.LeaseToken = newID("lease")
	job.UpdatedAt = now
	s.checkJobs[jobID] = job
	return ProcessingLease{JobID: jobID, MonitorID: id, Attempt: job.Attempt, LeaseToken: job.LeaseToken}, nil
}

func (s *MonitorStore) MarkJobFailed(lease ProcessingLease, lastError string, now, retryAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	job, err := s.activeJobLocked(lease.MonitorID, lease.JobID)
	if err != nil {
		return err
	}
	if !jobOwnsLease(job, lease, now) || !job.LeaseExpiresAt.After(time.Now()) {
		return ErrStaleJob
	}
	retryAt = retryAt.UTC()
	now = now.UTC()
	job.Status = checkJobStatusFailed
	job.AvailableAt = retryAt
	job.ProcessingStartedAt = time.Time{}
	job.LeaseExpiresAt = time.Time{}
	job.LeaseToken = ""
	job.LastError = lastError
	job.UpdatedAt = now
	s.checkJobs[lease.JobID] = job
	return nil
}

func (s *MonitorStore) MarkJobDead(lease ProcessingLease, lastError string, now, nextCheckAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	monitor, exists := s.byID[lease.MonitorID]
	if !exists {
		return ErrMonitorNotFound
	}

	job, err := s.activeJobLocked(lease.MonitorID, lease.JobID)
	if err != nil {
		return err
	}
	if !jobOwnsLease(job, lease, now) || !job.LeaseExpiresAt.After(time.Now()) {
		return ErrStaleJob
	}

	now = now.UTC()
	job.Status = checkJobStatusDead
	job.CompletedAt = now
	job.ProcessingStartedAt = time.Time{}
	job.LeaseExpiresAt = time.Time{}
	job.LeaseToken = ""
	job.LastError = lastError
	job.UpdatedAt = now
	s.checkJobs[lease.JobID] = job
	delete(s.activeJobByMonitor, lease.MonitorID)
	s.rememberTerminalJobLocked(lease.JobID)
	if job.Kind == checkJobKindScheduled {
		monitor.NextCheckAt = nextCheckAt.UTC()
		monitor.UpdatedAt = now
		s.byID[lease.MonitorID] = monitor
	}
	return nil
}

func jobOwnsLease(job CheckJobRecord, lease ProcessingLease, now time.Time) bool {
	return job.Status == checkJobStatusProcessing &&
		job.LeaseExpiresAt.After(now) &&
		job.ID == lease.JobID &&
		job.MonitorID == lease.MonitorID &&
		job.Attempt == lease.Attempt &&
		job.LeaseToken != "" &&
		job.LeaseToken == lease.LeaseToken
}

func (s *MonitorStore) CheckJob(jobID string) (CheckJobRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	job, exists := s.checkJobs[jobID]
	if !exists {
		return CheckJobRecord{}, ErrStaleJob
	}
	return job, nil
}

func (s *MonitorStore) activeJobLocked(monitorID, jobID string) (CheckJobRecord, error) {
	if _, exists := s.byID[monitorID]; !exists {
		return CheckJobRecord{}, ErrMonitorNotFound
	}
	activeJobID, exists := s.activeJobByMonitor[monitorID]
	if !exists || activeJobID != jobID {
		return CheckJobRecord{}, ErrStaleJob
	}
	job, exists := s.checkJobs[jobID]
	if !exists || job.MonitorID != monitorID {
		return CheckJobRecord{}, ErrStaleJob
	}
	return job, nil
}

func (s *MonitorStore) finishActiveJobLocked(monitorID, status, lastError string, now time.Time) {
	jobID, exists := s.activeJobByMonitor[monitorID]
	if !exists {
		return
	}
	job, exists := s.checkJobs[jobID]
	if !exists {
		delete(s.activeJobByMonitor, monitorID)
		return
	}
	now = now.UTC()
	job.Status = status
	job.LastError = lastError
	job.ProcessingStartedAt = time.Time{}
	job.LeaseExpiresAt = time.Time{}
	job.LeaseToken = ""
	job.UpdatedAt = now
	if status == checkJobStatusCompleted || status == checkJobStatusDead {
		job.CompletedAt = now
		delete(s.activeJobByMonitor, monitorID)
		s.checkJobs[jobID] = job
		s.rememberTerminalJobLocked(jobID)
		return
	} else {
		job.AvailableAt = now
	}
	s.checkJobs[jobID] = job
}

func (s *MonitorStore) AddCheck(record CheckRecord, lease ProcessingLease) (Monitor, error) {
	return s.AddCheckWithAlerts(record, lease, AlertPolicy{})
}

func (s *MonitorStore) AddCheckWithAlerts(record CheckRecord, lease ProcessingLease, alertPolicy AlertPolicy) (Monitor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	monitor, exists := s.byID[record.MonitorID]
	if !exists {
		return Monitor{}, ErrMonitorNotFound
	}
	if record.JobID == "" {
		return Monitor{}, ErrJobIDRequired
	}
	job, exists := s.checkJobs[record.JobID]
	if !exists || job.MonitorID != record.MonitorID {
		return Monitor{}, ErrStaleJob
	}
	if job.Status == checkJobStatusCompleted {
		return monitor, ErrDuplicateJob
	}
	now := time.Now().UTC()
	if !jobOwnsLease(job, lease, now) {
		return Monitor{}, ErrStaleJob
	}
	if _, exists := s.processedJobs[record.JobID]; exists {
		return monitor, ErrDuplicateJob
	}
	s.rememberProcessedJobLocked(record.JobID)

	job.Status = checkJobStatusCompleted
	job.CompletedAt = now
	job.ProcessingStartedAt = time.Time{}
	job.LeaseExpiresAt = time.Time{}
	job.LeaseToken = ""
	job.LastError = ""
	job.UpdatedAt = now
	s.checkJobs[record.JobID] = job
	delete(s.activeJobByMonitor, record.MonitorID)
	s.rememberTerminalJobLocked(record.JobID)
	monitor.LastStatusCode = record.StatusCode
	monitor.LastLatencyMS = record.LatencyMS
	monitor.LastCheckedAt = now
	monitor.LastError = record.Error
	monitor.learn(record)
	if job.Kind == checkJobKindScheduled {
		monitor.NextCheckAt = now.Add(time.Duration(monitor.IntervalSeconds) * time.Second)
	}
	monitor.UpdatedAt = now
	s.byID[record.MonitorID] = monitor

	records := append(s.checks[record.MonitorID], record)
	if len(records) > s.historyLimit {
		records = records[len(records)-s.historyLimit:]
	}
	s.checks[record.MonitorID] = records
	if incident, changed := s.updateIncident(record, now); changed {
		s.alertAboutIncidentLocked(incident, record, monitor.URL, alertPolicy, now)
	}
	return s.watchSiteLocked(monitor, record, alertPolicy, now), nil
}

func (s *MonitorStore) rememberProcessedJobLocked(jobID string) {
	if _, exists := s.processedJobs[jobID]; exists {
		return
	}
	s.processedJobs[jobID] = struct{}{}
	s.processedJobOrder = append(s.processedJobOrder, jobID)

	for len(s.processedJobs) > maxProcessedJobIDs {
		oldest := s.processedJobOrder[s.processedJobHead]
		delete(s.processedJobs, oldest)
		s.processedJobHead++
	}
	if s.processedJobHead > maxProcessedJobIDs && s.processedJobHead*2 >= len(s.processedJobOrder) {
		s.processedJobOrder = append([]string(nil), s.processedJobOrder[s.processedJobHead:]...)
		s.processedJobHead = 0
	}
}

func (s *MonitorStore) rememberTerminalJobLocked(jobID string) {
	s.terminalJobOrder = append(s.terminalJobOrder, jobID)
	for len(s.terminalJobOrder)-s.terminalJobHead > maxRetainedCheckJobs {
		oldest := s.terminalJobOrder[s.terminalJobHead]
		s.terminalJobHead++
		job, exists := s.checkJobs[oldest]
		if exists && (job.Status == checkJobStatusCompleted || job.Status == checkJobStatusDead) {
			delete(s.checkJobs, oldest)
		}
	}
	if s.terminalJobHead > maxRetainedCheckJobs && s.terminalJobHead*2 >= len(s.terminalJobOrder) {
		s.terminalJobOrder = append([]string(nil), s.terminalJobOrder[s.terminalJobHead:]...)
		s.terminalJobHead = 0
	}
}

// updateIncident returns the incident that the check opened, continued, or closed.
func (s *MonitorStore) updateIncident(record CheckRecord, now time.Time) (Incident, bool) {
	if record.Success {
		incidentID, exists := s.openIncidentByMonitor[record.MonitorID]
		if !exists {
			return Incident{}, false
		}
		incident := s.incidents[incidentID]
		incident.Status = incidentStatusResolved
		incident.ResolvedAt = record.CheckedAt
		incident.UpdatedAt = now
		s.incidents[incidentID] = incident
		delete(s.openIncidentByMonitor, record.MonitorID)
		s.rememberResolvedIncidentLocked(incidentID)
		return incident, true
	}

	lastError := record.Error
	if lastError == "" {
		lastError = fmt.Sprintf("unexpected status code %d", record.StatusCode)
	}

	if incidentID, exists := s.openIncidentByMonitor[record.MonitorID]; exists {
		incident := s.incidents[incidentID]
		incident.FailureCount++
		incident.LastFailureAt = record.CheckedAt
		incident.LastError = lastError
		if record.Places != nil {
			incident.Elsewhere = record.Places
		}
		incident.UpdatedAt = now
		s.incidents[incidentID] = incident
		return incident, true
	}

	incident := Incident{
		ID:             newID("inc"),
		MonitorID:      record.MonitorID,
		Status:         incidentStatusOpen,
		FailureCount:   1,
		FirstFailureAt: record.CheckedAt,
		LastFailureAt:  record.CheckedAt,
		LastError:      lastError,
		Elsewhere:      record.Places,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if !record.FailingSince.IsZero() {
		incident.FirstFailureAt = record.FailingSince.UTC()
	}
	s.incidents[incident.ID] = incident
	s.openIncidentByMonitor[record.MonitorID] = incident.ID
	return incident, true
}

func (s *MonitorStore) rememberResolvedIncidentLocked(incidentID string) {
	s.resolvedIncidentOrder = append(s.resolvedIncidentOrder, incidentID)
	for len(s.resolvedIncidentOrder)-s.resolvedIncidentHead > maxRetainedResolvedIncidents {
		oldest := s.resolvedIncidentOrder[s.resolvedIncidentHead]
		s.resolvedIncidentHead++
		incident, exists := s.incidents[oldest]
		if exists && incident.Status == incidentStatusResolved {
			delete(s.incidents, oldest)
		}
	}
	if s.resolvedIncidentHead > maxRetainedResolvedIncidents && s.resolvedIncidentHead*2 >= len(s.resolvedIncidentOrder) {
		s.resolvedIncidentOrder = append([]string(nil), s.resolvedIncidentOrder[s.resolvedIncidentHead:]...)
		s.resolvedIncidentHead = 0
	}
}

func (s *MonitorStore) ListChecks(id string, offset, limit int) ([]CheckRecord, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, exists := s.byID[id]; !exists {
		return nil, 0, ErrMonitorNotFound
	}
	records := append([]CheckRecord(nil), s.checks[id]...)
	slices.SortFunc(records, func(a, b CheckRecord) int {
		if a.CheckedAt.Equal(b.CheckedAt) {
			return compareString(a.ID, b.ID)
		}
		if a.CheckedAt.After(b.CheckedAt) {
			return -1
		}
		return 1
	})

	total := len(records)
	if offset > total {
		return []CheckRecord{}, total, nil
	}
	end := min(offset+limit, total)
	return records[offset:end], total, nil
}

func (s *MonitorStore) ListIncidents(status string, offset, limit int) ([]Incident, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	incidents := make([]Incident, 0, len(s.incidents))
	for _, incident := range s.incidents {
		if status != "" && incident.Status != status {
			continue
		}
		incidents = append(incidents, incident)
	}
	slices.SortFunc(incidents, func(a, b Incident) int {
		if a.CreatedAt.Equal(b.CreatedAt) {
			return compareString(a.ID, b.ID)
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 1
	})

	total := len(incidents)
	if offset > total {
		return []Incident{}, total
	}
	end := min(offset+limit, total)
	return append([]Incident(nil), incidents[offset:end]...), total
}

func (s *MonitorStore) Stats(id string) (MonitorStats, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	monitor, exists := s.byID[id]
	if !exists {
		return MonitorStats{}, ErrMonitorNotFound
	}

	records := s.checks[id]
	stats := MonitorStats{
		MonitorID:      id,
		ChecksTotal:    len(records),
		LastCheckedAt:  monitor.LastCheckedAt,
		LastStatusCode: monitor.LastStatusCode,
	}
	if len(records) == 0 {
		return stats, nil
	}

	var latencyTotal int64
	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		if record.Success {
			stats.SuccessfulChecks++
		} else {
			stats.FailedChecks++
		}
		latencyTotal += record.LatencyMS
	}
	if incidentID, exists := s.openIncidentByMonitor[id]; exists {
		stats.ConsecutiveFailure = s.incidents[incidentID].FailureCount
	}
	stats.UptimePercent = float64(stats.SuccessfulChecks) / float64(len(records)) * 100
	stats.AverageLatencyMS = float64(latencyTotal) / float64(len(records))
	return stats, nil
}

func validateMonitorInput(input MonitorInput, policy *NetworkPolicy) error {
	if input.URL == "" {
		return fmt.Errorf("%w: url is required", ErrInvalidMonitor)
	}
	if utf8.RuneCountInString(input.URL) > maxMonitorURLLength {
		return fmt.Errorf("%w: url must not exceed %d characters", ErrInvalidMonitor, maxMonitorURLLength)
	}
	if _, err := url.ParseRequestURI(input.URL); err != nil {
		return fmt.Errorf("%w: url is invalid", ErrInvalidMonitor)
	}
	if err := policy.ValidateURL(input.URL); err != nil {
		return fmt.Errorf("%w: url is not allowed: %v", ErrInvalidMonitor, err)
	}
	if input.IntervalSeconds < 30 || input.IntervalSeconds > 86400 {
		return fmt.Errorf("%w: interval_seconds must be between 30 and 86400", ErrInvalidMonitor)
	}
	if input.TimeoutSeconds < minMonitorTimeoutSeconds || input.TimeoutSeconds > maxMonitorTimeoutSeconds {
		return fmt.Errorf("%w: timeout_seconds must be between 1 and 60", ErrInvalidMonitor)
	}
	if input.ExpectedStatus < 100 || input.ExpectedStatus > 599 {
		return fmt.Errorf("%w: expected_status must be between 100 and 599", ErrInvalidMonitor)
	}
	if input.ClientLanguage != "" && languageOf(input.ClientLanguage) == nil {
		return fmt.Errorf("%w: client_language is not supported", ErrInvalidMonitor)
	}
	if limit := input.slowAfterMS(); limit != 0 && (limit < minSlowAfterMS || limit > maxSlowAfterMS) {
		return fmt.Errorf("%w: slow_after_ms must be between %d and %d, or 0 to turn the warning off", ErrInvalidMonitor, minSlowAfterMS, maxSlowAfterMS)
	}
	return validateExpectedText(input.ExpectedText)
}

func newMonitorID() string {
	return newID("mon")
}

func newID(prefix string) string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(bytes[:])
}

func compareString(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
