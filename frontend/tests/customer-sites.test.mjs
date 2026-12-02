import test from "node:test";
import assert from "node:assert/strict";
import { domainStep, recentSiteJobs } from "../lib/customer-sites.mjs";

test("guides domains from adding a hostname through DNS pointing", () => {
  assert.equal(domainStep(null), 2);
  assert.equal(domainStep({ VerificationStatus: "pending" }), 3);
  assert.equal(domainStep({ VerificationStatus: "failed" }), 4);
  assert.equal(domainStep({ VerificationStatus: "verified", DNSStatus: "mismatch" }), 5);
  assert.equal(domainStep({ VerificationStatus: "verified", DNSStatus: "pointing" }), 6);
});

test("uses the latest individual site operation and skips unrelated or malformed audit entries", () => {
  const entries = [
    { Target: "site:9", Action: "me.sites.site_start", Metadata: "{" },
    { Target: "site:3", Action: "me.sites.site_deploy", Metadata: '{"job_id":10}' },
    { target: "site:3", action: "me.sites.site_deploy", metadata: '{"job_id":8}' },
    { target: "site:2", action: "me.sites.site_deploy", metadata: '{"job_id":7}' },
  ];
  assert.deepEqual([...recentSiteJobs(entries, [3, 9])], [[3, 10]]);
});
