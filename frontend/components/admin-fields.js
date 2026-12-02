"use client";

import Link from "next/link";
import { Field, Select } from "./ui/field";
import { Button } from "./ui/button";
import { StatusPill } from "./ui/feedback";
import { Icon } from "./ui/icons";
import { healthState, words } from "../lib/admin-data.mjs";
import { formatDate } from "../lib/format.mjs";

export function FilterSelect({ label, value, onChange, options, empty }) {
  return <Field label={label}><Select value={value} onChange={(event) => onChange(event.target.value)}>
    {empty && <option value="">{empty}</option>}
    {options.map((option) => {
      const [key, text] = Array.isArray(option) ? option : [option, words(option)];
      return <option key={key} value={key}>{text}</option>;
    })}
  </Select></Field>;
}

export function HealthPill({ value }) {
  const status = healthState(value);
  if (status === "ok" || status === "disabled") return <StatusPill status={status} />;
  return <span className={`ui-badge tone-${status === "down" ? "danger" : "warning"}`}><Icon name="warning" size={14} />{words(status)}</span>;
}

export function AdminLink({ children, href }) {
  return <Link href={href} className="ui-button ui-button--secondary ui-button--sm">{children}</Link>;
}

export function RelativeTime({ value }) {
  const date = new Date(value);
  return value && Number.isFinite(date.getTime()) ? <time dateTime={date.toISOString()} title={`${formatDate(value)} (local time)`}>
    {formatDate(value, { relative: true })}
  </time> : "—";
}

export function Pagination({ page, pages, onPage }) {
  if (pages < 2) return null;
  return <div className="ui-actions" role="group" aria-label="Pagination">
    <Button size="sm" variant="secondary" disabled={page === 1} onClick={() => onPage(page - 1)}>Previous page</Button>
    <span className="ui-hint" role="status">Page {page} of {pages}</span>
    <Button size="sm" variant="secondary" disabled={page === pages} onClick={() => onPage(page + 1)}>Next page</Button>
  </div>;
}
