"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Identifier, Query, Rows, Section, useCustomerOperation } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { EmptyState } from "../../../components/ui/data";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { PasswordInput } from "../../../components/ui/password-input";
import { Textarea } from "../../../components/ui/textarea";
import { useApi } from "../../../hooks/use-api";
import { passwordError, sshKeyError } from "../../../lib/customer-validation.mjs";

const endpoint = "/api/me/ssh-keys";

export default function AccessPage() {
  const keysRequest = useApi(endpoint);
  const securityRequest = useApi("/api/me/security-score");
  const keys = keysRequest.data?.items || [];
  const mode = securityRequest.data?.checks?.find((check) => check.name === "sftp_key_only");
  const [password, setPassword] = useState("");
  const [adding, setAdding] = useState(false);
  const confirm = useConfirm();
  const operation = useCustomerOperation(() => { keysRequest.refresh(); securityRequest.refresh(); });
  const issue = passwordError(password, 12, { trim: true, singleLine: true });

  async function changeMode(enabled) {
    if (!enabled && !await confirm({ title: "Disable password access?", body: "SFTP clients that sign in with a password will lose access. Verify you can connect with an SSH key first.",
      confirmLabel: "Disable password access", danger: true })) return;
    await operation.run("/api/me/sftp/password-auth-toggle", { body: { enabled }, message: enabled ? "Password access enabled" : "Password access disabled" });
  }

  async function deleteKey(key) {
    const label = key.label || key.Label || "this key";
    if (!await confirm({ title: "Delete SSH key?", body: `Anyone using ${label} will lose access through that key. Removing the last key can re-enable password access.`,
      confirmLabel: "Delete key", danger: true })) return;
    await operation.run(`${endpoint}/${key.id || key.ID}`, { method: "DELETE", message: "SSH key deleted" });
  }

  return <AppShell title="File access" subtitle="Manage the password and SSH keys used to connect over SFTP.">
    {operation.feedback}
    <Section title="SFTP password access">
      <Query request={securityRequest}>{mode && <p>{mode.pass ? "SSH keys only" : mode.detail === "password auth still enabled" ? "Password access is enabled" : "Password access has not been configured."}</p>}</Query>
      <div className="ui-actions">
        <Button variant="secondary" loading={operation.busy} onClick={() => changeMode(true)}>Enable password access</Button>
        <Button variant="danger" loading={operation.busy} disabled={!keys.length} disabledReason="Add an SSH key before disabling password access."
          onClick={() => changeMode(false)}>Disable password access</Button>
      </div>
      <form onSubmit={async (event) => {
        event.preventDefault();
        if (!issue && await operation.run("/api/me/sftp/password", { body: { new_password: password }, message: "SFTP password updated" })) setPassword("");
      }}>
        <Field label="New SFTP password" required hint="Use at least 12 characters. Setting a new password enables password access." error={password && issue}>
          <PasswordInput value={password} autoComplete="new-password" onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy={Boolean(password)} />
        </Field>
        <Button type="submit" loading={operation.busy} disabled={Boolean(issue)} disabledReason={issue}>Set password</Button>
      </form>
    </Section>
    <Section title="SSH keys" description="Add a public key for each device or person that needs file access.">
      <Query request={keysRequest}>{keys.length ? <>
        <div><Button onClick={() => setAdding(true)}>Add SSH key</Button></div>
        <Rows label="SSH keys" columns={["Label", "Fingerprint", "Actions"]} rows={keys.map((key) => [
          key.id || key.ID, key.label || key.Label, <Identifier value={key.fingerprint || key.Fingerprint} label="Copy fingerprint" />,
          <Button variant="danger" size="sm" loading={operation.busy} onClick={() => deleteKey(key)}>Delete key</Button>,
        ])} />
      </> : <EmptyState title="No SSH keys yet" text="Add a public key to connect to your files using a key pair."
        action={<Button onClick={() => setAdding(true)}>Add SSH key</Button>} />}</Query>
    </Section>
    {adding && <AddKey onClose={() => setAdding(false)} operation={operation} />}
  </AppShell>;
}

function AddKey({ onClose, operation }) {
  const [label, setLabel] = useState("");
  const [key, setKey] = useState("");
  const issue = sshKeyError(key);
  return <Dialog open onClose={onClose} title="Add SSH key">
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!issue && await operation.run(endpoint, { body: { label, key_body: key }, message: "SSH key added" })) onClose();
    }}>
      <Field label="Label" hint="Optional. Give this key a name that identifies its device or owner.">
        <Input data-initial-focus value={label} onChange={(event) => setLabel(event.target.value)} />
      </Field>
      <Field label="Public key" hint="Paste the contents of your .pub file." error={key && issue} required>
        <Textarea value={key} onChange={(event) => setKey(event.target.value)} />
      </Field>
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(issue)} disabledReason={issue}>Add SSH key</Button>
    </form>
  </Dialog>;
}
