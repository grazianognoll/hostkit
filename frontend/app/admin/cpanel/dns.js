"use client";

import { useState } from "react";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Alert } from "../../../components/ui/feedback";
import { Select } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";

export function CPanelCutover({ item, endpoint }) {
  const [zone, setZone] = useState("");
  const zones = item.plan?.zones || [];
  if (!zones.length) return null;
  return <AdminSection title="DNS cutover">
    <label>Archived zone
      <Select value={zone} onChange={(event) => setZone(event.target.value)}>
        <option value="">Choose a zone</option>
        {zones.map(({ name }) => <option key={name} value={name}>{name}</option>)}
      </Select>
    </label>
    {zone && <CutoverPreview key={zone} path={`${endpoint}/${item.id}/dns/${encodeURIComponent(zone)}`} />}
  </AdminSection>;
}

function CutoverPreview({ path }) {
  const preview = useApi(path);
  const update = useMutation(path);
  const [action, setAction] = useState(null);
  const [ttl, setTTL] = useState(300);

  async function apply(data) {
    try {
      await update.mutate(data);
      setAction(null);
      preview.refresh();
    } catch {
      preview.refresh();
    }
  }

  return <div className="admin-stack">
    <div><Button variant="secondary" onClick={preview.refresh} loading={preview.refreshing}>Refresh DNS diff</Button></div>
    <Resource resource={preview}>{(data) => {
      const create = data.changes?.create || [];
      const remove = data.changes?.delete || [];
      const conflicts = data.conflicts || [];
      const rollback = ["pending", "published"].includes(data.snapshot_status);
      return <>
        {data.warning && <Alert>{data.warning}</Alert>}
        {data.provider === "manual" && <p>Current records are from the HostKit manual DNS inventory. Publish the reviewed changes with your DNS provider.</p>}
        <Table columns={["Change", "Name", "Type", "Value", "TTL"]} empty="No DNS changes"
          rows={[
            ...create.map((record) => dnsRow("Add", record)),
            ...remove.map((record) => dnsRow("Remove", record)),
            ...conflicts.map((record) => dnsRow("Conflict · leave unchanged", record)),
          ]} />
        <details>
          <summary>Current and target records</summary>
          <Table columns={["Zone view", "Name", "Type", "Value", "TTL"]} empty="No records"
            rows={[...(data.current || []).map((record) => dnsRow("Current", record)), ...(data.target || []).map((record) => dnsRow("Target", record))]} />
        </details>
        {data.provider === "cloudflare" && <>
          <form className="admin-actions" onSubmit={(event) => { event.preventDefault(); apply({ lower_ttl: Number(ttl), revision: data.revision }); }}>
            <label>TTL in seconds <Input type="number" min={60} max={300} required value={ttl} onChange={(event) => setTTL(event.target.value)} /></label>
            <Button type="submit" variant="secondary" loading={update.loading}
              disabled={!data.revision || data.snapshot_status === "pending" || !remove.some((record) => !record.proxied && record.ttl > Number(ttl))}>Lower TTL</Button>
          </form>
          <div className="admin-actions">
            <Button disabled={!data.revision || rollback || conflicts.length > 0 || create.length + remove.length === 0}
              onClick={() => setAction({ name: "publish", revision: data.revision })}>Publish DNS…</Button>
            {rollback && <Button variant="secondary" onClick={() => setAction({ name: "rollback" })}>Roll back DNS…</Button>}
          </div>
        </>}
      </>;
    }}</Resource>
    {update.data?.wait_seconds > 0 && <Alert>Wait {update.data.wait_seconds} seconds for the previous TTL to expire before publishing.</Alert>}
    {update.error && !action && <Alert tone="danger">{update.error.message}</Alert>}
    {action && <Dialog open title={action.name === "publish" ? "Publish DNS cutover" : "Roll back DNS cutover"} onClose={() => setAction(null)}>
      <div className="admin-stack">
        <p>{action.name === "publish" ? "Confirm the final sync is complete and the destination is ready for traffic." : "Restore the HostKit-managed records captured before publish."}</p>
        {update.error && <Alert tone="danger">{update.error.message}</Alert>}
        <div className="admin-actions">
          <Button variant="secondary" onClick={() => setAction(null)}>Cancel</Button>
          <Button loading={update.loading} onClick={() => apply(action.name === "publish"
            ? { confirm_publish_dns: true, revision: action.revision } : { confirm_rollback_dns: true })}>
            {action.name === "publish" ? "Confirm publish" : "Confirm rollback"}
          </Button>
        </div>
      </div>
    </Dialog>}
  </div>;
}

function dnsRow(operation, record) {
  return [`${operation}/${record.id || [record.name, record.type, record.content].join("/")}`, operation, record.name, record.type, record.type === "MX" ? `${record.priority || 0} ${record.content}` : record.content, record.ttl || "—"];
}
