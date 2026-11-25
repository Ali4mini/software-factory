package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const (
	// WebAuthnChallengeRegister identifies a WebAuthn registration ceremony challenge.
	WebAuthnChallengeRegister = "register"
	// WebAuthnChallengeLogin identifies a WebAuthn authentication assertion challenge.
	WebAuthnChallengeLogin = "login"
)

var (
	// ErrDuplicateWebAuthnCredential is returned when inserting a credential whose
	// raw credential_id already exists in webauthn_credentials.
	ErrDuplicateWebAuthnCredential = errors.New("store: duplicate webauthn credential")
	// ErrChallengeExpired is returned when consuming a WebAuthn challenge past expires_at.
	ErrChallengeExpired = errors.New("store: webauthn challenge expired")
)

// WebAuthnCredential represents a persisted WebAuthn public-key credential record.
type WebAuthnCredential struct {
	ID              string     `json:"id"`
	ActorID         string     `json:"actor_id"`
	CredentialID    []byte     `json:"credential_id"`
	PublicKey       []byte     `json:"public_key"`
	AttestationType string     `json:"attestation_type"`
	AAGUID          []byte     `json:"aaguid,omitempty"`
	SignCount       uint32     `json:"sign_count"`
	CloneWarning    bool       `json:"clone_warning"`
	Transports      []string   `json:"transports"`
	BackupEligible  bool       `json:"backup_eligible"`
	BackupState     bool       `json:"backup_state"`
	Label           string     `json:"label"`
	CreatedAt       time.Time  `json:"created_at"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
}

// WebAuthnChallenge represents a short-lived WebAuthn ceremony challenge and session state.
type WebAuthnChallenge struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	ActorID     string    `json:"actor_id,omitempty"`
	SessionJSON string    `json:"session_json"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// CreateWebAuthnCredential persists a newly registered WebAuthn credential.
// Duplicate raw credential_id returns ErrDuplicateWebAuthnCredential.
func (s *Store) CreateWebAuthnCredential(ctx context.Context, cred WebAuthnCredential) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	cred.ID = strings.TrimSpace(cred.ID)
	if cred.ID == "" {
		return errors.New("store: webauthn credential id is required")
	}
	cred.ActorID = strings.TrimSpace(cred.ActorID)
	if cred.ActorID == "" {
		return errors.New("store: webauthn credential actor_id is required")
	}
	if len(cred.CredentialID) == 0 {
		return errors.New("store: webauthn credential_id is required")
	}
	if len(cred.PublicKey) == 0 {
		return errors.New("store: webauthn public_key is required")
	}

	if cred.CreatedAt.IsZero() {
		cred.CreatedAt = time.Now().UTC()
	} else {
		cred.CreatedAt = cred.CreatedAt.UTC()
	}
	transportsJSON, err := marshalStringSlice(cred.Transports)
	if err != nil {
		return fmt.Errorf("store: marshal webauthn transports: %w", err)
	}

	var aaguid any
	if len(cred.AAGUID) > 0 {
		aaguid = cred.AAGUID
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO webauthn_credentials (
			id, actor_id, credential_id, public_key, attestation_type, aaguid,
			sign_count, clone_warning, transports_json, backup_eligible, backup_state,
			label, created_at, last_used_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cred.ID,
		cred.ActorID,
		cred.CredentialID,
		cred.PublicKey,
		cred.AttestationType,
		aaguid,
		int64(cred.SignCount),
		boolToInt(cred.CloneWarning),
		transportsJSON,
		boolToInt(cred.BackupEligible),
		boolToInt(cred.BackupState),
		cred.Label,
		formatTime(cred.CreatedAt),
		formatNullTime(cred.LastUsedAt),
	)
	if err != nil {
		if isDuplicateWebAuthnCredentialError(err) {
			return fmt.Errorf("%w", ErrDuplicateWebAuthnCredential)
		}
		return fmt.Errorf("store: create webauthn credential: %w", err)
	}
	return nil
}

// ListWebAuthnCredentials returns persisted WebAuthn credentials ordered chronologically.
// When actorID is non-empty, results are filtered to that actor; otherwise all credentials are returned.
func (s *Store) ListWebAuthnCredentials(ctx context.Context, actorID string) ([]WebAuthnCredential, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	actorID = strings.TrimSpace(actorID)

	var (
		rows *sql.Rows
		err  error
	)
	if actorID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, actor_id, credential_id, public_key, attestation_type, aaguid,
				sign_count, clone_warning, transports_json, backup_eligible, backup_state,
				label, created_at, last_used_at
			FROM webauthn_credentials
			WHERE actor_id = ?
			ORDER BY created_at ASC, id ASC`, actorID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, actor_id, credential_id, public_key, attestation_type, aaguid,
				sign_count, clone_warning, transports_json, backup_eligible, backup_state,
				label, created_at, last_used_at
			FROM webauthn_credentials
			ORDER BY created_at ASC, id ASC`)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list webauthn credentials: %w", err)
	}
	defer rows.Close()

	creds := []WebAuthnCredential{}
	for rows.Next() {
		cred, err := scanWebAuthnCredential(rows)
		if err != nil {
			return nil, err
		}
		creds = append(creds, cred)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate webauthn credentials: %w", err)
	}
	return creds, nil
}

// GetWebAuthnCredentialByID retrieves a persisted WebAuthn credential by its row primary key ID.
func (s *Store) GetWebAuthnCredentialByID(ctx context.Context, id string) (*WebAuthnCredential, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: webauthn credential id is empty", ErrNotFound)
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, actor_id, credential_id, public_key, attestation_type, aaguid,
			sign_count, clone_warning, transports_json, backup_eligible, backup_state,
			label, created_at, last_used_at
		FROM webauthn_credentials
		WHERE id = ?`, id)
	cred, err := scanWebAuthnCredential(row)
	if err != nil {
		return nil, err
	}
	return &cred, nil
}

// GetWebAuthnCredentialByCredentialID retrieves a persisted WebAuthn credential by raw credential_id bytes.
func (s *Store) GetWebAuthnCredentialByCredentialID(ctx context.Context, credentialID []byte) (*WebAuthnCredential, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	if len(credentialID) == 0 {
		return nil, fmt.Errorf("%w: webauthn credential_id is empty", ErrNotFound)
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, actor_id, credential_id, public_key, attestation_type, aaguid,
			sign_count, clone_warning, transports_json, backup_eligible, backup_state,
			label, created_at, last_used_at
		FROM webauthn_credentials
		WHERE credential_id = ?`, credentialID)
	cred, err := scanWebAuthnCredential(row)
	if err != nil {
		return nil, err
	}
	return &cred, nil
}

// UpdateWebAuthnCredentialSignCount updates sign_count, clone_warning, backup_state, and last_used_at
// for the credential identified by id. Returns ErrNotFound if no matching row exists.
func (s *Store) UpdateWebAuthnCredentialSignCount(ctx context.Context, id string, signCount uint32, cloneWarning bool, backupState bool, lastUsedAt time.Time) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: webauthn credential id is empty", ErrNotFound)
	}
	if lastUsedAt.IsZero() {
		lastUsedAt = time.Now().UTC()
	} else {
		lastUsedAt = lastUsedAt.UTC()
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE webauthn_credentials
		SET sign_count = ?,
			clone_warning = ?,
			backup_state = ?,
			last_used_at = ?
		WHERE id = ?`,
		int64(signCount),
		boolToInt(cloneWarning),
		boolToInt(backupState),
		formatTime(lastUsedAt),
		id,
	)
	if err != nil {
		return fmt.Errorf("store: update webauthn credential sign count: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update webauthn credential rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return nil
}

// DeleteWebAuthnCredential removes a WebAuthn credential by its row primary key ID.
// Returns ErrNotFound if no matching credential exists.
func (s *Store) DeleteWebAuthnCredential(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: webauthn credential id is empty", ErrNotFound)
	}

	res, err := s.db.ExecContext(ctx, `DELETE FROM webauthn_credentials WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete webauthn credential: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete webauthn credential rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
	}
	return nil
}

// HasWebAuthnCredentials reports whether at least one WebAuthn credential is stored.
func (s *Store) HasWebAuthnCredentials(ctx context.Context) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("store: database is not initialized")
	}
	var marker int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM webauthn_credentials LIMIT 1`).Scan(&marker)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("store: check webauthn credentials: %w", err)
	}
	return true, nil
}

// SaveWebAuthnChallenge persists a short-lived WebAuthn ceremony challenge.
func (s *Store) SaveWebAuthnChallenge(ctx context.Context, ch WebAuthnChallenge) error {
	if s == nil || s.db == nil {
		return errors.New("store: database is not initialized")
	}
	ch.ID = strings.TrimSpace(ch.ID)
	if ch.ID == "" {
		return errors.New("store: webauthn challenge id is required")
	}
	ch.Kind = strings.TrimSpace(ch.Kind)
	if !isValidWebAuthnChallengeKind(ch.Kind) {
		return fmt.Errorf("store: invalid webauthn challenge kind %q", ch.Kind)
	}
	if strings.TrimSpace(ch.SessionJSON) == "" {
		return errors.New("store: webauthn challenge session_json is required")
	}
	if ch.ExpiresAt.IsZero() {
		return errors.New("store: webauthn challenge expires_at is required")
	}
	if ch.CreatedAt.IsZero() {
		ch.CreatedAt = time.Now().UTC()
	} else {
		ch.CreatedAt = ch.CreatedAt.UTC()
	}
	ch.ExpiresAt = ch.ExpiresAt.UTC()

	if err := s.pruneExpiredWebAuthnChallenges(ctx, time.Now().UTC()); err != nil {
		return err
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO webauthn_challenges (
			id, kind, actor_id, session_json, expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?)`,
		ch.ID,
		ch.Kind,
		strings.TrimSpace(ch.ActorID),
		ch.SessionJSON,
		formatTime(ch.ExpiresAt),
		formatTime(ch.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: save webauthn challenge: %w", err)
	}
	return nil
}

// ConsumeWebAuthnChallenge atomically reads and deletes a challenge by ID.
// If expectedKind is non-empty, it must match the stored challenge kind.
// Expired challenges (expires_at <= now) are deleted and rejected with ErrChallengeExpired.
func (s *Store) ConsumeWebAuthnChallenge(ctx context.Context, id string, expectedKind string) (*WebAuthnChallenge, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("store: database is not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: webauthn challenge id is empty", ErrNotFound)
	}
	expectedKind = strings.TrimSpace(expectedKind)
	if expectedKind != "" && !isValidWebAuthnChallengeKind(expectedKind) {
		return nil, fmt.Errorf("store: invalid expected webauthn challenge kind %q", expectedKind)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin consume webauthn challenge: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var (
		ch           WebAuthnChallenge
		expiresAtStr string
		createdAtStr string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT id, kind, actor_id, session_json, expires_at, created_at
		FROM webauthn_challenges
		WHERE id = ?`, id).Scan(
		&ch.ID,
		&ch.Kind,
		&ch.ActorID,
		&ch.SessionJSON,
		&expiresAtStr,
		&createdAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return nil, fmt.Errorf("store: read webauthn challenge: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE id = ?`, id); err != nil {
		return nil, fmt.Errorf("store: delete webauthn challenge: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit consume webauthn challenge: %w", err)
	}

	ch.ExpiresAt, err = parseTime(expiresAtStr)
	if err != nil {
		return nil, fmt.Errorf("store: parse webauthn challenge expires_at: %w", err)
	}
	ch.CreatedAt, err = parseTime(createdAtStr)
	if err != nil {
		return nil, fmt.Errorf("store: parse webauthn challenge created_at: %w", err)
	}

	if expectedKind != "" && ch.Kind != expectedKind {
		return nil, fmt.Errorf("store: webauthn challenge kind mismatch: expected %q, got %q", expectedKind, ch.Kind)
	}
	if !ch.ExpiresAt.After(time.Now().UTC()) {
		return nil, fmt.Errorf("%w: id %s", ErrChallengeExpired, ch.ID)
	}

	return &ch, nil
}

func (s *Store) pruneExpiredWebAuthnChallenges(ctx context.Context, now time.Time) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, expires_at FROM webauthn_challenges`)
	if err != nil {
		return fmt.Errorf("store: list webauthn challenges for pruning: %w", err)
	}
	defer rows.Close()

	var expiredIDs []string
	for rows.Next() {
		var id, expiresAtStr string
		if err := rows.Scan(&id, &expiresAtStr); err != nil {
			return fmt.Errorf("store: scan webauthn challenge for pruning: %w", err)
		}
		exp, err := parseTime(expiresAtStr)
		if err != nil || !exp.After(now) {
			expiredIDs = append(expiredIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: iterate webauthn challenges for pruning: %w", err)
	}

	for _, id := range expiredIDs {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM webauthn_challenges WHERE id = ?`, id); err != nil {
			return fmt.Errorf("store: prune expired webauthn challenge: %w", err)
		}
	}
	return nil
}

func scanWebAuthnCredential(row rowScanner) (WebAuthnCredential, error) {
	var (
		cred           WebAuthnCredential
		signCount      int64
		cloneWarning   int
		transportsJSON string
		backupEligible int
		backupState    int
		createdAtStr   string
		lastUsedAtStr  sql.NullString
	)
	err := row.Scan(
		&cred.ID,
		&cred.ActorID,
		&cred.CredentialID,
		&cred.PublicKey,
		&cred.AttestationType,
		&cred.AAGUID,
		&signCount,
		&cloneWarning,
		&transportsJSON,
		&backupEligible,
		&backupState,
		&cred.Label,
		&createdAtStr,
		&lastUsedAtStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return WebAuthnCredential{}, fmt.Errorf("%w: %w", ErrNotFound, sql.ErrNoRows)
		}
		return WebAuthnCredential{}, fmt.Errorf("store: scan webauthn credential: %w", err)
	}

	if signCount < 0 {
		signCount = 0
	}
	cred.SignCount = uint32(signCount)
	cred.CloneWarning = cloneWarning != 0
	cred.BackupEligible = backupEligible != 0
	cred.BackupState = backupState != 0

	if transportsJSON == "" {
		cred.Transports = []string{}
	} else if err := json.Unmarshal([]byte(transportsJSON), &cred.Transports); err != nil {
		return WebAuthnCredential{}, fmt.Errorf("store: unmarshal webauthn transports: %w", err)
	}
	if cred.Transports == nil {
		cred.Transports = []string{}
	}

	cred.CreatedAt, err = parseTime(createdAtStr)
	if err != nil {
		return WebAuthnCredential{}, fmt.Errorf("store: parse webauthn credential created_at: %w", err)
	}
	cred.LastUsedAt, err = parseNullTime(lastUsedAtStr)
	if err != nil {
		return WebAuthnCredential{}, fmt.Errorf("store: parse webauthn credential last_used_at: %w", err)
	}

	return cred, nil
}

func isValidWebAuthnChallengeKind(kind string) bool {
	return kind == WebAuthnChallengeRegister || kind == WebAuthnChallengeLogin
}

func isDuplicateWebAuthnCredentialError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqliteConstraintUnique {
		return strings.Contains(err.Error(), "webauthn_credentials.credential_id")
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed: webauthn_credentials.credential_id")
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
