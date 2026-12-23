"use client";

import { createContext, useContext, useEffect, useMemo, useState } from "react";
import { api } from "../../lib/api";

const defaultBranding = {
  brand_name: "HostKit",
  logo_url: "",
  primary_color: "#4434A9",
  support_email: "",
  support_url: "",
  custom_domain: "",
  reseller_id: "",
};

const BrandingContext = createContext(defaultBranding);

export function BrandingProvider({ children }) {
  const [branding, setBranding] = useState(defaultBranding);
  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    const preview = params.get("reseller");
    const path = preview ? `/api/public/branding?reseller=${encodeURIComponent(preview)}` : "/api/public/branding";
    api(path, { redirectOnUnauthorized: false }).then((payload) => {
      setBranding({ ...defaultBranding, ...payload, brand_name: payload.brand_name || defaultBranding.brand_name });
    }).catch(() => {});
  }, []);
  useEffect(() => {
    const root = document.documentElement;
    if (branding.reseller_id && branding.primary_color) root.style.setProperty("--primary", branding.primary_color);
    else root.style.removeProperty("--primary");
    if (branding.brand_name) document.documentElement.dataset.brand = branding.brand_name;
  }, [branding]);
  const value = useMemo(() => branding, [branding]);
  return <BrandingContext.Provider value={value}>{children}</BrandingContext.Provider>;
}

export function useBranding() {
  return useContext(BrandingContext);
}
