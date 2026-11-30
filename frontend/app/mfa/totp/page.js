"use client";

import { useState } from "react";
import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { useCsrf } from "../../../hooks/use-csrf";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function TotpMfaPage() {
  const csrfToken = useCsrf();
  const [enrollmentComplete, setEnrollmentComplete] = useState(false);
  const [factorId, setFactorID] = useState("");
  const [secret, setSecret] = useState("");
  const [otpauthURL, setOtpauthURL] = useState("");
  const [code, setCode] = useState("");
  const [result, setResult] = useState("");

  function enrollmentCsrf() {
    return sessionStorage.getItem("hostkit_enrollment_csrf");
  }

  async function enroll() {
    setResult("");
    const response = await fetch(`${API_BASE}/api/auth/mfa/totp/enroll`, {
      method: "POST", credentials: "include",
      headers: { "X-CSRF-Token": enrollmentCsrf() || csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) { setResult(`Enroll failed: ${payload.error}`); return; }
    setFactorID(String(payload.factor_id));
    setSecret(payload.secret || "");
    setOtpauthURL(payload.otpauth_url || "");
    setResult("Enrollment created. Scan in your authenticator app.");
  }

  async function verify() {
    setResult("");
    const response = await fetch(`${API_BASE}/api/auth/mfa/totp/verify`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": enrollmentCsrf() || csrfToken },
      body: JSON.stringify({ factor_id: Number(factorId), code })
    });
    const payload = await response.json();
    if (!response.ok) { setResult(`Verify failed: ${payload.error}`); return; }
    if (enrollmentCsrf()) {
      sessionStorage.removeItem("hostkit_enrollment_csrf");
      setEnrollmentComplete(true);
      return;
    }
    setResult("TOTP enabled.");
  }

  return (
    <AppShell title="TOTP Setup" subtitle="Enroll and verify one-time code MFA.">
      <Card>
        <CardHeader>
          <CardTitle>Enrollment</CardTitle>
          <CardDescription>Generate a TOTP secret, scan it with your authenticator app, then verify.</CardDescription>
        </CardHeader>
        <CardContent>
          {enrollmentComplete ? (
            <p>TOTP enabled. <Link href="/login">Sign in with a TOTP code</Link>.</p>
          ) : <>
            <Button onClick={enroll}>Enroll TOTP</Button>
            {secret && (
              <div style={{ marginTop: "0.9rem" }}>
                <p className="status-text">Factor ID: <code>{factorId}</code></p>
                <p className="status-text">Secret: <code>{secret}</code></p>
                <p className="status-text">URI: <code>{otpauthURL}</code></p>
              </div>
            )}
            <hr style={{ margin: "1rem 0", borderColor: "rgba(148,163,184,0.2)" }} />
            <label>Verification Code<Input value={code} onChange={(e) => setCode(e.target.value)} /></label>
            <Button variant="secondary" onClick={verify}>Verify</Button>
            {result && <p className="status-text" style={{ marginTop: "0.8rem" }}>{result}</p>}
          </>}
        </CardContent>
      </Card>
    </AppShell>
  );
}
