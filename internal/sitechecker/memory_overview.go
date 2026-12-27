package sitechecker

import (
	"context"
	"slices"
	"time"
)

func (r *InMemoryMonitorRepository) Overview(_ context.Context, since time.Time, recentChecks, offset, limit int) ([]MonitorOverview, int, error) {
	items, total := r.store.Overview(since, recentChecks, offset, limit)
	return items, total, nil
}

func (r *InMemoryMonitorRepository) MonitorIncidents(_ context.Context, id string, offset, limit int) ([]Incident, int, error) {
	return r.store.MonitorIncidents(id, offset, limit)
}

func (r *InMemoryMonitorRepository) Report(_ context.Context, query ReportQuery) ([]MonitorReport, error) {
	return r.store.Report(query), nil
}

func (s *MonitorStore) Overview(since time.Time, recentChecks, offset, limit int) ([]MonitorOverview, int) {
	monitors, total := s.List(offset, limit)

	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]MonitorOverview, 0, len(monitors))
	for _, monitor := range monitors {
		records := s.checks[monitor.ID]
		item := MonitorOverview{
			Monitor:      monitor,
			Stats:        periodStatsFromRecords(records, since, time.Time{}),
			RecentChecks: checkPoints(records[max(0, len(records)-recentChecks):]),
		}
		if incidentID, exists := s.openIncidentByMonitor[monitor.ID]; exists {
			incident := s.incidents[incidentID]
			item.OpenIncident = &incident
		}
		items = append(items, item)
	}
	return items, total
}

func (s *MonitorStore) MonitorIncidents(id string, offset, limit int) ([]Incident, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, exists := s.byID[id]; !exists {
		return nil, 0, ErrMonitorNotFound
	}
	incidents := s.incidentsLocked(id, func(Incident) bool { return true })
	total := len(incidents)
	if offset > total {
		return []Incident{}, total, nil
	}
	return incidents[offset:min(offset+limit, total)], total, nil
}

func (s *MonitorStore) Report(query ReportQuery) []MonitorReport {
	monitors, _ := s.List(0, maxReportMonitors)

	s.mu.RLock()
	defer s.mu.RUnlock()
	reports := make([]MonitorReport, 0, len(monitors))
	for _, monitor := range monitors {
		if len(query.MonitorIDs) > 0 && !slices.Contains(query.MonitorIDs, monitor.ID) {
			continue
		}
		records := s.checks[monitor.ID]
		report := MonitorReport{
			Monitor: monitor,
			Stats:   periodStatsFromRecords(records, query.From, query.To),
			Buckets: bucketStatsFromRecords(records, query),
			Incidents: s.incidentsLocked(monitor.ID, func(incident Incident) bool {
				return incident.FirstFailureAt.Before(query.To) &&
					(incident.ResolvedAt.IsZero() || !incident.ResolvedAt.Before(query.From))
			}),
		}
		reports = append(reports, report)
	}
	return reports
}

func (s *MonitorStore) incidentsLocked(monitorID string, include func(Incident) bool) []Incident {
	incidents := []Incident{}
	for _, incident := range s.incidents {
		if incident.MonitorID == monitorID && include(incident) {
			incidents = append(incidents, incident)
		}
	}
	slices.SortFunc(incidents, func(a, b Incident) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return compareString(b.ID, a.ID)
	})
	return incidents
}

type statsSum struct {
	total, failed int
	latency       int64
}

func (s *statsSum) add(record CheckRecord) {
	s.total++
	if record.Success {
		s.latency += record.LatencyMS
	} else {
		s.failed++
	}
}

func (s *statsSum) stats() PeriodStats {
	average := 0.0
	if succeeded := s.total - s.failed; succeeded > 0 {
		average = float64(s.latency) / float64(succeeded)
	}
	return newPeriodStats(s.total, s.failed, average)
}

// periodStatsFromRecords covers [from, to). A zero to leaves the end open.
func periodStatsFromRecords(records []CheckRecord, from, to time.Time) PeriodStats {
	var sum statsSum
	for _, record := range records {
		if !record.CheckedAt.Before(from) && (to.IsZero() || record.CheckedAt.Before(to)) {
			sum.add(record)
		}
	}
	return sum.stats()
}

// bucketStatsFromRecords reads the history once, because the panel asks for a
// new picture of the day every minute.
func bucketStatsFromRecords(records []CheckRecord, query ReportQuery) []PeriodStats {
	width := query.To.Sub(query.From) / time.Duration(query.Buckets)
	sums := make([]statsSum, query.Buckets)
	for _, record := range records {
		if record.CheckedAt.Before(query.From) || !record.CheckedAt.Before(query.To) {
			continue
		}
		index := query.Buckets - 1
		if width > 0 {
			index = min(index, int(record.CheckedAt.Sub(query.From)/width))
		}
		sums[index].add(record)
	}
	buckets := make([]PeriodStats, query.Buckets)
	for index := range sums {
		buckets[index] = sums[index].stats()
	}
	return buckets
}

func checkPoints(records []CheckRecord) []CheckPoint {
	points := make([]CheckPoint, 0, len(records))
	for _, record := range records {
		points = append(points, CheckPoint{
			CheckedAt:  record.CheckedAt,
			Success:    record.Success,
			StatusCode: record.StatusCode,
			LatencyMS:  record.LatencyMS,
		})
	}
	return points
}
