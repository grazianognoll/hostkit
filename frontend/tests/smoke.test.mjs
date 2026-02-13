import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";

test("frontend scaffold includes app/page.js", () => {
  assert.equal(fs.existsSync(new URL("../app/page.js", import.meta.url)), true);
});
