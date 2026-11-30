import assert from "node:assert/strict";
import test from "node:test";
import { changedOverrides, usageForLimit } from "../lib/tenant-plan.mjs";

test("reports zero and converts byte measurements to MiB", () => {
  assert.equal(usageForLimit("max_disk_mb", { disk_bytes: 1572864 }), 1.5);
  assert.equal(usageForLimit("max_database_users", { database_users: 0 }), 0);
  assert.equal(usageForLimit("max_disk_mb", { disk_bytes: null }), null);
  assert.equal(usageForLimit("max_cpu_cores", {}), null);
});

test("edits only known overrides and sends null to inherit", () => {
  const limits = { max_sites: 10, max_domains: 20, max_databases: 5 };
  const saved = { max_sites: 2, max_databases: 5 };
  const form = new Map([["max_sites", ""], ["max_domains", "0"], ["max_databases", "5"], ["other", "99"]]);
  assert.deepEqual(changedOverrides(limits, saved, form), { max_sites: null, max_domains: 0 });
  for (const invalid of ["-1", "3.5", " ", "9007199254740992", "1e99"]) {
    form.set("max_sites", invalid);
    assert.throws(() => changedOverrides(limits, saved, form), /whole numbers/);
  }
});
