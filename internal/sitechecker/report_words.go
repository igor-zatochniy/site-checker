package sitechecker

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// reportWords are the texts of a monthly report. They say the same as the
// report in the panel.
type reportWords struct {
	title string // of the message with the file
	// The month alone, as in "December 2026", and days from one to another.
	months   [12]string
	days     string // day, day, month, year
	day      string // day, month, year
	headline struct {
		up, upWhenChecked string
		down              string // duration
	}
	checksFine    string // checks
	oneFailed     string // checks
	severalFailed string // checks, failed checks
	fast, slow    string
	oneOutage     string // moment
	outages       string // outages, duration, moment
	covered       string // percent

	uptime, average                                        string
	checks, outageCount, downtime, longest, coverage, pace string

	checkForms, outageForms func(count int) string

	daily, dailyNote, outageNote     string
	outageList, moreOutages, notOver string // more outages has a count
	zone                             string
	reasons                          map[string]string
	noAnswerIn                       string // seconds
	status                           string // code

	milliseconds, seconds, minutes, hours, hoursMinutes string
	signature                                           string
}

var wordsOfReports = map[string]*reportWords{
	"en": {
		title:  "Website report",
		months: [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		days:   "%d to %d %s %d", day: "%d %s %d",
		headline: struct{ up, upWhenChecked, down string }{
			"Your site stayed up", "There were no outages during the checks", "Your site was down for %s",
		},
		checksFine: "%s and not one failure.", oneFailed: "%s. One failed, and the site was back right away.",
		severalFailed: "%s. %s failed, and each time the site was back right away.",
		fast:          "The site also answered fast.", slow: "The site answers slowly, and that is worth fixing.",
		oneOutage: "It happened %s.", outages: "%s. The longest one lasted %s and began %s.",
		covered: "The checks were running %s of the time.",
		uptime:  "Uptime", average: "Average answer",
		checks: "Checks", outageCount: "Outages", downtime: "Total downtime", longest: "Longest answer", coverage: "Monitoring coverage", pace: "Time between checks",
		checkForms: simplePlural("check", "checks"), outageForms: simplePlural("outage", "outages"),
		daily: "Day by day", dailyNote: "The higher the bar, the slower the answer.", outageNote: "An orange bar is a day with an outage.",
		outageList: "Outages", moreOutages: "Shorter outages that are not on this list: %s.", notOver: "not over yet",
		zone: "Time zone: %s.",
		reasons: map[string]string{
			"Text not found": "Text not found", "Robot check": "Robot check", reasonNoAnswer: "No answer", "Domain not found": "Domain not found", "Certificate problem": "Certificate problem",
			"Connection refused": "Connection refused", "Connection dropped": "Connection dropped", "Too many redirects": "Too many redirects", reasonUnknown: "Request failed",
		},
		noAnswerIn: "No answer in %d s", status: "Status %d",
		milliseconds: "%s ms", seconds: "%s s", minutes: "%d min", hours: "%d h", hoursMinutes: "%d h %d min",
		signature: "Checked with Site Checker",
	},
	"uk": {
		title:  "Звіт про сайт",
		months: [12]string{"січень", "лютий", "березень", "квітень", "травень", "червень", "липень", "серпень", "вересень", "жовтень", "листопад", "грудень"},
		days:   "%d–%d %s %d р.", day: "%d %s %d р.",
		headline: struct{ up, upWhenChecked, down string }{
			"Ваш сайт працював без збоїв", "Під час перевірок збоїв не було", "Ваш сайт не працював %s",
		},
		checksFine: "%s і жодної невдалої.", oneFailed: "%s. Одна була невдалою, і сайт одразу відновився.",
		severalFailed: "%s. Невдалих – %s, і щоразу сайт одразу відновлювався.",
		fast:          "Сайт також відповідав швидко.", slow: "Сайт відповідає повільно, це варто виправити.",
		oneOutage: "Це сталося %s.", outages: "%s. Найдовший тривав %s і почався %s.",
		covered: "Перевірки працювали %s часу.",
		uptime:  "Доступність сайту", average: "Середній час відповіді",
		checks: "Кількість перевірок", outageCount: "Кількість збоїв", downtime: "Загальний час простою", longest: "Найдовша відповідь", coverage: "Покриття моніторингом", pace: "Час між перевірками",
		checkForms: slavicPlural("перевірка", "перевірки", "перевірок"), outageForms: slavicPlural("збій", "збої", "збоїв"),
		daily: "День за днем", dailyNote: "Що вищий стовпчик, то повільніша відповідь.", outageNote: "Помаранчевий – день зі збоєм.",
		outageList: "Збої", moreOutages: "Коротші збої, яких немає в списку: %s.", notOver: "ще триває",
		zone: "Часовий пояс: %s.",
		reasons: map[string]string{
			"Text not found": "Немає потрібного тексту", "Robot check": "Перевірка на робота", reasonNoAnswer: "Немає відповіді", "Domain not found": "Домен не знайдено", "Certificate problem": "Проблема із сертифікатом",
			"Connection refused": "З’єднання відхилено", "Connection dropped": "З’єднання обірвалося", "Too many redirects": "Забагато перенаправлень", reasonUnknown: "Запит не вдався",
		},
		noAnswerIn: "Немає відповіді %d с", status: "Статус %d",
		milliseconds: "%s мс", seconds: "%s с", minutes: "%d хв", hours: "%d год", hoursMinutes: "%d год %d хв",
		signature: "Перевірено в Site Checker",
	},
	"ru": {
		title:  "Отчёт о сайте",
		months: [12]string{"январь", "февраль", "март", "апрель", "май", "июнь", "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"},
		days:   "%d–%d %s %d г.", day: "%d %s %d г.",
		headline: struct{ up, upWhenChecked, down string }{
			"Ваш сайт работал без сбоев", "Во время проверок сбоев не было", "Ваш сайт не работал %s",
		},
		checksFine: "%s и ни одной неудачной.", oneFailed: "%s. Одна была неудачной, и сайт сразу восстановился.",
		severalFailed: "%s. Неудачных – %s, и каждый раз сайт сразу восстанавливался.",
		fast:          "Сайт также отвечал быстро.", slow: "Сайт отвечает медленно, это стоит исправить.",
		oneOutage: "Это случилось %s.", outages: "%s. Самый долгий длился %s и начался %s.",
		covered: "Проверки работали %s времени.",
		uptime:  "Доступность сайта", average: "Среднее время ответа",
		checks: "Количество проверок", outageCount: "Количество сбоев", downtime: "Общее время простоя", longest: "Самый долгий ответ", coverage: "Покрытие мониторингом", pace: "Время между проверками",
		checkForms: slavicPlural("проверка", "проверки", "проверок"), outageForms: slavicPlural("сбой", "сбоя", "сбоев"),
		daily: "День за днём", dailyNote: "Чем выше столбик, тем медленнее ответ.", outageNote: "Оранжевый – день со сбоем.",
		outageList: "Сбои", moreOutages: "Более короткие сбои, которых нет в списке: %s.", notOver: "ещё не закончился",
		zone: "Часовой пояс: %s.",
		reasons: map[string]string{
			"Text not found": "Нет нужного текста", "Robot check": "Проверка на робота", reasonNoAnswer: "Нет ответа", "Domain not found": "Домен не найден", "Certificate problem": "Проблема с сертификатом",
			"Connection refused": "Соединение отклонено", "Connection dropped": "Соединение оборвалось", "Too many redirects": "Слишком много перенаправлений", reasonUnknown: "Запрос не удался",
		},
		noAnswerIn: "Нет ответа %d с", status: "Статус %d",
		milliseconds: "%s мс", seconds: "%s с", minutes: "%d мин", hours: "%d ч", hoursMinutes: "%d ч %d мин",
		signature: "Проверено в Site Checker",
	},
	"de": {
		title:  "Website-Bericht",
		months: [12]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
		days:   "%d.–%d. %s %d", day: "%d. %s %d",
		headline: struct{ up, upWhenChecked, down string }{
			"Ihre Website war durchgehend erreichbar", "Bei den Prüfungen gab es keine Ausfälle", "Ihre Website war %s nicht erreichbar",
		},
		checksFine: "%s und kein einziger Fehler.", oneFailed: "%s. Eine schlug fehl, danach war die Website sofort wieder da.",
		severalFailed: "%s. %s schlugen fehl, und jedes Mal war die Website sofort wieder da.",
		fast:          "Die Website hat auch schnell geantwortet.", slow: "Die Website antwortet langsam, das sollte man beheben.",
		oneOutage: "Das war %s.", outages: "%s. Der längste dauerte %s und begann %s.",
		covered: "Die Prüfungen liefen %s der Zeit.",
		uptime:  "Verfügbarkeit", average: "Durchschnittliche Antwortzeit",
		checks: "Prüfungen", outageCount: "Ausfälle", downtime: "Ausfallzeit insgesamt", longest: "Längste Antwortzeit", coverage: "Abdeckung der Überwachung", pace: "Zeit zwischen Prüfungen",
		checkForms: simplePlural("Prüfung", "Prüfungen"), outageForms: simplePlural("Ausfall", "Ausfälle"),
		daily: "Tag für Tag", dailyNote: "Je höher der Balken, desto langsamer die Antwort.", outageNote: "Orange ist ein Tag mit einem Ausfall.",
		outageList: "Ausfälle", moreOutages: "Kürzere Ausfälle, die nicht in der Liste stehen: %s.", notOver: "dauert noch an",
		zone: "Zeitzone: %s.",
		reasons: map[string]string{
			"Text not found": "Text fehlt", "Robot check": "Roboterprüfung", reasonNoAnswer: "Keine Antwort", "Domain not found": "Domain nicht gefunden", "Certificate problem": "Zertifikatsproblem",
			"Connection refused": "Verbindung abgelehnt", "Connection dropped": "Verbindung abgebrochen", "Too many redirects": "Zu viele Weiterleitungen", reasonUnknown: "Anfrage fehlgeschlagen",
		},
		noAnswerIn: "Keine Antwort in %d s", status: "Status %d",
		milliseconds: "%s ms", seconds: "%s s", minutes: "%d Min.", hours: "%d Std.", hoursMinutes: "%d Std. %d Min.",
		signature: "Geprüft mit Site Checker",
	},
}

const (
	// A slower answer than this deserves a word, as in the panel.
	slowAnswerMS = 1000
	// A report with less coverage says so in its first lines.
	wholeCoverage = 0.99
)

func (l *clientLanguage) report() *reportWords { return wordsOfReports[l.Code] }

// monthName is "December 2026".
func (l *clientLanguage) monthName(month time.Time) string {
	return fmt.Sprintf("%s %d", l.report().months[month.Month()-1], month.Year())
}

// period names the days that the report covers. They are always in one month.
func (l *clientLanguage) period(site SiteMonth, zone *time.Location) string {
	from, to := site.From.In(zone), site.To.Add(-time.Nanosecond).In(zone)
	month := l.months[from.Month()-1]
	if from.Day() == to.Day() {
		return fmt.Sprintf(l.report().day, to.Day(), month, to.Year())
	}
	return fmt.Sprintf(l.report().days, from.Day(), to.Day(), month, to.Year())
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
func (l *clientLanguage) story(site SiteMonth, zone *time.Location) string {
	words := l.report()
	checks := l.count(site.Checks, words.checkForms)
	var story []string
	switch {
	case len(site.Outages) == 1:
		story = append(story, fmt.Sprintf(words.oneOutage, l.when(site.Outages[0].From, zone)))
	case len(site.Outages) > 1:
		longest := site.longestOutage()
		story = append(story, fmt.Sprintf(words.outages, l.count(len(site.Outages), words.outageForms), l.duration(longest.span()), l.when(longest.From, zone)))
	case site.Failed == 1:
		story = append(story, fmt.Sprintf(words.oneFailed, checks))
	case site.Failed > 1:
		story = append(story, fmt.Sprintf(words.severalFailed, checks, l.number(site.Failed)))
	default:
		story = append(story, fmt.Sprintf(words.checksFine, checks))
	}
	if site.AverageMS > slowAnswerMS {
		story = append(story, words.slow)
	} else if site.Failed == 0 {
		story = append(story, words.fast)
	}
	if site.Covered < wholeCoverage {
		story = append(story, fmt.Sprintf(words.covered, l.share(site.Covered)))
	}
	return strings.Join(story, " ")
}

// caption goes with the file, ready to be passed on to the client.
func (l *clientLanguage) caption(site SiteMonth, month time.Time) string {
	words := l.report()
	return fmt.Sprintf("%s: %s, %s\n\n%s.\n%s: %s. %s: %s.", words.title, shortSiteName(site.URL), l.monthName(month),
		l.headline(site), words.uptime, l.uptime(site.stats()), words.average, l.answer(site.AverageMS))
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
