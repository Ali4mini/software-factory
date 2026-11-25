package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	maxWebAuthnBodyBytes = 1 << 20 // 1 MiB
	webauthnChallengeTTL = 5 * time.Minute
	defaultRPDisplayName = "Software Factory"
)

// WebAuthnCredentialMetadata exposes non-sensitive WebAuthn passkey metadata
// for dashboard credential management.
type WebAuthnCredentialMetadata struct {
	ID             string     `json:"id"`
	ActorID        string     `json:"actor_id"`
	Label          string     `json:"label"`
	Transports     []string   `json:"transports"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
}

// WebAuthnCredentialsResponse is returned by GET /api/v1/auth/webauthn/credentials.
type WebAuthnCredentialsResponse struct {
	Credentials []WebAuthnCredentialMetadata `json:"credentials"`
}

type webauthnStatusResponse struct {
	Enabled        bool `json:"enabled"`
	HasCredentials bool `json:"has_credentials"`
}

type webauthnBeginResponse struct {
	ChallengeID string `json:"challenge_id"`
	Options     any    `json:"options"`
}

type webauthnRegisterBeginRequest struct {
	Label                   string `json:"label"`
	AuthenticatorAttachment string `json:"authenticator_attachment"`
}

type webauthnRegisterFinishRequest struct {
	ChallengeID string          `json:"challenge_id"`
	Label       string          `json:"label"`
	Credential  json.RawMessage `json:"credential"`
}

type webauthnLoginBeginRequest struct {
	ActorID string `json:"actor_id"`
}

type webauthnLoginFinishRequest struct {
	ChallengeID string          `json:"challenge_id"`
	Credential  json.RawMessage `json:"credential"`
}

type storedWebAuthnChallenge struct {
	Session   webauthn.SessionData `json:"session"`
	Label     string               `json:"label,omitempty"`
	RPID      string               `json:"rp_id,omitempty"`
	RPOrigins []string             `json:"rp_origins,omitempty"`
}

type webauthnUser struct {
	actorID     string
	credentials []webauthn.Credential
}

func (u webauthnUser) WebAuthnID() []byte {
	if len(u.actorID) <= 64 {
		return []byte(u.actorID)
	}
	sum := sha256.Sum256([]byte(u.actorID))
	return sum[:]
}

func (u webauthnUser) WebAuthnName() string {
	return u.actorID
}

func (u webauthnUser) WebAuthnDisplayName() string {
	return u.actorID
}

func (u webauthnUser) WebAuthnCredentials() []webauthn.Credential {
	return u.credentials
}

func (s *Server) registerWebAuthnRoutes() {
	opOnly := func(fn http.HandlerFunc) http.Handler {
		return s.RequireAuth(RequireRole(RoleOperator)(fn))
	}

	s.mux.HandleFunc("GET /api/v1/auth/webauthn/status", s.handleWebAuthnStatus)
	s.mux.HandleFunc("POST /api/v1/auth/webauthn/login/begin", s.handleWebAuthnLoginBegin)
	s.mux.HandleFunc("POST /api/v1/auth/webauthn/login/finish", s.handleWebAuthnLoginFinish)

	s.mux.Handle("GET /api/v1/auth/webauthn/credentials", opOnly(s.handleWebAuthnListCredentials))
	s.mux.Handle("POST /api/v1/auth/webauthn/register/begin", opOnly(s.handleWebAuthnRegisterBegin))
	s.mux.Handle("POST /api/v1/auth/webauthn/register/finish", opOnly(s.handleWebAuthnRegisterFinish))
	s.mux.Handle("DELETE /api/v1/auth/webauthn/credentials/{id}", opOnly(s.handleWebAuthnDeleteCredential))
}

func (s *Server) handleWebAuthnStatus(w http.ResponseWriter, r *http.Request) {
	if !s.WebAuthnEnabled() {
		writeJSON(w, http.StatusOK, webauthnStatusResponse{
			Enabled:        false,
			HasCredentials: false,
		})
		return
	}

	has, err := s.store.HasWebAuthnCredentials(r.Context())
	if err != nil {
		s.logger.Error("check webauthn credentials failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to check webauthn status")
		return
	}

	writeJSON(w, http.StatusOK, webauthnStatusResponse{
		Enabled:        true,
		HasCredentials: has,
	})
}

func (s *Server) handleWebAuthnListCredentials(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	creds, err := s.store.ListWebAuthnCredentials(r.Context(), p.ActorID)
	if err != nil {
		s.logger.Error("list webauthn credentials failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list webauthn credentials")
		return
	}

	out := make([]WebAuthnCredentialMetadata, 0, len(creds))
	for _, c := range creds {
		out = append(out, toWebAuthnCredentialMetadata(c))
	}
	writeJSON(w, http.StatusOK, WebAuthnCredentialsResponse{Credentials: out})
}

func (s *Server) handleWebAuthnRegisterBegin(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	var req webauthnRegisterBeginRequest
	if err := decodeOptionalJSONBody(w, r, maxWebAuthnBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	attachment := strings.ToLower(strings.TrimSpace(req.AuthenticatorAttachment))
	switch attachment {
	case "", string(protocol.Platform), string(protocol.CrossPlatform):
	default:
		writeError(w, http.StatusBadRequest, "invalid authenticator_attachment: must be platform or cross-platform")
		return
	}

	rpID, rpOrigins, err := s.resolveWebAuthnRP(r)
	if err != nil {
		s.logger.Warn("webauthn config error on register begin", "error", err)
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}
	wa, err := s.newWebAuthn(rpID, rpOrigins)
	if err != nil {
		s.logger.Warn("webauthn config error on register begin", "error", err)
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}

	existing, err := s.store.ListWebAuthnCredentials(r.Context(), p.ActorID)
	if err != nil {
		s.logger.Error("list webauthn credentials for register begin failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load existing credentials")
		return
	}

	user := webauthnUser{
		actorID:     p.ActorID,
		credentials: toWebAuthnCredentials(existing),
	}

	sel := protocol.AuthenticatorSelection{
		ResidentKey:      protocol.ResidentKeyRequirementPreferred,
		UserVerification: protocol.VerificationPreferred,
	}
	if attachment != "" {
		sel.AuthenticatorAttachment = protocol.AuthenticatorAttachment(attachment)
	}

	opts := []webauthn.RegistrationOption{
		webauthn.WithAuthenticatorSelection(sel),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	}
	if len(user.credentials) > 0 {
		opts = append(opts, webauthn.WithExclusions(webauthn.Credentials(user.credentials).CredentialDescriptors()))
	}

	creation, session, err := wa.BeginRegistration(user, opts...)
	if err != nil {
		s.logger.Error("webauthn BeginRegistration failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to initiate webauthn registration")
		return
	}

	challengeID, err := newWebAuthnChallengeID()
	if err != nil {
		s.logger.Error("generate webauthn challenge id failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to allocate challenge")
		return
	}

	label := strings.TrimSpace(req.Label)
	sessionPayloadBytes, err := json.Marshal(storedWebAuthnChallenge{
		Session:   *session,
		Label:     label,
		RPID:      rpID,
		RPOrigins: rpOrigins,
	})
	if err != nil {
		s.logger.Error("marshal webauthn registration session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to persist challenge")
		return
	}

	now := time.Now().UTC()
	if err := s.store.SaveWebAuthnChallenge(r.Context(), store.WebAuthnChallenge{
		ID:          challengeID,
		Kind:        store.WebAuthnChallengeRegister,
		ActorID:     p.ActorID,
		SessionJSON: string(sessionPayloadBytes),
		ExpiresAt:   now.Add(webauthnChallengeTTL),
		CreatedAt:   now,
	}); err != nil {
		s.logger.Error("save webauthn registration challenge failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save registration challenge")
		return
	}

	writeJSON(w, http.StatusOK, webauthnBeginResponse{
		ChallengeID: challengeID,
		Options:     creation,
	})
}

func (s *Server) handleWebAuthnRegisterFinish(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	var req webauthnRegisterFinishRequest
	if err := decodeRequiredJSONBody(w, r, maxWebAuthnBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.ChallengeID = strings.TrimSpace(req.ChallengeID)
	if req.ChallengeID == "" {
		writeError(w, http.StatusBadRequest, "challenge_id is required")
		return
	}
	credBytes := bytes.TrimSpace(req.Credential)
	if len(credBytes) == 0 || bytes.Equal(credBytes, []byte("null")) {
		writeError(w, http.StatusBadRequest, "credential is required")
		return
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(credBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid attestation credential: %v", err))
		return
	}

	ch, err := s.store.ConsumeWebAuthnChallenge(r.Context(), req.ChallengeID, store.WebAuthnChallengeRegister)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusBadRequest, "invalid or unknown challenge")
		case errors.Is(err, store.ErrChallengeExpired):
			writeError(w, http.StatusBadRequest, "challenge expired")
		default:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid challenge: %v", err))
		}
		return
	}

	if ch.ActorID != p.ActorID {
		s.logger.Warn("webauthn registration challenge actor mismatch", "challenge_actor", ch.ActorID, "auth_actor", p.ActorID)
		writeError(w, http.StatusForbidden, "forbidden: challenge belongs to another operator")
		return
	}

	var stored storedWebAuthnChallenge
	if err := json.Unmarshal([]byte(ch.SessionJSON), &stored); err != nil {
		s.logger.Error("unmarshal stored webauthn registration session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "corrupted challenge session")
		return
	}
	if strings.TrimSpace(stored.RPID) == "" || len(stored.RPOrigins) == 0 {
		s.logger.Error("stored webauthn registration session missing rp binding", "challenge_id", ch.ID)
		writeError(w, http.StatusInternalServerError, "corrupted challenge session")
		return
	}

	wa, err := s.newWebAuthn(stored.RPID, stored.RPOrigins)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}

	existing, err := s.store.ListWebAuthnCredentials(r.Context(), p.ActorID)
	if err != nil {
		s.logger.Error("list webauthn credentials for register finish failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load existing credentials")
		return
	}

	user := webauthnUser{
		actorID:     p.ActorID,
		credentials: toWebAuthnCredentials(existing),
	}

	cred, err := wa.CreateCredential(user, stored.Session, parsed)
	if err != nil {
		s.logger.Warn("webauthn CreateCredential verification failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusBadRequest, fmt.Sprintf("webauthn registration verification failed: %v", err))
		return
	}

	recordID, err := newWebAuthnCredentialID()
	if err != nil {
		s.logger.Error("generate webauthn credential id failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to allocate credential id")
		return
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = strings.TrimSpace(stored.Label)
	}

	transports := make([]string, 0, len(cred.Transport))
	for _, t := range cred.Transport {
		if ts := strings.TrimSpace(string(t)); ts != "" {
			transports = append(transports, ts)
		}
	}

	now := s.auth.nowTime()
	record := store.WebAuthnCredential{
		ID:              recordID,
		ActorID:         p.ActorID,
		CredentialID:    slices.Clone(cred.ID),
		PublicKey:       slices.Clone(cred.PublicKey),
		AttestationType: cred.AttestationType,
		AAGUID:          slices.Clone(cred.Authenticator.AAGUID),
		SignCount:       cred.Authenticator.SignCount,
		CloneWarning:    cred.Authenticator.CloneWarning,
		Transports:      transports,
		BackupEligible:  cred.Flags.BackupEligible,
		BackupState:     cred.Flags.BackupState,
		Label:           label,
		CreatedAt:       now,
	}

	if err := s.store.CreateWebAuthnCredential(r.Context(), record); err != nil {
		if errors.Is(err, store.ErrDuplicateWebAuthnCredential) {
			writeError(w, http.StatusConflict, "credential is already registered")
			return
		}
		s.logger.Error("persist webauthn credential failed", "actor_id", p.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save webauthn credential")
		return
	}

	writeJSON(w, http.StatusCreated, toWebAuthnCredentialMetadata(record))
}

func (s *Server) handleWebAuthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	var req webauthnLoginBeginRequest
	if err := decodeOptionalJSONBody(w, r, maxWebAuthnBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	actorID := strings.TrimSpace(req.ActorID)

	creds, err := s.store.ListWebAuthnCredentials(r.Context(), actorID)
	if err != nil {
		s.logger.Error("list webauthn credentials for login begin failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load webauthn credentials")
		return
	}
	if len(creds) == 0 {
		writeError(w, http.StatusBadRequest, "no webauthn credentials registered")
		return
	}

	rpID, rpOrigins, err := s.resolveWebAuthnRP(r)
	if err != nil {
		s.logger.Warn("webauthn config error on login begin", "error", err)
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}
	wa, err := s.newWebAuthn(rpID, rpOrigins)
	if err != nil {
		s.logger.Warn("webauthn config error on login begin", "error", err)
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}

	descriptors := webauthn.Credentials(toWebAuthnCredentials(creds)).CredentialDescriptors()
	assertion, session, err := wa.BeginDiscoverableLogin(
		webauthn.WithAllowedCredentials(descriptors),
		webauthn.WithUserVerification(protocol.VerificationPreferred),
	)
	if err != nil {
		s.logger.Error("webauthn BeginDiscoverableLogin failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to initiate webauthn login")
		return
	}

	challengeID, err := newWebAuthnChallengeID()
	if err != nil {
		s.logger.Error("generate webauthn login challenge id failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to allocate challenge")
		return
	}

	sessionPayloadBytes, err := json.Marshal(storedWebAuthnChallenge{
		Session:   *session,
		RPID:      rpID,
		RPOrigins: rpOrigins,
	})
	if err != nil {
		s.logger.Error("marshal webauthn login session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to persist challenge")
		return
	}

	now := time.Now().UTC()
	if err := s.store.SaveWebAuthnChallenge(r.Context(), store.WebAuthnChallenge{
		ID:          challengeID,
		Kind:        store.WebAuthnChallengeLogin,
		ActorID:     actorID,
		SessionJSON: string(sessionPayloadBytes),
		ExpiresAt:   now.Add(webauthnChallengeTTL),
		CreatedAt:   now,
	}); err != nil {
		s.logger.Error("save webauthn login challenge failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save login challenge")
		return
	}

	writeJSON(w, http.StatusOK, webauthnBeginResponse{
		ChallengeID: challengeID,
		Options:     assertion,
	})
}

func (s *Server) handleWebAuthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	var req webauthnLoginFinishRequest
	if err := decodeRequiredJSONBody(w, r, maxWebAuthnBodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.ChallengeID = strings.TrimSpace(req.ChallengeID)
	if req.ChallengeID == "" {
		writeError(w, http.StatusBadRequest, "challenge_id is required")
		return
	}
	credBytes := bytes.TrimSpace(req.Credential)
	if len(credBytes) == 0 || bytes.Equal(credBytes, []byte("null")) {
		writeError(w, http.StatusBadRequest, "credential is required")
		return
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(credBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid assertion credential: %v", err))
		return
	}

	ch, err := s.store.ConsumeWebAuthnChallenge(r.Context(), req.ChallengeID, store.WebAuthnChallengeLogin)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusBadRequest, "invalid or unknown challenge")
		case errors.Is(err, store.ErrChallengeExpired):
			writeError(w, http.StatusBadRequest, "challenge expired")
		default:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid challenge: %v", err))
		}
		return
	}

	var stored storedWebAuthnChallenge
	if err := json.Unmarshal([]byte(ch.SessionJSON), &stored); err != nil {
		s.logger.Error("unmarshal stored webauthn login session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "corrupted challenge session")
		return
	}

	if len(stored.Session.AllowedCredentialIDs) > 0 && !containsByteSlice(stored.Session.AllowedCredentialIDs, parsed.RawID) {
		writeError(w, http.StatusUnauthorized, "credential not allowed for this login challenge")
		return
	}

	credRecord, err := s.store.GetWebAuthnCredentialByCredentialID(r.Context(), parsed.RawID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "unknown webauthn credential")
			return
		}
		s.logger.Error("lookup webauthn credential failed", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to verify credential")
		return
	}

	if ch.ActorID != "" && credRecord.ActorID != ch.ActorID {
		writeError(w, http.StatusUnauthorized, "credential does not match requested operator")
		return
	}

	if !s.auth.isActiveOperator(credRecord.ActorID) {
		s.logger.Warn("rejected webauthn login for offboarded or non-operator actor", "actor_id", credRecord.ActorID, "credential_id", credRecord.ID)
		writeError(w, http.StatusForbidden, "forbidden: operator is no longer active")
		return
	}

	if strings.TrimSpace(stored.RPID) == "" || len(stored.RPOrigins) == 0 {
		s.logger.Error("stored webauthn login session missing rp binding", "challenge_id", ch.ID)
		writeError(w, http.StatusInternalServerError, "corrupted challenge session")
		return
	}

	actorCreds, err := s.store.ListWebAuthnCredentials(r.Context(), credRecord.ActorID)
	if err != nil {
		s.logger.Error("list operator webauthn credentials failed", "actor_id", credRecord.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to verify credential")
		return
	}

	user := webauthnUser{
		actorID:     credRecord.ActorID,
		credentials: toWebAuthnCredentials(actorCreds),
	}

	// Narrow AllowedCredentialIDs to the matched credential (membership in the
	// challenge's original allowCredentials list was already verified above) so
	// go-webauthn's per-user ownership check succeeds when multiple operators
	// have registered passkeys.
	verifySession := stored.Session
	if len(verifySession.UserID) == 0 {
		verifySession.UserID = user.WebAuthnID()
	}
	if len(verifySession.AllowedCredentialIDs) > 0 {
		verifySession.AllowedCredentialIDs = [][]byte{credRecord.CredentialID}
	}

	wa, err := s.newWebAuthn(stored.RPID, stored.RPOrigins)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid webauthn relying party configuration: %v", err))
		return
	}

	validatedCred, err := wa.ValidateLogin(user, verifySession, parsed)
	if err != nil {
		s.logger.Warn("webauthn ValidateLogin failed", "actor_id", credRecord.ActorID, "credential_id", credRecord.ID, "error", err)
		writeError(w, http.StatusUnauthorized, fmt.Sprintf("webauthn authentication failed: %v", err))
		return
	}

	if validatedCred.Authenticator.CloneWarning {
		s.logger.Warn("webauthn authenticator clone warning detected", "actor_id", credRecord.ActorID, "credential_id", credRecord.ID)
	}

	now := s.auth.nowTime()
	if err := s.store.UpdateWebAuthnCredentialSignCount(
		r.Context(),
		credRecord.ID,
		validatedCred.Authenticator.SignCount,
		validatedCred.Authenticator.CloneWarning,
		validatedCred.Flags.BackupState,
		now,
	); err != nil {
		s.logger.Error("update webauthn credential sign count failed", "credential_id", credRecord.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to update credential state")
		return
	}

	if err := s.issueSessionCookie(w, r, credRecord.ActorID, RoleOperator); err != nil {
		s.logger.Error("issue session cookie after webauthn login failed", "actor_id", credRecord.ActorID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}

	writeJSON(w, http.StatusOK, map[string]Principal{
		"principal": principalFromValues(credRecord.ActorID, RoleOperator, true),
	})
}

func (s *Server) handleWebAuthnDeleteCredential(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	if !s.WebAuthnEnabled() {
		writeError(w, http.StatusNotFound, "webauthn is not enabled")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "credential id is required")
		return
	}

	cred, err := s.store.GetWebAuthnCredentialByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "webauthn credential not found")
			return
		}
		s.logger.Error("load webauthn credential for delete failed", "credential_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load webauthn credential")
		return
	}
	if cred.ActorID != p.ActorID {
		writeError(w, http.StatusForbidden, "forbidden: credential belongs to another operator")
		return
	}

	if err := s.store.DeleteWebAuthnCredential(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "webauthn credential not found")
			return
		}
		s.logger.Error("delete webauthn credential failed", "credential_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to delete webauthn credential")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) newWebAuthn(rpID string, rpOrigins []string) (*webauthn.WebAuthn, error) {
	displayName := defaultRPDisplayName
	if cfg := s.currentConfig(); cfg != nil && strings.TrimSpace(cfg.Project.Name) != "" {
		displayName = fmt.Sprintf("%s (%s)", defaultRPDisplayName, strings.TrimSpace(cfg.Project.Name))
	}

	return webauthn.New(&webauthn.Config{
		RPDisplayName: displayName,
		RPID:          rpID,
		RPOrigins:     rpOrigins,
		Timeouts: webauthn.TimeoutsConfig{
			Login: webauthn.TimeoutConfig{
				Enforce:    true,
				Timeout:    webauthnChallengeTTL,
				TimeoutUVD: webauthnChallengeTTL,
			},
			Registration: webauthn.TimeoutConfig{
				Enforce:    true,
				Timeout:    webauthnChallengeTTL,
				TimeoutUVD: webauthnChallengeTTL,
			},
		},
	})
}

func (s *Server) resolveWebAuthnRP(r *http.Request) (string, []string, error) {
	rpIDOverride := strings.TrimSpace(s.envValue("FACTORY_WEBAUTHN_RP_ID"))
	originsOverride := splitCommaTrimmed(s.envValue("FACTORY_WEBAUTHN_RP_ORIGINS"))

	var xfHost, reqHost, originHeader, xfProto string
	var isTLS bool
	if r != nil {
		xfHost = firstCommaValue(r.Header.Get("X-Forwarded-Host"))
		reqHost = strings.TrimSpace(r.Host)
		originHeader = strings.TrimSpace(r.Header.Get("Origin"))
		xfProto = strings.ToLower(firstCommaValue(r.Header.Get("X-Forwarded-Proto")))
		isTLS = r.TLS != nil
	}

	effectiveHost := xfHost
	if effectiveHost == "" {
		effectiveHost = reqHost
	}
	if effectiveHost == "" && originHeader != "" {
		if u, err := url.Parse(originHeader); err == nil && u.Host != "" {
			effectiveHost = u.Host
		}
	}

	effectiveHostname := extractHostname(effectiveHost)
	rpID := rpIDOverride
	if rpID == "" {
		rpID = effectiveHostname
	}
	if rpID == "" {
		rpID = "localhost"
	}

	if len(originsOverride) > 0 {
		return rpID, originsOverride, nil
	}

	if effectiveHostname != "" && !hostMatchesRPID(effectiveHostname, rpID) {
		return "", nil, fmt.Errorf("request host %q does not match relying party ID %q", effectiveHostname, rpID)
	}

	proto := "http"
	switch {
	case xfProto == "https" || xfProto == "http":
		proto = xfProto
	case isTLS:
		proto = "https"
	case s.auth != nil && s.auth.oauth != nil && strings.HasPrefix(strings.ToLower(s.auth.oauth.BaseURL), "https://"):
		proto = "https"
	}

	var origins []string
	seen := make(map[string]struct{})
	addOrigin := func(raw string) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			return
		}
		if _, ok := seen[trimmed]; ok {
			return
		}
		seen[trimmed] = struct{}{}
		origins = append(origins, trimmed)
	}

	var derivedOrigin string
	if effectiveHost != "" {
		derivedOrigin = strings.ToLower(proto) + "://" + effectiveHost
		addOrigin(derivedOrigin)
	}
	if originHeader != "" {
		if u, err := url.Parse(originHeader); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			normalizedOrigin := strings.ToLower(u.Scheme) + "://" + u.Host
			originHost := u.Hostname()
			if derivedOrigin != "" && strings.EqualFold(normalizedOrigin, derivedOrigin) {
				addOrigin(normalizedOrigin)
			} else if isDevLocalhost(effectiveHostname) && isDevLocalhost(originHost) && hostMatchesRPID(originHost, rpID) {
				addOrigin(normalizedOrigin)
			}
		}
	}
	if s.auth != nil && s.auth.oauth != nil && s.auth.oauth.BaseURL != "" {
		if u, err := url.Parse(s.auth.oauth.BaseURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			if hostMatchesRPID(u.Hostname(), rpID) {
				addOrigin(strings.ToLower(u.Scheme) + "://" + u.Host)
			}
		}
	}
	if len(origins) == 0 {
		addOrigin(proto + "://" + rpID)
	}

	return rpID, origins, nil
}

func (s *Server) envValue(key string) string {
	if s != nil && s.lookupEnv != nil {
		if v, ok := s.lookupEnv(key); ok {
			return v
		}
	}
	return os.Getenv(key)
}

func toWebAuthnCredentials(records []store.WebAuthnCredential) []webauthn.Credential {
	out := make([]webauthn.Credential, 0, len(records))
	for _, c := range records {
		transports := make([]protocol.AuthenticatorTransport, 0, len(c.Transports))
		for _, t := range c.Transports {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				transports = append(transports, protocol.AuthenticatorTransport(trimmed))
			}
		}
		out = append(out, webauthn.Credential{
			ID:              slices.Clone(c.CredentialID),
			PublicKey:       slices.Clone(c.PublicKey),
			AttestationType: c.AttestationType,
			Transport:       transports,
			Flags: webauthn.CredentialFlags{
				BackupEligible: c.BackupEligible,
				BackupState:    c.BackupState,
			},
			Authenticator: webauthn.Authenticator{
				AAGUID:       slices.Clone(c.AAGUID),
				SignCount:    c.SignCount,
				CloneWarning: c.CloneWarning,
			},
		})
	}
	return out
}

func toWebAuthnCredentialMetadata(c store.WebAuthnCredential) WebAuthnCredentialMetadata {
	transports := slices.Clone(c.Transports)
	if transports == nil {
		transports = []string{}
	}
	return WebAuthnCredentialMetadata{
		ID:             c.ID,
		ActorID:        c.ActorID,
		Label:          c.Label,
		Transports:     transports,
		BackupEligible: c.BackupEligible,
		BackupState:    c.BackupState,
		CreatedAt:      c.CreatedAt,
		LastUsedAt:     c.LastUsedAt,
	}
}

func decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func decodeRequiredJSONBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	if r.Body == nil {
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func newWebAuthnChallengeID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func newWebAuthnCredentialID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "wac-" + hex.EncodeToString(b[:]), nil
}

func firstCommaValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexByte(trimmed, ','); idx >= 0 {
		return strings.TrimSpace(trimmed[:idx])
	}
	return trimmed
}

func splitCommaTrimmed(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if item := strings.TrimRight(strings.TrimSpace(part), "/"); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func extractHostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.TrimSpace(h)
	}
	if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
	}
	return hostport
}

func hostMatchesRPID(hostname, rpID string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	rp := strings.ToLower(strings.TrimSpace(rpID))
	if h == "" || rp == "" {
		return false
	}
	return h == rp || strings.HasSuffix(h, "."+rp)
}

func isDevLocalhost(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	return h == "localhost" || h == "127.0.0.1"
}

func containsByteSlice(haystack [][]byte, needle []byte) bool {
	for _, item := range haystack {
		if bytes.Equal(item, needle) {
			return true
		}
	}
	return false
}
