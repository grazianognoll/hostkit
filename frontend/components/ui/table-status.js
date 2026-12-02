import { Spinner } from "./icons";

export function TableEmpty({ cols, message }) {
  return <tr><td className="table-message" colSpan={cols}>{message || "No items yet"}</td></tr>;
}

export function TableLoading({ cols }) {
  return <tr><td className="table-message" colSpan={cols}><span role="status"><Spinner /> Loading…</span></td></tr>;
}
