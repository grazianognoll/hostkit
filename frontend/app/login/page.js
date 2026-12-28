"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useRef, useState } from "react";
import { AuthLayout } from "../../components/layout/auth-layout";
import { Button } from "../../components/ui/button";
import { Alert } from "../../components/ui/feedback";
import { Field } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { api, apiURL, readCsrf, storeCsrf } from "../../lib/api";
import { loginDestination, safeRedirect } from "../../lib/safe-redirect.mjs";
import { publicKeyForGet, serializeAssertionCredential } from "../../lib/webauthn";

const loginOptions = { method: "POST", redirectOnUnauthorized: false };

export default function LoginPage() {
  const router = useRouter();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [challenge, setChallenge] = useState(null);
  const [method, setMethod] = useState("totp");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [sso, setSso] = useState(null);
  const codeRef = useRef(null);
  const pendingPasskey = useRef(null);
  const [signupEnabled, setSignupEnabled] = useState(false);
  const [ssoMfa, setSsoMfa] = useState(false);
  useEffect(() => { if (challenge) codeRef.current?.focus(); }, [challenge, method]);
  useEffect(() => {
    api("/api/setup/status", { redirectOnUnauthorized: false }).then((payload) => {
      if (payload.required) window.location.replace("/setup");
      setSignupEnabled(payload.signup_enabled === true);
    }).catch(() => {});
    const params = new URLSearchParams(window.location.search);
    if (params.get("sso_error")) setError("SSO sign-in failed. Try again or use your local account.");
    if (params.get("sso_enroll")) {
      const csrf = readCsrf();
      sessionStorage.setItem("hostkit_enrollment_csrf", csrf);
      const next = safeRedirect(params.get("next"));
      if (next) sessionStorage.setItem("hostkit_enrollment_next", next);
      storeCsrf(csrf);
      router.replace("/mfa/totp");
      return;
    }
    if (params.get("sso_mfa")) {
      setSsoMfa(true);
      setChallenge("code");
      setMethod("totp");
      return;
    }
    if (params.get("sso")) {
      const csrf = readCsrf();
      if (csrf) storeCsrf(csrf);
      api("/api/me", { redirectOnUnauthorized: false }).then((user) => {
        window.location.replace(loginDestination(params.get("next"), user.role));
      }).catch((failure) => setError(failure.message));
      return;
    }
    api("/api/auth/oidc/status", { redirectOnUnauthorized: false }).then(setSso).catch(() => setSso({ enabled: false }));
  }, [router]);

  function complete(payload) {
    const next = new URLSearchParams(window.location.search).get("next");
    sessionStorage.removeItem("hostkit_enrollment_csrf");
    sessionStorage.removeItem("hostkit_enrollment_next");
    storeCsrf(payload.csrf_token);
    window.location.replace(loginDestination(next, payload.user.role));
  }

  async function submit(event, usePasskey = false) {
    event.preventDefault();
    setLoading(true);
    setError("");
    try {
      const body = {
        ...(!ssoMfa && { username, password }),
        ...(ssoMfa && usePasskey && { passkey: true }),
        totp_code: !usePasskey && challenge && method === "totp" ? code.trim() : "",
        ...(!usePasskey && challenge && method === "recovery_code" && { recovery_code: code.trim() }),
      };
      const payload = usePasskey && pendingPasskey.current
        ? pendingPasskey.current
        : await api(ssoMfa ? "/api/auth/oidc/mfa" : "/api/auth/login", { ...loginOptions, body });
      if (payload.mfa_required && payload.methods?.includes("passkey")) {
        const both = payload.methods.includes("totp");
        setChallenge(both ? "both" : "passkey");
        setMethod(both ? "totp" : "recovery_code");
        setCode("");
        if (both && !usePasskey) {
          pendingPasskey.current = payload;
          return;
        }
        pendingPasskey.current = null;
        if (!window.PublicKeyCredential) throw new Error("This browser does not support passkeys.");
        const assertion = await navigator.credentials.get({
          publicKey: publicKeyForGet(payload.passkey_options.publicKey || payload.passkey_options),
        });
        const result = await api("/api/auth/login/passkey/finish", { ...loginOptions, body: {
          mfa_ticket: payload.mfa_ticket, credential: serializeAssertionCredential(assertion),
        } });
        complete(result);
      } else {
        complete(payload);
      }
    } catch (failure) {
      if (failure.status === 403 && failure.code === "mfa_enrollment_required" && failure.payload?.csrf_token) {
        const next = safeRedirect(new URLSearchParams(window.location.search).get("next"));
        sessionStorage.setItem("hostkit_enrollment_csrf", failure.payload.csrf_token);
        if (next) sessionStorage.setItem("hostkit_enrollment_next", next);
        else sessionStorage.removeItem("hostkit_enrollment_next");
        router.replace("/mfa/totp");
        return;
      }
      if (failure.payload?.mfa_required && !challenge) {
        setChallenge("code");
        setMethod("totp");
      } else {
        setError(failure.message);
      }
    } finally { setLoading(false); }
  }

  return <AuthLayout title="Sign in" subtitle="Manage your hosting account.">
    <form onSubmit={submit}>
      {error && <Alert tone="danger">{error}</Alert>}
      {!ssoMfa && <>
      <Field label="Username" required><Input name="username" autoComplete="username" value={username}
        onChange={(event) => { setUsername(event.target.value); pendingPasskey.current = null; setChallenge(null); setCode(""); setError(""); }} /></Field>
      <Field label="Password" required><PasswordInput name="password" autoComplete="current-password" value={password}
        onChange={(event) => { setPassword(event.target.value); pendingPasskey.current = null; setChallenge(null); setCode(""); setError(""); }} /></Field>
      </>}
      {challenge && <>
        <Field label={method === "totp" ? "Authenticator code" : "Recovery code"} required
          hint={method === "totp" ? "Enter the current code from your authenticator app." : "Enter one of your saved recovery codes."}>
          <Input ref={codeRef} autoComplete="one-time-code" inputMode={method === "totp" ? "numeric" : "text"}
            value={code} onChange={(event) => setCode(event.target.value)} />
        </Field>
        {(challenge !== "code" || ssoMfa) && <Button disabled={loading} variant="secondary"
          onClick={(event) => submit(event, true)}>Use a passkey or security key</Button>}
        {challenge !== "passkey" && <div><Button variant="ghost" size="sm" onClick={() => {
          setMethod(method === "totp" ? "recovery_code" : "totp"); setCode(""); setError("");
        }}>{method === "totp" ? "Use a recovery code" : "Use an authenticator code"}</Button></div>}
      </>}
      <Button loading={loading} type="submit">{loading ? "Signing in…" : challenge === "passkey" ? "Sign in with recovery code" : "Sign in"}</Button>
    </form>
    {sso?.enabled && <p className="auth-footer"><Button variant="ghost" onClick={() => {
      const next = safeRedirect(new URLSearchParams(window.location.search).get("next"));
      window.location.assign(apiURL("/api/auth/oidc/start") + (next ? "?next=" + encodeURIComponent(next) : ""));
    }}>Sign in with SSO</Button></p>}
    <p className="auth-footer"><Link href="/auth/forgot-password">Forgot password?</Link>{signupEnabled && <> · <Link href="/signup">Create an account</Link></>}</p>
  </AuthLayout>;
}
