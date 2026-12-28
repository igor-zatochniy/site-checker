package sitechecker

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"
)

type MonitorService struct {
	repo        MonitorRepository
	checker     *Checker
	metrics     *Metrics
	alertPolicy atomic.Pointer[AlertPolicy]
	connection  *InternetConnection
	opinion     *SecondOpinion
	absences    *AbsenceLog
	clients     *Clients
	reports     *Reports
	bot         *BotSettings
	logger      *slog.Logger
}

func NewMonitorService(repo MonitorRepository, checker *Checker, metrics *Metrics, alertPolicy AlertPolicy, logger *slog.Logger) *MonitorService {
	service := &MonitorService{
		repo:    repo,
		checker: checker,
		metrics: metrics,
		logger:  logger,
	}
	service.SetAlertPolicy(alertPolicy)
	return service
}

// SetAlertPolicy applies to the checks that finish after the call.
func (s *MonitorService) SetAlertPolicy(policy AlertPolicy) {
	s.alertPolicy.Store(&policy)
}

// WatchConnection makes the service ignore failed checks while this computer
// itself has no internet. Call it before the workers start.
func (s *MonitorService) WatchConnection(connection *InternetConnection) {
	s.connection = connection
}

// AskOtherPlaces makes the service ask other countries about a site before it
// counts as down. Call it before the workers start.
func (s *MonitorService) AskOtherPlaces(opinion *SecondOpinion) {
	s.opinion = opinion
}

// Offline reports whether the last failed check was caused by this computer.
func (s *MonitorService) Offline() bool {
	return s.connection != nil && s.connection.Offline()
}

func (s *MonitorService) Count(ctx context.Context) (int, error) {
	return s.repo.Count(ctx)
}

func (s *MonitorService) Create(ctx context.Context, input MonitorInput) (Monitor, error) {
	monitor, err := s.repo.Create(ctx, input)
	if err != nil {
		return Monitor{}, err
	}
	s.metrics.AdjustTotalLinks(1)
	return monitor, nil
}

func (s *MonitorService) List(ctx context.Context, offset, limit int) ([]Monitor, int, error) {
	return s.repo.List(ctx, offset, limit)
}

func (s *MonitorService) Get(ctx context.Context, id string) (Monitor, error) {
	return s.repo.Get(ctx, id)
}

func (s *MonitorService) Update(ctx context.Context, id string, patch MonitorPatch) (Monitor, error) {
	monitor, err := s.update(ctx, id, patch)
	if err == nil && patch.ClientLanguage != nil && s.clients != nil {
		if err := s.clients.Speak(ctx, id, monitor.ClientLanguage); err != nil {
			s.logger.Error("The client keeps the language from before", "error", err)
		}
	}
	return monitor, err
}

func (s *MonitorService) update(ctx context.Context, id string, patch MonitorPatch) (Monitor, error) {
	monitor, err := s.repo.Update(ctx, id, patch)
	if err != nil {
		return Monitor{}, err
	}
	if patch.URL != nil || patch.TimeoutSeconds != nil || patch.ExpectedStatus != nil || patch.ExpectedText != nil ||
		(patch.Enabled != nil && !*patch.Enabled) {
		s.metrics.RemoveMonitor(id)
	}
	return monitor, nil
}

func (s *MonitorService) Delete(ctx context.Context, id string) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.metrics.AdjustTotalLinks(-1)
	s.metrics.RemoveMonitor(id)
	return nil
}

func (s *MonitorService) ListChecks(ctx context.Context, id string, offset, limit int) ([]CheckRecord, int, error) {
	return s.repo.ListChecks(ctx, id, offset, limit)
}

func (s *MonitorService) Stats(ctx context.Context, id string) (MonitorStats, error) {
	return s.repo.Stats(ctx, id)
}

func (s *MonitorService) ListIncidents(ctx context.Context, status string, offset, limit int) ([]Incident, int, error) {
	return s.repo.ListIncidents(ctx, status, offset, limit)
}

func (s *MonitorService) ClaimDueJobs(ctx context.Context, limit int, leaseTimeout time.Duration, maxAttempts int) ([]CheckJobRecord, error) {
	return s.repo.ClaimDueJobs(ctx, limit, leaseTimeout, maxAttempts)
}

func (s *MonitorService) QueueManualCheck(ctx context.Context, id string) (ManualCheckJobReceipt, error) {
	job, created, err := s.repo.CreateManualJob(ctx, id)
	if err != nil {
		return ManualCheckJobReceipt{}, err
	}
	return ManualCheckJobReceipt{
		JobID:        job.ID,
		MonitorID:    job.MonitorID,
		Kind:         job.Kind,
		Status:       job.Status,
		CreatedAt:    job.CreatedAt,
		Deduplicated: !created,
	}, nil
}

func (s *MonitorService) MarkJobPublished(ctx context.Context, claim PublicationClaim) error {
	return s.repo.MarkJobPublished(ctx, claim)
}

func (s *MonitorService) ReleaseJobPublish(ctx context.Context, claim PublicationClaim, lastError string) error {
	return s.repo.ReleaseJobPublish(ctx, claim, lastError)
}

func (s *MonitorService) RecoverQueuedJobsAfterTopologyLoss(ctx context.Context) (int64, error) {
	repo, ok := s.repo.(QueuedJobRecoveryRepository)
	if !ok {
		return 0, errors.New("configured repository does not support queued job recovery")
	}
	return repo.RecoverQueuedJobsAfterTopologyLoss(ctx)
}

func (s *MonitorService) MarkProcessing(ctx context.Context, id, jobID string, attempt int, leaseTimeout time.Duration) (ProcessingLease, error) {
	return s.repo.MarkJobProcessing(ctx, id, jobID, attempt, leaseTimeout)
}

func (s *MonitorService) MarkJobFailed(ctx context.Context, lease ProcessingLease, lastError string, retryDelay time.Duration) error {
	return s.repo.MarkJobFailed(ctx, lease, lastError, retryDelay)
}

func (s *MonitorService) FailProcessing(ctx context.Context, lease ProcessingLease, lastError string) error {
	return s.repo.MarkJobDead(ctx, lease, lastError)
}

// check opens the site, or looks whether the signals still come. The second
// value is false if there is no result at all.
func (s *MonitorService) check(ctx context.Context, monitor Monitor) (CheckResult, bool) {
	if monitor.Signal != nil {
		return s.lookAtSignal(monitor, time.Now().UTC())
	}
	return s.checker.CheckMonitor(ctx, monitor), true
}

func (s *MonitorService) StoreCheckResult(ctx context.Context, record CheckRecord, result CheckResult, lease ProcessingLease) error {
	monitor, err := s.repo.AddCheck(ctx, record, lease, *s.alertPolicy.Load())
	if err != nil {
		if errors.Is(err, ErrDuplicateJob) {
			return nil
		}
		return err
	}

	s.metrics.RecordResult(result, monitor.LastCheckedAt)
	return nil
}

func (s *MonitorService) updateTotalLinks(ctx context.Context) {
	total, err := s.repo.Count(ctx)
	if err != nil {
		s.logger.Warn("Failed to update total monitor metric", "error", err)
		return
	}
	s.metrics.SetTotalLinks(total)
}
