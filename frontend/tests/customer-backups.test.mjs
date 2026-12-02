import test from "node:test";
import assert from "node:assert/strict";
import { groupSnapshots } from "../lib/customer-backups.mjs";

test("groups snapshots by resource kind and preserves resource names", () => {
  const groups = groupSnapshots([{ id: 1, tags: ["web:site"] }, { id: 2, tags: ["mail:domain:test"] }, { id: 3 }]);
  assert.equal(groups.get("web")[0].name, "site");
  assert.equal(groups.get("mail")[0].name, "domain:test");
  assert.equal(groups.get("other")[0].id, 3);
});
