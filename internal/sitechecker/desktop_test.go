package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// testShell notes what a person would see.
type testShell struct {
	opened chan string
	asked  chan string
	shown  chan desktopProgram
}

func newTestShell() *testShell {
	return &testShell{opened: make(chan string, 10), asked: make(chan string, 10), shown: make(chan desktopProgram, 10)}
}

func (s *testShell) Open(address string) error { s.opened <- address; return nil }

func (s *testShell) MakeRoom(_ int, _, running, version string) bool {
	s.asked <- running + " makes room for " + version
	return true
}

func (s *testShell) Run(ctx context.Context, program desktopProgram) error {
	s.shown <- program
	<-ctx.Done()
	return nil
}

func (s *testShell) Fail(error) {}

func TestDesktopStartsKeepsSitesAndRunsOnce(t *testing.T) {
	cleanConfigEnv(t)
	dir := t.TempDir()
	t.Setenv("SITE_CHECKER_DATA", dir)
	// Settings of a server on a developer's computer must not leak in.
	t.Setenv("DATABASE_URL", "postgres://user:pass@db.example.com/x")
	t.Setenv("APP_ROLE", "worker")

	version := desktopStart{version: "v1.2.3"}
	var program desktopProgram
	start := func() (address string, stop func()) {
		t.Helper()
		shell, done := newTestShell(), make(chan error, 1)
		go func() { done <- runDesktop(t.Context(), version, shell) }()
		select {
		case address = <-shell.opened:
		case err := <-done:
			t.Fatalf("the program stopped at once: %v", err)
		case <-time.After(20 * time.Second):
			t.Fatal("the panel did not open")
		}
		program = <-shell.shown
		return address, func() {
			t.Helper()
			program.quit()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			<-program.stopped
		}
	}
	call := func(method, url, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		content, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(content)
	}

	address, stop := start()
	if status, body := call(http.MethodGet, address+"/", ""); status != http.StatusOK || !strings.Contains(body, "<html") {
		t.Fatalf("panel: status = %d", status)
	}
	if _, body := call(http.MethodGet, address+"/api/v1/settings", ""); !strings.Contains(body, `"desktop":true`) || !strings.Contains(body, `"editable":true`) {
		t.Fatalf("settings = %s", body)
	}
	if status, body := call(http.MethodPost, address+"/api/v1/monitors", `{"url":"https://example.com/","interval_seconds":60,"timeout_seconds":1,"expected_status":200,"enabled":false}`); status != http.StatusCreated {
		t.Fatalf("add a site: status = %d, body = %s", status, body)
	}

	if glance, err := program.glance(t.Context()); err != nil || glance.mood != glanceQuiet || glance.text != "All checks are paused" {
		t.Fatalf("glance = %+v, error = %v", glance, err)
	}
	if program.messages() || !program.firstTime() || program.firstTime() {
		t.Fatal("the program has to say once where it is, and nobody gets messages yet")
	}

	// A second start opens the panel of the first one, unless the computer
	// started it.
	second := newTestShell()
	for _, start := range []desktopStart{version, {version: "v1.2.3", background: true}, {version: "v1.3.0", background: true}} {
		if err := runDesktop(t.Context(), start, second); err != nil {
			t.Fatal(err)
		}
	}
	if len(second.opened) != 1 || <-second.opened != address || len(second.asked) != 0 {
		t.Fatalf("the second starts: %d panels, %d questions", len(second.opened), len(second.asked))
	}
	stop()

	address, stop = start()
	defer stop()
	if _, body := call(http.MethodGet, address+"/api/v1/monitors", ""); !strings.Contains(body, "https://example.com/") {
		t.Fatalf("sites after a restart = %s", body)
	}
}

func TestDesktopInTheBackground(t *testing.T) {
	cleanConfigEnv(t)
	t.Setenv("SITE_CHECKER_DATA", t.TempDir())
	shell, done := newTestShell(), make(chan error, 1)
	go func() { done <- runDesktop(t.Context(), desktopStart{version: "v1.2.3", background: true}, shell) }()
	select {
	case program := <-shell.shown:
		program.quit()
	case <-time.After(20 * time.Second):
		t.Fatal("the program did not start")
	}
	if err := <-done; err != nil || len(shell.opened) != 0 {
		t.Fatalf("panels opened = %d, error = %v", len(shell.opened), err)
	}
}

func TestDesktopNewVersionReplacesTheOldOne(t *testing.T) {
	cleanConfigEnv(t)
	t.Setenv("SITE_CHECKER_DATA", t.TempDir())
	type program struct {
		*testShell
		cancel context.CancelFunc
		done   chan error
	}
	start := func(version string) program {
		ctx, cancel := context.WithCancel(t.Context())
		p := program{newTestShell(), cancel, make(chan error, 1)}
		go func() { p.done <- runDesktop(ctx, desktopStart{version: version}, p.testShell) }()
		return p
	}
	wait := func(what string, from chan string) string {
		t.Helper()
		select {
		case text := <-from:
			return text
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not happen", what)
			return ""
		}
	}
	stop := func(p program) {
		t.Helper()
		p.cancel()
		select {
		case err := <-p.done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the program did not stop")
		}
	}

	old := start("v1.2.3")
	wait("the first start", old.opened)
	impatient := start("v1.3.0")
	wait("the question", impatient.asked)
	stop(impatient)

	updated := start("v1.3.0")
	if asked := wait("the question", updated.asked); asked != "1.2.3 makes room for 1.3.0" {
		t.Fatalf("question = %q", asked)
	}
	select {
	case address := <-updated.opened:
		t.Fatalf("the new version opened %s of the old one", address)
	case <-time.After(2 * desktopLockPause):
	}
	stop(old)
	address := wait("the start of the new version", updated.opened)
	if version := runningDesktopVersion(t.Context(), address); version != "v1.3.0" {
		t.Fatalf("version = %q", version)
	}
	stop(updated)
	if version := runningDesktopVersion(t.Context(), address); version != "" {
		t.Fatalf("a closed program has version %q", version)
	}
}

func TestOnlyThisComputer(t *testing.T) {
	handler := onlyThisComputer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for host, want := range map[string]int{
		"localhost:8080": http.StatusNoContent, "127.0.0.1:8080": http.StatusNoContent, "localhost": http.StatusNoContent,
		"evil.example:8080": http.StatusForbidden, "localhost.evil.example": http.StatusForbidden, "": http.StatusForbidden,
	} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != want {
			t.Errorf("host %q: status = %d, want %d", host, recorder.Code, want)
		}
	}
}

func TestOpenPanelRefusesOtherWebsites(t *testing.T) {
	server, _ := newPanelTestServer(t, "")
	body := `{"url":"http://1.1.1.1/","interval_seconds":60,"timeout_seconds":5,"expected_status":200}`
	resp := panelRequest(t, server, http.MethodPost, "/api/v1/monitors", body, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("another website: status = %d, want 403", resp.StatusCode)
	}
	resp = panelRequest(t, server, http.MethodPost, "/api/v1/monitors", body, func(r *http.Request) { r.Header.Set("Origin", server.URL) })
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("the panel itself: status = %d, want 201", resp.StatusCode)
	}
}

func TestInternetConnection(t *testing.T) {
	online := false
	connection := &InternetConnection{targets: []string{"a:1", "b:1"}, dial: func(_ context.Context, _, address string) (net.Conn, error) {
		if online && address == "b:1" {
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		}
		return nil, errors.New("no route")
	}}
	silent, answered := CheckResult{Error: "timeout"}, CheckResult{StatusCode: 503, Error: "unexpected status 503"}
	if !connection.caused(t.Context(), silent) || !connection.Offline() {
		t.Fatal("no site and no service answers: this computer is offline")
	}
	if connection.caused(t.Context(), answered) || connection.Offline() {
		t.Fatal("an error page comes from the site and proves the connection")
	}
	online = true
	if connection.caused(t.Context(), silent) || connection.Offline() {
		t.Fatal("other services answer: the site is down")
	}
	if (*InternetConnection)(nil).caused(t.Context(), silent) {
		t.Fatal("a server never blames its own connection")
	}
}

func TestOfflineChecksLeaveNoTrace(t *testing.T) {
	policy := NewNetworkPolicy(testCheckerConfig(t))
	repo := NewInMemoryMonitorRepository(policy)
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("no such host") })}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := NewMonitorService(repo, NewChecker(client, testCheckerConfig(t), nil), NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger)
	service.WatchConnection(&InternetConnection{targets: []string{"a:1"}, dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("offline") }})
	monitor, err := repo.Create(t.Context(), MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := repo.ClaimDueJobs(t.Context(), 1, time.Minute, 3)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v, error = %v", jobs, err)
	}
	if err := repo.MarkJobPublished(t.Context(), jobs[0].PublicationClaim()); err != nil {
		t.Fatal(err)
	}
	acknowledged := false
	delivery := QueueDelivery{Job: CheckJobMessage{JobID: jobs[0].ID, MonitorID: monitor.ID, Attempt: 1}, Ack: func(context.Context) error { acknowledged = true; return nil }}
	if err := handleQueueDelivery(t.Context(), 1, service, delivery, time.Minute, logger); err != nil {
		t.Fatal(err)
	}
	if _, total, _ := repo.ListChecks(t.Context(), monitor.ID, 0, 10); total != 0 || !acknowledged || !service.Offline() {
		t.Fatalf("checks = %d, acknowledged = %t, offline = %t", total, acknowledged, service.Offline())
	}
	if _, total, _ := repo.ListIncidents(t.Context(), "", 0, 10); total != 0 {
		t.Fatal("an offline computer opened an incident")
	}
	next, err := repo.Get(t.Context(), monitor.ID)
	if err != nil || !next.NextCheckAt.After(time.Now()) {
		t.Fatalf("next check = %+v, error = %v", next.NextCheckAt, err)
	}
}

func TestConnectTelegramFromPanel(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{StorageType: storageTypeFile, DataDir: dir, AlertFailureThreshold: 3, UserAgent: "test"}
	var (
		mu      sync.Mutex
		blocked bool
		sent    int
	)
	telegram := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Host != "api.telegram.org" {
			t.Errorf("request to %s", r.URL.Host)
		}
		if blocked {
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"description":"Forbidden: bot was blocked by the user"}`))}, nil
		}
		sent++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{}}`))}, nil
	})
	client := &http.Client{Transport: telegram}
	server, handler := newPanelTestServer(t, "")
	put := func(body string) (int, string) {
		t.Helper()
		resp := panelRequest(t, server, http.MethodPut, "/api/v1/alerts/telegram", body, nil)
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(content), "AAE") {
			t.Fatalf("answer leaks the token: %s", content)
		}
		return resp.StatusCode, string(content)
	}
	input := `{"token":"` + testTelegramToken + `","chat_id":"42"}`
	if status, _ := put(input); status != http.StatusConflict {
		t.Fatalf("a server installation: status = %d, want 409", status)
	}

	apply := func(cfg Config) {
		handler.service.SetAlertPolicy(NewAlertPolicy(cfg))
		handler.SetAlertChannels(NewAlertChannels(cfg, client, nil))
		handler.SetPanelSettings(NewPanelSettings(cfg, "test"))
	}
	apply(cfg)
	handler.SetAlertSettings(&AlertSettings{path: filepath.Join(dir, settingsFileName), cfg: cfg, client: client, apply: apply})

	if status, body := put(`{"token":"nonsense","chat_id":"42"}`); status != http.StatusUnprocessableEntity {
		t.Fatalf("malformed token: status = %d, body = %s", status, body)
	}
	blocked = true
	if status, body := put(input); status != http.StatusBadGateway || !strings.Contains(body, "blocked by the user") {
		t.Fatalf("blocked bot: status = %d, body = %s", status, body)
	}
	if saved, err := loadAlertSettings(cfg); err != nil || saved.TelegramBotToken != "" {
		t.Fatalf("settings that do not work were saved, error = %v", err)
	}
	blocked = false
	if status, body := put(input); status != http.StatusOK || !strings.Contains(body, `"channels":["telegram"]`) || sent != 1 {
		t.Fatalf("status = %d, body = %s, sent = %d", status, body, sent)
	}
	if policy := handler.service.alertPolicy.Load(); !policy.Enabled || len(policy.Channels) != 1 {
		t.Fatalf("policy = %+v", policy)
	}
	saved, err := loadAlertSettings(cfg)
	if err != nil || saved.TelegramBotToken != testTelegramToken || saved.TelegramChatID != "42" {
		t.Fatalf("saved chat = %q, error = %v", saved.TelegramChatID, err)
	}
	if info, err := os.Stat(filepath.Join(dir, settingsFileName)); err != nil || info.Size() == 0 {
		t.Fatalf("settings file: %v", err)
	}

	resp := panelRequest(t, server, http.MethodDelete, "/api/v1/alerts/telegram", "", nil)
	var settings PanelSettings
	if err := json.NewDecoder(resp.Body).Decode(&settings); err != nil || settings.Alerts.Enabled {
		t.Fatalf("settings after disconnecting = %+v, error = %v", settings, err)
	}
	if saved, err := loadAlertSettings(cfg); err != nil || saved.TelegramBotToken != "" {
		t.Fatalf("the token stayed on disk, error = %v", err)
	}
}

// An update stops the program at any moment, also in the middle of a check.
func TestInterruptedCheckLeavesNoTrace(t *testing.T) {
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	logger := slog.New(slog.DiscardHandler)
	ctx, stop := context.WithCancel(t.Context())
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		stop()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	service := NewMonitorService(repo, NewChecker(client, testCheckerConfig(t), nil), NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger)
	service.WatchConnection(NewInternetConnection())
	monitor, err := repo.Create(t.Context(), MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := repo.ClaimDueJobs(t.Context(), 1, time.Minute, 3)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v, error = %v", jobs, err)
	}
	if err := repo.MarkJobPublished(t.Context(), jobs[0].PublicationClaim()); err != nil {
		t.Fatal(err)
	}
	delivery := QueueDelivery{Job: CheckJobMessage{JobID: jobs[0].ID, MonitorID: monitor.ID, Attempt: 1}, Ack: func(context.Context) error { return nil }}
	if err := handleQueueDelivery(ctx, 1, service, delivery, time.Minute, logger); err != nil {
		t.Fatal(err)
	}
	if _, total, _ := repo.ListChecks(t.Context(), monitor.ID, 0, 10); total != 0 {
		t.Fatal("the program counted its own stop as a failure of the site")
	}
	if _, total, _ := repo.ListIncidents(t.Context(), "", 0, 10); total != 0 || service.Offline() {
		t.Fatalf("incidents = %d, offline = %t", total, service.Offline())
	}
}
