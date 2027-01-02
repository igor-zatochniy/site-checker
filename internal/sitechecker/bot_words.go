package sitechecker

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// botLanguage has the words of the bot, which talks to the person who looks
// after the sites. The words for the clients are in clientLanguage.
//
// A field with a verb inside names its arguments. A field that is a function
// needs the right form of a word for a number.
type botLanguage struct {
	*clientLanguage

	// Buttons
	sites, manage, take, note, panel, site, what, history, show, copied, reports string
	check, pause, resume, pdf, inPanel, allSites, off, preview                   string

	// The bot introduces itself.
	welcome, help, unknown, about, aboutShort string
	commands                                  [5]string // status, sites, report, settings, help

	// A site is down or back.
	down, stillDown, back             string // site
	since                             string // reason, moment, checks in a row
	downFor                           string // duration so far
	wasDown                           string // duration, first and last moment
	robot                             string
	sameElsewhere, elsewhere          string                 // places; fine and broken places
	manyDown, manyStillDown, manyUp   func(count int) string // with the number
	sinceAll, sinceFirst              string                 // reason and moment; moment
	firstDownFor                      string                 // duration so far, moment
	wereDown, longest                 string                 // duration, moment
	oneServer                         string
	ownedBy                           string // client
	more                              string // number
	nextReminder                      string // duration
	takeStops                         string // what "I am on it" does to the reminders
	takeStopsAll                      func(count int) string
	inARow                            func(count int) string // with the number
	otherCountries, otherCountry, and string

	// Somebody presses a button.
	notSaved, taken, somebody, over         string // taken: person
	youTook, personTook, untilOne, untilAll string // personTook: person
	takenAt, takenSince, lineTaken          string // moment; person and moment; line of a site and person
	noNews, gone, noteFailed, whichNote     string

	// All sites
	noSites, allPaused, stopped, noData string
	stoppedSince                        string // moment
	someDown                            func(broken, all int) string
	missed                              string // site and missed checks
	missedMany                          func(count int) string
	glitch                              string // failures
	failures, missedChecks              func(count int) string
	checking                            string                 // sites
	siteForms                           func(count int) string // in "checking 5 sites"
	up                                  string                 // site
	answeredIn                          string                 // milliseconds, recap
	but                                 string                 // trouble
	allUp                               func(count int) string
	recap                               func(count int) string // checks in the last 7 days
	noneFailed, someFailed              string                 // number
	lineDown, lineFailing               string                 // site, reason, moment; site, missed checks, reason
	lineChecking, linePaused            string                 // site
	unknownSite                         string                 // site
	unknownSites                        func(count int) string // with the number
	lineUnknown, noFresh                string                 // site and moment; moment
	lineNoChecks, noChecks              string                 // site
	linePausedUntil                     string                 // site, moment
	lineUp                              string                 // site, uptime, milliseconds
	otherSites                          string

	// A program that reports by itself
	lastSignal, silence string // moment; duration
	lineWaiting         string // name
	lineSignal          string // name, uptime, moment
	noSignalYet         string

	// Warnings
	certificate, domainOver, domain, slow, onlyHere, opensAgain, fast           string
	certificates, domains, slowSites, onlyHereSites, opensAgainSites, fastSites func(count int) string
	ended, domainEnded, domainEnds, certificateEnds, troubleHere, troubleSlow   string
	withinHour, in                                                              string

	// One site
	paused, resumeLater       string // site; moment
	lastAnswer                string // milliseconds, moment
	uptimeWeek                string // uptime
	every                     func(interval time.Duration) string
	noOutages, lastOutages    string
	outageLine                string // moment, duration, reason
	goingOn                   string // moment, reason
	whichSite                 string
	checkStarted, checkLate   string
	pausedToast, resumedToast string
	checkFailed               string

	// Reports
	whichReport, whichMonth, soFar, noReports, reportSent, reportFailed string // reportSent: name
	reportsOf                                                           string // month
	oneReport                                                           string
	manyReports                                                         func(count int) string
	workTomorrow                                                        string // month
	workMissing                                                         string // names
	writeWork                                                           string
	copyMissing                                                         string // reason

	// Settings
	settingsTitle, languageLine, morningLine, morningOff, languageFixed string // language; time
	changed                                                             string

	// The morning message
	morning                     string
	morningCalm, morningTrouble func(checks int, failed int) string
	shortGlitches, outagesOfDay string
	absence                     string // duration
}

var botLanguages = []*botLanguage{{
	clientLanguage: languageOf("en"),

	sites: "Show my sites", manage: "Manage the sites", take: "I am on it", note: "Note for the client", panel: "Open the panel", site: "Open the site",
	what: "See what happened", history: "Show the history", show: "Show the site", copied: "Copy", reports: "Open the reports",
	check: "Check now", pause: "Pause for an hour", resume: "Go on checking", pdf: "Report as a PDF", inPanel: "Open in the panel", allSites: "‹ All sites",
	off: "No morning message", preview: "Show it now",

	welcome:    "✅ <b>Site Checker is connected</b>\nMessages about your sites will arrive in this chat. Send /status at any time to see how they are doing.",
	help:       "<b>This bot looks after your sites</b>\nIt writes here when a site goes down and when it is back.\n\n%s\n\nTo add or change sites, open Site Checker.",
	unknown:    "<b>This bot does not know such a command</b>\n%s",
	about:      "Site Checker looks after your sites around the clock. It writes here when a site goes down and when it is back.\n\n/status shows how your sites are doing right now.",
	aboutShort: "Tells you when a site goes down and when it is back. Works with Site Checker.",
	commands:   [5]string{"How your sites are doing now", "Check a site now or pause it", "A report for a client", "Language and morning message", "What this bot does"},

	down: "🔴 <b>%s is down</b>", stillDown: "🔴 <b>%s is still down</b>", back: "🟢 <b>%s is back up</b>",
	since: "%s since %s, %s.", downFor: "Down for %s.", wasDown: "It was down for %s, from %s to %s.",
	robot:         "The protection of the site lets only people in, so visitors can probably still open it.",
	sameElsewhere: "It is the same from %s.", elsewhere: "It works from %s, but not from %s.",
	manyDown:      func(count int) string { return fmt.Sprintf("🔴 <b>%d sites are down</b>", count) },
	manyStillDown: func(count int) string { return fmt.Sprintf("🔴 <b>%d sites are still down</b>", count) },
	manyUp:        func(count int) string { return fmt.Sprintf("🟢 <b>%d sites are back up</b>", count) },
	sinceAll:      "%s since %s.", sinceFirst: "The first one since %s.", firstDownFor: "The first one has been down for %s, since %s.",
	wereDown: "They were down for %s, since %s.", longest: "The longest outage took %s, since %s.",
	oneServer: "They stopped within a minute of each other. A shared server is a possible cause.",
	ownedBy:   "Client: %s.", more: "and %d more", nextReminder: "The next reminder comes in %s.",
	takeStops: "“I am on it” stops reminders until recovery.",
	takeStopsAll: func(count int) string {
		return fmt.Sprintf("“I am on it” stops reminders about all %d sites that are down until recovery.", count)
	},
	inARow: func(count int) string {
		if count == 1 {
			return "1 failed check"
		}
		return fmt.Sprintf("%d checks in a row", count)
	},
	otherCountries: "other countries", otherCountry: "another country", and: "and",

	notSaved: "This was not saved. Try again in a minute.", taken: "%s is on it already.", somebody: "Somebody", over: "Nothing to do: this is over already.",
	youTook: "You are on it", personTook: "%s is on it", untilOne: "No more reminders until recovery. You get a message when it is back.", untilAll: "No more reminders until recovery. You get a message when the sites are back.",
	takenAt: "Taken at %s.", takenSince: "%s is on it since %s.", lineTaken: "%s, %s is on it",
	noNews: "No site was down in the last 24 hours.", gone: "This site is no longer on your list.",
	noteFailed: "The note was not written. Try again in a minute.", whichNote: "<b>Which site is the note about?</b>",

	noSites:      "<b>There are no sites yet</b>\nAdd the first one in Site Checker, and it appears here.",
	allPaused:    "⏸ <b>All checks are paused</b>\nNobody hears about an outage until you resume them.",
	stopped:      "⚠️ <b>The checks have stopped</b>\nNobody knows how the sites are now. Restart Site Checker.",
	stoppedSince: "⚠️ <b>The checks have stopped</b>\nNo results since %s, so nobody knows how the sites are now. Restart Site Checker.",
	noData:       "⚠️ <b>Site Checker cannot read its data now</b>\nTry again in a minute.",
	someDown:     func(broken, all int) string { return fmt.Sprintf("🔴 <b>%d of %d sites are down</b>", broken, all) },
	missed:       "🟠 <b>%s missed %s</b>",
	missedMany:   func(count int) string { return fmt.Sprintf("🟠 <b>%d sites missed a check</b>", count) },
	glitch:       "It may be a short glitch. A site counts as down after %s in a row.",
	failures:     simplePlural("failure", "failures"),
	missedChecks: func(count int) string {
		if count == 1 {
			return "a check"
		}
		return fmt.Sprintf("%d checks", count)
	},
	checking: "🔵 <b>Checking %s</b>\nThe first results arrive in a few seconds.", siteForms: simplePlural("site", "sites"),
	up: "🟢 <b>%s is up</b>", answeredIn: "It answered in %s. %s", but: "🟡 But %s.",
	allUp:      func(count int) string { return fmt.Sprintf("🟢 <b>All %d sites are up</b>", count) },
	recap:      func(count int) string { return simplePlural("check", "checks")(count) + " in the last 7 days" },
	noneFailed: "none failed", someFailed: "%s failed",
	unknownSite: "⚪ <b>%s: status unknown</b>",
	unknownSites: func(count int) string {
		return fmt.Sprintf("⚪ <b>Status unknown: %s</b>", languageOf("en").count(count, simplePlural("site", "sites")))
	},
	noFresh: "No fresh checks since %s, so nobody knows how it is now.", noChecks: "There were no checks yet, so nobody knows how it is now.",
	lineUnknown: "⚪ %s: unknown, last checked at %s", lineNoChecks: "⚪ %s: unknown, no checks yet",
	lineDown: "🔴 %s: %s since %s", lineFailing: "🟠 %s: missed %s, %s", lineChecking: "🔵 %s: checking", linePaused: "⏸ %s: paused",
	linePausedUntil: "⏸ %s: paused until %s", lineUp: "🟢 %s: %s up, %s", otherSites: "Other sites",

	lastSignal: "The last signal came at %s.", silence: "You get a message if no signal comes for %s.",
	lineWaiting: "🔵 %s: waiting for the first signal", lineSignal: "🟢 %s: %s up, signal at %s",
	noSignalYet: "The program has not called its address yet.",

	certificate: "🟡 <b>The certificate of %s ends %s</b>\n" +
		"It is valid until %s and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away.",
	domainOver: "🟠 <b>The registration of %s is over</b>\n" +
		"It ended on %s. Renew it at the registrar now: the site and its mail can stop at any moment.",
	domain: "🟡 <b>The registration of %s ends %s</b>\n" +
		"It is paid until %s. Renew it at the registrar, or the site and its mail stop.",
	slow: "🟡 <b>%s is slow</b>\nIt usually takes %s to answer since %s. More than %s counts as slow.",
	onlyHere: "🟡 <b>Only Site Checker cannot open %s</b>\nIt works from %s, so visitors can use it. %s here since %s: " +
		"the host may block the address of Site Checker, or the network between them has a problem. Meanwhile the checks come from other countries.",
	opensAgain: "🟢 <b>Site Checker can open %s again</b>\nIt could not for %s, since %s. For visitors the site worked all the time.",
	fast:       "🟢 <b>%s is fast again</b>\nIt was slow for %s, since %s. Now it answers in %s.",
	certificates: func(count int) string {
		return fmt.Sprintf("🟡 <b>%d certificates end soon</b>\nThey should have renewed themselves by now, so ask the host why they did not.", count)
	},
	domains: func(count int) string {
		return fmt.Sprintf("🟡 <b>%d domains need a renewal</b>\nRenew them at the registrar, or the sites and their mail stop.", count)
	},
	slowSites: func(count int) string {
		return fmt.Sprintf("🟡 <b>%d sites are slow</b>\nIf they share a server, start there.", count)
	},
	onlyHereSites: func(count int) string {
		return fmt.Sprintf("🟡 <b>Only Site Checker cannot open %d sites</b>\nThey work from other countries, so visitors can use them. "+
			"If they share a host, it may block the address of Site Checker. Meanwhile the checks come from other countries.", count)
	},
	opensAgainSites: func(count int) string {
		return fmt.Sprintf("🟢 <b>Site Checker can open %d sites again</b>\nFor visitors they worked all the time.", count)
	},
	fastSites: func(count int) string { return fmt.Sprintf("🟢 <b>%d sites are fast again</b>", count) },
	ended:     "already over", domainEnded: "the registration of the domain is over", domainEnds: "the domain ends %s", certificateEnds: "the certificate ends %s",
	troubleHere: "only Site Checker cannot open it, since %s", troubleSlow: "slow since %s",
	withinHour: "within an hour", in: "in %s",

	paused: "⏸ <b>%s is paused</b>", resumeLater: "The checks go on by themselves at %s.",
	lastAnswer: "Answered in %s, checked at %s.", uptimeWeek: "Uptime in the last 7 days: %s.",
	every: func(interval time.Duration) string {
		switch {
		case interval < time.Minute:
			return fmt.Sprintf("Checked every %d s.", int(interval/time.Second))
		case interval == time.Minute:
			return "Checked every minute."
		case interval == time.Hour:
			return "Checked every hour."
		}
		return fmt.Sprintf("Checked every %s.", languageOf("en").duration(interval))
	},
	noOutages: "No outages so far.", lastOutages: "<b>Last failures</b>", outageLine: "%s: %s, %s", goingOn: "since %s: %s",
	whichSite: "<b>Which site?</b>\nCheck it now, pause it, or see its last failures.", checkStarted: "Checking the site", checkLate: "The result takes longer than usual. Look again in a minute.",
	pausedToast: "The checks stop for an hour.", resumedToast: "The checks go on.", checkFailed: "This did not work. Try again in a minute.",

	whichReport: "<b>Whose report?</b>\nIt comes as a PDF that you can forward.", whichMonth: "<b>%s</b>\nWhich month?", soFar: "%s so far",
	noReports: "<b>There are no reports yet</b>\nThey need at least one check this month.", reportSent: "The report is on its way.", reportFailed: "⚠️ <b>The report did not arrive</b>\nTry again in a minute.",
	reportsOf: "<b>Client reports for %s</b>", oneReport: "Here is the report. Forward the file to the client.",
	manyReports: func(count int) string {
		return fmt.Sprintf("Here are %d reports. Forward each file to its client.", count)
	},
	workTomorrow: "✍️ <b>Tomorrow the reports for %s go out</b>", workMissing: "There is no word yet about what was done: %s.\nWithout it the client reads only how the site ran.", writeWork: "Write it now",
	copyMissing: "The checks go on, but today's copy of the data was not saved: %s",

	settingsTitle: "<b>Settings of the bot</b>", languageLine: "Language: English", morningLine: "Morning message: every day at %s, without a sound", morningOff: "Morning message: off",
	languageFixed: "They are set on the server of this installation.", changed: "Saved",

	morning: "☀️ Good morning!",
	morningCalm: func(checks, _ int) string {
		return fmt.Sprintf("%s in the last 24 hours, none failed.", languageOf("en").count(checks, simplePlural("check", "checks")))
	},
	morningTrouble: func(checks, failed int) string {
		return fmt.Sprintf("%s in the last 24 hours, %s failed.", languageOf("en").count(checks, simplePlural("check", "checks")), groupDigits(failed))
	},
	shortGlitches: "<b>Short glitches</b>", outagesOfDay: "<b>Outages</b>", absence: "⚠️ Site Checker itself did not check for %s.",
}, {
	clientLanguage: languageOf("uk"),

	sites: "Мої сайти", manage: "Керувати сайтами", take: "Беру в роботу", note: "Текст для клієнта", panel: "Відкрити панель", site: "Відкрити сайт",
	what: "Що сталося", history: "Історія", show: "Сайт у панелі", copied: "Копіювати", reports: "Відкрити звіти",
	check: "Перевірити зараз", pause: "Пауза на годину", resume: "Продовжити перевірки", pdf: "Звіт у PDF", inPanel: "Відкрити в панелі", allSites: "‹ Усі сайти",
	off: "Без ранкового зведення", preview: "Показати зараз",

	welcome:    "✅ <b>Site Checker підключено</b>\nПовідомлення про ваші сайти надходитимуть у цей чат. Надішліть /status, щоб побачити, як вони працюють.",
	help:       "<b>Цей бот стежить за вашими сайтами</b>\nВін пише сюди, коли сайт перестає працювати і коли запрацює знову.\n\n%s\n\nДодати або змінити сайти можна в панелі Site Checker.",
	unknown:    "<b>Такої команди бот не знає</b>\n%s",
	about:      "Site Checker цілодобово стежить за вашими сайтами. Він пише сюди, коли сайт перестає працювати і коли запрацює знову.\n\n/status показує, як сайти працюють зараз.",
	aboutShort: "Повідомляє, коли сайт перестає працювати і коли запрацює знову. Працює із Site Checker.",
	commands:   [5]string{"Як зараз працюють сайти", "Перевірити сайт або поставити на паузу", "Звіт для клієнта", "Мова та ранкове зведення", "Що вміє цей бот"},

	down: "🔴 <b>%s не працює</b>", stillDown: "🔴 <b>%s досі не працює</b>", back: "🟢 <b>%s знову працює</b>",
	since: "%s з %s, %s.", downFor: "Не працює вже %s.", wasDown: "Не працював %s, з %s до %s.",
	robot:         "Захист сайту пропускає лише людей, тож відвідувачі, мабуть, можуть його відкрити.",
	sameElsewhere: "Те саме з інших країн: %s.", elsewhere: "З %s відкривається, а з %s – ні.",
	manyDown: func(count int) string {
		return fmt.Sprintf("🔴 <b>%d %s</b>", count, slavicPlural("сайт не працює", "сайти не працюють", "сайтів не працюють")(count))
	},
	manyStillDown: func(count int) string {
		return fmt.Sprintf("🔴 <b>%d %s</b>", count, slavicPlural("сайт досі не працює", "сайти досі не працюють", "сайтів досі не працюють")(count))
	},
	manyUp: func(count int) string {
		return fmt.Sprintf("🟢 <b>%d %s</b>", count, slavicPlural("сайт знову працює", "сайти знову працюють", "сайтів знову працюють")(count))
	},
	sinceAll: "%s з %s.", sinceFirst: "Перший не працює з %s.", firstDownFor: "Перший не працює вже %s, з %s.",
	wereDown: "Не працювали %s, з %s.", longest: "Найдовший збій тривав %s, з %s.",
	oneServer: "Вони зупинилися майже одночасно. Можлива причина – спільний сервер.",
	ownedBy:   "Клієнт: %s.", more: "і ще %d", nextReminder: "Наступне нагадування через %s.",
	takeStops: "«Беру в роботу» вимикає нагадування до відновлення.",
	takeStopsAll: func(count int) string {
		return fmt.Sprintf("«Беру в роботу» вимикає нагадування про %s до відновлення.", languageOf("uk").count(count, slavicPlural("сайт", "сайти", "сайтів")))
	},
	inARow: func(count int) string {
		if count == 1 {
			return "1 невдала перевірка"
		}
		return fmt.Sprintf("%d %s поспіль", count, slavicPlural("перевірка", "перевірки", "перевірок")(count))
	},
	otherCountries: "інші країни", otherCountry: "інша країна", and: "і",

	notSaved: "Не збереглося. Спробуйте за хвилину.", taken: "%s уже працює над цим.", somebody: "Хтось", over: "Робити нічого не треба: збій уже закінчився.",
	youTook: "Ви взяли це в роботу", personTook: "%s працює над цим", untilOne: "Нагадувань не буде до відновлення. Коли все запрацює, надійде повідомлення.", untilAll: "Нагадувань не буде до відновлення. Коли сайти запрацюють, надійде повідомлення.",
	takenAt: "Початок роботи: %s.", takenSince: "%s працює над цим з %s.", lineTaken: "%s, над цим працює %s",
	noNews: "За останню добу збоїв не було.", gone: "Цього сайту вже немає у списку.",
	noteFailed: "Текст не вдалося скласти. Спробуйте за хвилину.", whichNote: "<b>Про який сайт написати клієнту?</b>",

	noSites:      "<b>Сайтів ще немає</b>\nДодайте перший у панелі Site Checker, і він з’явиться тут.",
	allPaused:    "⏸ <b>Усі перевірки на паузі</b>\nПро збій ніхто не дізнається, доки ви їх не продовжите.",
	stopped:      "⚠️ <b>Перевірки зупинилися</b>\nНевідомо, як зараз працюють сайти. Перезапустіть Site Checker.",
	stoppedSince: "⚠️ <b>Перевірки зупинилися</b>\nРезультатів немає з %s, тож невідомо, як зараз працюють сайти. Перезапустіть Site Checker.",
	noData:       "⚠️ <b>Site Checker зараз не може прочитати свої дані</b>\nСпробуйте за хвилину.",
	someDown: func(broken, all int) string {
		return fmt.Sprintf("🔴 <b>Не працюють %d %s із %d</b>", broken, slavicPlural("сайт", "сайти", "сайтів")(broken), all)
	},
	missed: "🟠 <b>%s: %s</b>",
	missedMany: func(count int) string {
		return fmt.Sprintf("🟠 <b>%d %s</b>", count, slavicPlural("сайт не відповів на перевірку", "сайти не відповіли на перевірку", "сайтів не відповіли на перевірку")(count))
	},
	glitch:   "Можливо, це короткий збій. Бот повідомить про нього після %s поспіль.",
	failures: slavicPlural("помилки", "помилок", "помилок"),
	missedChecks: func(count int) string {
		if count == 1 {
			return "невдала перевірка"
		}
		return fmt.Sprintf("%d %s", count, slavicPlural("невдала перевірка", "невдалі перевірки", "невдалих перевірок")(count))
	},
	checking: "🔵 <b>Перевіряю %s</b>\nПерші результати будуть за кілька секунд.", siteForms: slavicPlural("сайт", "сайти", "сайтів"),
	up: "🟢 <b>%s працює</b>", answeredIn: "Відповів за %s. %s", but: "🟡 Але є застереження: %s.",
	allUp: func(count int) string {
		return fmt.Sprintf("🟢 <b>Усі %d %s</b>", count, slavicPlural("сайт працюють", "сайти працюють", "сайтів працюють")(count))
	},
	recap: func(count int) string {
		return slavicPlural("перевірка", "перевірки", "перевірок")(count) + " за 7 днів"
	},
	noneFailed: "жодної невдалої", someFailed: "невдалих: %s",
	unknownSite: "⚪ <b>%s: стан невідомий</b>",
	unknownSites: func(count int) string {
		return fmt.Sprintf("⚪ <b>Стан невідомий: %s</b>", languageOf("uk").count(count, slavicPlural("сайт", "сайти", "сайтів")))
	},
	noFresh: "Нових перевірок немає з %s, тож невідомо, як він працює зараз.", noChecks: "Перевірок ще не було, тож невідомо, як він працює зараз.",
	lineUnknown: "⚪ %s: стан невідомий, остання перевірка %s", lineNoChecks: "⚪ %s: стан невідомий, перевірок ще не було",
	lineDown: "🔴 %s: %s з %s", lineFailing: "🟠 %s: %s, %s", lineChecking: "🔵 %s: перевіряється", linePaused: "⏸ %s: на паузі",
	linePausedUntil: "⏸ %s: на паузі до %s", lineUp: "🟢 %s: %s, %s", otherSites: "Інші сайти",

	lastSignal: "Останній сигнал був о %s.", silence: "Напишу, якщо сигналу не буде %s.",
	lineWaiting: "🔵 %s: чекаю на перший сигнал", lineSignal: "🟢 %s: %s, сигнал о %s",
	noSignalYet: "Програма ще не зверталася за своєю адресою.",

	certificate: "🟡 <b>Сертифікат %s закінчується %s</b>\n" +
		"Він дійсний до %s і вже мав оновитися сам, тож запитайте в хостера, чому цього не сталося. Потім браузери відлякуватимуть відвідувачів.",
	domainOver: "🟠 <b>Реєстрація домену %s закінчилася</b>\n" +
		"Це сталося %s. Продовжте її в реєстратора зараз: сайт і пошта можуть зупинитися будь-якої миті.",
	domain: "🟡 <b>Реєстрація домену %s закінчується %s</b>\n" +
		"Домен сплачено до %s. Продовжте його в реєстратора, інакше сайт і пошта зупиняться.",
	slow: "🟡 <b>%s працює повільно</b>\nЗазвичай він відповідає за %s, і так з %s. Повільною вважається відповідь, довша за %s.",
	onlyHere: "🟡 <b>%s не відкривається лише в Site Checker</b>\nЗ інших країн він працює (%s), тож відвідувачі можуть ним користуватися. %s з %s: " +
		"можливо, хостинг блокує адресу Site Checker, або є проблема в мережі між ними. Поки що сайт перевіряють інші країни.",
	opensAgain: "🟢 <b>%s знову відкривається в Site Checker</b>\nНе відкривався %s, з %s. Для відвідувачів сайт працював увесь час.",
	fast:       "🟢 <b>%s знову швидкий</b>\nБув повільним %s, з %s. Тепер відповідає за %s.",
	certificates: func(count int) string {
		return fmt.Sprintf("🟡 <b>Скоро %s %d %s</b>\nВони вже мали оновитися самі, тож запитайте в хостера, чому цього не сталося.", slavicPlural("закінчиться", "закінчаться", "закінчаться")(count), count, slavicPlural("сертифікат", "сертифікати", "сертифікатів")(count))
	},
	domains: func(count int) string {
		return fmt.Sprintf("🟡 <b>Треба продовжити %d %s</b>\nЗробіть це в реєстратора, інакше сайти й пошта зупиняться.", count, slavicPlural("домен", "домени", "доменів")(count))
	},
	slowSites: func(count int) string {
		return fmt.Sprintf("🟡 <b>%d %s повільно</b>\nЯкщо в них один сервер, почніть із нього.", count, slavicPlural("сайт працює", "сайти працюють", "сайтів працюють")(count))
	},
	onlyHereSites: func(count int) string {
		return fmt.Sprintf("🟡 <b>%d %s лише в Site Checker</b>\nЗ інших країн вони працюють, тож відвідувачі можуть ними користуватися. "+
			"Якщо в них один хостинг, він може блокувати адресу Site Checker. Поки що їх перевіряють інші країни.", count, slavicPlural("сайт не відкривається", "сайти не відкриваються", "сайтів не відкриваються")(count))
	},
	opensAgainSites: func(count int) string {
		return fmt.Sprintf("🟢 <b>%d %s в Site Checker</b>\nДля відвідувачів вони працювали весь час.", count, slavicPlural("сайт знову відкривається", "сайти знову відкриваються", "сайтів знову відкриваються")(count))
	},
	fastSites: func(count int) string {
		return fmt.Sprintf("🟢 <b>%d %s</b>", count, slavicPlural("сайт знову швидкий", "сайти знову швидкі", "сайтів знову швидкі")(count))
	},
	ended: "вже закінчилася", domainEnded: "реєстрація домену закінчилася", domainEnds: "домен закінчується %s", certificateEnds: "сертифікат закінчується %s",
	troubleHere: "не відкривається лише в Site Checker, з %s", troubleSlow: "працює повільно з %s",
	withinHour: "протягом години", in: "через %s",

	paused: "⏸ <b>%s на паузі</b>", resumeLater: "Перевірки продовжаться самі о %s.",
	lastAnswer: "Відповів за %s, перевірено о %s.", uptimeWeek: "Доступність за 7 днів: %s.",
	every: func(interval time.Duration) string {
		switch {
		case interval < time.Minute:
			return fmt.Sprintf("Перевіряється кожні %d с.", int(interval/time.Second))
		case interval == time.Minute:
			return "Перевіряється щохвилини."
		case interval == time.Hour:
			return "Перевіряється щогодини."
		}
		return fmt.Sprintf("Перевіряється кожні %s.", languageOf("uk").duration(interval))
	},
	noOutages: "Збоїв ще не було.", lastOutages: "<b>Останні збої</b>", outageLine: "%s: тривав %s, %s", goingOn: "з %s: %s",
	whichSite: "<b>Який сайт?</b>\nЙого можна перевірити зараз, поставити на паузу або подивитися останні збої.", checkStarted: "Перевіряю сайт", checkLate: "Результат затримується. Подивіться ще раз за хвилину.",
	pausedToast: "Перевірки зупинено на годину.", resumedToast: "Перевірки продовжено.", checkFailed: "Не вийшло. Спробуйте за хвилину.",

	whichReport: "<b>Чий звіт?</b>\nНадішлю PDF, який можна переслати клієнту.", whichMonth: "<b>%s</b>\nЗа який місяць?", soFar: "%s, поки що",
	noReports: "<b>Звітів ще немає</b>\nПотрібна хоча б одна перевірка цього місяця.", reportSent: "Надсилаю звіт.", reportFailed: "⚠️ <b>Звіт не надіслано</b>\nСпробуйте за хвилину.",
	reportsOf: "<b>Звіти для клієнтів, %s</b>", oneReport: "Ось звіт. Перешліть файл клієнту.",
	manyReports: func(count int) string {
		return fmt.Sprintf("Ось %d %s. Перешліть кожен файл своєму клієнту.", count, slavicPlural("звіт", "звіти", "звітів")(count))
	},
	workTomorrow: "✍️ <b>Завтра підуть звіти, %s</b>", workMissing: "Ще не написано, що зроблено: %s.\nБез цього клієнт прочитає лише про роботу сайту.", writeWork: "Написати",
	copyMissing: "Перевірки тривають, але сьогоднішня копія даних не збереглася: %s",

	settingsTitle: "<b>Налаштування бота</b>", languageLine: "Мова: українська", morningLine: "Ранкове зведення: щодня о %s, без звуку", morningOff: "Ранкове зведення: вимкнено",
	languageFixed: "Їх задано на сервері цієї установки.", changed: "Збережено",

	morning: "☀️ Доброго ранку!",
	morningCalm: func(checks, _ int) string {
		return fmt.Sprintf("%s за добу, жодної невдалої.", languageOf("uk").count(checks, slavicPlural("перевірка", "перевірки", "перевірок")))
	},
	morningTrouble: func(checks, failed int) string {
		return fmt.Sprintf("%s за добу, невдалих: %s.", languageOf("uk").count(checks, slavicPlural("перевірка", "перевірки", "перевірок")), languageOf("uk").number(failed))
	},
	shortGlitches: "<b>Короткі збої</b>", outagesOfDay: "<b>Збої</b>", absence: "⚠️ Сам Site Checker не перевіряв сайти %s.",
}}

// botLanguageOf falls back to English.
func botLanguageOf(code string) *botLanguage {
	if index := slices.IndexFunc(botLanguages, func(language *botLanguage) bool { return language.Code == code }); index >= 0 {
		return botLanguages[index]
	}
	return botLanguages[0]
}

// reason turns a technical error into the words that the panel uses.
func (l *botLanguage) reason(lastError string, statusCode int) string {
	text := failureReason(lastError, statusCode)
	if strings.HasPrefix(lastError, errSignalProblem) {
		return text
	}
	var code int
	if _, err := fmt.Sscanf(text, reasonStatus+" %d", &code); err == nil {
		return fmt.Sprintf(l.report().status, code)
	}
	return l.report().reasons[text]
}

// time lets Telegram show the moment in the reader's own time zone. Old apps
// show the text inside the tag, which therefore names its zone.
func (l *botLanguage) time(moment, reference time.Time) string {
	moment = moment.UTC()
	format, text := "t", moment.Format("15:04 UTC")
	if reference.Sub(moment) > telegramSameDayTimeDistance || (!reference.IsZero() && moment.Sub(reference) > telegramSameDayTimeDistance) {
		format, text = "Dt", fmt.Sprintf(l.dayMonth, moment.Day(), l.months[moment.Month()-1])+", "+text
	}
	return fmt.Sprintf(`<tg-time unix="%d" format="%s">%s</tg-time>`, moment.Unix(), format, text)
}

// date does the same for a day.
func (l *botLanguage) date(moment time.Time) string {
	moment = moment.UTC()
	text := fmt.Sprintf(l.dayMonth, moment.Day(), l.months[moment.Month()-1])
	return fmt.Sprintf(`<tg-time unix="%d" format="D">%s %d</tg-time>`, moment.Unix(), text, moment.Year())
}

// seconds keeps one digit after the point.
func (l *botLanguage) seconds(milliseconds int64) string {
	words := l.report()
	if milliseconds < 1000 {
		return fmt.Sprintf(words.milliseconds, fmt.Sprint(milliseconds))
	}
	number := strings.TrimSuffix(fmt.Sprintf("%.1f", float64(milliseconds)/1000), ".0")
	return fmt.Sprintf(words.seconds, strings.Replace(number, ".", l.decimal, 1))
}

// thousandths is the last answer of a site. It stays in milliseconds, so that
// the numbers in a list are easy to compare.
func (l *botLanguage) thousandths(milliseconds int64) string {
	return fmt.Sprintf(l.report().milliseconds, l.number(int(milliseconds)))
}

// untilEnd rounds down: "in 6 days" leaves at least six of them.
func (l *botLanguage) untilEnd(end, now time.Time) string {
	left := end.Sub(now)
	switch {
	case left <= time.Hour:
		return l.withinHour
	case left < 48*time.Hour:
		return fmt.Sprintf(l.in, l.count(int(left/time.Hour), l.hour))
	default:
		return fmt.Sprintf(l.in, l.count(int(left/(24*time.Hour)), l.day))
	}
}

func (l *botLanguage) join(words []string) string {
	switch last := len(words) - 1; {
	case last < 0:
		return l.otherCountries
	case last == 0:
		return words[0]
	case last > 1 && l.Code == "en": // English has a comma before the last word
		return strings.Join(words[:last], ", ") + ", " + l.and + " " + words[last]
	default:
		return strings.Join(words[:last], ", ") + " " + l.and + " " + words[last]
	}
}

func (l *botLanguage) checksRecap(made, failed int) string {
	result := l.noneFailed
	if failed > 0 {
		result = fmt.Sprintf(l.someFailed, l.number(failed))
	}
	return fmt.Sprintf("%s %s, %s.", l.number(made), l.recap(made), result)
}

func lowerFirst(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToLower(first)) + text[size:]
}
