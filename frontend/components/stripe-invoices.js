"use client";

import { useState } from "react";
import { useApi } from "../hooks/use-api";
import { formatDate, formatMoney } from "../lib/format.mjs";
import { Table } from "./admin-operations";
import { Query, Section, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { StatusPill } from "./ui/feedback";

const date = (seconds) => seconds ? formatDate(seconds * 1000) : "—";

export function StripeInvoices({ path, global = false, resync = false }) {
  const [offset, setOffset] = useState(0);
  const invoices = useApi(`${path}?offset=${offset}`);
  const operation = useCustomerOperation();
  return <Section title="Invoices">
    {operation.feedback}
    {resync && <Button loading={operation.busy} onClick={async () => {
      const result = await operation.run(`${path}/resync`, { body: {}, message: "Invoices synced" });
      if (result) {
        if (offset === 0) invoices.refresh();
        else setOffset(0);
      }
    }}>Resync invoices from Stripe</Button>}
    <Query request={invoices}>{invoices.data && <>
      <Table columns={[...(global ? ["Tenant"] : []), "Number", "Date", "Period", "Status", "Subtotal", "Tax", "Discount", "Total", "Links"]}
        empty="No invoices" rows={(invoices.data.items ?? []).map((item) => [
          item.id, ...(global ? [item.tenant_id] : []), item.number || "—", date(item.created),
          `${date(item.period_start)} – ${date(item.period_end)}`, <StatusPill status={item.status} />,
          ...["subtotal", "tax", "discount", "total"].map((field) => formatMoney(item[field], item.currency)),
          <span className="ui-actions">{item.hosted_invoice_url && <a href={item.hosted_invoice_url} rel="noreferrer">View invoice</a>}
            {item.invoice_pdf && <a href={item.invoice_pdf} rel="noreferrer">PDF</a>}</span>,
        ])} />
      <div className="ui-actions">
        {offset > 0 && <Button onClick={() => setOffset(Math.max(0, offset - 50))}>Previous invoices</Button>}
        {invoices.data.next_offset != null && <Button onClick={() => setOffset(invoices.data.next_offset)}>Next invoices</Button>}
      </div>
    </>}</Query>
  </Section>;
}

export function StripeDetails() {
  const details = useApi("/api/me/billing/details");
  return <Section title="Tax IDs and discounts">
    <Query request={details}>{details.data && <>
      <h3>Tax IDs</h3>
      {details.data.tax_ids?.length ? <ul>{details.data.tax_ids.map(({ type, value, status }) =>
        <li key={`${type}-${value}`}>{type} · {value}{status && ` · ${status}`}</li>)}</ul> : <p>No tax IDs on file.</p>}
      <h3>Active discounts</h3>
      {details.data.discounts?.length ? <ul>{details.data.discounts.map(({ name, percent_off, amount_off, currency, ends_at }, index) =>
        <li key={index}>{name && `${name} · `}{percent_off > 0 ? `${percent_off}% off` : `${formatMoney(amount_off, currency)} off`}{ends_at > 0 && ` until ${date(ends_at)}`}</li>)}</ul> : <p>No active discounts.</p>}
    </>}</Query>
  </Section>;
}
