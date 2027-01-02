package sitechecker

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	telegramStatusPage = 500
	// A caption holds 1024 characters. The rest is for "and 12 more".
	telegramStatusLength = 900
	// An alert also says when the next reminder comes and what stops them.
	telegramAlertLength = 780
	telegramNameLength  = 48
)

type siteStatus int

const (
	siteDown siteStatus = iota
	siteFailing
	siteChecking
	siteUp
	sitePaused
	// The last result is too old to say how the site is now.
	siteUnknown
	// The site is up, but something about it needs attention. Only the list of
	// sites makes this difference.
	siteTroubled
)

// statusOfSite follows the rules of the panel, so that the bot and the panel
// never disagree.
func statusOfSite(item MonitorOverview, failureThreshold int, now time.Time) siteStatus {
	monitor, incident := item.Monitor, item.OpenIncident
	switch {
	case !monitor.Enabled:
		return sitePaused
	case incident != nil && incident.FailureCount >= failureThreshold:
		return siteDown
	case incident != nil:
		return siteFailing
	case missedRounds(monitor, monitor.UpdatedAt, now) && (monitor.Signal == nil || !monitor.LastCheckedAt.IsZero()):
		return siteUnknown
	case monitor.LastCheckedAt.IsZero() || monitor.LastError != "":
		return siteChecking
	case missedRounds(monitor, monitor.LastCheckedAt, now):
		return siteChecking
	default:
		return siteUp
	}
}

// missedRounds tells that two whole rounds of checks did not happen.
func missedRounds(monitor Monitor, last, now time.Time) bool {
	return now.Sub(last) > time.Duration(monitor.IntervalSeconds*2+monitor.TimeoutSeconds+90)*time.Second
}

// overviews reads all sites at once, however many there are.
func (s *MonitorService) overviews(ctx context.Context, now time.Time) ([]MonitorOverview, error) {
	repo, err := s.overviewRepository()
	if err != nil {
		return nil, err
	}
	var items []MonitorOverview
	for {
		page, total, err := repo.Overview(ctx, now.Add(-overviewWindow), overviewRecentChecks, len(items), telegramStatusPage)
		if err != nil {
			return nil, err
		}
		if items = append(items, page...); len(page) == 0 || len(items) >= total {
			return items, nil
		}
	}
}

// failuresOfOutage is how many failed checks in a row make an outage.
func (s *MonitorService) failuresOfOutage() int { return max(1, s.alertPolicy.Load().FailureThreshold) }

func (s *TelegramSender) statusCard(ctx context.Context) (telegramCard, error) {
	now := time.Now().UTC()
	items, err := s.monitors.overviews(ctx, now)
	if err != nil {
		return telegramCard{}, err
	}
	writer := s.writer()
	card := writer.statusCard(items, s.monitors.failuresOfOutage(), now)
	if len(items) > 0 {
		card.buttons = append(card.buttons, telegramButton{Text: writer.manage, CallbackData: telegramCommandSites})
	}
	if s.panelURL != "" {
		card.addLink(writer.panel, s.panelURL)
	}
	if len(card.buttons) > 0 {
		card.buttons[0].Style = telegramStyleMain
	}
	return card, nil
}

// statusCard answers "how are my sites?" with the worst news first.
func (w telegramWriter) statusCard(items []MonitorOverview, failureThreshold int, now time.Time) telegramCard {
	bySite := make(map[siteStatus][]MonitorOverview)
	var checks []CheckPoint
	made, failed, stopped := 0, 0, true
	var lastCheck time.Time
	for _, item := range items {
		status := statusOfSite(item, failureThreshold, now)
		bySite[status] = append(bySite[status], item)
		if status == sitePaused {
			continue
		}
		made, failed = made+item.Stats.ChecksTotal, failed+item.Stats.FailedChecks
		checks = append(checks, item.RecentChecks...)
		stopped = stopped && missedRounds(item.Monitor, item.Monitor.UpdatedAt, now)
		if item.Monitor.LastCheckedAt.After(lastCheck) {
			lastCheck = item.Monitor.LastCheckedAt
		}
	}
	slices.SortStableFunc(checks, func(a, b CheckPoint) int { return a.CheckedAt.Compare(b.CheckedAt) })

	down, failing, unknown, paused := bySite[siteDown], bySite[siteFailing], bySite[siteUnknown], bySite[sitePaused]
	active := len(items) - len(paused)
	watched := active - len(bySite[siteChecking])
	name := func(sites []MonitorOverview) string { return html.EscapeString(shortSiteName(sites[0].Monitor.URL)) }
	card := telegramCard{checks: checks, language: w.Code}
	switch {
	case len(items) == 0:
		return telegramCard{text: w.noSites}
	case active == 0:
		return telegramCard{text: w.allPaused}
	case stopped:
		card = telegramCard{text: w.stopped}
		if !lastCheck.IsZero() {
			card.text = fmt.Sprintf(w.stoppedSince, w.time(lastCheck, now))
		}
		return card
	case len(down) == 1:
		incident := down[0].OpenIncident
		card.banner = telegramBannerDown
		card.text = fmt.Sprintf(w.down, name(down)) + "\n" + w.downSoFar(incident.FirstFailureAt, now) + w.whySince(down[0].Monitor.URL, w.failureOf(down[0]), w.time(incident.FirstFailureAt, now), incident.FailureCount)
		if who := w.whoTook(*incident, now); who != "" {
			card.text += "\n" + who
		}
		if owner := w.ownerOf(down[0].Monitor.ID, down[0].Monitor.URL); owner != "" {
			card.text += "\n" + fmt.Sprintf(w.ownedBy, owner)
		}
	case len(down) > 1:
		card.banner, card.count = telegramBannerDown, len(down)
		card.text = w.someDown(len(down), active)
	case len(failing) > 0:
		card.banner = telegramBannerFailing
		card.text = w.missedMany(len(failing))
		if len(failing) == 1 {
			card.text = fmt.Sprintf(w.missed, name(failing), w.missedChecks(failing[0].OpenIncident.FailureCount))
		}
		card.text += "\n" + fmt.Sprintf(w.glitch, w.count(failureThreshold, w.failures))
	case len(unknown) > 0:
		card.text = w.unknownSites(len(unknown))
	case active == 1 && watched == 0 && isSignal(bySite[siteChecking][0].Monitor.URL):
		card.banner = telegramBannerConnected
		card.text = "<b>" + fmt.Sprintf(w.lineWaiting, name(bySite[siteChecking])) + "</b>"
	case watched == 0:
		card.banner = telegramBannerConnected
		card.text = fmt.Sprintf(w.checking, w.count(active, w.siteForms))
	case active == 1:
		site := bySite[siteUp][0]
		card.banner = telegramBannerAllUp
		card.text = fmt.Sprintf(w.up, name(bySite[siteUp])) + "\n"
		if signal := site.Monitor.Signal; signal != nil {
			card.text += fmt.Sprintf(w.lastSignal, w.time(signal.LastAt, now))
		} else {
			card.text += fmt.Sprintf(w.answeredIn, w.thousandths(site.Monitor.LastLatencyMS), w.checksRecap(made, failed))
		}
		if trouble := w.siteTrouble(site.Monitor, now); trouble != "" {
			card.text += "\n" + fmt.Sprintf(w.but, trouble)
		}
	default:
		card.banner, card.count = telegramBannerAllUp, watched
		card.text = w.allUp(watched) + "\n" + w.checksRecap(made, failed)
	}
	if len(items) == 1 {
		return card
	}
	// The first lines already say everything about a single broken site.
	rest := len(items)
	if len(down) == 1 {
		delete(bySite, siteDown)
		rest--
	} else if len(down) == 0 && len(failing) == 1 {
		delete(bySite, siteFailing)
		rest--
	}
	bySite[siteTroubled] = slices.DeleteFunc(slices.Clone(bySite[siteUp]), func(site MonitorOverview) bool { return w.siteTrouble(site.Monitor, now) == "" })
	bySite[siteUp] = slices.DeleteFunc(bySite[siteUp], func(site MonitorOverview) bool { return w.siteTrouble(site.Monitor, now) != "" })
	card.text = w.appendSiteLines(card.text, bySite, rest, now)
	return card
}

// appendSiteLines lists the sites, the broken ones first. Sites with trouble
// are always open to see, and the healthy ones unfold on a tap.
func (w telegramWriter) appendSiteLines(text string, bySite map[siteStatus][]MonitorOverview, total int, now time.Time) string {
	left := telegramStatusLength - telegramLength(text)
	listed := 0
	// add returns the lines that still fit.
	add := func(sites []MonitorOverview, line func(MonitorOverview) string) []string {
		var lines []string
		for _, site := range sites {
			text := line(site)
			if left -= telegramLength(text) + 1; left < 0 {
				break
			}
			lines = append(lines, text)
			listed++
		}
		return lines
	}
	gather := func(statuses ...siteStatus) (sites []MonitorOverview, line func(MonitorOverview) string) {
		of := make(map[string]siteStatus)
		for _, status := range statuses {
			slices.SortStableFunc(bySite[status], func(a, b MonitorOverview) int {
				return cmp.Compare(siteName(a.Monitor.URL), siteName(b.Monitor.URL))
			})
			for _, site := range bySite[status] {
				of[site.Monitor.ID], sites = status, append(sites, site)
			}
		}
		return sites, func(site MonitorOverview) string { return w.siteLine(site, of[site.Monitor.ID], now) }
	}
	if broken := add(gather(siteDown, siteFailing, siteUnknown, siteTroubled)); len(broken) > 0 {
		text += "\n\n" + strings.Join(broken, "\n")
	}
	sites, line := gather(siteChecking, siteUp, sitePaused)
	var others []string
	// The sites of a client with several of them stand together.
	for _, group := range w.byClient(sites) {
		title := ""
		if group.name != "" {
			title = "<b>" + group.name + "</b>"
			left -= telegramLength(title) + 1
		}
		if lines := add(group.sites, line); len(lines) > 0 {
			if title != "" {
				lines = append([]string{title}, lines...)
			}
			others = append(others, lines...)
		}
	}
	if len(others) > 0 {
		text += "\n\n<blockquote expandable>" + strings.Join(others, "\n") + "</blockquote>"
	}
	if more := total - listed; more > 0 {
		text += "\n" + fmt.Sprintf(w.more, more)
	}
	return text
}

type clientSites struct {
	name  string
	sites []MonitorOverview
}

// byClient puts clients with several sites first. The other sites follow in
// one group without a name, or under "Without a client" after the clients.
func (w telegramWriter) byClient(sites []MonitorOverview) []clientSites {
	owned := make(map[string][]MonitorOverview)
	for _, site := range sites {
		if owner := html.EscapeString(w.owner(site.Monitor.ID)); owner != "" {
			owned[owner] = append(owned[owner], site)
		}
	}
	var groups []clientSites
	for _, name := range slices.Sorted(maps.Keys(owned)) {
		if len(owned[name]) > 1 {
			groups = append(groups, clientSites{name: name, sites: owned[name]})
		}
	}
	rest := slices.DeleteFunc(slices.Clone(sites), func(site MonitorOverview) bool {
		return len(owned[html.EscapeString(w.owner(site.Monitor.ID))]) > 1
	})
	if len(rest) > 0 {
		group := clientSites{sites: rest}
		if len(groups) > 0 {
			group.name = w.otherSites
		}
		groups = append(groups, group)
	}
	return groups
}

func (w telegramWriter) siteLine(site MonitorOverview, status siteStatus, now time.Time) string {
	name := html.EscapeString(shortSiteName(site.Monitor.URL))
	if owner := w.ownerOf(site.Monitor.ID, site.Monitor.URL); owner != "" && status != siteUp && status != siteChecking && status != sitePaused {
		name += " (" + owner + ")"
	}
	switch status {
	case siteDown:
		line := fmt.Sprintf(w.lineDown, name, lowerFirst(w.failureOf(site)), w.time(site.OpenIncident.FirstFailureAt, now))
		if !site.OpenIncident.AcknowledgedAt.IsZero() {
			line = fmt.Sprintf(w.lineTaken, line, cmp.Or(html.EscapeString(site.OpenIncident.AcknowledgedBy), lowerFirst(w.somebody)))
		}
		return line
	case siteUnknown:
		if site.Monitor.LastCheckedAt.IsZero() {
			return fmt.Sprintf(w.lineNoChecks, name)
		}
		return fmt.Sprintf(w.lineUnknown, name, w.time(site.Monitor.LastCheckedAt, now))
	case siteFailing:
		return fmt.Sprintf(w.lineFailing, name, w.missedChecks(site.OpenIncident.FailureCount), lowerFirst(w.failureOf(site)))
	case siteChecking:
		if signal := site.Monitor.Signal; signal != nil && signal.LastAt.IsZero() {
			return fmt.Sprintf(w.lineWaiting, name)
		}
		return fmt.Sprintf(w.lineChecking, name)
	case sitePaused:
		if !site.Monitor.ResumeAt.IsZero() {
			return fmt.Sprintf(w.linePausedUntil, name, w.time(site.Monitor.ResumeAt, now))
		}
		return fmt.Sprintf(w.linePaused, name)
	case siteTroubled:
		return fmt.Sprintf("🟡 %s: %s", name, w.siteTrouble(site.Monitor, now))
	default:
		if signal := site.Monitor.Signal; signal != nil {
			return fmt.Sprintf(w.lineSignal, name, w.uptime(site.Stats), w.time(signal.LastAt, now))
		}
		return fmt.Sprintf(w.lineUp, name, w.uptime(site.Stats), w.thousandths(site.Monitor.LastLatencyMS))
	}
}

// whoTook names the person who takes care of an outage, and since when.
func (w telegramWriter) whoTook(incident Incident, now time.Time) string {
	if incident.AcknowledgedAt.IsZero() {
		return ""
	}
	return fmt.Sprintf(w.takenSince, html.EscapeString(cmp.Or(incident.AcknowledgedBy, w.somebody)), w.time(incident.AcknowledgedAt, now))
}

func (l *botLanguage) failureOf(site MonitorOverview) string {
	return l.reason(cmp.Or(site.Monitor.LastError, site.OpenIncident.LastError), site.Monitor.LastStatusCode)
}

func shortSiteName(rawURL string) string {
	name := []rune(siteName(rawURL))
	if len(name) <= telegramNameLength {
		return string(name)
	}
	return string(name[:telegramNameLength-1]) + "…"
}

func groupDigits(number int) string {
	digits := strconv.Itoa(number)
	for index := len(digits) - 3; index > 0; index -= 3 {
		digits = digits[:index] + "," + digits[index:]
	}
	return digits
}

// telegramLength counts as Telegram does: UTF-16 units of the visible text.
func telegramLength(text string) int {
	return len(utf16.Encode([]rune(html.UnescapeString(telegramTagPattern.ReplaceAllString(text, "")))))
}
