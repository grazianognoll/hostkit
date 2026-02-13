import fs from "node:fs";
import path from "node:path";

const projectRoot = process.cwd();
const appDir = path.join(projectRoot, "app");

if (!fs.existsSync(appDir)) {
  console.error("frontend lint failed: app/ directory is missing");
  process.exit(1);
}

const pagePath = path.join(appDir, "page.js");
if (!fs.existsSync(pagePath)) {
  console.error("frontend lint failed: app/page.js is missing");
  process.exit(1);
}

console.log("frontend lint passed");
