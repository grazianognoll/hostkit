import assert from "node:assert/strict";
import test from "node:test";
import config from "../next.config.mjs";

test("the panel proxies API v1, deploy hooks, MCP, and the public agent guide to the same upstream", async () => {
  const previous = process.env.HOSTKIT_API_UPSTREAM;
  try {
    process.env.HOSTKIT_API_UPSTREAM = "http://hostkit-api.example";
    assert.deepEqual(await config.rewrites(), [
      { source: "/api/:path*", destination: "http://hostkit-api.example/api/:path*" },
      { source: "/hooks/deploy/:token", destination: "http://hostkit-api.example/hooks/deploy/:token" },
      { source: "/llms.txt", destination: "http://hostkit-api.example/llms.txt" },
      { source: "/mcp", destination: "http://hostkit-api.example/mcp" },
    ]);
    delete process.env.HOSTKIT_API_UPSTREAM;
    assert.deepEqual(await config.rewrites(), []);
  } finally {
    if (previous === undefined) {
      delete process.env.HOSTKIT_API_UPSTREAM;
    } else {
      process.env.HOSTKIT_API_UPSTREAM = previous;
    }
  }
});
