import assert from "node:assert/strict";
import test from "node:test";
import { openMailboxWebmail, submitWebmailLaunch } from "../lib/webmail.mjs";

function fakeWindow() {
  const inputs = [];
  const forms = [];
  const document = {
    body: { appendChild(node) { forms.push(node); } },
    createElement(tag) {
      const node = { tag, children: [], appendChild(child) { this.children.push(child); }, submit() { this.submitted = true; } };
      if (tag === "input") inputs.push(node);
      return node;
    },
  };
  return { document, location: "", closed: false, close() { this.closed = true; }, inputs, forms };
}

test("posts a one-time token instead of putting it in the URL", () => {
  const tab = fakeWindow();
  submitWebmailLaunch({
    sso: true, method: "POST", action: "https://webmail.example.test/hostkit-sso.php", token: "launch-token",
  }, tab);
  assert.equal(tab.forms[0].method, "POST");
  assert.equal(tab.forms[0].action, "https://webmail.example.test/hostkit-sso.php");
  assert.equal(tab.inputs[0].name, "token");
  assert.equal(tab.inputs[0].value, "launch-token");
  assert.equal(tab.forms[0].submitted, true);
  assert.equal(tab.location, "");
});

test("opens the provider login URL when SSO is unavailable", () => {
  const tab = fakeWindow();
  submitWebmailLaunch({ sso: false, method: "GET", action: "https://mail.example.test/SOGo" }, tab);
  assert.equal(tab.location, "https://mail.example.test/SOGo");
  assert.equal(tab.forms.length, 0);
});

test("closes the blank tab when launch fails", async () => {
  const tab = fakeWindow();
  await assert.rejects(() => openMailboxWebmail(7, {
    api: async () => { throw new Error("denied"); },
    openWindow: () => tab,
  }), /denied/);
  assert.equal(tab.closed, true);
});
