"use client";

import { useState } from "react";
import { AppShell } from "../../components/layout/app-shell";
import { CustomerStatus, Identifier, Query, Rows, Section, Updated, useCustomerOperation } from "../../components/customer-ui";
import { Button } from "../../components/ui/button";
import { Disclosure, EmptyState, KeyValue } from "../../components/ui/data";
import { Dialog, useConfirm } from "../../components/ui/dialog";
import { Field, Select } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { Tabs } from "../../components/ui/tabs";
import { Textarea } from "../../components/ui/textarea";
import { useApi } from "../../hooks/use-api";
import { databaseNameError, passwordError } from "../../lib/customer-validation.mjs";
import { formatBytes, formatMiB } from "../../lib/format.mjs";
import { CleanupPanel } from "./cleanup-panel";

const paths = { database: "/api/me/databases", user: "/api/me/database-users", grant: "/api/me/database-grants" };
const engines = { mysql: "MySQL", postgres: "PostgreSQL" };

function State({ resource }) {
  return <><CustomerStatus status={resource.Status} />
    {resource.LastError && <Disclosure summary="Error details">{resource.LastError}</Disclosure>}
    {resource.CredentialsResetRequired && <p>Password reset required</p>}
  </>;
}

export default function DatabasesPage() {
  const dbRequest = useApi(paths.database, { interval: 5000 });
  const userRequest = useApi(paths.user, { interval: 5000 });
  const grantRequest = useApi(paths.grant, { interval: 5000 });
  const [dialog, setDialog] = useState(null);
  const databases = dbRequest.data?.databases || [];
  const users = userRequest.data?.users || [];
  const grants = grantRequest.data?.grants || [];
  const prefix = dbRequest.data?.prefix || userRequest.data?.prefix;
  const remote = userRequest.data?.mysql_remote_enabled;
  const confirm = useConfirm();
  function refresh() { dbRequest.refresh(); userRequest.refresh(); grantRequest.refresh(); }
  const operation = useCustomerOperation(refresh);
  async function mutate(kind, method, id, body, message) {
    return operation.run(paths[kind] + (id ? `?${kind}_id=${id}` : ""), { method, body, message });
  }

  async function remove(kind, resource) {
    const name = resource.DBName || resource.Username;
    const details = {
      database: ["Drop database", "This permanently deletes the database and all of its data. Applications using it will lose access."],
      user: ["Delete user", `Connections using ${name} will no longer be able to sign in. Its database permissions will be removed.`],
      grant: ["Revoke grant", "The selected user will lose this permission on the database. Applications relying on it may stop working."],
    };
    const [label, body] = details[kind];
    if (await confirm({ title: label + "?", body, danger: true, confirmLabel: label, typeToConfirm: kind === "database" ? name : undefined })) {
      await mutate(kind, "DELETE", resource.ID, undefined, { database: "Database dropped", user: "Database user deleted", grant: "Grant revoked" }[kind]);
    }
  }

  function actions(kind, resource) {
    const pending = ["provisioning", "deleting"].includes(resource.Status);
    return <div className="ui-actions">
      {resource.Status === "failed" && <Button size="sm" variant="secondary" onClick={() => setDialog({ kind, resource, action: "retry" })}>Retry</Button>}
      {kind === "user" && resource.Status === "active" && <>
        {resource.Engine === "mysql" && (remote || resource.RemoteCIDRs) &&
          <Button size="sm" variant="secondary" onClick={() => setDialog({ kind, resource, action: "remote" })}>Remote access</Button>}
        {resource.CredentialsResetRequired &&
          <Button size="sm" variant="secondary" onClick={() => setDialog({ kind, resource, action: "reset" })}>Reset password</Button>}
      </>}
      <Button size="sm" variant="danger" loading={operation.busy} disabled={pending} disabledReason="Wait for the current operation to finish."
        onClick={() => remove(kind, resource)}>{{ database: "Drop", user: "Delete", grant: "Revoke" }[kind]}</Button>
    </div>;
  }

  function add(kind, label) {
    const canGrant = databases.some((db) => ["active", "over_quota"].includes(db.Status) && users.some((user) => user.Status === "active" && user.Engine === db.Engine));
    return <Button disabled={kind === "grant" && !canGrant} disabledReason="Create an active database and user with the same engine first."
      onClick={() => setDialog({ kind, action: "create" })}>{label}</Button>;
  }

  return <AppShell title="Databases" subtitle="Create a database and copy the connection details your application needs."
    actions={<Button onClick={() => setDialog({ kind: "bundle", action: "create" })}>Create database</Button>}>
    {operation.feedback}
    <Section title="Databases" description="Each database includes a login and access permissions.">
        <Query request={dbRequest}>{databases.length ? <>
          <Rows label="Databases" columns={["Name", "Engine", "Storage", "Status", "Actions"]} rows={databases.map((db) => [
            db.ID, <Identifier value={db.DBName} />, engines[db.Engine], `${formatBytes(db.UsageBytes)} used of ${formatMiB(db.SizeLimitMB)}`,
            <State resource={db} />, actions("database", db),
          ])} />
          <Updated request={dbRequest} />
          {databases.filter((db) => db.Engine === "postgres" && db.Status === "over_quota").map((db) =>
            <CleanupPanel key={db.ID} database={db} onChange={refresh} />)}
        </> : <EmptyState title="No databases yet" text="Create a database for your application’s tables and records."
          action={<Button onClick={() => setDialog({ kind: "bundle", action: "create" })}>Create database</Button>} />}</Query>
    </Section>
    <Disclosure summary="Advanced">
    <Section title="Connection details" description="Use these addresses from a website running on this host.">
      <KeyValue items={[
        ["MySQL host and port", <Identifier value="mysql:3306" />],
        ["PostgreSQL host and port", <Identifier value="customer-postgres:5432" />],
        ["Account name prefix", <Identifier value={prefix} />],
      ]} />
    </Section>
    <Tabs label="Database resources" tabs={[
      { label: "Users", content: <Section title="Database users" description="Create a login your application can use to connect to a database.">
        <Query request={userRequest}>{users.length ? <>
          <div>{add("user", "Create user")}</div>
          <Rows label="Database users" columns={["Username", "Engine", "Remote access", "Status", "Actions"]} rows={users.map((user) => [
            user.ID, <Identifier value={user.Username} />, engines[user.Engine], user.RemoteCIDRs || "Off", <State resource={user} />, actions("user", user),
          ])} />
          <Updated request={userRequest} />
        </> : <EmptyState title="No database users yet" text="Create a login before granting an application access to a database." action={add("user", "Create user")} />}</Query>
      </Section> },
      { label: "Access permissions", content: <Section title="Access permissions" description="Permissions control what each user can do in a specific database.">
        <Query request={grantRequest}>{grants.length ? <>
          <div>{add("grant", "Add grant")}</div>
          <Rows label="Database grants" columns={["Database", "User", "Permission", "Status", "Actions"]} rows={grants.map((grant) => [
            grant.ID, <Identifier value={databases.find((db) => db.ID === grant.DatabaseID)?.DBName} />,
            <Identifier value={users.find((user) => user.ID === grant.UserID)?.Username} />, grant.Privilege,
            <State resource={grant} />, actions("grant", grant),
          ])} />
          <Updated request={grantRequest} />
        </> : <EmptyState title="No grants yet" text="Give a user permission to access a database that uses the same engine." action={add("grant", "Add grant")} />}</Query>
      </Section> },
    ]} />
    </Disclosure>
    {dialog?.kind === "bundle" ? <BundleForm prefix={prefix} operation={operation} onClose={() => setDialog(null)} refresh={refresh} />
      : dialog && <ResourceForm dialog={dialog} databases={databases} users={users} remote={remote} prefix={prefix}
      operation={operation} mutate={mutate} onClose={() => setDialog(null)} />}
  </AppShell>;
}

function BundleForm({ prefix, operation, onClose, refresh }) {
  const [engine, setEngine] = useState("mysql");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [created, setCreated] = useState(null);
  const nameIssue = databaseNameError(name, engine, "database", prefix);
  const userIssue = databaseNameError(name, engine, "user", prefix);
  const passIssue = password ? passwordError(password, 8, { max: 1024 }) : "";
  const reason = nameIssue || userIssue || passIssue || (!password && "Generate a password.");
  async function save(event) {
    event.preventDefault();
    if (reason) return;
    const db = await operation.run(paths.database, { method: "POST", body: { name, engine, size_limit_mb: 256 }, message: "Database created" });
    if (!db) return;
    const user = await operation.run(paths.user, { method: "POST", body: { name, engine, password, remote_cidrs: [] }, message: "Database login created" });
    if (!user) return;
    refresh();
    setCreated({ name: `${prefix || ""}${name}`, username: `${prefix || ""}${name}`, password, engine });
  }
  if (created) return <Dialog open title="Database ready" onClose={onClose}>
    <div className="customer-stack">
      <p>Copy these connection details now. The password is shown once.</p>
      <KeyValue items={[
        ["Host", created.engine === "postgres" ? "customer-postgres" : "mysql"],
        ["Port", created.engine === "postgres" ? "5432" : "3306"],
        ["Database", <Identifier value={created.name} />],
        ["Username", <Identifier value={created.username} />],
        ["Password", <Identifier value={created.password} />],
      ]} />
      <Button onClick={onClose}>Done</Button>
    </div>
  </Dialog>;
  return <Dialog open title="Create database" onClose={onClose}>
    <form className="customer-form" onSubmit={save}>
      <Field label="Engine"><Select value={engine} onChange={(event) => setEngine(event.target.value)}>
        {Object.entries(engines).map(([value, label]) => <option value={value} key={value}>{label}</option>)}
      </Select></Field>
      <Field label="Name" hint={prefix ? `We add ${prefix} automatically.` : "Use letters, numbers, or underscores."} error={name && (nameIssue || userIssue)} required>
        <Input value={name} onChange={(event) => setName(event.target.value)} />
      </Field>
      <Field label="Password" required error={password && passIssue}>
        <PasswordInput autoComplete="new-password" value={password} onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy={Boolean(password)} />
      </Field>
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(reason)} disabledReason={reason}>Create database</Button>
    </form>
  </Dialog>;
}

function ResourceForm({ dialog: { kind, resource, action }, databases, users, remote, prefix, operation, mutate, onClose }) {
  const [engine, setEngine] = useState("mysql");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [database, setDatabase] = useState("");
  const [user, setUser] = useState("");
  const [sources, setSources] = useState(action === "remote" ? resource.RemoteCIDRs || "" : "");
  const selected = databases.find((db) => String(db.ID) === database);
  const remoteSources = sources.split(/[\s,]+/).filter(Boolean);
  const dbOrUser = action === "create" && kind !== "grant";
  const editingRemote = action === "remote" && remote;
  const showSources = editingRemote || (dbOrUser && kind === "user" && engine === "mysql" && remote);
  const showPassword = kind === "user" && (action !== "remote" || remote);
  const needsPassword = showPassword && (action === "reset" || action === "create" || (editingRemote && remoteSources.length > 0));
  const nameIssue = dbOrUser ? databaseNameError(name, engine, kind, prefix) : "";
  const passIssue = showPassword && (needsPassword || password) ? passwordError(password, 8, { max: 1024 }) : "";
  const reason = nameIssue || passIssue || (action === "create" && kind === "grant" && (!database || !user) ? "Choose a database and user." : "");
  const title = action === "create" ? { database: "Create database", user: "Create database user", grant: "Add grant" }[kind]
    : { reset: "Reset database password", retry: "Retry failed operation", remote: `Remote access for ${resource.Username}` }[action];

  async function save(event) {
    event.preventDefault();
    if (reason) return;
    const values = new FormData(event.currentTarget);
    let body;
    let method = "PATCH";
    let message = "Database operation completed";
    if (action === "create") {
      method = "POST";
      if (kind === "database") body = { name, engine, size_limit_mb: Number(values.get("limit")) };
      if (kind === "user") body = { name, engine, password, remote_cidrs: showSources ? remoteSources : [] };
      if (kind === "grant") body = { database_id: Number(database), user_id: Number(user), privilege: values.get("privilege") };
      message = { database: "Database is ready", user: "Database user is ready", grant: "Database access granted" }[kind];
    } else if (action === "remote") {
      method = "PUT";
      body = { remote_cidrs: editingRemote ? remoteSources : [], password: editingRemote ? password : null };
      message = "Remote access updated";
    } else {
      body = password ? { password } : {};
      if (action === "reset") message = "Database password updated";
    }
    if (await mutate(kind, method, resource?.ID, body, message)) onClose();
  }

  return <Dialog open title={title} onClose={onClose}>
    <form className="customer-form" onSubmit={save}>
      {dbOrUser && <>
        <Field label="Engine"><Select value={engine} onChange={(event) => setEngine(event.target.value)}>
          {Object.entries(engines).map(([value, label]) => <option value={value} key={value}>{label}</option>)}
        </Select></Field>
        <Field label="Name" hint={prefix ? `We add ${prefix} automatically.` : "Use letters, numbers, or underscores."} error={name && nameIssue} required>
          <Input value={name} onChange={(event) => setName(event.target.value)} />
        </Field>
        {kind === "database" && <Field label="Size limit (MiB)" required><Input name="limit" type="number" min="1" max="1000000" defaultValue="256" /></Field>}
      </>}
      {action === "create" && kind === "grant" && <>
        <Field label="Database" required><Select value={database} onChange={(event) => { setDatabase(event.target.value); setUser(""); }}>
          <option value="">Select a database</option>
          {databases.filter((db) => ["active", "over_quota"].includes(db.Status)).map((db) => <option key={db.ID} value={db.ID}>{db.DBName}</option>)}
        </Select></Field>
        <Field label="User" hint="Choose a user with the same engine as the database." required>
          <Select value={user} onChange={(event) => setUser(event.target.value)}><option value="">Select a user</option>
            {users.filter((item) => item.Status === "active" && item.Engine === selected?.Engine).map((item) => <option key={item.ID} value={item.ID}>{item.Username}</option>)}
          </Select>
        </Field>
        <Field label="Permission"><Select name="privilege">
          {Object.entries({ ALL: "All permissions", SELECT: "Read", INSERT: "Insert", UPDATE: "Update", DELETE: "Delete" })
            .map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </Select></Field>
      </>}
      {showSources && <Field label="Allowed IPv4 addresses or ranges" hint="Separate entries with commas or spaces. Leave blank to allow connections from this host only.">
        <Textarea value={sources} onChange={(event) => setSources(event.target.value)} />
      </Field>}
      {action === "remote" && !remote && <p>Your host has disabled remote access. You can clear the existing list of allowed addresses.</p>}
      {showPassword && <Field label={editingRemote ? "Remote password" : "Password"} required={needsPassword} error={password && passIssue}
        hint={action === "retry" ? "Enter a password if retrying user creation or enabling remote access." : "Use at least eight characters."}>
        <PasswordInput autoComplete="new-password" value={password} onChange={(event) => setPassword(event.target.value)}
          onGenerate={setPassword} copy={Boolean(password)} />
      </Field>}
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(reason)} disabledReason={reason}>
        {action === "remote" ? remote ? "Save remote access" : "Remove remote access" : action === "reset" ? "Save password" : action === "retry" ? "Retry" : title}
      </Button>
    </form>
  </Dialog>;
}
