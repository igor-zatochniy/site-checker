ALTER TABLE incidents
    ADD COLUMN IF NOT EXISTS acknowledged_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS acknowledged_by TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN incidents.acknowledged_at IS
    'Somebody takes care of this incident. No reminders after this time; the message that the site is back still goes out.';
