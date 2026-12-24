import assert from "node:assert/strict";
import test from "node:test";
import { canStartConnectCheckout, connectActionLabel, connectLedgerRows, connectStatusLabel, platformFeeLabel } from "../lib/reseller-connect.mjs";

test("Connect UI labels cover offline, onboarding, restricted, and active states", () => {
  assert.equal(connectStatusLabel({}), "Offline billing");
  assert.equal(connectStatusLabel({ connect_available: true }), "Connect available");
  assert.equal(connectStatusLabel({ connect_available: true, stripe_account_id: "acct_123", onboarding_status: "pending" }), "Onboarding incomplete");
  assert.equal(connectStatusLabel({ connect_available: true, stripe_account_id: "acct_123", onboarding_status: "restricted" }), "Connect restricted");
  assert.equal(connectStatusLabel({ connect_available: true, charges_enabled: true, onboarding_status: "complete" }), "Connect active");
});

test("Connect actions distinguish first-time onboarding from payout management", () => {
  assert.equal(connectActionLabel({}), "Connect Stripe");
  assert.equal(connectActionLabel({ stripe_account_id: "acct_123" }), "Continue onboarding");
  assert.equal(connectActionLabel({ stripe_account_id: "acct_123", details_submitted: true }), "Manage payouts");
  assert.equal(connectActionLabel({ charges_enabled: true }), "Manage payouts");
});

test("platform fee and ledger helpers keep Connect billing readable", () => {
  assert.equal(platformFeeLabel(250), "2.50%");
  assert.equal(platformFeeLabel(0), "0.00%");
  assert.equal(canStartConnectCheckout({ connect_available: true, charges_enabled: true, onboarding_status: "complete" }), true);
  assert.equal(canStartConnectCheckout({ connect_available: true, charges_enabled: false, onboarding_status: "pending" }), false);
  assert.deepEqual(connectLedgerRows([{ tenant_id: 9, customer_name: "Ada", provider: "stripe", status: "active", subscription_id: "sub_1" }]), [
    { tenant_id: 9, customer_name: "Ada", provider: "stripe", status: "active", subscription_id: "sub_1" },
  ]);
});
