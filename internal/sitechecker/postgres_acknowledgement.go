package sitechecker

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (r *PostgresMonitorRepository) AcknowledgeIncident(ctx context.Context, id, person string) (Incident, error) {
	return r.changeOpenIncident(ctx, id, func(tx pgx.Tx, incident Incident, now time.Time) (Incident, error) {
		if !incident.AcknowledgedAt.IsZero() {
			if incident.AcknowledgedBy != "" || person == "" {
				return incident, nil
			}
			return scanIncident(tx.QueryRow(ctx, `
				UPDATE incidents
				SET acknowledged_by = $2, updated_at = $3::timestamptz
				WHERE id = $1
				RETURNING `+incidentColumns, id, person, now))
		}
		taken, err := acknowledgeIncidents(ctx, tx, []string{id}, person, now)
		if err != nil {
			return Incident{}, err
		}
		return taken[0], nil
	})
}

func (r *PostgresMonitorRepository) UnacknowledgeIncident(ctx context.Context, id string) (Incident, error) {
	return r.changeOpenIncident(ctx, id, func(tx pgx.Tx, _ Incident, now time.Time) (Incident, error) {
		return scanIncident(tx.QueryRow(ctx, `
			UPDATE incidents
			SET acknowledged_at = NULL, acknowledged_by = '', updated_at = $2::timestamptz
			WHERE id = $1
			RETURNING `+incidentColumns, id, now))
	})
}

// changeOpenIncident locks the incident, so that a check that arrives at the
// same moment sees either the old state or the new one.
func (r *PostgresMonitorRepository) changeOpenIncident(ctx context.Context, id string, change func(tx pgx.Tx, incident Incident, now time.Time) (Incident, error)) (Incident, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Incident{}, err
	}
	defer rollbackTransaction(ctx, tx)
	incident, err := scanIncident(tx.QueryRow(ctx, "SELECT "+incidentColumns+" FROM incidents WHERE id = $1 FOR UPDATE", id))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Incident{}, ErrIncidentNotFound
	case err != nil:
		return Incident{}, err
	case incident.Status != incidentStatusOpen:
		return Incident{}, ErrIncidentResolved
	}
	now, err := databaseTime(ctx, tx)
	if err != nil {
		return Incident{}, err
	}
	if incident, err = change(tx, incident, now); err != nil {
		return Incident{}, err
	}
	return incident, tx.Commit(ctx)
}

func (r *PostgresMonitorRepository) AcknowledgeOutages(ctx context.Context, before time.Time, person string) (taken, earlier []Incident, err error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer rollbackTransaction(ctx, tx)
	now, err := databaseTime(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `
		SELECT `+incidentColumns+`
		FROM incidents
		WHERE status = 'open' AND alert_count > 0 AND first_failure_at <= $1
		ORDER BY id
		FOR UPDATE
	`, before)
	if err != nil {
		return nil, nil, err
	}
	incidents, err := scanIncidents(rows)
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	var free []string
	for _, incident := range incidents {
		if incident.AcknowledgedAt.IsZero() {
			free = append(free, incident.ID)
		} else {
			earlier = append(earlier, incident)
		}
	}
	if len(free) > 0 {
		if taken, err = acknowledgeIncidents(ctx, tx, free, person, now); err != nil {
			return nil, nil, err
		}
	}
	return taken, earlier, tx.Commit(ctx)
}

// acknowledgeIncidents also drops reminders that nobody has tried to send yet.
func acknowledgeIncidents(ctx context.Context, tx pgx.Tx, ids []string, person string, now time.Time) ([]Incident, error) {
	if _, err := tx.Exec(ctx, `
		DELETE FROM alert_outbox
		WHERE incident_id = ANY($1)
			AND status = 'pending'
			AND attempt_count = 0
			AND event_type = 'incident.failure'
			AND (payload->>'alert_number')::int > 1
	`, ids); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		UPDATE incidents
		SET acknowledged_at = $2::timestamptz, acknowledged_by = $3, updated_at = $2::timestamptz
		WHERE id = ANY($1)
		RETURNING `+incidentColumns, ids, now, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIncidents(rows)
}

// alertsToHold reads what alertsToHold needs to know. Usually no message
// waits, and then one small query is enough.
func (r *PostgresMonitorRepository) alertsToHold(ctx context.Context, tx pgx.Tx, now time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, payload, created_at
		FROM alert_outbox
		WHERE status = 'pending' AND attempt_count = 0 AND channel = 'telegram'
	`)
	if err != nil {
		return nil, err
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitingAlert, error) {
		var alert waitingAlert
		return alert, row.Scan(&alert.ID, &alert.Payload, &alert.CreatedAt)
	})
	if err != nil || len(waiting) == 0 {
		return []string{}, err
	}
	rows, err = tx.Query(ctx, `
		SELECT incident.id, incident.failure_count, incident.alert_count, incident.first_failure_at,
			incident.last_failure_at, incident.acknowledged_at, monitor.interval_seconds, monitor.timeout_seconds
		FROM incidents AS incident
		JOIN monitors AS monitor ON monitor.id = incident.monitor_id
		WHERE incident.status = 'open'
	`)
	if err != nil {
		return nil, err
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openOutage, error) {
		var (
			outage            openOutage
			acknowledged      *time.Time
			interval, timeout int64
		)
		err := row.Scan(&outage.ID, &outage.FailureCount, &outage.AlertCount, &outage.FirstFailureAt,
			&outage.LastFailureAt, &acknowledged, &interval, &timeout)
		if acknowledged != nil {
			outage.AcknowledgedAt = *acknowledged
		}
		outage.Interval, outage.Timeout = time.Duration(interval)*time.Second, time.Duration(timeout)*time.Second
		return outage, err
	})
	if err != nil {
		return nil, err
	}
	return alertsToHold(waiting, open, now), nil
}
