import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import App from "../App";
import { SecurityKeysPanel } from "../components/SecurityKeysPanel";
import { OPERATOR_TOKEN_STORAGE_KEY, Principal, getOperatorToken, setOperatorToken } from "../api/client";
import {
  base64urlToUint8Array,
  formatWebAuthnError,
  prepareCreationOptions,
  prepareRequestOptions,
  serializeAssertionCredential,
  serializeAttestationCredential,
  uint8ArrayToBase64url,
} from "../utils/webauthn";

const OPERATOR_PRINCIPAL: Principal = {
  actor_type: "human",
  actor_id: "alireza",
  role: "operator",
};

function jsonResponse(payload: unknown, status = 200): Response {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function makeSSEStream(): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({
    start() {
      // Keep stream open without emitting events
    },
  });
}

function installWebAuthnMocks(
  overrides: {
    get?: ReturnType<typeof vi.fn>;
    create?: ReturnType<typeof vi.fn>;
  } = {}
) {
  const getMock = overrides.get ?? vi.fn();
  const createMock = overrides.create ?? vi.fn();

  Object.defineProperty(window, "PublicKeyCredential", {
    configurable: true,
    writable: true,
    value: class MockPublicKeyCredential {},
  });

  Object.defineProperty(navigator, "credentials", {
    configurable: true,
    writable: true,
    value: {
      get: getMock,
      create: createMock,
    },
  });

  return { getMock, createMock };
}

describe("WebAuthn utilities & UI", () => {
  beforeEach(() => {
    setOperatorToken(null);
    window.localStorage.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("converts base64url <-> Uint8Array and prepares/serializes WebAuthn payloads", () => {
    const sample = new Uint8Array([0, 255, 62, 63, 128, 129, 130]);
    const encoded = uint8ArrayToBase64url(sample);
    expect(encoded).not.toContain("+");
    expect(encoded).not.toContain("/");
    expect(encoded).not.toContain("=");
    expect(Array.from(base64urlToUint8Array(encoded))).toEqual(Array.from(sample));

    const creation = prepareCreationOptions({
      publicKey: {
        challenge: encoded,
        rp: { id: "localhost", name: "Software Factory" },
        user: { id: "YWxpcmV6YQ", name: "alireza", displayName: "alireza" },
        pubKeyCredParams: [{ type: "public-key", alg: -7 }],
        excludeCredentials: [{ type: "public-key", id: "Y3JlZC0x" }],
      },
    });
    expect(creation.publicKey?.challenge).toBeInstanceOf(Uint8Array);
    expect(creation.publicKey?.user.id).toBeInstanceOf(Uint8Array);
    expect(creation.publicKey?.excludeCredentials?.[0].id).toBeInstanceOf(Uint8Array);

    const request = prepareRequestOptions({
      publicKey: {
        challenge: encoded,
        rpId: "localhost",
        allowCredentials: [{ type: "public-key", id: "Y3JlZC0y" }],
      },
    });
    expect(request.publicKey?.challenge).toBeInstanceOf(Uint8Array);
    expect(request.publicKey?.allowCredentials?.[0].id).toBeInstanceOf(Uint8Array);

    const creationWithNullExclude = prepareCreationOptions({
      publicKey: {
        challenge: encoded,
        rp: { id: "localhost", name: "Software Factory" },
        user: { id: "YWxpcmV6YQ", name: "alireza", displayName: "alireza" },
        pubKeyCredParams: [{ type: "public-key", alg: -7 }],
        excludeCredentials: null,
      },
    });
    expect("excludeCredentials" in (creationWithNullExclude.publicKey ?? {})).toBe(false);

    const requestWithNullAllow = prepareRequestOptions({
      publicKey: {
        challenge: encoded,
        rpId: "localhost",
        allowCredentials: null,
      },
    });
    expect("allowCredentials" in (requestWithNullAllow.publicKey ?? {})).toBe(false);

    const rawId = new Uint8Array([1, 2, 3]).buffer;
    const clientDataJSON = new Uint8Array([4, 5]).buffer;
    const attestationObject = new Uint8Array([6, 7]).buffer;
    const mockAttestation = {
      id: "AQID",
      rawId,
      type: "public-key",
      authenticatorAttachment: "platform",
      getClientExtensionResults: () => ({ credProps: { rk: true } }),
      response: {
        clientDataJSON,
        attestationObject,
        getTransports: () => ["internal", "hybrid"],
      },
    } as unknown as PublicKeyCredential;

    expect(serializeAttestationCredential(mockAttestation)).toEqual({
      id: "AQID",
      rawId: "AQID",
      type: "public-key",
      authenticatorAttachment: "platform",
      clientExtensionResults: { credProps: { rk: true } },
      response: {
        attestationObject: "Bgc",
        clientDataJSON: "BAU",
        transports: ["internal", "hybrid"],
      },
    });

    const authenticatorData = new Uint8Array([8, 9]).buffer;
    const signature = new Uint8Array([10, 11]).buffer;
    const userHandle = new Uint8Array([12, 13]).buffer;
    const mockAssertion = {
      id: "AQID",
      rawId,
      type: "public-key",
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON,
        authenticatorData,
        signature,
        userHandle,
      },
    } as unknown as PublicKeyCredential;

    expect(serializeAssertionCredential(mockAssertion)).toEqual({
      id: "AQID",
      rawId: "AQID",
      type: "public-key",
      clientExtensionResults: {},
      response: {
        authenticatorData: "CAk",
        clientDataJSON: "BAU",
        signature: "Cgs",
        userHandle: "DA0",
      },
    });

    const notAllowed = new DOMException("cancelled", "NotAllowedError");
    expect(formatWebAuthnError(notAllowed)).toMatch(/cancelled or timed out/i);
  });

  it("SecurityKeysPanel lists, registers, and revokes passkeys", async () => {
    setOperatorToken("op-token");
    const createMock = vi.fn().mockResolvedValue({
      id: "bmV3LWNyZWQ",
      rawId: new Uint8Array([1, 2, 3, 4]).buffer,
      type: "public-key",
      authenticatorAttachment: "cross-platform",
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON: new Uint8Array([10, 11]).buffer,
        attestationObject: new Uint8Array([12, 13]).buffer,
        getTransports: () => ["usb"],
      },
    });
    installWebAuthnMocks({ create: createMock });

    const existingCred = {
      id: "wk-1",
      actor_id: "alireza",
      label: "MacBook Touch ID",
      transports: ["internal"],
      backup_eligible: true,
      backup_state: true,
      created_at: "2026-11-24T10:00:00Z",
    };
    const createdCred = {
      id: "wk-2",
      actor_id: "alireza",
      label: "YubiKey 5C",
      transports: ["usb"],
      backup_eligible: false,
      backup_state: false,
      created_at: "2026-11-25T10:00:00Z",
    };

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method ?? "GET";
      if (url === "/api/v1/auth/webauthn/status") {
        return Promise.resolve(jsonResponse({ enabled: true, has_credentials: true }));
      }
      if (url === "/api/v1/auth/webauthn/credentials" && method === "GET") {
        return Promise.resolve(jsonResponse({ credentials: [existingCred] }));
      }
      if (url === "/api/v1/auth/webauthn/register/begin" && method === "POST") {
        return Promise.resolve(
          jsonResponse({
            challenge_id: "reg-ch-1",
            options: {
              publicKey: {
                challenge: "AQID",
                rp: { id: "localhost", name: "Software Factory" },
                user: { id: "YWxpcmV6YQ", name: "alireza", displayName: "alireza" },
                pubKeyCredParams: [{ type: "public-key", alg: -7 }],
              },
            },
          })
        );
      }
      if (url === "/api/v1/auth/webauthn/register/finish" && method === "POST") {
        return Promise.resolve(jsonResponse(createdCred, 201));
      }
      if (url === "/api/v1/auth/webauthn/credentials/wk-1" && method === "DELETE") {
        return Promise.resolve(jsonResponse({ ok: true }));
      }
      return Promise.resolve(jsonResponse({}, 404));
    });

    render(<SecurityKeysPanel principal={OPERATOR_PRINCIPAL} />);

    expect(await screen.findByText("MacBook Touch ID")).toBeInTheDocument();
    expect(screen.getByText("Synced")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/Key Label/i), {
      target: { value: "YubiKey 5C" },
    });
    fireEvent.change(screen.getByLabelText(/Authenticator Type/i), {
      target: { value: "cross-platform" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Register Passkey/i }));

    expect(await screen.findByText("YubiKey 5C")).toBeInTheDocument();
    expect(createMock).toHaveBeenCalledTimes(1);

    const registerBeginCall = fetchSpy.mock.calls.find(
      ([u]) => u === "/api/v1/auth/webauthn/register/begin"
    );
    expect(JSON.parse(String(registerBeginCall?.[1]?.body))).toEqual({
      label: "YubiKey 5C",
      authenticator_attachment: "cross-platform",
    });

    fireEvent.click(screen.getByRole("button", { name: /Remove MacBook Touch ID/i }));
    await waitFor(() => {
      expect(screen.queryByText("MacBook Touch ID")).not.toBeInTheDocument();
    });
    expect(screen.getByText("YubiKey 5C")).toBeInTheDocument();
  });

  it("SecurityKeysPanel renders disabled notice when WebAuthn is disabled", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      jsonResponse({ enabled: false, has_credentials: false })
    );

    render(<SecurityKeysPanel principal={OPERATOR_PRINCIPAL} />);

    expect(await screen.findByText("WebAuthn disabled")).toBeInTheDocument();
    expect(
      screen.getByText(/WebAuthn passkey authentication is not enabled on this server/i)
    ).toBeInTheDocument();
  });

  it("App sign-in screen supports passkey authentication when enabled with credentials", async () => {
    const getMock = vi.fn().mockResolvedValue({
      id: "Y3JlZC0x",
      rawId: new Uint8Array([1, 2, 3]).buffer,
      type: "public-key",
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON: new Uint8Array([4, 5]).buffer,
        authenticatorData: new Uint8Array([6, 7]).buffer,
        signature: new Uint8Array([8, 9]).buffer,
        userHandle: new Uint8Array([10]).buffer,
      },
    });
    installWebAuthnMocks({ get: getMock });

    let authenticated = false;
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method ?? "GET";

      if (url === "/api/v1/auth/webauthn/status") {
        return Promise.resolve(jsonResponse({ enabled: true, has_credentials: true }));
      }
      if (url === "/api/v1/auth/webauthn/login/begin" && method === "POST") {
        return Promise.resolve(
          jsonResponse({
            challenge_id: "login-ch-1",
            options: {
              publicKey: {
                challenge: "AQID",
                rpId: "localhost",
                allowCredentials: [{ type: "public-key", id: "Y3JlZC0x" }],
              },
            },
          })
        );
      }
      if (url === "/api/v1/auth/webauthn/login/finish" && method === "POST") {
        authenticated = true;
        return Promise.resolve(jsonResponse({ principal: OPERATOR_PRINCIPAL }));
      }
      if (!authenticated && url === "/api/v1/me") {
        return Promise.resolve(jsonResponse({ error: "unauthorized" }, 401));
      }
      if (!authenticated) {
        return Promise.resolve(jsonResponse({ error: "unauthorized" }, 401));
      }

      if (url === "/api/v1/me") {
        return Promise.resolve(jsonResponse(OPERATOR_PRINCIPAL));
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          jsonResponse({
            project: "demo",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.1,
              free_mem_mb: 4096,
              healthy_streak: 3,
              checked_at: "2026-11-25T10:00:00Z",
            },
          })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(jsonResponse({ runs: [] }));
      }
      if (url === "/api/v1/config") {
        return Promise.resolve(jsonResponse({ read_only: true, config: null, lock: null }));
      }
      if (url === "/api/v1/health") {
        return Promise.resolve(
          jsonResponse({ ok: true, status: "ok", sqlite: { ok: true }, plugins: {} })
        );
      }
      if (url === "/api/v1/sandbox/status") {
        return Promise.resolve(
          jsonResponse({ configured: false, ready: true, can_build: false })
        );
      }
      if (url.startsWith("/api/v1/widgets")) {
        return Promise.resolve(jsonResponse({ widgets: [] }));
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream(), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(jsonResponse({}, 404));
    });

    render(<App />);

    const passkeyBtn = await screen.findByRole("button", {
      name: /Sign in with Passkey \/ Security Key/i,
    });
    fireEvent.click(passkeyBtn);

    expect(await screen.findByTestId("operator-identity")).toHaveTextContent("alireza");
    expect(getMock).toHaveBeenCalledTimes(1);
  });

  it("clears stale localStorage bearer token on passkey sign-in before refreshing snapshot", async () => {
    window.localStorage.setItem(OPERATOR_TOKEN_STORAGE_KEY, "stale-expired-token");
    setOperatorToken("stale-expired-token");

    const getMock = vi.fn().mockResolvedValue({
      id: "Y3JlZC0x",
      rawId: new Uint8Array([1, 2, 3]).buffer,
      type: "public-key",
      getClientExtensionResults: () => ({}),
      response: {
        clientDataJSON: new Uint8Array([4, 5]).buffer,
        authenticatorData: new Uint8Array([6, 7]).buffer,
        signature: new Uint8Array([8, 9]).buffer,
      },
    });
    installWebAuthnMocks({ get: getMock });

    let sessionIssued = false;
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method ?? "GET";
      const headers = (init?.headers ?? {}) as Record<string, string>;
      const authHeader = headers["Authorization"] ?? headers["authorization"];

      if (url === "/api/v1/auth/webauthn/status") {
        return Promise.resolve(jsonResponse({ enabled: true, has_credentials: true }));
      }
      if (url === "/api/v1/auth/webauthn/login/begin" && method === "POST") {
        return Promise.resolve(
          jsonResponse({
            challenge_id: "login-ch-stale",
            options: {
              publicKey: {
                challenge: "AQID",
                rpId: "localhost",
              },
            },
          })
        );
      }
      if (url === "/api/v1/auth/webauthn/login/finish" && method === "POST") {
        sessionIssued = true;
        return Promise.resolve(jsonResponse({ principal: OPERATOR_PRINCIPAL }));
      }
      if (authHeader === "Bearer stale-expired-token") {
        return Promise.resolve(jsonResponse({ error: "invalid bearer token" }, 401));
      }
      if (!sessionIssued) {
        return Promise.resolve(jsonResponse({ error: "unauthorized" }, 401));
      }

      if (url === "/api/v1/me") {
        return Promise.resolve(jsonResponse(OPERATOR_PRINCIPAL));
      }
      if (url === "/api/v1/capacity") {
        return Promise.resolve(
          jsonResponse({
            project: "demo",
            tenant_caps: { cpu_limit: "2.0", memory_limit: "4g", io_weight: 100 },
            active_runs: 0,
            active_run_ids: [],
            queue_paused: false,
            preemption: {
              admitting: true,
              preempted: false,
              load_avg_ratio: 0.1,
              free_mem_mb: 4096,
              healthy_streak: 3,
              checked_at: "2026-11-25T10:00:00Z",
            },
          })
        );
      }
      if (url.startsWith("/api/v1/runs")) {
        return Promise.resolve(jsonResponse({ runs: [] }));
      }
      if (url === "/api/v1/config") {
        return Promise.resolve(jsonResponse({ read_only: true, config: null, lock: null }));
      }
      if (url === "/api/v1/health") {
        return Promise.resolve(
          jsonResponse({ ok: true, status: "ok", sqlite: { ok: true }, plugins: {} })
        );
      }
      if (url === "/api/v1/sandbox/status") {
        return Promise.resolve(
          jsonResponse({ configured: false, ready: true, can_build: false })
        );
      }
      if (url.startsWith("/api/v1/widgets")) {
        return Promise.resolve(jsonResponse({ widgets: [] }));
      }
      if (url.startsWith("/api/v1/events/stream")) {
        return Promise.resolve(
          new Response(makeSSEStream(), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          })
        );
      }
      return Promise.resolve(jsonResponse({}, 404));
    });

    render(<App />);

    const passkeyBtn = await screen.findByRole("button", {
      name: /Sign in with Passkey \/ Security Key/i,
    });
    fireEvent.click(passkeyBtn);

    expect(await screen.findByTestId("operator-identity")).toHaveTextContent("alireza");
    expect(getOperatorToken()).toBeNull();
    expect(window.localStorage.getItem(OPERATOR_TOKEN_STORAGE_KEY)).toBeNull();
  });
});
