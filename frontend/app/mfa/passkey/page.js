"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { publicKeyForCreate, serializeRegistrationCredential } from "../../../lib/webauthn";
import { useCsrf } from "../../../hooks/use-csrf";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function PasskeyMfaPage() {
  const csrfToken = useCsrf();
  const [result, setResult] = useState("");
  const [passkeys, setPasskeys] = useState([]);
  const [loading, setLoading] = useState(false);

  useEffect(() => { loadPasskeys(); }, []);

  async function loadPasskeys() {
    setLoading(true);
    try {
      const res = await fetch(`${API_BASE}/api/auth/mfa/passkeys`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setPasskeys(data.passkeys || []);
    } catch { /* ignore */ }
    finally { setLoading(false); }
  }

  async function setupPasskey() {
    setResult("");
    if (!window.PublicKeyCredential) { setResult("This browser does not support WebAuthn."); return; }

    const beginResp = await fetch(`${API_BASE}/api/auth/mfa/passkey/register/begin`, {
      method: "POST", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const beginPayload = await beginResp.json();
    if (!beginResp.ok) { setResult(`Begin failed: ${beginPayload.error}`); return; }

    try {
      const credential = await navigator.credentials.create({ publicKey: publicKeyForCreate(beginPayload.public_key) });
      const finishResp = await fetch(`${API_BASE}/api/auth/mfa/passkey/register/finish`, {
        method: "POST", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ credential: serializeRegistrationCredential(credential) })
      });
      const finishPayload = await finishResp.json();
      if (!finishResp.ok) { setResult(`Finish failed: ${finishPayload.error}`); return; }
      setResult("Passkey registered.");
      loadPasskeys();
    } catch (error) { setResult(`WebAuthn error: ${error.message}`); }
  }

  async function revokePasskey(id) {
    setResult("");
    const res = await fetch(`${API_BASE}/api/auth/mfa/passkeys/${id}`, {
      method: "DELETE", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const data = await res.json();
    if (!res.ok) { setResult(`Revoke failed: ${data.error}`); return; }
    setResult("Passkey revoked.");
    loadPasskeys();
  }

  return (
    <AppShell title="Passkey Setup" subtitle="Register and manage WebAuthn passkeys.">
      <Card>
        <CardHeader>
          <CardTitle>Register Passkey</CardTitle>
          <CardDescription>Complete the browser passkey ceremony to add a new credential.</CardDescription>
        </CardHeader>
        <CardContent>
          <Button onClick={setupPasskey}>Register New Passkey</Button>
          {result && <p className="status-text" style={{ marginTop: "0.8rem" }}>{result}</p>}
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Registered Passkeys</CardTitle></CardHeader>
        <CardContent>
          <table className="table">
            <thead><tr><th>ID</th><th>Enabled</th><th>Created</th><th /></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={4} /> :
               (passkeys || []).length === 0 ? <TableEmpty cols={4} message="No passkeys registered yet" /> :
               passkeys.map((pk) => (
                <tr key={pk.id}>
                  <td>{pk.id}</td>
                  <td>{pk.enabled ? "Yes" : "No"}</td>
                  <td>{pk.created_at ? new Date(pk.created_at).toLocaleDateString() : "—"}</td>
                  <td><Button variant="danger" onClick={() => revokePasskey(pk.id)}>Revoke</Button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardContent>
      </Card>
    </AppShell>
  );
}
