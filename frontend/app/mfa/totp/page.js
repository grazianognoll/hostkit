"use client";

import Link from "next/link";
import { useState } from "react";
import { QRCodeSVG } from "qrcode.react";
import { AuthLayout } from "../../../components/layout/auth-layout";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { CopyButton } from "../../../components/ui/password-input";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { api, storeCsrf } from "../../../lib/api";
import { registerPasskey } from "../../../lib/passkey";
import { safeRedirect } from "../../../lib/safe-redirect.mjs";

export default function TotpMfaPage() {
  const [factor, setFactor] = useState(null);
  const [code, setCode] = useState("");
  const [result, setResult] = useState(null);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");

  async function enroll(action) {
    const csrf = sessionStorage.getItem("hostkit_enrollment_csrf");
    const options = { method: "POST", csrf, redirectOnUnauthorized: false };
    setBusy(action);
    setError("");
    try {
      if (action === "start") {
        setFactor(await api("/api/auth/mfa/totp/enroll", options));
        return;
      }
      if (action === "passkey") await registerPasskey(csrf);
      else await api("/api/auth/mfa/totp/verify", { ...options, body: { factor_id: factor.factor_id, code: code.trim() } });
      const next = safeRedirect(sessionStorage.getItem("hostkit_enrollment_next"));
      if (csrf) {
        sessionStorage.removeItem("hostkit_enrollment_csrf");
        sessionStorage.removeItem("hostkit_enrollment_next");
        storeCsrf(null);
      }
      setFactor(null);
      setCode("");
      setResult({ method: action === "passkey" ? "Passkey" : "Authenticator", signInRequired: Boolean(csrf),
        login: next ? "/login?next=" + encodeURIComponent(next) : "/login" });
    } catch (failure) { setError(failure.message); }
    finally { setBusy(""); }
  }

  return <AuthLayout title="Set up two-factor authentication" subtitle="Choose how to verify your identity after entering your password.">
    {error && <Alert tone="danger">{error}</Alert>}
    {result ? <>
      <Alert tone="success">{result.method} enabled.</Alert>
      {result.signInRequired
        ? <><p>Sign in again with your new method. Then save recovery codes in Account → Security.</p>
          <Link href={result.login}>Continue to sign in</Link></>
        : <><RecoveryCodes /><Link href="/settings/security">Back to Security</Link></>}
    </> : factor ? <form onSubmit={(event) => { event.preventDefault(); enroll("verify"); }}>
      <p>Scan this QR code in your authenticator app, then enter the six-digit code.</p>
      {factor.otpauth_url && <QRCodeSVG value={factor.otpauth_url} size={224} marginSize={4} role="img" aria-label="Authenticator setup QR code" />}
      <details className="ui-disclosure"><summary>Enter the setup key manually</summary><div>
        <code className="setup-secret">{factor.secret}</code>
        <CopyButton value={factor.secret} label="Copy setup key" />
      </div></details>
      <Field label="Authenticator code" required><Input autoComplete="one-time-code" inputMode="numeric"
        value={code} onChange={(event) => setCode(event.target.value)} /></Field>
      <div className="ui-actions">
        <Button disabled={Boolean(busy)} variant="ghost" onClick={() => { setFactor(null); setCode(""); setError(""); }}>Back</Button>
        <Button type="submit" loading={Boolean(busy)}>Verify code</Button>
      </div>
    </form> : <div className="auth-stack">
      <Button disabled={Boolean(busy)} loading={busy === "passkey"} onClick={() => enroll("passkey")}>Passkey / Security Key</Button>
      <p className="ui-hint">Use a YubiKey, Touch ID, Face ID or another FIDO2 device.</p>
      <Button variant="secondary" disabled={Boolean(busy)} loading={busy === "start"} onClick={() => enroll("start")}>Authenticator app</Button>
      <p className="ui-hint">Use a time-based code from an app such as Google Authenticator.</p>
    </div>}
    {!result && <p className="auth-footer"><Link href="/login">Return to sign in</Link></p>}
  </AuthLayout>;
}
