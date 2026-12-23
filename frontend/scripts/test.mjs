import { globSync } from "node:fs";
import { spawnSync } from "node:child_process";

const files = globSync("tests/**/*.test.mjs").sort();
if (files.length === 0) {
  console.error("frontend tests failed: no tests/**/*.test.mjs files found");
  process.exit(1);
}

const result = spawnSync(process.execPath, ["--test", ...files], { stdio: "inherit" });
process.exit(result.status ?? 1);
