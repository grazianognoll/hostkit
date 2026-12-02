"use client";

import { useRef, useState } from "react";
import { useApi } from "../hooks/use-api";
import { formatDate, formatMoney } from "../lib/format.mjs";
import { Table } from "./admin-operations";
import { Query, Section, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { useConfirm } from "./ui/dialog";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";

const base = "/api/admin/billing/";
const expiry = (seconds) => seconds ? formatDate(seconds * 1000) : "—";

function useOfferOperation() {
  const operation = useCustomerOperation();
  const retry = useRef(null);
  async function run(path, options) {
    const request = JSON.stringify([path, options.body]);
    if (retry.current?.request !== request) retry.current = { request, key: crypto.randomUUID() };
    const attempt = retry.current;
    const result = await operation.run(path, { ...options, headers: { "Idempotency-Key": attempt.key } });
    if (result && retry.current === attempt) retry.current = null;
    return result;
  }
  return { ...operation, run };
}

function offerTerms(form) {
  const ends = form.get("expires");
  return {
    max_redemptions: Number(form.get("max_redemptions") || 0),
    expires_at: ends ? Math.floor(new Date(ends).getTime() / 1000) : 0,
  };
}

function RedemptionFields() {
  return <>
    <Field label="Maximum redemptions"><Input name="max_redemptions" type="number" min="1" /></Field>
    <Field label="Redemption expiry (local time)"><Input name="expires" type="datetime-local" /></Field>
  </>;
}

function OfferForm({ promotions, onSubmit, busy }) {
  const [duration, setDuration] = useState("once");
  const [kind, setKind] = useState("percent");
  return <form className="admin-stack" onSubmit={(event) => {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const values = offerTerms(form);
    if (promotions) {
      void onSubmit({ ...values, coupon_id: form.get("coupon_id").trim(), code: form.get("code").trim() });
      return;
    }
    const discount = Number(form.get("discount"));
    void onSubmit({
      ...values, name: form.get("name").trim(), duration,
      months: Number(form.get("months") || 0),
      plan_ids: form.get("plan_ids").split(",").map((id) => id.trim()).filter(Boolean),
      ...(kind === "percent" ? { percent_off: discount } : { amount_off: discount, currency: form.get("currency").trim() }),
    });
  }}>
    {promotions ? <>
      <Field label="Coupon ID" required><Input name="coupon_id" maxLength={100} pattern="[A-Za-z0-9_\-]+" /></Field>
      <Field label="Customer-facing code" hint="Leave blank to let Stripe generate a code."><Input name="code" maxLength={100} pattern="[A-Za-z0-9\-]+" /></Field>
    </> : <>
      <Field label="Coupon name"><Input name="name" maxLength={40} /></Field>
      <Field label="Discount type"><Select value={kind} onChange={(event) => setKind(event.target.value)}>
        <option value="percent">Percent off</option><option value="amount">Amount off</option>
      </Select></Field>
      <Field label={kind === "percent" ? "Percent off" : "Amount off in minor units"} required>
        <Input key={kind} name="discount" type="number" min={kind === "percent" ? "0.01" : "1"} max={kind === "percent" ? "100" : undefined} step={kind === "percent" ? "0.01" : "1"} />
      </Field>
      {kind === "amount" && <Field label="Currency" required><Input name="currency" maxLength={3} pattern="[A-Za-z]{3}" /></Field>}
      <Field label="Duration"><Select value={duration} onChange={(event) => setDuration(event.target.value)}>
        <option value="once">Once</option><option value="repeating">Repeating</option><option value="forever">Forever</option>
      </Select></Field>
      {duration === "repeating" && <Field label="Duration in months" required><Input name="months" type="number" min="1" /></Field>}
      <Field label="Restrict to plan IDs" hint="Use comma-separated IDs from Admin → Plans. Leave blank for all eligible products."><Input name="plan_ids" /></Field>
    </>}
    <RedemptionFields />
    <Button type="submit" loading={busy}>Create {promotions ? "promotion code" : "coupon"}</Button>
  </form>;
}

function Offers({ promotions = false }) {
  const path = base + (promotions ? "promotion-codes" : "coupons");
  const [pages, setPages] = useState([""]);
  const cursor = pages.at(-1);
  const request = useApi(cursor ? path + "?starting_after=" + encodeURIComponent(cursor) : path);
  const operation = useOfferOperation();
  const confirm = useConfirm();
  const items = request.data?.items ?? [];
  const label = promotions ? "promotion code" : "coupon";
  async function archive(item) {
    if (await confirm({
      title: `Archive ${label}?`, confirmLabel: "Archive", danger: true,
      body: `Stripe will prevent new redemptions of ${promotions ? item.code : item.name || item.id}.`,
    })) {
      if (await operation.run(path + "/archive", { body: { id: item.id, confirm: true }, message: "Archived" })) request.refresh();
    }
  }
  return <Section title={promotions ? "Promotion codes" : "Coupons"}>
    {operation.feedback}
    <Query request={request}>
      <Table columns={promotions ? ["Code", "Coupon", "Status", "Redeemed", "Expiry", "Action"] : ["ID", "Name", "Discount", "Duration", "Redeemed", "Expiry", "Action"]}
        empty={`No ${label}s`} rows={items.map((item) => [
          item.id, ...(promotions ? [item.code, typeof item.promotion?.coupon === "string" ? item.promotion.coupon : item.promotion?.coupon?.id,
            item.active ? "Active" : "Inactive"] : [item.id, item.name || "—",
            item.percent_off ? `${item.percent_off}%` : formatMoney(item.amount_off, item.currency),
            item.duration === "repeating" ? `${item.duration_in_months} months` : item.duration]),
          `${item.times_redeemed ?? 0}${item.max_redemptions ? ` / ${item.max_redemptions}` : ""}`, expiry(promotions ? item.expires_at : item.redeem_by),
          (!promotions || item.active) && <Button variant="secondary" size="sm" loading={operation.busy}
            aria-label={`Archive ${item.code || item.id}`} onClick={() => archive(item)}>Archive</Button>,
        ])} />
      <div className="ui-actions">
        {pages.length > 1 && <Button onClick={() => setPages(pages.slice(0, -1))}>Previous {label}s</Button>}
        {request.data?.has_more && items.length > 0 && <Button onClick={() => setPages([...pages, items.at(-1).id])}>Next {label}s</Button>}
      </div>
    </Query>
    <OfferForm promotions={promotions} busy={operation.busy} onSubmit={async (body) => {
      if (await operation.run(path, { body, message: `Created ${label}` })) {
        if (cursor) setPages([""]);
        else request.refresh();
      }
    }} />
  </Section>;
}

export function StripeOffers() {
  return <><Offers /><Offers promotions /></>;
}

export function ApplyStripeCoupon({ tenant }) {
  const operation = useOfferOperation();
  const confirm = useConfirm();
  return <Section title="Apply a coupon">
    {operation.feedback}
    <form onSubmit={async (event) => {
      event.preventDefault();
      const coupon = new FormData(event.currentTarget).get("coupon_id").trim();
      if (await confirm({ title: "Apply coupon to subscription?", body: `Apply ${coupon} to the Stripe subscription for tenant ${tenant}.`, confirmLabel: "Apply coupon" })) {
        await operation.run(`/api/admin/tenants/${tenant}/billing/apply-coupon`, {
          body: { coupon_id: coupon, confirm: true }, message: "Coupon applied",
        });
      }
    }}>
      <Field label="Coupon ID to apply" required><Input name="coupon_id" maxLength={100} pattern="[A-Za-z0-9_\-]+" /></Field>
      <Button type="submit" loading={operation.busy}>Apply coupon</Button>
    </form>
  </Section>;
}
