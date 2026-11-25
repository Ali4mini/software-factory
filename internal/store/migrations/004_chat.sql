CREATE TABLE chat_sessions (
  id                 TEXT PRIMARY KEY,
  title              TEXT NOT NULL,
  actor_id           TEXT NOT NULL,
  harness_session_id TEXT NOT NULL DEFAULT '',
  created_at         TEXT NOT NULL,
  updated_at         TEXT NOT NULL
);

CREATE TABLE chat_messages (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id     TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
  role           TEXT NOT NULL, -- user|assistant
  content        TEXT NOT NULL,
  citations_json TEXT NOT NULL DEFAULT '[]',
  model          TEXT NOT NULL DEFAULT '',
  tokens_in      INTEGER NOT NULL DEFAULT 0,
  tokens_out     INTEGER NOT NULL DEFAULT 0,
  created_at     TEXT NOT NULL
);

CREATE INDEX idx_chat_sessions_updated ON chat_sessions(updated_at DESC, id ASC);
CREATE INDEX idx_chat_messages_session_id ON chat_messages(session_id, id);
