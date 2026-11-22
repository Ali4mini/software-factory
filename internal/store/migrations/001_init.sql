CREATE TABLE runs (
  id                TEXT PRIMARY KEY,
  issue_number      INTEGER NOT NULL UNIQUE,
  issue_title       TEXT NOT NULL,
  issue_url         TEXT NOT NULL,
  branch            TEXT NOT NULL,
  pr_number         INTEGER,
  pr_url            TEXT,
  status            TEXT NOT NULL, -- queued|running|waiting_human|preempted|merged|held_for_human|failed|cancelled
  current_step      TEXT NOT NULL, -- spec|build|verify|review|release
  current_tier      INTEGER NOT NULL DEFAULT 0,
  attempt_count     INTEGER NOT NULL DEFAULT 0,
  risk_level        TEXT NOT NULL DEFAULT 'low', -- low|high
  risk_reasons_json TEXT NOT NULL DEFAULT '[]',
  parent_run_id     TEXT,
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL,
  finished_at       TEXT
);

CREATE TABLE steps (
  id                 TEXT PRIMARY KEY,
  run_id             TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  step_name          TEXT NOT NULL, -- spec|build|verify|review|release
  tier_index         INTEGER NOT NULL DEFAULT 0,
  round              INTEGER NOT NULL DEFAULT 1,
  status             TEXT NOT NULL, -- pending|running|completed|failed|preempted|waiting_human
  harness            TEXT NOT NULL DEFAULT '',
  model              TEXT NOT NULL DEFAULT '',
  tokens_in          INTEGER NOT NULL DEFAULT 0,
  tokens_out         INTEGER NOT NULL DEFAULT 0,
  estimated_cost_usd REAL NOT NULL DEFAULT 0,
  started_at         TEXT NOT NULL,
  finished_at        TEXT,
  summary_json       TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE events (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id       TEXT,
  step_id      TEXT,
  event_type   TEXT NOT NULL,
  actor_type   TEXT NOT NULL, -- human|agent|plugin|system
  actor_id     TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '{}',
  created_at   TEXT NOT NULL
);

CREATE TABLE artifacts (
  id            TEXT PRIMARY KEY,
  run_id        TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  step_id       TEXT REFERENCES steps(id) ON DELETE SET NULL,
  kind          TEXT NOT NULL, -- spec|diff|verify_log|review_report|risk_report|pr_body|retro_report
  content_path  TEXT NOT NULL,
  sha256        TEXT NOT NULL,
  metadata_json TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL
);

CREATE TABLE runtime_knobs (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE poll_state (
  source_name TEXT PRIMARY KEY,
  etag        TEXT NOT NULL DEFAULT '',
  last_cursor TEXT NOT NULL DEFAULT '',
  updated_at  TEXT NOT NULL
);

CREATE TABLE retro_actions (
  id           TEXT PRIMARY KEY,
  pattern_hash TEXT NOT NULL,
  occurrences  INTEGER NOT NULL,
  action_type  TEXT NOT NULL, -- project_pr|project_issue|core_issue
  target_url   TEXT NOT NULL,
  created_at   TEXT NOT NULL
);

CREATE TABLE benchmark_runs (
  id                TEXT PRIMARY KEY,
  role              TEXT NOT NULL,
  candidate_harness TEXT NOT NULL,
  candidate_model   TEXT NOT NULL,
  source_run_id     TEXT NOT NULL REFERENCES runs(id),
  score             REAL NOT NULL,
  metrics_json      TEXT NOT NULL DEFAULT '{}',
  created_at        TEXT NOT NULL
);

CREATE INDEX idx_runs_status ON runs(status);
CREATE INDEX idx_steps_run_id ON steps(run_id, started_at);
CREATE INDEX idx_events_run_id ON events(run_id, id);
CREATE INDEX idx_events_type_created ON events(event_type, created_at);
CREATE INDEX idx_artifacts_run_id ON artifacts(run_id, kind);
