"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function ChangePasswordPage() {
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [csrfToken, setCsrfToken] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => {
    const stored = document.cookie
      .split("; ")
      .find((c) => c.startsWith("hostkit_csrf="));
    if (stored) setCsrfToken(stored.split("=")[1]);
  }, []);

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
      const res = await fetch(`${API}/api/me/password`, {
        method: "POST",
        credentials: "include",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrfToken,
        },
        body: JSON.stringify({
          current_password: currentPassword,
          new_password: newPassword,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus("Password changed successfully");
      setCurrentPassword("");
      setNewPassword("");
      setConfirmPassword("");
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  return (
    <AppShell title="Change Password" subtitle="Update your panel login password">
      <div className="ui-card">
        <form onSubmit={handleSubmit}>
          <label>
            Current Password
            <input
              className="ui-input"
              type="password"
              value={currentPassword}
              onChange={(e) => setCurrentPassword(e.target.value)}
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
            Change Password
          </button>
        </form>
        {status && <p className="status-text">{status}</p>}
      </div>
    </AppShell>
  );
}
