package sitechecker

import (
	"cmp"
	"context"
	"errors"
	"html"
	"slices"
	"strings"
	"time"
)

const (
	// Telegram copies at most 256 characters with one tap.
	telegramCopyLength = 256
	telegramNoteSites  = 12
)

// note answers "Note for the client". The details are the ID of the site and,
// after a tap on another language, that language.
func (c *telegramConversation) note(ctx context.Context, tap *telegramTap, details string) {
	if c.sender.monitors == nil {
		c.answerTap(ctx, tap, "")
		return
	}
	w := c.sender.writer()
	id, chosen, _ := strings.Cut(details, ":")
	now := time.Now().UTC()
	if id == "" {
		sites, err := c.sender.monitors.sitesWithNews(ctx, now)
		switch {
		case err != nil:
			c.noteFailed(ctx, tap, err)
			return
		case len(sites) == 0:
			c.answerTap(ctx, tap, w.noNews)
			return
		case len(sites) > 1:
			c.answerTap(ctx, tap, "")
			c.send(ctx, w.noteQuestion(sites))
			return
		}
		id = sites[0].ID
	}
	state, err := c.sender.monitors.siteState(ctx, id, now)
	if errors.Is(err, ErrMonitorNotFound) {
		c.answerTap(ctx, tap, w.gone)
		return
	}
	if err != nil {
		c.noteFailed(ctx, tap, err)
		return
	}
	language := languageFor(chosen, state.monitor.ClientLanguage, tap.From.Language)
	c.answerTap(ctx, tap, "")
	card := w.noteCard(id, language, language.note(state, now, noteTimeZone()))
	if chosen == "" {
		c.send(ctx, card)
		return
	}
	// The next note about this site comes in this language at once.
	if _, err := c.sender.monitors.Update(ctx, id, MonitorPatch{ClientLanguage: &language.Code}); err != nil {
		c.logger.Warn("The language of the client was not saved", "error", err)
	}
	c.edit(ctx, tap.Message.ID, card)
}

func (c *telegramConversation) send(ctx context.Context, card telegramCard) {
	if err := c.sender.show(ctx, card); err != nil && ctx.Err() == nil {
		c.logger.Warn("Telegram bot did not answer", "error", err)
	}
}

func (c *telegramConversation) noteFailed(ctx context.Context, tap *telegramTap, err error) {
	c.logger.Warn("The note for the client was not written", "error", err)
	c.answerTap(ctx, tap, c.sender.writer().noteFailed)
}

func (w telegramWriter) noteCard(id string, language *clientLanguage, note string) telegramCard {
	card := telegramCard{text: html.EscapeString(note), silent: true}
	if telegramLength(card.text) <= telegramCopyLength {
		card.actions = []telegramButton{{Text: w.copied, CopyText: &telegramCopyText{Text: note}, Style: telegramStyleMain}}
	}
	for _, other := range clientLanguages {
		if other != language {
			card.buttons = append(card.buttons, telegramButton{Text: other.Name, CallbackData: strings.Join([]string{telegramCommandNote, id, other.Code}, ":")})
		}
	}
	return card
}

func (w telegramWriter) noteQuestion(sites []Monitor) telegramCard {
	card := telegramCard{text: w.whichNote, silent: true}
	for _, site := range sites[:min(len(sites), telegramNoteSites)] {
		card.actions = append(card.actions, telegramButton{Text: shortSiteName(site.URL), CallbackData: telegramCommandNote + ":" + site.ID})
	}
	return card
}

// noteTimeZone is the zone of this computer. A server usually has none of its
// own, and its hours would confuse a client.
func noteTimeZone() *time.Location {
	if zone, _ := time.Now().Zone(); zone == "UTC" {
		return nil
	}
	return time.Local
}

// sitesWithNews are down now or were down during the last day.
func (s *MonitorService) sitesWithNews(ctx context.Context, now time.Time) ([]Monitor, error) {
	threshold := max(1, s.alertPolicy.Load().FailureThreshold)
	incidents, _, err := s.ListIncidents(ctx, "", 0, telegramStatusPage)
	if err != nil {
		return nil, err
	}
	var sites []Monitor
	for _, incident := range incidents {
		over := incident.Status != incidentStatusOpen && now.Sub(incident.ResolvedAt) >= noteOutageWindow
		if over || incident.FailureCount < threshold || slices.ContainsFunc(sites, func(site Monitor) bool { return site.ID == incident.MonitorID }) {
			continue
		}
		site, err := s.Get(ctx, incident.MonitorID)
		if errors.Is(err, ErrMonitorNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if site.Signal == nil {
			sites = append(sites, site)
		}
	}
	slices.SortFunc(sites, func(a, b Monitor) int { return cmp.Compare(siteName(a.URL), siteName(b.URL)) })
	return sites, nil
}
