import { FormEvent, useCallback, useEffect, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Fingerprint,
  KeyRound,
  Plus,
  Trash2,
} from "lucide-react";
import {
  APIError,
  Principal,
  WebAuthnCredentialInfo,
  WebAuthnStatusResponse,
  beginWebAuthnRegister,
  deleteWebAuthnCredential,
  fetchWebAuthnCredentials,
  fetchWebAuthnStatus,
  finishWebAuthnRegister,
} from "../api/client";
import {
  formatWebAuthnError,
  isWebAuthnSupported,
  prepareCreationOptions,
  serializeAttestationCredential,
} from "../utils/webauthn";

export interface SecurityKeysPanelProps {
  principal?: Principal | null;
}

type AttachmentChoice = "" | "platform" | "cross-platform";

function formatTimestamp(iso?: string): string {
  if (!iso) {
    return "Never used";
  }
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) {
    return iso;
  }
  return new Date(parsed).toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function SecurityKeysPanel({ principal }: SecurityKeysPanelProps) {
  const [status, setStatus] = useState<WebAuthnStatusResponse | null>(null);
  const [credentials, setCredentials] = useState<WebAuthnCredentialInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [feedback, setFeedback] = useState<string | null>(null);

  const [label, setLabel] = useState("");
  const [attachment, setAttachment] = useState<AttachmentChoice>("");
  const [registering, setRegistering] = useState(false);
  const [deletingId, setDeletingId] = useState<string | null>(null);

  const isOperator =
    !principal ||
    principal.role === "operator" ||
    principal.role === "admin";
  const webauthnSupported = isWebAuthnSupported();

  const actorId = principal?.actor_id;
  const actorRole = principal?.role;

  const loadPanel = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const nextStatus = await fetchWebAuthnStatus();
      setStatus(nextStatus);
      if (nextStatus.enabled && isOperator) {
        try {
          const res = await fetchWebAuthnCredentials();
          setCredentials(res.credentials ?? []);
        } catch (err) {
          if (err instanceof APIError && (err.status === 401 || err.status === 403 || err.status === 404)) {
            setCredentials([]);
          } else {
            setError(
              err instanceof APIError ? err.message : "Failed to load security keys"
            );
          }
        }
      } else {
        setCredentials([]);
      }
    } catch (err) {
      if (err instanceof APIError && err.status === 404) {
        setStatus({ enabled: false, has_credentials: false });
        setCredentials([]);
      } else {
        setStatus(null);
        setError(
          err instanceof APIError
            ? err.message
            : "Failed to check WebAuthn status"
        );
      }
    } finally {
      setLoading(false);
    }
  }, [isOperator, actorId, actorRole]);

  useEffect(() => {
    void loadPanel();
  }, [loadPanel]);

  const handleRegister = async (e: FormEvent) => {
    e.preventDefault();
    if (!status?.enabled || !isOperator || !webauthnSupported || registering) {
      return;
    }

    setRegistering(true);
    setError(null);
    setFeedback(null);

    try {
      const cleanLabel = label.trim();
      const beginRes = await beginWebAuthnRegister({
        ...(cleanLabel ? { label: cleanLabel } : {}),
        ...(attachment ? { authenticator_attachment: attachment } : {}),
      });

      const creationOptions = prepareCreationOptions(beginRes.options);
      const cred = await navigator.credentials.create(creationOptions);
      if (!cred) {
        throw new Error("No passkey credential was returned by the browser.");
      }

      const serialized = serializeAttestationCredential(
        cred as PublicKeyCredential
      );
      const created = await finishWebAuthnRegister({
        challenge_id: beginRes.challenge_id,
        ...(cleanLabel ? { label: cleanLabel } : {}),
        credential: serialized,
      });

      setCredentials((prev) => [...prev, created]);
      setStatus((prev) =>
        prev ? { ...prev, has_credentials: true } : { enabled: true, has_credentials: true }
      );
      setLabel("");
      setFeedback(
        `Registered ${created.label ? `"${created.label}"` : "passkey"} successfully.`
      );
    } catch (err) {
      if (err instanceof APIError) {
        setError(err.message);
      } else {
        setError(formatWebAuthnError(err));
      }
    } finally {
      setRegistering(false);
    }
  };

  const handleDelete = async (cred: WebAuthnCredentialInfo) => {
    if (!isOperator || deletingId) {
      return;
    }
    setDeletingId(cred.id);
    setError(null);
    setFeedback(null);

    try {
      await deleteWebAuthnCredential(cred.id);
      const remaining = credentials.filter((item) => item.id !== cred.id);
      setCredentials(remaining);
      setStatus((prev) =>
        prev ? { ...prev, has_credentials: remaining.length > 0 } : prev
      );
      setFeedback(
        `Removed ${cred.label ? `"${cred.label}"` : "passkey"}.`
      );
    } catch (err) {
      setError(
        err instanceof APIError
          ? err.message
          : "Failed to remove security key"
      );
    } finally {
      setDeletingId(null);
    }
  };

  return (
    <section
      data-testid="security-keys-panel"
      className="rounded-xl border border-[#26262A] bg-[#131316] p-5"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[#26262A] pb-3">
        <div className="flex items-center gap-2">
          <Fingerprint className="h-4 w-4 text-[#B4F224]" />
          <h3 className="text-sm font-semibold text-[#EDEDED]">
            Passkeys &amp; Security Keys
          </h3>
        </div>
        <span
          className={`rounded-full border px-2.5 py-0.5 font-mono text-[11px] font-medium ${
            status?.enabled
              ? "border-[#34D399]/30 bg-[#34D399]/10 text-[#34D399]"
              : "border-[#26262A] bg-[#0E0E10] text-[#71717A]"
          }`}
        >
          {loading
            ? "Checking..."
            : status?.enabled
              ? "WebAuthn enabled"
              : "WebAuthn disabled"}
        </span>
      </div>

      <p className="mt-3 text-xs text-[#A1A1AA]">
        Register Touch ID, Face ID, Windows Hello, or hardware security keys
        (YubiKey) to sign in to the control plane without pasting a bearer
        token.
      </p>

      {error && (
        <div
          role="alert"
          className="mt-3 flex items-start gap-2 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{error}</span>
        </div>
      )}

      {feedback && (
        <div
          role="status"
          className="mt-3 flex items-start gap-2 rounded-lg border border-[#34D399]/35 bg-[#34D399]/10 px-3 py-2 text-xs text-[#34D399]"
        >
          <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{feedback}</span>
        </div>
      )}

      {!loading && status && !status.enabled && (
        <div className="mt-4 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3.5 py-3 text-xs text-[#71717A]">
          WebAuthn passkey authentication is not enabled on this server.
        </div>
      )}

      {!loading && status?.enabled && !webauthnSupported && (
        <div className="mt-4 rounded-lg border border-[#FBBF24]/35 bg-[#FBBF24]/10 px-3.5 py-2.5 text-xs text-[#FBBF24]">
          Passkeys are unavailable in this browser context. WebAuthn requires a
          compatible browser over HTTPS or <code className="font-mono">localhost</code>.
        </div>
      )}

      {!loading && status?.enabled && !isOperator && (
        <div className="mt-4 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3.5 py-2.5 text-xs text-[#71717A]">
          Sign in as an operator to register or revoke passkeys.
        </div>
      )}

      {!loading && status?.enabled && (
        <div className="mt-4 space-y-5">
          {isOperator && webauthnSupported && (
            <form
              onSubmit={(e) => void handleRegister(e)}
              className="grid gap-3 rounded-xl border border-[#26262A] bg-[#0E0E10] p-4 sm:grid-cols-[1fr_220px_auto] sm:items-end"
            >
              <div>
                <label
                  htmlFor="webauthn-key-label"
                  className="block text-xs font-medium text-[#A1A1AA]"
                >
                  Key Label (optional)
                </label>
                <input
                  id="webauthn-key-label"
                  type="text"
                  value={label}
                  onChange={(e) => setLabel(e.target.value)}
                  disabled={registering}
                  placeholder="MacBook Touch ID or YubiKey 5C"
                  className="mt-1 w-full rounded-lg border border-[#26262A] bg-[#131316] px-2.5 py-1.5 font-mono text-xs text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none disabled:opacity-50"
                />
              </div>

              <div>
                <label
                  htmlFor="webauthn-attachment"
                  className="block text-xs font-medium text-[#A1A1AA]"
                >
                  Authenticator Type
                </label>
                <select
                  id="webauthn-attachment"
                  value={attachment}
                  onChange={(e) =>
                    setAttachment(e.target.value as AttachmentChoice)
                  }
                  disabled={registering}
                  className="mt-1 w-full rounded-lg border border-[#26262A] bg-[#131316] px-2.5 py-1.5 font-mono text-xs text-[#EDEDED] focus:border-[#B4F224] focus:outline-none disabled:opacity-50"
                >
                  <option value="">Any authenticator</option>
                  <option value="platform">This device (Touch ID / Hello)</option>
                  <option value="cross-platform">Hardware key (USB / NFC)</option>
                </select>
              </div>

              <button
                type="submit"
                disabled={registering}
                className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-[#B4F224] px-3.5 py-1.5 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Plus className="h-3.5 w-3.5" />
                <span>
                  {registering ? "Waiting for key..." : "Register Passkey"}
                </span>
              </button>
            </form>
          )}

          <div className="space-y-2">
            <div className="flex items-center justify-between text-xs">
              <span className="font-medium text-[#A1A1AA]">
                Registered Credentials
              </span>
              <span className="font-mono text-[11px] text-[#71717A]">
                {credentials.length}{" "}
                {credentials.length === 1 ? "key" : "keys"}
              </span>
            </div>

            {credentials.length === 0 ? (
              <div className="rounded-lg border border-dashed border-[#26262A] bg-[#0E0E10] px-4 py-4 text-center text-xs text-[#71717A]">
                No passkeys or security keys registered yet.
              </div>
            ) : (
              <ul className="space-y-2">
                {credentials.map((cred) => {
                  const busy = deletingId === cred.id;
                  return (
                    <li
                      key={cred.id}
                      data-testid={`webauthn-cred-${cred.id}`}
                      className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-[#26262A] bg-[#0E0E10] px-3.5 py-2.5"
                    >
                      <div className="min-w-0 space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <KeyRound className="h-3.5 w-3.5 shrink-0 text-[#B4F224]" />
                          <span className="text-xs font-semibold text-[#EDEDED]">
                            {cred.label || "Unnamed passkey"}
                          </span>
                          {(cred.transports ?? []).map((t) => (
                            <span
                              key={t}
                              className="rounded border border-[#26262A] bg-[#131316] px-1.5 py-0.5 font-mono text-[10px] text-[#A1A1AA]"
                            >
                              {t}
                            </span>
                          ))}
                          <span
                            className={`rounded border px-1.5 py-0.5 font-mono text-[10px] ${
                              cred.backup_state
                                ? "border-[#38BDF8]/30 bg-[#38BDF8]/10 text-[#38BDF8]"
                                : "border-[#26262A] bg-[#131316] text-[#71717A]"
                            }`}
                          >
                            {cred.backup_state ? "Synced" : "Device-bound"}
                          </span>
                        </div>
                        <div className="flex flex-wrap items-center gap-3 font-mono text-[11px] text-[#71717A]">
                          <span>Added {formatTimestamp(cred.created_at)}</span>
                          <span>Last used: {formatTimestamp(cred.last_used_at)}</span>
                        </div>
                      </div>

                      {isOperator && (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => void handleDelete(cred)}
                          aria-label={`Remove ${cred.label || cred.id}`}
                          className="inline-flex items-center gap-1 rounded-lg border border-[#26262A] bg-[#131316] px-2.5 py-1 text-xs font-medium text-[#A1A1AA] transition-colors hover:border-[#F87171]/40 hover:bg-[#F87171]/10 hover:text-[#F87171] disabled:cursor-not-allowed disabled:opacity-40"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                          <span>{busy ? "Removing..." : "Revoke"}</span>
                        </button>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </div>
      )}
    </section>
  );
}

export default SecurityKeysPanel;
