"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function ResetPasswordPage() {
  const [token, setToken] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [status, setStatus] = useState("");

  async function handleSubmit(e) {
    e.preventDefault();
    setStatus("");
    if (newPassword !== confirmPassword) {
      setStatus("Error: passwords do not match");
      return;
    }
    if (newPassword.length < 8) {
      setStatus("Error: password must be at least 8 characters");
      return;
    }
    try {
      const res = await fetch(`${API}/api/auth/reset-password`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ token, new_password: newPassword }),
      });
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus("Password reset successfully. You can now log in with your new password.");
      setToken("");
      setNewPassword("");
      setConfirmPassword("");
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  return (
    <AppShell title="Reset Password" subtitle="Use a reset token from your administrator">
      <div className="ui-card">
        <form onSubmit={handleSubmit}>
          <label>
            Reset Token
            <input
              className="ui-input"
              value={token}
              onChange={(e) => setToken(e.target.value)}
              placeholder="Paste the token provided by your admin"
              required
            />
          </label>
          <label>
            New Password
            <input
              className="ui-input"
              type="password"
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              required
              minLength={8}
            />
          </label>
          <label>
            Confirm New Password
            <input
              className="ui-input"
              type="password"
              value={confirmPassword}
              onChange={(e) => setConfirmPassword(e.target.value)}
              required
              minLength={8}
            />
          </label>
          <button type="submit" className="ui-button">
            Reset Password
          </button>
        </form>
        {status && <p className="status-text">{status}</p>}
      </div>
    </AppShell>
  );
}
