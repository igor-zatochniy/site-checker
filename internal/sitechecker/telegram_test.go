package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const testTelegramToken = "123456789:AAE-test-token-for-unit-tests"

type deliverFunc func(event AlertOutboxEvent) error

func (f deliverFunc) Send(_ context.Context, events ...AlertOutboxEvent) error {
	for _, event := range events {
		if err := f(event); err != nil {
			return err
		}
	}
	return nil
}

func newTestTelegramSender(t *testing.T, handler http.HandlerFunc) *TelegramSender {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewTelegramClient("test", server.Client())
	client.baseURL = server.URL
	return NewTelegramSender(testTelegramToken, "-1001234567890", "https://status.example.com", client)
}

func TestTelegramSenderSendsPicture(t *testing.T) {
	var (
		path string
		form *multipart.Form
	)
	sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		form = r.MultipartForm
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	if err := sender.Send(t.Context(), AlertOutboxEvent{Payload: AlertPayload{EventType: alertEventTest}}); err != nil {
		t.Fatal(err)
	}
	if path != "/bot"+testTelegramToken+"/sendPhoto" {
		t.Fatalf("path = %q", path)
	}
	value := func(name string) string { return strings.Join(form.Value[name], "|") }
	if value("chat_id") != "-1001234567890" || value("parse_mode") != "HTML" || !strings.Contains(value("caption"), "Site Checker is connected") {
		t.Fatalf("form = %+v", form.Value)
	}
	if want := `{"inline_keyboard":[[{"text":"Show my sites","callback_data":"status","style":"primary"}]]}`; value("reply_markup") != want {
		t.Fatalf("buttons = %s, want %s", value("reply_markup"), want)
	}
	photo, err := form.File["photo"][0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer photo.Close()
	if picture, err := png.DecodeConfig(photo); err != nil || picture.Width != 1280 || picture.Height != 560 {
		t.Fatalf("picture = %dx%d, error = %v", picture.Width, picture.Height, err)
	}
}

func TestTelegramSenderPrefersWordsToSilence(t *testing.T) {
	event := AlertOutboxEvent{AttemptCount: 1, Payload: AlertPayload{
		EventType: alertEventIncidentFailure, MonitorID: "mon_1", URL: "https://example.com/?a=1&b=2", StatusCode: 503, ConsecutiveFailures: 3,
		StartedAt: time.Date(2026, time.December, 25, 7, 41, 0, 0, time.UTC),
	}}
	const plain = "🔴 example.com/?a=1&b=2 is down\nStatus 503 since 07:41 UTC, 3 checks in a row."
	for name, test := range map[string]struct {
		attempt   int
		refusals  map[string]string
		want      []string
		formatted bool
	}{
		"no pictures in this group": {1, map[string]string{"sendPhoto": "Bad Request: not enough rights to send photos to the chat"}, []string{"sendPhoto", "sendMessage"}, true},
		"a second try":              {2, nil, []string{"sendMessage"}, true},
		"unknown formatting": {1, map[string]string{"sendPhoto": "Bad Request: can't parse entities", "HTML": "Bad Request: can't parse entities"},
			[]string{"sendPhoto", "sendMessage", "sendMessage"}, false},
		"a refused button": {2, map[string]string{"HTML": "Bad Request: inline keyboard button URL is invalid"}, []string{"sendMessage", "sendMessage"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var (
				methods []string
				last    telegramMessage
			)
			sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
				method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				methods = append(methods, method)
				refusal := test.refusals[method]
				if method == "sendMessage" {
					last = telegramMessage{}
					if err := json.NewDecoder(r.Body).Decode(&last); err != nil {
						t.Error(err)
					}
					refusal = test.refusals[last.ParseMode]
				}
				if refusal != "" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": refusal})
					return
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
			})
			event.AttemptCount = test.attempt
			if err := sender.Send(t.Context(), event); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(methods, test.want) {
				t.Fatalf("methods = %q, want %q", methods, test.want)
			}
			if test.formatted && (last.ParseMode != "HTML" || last.ReplyMarkup == nil || !last.LinkPreviewOptions.IsDisabled) {
				t.Fatalf("message = %+v", last)
			}
			if !test.formatted && (last.Text != plain || last.ParseMode != "" || last.ReplyMarkup != nil) {
				t.Fatalf("message = %+v, want the text %q", last, plain)
			}
		})
	}
}

func TestTelegramSenderReportsWhyDeliveryFailed(t *testing.T) {
	tests := map[string]struct {
		status     int
		body       string
		permanent  bool
		retryAfter time.Duration
		reason     string
	}{
		"blocked bot":  {403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, true, 0, "bot was blocked"},
		"wrong chat":   {400, `{"ok":false,"description":"Bad Request: chat not found"}`, true, 0, "chat not found"},
		"moved group":  {400, `{"ok":false,"description":"Bad Request","parameters":{"migrate_to_chat_id":-1009876543210}}`, true, 0, "-1009876543210"},
		"flood limit":  {429, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":35}}`, false, 35 * time.Second, "Too Many Requests"},
		"server error": {502, `<html>`, false, 0, "502"},
		"not ok":       {200, `{"ok":false,"description":"strange"}`, false, 0, "strange"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			sender := newTestTelegramSender(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})
			err := sender.Send(t.Context(), AlertOutboxEvent{Payload: AlertPayload{EventType: alertEventTest}})
			var deliveryErr *AlertDeliveryError
			if !errors.As(err, &deliveryErr) {
				t.Fatalf("error = %v", err)
			}
			if deliveryErr.Permanent != test.permanent || deliveryErr.RetryAfter != test.retryAfter || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("error = %+v (%v)", deliveryErr, err)
			}
		})
	}
}

func TestTelegramSenderDoesNotLeakToken(t *testing.T) {
	sender := newTestTelegramSender(t, func(http.ResponseWriter, *http.Request) {})
	for _, baseURL := range []string{"http://127.0.0.1:1", "http://bad host"} {
		sender.baseURL = baseURL
		err := sender.Send(t.Context(), AlertOutboxEvent{})
		if err == nil || strings.Contains(err.Error(), testTelegramToken) || strings.Contains(err.Error(), "AAE") {
			t.Fatalf("error for %q = %v", baseURL, err)
		}
	}
}

func TestTelegramAlertCard(t *testing.T) {
	start := time.Date(2026, time.December, 25, 7, 41, 0, 0, time.UTC)
	failure := AlertPayload{
		EventType: alertEventIncidentFailure, MonitorID: "mon_1", URL: "https://kvitka-shop.example/?a=1&b=<2>",
		Error: "context deadline exceeded", ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: start, CheckedAt: start.Add(2 * time.Minute),
	}
	repeated := failure
	repeated.AlertNumber, repeated.ConsecutiveFailures, repeated.StatusCode, repeated.URL = 2, 13, 503, "http://192.168.1.20/"
	recovery := AlertPayload{
		EventType: alertEventIncidentRecovery, MonitorID: "mon_1", URL: "https://kvitka-shop.example/", StatusCode: 200,
		StartedAt: start, ResolvedAt: start.Add(44 * time.Minute),
	}
	long := recovery
	long.ResolvedAt = start.Add(26*time.Hour + 5*time.Minute)
	site := telegramButton{Text: "Open the site", URL: "https://kvitka-shop.example/", Style: telegramStyleMain}

	for name, test := range map[string]struct {
		payload  AlertPayload
		panelURL string
		want     telegramCard
	}{
		"first failure": {failure, "https://status.example.com", telegramCard{
			banner: telegramBannerDown,
			text: "🔴 <b>kvitka-shop.example/?a=1&amp;b=&lt;2&gt; is down</b>\n" +
				`No response since <tg-time unix="1798184460" format="t">07:41 UTC</tg-time>, 3 checks in a row.`,
			buttons: []telegramButton{
				{Text: "See what happened", URL: "https://status.example.com/sites/mon_1", Style: telegramStyleMain},
				{Text: "Open the site", URL: "https://kvitka-shop.example/?a=1&b=<2>"},
			},
		}},
		"repeated failure in a private network": {repeated, "http://localhost:8080", telegramCard{
			banner: telegramBannerStillDown,
			text: "🔴 <b>192.168.1.20 is still down</b>\n" +
				`Down for 2 minutes. Status 503 since <tg-time unix="1798184460" format="t">07:41 UTC</tg-time>, 13 checks in a row.` + "\n" +
				`<a href="http://localhost:8080/sites/mon_1">See what happened</a>`,
		}},
		"recovery": {recovery, "", telegramCard{
			banner: telegramBannerUp,
			text: "🟢 <b>kvitka-shop.example is back up</b>\n" +
				`It was down for 44 minutes, from <tg-time unix="1798184460" format="t">07:41 UTC</tg-time> to <tg-time unix="1798187100" format="t">08:25 UTC</tg-time>.`,
			buttons: []telegramButton{site},
		}},
		"long recovery": {long, "", telegramCard{
			banner: telegramBannerUp,
			text: "🟢 <b>kvitka-shop.example is back up</b>\n" +
				`It was down for 26 h 5 min, from <tg-time unix="1798184460" format="Dt">25 December, 07:41 UTC</tg-time> to <tg-time unix="1798278360" format="t">09:46 UTC</tg-time>.`,
			buttons: []telegramButton{site},
		}},
	} {
		test.want.language = "en"
		if got := writerIn("en", test.panelURL, false).alertCard([]AlertPayload{test.payload}); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, test.want)
		}
	}
}

func TestTelegramGroupCard(t *testing.T) {
	start := time.Date(2026, time.December, 25, 2, 5, 0, 0, time.UTC)
	const since = `<tg-time unix="1798164300" format="t">02:05 UTC</tg-time>`
	event := func(name string, offset time.Duration, change func(*AlertPayload)) AlertPayload {
		payload := AlertPayload{
			EventType: alertEventIncidentFailure, URL: "https://" + name + ".example/", Error: "context deadline exceeded",
			ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: start.Add(offset), CheckedAt: start.Add(offset + 2*time.Minute),
		}
		if change != nil {
			change(&payload)
		}
		return payload
	}
	back := func(down time.Duration) func(*AlertPayload) {
		return func(payload *AlertPayload) {
			payload.EventType, payload.ResolvedAt = alertEventIncidentRecovery, payload.StartedAt.Add(down)
		}
	}
	reminder := func(payload *AlertPayload) { payload.AlertNumber = 3 }
	busy := func(payload *AlertPayload) { payload.StatusCode = 503 }

	for name, test := range map[string]struct {
		events []AlertPayload
		banner telegramBanner
		text   string
	}{
		"one server": {[]AlertPayload{event("shop", 30*time.Second, nil), event("cafe", 0, nil)}, telegramBannerDown,
			"🔴 <b>2 sites are down</b>\nNo response since " + since + ". They stopped within a minute of each other. A shared server is a possible cause.\n\n<blockquote>cafe.example\nshop.example</blockquote>"},
		"different reasons": {[]AlertPayload{event("shop", 4*time.Minute, busy), event("cafe", 0, nil)}, telegramBannerDown,
			"🔴 <b>2 sites are down</b>\nThe first one since " + since + ".\n\n<blockquote>cafe.example: no response\nshop.example: status 503</blockquote>"},
		"reminder": {[]AlertPayload{event("shop", 0, reminder), event("cafe", 0, reminder)}, telegramBannerStillDown,
			"🔴 <b>2 sites are still down</b>\nDown for 2 minutes. No response since " + since + ".\n\n<blockquote>cafe.example\nshop.example</blockquote>"},
		"a longer reminder": {[]AlertPayload{event("shop", 20*time.Minute, reminder), event("cafe", 0, reminder)}, telegramBannerStillDown,
			"🔴 <b>2 sites are still down</b>\nNo response. The first one has been down for 22 minutes, since " + since + ".\n\n<blockquote>cafe.example\nshop.example</blockquote>"},
		"back together": {[]AlertPayload{event("shop", 0, back(44*time.Minute)), event("cafe", 0, back(44*time.Minute))}, telegramBannerUp,
			"🟢 <b>2 sites are back up</b>\nThey were down for 44 minutes, since " + since + ".\n\n<blockquote>cafe.example\nshop.example</blockquote>"},
		"back one by one": {[]AlertPayload{event("shop", 0, back(45*time.Minute)), event("cafe", 0, back(44*time.Minute))}, telegramBannerUp,
			"🟢 <b>2 sites are back up</b>\nThe longest outage took 45 minutes, since " + since + ".\n\n<blockquote>cafe.example: 44 minutes\nshop.example: 45 minutes</blockquote>"},
	} {
		card := writerIn("en", "", true).alertCard(test.events)
		if card.text != test.text || card.banner != test.banner || card.count != 2 {
			t.Errorf("%s:\n got %s %d %s\nwant %s 2 %s", name, card.banner, card.count, card.text, test.banner, test.text)
		}
		actions := 2 // "I am on it" and the note
		if test.banner == telegramBannerUp {
			actions = 1
		}
		if len(card.actions) != actions || card.actions[actions-1].CallbackData != telegramCommandNote || len(card.buttons) != 1 {
			t.Errorf("%s: buttons = %+v, %+v", name, card.actions, card.buttons)
		}
	}

	var many []AlertPayload
	for index := range 200 {
		many = append(many, event(fmt.Sprintf("a-rather-long-name-of-a-site-%03d", index), 0, nil))
	}
	card := writerIn("en", "", true).alertCard(many)
	if length := telegramLength(card.text); length > 1024 || !strings.Contains(card.text, "<blockquote expandable>") || !strings.Contains(card.text, "\nand 1") {
		t.Errorf("a long list takes %d characters: %s", length, card.text)
	}
}

func TestTelegramSenderTellsAboutTheNextReminder(t *testing.T) {
	var message telegramMessage
	sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	_, handler := newPanelTestServer(t, "")
	handler.service.SetAlertPolicy(AlertPolicy{Enabled: true, FailureThreshold: 3, Cooldown: 10 * time.Minute})
	sender.monitors = handler.service
	sender.listens.Store(true)
	if err := sender.Send(t.Context(), AlertOutboxEvent{AttemptCount: 2, Payload: AlertPayload{
		EventType: alertEventIncidentFailure, URL: "https://shop.example/", StatusCode: 503, ConsecutiveFailures: 31, AlertNumber: 3,
	}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message.Text, "is still down") || !strings.HasSuffix(message.Text, "\nThe next reminder comes in 40 minutes.\n“I am on it” stops reminders until recovery.") {
		t.Fatalf("text = %q", message.Text)
	}
	if rows := message.ReplyMarkup.Rows; len(rows) != 4 || rows[0][0] != (telegramButton{Text: "I am on it", CallbackData: telegramCommandTake, Style: telegramStyleMain}) || rows[1][0].Text != "Check now" || rows[2][0].Text != "Note for the client" || rows[3][0].Text != "See what happened" || rows[3][0].Style != "" {
		t.Fatalf("buttons = %+v", rows)
	}
}

// Whoever presses "I am on it" knows beforehand how many outages it takes, also
// those that an earlier message told about.
func TestTelegramSaysWhatTheButtonTakes(t *testing.T) {
	var message telegramMessage
	sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		message = telegramMessage{}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	_, handler := newPanelTestServer(t, "")
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 1, Cooldown: time.Hour}
	handler.service.SetAlertPolicy(policy)
	sender.monitors = handler.service
	sender.listens.Store(true)
	repo := handler.service.repo.(*InMemoryMonitorRepository)
	var events []AlertOutboxEvent
	for _, name := range []string{"a", "b", "c"} {
		monitor, err := repo.Create(t.Context(), MonitorInput{URL: "https://" + name + ".example/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		addTestCheck(t, t.Context(), repo, monitor, false, 20, policy)
		events = append(events, AlertOutboxEvent{MonitorID: monitor.ID, AttemptCount: 2, Payload: AlertPayload{
			EventType: alertEventIncidentFailure, MonitorID: monitor.ID, URL: monitor.URL, Error: "timeout", ConsecutiveFailures: 1, AlertNumber: 1, StartedAt: time.Now(), CheckedAt: time.Now(),
		}})
	}
	send := func(events ...AlertOutboxEvent) (button, text string) {
		t.Helper()
		if err := sender.Send(t.Context(), events...); err != nil {
			t.Fatal(err)
		}
		return message.ReplyMarkup.Rows[0][0].Text, message.Text
	}

	const all = "\n“I am on it” stops reminders about all 3 sites that are down until recovery."
	if button, text := send(events...); button != "I am on it: 3 sites" || !strings.HasSuffix(text, all) {
		t.Errorf("three outages: %q, %q", button, text)
	}
	if button, text := send(events[2]); button != "I am on it: 3 sites" || !strings.HasSuffix(text, all) {
		t.Errorf("the third outage: %q, %q", button, text)
	}
	open, _, err := repo.ListIncidents(t.Context(), incidentStatusOpen, 0, 10)
	if err != nil || len(open) != 3 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	for _, incident := range open {
		if incident.MonitorID != events[2].MonitorID {
			if _, err := repo.AcknowledgeIncident(t.Context(), incident.ID, "Olena"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if button, text := send(events[2]); button != "I am on it" || !strings.HasSuffix(text, "\n“I am on it” stops reminders until recovery.") {
		t.Errorf("the only free outage: %q, %q", button, text)
	}
	policy.Cooldown = 0
	handler.service.SetAlertPolicy(policy)
	if _, text := send(events[2]); strings.Contains(text, "reminders") {
		t.Errorf("there are no reminders to stop: %q", text)
	}
}

func TestIsPublicAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"https://example.com/a?b=c": true, "http://8.8.8.8:8080": true, "https://[2606:4700::1111]/": true,
		"http://localhost:8080": false, "http://127.0.0.1": false, "http://10.0.0.5": false, "http://shop": false, "http://[::1]:80": false,
		"ftp://example.com": false, "": false, "tg://user?id=1": false,
	} {
		if got := isPublicAddress(address); got != want {
			t.Errorf("isPublicAddress(%q) = %t, want %t", address, got, want)
		}
	}
}

func TestSpokenDuration(t *testing.T) {
	for span, want := range map[time.Duration]string{
		20 * time.Second: "less than a minute", time.Minute: "1 minute", 59*time.Minute + 40*time.Second: "1 hour",
		2 * time.Hour: "2 hours", 47 * time.Hour: "47 hours", 73 * time.Hour: "3 days",
	} {
		if got := spokenDuration(span); got != want {
			t.Errorf("spokenDuration(%s) = %q, want %q", span, got, want)
		}
	}
}

func TestAlertChannelsRouteEvents(t *testing.T) {
	var delivered []string
	record := func(name string) AlertDeliverer {
		return deliverFunc(func(AlertOutboxEvent) error { delivered = append(delivered, name); return nil })
	}
	channels := AlertChannels{alertChannelTelegram: record("telegram"), alertChannelWebhook: record("webhook")}
	for _, channel := range []string{alertChannelWebhook, alertChannelTelegram} {
		if err := channels.Send(t.Context(), AlertOutboxEvent{Channel: channel}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(delivered, ",") != "webhook,telegram" {
		t.Fatalf("delivered = %v", delivered)
	}
	var unknown *UnknownAlertChannelError
	if err := channels.Send(t.Context(), AlertOutboxEvent{Channel: "pigeon"}); !errors.As(err, &unknown) {
		t.Fatalf("unknown channel error = %v", err)
	}
}

func TestLoadConfigValidatesTelegram(t *testing.T) {
	for name, test := range map[string]struct {
		token, chat, panelURL string
		valid                 bool
	}{
		"private chat":   {testTelegramToken, "123456789", "", true},
		"group":          {testTelegramToken, "-1001234567890", "https://status.example.com/", true},
		"public channel": {testTelegramToken, "@my_channel", "", true},
		"no chat":        {testTelegramToken, "", "", false},
		"no token":       {"", "123456789", "", false},
		"swapped":        {"123456789", testTelegramToken, "", false},
		"bad panel URL":  {testTelegramToken, "123456789", "status.example.com", false},
	} {
		t.Run(name, func(t *testing.T) {
			cleanConfigEnv(t)
			t.Setenv("STORAGE_TYPE", "postgres")
			t.Setenv("DATABASE_URL", "postgres://user:pass@example.com:5432/site_checker")
			t.Setenv("TELEGRAM_BOT_TOKEN", test.token)
			t.Setenv("TELEGRAM_CHAT_ID", test.chat)
			t.Setenv("PANEL_URL", test.panelURL)
			cfg, err := LoadConfig()
			if (err == nil) != test.valid {
				t.Fatalf("error = %v, want valid = %t", err, test.valid)
			}
			if err != nil && strings.Contains(err.Error(), testTelegramToken) {
				t.Fatalf("error leaks the token: %v", err)
			}
			if err == nil && (strings.Join(cfg.AlertChannels(), ",") != alertChannelTelegram || strings.HasSuffix(cfg.PanelURL, "/")) {
				t.Fatalf("channels = %v, panel URL = %q", cfg.AlertChannels(), cfg.PanelURL)
			}
		})
	}
}

func TestSendTestAlert(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	if resp := panelRequest(t, server, http.MethodPost, "/api/v1/alerts/test", "", nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("status without channels = %d, want 409", resp.StatusCode)
	}
	handler.SetAlertChannels(AlertChannels{
		alertChannelTelegram: deliverFunc(func(event AlertOutboxEvent) error {
			if event.Payload.EventType != alertEventTest {
				t.Errorf("event type = %q", event.Payload.EventType)
			}
			return nil
		}),
		alertChannelWebhook: deliverFunc(func(AlertOutboxEvent) error {
			return &AlertDeliveryError{Channel: alertChannelWebhook, StatusCode: 404, Permanent: true}
		}),
	})
	var response struct {
		Results []testAlertResult `json:"results"`
	}
	resp := panelRequest(t, server, http.MethodPost, "/api/v1/alerts/test", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	decodeResponse(t, resp, &response)
	if len(response.Results) != 2 || !response.Results[0].Delivered || response.Results[1].Delivered || response.Results[1].Error == "" {
		t.Fatalf("results = %+v", response.Results)
	}
}

func TestFindTelegramChats(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	find := func(token string) (*http.Response, string) {
		t.Helper()
		resp := panelRequest(t, server, http.MethodPost, "/api/v1/alerts/telegram/chats", `{"token":"`+token+`"}`, nil)
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), testTelegramToken) {
			t.Fatalf("answer leaks the token: %s", body)
		}
		return resp, string(body)
	}

	known := true
	handler.SetTelegramClient(newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !known:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"sites_bot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_, _ = io.WriteString(w, `{"ok":true,"result":[
				{"update_id":1,"message":{"message_id":1,"chat":{"id":42,"first_name":"Olena","last_name":"K","type":"private"},"text":"/start"}},
				{"update_id":2,"poll":{"id":"9"}},
				{"update_id":3,"message":{"message_id":2,"chat":{"id":42,"first_name":"Olena","type":"private"},"text":"hi"}},
				{"update_id":4,"my_chat_member":{"chat":{"id":-1001234567890,"title":"Ops","type":"supergroup"}}}]}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}).TelegramClient)

	resp, body := find(testTelegramToken)
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != `{"bot":"sites_bot","chats":[{"id":"-1001234567890","name":"Ops","type":"supergroup"},{"id":"42","name":"Olena","type":"private"}]}` {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if resp, body := find("123/../x"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("malformed token: status = %d, body = %s", resp.StatusCode, body)
	}
	known = false
	if resp, body := find(testTelegramToken); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "invalid_token") {
		t.Fatalf("unknown token: status = %d, body = %s", resp.StatusCode, body)
	}
}

func TestAlertEndpointsNeedSignIn(t *testing.T) {
	server, _ := newPanelTestServer(t, "test-api-key-with-24-characters")
	for _, path := range []string{"/api/v1/alerts/test", "/api/v1/alerts/telegram/chats"} {
		if resp := panelRequest(t, server, http.MethodPost, path, "{}", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", path, resp.StatusCode)
		}
	}
}
