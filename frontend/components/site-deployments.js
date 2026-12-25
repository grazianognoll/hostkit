"use client";

import { useEffect, useState } from "react";
import { useApi } from "../hooks/use-api";
import { apiURL } from "../lib/api";
import { formatDate } from "../lib/format.mjs";
import { CustomerStatus, Identifier, Query, Rows, Section, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { Disclosure, KeyValue } from "./ui/data";
import { useConfirm } from "./ui/dialog";
import { Alert } from "./ui/feedback";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { PasswordInput } from "./ui/password-input";

export function SiteDeployments({ base }) {
  const deployments = useApi(base + "/deployments", { interval: 3000 });
  const releases = useApi(base + "/releases", { interval: 5000 });
  const credential = useApi(base + "/deploy-credential");
  const webhook = useApi(base + "/deploy-webhook");
  const [repository, setRepository] = useState("");
  const [ref, setRef] = useState("main");
  const [build, setBuild] = useState("");
  const [selected, setSelected] = useState(null);
  const confirm = useConfirm();
  const operation = useCustomerOperation(() => {
    deployments.refresh();
    releases.refresh();
  });
  return <div className="customer-stack">
    <section aria-label="Deploy from Git" className="customer-stack">
      {operation.feedback}
      <form className="customer-form" onSubmit={(event) => {
        event.preventDefault();
        void operation.run(base + "/deployments", {
          body: { source: { type: "git", url: repository, ref }, ...(build && { build_preset: build }) },
          message: "Release activated",
          onQueued: ({ id }) => setSelected(id),
        });
      }}>
        <Field label="Repository URL" required><Input value={repository} onChange={(event) => setRepository(event.target.value)} required maxLength={512} placeholder="https://git.example.com/team/site.git" /></Field>
        <Field label="Branch, tag, or commit" required><Input value={ref} onChange={(event) => setRef(event.target.value)} required maxLength={255} /></Field>
        <Field label="Build preset"><Select value={build} onChange={(event) => setBuild(event.target.value)}>
          <option value="">Use site settings</option><option value="none">No build</option>
          <option value="npm">npm</option><option value="composer">Composer</option>
        </Select></Field>
        <Button type="submit" loading={operation.busy}>Deploy from Git</Button>
      </form>
    </section>

    <Section title="Deployment history">
      <Query request={deployments}>{deployments.data?.items?.length ?
        <Rows label="Deployments" columns={["Release", "Operation", "Status", "Created", "Logs"]} rows={deployments.data.items.map((item) => [
          item.id, item.release_number, item.operation === "rollback" ? "Rollback" : "Deploy",
          <CustomerStatus status={item.status} />, formatDate(item.created_at),
          <Button variant="secondary" size="sm" onClick={() => setSelected(item.id)}>View logs<span className="sr-only"> for deployment {item.id}</span></Button>,
        ])} /> : <p>No deployments yet.</p>}</Query>
      {selected != null && <DeploymentLogs key={selected} path={base + "/deployments/" + selected + "/logs"} />}
    </Section>

    <Section title="Releases">
      <Query request={releases}>{releases.data?.items?.length ?
        <Rows label="Releases" columns={["Release", "Source", "Status", "Actions"]} rows={releases.data.items.map((item) => [
          item.number, item.number, item.source === "git" ? item.git_ref : item.source, <CustomerStatus status={item.status} />,
          !item.pruned && ["superseded", "rolled_back"].includes(item.status) ?
            <Button variant="secondary" size="sm" loading={operation.busy} onClick={async () => {
              if (await confirm({ title: "Roll back release?", body: `Activate release ${item.number}. The site may restart.`, confirmLabel: "Activate release" })) {
                await operation.run(base + "/rollback", { body: { release: item.number }, message: "Release activated", onQueued: ({ id }) => setSelected(id) });
              }
            }}>Roll back<span className="sr-only"> to release {item.number}</span></Button> : "—",
        ])} /> : <p>No releases yet.</p>}</Query>
    </Section>
    <Disclosure summary="Advanced">
      <Section title="Deploy credential">
        <Query request={credential}><DeployCredential path={base + "/deploy-credential"} data={credential.data} refresh={credential.refresh} repository={repository} /></Query>
      </Section>
      <Section title="Deploy webhook">
        <Query request={webhook}><DeployWebhook path={base + "/deploy-webhook"}
          data={webhook.data} refresh={webhook.refresh} repository={repository} branch={ref} /></Query>
      </Section>
    </Disclosure>
  </div>;
}

function DeploymentLogs({ path }) {
  const [done, setDone] = useState(false);
  const request = useApi(path, { interval: done ? 0 : 2000 });
  useEffect(() => {
    if (request.data?.done) setDone(true);
  }, [request.data?.done]);
  return <section aria-label="Deployment logs" className="customer-stack">
    <h3>Deployment logs</h3>
    <Query request={request}>
      <ol>{request.data?.entries?.map(({ phase, at, message }, index) => <li key={index}>
        <time dateTime={at}>{formatDate(at)}</time> {message || phase}
      </li>)}</ol>
    </Query>
  </section>;
}

function DeployCredential({ path, data, refresh, repository }) {
  const [kind, setKind] = useState("ssh");
  const [url, setURL] = useState(null);
  const [token, setToken] = useState("");
  const operation = useCustomerOperation(refresh);
  const confirm = useConfirm();
  return <div className="customer-stack">
    {operation.feedback}
    {data?.public_key && <KeyValue items={[["Deploy key", <Identifier value={data.public_key} label="Copy deploy key" />]]} />}
    {data?.configured && <p>Credential configured for <code>{data.url}</code>.</p>}
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (data?.configured && !await confirm({ title: "Replace deploy credential?", body: "Future deployments will use the new credential.", confirmLabel: "Replace credential" })) return;
      if (await operation.run(path, { method: "PUT", body: { kind, url: url ?? (repository || data?.url || ""), ...(kind === "https" && { token }) } })) setToken("");
    }}>
      <Field label="Credential repository URL" required><Input value={url ?? (repository || data?.url || "")} onChange={(event) => setURL(event.target.value)} required /></Field>
      <Field label="Credential type"><Select value={kind} onChange={(event) => { setKind(event.target.value); setToken(""); }}>
        <option value="ssh">SSH deploy key</option><option value="https">HTTPS token</option>
      </Select></Field>
      {kind === "https" && <Field label="Repository token" required><PasswordInput value={token} onChange={(event) => setToken(event.target.value)} autoComplete="off" required /></Field>}
      <Button type="submit" loading={operation.busy}>{kind === "ssh" ? "Generate deploy key" : "Save token"}</Button>
    </form>
    {data?.configured && <div><Button variant="secondary" loading={operation.busy} onClick={async () => {
      if (await confirm({ title: "Remove deploy credential?", body: "Deployments will no longer have access through this credential.", confirmLabel: "Remove credential" })) {
        await operation.run(path, { method: "DELETE" });
      }
    }}>Remove credential</Button></div>}
  </div>;
}

function DeployWebhook({ path, data, refresh, repository, branch }) {
  const [url, setURL] = useState(null);
  const [hookBranch, setHookBranch] = useState(null);
  const [provider, setProvider] = useState(data?.provider || "github");
  const [issued, setIssued] = useState(null);
  const operation = useCustomerOperation(refresh);
  const confirm = useConfirm();
  const hookPath = issued?.path || data?.path;
  return <div className="customer-stack">
    {operation.feedback}
    {hookPath && <KeyValue items={[
      ["Webhook URL", <Identifier value={apiURL(hookPath)} label="Copy webhook URL" />],
      ...(issued?.secret ? [["Webhook secret", <Identifier value={issued.secret} label="Copy webhook secret" />]] : []),
    ]} />}
    {issued?.secret && <Alert tone="info">Save this secret now. It is shown once. <Button size="sm" variant="secondary" onClick={() => setIssued(null)}>Hide secret</Button></Alert>}
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (data?.enabled && !await confirm({ title: "Rotate webhook?", body: "Update the provider with the new URL and secret.", confirmLabel: "Rotate webhook" })) return;
      const result = await operation.run(path, { method: "PUT", body: {
        url: url ?? (data?.url || repository), branch: hookBranch ?? (data?.branch || branch), provider,
      } });
      if (result?.secret) setIssued(result);
    }}>
      <Field label="Webhook repository URL" required><Input value={url ?? (data?.url || repository)} onChange={(event) => setURL(event.target.value)} required /></Field>
      <Field label="Webhook branch" required><Input value={hookBranch ?? (data?.branch || branch)} onChange={(event) => setHookBranch(event.target.value)} required /></Field>
      <Field label="Provider"><Select value={provider} onChange={(event) => setProvider(event.target.value)}>
        <option value="github">GitHub</option><option value="gitlab">GitLab</option>
      </Select></Field>
      <Button type="submit" loading={operation.busy}>{data?.enabled ? "Rotate webhook" : "Enable webhook"}</Button>
    </form>
    {data?.enabled && <div><Button variant="secondary" loading={operation.busy} onClick={async () => {
      if (await confirm({ title: "Disable deploy webhook?", body: "Push events will stop triggering deployments.", confirmLabel: "Disable webhook" })) {
        if (await operation.run(path, { method: "DELETE" })) setIssued(null);
      }
    }}>Disable webhook</Button></div>}
  </div>;
}
