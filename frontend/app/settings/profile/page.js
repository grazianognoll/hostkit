"use client";

import Link from "next/link";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { AppShell } from "../../../components/layout/app-shell";
import { Query, Section } from "../../../components/customer-ui";
import { KeyValue } from "../../../components/ui/data";
import { StatusPill } from "../../../components/ui/feedback";
import { Tabs } from "../../../components/ui/tabs";
import { useApi } from "../../../hooks/use-api";

function roleLabel(role) {
  if (role === "admin") return "Administrator";
  if (role === "reseller") return "Reseller";
  return "Customer";
}

export default function ProfilePage() {
  const request = useApi("/api/me/profile");
  const profile = request.data;
  return <AppShell title="Account" subtitle="Your account information and sign-in methods.">
    <Tabs label="Account" tabs={[
      { label: "Profile", content: <Query request={request}>{profile && <>
        <div className="grid-2">
          <Section title="Account">
            <KeyValue items={[
              ["Username", profile.username], ["Role", roleLabel(profile.role)],
              ["Status", <StatusPill status={profile.status} />],
              ...(profile.tenant_name ? [["Hosting account", profile.tenant_name]] : []),
              ...(profile.tenant_status ? [["Hosting status", <StatusPill status={profile.tenant_status} />]] : []),
            ]} />
          </Section>
          <Section title="Security" description={`Score ${profile.security_score ?? "—"}/100 · Grade ${profile.security_grade || "—"}`}>
            <KeyValue items={[
              ["Authenticator app", <StatusPill status={profile.totp_enabled ? "enabled" : "not set up"} />],
              ["Passkey", <StatusPill status={profile.passkey_enabled ? "enabled" : "not set up"} />],
              ["Recovery codes", `${profile.recovery_codes_remaining ?? 0} remaining`],
            ]} />
          </Section>
        </div>
        {!profile.impersonating && (profile.totp_enabled || profile.passkey_enabled) &&
          <Section title="Account recovery"><RecoveryCodes onSaved={request.refresh} /></Section>}
        <p><Link href="/settings/audit">View activity</Link></p>
      </>}</Query> },
      { label: "Security", content: <SecurityEmbedded /> },
      { label: "File access", content: <p><Link href="/settings/access">Open file access</Link></p> },
      { label: "Notifications", content: profile?.role === "client" && !profile?.impersonating
        ? <p><Link href="/settings/notifications">Open notification preferences</Link></p>
        : <p>Notification preferences are available on customer accounts.</p> },
      { label: "API keys", content: <p><Link href="/settings/api-keys">Open API keys</Link></p> },
    ]} />
  </AppShell>;
}

function SecurityEmbedded() {
  return <div className="admin-stack">
    <p>Review sign-in protection, then change your password if needed.</p>
    <p><Link href="/settings/security">Open security checks</Link> · <Link href="/settings/password">Change password</Link>
      · <Link href="/mfa/totp">Set up authenticator</Link> · <Link href="/mfa/passkey">Add a passkey</Link></p>
  </div>;
}
