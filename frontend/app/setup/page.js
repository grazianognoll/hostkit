"use client";

import { useRouter } from "next/navigation";
import { useEffect, useMemo, useState } from "react";
import { IntegrationCards } from "../../components/integrations";
import { diskMiB, selectedValues } from "../../lib/setup.mjs";
import { AuthLayout } from "../../components/layout/auth-layout";
import { Button } from "../../components/ui/button";
import { Alert } from "../../components/ui/feedback";
import { Field } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { Switch } from "../../components/ui/switch";
import { api, storeCsrf } from "../../lib/api";
import { passwordError } from "../../lib/password.mjs";

const steps = ["Administrator", "Server", "Integrations"];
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
  const [created, setCreated] = useState(false);
  const [required, setRequired] = useState(false);
  const [enroll, setEnroll] = useState(false);
  const [draft, setDraft] = useState({ enabled: {}, values: {} });
  const [panelHost, setPanelHost] = useState("");
  const [domain, setDomain] = useState("");
  const [acme, setAcme] = useState("");
  const [timezone, setTimezone] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
  const [maxSites, setMaxSites] = useState("10");
  const [maxDisk, setMaxDisk] = useState("10");
  const [signup, setSignup] = useState(false);
  function goTo(next) {
    setError("");
    setStep(next);
    window.scrollTo(0, 0);
  }
  function post(path, body) {
    return api("/api/setup/" + path, { ...options, method: "POST", headers, body });
  }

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
      const result = await post("unlock", { token });
      if (result.step > 1) {
        setCreated(true);
        setRequired(Boolean(result.require_admin_mfa));
        goTo(1);
      }
      sessionStorage.setItem("hostkit_setup_token", token);
      setUnlocked(true);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function saveAdmin(event) {
    event.preventDefault();
    if (created) { goTo(1); return; }
    const problem = passwordError(password, confirm) || (password.length < 12 ? "Use at least 12 characters." : "");
    if (problem) { setError(problem); return; }
    setBusy(true); setError("");
    try {
      await post("admin", { email, password, require_admin_mfa: required });
      setCreated(true);
      setPassword("");
      setConfirm("");
      goTo(1);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function saveServer(event) {
    event.preventDefault();
    setBusy(true); setError("");
    try {
      await post("server", {
        panel_host: panelHost.trim(), public_domain: domain, acme_email: acme, timezone,
        max_sites: Number(maxSites), max_disk_mb: diskMiB(maxDisk), require_admin_mfa: required,
      });
      goTo(2);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  async function finish(skip) {
    setBusy(true); setError("");
    try {
      await post("integrations", {
        ...(!skip && selectedValues(draft.enabled, draft.values)),
        signup_enabled: signup, signup_allow_free: true,
      });
      const payload = await post("complete", {});
      sessionStorage.removeItem("hostkit_setup_token");
      sessionStorage.removeItem("hostkit_enrollment_csrf");
      sessionStorage.removeItem("hostkit_enrollment_next");
      if (payload.login_required) { window.location.replace("/login"); return; }
      storeCsrf(payload.csrf_token);
      window.location.replace(enroll ? "/mfa/totp" : "/admin/dashboard");
    } catch (failure) {
      if (failure.status === 403 && failure.code === "mfa_enrollment_required" && failure.payload?.csrf_token) {
        sessionStorage.removeItem("hostkit_setup_token");
        sessionStorage.setItem("hostkit_enrollment_csrf", failure.payload.csrf_token);
        sessionStorage.setItem("hostkit_enrollment_next", "/admin/dashboard");
        router.replace("/mfa/totp");
        return;
      }
      setError(failure.message);
      window.scrollTo(0, 0);
    } finally { setBusy(false); }
  }

  if (status && !status.required) {
    return <AuthLayout title="Set up HostKit" subtitle="First-run setup is already complete on this server.">
      <p className="auth-footer"><a href="/login">Continue to sign in</a></p>
    </AuthLayout>;
  }

  return <AuthLayout title="Set up HostKit" subtitle={step === 2 ? "Every integration is optional. You can configure them anytime in Platform settings." : "Finish first-run configuration for this server."}>
    <ol className="setup-progress">{steps.map((label, index) => <li key={label} aria-current={index === step ? "step" : undefined}>{label}</li>)}</ol>
    {error && <Alert tone="danger">{error}</Alert>}
    {!unlocked ? <form onSubmit={unlock}>
      <Field label="Setup token" hint="Paste the one-time token from the installer banner." required>
        <Input value={token} onChange={(event) => setToken(event.target.value)} autoComplete="one-time-code" />
      </Field>
      <Button loading={busy} type="submit">Unlock setup</Button>
    </form> : null}
    {unlocked && step === 0 && <form onSubmit={saveAdmin}>
      {created ? <p>Administrator saved{email && ` (${email})`}.</p> : <>
      <Field label="Administrator email" required><Input type="email" autoComplete="username" value={email} onChange={(event) => setEmail(event.target.value)} /></Field>
      <Field label="Password" required hint="At least 12 characters with upper, lower, and a number.">
        <PasswordInput autoComplete="new-password" value={password} onChange={(event) => setPassword(event.target.value)} />
      </Field>
      <Field label="Confirm password" required><PasswordInput autoComplete="new-password" value={confirm} onChange={(event) => setConfirm(event.target.value)} /></Field>
      </>}
      <label className="check-field"><Switch checked={required} onChange={setRequired} />Require 2FA for administrators</label>
      {!required && <label className="check-field"><Switch checked={enroll} onChange={setEnroll} />Set up 2FA for my account after setup</label>}
      <p className="ui-hint">{required ? "Administrators and resellers must enroll. " : ""}Choose a passkey, security key (YubiKey) or authenticator app after finishing setup.</p>
      <Button type="submit" loading={busy}>Continue</Button>
    </form>}
    {unlocked && step === 1 && <form onSubmit={saveServer}>
      <Field label="Panel hostname" required hint="Use the public DNS name or this server’s IP address.">
        <Input placeholder="panel.yourdomain.com" value={panelHost} onChange={(event) => setPanelHost(event.target.value)} />
      </Field>
      <Field label="Email for automatic HTTPS (Let’s Encrypt)" hint="Only needed for automatic TLS certificates.">
        <Input type="email" value={acme} onChange={(event) => setAcme(event.target.value)} />
      </Field>
      <details className="ui-disclosure"><summary>Advanced defaults</summary><div className="auth-stack">
        <Field label="Public domain" hint="The base domain for public services."><Input placeholder="yourdomain.com" value={domain} onChange={(event) => setDomain(event.target.value)} /></Field>
        <Field label="Timezone" hint="Use a timezone name such as Europe/Rome."><Input value={timezone} onChange={(event) => setTimezone(event.target.value)} /></Field>
        <Field label="Default max sites" hint="How many sites each default plan allows."><Input type="number" min="1" required value={maxSites} onChange={(event) => setMaxSites(event.target.value)} /></Field>
        <Field label="Default disk limit (GB)" hint="Storage included in the default plan."><Input type="number" min="0.01" step="0.01" required value={maxDisk} onChange={(event) => setMaxDisk(event.target.value)} /></Field>
      </div></details>
      <div className="ui-actions">
        <Button disabled={busy} variant="secondary" onClick={() => goTo(0)}>Back</Button>
        <Button type="submit" loading={busy}>Continue</Button>
      </div>
    </form>}
    {unlocked && step === 2 && <form onSubmit={(event) => { event.preventDefault(); finish(false); }}>
      <div className="ui-actions">
        <Button disabled={busy} variant="secondary" onClick={() => goTo(1)}>Back</Button>
        <Button disabled={busy} onClick={() => finish(true)}>Skip &amp; finish setup</Button>
      </div>
      <IntegrationCards panelHost={panelHost} draft={draft} onChange={setDraft} disabled={busy}
        validate={(kind, values) => post("validate", { kind, values })} />
      <label className="check-field"><Switch checked={signup} onChange={setSignup} />Customer self-signup</label>
      <p className="ui-hint">Let customers create their own hosting accounts without an invitation.</p>
      <Button type="submit" loading={busy}>Save &amp; finish setup</Button>
    </form>}
  </AuthLayout>;
}
