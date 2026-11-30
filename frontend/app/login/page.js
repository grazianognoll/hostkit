"use client";

import { useState } from "react";
import { useRouter } from "next/navigation";
import { AppShell } from "../../components/layout/app-shell";
import { Button } from "../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../components/ui/card";
import { Input } from "../../components/ui/input";
import { publicKeyForGet, serializeAssertionCredential } from "../../lib/webauthn";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function LoginPage() {
  const router = useRouter();
  const [form, setForm] = useState({
    username: "",
    password: "",
    totp_code: ""
  });
  const [result, setResult] = useState("");
  const [csrfToken, setCsrfToken] = useState("");

  async function handleSubmit(event) {
    event.preventDefault();
    setResult("Authenticating...");

    const response = await fetch(`${API_BASE}/api/auth/login`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(form)
    });
    const payload = await response.json();
    if (response.status === 403 && payload.code === "mfa_enrollment_required") {
      sessionStorage.setItem("hostkit_enrollment_csrf", payload.csrf_token);
      router.replace("/mfa/totp");
      return;
    }
    if (!response.ok) {
      setResult(`Login failed: ${payload.error || "unknown error"}`);
      return;
    }

    if (payload.mfa_required && payload.methods?.includes("passkey")) {
      await finishPasskeyLogin(payload);
      return;
    }

    sessionStorage.removeItem("hostkit_enrollment_csrf");
    setCsrfToken(payload.csrf_token || "");
    setResult(`Login success for ${payload.user.username}`);
  }

  async function finishPasskeyLogin(payload) {
    if (!window.PublicKeyCredential) {
      setResult("Passkey required but browser does not support WebAuthn.");
      return;
    }
    try {
      const assertion = await navigator.credentials.get({
        publicKey: publicKeyForGet(payload.passkey_options.publicKey || payload.passkey_options)
      });
      const finishResponse = await fetch(`${API_BASE}/api/auth/login/passkey/finish`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          mfa_ticket: payload.mfa_ticket,
          credential: serializeAssertionCredential(assertion)
        })
      });
      const finishPayload = await finishResponse.json();
      if (!finishResponse.ok) {
        setResult(`Passkey login failed: ${finishPayload.error || "unknown error"}`);
        return;
      }
      sessionStorage.removeItem("hostkit_enrollment_csrf");
      setCsrfToken(finishPayload.csrf_token || "");
      setResult(`Login success for ${finishPayload.user.username} via passkey`);
    } catch (error) {
      setResult(`Passkey login error: ${error.message}`);
    }
  }

  return (
    <AppShell title="Sign In" subtitle="Password first, then automatic WebAuthn challenge if required.">
      <Card>
        <CardHeader>
          <CardTitle>Authentication</CardTitle>
          <CardDescription>Use your panel credentials. TOTP is optional if enabled.</CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit}>
            <label>
              Username
              <Input
                required
                value={form.username}
                onChange={(event) => setForm({ ...form, username: event.target.value })}
              />
            </label>
            <label>
              Password
              <Input
                required
                type="password"
                value={form.password}
                onChange={(event) => setForm({ ...form, password: event.target.value })}
              />
            </label>
            <label>
              TOTP Code (optional)
              <Input
                value={form.totp_code}
                onChange={(event) => setForm({ ...form, totp_code: event.target.value })}
              />
            </label>
            <Button type="submit">Sign In</Button>
          </form>
          <p className="status-text" style={{ marginTop: "0.85rem" }}>{result}</p>
          {csrfToken ? <p className="status-text">CSRF token: <code>{csrfToken}</code></p> : null}
        </CardContent>
      </Card>
    </AppShell>
  );
}
