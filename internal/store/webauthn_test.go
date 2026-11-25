package store_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestStore_WebAuthnMigrationApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	var version string
	if err := s.DB().QueryRowContext(ctx, `SELECT version FROM schema_migrations WHERE version = '004_webauthn.sql'`).Scan(&version); err != nil {
		t.Fatalf("expected 004_webauthn.sql in schema_migrations: %v", err)
	}

	for _, table := range []string{"webauthn_credentials", "webauthn_challenges"} {
		var name string
		if err := s.DB().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name); err != nil {
			t.Fatalf("expected table %s to exist: %v", table, err)
		}
	}
}

func TestStore_WebAuthnCredentialLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	// Initially no credentials exist.
	has, err := s.HasWebAuthnCredentials(ctx)
	if err != nil {
		t.Fatalf("HasWebAuthnCredentials() failed: %v", err)
	}
	if has {
		t.Fatal("expected HasWebAuthnCredentials() = false initially")
	}

	emptyList, err := s.ListWebAuthnCredentials(ctx, "")
	if err != nil {
		t.Fatalf("ListWebAuthnCredentials() failed: %v", err)
	}
	if len(emptyList) != 0 {
		t.Fatalf("expected 0 credentials, got %d", len(emptyList))
	}

	t1 := time.Date(2026, 11, 25, 10, 0, 0, 123456789, time.UTC)
	cred1 := store.WebAuthnCredential{
		ID:              "cred-row-1",
		ActorID:         "alice",
		CredentialID:    []byte{0x01, 0x02, 0x03, 0x04},
		PublicKey:       []byte{0xa5, 0x01, 0x02, 0x03},
		AttestationType: "none",
		AAGUID:          []byte{0x10, 0x20, 0x30, 0x40},
		SignCount:       7,
		CloneWarning:    false,
		Transports:      []string{"usb", "nfc"},
		BackupEligible:  true,
		BackupState:     false,
		Label:           "YubiKey 5C",
		CreatedAt:       t1,
	}
	if err := s.CreateWebAuthnCredential(ctx, cred1); err != nil {
		t.Fatalf("CreateWebAuthnCredential(cred1) failed: %v", err)
	}

	has, err = s.HasWebAuthnCredentials(ctx)
	if err != nil {
		t.Fatalf("HasWebAuthnCredentials() failed: %v", err)
	}
	if !has {
		t.Fatal("expected HasWebAuthnCredentials() = true after insert")
	}

	// Duplicate credential_id maps to ErrDuplicateWebAuthnCredential.
	dupCredID := cred1
	dupCredID.ID = "cred-row-dup-cid"
	err = s.CreateWebAuthnCredential(ctx, dupCredID)
	if !errors.Is(err, store.ErrDuplicateWebAuthnCredential) {
		t.Fatalf("expected ErrDuplicateWebAuthnCredential, got %v", err)
	}

	// Duplicate primary key id must NOT be misclassified as ErrDuplicateWebAuthnCredential.
	dupPrimaryID := cred1
	dupPrimaryID.CredentialID = []byte{0x99, 0x98}
	err = s.CreateWebAuthnCredential(ctx, dupPrimaryID)
	if err == nil || errors.Is(err, store.ErrDuplicateWebAuthnCredential) {
		t.Fatalf("expected non-ErrDuplicateWebAuthnCredential error for duplicate primary key, got %v", err)
	}

	// Second credential for a different actor with nil AAGUID & nil Transports.
	t2 := t1.Add(5 * time.Minute)
	cred2 := store.WebAuthnCredential{
		ID:           "cred-row-2",
		ActorID:      "bob",
		CredentialID: []byte{0x05, 0x06, 0x07, 0x08},
		PublicKey:    []byte{0xb1, 0xb2},
		Label:        "Touch ID",
		CreatedAt:    t2,
	}
	if err := s.CreateWebAuthnCredential(ctx, cred2); err != nil {
		t.Fatalf("CreateWebAuthnCredential(cred2) failed: %v", err)
	}

	// GetWebAuthnCredentialByID verifies all fields round-trip.
	got1, err := s.GetWebAuthnCredentialByID(ctx, "cred-row-1")
	if err != nil {
		t.Fatalf("GetWebAuthnCredentialByID(cred-row-1) failed: %v", err)
	}
	if got1.ActorID != "alice" ||
		!bytes.Equal(got1.CredentialID, cred1.CredentialID) ||
		!bytes.Equal(got1.PublicKey, cred1.PublicKey) ||
		got1.AttestationType != "none" ||
		!bytes.Equal(got1.AAGUID, cred1.AAGUID) ||
		got1.SignCount != 7 ||
		got1.CloneWarning != false ||
		len(got1.Transports) != 2 || got1.Transports[0] != "usb" || got1.Transports[1] != "nfc" ||
		!got1.BackupEligible ||
		got1.BackupState ||
		got1.Label != "YubiKey 5C" ||
		!got1.CreatedAt.Equal(t1) ||
		got1.LastUsedAt != nil {
		t.Fatalf("unexpected cred1 round-trip: %+v", got1)
	}

	// GetWebAuthnCredentialByCredentialID also resolves the row.
	gotByCID, err := s.GetWebAuthnCredentialByCredentialID(ctx, cred1.CredentialID)
	if err != nil {
		t.Fatalf("GetWebAuthnCredentialByCredentialID() failed: %v", err)
	}
	if gotByCID.ID != "cred-row-1" {
		t.Fatalf("expected cred-row-1, got %q", gotByCID.ID)
	}

	// GetWebAuthnCredentialByID returns ErrNotFound for missing or empty ID.
	if _, err := s.GetWebAuthnCredentialByID(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing ID, got %v", err)
	}
	if _, err := s.GetWebAuthnCredentialByID(ctx, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for empty ID, got %v", err)
	}
	if _, err := s.GetWebAuthnCredentialByCredentialID(ctx, []byte{0xff}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing credential_id, got %v", err)
	}

	// ListWebAuthnCredentials with empty actorID returns all ordered by created_at ASC.
	allCreds, err := s.ListWebAuthnCredentials(ctx, "")
	if err != nil {
		t.Fatalf("ListWebAuthnCredentials('') failed: %v", err)
	}
	if len(allCreds) != 2 || allCreds[0].ID != "cred-row-1" || allCreds[1].ID != "cred-row-2" {
		t.Fatalf("unexpected allCreds: %+v", allCreds)
	}
	if allCreds[1].Transports == nil || len(allCreds[1].Transports) != 0 {
		t.Fatalf("expected empty non-nil Transports slice for cred2, got %#v", allCreds[1].Transports)
	}

	// ListWebAuthnCredentials filtered by actorID.
	aliceCreds, err := s.ListWebAuthnCredentials(ctx, "alice")
	if err != nil {
		t.Fatalf("ListWebAuthnCredentials('alice') failed: %v", err)
	}
	if len(aliceCreds) != 1 || aliceCreds[0].ID != "cred-row-1" {
		t.Fatalf("unexpected aliceCreds: %+v", aliceCreds)
	}

	// UpdateWebAuthnCredentialSignCount updates sign_count, clone_warning, backup_state, and last_used_at.
	usedAt := t1.Add(10 * time.Minute)
	if err := s.UpdateWebAuthnCredentialSignCount(ctx, "cred-row-1", 42, true, true, usedAt); err != nil {
		t.Fatalf("UpdateWebAuthnCredentialSignCount() failed: %v", err)
	}
	updated, err := s.GetWebAuthnCredentialByID(ctx, "cred-row-1")
	if err != nil {
		t.Fatalf("GetWebAuthnCredentialByID() after update failed: %v", err)
	}
	if updated.SignCount != 42 || !updated.CloneWarning || !updated.BackupState {
		t.Fatalf("unexpected updated fields: %+v", updated)
	}
	if updated.LastUsedAt == nil || !updated.LastUsedAt.Equal(usedAt) {
		t.Fatalf("expected LastUsedAt=%v, got %v", usedAt, updated.LastUsedAt)
	}

	// UpdateWebAuthnCredentialSignCount returns ErrNotFound for unknown ID.
	if err := s.UpdateWebAuthnCredentialSignCount(ctx, "missing", 1, false, false, usedAt); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on update missing, got %v", err)
	}

	// DeleteWebAuthnCredential removes row and returns ErrNotFound for missing.
	if err := s.DeleteWebAuthnCredential(ctx, "cred-row-1"); err != nil {
		t.Fatalf("DeleteWebAuthnCredential(cred-row-1) failed: %v", err)
	}
	if _, err := s.GetWebAuthnCredentialByID(ctx, "cred-row-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := s.DeleteWebAuthnCredential(ctx, "cred-row-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}

	// Delete remaining credential -> HasWebAuthnCredentials returns false.
	if err := s.DeleteWebAuthnCredential(ctx, "cred-row-2"); err != nil {
		t.Fatalf("DeleteWebAuthnCredential(cred-row-2) failed: %v", err)
	}
	has, err = s.HasWebAuthnCredentials(ctx)
	if err != nil {
		t.Fatalf("HasWebAuthnCredentials() failed: %v", err)
	}
	if has {
		t.Fatal("expected HasWebAuthnCredentials() = false after deleting all credentials")
	}
}

func TestStore_WebAuthnCredentialValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	cases := []struct {
		name string
		cred store.WebAuthnCredential
	}{
		{
			name: "missing id",
			cred: store.WebAuthnCredential{ActorID: "alice", CredentialID: []byte{1}, PublicKey: []byte{2}},
		},
		{
			name: "missing actor_id",
			cred: store.WebAuthnCredential{ID: "c1", CredentialID: []byte{1}, PublicKey: []byte{2}},
		},
		{
			name: "missing credential_id",
			cred: store.WebAuthnCredential{ID: "c1", ActorID: "alice", PublicKey: []byte{2}},
		},
		{
			name: "missing public_key",
			cred: store.WebAuthnCredential{ID: "c1", ActorID: "alice", CredentialID: []byte{1}},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if err := s.CreateWebAuthnCredential(ctx, tc.cred); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestStore_WebAuthnChallengeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	now := time.Now().UTC()
	ch := store.WebAuthnChallenge{
		ID:          "chal-reg-1",
		Kind:        store.WebAuthnChallengeRegister,
		ActorID:     "alice",
		SessionJSON: `{"challenge":"abc","user_id":"YWxpY2U"}`,
		ExpiresAt:   now.Add(5 * time.Minute),
		CreatedAt:   now,
	}
	if err := s.SaveWebAuthnChallenge(ctx, ch); err != nil {
		t.Fatalf("SaveWebAuthnChallenge() failed: %v", err)
	}

	// Consume returns the challenge and deletes it atomically.
	got, err := s.ConsumeWebAuthnChallenge(ctx, "chal-reg-1", store.WebAuthnChallengeRegister)
	if err != nil {
		t.Fatalf("ConsumeWebAuthnChallenge() failed: %v", err)
	}
	if got.ID != ch.ID || got.Kind != ch.Kind || got.ActorID != ch.ActorID || got.SessionJSON != ch.SessionJSON {
		t.Fatalf("unexpected challenge returned: %+v", got)
	}
	if !got.ExpiresAt.Equal(ch.ExpiresAt) || !got.CreatedAt.Equal(ch.CreatedAt) {
		t.Fatalf("unexpected challenge timestamps: %+v", got)
	}

	// Second consume must fail with ErrNotFound (single-use).
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-reg-1", store.WebAuthnChallengeRegister); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second consume, got %v", err)
	}

	// Unknown challenge returns ErrNotFound.
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "does-not-exist", store.WebAuthnChallengeLogin); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown challenge, got %v", err)
	}

	// Expired challenge is rejected with ErrChallengeExpired and deleted.
	expired := store.WebAuthnChallenge{
		ID:          "chal-expired",
		Kind:        store.WebAuthnChallengeLogin,
		SessionJSON: `{"challenge":"xyz"}`,
		ExpiresAt:   now.Add(-1 * time.Second),
		CreatedAt:   now.Add(-6 * time.Minute),
	}
	if err := s.SaveWebAuthnChallenge(ctx, expired); err != nil {
		t.Fatalf("SaveWebAuthnChallenge(expired) failed: %v", err)
	}
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-expired", store.WebAuthnChallengeLogin); !errors.Is(err, store.ErrChallengeExpired) {
		t.Fatalf("expected ErrChallengeExpired, got %v", err)
	}
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-expired", store.WebAuthnChallengeLogin); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected expired challenge to be deleted after consume attempt, got %v", err)
	}

	// Kind mismatch rejects and consumes the challenge.
	mismatch := store.WebAuthnChallenge{
		ID:          "chal-mismatch",
		Kind:        store.WebAuthnChallengeRegister,
		ActorID:     "alice",
		SessionJSON: `{"challenge":"mism"}`,
		ExpiresAt:   now.Add(5 * time.Minute),
	}
	if err := s.SaveWebAuthnChallenge(ctx, mismatch); err != nil {
		t.Fatalf("SaveWebAuthnChallenge(mismatch) failed: %v", err)
	}
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-mismatch", store.WebAuthnChallengeLogin); err == nil {
		t.Fatal("expected error when consuming register challenge as login")
	}
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-mismatch", store.WebAuthnChallengeRegister); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected challenge to be consumed on mismatch attempt, got %v", err)
	}
}

func TestStore_WebAuthnChallengeValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now().UTC()

	cases := []struct {
		name string
		ch   store.WebAuthnChallenge
	}{
		{
			name: "missing id",
			ch:   store.WebAuthnChallenge{Kind: store.WebAuthnChallengeLogin, SessionJSON: "{}", ExpiresAt: now.Add(time.Minute)},
		},
		{
			name: "invalid kind",
			ch:   store.WebAuthnChallenge{ID: "c1", Kind: "other", SessionJSON: "{}", ExpiresAt: now.Add(time.Minute)},
		},
		{
			name: "missing session_json",
			ch:   store.WebAuthnChallenge{ID: "c1", Kind: store.WebAuthnChallengeLogin, ExpiresAt: now.Add(time.Minute)},
		},
		{
			name: "missing expires_at",
			ch:   store.WebAuthnChallenge{ID: "c1", Kind: store.WebAuthnChallengeLogin, SessionJSON: "{}"},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SaveWebAuthnChallenge(ctx, tc.ch); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestStore_WebAuthnChallengeConcurrentConsume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	if err := s.SaveWebAuthnChallenge(ctx, store.WebAuthnChallenge{
		ID:          "chal-race",
		Kind:        store.WebAuthnChallengeLogin,
		SessionJSON: `{"challenge":"race"}`,
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveWebAuthnChallenge() failed: %v", err)
	}

	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			_, err := s.ConsumeWebAuthnChallenge(ctx, "chal-race", store.WebAuthnChallengeLogin)
			results <- err
		}()
	}
	wg.Wait()
	close(results)

	var successes, notFounds int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, store.ErrNotFound):
			notFounds++
		default:
			t.Fatalf("unexpected error from concurrent ConsumeWebAuthnChallenge: %v", err)
		}
	}
	if successes != 1 || notFounds != workers-1 {
		t.Fatalf("expected exactly 1 success and %d ErrNotFound, got successes=%d notFounds=%d", workers-1, successes, notFounds)
	}
}

func TestStore_WebAuthnChallengeLazyPruning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now().UTC()

	// Save an already-expired challenge.
	if err := s.SaveWebAuthnChallenge(ctx, store.WebAuthnChallenge{
		ID:          "chal-old-expired",
		Kind:        store.WebAuthnChallengeLogin,
		SessionJSON: `{"challenge":"old"}`,
		ExpiresAt:   now.Add(-2 * time.Minute),
		CreatedAt:   now.Add(-7 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveWebAuthnChallenge(expired) failed: %v", err)
	}

	// Saving a new challenge lazily prunes expired challenges.
	if err := s.SaveWebAuthnChallenge(ctx, store.WebAuthnChallenge{
		ID:          "chal-fresh",
		Kind:        store.WebAuthnChallengeLogin,
		SessionJSON: `{"challenge":"fresh"}`,
		ExpiresAt:   now.Add(5 * time.Minute),
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("SaveWebAuthnChallenge(fresh) failed: %v", err)
	}

	// Expired challenge should already be gone (ErrNotFound, not ErrChallengeExpired).
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-old-expired", store.WebAuthnChallengeLogin); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected pruned challenge to return ErrNotFound, got %v", err)
	}
	// Fresh challenge remains intact.
	if _, err := s.ConsumeWebAuthnChallenge(ctx, "chal-fresh", store.WebAuthnChallengeLogin); err != nil {
		t.Fatalf("expected fresh challenge to be preserved, got %v", err)
	}
}
