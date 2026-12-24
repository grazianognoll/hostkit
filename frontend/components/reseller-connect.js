"use client";

import { Button } from "./ui/button";
import { Alert, StatusPill, useToast } from "./ui/feedback";
import { Table } from "./admin-operations";
import { useMutation } from "../hooks/use-api";
import { connectActionLabel, connectLedgerRows, connectStatusLabel, platformFeeLabel } from "../lib/reseller-connect.mjs";

export function ResellerConnectPanel({ status, onboardPath, loginPath, onChanged }) {
  const toast = useToast();
  const onboard = useMutation(onboardPath);
  const login = useMutation(loginPath);
  const ledger = connectLedgerRows(status?.ledger);
  async function open(mutation, fallback) {
    try {
      const result = await mutation.mutate({});
      if (result?.url) window.location.assign(result.url);
      else toast(fallback);
      onChanged?.();
    } catch { /* mutation error is stored on the hook */ }
  }
  if (!status) return null;
  return <div className="admin-stack">
    {(onboard.error || login.error) && <Alert tone="danger">{(onboard.error || login.error).message}</Alert>}
    <p>Stripe Connect: <StatusPill status={status.charges_enabled ? "active" : "pending"} /> {connectStatusLabel(status)}</p>
    <p>Charges enabled: {status.charges_enabled ? "yes" : "no"}. Payouts enabled: {status.payouts_enabled ? "yes" : "no"}.</p>
    <p>Platform fee: {platformFeeLabel(status.application_fee_bps)} ({status.application_fee_bps ?? 0} bps).</p>
    {!status.connect_available && <Alert tone="info">Stripe Connect is not configured. Downstream billing stays offline and manual.</Alert>}
    {status.connect_available && <div className="ui-actions">
      {!status.charges_enabled && <Button loading={onboard.loading} onClick={() => open(onboard, "Onboarding started.")}>{connectActionLabel(status)}</Button>}
      {status.details_submitted && <Button variant="secondary" loading={login.loading} onClick={() => open(login, "Payouts dashboard opened.")}>Manage payouts</Button>}
    </div>}
    {ledger.length > 0 && <Table columns={["Customer", "Provider", "Status"]} empty="No connected-account billing yet"
      rows={ledger.map((row) => [row.tenant_id, row.customer_name, row.provider, row.status])} />}
  </div>;
}
