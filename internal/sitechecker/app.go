package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

func Main(version, commit, buildDate string) error {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	return runApplication(signalCtx, version, commit, buildDate, logger)
}

func runApplication(parentCtx context.Context, version, commit, buildDate string, logger *slog.Logger) error {
	cfg, err := LoadConfig()
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	return runConfigured(parentCtx, cfg, version, commit, buildDate, nil, logger)
}

// startedParts are the parts of the running program that its icon shows and
// changes.
type startedParts struct {
	service   *MonitorService
	autostart autostart
	keepAwake *KeepAwake
}

// runConfigured runs the program until the context ends. It calls ready as soon
// as the panel answers.
func runConfigured(parentCtx context.Context, cfg Config, version, commit, buildDate string, ready func(startedParts), logger *slog.Logger) error {
	if cfg.StorageType == storageTypeFile {
		if err := finishImport(cfg.DataDir); err != nil {
			return fmt.Errorf("finish the import of the data: %w", err)
		}
		var err error
		if cfg, err = loadAlertSettings(cfg); err != nil {
			return fmt.Errorf("load settings: %w", err)
		}
	}
	policy := NewNetworkPolicy(cfg)
	if cfg.AlertWebhookURL != "" {
		if err := policy.ValidateURL(cfg.AlertWebhookURL); err != nil {
			return fmt.Errorf("invalid alert webhook URL: %w", err)
		}
	}
	if cfg.TelegramBotToken != "" {
		if err := policy.ValidateURL(telegramAPIBaseURL); err != nil {
			return fmt.Errorf("network settings do not allow Telegram: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	seedLinks := []string{}
	if roleEnabled(cfg.AppRole, "scheduler") {
		var err error
		seedLinks, err = LoadSeedLinks(cfg)
		if err != nil {
			return fmt.Errorf("load seed links: %w", err)
		}
		if len(seedLinks) > 0 {
			if err := ValidateLinks(seedLinks, policy); err != nil {
				return fmt.Errorf("invalid seed link configuration: %w", err)
			}
		}
	}

	metrics := NewMetricsForRole(version, commit, buildDate, 0, cfg.AppRole)
	repo, closeRepo, err := NewConfiguredRepository(ctx, cfg, policy, logger)
	if err != nil {
		return fmt.Errorf("initialize repository: %w", err)
	}
	defer closeRepo()
	if len(seedLinks) > 0 {
		if err := SeedRepository(ctx, repo, seedLinks, cfg); err != nil {
			return fmt.Errorf("seed monitors: %w", err)
		}
		logger.Info("Seeded configured monitors", "count", len(seedLinks))
	} else if roleEnabled(cfg.AppRole, "scheduler") {
		logger.Info("No seed URLs configured")
	}

	checkClient := NewCheckHTTPClient(cfg, policy)
	checker := NewChecker(checkClient, cfg, metrics)
	service := NewMonitorService(repo, checker, metrics, NewAlertPolicy(cfg), logger)
	if cfg.OneProcess() {
		service.WatchConnection(NewInternetConnection())
	}
	otherPlaces := NewOtherPlaces(cfg, policy)
	if otherPlaces != nil {
		service.AskOtherPlaces(NewSecondOpinion(otherPlaces, logger))
	}
	botFile := ""
	if cfg.StorageType == storageTypeFile {
		botFile = filepath.Join(cfg.DataDir, settingsFileName)
	}
	service.bot, err = NewBotSettings(botFile, cfg.TelegramLanguage)
	if err != nil {
		return fmt.Errorf("read the settings of the bot: %w", err)
	}
	service.updateTotalLinks(ctx)
	api := NewAPIHandlerWithTimeout(service, cfg.APIKey, logger, cfg.DatabaseOperationTimeout)
	alertClient := &http.Client{Transport: NewSecureTransport(cfg, policy), Timeout: cfg.AlertDeliveryTimeout}
	telegramBot := NewTelegramBot(logger)
	applyAlertSettings := func(cfg Config) {
		channels := NewAlertChannels(cfg, alertClient, service)
		service.SetAlertPolicy(NewAlertPolicy(cfg))
		api.SetAlertChannels(channels)
		telegramBot.Use(channels)
		api.SetPanelSettings(NewPanelSettings(cfg, version))
	}
	applyAlertSettings(cfg)
	api.SetOtherPlaces(otherPlaces)
	api.SetBotSettings(service.bot)
	api.SetTelegramClient(NewTelegramClient(cfg.UserAgent, alertClient))
	alertsEditable := cfg.StorageType == storageTypeFile
	var alertSettings *AlertSettings
	if alertsEditable {
		alertSettings = &AlertSettings{
			path: filepath.Join(cfg.DataDir, settingsFileName), cfg: cfg, client: alertClient, bot: service.bot, apply: applyAlertSettings,
		}
		api.SetAlertSettings(alertSettings)
	}
	var heartbeat *Heartbeat
	var dailyCopies *DailyCopies
	var absences *AbsenceLog
	var reports *Reports
	var morning *MorningMessage
	var keepAwake *KeepAwake
	var start autostart
	if repo, ok := repo.(*FileMonitorRepository); ok {
		absences = OpenAbsenceLog(filepath.Join(cfg.DataDir, absenceFileName), repo.Watching(), repo.AbsencesFromChecks, time.Now(), logger)
		service.WatchAbsences(absences)
		if power := newComputerPower(); power != nil && cfg.Desktop {
			keepAwake = NewKeepAwake(filepath.Join(cfg.DataDir, settingsFileName), power, repo.Watching, logger)
			api.SetKeepAwake(keepAwake)
		}
		if cfg.Desktop {
			if start = newAutostart(); start != nil {
				api.SetAutostart(start)
			}
		}
		if !cfg.Desktop {
			heartbeat = NewHeartbeat(filepath.Join(cfg.DataDir, settingsFileName), policy, alertClient, cfg.UserAgent, repo.ChecksInTime, logger)
			api.SetHeartbeat(heartbeat)
		}
		clients := NewClients(cfg.DataDir, service, repo, logger)
		api.SetClients(clients)
		reports = NewReports(cfg.DataDir, repo, clients, func() AlertPolicy { return *service.alertPolicy.Load() }, api.telegramSender, logger)
		api.SetReports(reports)
		service.reports = reports
		morning = &MorningMessage{settings: service.bot, sender: api.telegramSender, logger: logger}
		keeper := &DataKeeper{
			repo: repo, service: service, absences: absences, alerts: alertSettings, heartbeat: heartbeat, reports: reports, clients: clients,
			desktop: cfg.Desktop, version: version, logger: logger,
		}
		if cfg.DailyCopies {
			dailyCopies = NewDailyCopies(cfg.DataDir, cfg.DailyCopiesPassword, serverSettingsInUse(), keeper, api.tellAboutCopy, logger)
		}
		api.SetDataKeeper(keeper, dailyCopies)
	}
	var retentionRepo RetentionRepository
	if cfg.RetentionEnabled {
		var ok bool
		retentionRepo, ok = repo.(RetentionRepository)
		if !ok {
			return errors.New("configured repository does not support data retention")
		}
	}

	var alertRepo AlertOutboxRepository
	if roleEnabled(cfg.AppRole, "alert-dispatcher") && (alertsEditable || len(cfg.AlertChannels()) > 0) {
		var ok bool
		alertRepo, ok = repo.(AlertOutboxRepository)
		if !ok {
			return errors.New("configured repository does not support persisted alert delivery")
		}
	}

	var domainRepo DomainRepository
	if cfg.DomainLookups && roleEnabled(cfg.AppRole, "worker") {
		domainRepo, _ = repo.(DomainRepository)
	}

	var queue JobQueue
	if roleEnabled(cfg.AppRole, "scheduler") || roleEnabled(cfg.AppRole, "worker") {
		queue, err = NewConfiguredQueueWithTopologyLossHandler(cfg, queueTopologyLossHandler(service, logger))
		if err != nil {
			return fmt.Errorf("initialize queue: %w", err)
		}
		defer queue.Close()
	}

	var wg sync.WaitGroup
	fatalErrors := make(chan error, 1)
	reportFatal := func(err error) {
		if err == nil || ctx.Err() != nil {
			return
		}
		select {
		case fatalErrors <- err:
		default:
		}
		cancel()
	}
	if cfg.HealthAddr != "" {
		server, httpDone, err := RunHTTPServer(ctx, cfg, metrics, api, roleEnabled(cfg.AppRole, "api"), BuildReadinessDependencies(cfg, repo, queue), logger)
		if err != nil {
			return fmt.Errorf("start HTTP server: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := <-httpDone; err != nil {
				logger.Error("HTTP server stopped unexpectedly", "error", err)
				reportFatal(err)
			}
		}()
		if cfg.HTTPSDomain != "" {
			httpsDone, err := runHTTPS(ctx, cfg, server.Handler, logger)
			if err != nil {
				return fmt.Errorf("start HTTPS: %w", err)
			}
			wg.Go(func() {
				if err := <-httpsDone; err != nil {
					logger.Error("HTTPS stopped unexpectedly", "error", err)
					reportFatal(err)
				}
			})
		}
		if ready != nil {
			ready(startedParts{service: service, autostart: start, keepAwake: keepAwake})
		}
	}

	logger.Info("Site Checker started",
		"version", version,
		"commit", commit,
		"build_date", buildDate,
		"role", cfg.AppRole,
		"storage", cfg.StorageType,
		"queue", cfg.QueueType,
		"workers", cfg.WorkerCount,
		"interval", cfg.CheckInterval,
		"timeout", cfg.HTTPTimeout,
		"seed_links", len(seedLinks),
		"health_addr", cfg.HealthAddr,
		"pprof_enabled", cfg.EnablePprof,
		"alerts_enabled", len(cfg.AlertChannels()) > 0,
	)

	if queue != nil && roleEnabled(cfg.AppRole, "scheduler") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			RunQueueScheduler(ctx, service, queue, cfg, logger)
		}()
	}
	if queue != nil && roleEnabled(cfg.AppRole, "worker") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runWorkerComponent(ctx, service, queue, cfg.WorkerCount, cfg.CheckLeaseTimeout, logger); err != nil {
				logger.Error("Workers stopped unexpectedly", "error", err)
				reportFatal(err)
			}
		}()
	}
	if alertRepo != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			RunAlertDispatcher(ctx, alertRepo, &api.alerts, cfg, metrics, logger)
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			telegramBot.Run(ctx)
		}()
	}
	if repo, ok := repo.(*FileMonitorRepository); ok && absences != nil {
		wg.Go(func() { absences.Run(ctx, repo.Watching, service.Offline) })
	}
	if keepAwake != nil {
		wg.Go(func() { keepAwake.Run(ctx) })
	}
	if heartbeat != nil {
		wg.Go(func() { heartbeat.Run(ctx) })
	}
	if reports != nil {
		wg.Go(func() { reports.Run(ctx) })
	}
	if morning != nil {
		wg.Go(func() { morning.Run(ctx) })
	}
	if dailyCopies != nil {
		wg.Go(func() { dailyCopies.Run(ctx) })
	}
	if domainRepo != nil {
		wg.Go(func() { RunDomainWatch(ctx, domainRepo, NewDomainRegistries(cfg, policy), logger) })
	}
	if retentionRepo != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			RunRetention(ctx, retentionRepo, cfg, logger)
		}()
	}

	var runtimeErr error
	select {
	case <-parentCtx.Done():
	case runtimeErr = <-fatalErrors:
	}
	cancel()
	if queue != nil {
		if err := queue.Close(); err != nil {
			logger.Warn("Job queue did not close cleanly", "error", err)
		}
	}
	wg.Wait()
	if runtimeErr != nil {
		return runtimeErr
	}
	logger.Info("Site Checker stopped gracefully")
	return nil
}

func runWorkerComponent(ctx context.Context, service *MonitorService, queue JobQueue, workerCount int, leaseTimeout time.Duration, logger *slog.Logger) error {
	err := RunQueueWorkers(ctx, service, queue, workerCount, leaseTimeout, logger)
	if err == nil || ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("queue workers stopped: %w", err)
}
