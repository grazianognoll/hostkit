import test from "node:test";
import assert from "node:assert/strict";
import { databaseNameError, forwardingError, hostnameError, mailboxNameError, passwordError, siteNameError, sshKeyError } from "../lib/customer-validation.mjs";

test("validates DNS labels and site names", () => {
  assert.equal(hostnameError("shop.Example.com"), "");
  assert.ok(hostnameError(" shop.Example.com "));
  assert.ok(hostnameError(Array(4).fill("a".repeat(60)).join("."), { verification: true }));
  assert.ok(hostnameError("shop-.example.com"));
  assert.ok(hostnameError("localhost"));
  assert.equal(siteNameError("A shop name"), "");
  assert.ok(siteNameError("path/name"));
  assert.ok(siteNameError("é".repeat(65)));
});

test("validates mailbox names and forwarding address lists", () => {
  assert.equal(mailboxNameError("support.eu+sales"), "");
  assert.ok(mailboxNameError("support..eu"));
  assert.equal(forwardingError("@example.com", true), "");
  assert.ok(forwardingError("@example.com"));
  assert.equal(forwardingError("one@example.com, two@example.net"), "");
  assert.ok(forwardingError("one@example.com,"));
});

test("validates passwords and supported SSH public key formats", () => {
  assert.equal(passwordError("a secure passphrase", 12), "");
  assert.ok(passwordError("abcdefghijk\n", 12, { singleLine: true }));
  assert.ok(passwordError("é".repeat(37), 8, { max: 72 }));
  assert.equal(sshKeyError("ssh-ed25519 AAAABBBB comment"), "");
  assert.ok(sshKeyError("-----BEGIN PRIVATE KEY-----"));
});

test("counts the account prefix toward engine-specific name limits", () => {
  const prefix = "tb47d22f425e98374_";
  assert.equal(databaseNameError(" My_User ", "mysql", "user", prefix), "");
  assert.ok(databaseNameError("x".repeat(16), "mysql", "user", prefix));
  assert.equal(databaseNameError("x".repeat(16), "postgres", "user", prefix), "");
  assert.ok(databaseNameError("my-app", "mysql", "database", prefix));
});
