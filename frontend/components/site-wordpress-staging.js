"use client";

import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { Identifier, Query } from "./customer-ui";
import { Button } from "./ui/button";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { Alert } from "./ui/feedback";
import { useConfirm } from "./ui/dialog";

const phases = {
  create: ["Deploying the PHP runtime", "Creating the database", "Creating the database user",
    "Granting database access", "Copying WordPress", "Checking the clone", "Publishing the route"],
  push: ["Snapshotting live WordPress", "Copying staging to live", "Checking live WordPress", "Restoring live WordPress"],
  delete: ["Removing the staging site", "Dropping the staging database", "Removing the staging database user"],
};

export function SiteWordPressStaging({ endpoint, siteName }) {
  const status = useApi(endpoint, { interval: 3000 });
  const create = useMutation(endpoint);
  const push = useMutation(endpoint + "/push");
  const remove = useMutation(endpoint + "/delete");
  const resume = useMutation(endpoint + "/resume");
  const claim = useMutation(endpoint + "/password");
  const confirm = useConfirm();
  const [password, setPassword] = useState("");
  const [queued, setQueued] = useState(null);
  const item = status.data;
  const busy = [create, push, remove, resume].some((request) => request.loading) ||
    ["pending", "running"].includes(item?.job_status) ||
    Boolean(queued && queued !== item?.job_id);
  const rollbackPending = item?.operation === "push" && item.phase >= 1 && item.phase <= 3;
  const stageView = item?.staging_site_id && endpoint.endsWith(`/${item.staging_site_id}/wordpress/staging`);

  async function submit(mutation, body) {
    try {
      const result = await mutation.mutate({ ...body, confirm: true });
      if (mutation === claim) setPassword(result.password);
      else if (mutation === remove) { setPassword(""); setQueued(null); }
      else if (mutation !== resume) setQueued(result.job_id);
      status.refresh();
    } catch {
      // The mutation exposes its error below the controls.
    }
  }

  async function createClone(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    if (await confirm({ title: "Create a staging clone?",
      body: "HostKit will copy the live site and database to the staging hostname.",
      confirmLabel: "Create clone" })) {
      await submit(create, { hostname: form.get("hostname"), basic_auth: form.has("basic_auth") });
    }
  }

  async function pushClone(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    if (await confirm({ title: "Push staging to live?", typeToConfirm: siteName, danger: true,
      body: "The selected live files or database will be replaced after HostKit takes a snapshot.",
      confirmLabel: "Push to live" })) {
      await submit(push, { name: siteName, scope: form.get("scope") });
    }
  }

  return <section aria-labelledby="wordpress-staging-heading" className="customer-stack">
    <h3 id="wordpress-staging-heading">WordPress staging</h3>
    <Query request={status}>
      {stageView ? <p>Manage this staging clone from the live site’s WordPress tab.</p> : <>
        {busy && <>
          <p role="status">{phases[item?.operation]?.[item?.phase] || "Staging operation queued"}</p>
          <progress aria-label="WordPress staging progress" value={item?.phase || 0}
            max={phases[item?.operation]?.length || 7} />
        </>}
        {!busy && item?.hostname && <p>Staging hostname: {item.ready
          ? <a href={`https://${item.hostname}/`}>{item.hostname}</a> : item.hostname}</p>}
        {!busy && item?.job_status === "succeeded" && item.operation === "push" &&
          <p role="status">Staging pushed to live.</p>}
        {!busy && item?.reason && <Alert tone="danger">{item.reason}</Alert>}
        {!busy && !item?.staging_site_id && <form onSubmit={createClone} className="customer-form">
          <Field label="Staging hostname" hint="Use a subdomain of a verified domain in this account." required>
            <Input name="hostname" maxLength={253} placeholder="staging.example.com" />
          </Field>
          <label><input type="checkbox" name="basic_auth" defaultChecked /> Require an HTTP password</label>
          <Button type="submit">Create staging</Button>
        </form>}
        {!busy && item?.ready && item.operation !== "delete" && !rollbackPending &&
          (item.operation !== "create" || item.job_status === "succeeded") && <form onSubmit={pushClone} className="customer-form">
          <Field label="Push scope"><Select name="scope" defaultValue="both">
            <option value="both">Files and database</option>
            <option value="files">Files</option>
            <option value="database">Database</option>
          </Select></Field>
          <Button type="submit">Push staging to live</Button>
        </form>}
        {!busy && item?.job_status === "dead" &&
          <Button onClick={async () => {
            if (await confirm({ title: "Resume staging operation?", confirmLabel: "Resume operation" })) await submit(resume);
          }}>Resume staging operation</Button>}
        {!busy && item?.staging_site_id && !rollbackPending &&
          <Button onClick={async () => {
            if (await confirm({ title: "Delete staging?", danger: true, confirmLabel: "Delete staging",
              body: "The staging site, files and database will be permanently removed." })) await submit(remove);
          }}>Delete staging</Button>}
        {item?.ready && item?.basic_auth && <div>
          {password ? <>
            <p>Username: staging. Save the password now. HostKit shows it once.</p>
            <Identifier value={password} label="Copy staging HTTP password" />
          </> : <Button loading={claim.loading} onClick={() => submit(claim)}>Show staging HTTP password</Button>}
        </div>}
        {[create, push, remove, resume, claim].filter((request) => request.error).map((request, i) =>
          <Alert key={i} tone="danger">{request.error.message}</Alert>)}
      </>}
    </Query>
  </section>;
}
