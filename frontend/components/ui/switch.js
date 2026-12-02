"use client";

import { cn } from "../../lib/cn";

export function Switch({ checked, onChange, className, ...props }) {
  return (
    <button
      {...props}
      type="button"
      role="switch"
      aria-checked={checked}
      className={cn("ui-switch", checked && "is-on", className)}
      onClick={() => onChange(!checked)}
    >
      <span className="ui-switch__thumb" />
    </button>
  );
}
