ALTER TABLE alert_outbox
    ADD COLUMN IF NOT EXISTS channel TEXT NOT NULL DEFAULT 'webhook'
        CHECK (channel IN ('webhook', 'telegram'));

ALTER TABLE alert_outbox
    DROP CONSTRAINT IF EXISTS alert_outbox_event_type_check;

ALTER TABLE alert_outbox
    ADD CONSTRAINT alert_outbox_event_type_check
        CHECK (event_type IN ('incident.failure', 'incident.recovery'));

COMMENT ON COLUMN alert_outbox.channel IS
    'Delivery channel. Each channel has its own event, so a retry in one never repeats a message in another.';
