"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function TotpMfaPage() {
  const [csrfToken, setCsrfToken] = useState("");
  const [factorId, setFactorID] = useState("");
  const [secret, setSecret] = useState("");
  const [otpauthURL, setOtpauthURL] = useState("");
  const [code, setCode] = useState("");
  const [result, setResult] = useState("");

  async function enroll() {
    const response = await fetch(`${API_BASE}/api/auth/mfa/totp/enroll`, {
      method: "POST",
      credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) {
      setResult(`Enroll failed: ${payload.error || "unknown error"}`);
      return;
    }
    setFactorID(String(payload.factor_id));
    setSecret(payload.secret || "");
    setOtpauthURL(payload.otpauth_url || "");
    setResult("Enrollment created. Scan in your authenticator app.");
  }

  async function verify() {
    const response = await fetch(`${API_BASE}/api/auth/mfa/totp/verify`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ factor_id: Number(factorId), code })
    });
    const payload = await response.json();
    if (!response.ok) {
      setResult(`Verify failed: ${payload.error || "unknown error"}`);
      return;
    }
    setResult("TOTP enabled.");
  }

  return (
    <AppShell title="TOTP Setup" subtitle="Enroll and verify one-time code MFA.">
      <Card>
        <CardHeader>
          <CardTitle>Enrollment</CardTitle>
          <CardDescription>Login first, then use your CSRF token from the login response.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>
            CSRF Token
            <Input value={csrfToken} onChange={(event) => setCsrfToken(event.target.value)} />
          </label>
          <Button onClick={enroll}>Enroll TOTP</Button>
          {secret ? (
            <div style={{ marginTop: "0.9rem" }}>
              <p className="status-text">Factor ID: <code>{factorId}</code></p>
              <p className="status-text">Secret: <code>{secret}</code></p>
              <p className="status-text">URI: <code>{otpauthURL}</code></p>
            </div>
          ) : null}
          <hr style={{ margin: "1rem 0", borderColor: "rgba(148,163,184,0.2)" }} />
          <label>
            Verification Code
            <Input value={code} onChange={(event) => setCode(event.target.value)} />
          </label>
          <Button variant="secondary" onClick={verify}>Verify</Button>
          <p className="status-text" style={{ marginTop: "0.8rem" }}>{result}</p>
        </CardContent>
      </Card>
    </AppShell>
  );
}
