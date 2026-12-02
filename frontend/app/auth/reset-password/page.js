"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { AuthLayout } from "../../../components/layout/auth-layout";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { PasswordInput } from "../../../components/ui/password-input";
import { useMutation } from "../../../hooks/use-api";
import { passwordError } from "../../../lib/password.mjs";

export default function ResetPasswordPage() {
  const [token, setToken] = useState("");
  const [password, setPassword] = useState("");
  const [confirmation, setConfirmation] = useState("");
  const [validation, setValidation] = useState("");
  const [success, setSuccess] = useState(false);
  const reset = useMutation("/api/auth/reset-password", { redirectOnUnauthorized: false });

  useEffect(() => {
    const tokenFromLink = new URLSearchParams(window.location.hash.slice(1)).get("token");
    if (tokenFromLink) {
      setToken(tokenFromLink);
      window.history.replaceState(window.history.state, "", window.location.pathname + window.location.search);
    }
  }, []);

  async function submit(event) {
    event.preventDefault();
    const error = passwordError(password, confirmation);
    setValidation(error);
    if (error) return;
    try {
      await reset.mutate({ token: token.trim(), new_password: password });
      setToken(""); setPassword(""); setConfirmation(""); setSuccess(true);
    } catch { /* The mutation exposes the error for the form. */ }
  }

  return <AuthLayout title="Reset your password" subtitle="Open the link from your email or enter the reset token provided by your administrator.">
    {success ? <Alert tone="success">Your password has been reset. You can sign in with your new password.</Alert> :
      <form onSubmit={submit}>
        {reset.error && <Alert tone="danger">{reset.error.message}</Alert>}
        <Field label="Reset token" required>
          <PasswordInput autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} />
        </Field>
        <Field label="New password" required hint="Use at least 8 characters.">
          <PasswordInput autoComplete="new-password" minLength={8} value={password} strength copy
            onGenerate={setPassword} onChange={(event) => { setPassword(event.target.value); setValidation(""); }} />
        </Field>
        <Field label="Confirm new password" required error={validation}>
          <PasswordInput autoComplete="new-password" value={confirmation}
            onChange={(event) => { setConfirmation(event.target.value); setValidation(""); }} />
        </Field>
        <Button type="submit" loading={reset.loading}>Reset password</Button>
      </form>}
    <p className="auth-footer"><Link href="/login">Back to sign in</Link></p>
  </AuthLayout>;
}
