import test from "node:test";
import assert from "node:assert/strict";
import { activityLabel } from "../lib/customer-activity.mjs";

test("describes audit actions using their target", () => {
  assert.equal(activityLabel("http.delete", "/api/me/sites/5/domains?domain_id=2"), "Deleted domain");
  assert.equal(activityLabel("http POST", "/api/me/mailcow/mailboxes"), "Submitted mailbox");
  assert.equal(activityLabel("http.POST", "/api/auth/login"), "Sign-in request");
  assert.equal(activityLabel("auth.login"), "Signed in");
  assert.equal(activityLabel("auth.mfa.recovery_codes.generate"), "Generated recovery codes");
});
