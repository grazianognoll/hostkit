"use client";

import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { Query, Rows, Section } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { EmptyState, KeyValue } from "../../../components/ui/data";
import { StatusPill } from "../../../components/ui/feedback";
import { RecoveryCodes } from "../../../components/ui/recovery-codes";
import { useApi } from "../../../hooks/use-api";

const checks = {
  mfa_enabled: ["Two-factor authentication", "/mfa/totp", "Set up two-factor authentication"],
  recovery_codes: ["Recovery codes", "#recovery", "Review recovery codes"],
  sftp_key_only: ["SSH key-only access", "/settings/access", "Review file access"],
  ssh_keys_configured: ["SSH keys", "/settings/access", "Add an SSH key"],
  multiple_mfa_methods: ["Backup sign-in method", "#sign-in-methods", "Review sign-in methods"],
  account_active: ["Active account", "/settings/profile", "Review account status"],
};

export default function SecurityPage() {
  const request = useApi("/api/me/security-score");
  const profileRequest = useApi("/api/me/profile");
  const data = request.data;
  const profile = profileRequest.data;
  function refresh() { request.refresh(); profileRequest.refresh(); }
  return <AppShell title="Security" subtitle="Review what protects your account and how to improve it.">
    <Section title="Security score">
      <Query request={request}>{data && <>
        <p><strong>{data.score}/100</strong> · Grade {data.grade}</p>
        {data.checks?.length ? <Rows label="Security checks" columns={["Check", "Status", "Points", "How to fix"]}
          rows={data.checks.map((check) => {
            const [label, href, link] = checks[check.name] || [check.name, "/settings/profile", "Review your profile"];
            const unavailable = check.detail === "not applicable (admin)";
            return [check.name, label, <StatusPill status={unavailable ? "not applicable" : check.pass ? "ok" : "needs attention"} />,
              `${check.pass ? check.weight : 0}/${check.weight}`, check.pass || unavailable ? "—" : <Link href={href}>{link}</Link>];
          })} /> : <EmptyState title="No checks available" text="Security checks will appear once they’re available for this account."
            action={<Button onClick={refresh}>Refresh checks</Button>} />}
      </>}</Query>
    </Section>
    <Section id="sign-in-methods" title="Sign-in methods">
      <Query request={profileRequest}>{profile && <>
        <KeyValue items={[
          ["Authenticator app", <StatusPill status={profile.totp_enabled ? "enabled" : "not set up"} />],
          ["Passkey or security key", <StatusPill status={profile.passkey_enabled ? "enabled" : "not set up"} />],
        ]} />
        <div className="ui-actions"><Link href="/mfa/totp">Set up two-factor authentication</Link><Link href="/mfa/passkey">Add a passkey or security key (YubiKey)</Link>
          <Link href="/settings/password">Change password</Link></div>
      </>}</Query>
    </Section>
    <Section id="recovery" title="Account recovery">
      <Query request={profileRequest}>{profile && <>
        <p>{profile.recovery_codes_remaining ?? 0} unused codes remaining.</p>
        {!profile.impersonating && (profile.totp_enabled || profile.passkey_enabled)
          ? <RecoveryCodes onSaved={refresh} /> : <p>Set up a sign-in method to generate recovery codes for your own account.</p>}
      </>}</Query>
    </Section>
  </AppShell>;
}
