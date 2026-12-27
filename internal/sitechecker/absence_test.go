package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var testNoon = time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)

func clockTimes(absences []Absence) []string {
	times := []string{}
	for _, absence := range absences {
		times = append(times, absence.Reason+" "+absence.From.Format("15:04")+"-"+absence.To.Format("15:04"))
	}
	return times
}

func TestAbsenceLogFollowsTheDay(t *testing.T) {
	path := filepath.Join(t.TempDir(), absenceFileName)
	logger := slog.New(slog.DiscardHandler)
	nothing := func(time.Time) []Absence { return []Absence{} }
	log := OpenAbsenceLog(path, true, nothing, testNoon, logger)
	at := func(hour, minute int) time.Time {
		return time.Date(2026, time.December, 26, hour, minute, 0, 0, time.UTC)
	}
	awake := func(from, to time.Time, watching, offline bool) {
		for now := from; now.Before(to); now = now.Add(absenceTick) {
			log.look(now, watching, offline)
		}
	}

	awake(at(12, 0), at(12, 51), true, false)
	// The computer sleeps, wakes up for a moment, and sleeps on.
	awake(at(14, 22), at(14, 23), true, false)
	awake(at(15, 58), at(16, 30), true, false)
	awake(at(16, 30), at(16, 45), true, true) // no internet
	awake(at(16, 45), at(17, 0), true, false)
	awake(at(17, 0), at(17, 1), true, true) // too short to matter
	awake(at(17, 1), at(17, 30), true, false)
	awake(at(17, 30), at(18, 0), false, false) // all sites are paused
	awake(at(19, 0), at(19, 10), false, false)
	awake(at(19, 10), at(19, 20), true, true) // offline, and then the lid closes
	awake(at(20, 0), at(20, 5), true, false)

	want := []string{"asleep 12:50-15:58", "offline 16:30-16:45", "offline 19:10-19:19", "asleep 19:19-20:00"}
	if got := clockTimes(log.Between(at(0, 0), at(23, 0))); !slices.Equal(got, want) {
		t.Errorf("absences = %q\nwant       %q", got, want)
	}
	if got := clockTimes(log.Between(at(13, 0), at(16, 35))); !slices.Equal(got, []string{"asleep 13:00-15:58", "offline 16:30-16:35"}) {
		t.Errorf("absences of a period = %q", got)
	}

	// The program was closed after its last look at 20:04, or killed: the file
	// knows the last minute either way.
	log.mu.Lock()
	log.saveLocked(at(20, 5))
	log.mu.Unlock()
	next := OpenAbsenceLog(path, true, nothing, at(22, 0), logger)
	if got := clockTimes(next.Between(at(20, 0), at(23, 0))); !slices.Equal(got, []string{"closed 20:04-22:00"}) {
		t.Errorf("after a restart = %q", got)
	}
	if empty := OpenAbsenceLog(path, false, nothing, at(23, 0), logger); len(empty.Between(at(22, 1), at(23, 0))) != 0 {
		t.Error("nothing was to be checked, so nothing was missed")
	}
	if old := OpenAbsenceLog(path, true, nothing, at(12, 0).AddDate(1, 0, 0), logger); len(old.absences) != 1 {
		t.Errorf("a year later the log still holds %+v", old.absences)
	}
}

func TestAbsenceLogSurvivesADamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), absenceFileName)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	known := []Absence{{From: testNoon.Add(-2 * time.Hour), To: testNoon.Add(-time.Hour), Reason: absenceUnknown}}
	log := OpenAbsenceLog(path, true, func(time.Time) []Absence { return known }, testNoon, slog.New(slog.DiscardHandler))
	if got := log.Between(testNoon.Add(-time.Hour*24), testNoon); len(got) != 1 {
		t.Errorf("absences = %+v", got)
	}
	if got := (*AbsenceLog)(nil).Between(testNoon, testNoon); got != nil {
		t.Errorf("a server has no log, got %+v", got)
	}
}

func TestAbsencesFromChecks(t *testing.T) {
	store := NewMonitorStore(NewNetworkPolicy(testCheckerConfig(t)))
	repo := NewInMemoryMonitorRepositoryFromStore(store)
	if repo.Watching() || len(repo.AbsencesFromChecks(testNoon)) != 0 {
		t.Fatal("no sites, no absences")
	}
	for index, address := range []string{"http://1.1.1.1/often", "http://1.1.1.1/rarely"} {
		monitor, err := store.Create(MonitorInput{URL: address, IntervalSeconds: 60 * (1 + index*59), TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		if index == 1 {
			continue
		}
		for minute := range 240 {
			if minute <= 71 || minute == 162 || minute >= 220 {
				store.checks[monitor.ID] = append(store.checks[monitor.ID], CheckRecord{CheckedAt: testNoon.Add(time.Duration(minute) * time.Minute)})
			}
		}
	}
	want := []string{"unknown 13:11-14:42", "unknown 14:42-15:40", "unknown 15:59-18:00"}
	if got := clockTimes(repo.AbsencesFromChecks(testNoon.Add(6 * time.Hour))); !repo.Watching() || !slices.Equal(got, want) {
		t.Errorf("absences = %q, want %q", got, want)
	}
}

type fakePower struct {
	battery, awake, broken atomic.Bool
}

func (p *fakePower) PluggedIn() bool { return !p.battery.Load() }
func (p *fakePower) StayAwake(stay bool) error {
	if p.broken.Load() {
		return errors.New("refused")
	}
	p.awake.Store(stay)
	return nil
}

func TestKeepAwake(t *testing.T) {
	path := filepath.Join(t.TempDir(), settingsFileName)
	if err := changeSettings(path, func(settings *storedSettings) {
		settings.Telegram = &storedTelegram{BotToken: testTelegramToken, ChatID: "42"}
	}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		power, watching := &fakePower{}, &atomic.Bool{}
		watching.Store(true)
		keeper := NewKeepAwake(path, power, watching.Load, slog.New(slog.DiscardHandler))
		done := make(chan struct{})
		ctx, stop := context.WithCancel(t.Context())
		go func() {
			defer close(done)
			keeper.Run(ctx)
		}()
		expect := func(when string, awake bool) {
			t.Helper()
			synctest.Wait()
			if power.awake.Load() != awake {
				t.Errorf("%s: awake = %t, want %t", when, !awake, awake)
			}
		}
		expect("by default", false)
		if err := keeper.Set(true); err != nil {
			t.Fatal(err)
		}
		expect("switched on", true)
		power.battery.Store(true)
		time.Sleep(awakeLookEvery)
		expect("on battery", false)
		power.battery.Store(false)
		power.broken.Store(true)
		time.Sleep(awakeLookEvery)
		expect("Windows refuses", false)
		power.broken.Store(false)
		time.Sleep(awakeLookEvery)
		expect("plugged in again", true)
		watching.Store(false)
		time.Sleep(awakeLookEvery)
		expect("nothing to check", false)
		watching.Store(true)
		time.Sleep(awakeLookEvery)
		expect("sites again", true)
		stop()
		<-done
		expect("closed", false)
	})
	if next := NewKeepAwake(path, &fakePower{}, nil, slog.New(slog.DiscardHandler)); !next.Enabled() {
		t.Error("the choice is gone after a restart")
	}
	settings, err := readSettings(path)
	if err != nil || settings.Telegram == nil || settings.Telegram.ChatID != "42" {
		t.Errorf("Telegram settings = %+v, error = %v", settings.Telegram, err)
	}
}

func TestKeepAwakeInThePanel(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	const path = "/api/v1/settings/keep-awake"
	read := func(resp *http.Response) string {
		t.Helper()
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	if resp := panelRequest(t, server, http.MethodPut, path, `{"enabled":true}`, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("a server took the setting: status = %d", resp.StatusCode)
	}
	if body := read(panelRequest(t, server, http.MethodGet, "/api/v1/settings", "", nil)); strings.Contains(body, "keep_awake") {
		t.Fatalf("settings of a server = %s", body)
	}
	handler.SetKeepAwake(NewKeepAwake(filepath.Join(t.TempDir(), settingsFileName), &fakePower{}, nil, slog.New(slog.DiscardHandler)))
	if body := read(panelRequest(t, server, http.MethodPut, path, `{"enabled":true}`, nil)); !strings.Contains(body, `"keep_awake":true`) {
		t.Fatalf("answer = %s", body)
	}
	if resp := panelRequest(t, server, http.MethodPut, path, `{"on":true}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestOverviewAndReportNameAbsences(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	now := time.Now().UTC()
	handler.service.WatchAbsences(&AbsenceLog{absences: []Absence{{From: now.Add(-3 * time.Hour), To: now.Add(-time.Hour), Reason: absenceAsleep}}})
	for _, path := range []string{"/api/v1/overview", "/api/v1/report"} {
		var answer struct {
			Absences []Absence `json:"absences"`
		}
		if err := json.NewDecoder(panelRequest(t, server, http.MethodGet, path, "", nil).Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		if len(answer.Absences) != 1 || answer.Absences[0].Reason != absenceAsleep {
			t.Errorf("%s: absences = %+v", path, answer.Absences)
		}
	}
}

type fakeAutostart struct {
	enabled bool
	broken  error
}

func (f *fakeAutostart) Enabled() bool { return f.enabled }

func (f *fakeAutostart) Set(enabled bool) error {
	if f.broken == nil {
		f.enabled = enabled
	}
	return f.broken
}

func TestAutostartInThePanel(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	put := func(body string) (int, string) {
		t.Helper()
		resp := panelRequest(t, server, http.MethodPut, "/api/v1/settings/start-with-computer", body, nil)
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(content)
	}
	if status, body := put(`{"enabled":true}`); status != http.StatusConflict || !strings.Contains(body, "autostart_unsupported") {
		t.Fatalf("a server: status = %d, body = %s", status, body)
	}
	start := &fakeAutostart{}
	handler.SetAutostart(start)
	if status, body := put(`{"enabled":true}`); status != http.StatusOK || !strings.Contains(body, `"starts_with_computer":true`) || !start.enabled {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if status, _ := put(`{"enabled":`); status != http.StatusBadRequest {
		t.Fatalf("broken body: status = %d", status)
	}
	start.broken = errors.New("no access")
	if status, body := put(`{"enabled":false}`); status != http.StatusInternalServerError || strings.Contains(body, "no access") {
		t.Fatalf("not saved: status = %d, body = %s", status, body)
	}
}
