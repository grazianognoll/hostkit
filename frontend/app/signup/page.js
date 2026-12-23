"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { AuthLayout } from "../../components/layout/auth-layout";
import { Button } from "../../components/ui/button";
import { Alert } from "../../components/ui/feedback";
import { Field, Select } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { api, storeCsrf } from "../../lib/api";
import { passwordError } from "../../lib/password.mjs";

export default function SignupPage() {
  const [status, setStatus] = useState(null);
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [planId, setPlanId] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api("/api/signup/status", { redirectOnUnauthorized: false }).then((payload) => {
      setStatus(payload);
      const first = payload.plans?.[0];
      if (payload.default_plan) setPlanId(String(payload.default_plan));
      else if (first) setPlanId(String(first.ID ?? first.id));
    }).catch((failure) => setError(failure.message));
  }, []);

  async function submit(event) {
    event.preventDefault();
    const problem = passwordError(password, confirm) || (password.length < 12 ? "Use at least 12 characters." : "");
    if (problem) { setError(problem); return; }
    setBusy(true); setError("");
    try {
      const payload = await api("/api/signup", { method: "POST", redirectOnUnauthorized: false, body: {
        name, email, password, plan_id: Number(planId) || 0,
      } });
      storeCsrf(payload.csrf_token);
      window.location.replace(payload.checkout_url || "/");
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  if (status && !status.enabled) {
    return <AuthLayout title="Signup unavailable" subtitle="This server is not accepting public registrations.">
      <p className="auth-footer"><Link href="/login">Return to sign in</Link></p>
    </AuthLayout>;
  }

  return <AuthLayout title="Create your account" subtitle="Choose a hosting plan and open your customer panel.">
    <form onSubmit={submit}>
      {error && <Alert tone="danger">{error}</Alert>}
      <Field label="Name" required><Input value={name} onChange={(event) => setName(event.target.value)} autoComplete="name" /></Field>
      <Field label="Email" required><Input type="email" value={email} onChange={(event) => setEmail(event.target.value)} autoComplete="email" /></Field>
      <Field label="Password" required><PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} autoComplete="new-password" /></Field>
      <Field label="Confirm password" required><PasswordInput value={confirm} onChange={(event) => setConfirm(event.target.value)} autoComplete="new-password" /></Field>
      <Field label="Hosting plan" required>
        <Select value={planId} onChange={(event) => setPlanId(event.target.value)}>
          {(status?.plans || []).map((plan) => <option key={plan.ID ?? plan.id} value={plan.ID ?? plan.id}>{plan.Name ?? plan.name}</option>)}
        </Select>
      </Field>
      <Button type="submit" loading={busy}>Create account</Button>
    </form>
    <p className="auth-footer"><Link href="/login">Already have an account?</Link></p>
  </AuthLayout>;
}
