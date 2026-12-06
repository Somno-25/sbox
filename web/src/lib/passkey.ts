// Browser WebAuthn Passkey helpers (Base64URL <-> ArrayBuffer & RP origin checks).

export function isIpHostname(hostname: string): boolean {
  const h = hostname.trim().replace(/^\[|\]$/g, "");
  if (!h) return true;
  // IPv4 literal
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(h)) return true;
  // IPv6 literal
  if (h.includes(":")) return true;
  return false;
}

export function getWebAuthnAvailability(): {
  supported: boolean;
  reason?: string;
} {
  if (typeof window === "undefined") {
    return { supported: false, reason: "非浏览器环境" };
  }
  if (!window.isSecureContext) {
    return {
      supported: false,
      reason: "需要 HTTPS 安全连接（或 localhost）才能调用系统通行密钥",
    };
  }
  if (isIpHostname(window.location.hostname)) {
    return {
      supported: false,
      reason: "浏览器规范不支持对纯 IP 地址绑定系统通行密钥，请通过域名 + HTTPS 访问，或直接使用上方的「专属通行证密钥」",
    };
  }
  if (typeof window.PublicKeyCredential === "undefined" || !navigator.credentials) {
    return {
      supported: false,
      reason: "当前浏览器不支持 WebAuthn 通行密钥",
    };
  }
  return { supported: true };
}

export function base64UrlToUint8Array(b64url: string): Uint8Array {
  const padLen = (4 - (b64url.length % 4)) % 4;
  const base64 = b64url.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat(padLen);
  const raw = window.atob(base64);
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i += 1) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}

export function bufferToBase64Url(buf: ArrayBuffer | Uint8Array): string {
  const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
  let binary = "";
  for (let i = 0; i < bytes.byteLength; i += 1) {
    binary += String.fromCharCode(bytes[i]);
  }
  return window
    .btoa(binary)
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/g, "");
}

export interface PasskeyCreateOptionsJSON {
  challenge: string;
  rp: { name: string; id: string };
  user: { id: string; name: string; displayName: string };
  pubKeyCredParams: { type: "public-key"; alg: number }[];
  timeout?: number;
  attestation?: AttestationConveyancePreference;
  excludeCredentials?: { type: "public-key"; id: string }[];
  authenticatorSelection?: AuthenticatorSelectionCriteria;
}

export interface PasskeyRequestOptionsJSON {
  challenge: string;
  rpId: string;
  timeout?: number;
  userVerification?: UserVerificationRequirement;
  allowCredentials?: {
    type: "public-key";
    id: string;
    transports?: AuthenticatorTransport[];
  }[];
}

export async function createBrowserPasskey(opts: PasskeyCreateOptionsJSON): Promise<{
  challenge: string;
  client_data_json: string;
  attestation_object: string;
  transports: string[];
}> {
  const publicKey: PublicKeyCredentialCreationOptions = {
    challenge: base64UrlToUint8Array(opts.challenge) as BufferSource,
    rp: opts.rp,
    user: {
      id: base64UrlToUint8Array(opts.user.id) as BufferSource,
      name: opts.user.name,
      displayName: opts.user.displayName,
    },
    pubKeyCredParams: opts.pubKeyCredParams,
    timeout: opts.timeout ?? 60000,
    attestation: opts.attestation ?? "none",
    authenticatorSelection: opts.authenticatorSelection,
    excludeCredentials: (opts.excludeCredentials || []).map((c) => ({
      type: "public-key" as const,
      id: base64UrlToUint8Array(c.id) as BufferSource,
    })),
  };

  const cred = (await navigator.credentials.create({ publicKey })) as PublicKeyCredential | null;
  if (!cred) {
    throw new Error("未完成系统通行密钥创建");
  }
  const resp = cred.response as AuthenticatorAttestationResponse;
  const transports =
    typeof resp.getTransports === "function" ? resp.getTransports() : [];

  return {
    challenge: opts.challenge,
    client_data_json: bufferToBase64Url(resp.clientDataJSON),
    attestation_object: bufferToBase64Url(resp.attestationObject),
    transports,
  };
}

export async function getBrowserPasskeyAssertion(opts: PasskeyRequestOptionsJSON): Promise<{
  challenge: string;
  credential_id: string;
  client_data_json: string;
  authenticator_data: string;
  signature: string;
}> {
  const publicKey: PublicKeyCredentialRequestOptions = {
    challenge: base64UrlToUint8Array(opts.challenge) as BufferSource,
    rpId: opts.rpId,
    timeout: opts.timeout ?? 60000,
    userVerification: opts.userVerification ?? "preferred",
    allowCredentials: (opts.allowCredentials || []).map((c) => ({
      type: "public-key" as const,
      id: base64UrlToUint8Array(c.id) as BufferSource,
      transports: c.transports,
    })),
  };

  const cred = (await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null;
  if (!cred) {
    throw new Error("未完成系统通行密钥验证");
  }
  const resp = cred.response as AuthenticatorAssertionResponse;

  return {
    challenge: opts.challenge,
    credential_id: bufferToBase64Url(cred.rawId),
    client_data_json: bufferToBase64Url(resp.clientDataJSON),
    authenticator_data: bufferToBase64Url(resp.authenticatorData),
    signature: bufferToBase64Url(resp.signature),
  };
}
