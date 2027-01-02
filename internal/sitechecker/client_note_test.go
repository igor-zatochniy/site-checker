package sitechecker

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestClientNotes(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, time.December, day, hour, minute, 0, 0, kyiv)
	}
	now := at(26, 14, 0)
	monitor := Monitor{URL: "https://kvitka-shop.example/"}
	incident := func(start, end time.Time) *Incident {
		return &Incident{FirstFailureAt: start, ResolvedAt: end, LastAlertedAt: start}
	}
	down := siteState{monitor: monitor, open: incident(at(26, 11, 5), time.Time{})}
	unnoticed := siteState{monitor: monitor, open: &Incident{FirstFailureAt: at(15, 2, 5)}}
	night := siteState{monitor: monitor, last: incident(at(26, 2, 5), at(26, 2, 49))}
	midnight := siteState{monitor: monitor, last: incident(at(25, 23, 50), at(26, 1, 0))}
	yesterday := siteState{monitor: monitor, last: incident(at(25, 15, 0), at(25, 17, 0))}
	quiet := siteState{monitor: monitor, stats: PeriodStats{ChecksTotal: 43_102, FailedChecks: 12, UptimePercent: 99.972}}
	flawless := siteState{monitor: monitor, stats: PeriodStats{ChecksTotal: 21}}
	checkedAt := func(state siteState, moment time.Time) siteState {
		state.monitor.LastCheckedAt, state.monitor.IntervalSeconds, state.monitor.TimeoutSeconds = moment, 60, 5
		return state
	}
	proven, stale := checkedAt(night, at(26, 13, 59)), checkedAt(quiet, at(26, 11, 12))

	for _, test := range []struct {
		language string
		state    siteState
		zone     *time.Location
		want     string
	}{
		{"en", down, kyiv, "Your site kvitka-shop.example stopped answering today at 11:05. We noticed it right away and are working on it. We will write as soon as it is back."},
		{"uk", down, kyiv, "Ваш сайт kvitka-shop.example перестав відповідати сьогодні об 11:05. Ми одразу це помітили й уже працюємо над цим. Напишемо, щойно він запрацює."},
		{"ru", down, kyiv, "Ваш сайт kvitka-shop.example перестал отвечать сегодня в 11:05. Мы сразу это заметили и уже работаем над этим. Напишем, как только он заработает."},
		{"de", down, kyiv, "Ihre Website kvitka-shop.example ist heute um 11:05 Uhr ausgefallen. Wir haben es sofort bemerkt und arbeiten daran. Wir melden uns, sobald sie wieder erreichbar ist."},
		{"en", unnoticed, kyiv, "Your site kvitka-shop.example stopped answering on 15 December at 02:05. We are working on it. We will write as soon as it is back."},
		{"de", unnoticed, kyiv, "Ihre Website kvitka-shop.example ist am 15. Dezember um 02:05 Uhr ausgefallen. Wir arbeiten bereits daran. Wir melden uns, sobald sie wieder erreichbar ist."},
		{"uk", unnoticed, nil, "Ваш сайт kvitka-shop.example не відповідає. Ми вже працюємо над цим. Напишемо, щойно він запрацює."},
		{"en", night, kyiv, "Your site kvitka-shop.example is working again. It did not answer for 44 minutes, from 02:05 to 02:49 today. We keep watching it."},
		{"uk", night, kyiv, "Ваш сайт kvitka-shop.example знову працює. Він не відповідав 44 хвилини, сьогодні з 02:05 до 02:49. Ми й далі стежимо за ним."},
		{"ru", night, nil, "Ваш сайт kvitka-shop.example снова работает. Он не отвечал 44 минуты. Мы продолжаем следить за ним."},
		{"de", night, kyiv, "Ihre Website kvitka-shop.example ist wieder erreichbar. Sie war 44 Minuten nicht erreichbar, heute von 02:05 bis 02:49 Uhr. Wir behalten sie weiter im Blick."},
		{"en", midnight, kyiv, "Your site kvitka-shop.example is working again. It did not answer for 1 h 10 min, from 23:50 on 25 December to 01:00 on 26 December. We keep watching it."},
		{"uk", midnight, kyiv, "Ваш сайт kvitka-shop.example знову працює. Він не відповідав 1 год 10 хв, з 23:50 25 грудня до 01:00 26 грудня. Ми й далі стежимо за ним."},
		{"de", midnight, kyiv, "Ihre Website kvitka-shop.example ist wieder erreichbar. Sie war 1 Std. 10 Min. nicht erreichbar, vom 25. Dezember, 23:50 Uhr, bis zum 26. Dezember, 01:00 Uhr. Wir behalten sie weiter im Blick."},
		{"ru", yesterday, kyiv, "Ваш сайт kvitka-shop.example снова работает. Он не отвечал 2 часа, вчера с 15:00 до 17:00. Мы продолжаем следить за ним."},
		{"en", quiet, kyiv, "Your site kvitka-shop.example is working. In the last 30 days we checked it 43,102 times, and it answered 99.97% of the time."},
		{"uk", quiet, kyiv, "Ваш сайт kvitka-shop.example працює. За останні 30 днів ми перевірили його 43\u00a0102 рази, доступність – 99,97%."},
		{"de", quiet, kyiv, "Ihre Website kvitka-shop.example ist erreichbar. In den letzten 30 Tagen haben wir sie 43.102 Mal geprüft, die Verfügbarkeit lag bei 99,97\u00a0%."},
		{"pl", down, kyiv, "Państwa strona kvitka-shop.example przestała odpowiadać dzisiaj o 11:05. Zauważyliśmy to od razu i już nad tym pracujemy. Damy znać, gdy tylko znów zacznie działać."},
		{"pl", unnoticed, kyiv, "Państwa strona kvitka-shop.example przestała odpowiadać 15 grudnia o 02:05. Już nad tym pracujemy. Damy znać, gdy tylko znów zacznie działać."},
		{"pl", night, kyiv, "Państwa strona kvitka-shop.example znowu działa. Nie odpowiadała przez 44 minuty, dzisiaj od 02:05 do 02:49. Nadal ją obserwujemy."},
		{"pl", midnight, kyiv, "Państwa strona kvitka-shop.example znowu działa. Nie odpowiadała przez 1 godz. 10 min, od 23:50 25 grudnia do 01:00 26 grudnia. Nadal ją obserwujemy."},
		{"pl", quiet, kyiv, "Państwa strona kvitka-shop.example działa. W ciągu ostatnich 30 dni sprawdziliśmy ją 43\u00a0102 razy, dostępność wyniosła 99,97%."},
		{"ru", flawless, kyiv, "Ваш сайт kvitka-shop.example работает. За последние 30 дней мы проверили его 21 раз, доступность – 100%."},
		{"uk", siteState{monitor: monitor}, kyiv, "Ваш сайт kvitka-shop.example працює. Ми й далі його перевіряємо."},

		// The client reads how long it took and what shows that it is over.
		{"en", proven, kyiv, "Your site kvitka-shop.example is working again. It did not answer for 44 minutes, from 02:05 to 02:49 today. Our check today at 13:59 confirmed that it works. We keep watching it."},
		{"uk", proven, kyiv, "Ваш сайт kvitka-shop.example знову працює. Він не відповідав 44 хвилини, сьогодні з 02:05 до 02:49. Перевірка сьогодні о 13:59 підтвердила, що він працює. Ми й далі стежимо за ним."},
		{"ru", proven, nil, "Ваш сайт kvitka-shop.example снова работает. Он не отвечал 44 минуты. Последняя проверка подтвердила, что он работает. Мы продолжаем следить за ним."},
		{"de", proven, kyiv, "Ihre Website kvitka-shop.example ist wieder erreichbar. Sie war 44 Minuten nicht erreichbar, heute von 02:05 bis 02:49 Uhr. Unsere Prüfung heute um 13:59 Uhr hat bestätigt, dass sie erreichbar ist. Wir behalten sie weiter im Blick."},
		{"pl", proven, kyiv, "Państwa strona kvitka-shop.example znowu działa. Nie odpowiadała przez 44 minuty, dzisiaj od 02:05 do 02:49. Sprawdzenie dzisiaj o 13:59 potwierdziło, że działa. Nadal ją obserwujemy."},

		// Nobody looked for hours, so the note does not promise that it works.
		{"en", stale, kyiv, "Your site kvitka-shop.example was working at our last check, today at 11:12."},
		{"uk", stale, kyiv, "Ваш сайт kvitka-shop.example працював під час останньої перевірки, сьогодні об 11:12."},
		{"de", stale, nil, "Ihre Website kvitka-shop.example war bei unserer letzten Prüfung erreichbar."},
	} {
		if got := languageOf(test.language).note(test.state, now, test.zone); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.language, got, test.want)
		}
	}
	for count, want := range map[int]string{1: "1 хвилину", 2: "2 хвилини", 5: "5 хвилин", 11: "11 хвилин", 12: "12 хвилин", 21: "21 хвилину", 24: "24 хвилини"} {
		if got := languageOf("uk").duration(time.Duration(count) * time.Minute); got != want {
			t.Errorf("%d minutes = %q, want %q", count, got, want)
		}
	}
	for count, want := range map[int]string{1: "1 minutę", 2: "2 minuty", 5: "5 minut", 12: "12 minut", 21: "21 minut", 24: "24 minuty", 31: "31 minut"} {
		if got := languageOf("pl").duration(time.Duration(count) * time.Minute); got != want {
			t.Errorf("%d minutes = %q, want %q", count, got, want)
		}
	}
	for want, codes := range map[string][]string{"uk": {"", "uk"}, "de": {"fr", "de-AT"}, "pl": {"pl-PL"}, "en": {"", "fr"}} {
		if got := languageFor(codes...).Code; got != want {
			t.Errorf("language for %q = %q, want %q", codes, got, want)
		}
	}
}

func assertClientLanguage(t *testing.T, ctx context.Context, repo MonitorRepository) {
	t.Helper()
	monitor, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/client", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200, ClientLanguage: "de"})
	if err != nil || monitor.ClientLanguage != "de" {
		t.Fatalf("created = %+v, error = %v", monitor, err)
	}
	language := "uk"
	if monitor, err = repo.Update(ctx, monitor.ID, MonitorPatch{ClientLanguage: &language}); err != nil || monitor.ClientLanguage != language {
		t.Fatalf("updated = %+v, error = %v", monitor, err)
	}
	if monitor, err = repo.Get(ctx, monitor.ID); err != nil || monitor.ClientLanguage != language {
		t.Fatalf("read again = %+v, error = %v", monitor, err)
	}
}

func TestClientLanguageInMemory(t *testing.T) {
	assertClientLanguage(t, t.Context(), NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t))))
}

func TestClientNoteAndLanguageInTheAPI(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	monitor, err := handler.service.repo.Create(t.Context(), MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/monitors/" + monitor.ID
	read := func(method, path, body string, status int) map[string]any {
		t.Helper()
		resp := panelRequest(t, server, method, path, body, nil)
		var answer map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: status = %d, answer = %v, error = %v", method, path, resp.StatusCode, answer, err)
		}
		return answer
	}
	if got := read(http.MethodPatch, path, `{"client_language":"uk"}`, http.StatusOK)["client_language"]; got != "uk" {
		t.Fatalf("client_language = %v", got)
	}
	if got := read(http.MethodPatch, path, `{"interval_seconds":300}`, http.StatusOK)["client_language"]; got != "uk" {
		t.Fatalf("another change made it %v", got)
	}
	read(http.MethodPatch, path, `{"client_language":"xx"}`, http.StatusBadRequest)

	addTestCheck(t, t.Context(), handler.service.repo, monitor, false, 20, AlertPolicy{Enabled: true, FailureThreshold: 1})
	note := read(http.MethodGet, path+"/note?language=uk&time_zone=Europe/Kyiv", "", http.StatusOK)
	if text, _ := note["text"].(string); !strings.HasPrefix(text, "Ваш сайт 1.1.1.1 перестав відповідати ") || note["language"] != "uk" {
		t.Fatalf("note = %v", note)
	}
	read(http.MethodGet, path+"/note?language=fr", "", http.StatusBadRequest)
	read(http.MethodGet, path+"/note?language=en&time_zone=Mars", "", http.StatusBadRequest)
	read(http.MethodGet, "/api/v1/monitors/mon_gone/note?language=en", "", http.StatusNotFound)
}
