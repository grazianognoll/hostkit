"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { publicKeyForCreate, serializeRegistrationCredential } from "../../../lib/webauthn";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function PasskeyMfaPage() {
  const [csrfToken, setCsrfToken] = useState("");
  const [result, setResult] = useState("");

  async function setupPasskey() {
    if (!window.PublicKeyCredential) {
      setResult("This browser does not support WebAuthn.");
      return;
    }

    const beginResp = await fetch(`${API_BASE}/api/auth/mfa/passkey/register/begin`, {
      method: "POST",
      credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const beginPayload = await beginResp.json();
    if (!beginResp.ok) {
      setResult(`Begin failed: ${beginPayload.error || "unknown error"}`);
      return;
    }

    try {
      const credential = await navigator.credentials.create({
        publicKey: publicKeyForCreate(beginPayload.public_key)
      });
      const finishResp = await fetch(`${API_BASE}/api/auth/mfa/passkey/register/finish`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ credential: serializeRegistrationCredential(credential) })
      });
      const finishPayload = await finishResp.json();
      if (!finishResp.ok) {
        setResult(`Finish failed: ${finishPayload.error || "unknown error"}`);
        return;
      }
      setResult("Passkey successfully enabled.");
    } catch (error) {
      setResult(`WebAuthn error: ${error.message}`);
    }
  }

  return (
    <AppShell title="Passkey Setup" subtitle="Run full WebAuthn registration and attestation verification.">
      <Card>
        <CardHeader>
          <CardTitle>WebAuthn Enrollment</CardTitle>
          <CardDescription>Paste CSRF token from login, then complete browser passkey ceremony.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>
            CSRF Token
            <Input value={csrfToken} onChange={(event) => setCsrfToken(event.target.value)} />
          </label>
          <Button onClick={setupPasskey}>Register and Verify Passkey</Button>
          <p className="status-text" style={{ marginTop: "0.8rem" }}>{result}</p>
        </CardContent>
      </Card>
    </AppShell>
  );
}
