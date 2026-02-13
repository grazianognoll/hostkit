"use client";

import { cn } from "../../lib/cn";

export function Switch({ checked, onChange, className }) {
  return (
    <button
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
