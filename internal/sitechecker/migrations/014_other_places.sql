ALTER TABLE monitors
    ADD COLUMN IF NOT EXISTS only_here_since TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS only_here_error TEXT NOT NULL DEFAULT '';

ALTER TABLE check_results
    ADD COLUMN IF NOT EXISTS elsewhere BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE incidents
    ADD COLUMN IF NOT EXISTS elsewhere JSONB;

ALTER TABLE alert_outbox
    DROP CONSTRAINT IF EXISTS alert_outbox_event_type_check;

ALTER TABLE alert_outbox
    ADD CONSTRAINT alert_outbox_event_type_check
        CHECK (event_type IN (
            'incident.failure', 'incident.recovery',
            'certificate.expiring', 'domain.expiring', 'response.slow', 'response.recovery',
            'access.lost', 'access.restored'
        ));

COMMENT ON COLUMN monitors.only_here_since IS
    'Set while other places open the site and this program does not.';
COMMENT ON COLUMN check_results.elsewhere IS
    'The answer came to other places, because the site did not open from here.';
COMMENT ON COLUMN incidents.elsewhere IS
    'How the site looked from other places. Null if nobody asked them.';
