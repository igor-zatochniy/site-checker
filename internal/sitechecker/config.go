package sitechecker

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAppRole                   = "all"
	defaultStorageType               = "memory"
	defaultQueueType                 = "memory"
	defaultWorkerCount               = 10
	defaultSchedulerBatchSize        = 100
	defaultCheckInterval             = 5 * time.Minute
	defaultHTTPTimeout               = 5 * time.Second
	defaultCheckLeaseTimeout         = 2 * time.Minute
	defaultDatabaseOperationTimeout  = 15 * time.Second
	defaultDatabaseMigrationTimeout  = 2 * time.Minute
	defaultHealthAddr                = ":8080"
	defaultMaxRedirects              = 3
	defaultMaxBodyBytes              = 64 * 1024
	defaultMaxHeaderBytes            = 64 * 1024
	defaultExpectedStatus            = "200-399"
	defaultAllowedPorts              = "80,443"
	defaultAlertFailureThreshold     = 3
	defaultAlertCooldown             = 10 * time.Minute
	defaultAlertDispatchInterval     = time.Second
	defaultAlertDispatchBatch        = 50
	defaultAlertLeaseTimeout         = time.Minute
	defaultAlertDeliveryTimeout      = 5 * time.Second
	alertLeaseSafetyMargin           = 5 * time.Second
	defaultAlertMaxAttempts          = 8
	defaultAlertRetryInitial         = time.Second
	defaultAlertRetryMax             = 5 * time.Minute
	defaultUserAgent                 = "site-checker"
	defaultOtherPlaces               = "UA,DE,PL"
	maxOtherPlaces                   = 10
	defaultQueueBufferSize           = 1000
	defaultQueuePrefetch             = 10
	defaultMaxJobAttempts            = 3
	defaultQueueName                 = "site_checker.checks"
	defaultDeadLetterQueueName       = "site_checker.checks.dead"
	defaultRabbitMQConnectTimeout    = 5 * time.Second
	defaultRabbitMQPublishTimeout    = 10 * time.Second
	defaultRabbitMQReconnectInitial  = time.Second
	defaultRabbitMQReconnectMax      = 30 * time.Second
	defaultRetentionInterval         = time.Minute
	defaultRetentionBatchSize        = 10000
	defaultCheckResultsRetention     = 90 * 24 * time.Hour
	defaultCheckJobsRetention        = 30 * 24 * time.Hour
	defaultAlertOutboxRetention      = 30 * 24 * time.Hour
	defaultResolvedIncidentRetention = 365 * 24 * time.Hour
	processingLeaseSafetyMargin      = 30 * time.Second
	storageTypeFile                  = "file"
	minAPIKeyLength                  = 24
)

type Config struct {
	AppEnv                   string
	AppRole                  string
	DataDir                  string
	Desktop                  bool
	StorageType              string
	DatabaseURL              string
	DatabaseOperationTimeout time.Duration
	DatabaseMigrationTimeout time.Duration
	RunMigrations            bool
	APIKey                   string
	AuthDisabled             bool
	QueueType                string
	RabbitMQURL              string
	RabbitMQConnectTimeout   time.Duration
	RabbitMQPublishTimeout   time.Duration
	RabbitMQReconnectInitial time.Duration
	RabbitMQReconnectMax     time.Duration
	QueueName                string
	DeadLetterQueueName      string
	QueueBufferSize          int
	QueuePrefetch            int
	MaxJobAttempts           int
	WorkerCount              int
	SchedulerBatchSize       int
	CheckInterval            time.Duration
	HTTPTimeout              time.Duration
	CheckLeaseTimeout        time.Duration
	HealthAddr               string
	MaxRedirects             int
	MaxBodyBytes             int64
	MaxHeaderBytes           int64
	AllowPrivateNetworks     bool
	AllowProxyEnv            bool
	AllowedPorts             map[int]struct{}
	URLsFile                 string
	SeedURLsFile             string
	SeedDefaultLinks         bool
	ExpectedStatus           StatusPolicy
	AlertWebhookURL          string
	TelegramBotToken         string
	TelegramChatID           string
	// TelegramLanguage is for the bot until somebody chooses another one.
	TelegramLanguage          string
	AlertFailureThreshold     int
	AlertCooldown             time.Duration
	AlertDispatchInterval     time.Duration
	AlertDispatchBatchSize    int
	AlertLeaseTimeout         time.Duration
	AlertDeliveryTimeout      time.Duration
	AlertMaxAttempts          int
	AlertRetryInitialBackoff  time.Duration
	AlertRetryMaxBackoff      time.Duration
	RetentionEnabled          bool
	RetentionInterval         time.Duration
	RetentionBatchSize        int
	CheckResultsRetention     time.Duration
	CheckJobsRetention        time.Duration
	AlertOutboxRetention      time.Duration
	ResolvedIncidentRetention time.Duration
	UserAgent                 string
	EnablePprof               bool
	PanelEnabled              bool
	PanelContactName          string
	PanelContactURL           string
	PanelURL                  string
	HTTPSDomain               string
	HTTPSAddr                 string
	HTTPSRedirectAddr         string
	ACMEDirectoryURL          string
	DailyCopies               bool
	DailyCopiesPassword       string
	DomainLookups             bool
	OtherPlaces               []string
	GlobalpingToken           string
}

// AlertChannels lists where alerts go. An empty list means that nobody gets
// a message.
func (c Config) AlertChannels() []string {
	var channels []string
	if c.TelegramBotToken != "" {
		channels = append(channels, alertChannelTelegram)
	}
	if c.AlertWebhookURL != "" {
		channels = append(channels, alertChannelWebhook)
	}
	return channels
}

// OneProcess means that this process does everything and owns its files, as on a
// person's own computer or on one small server.
func (c Config) OneProcess() bool {
	return c.StorageType == storageTypeFile
}

func LoadConfig() (Config, error) {
	var errs []error
	cfg := Config{}

	cfg.AppEnv = envEnum("APP_ENV", "production", []string{"production", "local", "development", "demo"}, &errs)
	cfg.AppRole = envEnum("APP_ROLE", defaultAppRole, []string{"all", "api", "scheduler", "worker", "alert-dispatcher"}, &errs)
	cfg.DatabaseURL = envString("DATABASE_URL", "")
	cfg.DatabaseOperationTimeout = envDuration("DATABASE_OPERATION_TIMEOUT", defaultDatabaseOperationTimeout, time.Second, 5*time.Minute, &errs)
	cfg.DatabaseMigrationTimeout = envDuration("DATABASE_MIGRATION_TIMEOUT", defaultDatabaseMigrationTimeout, time.Second, 30*time.Minute, &errs)
	cfg.StorageType = envString("STORAGE_TYPE", "")
	if cfg.StorageType == "" {
		cfg.StorageType = defaultStorageType
		if cfg.DatabaseURL != "" {
			cfg.StorageType = "postgres"
		}
	}
	cfg.StorageType = validateEnum("STORAGE_TYPE", cfg.StorageType, []string{"memory", "postgres", storageTypeFile}, &errs)
	cfg.DataDir = envString("DATA_DIR", "")
	if cfg.StorageType == storageTypeFile && cfg.DataDir == "" {
		errs = append(errs, errors.New("DATA_DIR is required when STORAGE_TYPE=file"))
	}
	if cfg.StorageType == storageTypeFile && cfg.AppRole != "all" {
		errs = append(errs, errors.New("STORAGE_TYPE=file works only with APP_ROLE=all, because one process owns the files"))
	}
	cfg.RunMigrations = envBool("RUN_MIGRATIONS", true, &errs)
	cfg.APIKey = envString("API_KEY", "")
	cfg.AuthDisabled = envBool("AUTH_DISABLED", false, &errs)
	cfg.RabbitMQURL = envString("RABBITMQ_URL", "")
	cfg.RabbitMQConnectTimeout = envDuration("RABBITMQ_CONNECT_TIMEOUT", defaultRabbitMQConnectTimeout, time.Second, time.Minute, &errs)
	cfg.RabbitMQPublishTimeout = envDuration("RABBITMQ_PUBLISH_TIMEOUT", defaultRabbitMQPublishTimeout, 100*time.Millisecond, 5*time.Minute, &errs)
	cfg.RabbitMQReconnectInitial = envDuration("RABBITMQ_RECONNECT_INITIAL_BACKOFF", defaultRabbitMQReconnectInitial, 100*time.Millisecond, time.Hour, &errs)
	cfg.RabbitMQReconnectMax = envDuration("RABBITMQ_RECONNECT_MAX_BACKOFF", defaultRabbitMQReconnectMax, 100*time.Millisecond, 24*time.Hour, &errs)
	cfg.QueueType = envString("QUEUE_TYPE", "")
	if cfg.QueueType == "" {
		cfg.QueueType = defaultQueueType
		if cfg.RabbitMQURL != "" {
			cfg.QueueType = "rabbitmq"
		}
	}
	cfg.QueueType = validateEnum("QUEUE_TYPE", cfg.QueueType, []string{"memory", "rabbitmq"}, &errs)
	cfg.QueueName = envString("QUEUE_NAME", defaultQueueName)
	cfg.DeadLetterQueueName = envString("DEAD_LETTER_QUEUE_NAME", defaultDeadLetterQueueName)
	cfg.QueueBufferSize = envInt("QUEUE_BUFFER_SIZE", defaultQueueBufferSize, 1, 100000, &errs)
	cfg.QueuePrefetch = envInt("QUEUE_PREFETCH", defaultQueuePrefetch, 1, 1000, &errs)
	cfg.MaxJobAttempts = envInt("MAX_JOB_ATTEMPTS", defaultMaxJobAttempts, 1, 20, &errs)
	cfg.WorkerCount = envInt("WORKER_COUNT", defaultWorkerCount, 1, 100, &errs)
	cfg.SchedulerBatchSize = envInt("SCHEDULER_BATCH_SIZE", defaultSchedulerBatchSize, 1, 1000, &errs)
	cfg.CheckInterval = envDuration("CHECK_INTERVAL", defaultCheckInterval, 30*time.Second, 24*time.Hour, &errs)
	cfg.HTTPTimeout = envDuration("HTTP_TIMEOUT", defaultHTTPTimeout, time.Second, time.Minute, &errs)
	cfg.CheckLeaseTimeout = envDuration(
		"CHECK_LEASE_TIMEOUT",
		defaultCheckLeaseTimeout,
		time.Second,
		24*time.Hour,
		&errs,
	)
	if minimum := minimumCheckLeaseTimeout(cfg.DatabaseOperationTimeout, cfg.RabbitMQPublishTimeout); cfg.CheckLeaseTimeout < minimum {
		errs = append(errs, fmt.Errorf("CHECK_LEASE_TIMEOUT must be at least %s (the larger processing or publication budget plus %s safety margin)", minimum, processingLeaseSafetyMargin))
	}
	cfg.HealthAddr = envString("HEALTH_ADDR", defaultHealthAddr)
	cfg.MaxRedirects = envInt("MAX_REDIRECTS", defaultMaxRedirects, 0, 10, &errs)
	cfg.MaxBodyBytes = int64(envInt("MAX_BODY_BYTES", defaultMaxBodyBytes, 1024, 10*1024*1024, &errs))
	cfg.MaxHeaderBytes = int64(envInt("MAX_HEADER_BYTES", defaultMaxHeaderBytes, 1024, 1024*1024, &errs))
	cfg.AllowPrivateNetworks = envBool("ALLOW_PRIVATE_NETWORKS", false, &errs)
	cfg.AllowProxyEnv = envBool("ALLOW_PROXY_ENV", false, &errs)
	if cfg.AllowProxyEnv && !cfg.AllowPrivateNetworks {
		errs = append(errs, errors.New("ALLOW_PROXY_ENV=true requires ALLOW_PRIVATE_NETWORKS=true because proxy-side DNS resolution is outside the local SSRF boundary"))
	}
	cfg.AllowedPorts = envPorts("ALLOWED_PORTS", defaultAllowedPorts, &errs)
	cfg.URLsFile = envString("URLS_FILE", "")
	cfg.SeedURLsFile = envString("SEED_URLS_FILE", cfg.URLsFile)
	cfg.SeedDefaultLinks = envBool("SEED_DEFAULT_LINKS", false, &errs) || cfg.AppEnv == "demo"
	cfg.AlertWebhookURL = envString("ALERT_WEBHOOK_URL", "")
	cfg.TelegramBotToken = envString("TELEGRAM_BOT_TOKEN", "")
	cfg.TelegramChatID = envString("TELEGRAM_CHAT_ID", "")
	cfg.TelegramLanguage = envString("TELEGRAM_LANGUAGE", "en")
	cfg.AlertFailureThreshold = envInt("ALERT_FAILURE_THRESHOLD", defaultAlertFailureThreshold, 1, 100, &errs)
	cfg.AlertCooldown = envDuration("ALERT_COOLDOWN", defaultAlertCooldown, 0, 24*time.Hour, &errs)
	cfg.AlertDispatchInterval = envDuration("ALERT_DISPATCH_INTERVAL", defaultAlertDispatchInterval, 100*time.Millisecond, time.Minute, &errs)
	cfg.AlertDispatchBatchSize = envInt("ALERT_DISPATCH_BATCH_SIZE", defaultAlertDispatchBatch, 1, 1000, &errs)
	cfg.AlertLeaseTimeout = envDuration("ALERT_LEASE_TIMEOUT", defaultAlertLeaseTimeout, time.Second, time.Hour, &errs)
	cfg.AlertDeliveryTimeout = envDuration("ALERT_DELIVERY_TIMEOUT", defaultAlertDeliveryTimeout, time.Second, time.Minute, &errs)
	cfg.AlertMaxAttempts = envInt("ALERT_MAX_ATTEMPTS", defaultAlertMaxAttempts, 1, 100, &errs)
	cfg.AlertRetryInitialBackoff = envDuration("ALERT_RETRY_INITIAL_BACKOFF", defaultAlertRetryInitial, 100*time.Millisecond, time.Hour, &errs)
	cfg.AlertRetryMaxBackoff = envDuration("ALERT_RETRY_MAX_BACKOFF", defaultAlertRetryMax, 100*time.Millisecond, 24*time.Hour, &errs)
	cfg.RetentionEnabled = envBool("RETENTION_ENABLED", false, &errs)
	cfg.RetentionInterval = envDuration("RETENTION_INTERVAL", defaultRetentionInterval, time.Minute, 24*time.Hour, &errs)
	cfg.RetentionBatchSize = envInt("RETENTION_BATCH_SIZE", defaultRetentionBatchSize, 1, 100000, &errs)
	cfg.CheckResultsRetention = envDuration("CHECK_RESULTS_RETENTION", defaultCheckResultsRetention, time.Hour, 10*365*24*time.Hour, &errs)
	cfg.CheckJobsRetention = envDuration("CHECK_JOBS_RETENTION", defaultCheckJobsRetention, time.Hour, 10*365*24*time.Hour, &errs)
	cfg.AlertOutboxRetention = envDuration("ALERT_OUTBOX_RETENTION", defaultAlertOutboxRetention, time.Hour, 10*365*24*time.Hour, &errs)
	cfg.ResolvedIncidentRetention = envDuration("RESOLVED_INCIDENT_RETENTION", defaultResolvedIncidentRetention, time.Hour, 10*365*24*time.Hour, &errs)
	cfg.UserAgent = envString("USER_AGENT", defaultUserAgent)
	cfg.EnablePprof = envBool("ENABLE_PPROF", false, &errs)
	cfg.PanelEnabled = envBool("PANEL_ENABLED", true, &errs)
	cfg.PanelContactName = envString("PANEL_CONTACT_NAME", "")
	cfg.PanelContactURL = envString("PANEL_CONTACT_URL", "")
	if err := validateContactURL(cfg.PanelContactURL); err != nil {
		errs = append(errs, fmt.Errorf("PANEL_CONTACT_URL: %w", err))
	}
	cfg.HTTPSDomain = strings.ToLower(envString("HTTPS_DOMAIN", ""))
	cfg.HTTPSAddr = envString("HTTPS_ADDR", ":443")
	cfg.HTTPSRedirectAddr = envString("HTTPS_REDIRECT_ADDR", ":80")
	cfg.ACMEDirectoryURL = envString("ACME_DIRECTORY_URL", "")
	if cfg.HTTPSDomain != "" {
		if err := validateDomain(cfg.HTTPSDomain); err != nil {
			errs = append(errs, fmt.Errorf("HTTPS_DOMAIN: %w", err))
		}
		if cfg.DataDir == "" {
			errs = append(errs, errors.New("DATA_DIR is required with HTTPS_DOMAIN: the certificate has to survive a restart"))
		}
	}
	cfg.PanelURL = strings.TrimRight(envString("PANEL_URL", ""), "/")
	if cfg.PanelURL == "" && cfg.HTTPSDomain != "" {
		cfg.PanelURL = "https://" + cfg.HTTPSDomain
	}
	if cfg.PanelURL != "" {
		if err := validateHTTPURLShape(cfg.PanelURL); err != nil {
			errs = append(errs, fmt.Errorf("PANEL_URL: %w", err))
		}
	}

	cfg.DailyCopies = envBool("DAILY_COPIES", false, &errs)
	cfg.DailyCopiesPassword = envString("DAILY_COPIES_PASSWORD", cfg.APIKey)
	if cfg.DailyCopies {
		if cfg.StorageType != storageTypeFile {
			errs = append(errs, errors.New("STORAGE_TYPE=file is required when DAILY_COPIES=true"))
		}
		if len(cfg.DailyCopiesPassword) < minCopyPasswordLength {
			errs = append(errs, fmt.Errorf("DAILY_COPIES_PASSWORD must contain at least %d characters when DAILY_COPIES=true and there is no API_KEY", minCopyPasswordLength))
		}
	}

	cfg.DomainLookups = envBool("DOMAIN_LOOKUPS", true, &errs)
	cfg.OtherPlaces = envCountries("OTHER_PLACES", defaultOtherPlaces, &errs)
	cfg.GlobalpingToken = envString("GLOBALPING_TOKEN", "")

	statusPolicy, err := ParseStatusPolicy(envString("EXPECTED_STATUS", defaultExpectedStatus))
	if err != nil {
		errs = append(errs, fmt.Errorf("EXPECTED_STATUS: %w", err))
	}
	cfg.ExpectedStatus = statusPolicy

	if cfg.AlertWebhookURL != "" {
		if err := validateHTTPURLShape(cfg.AlertWebhookURL); err != nil {
			errs = append(errs, fmt.Errorf("ALERT_WEBHOOK_URL: %w", err))
		}
	}
	if (cfg.TelegramBotToken == "") != (cfg.TelegramChatID == "") {
		errs = append(errs, errors.New("TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID must be set together"))
	}
	if cfg.TelegramBotToken != "" && !telegramTokenPattern.MatchString(cfg.TelegramBotToken) {
		errs = append(errs, errors.New("TELEGRAM_BOT_TOKEN must look like 123456789:AAE..., as @BotFather gives it"))
	}
	if botLanguageOf(cfg.TelegramLanguage).Code != cfg.TelegramLanguage {
		errs = append(errs, errors.New("TELEGRAM_LANGUAGE must be en or uk"))
	}
	if cfg.TelegramChatID != "" && !telegramChatIDPattern.MatchString(cfg.TelegramChatID) {
		errs = append(errs, errors.New("TELEGRAM_CHAT_ID must be a number such as 123456789 or -1001234567890, or a public @name"))
	}
	alertChannels := cfg.AlertChannels()
	if len(alertChannels) > 0 && cfg.StorageType == "memory" {
		errs = append(errs, errors.New("STORAGE_TYPE=postgres or STORAGE_TYPE=file is required when TELEGRAM_BOT_TOKEN or ALERT_WEBHOOK_URL is configured"))
	}
	if cfg.AppRole == "alert-dispatcher" && len(alertChannels) == 0 {
		errs = append(errs, errors.New("TELEGRAM_BOT_TOKEN with TELEGRAM_CHAT_ID, or ALERT_WEBHOOK_URL, is required for APP_ROLE=alert-dispatcher"))
	}
	if cfg.AlertRetryMaxBackoff < cfg.AlertRetryInitialBackoff {
		errs = append(errs, errors.New("ALERT_RETRY_MAX_BACKOFF must be greater than or equal to ALERT_RETRY_INITIAL_BACKOFF"))
	}
	if minimum := minimumAlertLeaseTimeout(cfg.AlertDeliveryTimeout, cfg.DatabaseOperationTimeout); cfg.AlertLeaseTimeout < minimum {
		errs = append(errs, fmt.Errorf("ALERT_LEASE_TIMEOUT must be at least %s (ALERT_DELIVERY_TIMEOUT + 2 * DATABASE_OPERATION_TIMEOUT + %s safety margin)", minimum, alertLeaseSafetyMargin))
	}
	if cfg.UserAgent == "" {
		errs = append(errs, errors.New("USER_AGENT must not be empty"))
	}
	apiEnabled := cfg.AppRole == "all" || cfg.AppRole == "api"
	if apiEnabled && cfg.HealthAddr == "" {
		errs = append(errs, errors.New("HEALTH_ADDR must not be empty for API-enabled roles"))
	}
	if cfg.AuthDisabled {
		switch cfg.AppEnv {
		case "local", "development", "demo":
		default:
			errs = append(errs, errors.New("AUTH_DISABLED=true is allowed only when APP_ENV is local, development, or demo"))
		}
		if cfg.APIKey != "" {
			errs = append(errs, errors.New("AUTH_DISABLED=true must not be combined with API_KEY"))
		}
	}
	if apiEnabled && !cfg.AuthDisabled {
		if cfg.APIKey == "" {
			errs = append(errs, errors.New("API_KEY is required for API-enabled roles; use AUTH_DISABLED=true only in local, development, or demo environments"))
		} else if len(cfg.APIKey) < minAPIKeyLength {
			errs = append(errs, fmt.Errorf("API_KEY must contain at least %d characters", minAPIKeyLength))
		}
	}
	if cfg.StorageType == "postgres" && cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required when STORAGE_TYPE=postgres"))
	}
	if cfg.QueueType == "rabbitmq" && cfg.RabbitMQURL == "" {
		errs = append(errs, errors.New("RABBITMQ_URL is required when QUEUE_TYPE=rabbitmq"))
	}
	if cfg.RetentionEnabled {
		if cfg.StorageType != "postgres" {
			errs = append(errs, errors.New("STORAGE_TYPE=postgres is required when RETENTION_ENABLED=true"))
		}
		if cfg.AppRole != "all" && cfg.AppRole != "scheduler" {
			errs = append(errs, errors.New("RETENTION_ENABLED=true requires APP_ROLE=all or APP_ROLE=scheduler"))
		}
	}
	// One process with its own files needs no other services: it is the smallest
	// installation that keeps everything.
	if cfg.OneProcess() && cfg.QueueType != "memory" {
		errs = append(errs, errors.New("QUEUE_TYPE=memory is required when STORAGE_TYPE=file, because one process does everything"))
	}
	if cfg.AppEnv == "production" && cfg.StorageType == "memory" {
		errs = append(errs, errors.New("STORAGE_TYPE=postgres or STORAGE_TYPE=file is required in production"))
	}
	if cfg.AppEnv == "production" && roleEnabled(cfg.AppRole, "scheduler") && cfg.QueueType != "rabbitmq" && !cfg.OneProcess() {
		errs = append(errs, errors.New("QUEUE_TYPE=rabbitmq is required for scheduler-enabled production roles"))
	}
	if cfg.AppEnv == "production" && cfg.QueueType == "rabbitmq" &&
		(roleEnabled(cfg.AppRole, "scheduler") || roleEnabled(cfg.AppRole, "worker")) &&
		rabbitMQHeartbeatDisabled(cfg.RabbitMQURL) {
		errs = append(errs, errors.New("RABBITMQ_URL heartbeat must be greater than zero in production"))
	}
	if cfg.AppEnv == "production" && cfg.AppRole == "all" && !cfg.RetentionEnabled && !cfg.OneProcess() {
		errs = append(errs, errors.New("RETENTION_ENABLED=true is required for APP_ROLE=all in production"))
	}
	if cfg.AppEnv == "production" && cfg.EnablePprof {
		errs = append(errs, errors.New("ENABLE_PPROF=true is not allowed in production"))
	}
	switch cfg.AppRole {
	case "api", "scheduler", "worker":
		if cfg.StorageType != "postgres" {
			errs = append(errs, fmt.Errorf("STORAGE_TYPE=postgres is required for APP_ROLE=%s", cfg.AppRole))
		}
	}
	switch cfg.AppRole {
	case "scheduler", "worker":
		if cfg.QueueType != "rabbitmq" {
			errs = append(errs, fmt.Errorf("QUEUE_TYPE=rabbitmq is required for APP_ROLE=%s", cfg.AppRole))
		}
	}
	if cfg.RabbitMQReconnectMax < cfg.RabbitMQReconnectInitial {
		errs = append(errs, errors.New("RABBITMQ_RECONNECT_MAX_BACKOFF must be greater than or equal to RABBITMQ_RECONNECT_INITIAL_BACKOFF"))
	}
	if cfg.QueueName == "" {
		errs = append(errs, errors.New("QUEUE_NAME must not be empty"))
	}
	if cfg.DeadLetterQueueName == "" {
		errs = append(errs, errors.New("DEAD_LETTER_QUEUE_NAME must not be empty"))
	}

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// validateContactURL limits the panel's contact link to schemes that open a
// page, a mail draft, or a chat. Anything else could run in the operator's
// browser or fail silently.
func validateContactURL(raw string) error {
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("must be a valid URL")
	}
	switch parsed.Scheme {
	case "https":
		if parsed.Host == "" {
			return errors.New("must include a host")
		}
	case "mailto":
		if parsed.Opaque == "" {
			return errors.New("must include an email address")
		}
	default:
		return errors.New("must be an https:// or mailto: address")
	}
	return nil
}

// envCountries reads two-letter codes such as "UA,DE,PL". The word "off" means
// that nobody else is asked.
func envCountries(name, fallback string, errs *[]error) []string {
	text := envString(name, fallback)
	if strings.EqualFold(text, "off") {
		return nil
	}
	var countries []string
	for code := range strings.SplitSeq(text, ",") {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) != 2 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			*errs = append(*errs, fmt.Errorf("%s must be a list of countries such as %s, or off", name, defaultOtherPlaces))
			return nil
		}
		if !slices.Contains(countries, code) {
			countries = append(countries, code)
		}
	}
	if len(countries) > maxOtherPlaces {
		*errs = append(*errs, fmt.Errorf("%s must not name more than %d countries", name, maxOtherPlaces))
	}
	return countries
}

func minimumCheckLeaseTimeout(databaseOperationTimeout, rabbitMQPublishTimeout time.Duration) time.Duration {
	processingBudget := time.Duration(maxMonitorTimeoutSeconds)*time.Second + databaseOperationTimeout
	publicationBudget := rabbitMQPublishTimeout + databaseOperationTimeout
	return max(processingBudget, publicationBudget) + processingLeaseSafetyMargin
}

func minimumAlertLeaseTimeout(deliveryTimeout, databaseOperationTimeout time.Duration) time.Duration {
	// The lease starts in PostgreSQL before the claim returns to the dispatcher.
	return deliveryTimeout + 2*databaseOperationTimeout + alertLeaseSafetyMargin
}

func rabbitMQHeartbeatDisabled(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	rawHeartbeat := parsed.Query().Get("heartbeat")
	if rawHeartbeat == "" {
		return false
	}
	heartbeat, err := strconv.Atoi(rawHeartbeat)
	return err == nil && heartbeat <= 0
}

var (
	settingsMu   sync.Mutex
	settingNames = map[string]bool{"TZ": true}
)

// lookupSetting remembers which settings the program has, so that a copy of the
// data can tell how the server was set up.
func lookupSetting(key string) (string, bool) {
	value, exists := os.LookupEnv(key)
	if exists {
		settingsMu.Lock()
		defer settingsMu.Unlock()
		settingNames[key] = true
	}
	return value, exists
}

// serverSettingsInUse lists the settings for a person who sets up the server
// again. The passwords stay out: whoever opens the copy knows the one it needs.
func serverSettingsInUse() string {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(settingNames)) {
		if value, exists := os.LookupEnv(name); exists && name != "API_KEY" && name != "DAILY_COPIES_PASSWORD" {
			text.WriteString(name + "=" + value + "\n")
		}
	}
	return text.String()
}

func envString(key, defaultValue string) string {
	value, exists := lookupSetting(key)
	if !exists {
		return defaultValue
	}
	return strings.TrimSpace(value)
}

func envInt(key string, defaultValue, minValue, maxValue int, errs *[]error) int {
	raw, exists := lookupSetting(key)
	if !exists || strings.TrimSpace(raw) == "" {
		return defaultValue
	}

	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s must be an integer", key))
		return defaultValue
	}
	if value < minValue || value > maxValue {
		*errs = append(*errs, fmt.Errorf("%s must be between %d and %d", key, minValue, maxValue))
		return defaultValue
	}
	return value
}

func envDuration(key string, defaultValue, minValue, maxValue time.Duration, errs *[]error) time.Duration {
	raw, exists := lookupSetting(key)
	if !exists || strings.TrimSpace(raw) == "" {
		return defaultValue
	}

	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s must be a Go duration like 30s, 5m, or 1h", key))
		return defaultValue
	}
	if value < minValue || value > maxValue {
		*errs = append(*errs, fmt.Errorf("%s must be between %s and %s", key, minValue, maxValue))
		return defaultValue
	}
	return value
}

func envBool(key string, defaultValue bool, errs *[]error) bool {
	raw, exists := lookupSetting(key)
	if !exists || strings.TrimSpace(raw) == "" {
		return defaultValue
	}

	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "y", "on":
		return true
	case "0", "false", "no", "n", "off":
		return false
	default:
		*errs = append(*errs, fmt.Errorf("%s must be a boolean", key))
		return defaultValue
	}
}

func envEnum(key, defaultValue string, allowed []string, errs *[]error) string {
	return validateEnum(key, envString(key, defaultValue), allowed, errs)
}

func validateEnum(key, value string, allowed []string, errs *[]error) string {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	*errs = append(*errs, fmt.Errorf("%s must be one of %s", key, strings.Join(allowed, ", ")))
	return allowed[0]
}

func envPorts(key, defaultValue string, errs *[]error) map[int]struct{} {
	raw := envString(key, defaultValue)
	ports := make(map[int]struct{})
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			*errs = append(*errs, fmt.Errorf("%s contains an empty port", key))
			continue
		}

		port, err := strconv.Atoi(part)
		if err != nil || port < 1 || port > 65535 {
			*errs = append(*errs, fmt.Errorf("%s contains invalid port %q", key, part))
			continue
		}
		ports[port] = struct{}{}
	}
	if len(ports) == 0 {
		*errs = append(*errs, fmt.Errorf("%s must contain at least one port", key))
	}
	return ports
}

func validateHTTPURLShape(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("invalid URL syntax")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("scheme must be http or https")
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("host is required")
	}
	if parsed.User != nil {
		return fmt.Errorf("userinfo is not allowed")
	}
	return nil
}
