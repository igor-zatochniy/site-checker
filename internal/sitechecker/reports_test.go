package sitechecker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func kyiv(t *testing.T) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

type reportStory struct {
	repo   *FileMonitorRepository
	zone   *time.Location
	number int
}

// site puts a site with a history into the storage. The answers come from the
// function: a negative one is a failure, and 0 means that nobody checked.
func (s *reportStory) site(t *testing.T, url string, created, from, to time.Time, every time.Duration, answer func(moment time.Time) int64) Monitor {
	t.Helper()
	monitor, err := s.repo.Create(t.Context(), MonitorInput{URL: url, IntervalSeconds: int(every / time.Second), TimeoutSeconds: 10, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	store := s.repo.store
	store.mu.Lock()
	defer store.mu.Unlock()
	monitor.CreatedAt = created.UTC()
	store.byID[monitor.ID] = monitor
	var records []CheckRecord
	for moment := from; moment.Before(to); moment = moment.Add(every) {
		latency := answer(moment.In(s.zone))
		if latency == 0 {
			continue
		}
		records = append(records, CheckRecord{MonitorID: monitor.ID, CheckedAt: moment.UTC(), Success: latency > 0, LatencyMS: int64(math.Abs(float64(latency)))})
	}
	store.checks[monitor.ID] = records
	return monitor
}

func (s *reportStory) outage(monitor Monitor, from time.Time, span time.Duration, failures int, lastError string) {
	s.number++
	incident := Incident{ID: "incident-" + string(rune('a'+s.number)), MonitorID: monitor.ID, Status: incidentStatusOpen, FailureCount: failures, FirstFailureAt: from.UTC(), LastFailureAt: from.UTC(), LastError: lastError, CreatedAt: from.UTC()}
	if span > 0 {
		incident.Status, incident.ResolvedAt = incidentStatusResolved, from.Add(span).UTC()
	}
	s.repo.store.mu.Lock()
	defer s.repo.store.mu.Unlock()
	s.repo.store.incidents[incident.ID] = incident
}

func steady(milliseconds int64) func(time.Time) int64 {
	return func(time.Time) int64 { return milliseconds }
}

func TestMonthOfASite(t *testing.T) {
	zone := kyiv(t)
	story := &reportStory{repo: openTestFileRepository(t, t.TempDir()), zone: zone}
	// March 2026 has a day of 23 hours.
	from, to := time.Date(2026, 3, 1, 0, 0, 0, 0, zone), time.Date(2026, 4, 1, 0, 0, 0, 0, zone)
	long := from.AddDate(-1, 0, 0)
	shop := story.site(t, "http://1.1.1.1/shop", long, from.AddDate(0, 0, -3), to.AddDate(0, 0, 2), 10*time.Minute, func(moment time.Time) int64 {
		switch {
		case moment.Day() == 5 && moment.Hour() == 3:
			return -10_000
		case moment.Month() == time.March && moment.Day() == 9 && moment.Hour() == 12 && moment.Minute() == 0:
			return 2430
		}
		return 400
	})
	story.outage(shop, time.Date(2026, 3, 5, 3, 0, 0, 0, zone), time.Hour, 6, "unexpected status 503")
	story.outage(shop, time.Date(2026, 3, 7, 3, 0, 0, 0, zone), 10*time.Minute, 1, "unexpected status 503") // over before anybody noticed
	story.outage(shop, from.Add(-time.Hour), 90*time.Minute, 9, "context deadline exceeded")
	story.outage(shop, to.Add(-20*time.Minute), 0, 5, "x509: certificate has expired")
	story.outage(shop, to.Add(20*time.Minute), time.Hour, 5, "unexpected status 503")
	paused := story.site(t, "http://1.1.1.1/paused", long, from, to, 10*time.Minute, func(moment time.Time) int64 {
		if moment.Day() > 15 && moment.Day() <= 22 {
			return 0
		}
		return 100
	})
	fresh := story.site(t, "http://1.1.1.1/fresh", time.Date(2026, 3, 27, 14, 0, 0, 0, zone), time.Date(2026, 3, 27, 14, 0, 0, 0, zone), to, time.Minute, steady(200))
	story.site(t, "http://1.1.1.1/later", to, to, to.AddDate(0, 0, 2), time.Minute, steady(200))
	down := story.site(t, "http://1.1.1.1/down", long, from, to, time.Hour, steady(-5))

	sites, err := story.repo.store.Month("2026-03", zone, 2, to.Add(time.Hour))
	if err != nil || len(sites) != 4 {
		t.Fatalf("sites = %+v, error = %v", sites, err)
	}
	month := func(id string) SiteMonth {
		return sites[slices.IndexFunc(sites, func(site SiteMonth) bool { return site.ID == id })]
	}
	got := month(shop.ID)
	if want := 31*144 - 6; got.Checks != want || got.Failed != 6 || got.SlowestMS != 2430 || math.Round(got.AverageMS) != 400 || got.Covered != 1 || len(got.Days) != 31 {
		t.Fatalf("checks = %d (want %d), failed = %d, slowest = %d, average = %v, covered = %v, days = %d", got.Checks, want, got.Failed, got.SlowestMS, got.AverageMS, got.Covered, len(got.Days))
	}
	if got.Days[4].Failed != 6 || got.Days[28].Checks != 138 || got.Days[29].Checks != 144 {
		t.Fatalf("days = %+v", got.Days)
	}
	want := []SiteOutage{
		{From: from, To: from.Add(30 * time.Minute), Reason: reasonNoAnswer, WaitSeconds: 10},
		{From: time.Date(2026, 3, 5, 3, 0, 0, 0, zone), To: time.Date(2026, 3, 5, 4, 0, 0, 0, zone), Reason: reasonStatus, Status: 503},
		{From: to.Add(-20 * time.Minute), To: to, Open: true, Reason: "Certificate problem"},
	}
	if !slices.EqualFunc(got.Outages, want, func(a, b SiteOutage) bool {
		same := a.From.Equal(b.From) && a.To.Equal(b.To)
		a.From, a.To, b.From, b.To = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		return same && a == b
	}) {
		t.Fatalf("outages = %+v", got.Outages)
	}
	if got.downtime() != 110*time.Minute || !got.longestOutage().From.Equal(want[1].From) {
		t.Fatalf("downtime = %v, longest = %+v", got.downtime(), got.longestOutage())
	}
	if part := month(paused.ID).Covered; math.Abs(part-24.0/31) > 0.005 {
		t.Fatalf("a site that was paused for a week: covered = %v", part)
	}
	if got := month(fresh.ID); !got.From.Equal(time.Date(2026, 3, 27, 14, 0, 0, 0, zone)) || got.Covered < 0.999 || got.Days[25].Checks != 0 {
		t.Fatalf("a new site: from = %v, covered = %v", got.From, got.Covered)
	}
	if got := month(down.ID); got.Failed != got.Checks || got.AverageMS != 0 || got.SlowestMS != 0 {
		t.Fatalf("a site that never answered: %+v", got)
	}
}

func TestCoveredPart(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	moments := func(minutes ...int) (moments []time.Time) {
		for _, minute := range minutes {
			moments = append(moments, start.Add(time.Duration(minute)*time.Minute))
		}
		return moments
	}
	hourly := []int{0, 60, 120, 180, 240, 300}
	everyMinute := slices.Clone(hourly)
	for minute := 301; minute <= 600; minute++ {
		everyMinute = append(everyMinute, minute)
	}
	for name, test := range map[string]struct {
		moments []time.Time
		want    float64
	}{
		"one check in ten hours":   {moments(300), 0.2},
		"every hour":               {moments(0, 60, 120, 180, 240, 300, 360, 420, 480, 540), 1},
		"every hour, then minutes": {moments(everyMinute...), 0.9},
		"nothing after an hour":    {moments(append([]int{0}, everyMinute[6:66]...)...), 0.1},
	} {
		if got := coveredPart(test.moments, start, start.Add(10*time.Hour), time.Minute); math.Abs(got-test.want) > 0.1 {
			t.Errorf("%s: covered = %v, want about %v", name, got, test.want)
		}
	}
}

func sampleMonth(zone *time.Location, outages int) SiteMonth {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	site := SiteMonth{ID: "a", URL: "https://shop.test/", From: from, To: from.AddDate(0, 1, 0), IntervalSeconds: 60, Checks: 44640, AverageMS: 420, SlowestMS: 2430, Covered: 1}
	for range 31 {
		site.Days = append(site.Days, MonthDay{Checks: 1440, AverageMS: 420})
	}
	for index := range outages {
		start := from.Add(time.Duration(index*31+17)*time.Hour + 44*time.Minute)
		site.Outages = append(site.Outages, SiteOutage{From: start, To: start.Add(time.Duration(4+index*7) * time.Minute), Reason: reasonStatus, Status: 503})
		site.Failed += 4 + index*7
	}
	return site
}

func TestReportInEveryLanguage(t *testing.T) {
	zone := kyiv(t)
	single := sampleMonth(zone, 1)
	single.Outages[0].Reason, single.Outages[0].Status, single.Outages[0].WaitSeconds = reasonNoAnswer, 0, 10
	part := sampleMonth(zone, 0)
	part.From, part.Covered, part.AverageMS, part.Failed = time.Date(2026, 12, 27, 14, 0, 0, 0, zone), 0.8, 1429, 3
	for code, wants := range map[string][3][]string{
		"en": {
			{"Website report", "December 2026", "shop.test", "Your site stayed up", "44,640 checks and not one failure. The site also answered fast.", "100%", "420 ms", "2.4 s", "0 min", "44,640 checks, 1 to 31 December 2026", "Checked with Site Checker"},
			{"Your site was down for 4 minutes", "It happened on 1 December at 17:44.", "99.99%", "1 December", "17:44–17:48", "4 min", "No response within 10 s", "Time zone: Europe/Kyiv."},
			{"There were no outages during the", "44,640 checks. 3 failed, and each time the site was back right away. The site answers", "slowly, and that is worth fixing. The checks were running 80% of the time.", "1.4 s", "80%", "44,640 checks, 27 to 31 December 2026"},
		},
		"uk": {
			{"Звіт про сайт", "Грудень 2026", "Ваш сайт працював без збоїв", "44 640 перевірок і жодної невдалої. Сайт також відповідав швидко.", "Доступність сайту", "420 мс", "2,4 с", "0 хв", "44 640 перевірок, 1–31 грудня 2026 р."},
			{"Ваш сайт не працював 4 хвилини", "Це сталося 1 грудня о 17:44.", "99,99%", "Немає відповіді 10 с", "Часовий пояс: Europe/Kyiv."},
			{"Під час перевірок збоїв не було", "44 640 перевірок, 27–31 грудня 2026 р."},
		},
		"ru": {
			{"Отчёт о сайте", "Декабрь 2026", "Ваш сайт работал без сбоев", "44 640 проверок и ни одной неудачной. Сайт также отвечал быстро.", "Покрытие мониторингом", "2,4 с"},
			{"Ваш сайт не работал 4 минуты", "Это случилось 1 декабря в 17:44.", "Нет ответа 10 с"},
			{"Во время проверок сбоев не было", "44 640 проверок, 27–31 декабря 2026 г."},
		},
		"de": {
			{"Website-Bericht", "Dezember 2026", "Ihre Website war durchgehend", "44.640 Prüfungen und kein einziger Fehler. Die Website hat auch schnell geantwortet.", "100 %", "2,4 s"},
			{"Ihre Website war 4 Minuten nicht", "Das war am 1. Dezember um 17:44 Uhr.", "99,99 %", "Keine Antwort in 10 s"},
			{"Bei den Prüfungen gab es keine", "44.640 Prüfungen, 27.–31. Dezember 2026"},
		},
		"pl": {
			{"Raport o stronie", "Grudzień 2026", "Państwa strona działała bez", "44 640 kontroli, ani jednej nieudanej. Do tego strona odpowiadała szybko.", "Dostępność strony", "420 ms", "2,4 s", "44 640 kontroli, 1–31 grudnia 2026 r."},
			{"Strona nie działała przez 4 minuty", "Stało się to 1 grudnia o 17:44.", "99,99%", "Brak odpowiedzi przez 10 s", "Strefa czasowa: Europe/Kyiv."},
			{"Podczas kontroli nie było awarii", "44 640 kontroli, 27–31 grudnia 2026 r."},
		},
	} {
		for index, site := range []SiteMonth{sampleMonth(zone, 0), single, part} {
			file := monthlyReport(clientReport{Sites: []SiteMonth{site}}, languageOf(code), ReportLook{Signed: true}, zone)
			checkPDF(t, file)
			lines := strings.Split(textOfPDF(t, file), "\n")
			for _, want := range wants[index] {
				if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
					t.Errorf("%s, report %d has no line %q:\n%s", code, index, want, strings.Join(lines, "\n"))
				}
			}
		}
	}
}

func TestReportStaysOnItsPage(t *testing.T) {
	zone := kyiv(t)
	site := sampleMonth(zone, 23)
	site.URL = "https://a-very-long-name-of-a-shop-for-tea-and-coffee-from-every-country.example.com/catalogue/tea/2026"
	site.Covered, site.AverageMS = 0.5, 5000
	site.Outages[22].To, site.Outages[22].Open = site.To, true
	logo := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	for _, language := range clientLanguages {
		file := monthlyReport(clientReport{Sites: []SiteMonth{site}}, language, ReportLook{Logo: logo, Name: strings.Repeat("Щ", longestReportName)}, zone)
		checkPDF(t, file)
		text := textOfPDF(t, file)
		if strings.Contains(text, language.report().signature) || !strings.Contains(text, language.report().notOver) {
			t.Errorf("%s: %s", language.Code, text)
		}
		rows := strings.Count(text, "\n"+language.reason(site.Outages[0]))
		if hidden := " " + language.number(23-rows) + ". "; rows < 2 || rows > reportedOutages || !strings.Contains(text, hidden) {
			t.Errorf("%s: %d outages on the page:\n%s", language.Code, rows, text)
		}
	}
}

// reportPost is what Telegram got.
type reportPost struct {
	method, caption, file, silent string
	content                       []byte
}

type reportTest struct {
	*reportStory
	dir     string
	clients *Clients
	posts   []reportPost
	refuse  func(post reportPost) int
	sender  *TelegramSender
}

func newReportTest(t *testing.T) *reportTest {
	t.Helper()
	dir := t.TempDir()
	test := &reportTest{reportStory: &reportStory{repo: openTestFileRepository(t, dir), zone: kyiv(t)}, dir: dir}
	logger := slog.New(slog.DiscardHandler)
	test.clients = NewClients(dir, NewMonitorService(test.repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger), test.repo, logger)
	test.sender = newTestTelegramSender(t, func(w http.ResponseWriter, r *http.Request) {
		post := reportPost{method: r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]}
		if post.method == "sendDocument" {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			post.caption, post.silent = r.FormValue("caption"), r.FormValue("disable_notification")
			file, header, err := r.FormFile("document")
			if err != nil {
				t.Error(err)
				return
			}
			post.file = header.Filename
			post.content, _ = io.ReadAll(file)
		} else {
			var message telegramMessage
			_ = json.NewDecoder(r.Body).Decode(&message)
			post.caption = message.Text
		}
		if test.refuse != nil {
			if status := test.refuse(post); status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"ok":false,"description":"refused"}`)
				return
			}
		}
		test.posts = append(test.posts, post)
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	})
	return test
}

func (r *reportTest) open() *Reports {
	reports := NewReports(r.dir, r.repo, r.clients, func() AlertPolicy { return AlertPolicy{FailureThreshold: 2} }, func() *TelegramSender { return r.sender }, slog.New(slog.DiscardHandler))
	reports.zone, reports.pause = r.zone, 0
	return reports
}

func (r *reportTest) sent() []string {
	names := []string{}
	for _, post := range r.posts {
		if post.file == "" {
			names = append(names, post.method)
			continue
		}
		names = append(names, post.file)
	}
	return names
}

func TestReportsGoOutOnTheFirst(t *testing.T) {
	test := newReportTest(t)
	zone := test.zone
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, zone), time.Date(2027, 1, 1, 0, 0, 0, 0, zone)
	shop := test.site(t, "http://1.1.1.1/shop", month, month, next, 10*time.Minute, steady(300))
	blog := test.site(t, "http://1.1.1.1/blog", month, month, next, 10*time.Minute, steady(300))
	german := "de"
	if _, err := test.repo.Update(t.Context(), shop.ID, MonitorPatch{ClientLanguage: &german}); err != nil {
		t.Fatal(err)
	}
	reports := test.open()
	if err := reports.Choose(ReportsChoice{Send: true, Language: "uk", Name: "  Агенція   Їжак ", Signed: true}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(test.dir, reportsFolder, "2026-12.json")

	reports.look(t.Context(), next.Add(3*time.Minute))
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the month is closed before its last checks are here")
	}
	reports.look(t.Context(), next.Add(6*time.Minute))
	if _, err := os.Stat(file); err != nil || len(test.posts) != 0 {
		t.Fatalf("at night: error = %v, posts = %v", err, test.sent())
	}
	// The report does not change any more, even after a restart and without the
	// checks and the site.
	test.repo.store.mu.Lock()
	clear(test.repo.store.checks)
	test.repo.store.mu.Unlock()
	reports = test.open()
	if err := test.repo.Delete(t.Context(), blog.ID); err != nil {
		t.Fatal(err)
	}
	reports.look(t.Context(), next.Add(9*time.Hour))
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage", "1.1.1.1-blog-2026-12.pdf", "1.1.1.1-shop-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
	if text := test.posts[0].caption; text != "<b>Client reports for December 2026</b>\nHere are 2 reports. Forward each file to its client." {
		t.Fatalf("message = %q", text)
	}
	if post := test.posts[1]; post.silent != "true" || post.caption != "Звіт про сайт: 1.1.1.1/blog, грудень 2026\n\nВаш сайт працював без збоїв.\nДоступність сайту: 100%. Середній час відповіді: 300 мс." {
		t.Fatalf("post = %q, silent = %s", post.caption, post.silent)
	}
	if text := textOfPDF(t, test.posts[1].content); !strings.HasPrefix(text, "Агенція Їжак\nГрудень 2026\n1.1.1.1/blog\nВаш сайт працював без збоїв") {
		t.Fatalf("text = %q", text)
	}
	if text := textOfPDF(t, test.posts[2].content); !strings.Contains(text, "Dezember 2026") {
		t.Fatalf("text = %q", text)
	}

	test.posts = nil
	reports.look(t.Context(), next.Add(9*time.Hour+time.Minute))
	test.open().look(t.Context(), next.Add(10*time.Hour))
	if len(test.posts) != 0 {
		t.Fatalf("the reports came again: %v", test.sent())
	}
	status, err := reports.Status(next.Add(10 * time.Hour))
	if err != nil || len(status.Months) != 1 || status.Months[0].Month != "2026-12" || status.Error != "" || !status.Telegram || !status.Send {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
	if !status.NextAt.Equal(time.Date(2027, 2, 1, 9, 0, 0, 0, zone)) {
		t.Fatalf("next = %v", status.NextAt)
	}
	if sites := status.Months[0].Sites; len(sites) != 2 || sites[0].Known || sites[0].Language != "uk" || !sites[1].Known || sites[1].Language != "de" || sites[1].SentAt.IsZero() || sites[1].Checks != 31*144 {
		t.Fatalf("sites = %+v", sites)
	}
}

func TestReportsTryAgain(t *testing.T) {
	test := newReportTest(t)
	zone := test.zone
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, zone), time.Date(2027, 1, 1, 9, 0, 0, 0, zone)
	for _, name := range []string{"a", "b", "c"} {
		test.site(t, "http://1.1.1.1/"+name, month, month, next, time.Hour, steady(300))
	}
	reports := test.open()
	if err := reports.Choose(ReportsChoice{Send: true, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	// Somebody switches the reports off while they are on their way.
	test.refuse = func(reportPost) int {
		if err := reports.Choose(ReportsChoice{Language: "en"}); err != nil {
			t.Error(err)
		}
		return 0
	}
	reports.look(t.Context(), next)
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage"}) {
		t.Fatalf("sent = %v", sent)
	}
	if err := reports.Choose(ReportsChoice{Send: true, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	// One file that Telegram does not want does not hold back the others.
	test.refuse = func(post reportPost) int {
		if strings.Contains(post.file, "-a-") {
			return http.StatusBadRequest
		}
		return 0
	}
	reports.look(t.Context(), next)
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage", "1.1.1.1-b-2026-12.pdf", "1.1.1.1-c-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
	if status, err := reports.Status(next); err != nil || !strings.Contains(status.Error, "refused") {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
	test.posts, test.refuse = nil, nil
	reports.look(t.Context(), next.Add(5*time.Minute))
	if len(test.posts) != 0 {
		t.Fatalf("the next try came too early: %v", test.sent())
	}
	reports.look(t.Context(), next.Add(16*time.Minute))
	if sent := test.sent(); !slices.Equal(sent, []string{"1.1.1.1-a-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
	if status, err := reports.Status(next); err != nil || status.Error != "" {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
}

func TestReportsStayAtHome(t *testing.T) {
	zone := kyiv(t)
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, zone), time.Date(2027, 1, 1, 9, 0, 0, 0, zone)
	for name, test := range map[string]struct {
		send  bool
		at    time.Time
		posts int
		alone bool
	}{
		"switched off":       {false, next, 0, false},
		"two days late":      {true, next.AddDate(0, 0, 2), 2, false},
		"eleven days late":   {true, next.AddDate(0, 0, 10), 0, false},
		"telegram is absent": {true, next, 0, true},
	} {
		story := newReportTest(t)
		story.site(t, "http://1.1.1.1/a", month, month, next, time.Hour, steady(300))
		if test.alone {
			story.sender = nil
		}
		reports := story.open()
		if err := reports.Choose(ReportsChoice{Send: test.send, Language: "en"}); err != nil {
			t.Fatal(err)
		}
		reports.look(t.Context(), test.at)
		if len(story.posts) != test.posts {
			t.Errorf("%s: posts = %v", name, story.sent())
		}
		// The archive has the report in any case.
		if _, err := reports.Report("2026-12", story.anySite(), "", test.at); err != nil {
			t.Errorf("%s: error = %v", name, err)
		}
		if status, err := reports.Status(test.at); err != nil || (status.Error != "") != test.alone {
			t.Errorf("%s: status = %+v, error = %v", name, status, err)
		}
	}
}

func (r *reportTest) anySite() string {
	for id := range r.repo.store.byID {
		return id
	}
	return ""
}

func TestReportsOfOneYearStay(t *testing.T) {
	test := newReportTest(t)
	zone := test.zone
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, zone)
	site := test.site(t, "http://1.1.1.1/a", start, start, start.AddDate(0, 15, 0), 6*time.Hour, steady(300))
	reports := test.open()
	for month := range 14 {
		reports.look(t.Context(), start.AddDate(0, month+1, 0).Add(time.Hour))
	}
	now := start.AddDate(0, 14, 1)
	status, err := reports.Status(now)
	if err != nil || len(status.Months) != keptReports+1 || !status.Months[0].Current || status.Months[1].Month != "2027-02" || status.Months[keptReports].Month != "2026-03" {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
	files, err := filepath.Glob(filepath.Join(test.dir, reportsFolder, "*"))
	if err != nil || len(files) != keptReports {
		t.Fatalf("files = %v, error = %v", files, err)
	}
	for month, want := range map[string]error{"2027-03": nil, "2026-03": nil, "2026-02": errNoReport, "2027-04": errNoReport, "../sites": errNoReport, "2026-3": errNoReport} {
		if _, err := reports.Report(month, site.ID, "", now); !errors.Is(err, want) {
			t.Errorf("%s: error = %v, want %v", month, err, want)
		}
	}
	// A damaged file does not take the others with it.
	if err := os.WriteFile(filepath.Join(test.dir, reportsFolder, "2026-05.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, err := test.open().Status(now); err != nil || len(status.Months) != keptReports {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
}

func encodedPicture(t *testing.T, picture image.Image, encode func(io.Writer, image.Image) error) []byte {
	t.Helper()
	var content bytes.Buffer
	if err := encode(&content, picture); err != nil {
		t.Fatal(err)
	}
	return content.Bytes()
}

func paintedPicture(width, height int, paper, ink color.Color, mark image.Rectangle) image.Image {
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(picture, picture.Rect, image.NewUniform(paper), image.Point{}, draw.Src)
	draw.Draw(picture, mark, image.NewUniform(ink), image.Point{}, draw.Src)
	return picture
}

func TestReportLogo(t *testing.T) {
	test := newReportTest(t)
	reports := test.open()
	asJPEG := func(w io.Writer, picture image.Image) error { return jpeg.Encode(w, picture, nil) }
	green, mark := color.NRGBA{G: 128, A: 255}, image.Rect(200, 100, 1800, 300)
	for name, content := range map[string][]byte{
		"PNG with empty edges":  encodedPicture(t, paintedPicture(2000, 1000, color.Transparent, green, mark), png.Encode),
		"JPEG with white edges": encodedPicture(t, paintedPicture(2000, 1000, color.White, green, mark), asJPEG),
	} {
		if err := reports.SetLogo(content); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// 1600 by 200 becomes 680 by 85. A JPEG can blur the edge a little.
		kept, err := png.Decode(bytes.NewReader(test.open().Logo()))
		if err != nil || kept.Bounds().Dx() != keptLogoWidth || kept.Bounds().Dy() < 85 || kept.Bounds().Dy() > 89 {
			t.Fatalf("%s: size = %v, error = %v", name, kept.Bounds(), err)
		}
		if red, greens, blue, cover := kept.At(300, 40).RGBA(); red>>8 > 2 || greens>>8 < 126 || greens>>8 > 130 || blue>>8 > 2 || cover != 0xffff {
			t.Fatalf("%s: color = %v", name, kept.At(300, 40))
		}
	}
	if small := encodedPicture(t, paintedPicture(40, 30, green, green, image.Rectangle{}), png.Encode); reports.SetLogo(small) != nil || reports.logo.Bounds().Dx() != 40 {
		t.Fatalf("a small logo became larger: %v", reports.logo.Bounds())
	}
	kept := reports.Logo()

	huge := encodedPicture(t, image.NewGray(image.Rect(0, 0, 1, 1)), png.Encode)
	binary.BigEndian.PutUint32(huge[16:], 60_000)
	binary.BigEndian.PutUint32(huge[20:], 60_000)
	copy(huge[29:], pngChecksum(huge[12:29]))
	for name, attempt := range map[string]struct {
		content []byte
		want    error
	}{
		"text":            {[]byte("<svg></svg>"), errNotALogo},
		"half a picture":  {kept[:len(kept)/2], errNotALogo},
		"3600 megapixels": {huge, errLogoTooLarge},
		"6 MB":            {make([]byte, 6<<20), errLogoTooLarge},
		"white letters":   {encodedPicture(t, paintedPicture(100, 50, color.Transparent, color.White, image.Rect(10, 10, 60, 40)), png.Encode), errInvisibleLogo},
	} {
		if err := reports.SetLogo(attempt.content); !errors.Is(err, attempt.want) {
			t.Errorf("%s: error = %v, want %v", name, err, attempt.want)
		}
		if !bytes.Equal(reports.Logo(), kept) {
			t.Errorf("%s: the logo from before is gone", name)
		}
	}
	if err := reports.SetLogo(nil); err != nil || reports.Logo() != nil || test.open().Panel().Logo != "" {
		t.Fatalf("the logo stays, error = %v", err)
	}
}

func pngChecksum(chunk []byte) []byte {
	return binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(chunk))
}

func TestReportSettings(t *testing.T) {
	reports := newReportTest(t).open()
	for name, attempt := range map[string]struct {
		choice ReportsChoice
		want   string
	}{
		"language":   {ReportsChoice{Language: "fr"}, "language must be one of"},
		"characters": {ReportsChoice{Language: "en", Name: "Tea 茶"}, "cannot show these characters: 茶"},
		"length":     {ReportsChoice{Language: "en", Name: strings.Repeat("я", longestReportName+1)}, "at most 60 characters"},
	} {
		if err := reports.Choose(attempt.choice); err == nil || !strings.Contains(err.Error(), attempt.want) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	if got := reportName("магазин.укр/чай?a=1&b=2", "2026-12"); got != "магазин.укр-чай-a-1-b-2-2026-12.pdf" {
		t.Errorf("name = %q", got)
	}
}

func TestReportsAPI(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	request := func(method, path string, body []byte) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+"/api/v1"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, content
	}
	if status, _, body := request(http.MethodGet, "/reports", nil); status != http.StatusConflict || !bytes.Contains(body, []byte("reports_unsupported")) {
		t.Fatalf("without files: status = %d, body = %s", status, body)
	}

	test := newReportTest(t)
	now := time.Now().In(test.zone)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, test.zone)
	site := test.site(t, "http://1.1.1.1/Чай", month, now.Add(-5*time.Minute), now, time.Minute, steady(300))
	reports := test.open()
	handler.SetReports(reports)
	name := now.Format(monthLayout)
	if now.Add(-5 * time.Minute).Before(month) {
		t.Skip("the first minutes of a month")
	}
	logo := encodedPicture(t, paintedPicture(40, 30, color.Black, color.Black, image.Rectangle{}), png.Encode)
	for _, step := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{http.MethodGet, "/reports", "", http.StatusOK, `"current":true`},
		{http.MethodPut, "/reports/settings", `{"send":true,"language":"uk","name":"Їжак","signed":true}`, http.StatusOK, `"send":true`},
		{http.MethodPut, "/reports/settings", `{"send":true,"language":"xx","name":"","signed":true}`, http.StatusUnprocessableEntity, "invalid_language"},
		{http.MethodPut, "/reports/settings", `{"send":true,"language":"uk","name":"☕","signed":true}`, http.StatusUnprocessableEntity, "invalid_name"},
		{http.MethodPut, "/reports/settings", `{`, http.StatusBadRequest, "invalid_json"},
		{http.MethodGet, "/reports/logo", "", http.StatusNotFound, "no_logo"},
		{http.MethodPut, "/reports/logo", "GIF89a", http.StatusUnprocessableEntity, "invalid_logo"},
		{http.MethodPut, "/reports/logo", "", http.StatusUnprocessableEntity, "invalid_logo"},
		{http.MethodPut, "/reports/logo", strings.Repeat("x", largestLogoFile+1), http.StatusRequestEntityTooLarge, "logo_too_large"},
		{http.MethodPut, "/reports/logo", string(logo), http.StatusOK, `"logo":"/api/v1/reports/logo?`},
		{http.MethodGet, "/reports/logo", "", http.StatusOK, "PNG"},
		{http.MethodGet, "/settings", "", http.StatusOK, `"reports":{"send":true,"name":"Їжак","logo":"/api/v1/reports/logo?`},
		{http.MethodDelete, "/reports/logo", "", http.StatusOK, `"send":true`},
		{http.MethodGet, "/reports/" + name + "/" + site.ID + "?language=xx", "", http.StatusBadRequest, "invalid_language"},
		{http.MethodGet, "/reports/2020-01/" + site.ID, "", http.StatusNotFound, "no_report"},
		{http.MethodGet, "/reports/" + name + "/nobody", "", http.StatusNotFound, "no_report"},
		{http.MethodPost, "/reports/" + name + "/nobody/send", "", http.StatusNotFound, "no_report"},
		{http.MethodPost, "/reports/" + name + "/" + site.ID + "/send", "", http.StatusOK, `"months"`},
		{http.MethodGet, "/reports/current/" + site.ID + "/work", "", http.StatusOK, `{"done":"","next":"","score_before":null,"score_after":null,"offer":"","before":{`},
		{http.MethodPut, "/reports/current/" + site.ID + "/work", `{"done":"Work","score_before":71,"score_after":84}`, http.StatusOK, `"written":["` + site.ID + `"]`},
		{http.MethodGet, "/reports/" + name + "/" + site.ID + "/work", "", http.StatusOK, `"done":"Work","next":"","score_before":71,"score_after":84`},
		{http.MethodPut, "/reports/current/" + site.ID + "/work", `{"done":"☕"}`, http.StatusUnprocessableEntity, "invalid_work"},
		{http.MethodPut, "/reports/current/" + site.ID + "/work", `{"done":5}`, http.StatusBadRequest, "invalid_json"},
		{http.MethodPut, "/reports/current/nobody/work", `{"done":"x"}`, http.StatusNotFound, "no_report"},
		{http.MethodGet, "/reports/first/nobody/work", "", http.StatusNotFound, "no_report"},
		{http.MethodPut, "/reports/first/" + site.ID + "/work", `{"offer":"More work"}`, http.StatusOK, `"written":true`},
		{http.MethodGet, "/reports/first/" + site.ID, "", http.StatusOK, "%PDF"},
		{http.MethodPost, "/reports/first/" + site.ID + "/send", "", http.StatusOK, `"first":[{`},
	} {
		status, _, body := request(step.method, step.path, []byte(step.body))
		if status != step.status || !bytes.Contains(body, []byte(step.want)) {
			t.Fatalf("%s %s: status = %d, body = %.300s", step.method, step.path, status, body)
		}
	}
	if len(test.posts) != 2 || !strings.HasPrefix(test.posts[0].file, "1.1.1.1-") || !strings.HasSuffix(test.posts[1].file, time.Now().In(test.zone).Format(time.DateOnly)+".pdf") {
		t.Fatalf("sent = %v", test.sent())
	}

	status, header, file := request(http.MethodGet, "/reports/"+name+"/"+site.ID+"?language=de", nil)
	if status != http.StatusOK || header.Get("Content-Type") != "application/pdf" || header.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(header.Get("Content-Disposition"), `inline; filename="1.1.1.1-`) || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d, header = %v", status, header)
	}
	if text := textOfPDF(t, file); !strings.Contains(text, "Verfügbarkeit") || !strings.HasPrefix(text, "Їжак\n") {
		t.Fatalf("text = %q", text)
	}

	test.refuse = func(reportPost) int { return http.StatusForbidden }
	if status, _, body := request(http.MethodPost, "/reports/"+name+"/"+site.ID+"/send", nil); status != http.StatusBadGateway || !bytes.Contains(body, []byte("report_not_sent")) || bytes.Contains(body, []byte(testTelegramToken)) {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	test.sender = nil
	if status, _, body := request(http.MethodPost, "/reports/"+name+"/"+site.ID+"/send", nil); status != http.StatusConflict || !bytes.Contains(body, []byte("telegram_not_connected")) {
		t.Fatalf("status = %d, body = %s", status, body)
	}

	// Without the password there are no reports.
	locked, handler := newPanelTestServer(t, "key")
	handler.SetReports(reports)
	for _, path := range []string{"/api/v1/reports", "/api/v1/reports/logo", "/api/v1/reports/" + name + "/" + site.ID, "/api/v1/reports/first/" + site.ID + "/work"} {
		if resp := panelRequest(t, locked, http.MethodGet, path, "", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d", path, resp.StatusCode)
		}
	}
}

func TestReportsMoveWithTheData(t *testing.T) {
	zone := kyiv(t)
	install := func(desktop bool) *testInstallation {
		installation := openTestInstallation(t, t.TempDir(), desktop)
		installation.reports = NewReports(installation.dir, installation.repo, installation.clients, func() AlertPolicy { return AlertPolicy{} }, func() *TelegramSender { return nil }, slog.New(slog.DiscardHandler))
		installation.reports.zone = zone
		return installation
	}
	month, next := time.Date(2026, 11, 1, 0, 0, 0, 0, zone), time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	home := install(false)
	site := (&reportStory{repo: home.repo, zone: zone}).site(t, "http://1.1.1.1/shop", month, month, next, time.Hour, steady(300))
	if err := home.reports.Choose(ReportsChoice{Send: true, Language: "de", Name: "Kvitka"}); err != nil {
		t.Fatal(err)
	}
	if err := home.reports.SetLogo(encodedPicture(t, paintedPicture(40, 30, color.Black, color.Black, image.Rectangle{}), png.Encode)); err != nil {
		t.Fatal(err)
	}
	home.reports.look(t.Context(), next.Add(time.Hour))
	if err := home.reports.SetWork("2026-11", site.ID, WorkNote{Done: "Work"}, next.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	file := home.copy(t)

	for name, desktop := range map[string]bool{"a new server": false, "a computer at home": true} {
		heir := install(desktop)
		if _, err := heir.Import(bytes.NewReader(file), testCopyPassword); err != nil {
			t.Fatal(err)
		}
		status, err := heir.reports.Status(next.Add(2 * time.Hour))
		if err != nil || len(status.Months) != 1 || status.Months[0].Sites[0].ID != site.ID || status.Name != "Kvitka" || status.Language != "de" || status.Logo == "" {
			t.Fatalf("%s: status = %+v, error = %v", name, status, err)
		}
		if report, err := heir.reports.Report("2026-11", site.ID, "en", next); err != nil || !strings.Contains(report.Caption, "• Work") {
			t.Fatalf("%s: caption = %q, error = %v", name, report.Caption, err)
		}
		// Two programs must not send the same reports.
		if status.Send == desktop {
			t.Fatalf("%s: send = %v", name, status.Send)
		}
	}
	// A copy from before the reports leaves the archive alone.
	old := openTestInstallation(t, t.TempDir(), false)
	old.add(t, "http://1.1.1.1/old", true)
	if _, err := home.Import(bytes.NewReader(old.copy(t)), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := home.reports.Report("2026-11", site.ID, "", next); err != nil {
		t.Fatal(err)
	}
}

func TestReportsRun(t *testing.T) {
	test := newReportTest(t)
	reports := test.open()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { reports.Run(ctx); close(done) }()
	if err := reports.Choose(ReportsChoice{Language: "en"}); err != nil {
		t.Fatal(err)
	}
	last := time.Now().In(test.zone)
	file := filepath.Join(test.dir, reportsFolder, time.Date(last.Year(), last.Month()-1, 1, 0, 0, 0, 0, test.zone).Format(monthLayout)+".json")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(file); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a change of the settings does not wake the reports up")
		}
	}
	stop()
	<-done
}
