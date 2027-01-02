package sitechecker

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func score(value int) *int { return &value }

// A client with a site and the work of December.
func workStory(t *testing.T) (test *reportTest, reports *Reports, clients *clientsTest, client Client, site Monitor) {
	t.Helper()
	test = newReportTest(t)
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, test.zone), time.Date(2027, 1, 1, 0, 0, 0, 0, test.zone)
	site = test.site(t, "http://1.1.1.1/shop", month.AddDate(-1, 0, 0), month, next, 10*time.Minute, steady(300))
	clients = &clientsTest{Clients: test.clients, repo: test.repo, dir: test.dir}
	client = clients.save(t, "", ClientInput{Name: "Demo Shop", Language: "uk", SiteIDs: []string{site.ID}, Send: true})
	reports = test.open()
	if err := reports.Choose(ReportsChoice{Send: true, Language: "en", Signed: true}); err != nil {
		t.Fatal(err)
	}
	return test, reports, clients, client, site
}

func TestWorkGoesIntoTheReportOfTheMonth(t *testing.T) {
	test, reports, _, client, site := workStory(t)
	december, next := time.Date(2026, 12, 20, 12, 0, 0, 0, test.zone), time.Date(2027, 1, 1, 0, 0, 0, 0, test.zone)
	note := WorkNote{Done: "  - Виправлено 38 canonical\r\n\n2. Написано 12 title\n• Новий кеш  ", Next: "Розмітка товарів", ScoreBefore: score(71), ScoreAfter: score(84)}
	if err := reports.SetWork("current", client.ID, note, december); err != nil {
		t.Fatal(err)
	}
	status, err := reports.Status(december)
	if err != nil || !slices.Equal(status.Months[0].Written, []string{client.ID}) {
		t.Fatalf("status = %+v, error = %v", status, err)
	}

	// The report that goes out by itself has the text, also after a restart.
	reports = test.open()
	reports.look(t.Context(), next.Add(reportsHour*time.Hour))
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage", "1.1.1.1-shop-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
	caption := "Звіт про сайт: 1.1.1.1/shop, грудень 2026\n\nSEO-оцінка зросла з 71 до 84.\n\nЩо зроблено:\n• Виправлено 38 canonical\n• Написано 12 title\n• Новий кеш\n\nВаш сайт працював без збоїв.\n"
	if got := test.posts[1].caption; !strings.HasPrefix(got, caption) {
		t.Fatalf("caption = %q", got)
	}
	checkPDF(t, test.posts[1].content)
	text := textOfPDF(t, test.posts[1].content)
	order := -1
	for _, want := range []string{"SEO-оцінка зросла з 71 до 84", "було 71", "стало 84 зі 100", "Що зроблено", "Виправлено 38 canonical", "Новий кеш", "Що далі", "Розмітка товарів", "1 / 2", "Кількість перевірок", "2 / 2"} {
		index := strings.Index(text, want)
		if index <= order {
			t.Fatalf("%q is not in its place:\n%s", want, text)
		}
		order = index
	}

	// The page of the only site of a client opens the same report.
	if report, err := reports.Report("2026-12", site.ID, "", next); err != nil || !strings.Contains(report.Caption, "з 71 до 84") {
		t.Fatalf("caption = %q, error = %v", report.Caption, err)
	}
	// The next month begins with what was promised.
	work, err := reports.Work("2027-01", client.ID, next.AddDate(0, 0, 20))
	if err != nil || work.Before.Next != "Розмітка товарів" || *work.Before.ScoreAfter != 84 || !work.empty() {
		t.Fatalf("work = %+v, error = %v", work, err)
	}
	// An empty text takes the page away again.
	if err := reports.SetWork("2026-12", client.ID, WorkNote{Done: " \n "}, next); err != nil {
		t.Fatal(err)
	}
	if report, err := reports.Report("2026-12", client.ID, "", next); err != nil || strings.Contains(report.Caption, "Що зроблено") || bytes.Count(report.Content, []byte("/Type /Page ")) != 1 {
		t.Fatalf("caption = %q, error = %v", report.Caption, err)
	}
}

func TestReminderBeforeTheReports(t *testing.T) {
	test, reports, clients, client, _ := workStory(t)
	month := time.Date(2026, 12, 1, 0, 0, 0, 0, test.zone)
	quiet := test.site(t, "http://1.1.1.1/quiet", month, month, month.AddDate(0, 1, 0), time.Hour, steady(300))
	clients.save(t, "", ClientInput{Name: "Quiet", SiteIDs: []string{quiet.ID}})
	last := time.Date(2026, 12, 31, 0, 0, 0, 0, test.zone)
	// November has no reports to send, so the other messages are only these.
	for _, early := range []time.Time{last.Add(-2 * time.Hour), last.Add(9 * time.Hour)} {
		reports.look(t.Context(), early)
	}
	if len(test.posts) != 0 {
		t.Fatalf("sent = %v", test.sent())
	}
	test.refuse = func(reportPost) int { return http.StatusBadGateway }
	reports.look(t.Context(), last.Add(10*time.Hour))
	test.refuse = nil
	reports.look(t.Context(), last.Add(10*time.Hour+time.Minute)) // too early to try again
	if len(test.posts) != 0 {
		t.Fatalf("sent = %v", test.sent())
	}
	for _, later := range []time.Duration{11 * time.Hour, 12 * time.Hour} {
		reports.look(t.Context(), last.Add(later))
	}
	if len(test.posts) != 1 || !strings.Contains(test.posts[0].caption, "December") || !strings.Contains(test.posts[0].caption, "what was done: Demo Shop.\n") {
		t.Fatalf("posts = %+v", test.posts)
	}

	// Whoever wrote the text in time hears nothing.
	if err := reports.SetWork("2027-01", client.ID, WorkNote{Done: "Work"}, last.AddDate(0, 0, 20)); err != nil {
		t.Fatal(err)
	}
	test.posts = nil
	reports.look(t.Context(), time.Date(2027, 1, 31, 10, 0, 0, 0, test.zone))
	for _, post := range test.posts {
		if strings.Contains(post.caption, "what was done") {
			t.Fatalf("posts = %+v", test.posts)
		}
	}
}

func TestFirstReportCrossesTheMonth(t *testing.T) {
	test := newReportTest(t)
	began, now := time.Date(2027, 1, 25, 15, 30, 0, 0, test.zone), time.Date(2027, 2, 5, 12, 0, 0, 0, test.zone)
	shop := test.site(t, "http://1.1.1.1/shop", began, began, now, 10*time.Minute, steady(300))
	blog := test.site(t, "http://1.1.1.1/blog", began.AddDate(0, 0, 3), began.AddDate(0, 0, 3), now, 10*time.Minute, steady(300))
	old := test.site(t, "http://1.1.1.1/old", began.AddDate(0, -6, 0), began, now, time.Hour, steady(300))
	test.outage(shop, time.Date(2027, 1, 31, 23, 50, 0, 0, test.zone), 30*time.Minute, 3, "unexpected status 500")
	clients := &clientsTest{Clients: test.clients, repo: test.repo, dir: test.dir}
	client := clients.save(t, "", ClientInput{Name: "Demo Shop", Language: "uk", SiteIDs: []string{shop.ID, blog.ID}, Send: true})
	reports := test.open()

	status, err := reports.Status(now)
	if err != nil || len(status.First) != 1 || status.First[0].ID != client.ID || !status.First[0].Since.Equal(began) || status.First[0].Written || len(status.First[0].Sites) != 2 {
		t.Fatalf("first = %+v, error = %v", status.First, err)
	}
	offer := "Щомісяця: 10 правок, нагляд за сайтом і такий звіт.\n16 000 грн"
	if err := reports.SetWork(firstPeriod, client.ID, WorkNote{Done: "Перевірено 300 сторінок", Offer: offer}, now); err != nil {
		t.Fatal(err)
	}
	report, err := reports.Report(firstPeriod, client.ID, "", now)
	if err != nil || report.Name != "Demo-Shop-2027-02-05.pdf" || !strings.HasPrefix(report.Caption, "Звіт про сайти: Demo Shop, 25 січня – 5 лютого 2027 р.\n\nЩо зроблено:\n• Перевірено 300 сторінок\n\n") {
		t.Fatalf("name = %q, caption = %q, error = %v", report.Name, report.Caption, err)
	}
	checkPDF(t, report.Content)
	text := textOfPDF(t, report.Content)
	for _, want := range []string{"25 січня – 5 лютого 2027 р.", "Подальша підтримка", "16 000 грн", "30 хв", "31 січня"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not have %q:\n%s", want, text)
		}
	}
	// The outage is there once, though it crosses midnight and the month.
	sites := reports.firstSites(client.ID, now)
	if len(sites) != 2 || len(sites[1].Outages) != 1 || len(sites[1].Days) != 12 || sites[1].Covered < 0.999 {
		t.Fatalf("sites = %+v", sites)
	}
	if _, err := reports.Report(firstPeriod, old.ID, "", now); !errors.Is(err, errNoReport) {
		t.Fatalf("an old site has no first report: error = %v", err)
	}
	if _, err := reports.Report(firstPeriod, client.ID, "", began.AddDate(0, 0, 32)); !errors.Is(err, errNoReport) {
		t.Fatalf("after the audit: error = %v", err)
	}

	// The offer waits for the next client, and the promise for the next month.
	if work, err := reports.Work(firstPeriod, old.ID, now); err != nil || work.UsualOffer != offer || !work.Before.empty() {
		t.Fatalf("work = %+v, error = %v", work, err)
	}
	if work, err := reports.Work("2027-02", client.ID, now); err != nil || work.Before.Done != "Перевірено 300 сторінок" {
		t.Fatalf("work = %+v, error = %v", work, err)
	}
}

func TestWorkIsChecked(t *testing.T) {
	test, reports, _, client, _ := workStory(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, test.zone)
	var undrawable *errUndrawable
	for name, test := range map[string]struct {
		month, id string
		note      WorkNote
		want      error
	}{
		"a long text":     {"current", client.ID, WorkNote{Done: strings.Repeat("я", longestDone+1)}, errWorkTooLong},
		"a long offer":    {"current", client.ID, WorkNote{Offer: strings.Repeat("я", longestOffer+1)}, errWorkTooLong},
		"a high score":    {"current", client.ID, WorkNote{ScoreAfter: score(101)}, errWorkScore},
		"a negative one":  {"current", client.ID, WorkNote{ScoreBefore: score(-1), ScoreAfter: score(5)}, errWorkScore},
		"half a score":    {"current", client.ID, WorkNote{ScoreBefore: score(5)}, errWorkScore},
		"a wrong month":   {"2026-13", client.ID, WorkNote{Done: "x"}, errNoReport},
		"an unknown site": {"current", "nobody", WorkNote{Done: "x"}, errNoReport},
	} {
		if err := reports.SetWork(test.month, test.id, test.note, now); !errors.Is(err, test.want) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	if err := reports.SetWork("current", client.ID, WorkNote{Done: "Готово 🎉"}, now); !errors.As(err, &undrawable) || undrawable.letters != "🎉" {
		t.Errorf("error = %v", err)
	}
	// A file that the program cannot read stays as it is.
	path := filepath.Join(test.dir, workFileName)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	reports = test.open()
	if err := reports.SetWork("current", client.ID, WorkNote{Done: "x"}, now); !errors.Is(err, errWorkUnreadable) {
		t.Fatalf("error = %v", err)
	}
	if content, _ := os.ReadFile(path); string(content) != "{" {
		t.Fatalf("content = %q", content)
	}
}

func TestLongWorkGoesOn(t *testing.T) {
	zone := kyiv(t)
	line := strings.Repeat("Виправлено сторінку каталогу, ", 6) + "готово"
	note := WorkNote{Done: strings.Repeat(line+"\n", 10), Next: strings.Repeat("Наступна сторінка\n", 40), Offer: strings.Repeat("Підтримка щомісяця. ", 30), ScoreBefore: score(84), ScoreAfter: score(71)}
	note, err := note.checked()
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range clientLanguages {
		report := clientReport{Client: "Demo", Sites: []SiteMonth{sampleMonth(zone, 3), sampleMonth(zone, 0)}, Work: note}
		file := monthlyReport(report, language, ReportLook{Signed: true}, zone)
		checkPDF(t, file)
		text := textOfPDF(t, file)
		if got := strings.Count(text, "Наступна сторінка"); got != 40 {
			t.Errorf("%s: %d of 40 lines", language.Code, got)
		}
		if pages := bytes.Count(file, []byte("/Type /Page ")); pages != 6 {
			t.Errorf("%s: %d pages", language.Code, pages)
		}
		if caption := language.caption(report, zone); utf8.RuneCountInString(caption) > 1024 || !strings.Contains(caption, "…\n") {
			t.Errorf("%s: caption = %q", language.Code, caption)
		}
	}
	// One endless line does not fill the message.
	if caption := clientLanguages[0].workInShort(WorkNote{Done: strings.Repeat("я", 2000)}); utf8.RuneCountInString(caption) > longestWorkCaption+2 {
		t.Errorf("caption has %d characters", utf8.RuneCountInString(caption))
	}
}

func TestOldWorkIsForgotten(t *testing.T) {
	test, reports, _, client, _ := workStory(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, test.zone)
	for _, month := range []string{"2025-11", "2025-12", firstPeriod, "2026-01"} {
		if err := reports.SetWork(month, client.ID, WorkNote{Done: month}, now.AddDate(-1, 0, 0)); err != nil {
			t.Fatal(err)
		}
	}
	reports.look(t.Context(), time.Date(2027, 1, 1, 1, 0, 0, 0, test.zone))
	kept := []string{}
	for _, note := range reports.work.Notes {
		kept = append(kept, note.Period)
	}
	if !slices.Equal(kept, []string{"2026-01"}) {
		t.Fatalf("kept = %v", kept)
	}
}

func TestPeriodsInWords(t *testing.T) {
	zone := kyiv(t)
	at := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 12, 0, 0, 0, zone)
	}
	for code, want := range map[string][4]string{
		"en": {"5 to 9 January 2027", "25 January to 5 February 2027", "25 December 2026 to 5 January 2027", "5 January 2027"},
		"uk": {"5–9 січня 2027 р.", "25 січня – 5 лютого 2027 р.", "25 грудня 2026 р. – 5 січня 2027 р.", "5 січня 2027 р."},
		"de": {"5.–9. Januar 2027", "25. Januar – 5. Februar 2027", "25. Dezember 2026 – 5. Januar 2027", "5. Januar 2027"},
		"pl": {"5–9 stycznia 2027 r.", "25 stycznia – 5 lutego 2027 r.", "25 grudnia 2026 r. – 5 stycznia 2027 r.", "5 stycznia 2027 r."},
	} {
		for index, span := range [][2]time.Time{
			{at(2027, 1, 5), at(2027, 1, 9)}, {at(2027, 1, 25), at(2027, 2, 5)}, {at(2026, 12, 25), at(2027, 1, 5)}, {at(2027, 1, 5), at(2027, 1, 5).Add(time.Hour)},
		} {
			if got := languageOf(code).period(SiteMonth{From: span[0], To: span[1]}, zone); got != want[index] {
				t.Errorf("%s: %q, want %q", code, got, want[index])
			}
		}
	}
}

func TestScoreNews(t *testing.T) {
	for _, test := range []struct {
		before, after *int
		want          string
	}{
		{nil, nil, ""}, {nil, score(84), "SEO-оцінка: 84 зі 100"}, {score(71), score(84), "SEO-оцінка зросла з 71 до 84"},
		{score(84), score(71), "SEO-оцінка знизилася з 84 до 71"}, {score(84), score(84), "SEO-оцінка не змінилася: 84 зі 100"},
	} {
		if got := languageOf("uk").scoreNews(WorkNote{ScoreBefore: test.before, ScoreAfter: test.after}); got != test.want {
			t.Errorf("%q, want %q", got, test.want)
		}
	}
}
