"use client";

import { createContext, useCallback, useContext, useEffect, useRef, useState } from "react";
import { Icon, Spinner } from "./icons";
import { IconButton } from "./button";
import { statusInfo } from "../../lib/status.mjs";

export function Alert({ tone = "info", children }) {
  return <div className={`ui-alert tone-${tone}`} role={tone === "danger" ? "alert" : "status"}>
    <Icon name={tone === "success" ? "check" : tone === "info" ? "info" : "warning"} />
    <div>{children}</div>
  </div>;
}

export function StatusPill({ status }) {
  const { tone, label, icon, busy } = statusInfo(status);
  return <span className={`ui-badge tone-${tone}`}>{busy ? <Spinner /> : <Icon name={icon} size={14} />}{label}</span>;
}

const ToastContext = createContext(() => {});
export function useToast() { return useContext(ToastContext); }

export function ToastProvider({ children }) {
  const [toasts, setToasts] = useState([]);
  const serial = useRef(0);
  const timers = useRef(new Map());
  const remove = useCallback((id) => {
    clearTimeout(timers.current.get(id));
    timers.current.delete(id);
    setToasts((current) => current.filter((item) => item.id !== id));
  }, []);
  const notify = useCallback((message, tone = "success") => {
    if (!message) return;
    const id = ++serial.current;
    setToasts((current) => [...current, { id, message, tone }]);
    timers.current.set(id, setTimeout(() => remove(id), 6500));
  }, [remove]);
  useEffect(() => {
    const activeTimers = timers.current;
    return () => activeTimers.forEach((timer) => clearTimeout(timer));
  }, []);
  return <ToastContext.Provider value={notify}>
    {children}
    <div className="ui-toasts" aria-live="polite" aria-relevant="additions">
      {toasts.map(({ id, message, tone }) => <div className={`ui-toast tone-${tone}`} key={id}>
        <span>{message}</span><IconButton icon="close" label="Dismiss notification" onClick={() => remove(id)} />
      </div>)}
    </div>
  </ToastContext.Provider>;
}

export function Skeleton({ rows = 3, variant = "card", label = "Loading" }) {
  return <div className={`ui-skeleton ui-skeleton--${variant}`} role="status">
    <span className="sr-only">{label}</span>
    {Array.from({ length: rows }, (_, index) => <span key={index} aria-hidden="true" />)}
  </div>;
}
