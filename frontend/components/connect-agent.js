"use client";

import { useSyncExternalStore } from "react";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";
import { Field } from "./ui/field";
import { CopyButton } from "./ui/password-input";
import { Textarea } from "./ui/textarea";

const subscribe = () => () => {};
const browserOrigin = () => window.location.origin;
const serverOrigin = () => "";

function ConfigSnippet({ label, value }) {
  return <div className="api-key-form">
    <Field label={label}><Textarea value={value} readOnly rows={4} spellCheck={false} /></Field>
    <div className="ui-actions"><CopyButton value={value} label={`Copy ${label} config`} /></div>
  </div>;
}

export function ConnectAgent() {
  const origin = useSyncExternalStore(subscribe, browserOrigin, serverOrigin);
  const endpoint = `${origin}/mcp`;
  const json = origin ? JSON.stringify({
    mcpServers: {
      hostkit: {
        url: endpoint,
        headers: { Authorization: "Bearer YOUR_HOSTKIT_API_KEY" },
      },
    },
  }, null, 2) : "";
  const toml = origin ? `[mcp_servers.hostkit]
url = "${endpoint}"
bearer_token_env_var = "HOSTKIT_API_KEY"` : "";

  return <Card>
    <CardHeader>
      <CardTitle>Connect an agent</CardTitle>
      <CardDescription>Create a scoped key for your agent. Supply the key through its credential settings and keep it out of prompts.</CardDescription>
    </CardHeader>
    <CardContent className="api-key-form">
      <ConfigSnippet label="Cursor" value={json} />
      <ConfigSnippet label="Codex" value={toml} />
      <a href="https://github.com/grazianognoll/hostkit/blob/main/docs/AGENTS.md">Claude and other agent setup</a>
    </CardContent>
  </Card>;
}
