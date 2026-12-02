"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { CustomerStatus, Identifier, Query, Rows, Section, Updated, useCustomerOperation } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { EmptyState, KeyValue } from "../../../components/ui/data";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { useApi } from "../../../hooks/use-api";
import { forwardingError } from "../../../lib/customer-validation.mjs";

const endpoint = "/api/me/email-forwarding-rules";
export default function ForwardingPage() {
  const request = useApi(endpoint, { interval: 5000 });
  const operation = useCustomerOperation(request.refresh);
  const confirm = useConfirm();
  const [adding, setAdding] = useState(false);
  const rules = request.data?.items || [];
  const guidance = request.data?.dns_guidance;

  async function remove(id, source) {
    if (!await confirm({ title: "Delete forwarding rule?", body: `New messages for ${source} will stop forwarding to this rule’s destinations.`,
      confirmLabel: "Delete rule", danger: true })) return;
    await operation.run(`${endpoint}?rule_id=${id}`, { method: "DELETE", message: "Forwarding rule deleted" });
  }

  return <AppShell title="Email forwarding" subtitle="Send incoming mail for an address or an entire domain to other inboxes."
    actions={rules.length > 0 && <Button onClick={() => setAdding(true)}>Add forwarding rule</Button>}>
    {operation.feedback}
    <Section title="Forwarding rules" description="A full address forwards mail for that address. A catch-all such as @example.com forwards mail for addresses without their own rule.">
      <Query request={request} mail>{rules.length ? <>
        <Rows label="Forwarding rules" columns={["Source", "Destinations", "Status", "Actions"]} rows={rules.map((rule) => {
          const id = rule.id || rule.ID;
          const source = rule.source || rule.Source;
          const enabled = rule.enabled ?? rule.Enabled;
          return [id, <Identifier value={source} />, <Identifier value={rule.destination || rule.Destination} />,
            <CustomerStatus status={enabled ? "active" : "inactive"} />, <div className="ui-actions">
              <Button size="sm" variant="secondary" loading={operation.busy} onClick={() => operation.run(endpoint, {
                method: "PATCH", body: { rule_id: id, enabled: !enabled }, message: enabled ? "Forwarding disabled" : "Forwarding enabled",
              })}>{enabled ? "Disable" : "Enable"}</Button>
              <Button size="sm" variant="danger" loading={operation.busy} onClick={() => remove(id, source)}>Delete</Button>
            </div>];
        })} />
        <Updated request={request} />
      </> : <EmptyState title="No forwarding rules yet" text="Add a rule to send incoming messages to another address."
        action={<Button onClick={() => setAdding(true)}>Add forwarding rule</Button>} />}</Query>
    </Section>
    {guidance && <Section title="DNS guidance">
      <KeyValue items={[["MX", guidance.mx], ["SPF", guidance.spf], ["DKIM", guidance.dkim], ["DMARC", guidance.dmarc]]} />
    </Section>}
    {adding && <AddRule operation={operation} onClose={() => setAdding(false)} />}
  </AppShell>;
}

function AddRule({ operation, onClose }) {
  const [source, setSource] = useState("");
  const [destination, setDestination] = useState("");
  const sourceIssue = forwardingError(source, true);
  const destinationIssue = forwardingError(destination);
  const reason = sourceIssue || destinationIssue;
  return <Dialog open onClose={onClose} title="Add forwarding rule">
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!reason && await operation.run(endpoint, { body: { source, destination, enabled: true }, message: "Forwarding rule added" })) onClose();
    }}>
      <Field label="Source" hint="For example, hello@example.com or @example.com." error={source && sourceIssue} required>
        <Input data-initial-focus value={source} onChange={(event) => setSource(event.target.value)} />
      </Field>
      <Field label="Destinations" hint="Separate multiple email addresses with commas." error={destination && destinationIssue} required>
        <Input value={destination} onChange={(event) => setDestination(event.target.value)} />
      </Field>
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(reason)} disabledReason={reason}>Add forwarding rule</Button>
    </form>
  </Dialog>;
}
