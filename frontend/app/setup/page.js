"use client";

import { useRouter } from "next/navigation";
import { useEffect, useMemo, useState } from "react";
import { AuthLayout } from "../../components/layout/auth-layout";
import { Button } from "../../components/ui/button";
import { Alert } from "../../components/ui/feedback";
import { Field } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { Switch } from "../../components/ui/switch";
import { api, storeCsrf } from "../../lib/api";
import { passwordError } from "../../lib/password.mjs";

const steps = ["Administrator", "Server", "Integrations", "Finish"];
const options = { redirectOnUnauthorized: false };

export default function SetupPage() {
  const router = useRouter();
  const [step, setStep] = useState(0);
  const [token, setToken] = useState("");
  const [unlocked, setUnlocked] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState(null);
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [factor, setFactor] = useState(null);
  const [totp, setTotp] = useState("");
  const [panelHost, setPanelHost] = useState("");
  const [domain, setDomain] = useState("");
  const [acme, setAcme] = useState("");
  const [timezone, setTimezone] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
  const [maxSites, setMaxSites] = useState("10");
  const [maxDisk, setMaxDisk] = useState("10240");
  const [smtpHost, setSmtpHost] = useState("");
  const [smtpUser, setSmtpUser] = useState("");
  const [smtpPass, setSmtpPass] = useState("");
  const [smtpFrom, setSmtpFrom] = useState("");
  const [mailHost, setMailHost] = useState("");
  const [webmailHost, setWebmailHost] = useState("");
  const [cloudflare, setCloudflare] = useState("");
  const [stripeSecret, setStripeSecret] = useState("");
  const [stripeWebhook, setStripeWebhook] = useState("");
  const [s3Endpoint, setS3Endpoint] = useState("");
  const [s3Bucket, setS3Bucket] = useState("");
  const [s3Key, setS3Key] = useState("");
  const [s3Secret, setS3Secret] = useState("");
  const [signup, setSignup] = useState(false);
  const [health, setHealth] = useState("");

  const headers = useMemo(() => token ? { "X-Setup-Token": token } : {}, [token]);

  useEffect(() => {
    const hash = new URLSearchParams(window.location.hash.replace(/^#/, "")).get("token") || "";
    const query = new URLSearchParams(window.location.search).get("token") || "";
    const stored = sessionStorage.getItem("hostkit_setup_token") || "";
    const next = hash || query || stored;
    setToken(next);
    if (hash || query) {
      if (next) sessionStorage.setItem("hostkit_setup_token", next);
      window.history.replaceState(null, "", "/setup");
    }
    api("/api/setup/status", options).then((payload) => {
      setStatus(payload);
      if (!payload.required) setUnlocked(false);
      if (payload.panel_host) setPanelHost(payload.panel_host);
    }).catch((failure) => setError(failure.message));
  }, [router]);

  async function unlock(event) {
    event?.preventDefault();
    setBusy(true); setError("");
    try {
      await api("/api/setup/unlock", { ...options, method: "POST", headers, body: { token } });
      sessionStorage.setItem("hostkit_setup_token", token);
      setUnlocked(true);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function saveAdmin(event) {
    event.preventDefault();
    const problem = passwordError(password, confirm) || (password.length < 12 ? "Use at least 12 characters." : "");
    if (problem) { setError(problem); return; }
    setBusy(true); setError("");
    try {
      await api("/api/setup/admin", { ...options, method: "POST", headers, body: { email, password } });
      setStep(1);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function enrollMfa() {
    setBusy(true); setError("");
    try { setFactor(await api("/api/setup/mfa/enroll", { ...options, method: "POST", headers, body: {} })); }
    catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function verifyMfa() {
    setBusy(true); setError("");
    try {
      await api("/api/setup/mfa/verify", { ...options, method: "POST", headers, body: { factor_id: factor.factor_id, code: totp } });
      setFactor({ ...factor, enabled: true });
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function saveServer(event) {
    event.preventDefault();
    setBusy(true); setError("");
    try {
      await api("/api/setup/server", { ...options, method: "POST", headers, body: {
        panel_host: panelHost, public_domain: domain, acme_email: acme, timezone,
        max_sites: Number(maxSites), max_disk_mb: Number(maxDisk),
      } });
      setStep(2);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function saveIntegrations(skip) {
    setBusy(true); setError("");
    try {
      if (!skip) {
        await api("/api/setup/integrations", { ...options, method: "POST", headers, body: {
          HOSTKIT_SMTP_HOST: smtpHost, HOSTKIT_SMTP_USERNAME: smtpUser, HOSTKIT_SMTP_PASSWORD: smtpPass, HOSTKIT_SMTP_FROM: smtpFrom,
          HOSTKIT_MAIL_HOST: mailHost, HOSTKIT_WEBMAIL_HOST: webmailHost, HOSTKIT_CLOUDFLARE_TOKEN: cloudflare,
          STRIPE_SECRET_KEY: stripeSecret, STRIPE_WEBHOOK_SECRET: stripeWebhook,
          BACKUP_S3_ENDPOINT: s3Endpoint, BACKUP_S3_BUCKET: s3Bucket, BACKUP_S3_ACCESS_KEY: s3Key, BACKUP_S3_SECRET_KEY: s3Secret,
          signup_enabled: signup, signup_allow_free: true,
        } });
      } else {
        await api("/api/setup/integrations", { ...options, method: "POST", headers, body: { signup_enabled: signup, signup_allow_free: true } });
      }
      setStep(3);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function validate(kind) {
    setBusy(true); setError("");
    try {
      await saveIntegrations(false);
      setStep(2);
      const result = await api("/api/setup/validate", { ...options, method: "POST", headers, body: { kind } });
      setHealth(result.ok ? `${kind} connection succeeded.` : result.error);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function finish() {
    setBusy(true); setError("");
    try {
      const ready = await fetch((process.env.NEXT_PUBLIC_API_BASE ?? "") + "/readyz").then((response) => response.json()).catch(() => null);
      setHealth(ready?.status === "ok" ? "Server health checks passed." : "Setup can finish; review health after signing in.");
      const payload = await api("/api/setup/complete", { ...options, method: "POST", headers, body: {} });
      sessionStorage.removeItem("hostkit_setup_token");
      storeCsrf(payload.csrf_token);
      window.location.replace("/admin/dashboard");
    } catch (failure) {
      if (failure.status === 403 && failure.code === "mfa_enrollment_required" && failure.payload?.csrf_token) {
        sessionStorage.setItem("hostkit_enrollment_csrf", failure.payload.csrf_token);
        router.replace("/mfa/totp");
        return;
      }
      setError(failure.message);
    } finally { setBusy(false); }
  }

  if (status && !status.required) {
    return <AuthLayout title="Set up HostKit" subtitle="First-run setup is already complete on this server.">
      <p className="auth-footer"><a href="/login">Continue to sign in</a></p>
    </AuthLayout>;
  }

  return <AuthLayout title="Set up HostKit" subtitle="Finish first-run configuration for this server.">
    <ol className="auth-steps">{steps.map((label, index) => <li key={label} aria-current={index === step ? "step" : undefined}>{label}</li>)}</ol>
    {error && <Alert tone="danger">{error}</Alert>}
    {health && <Alert tone="success">{health}</Alert>}
    {!unlocked ? <form onSubmit={unlock}>
      <Field label="Setup token" hint="Paste the one-time token from the installer banner." required>
        <Input value={token} onChange={(event) => setToken(event.target.value)} autoComplete="one-time-code" />
      </Field>
      <Button loading={busy} type="submit">Unlock setup</Button>
    </form> : null}
    {unlocked && step === 0 && <form onSubmit={saveAdmin}>
      <Field label="Administrator email" required><Input type="email" autoComplete="username" value={email} onChange={(event) => setEmail(event.target.value)} /></Field>
      <Field label="Password" required hint="At least 12 characters with upper, lower, and a number.">
        <PasswordInput autoComplete="new-password" value={password} onChange={(event) => setPassword(event.target.value)} />
      </Field>
      <Field label="Confirm password" required><PasswordInput autoComplete="new-password" value={confirm} onChange={(event) => setConfirm(event.target.value)} /></Field>
      <div className="ui-actions">
        <Button type="button" variant="secondary" onClick={enrollMfa} loading={busy}>Set up authenticator</Button>
        <Button type="submit" loading={busy}>Continue</Button>
      </div>
      {factor && <>
        <code className="setup-secret">{factor.secret}</code>
        <Field label="Authenticator code"><Input value={totp} onChange={(event) => setTotp(event.target.value)} /></Field>
        <Button type="button" onClick={verifyMfa} loading={busy}>{factor.enabled ? "Authenticator enabled" : "Verify authenticator"}</Button>
      </>}
    </form>}
    {unlocked && step === 1 && <form onSubmit={saveServer}>
      <Field label="Panel hostname" required hint="Use the public DNS name or this server's IP address.">
        <Input value={panelHost} onChange={(event) => setPanelHost(event.target.value)} />
      </Field>
      <Field label="Public domain"><Input value={domain} onChange={(event) => setDomain(event.target.value)} /></Field>
      <Field label="Let's Encrypt email"><Input type="email" value={acme} onChange={(event) => setAcme(event.target.value)} /></Field>
      <Field label="Timezone"><Input value={timezone} onChange={(event) => setTimezone(event.target.value)} /></Field>
      <Field label="Default max sites"><Input inputMode="numeric" value={maxSites} onChange={(event) => setMaxSites(event.target.value)} /></Field>
      <Field label="Default disk limit (MiB)"><Input inputMode="numeric" value={maxDisk} onChange={(event) => setMaxDisk(event.target.value)} /></Field>
      <Button type="submit" loading={busy}>Continue</Button>
    </form>}
    {unlocked && step === 2 && <div className="auth-stack">
      <Field label="SMTP host"><Input value={smtpHost} onChange={(event) => setSmtpHost(event.target.value)} /></Field>
      <Field label="SMTP username"><Input value={smtpUser} onChange={(event) => setSmtpUser(event.target.value)} /></Field>
      <Field label="SMTP password"><PasswordInput value={smtpPass} onChange={(event) => setSmtpPass(event.target.value)} /></Field>
      <Field label="SMTP from address"><Input type="email" value={smtpFrom} onChange={(event) => setSmtpFrom(event.target.value)} /></Field>
      <Button type="button" variant="secondary" onClick={() => validate("smtp")}>Test SMTP</Button>
      <Field label="Mail / webmail host"><Input value={mailHost} onChange={(event) => setMailHost(event.target.value)} /></Field>
      <Field label="Webmail hostname"><Input value={webmailHost} onChange={(event) => setWebmailHost(event.target.value)} /></Field>
      <Field label="Cloudflare DNS token"><PasswordInput value={cloudflare} onChange={(event) => setCloudflare(event.target.value)} /></Field>
      <Button type="button" variant="secondary" onClick={() => validate("cloudflare")}>Test Cloudflare</Button>
      <Field label="Stripe secret key"><PasswordInput value={stripeSecret} onChange={(event) => setStripeSecret(event.target.value)} /></Field>
      <Field label="Stripe webhook secret"><PasswordInput value={stripeWebhook} onChange={(event) => setStripeWebhook(event.target.value)} /></Field>
      <Button type="button" variant="secondary" onClick={() => validate("stripe")}>Test Stripe</Button>
      <Field label="S3 backup endpoint"><Input value={s3Endpoint} onChange={(event) => setS3Endpoint(event.target.value)} /></Field>
      <Field label="S3 bucket"><Input value={s3Bucket} onChange={(event) => setS3Bucket(event.target.value)} /></Field>
      <Field label="S3 access key"><Input value={s3Key} onChange={(event) => setS3Key(event.target.value)} /></Field>
      <Field label="S3 secret key"><PasswordInput value={s3Secret} onChange={(event) => setS3Secret(event.target.value)} /></Field>
      <Button type="button" variant="secondary" onClick={() => validate("s3")}>Test S3 settings</Button>
      <label className="check-field"><Switch checked={signup} onChange={setSignup} /> Enable customer self-signup</label>
      <div className="ui-actions">
        <Button type="button" variant="ghost" onClick={() => saveIntegrations(true)}>Skip for now</Button>
        <Button type="button" onClick={() => saveIntegrations(false)} loading={busy}>Continue</Button>
      </div>
    </div>}
    {unlocked && step === 3 && <div className="auth-stack">
      <p>HostKit will save these settings, lock the setup token, and sign you in.</p>
      <Button onClick={finish} loading={busy}>Finish setup</Button>
    </div>}
  </AuthLayout>;
}
