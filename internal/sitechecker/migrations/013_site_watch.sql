ALTER TABLE monitors
    ADD COLUMN IF NOT EXISTS expected_text TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS slow_after_ms INTEGER NOT NULL DEFAULT 3000,
    ADD COLUMN IF NOT EXISTS slow_since TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS certificate_issued_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS certificate_expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS domain TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS domain_expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS domain_checked_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS domain_lookup_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS sent_warnings JSONB NOT NULL DEFAULT '{}';

CREATE INDEX IF NOT EXISTS monitors_domain_lookup_idx
    ON monitors (domain_lookup_at, id)
    WHERE enabled;

-- A warning about a certificate, a domain, or slow answers has no incident.
ALTER TABLE alert_outbox
    ALTER COLUMN incident_id DROP NOT NULL;

ALTER TABLE alert_outbox
    DROP CONSTRAINT IF EXISTS alert_outbox_event_type_check;

ALTER TABLE alert_outbox
    ADD CONSTRAINT alert_outbox_event_type_check
        CHECK (event_type IN (
            'incident.failure', 'incident.recovery',
            'certificate.expiring', 'domain.expiring', 'response.slow', 'response.recovery'
        ));

COMMENT ON COLUMN monitors.expected_text IS
    'Text that has to be on the page. Empty means that any page is fine.';
COMMENT ON COLUMN monitors.slow_since IS
    'Set while most answers take longer than slow_after_ms.';
COMMENT ON COLUMN monitors.domain_expires_at IS
    'End of the registration of the domain. Null if the registry does not tell it.';
COMMENT ON COLUMN monitors.sent_warnings IS
    'The last warnings about this site, so that nobody gets the same message twice.';
