package sitechecker

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// reportWords are the texts of a monthly report. They say the same as the
// report in the panel.
type reportWords struct {
	// Of the message with the file, about one site and about several.
	title, titleOfMany string
	// The month alone, as in "December 2026", and days from one to another.
	months        [12]string
	days          string // day, day, month, year
	span          string // day, month, day, month, year
	spanOfYears   string // two days with their years
	day           string // day, month, year
	headline      reportHeadline
	checksFine    string // checks
	oneFailed     string // checks
	severalFailed string // checks, failed checks
	fast, slow    string
	manyFast      string
	manySlow      string // site
	manySlowSites string // sites
	manyOne       string // site, duration
	oneOutage     string // moment
	outages       string // outages, duration, moment
	covered       string // percent
	manyOutages   string // outages, site, duration, moment

	uptime, average                                        string
	checks, outageCount, downtime, longest, coverage, pace string

	checkForms, outageForms func(count int) string

	// What a person wrote about the work.
	done, next, offer         string
	score, scoreUp, scoreDown string // one score, or the one before and the one now
	scoreSame                 string // score
	scoreWas, scoreIs         string // score

	daily, dailyNote, outageNote     string
	outageList, moreOutages, notOver string // more outages has a count
	zone                             string
	columns                          [5]string // site, uptime, outages, downtime, answer
	reasons                          map[string]string
	noAnswerIn                       string // seconds
	status                           string // code

	milliseconds, seconds, minutes, hours, hoursMinutes string
	signature                                           string
}

type reportHeadline struct {
	up, upWhenChecked string
	down              string // duration
	// About several sites: those that went down, and all of them.
	manyUp   string
	manyDown func(fell, total int) string
}

var wordsOfReports = map[string]*reportWords{
	"en": {
		title: "Website report", titleOfMany: "Report about your websites",
		months: [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		days:   "%d to %d %s %d", span: "%d %s to %d %s %d", spanOfYears: "%s to %s", day: "%d %s %d",
		done: "What was done", next: "What comes next", offer: "Ongoing support",
		score: "SEO score: %d out of 100", scoreUp: "SEO score rose from %d to %d", scoreDown: "SEO score fell from %d to %d", scoreSame: "SEO score stayed at %d out of 100", scoreWas: "%d before", scoreIs: "%d now, out of 100",
		headline: reportHeadline{
			"Your site stayed up", "There were no outages during the checks", "Your site was down for %s",
			"All of your sites stayed up",
			func(fell, total int) string {
				if fell == total {
					return "Every one of your sites went down"
				}
				return fmt.Sprintf("%d of your %d sites went down", fell, total)
			},
		},
		checksFine: "%s and not one failure.", oneFailed: "%s. One failed, and the site was back right away.",
		severalFailed: "%s. %s failed, and each time the site was back right away.",
		fast:          "The site also answered fast.", slow: "The site answers slowly, and that is worth fixing.",
		oneOutage: "It happened %s.", outages: "%s. The longest one lasted %s and began %s.",
		covered: "The checks were running %s of the time.",
		uptime:  "Uptime", average: "Average answer",
		checks: "Checks", outageCount: "Outages", downtime: "Total downtime", longest: "Longest answer", coverage: "Monitoring coverage", pace: "Time between checks",
		checkForms: simplePlural("check", "checks"), outageForms: simplePlural("outage", "outages"),
		manyFast: "Every site also answered fast.", manySlow: "%s answers slowly, and that is worth fixing.", manySlowSites: "These sites answer slowly, and that is worth fixing: %s.", manyOne: "%s was down for %s.",
		manyOutages: "%s. The longest one, on %s, lasted %s and began %s.",
		columns:     [5]string{"Site", "Uptime", "Outages", "Downtime", "Average answer"},
		daily:       "Day by day", dailyNote: "The higher the bar, the slower the answer.", outageNote: "An orange bar is a day with an outage.",
		outageList: "Outages", moreOutages: "Shorter outages that are not on this list: %s.", notOver: "not over yet",
		zone: "Time zone: %s.",
		reasons: map[string]string{
			"Text not found": "Text not found", "Robot check": "Robot check", reasonNoAnswer: "No response", reasonNoSignal: "No signal", "Domain not found": "Domain not found", "Certificate problem": "Certificate problem",
			"Connection refused": "Connection refused", "Connection dropped": "Connection dropped", "Too many redirects": "Too many redirects", reasonUnknown: "Request failed",
		},
		noAnswerIn: "No response within %d s", status: "Status %d",
		milliseconds: "%s ms", seconds: "%s s", minutes: "%d min", hours: "%d h", hoursMinutes: "%d h %d min",
		signature: "Checked with Site Checker",
	},
	"uk": {
		title: "Звіт про сайт", titleOfMany: "Звіт про сайти",
		months: [12]string{"січень", "лютий", "березень", "квітень", "травень", "червень", "липень", "серпень", "вересень", "жовтень", "листопад", "грудень"},
		days:   "%d–%d %s %d р.", span: "%d %s – %d %s %d р.", spanOfYears: "%s – %s", day: "%d %s %d р.",
		done: "Що зроблено", next: "Що далі", offer: "Подальша підтримка",
		score: "SEO-оцінка: %d зі 100", scoreUp: "SEO-оцінка зросла з %d до %d", scoreDown: "SEO-оцінка знизилася з %d до %d", scoreSame: "SEO-оцінка не змінилася: %d зі 100", scoreWas: "було %d", scoreIs: "стало %d зі 100",
		headline: reportHeadline{
			"Ваш сайт працював без збоїв", "Під час перевірок збоїв не було", "Ваш сайт не працював %s",
			"Усі ваші сайти працювали без збоїв",
			func(fell, total int) string {
				if fell == total {
					return "Збої були на кожному вашому сайті"
				}
				return fmt.Sprintf("Збої були на %d із %d ваших сайтів", fell, total)
			},
		},
		checksFine: "%s і жодної невдалої.", oneFailed: "%s. Одна була невдалою, і сайт одразу відновився.",
		severalFailed: "%s. Невдалих – %s, і щоразу сайт одразу відновлювався.",
		fast:          "Сайт також відповідав швидко.", slow: "Сайт відповідає повільно, це варто виправити.",
		oneOutage: "Це сталося %s.", outages: "%s. Найдовший тривав %s і почався %s.",
		covered: "Перевірки працювали %s часу.",
		uptime:  "Доступність сайту", average: "Середній час відповіді",
		checks: "Кількість перевірок", outageCount: "Кількість збоїв", downtime: "Загальний час простою", longest: "Найдовша відповідь", coverage: "Покриття моніторингом", pace: "Час між перевірками",
		checkForms: slavicPlural("перевірка", "перевірки", "перевірок"), outageForms: slavicPlural("збій", "збої", "збоїв"),
		manyFast: "Усі сайти відповідали швидко.", manySlow: "%s відповідає повільно, це варто виправити.", manySlowSites: "Повільно відповідають %s, це варто виправити.", manyOne: "%s не працював %s.",
		manyOutages: "%s. Найдовший, на %s, тривав %s і почався %s.",
		columns:     [5]string{"Сайт", "Доступність", "Збої", "Простій", "Відповідь"},
		daily:       "День за днем", dailyNote: "Що вищий стовпчик, то повільніша відповідь.", outageNote: "Помаранчевий – день зі збоєм.",
		outageList: "Збої", moreOutages: "Коротші збої, яких немає в списку: %s.", notOver: "ще триває",
		zone: "Часовий пояс: %s.",
		reasons: map[string]string{
			"Text not found": "Немає потрібного тексту", "Robot check": "Перевірка на робота", reasonNoAnswer: "Немає відповіді", reasonNoSignal: "Немає сигналу", "Domain not found": "Домен не знайдено", "Certificate problem": "Проблема із сертифікатом",
			"Connection refused": "З’єднання відхилено", "Connection dropped": "З’єднання обірвалося", "Too many redirects": "Забагато перенаправлень", reasonUnknown: "Запит не вдався",
		},
		noAnswerIn: "Немає відповіді %d с", status: "Статус %d",
		milliseconds: "%s мс", seconds: "%s с", minutes: "%d хв", hours: "%d год", hoursMinutes: "%d год %d хв",
		signature: "Перевірено в Site Checker",
	},
	"ru": {
		title: "Отчёт о сайте", titleOfMany: "Отчёт о сайтах",
		months: [12]string{"январь", "февраль", "март", "апрель", "май", "июнь", "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"},
		days:   "%d–%d %s %d г.", span: "%d %s – %d %s %d г.", spanOfYears: "%s – %s", day: "%d %s %d г.",
		done: "Что сделано", next: "Что дальше", offer: "Дальнейшая поддержка",
		score: "SEO-оценка: %d из 100", scoreUp: "SEO-оценка выросла с %d до %d", scoreDown: "SEO-оценка снизилась с %d до %d", scoreSame: "SEO-оценка не изменилась: %d из 100", scoreWas: "было %d", scoreIs: "стало %d из 100",
		headline: reportHeadline{
			"Ваш сайт работал без сбоев", "Во время проверок сбоев не было", "Ваш сайт не работал %s",
			"Все ваши сайты работали без сбоев",
			func(fell, total int) string {
				if fell == total {
					return "Сбои были на каждом вашем сайте"
				}
				return fmt.Sprintf("Сбои были на %d из %d ваших сайтов", fell, total)
			},
		},
		checksFine: "%s и ни одной неудачной.", oneFailed: "%s. Одна была неудачной, и сайт сразу восстановился.",
		severalFailed: "%s. Неудачных – %s, и каждый раз сайт сразу восстанавливался.",
		fast:          "Сайт также отвечал быстро.", slow: "Сайт отвечает медленно, это стоит исправить.",
		oneOutage: "Это случилось %s.", outages: "%s. Самый долгий длился %s и начался %s.",
		covered: "Проверки работали %s времени.",
		uptime:  "Доступность сайта", average: "Среднее время ответа",
		checks: "Количество проверок", outageCount: "Количество сбоев", downtime: "Общее время простоя", longest: "Самый долгий ответ", coverage: "Покрытие мониторингом", pace: "Время между проверками",
		checkForms: slavicPlural("проверка", "проверки", "проверок"), outageForms: slavicPlural("сбой", "сбоя", "сбоев"),
		manyFast: "Все сайты отвечали быстро.", manySlow: "%s отвечает медленно, это стоит исправить.", manySlowSites: "Медленно отвечают %s, это стоит исправить.", manyOne: "%s не работал %s.",
		manyOutages: "%s. Самый долгий, на %s, длился %s и начался %s.",
		columns:     [5]string{"Сайт", "Доступность", "Сбои", "Простой", "Ответ"},
		daily:       "День за днём", dailyNote: "Чем выше столбик, тем медленнее ответ.", outageNote: "Оранжевый – день со сбоем.",
		outageList: "Сбои", moreOutages: "Более короткие сбои, которых нет в списке: %s.", notOver: "ещё не закончился",
		zone: "Часовой пояс: %s.",
		reasons: map[string]string{
			"Text not found": "Нет нужного текста", "Robot check": "Проверка на робота", reasonNoAnswer: "Нет ответа", reasonNoSignal: "Нет сигнала", "Domain not found": "Домен не найден", "Certificate problem": "Проблема с сертификатом",
			"Connection refused": "Соединение отклонено", "Connection dropped": "Соединение оборвалось", "Too many redirects": "Слишком много перенаправлений", reasonUnknown: "Запрос не удался",
		},
		noAnswerIn: "Нет ответа %d с", status: "Статус %d",
		milliseconds: "%s мс", seconds: "%s с", minutes: "%d мин", hours: "%d ч", hoursMinutes: "%d ч %d мин",
		signature: "Проверено в Site Checker",
	},
	"de": {
		title: "Website-Bericht", titleOfMany: "Bericht über Ihre Websites",
		months: [12]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
		days:   "%d.–%d. %s %d", span: "%d. %s – %d. %s %d", spanOfYears: "%s – %s", day: "%d. %s %d",
		done: "Was erledigt wurde", next: "Wie es weitergeht", offer: "Laufende Betreuung",
		score: "SEO-Bewertung: %d von 100", scoreUp: "SEO-Bewertung von %d auf %d gestiegen", scoreDown: "SEO-Bewertung von %d auf %d gefallen", scoreSame: "SEO-Bewertung unverändert: %d von 100", scoreWas: "vorher %d", scoreIs: "jetzt %d von 100",
		headline: reportHeadline{
			"Ihre Website war durchgehend erreichbar", "Bei den Prüfungen gab es keine Ausfälle", "Ihre Website war %s nicht erreichbar",
			"Alle Ihre Websites waren durchgehend erreichbar",
			func(fell, total int) string {
				switch fell {
				case total:
					return "Jede Ihrer Websites ist ausgefallen"
				case 1:
					return fmt.Sprintf("Eine Ihrer %d Websites ist ausgefallen", total)
				}
				return fmt.Sprintf("%d Ihrer %d Websites sind ausgefallen", fell, total)
			},
		},
		checksFine: "%s und kein einziger Fehler.", oneFailed: "%s. Eine schlug fehl, danach war die Website sofort wieder da.",
		severalFailed: "%s. %s schlugen fehl, und jedes Mal war die Website sofort wieder da.",
		fast:          "Die Website hat auch schnell geantwortet.", slow: "Die Website antwortet langsam, das sollte man beheben.",
		oneOutage: "Das war %s.", outages: "%s. Der längste dauerte %s und begann %s.",
		covered: "Die Prüfungen liefen %s der Zeit.",
		uptime:  "Verfügbarkeit", average: "Durchschnittliche Antwortzeit",
		checks: "Prüfungen", outageCount: "Ausfälle", downtime: "Ausfallzeit insgesamt", longest: "Längste Antwortzeit", coverage: "Abdeckung der Überwachung", pace: "Zeit zwischen Prüfungen",
		checkForms: simplePlural("Prüfung", "Prüfungen"), outageForms: simplePlural("Ausfall", "Ausfälle"),
		manyFast: "Alle Websites haben auch schnell geantwortet.", manySlow: "%s antwortet langsam, das sollte man beheben.", manySlowSites: "Diese Websites antworten langsam, das sollte man beheben: %s.", manyOne: "%s war %s nicht erreichbar.",
		manyOutages: "%s. Der längste, auf %s, dauerte %s und begann %s.",
		columns:     [5]string{"Website", "Verfügbarkeit", "Ausfälle", "Ausfallzeit", "Antwortzeit"},
		daily:       "Tag für Tag", dailyNote: "Je höher der Balken, desto langsamer die Antwort.", outageNote: "Orange ist ein Tag mit einem Ausfall.",
		outageList: "Ausfälle", moreOutages: "Kürzere Ausfälle, die nicht in der Liste stehen: %s.", notOver: "dauert noch an",
		zone: "Zeitzone: %s.",
		reasons: map[string]string{
			"Text not found": "Text fehlt", "Robot check": "Roboterprüfung", reasonNoAnswer: "Keine Antwort", reasonNoSignal: "Kein Signal", "Domain not found": "Domain nicht gefunden", "Certificate problem": "Zertifikatsproblem",
			"Connection refused": "Verbindung abgelehnt", "Connection dropped": "Verbindung abgebrochen", "Too many redirects": "Zu viele Weiterleitungen", reasonUnknown: "Anfrage fehlgeschlagen",
		},
		noAnswerIn: "Keine Antwort in %d s", status: "Status %d",
		milliseconds: "%s ms", seconds: "%s s", minutes: "%d Min.", hours: "%d Std.", hoursMinutes: "%d Std. %d Min.",
		signature: "Geprüft mit Site Checker",
	},
	"pl": {
		title: "Raport o stronie", titleOfMany: "Raport o stronach",
		months: [12]string{"styczeń", "luty", "marzec", "kwiecień", "maj", "czerwiec", "lipiec", "sierpień", "wrzesień", "październik", "listopad", "grudzień"},
		days:   "%d–%d %s %d r.", span: "%d %s – %d %s %d r.", spanOfYears: "%s – %s", day: "%d %s %d r.",
		done: "Co zrobiono", next: "Co dalej", offer: "Dalsza opieka nad stroną",
		score: "Ocena SEO: %d na 100", scoreUp: "Ocena SEO wzrosła z %d do %d", scoreDown: "Ocena SEO spadła z %d do %d", scoreSame: "Ocena SEO bez zmian: %d na 100", scoreWas: "było %d", scoreIs: "jest %d na 100",
		headline: reportHeadline{
			"Państwa strona działała bez awarii", "Podczas kontroli nie było awarii", "Strona nie działała przez %s",
			"Wszystkie Państwa strony działały bez awarii",
			func(fell, total int) string {
				switch fell {
				case total:
					return "Każda z Państwa stron miała awarię"
				case 1:
					return fmt.Sprintf("Jedna z %d Państwa stron miała awarię", total)
				}
				return fmt.Sprintf("Awarie wystąpiły na %d z %d Państwa stron", fell, total)
			},
		},
		checksFine: "%s, ani jednej nieudanej.", oneFailed: "%s. Jedna była nieudana, a strona od razu znów działała.",
		severalFailed: "%s. Nieudanych: %s, a strona za każdym razem od razu znów działała.",
		fast:          "Do tego strona odpowiadała szybko.", slow: "Strona odpowiada wolno, warto to poprawić.",
		oneOutage: "Stało się to %s.", outages: "%s. Najdłuższa trwała %s i zaczęła się %s.",
		covered: "Kontrole działały przez %s czasu.",
		uptime:  "Dostępność strony", average: "Średni czas odpowiedzi",
		checks: "Liczba kontroli", outageCount: "Liczba awarii", downtime: "Łączny czas przestoju", longest: "Najdłuższa odpowiedź", coverage: "Pokrycie monitoringiem", pace: "Czas między kontrolami",
		checkForms: polishPlural("kontrola", "kontrole", "kontroli"), outageForms: polishPlural("awaria", "awarie", "awarii"),
		manyFast: "Do tego wszystkie strony odpowiadały szybko.", manySlow: "Strona %s odpowiada wolno, warto to poprawić.", manySlowSites: "Wolno odpowiadają %s, warto to poprawić.", manyOne: "Strona %s nie działała przez %s.",
		manyOutages: "%s. Najdłuższa, na %s, trwała %s i zaczęła się %s.",
		columns:     [5]string{"Strona", "Dostępność", "Awarie", "Przestój", "Odpowiedź"},
		daily:       "Dzień po dniu", dailyNote: "Im wyższy słupek, tym wolniejsza odpowiedź.", outageNote: "Pomarańczowy to dzień z awarią.",
		outageList: "Awarie", moreOutages: "Krótsze awarie, których nie ma na liście: %s.", notOver: "jeszcze trwa",
		zone: "Strefa czasowa: %s.",
		reasons: map[string]string{
			"Text not found": "Brak szukanego tekstu", "Robot check": "Weryfikacja antybotowa", reasonNoAnswer: "Brak odpowiedzi", reasonNoSignal: "Brak sygnału", "Domain not found": "Nie znaleziono domeny", "Certificate problem": "Problem z certyfikatem",
			"Connection refused": "Połączenie odrzucone", "Connection dropped": "Połączenie przerwane", "Too many redirects": "Zbyt wiele przekierowań", reasonUnknown: "Zapytanie nie powiodło się",
		},
		noAnswerIn: "Brak odpowiedzi przez %d s", status: "Status %d",
		milliseconds: "%s ms", seconds: "%s s", minutes: "%d min", hours: "%d godz.", hoursMinutes: "%d godz. %d min",
		signature: "Sprawdzono w Site Checker",
	},
}

const (
	// A slower answer than this deserves a word, as in the panel.
	slowAnswerMS = 1000
	// A report with less coverage says so in its first lines.
	wholeCoverage = 0.99
	// Telegram takes 1024 characters below a file.
	longestCaption = 950
)

func (l *clientLanguage) report() *reportWords { return wordsOfReports[l.Code] }

// monthName is "December 2026".
func (l *clientLanguage) monthName(month time.Time) string {
	return fmt.Sprintf("%s %d", l.report().months[month.Month()-1], month.Year())
}

// period names the days that the report covers.
func (l *clientLanguage) period(site SiteMonth, zone *time.Location) string {
	words := l.report()
	from, to := site.From.In(zone), site.To.Add(-time.Nanosecond).In(zone)
	start, end := l.months[from.Month()-1], l.months[to.Month()-1]
	day := func(moment time.Time, month string) string {
		return fmt.Sprintf(words.day, moment.Day(), month, moment.Year())
	}
	switch {
	case from.Year() != to.Year():
		return fmt.Sprintf(words.spanOfYears, day(from, start), day(to, end))
	case from.Month() != to.Month():
		return fmt.Sprintf(words.span, from.Day(), start, to.Day(), end, to.Year())
	case from.Day() != to.Day():
		return fmt.Sprintf(words.days, from.Day(), to.Day(), end, to.Year())
	}
	return day(to, end)
}

// periodOf is the month of a report, or its days if it is the first one.
func (l *clientLanguage) periodOf(report clientReport, zone *time.Location) string {
	if report.First {
		return l.period(togetherOf(report.Sites), zone)
	}
	return l.monthName(report.Sites[0].From.In(zone))
}

func (l *clientLanguage) number(value int) string {
	return strings.ReplaceAll(groupDigits(value), ",", l.thousands)
}

// answer is "420 ms" or "2.4 s".
func (l *clientLanguage) answer(milliseconds float64) string {
	if rounded := int(math.Round(milliseconds)); rounded < 1000 {
		return fmt.Sprintf(l.report().milliseconds, l.number(rounded))
	}
	seconds := strconv.FormatFloat(math.Round(milliseconds/100)/10, 'f', -1, 64)
	return fmt.Sprintf(l.report().seconds, strings.Replace(seconds, ".", l.decimal, 1))
}

// brief is a duration for a table, where the grammar of a sentence is wrong.
func (l *clientLanguage) brief(span time.Duration) string {
	words := l.report()
	if span > 0 && span < time.Minute {
		return fmt.Sprintf(words.seconds, l.number(int(span/time.Second)))
	}
	minutes := int(span.Round(time.Minute) / time.Minute)
	switch {
	case minutes < 60:
		return fmt.Sprintf(words.minutes, minutes)
	case minutes%60 == 0:
		return fmt.Sprintf(words.hours, minutes/60)
	default:
		return fmt.Sprintf(words.hoursMinutes, minutes/60, minutes%60)
	}
}

// share rounds down, but says 100% when less than half a percent is missing.
func (l *clientLanguage) share(part float64) string {
	if part >= 0.995 {
		return "100" + l.percent
	}
	return strconv.Itoa(max(1, int(part*100))) + l.percent
}

func (l *clientLanguage) reason(outage SiteOutage) string {
	words := l.report()
	switch {
	case outage.Status != 0:
		return fmt.Sprintf(words.status, outage.Status)
	case outage.WaitSeconds != 0:
		return fmt.Sprintf(words.noAnswerIn, outage.WaitSeconds)
	}
	if known, ok := words.reasons[outage.Reason]; ok {
		return known
	}
	return words.reasons[reasonUnknown]
}

// when names a moment in the middle of a sentence. A client may read the
// report days later, so it says no "today".
func (l *clientLanguage) when(moment time.Time, zone *time.Location) string {
	named := l.momentOf(moment, moment, zone)
	return l.moment(named.clock, named.day, 2)
}

// headline is the most important news about the site.
func (l *clientLanguage) headline(site SiteMonth) string {
	words := l.report().headline
	switch {
	case len(site.Outages) > 0:
		return fmt.Sprintf(words.down, l.duration(site.downtime()))
	case site.Covered < wholeCoverage:
		return words.upWhenChecked
	default:
		return words.up
	}
}

// story explains the headline.
func (l *clientLanguage) story(site SiteMonth, zone *time.Location, speed bool) string {
	words := l.report()
	var story []string
	switch len(site.Outages) {
	case 0:
		story = append(story, l.checksOf(site))
	case 1:
		story = append(story, fmt.Sprintf(words.oneOutage, l.when(site.Outages[0].From, zone)))
	default:
		longest := site.longestOutage()
		story = append(story, fmt.Sprintf(words.outages, l.count(len(site.Outages), words.outageForms), l.duration(longest.span()), l.when(longest.From, zone)))
	}
	switch {
	case !speed:
	case site.AverageMS > slowAnswerMS:
		story = append(story, words.slow)
	case site.Failed == 0:
		story = append(story, words.fast)
	}
	if site.Covered < wholeCoverage {
		story = append(story, fmt.Sprintf(words.covered, l.share(site.Covered)))
	}
	return strings.Join(story, " ")
}

// checksOf says how the checks went when there was no outage.
func (l *clientLanguage) checksOf(site SiteMonth) string {
	words := l.report()
	checks := l.count(site.Checks, words.checkForms)
	switch site.Failed {
	case 0:
		return fmt.Sprintf(words.checksFine, checks)
	case 1:
		return fmt.Sprintf(words.oneFailed, checks)
	default:
		return fmt.Sprintf(words.severalFailed, checks, l.number(site.Failed))
	}
}

// headlineOfMany is the most important news about several sites.
func (l *clientLanguage) headlineOfMany(sites []SiteMonth) string {
	words := l.report().headline
	fell, whole := 0, true
	for _, site := range sites {
		if len(site.Outages) > 0 {
			fell++
		}
		whole = whole && site.Covered >= wholeCoverage
	}
	switch {
	case fell > 0:
		return words.manyDown(fell, len(sites))
	case !whole:
		return words.upWhenChecked
	default:
		return words.manyUp
	}
}

func (l *clientLanguage) storyOfMany(sites []SiteMonth, zone *time.Location, speed bool) string {
	words, total := l.report(), togetherOf(sites)
	var story, slow []string
	for _, site := range sites {
		if site.AverageMS > slowAnswerMS {
			slow = append(slow, shortSiteName(site.URL))
		}
	}
	if len(total.Outages) == 0 {
		story = append(story, l.checksOf(total))
	} else {
		longest := total.longestOutage()
		site := sites[slices.IndexFunc(sites, func(site SiteMonth) bool { return slices.Contains(site.Outages, longest) })]
		name, span, moment := shortSiteName(site.URL), l.duration(longest.span()), l.when(longest.From, zone)
		if len(total.Outages) == 1 {
			story = append(story, fmt.Sprintf(words.manyOne, name, span), fmt.Sprintf(words.oneOutage, moment))
		} else {
			story = append(story, fmt.Sprintf(words.manyOutages, l.count(len(total.Outages), words.outageForms), name, span, moment))
		}
	}
	switch {
	case !speed:
	case len(slow) == 1:
		story = append(story, fmt.Sprintf(words.manySlow, slow[0]))
	case len(slow) > 1:
		named := slow[:min(len(slow), 3)]
		list := strings.Join(named, ", ")
		if len(named) < len(slow) {
			list += "…"
		}
		story = append(story, fmt.Sprintf(words.manySlowSites, list))
	case total.Failed == 0:
		story = append(story, words.manyFast)
	}
	return strings.Join(story, " ")
}

// caption goes with the file, ready to be passed on to the client.
func (l *clientLanguage) caption(report clientReport, zone *time.Location) string {
	words, period := l.report(), l.periodOf(report, zone)
	if len(report.Sites) == 1 {
		site := report.Sites[0]
		caption := fmt.Sprintf("%s: %s, %s\n\n%s%s.\n%s: %s.", words.title, shortSiteName(site.URL), period,
			l.workInShort(report.Work), l.headline(site), words.uptime, l.uptime(site.stats()))
		if report.shows(reportPartSpeed) {
			caption += fmt.Sprintf(" %s: %s.", words.average, l.answerOf(site))
		}
		return caption
	}
	caption := fmt.Sprintf("%s: %s, %s\n\n%s%s.\n", words.titleOfMany, report.Client, period, l.workInShort(report.Work), l.headlineOfMany(report.Sites))
	for _, site := range report.Sites {
		line := fmt.Sprintf("\n%s: %s %s", shortSiteName(site.URL), l.inside(words.columns[1]), l.uptime(site.stats()))
		if report.shows(reportPartSpeed) {
			line += fmt.Sprintf(", %s %s", l.inside(words.columns[4]), l.answerOf(site))
		}
		if utf8.RuneCountInString(caption+line) > longestCaption {
			return caption + "\n…"
		}
		caption += line
	}
	return caption
}

// answerOf is a dash for a site that never answered.
func (l *clientLanguage) answerOf(site SiteMonth) string {
	if site.Checks <= site.Failed {
		return "–"
	}
	return l.answer(site.AverageMS)
}

// inside writes a title in the middle of a sentence. German nouns stay large.
func (l *clientLanguage) inside(title string) string {
	if l.Code == "de" {
		return title
	}
	first, size := utf8.DecodeRuneInString(title)
	return string(unicode.ToLower(first)) + title[size:]
}

func capitalized(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

// zoneName is "Europe/Kyiv", or the distance from UTC if the computer does not
// know the name of its zone.
func zoneName(zone *time.Location, moment time.Time) string {
	if name := zone.String(); name != "Local" {
		return name
	}
	return moment.In(zone).Format("UTC-07:00")
}
