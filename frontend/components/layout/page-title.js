"use client";

import { useEffect } from "react";
import { usePathname } from "next/navigation";

export function PageTitle({ title }) {
  const path = usePathname();
  useEffect(() => {
    document.title = `${title} · HostKit`;
  }, [title, path]);
  return null;
}
