"use client";

import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { AppShell } from "../../../../components/layout/app-shell";
import { CustomerStatus, Identifier, Query, Rows, Section, useCustomerOperation } from "../../../../components/customer-ui";
import { Button } from "../../../../components/ui/button";
import { EmptyState } from "../../../../components/ui/data";
import { Field, Select } from "../../../../components/ui/field";
import { Alert, Skeleton, useToast } from "../../../../components/ui/feedback";
import { PasswordInput } from "../../../../components/ui/password-input";
import { useApi, useMutation } from "../../../../hooks/use-api";
import { useCsrf } from "../../../../hooks/use-csrf";

const endpoint = "/api/me/mailcow/domains";
export default function MailDNSPage() {
  const [id, setId] = useState(null);
  useEffect(() => setId(new URLSearchParams(window.location.search).get("domain_id") || ""), []);
  const request = useApi(endpoint, { interval: 5000 });
  const domain = request.data?.domains?.find((item) => String(item.ID) === id);
  const back = <Link href="/mail/domains">Back to mail domains</Link>;
  return <AppShell title="Mail DNS" subtitle={domain?.DomainName || "Review the DNS records required for mail delivery."} actions={back}>
    <Query request={request} mail>
      {id === null ? <Skeleton /> : domain ? <DNSDetails key={id} domain={domain} refresh={request.refresh} />
        : <EmptyState title="Choose a mail domain" text="Open DNS records from a domain in your account." action={back} />}
    </Query>
  </AppShell>;
}

function DNSDetails({ domain, refresh }) {
  const csrf = useCsrf();
  const [provider, setProvider] = useState(domain.DNSProvider || "manual");
  const [token, setToken] = useState("");
  const settings = useCustomerOperation(refresh);
  const notify = useToast();
  const dns = useMutation(`/api/me/mailcow/dns?domain_id=${domain.ID}`);
  const dnsRef = useRef(dns.mutate);
  dnsRef.current = dns.mutate;
  useEffect(() => {
    if (domain.MailcowActive && csrf) void dnsRef.current({ publish: false }).catch(() => {});
  }, [csrf, domain.MailcowActive, domain.DNSProvider]);
  const records = dns.data?.records || [];
  async function check(publish, announce = true) {
    try {
      const result = await dns.mutate({ publish });
      if (announce && !result.publish_errors?.length) notify(publish ? "DNS records published" : "DNS check complete");
    } catch { /* The DNS section shows the error. */ }
  }

  return <>
    <Section title="DNS records" description="Add these records at your DNS provider. Then check them here to see which changes are visible.">
      {!domain.MailcowActive ? <CustomerStatus status="provisioning" /> : <>
        <div className="ui-actions">
          <Button loading={dns.loading} onClick={() => check(false)}>Check DNS</Button>
          {domain.DNSProvider === "cloudflare" && <Button variant="secondary" loading={dns.loading} onClick={() => check(true)}>Publish records</Button>}
        </div>
        {dns.error && <Alert tone="danger">{dns.error.message.startsWith("invalid HOSTKIT_MAIL_")
          ? "Your host hasn’t configured the mail DNS settings needed for this check. Contact your hosting provider."
          : dns.error.message} <Button size="sm" variant="secondary" onClick={() => check(false)}>Retry</Button></Alert>}
        {dns.data?.publish_errors?.map((error, index) => <Alert tone="danger" key={index}>{error}</Alert>)}
        {dns.loading ? <Skeleton label="Checking DNS records" /> : records.length > 0
          ? <Rows label="Mail DNS records" columns={["Type", "Name", "Expected value", "Current value", "Status"]}
            rows={records.map((record) => [`${record.type}:${record.name}`, record.type,
              <Identifier value={record.name} label="Copy name" />,
              <>{record.type === "MX" && <p>Priority {record.priority}</p>}<Identifier value={record.content} label="Copy value" /></>,
              <Identifier value={record.actual?.join(", ")} label="Copy current value" />, <><CustomerStatus status={record.status === "ok" ? "verified" : record.status} />{record.error && <p>{record.error}</p>}</>,
            ])} /> : !dns.error && <p>No records to display yet.</p>}
      </>}
    </Section>
    <Section title="DNS provider">
      <form onSubmit={async (event) => {
        event.preventDefault();
        const result = await settings.run(`${endpoint}?domain_id=${domain.ID}`, {
          method: "PATCH", body: { dns_provider: provider, dns_token: token }, message: "DNS settings saved",
        });
        if (result) { setToken(""); if (result.domain?.MailcowActive && provider === domain.DNSProvider) check(false, false); }
      }}>
        <Field label="Provider"><Select value={provider} onChange={(event) => { setProvider(event.target.value); setToken(""); }}>
          <option value="manual">Manual</option><option value="cloudflare">Cloudflare</option>
        </Select></Field>
        {provider === "cloudflare" && <Field label="New API token" hint="Leave blank to use the hosting provider’s token.">
          <PasswordInput value={token} autoComplete="off" onChange={(event) => setToken(event.target.value)} />
        </Field>}
        <Button type="submit" loading={settings.busy}>Save DNS settings</Button>
      </form>
      {settings.feedback}
    </Section>
  </>;
}
