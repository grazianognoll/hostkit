"use client";

import { useEffect, useRef, useState } from "react";
import { formatDate } from "../lib/format.mjs";
import { useApi, useMutation } from "../hooks/use-api";
import { Button } from "./ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "./ui/card";
import { EmptyState, Disclosure, Table } from "./ui/data";
import { Alert, Skeleton, StatusPill, useToast } from "./ui/feedback";
import { Spinner } from "./ui/icons";
import { CopyButton } from "./ui/password-input";
import "../styles/customer.css";

export function Section({ title, description, children, id }) {
  return <Card id={id} className="customer-section">
    <CardHeader><CardTitle>{title}</CardTitle>{description && <CardDescription>{description}</CardDescription>}</CardHeader>
    <CardContent>{children}</CardContent>
  </Card>;
}

export function Query({ request, children, mail = false, errorMessage }) {
  if (request.loading) return <Skeleton />;
  if (mail && request.error?.status === 403) return <EmptyState title="Mail isn’t included in your plan"
    text="Contact your hosting provider to ask about enabling mail for your account."
    action={<a className="ui-button ui-button--primary" href="/billing">View your plan</a>} />;
  return <>{request.error && <Alert tone="danger">{errorMessage || request.error.message} <Button size="sm" variant="secondary"
    onClick={request.refresh}>Retry</Button></Alert>}{request.data !== undefined && children}</>;
}

export function Rows({ columns, rows, label }) {
  return <Table label={label} stackOnMobile>
    <thead><tr>{columns.map((column) => <th scope="col" key={column}>{column}</th>)}</tr></thead>
    <tbody>{rows.map(([key, ...cells]) => <tr key={key}>{cells.map((cell, index) =>
      <td key={columns[index]} data-label={columns[index]}><div>{cell}</div></td>)}</tr>)}</tbody>
  </Table>;
}

export function Identifier({ value, label }) {
  return value ? <span className="customer-identifier"><code title={String(value)}>{value}</code><CopyButton value={String(value)} label={label} /></span> : "—";
}

export function Updated({ request }) {
  const [now, setNow] = useState(0);
  useEffect(() => {
    function tick() { if (!document.hidden) setNow(Date.now()); }
    const timer = setInterval(tick, 15000);
    document.addEventListener("visibilitychange", tick);
    return () => { clearInterval(timer); document.removeEventListener("visibilitychange", tick); };
  }, []);
  if (!request.updatedAt || request.error) return null;
  const label = now - request.updatedAt < 60000 ? "just now" : formatDate(request.updatedAt, { relative: true, now });
  return <p className="ui-hint" role="status">Updated <time dateTime={new Date(request.updatedAt).toISOString()}>{label}</time></p>;
}

export function CustomerStatus({ status }) {
  return status === "provisioning" ? <span className="ui-badge tone-info"><Spinner /> Setting up…</span>
    : <StatusPill status={status} />;
}

export function useCustomerOperation(onChange, scope = "me") {
  const [jobs, setJobs] = useState([]);
  const [error, setError] = useState("");
  const notify = useToast();
  const pending = useRef(null);
  const [action, setAction] = useState(null);
  // Bind the selected endpoint before starting the shared mutation.
  const mutation = useMutation(action?.path);
  const mutateRef = useRef(mutation.mutate);
  mutateRef.current = mutation.mutate;
  useEffect(() => {
    if (!action || action.started) return;
    action.started = true;
    mutateRef.current(action.body, { method: action.method, headers: action.headers }).then(action.resolve, action.reject);
  }, [action]);
  async function run(path, { method = "POST", body, message = "Changes saved", headers, onFailure, onQueued, onFinished } = {}) {
    if (pending.current) return;
    setError("");
    try {
      const result = new Promise((resolve, reject) => setAction({ path, method, body, headers, resolve, reject }));
      pending.current = result;
      const payload = await result;
      const jobID = payload?.job_id;
      if (jobID) {
        onQueued?.(payload);
        setJobs((current) => [...current.filter(({ id }) => id !== jobID), { id: jobID, message, onFailure, onFinished }]);
      } else notify(message);
      onChange?.();
      return payload ?? true;
    } catch (failure) {
      setError(failure.message);
      onFailure?.();
    } finally {
      pending.current = null;
      setAction(null);
    }
  }
  const errorFeedback = error && <Alert tone="danger">{error}</Alert>;
  return { run, busy: Boolean(action) || mutation.loading, errorFeedback, feedback: <>
    {errorFeedback}
    {jobs.map(({ id, message, onFailure, onFinished }) => <OperationStatus key={id} id={id} scope={scope} message={message} onChange={onChange} onFailure={onFailure} onFinished={onFinished} />)}
  </> };
}

function OperationStatus({ id, scope, message, onChange, onFailure, onFinished }) {
  const [complete, setComplete] = useState(false);
  const notify = useToast();
  const request = useApi(`/api/${scope}/jobs/${id}`, { interval: complete ? 0 : 2500 });
  const status = request.data?.Status || request.data?.status;
  const failure = request.data?.Error || request.data?.error;
  useEffect(() => {
    if (complete || !["succeeded", "failed", "dead", "canceled"].includes(status)) return;
    setComplete(true);
    if (status === "succeeded") notify(message);
    if (status === "failed" || status === "dead") onFailure?.();
    onFinished?.(status);
    onChange?.();
  }, [status, complete, message, notify, onChange, onFailure, onFinished]);
  if (status === "succeeded") return null;
  return <div className="customer-operation">
    <div role="status"><CustomerStatus status={status === "dead" ? "failed" : status || "queued"} /></div>
    {failure && <Disclosure summary="Why this operation failed">{failure}</Disclosure>}
    {request.error && <Query request={request} />}
  </div>;
}
