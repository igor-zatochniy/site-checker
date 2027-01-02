package sitechecker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	case "sendDocument":
		_ = r.ParseMultipartForm(1 << 20)
		f.note(&f.sent, "document "+r.MultipartForm.File["document"][0].Filename)
	case "sendMessage", "editMessageText":
		var message telegramMessage
		_ = json.NewDecoder(r.Body).Decode(&message)
		if message.ReplyMarkup != nil {
			for _, row := range message.ReplyMarkup.Rows {
				for _, button := range row {
					message.Text += " [" + button.Text + "]"
				}
			}
		}
		if method == "editMessageText" {
			message.Text = "edited: " + message.Text
		}
		f.note(&f.sent, message.Text)
	case "answerCallbackQuery":
		var answer struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&answer)
		f.note(&f.calls, strings.TrimSpace(method+" "+answer.Text))
	case "editMessageReplyMarkup":
		var edit struct {
			MessageID   int64           `json:"message_id"`
			ReplyMarkup json.RawMessage `json:"reply_markup"`
		}
		_ = json.NewDecoder(r.Body).Decode(&edit)
		f.note(&f.calls, fmt.Sprintf("edit %d %s", edit.MessageID, edit.ReplyMarkup))
	default:
		if strings.HasPrefix(method, "set") {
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
	return runTestBot(t, server, sender)
}

func runTestBot(t *testing.T, server *httptest.Server, sender *TelegramSender) (*TelegramBot, AlertChannels) {
	t.Helper()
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
		{`[{"update_id":1,"message":{"text":"/invite",` + fromOurs + `}}]`, "does not know such a command"},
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

func TestTelegramBotTakesOutages(t *testing.T) {
	fake := newFakeTelegram()
	fake.updates <- "[]"
	_, channels := startTestBot(t, fake)
	fake.wait(t, 4)
	sender := channels[alertChannelTelegram].(*TelegramSender)
	repo := sender.monitors.repo.(*InMemoryMonitorRepository)
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 1, Cooldown: time.Hour}
	for _, address := range []string{"http://1.1.1.1/a", "http://1.1.1.1/b"} {
		monitor, err := repo.Create(t.Context(), MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		addTestCheck(t, t.Context(), repo, monitor, false, 20, policy)
	}
	tap := func(update, date int64, chat string) string {
		return fmt.Sprintf(`[{"update_id":%d,"callback_query":{"id":"9","data":"take","from":{"first_name":"Igor <b>"},"message":{"message_id":77,"date":%d,%s,
			"reply_markup":{"inline_keyboard":[[{"text":"I am on it","callback_data":"take"}],[{"text":"Open","url":"https://example.com"}]]}}}}]`, update, date, chat)
	}
	const edited = `edit 77 {"inline_keyboard":[[{"text":"Open","url":"https://example.com"}]]}`
	now := time.Now().Unix()

	// An old message is about an outage that ended, not about the new ones.
	fake.updates <- tap(1, now-3600, fromOurs)
	fake.wait(t, 2)
	fake.updates <- tap(2, now+1, `"chat":{"id":42,"type":"supergroup"}`)
	fake.wait(t, 3)
	fake.updates <- tap(3, now+1, fromOurs)
	fake.wait(t, 2)
	fake.updates <- tap(4, now+1, fromStranger)
	fake.updates <- `[{"update_id":5,"callback_query":{"id":"9","data":"status","message":{` + fromOurs + `}}}]`
	fake.wait(t, 2)
	fake.updates <- strings.Replace(tap(6, now+1, fromOurs), "Igor <b>", "Olena", 1)
	fake.wait(t, 2)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := []string{edited, "answerCallbackQuery Nothing to do: this is over already.", edited, "answerCallbackQuery",
		edited, "answerCallbackQuery You are on it", "answerCallbackQuery", edited, "answerCallbackQuery Igor <b> is on it already."}
	if got := fake.calls[4:]; !slices.Equal(got, want) {
		t.Errorf("calls = %q\nwant    %q", got, want)
	}
	// The answer stays in the chat: how many sites, who, since when, and what
	// happens after the recovery.
	if want := regexp.MustCompile(`^👍 <b>Igor &lt;b&gt; is on it: 2 sites</b>\nTaken at <tg-time [^>]+>\d\d:\d\d UTC</tg-time>\. ` +
		`No more reminders until recovery\. You get a message when the sites are back\.\n\n<blockquote>1\.1\.1\.1/a\n1\.1\.1\.1/b</blockquote>$`); !want.MatchString(fake.sent[0]) {
		t.Errorf("message = %q", fake.sent[0])
	}
	outage := Incident{AcknowledgedAt: time.Date(2027, 1, 2, 11, 20, 0, 0, time.UTC), AcknowledgedBy: "Igor"}
	const at = `<tg-time unix="1798888800" format="t">11:20 UTC</tg-time>`
	if got, want := writerIn("en", "", true).takenCard([]Incident{outage}, []string{"shop.example"}, false).text,
		"👍 <b>You are on it</b>\nTaken at "+at+". No more reminders until recovery. You get a message when it is back.\n\n<blockquote>shop.example</blockquote>"; got != want {
		t.Errorf("one outage:\n got %s\nwant %s", got, want)
	}
	if got, want := writerIn("uk", "", true).takenCard([]Incident{outage, outage, outage}, nil, true).text,
		"👍 <b>Igor працює над цим: 3 сайти</b>\nПочаток роботи: "+at+". Нагадувань не буде до відновлення. Коли сайти запрацюють, надійде повідомлення."; got != want {
		t.Errorf("three outages:\n got %s\nwant %s", got, want)
	}
	if !sender.listens.Load() {
		t.Error("the bot answers, but the messages would have no button")
	}
}

func TestTelegramBotWritesToTheClient(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}
	local := time.Local
	time.Local = kyiv
	t.Cleanup(func() { time.Local = local })

	fake := newFakeTelegram()
	fake.updates <- "[]"
	_, channels := startTestBot(t, fake)
	fake.wait(t, 4)
	service := channels[alertChannelTelegram].(*TelegramSender).monitors
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 1, Cooldown: time.Hour}
	var sites []Monitor
	add := func(address string) {
		t.Helper()
		monitor, err := service.repo.Create(t.Context(), MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		sites = append(sites, monitor)
	}
	update := 0
	tap := func(data, language string, news int) {
		t.Helper()
		update++
		fake.updates <- fmt.Sprintf(`[{"update_id":%d,"callback_query":{"id":"9","data":%q,"from":{"first_name":"Igor","language_code":%q},"message":{"message_id":77,%s}}}]`, update, data, language, fromOurs)
		fake.wait(t, news)
	}

	add("http://1.1.1.1/a")
	tap("note", "uk", 1) // nothing to write about
	addTestCheck(t, t.Context(), service.repo, sites[0], false, 20, policy)
	tap("note", "uk", 2)
	tap("note:"+sites[0].ID, "fr", 2)
	tap("note:"+sites[0].ID+":de", "uk", 2)
	tap("note:"+sites[0].ID, "uk", 2) // the choice stays
	add("http://1.1.1.1/b")
	addTestCheck(t, t.Context(), service.repo, sites[1], false, 20, policy)
	tap("note", "uk", 2)
	tap("note:mon_gone", "uk", 1)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"answerCallbackQuery No site was down in the last 24 hours.", "answerCallbackQuery", "answerCallbackQuery", "answerCallbackQuery", "answerCallbackQuery", "answerCallbackQuery",
		"answerCallbackQuery This site is no longer on your list."}; !slices.Equal(fake.calls[4:], want) {
		t.Errorf("calls = %q", fake.calls[4:])
	}
	for index, want := range [][]string{
		{"Ваш сайт 1.1.1.1/a перестав відповідати ", "Напишемо, щойно він запрацює. [Copy] [English] [Русский] [Deutsch] [Polski]"},
		{"Your site 1.1.1.1/a stopped answering ", " [Copy] [Українська] [Русский] [Deutsch] [Polski]"},
		{"edited: Ihre Website 1.1.1.1/a ist ", " Uhr ausgefallen.", " [Copy] [English] [Українська] [Русский] [Polski]"},
		{"Ihre Website 1.1.1.1/a ist "},
		{"<b>Which site is the note about?</b> [1.1.1.1/a] [1.1.1.1/b]"},
	} {
		for _, part := range want {
			if !strings.Contains(fake.sent[index], part) {
				t.Errorf("message %d = %q, want %q", index, fake.sent[index], part)
			}
		}
	}
}

func TestTelegramTextsFitTheirLimits(t *testing.T) {
	for _, language := range botLanguages {
		if length := telegramLength(language.about); length > 512 {
			t.Errorf("the description in %s takes %d characters", language.Code, length)
		}
		if length := telegramLength(language.aboutShort); length > 120 {
			t.Errorf("the short description in %s takes %d characters", language.Code, length)
		}
	}
}
