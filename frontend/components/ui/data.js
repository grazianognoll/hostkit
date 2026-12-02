import Link from "next/link";
import { Icon } from "./icons";

export function Table({ children, caption, label = "Data table", stackOnMobile = false, stickyFirstColumn = false, style }) {
  return <div className={`table-scroll ${stackOnMobile ? "table-stack" : ""} ${stickyFirstColumn ? "table-sticky" : ""}`}
    style={style} role="region" aria-label={caption || label} tabIndex={0}>
    <table className="table">{caption && <caption>{caption}</caption>}{children}</table>
  </div>;
}

export function EmptyState({ icon = "archive", title, text, action }) {
  return <div className="ui-empty">
    <Icon name={icon} size={24} /><h3>{title}</h3>{text && <p>{text}</p>}{action}
  </div>;
}

export function PageHeader({ title, description, actions, breadcrumbs }) {
  return <div className="page-heading">
    <div>{breadcrumbs && <nav aria-label="Breadcrumb">{breadcrumbs}</nav>}<h1>{title}</h1>{description && <p>{description}</p>}</div>
    {actions && <div className="ui-actions">{actions}</div>}
  </div>;
}

export function StatCard({ label, value, detail, href, icon }) {
  return <article className="stat-card">
    <div className="stat-card__header"><span className="stat-icon"><Icon name={icon} /></span><Link href={href}>{label} <Icon name="arrow" size={14} /></Link></div>
    <p className="stat-value">{value}</p>
    {detail && <div className="ui-hint">{detail}</div>}
  </article>;
}

export function Disclosure({ summary, children, ...props }) {
  return <details className="ui-disclosure" {...props}><summary>{summary}</summary><div>{children}</div></details>;
}

export function KeyValue({ items }) {
  return <dl className="ui-key-value">{items.map(([key, value]) =>
    <div key={key}><dt>{key}</dt><dd>{value}</dd></div>)}</dl>;
}
