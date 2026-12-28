package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	desktopFirstPort    = 8080
	desktopPorts        = 20
	desktopMaxLogBytes  = 5 * 1024 * 1024
	desktopLockPause    = 500 * time.Millisecond
	desktopLockPatience = 8 * time.Second
)

var errAlreadyRunning = errors.New("another copy of the program uses the data folder")

// desktopShell is what a person sees of the program besides the panel: an icon
// by the clock on Windows and a terminal elsewhere.
type desktopShell interface {
	// Open shows the panel.
	Open(address string) error
	// MakeRoom closes the copy of another version or asks the person to do it.
	// It is called again while that copy still runs. False means that the
	// person wants to keep it.
	MakeRoom(attempt int, dir, running, version string) bool
	// Run shows the program until the context ends.
	Run(ctx context.Context, program desktopProgram) error
	Fail(err error)
}

// desktopProgram is the running program as the shell knows it.
type desktopProgram struct {
	version, address, dir string

	open    func()
	quit    func()
	stopped <-chan struct{} // closed when all the work has ended

	glance    func(context.Context) (sitesGlance, error)
	messages  func() bool // whether somebody already hears about outages
	firstTime func() bool // true once
	autostart autostart   // nil if not supported
	keepAwake *KeepAwake  // nil if not supported
}

// desktopStart says who starts the program and how.
type desktopStart struct {
	version, commit, buildDate string
	// background leaves the panel closed: the computer started the program, and
	// not a person.
	background bool
}

// DesktopMain runs Site Checker for one person on their own computer: no
// database, no settings to prepare, and the panel opens by itself.
func DesktopMain(version, commit, buildDate string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shell := newDesktopShell()
	start := desktopStart{version, commit, buildDate, slices.Contains(os.Args[1:], backgroundArgument)}
	if err := runDesktop(ctx, start, shell); err != nil {
		shell.Fail(err)
		return 1
	}
	return 0
}

func runDesktop(ctx context.Context, start desktopStart, shell desktopShell) error {
	dir, err := desktopDataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the data folder: %w", err)
	}
	open := shell.Open
	if os.Getenv("SITE_CHECKER_NO_BROWSER") != "" {
		open = func(string) error { return nil }
	}

	addressFile := filepath.Join(dir, "address.txt")
	lock := filepath.Join(dir, "site-checker.lock")
	unlock, err := lockFile(lock)
	running := ""
	for attempt := 0; errors.Is(err, errAlreadyRunning); attempt++ {
		if start.background {
			return nil
		}
		if attempt == 0 {
			content, _ := os.ReadFile(addressFile)
			address := strings.TrimSpace(string(content))
			if running = runningDesktopVersion(ctx, address); running == "" || running == start.version {
				return open(address)
			}
		}
		// Opening the panel of the old version would look like a failed update.
		if !shell.MakeRoom(attempt, dir, strings.TrimPrefix(running, "v"), strings.TrimPrefix(start.version, "v")) {
			return nil
		}
		if unlock, err = waitForLock(ctx, lock); ctx.Err() != nil {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("lock the data folder: %w", err)
	}
	defer unlock()

	log, err := openDesktopLog(filepath.Join(dir, "site-checker.log"))
	if err != nil {
		return fmt.Errorf("open the log: %w", err)
	}
	defer log.Close()
	// Without a window nobody would see why the program ended.
	_ = debug.SetCrashOutput(log, debug.CrashOptions{})
	defer func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) }()
	logger := slog.New(slog.NewJSONHandler(log, nil))
	slog.SetDefault(logger)

	port, err := freeDesktopPort()
	if err != nil {
		return err
	}
	cfg, err := desktopConfig(dir, port)
	if err != nil {
		return fmt.Errorf("prepare settings: %w", err)
	}

	ctx, quit := context.WithCancel(ctx)
	defer quit()
	stopped := make(chan struct{})
	var shown sync.WaitGroup
	err = runConfigured(ctx, cfg, start.version, start.commit, start.buildDate, func(parts startedParts) {
		address := "http://localhost:" + strconv.Itoa(port)
		if err := os.WriteFile(addressFile, []byte(address+"\n"), 0o600); err != nil {
			logger.Warn("Failed to write the address", "error", err)
		}
		program := desktopProgram{
			version: strings.TrimPrefix(start.version, "v"), address: address, dir: dir,
			quit: quit, stopped: stopped,
			glance:    parts.service.Glance,
			messages:  func() bool { return parts.service.alertPolicy.Load().Enabled },
			firstTime: func() bool { return firstDesktopIcon(filepath.Join(dir, settingsFileName), logger) },
			autostart: parts.autostart, keepAwake: parts.keepAwake,
		}
		program.open = func() {
			if err := open(address); err != nil {
				logger.Warn("Failed to open the panel", "error", err)
			}
		}
		shown.Go(func() {
			if err := shell.Run(ctx, program); err != nil {
				logger.Error("Failed to show the program", "error", err)
			}
		})
		if !start.background {
			program.open()
		}
	}, logger)
	close(stopped)
	quit()
	shown.Wait()
	if err != nil {
		logger.Error("Site Checker stopped with an error", "error", err)
	}
	return err
}

// firstDesktopIcon is true once: a person has to learn where the program is
// when it has no window.
func firstDesktopIcon(settings string, logger *slog.Logger) bool {
	saved, err := readSettings(settings)
	if err != nil || saved.IconShown {
		return false
	}
	if err := changeSettings(settings, func(settings *storedSettings) { settings.IconShown = true }); err != nil {
		logger.Warn("The first start was not remembered", "error", err)
	}
	return true
}

// runningDesktopVersion asks the copy that already runs. An empty answer means
// that it did not say.
func runningDesktopVersion(ctx context.Context, address string) string {
	if !strings.HasPrefix(address, "http://localhost:") {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/api/v1/settings", nil)
	if err != nil {
		return ""
	}
	// Without the proxy of the environment: the request stays on this computer.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var settings struct {
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&settings) != nil {
		return ""
	}
	return settings.Version
}

// waitForLock returns errAlreadyRunning if the other copy takes its time.
func waitForLock(ctx context.Context, path string) (func(), error) {
	ticker := time.NewTicker(desktopLockPause)
	defer ticker.Stop()
	enough := time.After(desktopLockPatience)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-enough:
			return nil, errAlreadyRunning
		case <-ticker.C:
		}
		if unlock, err := lockFile(path); !errors.Is(err, errAlreadyRunning) {
			return unlock, err
		}
	}
}

// desktopConfig ignores the settings of a server installation that may be in
// the environment of a developer's computer. Network rules still apply, so that
// ALLOW_PRIVATE_NETWORKS=true opens the local network.
func desktopConfig(dir string, port int) (Config, error) {
	for _, name := range []string{
		"API_KEY", "DATABASE_URL", "RABBITMQ_URL", "RETENTION_ENABLED", "ENABLE_PPROF", "RUN_MIGRATIONS",
		"URLS_FILE", "SEED_URLS_FILE", "SEED_DEFAULT_LINKS",
		"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "TELEGRAM_LANGUAGE", "ALERT_WEBHOOK_URL", "PANEL_ENABLED", "PANEL_URL", "HTTPS_DOMAIN",
		"DAILY_COPIES", "DAILY_COPIES_PASSWORD",
	} {
		if err := os.Unsetenv(name); err != nil {
			return Config{}, err
		}
	}
	for name, value := range map[string]string{
		"APP_ENV": "local", "APP_ROLE": "all", "STORAGE_TYPE": storageTypeFile, "QUEUE_TYPE": "memory", "DATA_DIR": dir,
		// The panel listens on this computer only and refuses other websites, so a
		// password would protect nothing.
		"AUTH_DISABLED": "true", "HEALTH_ADDR": net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
	} {
		if err := os.Setenv(name, value); err != nil {
			return Config{}, err
		}
	}
	cfg, err := LoadConfig()
	cfg.Desktop = true
	return cfg, err
}

func desktopDataDir() (string, error) {
	if dir := os.Getenv("SITE_CHECKER_DATA"); dir != "" {
		return filepath.Abs(dir)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the data folder: %w", err)
	}
	return filepath.Join(base, "Site Checker"), nil
}

// freeDesktopPort keeps the usual address if it can, so that a bookmark works.
func freeDesktopPort() (int, error) {
	for port := desktopFirstPort; port < desktopFirstPort+desktopPorts; port++ {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			return port, listener.Close()
		}
	}
	return 0, fmt.Errorf("other programs use all the ports from %d to %d", desktopFirstPort, desktopFirstPort+desktopPorts-1)
}

func openDesktopLog(path string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.Size() > desktopMaxLogBytes {
		if err := os.Rename(path, path+".old"); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

// onlyThisComputer refuses requests that name another host. Otherwise a website
// could point its own domain at 127.0.0.1 and read the panel (DNS rebinding).
func onlyThisComputer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "localhost" && host != "127.0.0.1" {
			writeAPIError(w, http.StatusForbidden, "unknown_host", "open the panel at http://localhost")
			return
		}
		next.ServeHTTP(w, r)
	})
}
