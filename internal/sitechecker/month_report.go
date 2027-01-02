package sitechecker

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// monthLayout names a month in files and addresses: 2026-12.
const monthLayout = "2006-01"

const (
	// A longer pause between two checks counts as time without monitoring, if
	// the site is not checked this rarely anyway.
	shortestCheckGap = 5 * time.Minute
	usualCheckGap    = time.Hour
	// The report shows no more outages than fit on its page.
	reportedOutages = 10
	// The history of the checks goes back no further. After that the monthly
	// reports tell the story.
	longestFirstPeriod = (journalDays - 1) * 24 * time.Hour
)

// SiteMonth is everything that a monthly report says about one site. It stays
// after the checks themselves are gone.
type SiteMonth struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	Language string `json:"language,omitempty"`
	// FirstDay is the midnight when Days begin. Without it they begin on the
	// first of the month.
	FirstDay time.Time `json:"first_day,omitzero"`
	// ClientID is the client that the site had when the month was over. It counts
	// for a site that is no longer on the list.
	ClientID string `json:"client_id,omitempty"`
	// From and To are the ends of the time that the report covers.
	From            time.Time `json:"from"`
	To              time.Time `json:"to"`
	IntervalSeconds int       `json:"interval_seconds"`
	Checks          int       `json:"checks"`
	Failed          int       `json:"failed"`
	AverageMS       float64   `json:"average_ms"`
	SlowestMS       int64     `json:"slowest_ms"`
	// Covered is the part of the time when somebody checked the site, 0 to 1.
	Covered float64      `json:"covered"`
	Days    []MonthDay   `json:"days"`
	Outages []SiteOutage `json:"outages"`
	// SentAt is empty until the report is in Telegram.
	SentAt time.Time `json:"sent_at,omitzero"`
}

// MonthDay is one day of a site, from midnight to midnight.
type MonthDay struct {
	Checks    int     `json:"checks"`
	Failed    int     `json:"failed"`
	AverageMS float64 `json:"average_ms"`
}

// SiteOutage is a time when the site was down for visitors.
type SiteOutage struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Open means that the outage was not over when the month was.
	Open   bool   `json:"open,omitempty"`
	Reason string `json:"reason"`
	Status int    `json:"status,omitempty"`
	// WaitSeconds is how long the check waited for an answer.
	WaitSeconds int `json:"wait_seconds,omitempty"`
}

func (o SiteOutage) span() time.Duration { return o.To.Sub(o.From) }

func (m SiteMonth) firstDay(zone *time.Location) time.Time {
	if !m.FirstDay.IsZero() {
		return m.FirstDay.In(zone)
	}
	from := m.From.In(zone)
	return time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, zone)
}

func (m SiteMonth) stats() PeriodStats {
	return newPeriodStats(m.Checks, m.Failed, m.AverageMS)
}

func (m SiteMonth) downtime() time.Duration {
	total := time.Duration(0)
	for _, outage := range m.Outages {
		total += outage.span()
	}
	return total
}

func (m SiteMonth) longestOutage() SiteOutage {
	return slices.MaxFunc(m.Outages, func(a, b SiteOutage) int { return cmp.Compare(a.span(), b.span()) })
}

// monthBounds are the first moments of the month and of the next one.
func monthBounds(month string, zone *time.Location) (from, to time.Time, err error) {
	from, err = time.ParseInLocation(monthLayout, month, zone)
	return from, from.AddDate(0, 1, 0), err
}

// Month counts what the reports of a month say. A site without a single check
// in it is left out. The present month ends now.
func (s *MonitorStore) Month(month string, zone *time.Location, threshold int, now time.Time) ([]SiteMonth, error) {
	from, to, err := monthBounds(month, zone)
	if err != nil {
		return nil, err
	}
	return s.period(from, to, nil, threshold, now), nil
}

// FirstDays counts the same from the first day with some sites until now. They
// must have come at most longestFirstPeriod ago, or there is nothing.
func (s *MonitorStore) FirstDays(ids []string, zone *time.Location, threshold int, now time.Time) []SiteMonth {
	began := now
	for _, id := range ids {
		if monitor, err := s.Get(id); err == nil && monitor.Signal == nil && monitor.CreatedAt.Before(began) {
			began = monitor.CreatedAt
		}
	}
	if !began.Before(now) || now.Sub(began) > longestFirstPeriod {
		return []SiteMonth{}
	}
	began, now = began.In(zone), now.In(zone)
	from := time.Date(began.Year(), began.Month(), began.Day(), 0, 0, 0, 0, zone)
	to := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, zone)
	sites := s.period(from, to, ids, threshold, now)
	for index := range sites {
		sites[index].FirstDay = from
	}
	return sites
}

// ids names the sites in the order of a list. Programs that send signals are
// not among them.
func (s *MonitorStore) ids() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := []string{}
	for id, monitor := range s.byID {
		if monitor.Signal == nil {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return compareString(siteName(s.byID[a].URL)+a, siteName(s.byID[b].URL)+b) })
	return ids
}

// period counts whole days from one midnight to another. It looks at the named
// sites, or at all of them.
func (s *MonitorStore) period(from, to time.Time, ids []string, threshold int, now time.Time) []SiteMonth {
	zone := from.Location()
	// Days of 23 and 25 hours begin at midnight too.
	var days []time.Time
	for day := from; day.Before(to); day = time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, zone) {
		days = append(days, day)
	}
	if now.Before(to) {
		to = now
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sites := []SiteMonth{}
	for id, monitor := range s.byID {
		if ids != nil && !slices.Contains(ids, id) {
			continue
		}
		site := SiteMonth{
			ID: id, URL: monitor.URL, Language: monitor.ClientLanguage, From: from, To: to,
			IntervalSeconds: monitor.IntervalSeconds, Days: make([]MonthDay, len(days)), Outages: []SiteOutage{},
		}
		if monitor.CreatedAt.After(from) {
			site.From = monitor.CreatedAt
		}
		if !site.count(s.checks[id], days) {
			continue
		}
		for _, incident := range s.incidentsLocked(id, func(incident Incident) bool {
			return incident.FailureCount >= threshold && incident.FirstFailureAt.Before(to) &&
				(incident.ResolvedAt.IsZero() || incident.ResolvedAt.After(from))
		}) {
			outage := outageOf(incident, monitor.TimeoutSeconds)
			if outage.From.Before(from) {
				outage.From = from
			}
			if outage.Open = outage.To.IsZero() || outage.To.After(to); outage.Open {
				outage.To = to
			}
			site.Outages = append(site.Outages, outage)
		}
		slices.SortFunc(site.Outages, func(a, b SiteOutage) int { return a.From.Compare(b.From) })
		sites = append(sites, site)
	}
	sites = withoutSignals(sites)
	slices.SortFunc(sites, func(a, b SiteMonth) int { return compareString(siteName(a.URL)+a.ID, siteName(b.URL)+b.ID) })
	return sites
}

// count goes through the checks from the oldest to the newest. It returns
// false if none of them belongs to the month.
func (m *SiteMonth) count(records []CheckRecord, days []time.Time) bool {
	var total statsSum
	sums := make([]statsSum, len(days))
	var moments []time.Time
	day := 0
	for _, record := range records {
		if record.CheckedAt.Before(days[0]) || !record.CheckedAt.Before(m.To) {
			continue
		}
		for day+1 < len(days) && !record.CheckedAt.Before(days[day+1]) {
			day++
		}
		total.add(record)
		sums[day].add(record)
		if record.Success {
			m.SlowestMS = max(m.SlowestMS, record.LatencyMS)
		}
		moments = append(moments, record.CheckedAt)
	}
	if len(moments) == 0 {
		return false
	}
	if moments[0].Before(m.From) {
		m.From = moments[0]
	}
	stats := total.stats()
	m.Checks, m.Failed, m.AverageMS = stats.ChecksTotal, stats.FailedChecks, stats.AverageLatencyMS
	for index, sum := range sums {
		stats := sum.stats()
		m.Days[index] = MonthDay{Checks: stats.ChecksTotal, Failed: stats.FailedChecks, AverageMS: stats.AverageLatencyMS}
	}
	m.Covered = coveredPart(moments, m.From, m.To, time.Duration(m.IntervalSeconds)*time.Second)
	return true
}

// coveredPart finds the time when nobody looked at a site: it was paused, or
// the program did not run.
func coveredPart(moments []time.Time, from, to time.Time, interval time.Duration) float64 {
	whole := to.Sub(from)
	if whole <= 0 {
		return 1
	}
	gaps := make([]time.Duration, 0, len(moments)+1)
	previous := from
	for _, moment := range append(slices.Clone(moments), to) {
		gaps = append(gaps, moment.Sub(previous))
		previous = moment
	}
	missed := time.Duration(0)
	for index, gap := range gaps {
		// A site that was checked every hour before, and is checked every minute
		// now, has long pauses side by side. A hole stands alone.
		usual := gap
		if index > 0 {
			usual = min(usual, gaps[index-1])
		}
		if index+1 < len(gaps) {
			usual = min(usual, gaps[index+1])
		}
		usual = max(min(usual, usualCheckGap), interval)
		if gap > max(shortestCheckGap, 3*usual) {
			missed += gap - usual
		}
	}
	return max(0, 1-float64(missed)/float64(whole))
}

var unexpectedStatus = regexp.MustCompile(`(?i)unexpected status(?: code)? (\d{3})`)

// outageOf keeps the kind of the reason, so that a report can name it in the
// language of the client.
func outageOf(incident Incident, waitSeconds int) SiteOutage {
	outage := SiteOutage{From: incident.FirstFailureAt, To: incident.ResolvedAt, Reason: failureReason(incident.LastError, 0)}
	if found := unexpectedStatus.FindStringSubmatch(incident.LastError); found != nil {
		outage.Reason = reasonStatus
		outage.Status, _ = strconv.Atoi(found[1])
	}
	if outage.Reason == reasonNoAnswer {
		outage.WaitSeconds = waitSeconds
	}
	return outage
}
