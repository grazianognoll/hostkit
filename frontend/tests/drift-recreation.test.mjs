import assert from "node:assert/strict";
import test from "node:test";
import { canRequestRecreation, recreationLabel } from "../components/drift-recreation.mjs";

test("manual recreation is offered only for supported missing drift", () => {
  const missing = { kind: "mail", resource: "mailbox:box@example.test", expected: "active", actual: "absent" };
  assert.equal(canRequestRecreation(missing), true);
  assert.equal(canRequestRecreation({ ...missing, recreate_status: "queued" }), false);
  assert.equal(canRequestRecreation({ ...missing, resolved_at: "2026-12-01" }), false);
  assert.equal(canRequestRecreation({ ...missing, resource: "mailbox:box@example.test:quota_bytes" }), false);
  assert.equal(canRequestRecreation({ ...missing, actual: "inactive" }), false);
  assert.equal(canRequestRecreation({ ...missing, expected: "absent", actual: "active" }), false);
});

test("recreation label includes any required password reset", () => {
  assert.equal(recreationLabel({ recreate_status: "circuit_open" }), "circuit open");
  assert.equal(
    recreationLabel({ resolution_reason: "recreated", credentials_reset_required: true }),
    "recreated · Password reset required",
  );
});
