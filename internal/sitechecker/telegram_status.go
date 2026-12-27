package sitechecker

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"math"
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
	telegramNameLength   = 48
)

type siteStatus int

const (
	siteDown siteStatus = iota
	siteFailing
	siteChecking
	siteUp
	sitePaused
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
	case monitor.LastCheckedAt.IsZero() || monitor.LastError != "":
		return siteChecking
	case missedRounds(monitor, monitor.LastCheckedAt, now) && !missedRounds(monitor, monitor.UpdatedAt, now):
		return siteChecking
	default:
		return siteUp
	}
}

// missedRounds tells that two whole rounds of checks did not happen.
func missedRounds(monitor Monitor, last, now time.Time) bool {
	return now.Sub(last) > time.Duration(monitor.IntervalSeconds*2+monitor.TimeoutSeconds+90)*time.Second
}

func (s *TelegramSender) statusCard(ctx context.Context) (telegramCard, error) {
	repo, err := s.monitors.overviewRepository()
	if err != nil {
		return telegramCard{}, err
	}
	now := time.Now().UTC()
	var items []MonitorOverview
	for {
		page, total, err := repo.Overview(ctx, now.Add(-overviewWindow), overviewRecentChecks, len(items), telegramStatusPage)
		if err != nil {
			return telegramCard{}, err
		}
		if items = append(items, page...); len(page) == 0 || len(items) >= total {
			break
		}
	}
	card := telegramStatusCard(items, max(1, s.monitors.alertPolicy.Load().FailureThreshold), now)
	if s.panelURL != "" {
		card.addLink("Open the panel", s.panelURL)
	}
	if len(card.buttons) > 0 {
		card.buttons[0].Style = telegramStyleMain
	}
	return card, nil
}

// telegramStatusCard answers "how are my sites?" with the worst news first.
func telegramStatusCard(items []MonitorOverview, failureThreshold int, now time.Time) telegramCard {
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

	down, failing, paused := bySite[siteDown], bySite[siteFailing], bySite[sitePaused]
	active := len(items) - len(paused)
	watched := active - len(bySite[siteChecking])
	name := func(sites []MonitorOverview) string { return html.EscapeString(shortSiteName(sites[0].Monitor.URL)) }
	card := telegramCard{checks: checks}
	switch {
	case len(items) == 0:
		return telegramCard{text: "<b>There are no sites yet</b>\nAdd the first one in Site Checker, and it appears here."}
	case active == 0:
		return telegramCard{text: "⏸ <b>All checks are paused</b>\nNobody hears about an outage until you resume them."}
	case stopped:
		card = telegramCard{text: "⚠️ <b>The checks have stopped</b>\nNobody knows how the sites are now. Restart Site Checker."}
		if !lastCheck.IsZero() {
			card.text = fmt.Sprintf("⚠️ <b>The checks have stopped</b>\nNo results since %s, so nobody knows how the sites are now. Restart Site Checker.", telegramTime(lastCheck, now))
		}
		return card
	case len(down) == 1:
		incident := down[0].OpenIncident
		card.banner = telegramBannerDown
		card.text = fmt.Sprintf("🔴 <b>%s is down</b>\n%s since %s, %s.", name(down), siteFailure(down[0]), telegramTime(incident.FirstFailureAt, now), checksInARow(incident.FailureCount))
	case len(down) > 1:
		card.banner, card.count = telegramBannerDown, len(down)
		card.text = fmt.Sprintf("🔴 <b>%d of %d sites are down</b>", len(down), active)
	case len(failing) > 0:
		card.banner = telegramBannerFailing
		card.text = fmt.Sprintf("🟠 <b>%d sites missed a check</b>", len(failing))
		if len(failing) == 1 {
			card.text = fmt.Sprintf("🟠 <b>%s missed %s</b>", name(failing), missedChecks(failing[0].OpenIncident.FailureCount))
		}
		card.text += fmt.Sprintf("\nIt may be a short glitch. A site counts as down after %s in a row.", countOf(failureThreshold, "failure"))
	case watched == 0:
		card.banner = telegramBannerConnected
		card.text = fmt.Sprintf("🔵 <b>Checking %s</b>\nThe first results arrive in a few seconds.", countOf(active, "site"))
	case active == 1:
		site := bySite[siteUp][0]
		card.banner = telegramBannerAllUp
		card.text = fmt.Sprintf("🟢 <b>%s is up</b>\nIt answered in %s ms. %s", name(bySite[siteUp]), groupDigits(int(site.Monitor.LastLatencyMS)), checksRecap(made, failed))
		if trouble := siteTrouble(site.Monitor, now); trouble != "" {
			card.text += "\n🟡 But " + trouble + "."
		}
	default:
		card.banner, card.count = telegramBannerAllUp, watched
		card.text = fmt.Sprintf("🟢 <b>All %d sites are up</b>\n%s", watched, checksRecap(made, failed))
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
	bySite[siteTroubled] = slices.DeleteFunc(slices.Clone(bySite[siteUp]), func(site MonitorOverview) bool { return siteTrouble(site.Monitor, now) == "" })
	bySite[siteUp] = slices.DeleteFunc(bySite[siteUp], func(site MonitorOverview) bool { return siteTrouble(site.Monitor, now) != "" })
	card.text = appendSiteLines(card.text, bySite, rest, now)
	return card
}

// appendSiteLines lists the sites, the broken ones first. Sites with trouble
// are always open to see, and the healthy ones unfold on a tap.
func appendSiteLines(text string, bySite map[siteStatus][]MonitorOverview, total int, now time.Time) string {
	left := telegramStatusLength - telegramLength(text)
	listed := 0
	lines := func(statuses ...siteStatus) string {
		var list []string
		for _, status := range statuses {
			sites := bySite[status]
			slices.SortStableFunc(sites, func(a, b MonitorOverview) int {
				return cmp.Compare(siteName(a.Monitor.URL), siteName(b.Monitor.URL))
			})
			for _, site := range sites {
				line := siteLine(site, status, now)
				if left -= telegramLength(line) + 1; left < 0 {
					return strings.Join(list, "\n")
				}
				list = append(list, line)
				listed++
			}
		}
		return strings.Join(list, "\n")
	}
	if broken := lines(siteDown, siteFailing, siteTroubled); broken != "" {
		text += "\n\n" + broken
	}
	if others := lines(siteChecking, siteUp, sitePaused); others != "" {
		text += "\n\n<blockquote expandable>" + others + "</blockquote>"
	}
	if more := total - listed; more > 0 {
		text += fmt.Sprintf("\nand %d more", more)
	}
	return text
}

func siteLine(site MonitorOverview, status siteStatus, now time.Time) string {
	name := html.EscapeString(shortSiteName(site.Monitor.URL))
	switch status {
	case siteDown:
		return fmt.Sprintf("🔴 %s: %s since %s", name, lowerFirst(siteFailure(site)), telegramTime(site.OpenIncident.FirstFailureAt, now))
	case siteFailing:
		return fmt.Sprintf("🟠 %s: missed %s, %s", name, missedChecks(site.OpenIncident.FailureCount), lowerFirst(siteFailure(site)))
	case siteChecking:
		return fmt.Sprintf("🔵 %s: checking", name)
	case sitePaused:
		return fmt.Sprintf("⏸ %s: paused", name)
	case siteTroubled:
		return fmt.Sprintf("🟡 %s: %s", name, siteTrouble(site.Monitor, now))
	default:
		return fmt.Sprintf("🟢 %s: %s up, %s ms", name, uptimePercent(site.Stats), groupDigits(int(site.Monitor.LastLatencyMS)))
	}
}

func siteFailure(site MonitorOverview) string {
	return failureReason(cmp.Or(site.Monitor.LastError, site.OpenIncident.LastError), site.Monitor.LastStatusCode)
}

func missedChecks(count int) string {
	if count == 1 {
		return "a check"
	}
	return fmt.Sprintf("%d checks", count)
}

func checksRecap(made, failed int) string {
	result := "none failed"
	if failed > 0 {
		result = groupDigits(failed) + " failed"
	}
	unit := "checks"
	if made == 1 {
		unit = "check"
	}
	return fmt.Sprintf("%s %s in the last 7 days, %s.", groupDigits(made), unit, result)
}

// uptimePercent rounds down, so that 100% always means that not one check failed.
func uptimePercent(stats PeriodStats) string {
	if stats.FailedChecks == 0 {
		return "100%"
	}
	return fmt.Sprintf("%.2f%%", math.Floor(min(stats.UptimePercent, 99.99)*100)/100)
}

func shortSiteName(rawURL string) string {
	name := []rune(siteName(rawURL))
	if len(name) <= telegramNameLength {
		return string(name)
	}
	return string(name[:telegramNameLength-1]) + "…"
}

func lowerFirst(text string) string {
	return strings.ToLower(text[:1]) + text[1:]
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
