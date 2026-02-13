function toBase64URL(bytes) {
  const value = btoa(String.fromCharCode(...bytes));
  return value.replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function fromBase64URL(base64url) {
  const padded = `${base64url}==`.slice(0, base64url.length + ((4 - (base64url.length % 4)) % 4));
  const base64 = padded.replace(/-/g, "+").replace(/_/g, "/");
  const binary = atob(base64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes.buffer;
}

export function publicKeyForCreate(options) {
  const publicKey = structuredClone(options);
  publicKey.challenge = fromBase64URL(publicKey.challenge);
  publicKey.user.id = fromBase64URL(publicKey.user.id);
  if (Array.isArray(publicKey.excludeCredentials)) {
    publicKey.excludeCredentials = publicKey.excludeCredentials.map((item) => ({
      ...item,
      id: fromBase64URL(item.id)
    }));
  }
  return publicKey;
}

export function publicKeyForGet(options) {
  const publicKey = structuredClone(options);
  publicKey.challenge = fromBase64URL(publicKey.challenge);
  if (Array.isArray(publicKey.allowCredentials)) {
    publicKey.allowCredentials = publicKey.allowCredentials.map((item) => ({
      ...item,
      id: fromBase64URL(item.id)
    }));
  }
  return publicKey;
}

export function serializeRegistrationCredential(credential) {
  const response = credential.response;
  return {
    id: credential.id,
    rawId: toBase64URL(new Uint8Array(credential.rawId)),
    type: credential.type,
    response: {
      attestationObject: toBase64URL(new Uint8Array(response.attestationObject)),
      clientDataJSON: toBase64URL(new Uint8Array(response.clientDataJSON))
    },
    clientExtensionResults: credential.getClientExtensionResults()
  };
}

export function serializeAssertionCredential(credential) {
  const response = credential.response;
  return {
    id: credential.id,
    rawId: toBase64URL(new Uint8Array(credential.rawId)),
    type: credential.type,
    response: {
      authenticatorData: toBase64URL(new Uint8Array(response.authenticatorData)),
      clientDataJSON: toBase64URL(new Uint8Array(response.clientDataJSON)),
      signature: toBase64URL(new Uint8Array(response.signature)),
      userHandle: response.userHandle ? toBase64URL(new Uint8Array(response.userHandle)) : ""
    },
    clientExtensionResults: credential.getClientExtensionResults()
  };
}
