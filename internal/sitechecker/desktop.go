package sitechecker

import (
	"bufio"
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
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	desktopFirstPort   = 8080
	desktopPorts       = 20
	desktopMaxLogBytes = 5 * 1024 * 1024
	desktopLockPause   = 500 * time.Millisecond
)

var errAlreadyRunning = errors.New("another copy of the program uses the data folder")

// DesktopMain runs Site Checker for one person on their own computer: no
// database, no settings to prepare, and the panel opens by itself.
func DesktopMain(version, commit, buildDate string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	setWindowTitle("Site Checker")
	err := runDesktop(ctx, version, commit, buildDate, os.Stdout, openInBrowser)
	if err == nil {
		return 0
	}
	fmt.Fprintf(os.Stdout, "\n  Site Checker had to stop.\n\n  %s\n\n  Press Enter to close this window.\n", err)
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	return 1
}

func runDesktop(ctx context.Context, version, commit, buildDate string, out io.Writer, open func(url string) error) error {
	dir, err := desktopDataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the data folder: %w", err)
	}
	if os.Getenv("SITE_CHECKER_NO_BROWSER") != "" {
		open = func(string) error { return nil }
	}

	addressFile := filepath.Join(dir, "address.txt")
	lock := filepath.Join(dir, "site-checker.lock")
	unlock, err := lockFile(lock)
	if errors.Is(err, errAlreadyRunning) {
		content, _ := os.ReadFile(addressFile)
		address := strings.TrimSpace(string(content))
		running := runningDesktopVersion(ctx, address)
		if running == "" || running == version {
			fmt.Fprintf(out, "\n  Site Checker is already running. The panel: %s\n", address)
			return open(address)
		}
		// Opening the panel of the old version would look like a failed update.
		fmt.Fprintf(out, desktopOtherVersion, strings.TrimPrefix(running, "v"), strings.TrimPrefix(version, "v"))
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
	err = runConfigured(ctx, cfg, version, commit, buildDate, func(string) {
		address := "http://localhost:" + strconv.Itoa(port)
		if err := os.WriteFile(addressFile, []byte(address+"\n"), 0o600); err != nil {
			logger.Warn("Failed to write the address", "error", err)
		}
		fmt.Fprintf(out, desktopWelcome, strings.TrimPrefix(version, "v"), address, dir)
		if err := open(address); err != nil {
			logger.Warn("Failed to open the browser", "error", err)
		}
	}, logger)
	if err != nil {
		logger.Error("Site Checker stopped with an error", "error", err)
	}
	return err
}

const desktopWelcome = `
  Site Checker %s is running.

  The panel:  %s
  It opens in your browser. If it does not, copy the address there.

  Keep this window open: your sites are checked while it is open.
  To stop the checks, close this window.

  Your sites and their history: %s
`

const desktopOtherVersion = `
  Site Checker %s is still open in another window.

  Close that window, and version %s starts here by itself.
  Your sites and their history stay.
`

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

func waitForLock(ctx context.Context, path string) (func(), error) {
	ticker := time.NewTicker(desktopLockPause)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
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
		"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "ALERT_WEBHOOK_URL", "PANEL_ENABLED", "PANEL_URL",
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
