import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");

function luminance(hex) {
  const channels = hex.match(/[0-9a-f]{2}/g).map((channel) => parseInt(channel, 16) / 255)
    .map((channel) => channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4);
  return channels[0] * 0.2126 + channels[1] * 0.7152 + channels[2] * 0.0722;
}

test("theme text and control token pairs meet AA contrast", () => {
  const css = read("styles/tokens.css");
  for (const selector of [":root {", ':root[data-theme="dark"] {', ':root:not([data-theme="light"]) {']) {
    const tokens = Object.fromEntries([...css.split(selector)[1].split("}")[0].matchAll(/--([\w-]+): (#\w{6});/g)]
      .map(([, name, color]) => [name, color]));
    function check(foreground, background, threshold) {
      const [low, high] = [luminance(tokens[foreground]), luminance(tokens[background])].sort((a, b) => a - b);
      assert.ok((high + 0.05) / (low + 0.05) >= threshold, `${selector} ${foreground} on ${background}`);
    }
    for (const surface of ["bg", "surface", "surface-2"]) {
      for (const color of ["text", "text-muted", "primary"]) check(color, surface, 4.5);
      for (const color of ["control", "focus"]) check(color, surface, 3);
    }
    check("primary-contrast", "primary", 4.5);
    for (const tone of ["primary", "danger", "info", "success", "warning"]) check(tone + "-text", tone + "-bg", 4.5);
  }
});

test("shared structure exposes keyboard focus and accessible relationships", () => {
  const shell = read("components/layout/app-shell.js");
  const dialog = read("components/ui/dialog.js");
  assert.match(shell, /href="#main">Skip to content/);
  assert.match(shell, /<nav aria-label="Primary"/);
  assert.match(shell, /<main [^>]*id="main"/);
  assert.match(read("components/ui/field.js"), /htmlFor=\{id\}/);
  assert.match(dialog, /showModal\(\)/);
  assert.match(dialog, /onCancel=/);
  assert.match(read("styles/ui.css"), /:focus-visible/);
});
