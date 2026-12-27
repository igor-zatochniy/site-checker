package sitechecker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTestFileRepository(t *testing.T, dir string) *FileMonitorRepository {
	t.Helper()
	repo, err := OpenFileMonitorRepository(dir, NewNetworkPolicy(testCheckerConfig(t)), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repo.Close)
	return repo
}

func TestFileRepositoryBehavesLikeOthers(t *testing.T) {
	assertAlertStory(t, t.Context(), openTestFileRepository(t, t.TempDir()))
	assertOverviewRepository(t, t.Context(), openTestFileRepository(t, t.TempDir()))
}

func TestFileRepositoryKeepsEverythingAfterRestart(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 2}
	repo := openTestFileRepository(t, dir)
	create := func(url string) Monitor {
		t.Helper()
		monitor, err := repo.Create(ctx, MonitorInput{URL: url, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		return monitor
	}
	shop, gone := create("http://1.1.1.1/shop"), create("http://1.1.1.1/gone")
	addTestCheck(t, ctx, repo, gone, true, 10, policy)
	addTestCheck(t, ctx, repo, shop, true, 120, policy)
	addTestCheck(t, ctx, repo, shop, false, 5, policy)
	addTestCheck(t, ctx, repo, shop, false, 5, policy)
	if err := repo.Delete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	// The program stops while a message is on its way and a job is running.
	if events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5); err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, error = %v", events, err)
	}
	if _, _, err := repo.CreateManualJob(ctx, shop.ID); err != nil {
		t.Fatal(err)
	}
	repo.Close()

	repo = openTestFileRepository(t, dir)
	monitors, total, err := repo.List(ctx, 0, 10)
	if err != nil || total != 1 || monitors[0].ID != shop.ID || monitors[0].LastError == "" {
		t.Fatalf("monitors = %+v, error = %v", monitors, err)
	}
	if monitors[0].UpdatedAt.Before(shop.UpdatedAt) {
		t.Fatal("the time without the program must not count as missed checks")
	}
	checks, total, err := repo.ListChecks(ctx, shop.ID, 0, 10)
	if err != nil || total != 3 || checks[0].Success || !checks[2].Success || checks[2].LatencyMS != 120 || checks[0].Error == "" {
		t.Fatalf("checks = %+v, error = %v", checks, err)
	}
	open, _, err := repo.ListIncidents(ctx, incidentStatusOpen, 0, 10)
	if err != nil || len(open) != 1 || open[0].FailureCount != 2 || open[0].AlertCount != 1 {
		t.Fatalf("incidents = %+v, error = %v", open, err)
	}
	events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
	if err != nil || len(events) != 1 || events[0].Payload.URL != shop.URL {
		t.Fatalf("the unsent message is lost: %+v, error = %v", events, err)
	}
	if err := repo.MarkAlertDelivered(ctx, events[0].ID, events[0].LeaseToken); err != nil {
		t.Fatal(err)
	}
	// The site is checked again and the same incident ends.
	addTestCheck(t, ctx, repo, monitors[0], true, 90, policy)
	events, err = repo.ClaimAlerts(ctx, 10, time.Minute, 5)
	if err != nil || len(events) != 1 || events[0].Payload.EventType != alertEventIncidentRecovery || events[0].IncidentID != open[0].ID {
		t.Fatalf("events after the restart = %+v, error = %v", events, err)
	}
}

func TestFileRepositorySavesWithoutClosing(t *testing.T) {
	dir := t.TempDir()
	repo := openTestFileRepository(t, dir)
	if _, err := repo.Create(t.Context(), MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if state, _, err := readState(filepath.Join(dir, stateFileName)); err == nil && len(state.Monitors) == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a new site must reach the disk right away")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFileRepositorySurvivesDamagedFiles(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	repo := openTestFileRepository(t, dir)
	monitor, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	addTestCheck(t, ctx, repo, monitor, true, 10, AlertPolicy{})
	repo.Close()
	openTestFileRepository(t, dir).Close() // makes the backup

	journal := filepath.Join(dir, "checks", time.Now().UTC().Format(time.DateOnly)+journalExtension)
	appendFile(t, journal, `{"t":17,"m":"`)
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte(`{"version":1,"monit`), 0o600); err != nil {
		t.Fatal(err)
	}
	repo = openTestFileRepository(t, dir)
	addTestCheck(t, ctx, repo, monitor, true, 20, AlertPolicy{})
	repo.Close()
	repo = openTestFileRepository(t, dir)
	if checks, total, err := repo.ListChecks(ctx, monitor.ID, 0, 10); err != nil || total != 2 {
		t.Fatalf("checks = %+v, error = %v", checks, err)
	}
	if damaged, err := filepath.Glob(filepath.Join(dir, "sites.damaged-*.json")); err != nil || len(damaged) != 1 {
		t.Fatalf("the damaged file must stay: %v, error = %v", damaged, err)
	}
	repo.Close()

	// Nothing left to restore from: the program must stop, not start empty.
	for _, name := range []string{stateFileName, stateBackupFileName} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`broken`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := OpenFileMonitorRepository(dir, NewNetworkPolicy(testCheckerConfig(t)), logger); err == nil {
		t.Fatal("damaged data must not look like an empty list")
	}
	content, err := json.Marshal(storedState{Version: stateVersion + 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFileName), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileMonitorRepository(dir, NewNetworkPolicy(testCheckerConfig(t)), logger); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("error for newer data = %v", err)
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckJournalForgetsOldDays(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, time.December, 25, 23, 59, 0, 0, time.UTC)
	for _, day := range []string{"2026-11-01", "2026-11-23", "2026-12-24"} {
		if err := os.WriteFile(filepath.Join(dir, day+journalExtension), []byte(`{"t":1798000000000000,"m":"`+day+`","ok":true,"ms":1}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	var loaded []string
	journal, err := openCheckJournal(dir, now, func(record CheckRecord) { loaded = append(loaded, record.MonitorID) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(loaded, " ") != "2026-11-23 2026-12-24" {
		t.Fatalf("loaded = %v", loaded)
	}
	for _, moment := range []time.Time{now, now.Add(2 * time.Minute)} {
		if err := journal.Append(CheckRecord{MonitorID: "mon", Success: true, CheckedAt: moment}); err != nil {
			t.Fatal(err)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if got := strings.Join(names, " "); got != "2026-12-24.jsonl 2026-12-25.jsonl 2026-12-26.jsonl notes.txt" {
		t.Fatalf("files = %s", got)
	}
}

func TestFileStorageConfig(t *testing.T) {
	for name, test := range map[string]struct {
		env   map[string]string
		valid bool
	}{
		"messages without PostgreSQL": {map[string]string{"DATA_DIR": "data", "TELEGRAM_BOT_TOKEN": testTelegramToken, "TELEGRAM_CHAT_ID": "1"}, true},
		"no folder":                   {map[string]string{}, false},
		"split roles":                 {map[string]string{"DATA_DIR": "data", "APP_ROLE": "api"}, false},
		"production":                  {map[string]string{"DATA_DIR": "data", "APP_ENV": "production"}, true},
		"a queue somewhere else":      {map[string]string{"DATA_DIR": "data", "RABBITMQ_URL": "amqp://queue.example"}, false},
		"HTTPS":                       {map[string]string{"DATA_DIR": "data", "APP_ENV": "production", "HTTPS_DOMAIN": "checks.example.com"}, true},
		"an address, not a domain":    {map[string]string{"DATA_DIR": "data", "HTTPS_DOMAIN": "https://checks.example.com"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			cleanConfigEnv(t)
			t.Setenv("STORAGE_TYPE", storageTypeFile)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			if _, err := LoadConfig(); (err == nil) != test.valid {
				t.Fatalf("error = %v, want valid = %t", err, test.valid)
			}
		})
	}
}

var _ interface {
	OverviewRepository
	AlertOutboxRepository
	AlertTroubleRepository
	QueuedJobRecoveryRepository
	Ping(context.Context) error
} = (*FileMonitorRepository)(nil)
