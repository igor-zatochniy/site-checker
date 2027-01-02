package sitechecker

import (
	"testing"
	"time"
)

func TestGlance(t *testing.T) {
	now := time.Date(2026, time.December, 27, 12, 0, 0, 0, time.UTC)
	site := func(name string, change func(*MonitorOverview)) MonitorOverview {
		item := MonitorOverview{Monitor: Monitor{ID: name, URL: "https://" + name + "/", Enabled: true, IntervalSeconds: 60, TimeoutSeconds: 5, LastCheckedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute), LastStatusCode: 200}}
		if change != nil {
			change(&item)
		}
		return item
	}
	failed := func(times int) func(*MonitorOverview) {
		return func(item *MonitorOverview) {
			item.Monitor.LastError, item.Monitor.LastStatusCode = "unexpected status 503", 503
			item.OpenIncident = &Incident{FailureCount: times, FirstFailureAt: now.Add(-12 * time.Minute)}
		}
	}
	paused := func(item *MonitorOverview) { item.Monitor.Enabled = false }
	fresh := func(item *MonitorOverview) { item.Monitor.LastCheckedAt = time.Time{} }
	stale := func(item *MonitorOverview) {
		item.Monitor.LastCheckedAt, item.Monitor.UpdatedAt = now.Add(-time.Hour), now.Add(-time.Hour)
	}

	for name, test := range map[string]struct {
		items   []MonitorOverview
		offline bool
		mood    glanceMood
		text    string
	}{
		"nothing yet":  {nil, false, glanceQuiet, "No sites yet"},
		"paused":       {[]MonitorOverview{site("a.example", paused)}, false, glanceQuiet, "All checks are paused"},
		"offline":      {[]MonitorOverview{site("a.example", failed(5))}, true, glanceQuiet, "This computer is offline, so nothing is checked"},
		"fresh":        {[]MonitorOverview{site("a.example", fresh), site("b.example", fresh)}, false, glanceGood, "Checking 2 sites"},
		"one up":       {[]MonitorOverview{site("a.example", nil), site("b.example", paused)}, false, glanceGood, "Your site is up"},
		"all up":       {[]MonitorOverview{site("a.example", nil), site("b.example", nil)}, false, glanceGood, "All 2 sites are up"},
		"a long sleep": {[]MonitorOverview{site("a.example", stale), site("b.example", nil)}, false, glanceQuiet, "Waiting for fresh checks of 1 site"},
		"a glitch":     {[]MonitorOverview{site("a.example", failed(2)), site("b.example", nil)}, false, glanceGood, "a.example missed a check"},
		"one down":     {[]MonitorOverview{site("a.example", failed(3)), site("b.example", failed(1))}, false, glanceDown, "a.example is down"},
		"several down": {[]MonitorOverview{site("a.example", failed(3)), site("b.example", failed(9)), site("c.example", nil), site("d.example", paused)}, false, glanceDown, "2 of 3 sites are down"},
	} {
		if got := glanceAt(test.items, 3, test.offline, now); got.mood != test.mood || got.text != test.text {
			t.Errorf("%s: mood = %d, text = %q, want %q", name, got.mood, got.text, test.text)
		}
	}

	up := glanceAt([]MonitorOverview{site("a.example", nil), site("b.example", nil)}, 3, false, now)
	oneDown := glanceAt([]MonitorOverview{site("a.example", failed(3)), site("b.example", nil)}, 3, false, now)
	bothDown := glanceAt([]MonitorOverview{site("a.example", failed(4)), site("b.example", failed(3))}, 3, false, now)
	switchedOff := glanceAt([]MonitorOverview{site("a.example", paused), site("b.example", nil)}, 3, false, now)
	for name, test := range map[string]struct {
		before, after sitesGlance
		title, text   string
	}{
		"no change":  {oneDown, oneDown, "", ""},
		"one fell":   {up, oneDown, "a.example is down", "Status 503. Click to see what usually helps."},
		"both fell":  {up, bothDown, "2 sites are down", "a.example\nb.example"},
		"one more":   {oneDown, bothDown, "b.example is down", "Status 503. Click to see what usually helps."},
		"one rose":   {oneDown, up, "a.example is back up", "It was down for 12 minutes."},
		"both rose":  {bothDown, up, "2 sites are back up", "a.example\nb.example"},
		"was paused": {oneDown, switchedOff, "", ""},
	} {
		if title, text := test.after.newsSince(test.before, now); title != test.title || text != test.text {
			t.Errorf("%s: %q, %q", name, title, text)
		}
	}
}
