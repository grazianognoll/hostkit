"use client";

import { useEffect } from "react";
import { usePathname } from "next/navigation";
import { useBranding } from "./branding";

export function PageTitle({ title }) {
  const path = usePathname();
  const branding = useBranding();
  useEffect(() => {
    document.title = `${title} · ${branding.brand_name || "HostKit"}`;
  }, [title, path, branding.brand_name]);
  return null;
}
