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
import { Tabs } from "../../../components/ui/tabs";
import { useApi } from "../../../hooks/use-api";
import { mailboxNameError, passwordError } from "../../../lib/customer-validation.mjs";
import { formatBytes, formatMiB } from "../../../lib/format.mjs";
import { openMailboxWebmail } from "../../../lib/webmail.mjs";
import { api } from "../../../lib/api";

const endpoint = "/api/me/mailcow/mailboxes";
export default function MailboxesPage() {
  const request = useApi(endpoint, { interval: 5000 });
  const domainRequest = useApi("/api/me/mailcow/domains", { interval: 5000 });
  const operation = useCustomerOperation(request.refresh);
  const confirm = useConfirm();
  const [editing, setEditing] = useState(null);
  const [creationStates, setCreationStates] = useState({});
  const [webmailHint, setWebmailHint] = useState(null);
  const [openingWebmail, setOpeningWebmail] = useState(null);
  const domains = domainRequest.data?.domains || [];
  const active = domains.filter((domain) => domain.MailcowActive);
  const mailboxes = request.data?.mailboxes || [];
  const action = active.length
    ? <Button onClick={() => setEditing({})}>Create mailbox</Button>
    : <Link className="ui-button ui-button--secondary" href="/mail/domains">Manage mail domains</Link>;

  function trackCreation() {
    let id;
    return {
      onQueued: ({ mailbox }) => {
        id = mailbox?.ID;
        if (id) setCreationStates((current) => ({ ...current, [id]: "provisioning" }));
      },
      onFinished: (status) => {
        if (id) setCreationStates((current) => ({ ...current, [id]:
          status === "succeeded" ? undefined : status === "dead" ? "failed" : status,
        }));
      },
    };
  }

  async function openWebmail(mailbox) {
    setOpeningWebmail(mailbox.ID);
    try {
      const launch = await openMailboxWebmail(mailbox.ID, { api });
      if (!launch.sso) setWebmailHint(launch);
    } catch (error) {
      setWebmailHint({ mailbox: mailbox.LocalPart, hint: error.message || "Could not open webmail." });
    } finally {
      setOpeningWebmail(null);
    }
  }

  async function remove(mailbox, address) {
    if (!await confirm({ title: "Delete mailbox?", body: `This removes ${address} and its stored messages. Mail sent to it may no longer be delivered.`,
      confirmLabel: "Delete mailbox", danger: true })) return;
    await operation.run(`${endpoint}?mailbox_id=${mailbox.ID}`, { method: "DELETE", message: "Mailbox deleted" });
  }

  const setupStep = !domains.length ? 1 : !active.length ? 2 : mailboxes.length ? 4 : 3;
  return <AppShell title="Email" subtitle="Add a domain, publish DNS, then create mailboxes."
    actions={request.data && mailboxes.length > 0 && action}>
    {operation.feedback}
    <ol className="customer-steps" aria-label="Email setup">
      {["Add a mail domain", "Publish DNS", "Create a mailbox"].map((label, index) =>
        <li key={label} aria-current={setupStep === index + 1 ? "step" : undefined}>{label}</li>)}
    </ol>
    <Tabs label="Email" tabs={[
      { label: "Mailboxes", content: <Section title="Your mailboxes">
      {!request.error && domainRequest.error && <Query request={domainRequest} mail />}
      <Query request={request} mail>{mailboxes.length ? <>
        <Rows label="Mailboxes" columns={["Address", "Display name", "Storage", "Status", "Actions"]}
          rows={mailboxes.map((mailbox) => {
            const domain = domains.find((item) => item.ID === mailbox.MailcowDomainID);
            const address = domain ? `${mailbox.LocalPart}@${domain.DomainName}` : mailbox.LocalPart;
            return [mailbox.ID, <Identifier value={address} />, mailbox.DisplayName || "—",
              <MailboxUsage id={mailbox.ID} quota={mailbox.QuotaMB} />,
              <><CustomerStatus status={creationStates[mailbox.ID] || (mailbox.Active ? "active" : "inactive")} />{mailbox.CredentialsResetRequired && <p>Password reset required</p>}</>,
              <div className="ui-actions">
                {domain?.webmail_url && mailbox.Active && <Button size="sm" variant="secondary" loading={openingWebmail === mailbox.ID}
                  onClick={() => openWebmail(mailbox)}>Open Webmail</Button>}
                {mailbox.CredentialsResetRequired && <Button size="sm" variant="secondary" onClick={() => setEditing(mailbox)}>Reset password</Button>}
                <Button size="sm" variant="danger" loading={operation.busy} onClick={() => remove(mailbox, address)}>Delete</Button>
              </div>];
          })} />
        <Updated request={request} />
      </> : <EmptyState title="No mailboxes yet" text={active.length ? "Create an email address for a person, team, or service." : "An active mail domain is required before you can create a mailbox."} action={action} />}</Query>
    </Section> },
      { label: "Domains", content: <p>Add a mail domain and publish DNS before creating mailboxes. <Link href="/mail/domains">Manage mail domains</Link></p> },
      { label: "Forwarding", content: <p>Send mail for an address to another inbox. <Link href="/email/forwarding">Manage forwarding</Link></p> },
    ]} />
    {editing && <MailboxForm mailbox={editing} domains={active} operation={operation} trackCreation={trackCreation} onClose={() => setEditing(null)} />}
    {webmailHint && <Dialog open title="Open webmail" onClose={() => setWebmailHint(null)}>
      <div className="customer-form">
        <p>{webmailHint.hint}</p>
        {webmailHint.mailbox && webmailHint.sso === false && <p>Mailbox: <Identifier value={webmailHint.mailbox} /></p>}
        {webmailHint.action && <p><a href={webmailHint.action} target="_blank" rel="noreferrer">Continue to webmail login</a></p>}
        <Button onClick={() => setWebmailHint(null)}>Close</Button>
      </div>
    </Dialog>}
  </AppShell>;
}

function MailboxUsage({ id, quota }) {
  const [visible, setVisible] = useState(false);
  const request = useApi(visible ? `/api/me/mailcow/usage?mailbox_id=${id}` : null);
  return <div className="customer-stack">
    <span>{formatMiB(quota)} limit</span>
    {!visible && <div><Button size="sm" variant="secondary" onClick={() => setVisible(true)}>View usage</Button></div>}
    {visible && <Query request={request}><span role="status">{formatBytes(request.data?.bytes)} used</span></Query>}
  </div>;
}

function MailboxForm({ mailbox, domains, operation, trackCreation, onClose }) {
  const reset = Boolean(mailbox.ID);
  const [domain, setDomain] = useState("");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const nameIssue = reset ? "" : mailboxNameError(name);
  const passwordIssue = passwordError(password, 8, { max: 1024 });
  const reason = (!reset && !domain && "Choose a mail domain.") || nameIssue || passwordIssue;
  return <Dialog open title={reset ? "Reset mailbox password" : "Create mailbox"} onClose={onClose}>
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (reason) return;
      const fields = new FormData(event.currentTarget);
      const body = reset ? { mailbox_id: mailbox.ID, password } : {
        mailcow_domain_id: Number(domain), local_part: name, display_name: fields.get("displayName"),
        password, quota_mb: Number(fields.get("quota")) || 256,
      };
      if (await operation.run(endpoint, {
        method: reset ? "PATCH" : "POST", body, message: reset ? "Mailbox password updated" : "Mailbox is ready",
        ...(!reset && trackCreation()),
      })) onClose();
    }}>
      {!reset && <>
        <Field label="Mail domain" required><Select data-initial-focus value={domain} onChange={(event) => setDomain(event.target.value)}>
          <option value="">Select a domain</option>{domains.map((item) => <option key={item.ID} value={item.ID}>{item.DomainName}</option>)}
        </Select></Field>
        <Field label="Mailbox name" hint="The part before @, such as support or sales.eu." error={name && nameIssue} required>
          <Input value={name} onChange={(event) => setName(event.target.value)} />
        </Field>
        <Field label="Display name"><Input name="displayName" /></Field>
        <Field label="Storage quota (MiB)"><Input type="number" min="1" step="1" name="quota" defaultValue="256" /></Field>
      </>}
      <Field label="Password" hint="Use at least eight characters." error={password && passwordIssue} required>
        <PasswordInput value={password} autoComplete="new-password" onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy={Boolean(password)} />
      </Field>
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(reason)} disabledReason={reason}>{reset ? "Save password" : "Create mailbox"}</Button>
    </form>
  </Dialog>;
}
