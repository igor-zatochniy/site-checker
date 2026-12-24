package sitechecker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunApplicationRedactsRabbitMQConfigurationErrors(t *testing.T) {
	for _, secret := range []string{"SYNTHETIC_RABBITMQ_PASSWORD", strings.Repeat("7", 32)} {
		t.Run(secret, func(t *testing.T) {
			cleanConfigEnv(t)
			t.Setenv("QUEUE_TYPE", "rabbitmq")
			rawURL := "amqp://site_checker:" + secret + "/rabbitmq"
			t.Setenv("RABBITMQ_URL", rawURL)
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			err := runApplication(t.Context(), "test", "test", "test", logger)
			if !errors.Is(err, errInvalidRabbitMQURL) {
				t.Fatal("startup did not fail with the neutral RabbitMQ configuration error")
			}
			logger.Error("Site Checker stopped with an error", "error", err)
			if strings.Contains(err.Error(), secret) || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), rawURL) {
				t.Fatal("startup error or JSON log exposed synthetic credentials")
			}
		})
	}
}

type stoppedConsumerQueue struct {
	deliveries chan QueueDelivery
	errs       chan error
	err        error
}

func newStoppedConsumerQueue(err error) *stoppedConsumerQueue {
	return &stoppedConsumerQueue{
		deliveries: make(chan QueueDelivery),
		errs:       make(chan error),
		err:        err,
	}
}

func (q *stoppedConsumerQueue) Ping(context.Context) error {
	return nil
}

func (q *stoppedConsumerQueue) Publish(context.Context, CheckJobMessage) error {
	return nil
}

func (q *stoppedConsumerQueue) Consume(context.Context) (<-chan QueueDelivery, <-chan error, error) {
	go func() {
		q.errs <- q.err
		close(q.deliveries)
	}()
	return q.deliveries, q.errs, nil
}

func (q *stoppedConsumerQueue) Close() error {
	return nil
}

func TestRunQueueWorkersReturnsErrorWhenConsumerStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	queueErr := errors.New("rabbitmq channel closed")
	queue := newStoppedConsumerQueue(queueErr)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	err := RunQueueWorkers(ctx, nil, queue, 2, time.Minute, logger)
	if err == nil {
		t.Fatal("expected worker lifecycle error")
	}
	if !errors.Is(err, queueErr) {
		t.Fatalf("error does not wrap queue error: %v", err)
	}
	if !strings.Contains(err.Error(), "queue consumer stopped") {
		t.Fatalf("error = %q, want queue consumer stopped context", err.Error())
	}
}

func TestRunHTTPServerDoneWaitsForShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := testCheckerConfig(t)
	cfg.HealthAddr = "127.0.0.1:0"
	metrics := NewMetrics("test", "commit", "date", 0)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	checkStarted := make(chan struct{})
	releaseCheck := make(chan struct{})
	var startedOnce sync.Once

	server, done, err := RunHTTPServer(ctx, cfg, metrics, nil, false, []ReadinessDependency{
		{
			Name: "slow",
			Check: func(context.Context) error {
				startedOnce.Do(func() { close(checkStarted) })
				<-releaseCheck
				return nil
			},
		},
	}, logger)
	if err != nil {
		t.Fatalf("RunHTTPServer returned error: %v", err)
	}
	if server == nil {
		t.Fatal("HTTP server did not start")
	}

	requestDone := make(chan error, 1)
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   2 * time.Second,
	}
	go func() {
		resp, err := client.Get("http://" + server.Addr + "/readyz")
		if err != nil {
			requestDone <- err
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		requestDone <- nil
	}()

	select {
	case <-checkStarted:
	case <-time.After(time.Second):
		t.Fatal("readiness request did not start")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("HTTP server stopped with error: %v", err)
		}
		t.Fatal("HTTP server reported done before active request completed")
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseCheck)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("HTTP server stopped with error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("HTTP server did not finish shutdown after active request completed")
	}
	if err := <-requestDone; err != nil {
		t.Fatalf("readiness request error: %v", err)
	}
}

func TestRunHTTPServerReturnsListenerFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	cfg := testCheckerConfig(t)
	cfg.HealthAddr = listener.Addr().String()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, done, err := RunHTTPServer(context.Background(), cfg, NewMetrics("test", "commit", "date", 0), nil, false, nil, logger)
	if err == nil {
		t.Fatal("RunHTTPServer returned nil error for an occupied listener")
	}
	if server != nil || done != nil {
		t.Fatal("RunHTTPServer returned runtime handles after listener failure")
	}
	if !strings.Contains(err.Error(), "listen") {
		t.Fatalf("error = %q, want listener context", err)
	}
}

func TestRunApplicationReturnsListenerFailure(t *testing.T) {
	cleanConfigEnv(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("HEALTH_ADDR", listener.Addr().String())

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err = runApplication(context.Background(), "test", "commit", "date", logger)
	if err == nil {
		t.Fatal("runApplication returned nil error for an occupied listener")
	}
	if !strings.Contains(err.Error(), "start HTTP server") {
		t.Fatalf("error = %q, want startup context", err)
	}
}

func TestRunApplicationReturnsNilAfterGracefulCancellation(t *testing.T) {
	cleanConfigEnv(t)
	t.Setenv("HEALTH_ADDR", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	done := make(chan error, 1)
	go func() {
		done <- runApplication(ctx, "test", "commit", "date", logger)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runApplication returned error after graceful cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runApplication did not finish after graceful cancellation")
	}
}

func TestRunWorkerComponentReturnsFatalConsumerError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	queueErr := errors.New("rabbitmq consumer failed")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	err := runWorkerComponent(ctx, nil, newStoppedConsumerQueue(queueErr), 1, time.Minute, logger)
	if err == nil {
		t.Fatal("runWorkerComponent returned nil error for a failed consumer")
	}
	if !errors.Is(err, queueErr) {
		t.Fatalf("error does not wrap consumer failure: %v", err)
	}
}

func TestRunQueueWorkersRetriesFromPersistedFailedState(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	parsedURL, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(parsedURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}

	cfg := testCheckerConfig(t)
	cfg.AllowPrivateNetworks = true
	cfg.AllowedPorts = map[int]struct{}{portNum: {}}
	cfg.MaxJobAttempts = 2
	cfg.SchedulerBatchSize = 10
	cfg.CheckLeaseTimeout = time.Minute
	policy := NewNetworkPolicy(cfg)
	store := NewMonitorStore(policy)
	metrics := NewMetrics("test", "commit", "date", 0)
	checker := NewChecker(target.Client(), cfg, metrics)
	baseRepo := NewInMemoryMonitorRepositoryFromStore(store)
	repo := &retryOnceRepository{
		InMemoryMonitorRepository: baseRepo,
		failNextAddCheck:          true,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := NewMonitorService(repo, checker, metrics, AlertPolicy{}, logger)
	queue := NewInMemoryQueue(10, cfg.MaxJobAttempts)
	defer queue.Close()

	monitor, err := service.Create(ctx, MonitorInput{
		URL:             target.URL,
		IntervalSeconds: 60,
		TimeoutSeconds:  5,
		ExpectedStatus:  200,
	})
	if err != nil {
		t.Fatal(err)
	}

	claimed, err := service.ClaimDueJobs(ctx, 1, time.Minute, defaultMaxJobAttempts)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].MonitorID != monitor.ID {
		t.Fatalf("claimed = %+v, want monitor job %s", claimed, monitor.ID)
	}

	job := CheckJobMessage{
		JobID:      claimed[0].ID,
		MonitorID:  monitor.ID,
		Attempt:    1,
		EnqueuedAt: time.Now().UTC(),
	}
	if err := queue.Publish(ctx, job); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- RunQueueWorkers(ctx, service, queue, 2, time.Minute, logger)
	}()
	go RunQueueScheduler(ctx, service, queue, cfg, logger)

	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	for {
		if repo.addCheckAttempts() >= 2 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("add check attempts = %d, want retry to run", repo.addCheckAttempts())
		case <-time.After(25 * time.Millisecond):
		}
	}

	for {
		checks, total, err := store.ListChecks(monitor.ID, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if total == 1 && len(checks) == 1 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("check results did not persist after retry")
		case <-time.After(25 * time.Millisecond):
		}
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("worker run returned error: %v", err)
	}
}

func TestHandleQueueDeliveryLogsWhyCheckResultWasNotStored(t *testing.T) {
	ctx := t.Context()
	client := &http.Client{Transport: checkerRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	cfg := testCheckerConfig(t)
	cfg.AllowedPorts = map[int]struct{}{443: {}}
	metrics := NewMetrics("test", "commit", "date", 0)
	repo := &retryOnceRepository{
		InMemoryMonitorRepository: NewInMemoryMonitorRepository(NewNetworkPolicy(cfg)),
		failNextAddCheck:          true,
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	service := NewMonitorService(repo, NewChecker(client, cfg, metrics), metrics, AlertPolicy{}, logger)
	monitor, err := service.Create(ctx, MonitorInput{
		URL:             "https://example.com",
		IntervalSeconds: 60,
		TimeoutSeconds:  5,
		ExpectedStatus:  200,
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimDueJobs(ctx, 1, time.Minute, defaultMaxJobAttempts)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claimed = %+v error = %v, want one job", claimed, err)
	}

	acked := false
	delivery := QueueDelivery{
		Job:       CheckJobMessage{JobID: claimed[0].ID, MonitorID: monitor.ID, Attempt: 1},
		Retryable: true,
		Ack: func(context.Context) error {
			acked = true
			return nil
		},
	}
	if err := handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger); err != nil {
		t.Fatal(err)
	}
	if !acked {
		t.Fatal("delivery was not acknowledged after persisting retry state")
	}
	for _, want := range []string{"Failed to store check result", "transient storage failure", monitor.ID, claimed[0].ID} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log does not contain %q: %s", want, logs.String())
		}
	}
}

func TestHandleQueueDeliveryDoesNotRetryBeforeLeaseStateChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	parsedURL, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(parsedURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}

	cfg := testCheckerConfig(t)
	cfg.AllowPrivateNetworks = true
	cfg.AllowedPorts = map[int]struct{}{portNum: {}}
	policy := NewNetworkPolicy(cfg)
	store := NewMonitorStore(policy)
	metrics := NewMetrics("test", "commit", "date", 0)
	checker := NewChecker(target.Client(), cfg, metrics)
	baseRepo := NewInMemoryMonitorRepositoryFromStore(store)
	repo := &failingLeaseTransitionRepository{
		InMemoryMonitorRepository: baseRepo,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := NewMonitorService(repo, checker, metrics, AlertPolicy{}, logger)

	monitor, err := service.Create(ctx, MonitorInput{
		URL:             target.URL,
		IntervalSeconds: 60,
		TimeoutSeconds:  5,
		ExpectedStatus:  200,
	})
	if err != nil {
		t.Fatal(err)
	}

	claimed, err := service.ClaimDueJobs(ctx, 1, time.Minute, defaultMaxJobAttempts)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].MonitorID != monitor.ID {
		t.Fatalf("claimed = %+v, want monitor job %s", claimed, monitor.ID)
	}

	job := CheckJobMessage{
		JobID:      claimed[0].ID,
		MonitorID:  monitor.ID,
		Attempt:    1,
		EnqueuedAt: time.Now().UTC(),
	}
	var (
		deliveryMu sync.Mutex
		ackCalls   int
		nackCalls  int
	)
	delivery := QueueDelivery{
		Job:       job,
		Retryable: true,
		Ack: func(context.Context) error {
			deliveryMu.Lock()
			defer deliveryMu.Unlock()
			ackCalls++
			return nil
		},
		Nack: func(context.Context, bool) error {
			deliveryMu.Lock()
			defer deliveryMu.Unlock()
			nackCalls++
			return nil
		},
	}

	err = handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger)
	if err == nil {
		t.Fatal("expected lease transition error")
	}
	if !strings.Contains(err.Error(), "persist retryable check job failure") {
		t.Fatalf("error = %q, want persisted retry context", err.Error())
	}
	if repo.addCheckAttempts() == 0 {
		t.Fatal("AddCheck was not attempted")
	}
	if repo.markFailedAttempts() == 0 {
		t.Fatal("MarkJobFailed was not attempted")
	}

	deliveryMu.Lock()
	defer deliveryMu.Unlock()
	if ackCalls != 0 || nackCalls != 0 {
		t.Fatalf("ackCalls=%d nackCalls=%d, want no ack/nack before lease transition succeeds", ackCalls, nackCalls)
	}
}

func TestHandleQueueDeliveryRequeuesInfrastructureFailureWithoutConsumingAttempt(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	metrics := NewMetrics("test", "commit", "date", 0)
	repositoryError := errors.New("postgres is unavailable")
	service := NewMonitorService(
		failingMonitorRepository{err: repositoryError},
		nil,
		metrics,
		AlertPolicy{},
		logger,
	)

	var (
		ackCalls     int
		nackCalls    int
		requeueCalls int
	)
	delivery := QueueDelivery{
		Job: CheckJobMessage{
			JobID:     "job_infrastructure_failure",
			MonitorID: "mon_1",
			Attempt:   2,
		},
		Retryable: true,
		Ack: func(context.Context) error {
			ackCalls++
			return nil
		},
		Nack: func(context.Context, bool) error {
			nackCalls++
			return nil
		},
		Requeue: func(context.Context) error {
			requeueCalls++
			return nil
		},
	}

	startedAt := time.Now()
	if err := handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger); err != nil {
		t.Fatalf("handleQueueDelivery returned error after successful requeue: %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed < infrastructureRequeueInitialDelay {
		t.Fatalf("infrastructure requeue completed after %s, want backoff of at least %s", elapsed, infrastructureRequeueInitialDelay)
	}
	if ackCalls != 0 || nackCalls != 0 || requeueCalls != 1 {
		t.Fatalf("ack=%d nack=%d requeue=%d, want only one infrastructure requeue", ackCalls, nackCalls, requeueCalls)
	}
	if delivery.Job.Attempt != 2 {
		t.Fatalf("attempt = %d, want unchanged attempt 2", delivery.Job.Attempt)
	}
	if got := metrics.Snapshot().InfraRequeuesTotal; got != 1 {
		t.Fatalf("infrastructure requeues = %d, want 1", got)
	}
	if output := metrics.Prometheus(); !strings.Contains(output, "site_checker_job_infrastructure_requeues_total 1") {
		t.Fatalf("Prometheus output does not contain the infrastructure requeue counter: %s", output)
	}
}

func TestInfrastructureRequeueBackoffIsBoundedAndResettable(t *testing.T) {
	backoff := &infrastructureRequeueBackoff{}
	delays := []time.Duration{
		backoff.NextDelay("job_1", 1),
		backoff.NextDelay("job_1", 1),
		backoff.NextDelay("job_1", 1),
		backoff.NextDelay("job_1", 1),
		backoff.NextDelay("job_1", 1),
		backoff.NextDelay("job_1", 1),
	}
	for index, delay := range delays {
		if delay < infrastructureRequeueInitialDelay || delay > infrastructureRequeueMaxBaseDelay+infrastructureRequeueMaxBaseDelay/4 {
			t.Fatalf("delay %d = %s, outside configured bounds", index, delay)
		}
		if index > 0 && delay < delays[index-1]*4/5 {
			t.Fatalf("delay %d = %s unexpectedly below previous delay %s", index, delay, delays[index-1])
		}
	}
	backoff.Reset()
	resetDelay := backoff.NextDelay("job_1", 1)
	if resetDelay < infrastructureRequeueInitialDelay || resetDelay > infrastructureRequeueInitialDelay+infrastructureRequeueInitialDelay/4 {
		t.Fatalf("reset delay = %s, want initial delay with bounded jitter", resetDelay)
	}
}

func TestInfrastructureRequeueBackoffStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := NewMonitorService(
		failingMonitorRepository{err: errors.New("postgres is unavailable")},
		nil,
		NewMetrics("test", "commit", "date", 0),
		AlertPolicy{},
		logger,
	)
	requeueCalls := 0
	delivery := QueueDelivery{
		Job: CheckJobMessage{JobID: "job_cancelled_backoff", MonitorID: "mon_1", Attempt: 1},
		Requeue: func(context.Context) error {
			requeueCalls++
			return nil
		},
	}

	startedAt := time.Now()
	if err := handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger); err != nil {
		t.Fatalf("handleQueueDelivery returned error during cancellation: %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 100*time.Millisecond {
		t.Fatalf("cancellation took %s, want immediate backoff interruption", elapsed)
	}
	if requeueCalls != 0 {
		t.Fatalf("requeue calls = %d, want 0 after cancellation", requeueCalls)
	}
}

func TestRunQueueWorkerContinuesAfterSuccessfulInfrastructureRequeue(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	metrics := NewMetrics("test", "commit", "date", 0)
	repositoryError := errors.New("postgres is temporarily unavailable")
	baseRepository := NewInMemoryMonitorRepository(NewNetworkPolicy(Config{
		AllowedPorts: map[int]struct{}{80: {}, 443: {}},
	}))
	repository := &failOnceGetRepository{
		MonitorRepository: baseRepository,
		err:               repositoryError,
	}
	service := NewMonitorService(repository, nil, metrics, AlertPolicy{}, logger)

	var requeueCalls, ackCalls int
	deliveries := make(chan QueueDelivery, 2)
	deliveries <- QueueDelivery{
		Job: CheckJobMessage{JobID: "job_transient", MonitorID: "mon_transient", Attempt: 1},
		Requeue: func(context.Context) error {
			requeueCalls++
			return nil
		},
	}
	deliveries <- QueueDelivery{
		Job: CheckJobMessage{JobID: "job_next", MonitorID: "mon_missing", Attempt: 1},
		Ack: func(context.Context) error {
			ackCalls++
			return nil
		},
	}
	close(deliveries)

	if err := runQueueWorker(ctx, 1, service, deliveries, time.Minute, logger); err != nil {
		t.Fatalf("runQueueWorker returned error: %v", err)
	}
	if requeueCalls != 1 || ackCalls != 1 {
		t.Fatalf("requeue=%d ack=%d, want worker to requeue first delivery and process next delivery", requeueCalls, ackCalls)
	}
	if got := metrics.Snapshot().InfraRequeuesTotal; got != 1 {
		t.Fatalf("infrastructure requeues = %d, want 1", got)
	}
}

func TestHandleQueueDeliveryFailsWhenInfrastructureRequeueFails(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	metrics := NewMetrics("test", "commit", "date", 0)
	repositoryError := errors.New("postgres is unavailable")
	requeueError := errors.New("rabbitmq requeue failed")
	service := NewMonitorService(
		failingMonitorRepository{err: repositoryError},
		nil,
		metrics,
		AlertPolicy{},
		logger,
	)
	delivery := QueueDelivery{
		Job: CheckJobMessage{JobID: "job_requeue_failure", MonitorID: "mon_1", Attempt: 1},
		Requeue: func(context.Context) error {
			return requeueError
		},
	}

	err := handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger)
	if !errors.Is(err, repositoryError) || !errors.Is(err, requeueError) {
		t.Fatalf("error = %v, want repository and requeue errors", err)
	}
	if got := metrics.Snapshot().InfraRequeuesTotal; got != 0 {
		t.Fatalf("infrastructure requeues = %d, want 0 after failed requeue", got)
	}
}

type failOnceGetRepository struct {
	MonitorRepository
	mu     sync.Mutex
	failed bool
	err    error
}

func (r *failOnceGetRepository) Get(ctx context.Context, id string) (Monitor, error) {
	r.mu.Lock()
	if !r.failed {
		r.failed = true
		r.mu.Unlock()
		return Monitor{}, r.err
	}
	r.mu.Unlock()
	return r.MonitorRepository.Get(ctx, id)
}

type retryOnceRepository struct {
	*InMemoryMonitorRepository
	mu               sync.Mutex
	failNextAddCheck bool
	addCheckCount    int
}

func (r *retryOnceRepository) AddCheck(ctx context.Context, record CheckRecord, lease ProcessingLease, alertPolicy AlertPolicy) (Monitor, error) {
	r.mu.Lock()
	r.addCheckCount++
	fail := r.failNextAddCheck
	if fail {
		r.failNextAddCheck = false
	}
	r.mu.Unlock()
	if fail {
		return Monitor{}, errors.New("transient storage failure")
	}
	return r.InMemoryMonitorRepository.AddCheck(ctx, record, lease, alertPolicy)
}

func (r *retryOnceRepository) addCheckAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addCheckCount
}

type failingLeaseTransitionRepository struct {
	*InMemoryMonitorRepository
	mu              sync.Mutex
	addCheckCount   int
	markFailedCount int
}

func (r *failingLeaseTransitionRepository) AddCheck(context.Context, CheckRecord, ProcessingLease, AlertPolicy) (Monitor, error) {
	r.mu.Lock()
	r.addCheckCount++
	r.mu.Unlock()
	return Monitor{}, errors.New("transient storage failure")
}

func (r *failingLeaseTransitionRepository) MarkJobFailed(context.Context, ProcessingLease, string, time.Duration) error {
	r.mu.Lock()
	r.markFailedCount++
	r.mu.Unlock()
	return errors.New("transient job state failure")
}

func (r *failingLeaseTransitionRepository) addCheckAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addCheckCount
}

func (r *failingLeaseTransitionRepository) markFailedAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.markFailedCount
}
