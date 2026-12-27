package sitechecker

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// watchSite looks for trouble that is not an outage. The usual check of a
// healthy site needs no query for it.
func watchSite(ctx context.Context, tx pgx.Tx, monitor Monitor, record CheckRecord, policy AlertPolicy, now time.Time) (Monitor, error) {
	var usualLatency int64
	changedPace := false
	if monitor.slowTurnPossible(record) {
		rows, err := tx.Query(ctx, `
			SELECT latency_ms, recorded_at
			FROM check_results
			WHERE monitor_id = $1 AND recorded_at > $2 AND success
			ORDER BY recorded_at
		`, monitor.ID, now.Add(-monitor.slowWindow()))
		if err != nil {
			return Monitor{}, err
		}
		checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CheckRecord, error) {
			check := CheckRecord{Success: true}
			return check, row.Scan(&check.LatencyMS, &check.CheckedAt)
		})
		if err != nil {
			return Monitor{}, err
		}
		usualLatency, changedPace = monitor.slowTurn(checks, now)
	}
	if changedPace {
		if _, err := tx.Exec(ctx, "UPDATE monitors SET slow_since = $2 WHERE id = $1", monitor.ID, nullableTime(monitor.SlowSince)); err != nil {
			return Monitor{}, err
		}
	}
	_, certificate := monitor.certificateTrouble(now)
	_, domain := monitor.domainTrouble(now)
	if !policy.Enabled || (!certificate && !domain && !changedPace && monitor.SlowSince.IsZero()) {
		return monitor, nil
	}

	var sent sentWarnings
	if err := tx.QueryRow(ctx, "SELECT sent_warnings FROM monitors WHERE id = $1", monitor.ID).Scan(&sent); err != nil {
		return Monitor{}, err
	}
	warnings := warnAboutSite(monitor, usualLatency, &sent, now)
	if len(warnings) == 0 {
		return monitor, nil
	}
	for _, warning := range warnings {
		if _, err := enqueueAlert(ctx, tx, policy, warning.Payload, warning.Key, now); err != nil {
			return Monitor{}, err
		}
	}
	_, err := tx.Exec(ctx, "UPDATE monitors SET sent_warnings = $2 WHERE id = $1", monitor.ID, sent)
	return monitor, err
}

func (r *PostgresMonitorRepository) ClaimDomainLookups(ctx context.Context, limit int, retry time.Duration) ([]Monitor, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	rows, err := r.pool.Query(ctx, `
		WITH due AS (
			SELECT id
			FROM monitors
			WHERE enabled AND domain_lookup_at <= clock_timestamp()
			ORDER BY domain_lookup_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		UPDATE monitors
		SET domain_lookup_at = clock_timestamp() + $2::interval
		WHERE id IN (SELECT id FROM due)
		RETURNING `+monitorColumns, limit, retry)
	if err != nil {
		return nil, err
	}
	return scanMonitors(rows)
}

func (r *PostgresMonitorRepository) StoreDomain(ctx context.Context, monitor Monitor, record DomainRecord, again time.Duration) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	_, err := r.pool.Exec(ctx, `
		UPDATE monitors
		SET domain = $3,
			domain_expires_at = $4,
			domain_checked_at = clock_timestamp(),
			domain_lookup_at = clock_timestamp() + $5::interval
		WHERE id = $1 AND url = $2
	`, monitor.ID, monitor.URL, record.Name, nullableTime(record.ExpiresAt), again)
	return err
}
