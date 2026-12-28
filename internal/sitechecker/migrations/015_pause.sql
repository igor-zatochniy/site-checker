ALTER TABLE monitors
    ADD COLUMN IF NOT EXISTS resume_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_monitors_resume_at
    ON monitors (resume_at)
    WHERE resume_at IS NOT NULL;

COMMENT ON COLUMN monitors.resume_at IS
    'Set during a pause that ends by itself.';
