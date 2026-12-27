package sitechecker

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const testPingAddress = "https://hc-ping.com/5b1c-secret"

func TestHeartbeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), settingsFileName)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		calls, status, inTime := 0, http.StatusOK, true
		var broken error
		change := func(edit func()) {
			mu.Lock()
			defer mu.Unlock()
			edit()
		}
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.String() != testPingAddress || r.Method != http.MethodGet {
				t.Errorf("request to %s", r.URL)
			}
			calls++
			if broken != nil {
				return nil, broken
			}
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("OK"))}, nil
		})}
		policy := NewNetworkPolicy(testCheckerConfig(t))
		open := func() *Heartbeat {
			return NewHeartbeat(path, policy, client, "test", func(time.Time) bool { mu.Lock(); defer mu.Unlock(); return inTime }, slog.New(slog.DiscardHandler))
		}
		heartbeat := open()
		for _, address := range []string{"", "hc-ping.com/5b1c", "ftp://hc-ping.com/5b1c", "http://localhost/5b1c", "http://127.0.0.1/", "https://user:password@hc-ping.com/"} {
			if err := heartbeat.Connect(t.Context(), address); !errors.Is(err, errInvalidHeartbeat) {
				t.Fatalf("%q: error = %v", address, err)
			}
		}
		status = http.StatusNotFound
		if err := heartbeat.Connect(t.Context(), testPingAddress); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("error = %v", err)
		}
		if status := open().Status(); status.Service != "" {
			t.Fatalf("an address that does not work was saved: %+v", status)
		}
		status = http.StatusOK
		if err := heartbeat.Connect(t.Context(), testPingAddress); err != nil {
			t.Fatal(err)
		}
		if status := heartbeat.Status(); status.Service != "hc-ping.com" || status.SentAt == nil || status.Error != "" {
			t.Fatalf("status = %+v", status)
		}

		// After a restart the signals go on, but only while the checks run.
		heartbeat = open()
		change(func() { calls = 0 })
		go heartbeat.Run(t.Context())
		pass := func(minutes time.Duration) {
			time.Sleep(minutes * time.Minute)
			synctest.Wait()
		}
		pass(5)
		if calls != 5 || heartbeat.Status().SentAt == nil {
			t.Fatalf("calls = %d, status = %+v", calls, heartbeat.Status())
		}
		change(func() { inTime = false })
		pass(5)
		if calls != 5 || heartbeat.Status().Error == "" {
			t.Fatalf("a server that does not check says that it is fine: calls = %d, status = %+v", calls, heartbeat.Status())
		}
		change(func() { inTime, broken = true, errors.New("no route to host") })
		pass(1)
		if status := heartbeat.Status(); calls != 6 || !strings.Contains(status.Error, "no route to host") || strings.Contains(status.Error, "secret") {
			t.Fatalf("calls = %d, status = %+v", calls, status)
		}
		change(func() { broken = nil })
		pass(1)
		if status := heartbeat.Status(); calls != 7 || status.Error != "" {
			t.Fatalf("calls = %d, status = %+v", calls, status)
		}
		if err := heartbeat.Disconnect(); err != nil {
			t.Fatal(err)
		}
		pass(5)
		if status := heartbeat.Status(); calls != 7 || status.Service != "" || open().Status().Service != "" {
			t.Fatalf("calls = %d, status = %+v", calls, status)
		}
	})
}

func TestChecksInTime(t *testing.T) {
	repo := openTestFileRepository(t, t.TempDir())
	now := time.Now()
	if !repo.ChecksInTime(now.Add(time.Hour)) {
		t.Fatal("without sites nothing is late")
	}
	monitor, err := repo.Create(t.Context(), MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 3600, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	if !repo.ChecksInTime(now.Add(checksPatience-time.Minute)) || repo.ChecksInTime(now.Add(checksPatience+time.Minute)) {
		t.Fatal("a site that nobody checks must count as late after a while")
	}
	jobs, err := repo.ClaimDueJobs(t.Context(), 1, time.Minute, 5)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v, error = %v", jobs, err)
	}
	lease, err := repo.MarkJobProcessing(t.Context(), monitor.ID, jobs[0].ID, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCheck(t.Context(), CheckRecord{MonitorID: monitor.ID, JobID: jobs[0].ID, Success: true, CheckedAt: now}, lease, AlertPolicy{}); err != nil {
		t.Fatal(err)
	}
	if !repo.ChecksInTime(now.Add(time.Hour)) || repo.ChecksInTime(now.Add(time.Hour+2*checksPatience)) {
		t.Fatal("the next check comes in an hour")
	}
	paused := false
	if _, err := repo.Update(t.Context(), monitor.ID, MonitorPatch{Enabled: &paused}); err != nil {
		t.Fatal(err)
	}
	if !repo.ChecksInTime(now.Add(24 * time.Hour)) {
		t.Fatal("a paused site is not late")
	}
}

func TestHeartbeatInThePanel(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	resp := panelRequest(t, server, http.MethodPut, "/api/v1/settings/heartbeat", `{"url":"`+testPingAddress+`"}`, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	status := http.StatusBadGateway
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	handler.SetHeartbeat(NewHeartbeat(filepath.Join(t.TempDir(), settingsFileName), NewNetworkPolicy(testCheckerConfig(t)), client, "test", func(time.Time) bool { return true }, handler.logger))
	for _, step := range []struct {
		method, body string
		reply        int
		want         int
		text         string
	}{
		{http.MethodPut, `{"url":"nonsense"}`, 200, http.StatusUnprocessableEntity, "invalid_heartbeat"},
		{http.MethodPut, `{"url":"` + testPingAddress + `"}`, 500, http.StatusBadGateway, "status 500"},
		{http.MethodPut, `{"url":" ` + testPingAddress + ` "}`, 200, http.StatusOK, `"service":"hc-ping.com"`},
		{http.MethodDelete, "", 200, http.StatusOK, `"heartbeat":{}`},
	} {
		status = step.reply
		resp := panelRequest(t, server, step.method, "/api/v1/settings/heartbeat", step.body, nil)
		content, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != step.want || !strings.Contains(string(content), step.text) || strings.Contains(string(content), "secret") {
			t.Fatalf("%s %s: status = %d, body = %s, error = %v", step.method, step.body, resp.StatusCode, content, err)
		}
	}
}
