"use client";

import { useId } from "react";
import { cn } from "../../lib/cn";
import { Icon, Spinner } from "./icons";

export function Button({ className, variant = "primary", size = "md", loading, disabled, disabledReason,
  children, type = "button", title, "aria-describedby": describedBy, ...props }) {
  const reasonId = useId();
  const reason = disabled && disabledReason;
  return <>
    <button {...props} type={type} disabled={disabled || loading} title={reason || title}
      aria-describedby={[describedBy, reason && reasonId].filter(Boolean).join(" ") || undefined}
      aria-busy={loading || undefined} className={cn("ui-button", `ui-button--${variant}`, `ui-button--${size}`, className)}>
      {loading && <Spinner />}{children}
    </button>
    {reason && <span id={reasonId} className="sr-only">{reason}</span>}
  </>;
}

export function IconButton({ icon, label, variant = "ghost", ...props }) {
  return <Button variant={variant} {...props} className={cn("ui-icon-button", props.className)} aria-label={label} title={label}>
    <Icon name={icon} />
  </Button>;
}
