"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function ProfilePage() {
  const [profile, setProfile] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => { loadProfile(); }, []);

  async function loadProfile() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/me/profile`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 401) { setError("Not logged in"); return; }
        setError("Failed to load profile");
        return;
      }
      const data = await res.json();
      setProfile(data);
    } catch (err) { setError(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  if (loading) return <AppShell title="Profile"><p className="status-text">Loading...</p></AppShell>;
  if (error) return <AppShell title="Profile"><p className="status-text">{error}</p></AppShell>;
  if (!profile) return null;

  return (
    <AppShell title="Account Profile" subtitle="Your account details and security status">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Account</h2>
          <Table label="Account information">
            <tbody>
              <tr><td><strong>Username</strong></td><td>{profile.username}</td></tr>
              <tr><td><strong>Role</strong></td><td><span className="ui-badge">{profile.role}</span></td></tr>
              <tr><td><strong>Status</strong></td><td>{profile.status}</td></tr>
              {profile.tenant_name && <tr><td><strong>Tenant</strong></td><td>{profile.tenant_name}</td></tr>}
              {profile.tenant_status && <tr><td><strong>Tenant Status</strong></td><td><span className="ui-badge">{profile.tenant_status}</span></td></tr>}
              {profile.impersonating && <tr><td><strong>Impersonating</strong></td><td><span className="ui-badge ui-badge--danger">Yes</span></td></tr>}
            </tbody>
          </Table>
        </div>

        <div className="ui-card">
          <h2>Security Score</h2>
          <div style={{ textAlign: "center", padding: "1rem 0" }}>
            <span style={{ fontSize: "2.5rem", fontWeight: "bold" }}>{profile.security_score ?? "—"}</span>
            <span style={{ fontSize: "1.2rem", marginLeft: "0.3rem" }}>/100</span>
            <div>
              <span className={`ui-badge ${(profile.security_grade === "A" || profile.security_grade === "B") ? "" : "ui-badge--danger"}`} style={{ fontSize: "1.1rem" }}>
                Grade {profile.security_grade || "—"}
              </span>
            </div>
            <a href="/settings/security" style={{ fontSize: "0.85rem" }}>View detailed checks</a>
          </div>
          <Table label="Security methods">
            <tbody>
              <tr>
                <td><strong>TOTP (Authenticator App)</strong></td>
                <td><span className={`ui-badge ${profile.totp_enabled ? "" : "ui-badge--danger"}`}>{profile.totp_enabled ? "Enabled" : "Not set up"}</span></td>
              </tr>
              <tr>
                <td><strong>Passkey (WebAuthn)</strong></td>
                <td><span className={`ui-badge ${profile.passkey_enabled ? "" : "ui-badge--danger"}`}>{profile.passkey_enabled ? "Enabled" : "Not set up"}</span></td>
              </tr>
              <tr>
                <td><strong>Recovery Codes</strong></td>
                <td>{profile.recovery_codes_remaining > 0 ? `${profile.recovery_codes_remaining} remaining` : <span className="ui-badge ui-badge--danger">None — generate new codes</span>}</td>
              </tr>
            </tbody>
          </Table>
          <div style={{ marginTop: "1rem", display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <a href="/settings/password" className="ui-button">Change Password</a>
            <a href="/mfa/totp" className="ui-button">TOTP Setup</a>
            <a href="/mfa/passkey" className="ui-button">Passkey Setup</a>
          </div>
        </div>
      </div>
      {!profile.impersonating && (profile.totp_enabled || profile.passkey_enabled) &&
        <div className="ui-card"><RecoveryCodes onSaved={loadProfile} /></div>}
    </AppShell>
  );
}
