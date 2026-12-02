import { test } from "node:test";
import assert from "node:assert/strict";
import { isCIDR, keyPresets, parseCIDRs, presetScopes, scopeGroups } from "../lib/api-keys.mjs";

test("CIDRs accept strict IPv4 and IPv6 ranges", () => {
  for (const value of ["0.0.0.0/0", "203.0.113.8/32", "2001:db8::/48", "::/0", "::1/128"]) {
    assert.equal(isCIDR(value), true, value);
  }
  for (const value of ["203.0.113.8", "127.1/8", "0177.0.0.1/8", "255.1.2.256/24", "127.0.0.1/33",
    "::1/129", "::ffff:192.0.2.1/120", "1:::2/64", "fe80::1%en0/64", "1.2.3.4/-1", "1.2.3.4/002"]) {
    assert.equal(isCIDR(value), false, value);
  }
  assert.deepEqual(parseCIDRs("203.0.113.8/32\n 2001:db8::/48"), { entries: ["203.0.113.8/32", "2001:db8::/48"] });
  assert.deepEqual(parseCIDRs(" "), { entries: [] });
  assert.ok(parseCIDRs("127.0.0.1/8 ".repeat(33)).error);
});

test("each preset is explicit, excludes billing, and respects available scopes", () => {
  const [, site] = keyPresets[1];
  const [, full] = keyPresets[2];
  assert.deepEqual(site, ["read", "deploy"]);
  assert.equal(full.includes("billing:read"), false);
  assert.equal(full.some((scope) => scope.startsWith("admin:")), false);
  assert.deepEqual(presetScopes(full, ["read", "sites:write"]), ["read", "sites:write"]);
  const scopes = scopeGroups.flatMap(([, rows]) => rows.map(([scope]) => scope));
  assert.equal(new Set(scopes).size, 11);
});
