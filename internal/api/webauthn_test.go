package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"

	"github.com/Ali4mini/software-factory/internal/store"
)

type virtualPasskey struct {
	credID    []byte
	privKey   *ecdsa.PrivateKey
	signCount uint32
	userID    []byte
}

func newVirtualPasskey(t *testing.T, userID []byte) *virtualPasskey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	credID := make([]byte, 32)
	if _, err := rand.Read(credID); err != nil {
		t.Fatalf("generate credential id: %v", err)
	}
	return &virtualPasskey{
		credID:  credID,
		privKey: priv,
		userID:  append([]byte(nil), userID...),
	}
}

func (v *virtualPasskey) cosePublicKey(t *testing.T) []byte {
	t.Helper()
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	v.privKey.PublicKey.X.FillBytes(xBytes)
	v.privKey.PublicKey.Y.FillBytes(yBytes)

	coseKey := map[int]any{
		1:  2,  // kty: EC2
		3:  -7, // alg: ES256
		-1: 1,  // crv: P-256
		-2: xBytes,
		-3: yBytes,
	}
	b, err := webauthncbor.Marshal(coseKey)
	if err != nil {
		t.Fatalf("marshal COSE key: %v", err)
	}
	return b
}

func (v *virtualPasskey) makeRegistrationCredential(t *testing.T, challengeB64, rpID, origin string) json.RawMessage {
	t.Helper()

	clientData := map[string]any{
		"type":        "webauthn.create",
		"challenge":   challengeB64,
		"origin":      origin,
		"crossOrigin": false,
	}
	clientDataJSON, err := json.Marshal(clientData)
	if err != nil {
		t.Fatalf("marshal clientDataJSON: %v", err)
	}

	rpHash := sha256.Sum256([]byte(rpID))
	cosePub := v.cosePublicKey(t)

	var authData bytes.Buffer
	authData.Write(rpHash[:])
	// Flags: UP (0x01) | UV (0x04) | AT (0x40) | BE (0x08) | BS (0x10)
	authData.WriteByte(0x01 | 0x04 | 0x08 | 0x10 | 0x40)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], v.signCount)
	authData.Write(sc[:])
	authData.Write(make([]byte, 16)) // AAGUID (16 zero bytes)
	var idLen [2]byte
	binary.BigEndian.PutUint16(idLen[:], uint16(len(v.credID)))
	authData.Write(idLen[:])
	authData.Write(v.credID)
	authData.Write(cosePub)

	attestationObj, err := webauthncbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData.Bytes(),
	})
	if err != nil {
		t.Fatalf("marshal attestationObject: %v", err)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(v.credID)
	payload := map[string]any{
		"id":    credIDB64,
		"rawId": credIDB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientDataJSON),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attestationObj),
			"transports":        []string{"internal"},
		},
		"clientExtensionResults": map[string]any{},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal registration credential: %v", err)
	}
	return raw
}

func (v *virtualPasskey) makeAssertionCredential(t *testing.T, challengeB64, rpID, origin string, nextSignCount uint32, includeUserHandle bool) json.RawMessage {
	t.Helper()
	v.signCount = nextSignCount

	clientData := map[string]any{
		"type":        "webauthn.get",
		"challenge":   challengeB64,
		"origin":      origin,
		"crossOrigin": false,
	}
	clientDataJSON, err := json.Marshal(clientData)
	if err != nil {
		t.Fatalf("marshal clientDataJSON: %v", err)
	}
	clientDataHash := sha256.Sum256(clientDataJSON)

	rpHash := sha256.Sum256([]byte(rpID))
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	// Flags: UP (0x01) | UV (0x04) | BE (0x08) | BS (0x10)
	authData.WriteByte(0x01 | 0x04 | 0x08 | 0x10)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], v.signCount)
	authData.Write(sc[:])

	signedData := append(append([]byte(nil), authData.Bytes()...), clientDataHash[:]...)
	digest := sha256.Sum256(signedData)
	sig, err := ecdsa.SignASN1(rand.Reader, v.privKey, digest[:])
	if err != nil {
		t.Fatalf("sign assertion: %v", err)
	}

	respObj := map[string]any{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientDataJSON),
		"authenticatorData": base64.RawURLEncoding.EncodeToString(authData.Bytes()),
		"signature":         base64.RawURLEncoding.EncodeToString(sig),
	}
	if includeUserHandle && len(v.userID) > 0 {
		respObj["userHandle"] = base64.RawURLEncoding.EncodeToString(v.userID)
	}

	credIDB64 := base64.RawURLEncoding.EncodeToString(v.credID)
	payload := map[string]any{
		"id":                     credIDB64,
		"rawId":                  credIDB64,
		"type":                   "public-key",
		"response":               respObj,
		"clientExtensionResults": map[string]any{},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal assertion credential: %v", err)
	}
	return raw
}

func TestWebAuthn_StatusAndEnabledState(t *testing.T) {
	st := openTestStore(t)

	// 1. Store nil -> disabled
	srvNoStore := NewServer(ServerDeps{
		Config:        testConfig(),
		OperatorsJSON: `{"tok-op":{"actor_id":"alireza","role":"operator"}}`,
	})
	if srvNoStore.WebAuthnEnabled() {
		t.Fatalf("expected WebAuthnEnabled=false when store is nil")
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/status", nil)
		rec := httptest.NewRecorder()
		srvNoStore.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /status without store: expected 200, got %d", rec.Code)
		}
		var body struct {
			Enabled        bool `json:"enabled"`
			HasCredentials bool `json:"has_credentials"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if body.Enabled || body.HasCredentials {
			t.Fatalf("expected enabled=false, has_credentials=false, got %+v", body)
		}
	}

	// 2. Store initialized but no auth configured -> disabled
	srvNoAuth := NewServer(ServerDeps{
		Config: testConfig(),
		Store:  st,
	})
	if srvNoAuth.WebAuthnEnabled() {
		t.Fatalf("expected WebAuthnEnabled=false when auth is not configured")
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/status", nil)
		rec := httptest.NewRecorder()
		srvNoAuth.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /status without auth: expected 200, got %d", rec.Code)
		}
		var body struct {
			Enabled        bool `json:"enabled"`
			HasCredentials bool `json:"has_credentials"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if body.Enabled || body.HasCredentials {
			t.Fatalf("expected enabled=false, has_credentials=false, got %+v", body)
		}

		// Login endpoints return 404 when disabled
		for _, path := range []string{"/api/v1/auth/webauthn/login/begin", "/api/v1/auth/webauthn/login/finish"} {
			lReq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			lRec := httptest.NewRecorder()
			srvNoAuth.Handler().ServeHTTP(lRec, lReq)
			if lRec.Code != http.StatusNotFound {
				t.Fatalf("POST %s when disabled: expected 404, got %d", path, lRec.Code)
			}
		}
	}

	// 3. Store + OperatorsJSON (no GitHub OAuth) -> enabled
	srvEnabled := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-op":{"actor_id":"alireza","role":"operator"}}`,
	})
	if !srvEnabled.WebAuthnEnabled() {
		t.Fatalf("expected WebAuthnEnabled=true when store and operators are configured")
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/status", nil)
		rec := httptest.NewRecorder()
		srvEnabled.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /status enabled: expected 200, got %d", rec.Code)
		}
		var body struct {
			Enabled        bool `json:"enabled"`
			HasCredentials bool `json:"has_credentials"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if !body.Enabled || body.HasCredentials {
			t.Fatalf("expected enabled=true, has_credentials=false, got %+v", body)
		}
	}
}

func TestWebAuthn_ManagementRoutesFailClosed(t *testing.T) {
	st := openTestStore(t)
	srvNoAuth := NewServer(ServerDeps{
		Config: testConfig(),
		Store:  st,
	})
	srvWithAuth := NewServer(ServerDeps{
		Config: testConfig(),
		Store:  st,
		OperatorsJSON: `{
			"tok-op": {"actor_id": "alireza", "role": "operator"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/auth/webauthn/credentials", ""},
		{http.MethodPost, "/api/v1/auth/webauthn/register/begin", `{}`},
		{http.MethodPost, "/api/v1/auth/webauthn/register/finish", `{}`},
		{http.MethodDelete, "/api/v1/auth/webauthn/credentials/cred-1", ""},
	}

	for _, tc := range routes {
		for label, srv := range map[string]*Server{"no-auth": srvNoAuth, "with-auth": srvWithAuth} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s (%s) without credentials: expected 401, got %d: %s", tc.method, tc.path, label, rec.Code, rec.Body.String())
			}
		}

		// Hermes role must receive 403 Forbidden
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srvWithAuth.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s with hermes role: expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestWebAuthn_RegistrationAndLoginLifecycle(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 11, 25, 18, 0, 0, 0, time.UTC)

	srv := NewServer(ServerDeps{
		Config: testRetroConfig(),
		Store:  st,
		Auth: &AuthConfig{
			OperatorsJSON: `{
				"tok-alireza": {"actor_id": "alireza", "role": "operator"},
				"tok-partner": {"actor_id": "partner", "role": "operator"}
			}`,
			SessionTTL: 2 * time.Hour,
			Now:        func() time.Time { return now },
		},
	})

	origin := "http://localhost:8081"
	rpID := "localhost"

	// Register passkey for alireza
	alirezaKey := newVirtualPasskey(t, []byte("alireza"))

	var regChallengeID string
	var regOptions protocol.CredentialCreation
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin",
			strings.NewReader(`{"label":"MacBook Touch ID","authenticator_attachment":"platform"}`))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("register/begin: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode register/begin response: %v", err)
		}
		if resp.ChallengeID == "" {
			t.Fatalf("expected non-empty challenge_id")
		}
		if resp.Options.Response.RelyingParty.ID != rpID {
			t.Fatalf("expected rp.id=%q, got %q", rpID, resp.Options.Response.RelyingParty.ID)
		}
		if resp.Options.Response.User.Name != "alireza" {
			t.Fatalf("expected user.name=alireza, got %q", resp.Options.Response.User.Name)
		}
		if resp.Options.Response.AuthenticatorSelection.AuthenticatorAttachment != protocol.Platform {
			t.Fatalf("expected authenticatorAttachment=platform, got %q", resp.Options.Response.AuthenticatorSelection.AuthenticatorAttachment)
		}
		regChallengeID = resp.ChallengeID
		regOptions = resp.Options
	}

	// Kind mismatch: registration challenge cannot be consumed by login/finish
	{
		assertion := alirezaKey.makeAssertionCredential(t, regOptions.Response.Challenge.String(), rpID, origin, 1, true)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": regChallengeID,
			"credential":   assertion,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("login/finish with register challenge: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Start a fresh registration challenge after the previous one was consumed
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin",
			strings.NewReader(`{"label":"MacBook Touch ID","authenticator_attachment":"platform"}`))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("register/begin 2: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode register/begin 2: %v", err)
		}
		regChallengeID = resp.ChallengeID
		regOptions = resp.Options
	}

	// Cross-actor hijack attempt on register/finish must be rejected
	{
		attCred := alirezaKey.makeRegistrationCredential(t, regOptions.Response.Challenge.String(), rpID, origin)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": regChallengeID,
			"credential":   attCred,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cross-actor register/finish: expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Re-begin and finish registration legitimately as alireza
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin",
			strings.NewReader(`{"label":"MacBook Touch ID","authenticator_attachment":"platform"}`))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("register/begin 3: expected 200, got %d", rec.Code)
		}
		var resp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		regChallengeID = resp.ChallengeID
		regOptions = resp.Options
	}

	var createdID string
	{
		attCred := alirezaKey.makeRegistrationCredential(t, regOptions.Response.Challenge.String(), rpID, origin)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": regChallengeID,
			"credential":   attCred,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("register/finish: expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Ensure sensitive fields are NOT exposed
		var rawMap map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &rawMap); err != nil {
			t.Fatalf("decode register/finish raw: %v", err)
		}
		for _, forbidden := range []string{"public_key", "credential_id", "aaguid"} {
			if _, exists := rawMap[forbidden]; exists {
				t.Fatalf("register/finish leaked sensitive field %q", forbidden)
			}
		}

		var meta WebAuthnCredentialMetadata
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatalf("decode register/finish meta: %v", err)
		}
		if meta.ID == "" || meta.ActorID != "alireza" || meta.Label != "MacBook Touch ID" || !meta.BackupEligible || !meta.BackupState {
			t.Fatalf("unexpected credential metadata: %+v", meta)
		}
		createdID = meta.ID

		// Replay of same challenge_id must fail
		replayReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		replayReq.Host = "localhost"
		replayReq.Header.Set("Origin", origin)
		replayReq.Header.Set("Authorization", "Bearer tok-alireza")
		replayRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(replayRec, replayReq)
		if replayRec.Code != http.StatusBadRequest {
			t.Fatalf("replayed register/finish: expected 400, got %d", replayRec.Code)
		}
	}

	// Register a second passkey for partner so login/begin spans multiple operators
	partnerKey := newVirtualPasskey(t, []byte("partner"))
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", strings.NewReader(`{}`))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("partner register/begin: expected 200, got %d", rec.Code)
		}
		var beginResp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &beginResp)

		attCred := partnerKey.makeRegistrationCredential(t, beginResp.Options.Response.Challenge.String(), rpID, origin)
		finBody, _ := json.Marshal(map[string]any{
			"challenge_id": beginResp.ChallengeID,
			"label":        "YubiKey 5",
			"credential":   attCred,
		})
		finReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(finBody))
		finReq.Host = "localhost"
		finReq.Header.Set("Origin", origin)
		finReq.Header.Set("Authorization", "Bearer tok-partner")
		finRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(finRec, finReq)
		if finRec.Code != http.StatusCreated {
			t.Fatalf("partner register/finish: expected 201, got %d: %s", finRec.Code, finRec.Body.String())
		}
	}

	// GET /credentials is scoped to authenticated operator
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/credentials", nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /credentials: expected 200, got %d", rec.Code)
		}
		var resp WebAuthnCredentialsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode credentials response: %v", err)
		}
		if len(resp.Credentials) != 1 || resp.Credentials[0].ID != createdID || resp.Credentials[0].ActorID != "alireza" {
			t.Fatalf("expected 1 credential for alireza, got %+v", resp.Credentials)
		}
	}

	// Status now reports has_credentials=true
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/webauthn/status", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /status: expected 200, got %d", rec.Code)
		}
		var body struct {
			Enabled        bool `json:"enabled"`
			HasCredentials bool `json:"has_credentials"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if !body.Enabled || !body.HasCredentials {
			t.Fatalf("expected enabled=true, has_credentials=true, got %+v", body)
		}
	}

	// Login ceremony (without GitHub OAuth configured!)
	var loginChallengeID string
	var loginOptions protocol.CredentialAssertion
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/begin", strings.NewReader(`{}`))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login/begin: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ChallengeID string                       `json:"challenge_id"`
			Options     protocol.CredentialAssertion `json:"options"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode login/begin: %v", err)
		}
		if resp.ChallengeID == "" || len(resp.Options.Response.AllowedCredentials) != 2 {
			t.Fatalf("expected challenge_id and 2 allowed credentials, got id=%q allow=%d", resp.ChallengeID, len(resp.Options.Response.AllowedCredentials))
		}
		loginChallengeID = resp.ChallengeID
		loginOptions = resp.Options
	}

	// Finish login with alireza's key (and non-empty signCount=5)
	var sessionCookie *http.Cookie
	{
		assertion := alirezaKey.makeAssertionCredential(t, loginOptions.Response.Challenge.String(), rpID, origin, 5, true)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": loginChallengeID,
			"credential":   assertion,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login/finish: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Principal Principal `json:"principal"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode login/finish: %v", err)
		}
		if resp.Principal != (Principal{ActorType: ActorTypeHuman, ActorID: "alireza", Role: RoleOperator}) {
			t.Fatalf("unexpected principal from login/finish: %+v", resp.Principal)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				sessionCookie = c
			}
		}
		if sessionCookie == nil || sessionCookie.Value == "" || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("expected HttpOnly SameSite=Lax %s cookie, got %+v", sessionCookieName, sessionCookie)
		}

		// Replay login/finish must fail
		replayReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		replayReq.Host = "localhost"
		replayReq.Header.Set("Origin", origin)
		replayRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(replayRec, replayReq)
		if replayRec.Code != http.StatusBadRequest {
			t.Fatalf("replayed login/finish: expected 400, got %d", replayRec.Code)
		}
	}

	// Verify sign_count and last_used_at persisted
	{
		stored, err := st.GetWebAuthnCredentialByID(context.Background(), createdID)
		if err != nil {
			t.Fatalf("GetWebAuthnCredentialByID: %v", err)
		}
		if stored.SignCount != 5 || stored.LastUsedAt == nil {
			t.Fatalf("expected sign_count=5 and non-nil last_used_at, got sign_count=%d last_used_at=%v", stored.SignCount, stored.LastUsedAt)
		}
	}

	// Session cookie authenticates /api/v1/me and operator mutations WITHOUT GitHub OAuth
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/me with WebAuthn session cookie: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var p Principal
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		if p != (Principal{ActorType: ActorTypeHuman, ActorID: "alireza", Role: RoleOperator}) {
			t.Fatalf("unexpected /api/v1/me principal: %+v", p)
		}
	}
	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", strings.NewReader(`{"value":4}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH /knobs/concurrency with WebAuthn session: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// POST /api/v1/auth/logout works without GitHub OAuth
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/auth/logout: expected 200, got %d", rec.Code)
		}
		var cleared *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				cleared = c
			}
		}
		if cleared == nil || cleared.MaxAge >= 0 {
			t.Fatalf("expected cleared session cookie, got %+v", cleared)
		}
	}

	// Expired session cookie is rejected
	{
		now = now.Add(3 * time.Hour)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expired WebAuthn session cookie: expected 401, got %d", rec.Code)
		}
	}

	// Partner cannot delete alireza's credential
	{
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/webauthn/credentials/"+createdID, nil)
		req.Header.Set("Authorization", "Bearer tok-partner")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("partner deleting alireza credential: expected 403, got %d", rec.Code)
		}
	}

	// Alireza deletes own credential
	{
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/webauthn/credentials/"+createdID, nil)
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("delete own credential: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Second delete returns 404
		req2 := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/webauthn/credentials/"+createdID, nil)
		req2.Header.Set("Authorization", "Bearer tok-alireza")
		rec2 := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusNotFound {
			t.Fatalf("delete missing credential: expected 404, got %d", rec2.Code)
		}
	}
}

func TestWebAuthn_RPDerivationOverridesAndValidation(t *testing.T) {
	st := openTestStore(t)
	srv := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-op":{"actor_id":"alireza","role":"operator"}}`,
	})

	// 1. login/begin fails with 400 when no credentials exist
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/begin", nil)
		req.Host = "localhost"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("login/begin with no credentials: expected 400, got %d", rec.Code)
		}
	}

	// 2. Invalid authenticator_attachment returns 400
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin",
			strings.NewReader(`{"authenticator_attachment":"bluetooth"}`))
		req.Host = "localhost"
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid authenticator_attachment: expected 400, got %d", rec.Code)
		}
	}

	// 3. Proxy headers (X-Forwarded-Host / X-Forwarded-Proto) derive RP ID & Origin + Secure cookie
	key := newVirtualPasskey(t, []byte("alireza"))
	vpnOrigin := "https://factory.vpn.local:8443"
	vpnRPID := "factory.vpn.local"

	var regChallenge string
	var regOpts protocol.CredentialCreation
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", strings.NewReader(`{"label":"VPN Key"}`))
		req.Host = "core:8080"
		req.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Origin", vpnOrigin)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("VPN register/begin: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.Options.Response.RelyingParty.ID != vpnRPID {
			t.Fatalf("expected rpId=%q from X-Forwarded-Host, got %q", vpnRPID, resp.Options.Response.RelyingParty.ID)
		}
		regChallenge = resp.ChallengeID
		regOpts = resp.Options
	}

	// Spoofed Origin: https://evil.com must fail register/finish
	{
		attCred := key.makeRegistrationCredential(t, regOpts.Response.Challenge.String(), vpnRPID, "https://evil.com")
		body, _ := json.Marshal(map[string]any{
			"challenge_id": regChallenge,
			"credential":   attCred,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		req.Host = "core:8080"
		req.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Origin", "https://evil.com")
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("spoofed origin register/finish: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Legitimate VPN registration succeeds
	{
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", strings.NewReader(`{"label":"VPN Key"}`))
		reqB.Host = "core:8080"
		reqB.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqB.Header.Set("X-Forwarded-Proto", "https")
		reqB.Header.Set("Origin", vpnOrigin)
		reqB.Header.Set("Authorization", "Bearer tok-op")
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		var respB struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		attCred := key.makeRegistrationCredential(t, respB.Options.Response.Challenge.String(), vpnRPID, vpnOrigin)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   attCred,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		reqF.Host = "core:8080"
		reqF.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqF.Header.Set("X-Forwarded-Proto", "https")
		reqF.Header.Set("Origin", vpnOrigin)
		reqF.Header.Set("Authorization", "Bearer tok-op")
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusCreated {
			t.Fatalf("VPN register/finish: expected 201, got %d: %s", recF.Code, recF.Body.String())
		}
	}

	// Bad signature in login/finish returns 401
	{
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/begin", nil)
		reqB.Host = "core:8080"
		reqB.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqB.Header.Set("X-Forwarded-Proto", "https")
		reqB.Header.Set("Origin", vpnOrigin)
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		var respB struct {
			ChallengeID string                       `json:"challenge_id"`
			Options     protocol.CredentialAssertion `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		wrongKey := newVirtualPasskey(t, []byte("alireza"))
		wrongKey.credID = append([]byte(nil), key.credID...)
		badAssertion := wrongKey.makeAssertionCredential(t, respB.Options.Response.Challenge.String(), vpnRPID, vpnOrigin, 2, false)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   badAssertion,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		reqF.Host = "core:8080"
		reqF.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqF.Header.Set("X-Forwarded-Proto", "https")
		reqF.Header.Set("Origin", vpnOrigin)
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusUnauthorized {
			t.Fatalf("bad signature login/finish: expected 401, got %d: %s", recF.Code, recF.Body.String())
		}
	}

	// Valid VPN login without userHandle still works and sets Secure cookie over X-Forwarded-Proto=https
	{
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/begin", nil)
		reqB.Host = "core:8080"
		reqB.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqB.Header.Set("X-Forwarded-Proto", "https")
		reqB.Header.Set("Origin", vpnOrigin)
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		var respB struct {
			ChallengeID string                       `json:"challenge_id"`
			Options     protocol.CredentialAssertion `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		assertion := key.makeAssertionCredential(t, respB.Options.Response.Challenge.String(), vpnRPID, vpnOrigin, 3, false)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   assertion,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		reqF.Host = "core:8080"
		reqF.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqF.Header.Set("X-Forwarded-Proto", "https")
		reqF.Header.Set("Origin", vpnOrigin)
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusOK {
			t.Fatalf("VPN login/finish: expected 200, got %d: %s", recF.Code, recF.Body.String())
		}
		var sessionCookie *http.Cookie
		for _, c := range recF.Result().Cookies() {
			if c.Name == sessionCookieName {
				sessionCookie = c
			}
		}
		if sessionCookie == nil || !sessionCookie.Secure {
			t.Fatalf("expected Secure cookie over X-Forwarded-Proto=https, got %+v", sessionCookie)
		}
	}

	// 4. FACTORY_WEBAUTHN_RP_ID and FACTORY_WEBAUTHN_RP_ORIGINS overrides
	t.Setenv("FACTORY_WEBAUTHN_RP_ID", "custom.example.com")
	t.Setenv("FACTORY_WEBAUTHN_RP_ORIGINS", "https://app.custom.example.com,https://admin.custom.example.com")
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		req.Host = "localhost:8081"
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("override register/begin: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.Options.Response.RelyingParty.ID != "custom.example.com" {
			t.Fatalf("expected override rpId=custom.example.com, got %q", resp.Options.Response.RelyingParty.ID)
		}
	}

	// 5. Expired challenge is rejected with 400
	{
		expiredID := "expired-chal-1"
		if err := st.SaveWebAuthnChallenge(context.Background(), store.WebAuthnChallenge{
			ID:          expiredID,
			Kind:        store.WebAuthnChallengeLogin,
			SessionJSON: `{"session":{"challenge":"dGVzdC1jaGFsbGVuZ2U"}}`,
			ExpiresAt:   time.Now().UTC().Add(-1 * time.Minute),
			CreatedAt:   time.Now().UTC().Add(-6 * time.Minute),
		}); err != nil {
			t.Fatalf("save expired challenge: %v", err)
		}
		assertion := key.makeAssertionCredential(t, "dGVzdC1jaGFsbGVuZ2U", "custom.example.com", "https://app.custom.example.com", 10, false)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": expiredID,
			"credential":   assertion,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
		req.Header.Set("Origin", "https://app.custom.example.com")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expired login challenge: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 6. Duplicate credential_id returns 409 Conflict
	{
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		reqB.Header.Set("Authorization", "Bearer tok-op")
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		var respB struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		attCred := key.makeRegistrationCredential(t, respB.Options.Response.Challenge.String(), "custom.example.com", "https://app.custom.example.com")
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   attCred,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		reqF.Header.Set("Origin", "https://app.custom.example.com")
		reqF.Header.Set("Authorization", "Bearer tok-op")
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusConflict {
			t.Fatalf("duplicate credential register/finish: expected 409, got %d: %s", recF.Code, recF.Body.String())
		}
	}
}

func TestWebAuthn_OriginAndProxyHeaderHardening(t *testing.T) {
	st := openTestStore(t)
	srv := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-op":{"actor_id":"alireza","role":"operator"}}`,
	})
	key := newVirtualPasskey(t, []byte("alireza"))

	// 1. Subdomain Origin is rejected when FACTORY_WEBAUTHN_RP_ORIGINS is unset (non-localhost host)
	{
		t.Setenv("FACTORY_WEBAUTHN_RP_ID", "vpn.local")
		t.Setenv("FACTORY_WEBAUTHN_RP_ORIGINS", "")

		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		reqB.Host = "factory.vpn.local:8443"
		reqB.Header.Set("X-Forwarded-Proto", "https")
		reqB.Header.Set("Origin", "https://sub.vpn.local:8443")
		reqB.Header.Set("Authorization", "Bearer tok-op")
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		if recB.Code != http.StatusOK {
			t.Fatalf("register/begin: expected 200, got %d: %s", recB.Code, recB.Body.String())
		}
		var respB struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		attCred := key.makeRegistrationCredential(t, respB.Options.Response.Challenge.String(), "vpn.local", "https://sub.vpn.local:8443")
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   attCred,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		reqF.Host = "factory.vpn.local:8443"
		reqF.Header.Set("X-Forwarded-Proto", "https")
		reqF.Header.Set("Origin", "https://sub.vpn.local:8443")
		reqF.Header.Set("Authorization", "Bearer tok-op")
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusBadRequest {
			t.Fatalf("subdomain origin register/finish: expected 400, got %d: %s", recF.Code, recF.Body.String())
		}
	}

	// 2. Mismatched Host vs FACTORY_WEBAUTHN_RP_ID is rejected when FACTORY_WEBAUTHN_RP_ORIGINS is unset
	{
		t.Setenv("FACTORY_WEBAUTHN_RP_ID", "example.com")
		t.Setenv("FACTORY_WEBAUTHN_RP_ORIGINS", "")

		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		req.Host = "evil.com"
		req.Header.Set("Origin", "https://evil.com")
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mismatched host vs RP_ID: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 3. Ceremony RP ID and Origin are bound at begin; forged headers on finish cannot override them
	{
		t.Setenv("FACTORY_WEBAUTHN_RP_ID", "")
		t.Setenv("FACTORY_WEBAUTHN_RP_ORIGINS", "")

		beginOrigin := "https://factory.vpn.local:8443"
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		reqB.Host = "core:8080"
		reqB.Header.Set("X-Forwarded-Host", "factory.vpn.local:8443")
		reqB.Header.Set("X-Forwarded-Proto", "https")
		reqB.Header.Set("Origin", beginOrigin)
		reqB.Header.Set("Authorization", "Bearer tok-op")
		recB := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recB, reqB)
		if recB.Code != http.StatusOK {
			t.Fatalf("bound register/begin: expected 200, got %d: %s", recB.Code, recB.Body.String())
		}
		var respB struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		// Attacker tries to finish with forged X-Forwarded-Host: evil.com and matching evil Origin
		attCred := key.makeRegistrationCredential(t, respB.Options.Response.Challenge.String(), "evil.com", "https://evil.com")
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   attCred,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		reqF.Host = "core:8080"
		reqF.Header.Set("X-Forwarded-Host", "evil.com")
		reqF.Header.Set("X-Forwarded-Proto", "https")
		reqF.Header.Set("Origin", "https://evil.com")
		reqF.Header.Set("Authorization", "Bearer tok-op")
		recF := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusBadRequest {
			t.Fatalf("forged finish headers: expected 400, got %d: %s", recF.Code, recF.Body.String())
		}
	}
}

func TestWebAuthn_OffboardedOperatorRejected(t *testing.T) {
	st := openTestStore(t)
	origin := "http://localhost:8081"
	rpID := "localhost"

	// 1. Register a passkey while alireza is an active operator
	srvActive := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-alireza":{"actor_id":"alireza","role":"operator"}}`,
	})
	key := newVirtualPasskey(t, []byte("alireza"))

	{
		reqB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/begin", nil)
		reqB.Host = "localhost"
		reqB.Header.Set("Origin", origin)
		reqB.Header.Set("Authorization", "Bearer tok-alireza")
		recB := httptest.NewRecorder()
		srvActive.Handler().ServeHTTP(recB, reqB)
		if recB.Code != http.StatusOK {
			t.Fatalf("register/begin: expected 200, got %d: %s", recB.Code, recB.Body.String())
		}
		var respB struct {
			ChallengeID string                      `json:"challenge_id"`
			Options     protocol.CredentialCreation `json:"options"`
		}
		_ = json.Unmarshal(recB.Body.Bytes(), &respB)

		attCred := key.makeRegistrationCredential(t, respB.Options.Response.Challenge.String(), rpID, origin)
		body, _ := json.Marshal(map[string]any{
			"challenge_id": respB.ChallengeID,
			"credential":   attCred,
		})
		reqF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/register/finish", bytes.NewReader(body))
		reqF.Host = "localhost"
		reqF.Header.Set("Origin", origin)
		reqF.Header.Set("Authorization", "Bearer tok-alireza")
		recF := httptest.NewRecorder()
		srvActive.Handler().ServeHTTP(recF, reqF)
		if recF.Code != http.StatusCreated {
			t.Fatalf("register/finish: expected 201, got %d: %s", recF.Code, recF.Body.String())
		}
	}

	// 2. Offboard alireza (only partner remains active) and attempt WebAuthn login
	srvOffboarded := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-partner":{"actor_id":"partner","role":"operator"}}`,
	})

	reqLB := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/begin", nil)
	reqLB.Host = "localhost"
	reqLB.Header.Set("Origin", origin)
	recLB := httptest.NewRecorder()
	srvOffboarded.Handler().ServeHTTP(recLB, reqLB)
	if recLB.Code != http.StatusOK {
		t.Fatalf("login/begin: expected 200, got %d: %s", recLB.Code, recLB.Body.String())
	}
	var respLB struct {
		ChallengeID string                       `json:"challenge_id"`
		Options     protocol.CredentialAssertion `json:"options"`
	}
	_ = json.Unmarshal(recLB.Body.Bytes(), &respLB)

	assertion := key.makeAssertionCredential(t, respLB.Options.Response.Challenge.String(), rpID, origin, 1, true)
	body, _ := json.Marshal(map[string]any{
		"challenge_id": respLB.ChallengeID,
		"credential":   assertion,
	})
	reqLF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/login/finish", bytes.NewReader(body))
	reqLF.Host = "localhost"
	reqLF.Header.Set("Origin", origin)
	recLF := httptest.NewRecorder()
	srvOffboarded.Handler().ServeHTTP(recLF, reqLF)
	if recLF.Code != http.StatusForbidden {
		t.Fatalf("offboarded operator login/finish: expected 403, got %d: %s", recLF.Code, recLF.Body.String())
	}

	// 3. Verify GitHubOAuth.AllowedUsers case-insensitive matching in isActiveOperator
	oauthAuth := compileAuthConfig(AuthConfig{
		GitHubOAuth: &GitHubOAuthConfig{
			ClientID:     "cid",
			ClientSecret: "csec",
			AllowedUsers: []string{"OctoCat"},
		},
	})
	if !oauthAuth.isActiveOperator("octocat") {
		t.Fatalf("expected isActiveOperator to match GitHubOAuth.AllowedUsers case-insensitively")
	}
	if oauthAuth.isActiveOperator("stranger") {
		t.Fatalf("expected isActiveOperator to reject non-allowlisted user")
	}
}
