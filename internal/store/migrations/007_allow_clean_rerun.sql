-- Allow multiple historical runs per issue_number (for clean re-runs) while
-- still preventing concurrent active runs for the same issue.
CREATE TABLE runs_new (
  id                TEXT PRIMARY KEY,
  issue_number      INTEGER NOT NULL,
  issue_title       TEXT NOT NULL,
  issue_url         TEXT NOT NULL,
  branch            TEXT NOT NULL,
  pr_number         INTEGER,
  pr_url            TEXT,
  status            TEXT NOT NULL,
  current_step      TEXT NOT NULL,
  current_tier      INTEGER NOT NULL DEFAULT 0,
  attempt_count     INTEGER NOT NULL DEFAULT 0,
  risk_level        TEXT NOT NULL DEFAULT 'low',
  risk_reasons_json TEXT NOT NULL DEFAULT '[]',
  parent_run_id     TEXT,
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL,
  finished_at       TEXT,
  sandbox_mode      TEXT NOT NULL DEFAULT ''
);

INSERT INTO runs_new (
  id, issue_number, issue_title, issue_url, branch,
  pr_number, pr_url, status, current_step, current_tier,
  attempt_count, risk_level, risk_reasons_json, parent_run_id,
  created_at, updated_at, finished_at, sandbox_mode
)
SELECT
  id, issue_number, issue_title, issue_url, branch,
  pr_number, pr_url, status, current_step, current_tier,
  attempt_count, risk_level, risk_reasons_json, parent_run_id,
  created_at, updated_at, finished_at, sandbox_mode
FROM runs;

DROP TABLE runs;
ALTER TABLE runs_new RENAME TO runs;

CREATE INDEX idx_runs_status ON runs(status);
CREATE INDEX idx_runs_issue_number ON runs(issue_number);
CREATE UNIQUE INDEX idx_runs_active_issue ON runs(issue_number)
  WHERE status NOT IN ('failed', 'cancelled', 'merged', 'superseded');

CREATE TRIGGER trg_runs_delete_artifacts
AFTER DELETE ON runs
FOR EACH ROW
BEGIN
  DELETE FROM artifacts WHERE run_id = OLD.id;
END;
