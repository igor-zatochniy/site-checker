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

func TestDesktopStartsKeepsSitesAndRunsOnce(t *testing.T) {
	cleanConfigEnv(t)
	dir := t.TempDir()
	t.Setenv("SITE_CHECKER_DATA", dir)
	// Settings of a server on a developer's computer must not leak in.
	t.Setenv("DATABASE_URL", "postgres://user:pass@db.example.com/x")
	t.Setenv("APP_ROLE", "worker")

	start := func() (address string, stop func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		opened, done := make(chan string, 1), make(chan error, 1)
		go func() {
			done <- runDesktop(ctx, "v1.2.3", "none", "unknown", io.Discard, func(url string) error { opened <- url; return nil })
		}()
		select {
		case address = <-opened:
		case err := <-done:
			t.Fatalf("the program stopped at once: %v", err)
		case <-time.After(20 * time.Second):
			t.Fatal("the panel did not open")
		}
		return address, func() {
			t.Helper()
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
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

	// A second start opens the panel of the first one.
	var second string
	if err := runDesktop(t.Context(), "v1.2.3", "none", "unknown", io.Discard, func(url string) error { second = url; return nil }); err != nil || second != address {
		t.Fatalf("second start opened %q, error = %v, want %q", second, err, address)
	}
	stop()

	address, stop = start()
	defer stop()
	if _, body := call(http.MethodGet, address+"/api/v1/monitors", ""); !strings.Contains(body, "https://example.com/") {
		t.Fatalf("sites after a restart = %s", body)
	}
}

func TestDesktopNewVersionWaitsForTheOldOne(t *testing.T) {
	cleanConfigEnv(t)
	t.Setenv("SITE_CHECKER_DATA", t.TempDir())
	type program struct {
		cancel context.CancelFunc
		opened chan string
		done   chan error
		words  chan string
	}
	start := func(version string) program {
		ctx, cancel := context.WithCancel(t.Context())
		p := program{cancel, make(chan string, 1), make(chan error, 1), make(chan string, 10)}
		go func() {
			p.done <- runDesktop(ctx, version, "none", "unknown", writerFunc(func(text []byte) { p.words <- string(text) }),
				func(url string) error { p.opened <- url; return nil })
		}()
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
	wait("the explanation", impatient.words)
	stop(impatient)

	updated := start("v1.3.0")
	if words := wait("the explanation", updated.words); !strings.Contains(words, "1.2.3 is still open") || !strings.Contains(words, "1.3.0 starts here by itself") {
		t.Fatalf("explanation = %q", words)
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

type writerFunc func([]byte)

func (f writerFunc) Write(text []byte) (int, error) {
	f(text)
	return len(text), nil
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
