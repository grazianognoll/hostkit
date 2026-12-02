"use client";

import Link from "next/link";
import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { CustomerStatus, Identifier, Query, Rows, Section, Updated, useCustomerOperation } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { EmptyState } from "../../../components/ui/data";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Field, Select } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { PasswordInput } from "../../../components/ui/password-input";
import { useApi } from "../../../hooks/use-api";
import { hostnameError } from "../../../lib/customer-validation.mjs";
import { formatMiB } from "../../../lib/format.mjs";

const endpoint = "/api/me/mailcow/domains";
export default function MailDomainsPage() {
  const request = useApi(endpoint, { interval: 5000 });
  const operation = useCustomerOperation(request.refresh);
  const confirm = useConfirm();
  const [adding, setAdding] = useState(false);
  const [failed, setFailed] = useState({});
  const domains = request.data?.domains || [];

  function trackDomain(name) {
    return {
      onQueued: () => setFailed((current) => ({ ...current, [name]: false })),
      onFinished: (status) => {
        if (["dead", "failed"].includes(status)) setFailed((current) => ({ ...current, [name]: true }));
      },
    };
  }

  function provision(body) {
    return operation.run(endpoint, {
      body, message: "Mail domain is ready", ...trackDomain(body.domain_name.toLowerCase()),
    });
  }

  async function remove(domain) {
    if (!await confirm({ title: "Delete mail domain?", body: "This removes the domain from mail hosting. Delete its mailboxes before continuing.",
      confirmLabel: "Delete mail domain", typeToConfirm: domain.DomainName, danger: true })) return;
    await operation.run(`${endpoint}?domain_id=${domain.ID}`, { method: "DELETE", message: "Mail domain deleted" });
  }

  return <AppShell title="Mail domains" subtitle="Choose which domains can receive mail on this host."
    actions={request.data && domains.length > 0 && <Button onClick={() => setAdding(true)}>Add mail domain</Button>}>
    {operation.feedback}
    <Section title="Your mail domains">
      <Query request={request} mail>{domains.length ? <>
        <Rows label="Mail domains" columns={["Domain", "Mailbox limit", "Storage limit", "Status", "Actions"]}
          rows={domains.map((domain) => [domain.ID, <Identifier value={domain.DomainName} />, domain.MaxMailboxes,
            formatMiB(domain.QuotaMB), <CustomerStatus status={domain.MailcowActive ? "active" : failed[domain.DomainName] ? "failed" : "provisioning"} />,
            <div className="ui-actions">
              <Link href={`/mail/domains/dns?domain_id=${domain.ID}`}>DNS records</Link>
              {domain.webmail_url && <a href={domain.webmail_url}>Webmail</a>}
              {!domain.MailcowActive && failed[domain.DomainName] && <Button size="sm" variant="secondary" loading={operation.busy}
                onClick={() => provision({ domain_name: domain.DomainName, dns_provider: domain.DNSProvider, dns_token: "" })}>Retry setup</Button>}
              {domain.MailcowActive && <Button variant="danger" size="sm" loading={operation.busy} onClick={() => remove(domain)}>Delete</Button>}
            </div>])} />
        <Updated request={request} />
      </> : <EmptyState title="No mail domains yet" text="Add a verified domain before creating mailboxes."
        action={<Button onClick={() => setAdding(true)}>Add mail domain</Button>} />}</Query>
    </Section>
    {adding && <AddDomain onClose={() => setAdding(false)} operation={operation} provision={provision} />}
  </AppShell>;
}

function AddDomain({ onClose, operation, provision }) {
  const [name, setName] = useState("");
  const [provider, setProvider] = useState("manual");
  const [token, setToken] = useState("");
  const issue = hostnameError(name);
  return <Dialog open title="Add mail domain" onClose={onClose}>
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!issue && await provision({ domain_name: name, dns_provider: provider, dns_token: provider === "cloudflare" ? token : "" })) onClose();
    }}>
      <p>Verify the hostname in <Link href="/sites/domains">Sites and domains</Link> first.</p>
      <Field label="Domain name" hint="For example, example.com." error={name && issue} required>
        <Input data-initial-focus value={name} onChange={(event) => setName(event.target.value)} />
      </Field>
      <Field label="DNS provider"><Select value={provider} onChange={(event) => { setProvider(event.target.value); setToken(""); }}>
        <option value="manual">Manual</option><option value="cloudflare">Cloudflare</option>
      </Select></Field>
      {provider === "cloudflare" && <Field label="Cloudflare API token" hint="Optional. Leave blank to use the hosting provider’s token.">
        <PasswordInput value={token} autoComplete="off" onChange={(event) => setToken(event.target.value)} />
      </Field>}
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(issue)} disabledReason={issue}>Add mail domain</Button>
    </form>
  </Dialog>;
}
