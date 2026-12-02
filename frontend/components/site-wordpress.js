"use client";

import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { Identifier, Query } from "./customer-ui";
import { Button } from "./ui/button";
import { Field } from "./ui/field";
import { Alert } from "./ui/feedback";
import { Input } from "./ui/input";
import { useConfirm } from "./ui/dialog";

const phases = ["Checking the webroot", "Creating a database", "Creating a database user",
  "Granting database access", "Applying PHP settings", "Installing WordPress", "Activating the website"];

export function SiteWordPress({ base, live }) {
  const endpoint = base + "/wordpress";
  const status = useApi(endpoint, { interval: 3000 });
  const install = useMutation(endpoint);
  const resume = useMutation(base + "/wordpress-resume");
  const claim = useMutation(base + "/wordpress-password");
  const [password, setPassword] = useState("");
  const [checkVersions, setCheckVersions] = useState(false);
  const versions = useApi(checkVersions ? base + "/wordpress-versions" : null);
  const confirm = useConfirm();
  const item = status.data;
  const failed = ["failed", "dead", "canceled"].includes(item?.job_status);
  const canInstall = item?.status === "not_installed" || (failed && item.phase === 0);
  const queued = install.data?.job_id && install.data.job_id !== item?.job_id;

  async function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const overwrite = form.has("confirm_overwrite");
    if (overwrite && !await confirm({ title: "Replace existing website files?",
      body: "WordPress will replace the content in release 0.", confirmLabel: "Replace and install", danger: true })) return;
    try {
      await install.mutate({ title: form.get("title"), admin_user: form.get("admin_user"),
        admin_email: form.get("admin_email"), locale: form.get("locale"), confirm_overwrite: overwrite });
      status.refresh();
    } catch {
      // The mutation exposes the error beside the submit button.
    }
  }

  async function resumeInstall() {
    try {
      await resume.mutate({});
      status.refresh();
    } catch {
      // The mutation exposes the error beside the resume button.
    }
  }

  async function showPassword() {
    try {
      const result = await claim.mutate({});
      setPassword(result.password);
    } catch {
      // The mutation exposes the error beside the password button.
    }
  }

  return <Query request={status}>
    <div className="customer-stack">
      {failed && item.status !== "installed" && !queued &&
        <Alert tone="danger">{item.error || "WordPress installation failed."}</Alert>}
      {(queued || (item?.status === "installing" && !failed)) && <>
        <p role="status">{queued ? "WordPress installation queued" : phases[item.phase] || "Installing WordPress"}</p>
        <progress aria-label="WordPress installation progress" value={queued ? 0 : item.phase} max={7} />
      </>}
      {canInstall && !queued && (live ? <form className="customer-form" onSubmit={submit}>
        <Field label="Site title" required><Input name="title" maxLength={240} /></Field>
        <Field label="Administrator username" required><Input name="admin_user" maxLength={60} autoComplete="username" /></Field>
        <Field label="Administrator email" required><Input name="admin_email" type="email" maxLength={100} /></Field>
        <Field label="Locale" hint="Optional. For example, en_US or fr_FR."><Input name="locale" maxLength={22} /></Field>
        <label><input type="checkbox" name="confirm_overwrite" /> Replace a non-empty webroot</label>
        {install.error && <Alert tone="danger">{install.error.message}</Alert>}
        <Button type="submit" loading={install.loading}>Install WordPress</Button>
      </form> : <p>Publish this PHP site with a verified domain before installing WordPress.</p>)}
      {failed && item?.phase > 0 && item.job_status === "dead" && <div>
        <Button loading={resume.loading} onClick={resumeInstall}>Resume WordPress installation</Button>
        {resume.error && <Alert tone="danger">{resume.error.message}</Alert>}
      </div>}
      {item?.status === "installed" && <>
        <p role="status">WordPress {versions.data?.installed_version || item.version} is installed. Administrator username: <strong>{item.admin_user}</strong></p>
        <div>
          <Button loading={versions.loading || versions.refreshing}
            onClick={() => checkVersions ? versions.refresh() : setCheckVersions(true)}>Check for updates</Button>
          {versions.error && <Alert tone="danger">{versions.error.message}</Alert>}
          {versions.data && <p role="status">{versions.data.check_failed
            ? "WordPress.org version check unavailable."
            : versions.data.available_version
              ? `WordPress ${versions.data.available_version} is available.`
              : "WordPress.org reports no core update."}</p>}
          {versions.data?.plugin_updates != null && <p role="status">Plugin updates available: {versions.data.plugin_updates}</p>}
          {versions.data?.theme_updates != null && <p role="status">Theme updates available: {versions.data.theme_updates}</p>}
          {versions.data?.extension_check_failed && <p role="status">WordPress.org extension check unavailable.</p>}
        </div>
        {item.hostname && <a href={`https://${item.hostname}/wp-admin/`}>Open WordPress administrator</a>}
        {password ? <div>
          <p>Save this password now. You can retrieve it from HostKit only once.</p>
          <Identifier value={password} label="Copy administrator password" />
        </div> : <div><Button loading={claim.loading} onClick={showPassword}>Show administrator password</Button></div>}
        {claim.error && <Alert tone="danger">{claim.error.message}</Alert>}
      </>}
    </div>
  </Query>;
}
