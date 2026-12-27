package sitechecker

import (
	"cmp"
	"fmt"
	"html"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A message comes with a sound only if there is no time to lose.
const loudWarningDays = 3

// telegramWarningCard tells about trouble that has not stopped a site yet.
func telegramWarningCard(events []AlertPayload, panelURL string) telegramCard {
	var card telegramCard
	if len(events) == 1 {
		card.text = warningText(events[0])
		if panelURL != "" {
			card.addLink("Show the site", panelURL+"/sites/"+url.PathEscape(events[0].MonitorID))
		}
	} else {
		card.text = warningsText(events)
		if panelURL != "" {
			card.addLink("Open the panel", panelURL)
		}
	}
	switch events[0].topic() {
	case alertTopicFast, alertTopicOpensAgain:
		card.silent = true
	case alertTopicCertificate, alertTopicDomain:
		card.silent = !slices.ContainsFunc(events, func(event AlertPayload) bool {
			return event.ExpiresAt.Sub(event.CheckedAt) <= daysOf(loudWarningDays)
		})
	}
	if len(card.buttons) > 0 {
		card.buttons[0].Style = telegramStyleMain
	}
	return card
}

func warningText(event AlertPayload) string {
	name := html.EscapeString(siteName(event.URL))
	switch event.topic() {
	case alertTopicCertificate:
		return fmt.Sprintf("🟡 <b>The certificate of %s ends %s</b>\n"+
			"It is valid until %s and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away.",
			name, timeLeft(event), telegramDate(event.ExpiresAt))
	case alertTopicDomain:
		domain := html.EscapeString(event.Domain)
		if !event.ExpiresAt.After(event.CheckedAt) {
			return fmt.Sprintf("🟠 <b>The registration of %s is over</b>\n"+
				"It ended on %s. Renew it at the registrar now: the site and its mail can stop at any moment.", domain, telegramDate(event.ExpiresAt))
		}
		return fmt.Sprintf("🟡 <b>The registration of %s ends %s</b>\n"+
			"It is paid until %s. Renew it at the registrar, or the site and its mail stop.", domain, timeLeft(event), telegramDate(event.ExpiresAt))
	case alertTopicSlow:
		return fmt.Sprintf("🟡 <b>%s is slow</b>\nIt usually takes %s to answer since %s. More than %s counts as slow.",
			name, spokenSeconds(event.LatencyMS), telegramTime(event.StartedAt, event.CheckedAt), spokenSeconds(int64(event.SlowAfterMS)))
	case alertTopicOnlyHere:
		fine, _ := splitPlaces(event.Elsewhere)
		return fmt.Sprintf("🟡 <b>Only Site Checker cannot open %s</b>\nIt works from %s, so visitors can use it. %s here since %s: "+
			"the host may block the address of Site Checker, or the network between them has a problem. Meanwhile the checks come from other countries.",
			name, html.EscapeString(joinWords(fine)), failureReason(event.Error, statusInError(event.Error)), telegramTime(event.StartedAt, event.CheckedAt))
	case alertTopicOpensAgain:
		return fmt.Sprintf("🟢 <b>Site Checker can open %s again</b>\nIt could not for %s, since %s. For visitors the site worked all the time.",
			name, spokenDuration(event.ResolvedAt.Sub(event.StartedAt)), telegramTime(event.StartedAt, event.ResolvedAt))
	default:
		return fmt.Sprintf("🟢 <b>%s is fast again</b>\nIt was slow for %s, since %s. Now it answers in %s.",
			name, spokenDuration(event.ResolvedAt.Sub(event.StartedAt)), telegramTime(event.StartedAt, event.ResolvedAt), spokenSeconds(event.LatencyMS))
	}
}

func warningsText(events []AlertPayload) string {
	events = slices.SortedFunc(slices.Values(events), func(a, b AlertPayload) int {
		return cmp.Or(a.ExpiresAt.Compare(b.ExpiresAt), cmp.Compare(siteName(a.URL), siteName(b.URL)))
	})
	var lines []string
	var text string
	count := len(events)
	switch events[0].topic() {
	case alertTopicCertificate:
		text = fmt.Sprintf("🟡 <b>%d certificates end soon</b>\nThey should have renewed themselves by now, so ask the host why they did not.", count)
		for _, event := range events {
			lines = append(lines, fmt.Sprintf("%s: %s", html.EscapeString(shortSiteName(event.URL)), timeLeft(event)))
		}
	case alertTopicDomain:
		// Several sites can share a domain.
		events = slices.CompactFunc(events, func(a, b AlertPayload) bool { return a.Domain == b.Domain })
		if len(events) == 1 {
			return warningText(events[0])
		}
		text = fmt.Sprintf("🟡 <b>%d domains need a renewal</b>\nRenew them at the registrar, or the sites and their mail stop.", len(events))
		for _, event := range events {
			left := timeLeft(event)
			if !event.ExpiresAt.After(event.CheckedAt) {
				left = "already over"
			}
			lines = append(lines, fmt.Sprintf("%s: %s", html.EscapeString(event.Domain), left))
		}
	case alertTopicSlow:
		text = fmt.Sprintf("🟡 <b>%d sites are slow</b>\nIf they share a server, start there.", count)
		for _, event := range events {
			lines = append(lines, fmt.Sprintf("%s: %s", html.EscapeString(shortSiteName(event.URL)), spokenSeconds(event.LatencyMS)))
		}
	case alertTopicOnlyHere:
		text = fmt.Sprintf("🟡 <b>Only Site Checker cannot open %d sites</b>\nThey work from other countries, so visitors can use them. "+
			"If they share a host, it may block the address of Site Checker. Meanwhile the checks come from other countries.", count)
		for _, event := range events {
			lines = append(lines, fmt.Sprintf("%s: %s", html.EscapeString(shortSiteName(event.URL)), lowerFirst(failureReason(event.Error, statusInError(event.Error)))))
		}
	case alertTopicOpensAgain:
		text = fmt.Sprintf("🟢 <b>Site Checker can open %d sites again</b>\nFor visitors they worked all the time.", count)
		for _, event := range events {
			lines = append(lines, html.EscapeString(shortSiteName(event.URL)))
		}
	default:
		text = fmt.Sprintf("🟢 <b>%d sites are fast again</b>", count)
		for _, event := range events {
			lines = append(lines, fmt.Sprintf("%s: %s", html.EscapeString(shortSiteName(event.URL)), spokenSeconds(event.LatencyMS)))
		}
	}
	return text + "\n\n" + telegramList(lines, telegramStatusLength-telegramLength(text))
}

// siteTrouble is the short form of a warning for a list of sites.
func siteTrouble(monitor Monitor, now time.Time) string {
	if _, soon := monitor.domainTrouble(now); soon {
		if !monitor.DomainExpiresAt.After(now) {
			return "the registration of the domain is over"
		}
		return "the domain ends " + untilEnd(monitor.DomainExpiresAt, now)
	}
	if _, soon := monitor.certificateTrouble(now); soon && monitor.CertificateExpiresAt.After(now) {
		return "the certificate ends " + untilEnd(monitor.CertificateExpiresAt, now)
	}
	if !monitor.OnlyHereSince.IsZero() && now.Sub(monitor.OnlyHereSince) >= onlyHereAge {
		return "only Site Checker cannot open it, since " + telegramTime(monitor.OnlyHereSince, now)
	}
	if !monitor.SlowSince.IsZero() {
		return "slow since " + telegramTime(monitor.SlowSince, now)
	}
	return ""
}

// elsewhereWords tells in one sentence how a broken site looks from other
// places.
func elsewhereWords(places []PlaceAnswer) string {
	fine, broken := splitPlaces(places)
	switch {
	case len(broken) == 0:
		return ""
	case len(fine) == 0:
		return "It is the same from " + joinWords(broken) + "."
	default:
		return fmt.Sprintf("It works from %s, but not from %s.", joinWords(fine), joinWords(broken))
	}
}

func splitPlaces(places []PlaceAnswer) (fine, broken []string) {
	for _, place := range places {
		name := cmp.Or(place.City, place.Country, "another country")
		if place.OK {
			fine = append(fine, name)
		} else {
			broken = append(broken, name)
		}
	}
	return fine, broken
}

func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return "other countries"
	case 1:
		return words[0]
	case 2:
		return words[0] + " and " + words[1]
	default:
		return strings.Join(words[:len(words)-1], ", ") + ", and " + words[len(words)-1]
	}
}

// statusInError finds the code in "unexpected status 403".
func statusInError(text string) int {
	var code int
	if _, err := fmt.Sscanf(text, "unexpected status %d", &code); err != nil {
		return 0
	}
	return code
}

func timeLeft(event AlertPayload) string {
	return untilEnd(event.ExpiresAt, event.CheckedAt)
}

// untilEnd rounds down: "in 6 days" leaves at least six of them.
func untilEnd(end, now time.Time) string {
	left := end.Sub(now)
	switch {
	case left <= time.Hour:
		return "within an hour"
	case left < 48*time.Hour:
		return "in " + countOf(int(left/time.Hour), "hour")
	default:
		return "in " + countOf(int(left/(24*time.Hour)), "day")
	}
}

// telegramDate lets Telegram show the date in the reader's own time zone.
func telegramDate(moment time.Time) string {
	return fmt.Sprintf(`<tg-time unix="%d" format="D">%s</tg-time>`, moment.Unix(), moment.UTC().Format("2 January 2006"))
}

func spokenSeconds(milliseconds int64) string {
	if milliseconds < 1000 {
		return fmt.Sprintf("%d ms", milliseconds)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(milliseconds)/1000), ".0") + " s"
}
