package sitechecker

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"log/slog"
	"slices"
	"strings"
	"time"
)

const (
	morningWindow   = 24 * time.Hour
	morningPatience = 3 * time.Hour
	morningLook     = 20 * time.Second
	morningRetry    = 5 * time.Minute
	// A shorter gap in the checks is not worth a line.
	morningAbsence = 5 * time.Minute
)

// MorningMessage tells once a day how the last 24 hours went, also if there is
// nothing to do. It is how a person hears about glitches that were too short
// for a message of their own.
type MorningMessage struct {
	settings *BotSettings
	sender   func() *TelegramSender
	logger   *slog.Logger
	retryAt  time.Time
}

func (m *MorningMessage) Run(ctx context.Context) {
	ticker := time.NewTicker(morningLook)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.look(ctx, time.Now())
		}
	}
}

func (m *MorningMessage) look(ctx context.Context, now time.Time) {
	sender := m.sender()
	if sender == nil || now.Before(m.retryAt) || !m.settings.morningDue(now) {
		return
	}
	card, err := sender.morningCard(ctx, now)
	if err == nil {
		err = sender.show(ctx, card)
	}
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Warn("The morning message did not go out, trying again soon", "error", err)
			m.retryAt = now.Add(morningRetry)
		}
		return
	}
	if err := m.settings.morningSent(now); err != nil {
		// Without this pause the same message would come every few seconds.
		m.logger.Error("The day of the morning message was not saved", "error", err)
		m.retryAt = now.Add(morningPatience)
	}
}

func (s *TelegramSender) morningCard(ctx context.Context, now time.Time) (telegramCard, error) {
	now = now.UTC()
	since := now.Add(-morningWindow)
	items, err := s.monitors.overviews(ctx, now)
	if err != nil {
		return telegramCard{}, err
	}
	repo, err := s.monitors.overviewRepository()
	if err != nil {
		return telegramCard{}, err
	}
	reports, err := repo.Report(ctx, ReportQuery{From: since, To: now, Buckets: 1})
	if err != nil {
		return telegramCard{}, err
	}
	day := dayOfSites{items: items, threshold: s.monitors.failuresOfOutage()}
	for _, report := range reports {
		day.checks += report.Stats.ChecksTotal
		day.failed += report.Stats.FailedChecks
	}
	incidents, _, err := s.monitors.ListIncidents(ctx, "", 0, telegramStatusPage)
	if err != nil {
		return telegramCard{}, err
	}
	for _, incident := range incidents {
		if incident.Status == incidentStatusOpen || incident.ResolvedAt.After(since) {
			day.incidents = append(day.incidents, incident)
		}
	}
	for _, absence := range s.monitors.absences.Between(since, now) {
		day.absent += absence.To.Sub(absence.From)
	}
	card := s.writer().morningCard(day, now)
	if len(items) > 0 {
		card.buttons = append(card.buttons, telegramButton{Text: s.writer().manage, CallbackData: telegramCommandSites, Style: telegramStyleMain})
	}
	return card, nil
}

// dayOfSites is what happened in the last 24 hours.
type dayOfSites struct {
	items          []MonitorOverview
	incidents      []Incident
	checks, failed int
	absent         time.Duration
	threshold      int
}

func (w telegramWriter) morningCard(day dayOfSites, now time.Time) telegramCard {
	status := w.statusCard(day.items, day.threshold, now)
	// The first line of the status is the most important news.
	headline, _, _ := strings.Cut(status.text, "\n")
	card := telegramCard{banner: status.banner, language: status.language, count: status.count, checks: status.checks, silent: true}
	card.text = w.morning + "\n" + headline
	if day.checks == 0 {
		return card
	}
	recap := w.morningCalm
	if day.failed > 0 {
		recap = w.morningTrouble
	}
	card.text += "\n" + recap(day.checks, day.failed)
	if day.absent >= morningAbsence {
		card.text += "\n" + fmt.Sprintf(w.absence, w.duration(day.absent))
	}

	slices.SortFunc(day.incidents, func(a, b Incident) int { return cmp.Compare(b.FirstFailureAt.Unix(), a.FirstFailureAt.Unix()) })
	var outages, glitches, troubles []string
	for _, incident := range day.incidents {
		index := slices.IndexFunc(day.items, func(item MonitorOverview) bool { return item.Monitor.ID == incident.MonitorID })
		if index < 0 {
			continue // the site is not on the list any more
		}
		line := html.EscapeString(shortSiteName(day.items[index].Monitor.URL)) + ", " + w.incidentLine(incident, now)
		if incident.FailureCount >= day.threshold {
			outages = append(outages, line)
		} else {
			glitches = append(glitches, line)
		}
	}
	for _, item := range day.items {
		if trouble := w.siteTrouble(item.Monitor, now); trouble != "" && item.Monitor.Enabled {
			troubles = append(troubles, "🟡 "+html.EscapeString(shortSiteName(item.Monitor.URL))+": "+trouble)
		}
	}
	for _, part := range []struct {
		title string
		lines []string
	}{{w.outagesOfDay, outages}, {w.shortGlitches, glitches}, {"", troubles}} {
		if len(part.lines) == 0 {
			continue
		}
		card.text += "\n\n"
		if part.title != "" {
			card.text += part.title + "\n"
		}
		card.text += w.list(part.lines, max(0, telegramStatusLength-telegramLength(card.text)))
	}
	return card
}

// incidentLine is one failure in a list: when, how long, and why.
func (w telegramWriter) incidentLine(incident Incident, now time.Time) string {
	reason := lowerFirst(w.reason(incident.LastError, statusInError(incident.LastError)))
	started := w.time(incident.FirstFailureAt, now)
	if incident.Status == incidentStatusOpen {
		return fmt.Sprintf(w.goingOn, started, reason)
	}
	return fmt.Sprintf(w.outageLine, started, w.duration(incident.ResolvedAt.Sub(incident.FirstFailureAt)), reason)
}
