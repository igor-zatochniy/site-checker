package sitechecker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresMonitorRepository struct {
	pool             *pgxpool.Pool
	policy           *NetworkPolicy
	operationTimeout time.Duration
}

func NewPostgresMonitorRepository(pool *pgxpool.Pool, policy *NetworkPolicy) *PostgresMonitorRepository {
	return NewPostgresMonitorRepositoryWithTimeout(pool, policy, defaultDatabaseOperationTimeout)
}

func NewPostgresMonitorRepositoryWithTimeout(pool *pgxpool.Pool, policy *NetworkPolicy, operationTimeout time.Duration) *PostgresMonitorRepository {
	return &PostgresMonitorRepository{
		pool:             pool,
		policy:           policy,
		operationTimeout: operationTimeout,
	}
}

func (r *PostgresMonitorRepository) operationContext(parent context.Context) (context.Context, context.CancelFunc) {
	return databaseTimeoutContext(parent, r.operationTimeout, defaultDatabaseOperationTimeout)
}

func (r *PostgresMonitorRepository) Ping(ctx context.Context) error {
	return VerifyPostgresSchemaWithTimeout(ctx, r.pool, r.operationTimeout)
}

func (r *PostgresMonitorRepository) Count(ctx context.Context) (int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	var total int
	err := r.pool.QueryRow(ctx, "SELECT count(*) FROM monitors").Scan(&total)
	return total, err
}

func (r *PostgresMonitorRepository) Create(ctx context.Context, input MonitorInput) (Monitor, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	input.ExpectedText = cleanExpectedText(input.ExpectedText)
	if err := validateMonitorInput(input, r.policy); err != nil {
		return Monitor{}, err
	}

	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	status := monitorStatusActive
	if !enabled {
		status = monitorStatusDisabled
	}

	monitor := Monitor{
		ID:              newMonitorID(),
		URL:             input.URL,
		IntervalSeconds: input.IntervalSeconds,
		TimeoutSeconds:  input.TimeoutSeconds,
		ExpectedStatus:  input.ExpectedStatus,
		Status:          status,
		Enabled:         enabled,
	}

	row := r.pool.QueryRow(ctx, `
		WITH db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now
		)
		INSERT INTO monitors (
			id, url, interval_seconds, timeout_seconds, expected_status,
			status, enabled, client_language, expected_text, slow_after_ms, next_check_at, created_at, updated_at
		)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, db_clock.now, db_clock.now, db_clock.now
		FROM db_clock
		RETURNING `+monitorColumns+`
	`, monitor.ID, monitor.URL, monitor.IntervalSeconds, monitor.TimeoutSeconds, monitor.ExpectedStatus,
		monitor.Status, monitor.Enabled, input.ClientLanguage, input.ExpectedText, input.slowAfterMS())

	created, err := scanMonitor(row)
	if isUniqueViolation(err) {
		return Monitor{}, ErrMonitorExists
	}
	return created, err
}

func (r *PostgresMonitorRepository) List(ctx context.Context, offset, limit int) ([]Monitor, int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	total, err := r.Count(ctx)
	if err != nil {
		return nil, 0, err
	}

	rows, err := r.pool.Query(ctx, `
		SELECT `+monitorColumns+`
		FROM monitors
		ORDER BY created_at, id
		OFFSET $1 LIMIT $2
	`, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	monitors, err := scanMonitors(rows)
	return monitors, total, err
}

func (r *PostgresMonitorRepository) Get(ctx context.Context, id string) (Monitor, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	monitor, err := scanMonitor(r.pool.QueryRow(ctx, `
		SELECT `+monitorColumns+`
		FROM monitors
		WHERE id = $1
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	return monitor, err
}

func (r *PostgresMonitorRepository) Update(ctx context.Context, id string, patch MonitorPatch) (Monitor, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Monitor{}, err
	}
	defer rollbackTransaction(ctx, tx)

	current, err := scanMonitor(tx.QueryRow(ctx, `
		SELECT `+monitorColumns+`
		FROM monitors
		WHERE id = $1
		FOR UPDATE
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	if err != nil {
		return Monitor{}, err
	}

	updated, checkSemanticsChanged, err := patch.apply(current, r.policy)
	if err != nil {
		return Monitor{}, err
	}
	var sent sentWarnings
	if err := tx.QueryRow(ctx, "SELECT sent_warnings FROM monitors WHERE id = $1", id).Scan(&sent); err != nil {
		return Monitor{}, err
	}

	now, err := databaseTime(ctx, tx)
	if err != nil {
		return Monitor{}, err
	}
	intervalChanged := updated.IntervalSeconds != current.IntervalSeconds
	enabledChanged := updated.Enabled != current.Enabled
	updated.UpdatedAt = now
	if updated.Enabled {
		updated.Status = monitorStatusActive
		switch {
		case checkSemanticsChanged || (enabledChanged && !current.Enabled):
			updated.NextCheckAt = now
		case intervalChanged:
			updated.NextCheckAt = nextCheckAfterIntervalChange(current.LastCheckedAt, now, updated.IntervalSeconds)
		case updated.NextCheckAt.IsZero() || updated.NextCheckAt.Before(now):
			updated.NextCheckAt = now
		}
	} else {
		updated.Status = monitorStatusDisabled
	}

	row := tx.QueryRow(ctx, `
		UPDATE monitors
		SET url = $2,
			interval_seconds = $3,
			timeout_seconds = $4,
			expected_status = $5,
			status = $6,
			enabled = $7,
			next_check_at = $8,
			updated_at = $9,
			client_language = $11,
			expected_text = $12,
			slow_after_ms = $13,
			slow_since = $14,
			certificate_issued_at = CASE WHEN $15 THEN NULL ELSE certificate_issued_at END,
			certificate_expires_at = CASE WHEN $15 THEN NULL ELSE certificate_expires_at END,
			domain = CASE WHEN $15 THEN '' ELSE domain END,
			domain_expires_at = CASE WHEN $15 THEN NULL ELSE domain_expires_at END,
			domain_checked_at = CASE WHEN $15 THEN NULL ELSE domain_checked_at END,
			domain_lookup_at = CASE WHEN $15 THEN $9 ELSE domain_lookup_at END,
			only_here_since = $16,
			only_here_error = $17,
			resume_at = $19,
			sent_warnings = $18,
			last_status_code = CASE WHEN $10 THEN NULL ELSE last_status_code END,
			last_latency_ms = CASE WHEN $10 THEN NULL ELSE last_latency_ms END,
			last_checked_at = CASE WHEN $10 THEN NULL ELSE last_checked_at END,
			last_error = CASE WHEN $10 THEN '' ELSE last_error END
		WHERE id = $1
		RETURNING `+monitorColumns+`
	`, id, updated.URL, updated.IntervalSeconds, updated.TimeoutSeconds, updated.ExpectedStatus,
		updated.Status, updated.Enabled, updated.NextCheckAt, updated.UpdatedAt, checkSemanticsChanged, updated.ClientLanguage,
		updated.ExpectedText, updated.SlowAfterMS, nullableTime(updated.SlowSince), updated.URL != current.URL,
		nullableTime(updated.OnlyHereSince), updated.OnlyHereError, sent.after(current, updated), nullableTime(updated.ResumeAt))

	monitor, err := scanMonitor(row)
	if isUniqueViolation(err) {
		return Monitor{}, ErrMonitorExists
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	if err != nil {
		return Monitor{}, err
	}
	if !updated.Enabled || checkSemanticsChanged {
		if _, err := tx.Exec(ctx, `
			UPDATE incidents
			SET status = $2,
				resolved_at = $3::timestamptz,
				updated_at = $3::timestamptz
			WHERE monitor_id = $1
				AND status = $4
		`, id, incidentStatusResolved, now, incidentStatusOpen); err != nil {
			return Monitor{}, err
		}
	}
	if !updated.Enabled || checkSemanticsChanged {
		jobError := "monitor configuration changed"
		if !updated.Enabled {
			jobError = "monitor disabled"
		}
		if _, err := tx.Exec(ctx, `
			UPDATE check_jobs
			SET status = 'dead',
				completed_at = $2::timestamptz,
				processing_started_at = NULL,
				lease_expires_at = NULL,
				lease_token = NULL,
				last_error = $3,
				updated_at = $2::timestamptz
			WHERE monitor_id = $1
				AND status IN ('scheduled', 'queued', 'processing', 'failed')
		`, id, now, jobError); err != nil {
			return Monitor{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Monitor{}, err
	}
	return monitor, nil
}

func (r *PostgresMonitorRepository) Delete(ctx context.Context, id string) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tag, err := r.pool.Exec(ctx, "DELETE FROM monitors WHERE id = $1", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMonitorNotFound
	}
	return nil
}

func (r *PostgresMonitorRepository) CreateManualJob(ctx context.Context, id string) (CheckJobRecord, bool, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return CheckJobRecord{}, false, err
	}
	defer rollbackTransaction(ctx, tx)
	now, err := databaseTime(ctx, tx)
	if err != nil {
		return CheckJobRecord{}, false, err
	}

	var monitorID string
	err = tx.QueryRow(ctx, `
		SELECT id
		FROM monitors
		WHERE id = $1
		FOR UPDATE
	`, id).Scan(&monitorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckJobRecord{}, false, ErrMonitorNotFound
	}
	if err != nil {
		return CheckJobRecord{}, false, err
	}

	existing, err := scanCheckJob(tx.QueryRow(ctx, `
		SELECT id, monitor_id, kind, scheduled_for, status, attempt,
			available_at, published_at, processing_started_at,
			lease_expires_at, lease_token, completed_at, last_error, created_at, updated_at, publication_token
		FROM check_jobs
		WHERE monitor_id = $1
			AND status IN ('scheduled', 'queued', 'processing', 'failed')
		LIMIT 1
	`, id))
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return CheckJobRecord{}, false, err
		}
		return existing, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CheckJobRecord{}, false, err
	}

	jobID := newID("job")
	job, err := scanCheckJob(tx.QueryRow(ctx, `
		INSERT INTO check_jobs (
			id, monitor_id, kind, scheduled_for, status, attempt,
			available_at, created_at, updated_at
		)
		VALUES ($1, $2, 'manual', $3::timestamptz, 'scheduled', 0,
			$3::timestamptz, $3::timestamptz, $3::timestamptz)
		RETURNING id, monitor_id, kind, scheduled_for, status, attempt,
			available_at, published_at, processing_started_at,
			lease_expires_at, lease_token, completed_at, last_error, created_at, updated_at, publication_token
	`, jobID, id, now))
	if err != nil {
		return CheckJobRecord{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CheckJobRecord{}, false, err
	}
	return job, true, nil
}

func (r *PostgresMonitorRepository) ClaimDueJobs(ctx context.Context, limit int, leaseTimeout time.Duration, maxAttempts int) ([]CheckJobRecord, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if limit <= 0 {
		return nil, nil
	}
	if leaseTimeout <= 0 {
		leaseTimeout = time.Minute
	}
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxJobAttempts
	}
	// Pauses that are over. This is a statement of its own, so that it holds no
	// locks while the rest looks for work.
	if _, err := r.pool.Exec(ctx, `
		UPDATE monitors
		SET enabled = TRUE, status = $1, resume_at = NULL, next_check_at = now(), updated_at = now()
		WHERE NOT enabled AND resume_at <= now()
	`, monitorStatusActive); err != nil {
		return nil, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTransaction(ctx, tx)
	now, err := databaseTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	leaseExpiresAt := now.Add(leaseTimeout)

	recovering, err := lockMonitorsToRecover(ctx, tx, now, maxAttempts)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		WITH exhausted AS (
			UPDATE check_jobs
			SET status = 'dead',
				processing_started_at = NULL,
				lease_expires_at = NULL,
				lease_token = NULL,
				completed_at = $1::timestamptz,
				last_error = CASE status
					WHEN 'processing' THEN 'processing lease expired; maximum attempts reached'
					ELSE 'maximum processing attempts reached'
				END,
				updated_at = $1::timestamptz
			WHERE monitor_id = ANY($3)
				AND attempt >= $2
				AND (
					(status = 'processing' AND lease_expires_at <= $1::timestamptz)
					OR (status = 'failed' AND available_at <= $1::timestamptz)
					OR (status = 'scheduled' AND lease_expires_at <= $1::timestamptz)
				)
			RETURNING monitor_id, kind
		)
		UPDATE monitors AS monitor
		SET next_check_at = $1::timestamptz + (monitor.interval_seconds * interval '1 second'),
			updated_at = $1::timestamptz
		FROM exhausted
		WHERE monitor.id = exhausted.monitor_id
			AND exhausted.kind = 'scheduled'
	`, now, maxAttempts, recovering); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE check_jobs
		SET status = 'failed',
			available_at = $1::timestamptz,
			processing_started_at = NULL,
			lease_expires_at = NULL,
			lease_token = NULL,
			last_error = 'processing lease expired',
			updated_at = $1::timestamptz
		WHERE monitor_id = ANY($3)
			AND status = 'processing'
			AND lease_expires_at <= $1::timestamptz
			AND attempt < $2
	`, now, maxAttempts, recovering); err != nil {
		return nil, err
	}

	rows, err := tx.Query(ctx, `
		WITH claimable AS (
			SELECT id
			FROM check_jobs
			WHERE status IN ('scheduled', 'failed')
				AND available_at <= $2::timestamptz
				AND (lease_expires_at IS NULL OR lease_expires_at <= $2::timestamptz)
				AND attempt < $4
			ORDER BY available_at, scheduled_for, id
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		UPDATE check_jobs j
		SET status = 'scheduled',
			lease_expires_at = $3::timestamptz,
			publication_token = $5 || ':' || j.id,
			updated_at = $2::timestamptz
		FROM claimable
		WHERE j.id = claimable.id
		RETURNING j.id, j.monitor_id, j.kind, j.scheduled_for, j.status, j.attempt,
			j.available_at, j.published_at, j.processing_started_at,
			j.lease_expires_at, j.lease_token, j.completed_at, j.last_error, j.created_at, j.updated_at, j.publication_token
	`, limit, now, leaseExpiresAt, maxAttempts, newID("publish"))
	if err != nil {
		return nil, err
	}
	jobs, err := scanCheckJobs(rows)
	if err != nil {
		return nil, err
	}
	rows.Close()

	remaining := limit - len(jobs)
	if remaining > 0 {
		monitorRows, err := tx.Query(ctx, `
			SELECT m.id, m.next_check_at
			FROM monitors m
			WHERE m.enabled = true
				AND m.next_check_at <= $2::timestamptz
				AND NOT EXISTS (
					SELECT 1
					FROM check_jobs j
					WHERE j.monitor_id = m.id
						AND j.status IN ('scheduled', 'queued', 'processing', 'failed')
				)
			ORDER BY m.next_check_at, m.id
			FOR UPDATE OF m SKIP LOCKED
			LIMIT $1
		`, remaining, now)
		if err != nil {
			return nil, err
		}
		type dueMonitor struct {
			id          string
			nextCheckAt time.Time
		}
		due := make([]dueMonitor, 0, remaining)
		for monitorRows.Next() {
			var monitor dueMonitor
			if err := monitorRows.Scan(&monitor.id, &monitor.nextCheckAt); err != nil {
				monitorRows.Close()
				return nil, err
			}
			due = append(due, monitor)
		}
		if err := monitorRows.Err(); err != nil {
			monitorRows.Close()
			return nil, err
		}
		monitorRows.Close()

		for _, monitor := range due {
			jobID := NewCheckJobID(monitor.id, monitor.nextCheckAt)
			job, err := scanCheckJob(tx.QueryRow(ctx, `
				INSERT INTO check_jobs (
					id, monitor_id, kind, scheduled_for, status, attempt, available_at,
					lease_expires_at, created_at, updated_at, publication_token
				)
				VALUES ($1, $2, 'scheduled', $3::timestamptz, 'scheduled', 0, $4::timestamptz,
					$5::timestamptz, $4::timestamptz, $4::timestamptz, $6)
				RETURNING id, monitor_id, kind, scheduled_for, status, attempt,
					available_at, published_at, processing_started_at,
					lease_expires_at, lease_token, completed_at, last_error, created_at, updated_at, publication_token
			`, jobID, monitor.id, monitor.nextCheckAt.UTC(), now, leaseExpiresAt, newID("publish")))
			if err != nil {
				return nil, err
			}
			jobs = append(jobs, job)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return jobs, nil
}

// lockMonitorsToRecover finds the monitors whose jobs were abandoned. Every
// other operation locks a monitor before its job, so recovery does the same: in
// the opposite order it would wait for a check that is waiting for it. A
// monitor that is busy right now is left to the next round.
func lockMonitorsToRecover(ctx context.Context, tx pgx.Tx, now time.Time, maxAttempts int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id
		FROM monitors
		WHERE id IN (
			SELECT monitor_id
			FROM check_jobs
			WHERE (status = 'processing' AND lease_expires_at <= $1::timestamptz)
				OR (status = 'failed' AND attempt >= $2 AND available_at <= $1::timestamptz)
				OR (status = 'scheduled' AND attempt >= $2 AND lease_expires_at <= $1::timestamptz)
		)
		ORDER BY id
		FOR NO KEY UPDATE SKIP LOCKED
	`, now, maxAttempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *PostgresMonitorRepository) GetCheckJob(ctx context.Context, jobID string) (CheckJobRecord, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	job, err := scanCheckJob(r.pool.QueryRow(ctx, `
		SELECT id, monitor_id, kind, scheduled_for, status, attempt,
			available_at, published_at, processing_started_at,
			lease_expires_at, lease_token, completed_at, last_error, created_at, updated_at, publication_token
		FROM check_jobs
		WHERE id = $1
	`, jobID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckJobRecord{}, ErrStaleJob
	}
	return job, err
}

func (r *PostgresMonitorRepository) MarkJobPublished(ctx context.Context, claim PublicationClaim) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if claim.Token == "" {
		return ErrStaleJob
	}
	tag, err := r.pool.Exec(ctx, `
		WITH owned AS MATERIALIZED (
			SELECT id FROM check_jobs
			WHERE id = $1 AND monitor_id = $2 AND status = 'scheduled'
				AND attempt = $3 AND publication_token = $4
			FOR UPDATE
		), db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now FROM owned
		)
		UPDATE check_jobs AS job
		SET status = 'queued',
			published_at = db_clock.now,
			lease_expires_at = NULL,
			updated_at = db_clock.now
		FROM owned, db_clock
		WHERE job.id = owned.id AND job.lease_expires_at > db_clock.now
	`, claim.JobID, claim.MonitorID, claim.Attempt, claim.Token)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return r.acceptPublicationProgress(ctx, claim)
}

func (r *PostgresMonitorRepository) ReleaseJobPublish(ctx context.Context, claim PublicationClaim, lastError string) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if claim.Token == "" {
		return ErrStaleJob
	}
	tag, err := r.pool.Exec(ctx, `
		WITH owned AS MATERIALIZED (
			SELECT id FROM check_jobs
			WHERE id = $1 AND monitor_id = $2 AND status = 'scheduled'
				AND attempt = $3 AND publication_token = $4
				FOR UPDATE
		), db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now FROM owned
		)
		UPDATE check_jobs AS job
		SET lease_expires_at = NULL,
			publication_token = NULL,
			last_error = $5,
			updated_at = db_clock.now
		FROM owned, db_clock
		WHERE job.id = owned.id AND job.lease_expires_at > db_clock.now
	`, claim.JobID, claim.MonitorID, claim.Attempt, claim.Token, lastError)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return r.acceptPublicationProgress(ctx, claim)
}

func (r *PostgresMonitorRepository) RecoverQueuedJobsAfterTopologyLoss(ctx context.Context) (int64, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tag, err := r.pool.Exec(ctx, `
		WITH db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now
		)
		UPDATE check_jobs
		SET status = 'failed',
			available_at = db_clock.now,
			published_at = NULL,
			processing_started_at = NULL,
			lease_expires_at = NULL,
			lease_token = NULL,
			publication_token = NULL,
			last_error = 'rabbitmq queue topology was lost',
			updated_at = db_clock.now
		FROM db_clock
		WHERE status IN ('scheduled', 'queued')
	`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *PostgresMonitorRepository) MarkJobProcessing(ctx context.Context, id, jobID string, attempt int, leaseTimeout time.Duration) (ProcessingLease, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if leaseTimeout <= 0 {
		leaseTimeout = time.Minute
	}
	leaseToken := newID("lease")
	attempt = max(attempt, 1)

	var persistedAttempt int
	err := r.pool.QueryRow(ctx, `
		WITH db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now
		)
		UPDATE check_jobs
		SET status = 'processing',
			attempt = $3,
			processing_started_at = db_clock.now,
			lease_expires_at = db_clock.now + ($4::bigint * interval '1 microsecond'),
			lease_token = $5,
			updated_at = db_clock.now
		FROM db_clock
		WHERE id = $2
			AND monitor_id = $1
			AND status IN ('scheduled', 'queued')
			AND $3 > attempt
		RETURNING attempt
	`, id, jobID, attempt, leaseTimeout.Microseconds(), leaseToken).Scan(&persistedAttempt)
	if err == nil {
		return ProcessingLease{JobID: jobID, MonitorID: id, Attempt: persistedAttempt, LeaseToken: leaseToken}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ProcessingLease{}, err
	}

	status, err := r.checkJobStatus(ctx, id, jobID)
	if err != nil {
		return ProcessingLease{}, err
	}
	if status == checkJobStatusProcessing {
		return ProcessingLease{}, ErrJobAlreadyProcessing
	}
	return ProcessingLease{}, ErrStaleJob
}

func (r *PostgresMonitorRepository) MarkJobFailed(ctx context.Context, lease ProcessingLease, lastError string, retryDelay time.Duration) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	retryDelay = max(retryDelay, 0)
	// Read the clock after the row lock: waiting must not extend lease authority.
	tag, err := r.pool.Exec(ctx, `
		WITH owned_job AS MATERIALIZED (
			SELECT id FROM check_jobs
			WHERE id = $1 AND monitor_id = $2
				AND status = 'processing' AND attempt = $3 AND lease_token = $4
			FOR UPDATE
		), db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now FROM owned_job
		)
		UPDATE check_jobs
		SET status = 'failed',
			available_at = db_clock.now + ($6::bigint * interval '1 microsecond'),
			processing_started_at = NULL,
			lease_expires_at = NULL,
			lease_token = NULL,
			last_error = $5,
			updated_at = db_clock.now
		FROM db_clock
		WHERE id = $1
			AND monitor_id = $2
			AND status = 'processing'
			AND attempt = $3
			AND lease_token = $4
			AND lease_expires_at > db_clock.now
	`, lease.JobID, lease.MonitorID, lease.Attempt, lease.LeaseToken, lastError, retryDelay.Microseconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return r.classifyInactiveJob(ctx, lease.MonitorID, lease.JobID)
}

func (r *PostgresMonitorRepository) MarkJobDead(ctx context.Context, lease ProcessingLease, lastError string) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackTransaction(ctx, tx)
	var monitorID string
	err = tx.QueryRow(ctx, `
		SELECT id
		FROM monitors
		WHERE id = $1
		FOR UPDATE
	`, lease.MonitorID).Scan(&monitorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMonitorNotFound
	}
	if err != nil {
		return err
	}

	var kind string
	var now time.Time
	// Both monitor and job locks precede the authoritative expiry check.
	err = tx.QueryRow(ctx, `
		WITH owned_job AS MATERIALIZED (
			SELECT id FROM check_jobs
			WHERE id = $1 AND monitor_id = $2
				AND status = 'processing' AND attempt = $3 AND lease_token = $4
			FOR UPDATE
		), db_clock AS MATERIALIZED (
			SELECT clock_timestamp() AS now FROM owned_job
		)
		UPDATE check_jobs
		SET status = 'dead',
			processing_started_at = NULL,
			lease_expires_at = NULL,
			lease_token = NULL,
			completed_at = db_clock.now,
			last_error = $5,
			updated_at = db_clock.now
		FROM db_clock
		WHERE id = $1
			AND monitor_id = $2
			AND status = 'processing'
			AND attempt = $3
			AND lease_token = $4
			AND lease_expires_at > db_clock.now
		RETURNING kind, completed_at
	`, lease.JobID, lease.MonitorID, lease.Attempt, lease.LeaseToken, lastError).Scan(&kind, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return classifyInactiveJobQuery(ctx, tx, lease.MonitorID, lease.JobID)
	}
	if err != nil {
		return err
	}
	if kind == checkJobKindScheduled {
		tag, err := tx.Exec(ctx, `
		UPDATE monitors
		SET next_check_at = $2::timestamptz + (interval_seconds * interval '1 second'),
			updated_at = $2::timestamptz
		WHERE id = $1
		`, lease.MonitorID, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrMonitorNotFound
		}
	}
	return tx.Commit(ctx)
}

func (r *PostgresMonitorRepository) AddCheck(ctx context.Context, record CheckRecord, lease ProcessingLease, alertPolicy AlertPolicy) (Monitor, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if record.JobID == "" {
		return Monitor{}, ErrJobIDRequired
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return Monitor{}, err
	}
	defer rollbackTransaction(ctx, tx)

	var sent sentWarnings
	err = tx.QueryRow(ctx, `
		SELECT sent_warnings
		FROM monitors
		WHERE id = $1
		FOR UPDATE
	`, record.MonitorID).Scan(&sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	if err != nil {
		return Monitor{}, err
	}

	var (
		status         string
		attempt        int
		leaseToken     sql.NullString
		leaseExpiresAt sql.NullTime
		kind           string
	)
	err = tx.QueryRow(ctx, `
			SELECT status, attempt, lease_token, lease_expires_at, kind
			FROM check_jobs
			WHERE id = $1
				AND monitor_id = $2
			FOR UPDATE
	`, record.JobID, record.MonitorID).Scan(&status, &attempt, &leaseToken, &leaseExpiresAt, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrStaleJob
	}
	if err != nil {
		return Monitor{}, err
	}
	if status == checkJobStatusCompleted {
		return Monitor{}, ErrDuplicateJob
	}
	if status != checkJobStatusProcessing {
		return Monitor{}, ErrStaleJob
	}
	if attempt != lease.Attempt || !leaseToken.Valid || leaseToken.String == "" || leaseToken.String != lease.LeaseToken ||
		lease.JobID != record.JobID || lease.MonitorID != record.MonitorID {
		return Monitor{}, ErrStaleJob
	}
	updatedAt, err := databaseTime(ctx, tx)
	if err != nil {
		return Monitor{}, err
	}
	if !leaseExpiresAt.Valid || !leaseExpiresAt.Time.After(updatedAt) {
		return Monitor{}, ErrStaleJob
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO check_results (
			id, job_id, monitor_id, status_code, latency_ms, error, success, checked_at, recorded_at, elsewhere
		)
		VALUES ($1, NULLIF($2, ''), $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (job_id) DO NOTHING
	`, record.ID, record.JobID, record.MonitorID, record.StatusCode, record.LatencyMS,
		record.Error, record.Success, record.CheckedAt.UTC(), updatedAt, record.Elsewhere)
	if err != nil {
		return Monitor{}, err
	}
	if tag.RowsAffected() == 0 {
		return Monitor{}, ErrDuplicateJob
	}

	monitor, err := scanMonitor(tx.QueryRow(ctx, `
		UPDATE monitors
		SET last_status_code = $2,
			last_latency_ms = $3,
			last_checked_at = $5::timestamptz,
			last_error = $4,
			certificate_issued_at = CASE WHEN $7 THEN $8::timestamptz ELSE certificate_issued_at END,
			certificate_expires_at = CASE WHEN $7 THEN $9::timestamptz ELSE certificate_expires_at END,
			only_here_since = CASE WHEN $10 THEN COALESCE(only_here_since, $5::timestamptz) END,
			only_here_error = $11,
			next_check_at = CASE
				WHEN $6 = 'scheduled' THEN $5::timestamptz + (interval_seconds * interval '1 second')
				ELSE next_check_at
			END,
			updated_at = $5::timestamptz
		WHERE id = $1
		RETURNING `+monitorColumns+`
	`, record.MonitorID, record.StatusCode, record.LatencyMS, record.Error, updatedAt, kind,
		record.StatusCode != 0 && !record.Elsewhere, nullableTime(record.Certificate.IssuedAt), nullableTime(record.Certificate.ExpiresAt),
		record.Elsewhere, record.ErrorHere))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	if err != nil {
		return Monitor{}, err
	}

	if err := upsertIncidentAndAlert(ctx, tx, record, monitor, alertPolicy, updatedAt); err != nil {
		return Monitor{}, err
	}
	if monitor, err = watchSite(ctx, tx, monitor, record, sent, alertPolicy, updatedAt); err != nil {
		return Monitor{}, err
	}

	// Recheck after all writes so expiry during persistence rolls back every effect.
	tag, err = tx.Exec(ctx, `
			UPDATE check_jobs
			SET status = 'completed',
				processing_started_at = NULL,
				lease_expires_at = NULL,
				lease_token = NULL,
				completed_at = $5::timestamptz,
				last_error = '',
				updated_at = $5::timestamptz
			WHERE id = $1
				AND monitor_id = $2
				AND status = 'processing'
				AND attempt = $3
				AND lease_token = $4
				AND lease_expires_at > clock_timestamp()
		`, record.JobID, record.MonitorID, lease.Attempt, lease.LeaseToken, updatedAt)
	if err != nil {
		return Monitor{}, err
	}
	if tag.RowsAffected() != 1 {
		return Monitor{}, ErrStaleJob
	}

	if err := tx.Commit(ctx); err != nil {
		return Monitor{}, err
	}
	return monitor, nil
}

func (r *PostgresMonitorRepository) ListChecks(ctx context.Context, id string, offset, limit int) ([]CheckRecord, int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if _, err := r.Get(ctx, id); err != nil {
		return nil, 0, err
	}

	var total int
	if err := r.pool.QueryRow(ctx, "SELECT count(*) FROM check_results WHERE monitor_id = $1", id).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.pool.Query(ctx, `
		SELECT id, COALESCE(job_id, ''), monitor_id, status_code, latency_ms, error, success, checked_at, elsewhere
		FROM check_results
		WHERE monitor_id = $1
		ORDER BY recorded_at DESC, id DESC
		OFFSET $2 LIMIT $3
	`, id, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	records, err := scanCheckRecords(rows)
	return records, total, err
}

func (r *PostgresMonitorRepository) Stats(ctx context.Context, id string) (MonitorStats, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	monitor, err := r.Get(ctx, id)
	if err != nil {
		return MonitorStats{}, err
	}

	stats := MonitorStats{
		MonitorID:      id,
		LastCheckedAt:  monitor.LastCheckedAt,
		LastStatusCode: monitor.LastStatusCode,
	}
	err = r.pool.QueryRow(ctx, `
		SELECT count(*),
			count(*) FILTER (WHERE success = true),
			count(*) FILTER (WHERE success = false),
			COALESCE(avg(latency_ms), 0)
		FROM check_results
		WHERE monitor_id = $1
	`, id).Scan(&stats.ChecksTotal, &stats.SuccessfulChecks, &stats.FailedChecks, &stats.AverageLatencyMS)
	if err != nil {
		return MonitorStats{}, err
	}
	if stats.ChecksTotal > 0 {
		stats.UptimePercent = float64(stats.SuccessfulChecks) / float64(stats.ChecksTotal) * 100
	}

	err = r.pool.QueryRow(ctx, `
		SELECT COALESCE((
			SELECT failure_count
			FROM incidents
			WHERE monitor_id = $1
				AND status = 'open'
			LIMIT 1
		), 0)
	`, id).Scan(&stats.ConsecutiveFailure)
	return stats, err
}

func (r *PostgresMonitorRepository) ListIncidents(ctx context.Context, status string, offset, limit int) ([]Incident, int, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	var (
		rows  pgx.Rows
		err   error
		total int
	)
	if status == "" {
		if err := r.pool.QueryRow(ctx, "SELECT count(*) FROM incidents").Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = r.pool.Query(ctx, `
			SELECT `+incidentColumns+`
			FROM incidents
			ORDER BY created_at DESC, id DESC
			OFFSET $1 LIMIT $2
		`, offset, limit)
	} else {
		if err := r.pool.QueryRow(ctx, "SELECT count(*) FROM incidents WHERE status = $1", status).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = r.pool.Query(ctx, `
			SELECT `+incidentColumns+`
			FROM incidents
			WHERE status = $1
			ORDER BY created_at DESC, id DESC
			OFFSET $2 LIMIT $3
		`, status, offset, limit)
	}
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	incidents, err := scanIncidents(rows)
	return incidents, total, err
}

func (r *PostgresMonitorRepository) ClaimAlerts(ctx context.Context, limit int, leaseTimeout time.Duration, maxAttempts int) ([]AlertOutboxEvent, error) {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	if limit <= 0 {
		return nil, nil
	}
	if leaseTimeout <= 0 {
		leaseTimeout = defaultAlertLeaseTimeout
	}
	if maxAttempts <= 0 {
		maxAttempts = defaultAlertMaxAttempts
	}
	leaseToken := newID("lease")
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTransaction(ctx, tx)
	now, err := databaseTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	lockedUntil := now.Add(leaseTimeout)

	if _, err := tx.Exec(ctx, `
		UPDATE alert_outbox
		SET status = 'dead',
			lease_token = NULL,
			locked_until = NULL,
			last_error = CASE
				WHEN last_error = '' THEN 'maximum delivery attempts reached after lease expiry'
				ELSE last_error
			END,
			updated_at = $1::timestamptz
		WHERE attempt_count >= $2
			AND (
				status = 'pending'
				OR (status = 'processing' AND locked_until <= $1::timestamptz)
			)
	`, now, maxAttempts); err != nil {
		return nil, err
	}

	held, err := r.alertsToHold(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		WITH candidates AS (
			SELECT id
			FROM alert_outbox
			WHERE attempt_count < $5
				AND id <> ALL($6::text[])
				AND (
					(status = 'pending' AND available_at <= $2::timestamptz)
					OR (status = 'processing' AND locked_until <= $2::timestamptz)
				)
				-- Messages about one incident arrive in order: "back up" must not
				-- overtake a "down" that is still waiting for a retry.
				AND NOT EXISTS (
					SELECT 1
					FROM alert_outbox AS earlier
					WHERE earlier.incident_id = alert_outbox.incident_id
						AND earlier.channel = alert_outbox.channel
						AND earlier.status IN ('pending', 'processing')
						AND (earlier.created_at, earlier.id) < (alert_outbox.created_at, alert_outbox.id)
				)
			ORDER BY available_at, created_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		UPDATE alert_outbox AS outbox
		SET status = 'processing',
			attempt_count = outbox.attempt_count + 1,
			lease_token = $3,
			locked_until = $4::timestamptz,
			updated_at = $2::timestamptz
		FROM candidates
		WHERE outbox.id = candidates.id
		RETURNING outbox.id, outbox.idempotency_key, COALESCE(outbox.incident_id, ''),
			outbox.monitor_id, outbox.channel, outbox.payload, outbox.attempt_count, outbox.lease_token
	`, limit, now, leaseToken, lockedUntil, maxAttempts, held)
	if err != nil {
		return nil, err
	}
	events := make([]AlertOutboxEvent, 0, limit)
	for rows.Next() {
		var (
			event       AlertOutboxEvent
			payloadJSON []byte
		)
		if err := rows.Scan(
			&event.ID,
			&event.IdempotencyKey,
			&event.IncidentID,
			&event.MonitorID,
			&event.Channel,
			&payloadJSON,
			&event.AttemptCount,
			&event.LeaseToken,
		); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(payloadJSON, &event.Payload); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode alert outbox payload %s: %w", event.ID, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return events, nil
}

func (r *PostgresMonitorRepository) MarkAlertDelivered(ctx context.Context, id, leaseToken string) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	tag, err := r.pool.Exec(ctx, `
		UPDATE alert_outbox
		SET status = 'delivered',
			delivered_at = clock_timestamp(),
			lease_token = NULL,
			locked_until = NULL,
			last_error = '',
			updated_at = clock_timestamp()
		WHERE id = $1
			AND status = 'processing'
			AND lease_token = $2
	`, id, leaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStaleAlertLease
	}
	return nil
}

func (r *PostgresMonitorRepository) MarkAlertFailed(ctx context.Context, id, leaseToken, lastError string, retryDelay time.Duration, dead bool) error {
	ctx, cancel := r.operationContext(ctx)
	defer cancel()
	status := "pending"
	if dead {
		status = "dead"
	}
	retryDelay = max(retryDelay, 0)
	tag, err := r.pool.Exec(ctx, `
		UPDATE alert_outbox
		SET status = $3,
			available_at = clock_timestamp() + ($4::bigint * interval '1 microsecond'),
			lease_token = NULL,
			locked_until = NULL,
			last_error = $5,
			updated_at = now()
		WHERE id = $1
			AND status = 'processing'
			AND lease_token = $2
	`, id, leaseToken, status, retryDelay.Microseconds(), truncateAlertError(lastError))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStaleAlertLease
	}
	return nil
}

func truncateAlertError(value string) string {
	const maxAlertErrorBytes = 4096
	value = storableText(value)
	if len(value) <= maxAlertErrorBytes {
		return value
	}
	// The byte limit can split a multi-byte character, so drop the incomplete tail.
	return strings.ToValidUTF8(value[:maxAlertErrorBytes], "")
}

type pgxQueryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (r *PostgresMonitorRepository) checkJobStatus(ctx context.Context, monitorID, jobID string) (string, error) {
	var status string
	err := r.pool.QueryRow(ctx, `
		SELECT status
		FROM check_jobs
		WHERE id = $1
			AND monitor_id = $2
	`, jobID, monitorID).Scan(&status)
	if err == nil {
		return status, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	return "", classifyInactiveJobQuery(ctx, r.pool, monitorID, jobID)
}

func (r *PostgresMonitorRepository) acceptPublicationProgress(ctx context.Context, claim PublicationClaim) error {
	var status string
	var token sql.NullString
	err := r.pool.QueryRow(ctx, `
		SELECT status, publication_token FROM check_jobs
		WHERE id = $1 AND monitor_id = $2
	`, claim.JobID, claim.MonitorID).Scan(&status, &token)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.classifyInactiveJob(ctx, claim.MonitorID, claim.JobID)
	}
	if err != nil {
		return err
	}
	// A worker may advance the same publication before its confirmation is saved.
	if token.Valid && token.String == claim.Token && status != checkJobStatusScheduled {
		return nil
	}
	return ErrStaleJob
}

func (r *PostgresMonitorRepository) classifyInactiveJob(ctx context.Context, monitorID, jobID string) error {
	return classifyInactiveJobQuery(ctx, r.pool, monitorID, jobID)
}

func classifyInactiveJobQuery(ctx context.Context, queryer pgxQueryRower, monitorID, jobID string) error {
	var (
		monitorExists bool
		jobExists     bool
	)
	err := queryer.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM monitors WHERE id = $1),
			EXISTS (SELECT 1 FROM check_jobs WHERE id = $2 AND monitor_id = $1)
	`, monitorID, jobID).Scan(&monitorExists, &jobExists)
	if err != nil {
		return err
	}
	if !monitorExists {
		return ErrMonitorNotFound
	}
	if !jobExists {
		return ErrStaleJob
	}
	return ErrStaleJob
}

type pgxScanner interface {
	Scan(dest ...any) error
}

func scanCheckJob(row pgxScanner) (CheckJobRecord, error) {
	var (
		job              CheckJobRecord
		publishedAt      sql.NullTime
		processingAt     sql.NullTime
		leaseExpiresAt   sql.NullTime
		leaseToken       sql.NullString
		completedAt      sql.NullTime
		publicationToken sql.NullString
	)
	err := row.Scan(
		&job.ID,
		&job.MonitorID,
		&job.Kind,
		&job.ScheduledFor,
		&job.Status,
		&job.Attempt,
		&job.AvailableAt,
		&publishedAt,
		&processingAt,
		&leaseExpiresAt,
		&leaseToken,
		&completedAt,
		&job.LastError,
		&job.CreatedAt,
		&job.UpdatedAt,
		&publicationToken,
	)
	if err != nil {
		return CheckJobRecord{}, err
	}
	if publishedAt.Valid {
		job.PublishedAt = publishedAt.Time
	}
	if processingAt.Valid {
		job.ProcessingStartedAt = processingAt.Time
	}
	if leaseExpiresAt.Valid {
		job.LeaseExpiresAt = leaseExpiresAt.Time
	}
	if leaseToken.Valid {
		job.LeaseToken = leaseToken.String
	}
	if completedAt.Valid {
		job.CompletedAt = completedAt.Time
	}
	if publicationToken.Valid {
		job.PublicationToken = publicationToken.String
	}
	return job, nil
}

func scanCheckJobs(rows pgx.Rows) ([]CheckJobRecord, error) {
	defer rows.Close()
	var jobs []CheckJobRecord
	for rows.Next() {
		job, err := scanCheckJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// monitorColumns are what scanMonitor reads.
const monitorColumns = `id, url, interval_seconds, timeout_seconds, expected_status,
			status, enabled, next_check_at, created_at, updated_at,
			last_status_code, last_latency_ms, last_checked_at, last_error, client_language,
			expected_text, slow_after_ms, slow_since, certificate_issued_at, certificate_expires_at,
			domain, domain_expires_at, domain_checked_at, only_here_since, only_here_error, resume_at`

func scanMonitor(row pgxScanner) (Monitor, error) {
	var (
		monitor    Monitor
		statusCode sql.NullInt64
		latencyMS  sql.NullInt64
		checkedAt  sql.NullTime
		lastError  string

		slowSince, issuedAt, expiresAt, domainExpiresAt, domainCheckedAt, onlyHereSince, resumeAt sql.NullTime
	)
	err := row.Scan(
		&monitor.ID,
		&monitor.URL,
		&monitor.IntervalSeconds,
		&monitor.TimeoutSeconds,
		&monitor.ExpectedStatus,
		&monitor.Status,
		&monitor.Enabled,
		&monitor.NextCheckAt,
		&monitor.CreatedAt,
		&monitor.UpdatedAt,
		&statusCode,
		&latencyMS,
		&checkedAt,
		&lastError,
		&monitor.ClientLanguage,
		&monitor.ExpectedText,
		&monitor.SlowAfterMS,
		&slowSince,
		&issuedAt,
		&expiresAt,
		&monitor.Domain,
		&domainExpiresAt,
		&domainCheckedAt,
		&onlyHereSince,
		&monitor.OnlyHereError,
		&resumeAt,
	)
	if err != nil {
		return Monitor{}, err
	}
	if statusCode.Valid {
		monitor.LastStatusCode = int(statusCode.Int64)
	}
	if latencyMS.Valid {
		monitor.LastLatencyMS = latencyMS.Int64
	}
	if checkedAt.Valid {
		monitor.LastCheckedAt = checkedAt.Time
	}
	monitor.LastError = lastError
	monitor.SlowSince = slowSince.Time
	monitor.CertificateIssuedAt, monitor.CertificateExpiresAt = issuedAt.Time, expiresAt.Time
	monitor.DomainExpiresAt, monitor.DomainCheckedAt = domainExpiresAt.Time, domainCheckedAt.Time
	monitor.OnlyHereSince, monitor.ResumeAt = onlyHereSince.Time, resumeAt.Time
	return monitor, nil
}

// storedPlaces keeps the column empty if nobody asked other places.
func storedPlaces(places []PlaceAnswer) any {
	if places == nil {
		return nil
	}
	return places
}

func nullableTime(moment time.Time) *time.Time {
	if moment.IsZero() {
		return nil
	}
	return &moment
}

func scanMonitors(rows pgx.Rows) ([]Monitor, error) {
	defer rows.Close()
	var monitors []Monitor
	for rows.Next() {
		monitor, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		monitors = append(monitors, monitor)
	}
	return monitors, rows.Err()
}

func scanCheckRecords(rows pgx.Rows) ([]CheckRecord, error) {
	var records []CheckRecord
	for rows.Next() {
		var record CheckRecord
		if err := rows.Scan(
			&record.ID,
			&record.JobID,
			&record.MonitorID,
			&record.StatusCode,
			&record.LatencyMS,
			&record.Error,
			&record.Success,
			&record.CheckedAt,
			&record.Elsewhere,
		); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func scanIncidents(rows pgx.Rows) ([]Incident, error) {
	var incidents []Incident
	for rows.Next() {
		incident, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		incidents = append(incidents, incident)
	}
	return incidents, rows.Err()
}

const incidentColumns = `id, monitor_id, status, failure_count, first_failure_at, last_failure_at,
	resolved_at, last_error, last_alerted_at, alert_count, acknowledged_at, acknowledged_by, created_at, updated_at, elsewhere`

func scanIncident(row pgxScanner) (Incident, error) {
	var (
		incident     Incident
		resolvedAt   sql.NullTime
		lastAlerted  sql.NullTime
		acknowledged sql.NullTime
	)
	err := row.Scan(
		&incident.ID,
		&incident.MonitorID,
		&incident.Status,
		&incident.FailureCount,
		&incident.FirstFailureAt,
		&incident.LastFailureAt,
		&resolvedAt,
		&incident.LastError,
		&lastAlerted,
		&incident.AlertCount,
		&acknowledged,
		&incident.AcknowledgedBy,
		&incident.CreatedAt,
		&incident.UpdatedAt,
		&incident.Elsewhere,
	)
	if err != nil {
		return Incident{}, err
	}
	if resolvedAt.Valid {
		incident.ResolvedAt = resolvedAt.Time
	}
	if lastAlerted.Valid {
		incident.LastAlertedAt = lastAlerted.Time
	}
	if acknowledged.Valid {
		incident.AcknowledgedAt = acknowledged.Time
	}
	return incident, nil
}

func upsertIncidentAndAlert(ctx context.Context, tx pgx.Tx, record CheckRecord, monitor Monitor, alertPolicy AlertPolicy, now time.Time) error {
	if record.Success {
		return resolveIncidentAndAlert(ctx, tx, record, monitor, alertPolicy, now)
	}

	lastError := record.Error
	if lastError == "" {
		lastError = fmt.Sprintf("unexpected status code %d", record.StatusCode)
	}

	incident, err := scanIncident(tx.QueryRow(ctx, `
		INSERT INTO incidents (
			id, monitor_id, status, failure_count, first_failure_at, last_failure_at,
			last_error, created_at, updated_at, elsewhere
		)
		VALUES ($1, $2, $3, 1, $4::timestamptz, $4::timestamptz, $5, $6::timestamptz, $6::timestamptz, $7)
		ON CONFLICT (monitor_id) WHERE status = 'open'
		DO UPDATE SET
			failure_count = incidents.failure_count + 1,
			last_failure_at = EXCLUDED.last_failure_at,
			last_error = EXCLUDED.last_error,
			updated_at = EXCLUDED.updated_at,
			elsewhere = COALESCE(EXCLUDED.elsewhere, incidents.elsewhere)
		RETURNING `+incidentColumns, newID("inc"), record.MonitorID, incidentStatusOpen, now, lastError, now, storedPlaces(record.Places)))
	if err != nil {
		return err
	}
	if !alertPolicy.Enabled || !alertPolicy.remindsAgain(incident, now) {
		return nil
	}

	created, err := enqueueAlert(ctx, tx, alertPolicy, AlertPayload{
		EventType:           alertEventIncidentFailure,
		IncidentID:          incident.ID,
		MonitorID:           record.MonitorID,
		URL:                 monitor.URL,
		StatusCode:          record.StatusCode,
		Error:               lastError,
		ConsecutiveFailures: incident.FailureCount,
		AlertNumber:         incident.AlertCount + 1,
		CheckedAt:           record.CheckedAt.UTC(),
		StartedAt:           incident.FirstFailureAt.UTC(),
		Elsewhere:           incident.Elsewhere,
	}, incident.ID+":failure:"+strconv.Itoa(incident.FailureCount), now)
	if err != nil || !created {
		return err
	}

	_, err = tx.Exec(ctx, `
		UPDATE incidents
		SET last_alerted_at = $2::timestamptz,
			alert_count = alert_count + 1,
			updated_at = $2::timestamptz
		WHERE id = $1
	`, incident.ID, now)
	return err
}

// resolveIncidentAndAlert closes the open incident. People who heard that the
// site went down also hear that it is back; a short glitch stays silent.
func resolveIncidentAndAlert(ctx context.Context, tx pgx.Tx, record CheckRecord, monitor Monitor, alertPolicy AlertPolicy, now time.Time) error {
	var (
		incidentID   string
		failureCount int
		alertCount   int
		startedAt    time.Time
	)
	err := tx.QueryRow(ctx, `
		UPDATE incidents
		SET status = $2,
			resolved_at = $3::timestamptz,
			updated_at = $3::timestamptz
		WHERE monitor_id = $1
			AND status = $4
		RETURNING id, failure_count, alert_count, first_failure_at
	`, record.MonitorID, incidentStatusResolved, now, incidentStatusOpen).Scan(&incidentID, &failureCount, &alertCount, &startedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !alertPolicy.Enabled || alertCount == 0 {
		return nil
	}
	_, err = enqueueAlert(ctx, tx, alertPolicy, AlertPayload{
		EventType:           alertEventIncidentRecovery,
		IncidentID:          incidentID,
		MonitorID:           record.MonitorID,
		URL:                 monitor.URL,
		StatusCode:          record.StatusCode,
		ConsecutiveFailures: failureCount,
		CheckedAt:           record.CheckedAt.UTC(),
		StartedAt:           startedAt.UTC(),
		ResolvedAt:          now.UTC(),
	}, incidentID+":recovery", now)
	return err
}

// enqueueAlert stores one event for each channel in the caller's transaction.
// It reports whether at least one event is new.
func enqueueAlert(ctx context.Context, tx pgx.Tx, alertPolicy AlertPolicy, payload AlertPayload, idempotencyKey string, now time.Time) (bool, error) {
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return false, fmt.Errorf("marshal alert outbox payload: %w", err)
	}
	created := false
	for _, channel := range alertPolicy.channels() {
		key := idempotencyKey
		if channel != alertChannelWebhook {
			key += ":" + channel
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO alert_outbox (
				id, idempotency_key, incident_id, monitor_id, event_type, channel, payload,
				status, available_at, created_at, updated_at
			)
			VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7::jsonb, 'pending', $8::timestamptz, $8::timestamptz, $8::timestamptz)
			ON CONFLICT (idempotency_key) DO NOTHING
		`, newID("alert"), key, payload.IncidentID, payload.MonitorID, payload.EventType, channel, payloadJSON, now)
		if err != nil {
			return false, err
		}
		created = created || tag.RowsAffected() > 0
	}
	return created, nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func databaseTime(ctx context.Context, querier pgxQueryRower) (time.Time, error) {
	var now time.Time
	if err := querier.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return time.Time{}, err
	}
	return now.UTC(), nil
}
