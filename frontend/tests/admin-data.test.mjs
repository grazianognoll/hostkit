import test from "node:test";
import assert from "node:assert/strict";
import {
  agentHealth, attentionJobs, filterInventory, filterJobs, filterTenants, healthState, humanizeJobResult, jobControls, jobIdentity, paginate, parseJobInput,
  provisionedUser, tenantIdentity, validateAgent, validateTenant, wholeNumber, words,
} from "../lib/admin-data.mjs";
import { limitError, validatePlan } from "../lib/admin-plans.mjs";

test("tenant search is case insensitive and can match system account or ID", () => {
  const rows = [
    { ID: 2, ClientName: "Bakery", LinuxUser: "baker", Status: "active" },
    { id: 10, client_name: "ACME", linux_user: "acme", status: "suspended" },
  ];
  const ids = (search, status, sort) => filterTenants(rows, { search, status, sort }).map(({ id }) => id);
  assert.deepEqual(tenantIdentity(rows[0]), { id: 2, name: "Bakery", account: "baker", status: "active" });
  assert.deepEqual(ids(" BAKEr ", "active", "ascending"), [2]);
  assert.deepEqual(ids("10", "active", "ascending"), []);
  assert.deepEqual(ids("", "", "ascending"), [10, 2]);
  assert.deepEqual(ids("", "", "descending"), [2, 10]);
  assert.deepEqual(ids("", "", "newest"), [10, 2]);
});

test("job filters handle both response shapes and preserve zero attempts", () => {
  const a = jobIdentity({ ID: 1, Type: "agent_action", TenantID: 4, Status: "pending", Attempts: 0 });
  const b = jobIdentity({ id: 2, type: "backup_run", tenant_id: 4, status: "pending" });
  assert.equal(a.attempts, 0);
  assert.deepEqual(filterJobs([a, b], { status: "pending", type: "backup_run", tenant: "4" }), [b]);
  assert.deepEqual(filterJobs([a, b], { status: "", type: "", tenant: "8" }), []);
});

test("job controls match standalone job state and exclude resource workflows and scrubbed retry inputs", () => {
  const row = { Type: "agent_action" };
  const controls = (Status, payload) => jobControls({ ...row, Status, Payload: JSON.stringify(payload) });
  assert.deepEqual(controls("pending", { action: "site_status" }), ["cancel"]);
  assert.deepEqual(controls("dead", { action: "collect_access_stats" }), ["retry"]);
  assert.deepEqual(controls("dead", { action: "site_status", encrypted_fields: true }), []);
  assert.deepEqual(controls("dead", { action: "site_status", managed_database: {} }), []);
  assert.deepEqual(controls("pending", { action: "site_deploy" }), []);
  assert.deepEqual(jobControls({ ...row, Payload: "bad json" }), []);
});

test("job results show readable summaries and preserve structured output in the disclosure", () => {
  assert.deepEqual(humanizeJobResult("[redacted]"), { summary: "Result withheld" });
  assert.equal(humanizeJobResult('{"result":"database tenant_db created"}').summary, "Database tenant_db created");
  assert.deepEqual(humanizeJobResult(JSON.stringify({ result: '{"queued_count":2}' })).items, [["Queued count", "2"]]);
  assert.equal(humanizeJobResult('{"targets":[{"target":"local"}]}').summary, "Backup targets recorded: 1");
  assert.deepEqual(humanizeJobResult('{"queue_depth":0,"ready":false}').items, [["Queue depth", "0"], ["Ready", "No"]]);
  assert.equal(humanizeJobResult("agent error (400)").detail, "agent error (400)");
  assert.equal(humanizeJobResult("job timed out").summary, "job timed out");
  assert.equal(humanizeJobResult(null).summary, "—");
});

test("validates job JSON, tenant credentials and integer bounds", () => {
  assert.deepEqual(parseJobInput("{}"), { input: {} });
  for (const value of ["null", "[]", "{", "2"]) assert.ok(parseJobInput(value).error);
  assert.ok(validateTenant(" ", "abc").name);
  assert.ok(validateTenant("Name", " short ").password);
  assert.deepEqual(validateTenant("Name", "Abcdefghijk1"), { name: "", password: "" });
  assert.equal(wholeNumber("0", { min: 1 }), false);
  assert.equal(wholeNumber("9007199254740992"), false);
  assert.equal(wholeNumber("1.0"), false);
  assert.equal(wholeNumber("1", { min: 1, max: 2 }), true);
});

test("validates agent URLs and rejects embedded credentials", () => {
  const values = { name: "Agent", url: "https://agent.internal:8081", token: "example" };
  assert.deepEqual(validateAgent(values), { name: "", url: "", token: "" });
  for (const url of ["ftp://agent.internal", "https://user:pass@agent.internal", "https://agent.internal?token=value", "agent.internal"]) {
    assert.ok(validateAgent({ ...values, url }).url);
  }
});

test("maps readiness and displays readable identifiers", () => {
  assert.equal(healthState(true), "ok");
  assert.equal(healthState("pending"), "degraded");
  assert.equal(healthState("unreachable"), "down");
  assert.equal(healthState("disabled"), "disabled");
  assert.equal(words("collect_resource_usage"), "Collect resource usage");
});

test("checks plan limits and allows blank overrides to inherit", () => {
  assert.equal(limitError("max_memory_mb", "16"), "");
  assert.ok(limitError("max_memory_mb", "15"));
  assert.ok(limitError("backup_start_minute_utc", "1440"));
  assert.equal(limitError("max_sites", "", true), "");
  const form = new Map([["name", "Plan"], ["slug", "valid-plan"], ["currency", "USD"],
    ["price_cents", "1200"], ["max_cpu_cores", "2"]]);
  assert.deepEqual(validatePlan(form, ["max_cpu_cores"]), {});
  form.set("slug", "Invalid");
  form.set("max_cpu_cores", "129");
  assert.deepEqual(Object.keys(validatePlan(form, ["max_cpu_cores"])), ["slug", "max_cpu_cores"]);
});

test("impersonation resolves only a successful tenant-scoped creation record", () => {
  const entry = { Action: "admin.tenant.create", Result: "success", Target: "tenant:4", TenantID: 4, Metadata: '{"user_id":9}' };
  assert.equal(provisionedUser([entry], 4), 9);
  assert.equal(provisionedUser([entry], 3), null);
  assert.equal(provisionedUser([{ ...entry, Metadata: '{"user_id":"9"}' }], 4), null);
});

test("inventory sorts by date with stable name fallback and filters by status", () => {
  const rows = [
    { name: "C", status: "active", last: null },
    { name: "B", status: "active", last: "2026-05-02" },
    { name: "A", status: "inactive", last: "2026-05-01" },
  ];
  assert.deepEqual(filterInventory(rows, { status: "", sort: "recent", dateField: "last" }).map((row) => row.name), ["B", "A", "C"]);
  assert.deepEqual(filterInventory(rows, { status: "active", sort: "name" }).map((row) => row.name), ["B", "C"]);
  assert.equal(rows[0].name, "C");
});

test("pagination clamps stale pages and handles empty lists", () => {
  assert.deepEqual(paginate([1, 2, 3], 9, 2), { page: 2, pages: 2, rows: [3] });
  assert.deepEqual(paginate([], 0, 10), { page: 1, pages: 1, rows: [] });
});

test("dashboard attention ignores failed jobs for deleted customers", () => {
  const jobs = [
    { ID: 1, Type: "agent_action", Status: "dead", TenantID: 1 },
    { ID: 2, Type: "backup_run", Status: "failed", TenantID: 9 },
  ];
  const tenants = [{ ID: 1, Status: "active" }, { ID: 9, Status: "deleted" }];
  assert.deepEqual(attentionJobs(jobs, tenants).map((job) => job.id), [1]);
  assert.deepEqual(attentionJobs(jobs, tenants, { includeRemoved: true }).map((job) => job.id), [1, 2]);
});

test("agent health distinguishes a recent check-in, a stale one, and no check-in", () => {
  const now = Date.parse("2026-05-01T00:02:00Z");
  assert.equal(agentHealth({ status: "active", last_seen_at: "2026-05-01T00:00:01Z" }, now), "ok");
  assert.equal(agentHealth({ status: "active", last_seen_at: "2026-05-01T00:00:00Z" }, now), "degraded");
  assert.equal(agentHealth({ status: "active" }, now), "unknown");
  assert.equal(agentHealth({ status: "inactive" }, now), "disabled");
});
