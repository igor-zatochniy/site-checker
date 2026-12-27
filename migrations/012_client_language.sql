ALTER TABLE monitors
    ADD COLUMN IF NOT EXISTS client_language TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN monitors.client_language IS
    'Language of the notes and reports for the client, such as uk. Empty until somebody chooses one.';
