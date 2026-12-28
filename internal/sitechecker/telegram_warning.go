package sitechecker

import (
	"cmp"
	"fmt"
	"html"
	"net/url"
	"slices"
	"time"
)

// A message comes with a sound only if there is no time to lose.
const loudWarningDays = 3

// warningCard tells about trouble that has not stopped a site yet.
func (w telegramWriter) warningCard(events []AlertPayload) telegramCard {
	var card telegramCard
	if len(events) == 1 {
		card.text = w.warningText(events[0])
		if owner := w.ownerOf(events[0].MonitorID, events[0].URL); owner != "" {
			card.text += "\n" + fmt.Sprintf(w.ownedBy, owner)
		}
		if w.panelURL != "" {
			card.addLink(w.show, w.panelURL+"/sites/"+url.PathEscape(events[0].MonitorID))
		}
	} else {
		card.text = w.warningsText(events)
		if w.panelURL != "" {
			card.addLink(w.panel, w.panelURL)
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

func (w telegramWriter) warningText(event AlertPayload) string {
	name := html.EscapeString(siteName(event.URL))
	left := w.untilEnd(event.ExpiresAt, event.CheckedAt)
	started := w.time(event.StartedAt, event.CheckedAt)
	switch event.topic() {
	case alertTopicCertificate:
		return fmt.Sprintf(w.certificate, name, left, w.date(event.ExpiresAt))
	case alertTopicDomain:
		domain := html.EscapeString(event.Domain)
		if !event.ExpiresAt.After(event.CheckedAt) {
			return fmt.Sprintf(w.domainOver, domain, w.date(event.ExpiresAt))
		}
		return fmt.Sprintf(w.domain, domain, left, w.date(event.ExpiresAt))
	case alertTopicSlow:
		return fmt.Sprintf(w.slow, name, w.seconds(event.LatencyMS), started, w.seconds(int64(event.SlowAfterMS)))
	case alertTopicOnlyHere:
		fine, _ := w.splitPlaces(event.Elsewhere)
		return fmt.Sprintf(w.onlyHere, name, html.EscapeString(w.join(fine)), w.reason(event.Error, statusInError(event.Error)), started)
	}
	span, since := w.duration(event.ResolvedAt.Sub(event.StartedAt)), w.time(event.StartedAt, event.ResolvedAt)
	if event.topic() == alertTopicOpensAgain {
		return fmt.Sprintf(w.opensAgain, name, span, since)
	}
	return fmt.Sprintf(w.fast, name, span, since, w.seconds(event.LatencyMS))
}

func (w telegramWriter) warningsText(events []AlertPayload) string {
	events = slices.SortedFunc(slices.Values(events), func(a, b AlertPayload) int {
		return cmp.Or(a.ExpiresAt.Compare(b.ExpiresAt), cmp.Compare(siteName(a.URL), siteName(b.URL)))
	})
	topic := events[0].topic()
	if topic == alertTopicDomain {
		// Several sites can share a domain.
		events = slices.CompactFunc(events, func(a, b AlertPayload) bool { return a.Domain == b.Domain })
		if len(events) == 1 {
			return w.warningText(events[0])
		}
	}
	headline := map[alertTopic]func(int) string{
		alertTopicCertificate: w.certificates, alertTopicDomain: w.domains, alertTopicSlow: w.slowSites,
		alertTopicOnlyHere: w.onlyHereSites, alertTopicOpensAgain: w.opensAgainSites, alertTopicFast: w.fastSites,
	}[topic]
	text := headline(len(events))
	lines := make([]string, len(events))
	for index, event := range events {
		name, detail := html.EscapeString(shortSiteName(event.URL)), ""
		switch topic {
		case alertTopicCertificate:
			detail = w.untilEnd(event.ExpiresAt, event.CheckedAt)
		case alertTopicDomain:
			name, detail = html.EscapeString(event.Domain), w.untilEnd(event.ExpiresAt, event.CheckedAt)
			if !event.ExpiresAt.After(event.CheckedAt) {
				detail = w.ended
			}
		case alertTopicOnlyHere:
			detail = lowerFirst(w.reason(event.Error, statusInError(event.Error)))
		case alertTopicSlow, alertTopicFast:
			detail = w.seconds(event.LatencyMS)
		}
		if owner := w.ownerOf(event.MonitorID, event.URL); owner != "" && topic != alertTopicDomain {
			name += " (" + owner + ")"
		}
		if lines[index] = name; detail != "" {
			lines[index] += ": " + detail
		}
	}
	return text + "\n\n" + w.list(lines, telegramStatusLength-telegramLength(text))
}

// siteTrouble is the short form of a warning for a list of sites.
func (w telegramWriter) siteTrouble(monitor Monitor, now time.Time) string {
	if _, soon := monitor.domainTrouble(now); soon {
		if !monitor.DomainExpiresAt.After(now) {
			return w.domainEnded
		}
		return fmt.Sprintf(w.domainEnds, w.untilEnd(monitor.DomainExpiresAt, now))
	}
	if _, soon := monitor.certificateTrouble(now); soon && monitor.CertificateExpiresAt.After(now) {
		return fmt.Sprintf(w.certificateEnds, w.untilEnd(monitor.CertificateExpiresAt, now))
	}
	if !monitor.OnlyHereSince.IsZero() && now.Sub(monitor.OnlyHereSince) >= onlyHereAge {
		return fmt.Sprintf(w.troubleHere, w.time(monitor.OnlyHereSince, now))
	}
	if !monitor.SlowSince.IsZero() {
		return fmt.Sprintf(w.troubleSlow, w.time(monitor.SlowSince, now))
	}
	return ""
}

// elsewhereWords tells in one sentence how a broken site looks from other
// places.
func (l *botLanguage) elsewhereWords(places []PlaceAnswer) string {
	fine, broken := l.splitPlaces(places)
	switch {
	case len(broken) == 0:
		return ""
	case len(fine) == 0:
		return fmt.Sprintf(l.sameElsewhere, l.join(broken))
	default:
		return fmt.Sprintf(l.elsewhere, l.join(fine), l.join(broken))
	}
}

func (l *botLanguage) splitPlaces(places []PlaceAnswer) (fine, broken []string) {
	for _, place := range places {
		name := cmp.Or(place.City, place.Country, l.otherCountry)
		if place.OK {
			fine = append(fine, name)
		} else {
			broken = append(broken, name)
		}
	}
	return fine, broken
}

// statusInError finds the code in "unexpected status 403".
func statusInError(text string) int {
	var code int
	if _, err := fmt.Sscanf(text, "unexpected status %d", &code); err != nil {
		return 0
	}
	return code
}
