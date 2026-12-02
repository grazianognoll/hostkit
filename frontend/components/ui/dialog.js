"use client";

import { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from "react";
import { Button, IconButton } from "./button";
import { Field } from "./field";
import { Input } from "./input";

export function Dialog({ open, onClose, title, children, className = "", closeDisabled = false }) {
  const ref = useRef(null);
  const titleId = useId();
  useEffect(() => {
    if (!open) return;
    const dialog = ref.current;
    const previous = document.activeElement;
    dialog.showModal();
    const target = dialog.querySelector("[data-initial-focus]");
    target?.focus();
    return () => {
      if (dialog.open) dialog.close();
      if (previous?.isConnected) previous.focus();
    };
  }, [open]);
  return <dialog ref={ref} className={`ui-dialog ${className}`} aria-labelledby={titleId}
    onKeyDown={(event) => {
      if (event.key !== "Tab") return;
      const stops = [...event.currentTarget.querySelectorAll(
        'a[href], button, input, select, textarea, summary, [tabindex]'
      )].filter((item) => item.tabIndex >= 0 && !item.matches(":disabled") && item.getClientRects().length);
      const first = stops[0];
      const last = stops.at(-1);
      if (event.shiftKey && document.activeElement === first && last) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last && first) {
        event.preventDefault();
        first.focus();
      }
    }}
    onCancel={(event) => { event.preventDefault(); if (!closeDisabled) onClose(); }}
    onClick={(event) => { if (event.target === event.currentTarget && !closeDisabled) onClose(); }}>
    <div className="ui-dialog__inner">
      <header><h2 id={titleId}>{title}</h2><IconButton icon="close" label="Close dialog" disabled={closeDisabled} onClick={onClose} /></header>
      {children}
    </div>
  </dialog>;
}

export function ConfirmDialog({ options, onResolve }) {
  const [value, setValue] = useState("");
  const { title, body, confirmLabel = "Confirm", danger, typeToConfirm } = options;
  return <Dialog open title={title} onClose={() => onResolve(false)}>
    <form onSubmit={(event) => {
      event.preventDefault();
      if (!typeToConfirm || value === typeToConfirm) onResolve(true);
    }}>
      <div>{body}</div>
      {typeToConfirm && <Field label="Confirm the name" hint={<>Type <code>{typeToConfirm}</code> to continue.</>} required>
        <Input value={value} onChange={(event) => setValue(event.target.value)} autoComplete="off" />
      </Field>}
      <div className="ui-actions">
        <Button data-initial-focus variant="secondary" onClick={() => onResolve(false)}>Cancel</Button>
        <Button variant={danger ? "danger" : "primary"} type="submit"
          disabled={Boolean(typeToConfirm && value !== typeToConfirm)} disabledReason="Enter the exact name to continue.">{confirmLabel}</Button>
      </div>
    </form>
  </Dialog>;
}

const ConfirmContext = createContext(null);
export function useConfirm() { return useContext(ConfirmContext); }

export function ConfirmProvider({ children }) {
  const pending = useRef(null);
  const [options, setOptions] = useState(null);
  const confirm = useCallback((next) => new Promise((resolve) => {
    if (pending.current) { resolve(false); return; }
    pending.current = resolve;
    setOptions(next);
  }), []);
  function finish(value) {
    const resolve = pending.current;
    pending.current = null;
    setOptions(null);
    resolve?.(value);
  }
  useEffect(() => () => pending.current?.(false), []);
  return <ConfirmContext.Provider value={confirm}>
    {children}
    {options && <ConfirmDialog options={options} onResolve={finish} />}
  </ConfirmContext.Provider>;
}
