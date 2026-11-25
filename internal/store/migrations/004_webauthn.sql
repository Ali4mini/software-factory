CREATE TABLE webauthn_credentials (
  id               TEXT PRIMARY KEY,
  actor_id         TEXT NOT NULL,
  credential_id    BLOB NOT NULL UNIQUE,
  public_key       BLOB NOT NULL,
  attestation_type TEXT NOT NULL DEFAULT '',
  aaguid           BLOB,
  sign_count       INTEGER NOT NULL DEFAULT 0,
  clone_warning    INTEGER NOT NULL DEFAULT 0,
  transports_json  TEXT NOT NULL DEFAULT '[]',
  backup_eligible  INTEGER NOT NULL DEFAULT 0,
  backup_state     INTEGER NOT NULL DEFAULT 0,
  label            TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  last_used_at     TEXT
);

CREATE TABLE webauthn_challenges (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL CHECK(kind IN ('register', 'login')),
  actor_id     TEXT NOT NULL DEFAULT '',
  session_json TEXT NOT NULL,
  expires_at   TEXT NOT NULL,
  created_at   TEXT NOT NULL
);

CREATE INDEX idx_webauthn_credentials_actor_id ON webauthn_credentials(actor_id, created_at);
CREATE INDEX idx_webauthn_challenges_expires_at ON webauthn_challenges(expires_at);
