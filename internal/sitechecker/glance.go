package sitechecker

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// glanceMood is the colour of the icon by the clock.
type glanceMood int

const (
	glanceQuiet glanceMood = iota // nothing is being checked
	glanceGood
	glanceDown
)

// sitesGlance tells how all the sites are in one line.
type sitesGlance struct {
	mood glanceMood
	text string
	down map[string]downSite
	up   map[string]bool
}

type downSite struct {
	name, reason string
	since        time.Time
}

// Glance looks at the sites without their history, so it is cheap to repeat.
func (s *MonitorService) Glance(ctx context.Context) (sitesGlance, error) {
	repo, err := s.overviewRepository()
	if err != nil {
		return sitesGlance{}, err
	}
	now := time.Now().UTC()
	var items []MonitorOverview
	for {
		page, total, err := repo.Overview(ctx, now, 0, len(items), telegramStatusPage)
		if err != nil {
			return sitesGlance{}, err
		}
		if items = append(items, page...); len(page) == 0 || len(items) >= total {
			break
		}
	}
	return glanceAt(items, max(1, s.alertPolicy.Load().FailureThreshold), s.Offline(), now), nil
}

func glanceAt(items []MonitorOverview, failureThreshold int, offline bool, now time.Time) sitesGlance {
	glance := sitesGlance{down: map[string]downSite{}, up: map[string]bool{}}
	active, unknown, failing := 0, 0, []string{}
	for _, item := range items {
		name := shortSiteName(item.Monitor.URL)
		switch statusOfSite(item, failureThreshold, now) {
		case sitePaused:
			continue
		case siteDown:
			glance.down[item.Monitor.ID] = downSite{name: name, reason: botLanguages[0].failureOf(item), since: item.OpenIncident.FirstFailureAt}
		case siteFailing:
			failing = append(failing, name)
		case siteUnknown:
			unknown++
		case siteUp:
			glance.up[item.Monitor.ID] = true
		}
		active++
	}
	switch {
	case len(items) == 0:
		glance.text = "No sites yet"
	case active == 0:
		glance.text = "All checks are paused"
	case offline:
		glance.text = "This computer is offline, so nothing is checked"
	case len(glance.down) == 1:
		glance.mood, glance.text = glanceDown, oneOf(glance.down).name+" is down"
	case len(glance.down) > 1:
		glance.mood, glance.text = glanceDown, fmt.Sprintf("%d of %d sites are down", len(glance.down), active)
	case len(failing) == 1:
		glance.mood, glance.text = glanceGood, failing[0]+" missed a check"
	case len(failing) > 1:
		glance.mood, glance.text = glanceGood, fmt.Sprintf("%d sites missed a check", len(failing))
	case unknown > 0:
		// Right after a computer wakes up, the next checks end this soon.
		glance.text = "Waiting for fresh checks of " + countOf(unknown, "site")
	case len(glance.up) == 0:
		glance.mood, glance.text = glanceGood, "Checking "+countOf(active, "site")
	case active == 1:
		glance.mood, glance.text = glanceGood, "Your site is up"
	default:
		glance.mood, glance.text = glanceGood, fmt.Sprintf("All %d sites are up", len(glance.up))
	}
	return glance
}

// newsSince is what a person has to hear about the change from one look to the
// next. An empty title means that there is nothing to say.
func (g sitesGlance) newsSince(before sitesGlance, now time.Time) (title, text string) {
	fell, rose := map[string]downSite{}, map[string]downSite{}
	for id, site := range g.down {
		if _, known := before.down[id]; !known {
			fell[id] = site
		}
	}
	for id, site := range before.down {
		if g.up[id] { // and not paused or deleted
			rose[id] = site
		}
	}
	switch {
	case len(fell) == 1:
		site := oneOf(fell)
		return site.name + " is down", site.reason + ". Click to see what usually helps."
	case len(fell) > 1:
		return countOf(len(fell), "site") + " are down", namesOf(fell)
	case len(rose) == 1:
		site := oneOf(rose)
		return site.name + " is back up", "It was down for " + spokenDuration(now.Sub(site.since)) + "."
	case len(rose) > 1:
		return countOf(len(rose), "site") + " are back up", namesOf(rose)
	}
	return "", ""
}

func oneOf(sites map[string]downSite) downSite {
	for _, site := range sites {
		return site
	}
	return downSite{}
}

func namesOf(sites map[string]downSite) string {
	const shown = 4
	names := slices.SortedFunc(maps.Values(sites), func(a, b downSite) int { return cmp.Compare(a.name, b.name) })
	var list []string
	for _, site := range names[:min(shown, len(names))] {
		list = append(list, site.name)
	}
	if more := len(names) - shown; more > 0 {
		list = append(list, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(list, "\n")
}
