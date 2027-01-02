package sitechecker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSilenceOfAProgram(t *testing.T) {
	service := NewMonitorService(NewInMemoryMonitorRepository(NewNetworkPolicy(Config{})), nil, NewMetrics("test", "test", "test", 0), AlertPolicy{FailureThreshold: 3}, discardLogger())
	now := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	ago := func(minutes float64) time.Time { return now.Add(-time.Duration(minutes * float64(time.Minute))) }
	service.WatchAbsences(&AbsenceLog{absences: []Absence{{From: ago(100), To: ago(60), Reason: absenceClosed}}})

	for name, test := range map[string]struct {
		signal  MonitorSignal
		known   bool
		trouble string
		since   time.Time
	}{
		"never called":    {MonitorSignal{WaitSeconds: 300}, false, "", time.Time{}},
		"just now":        {MonitorSignal{WaitSeconds: 300, LastAt: ago(0.5)}, true, "", time.Time{}},
		"a call was late": {MonitorSignal{WaitSeconds: 300, LastAt: ago(2.9)}, true, "", time.Time{}},
		// Three failed looks in a row are an outage, so the first one comes two
		// minutes before the end of the wait.
		"silent":                       {MonitorSignal{WaitSeconds: 300, LastAt: ago(3)}, true, errNoSignal, ago(3)},
		"nobody listened":              {MonitorSignal{WaitSeconds: 3600, LastAt: ago(101)}, true, errNoSignal, ago(101)},
		"nobody listened for a while":  {MonitorSignal{WaitSeconds: 3900, LastAt: ago(101)}, true, "", time.Time{}},
		"silent during a pause":        {MonitorSignal{WaitSeconds: 300, LastAt: ago(50), ResumedAt: ago(1)}, true, "", time.Time{}},
		"silent since a pause":         {MonitorSignal{WaitSeconds: 300, LastAt: ago(50), ResumedAt: ago(4)}, true, errNoSignal, ago(50)},
		"it runs, but something fails": {MonitorSignal{WaitSeconds: 300, LastAt: ago(0.5), Problem: "prices stand still", ProblemSince: ago(7)}, true, "reported: prices stand still", ago(7)},
	} {
		t.Run(name, func(t *testing.T) {
			result, known := service.lookAtSignal(Monitor{ID: "mon_1", URL: "signal:Bot", Signal: &test.signal}, now)
			if known != test.known || result.Error != test.trouble || result.Healthy != (test.known && test.trouble == "") || !result.FailingSince.Equal(test.since) {
				t.Fatalf("known = %t, result = %+v", known, result)
			}
		})
	}
	if wait := (MonitorSignal{WaitSeconds: 300}).silentAfter(10); wait != 150*time.Second {
		t.Fatalf("a high threshold must not make every call late: %s", wait)
	}
}

// TestSignalStory follows a program from its first call to a message about its
// silence and to the message that it is back.
func TestSignalStory(t *testing.T) {
	dir := t.TempDir()
	repo := openTestFileRepository(t, dir)
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 3}
	service := NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), policy, discardLogger())
	bot, err := repo.CreateSignal(t.Context(), SignalInput{Name: " Price  bot ", WaitSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	if bot.URL != "signal:Price bot" || len(bot.Signal.Code) < 24 {
		t.Fatalf("monitor = %+v, signal = %+v", bot, bot.Signal)
	}
	look := func() Monitor {
		t.Helper()
		monitor, err := repo.Get(t.Context(), bot.ID)
		if err != nil {
			t.Fatal(err)
		}
		if monitor.NextCheckAt.After(time.Now()) {
			if _, _, err := repo.CreateManualJob(t.Context(), bot.ID); err != nil {
				t.Fatal(err)
			}
		}
		jobs, err := service.ClaimDueJobs(t.Context(), 1, time.Minute, 5)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs = %+v, error = %v", jobs, err)
		}
		if err := service.MarkJobPublished(t.Context(), jobs[0].PublicationClaim()); err != nil {
			t.Fatal(err)
		}
		delivery := QueueDelivery{
			Job: CheckJobMessage{JobID: jobs[0].ID, MonitorID: bot.ID, Attempt: jobs[0].Attempt + 1},
			Ack: func(_ context.Context) error { return nil }, Nack: func(_ context.Context, _ bool) error { return nil },
		}
		if err := handleQueueDelivery(t.Context(), 1, service, delivery, time.Minute, discardLogger()); err != nil {
			t.Fatal(err)
		}
		if monitor, err = repo.Get(t.Context(), bot.ID); err != nil {
			t.Fatal(err)
		}
		return monitor
	}
	silentFor := func(silence time.Duration) {
		repo.store.mu.Lock()
		defer repo.store.mu.Unlock()
		monitor := repo.store.byID[bot.ID]
		signal := *monitor.Signal
		signal.LastAt = signal.LastAt.Add(-silence)
		monitor.Signal = &signal
		repo.store.byID[bot.ID] = monitor
	}

	if monitor := look(); !monitor.LastCheckedAt.IsZero() || monitor.UpdatedAt.Equal(bot.UpdatedAt) {
		t.Fatalf("before the first call there is nothing to look at: %+v", monitor)
	}
	call := func(problem string) {
		t.Helper()
		if err := repo.ReceiveSignal(t.Context(), bot.Signal.Code, problem); err != nil {
			t.Fatal(err)
		}
	}
	call("")
	if monitor := look(); monitor.LastCheckedAt.IsZero() || monitor.LastError != "" {
		t.Fatalf("the first call did not count: %+v", monitor)
	}

	silentFor(10 * time.Minute)
	for range 3 {
		look()
	}
	events, err := repo.ClaimAlerts(t.Context(), 5, time.Minute, 5)
	if err != nil || len(events) != 1 || events[0].Payload.Error != errNoSignal || time.Since(events[0].Payload.StartedAt) < 10*time.Minute {
		t.Fatalf("events = %+v, error = %v", events, err)
	}
	if err := repo.MarkAlertDelivered(t.Context(), events[0].ID, events[0].LeaseToken); err != nil {
		t.Fatal(err)
	}

	call("")
	if monitor, _ := repo.Get(t.Context(), bot.ID); monitor.NextCheckAt.After(time.Now()) {
		t.Fatal("the good news waits for the next minute")
	}
	look()
	if events, err = repo.ClaimAlerts(t.Context(), 5, time.Minute, 5); err != nil || len(events) != 1 || events[0].Payload.EventType != alertEventIncidentRecovery {
		t.Fatalf("events = %+v, error = %v", events, err)
	}

	call("the database does not answer")
	if monitor := look(); monitor.LastError != "reported: the database does not answer" {
		t.Fatalf("error = %q", monitor.LastError)
	}

	// The address and the last call survive a restart.
	repo.Close()
	again := openTestFileRepository(t, dir)
	if err := again.ReceiveSignal(t.Context(), bot.Signal.Code, ""); err != nil {
		t.Fatal(err)
	}
	if months, err := again.store.Month(time.Now().Format(monthLayout), time.Local, 3, time.Now()); err != nil || len(months) != 0 {
		t.Fatalf("a client gets a report about a program: %+v, %v", months, err)
	}
}

func TestSignalAPI(t *testing.T) {
	server, handler := newPanelTestServer(t, testPanelAPIKey)
	ask := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		resp := panelRequest(t, server, method, path, body, func(r *http.Request) {
			if strings.HasPrefix(path, "/api/") {
				r.Header.Set("X-API-Key", testPanelAPIKey)
			}
		})
		content, _ := io.ReadAll(resp.Body)
		var answer map[string]any
		_ = json.Unmarshal(content, &answer)
		return resp.StatusCode, answer
	}
	if status := panelRequest(t, server, http.MethodPost, "/api/v1/signals", `{}`, nil).StatusCode; status != http.StatusUnauthorized {
		t.Fatalf("status without a key = %d", status)
	}
	status, created := ask(http.MethodPost, "/api/v1/signals", `{"name":"Backup","wait_seconds":93600}`)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, answer = %v", status, created)
	}
	id, code := created["id"].(string), created["signal"].(map[string]any)["code"].(string)

	for name, test := range map[string]struct {
		method, path, body string
		status             int
	}{
		"the same name":       {http.MethodPost, "/api/v1/signals", `{"name":"Backup","wait_seconds":300}`, http.StatusConflict},
		"no name":             {http.MethodPost, "/api/v1/signals", `{"name":"  ","wait_seconds":300}`, http.StatusBadRequest},
		"a long name":         {http.MethodPost, "/api/v1/signals", `{"name":"` + strings.Repeat("a", 61) + `","wait_seconds":300}`, http.StatusBadRequest},
		"hardly any patience": {http.MethodPost, "/api/v1/signals", `{"name":"Fast","wait_seconds":60}`, http.StatusBadRequest},
		"a site as a signal":  {http.MethodPost, "/api/v1/monitors", `{"url":"signal:Other","interval_seconds":60,"timeout_seconds":5,"expected_status":200}`, http.StatusBadRequest},
		"a signal as a site":  {http.MethodPatch, "/api/v1/monitors/" + id, `{"url":"https://example.com/"}`, http.StatusBadRequest},
		"nobody":              {http.MethodPut, "/api/v1/signals/mon_none", `{"name":"Other","wait_seconds":300}`, http.StatusNotFound},
		"a pause":             {http.MethodPatch, "/api/v1/monitors/" + id, `{"pause_minutes":60}`, http.StatusOK},
		"the end of a pause":  {http.MethodPatch, "/api/v1/monitors/" + id, `{"enabled":true}`, http.StatusOK},
		"a wrong address":     {http.MethodGet, "/ping/" + strings.ToUpper(code), "", http.StatusNotFound},
		"no code":             {http.MethodGet, "/ping/", "", http.StatusNotFound},
		"another method":      {http.MethodDelete, "/ping/" + code, "", http.StatusMethodNotAllowed},
		"HEAD":                {http.MethodHead, "/ping/" + code, "", http.StatusOK},
	} {
		if status, answer := ask(test.method, test.path, test.body); status != test.status {
			t.Errorf("%s: status = %d, want %d: %v", name, status, test.status, answer)
		}
	}

	signal := func() *MonitorSignal {
		monitor, err := handler.service.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return monitor.Signal
	}
	if status, _ := ask(http.MethodPost, "/ping/"+code+"/fail", "  the disk\n is \x00full. "); status != http.StatusOK || signal().Problem != "the disk is full" || signal().ProblemSince.IsZero() {
		t.Fatalf("status = %d, signal = %+v", status, signal())
	}
	since := signal().ProblemSince
	if ask(http.MethodPost, "/ping/"+code+"/fail", strings.Repeat("ї", 5000)); len([]rune(signal().Problem)) > longestSignalProblem || !signal().ProblemSince.Equal(since) {
		t.Fatalf("signal = %+v", signal())
	}
	if status, _ := ask(http.MethodGet, "/ping/"+code, ""); status != http.StatusOK || signal().Problem != "" || !signal().ProblemSince.IsZero() {
		t.Fatalf("status = %d, signal = %+v", status, signal())
	}
	if status, answer := ask(http.MethodPut, "/api/v1/signals/"+id, `{"name":"Night backup","wait_seconds":3600}`); status != http.StatusOK || answer["url"] != "signal:Night backup" || signal().Code != code || signal().LastAt.IsZero() {
		t.Fatalf("status = %d, answer = %v", status, answer)
	}
	if _, settings := ask(http.MethodGet, "/api/v1/settings", ""); settings["signals"] != true {
		t.Fatalf("settings = %v", settings)
	}
}

func TestTelegramWordsAboutSignals(t *testing.T) {
	now := time.Date(2026, time.December, 28, 14, 0, 0, 0, time.UTC)
	english := telegramWriter{botLanguage: botLanguages[0], listens: true, owner: func(string) string { return "" }}
	ukrainian := telegramWriter{botLanguage: botLanguages[1], listens: true, owner: func(string) string { return "" }}
	const since = `<tg-time unix="1798465860" format="t">13:51 UTC</tg-time>`
	outage := AlertPayload{EventType: alertEventIncidentFailure, MonitorID: "mon_1", URL: "signal:Price bot", Error: errNoSignal, ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: now.Add(-9 * time.Minute), CheckedAt: now}
	problem := outage
	problem.Error = "reported: ціни <стоять>"
	back := outage
	back.EventType, back.Error, back.ResolvedAt = alertEventIncidentRecovery, "", now
	for name, test := range map[string]struct {
		writer  telegramWriter
		payload AlertPayload
		want    string
		buttons []string
	}{
		"silent":               {english, outage, "🔴 <b>Price bot is down</b>\nNo signal since " + since + ".", []string{"I am on it"}},
		"silent, in Ukrainian": {ukrainian, outage, "🔴 <b>Price bot не працює</b>\nНемає сигналу з " + since + ".", []string{"Беру в роботу"}},
		"a problem":            {ukrainian, problem, "🔴 <b>Price bot не працює</b>\nЦіни &lt;стоять&gt; з " + since + ".", []string{"Беру в роботу"}},
		"back":                 {ukrainian, back, "🟢 <b>Price bot знову працює</b>\nНе працював 9 хвилин, з " + since + ` до <tg-time unix="1798466400" format="t">14:00 UTC</tg-time>.`, nil},
	} {
		card := test.writer.alertCard([]AlertPayload{test.payload})
		var buttons []string
		for _, action := range card.actions {
			buttons = append(buttons, action.Text)
		}
		if card.text != test.want || !slices.Equal(buttons, test.buttons) || len(card.buttons) > 0 {
			t.Errorf("%s:\n%s\nbuttons = %v", name, card.text, buttons)
		}
	}

	item := func(change func(*MonitorOverview)) MonitorOverview {
		item := MonitorOverview{
			Monitor: Monitor{
				ID: "mon_1", URL: "signal:Price bot", Enabled: true, IntervalSeconds: 60, TimeoutSeconds: 5, LastCheckedAt: now, UpdatedAt: now,
				Signal: &MonitorSignal{WaitSeconds: 300, LastAt: now.Add(-9 * time.Minute)},
			},
			Stats: newPeriodStats(1440, 0, 0),
		}
		if change != nil {
			change(&item)
		}
		return item
	}
	waiting := item(func(item *MonitorOverview) {
		item.Monitor.LastCheckedAt, item.Monitor.Signal, item.Stats = time.Time{}, &MonitorSignal{WaitSeconds: 300}, PeriodStats{}
	})
	site := MonitorOverview{Monitor: Monitor{ID: "mon_2", URL: "https://a.example/", Enabled: true, IntervalSeconds: 60, TimeoutSeconds: 5, LastCheckedAt: now, UpdatedAt: now, LastLatencyMS: 90, LastStatusCode: 200}, Stats: newPeriodStats(1440, 0, 90)}
	for name, test := range map[string]struct{ got, want string }{
		"alone":           {english.statusCard([]MonitorOverview{item(nil)}, 3, now).text, "🟢 <b>Price bot is up</b>\nThe last signal came at " + since + "."},
		"alone and new":   {ukrainian.statusCard([]MonitorOverview{waiting}, 3, now).text, "<b>🔵 Price bot: чекаю на перший сигнал</b>"},
		"among the sites": {english.statusCard([]MonitorOverview{item(nil), site}, 3, now).text, "🟢 <b>All 2 sites are up</b>\n2,880 checks in the last 7 days, none failed.\n\n<blockquote expandable>🟢 Price bot: 100% up, signal at " + since + "\n🟢 a.example: 100% up, 90 ms</blockquote>"},
		"its own card":    {ukrainian.siteCard(item(nil), nil, 3, now).text, "🟢 <b>Price bot працює</b>\nОстанній сигнал був о " + since + ".\nДоступність за 7 днів: 100%.\nНапишу, якщо сигналу не буде 5 хвилин.\n\nЗбоїв ще не було."},
		"a new card":      {english.siteCard(waiting, nil, 3, now).text, "<b>🔵 Price bot: waiting for the first signal</b>\nThe program has not called its address yet.\nYou get a message if no signal comes for 5 minutes.\n\nNo outages so far."},
	} {
		if test.got != test.want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, test.got, test.want)
		}
	}
	if rows := english.siteCard(item(nil), nil, 3, now).rows; len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].Text != "Pause for an hour" {
		t.Errorf("rows = %+v", rows)
	}
}
