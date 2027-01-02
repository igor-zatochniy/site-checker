package sitechecker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The menus of the bot: pick a site and look after it, get a report, change
// the settings. A menu is one message that changes with each press.

const (
	telegramCommandSites    = "sites"
	telegramCommandSite     = "site"
	telegramCommandCheck    = "check"
	telegramCommandPause    = "pause"
	telegramCommandResume   = "resume"
	telegramCommandReport   = "report"
	telegramCommandSettings = "settings"
	telegramCommandLanguage = "language"
	telegramCommandMorning  = "morning"

	// The answer to a button with this mark is a new message, because the old
	// one tells about an outage and stays as it is.
	telegramNewMessage = "new"

	telegramMenuPage    = 10
	telegramMonths      = 6
	telegramFailures    = 3
	telegramPauseLength = 60
	telegramCheckMargin = 20 * time.Second
	telegramCheckLook   = 500 * time.Millisecond
)

// menu answers a press of a button in a menu. It returns false if the button
// belongs to something else.
func (c *telegramConversation) menu(ctx context.Context, tap *telegramTap) bool {
	command, details, _ := strings.Cut(tap.Data, ":")
	id, extra, _ := strings.Cut(details, ":")
	s := c.sender
	if s.monitors == nil {
		return false
	}
	switch command {
	case telegramCommandSites:
		c.answerTap(ctx, tap, "")
		c.turn(ctx, tap, details == "", func() (telegramCard, error) { return s.sitesMenu(ctx, pageOf(details)) })
	case telegramCommandSite:
		c.answerTap(ctx, tap, "")
		c.turn(ctx, tap, extra == telegramNewMessage, func() (telegramCard, error) { return s.siteMenu(ctx, id) })
	case telegramCommandCheck:
		c.checkSite(ctx, tap, id, extra == telegramNewMessage)
	case telegramCommandPause, telegramCommandResume:
		c.pauseSite(ctx, tap, id, command == telegramCommandPause)
	case telegramCommandReport:
		c.reportOf(ctx, tap, id, extra)
	case telegramCommandLanguage, telegramCommandMorning:
		c.changeSettings(ctx, tap, command, details)
	default:
		return false
	}
	return true
}

func pageOf(text string) int {
	page, err := strconv.Atoi(text)
	if err != nil || page < 0 {
		return 0
	}
	return page
}

// turn shows a menu: in the message with the button, or in a new one.
func (c *telegramConversation) turn(ctx context.Context, tap *telegramTap, fresh bool, write func() (telegramCard, error)) {
	card, err := write()
	if err != nil {
		if ctx.Err() == nil {
			c.logger.Warn("Telegram bot did not answer", "button", tap.Data, "error", err)
		}
		card, fresh = telegramCard{text: c.sender.writer().noData}, true
	}
	if fresh || tap.Message == nil {
		c.send(ctx, card)
		return
	}
	c.edit(ctx, tap.Message.ID, card)
}

// edit changes a message of the bot. Pressing the same button twice changes
// nothing, and Telegram calls that a mistake.
func (c *telegramConversation) edit(ctx context.Context, message int64, card telegramCard) {
	err := c.sender.call(ctx, c.sender.token, "editMessageText", map[string]any{
		"chat_id": c.sender.chatID, "message_id": message, "text": card.text, "parse_mode": "HTML",
		"link_preview_options": telegramLinkPreview{IsDisabled: true}, "reply_markup": card.keyboard(),
	}, nil)
	var refused *AlertDeliveryError
	if errors.As(err, &refused) && strings.Contains(refused.Reason, "not modified") {
		return
	}
	if err != nil && ctx.Err() == nil {
		c.logger.Warn("A message of the bot stayed as it was", "error", err)
	}
}

// pages lays out the buttons of a long list, two in a row.
func (w telegramWriter) pages(buttons []telegramButton, page int, command string) [][]telegramButton {
	last := max(0, len(buttons)-1) / telegramMenuPage
	page = min(page, last)
	var rows [][]telegramButton
	shown := buttons[page*telegramMenuPage : min(len(buttons), (page+1)*telegramMenuPage)]
	for pair := range slices.Chunk(shown, 2) {
		rows = append(rows, pair)
	}
	var turns []telegramButton
	if page > 0 {
		turns = append(turns, telegramButton{Text: fmt.Sprintf("‹ %d", page), CallbackData: fmt.Sprintf("%s:%d", command, page-1)})
	}
	if page < last {
		turns = append(turns, telegramButton{Text: fmt.Sprintf("%d ›", page+2), CallbackData: fmt.Sprintf("%s:%d", command, page+1)})
	}
	if len(turns) > 0 {
		rows = append(rows, turns)
	}
	return rows
}

var siteMarks = map[siteStatus]string{siteDown: "🔴", siteFailing: "🟠", siteTroubled: "🟡", siteUnknown: "⚪", siteChecking: "🔵", siteUp: "🟢", sitePaused: "⏸"}

func (s *TelegramSender) sitesMenu(ctx context.Context, page int) (telegramCard, error) {
	now := time.Now().UTC()
	items, err := s.monitors.overviews(ctx, now)
	if err != nil {
		return telegramCard{}, err
	}
	w := s.writer()
	if len(items) == 0 {
		return telegramCard{text: w.noSites, silent: true}, nil
	}
	if len(items) == 1 {
		return s.siteMenu(ctx, items[0].Monitor.ID)
	}
	rank := func(item MonitorOverview) siteStatus {
		status := statusOfSite(item, s.monitors.failuresOfOutage(), now)
		if status == siteUp && w.siteTrouble(item.Monitor, now) != "" {
			return siteTroubled
		}
		return status
	}
	order := []siteStatus{siteDown, siteFailing, siteUnknown, siteTroubled, siteChecking, siteUp, sitePaused}
	slices.SortFunc(items, func(a, b MonitorOverview) int {
		return cmp.Or(slices.Index(order, rank(a))-slices.Index(order, rank(b)), cmp.Compare(siteName(a.Monitor.URL), siteName(b.Monitor.URL)))
	})
	buttons := make([]telegramButton, len(items))
	for index, item := range items {
		buttons[index] = telegramButton{Text: siteMarks[rank(item)] + " " + shortSiteName(item.Monitor.URL), CallbackData: telegramCommandSite + ":" + item.Monitor.ID}
	}
	return telegramCard{text: w.whichSite, rows: w.pages(buttons, page, telegramCommandSites), silent: true}, nil
}

// siteMenu shows one site with everything that the bot can do for it.
func (s *TelegramSender) siteMenu(ctx context.Context, id string) (telegramCard, error) {
	w := s.writer()
	now := time.Now().UTC()
	items, err := s.monitors.overviews(ctx, now)
	if err != nil {
		return telegramCard{}, err
	}
	index := slices.IndexFunc(items, func(item MonitorOverview) bool { return item.Monitor.ID == id })
	if index < 0 {
		return telegramCard{text: "<b>" + w.gone + "</b>", rows: [][]telegramButton{{{Text: w.allSites, CallbackData: telegramCommandSites + ":0"}}}, silent: true}, nil
	}
	repo, err := s.monitors.overviewRepository()
	if err != nil {
		return telegramCard{}, err
	}
	incidents, _, err := repo.MonitorIncidents(ctx, id, 0, telegramFailures)
	if err != nil {
		return telegramCard{}, err
	}
	card := w.siteCard(items[index], incidents, s.monitors.failuresOfOutage(), now)
	if s.monitors.reports != nil && items[index].Monitor.Signal == nil {
		row := &card.rows[1]
		*row = append(*row, telegramButton{Text: w.pdf, CallbackData: telegramCommandReport + ":" + s.monitors.reports.idOf(id)})
	}
	if len(items) > 1 {
		card.rows = append(card.rows, []telegramButton{{Text: w.allSites, CallbackData: telegramCommandSites + ":0"}})
	}
	return card, nil
}

func (w telegramWriter) siteCard(item MonitorOverview, incidents []Incident, threshold int, now time.Time) telegramCard {
	monitor := item.Monitor
	name := html.EscapeString(siteName(monitor.URL))
	var lines []string
	status, signal := statusOfSite(item, threshold, now), monitor.Signal
	answered := func() {
		if !monitor.LastCheckedAt.IsZero() && monitor.LastLatencyMS > 0 && monitor.LastError == "" {
			lines = append(lines, fmt.Sprintf(w.lastAnswer, w.thousandths(monitor.LastLatencyMS), w.time(monitor.LastCheckedAt, now)))
		}
	}
	switch status {
	case siteDown, siteFailing:
		incident, since := item.OpenIncident, w.time(item.OpenIncident.FirstFailureAt, now)
		if status == siteDown {
			lines = append(lines, fmt.Sprintf(w.down, name), w.downSoFar(incident.FirstFailureAt, now)+w.whySince(monitor.URL, w.failureOf(item), since, incident.FailureCount))
			if who := w.whoTook(*incident, now); who != "" {
				lines = append(lines, who)
			}
		} else {
			lines = append(lines, fmt.Sprintf(w.missed, name, w.missedChecks(incident.FailureCount)), fmt.Sprintf(w.sinceAll, w.failureOf(item), since))
		}
	case siteUnknown:
		lines = append(lines, fmt.Sprintf(w.unknownSite, name))
		if monitor.LastCheckedAt.IsZero() {
			lines = append(lines, w.noChecks)
		} else {
			lines = append(lines, fmt.Sprintf(w.noFresh, w.time(monitor.LastCheckedAt, now)))
		}
	case siteChecking:
		if signal != nil && signal.LastAt.IsZero() {
			lines = append(lines, "<b>"+fmt.Sprintf(w.lineWaiting, name)+"</b>", w.noSignalYet)
			break
		}
		lines = append(lines, "<b>"+fmt.Sprintf(w.lineChecking, name)+"</b>")
	case sitePaused:
		lines = append(lines, fmt.Sprintf(w.paused, name))
		if !monitor.ResumeAt.IsZero() {
			lines = append(lines, fmt.Sprintf(w.resumeLater, w.time(monitor.ResumeAt, now)))
		}
	default:
		lines = append(lines, fmt.Sprintf(w.up, name))
		if signal != nil {
			lines = append(lines, fmt.Sprintf(w.lastSignal, w.time(signal.LastAt, now)))
		} else {
			answered()
		}
	}
	if trouble := w.siteTrouble(monitor, now); trouble != "" && monitor.Enabled {
		lines = append(lines, fmt.Sprintf(w.but, trouble))
	}
	if owner := w.ownerOf(monitor.ID, monitor.URL); owner != "" {
		lines = append(lines, fmt.Sprintf(w.ownedBy, owner))
	}
	if item.Stats.ChecksTotal > 0 {
		lines = append(lines, fmt.Sprintf(w.uptimeWeek, w.uptime(item.Stats)))
	}
	if monitor.Enabled && signal != nil {
		lines = append(lines, fmt.Sprintf(w.silence, w.duration(time.Duration(signal.WaitSeconds)*time.Second)))
	} else if monitor.Enabled {
		lines = append(lines, w.every(time.Duration(monitor.IntervalSeconds)*time.Second))
	}
	lines = append(lines, "")
	if len(incidents) == 0 {
		lines = append(lines, w.noOutages)
	} else {
		lines = append(lines, w.lastOutages)
		for _, incident := range incidents {
			lines = append(lines, w.incidentLine(incident, now))
		}
	}

	card := telegramCard{text: strings.Join(lines, "\n"), silent: true}
	first := []telegramButton{{Text: w.check, CallbackData: telegramCommandCheck + ":" + monitor.ID, Style: telegramStyleMain}, {Text: w.pause, CallbackData: telegramCommandPause + ":" + monitor.ID}}
	if !monitor.Enabled {
		first = []telegramButton{{Text: w.resume, CallbackData: telegramCommandResume + ":" + monitor.ID, Style: telegramStyleMain}}
	}
	if signal != nil {
		// Nobody can call a program that has no address, and no client reads about it.
		card.rows = [][]telegramButton{first[len(first)-1:]}
	} else {
		card.rows = [][]telegramButton{first, {{Text: w.note, CallbackData: telegramCommandNote + ":" + monitor.ID}}}
	}
	var links []telegramButton
	if isPublicAddress(monitor.URL) {
		links = append(links, telegramButton{Text: w.site, URL: monitor.URL})
	}
	if address := w.panelURL + "/sites/" + url.PathEscape(monitor.ID); w.panelURL != "" && isPublicAddress(address) {
		links = append(links, telegramButton{Text: w.inPanel, URL: address})
	}
	if len(links) > 0 {
		card.rows = append(card.rows, links)
	}
	return card
}

// checkSite asks for a check and shows the result as soon as it is there. The
// bot goes on listening meanwhile.
func (c *telegramConversation) checkSite(ctx context.Context, tap *telegramTap, id string, fresh bool) {
	w := c.sender.writer()
	monitor, err := c.sender.monitors.Get(ctx, id)
	if errors.Is(err, ErrMonitorNotFound) {
		c.answerTap(ctx, tap, w.gone)
		return
	}
	if err == nil {
		_, err = c.sender.monitors.QueueManualCheck(ctx, id)
	}
	if err != nil {
		c.logger.Warn("A check from the bot did not start", "error", err)
		c.answerTap(ctx, tap, w.checkFailed)
		return
	}
	c.answerTap(ctx, tap, w.checkStarted)
	c.work.Go(func() {
		wait, cancel := context.WithTimeout(ctx, time.Duration(monitor.TimeoutSeconds)*time.Second+telegramCheckMargin)
		defer cancel()
		ticker := time.NewTicker(telegramCheckLook)
		defer ticker.Stop()
		late := false
		for !late {
			select {
			case <-wait.Done():
				if ctx.Err() != nil {
					return
				}
				late = true
			case <-ticker.C:
			}
			current, err := c.sender.monitors.Get(ctx, id)
			if err != nil || current.LastCheckedAt.After(monitor.LastCheckedAt) {
				break
			}
		}
		c.turn(ctx, tap, fresh, func() (telegramCard, error) {
			card, err := c.sender.siteMenu(ctx, id)
			if err == nil && late {
				card.text += "\n\n" + w.checkLate
			}
			return card, err
		})
	})
}

func (c *telegramConversation) pauseSite(ctx context.Context, tap *telegramTap, id string, pause bool) {
	w := c.sender.writer()
	length, enabled, said := telegramPauseLength, true, w.pausedToast
	patch := MonitorPatch{PauseMinutes: &length}
	if !pause {
		patch, said = MonitorPatch{Enabled: &enabled}, w.resumedToast
	}
	switch _, err := c.sender.monitors.Update(ctx, id, patch); {
	case errors.Is(err, ErrMonitorNotFound):
		said = w.gone
	case err != nil:
		c.logger.Warn("A pause from the bot was not saved", "error", err)
		said = w.notSaved
	}
	c.answerTap(ctx, tap, said)
	c.turn(ctx, tap, false, func() (telegramCard, error) { return c.sender.siteMenu(ctx, id) })
}

// reportOf leads to a report: whose, for which month, and then the file. The
// first step has a page instead of an ID.
func (c *telegramConversation) reportOf(ctx context.Context, tap *telegramTap, id, month string) {
	reports, w := c.sender.monitors.reports, c.sender.writer()
	if reports == nil {
		c.answerTap(ctx, tap, "")
		return
	}
	if _, err := strconv.Atoi(id); err == nil || id == "" {
		c.answerTap(ctx, tap, "")
		c.turn(ctx, tap, id == "", func() (telegramCard, error) { return c.sender.reportsMenu(pageOf(id)) })
		return
	}
	if month == "" {
		card, only, err := c.sender.monthsMenu(id)
		if err != nil || only == "" {
			c.answerTap(ctx, tap, "")
			// The button can be under a site, so the months get a message of their own.
			c.turn(ctx, tap, true, func() (telegramCard, error) { return card, err })
			return
		}
		month = only
	}
	c.answerTap(ctx, tap, w.reportSent)
	c.work.Go(func() {
		if err := reports.Send(ctx, month, id); err != nil && ctx.Err() == nil {
			c.logger.Warn("A report did not reach Telegram", "month", month, "error", err)
			c.send(ctx, telegramCard{text: w.reportFailed})
		}
	})
}

func (s *TelegramSender) reportsMenu(page int) (telegramCard, error) {
	w := s.writer()
	files, err := s.monitors.reports.files(time.Now())
	if err != nil {
		return telegramCard{}, err
	}
	if len(files) == 0 {
		return telegramCard{text: w.noReports, silent: true}, nil
	}
	buttons := make([]telegramButton, len(files))
	for index, file := range files {
		buttons[index] = telegramButton{Text: file.name, CallbackData: telegramCommandReport + ":" + file.id}
	}
	return telegramCard{text: w.whichReport, rows: w.pages(buttons, page, telegramCommandReport), silent: true}, nil
}

// monthsMenu also returns the month if there is only one to choose from.
func (s *TelegramSender) monthsMenu(id string) (telegramCard, string, error) {
	w, reports, now := s.writer(), s.monitors.reports, time.Now()
	files, err := reports.files(now)
	if err != nil {
		return telegramCard{}, "", err
	}
	index := slices.IndexFunc(files, func(file reportFile) bool { return file.id == id })
	if index < 0 {
		return telegramCard{text: w.noReports, silent: true}, "", nil
	}
	months := files[index].months[:min(len(files[index].months), telegramMonths)]
	if len(months) == 1 {
		return telegramCard{}, months[0], nil
	}
	card := telegramCard{text: fmt.Sprintf(w.whichMonth, html.EscapeString(files[index].name)), silent: true}
	for _, month := range months {
		from, _, _ := monthBounds(month, reports.zone)
		title := capitalized(w.monthName(from))
		if month == now.In(reports.zone).Format(monthLayout) {
			title = fmt.Sprintf(w.soFar, title)
		}
		card.actions = append(card.actions, telegramButton{Text: title, CallbackData: strings.Join([]string{telegramCommandReport, id, month}, ":")})
	}
	return card, "", nil
}

func (c *telegramConversation) changeSettings(ctx context.Context, tap *telegramTap, command, choice string) {
	settings := c.sender.settings
	if command == telegramCommandMorning && choice == "now" {
		c.answerTap(ctx, tap, "")
		c.turn(ctx, tap, true, func() (telegramCard, error) { return c.sender.morningCard(ctx, time.Now()) })
		return
	}
	status := settings.Status()
	if command == telegramCommandLanguage {
		status.Language = choice
	} else if status.Morning = choice; choice == "off" {
		status.Morning = ""
	}
	err := settings.Choose(status.Language, status.Morning, time.Now())
	said := c.sender.writer().changed
	if err != nil {
		c.logger.Warn("The settings of the bot were not saved", "error", err)
		said = c.sender.writer().notSaved
	}
	c.answerTap(ctx, tap, said)
	c.turn(ctx, tap, false, func() (telegramCard, error) { return c.sender.settingsMenu(), nil })
}

func (s *TelegramSender) settingsMenu() telegramCard {
	w, status := s.writer(), s.settings.Status()
	morning := w.morningOff
	if status.Morning != "" {
		clock := status.Morning
		if noteTimeZone() == nil {
			clock += " UTC"
		}
		morning = fmt.Sprintf(w.morningLine, clock)
	}
	card := telegramCard{text: strings.Join([]string{w.settingsTitle, w.languageLine, morning}, "\n"), silent: true}
	if !status.Editable {
		card.text = strings.Join([]string{w.settingsTitle, w.languageLine, w.languageFixed}, "\n")
		return card
	}
	var languages, times []telegramButton
	for _, language := range botLanguages {
		button := telegramButton{Text: language.Name, CallbackData: telegramCommandLanguage + ":" + language.Code}
		if language.Code == status.Language {
			button.Text = "✓ " + button.Text
		}
		languages = append(languages, button)
	}
	for _, clock := range morningTimes {
		button := telegramButton{Text: clock, CallbackData: telegramCommandMorning + ":" + clock}
		if clock == status.Morning {
			button.Text = "✓ " + button.Text
		}
		times = append(times, button)
	}
	last := []telegramButton{{Text: w.preview, CallbackData: telegramCommandMorning + ":now"}}
	if status.Morning != "" {
		last = append(last, telegramButton{Text: w.off, CallbackData: telegramCommandMorning + ":off"})
	}
	card.rows = [][]telegramButton{languages, times, last}
	return card
}
