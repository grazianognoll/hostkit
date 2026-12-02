"use client";

import { cloneElement, useId } from "react";

export function Field({ label, hint, error, required, children }) {
  const fallback = useId();
  const id = children.props.id || fallback;
  const mandatory = required ?? children.props.required;
  const describedBy = [children.props["aria-describedby"], hint && id + "-hint", error && id + "-error"].filter(Boolean).join(" ");
  return <div className="ui-field">
    <label htmlFor={id}>{label}{mandatory && <span aria-hidden="true"> *</span>}</label>
    {hint && <div className="ui-hint" id={id + "-hint"}>{hint}</div>}
    {cloneElement(children, { id, required: mandatory, "aria-invalid": error ? true : children.props["aria-invalid"], "aria-describedby": describedBy || undefined })}
    {error && <div className="ui-field-error" id={id + "-error"} role="alert">{error}</div>}
  </div>;
}

export function Select({ className = "", ...props }) {
  return <select {...props} className={`ui-input ui-select ${className}`} />;
}
