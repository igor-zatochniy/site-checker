package sitechecker

import (
	"context"
	"time"
)

func (r *PostgresMonitorRepository) Overview(ctx context.Context, since time.Time, recentChecks, offset, limit int) ([]MonitorOverview, int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	monitors, total, err := r.List(ctx, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	items := make([]MonitorOverview, len(monitors))
	ids := make([]string, len(monitors))
	position := make(map[string]int, len(monitors))
	for index, monitor := range monitors {
		items[index] = MonitorOverview{Monitor: monitor, RecentChecks: []CheckPoint{}}
		ids[index] = monitor.ID
		position[monitor.ID] = index
	}
	if len(ids) == 0 {
		return items, total, nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT monitor_id, count(*), count(*) FILTER (WHERE NOT success),
			COALESCE(avg(latency_ms) FILTER (WHERE success), 0)::float8
		FROM check_results
		WHERE monitor_id = ANY($1) AND recorded_at >= $2
		GROUP BY monitor_id
	`, ids, since)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id            string
			count, failed int
			latency       float64
		)
		if err := rows.Scan(&id, &count, &failed, &latency); err != nil {
			return nil, 0, err
		}
		items[position[id]].Stats = newPeriodStats(count, failed, latency)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	rows, err = r.pool.Query(ctx, `
		SELECT recent.monitor_id, recent.checked_at, recent.success, recent.status_code, recent.latency_ms
		FROM unnest($1::text[]) AS page(id)
		CROSS JOIN LATERAL (
			SELECT id, monitor_id, recorded_at, checked_at, success, status_code, latency_ms
			FROM check_results
			WHERE monitor_id = page.id
			ORDER BY recorded_at DESC, id DESC
			LIMIT $2
		) AS recent
		ORDER BY recent.monitor_id, recent.recorded_at, recent.id
	`, ids, recentChecks)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id    string
			point CheckPoint
		)
		if err := rows.Scan(&id, &point.CheckedAt, &point.Success, &point.StatusCode, &point.LatencyMS); err != nil {
			return nil, 0, err
		}
		item := &items[position[id]]
		item.RecentChecks = append(item.RecentChecks, point)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	rows, err = r.pool.Query(ctx, `
		SELECT id, monitor_id, status, failure_count, first_failure_at, last_failure_at,
			resolved_at, last_error, last_alerted_at, alert_count, created_at, updated_at
		FROM incidents
		WHERE status = 'open' AND monitor_id = ANY($1)
	`, ids)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	incidents, err := scanIncidents(rows)
	if err != nil {
		return nil, 0, err
	}
	for index := range incidents {
		items[position[incidents[index].MonitorID]].OpenIncident = &incidents[index]
	}
	return items, total, nil
}

func (r *PostgresMonitorRepository) MonitorIncidents(ctx context.Context, id string, offset, limit int) ([]Incident, int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if _, err := r.Get(ctx, id); err != nil {
		return nil, 0, err
	}
	var total int
	if err := r.pool.QueryRow(ctx, "SELECT count(*) FROM incidents WHERE monitor_id = $1", id).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, monitor_id, status, failure_count, first_failure_at, last_failure_at,
			resolved_at, last_error, last_alerted_at, alert_count, created_at, updated_at
		FROM incidents
		WHERE monitor_id = $1
		ORDER BY created_at DESC, id DESC
		OFFSET $2 LIMIT $3
	`, id, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	incidents, err := scanIncidents(rows)
	return incidents, total, err
}

func (r *PostgresMonitorRepository) Report(ctx context.Context, query ReportQuery) ([]MonitorReport, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()

	// A nil slice becomes SQL NULL, which selects every monitor.
	rows, err := r.pool.Query(ctx, `
		SELECT id, url, interval_seconds, timeout_seconds, expected_status,
			status, enabled, next_check_at, created_at, updated_at,
			last_status_code, last_latency_ms, last_checked_at, last_error
		FROM monitors
		WHERE $1::text[] IS NULL OR id = ANY($1)
		ORDER BY created_at, id
		LIMIT $2
	`, query.MonitorIDs, maxReportMonitors)
	if err != nil {
		return nil, err
	}
	monitors, err := scanMonitors(rows)
	if err != nil {
		return nil, err
	}
	reports := make([]MonitorReport, len(monitors))
	ids := make([]string, len(monitors))
	position := make(map[string]int, len(monitors))
	for index, monitor := range monitors {
		reports[index] = MonitorReport{
			Monitor:   monitor,
			Buckets:   make([]PeriodStats, query.Buckets),
			Incidents: []Incident{},
		}
		ids[index] = monitor.ID
		position[monitor.ID] = index
	}
	if len(ids) == 0 {
		return reports, nil
	}

	rows, err = r.pool.Query(ctx, `
		SELECT monitor_id,
			LEAST(width_bucket(
				extract(epoch FROM recorded_at)::float8,
				extract(epoch FROM $2::timestamptz)::float8,
				extract(epoch FROM $3::timestamptz)::float8,
				$4::int
			), $4::int) - 1 AS bucket,
			count(*), count(*) FILTER (WHERE NOT success),
			COALESCE(avg(latency_ms) FILTER (WHERE success), 0)::float8
		FROM check_results
		WHERE monitor_id = ANY($1) AND recorded_at >= $2 AND recorded_at < $3
		GROUP BY monitor_id, bucket
	`, ids, query.From, query.To, query.Buckets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	latencyTotals := make([]float64, len(reports))
	for rows.Next() {
		var (
			id                    string
			bucket, count, failed int
			latency               float64
		)
		if err := rows.Scan(&id, &bucket, &count, &failed, &latency); err != nil {
			return nil, err
		}
		index := position[id]
		report := &reports[index]
		report.Buckets[bucket] = newPeriodStats(count, failed, latency)
		report.Stats.ChecksTotal += count
		report.Stats.FailedChecks += failed
		latencyTotals[index] += latency * float64(count-failed)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index := range reports {
		stats := reports[index].Stats
		average := 0.0
		if succeeded := stats.ChecksTotal - stats.FailedChecks; succeeded > 0 {
			average = latencyTotals[index] / float64(succeeded)
		}
		reports[index].Stats = newPeriodStats(stats.ChecksTotal, stats.FailedChecks, average)
	}

	rows, err = r.pool.Query(ctx, `
		SELECT id, monitor_id, status, failure_count, first_failure_at, last_failure_at,
			resolved_at, last_error, last_alerted_at, alert_count, created_at, updated_at
		FROM incidents
		WHERE monitor_id = ANY($1) AND first_failure_at < $3
			AND (resolved_at IS NULL OR resolved_at >= $2)
		ORDER BY created_at DESC, id DESC
	`, ids, query.From, query.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	incidents, err := scanIncidents(rows)
	if err != nil {
		return nil, err
	}
	for _, incident := range incidents {
		report := &reports[position[incident.MonitorID]]
		report.Incidents = append(report.Incidents, incident)
	}
	return reports, nil
}

// AlertTrouble counts alerts that wait for too long, and alerts given up
// within the last day unless a later one got through the same channel.
func (r *PostgresMonitorRepository) AlertTrouble(ctx context.Context, channels []string) (*AlertTrouble, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	var (
		trouble AlertTrouble
		since   *time.Time
	)
	err := r.pool.QueryRow(ctx, `
		SELECT count(*), min(created_at),
			COALESCE((array_agg(last_error ORDER BY updated_at DESC) FILTER (WHERE last_error <> ''))[1], '')
		FROM alert_outbox AS stuck
		WHERE channel = ANY($1)
			AND (
				(status IN ('pending', 'processing') AND created_at < now() - ($2::bigint * interval '1 microsecond'))
				OR (
					status = 'dead'
					AND updated_at >= now() - ($3::bigint * interval '1 microsecond')
					AND NOT EXISTS (
						SELECT 1
						FROM alert_outbox AS later
						WHERE later.channel = stuck.channel
							AND later.status = 'delivered'
							AND later.updated_at > stuck.updated_at
					)
				)
			)
	`, channels, alertStuckAfter.Microseconds(), alertTroubleWindow.Microseconds()).Scan(&trouble.Count, &since, &trouble.LastError)
	if err != nil || since == nil {
		return nil, err
	}
	trouble.Since = since.UTC()
	return &trouble, nil
}
