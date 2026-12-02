"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Query, Rows, Section } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { EmptyState } from "../../../components/ui/data";
import { StatusPill } from "../../../components/ui/feedback";
import { useApi } from "../../../hooks/use-api";
import { activityLabel } from "../../../lib/customer-activity.mjs";
import { formatDate } from "../../../lib/format.mjs";

export default function AuditLogPage() {
  const request = useApi("/api/me/audit-logs?limit=200");
  const [limit, setLimit] = useState(25);
  const logs = request.data?.audit_logs || [];
  return <AppShell title="Activity" subtitle="Review recent actions on your account."
    actions={<Button variant="secondary" loading={request.refreshing} onClick={request.refresh}>Refresh activity</Button>}>
    <Section title="Recent activity">
      <Query request={request}>{logs.length ? <>
        <Rows label="Recent activity" columns={["Time", "Action", "Target", "Credential", "Result"]}
          rows={logs.slice(0, limit).map((entry) => {
            const time = entry.CreatedAt || entry.created_at;
            const target = (entry.Target || entry.target || "").split("?")[0];
            return [entry.ID || entry.id, <time dateTime={time} title={formatDate(time) + " (local time)"}>{formatDate(time, { relative: true })}</time>,
              activityLabel(entry.Action || entry.action, target), target || "—", entry.via_api_key ? <code>hk_live_{entry.via_api_key.prefix}…</code> : "—", <StatusPill status={entry.Result || entry.result} />];
          })} />
        <p role="status" className="ui-hint">Showing {Math.min(limit, logs.length)} of {logs.length} recent entries</p>
        {logs.length > limit && <div><Button variant="secondary" onClick={() => setLimit(limit + 25)}>Load more</Button></div>}
      </> : <EmptyState title="No activity yet" text="Recent actions will appear here as you use HostKit."
        action={<Button onClick={request.refresh}>Refresh activity</Button>} />}</Query>
    </Section>
  </AppShell>;
}
