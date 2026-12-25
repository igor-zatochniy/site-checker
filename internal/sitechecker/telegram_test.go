package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testTelegramToken = "123456789:AAE-test-token-for-unit-tests"

type deliverFunc func(event AlertOutboxEvent) error

func (f deliverFunc) Send(_ context.Context, event AlertOutboxEvent) error { return f(event) }

func newTestTelegramSender(t *testing.T, handler http.HandlerFunc) *TelegramSender {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewTelegramClient("test", server.Client())
	client.baseURL = server.URL
	return NewTelegramSender(testTelegramToken, "-1001234567890", "https://status.example.com", client)
}

func TestTelegramSenderSendsMessage(t *testing.T) {
	var (
		path    string
		message telegramMessage
	)
	sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	if err := sender.Send(t.Context(), AlertOutboxEvent{Payload: AlertPayload{EventType: alertEventTest}}); err != nil {
		t.Fatal(err)
	}
	if path != "/bot"+testTelegramToken+"/sendMessage" {
		t.Fatalf("path = %q", path)
	}
	if message.ChatID != "-1001234567890" || message.ParseMode != "HTML" || !message.LinkPreviewOptions.IsDisabled || message.Text == "" {
		t.Fatalf("message = %+v", message)
	}
}

func TestTelegramSenderFallsBackToPlainText(t *testing.T) {
	var texts []string
	sender := newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		var message telegramMessage
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		texts = append(texts, message.Text)
		if message.ParseMode != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"description":"Bad Request: can't parse entities: Unsupported start tag"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	err := sender.Send(t.Context(), AlertOutboxEvent{Payload: AlertPayload{
		EventType: alertEventIncidentFailure, URL: "https://example.com/?a=1&b=2", StatusCode: 503, ConsecutiveFailures: 3,
		StartedAt: time.Date(2026, time.December, 25, 7, 41, 0, 0, time.UTC),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "🔴 example.com/?a=1&b=2 is down\nStatus 503 since 07:41 UTC, 3 checks in a row.\nSee what happened"; len(texts) != 2 || texts[1] != want {
		t.Fatalf("texts = %q, want the second to be %q", texts, want)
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

func TestTelegramText(t *testing.T) {
	start := time.Date(2026, time.December, 25, 7, 41, 0, 0, time.UTC)
	failure := AlertPayload{
		EventType: alertEventIncidentFailure, MonitorID: "mon_1", URL: "https://kvitka-shop.example/?a=1&b=<2>",
		Error: "context deadline exceeded", ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: start, CheckedAt: start.Add(2 * time.Minute),
	}
	repeated := failure
	repeated.AlertNumber, repeated.ConsecutiveFailures, repeated.StatusCode = 2, 13, 503
	recovery := AlertPayload{
		EventType: alertEventIncidentRecovery, MonitorID: "mon_1", URL: "https://kvitka-shop.example/", StatusCode: 200,
		StartedAt: start, ResolvedAt: start.Add(44 * time.Minute),
	}
	long := recovery
	long.ResolvedAt = start.Add(26*time.Hour + 5*time.Minute)

	for name, test := range map[string]struct {
		payload  AlertPayload
		panelURL string
		want     string
	}{
		"first failure": {failure, "https://status.example.com", "🔴 <b>kvitka-shop.example/?a=1&amp;b=&lt;2&gt; is down</b>\n" +
			`No answer since <tg-time unix="1798184460" format="t">07:41 UTC</tg-time>, 3 checks in a row.` + "\n" +
			`<a href="https://status.example.com/sites/mon_1">See what happened</a>`},
		"repeated failure": {repeated, "", "🔴 <b>kvitka-shop.example/?a=1&amp;b=&lt;2&gt; is still down</b>\n" +
			`Status 503 since <tg-time unix="1798184460" format="t">07:41 UTC</tg-time>, 13 checks in a row.`},
		"recovery": {recovery, "", "🟢 <b>kvitka-shop.example is back up</b>\n" +
			`It was down for 44 minutes, since <tg-time unix="1798184460" format="t">07:41 UTC</tg-time>.`},
		"long recovery": {long, "", "🟢 <b>kvitka-shop.example is back up</b>\n" +
			`It was down for 26 h 5 min, since <tg-time unix="1798184460" format="Dt">25 December, 07:41 UTC</tg-time>.`},
	} {
		if got := telegramText(test.payload, test.panelURL); got != test.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, test.want)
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
