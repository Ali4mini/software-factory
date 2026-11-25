export function isWebAuthnSupported(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.PublicKeyCredential !== "undefined" &&
    typeof navigator !== "undefined" &&
    Boolean(navigator.credentials) &&
    typeof navigator.credentials.get === "function" &&
    typeof navigator.credentials.create === "function"
  );
}

export function base64urlToUint8Array(base64url: string): Uint8Array {
  const normalized = base64url.replace(/-/g, "+").replace(/_/g, "/");
  const padLength = (4 - (normalized.length % 4)) % 4;
  const padded = normalized + "=".repeat(padLength);
  const binary = atob(padded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

export function uint8ArrayToBase64url(buffer: ArrayBuffer | Uint8Array): string {
  const bytes = buffer instanceof Uint8Array ? buffer : new Uint8Array(buffer);
  let binary = "";
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i]);
  }
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function toBufferSource(value: unknown): BufferSource {
  if (typeof value === "string") {
    return base64urlToUint8Array(value) as unknown as BufferSource;
  }
  if (value instanceof Uint8Array || value instanceof ArrayBuffer) {
    return value as BufferSource;
  }
  throw new Error("Expected base64url string or binary buffer in WebAuthn options");
}

function unwrapPublicKey(rawOptions: Record<string, unknown>): Record<string, unknown> {
  if (
    rawOptions.publicKey &&
    typeof rawOptions.publicKey === "object" &&
    !Array.isArray(rawOptions.publicKey)
  ) {
    return rawOptions.publicKey as Record<string, unknown>;
  }
  return rawOptions;
}

function convertDescriptorList(list: unknown): PublicKeyCredentialDescriptor[] | undefined {
  if (!Array.isArray(list)) {
    return undefined;
  }
  return list.map((item) => {
    const entry = item as Record<string, unknown>;
    return {
      ...entry,
      type: (entry.type as PublicKeyCredentialType) || "public-key",
      id: toBufferSource(entry.id),
    } as PublicKeyCredentialDescriptor;
  });
}

export function prepareCreationOptions(
  rawOptions: Record<string, unknown>
): CredentialCreationOptions {
  const pk = unwrapPublicKey(rawOptions);
  const { excludeCredentials: rawExclude, ...restPk } = pk;
  const user = (pk.user ?? {}) as Record<string, unknown>;
  const excludeCredentials = convertDescriptorList(rawExclude);

  return {
    publicKey: {
      ...(restPk as unknown as PublicKeyCredentialCreationOptions),
      challenge: toBufferSource(pk.challenge),
      user: {
        ...(user as unknown as PublicKeyCredentialUserEntity),
        id: toBufferSource(user.id),
      },
      ...(excludeCredentials ? { excludeCredentials } : {}),
    },
  };
}

export function prepareRequestOptions(
  rawOptions: Record<string, unknown>
): CredentialRequestOptions {
  const pk = unwrapPublicKey(rawOptions);
  const { allowCredentials: rawAllow, ...restPk } = pk;
  const allowCredentials = convertDescriptorList(rawAllow);

  return {
    publicKey: {
      ...(restPk as unknown as PublicKeyCredentialRequestOptions),
      challenge: toBufferSource(pk.challenge),
      ...(allowCredentials ? { allowCredentials } : {}),
    },
  };
}

export function serializeAttestationCredential(
  credential: PublicKeyCredential
): Record<string, unknown> {
  const response = credential.response as AuthenticatorAttestationResponse;
  const transports =
    typeof response.getTransports === "function" ? response.getTransports() : undefined;
  const clientExtensionResults =
    typeof credential.getClientExtensionResults === "function"
      ? credential.getClientExtensionResults()
      : {};

  return {
    id: credential.id,
    rawId: uint8ArrayToBase64url(credential.rawId),
    type: credential.type || "public-key",
    ...(credential.authenticatorAttachment
      ? { authenticatorAttachment: credential.authenticatorAttachment }
      : {}),
    clientExtensionResults,
    response: {
      attestationObject: uint8ArrayToBase64url(response.attestationObject),
      clientDataJSON: uint8ArrayToBase64url(response.clientDataJSON),
      ...(transports && transports.length > 0 ? { transports } : {}),
    },
  };
}

export function serializeAssertionCredential(
  credential: PublicKeyCredential
): Record<string, unknown> {
  const response = credential.response as AuthenticatorAssertionResponse;
  const clientExtensionResults =
    typeof credential.getClientExtensionResults === "function"
      ? credential.getClientExtensionResults()
      : {};

  return {
    id: credential.id,
    rawId: uint8ArrayToBase64url(credential.rawId),
    type: credential.type || "public-key",
    ...(credential.authenticatorAttachment
      ? { authenticatorAttachment: credential.authenticatorAttachment }
      : {}),
    clientExtensionResults,
    response: {
      authenticatorData: uint8ArrayToBase64url(response.authenticatorData),
      clientDataJSON: uint8ArrayToBase64url(response.clientDataJSON),
      signature: uint8ArrayToBase64url(response.signature),
      ...(response.userHandle && response.userHandle.byteLength > 0
        ? { userHandle: uint8ArrayToBase64url(response.userHandle) }
        : {}),
    },
  };
}

export function formatWebAuthnError(err: unknown): string {
  if (err && typeof err === "object" && "name" in err) {
    const name = String((err as { name: unknown }).name);
    switch (name) {
      case "NotAllowedError":
        return "Passkey prompt was cancelled or timed out.";
      case "InvalidStateError":
        return "This security key is already registered for your account.";
      case "SecurityError":
        return "Passkeys require a secure HTTPS or localhost origin.";
      case "NotSupportedError":
        return "This browser or device does not support the requested passkey operation.";
      case "AbortError":
        return "Passkey operation was aborted.";
    }
  }
  if (err instanceof Error && err.message.trim() !== "") {
    return err.message;
  }
  return "Passkey operation failed.";
}
