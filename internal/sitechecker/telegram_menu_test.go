package sitechecker

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// writerIn writes in a language, for sites that belong to nobody.
func writerIn(language, panelURL string, listens bool) telegramWriter {
	return telegramWriter{botLanguage: botLanguageOf(language), panelURL: panelURL, listens: listens, owner: func(string) string { return "" }}
}

// Every sentence needs a translation with the same gaps in it.
func TestBotLanguagesAreComplete(t *testing.T) {
	gaps := regexp.MustCompile(`%[a-z]`)
	english := reflect.ValueOf(botLanguages[0]).Elem()
	for _, language := range botLanguages {
		words := reflect.ValueOf(language).Elem()
		for index := range words.NumField() {
			name, field := words.Type().Field(index).Name, words.Field(index)
			switch field.Kind() {
			case reflect.String:
				if field.String() == "" {
					t.Errorf("%s has no words for %q", language.Code, name)
				}
				// "blog missed 2 checks" is about the checks in both languages.
				if want, got := gaps.FindAllString(english.Field(index).String(), -1), gaps.FindAllString(field.String(), -1); !slices.Equal(got, want) {
					t.Errorf("%s: %q has the gaps %v, want %v", language.Code, name, got, want)
				}
			case reflect.Func:
				if field.IsNil() {
					t.Errorf("%s has no words for %q", language.Code, name)
				}
			case reflect.Array:
				for item := range field.Len() {
					if field.Index(item).String() == "" {
						t.Errorf("%s has no words for %q, %d", language.Code, name, item)
					}
				}
			}
		}
		for _, reason := range failureReasons {
			if language.report().reasons[reason.text] == "" {
				t.Errorf("%s has no words for %q", language.Code, reason.text)
			}
		}
	}
}

func TestBotSpeaksUkrainian(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	const since = `<tg-time unix="1798451820" format="t">09:57 UTC</tg-time>`
	w := writerIn("uk", "https://panel.example", true)
	w.owner = func(id string) string {
		return map[string]string{"shop": "Demo Shop", "blog": "Demo Shop", "alps": "Alps & Co", "same": "Example.com"}[id]
	}
	down := func(id, address string, change func(*AlertPayload)) AlertPayload {
		payload := AlertPayload{EventType: alertEventIncidentFailure, MonitorID: id, URL: address, Error: "timeout", ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: now.Add(-3 * time.Minute), CheckedAt: now}
		if change != nil {
			change(&payload)
		}
		return payload
	}
	shop, blog, alps := "https://shop.test/", "https://blog.shop.test/", "https://www.alps.example/"
	status := func(payload *AlertPayload) { payload.Error, payload.StatusCode = "unexpected status 503", 503 }
	for name, test := range map[string]struct {
		events []AlertPayload
		want   string
	}{
		"one site": {[]AlertPayload{down("shop", shop, status)}, "🔴 <b>shop.test не працює</b>\nСтатус 503 з " + since + ", 3 перевірки поспіль.\nКлієнт: Demo Shop."},
		"a client called like the site": {[]AlertPayload{down("same", "https://www.example.com/", nil)},
			"🔴 <b>www.example.com не працює</b>\nНемає відповіді з " + since + ", 3 перевірки поспіль."},
		"two sites of a client": {[]AlertPayload{down("shop", shop, nil), down("blog", blog, nil)},
			"🔴 <b>2 сайти не працюють</b>\nНемає відповіді з " + since + ". Вони зупинилися майже одночасно. Зазвичай це означає, що в них один сервер.\nКлієнт: Demo Shop.\n\n<blockquote>blog.shop.test\nshop.test</blockquote>"},
		"sites of two clients": {[]AlertPayload{down("shop", shop, nil), down("alps", alps, status)},
			"🔴 <b>2 сайти не працюють</b>\nПерший не працює з " + since + ". Вони зупинилися майже одночасно. Зазвичай це означає, що в них один сервер.\n\n" +
				"<blockquote>shop.test (Demo Shop): немає відповіді\nwww.alps.example (Alps &amp; Co): статус 503</blockquote>"},
		"five back": {slices.Repeat([]AlertPayload{down("", shop, func(payload *AlertPayload) {
			payload.EventType, payload.ResolvedAt = alertEventIncidentRecovery, now
		})}, 5), "🟢 <b>5 сайтів знову працюють</b>\nНе працювали 3 хвилини, з " + since + ".\n\n<blockquote>shop.test\nshop.test\nshop.test\nshop.test\nshop.test</blockquote>"},
	} {
		if card := w.alertCard(test.events); card.text != test.want || card.language != "uk" {
			t.Errorf("%s:\n got %s\nwant %s", name, card.text, test.want)
		}
	}
	if texts := buttonsOf(w.alertCard([]AlertPayload{down("shop", shop, nil)})); !slices.Equal(texts, []string{"Беру в роботу", "Перевірити зараз", "Текст для клієнта", "Що сталося", "Відкрити сайт"}) {
		t.Errorf("buttons = %q", texts)
	}
}

func buttonsOf(card telegramCard) []string {
	var texts []string
	if keyboard := card.keyboard(); keyboard != nil {
		for _, row := range keyboard.Rows {
			for _, button := range row {
				texts = append(texts, button.Text)
			}
		}
	}
	return texts
}

func TestStatusStandsByClient(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	site := func(id string) MonitorOverview {
		return MonitorOverview{
			Monitor: Monitor{ID: id, URL: "https://" + id + ".example/", Enabled: true, IntervalSeconds: 60, TimeoutSeconds: 10, LastCheckedAt: now, UpdatedAt: now, LastLatencyMS: 1312, LastStatusCode: 200},
			Stats:   newPeriodStats(1200, 0, 300),
		}
	}
	w := writerIn("uk", "", true)
	w.owner = func(id string) string {
		return map[string]string{"shop": "Demo Shop", "blog": "Demo Shop", "alone": "Alps"}[id]
	}
	paused := site("paused")
	paused.Monitor.Enabled, paused.Monitor.ResumeAt = false, now.Add(time.Hour)
	card := w.statusCard([]MonitorOverview{site("shop"), site("free"), site("alone"), site("blog"), paused}, 3, now)
	want := "🟢 <b>Усі 4 сайти працюють</b>\n4\u00a0800 перевірок за 7 днів, жодної невдалої.\n\n<blockquote expandable><b>Demo Shop</b>\n" +
		"🟢 blog.example: 100%, 1\u00a0312 мс\n🟢 shop.example: 100%, 1\u00a0312 мс\n<b>Інші сайти</b>\n🟢 alone.example: 100%, 1\u00a0312 мс\n🟢 free.example: 100%, 1\u00a0312 мс\n" +
		`⏸ paused.example: на паузі до <tg-time unix="1798455600" format="t">11:00 UTC</tg-time></blockquote>`
	if card.text != want {
		t.Fatalf("status:\n got %s\nwant %s", card.text, want)
	}
	broken := site("alone")
	broken.OpenIncident = &Incident{FailureCount: 4, FirstFailureAt: now, LastError: "unexpected status 503"}
	broken.Monitor.LastError, broken.Monitor.LastStatusCode = "unexpected status 503", 503
	if card := w.statusCard([]MonitorOverview{broken, site("free")}, 3, now); !strings.Contains(card.text, ", 4 перевірки поспіль.\nКлієнт: Alps.\n\n<blockquote expandable>🟢 free.example") {
		t.Errorf("status = %s", card.text)
	}
}

// botTest is a bot with sites in files, clients, reports, and a chat.
type botTest struct {
	*fakeTelegram
	service *MonitorService
	repo    *FileMonitorRepository
	sender  *TelegramSender
	dir     string
	next    int
}

func newBotTest(t *testing.T, language string) *botTest {
	t.Helper()
	fake := newFakeTelegram()
	fake.updates <- "[]"
	server := httptest.NewServer(fake)
	logger, dir := slog.New(slog.DiscardHandler), t.TempDir()
	repo := openTestFileRepository(t, dir)
	service := NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{FailureThreshold: 3, Cooldown: time.Minute}, logger)
	var err error
	if service.bot, err = NewBotSettings(filepath.Join(dir, settingsFileName), language); err != nil {
		t.Fatal(err)
	}
	client := NewTelegramClient("test", server.Client())
	client.baseURL = server.URL
	sender := NewTelegramSender(testTelegramToken, "42", "https://panel.example", client)
	sender.monitors, sender.settings = service, service.bot
	service.reports = NewReports(dir, repo, NewClients(dir, service, repo, logger), func() AlertPolicy { return *service.alertPolicy.Load() }, func() *TelegramSender { return sender }, logger)
	runTestBot(t, server, sender)
	fake.wait(t, 4)
	return &botTest{fakeTelegram: fake, service: service, repo: repo, sender: sender, dir: dir}
}

func (b *botTest) site(t *testing.T, address string) Monitor {
	t.Helper()
	monitor, err := b.repo.Create(t.Context(), MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	return monitor
}

// check adds a result, as a worker does.
func (b *botTest) check(t *testing.T, id string, failure string) {
	t.Helper()
	record := CheckRecord{StatusCode: 200, LatencyMS: 231, Success: failure == "", Error: failure}
	if failure != "" {
		record.StatusCode = 0
	}
	addTestRecord(t, t.Context(), b.repo, Monitor{ID: id}, record, *b.service.alertPolicy.Load())
}

// say writes a message to the bot and returns the last answers.
func (b *botTest) say(t *testing.T, text string, answers int) string {
	t.Helper()
	b.next++
	b.updates <- fmt.Sprintf(`[{"update_id":%d,"message":{"text":%q,%s}}]`, b.next, text, fromOurs)
	return b.last(t, answers)
}

func (b *botTest) press(t *testing.T, data string, answers int) string {
	t.Helper()
	b.next++
	b.updates <- fmt.Sprintf(`[{"update_id":%d,"callback_query":{"id":"9","data":%q,"from":{"first_name":"Igor","language_code":"ru"},"message":{"message_id":77,%s}}}]`, b.next, data, fromOurs)
	return b.last(t, answers)
}

func (b *botTest) last(t *testing.T, answers int) string {
	t.Helper()
	b.wait(t, answers)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.sent) == 0 {
		return ""
	}
	return b.sent[len(b.sent)-1]
}

func (b *botTest) lastCall() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[len(b.calls)-1]
}

func assertHas(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("message = %q, want %q in it", text, part)
		}
	}
}

func TestBotLooksAfterASite(t *testing.T) {
	bot := newBotTest(t, "uk")
	shop, blog := bot.site(t, "http://1.1.1.1/shop"), bot.site(t, "http://1.1.1.1/blog")
	bot.check(t, shop.ID, "")
	bot.check(t, blog.ID, "context deadline exceeded")
	if _, err := bot.service.clients.Save(t.Context(), "", ClientInput{Name: "Demo Shop", SiteIDs: []string{shop.ID, blog.ID}}); err != nil {
		t.Fatal(err)
	}

	assertHas(t, bot.say(t, "/status", 1), "🟠 <b>1.1.1.1/blog: невдала перевірка</b>")
	// The broken site is the first one. The menu is a new message, and then it
	// changes in place.
	menu := bot.press(t, "sites", 2)
	assertHas(t, menu, "<b>Який сайт?</b>", "[🟠 1.1.1.1/blog] [🟢 1.1.1.1/shop]")
	if strings.HasPrefix(menu, "edited: ") {
		t.Errorf("the status is gone: %q", menu)
	}
	assertHas(t, bot.press(t, "site:"+shop.ID, 2), "edited: 🟢 <b>1.1.1.1/shop працює</b>\nВідповів за 231 мс", "Клієнт: Demo Shop.", "Доступність за 7 днів: 100%.",
		"Перевіряється щохвилини.", "Збоїв ще не було.", "[Перевірити зараз] [Пауза на годину] [Текст для клієнта] [Звіт у PDF] [Відкрити сайт] [Відкрити в панелі] [‹ Усі сайти]")

	paused := bot.press(t, "pause:"+shop.ID, 2)
	assertHas(t, paused, "edited: ⏸ <b>1.1.1.1/shop на паузі</b>", "Перевірки продовжаться самі о ", "[Продовжити перевірки]")
	if call := bot.lastCall(); call != "answerCallbackQuery Перевірки зупинено на годину." {
		t.Errorf("call = %q", call)
	}
	site, err := bot.repo.Get(t.Context(), shop.ID)
	if left := time.Until(site.ResumeAt); err != nil || site.Enabled || left < 59*time.Minute || left > time.Hour {
		t.Fatalf("site = %+v, error = %v", site, err)
	}
	assertHas(t, bot.press(t, "resume:"+shop.ID, 2), "[Перевірити зараз] [Пауза на годину]")
	if site, _ := bot.repo.Get(t.Context(), shop.ID); !site.Enabled || !site.ResumeAt.IsZero() {
		t.Fatalf("site = %+v", site)
	}

	// The check takes a while, and the bot answers other questions meanwhile.
	bot.press(t, "check:"+blog.ID+":new", 1)
	if call := bot.lastCall(); call != "answerCallbackQuery Перевіряю сайт" {
		t.Errorf("call = %q", call)
	}
	assertHas(t, bot.say(t, "/help", 1), "/sites – перевірити сайт або поставити на паузу\n/report – звіт для клієнта")
	if _, created, err := bot.repo.CreateManualJob(t.Context(), blog.ID); err != nil || created {
		t.Fatalf("there was no check to wait for, error = %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	bot.check(t, blog.ID, "")
	result := bot.last(t, 1)
	assertHas(t, result, "🟢 <b>1.1.1.1/blog працює</b>", "<b>Останні збої</b>", ": тривав менше хвилини, немає відповіді")
	if strings.HasPrefix(result, "edited: ") {
		t.Error("the message about the outage is gone")
	}

	assertHas(t, bot.press(t, "check:mon_gone", 1), "")
	if call := bot.lastCall(); call != "answerCallbackQuery Цього сайту вже немає у списку." {
		t.Errorf("call = %q", call)
	}
	assertHas(t, bot.press(t, "site:mon_gone", 2), "Цього сайту вже немає у списку.", "[‹ Усі сайти]")
}

func TestBotTurnsThePages(t *testing.T) {
	w := writerIn("en", "", true)
	var buttons []telegramButton
	for index := range 23 {
		buttons = append(buttons, telegramButton{Text: fmt.Sprint(index)})
	}
	for page, want := range map[int][]string{
		0: {"0", "9", "2 ›"}, 1: {"10", "19", "‹ 1", "3 ›"}, 2: {"20", "22", "‹ 2"}, 9: {"20", "22", "‹ 2"},
	} {
		texts := buttonsOf(telegramCard{rows: w.pages(buttons, page, telegramCommandSites)})
		if texts[0] != want[0] || !slices.Equal(texts[len(texts)-len(want)+1:], want[1:]) {
			t.Errorf("page %d = %q", page, texts)
		}
	}
	for _, id := range []string{newID("mon"), newID("cli")} {
		for _, data := range []string{telegramCommandReport + ":" + id + ":2026-12", telegramCommandCheck + ":" + id + ":" + telegramNewMessage} {
			if len(data) > 64 {
				t.Errorf("Telegram refuses %q with %d bytes", data, len(data))
			}
		}
	}
}

func TestBotSendsAReport(t *testing.T) {
	bot := newBotTest(t, "uk")
	assertHas(t, bot.say(t, "/report", 1), "<b>Звітів ще немає</b>")
	shop, blog, free := bot.site(t, "http://1.1.1.1/shop"), bot.site(t, "http://1.1.1.1/blog"), bot.site(t, "http://1.1.1.1/free")
	for _, site := range []Monitor{shop, blog, free} {
		bot.check(t, site.ID, "")
	}
	client, err := bot.service.clients.Save(t.Context(), "", ClientInput{Name: "Demo Shop", SiteIDs: []string{shop.ID, blog.ID}})
	if err != nil {
		t.Fatal(err)
	}
	assertHas(t, bot.say(t, "/report", 1), "<b>Чий звіт?</b>", "[1.1.1.1/free] [Demo Shop]")
	// There is only one month, so the file comes at once.
	assertHas(t, bot.press(t, "report:"+client.ID, 2), "document Demo-Shop-"+time.Now().Format(monthLayout)+".pdf")
	reports := bot.service.reports
	reports.mu.Lock()
	reports.months["2025-11"] = &reportedMonth{Format: reportsFormat, Month: "2025-11", Sites: []SiteMonth{{ID: shop.ID, URL: shop.URL, From: time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC), Checks: 10}}}
	reports.mu.Unlock()
	months := bot.press(t, "report:"+client.ID, 2)
	assertHas(t, months, "<b>Demo Shop</b>\nЗа який місяць?", ", поки що] [Листопад 2025]")
	assertHas(t, bot.press(t, "report:"+client.ID+":2025-11", 2), "document 1.1.1.1-shop-2025-11.pdf")
	assertHas(t, bot.press(t, "report:"+client.ID+":2024-01", 2), "<b>Звіт не надіслано</b>")
}

func TestBotChangesItsLanguage(t *testing.T) {
	bot := newBotTest(t, "en")
	menu := bot.say(t, "/settings", 1)
	assertHas(t, menu, "<b>Settings of the bot</b>\nLanguage: English\nMorning message: off", "[✓ English] [Українська] [07:00] [08:00] [09:00] [10:00] [Show it now]")
	// The words of Site Checker change, and those of the owner stay.
	bot.mu.Lock()
	commands, err := json.Marshal(oldTelegramCommands)
	if err != nil {
		t.Fatal(err)
	}
	bot.owned = map[string]string{"getMyCommands": string(commands), "getMyDescription": `{"description":"Ours"}`, "getUserProfilePhotos": `{"total_count":1}`}
	bot.mu.Unlock()
	assertHas(t, bot.press(t, "language:uk", 4), "edited: <b>Налаштування бота</b>\nМова: українська", "[English] [✓ Українська]")
	bot.mu.Lock()
	if last := bot.calls[len(bot.calls)-2:]; !slices.Equal(last, []string{"setMyShortDescription", "setMyCommands"}) {
		t.Errorf("calls = %q", bot.calls)
	}
	bot.mu.Unlock()
	assertHas(t, bot.press(t, "morning:09:00", 2), "Ранкове зведення: щодня о 09:00", "[✓ 09:00]", "[Без ранкового зведення]")
	again, err := NewBotSettings(filepath.Join(bot.dir, settingsFileName), "en")
	if err != nil || again.Status() != (BotStatus{Language: "uk", Morning: "09:00", Editable: true}) {
		t.Fatalf("settings = %+v, error = %v", again.Status(), err)
	}
	assertHas(t, bot.press(t, "morning:now", 2), "☀️ Доброго ранку!\n<b>Сайтів ще немає</b>")
	assertHas(t, bot.press(t, "morning:off", 2), "Ранкове зведення: вимкнено")
	bot.press(t, "language:fr", 2)
	if call := bot.lastCall(); call != "answerCallbackQuery Не збереглося. Спробуйте за хвилину." {
		t.Errorf("call = %q", call)
	}
}

func TestMorningMessage(t *testing.T) {
	bot := newBotTest(t, "uk")
	settings := bot.service.bot
	settings.zone = kyiv(t)
	shop, blog := bot.site(t, "http://1.1.1.1/shop"), bot.site(t, "http://1.1.1.1/blog")
	bot.check(t, shop.ID, "unexpected status 404")
	bot.check(t, shop.ID, "")
	for range 3 {
		bot.check(t, blog.ID, "context deadline exceeded")
	}
	bot.check(t, blog.ID, "")
	connected := true
	morning := &MorningMessage{settings: settings, logger: slog.New(slog.DiscardHandler), sender: func() *TelegramSender {
		if connected {
			return bot.sender
		}
		return nil
	}}
	now := time.Now().In(settings.zone)
	clock := now.Format("15:04")
	sent := func() int {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return len(bot.sent)
	}
	morning.look(t.Context(), now)
	// Whoever turns it on after the hour gets the first one tomorrow.
	if err := settings.Choose("uk", clock, now); err != nil {
		t.Fatal(err)
	}
	morning.look(t.Context(), now)
	if sent() != 0 {
		t.Fatalf("messages = %q", bot.sent)
	}
	settings.stored.MorningSent = ""
	connected = false
	morning.look(t.Context(), now)
	connected = true
	for _, moment := range []time.Time{now.Add(-time.Minute), now, now.Add(time.Second), now.Add(15 * time.Hour)} {
		morning.look(t.Context(), moment)
	}
	if sent() != 1 {
		t.Fatalf("messages = %q", bot.sent)
	}
	assertHas(t, bot.last(t, 1), "☀️ Доброго ранку!\n🟢 <b>Усі 2 сайти працюють</b>\n6 перевірок за добу, невдалих: 4.",
		"<b>Збої</b>\n<blockquote>1.1.1.1/blog, ", "<b>Короткі збої</b>\n<blockquote>1.1.1.1/shop, ", ": тривав менше хвилини, статус 404</blockquote>")
	// The next day comes the next one, but not after a morning without power.
	morning.look(t.Context(), now.AddDate(0, 0, 1))
	morning.look(t.Context(), now.AddDate(0, 0, 2).Add(-time.Minute))
	morning.look(t.Context(), now.AddDate(0, 0, 2).Add(morningPatience))
	if sent() != 2 {
		t.Fatalf("messages = %q", bot.sent)
	}
}

func TestBotSettingsAPI(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	put := func(body string) (int, string) {
		resp := panelRequest(t, server, http.MethodPut, "/api/v1/alerts/telegram/settings", body, nil)
		var answer struct {
			Error struct{ Code string }
			Bot   *BotStatus
		}
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		if answer.Bot != nil {
			return resp.StatusCode, fmt.Sprintf("%+v", *answer.Bot)
		}
		return resp.StatusCode, answer.Error.Code
	}
	if status, code := put(`{"language":"uk","morning":""}`); status != http.StatusConflict || code != "alerts_not_editable" {
		t.Fatalf("status = %d, code = %s", status, code)
	}
	settings, err := NewBotSettings(filepath.Join(t.TempDir(), settingsFileName), "en")
	if err != nil {
		t.Fatal(err)
	}
	handler.SetBotSettings(settings)
	handler.SetAlertChannels(AlertChannels{alertChannelTelegram: NewTelegramSender(testTelegramToken, "42", "", nil)})
	if status, bot := put(`{"language":"uk","morning":"08:30"}`); status != http.StatusOK || bot != "{Language:uk Morning:08:30 Editable:true}" {
		t.Fatalf("status = %d, bot = %s", status, bot)
	}
	for body, want := range map[string]int{
		`{"language":"fr","morning":""}`: http.StatusUnprocessableEntity, `{"language":"en","morning":"9:00"}`: http.StatusUnprocessableEntity,
		`{"language":"en","morning":"24:00"}`: http.StatusUnprocessableEntity, `{"tongue":"en"}`: http.StatusBadRequest,
	} {
		if status, _ := put(body); status != want {
			t.Errorf("%s: status = %d, want %d", body, status, want)
		}
	}
	if status := settings.Status(); status != (BotStatus{Language: "uk", Morning: "08:30", Editable: true}) {
		t.Fatalf("settings = %+v", status)
	}
	var nothing *BotSettings
	if nothing.language().Code != "en" || nothing.morningDue(time.Now()) || nothing.reload() != nil || !errors.Is(nothing.Choose("uk", "", time.Now()), errBotFixed) {
		t.Fatal("a sender without settings does not speak English")
	}
}
