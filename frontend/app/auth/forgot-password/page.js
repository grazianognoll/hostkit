"use client";

import Link from "next/link";
import { useState } from "react";
import { AuthLayout } from "../../../components/layout/auth-layout";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { useMutation } from "../../../hooks/use-api";

export default function ForgotPasswordPage() {
  const [username, setUsername] = useState("");
  const request = useMutation("/api/auth/forgot-password", { redirectOnUnauthorized: false });
  async function submit(event) {
    event.preventDefault();
    try { await request.mutate({ username }); }
    catch { /* The mutation exposes the error. */ }
  }
  return <AuthLayout title="Forgot your password?" subtitle="Enter the username you use to sign in.">
    {request.data ? <Alert tone="success">If this account can receive password reset emails, you’ll get a link shortly.</Alert> :
      <form onSubmit={submit}>
        {request.error && <Alert tone="danger">{request.error.message}</Alert>}
        <Field label="Username" required>
          <Input value={username} onChange={(event) => setUsername(event.target.value)} autoComplete="username" maxLength={254} />
        </Field>
        <Button type="submit" loading={request.loading}>Request reset link</Button>
      </form>}
    <p className="auth-footer"><Link href="/login">Back to sign in</Link> · <Link href="/auth/reset-password">Enter a reset token</Link></p>
  </AuthLayout>;
}
