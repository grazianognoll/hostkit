"use client";

import { SiteWordPressStaging } from "./site-wordpress-staging";
import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { Identifier, Query } from "./customer-ui";
import { Button } from "./ui/button";
import { Field, Select } from "./ui/field";
import { Alert } from "./ui/feedback";
import { Input } from "./ui/input";
import { useConfirm } from "./ui/dialog";

const phases = ["Checking the webroot", "Creating a database", "Creating a database user",
  "Granting database access", "Applying PHP settings", "Installing WordPress", "Activating the website"];

export function SiteWordPress({ base, live, siteName }) {
  const endpoint = base + "/wordpress";
  const status = useApi(endpoint, { interval: 3000 });
  const install = useMutation(endpoint);
  const resume = useMutation(base + "/wordpress-resume");
  const update = useMutation(endpoint + "/update");
  const claim = useMutation(base + "/wordpress-password");
  const [password, setPassword] = useState("");
  const [checkVersions, setCheckVersions] = useState(false);
  const versions = useApi(checkVersions ? base + "/wordpress-versions" : null);
  const confirm = useConfirm();
  const item = status.data;
  const failed = ["failed", "dead", "canceled"].includes(item?.job_status);
  const canInstall = !item?.staging && (item?.status === "not_installed" || (failed && item.phase === 0));
  const queued = install.data?.job_id && install.data.job_id !== item?.job_id;

  const queuedUpdate = update.data?.job_id && update.data.job_id !== item?.update_job_id;
  const updating = queuedUpdate || ["queued", "running"].includes(item?.update_status);

  async function submitUpdate(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    if (!await confirm({ title: "Update WordPress?",
      body: "HostKit will take a snapshot and briefly interrupt the site. If the update fails, HostKit will restore the website files and database.",
      confirmLabel: "Update WordPress" })) return;
    try {
      await update.mutate({ core: form.get("core"), plugins: form.has("plugins"), themes: form.has("themes"), confirm: true });
      setCheckVersions(false);
      status.refresh();
    } catch {
      // The mutation exposes the error beside the submit button.
    }
  }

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
      {failed && item?.staging && <p>Manage this staging clone from the live site’s WordPress tab.</p>}
      {failed && !item?.staging && item?.phase > 0 && item.job_status === "dead" && <div>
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
            : (versions.data.latest_version || versions.data.available_version) &&
                (versions.data.latest_version || versions.data.available_version) !== versions.data.installed_version
              ? `WordPress ${versions.data.latest_version || versions.data.available_version} is available.`
              : `WordPress ${versions.data.latest_version || versions.data.available_version || versions.data.installed_version} is the latest version.`}</p>}
          {versions.data?.plugin_updates != null && <p role="status">Plugin updates available: {versions.data.plugin_updates}</p>}
          {versions.data?.theme_updates != null && <p role="status">Theme updates available: {versions.data.theme_updates}</p>}
          {versions.data?.extension_check_failed && <p role="status">WordPress.org extension check unavailable.</p>}
        </div>
        <section aria-labelledby="wordpress-update-heading" className="customer-stack">
          <h3 id="wordpress-update-heading">Update WordPress</h3>
          {updating ? <>
            <p role="status">{queuedUpdate ? "WordPress update queued" :
              ["Taking a snapshot", "Applying updates", "Checking the site", "Restoring the snapshot"][item.update_phase]}</p>
            <progress aria-label="WordPress update progress" value={queuedUpdate ? 0 : item.update_phase} max={4} />
          </> : <>
            {item.update_status === "succeeded" && <p role="status">WordPress update completed.</p>}
            {item.update_status === "rolled_back" && <Alert tone="warning">WordPress update rolled back. {item.update_reason}</Alert>}
            {["failed", "rollback_failed"].includes(item.update_status) && <Alert tone="danger">{item.update_reason}</Alert>}
            {item.update_status === "rollback_failed" && <>
              <Button loading={resume.loading} onClick={async () => {
                if (await confirm({ title: "Retry WordPress rollback?",
                  body: "After resolving the host problem, restore the saved website files and database.",
                  confirmLabel: "Retry rollback" })) await resumeInstall();
              }}>Retry WordPress rollback</Button>
              {resume.error && <Alert tone="danger">{resume.error.message}</Alert>}
            </>}
          </>}
          {live && !updating && item.update_status !== "rollback_failed" && <form className="customer-form" onSubmit={submitUpdate}>
            <Field label="Core update"><Select name="core" defaultValue="minor">
              <option value="minor">Minor updates only</option>
              <option value="major">Latest release, including major updates</option>
              <option value="none">Skip core update</option>
            </Select></Field>
            <label><input type="checkbox" name="plugins" /> Update all plugins</label>
            <label><input type="checkbox" name="themes" /> Update all themes</label>
            {update.error && <Alert tone="danger">{update.error.message}</Alert>}
            <Button type="submit" loading={update.loading}>Update WordPress</Button>
          </form>}
        </section>
        <SiteWordPressStaging endpoint={endpoint + "/staging"} siteName={siteName} />
        {item.hostname && <a href={`https://${item.hostname}/wp-admin/`}>Open WordPress administrator</a>}
        {!item.staging && (password ? <div>
          <p>Save this password now. You can retrieve it from HostKit only once.</p>
          <Identifier value={password} label="Copy administrator password" />
        </div> : <div><Button loading={claim.loading} onClick={showPassword}>Show administrator password</Button></div>)}
        {claim.error && <Alert tone="danger">{claim.error.message}</Alert>}
      </>}
    </div>
  </Query>;
}
