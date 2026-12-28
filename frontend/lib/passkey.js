import { api } from "./api";
import { publicKeyForCreate, serializeRegistrationCredential } from "./webauthn";

export async function registerPasskey(csrf) {
  if (!window.PublicKeyCredential) throw new Error("Passkeys need a supported browser and HTTPS or localhost.");
  const options = { method: "POST", csrf, redirectOnUnauthorized: false };
  const data = await api("/api/auth/mfa/passkey/register/begin", options);
  const credential = await navigator.credentials.create({ publicKey: publicKeyForCreate(data.public_key) });
  await api("/api/auth/mfa/passkey/register/finish", {
    ...options, body: { credential: serializeRegistrationCredential(credential) },
  });
}
