"use client";

import Link from "next/link";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { AppShell } from "../../../components/layout/app-shell";
import { Query, Section } from "../../../components/customer-ui";
import { KeyValue } from "../../../components/ui/data";
import { StatusPill } from "../../../components/ui/feedback";
import { useApi } from "../../../hooks/use-api";

export default function ProfilePage() {
  const request = useApi("/api/me/profile");
  const profile = request.data;
  return <AppShell title="Profile" subtitle="Your account information and sign-in methods.">
    <Query request={request}>{profile && <>
      <div className="grid-2">
        <Section title="Account">
          <KeyValue items={[
            ["Username", profile.username], ["Role", profile.role === "admin" ? "Administrator" : "Customer"],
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
          <div className="ui-actions"><Link href="/settings/security">View security checks</Link><Link href="/settings/password">Change password</Link>
            <Link href="/mfa/totp">Set up authenticator</Link><Link href="/mfa/passkey">Add a passkey</Link></div>
        </Section>
      </div>
      {!profile.impersonating && (profile.totp_enabled || profile.passkey_enabled) &&
        <Section title="Account recovery"><RecoveryCodes onSaved={request.refresh} /></Section>}
    </>}</Query>
  </AppShell>;
}
