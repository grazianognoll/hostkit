import assert from "node:assert/strict";
import test from "node:test";
import config from "../next.config.mjs";

test("the panel disables the Next.js powered-by header and sends clickjacking protections", async () => {
  assert.equal(config.poweredByHeader, false);
  const rules = await config.headers();
  assert.equal(rules.length, 1);
  assert.equal(rules[0].source, "/(.*)");
  const headers = Object.fromEntries(rules[0].headers.map(({ key, value }) => [key, value]));
  assert.equal(headers["X-Frame-Options"], "DENY");
  assert.equal(headers["X-Content-Type-Options"], "nosniff");
  assert.equal(headers["Referrer-Policy"], "strict-origin-when-cross-origin");
  assert.equal(headers["Permissions-Policy"], "camera=(), microphone=(), geolocation=(), payment=()");
  for (const directive of ["frame-ancestors 'none'", "base-uri 'self'", "form-action 'self'", "object-src 'none'"]) {
    assert.match(headers["Content-Security-Policy"], new RegExp(directive.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
  }
  assert.match(headers["Content-Security-Policy"], /script-src 'self' 'unsafe-inline'/);
  assert.match(headers["Content-Security-Policy"], /connect-src /);
});
