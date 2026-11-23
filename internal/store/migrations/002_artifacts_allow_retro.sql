CREATE TABLE artifacts_new (
  id            TEXT PRIMARY KEY,
  run_id        TEXT NOT NULL,
  step_id       TEXT REFERENCES steps(id) ON DELETE SET NULL,
  kind          TEXT NOT NULL, -- spec|diff|verify_log|review_report|risk_report|pr_body|retro_report|raw_output
  content_path  TEXT NOT NULL,
  sha256        TEXT NOT NULL,
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL
);

INSERT INTO artifacts_new (id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at)
SELECT id, run_id, step_id, kind, content_path, sha256, metadata_json, created_at FROM artifacts;

DROP TABLE artifacts;
ALTER TABLE artifacts_new RENAME TO artifacts;

CREATE INDEX idx_artifacts_run_id ON artifacts(run_id, kind);
CREATE INDEX idx_artifacts_step_id ON artifacts(step_id);

CREATE TRIGGER trg_runs_delete_artifacts
AFTER DELETE ON runs
BEGIN
  DELETE FROM artifacts WHERE run_id = OLD.id;
END;
