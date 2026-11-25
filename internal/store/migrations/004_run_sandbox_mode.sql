-- Record which sandbox execution mode ("host" or "container") each run executed in.
ALTER TABLE runs ADD COLUMN sandbox_mode TEXT NOT NULL DEFAULT '';
