export function connectStatusLabel(status = {}) {
  if (!status.connect_available && !status.enabled) return "Offline billing";
  if (status.charges_enabled && status.onboarding_status === "complete") return "Connect active";
  if (status.onboarding_status === "restricted") return "Connect restricted";
  if (status.stripe_account_id) return "Onboarding incomplete";
  return "Connect available";
}

export function connectActionLabel(status = {}) {
  if (status.details_submitted || status.charges_enabled) return "Manage payouts";
  if (status.stripe_account_id) return "Continue onboarding";
  return "Connect Stripe";
}

export function platformFeeLabel(bps = 0) {
  const value = Number(bps) || 0;
  return `${(value / 100).toFixed(2)}%`;
}

export function connectLedgerRows(rows = []) {
  return rows.map((row) => ({
    tenant_id: row.tenant_id,
    customer_name: row.customer_name,
    provider: row.provider || "manual",
    status: row.status || "manual",
    subscription_id: row.subscription_id || "",
  }));
}

export function canStartConnectCheckout(status = {}) {
  return Boolean(status.connect_available && status.charges_enabled && status.onboarding_status === "complete");
}
