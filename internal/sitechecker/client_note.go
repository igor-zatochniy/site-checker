package sitechecker

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Windows and small containers have no time zones of their own
)

const (
	noteWindow       = 30 * 24 * time.Hour
	noteOutageWindow = 24 * time.Hour
	noteIncidents    = 50
)

// clientLanguage writes to a client. The person who uses the program reads
// English; the client may not.
type clientLanguage struct {
	Code string `json:"code"`
	Name string `json:"name"`

	down, downNow               string // site and moment; site
	noticed, working            string
	promise                     string
	back, backBriefly           string // site, duration and span; site and duration
	watching                    string
	confirmed, confirmedBriefly string // moment; the brief words name no time
	lastKnown, lastKnownBriefly string // site, moment
	fine                        string // site, count and percent
	fresh                       string // site

	moment func(clock, day string, daysAgo int) string
	// span joins two moments. The last ones say whether they are on one day.
	span                      func(start, end noteMoment) string
	minute, hour, day, checks func(count int) string
	lessThanMinute            string
	hoursAndMinutes           string
	months                    [12]string
	dayMonth                  string
	thousands, decimal        string
	percent                   string
}

// noteMoment is a time as a person says it.
type noteMoment struct {
	clock, day string
	daysAgo    int
}

// slavicPlural picks between 1 хвилину, 2 хвилини, and 5 хвилин.
func slavicPlural(one, few, many string) func(int) string {
	return func(count int) string {
		switch {
		case count%10 == 1 && count%100 != 11:
			return one
		case count%10 >= 2 && count%10 <= 4 && (count%100 < 12 || count%100 > 14):
			return few
		default:
			return many
		}
	}
}

// polishPlural differs from the others in 21, which is as many as 5: 21 minut.
func polishPlural(one, few, many string) func(int) string {
	slavic := slavicPlural(many, few, many)
	return func(count int) string {
		if count == 1 {
			return one
		}
		return slavic(count)
	}
}

func simplePlural(one, many string) func(int) string {
	return func(count int) string {
		if count == 1 {
			return one
		}
		return many
	}
}

// relativeDay says "today" and "yesterday" and keeps other days as they are.
func relativeDay(moment noteMoment, today, yesterday string) string {
	switch moment.daysAgo {
	case 0:
		return today
	case 1:
		return yesterday
	default:
		return moment.day
	}
}

var clientLanguages = []*clientLanguage{{
	Code: "en", Name: "English",
	down: "Your site %s stopped answering %s.", downNow: "Your site %s is not answering.",
	noticed: "We noticed it right away and are working on it.", working: "We are working on it.",
	promise: "We will write as soon as it is back.",
	back:    "Your site %s is working again. It did not answer for %s, %s.", backBriefly: "Your site %s is working again. It did not answer for %s.",
	watching: "We keep watching it.", confirmed: "Our check %s confirmed that it works.", confirmedBriefly: "Our latest check confirmed that it works.",
	lastKnown: "Your site %s was working at our last check, %s.", lastKnownBriefly: "Your site %s was working at our last check.",
	fine:  "Your site %s is working. In the last 30 days we checked it %s, and it answered %s of the time.",
	fresh: "Your site %s is working. We keep checking it.",
	moment: func(clock, day string, daysAgo int) string {
		if daysAgo > 1 {
			day = "on " + day
		}
		return relativeDay(noteMoment{day: day, daysAgo: daysAgo}, "today", "yesterday") + " at " + clock
	},
	span: func(start, end noteMoment) string {
		if start.day == end.day {
			return fmt.Sprintf("from %s to %s %s", start.clock, end.clock, relativeDay(noteMoment{day: "on " + start.day, daysAgo: start.daysAgo}, "today", "yesterday"))
		}
		return fmt.Sprintf("from %s on %s to %s on %s", start.clock, start.day, end.clock, end.day)
	},
	minute: simplePlural("minute", "minutes"), hour: simplePlural("hour", "hours"), day: simplePlural("day", "days"), checks: simplePlural("time", "times"),
	lessThanMinute: "less than a minute", hoursAndMinutes: "%d h %d min",
	months:   [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
	dayMonth: "%d %s", thousands: ",", decimal: ".", percent: "%",
}, {
	Code: "uk", Name: "Українська",
	down: "Ваш сайт %s перестав відповідати %s.", downNow: "Ваш сайт %s не відповідає.",
	noticed: "Ми одразу це помітили й уже працюємо над цим.", working: "Ми вже працюємо над цим.",
	promise: "Напишемо, щойно він запрацює.",
	back:    "Ваш сайт %s знову працює. Він не відповідав %s, %s.", backBriefly: "Ваш сайт %s знову працює. Він не відповідав %s.",
	watching: "Ми й далі стежимо за ним.", confirmed: "Перевірка %s підтвердила, що він працює.", confirmedBriefly: "Остання перевірка підтвердила, що він працює.",
	lastKnown: "Ваш сайт %s працював під час останньої перевірки, %s.", lastKnownBriefly: "Ваш сайт %s працював під час останньої перевірки.",
	fine:  "Ваш сайт %s працює. За останні 30 днів ми перевірили його %s, доступність – %s.",
	fresh: "Ваш сайт %s працює. Ми й далі його перевіряємо.",
	moment: func(clock, day string, daysAgo int) string {
		at := " о "
		if strings.HasPrefix(clock, "11") {
			at = " об " // об одинадцятій
		}
		return relativeDay(noteMoment{day: day, daysAgo: daysAgo}, "сьогодні", "вчора") + at + clock
	},
	span: func(start, end noteMoment) string {
		if start.day == end.day {
			return fmt.Sprintf("%s з %s до %s", relativeDay(start, "сьогодні", "вчора"), start.clock, end.clock)
		}
		return fmt.Sprintf("з %s %s до %s %s", start.clock, start.day, end.clock, end.day)
	},
	minute: slavicPlural("хвилину", "хвилини", "хвилин"), hour: slavicPlural("годину", "години", "годин"), day: slavicPlural("день", "дні", "днів"), checks: slavicPlural("раз", "рази", "разів"),
	lessThanMinute: "менше хвилини", hoursAndMinutes: "%d год %d хв",
	months:   [12]string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня", "вересня", "жовтня", "листопада", "грудня"},
	dayMonth: "%d %s", thousands: "\u00a0", decimal: ",", percent: "%",
}, {
	Code: "ru", Name: "Русский",
	down: "Ваш сайт %s перестал отвечать %s.", downNow: "Ваш сайт %s не отвечает.",
	noticed: "Мы сразу это заметили и уже работаем над этим.", working: "Мы уже работаем над этим.",
	promise: "Напишем, как только он заработает.",
	back:    "Ваш сайт %s снова работает. Он не отвечал %s, %s.", backBriefly: "Ваш сайт %s снова работает. Он не отвечал %s.",
	watching: "Мы продолжаем следить за ним.", confirmed: "Проверка %s подтвердила, что он работает.", confirmedBriefly: "Последняя проверка подтвердила, что он работает.",
	lastKnown: "Ваш сайт %s работал во время последней проверки, %s.", lastKnownBriefly: "Ваш сайт %s работал во время последней проверки.",
	fine:  "Ваш сайт %s работает. За последние 30 дней мы проверили его %s, доступность – %s.",
	fresh: "Ваш сайт %s работает. Мы продолжаем его проверять.",
	moment: func(clock, day string, daysAgo int) string {
		return relativeDay(noteMoment{day: day, daysAgo: daysAgo}, "сегодня", "вчера") + " в " + clock
	},
	span: func(start, end noteMoment) string {
		if start.day == end.day {
			return fmt.Sprintf("%s с %s до %s", relativeDay(start, "сегодня", "вчера"), start.clock, end.clock)
		}
		return fmt.Sprintf("с %s %s до %s %s", start.clock, start.day, end.clock, end.day)
	},
	minute: slavicPlural("минуту", "минуты", "минут"), hour: slavicPlural("час", "часа", "часов"), day: slavicPlural("день", "дня", "дней"), checks: slavicPlural("раз", "раза", "раз"),
	lessThanMinute: "меньше минуты", hoursAndMinutes: "%d ч %d мин",
	months:   [12]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"},
	dayMonth: "%d %s", thousands: "\u00a0", decimal: ",", percent: "%",
}, {
	Code: "de", Name: "Deutsch",
	down: "Ihre Website %s ist %s ausgefallen.", downNow: "Ihre Website %s ist nicht erreichbar.",
	noticed: "Wir haben es sofort bemerkt und arbeiten daran.", working: "Wir arbeiten bereits daran.",
	promise: "Wir melden uns, sobald sie wieder erreichbar ist.",
	back:    "Ihre Website %s ist wieder erreichbar. Sie war %s nicht erreichbar, %s.", backBriefly: "Ihre Website %s ist wieder erreichbar. Sie war %s nicht erreichbar.",
	watching: "Wir behalten sie weiter im Blick.", confirmed: "Unsere Prüfung %s hat bestätigt, dass sie erreichbar ist.", confirmedBriefly: "Unsere letzte Prüfung hat bestätigt, dass sie erreichbar ist.",
	lastKnown: "Ihre Website %s war bei unserer letzten Prüfung erreichbar, %s.", lastKnownBriefly: "Ihre Website %s war bei unserer letzten Prüfung erreichbar.",
	fine:  "Ihre Website %s ist erreichbar. In den letzten 30 Tagen haben wir sie %s geprüft, die Verfügbarkeit lag bei %s.",
	fresh: "Ihre Website %s ist erreichbar. Wir prüfen sie weiter.",
	moment: func(clock, day string, daysAgo int) string {
		if daysAgo > 1 {
			day = "am " + day
		}
		return relativeDay(noteMoment{day: day, daysAgo: daysAgo}, "heute", "gestern") + " um " + clock + " Uhr"
	},
	span: func(start, end noteMoment) string {
		if start.day == end.day {
			return fmt.Sprintf("%s von %s bis %s Uhr", relativeDay(noteMoment{day: "am " + start.day, daysAgo: start.daysAgo}, "heute", "gestern"), start.clock, end.clock)
		}
		return fmt.Sprintf("vom %s, %s Uhr, bis zum %s, %s Uhr", start.day, start.clock, end.day, end.clock)
	},
	minute: simplePlural("Minute", "Minuten"), hour: simplePlural("Stunde", "Stunden"), day: simplePlural("Tag", "Tage"), checks: simplePlural("Mal", "Mal"),
	lessThanMinute: "weniger als eine Minute", hoursAndMinutes: "%d Std. %d Min.",
	months:   [12]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
	dayMonth: "%d. %s", thousands: ".", decimal: ",", percent: "\u00a0%",
}, {
	Code: "pl", Name: "Polski",
	down: "Państwa strona %s przestała odpowiadać %s.", downNow: "Państwa strona %s nie odpowiada.",
	noticed: "Zauważyliśmy to od razu i już nad tym pracujemy.", working: "Już nad tym pracujemy.",
	promise: "Damy znać, gdy tylko znów zacznie działać.",
	back:    "Państwa strona %s znowu działa. Nie odpowiadała przez %s, %s.", backBriefly: "Państwa strona %s znowu działa. Nie odpowiadała przez %s.",
	watching: "Nadal ją obserwujemy.", confirmed: "Sprawdzenie %s potwierdziło, że działa.", confirmedBriefly: "Ostatnie sprawdzenie potwierdziło, że działa.",
	lastKnown: "Państwa strona %s działała podczas ostatniego sprawdzenia, %s.", lastKnownBriefly: "Państwa strona %s działała podczas ostatniego sprawdzenia.",
	fine:  "Państwa strona %s działa. W ciągu ostatnich 30 dni sprawdziliśmy ją %s, dostępność wyniosła %s.",
	fresh: "Państwa strona %s działa. Nadal ją sprawdzamy.",
	moment: func(clock, day string, daysAgo int) string {
		return relativeDay(noteMoment{day: day, daysAgo: daysAgo}, "dzisiaj", "wczoraj") + " o " + clock
	},
	span: func(start, end noteMoment) string {
		if start.day == end.day {
			return fmt.Sprintf("%s od %s do %s", relativeDay(start, "dzisiaj", "wczoraj"), start.clock, end.clock)
		}
		return fmt.Sprintf("od %s %s do %s %s", start.clock, start.day, end.clock, end.day)
	},
	minute: polishPlural("minutę", "minuty", "minut"), hour: polishPlural("godzinę", "godziny", "godzin"), day: polishPlural("dzień", "dni", "dni"), checks: polishPlural("raz", "razy", "razy"),
	lessThanMinute: "mniej niż minutę", hoursAndMinutes: "%d godz. %d min",
	months:   [12]string{"stycznia", "lutego", "marca", "kwietnia", "maja", "czerwca", "lipca", "sierpnia", "września", "października", "listopada", "grudnia"},
	dayMonth: "%d %s", thousands: "\u00a0", decimal: ",", percent: "%",
}}

func languageOf(code string) *clientLanguage {
	index := slices.IndexFunc(clientLanguages, func(language *clientLanguage) bool { return language.Code == code })
	if index < 0 {
		return nil
	}
	return clientLanguages[index]
}

// languageFor takes the first language that the program can write. A code such
// as "de-AT" counts as "de".
func languageFor(codes ...string) *clientLanguage {
	for _, code := range codes {
		short, _, _ := strings.Cut(strings.ToLower(code), "-")
		if language := languageOf(short); language != nil {
			return language
		}
	}
	return clientLanguages[0]
}

func (l *clientLanguage) count(number int, word func(int) string) string {
	return fmt.Sprintf("%s %s", strings.ReplaceAll(groupDigits(number), ",", l.thousands), word(number))
}

func (l *clientLanguage) duration(span time.Duration) string {
	minutes := int(span.Round(time.Minute) / time.Minute)
	switch {
	case span < time.Minute:
		return l.lessThanMinute
	case minutes < 60:
		return l.count(minutes, l.minute)
	case span < 48*time.Hour:
		if minutes%60 == 0 {
			return l.count(minutes/60, l.hour)
		}
		return fmt.Sprintf(l.hoursAndMinutes, minutes/60, minutes%60)
	default:
		return l.count(int(span.Round(24*time.Hour)/(24*time.Hour)), l.day)
	}
}

func (l *clientLanguage) uptime(stats PeriodStats) string {
	if stats.FailedChecks == 0 {
		return "100" + l.percent
	}
	number := fmt.Sprintf("%.2f", math.Floor(min(stats.UptimePercent, 99.99)*100)/100)
	return strings.Replace(number, ".", l.decimal, 1) + l.percent
}

func (l *clientLanguage) momentOf(moment, now time.Time, zone *time.Location) noteMoment {
	moment, now = moment.In(zone), now.In(zone)
	startOfDay := func(date time.Time) time.Time {
		return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
	}
	return noteMoment{
		clock:   moment.Format("15:04"),
		day:     fmt.Sprintf(l.dayMonth, moment.Day(), l.months[moment.Month()-1]),
		daysAgo: int(startOfDay(now).Sub(startOfDay(moment)) / (24 * time.Hour)),
	}
}

func (l *clientLanguage) momentIn(moment, now time.Time, zone *time.Location) string {
	at := l.momentOf(moment, now, zone)
	return l.moment(at.clock, at.day, at.daysAgo)
}

// siteState is what a note tells about.
type siteState struct {
	monitor Monitor
	open    *Incident // the outage that goes on
	last    *Incident // the outage that ended a short while ago
	stats   PeriodStats
}

// fresh tells that the last check is recent enough to speak about now. A site
// without any check is new.
func (s siteState) fresh(now time.Time) bool {
	return s.monitor.LastCheckedAt.IsZero() || !missedRounds(s.monitor, s.monitor.LastCheckedAt, now)
}

// note is ready to paste into a chat or an email. Without a time zone it names
// no hours: the client would read them wrong.
func (l *clientLanguage) note(state siteState, now time.Time, zone *time.Location) string {
	name := siteName(state.monitor.URL)
	switch {
	case state.open != nil:
		work := l.working
		if !state.open.LastAlertedAt.IsZero() {
			work = l.noticed
		}
		first := fmt.Sprintf(l.downNow, name)
		if zone != nil {
			first = fmt.Sprintf(l.down, name, l.momentIn(state.open.FirstFailureAt, now, zone))
		}
		return first + " " + work + " " + l.promise
	case !state.fresh(now):
		// Without a recent check nobody knows how the site is now, so the note
		// names the moment when somebody knew.
		if zone == nil {
			return fmt.Sprintf(l.lastKnownBriefly, name)
		}
		return fmt.Sprintf(l.lastKnown, name, l.momentIn(state.monitor.LastCheckedAt, now, zone))
	case state.last != nil:
		start, end := state.last.FirstFailureAt, state.last.ResolvedAt
		first := fmt.Sprintf(l.backBriefly, name, l.duration(end.Sub(start)))
		if zone != nil {
			first = fmt.Sprintf(l.back, name, l.duration(end.Sub(start)), l.span(l.momentOf(start, now, zone), l.momentOf(end, now, zone)))
		}
		if checked := state.monitor.LastCheckedAt; !checked.Before(end) && state.monitor.LastError == "" {
			confirmed := l.confirmedBriefly
			if zone != nil {
				confirmed = fmt.Sprintf(l.confirmed, l.momentIn(checked, now, zone))
			}
			first += " " + confirmed
		}
		return first + " " + l.watching
	case state.stats.ChecksTotal > 0:
		return fmt.Sprintf(l.fine, name, l.count(state.stats.ChecksTotal, l.checks), l.uptime(state.stats))
	default:
		return fmt.Sprintf(l.fresh, name)
	}
}

func (s *MonitorService) siteState(ctx context.Context, id string, now time.Time) (siteState, error) {
	repo, err := s.overviewRepository()
	if err != nil {
		return siteState{}, err
	}
	monitor, err := s.Get(ctx, id)
	if err != nil {
		return siteState{}, err
	}
	state := siteState{monitor: monitor}
	incidents, _, err := repo.MonitorIncidents(ctx, id, 0, noteIncidents)
	if err != nil {
		return siteState{}, err
	}
	threshold := max(1, s.alertPolicy.Load().FailureThreshold)
	for _, incident := range incidents {
		switch {
		case incident.Status == incidentStatusOpen:
			if state.open == nil {
				state.open = &incident
			}
		case state.last == nil && incident.FailureCount >= threshold && now.Sub(incident.ResolvedAt) < noteOutageWindow:
			state.last = &incident
		}
	}
	reports, err := repo.Report(ctx, ReportQuery{From: now.Add(-noteWindow), To: now, Buckets: 1, MonitorIDs: []string{id}})
	if err != nil {
		return siteState{}, err
	}
	if len(reports) == 1 {
		state.stats = reports[0].Stats
	}
	return state, nil
}

func (h *APIHandler) getClientNote(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	language := languageOf(query.Get("language"))
	if language == nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_language", "language must be one of en, uk, ru, de, pl")
		return
	}
	var zone *time.Location
	if name := query.Get("time_zone"); name != "" {
		var err error
		if zone, err = time.LoadLocation(name); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_time_zone", "time_zone must be a name such as Europe/Kyiv")
			return
		}
	}
	now := time.Now().UTC()
	state, err := h.service.siteState(r.Context(), r.PathValue("id"), now)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"language": language.Code, "text": language.note(state, now, zone)})
}
