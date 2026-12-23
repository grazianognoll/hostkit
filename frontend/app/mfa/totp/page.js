"use client";

import Link from "next/link";
import { useEffect, useId, useRef, useState } from "react";
import { AuthLayout } from "../../../components/layout/auth-layout";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { CopyButton } from "../../../components/ui/password-input";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { api, readCsrf, storeCsrf } from "../../../lib/api";
import { safeRedirect } from "../../../lib/safe-redirect.mjs";

export default function TotpMfaPage() {
  const [factor, setFactor] = useState(null);
  const [code, setCode] = useState("");
  const [result, setResult] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [expired, setExpired] = useState(false);
  const id = useId();
  const setupKey = useRef(null);
  useEffect(() => { if (factor) setupKey.current?.focus(); }, [factor]);

  async function enroll() {
    setBusy(true);
    setError("");
    try {
      setFactor(await api("/api/auth/mfa/totp/enroll", {
        method: "POST", csrf: sessionStorage.getItem("hostkit_enrollment_csrf") || readCsrf(), redirectOnUnauthorized: false,
      }));
    } catch (failure) {
      setExpired(failure.status === 401);
      setError(failure.message);
    } finally { setBusy(false); }
  }

  async function verify(event) {
    event.preventDefault();
    const csrf = sessionStorage.getItem("hostkit_enrollment_csrf") || readCsrf();
    setBusy(true);
    setError("");
    try {
      await api("/api/auth/mfa/totp/verify", {
        method: "POST", csrf, redirectOnUnauthorized: false, body: { factor_id: Number(factor.factor_id), code: code.trim() },
      });
      const next = safeRedirect(sessionStorage.getItem("hostkit_enrollment_next"));
      if (csrf) {
        sessionStorage.removeItem("hostkit_enrollment_csrf");
        sessionStorage.removeItem("hostkit_enrollment_next");
        storeCsrf(null);
      }
      setFactor(null);
      setCode("");
      setResult({ signInRequired: Boolean(csrf), login: next ? "/login?next=" + encodeURIComponent(next) : "/login" });
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  return <AuthLayout title="Set up an authenticator" subtitle="Add a one-time code as a second factor when you sign in.">
    {error && <Alert tone="danger">{error}</Alert>}
    {result ? <>
      <Alert tone="success">Authenticator enabled.</Alert>
      {result.signInRequired
        ? <><p>Sign in with a code from your authenticator. After signing in, open Profile to generate recovery codes.</p>
          <Link href={result.login}>Continue to sign in</Link></>
        : <><RecoveryCodes /><Link href="/settings/profile">Back to profile</Link></>}
    </> : <>
      <ol className="auth-steps">
        <li><strong>Create a setup key</strong>
          {!factor && !expired && <div className="ui-actions"><Button loading={busy} onClick={enroll}>Create setup key</Button></div>}
        </li>
        <li><strong>Add HostKit to your authenticator app</strong>
          <p>Choose the option to enter a setup key manually and select a time-based code.</p>
          {factor && <>
            <code ref={setupKey} tabIndex={-1} className="setup-secret">{factor.secret}</code>
            <div className="ui-actions"><CopyButton value={factor.secret} label="Copy setup key" /></div>
            {factor.otpauth_url && <details className="ui-disclosure">
              <summary>Authenticator setup URI</summary><div>
                <code className="setup-secret">{factor.otpauth_url}</code>
                <CopyButton value={factor.otpauth_url} label="Copy URI" />
              </div>
            </details>}
          </>}
        </li>
        <li><strong id={id}>Confirm the setup</strong>
          {factor && <form onSubmit={verify} aria-labelledby={id}>
            <Field label="Authenticator code" required><Input autoComplete="one-time-code" inputMode="numeric"
              value={code} onChange={(event) => setCode(event.target.value)} /></Field>
            <Button type="submit" loading={busy}>Verify code</Button>
          </form>}
        </li>
      </ol>
      <p className="auth-footer"><Link href={expired ? "/login" : "/settings/profile"}>{expired ? "Sign in" : "Back to profile"}</Link></p>
    </>}
  </AuthLayout>;
}
