"use client";

import { cn } from "../../lib/cn";

export function Button({ className, variant = "default", ...props }) {
  return <button className={cn("ui-button", `ui-button--${variant}`, className)} {...props} />;
}
