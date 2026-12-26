package sitechecker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTelegram is the part of the Bot API that a bot uses. It holds a poll
// open until there is something to say, as the real one does.
type fakeTelegram struct {
	mu        sync.Mutex
	owned     map[string]string // answers to methods that differ from a new bot
	conflicts int
	updates   chan string
	calls     []string
	sent      []string
	news      chan struct{}
}

func newFakeTelegram() *fakeTelegram {
	return &fakeTelegram{owned: map[string]string{}, updates: make(chan string, 10), news: make(chan struct{}, 100)}
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	result := map[string]string{
		"getMe":                 `{"id":7,"username":"My_Sites_Bot"}`,
		"getUserProfilePhotos":  `{"total_count":0,"photos":[]}`,
		"getMyDescription":      `{"description":""}`,
		"getMyShortDescription": `{"short_description":""}`,
		"getMyCommands":         `[]`,
	}[method]
	f.mu.Lock()
	if own, exists := f.owned[method]; exists {
		result = own
	}
	conflict := method == "getUpdates" && f.conflicts > 0
	if conflict {
		f.conflicts--
	}
	f.mu.Unlock()
	if conflict {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"ok":false,"description":"Conflict: terminated by other getUpdates request"}`)
		return
	}

	switch method {
	case "getUpdates":
		var input struct{ Offset, Timeout int64 }
		_ = json.NewDecoder(r.Body).Decode(&input)
		result = "[]"
		if input.Timeout == 0 {
			select {
			case result = <-f.updates:
			default:
			}
			break
		}
		select {
		case result = <-f.updates:
		case <-r.Context().Done():
			return
		}
	case "sendPhoto":
		_ = r.ParseMultipartForm(1 << 20)
		f.note(&f.sent, r.FormValue("caption"))
	case "sendMessage":
		var message telegramMessage
		_ = json.NewDecoder(r.Body).Decode(&message)
		f.note(&f.sent, message.Text)
	default:
		if strings.HasPrefix(method, "set") || strings.HasPrefix(method, "answer") {
			f.note(&f.calls, method)
		}
	}
	if result == "" {
		result = "true"
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":`+result+`}`)
}

func (f *fakeTelegram) note(list *[]string, text string) {
	f.mu.Lock()
	*list = append(*list, text)
	f.mu.Unlock()
	f.news <- struct{}{}
}

func (f *fakeTelegram) wait(t *testing.T, count int) {
	t.Helper()
	for range count {
		select {
		case <-f.news:
		case <-time.After(5 * time.Second):
			f.mu.Lock()
			defer f.mu.Unlock()
			t.Fatalf("the bot is silent. Calls: %q, messages: %q", f.calls, f.sent)
		}
	}
}

func startTestBot(t *testing.T, fake *fakeTelegram) (*TelegramBot, AlertChannels) {
	t.Helper()
	server := httptest.NewServer(fake)
	_, handler := newPanelTestServer(t, "")
	client := NewTelegramClient("test", server.Client())
	client.baseURL = server.URL
	sender := NewTelegramSender(testTelegramToken, "42", "", client)
	sender.monitors = handler.service
	bot := NewTelegramBot(slog.New(slog.DiscardHandler))
	bot.firstPause, bot.conflictPause = time.Millisecond, time.Millisecond

	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		defer close(done)
		bot.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the bot did not stop")
		}
		server.Close()
	})
	channels := AlertChannels{alertChannelTelegram: sender}
	bot.Use(channels)
	return bot, channels
}

const (
	fromOurs     = `"chat":{"id":42,"type":"private"}`
	fromStranger = `"chat":{"id":43,"type":"private"}`
)

func TestTelegramBotIntroducesItselfAndAnswers(t *testing.T) {
	fake := newFakeTelegram()
	// Three taps on Start from the time before the connection need no answer.
	fake.updates <- `[{"update_id":1,"message":{"text":"/start",` + fromOurs + `}},{"update_id":2,"message":{"text":"/start",` + fromOurs + `}}]`
	startTestBot(t, fake)
	fake.wait(t, 4)
	if want := []string{"setMyProfilePhoto", "setMyDescription", "setMyShortDescription", "setMyCommands"}; !slices.Equal(fake.calls, want) {
		t.Fatalf("calls = %q, want %q", fake.calls, want)
	}

	fake.updates <- `[{"update_id":3,"message":{"text":"/status",` + fromStranger + `}},{"update_id":4,"my_chat_member":{` + fromOurs + `}}]`
	fake.updates <- `[{"update_id":5,"message":{"text":"/start",` + fromOurs + `}},{"update_id":6,"message":{"text":"/start",` + fromOurs + `}}]`
	fake.wait(t, 1)
	fake.updates <- `[{"update_id":7,"callback_query":{"id":"9","data":"status","message":{` + fromOurs + `}}}]`
	fake.wait(t, 2)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.sent) != 2 || !strings.Contains(fake.sent[0], "Site Checker is connected") || !strings.Contains(fake.sent[1], "There are no sites yet") {
		t.Fatalf("messages = %q", fake.sent)
	}
	if fake.calls[len(fake.calls)-1] != "answerCallbackQuery" {
		t.Fatalf("the button keeps its loading mark, calls = %q", fake.calls)
	}
}

func TestTelegramBotKeepsTheLookOfTheOwner(t *testing.T) {
	fake := newFakeTelegram()
	fake.owned = map[string]string{
		"getUserProfilePhotos": `{"total_count":1}`, "getMyDescription": `{"description":"Ours"}`,
		"getMyShortDescription": `{"short_description":"Ours"}`, "getMyCommands": `[{"command":"order","description":"Order"}]`,
	}
	// A status that was asked for while the program was closed gets its answer.
	fake.updates <- `[{"update_id":1,"message":{"text":"/status",` + fromOurs + `}}]`
	startTestBot(t, fake)
	fake.wait(t, 1)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.calls) != 0 || len(fake.sent) != 1 {
		t.Fatalf("calls = %q, messages = %q", fake.calls, fake.sent)
	}
}

func TestTelegramBotSharesNothingWithAnotherProgram(t *testing.T) {
	fake := newFakeTelegram()
	fake.conflicts = telegramMaxConflicts - 1
	_, _ = startTestBot(t, fake)
	fake.wait(t, 4)
	fake.updates <- `[{"update_id":1,"message":{"text":"/status",` + fromOurs + `}}]`
	fake.wait(t, 1)

	busy := newFakeTelegram()
	busy.conflicts = telegramMaxConflicts
	bot, channels := startTestBot(t, busy)
	busy.wait(t, 4)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		busy.mu.Lock()
		left := busy.conflicts
		busy.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bot did not ask for messages")
		}
	}
	busy.updates <- `[{"update_id":1,"message":{"text":"/status",` + fromOurs + `}}]`
	select {
	case <-busy.news:
		t.Fatal("the bot took messages from another program")
	case <-time.After(50 * time.Millisecond):
	}

	// A new connection starts again, and an empty one stops the bot.
	bot.Use(channels)
	busy.wait(t, 5)
	bot.Use(AlertChannels{})
}

func TestTelegramCommandOf(t *testing.T) {
	for _, test := range []struct {
		text    string
		private bool
		want    string
	}{
		{"/status", true, telegramCommandStatus}, {"/status", false, telegramCommandStatus}, {"/STATUS@my_sites_bot now", false, telegramCommandStatus},
		{"/status@other_bot", false, ""}, {"/start", false, telegramCommandStart}, {"/start abc", true, telegramCommandStart}, {"/help", true, telegramCommandHelp},
		{"status", true, telegramCommandStatus}, {"status", false, ""}, {"hello", true, telegramCommandUnknown}, {"hello", false, ""},
		{"/invite", true, telegramCommandUnknown}, {"/invite", false, ""}, {"/invite@my_sites_bot", false, telegramCommandUnknown}, {"mail@my_sites_bot", false, ""},
		{"", true, ""}, {"  ", true, ""},
	} {
		if got := telegramCommandOf(test.text, "My_Sites_Bot", test.private); got != test.want {
			t.Errorf("command of %q (private: %t) = %q, want %q", test.text, test.private, got, test.want)
		}
	}
}

func TestTelegramBotAnswersWhatWasAsked(t *testing.T) {
	fake := newFakeTelegram()
	fake.updates <- "[]" // nothing waits from before the start
	startTestBot(t, fake)
	fake.wait(t, 4)
	for _, test := range []struct{ updates, want string }{
		{`[{"update_id":1,"message":{"text":"/invite",` + fromOurs + `}}]`, "knows only two commands"},
		{`[{"update_id":2,"message":{"text":"/help",` + fromOurs + `}}]`, "looks after your sites"},
		{`[{"update_id":3,"message":{"text":"/start",` + fromOurs + `}}]`, "Site Checker is connected"},
		{`[{"update_id":4,"message":{"text":"/status",` + fromOurs + `}},{"update_id":5,"message":{"text":"thanks",` + fromOurs + `}}]`, "no sites yet"},
	} {
		fake.updates <- test.updates
		fake.wait(t, 1)
		fake.mu.Lock()
		if last := fake.sent[len(fake.sent)-1]; !strings.Contains(last, test.want) {
			t.Errorf("answer to %s = %q, want %q in it", test.updates, last, test.want)
		}
		fake.mu.Unlock()
	}
}

func TestTelegramTextsFitTheirLimits(t *testing.T) {
	if length := telegramLength(telegramDescription); length > 512 {
		t.Errorf("the description takes %d characters", length)
	}
	if length := telegramLength(telegramShortDescription); length > 120 {
		t.Errorf("the short description takes %d characters", length)
	}
}
