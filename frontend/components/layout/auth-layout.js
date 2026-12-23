"use client";

import { ThemePicker } from "./theme";
import { Icon } from "../ui/icons";
import { useBranding } from "./branding";

export function Brand() {
  const branding = useBranding();
  const name = branding.brand_name || "HostKit";
  return <span className="brand">
    <span className="brand-mark">{branding.logo_url
      ? <img src={branding.logo_url} alt="" width={18} height={18} />
      : <Icon name="grid" size={18} />}</span>
    {name}
  </span>;
}

export function AuthLayout({ title, subtitle, children }) {
  const branding = useBranding();
  return <div className="auth-layout">
    <a className="skip-link" href="#main">Skip to content</a>
    <header className="auth-bar"><Brand /><ThemePicker /></header>
    <main id="main" tabIndex={-1} className="auth-card">
      <header className="auth-heading"><h1>{title}</h1>{subtitle && <p>{subtitle}</p>}</header>
      {children}
      {(branding.support_url || branding.support_email) && <p className="auth-footer">
        {branding.support_url
          ? <a href={branding.support_url} rel="noreferrer">Contact support</a>
          : <a href={`mailto:${branding.support_email}`}>Contact support</a>}
      </p>}
    </main>
  </div>;
}
