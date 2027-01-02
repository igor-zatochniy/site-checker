package sitechecker

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The examples in docs show what a client gets. The program itself draws them, so
// they never promise more than it can do. After a change in the reports run
// UPDATE_EXAMPLES=1 go test -run TestExampleReports ./internal/sitechecker.
var exampleReports = map[string]struct {
	sign string
	work WorkNote
}{
	"uk": {
		sign: "Igor Zatochniy · приклад, магазин вигаданий",
		work: WorkNote{
			Done: `Повернуто в пошук 14 товарів, які закривав помилковий noindex.
Виправлено canonical на 38 сторінках варіантів: тепер вони не конкурують між собою.
Написано нові title та description для 12 категорій.
Увімкнено кеш сторінок: сервер відповідає майже вдвічі швидше.
Знайдено причину збою 12 грудня: серверу бракувало пам’яті. Хостинг уже додав ресурсів.`,
			Next: `Розмітка товарів, щоб ціну й наявність було видно просто в Google.
Тексти для 6 категорій, які зараз на другій сторінці пошуку.
Перевірка тестового сайту перед оновленням дизайну.`,
		},
	},
	"en": {
		sign: "Igor Zatochniy · an example, the shop is made up",
		work: WorkNote{
			Done: `14 products are back in search: a wrong noindex had hidden them.
Canonicals are fixed on 38 pages with variants, so they no longer compete with each other.
12 categories have new titles and descriptions.
Pages are cached now, and the server answers almost twice as fast.
The outage on 12 December is explained: the server ran out of memory. The host has added more.`,
			Next: `Product markup, so that Google shows the price and the stock.
Texts for 6 categories that are on the second page of the search results.
A check of the test site before the new design goes live.`,
		},
	},
}

func exampleMonth(zone *time.Location) SiteMonth {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	outage := time.Date(2026, 12, 12, 3, 41, 0, 0, zone)
	site := SiteMonth{
		ID: "example", URL: "https://kvitka-shop.example/", From: from, To: from.AddDate(0, 1, 0), IntervalSeconds: 60, SlowestMS: 2140, Covered: 1,
		Outages: []SiteOutage{{From: outage, To: outage.Add(14 * time.Minute), Reason: reasonStatus, Status: 502}},
	}
	// The cache came on the 16th.
	answers := []float64{612, 598, 641, 655, 702, 688, 634, 607, 619, 648, 671, 733, 690, 645, 628, 402, 356, 341, 349, 338, 352, 361, 344, 333, 329, 337, 346, 351, 342, 336, 340}
	for day, answer := range answers {
		checks := MonthDay{Checks: 1440, AverageMS: answer}
		if day+1 == outage.Day() {
			checks.Failed = 14
		}
		site.Days = append(site.Days, checks)
		site.Checks += checks.Checks
		site.Failed += checks.Failed
		site.AverageMS += answer / float64(len(answers))
	}
	return site
}

func TestExampleReports(t *testing.T) {
	zone := kyiv(t)
	for code, example := range exampleReports {
		before, after := 71, 84
		example.work.ScoreBefore, example.work.ScoreAfter = &before, &after
		work, err := example.work.checked()
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		report := clientReport{Sites: []SiteMonth{exampleMonth(zone)}, Work: work}
		drawn := monthlyReport(report, languageOf(code), ReportLook{Name: example.sign, Signed: true}, zone)
		checkPDF(t, drawn)
		path := filepath.Join("..", "..", "docs", "example-report-"+code+".pdf")
		if os.Getenv("UPDATE_EXAMPLES") != "" {
			if err := os.WriteFile(path, drawn, 0o644); err != nil { // #nosec G306 -- everybody may read the example.
				t.Fatal(err)
			}
		}
		kept, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if textOfPDF(t, kept) != textOfPDF(t, drawn) {
			t.Errorf("%s is out of date: run UPDATE_EXAMPLES=1 go test -run TestExampleReports ./internal/sitechecker", path)
		}
	}
}
