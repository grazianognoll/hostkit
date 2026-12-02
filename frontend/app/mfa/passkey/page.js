"use client";

import Link from "next/link";
import { useState } from "react";
import { AuthLayout } from "../../../components/layout/auth-layout";
import { Button } from "../../../components/ui/button";
import { EmptyState, Table } from "../../../components/ui/data";
import { useConfirm } from "../../../components/ui/dialog";
import { Alert, Skeleton, useToast } from "../../../components/ui/feedback";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { useApi } from "../../../hooks/use-api";
import { api } from "../../../lib/api";
import { formatDate } from "../../../lib/format.mjs";
import { publicKeyForCreate, serializeRegistrationCredential } from "../../../lib/webauthn";

export default function PasskeyMfaPage() {
  const passkeys = useApi("/api/auth/mfa/passkeys", { redirectOnUnauthorized: false });
  const profile = useApi("/api/me/profile", { redirectOnUnauthorized: false });
  const confirm = useConfirm();
  const toast = useToast();
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [registered, setRegistered] = useState(false);

  async function register() {
    setBusy("register");
    setError("");
    try {
      if (!window.PublicKeyCredential) throw new Error("This browser does not support passkeys.");
      const data = await api("/api/auth/mfa/passkey/register/begin", { method: "POST", redirectOnUnauthorized: false });
      const credential = await navigator.credentials.create({ publicKey: publicKeyForCreate(data.public_key) });
      await api("/api/auth/mfa/passkey/register/finish", { method: "POST", redirectOnUnauthorized: false, body: {
        credential: serializeRegistrationCredential(credential),
      } });
      setRegistered(true);
      toast("Passkey registered.");
      void passkeys.refresh();
    } catch (failure) { setError(failure.message); }
    finally { setBusy(""); }
  }

  async function revoke(id) {
    if (!await confirm({ title: "Revoke this passkey?", body: "This passkey will no longer work for signing in.", confirmLabel: "Revoke passkey", danger: true })) return;
    setBusy(String(id));
    setError("");
    try {
      await api(`/api/auth/mfa/passkeys/${id}`, { method: "DELETE", redirectOnUnauthorized: false });
      toast("Passkey revoked.");
      void passkeys.refresh();
    } catch (failure) { setError(failure.message); }
    finally { setBusy(""); }
  }

  const unavailable = passkeys.error || profile.error;
  const canManage = passkeys.data && profile.data && !profile.data.impersonating;
  return <AuthLayout title="Passkeys" subtitle="Use your device or security key to verify your identity at sign-in.">
    {error && <Alert tone="danger">{error}</Alert>}
    {unavailable && <Alert tone="danger">{unavailable.message}
      {unavailable.status === 401 && <> <Link href="/login?next=%2Fmfa%2Fpasskey">Sign in</Link></>}
    </Alert>}
    {passkeys.loading ? <Skeleton label="Loading passkeys" /> : passkeys.data && <>
      {canManage && <div><Button loading={busy === "register"} disabled={Boolean(busy)} onClick={register}>Register a passkey</Button></div>}
      {passkeys.data.passkeys?.length ? <Table caption="Registered passkeys">
        <thead><tr><th scope="col">ID</th><th scope="col">Status</th><th scope="col">Created</th><th scope="col">Actions</th></tr></thead>
        <tbody>{passkeys.data.passkeys.map((key) => <tr key={key.id}>
          <td><code>{key.id}</code></td><td>{key.enabled ? "Enabled" : "Disabled"}</td><td>{formatDate(key.created_at)}</td>
          <td>{canManage && <Button size="sm" variant="danger" loading={busy === String(key.id)} disabled={Boolean(busy)}
            onClick={() => revoke(key.id)}>Revoke</Button>}</td>
        </tr>)}</tbody>
      </Table> : <EmptyState icon="key" title="No passkeys registered" text="Register a passkey from a device you trust." />}
    </>}
    {canManage && (registered || profile.data.totp_enabled || profile.data.passkey_enabled) && <RecoveryCodes />}
    <p className="auth-footer"><Link href="/settings/profile">Back to profile</Link></p>
  </AuthLayout>;
}
