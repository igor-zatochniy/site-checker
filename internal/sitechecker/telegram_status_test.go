package sitechecker

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTelegramStatusCard(t *testing.T) {
	now := time.Date(2026, time.December, 26, 14, 0, 0, 0, time.UTC)
	site := func(address string, latency int64, change func(*MonitorOverview)) MonitorOverview {
		item := MonitorOverview{
			Monitor: Monitor{
				ID: address, URL: "https://" + address + "/", Enabled: true, IntervalSeconds: 60, TimeoutSeconds: 10,
				LastCheckedAt: now.Add(-30 * time.Second), UpdatedAt: now.Add(-30 * time.Second), LastLatencyMS: latency, LastStatusCode: 200,
			},
			Stats: newPeriodStats(1200, 0, float64(latency)),
		}
		if change != nil {
			change(&item)
		}
		return item
	}
	broken := func(failures int, reason string) func(*MonitorOverview) {
		return func(item *MonitorOverview) {
			item.Monitor.LastError, item.Monitor.LastStatusCode = reason, 0
			item.OpenIncident = &Incident{FailureCount: failures, FirstFailureAt: now.Add(-9 * time.Minute)}
			item.Stats = newPeriodStats(1200, failures, 100)
		}
	}
	paused := func(item *MonitorOverview) { item.Monitor.Enabled = false }
	fresh := func(item *MonitorOverview) {
		item.Monitor.LastCheckedAt, item.Stats = time.Time{}, PeriodStats{}
	}
	late := func(item *MonitorOverview) {
		item.Monitor.LastCheckedAt, item.Monitor.UpdatedAt = now.Add(-time.Hour), now.Add(-time.Hour)
	}
	never := func(item *MonitorOverview) { late(item); fresh(item) }
	taken := func(person string) func(*MonitorOverview) {
		return func(item *MonitorOverview) {
			broken(9, "unexpected status 503")(item)
			item.Monitor.LastStatusCode, item.OpenIncident.AcknowledgedAt, item.OpenIncident.AcknowledgedBy = 503, now.Add(-4*time.Minute), person
		}
	}
	domainEnds := func(item *MonitorOverview) { item.Monitor.DomainExpiresAt = now.Add(daysOf(12)) }
	certificateEnds := func(item *MonitorOverview) { item.Monitor.CertificateExpiresAt = now.Add(47 * time.Hour) }
	slow := func(item *MonitorOverview) { item.Monitor.SlowSince = now.Add(-9 * time.Minute) }
	const since = `<tg-time unix="1798293060" format="t">13:51 UTC</tg-time>`
	const minutesAgo = `<tg-time unix="1798293360" format="t">13:56 UTC</tg-time>`

	for name, test := range map[string]struct {
		items  []MonitorOverview
		banner telegramBanner
		want   string
	}{
		"no sites": {nil, "", "<b>There are no sites yet</b>\nAdd the first one in Site Checker, and it appears here."},
		"one site": {[]MonitorOverview{site("a.example", 1312, nil)}, telegramBannerAllUp,
			"🟢 <b>a.example is up</b>\nIt answered in 1,312 ms. 1,200 checks in the last 7 days, none failed."},
		"one site down": {[]MonitorOverview{site("a.example", 0, broken(9, "context deadline exceeded"))}, telegramBannerDown,
			"🔴 <b>a.example is down</b>\nDown for 9 minutes. No response since " + since + ", 9 checks in a row."},
		"somebody is on it": {[]MonitorOverview{site("a.example", 0, taken("Olena <3"))}, telegramBannerDown,
			"🔴 <b>a.example is down</b>\nDown for 9 minutes. Status 503 since " + since + ", 9 checks in a row.\nOlena &lt;3 is on it since " + minutesAgo + "."},
		"two of them taken": {[]MonitorOverview{site("a.example", 0, taken("Olena")), site("b.example", 0, taken("")), site("c.example", 0, broken(3, "timeout"))}, telegramBannerDown,
			"🔴 <b>3 of 3 sites are down</b>\n\n🔴 a.example: status 503 since " + since + ", Olena is on it\n🔴 b.example: status 503 since " + since + ", somebody is on it\n🔴 c.example: no response since " + since},
		"no fresh checks of one": {[]MonitorOverview{site("a.example", 90, late), site("b.example", 312, nil), site("new.example", 0, never)}, "",
			"⚪ <b>Status unknown: 2 sites</b>\n\n⚪ a.example: unknown, last checked at <tg-time unix=\"1798290000\" format=\"t\">13:00 UTC</tg-time>\n⚪ new.example: unknown, no checks yet" +
				"\n\n<blockquote expandable>🟢 b.example: 100% up, 312 ms</blockquote>"},
		"all up": {[]MonitorOverview{site("b.example", 90, nil), site("a.example", 312, nil), site("c.example", 0, paused), site("d.example", 0, fresh)}, telegramBannerAllUp,
			"🟢 <b>All 2 sites are up</b>\n2,400 checks in the last 7 days, none failed.\n\n" +
				"<blockquote expandable>🔵 d.example: checking\n🟢 a.example: 100% up, 312 ms\n🟢 b.example: 100% up, 90 ms\n⏸ c.example: paused</blockquote>"},
		"two down": {[]MonitorOverview{site("up.example", 312, nil), site("b.example", 0, broken(3, "no such host")), site("a.example", 0, broken(4, "timeout")), site("f.example", 0, broken(1, "EOF"))}, telegramBannerDown,
			"🔴 <b>2 of 4 sites are down</b>\n\n🔴 a.example: no response since " + since + "\n🔴 b.example: domain not found since " + since +
				"\n🟠 f.example: missed a check, connection dropped\n\n<blockquote expandable>🟢 up.example: 100% up, 312 ms</blockquote>"},
		"a glitch": {[]MonitorOverview{site("a.example", 0, broken(1, "timeout"))}, telegramBannerFailing,
			"🟠 <b>a.example missed a check</b>\nIt may be a short glitch. A site counts as down after 3 failures in a row."},
		"one of three down": {[]MonitorOverview{site("up.example", 312, nil), site("f.example", 0, broken(1, "EOF")), site("a.example", 0, broken(4, "timeout"))}, telegramBannerDown,
			"🔴 <b>a.example is down</b>\nDown for 9 minutes. No response since " + since + ", 4 checks in a row.\n\n🟠 f.example: missed a check, connection dropped" +
				"\n\n<blockquote expandable>🟢 up.example: 100% up, 312 ms</blockquote>"},
		"a glitch among two": {[]MonitorOverview{site("up.example", 312, nil), site("f.example", 0, broken(2, "EOF"))}, telegramBannerFailing,
			"🟠 <b>f.example missed 2 checks</b>\nIt may be a short glitch. A site counts as down after 3 failures in a row." +
				"\n\n<blockquote expandable>🟢 up.example: 100% up, 312 ms</blockquote>"},
		"trouble ahead": {[]MonitorOverview{site("up.example", 312, nil), site("d.example", 90, domainEnds), site("s.example", 4000, slow)}, telegramBannerAllUp,
			"🟢 <b>All 3 sites are up</b>\n3,600 checks in the last 7 days, none failed.\n\n🟡 d.example: the domain ends in 12 days\n🟡 s.example: slow since " + since +
				"\n\n<blockquote expandable>🟢 up.example: 100% up, 312 ms</blockquote>"},
		"one site with trouble": {[]MonitorOverview{site("a.example", 312, certificateEnds)}, telegramBannerAllUp,
			"🟢 <b>a.example is up</b>\nIt answered in 312 ms. 1,200 checks in the last 7 days, none failed.\n🟡 But the certificate ends in 47 hours."},
		"all paused":   {[]MonitorOverview{site("a.example", 0, paused)}, "", "⏸ <b>All checks are paused</b>\nNobody hears about an outage until you resume them."},
		"first checks": {[]MonitorOverview{site("a.example", 0, fresh)}, telegramBannerConnected, "🔵 <b>Checking 1 site</b>\nThe first results arrive in a few seconds."},
		"checks stopped": {[]MonitorOverview{site("a.example", 90, late), site("b.example", 0, paused)}, "",
			"⚠️ <b>The checks have stopped</b>\nNo results since <tg-time unix=\"1798290000\" format=\"t\">13:00 UTC</tg-time>, so nobody knows how the sites are now. Restart Site Checker."},
	} {
		card := writerIn("en", "", false).statusCard(test.items, 3, now)
		if card.text != test.want || card.banner != test.banner {
			t.Errorf("%s: banner %q\n got %q\nwant %q", name, card.banner, card.text, test.want)
		}
	}
}

func TestTelegramStatusFitsCaption(t *testing.T) {
	now := time.Now().UTC()
	var items []MonitorOverview
	for index := range 300 {
		item := MonitorOverview{Monitor: Monitor{
			URL: fmt.Sprintf("https://site-%03d.example/%s?a=1&b=<2>", index, strings.Repeat("довга-адреса/", 8)), Enabled: true, IntervalSeconds: 60, LastCheckedAt: now, UpdatedAt: now, LastLatencyMS: 120,
		}, RecentChecks: []CheckPoint{{Success: true, LatencyMS: 120}}, Stats: newPeriodStats(1000, 1, 120)}
		if index%30 == 0 {
			item.OpenIncident = &Incident{FailureCount: 5, FirstFailureAt: now}
		}
		items = append(items, item)
	}
	card := writerIn("en", "", false).statusCard(items, 3, now)
	if length := telegramLength(card.text); length > 1024 || length < 700 {
		t.Fatalf("the caption takes %d characters", length)
	}
	for _, want := range []string{"10 of 300 sites are down", "site-270.example", "…: "} {
		if !strings.Contains(card.text, want) {
			t.Errorf("text has no %q:\n%s", want, card.text)
		}
	}
	if strings.Count(card.text, "🔴") != 11 || !strings.Contains(card.text, " more") {
		t.Errorf("the broken sites must be listed before the others:\n%s", card.text)
	}
	if len(card.checks) != 300 {
		t.Errorf("checks = %d", len(card.checks))
	}
}

func TestUptimePercentNeverPromisesTooMuch(t *testing.T) {
	for want, stats := range map[string]PeriodStats{"100%": newPeriodStats(5, 0, 1), "99.99%": newPeriodStats(1_000_000, 1, 1), "66.66%": newPeriodStats(3, 1, 1)} {
		if got := botLanguages[0].uptime(stats); got != want {
			t.Errorf("uptime = %s, want %s", got, want)
		}
	}
}
