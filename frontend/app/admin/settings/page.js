"use client";

import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { Switch } from "../../../components/ui/switch";
import { api } from "../../../lib/api";

export default function AdminSettingsPage() {
  const [settings, setSettings] = useState(null);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    api("/api/admin/settings").then(setSettings).catch((failure) => setError(failure.message));
  }, []);

  async function save(event) {
    event.preventDefault();
    setBusy(true); setError(""); setSaved(false);
    try {
      const next = await api("/api/admin/settings", { method: "PATCH", body: {
        HOSTKIT_SIGNUP_ENABLED: settings.hostkit_signup_enabled,
        HOSTKIT_SIGNUP_PLANS: settings.hostkit_signup_plans,
        HOSTKIT_SIGNUP_DEFAULT_PLAN: settings.hostkit_signup_default_plan,
        HOSTKIT_SIGNUP_REQUIRE_STRIPE: settings.hostkit_signup_require_stripe,
        HOSTKIT_SIGNUP_ALLOW_FREE: settings.hostkit_signup_allow_free,
        HOSTKIT_PANEL_HOST: settings.hostkit_panel_host,
        HOSTKIT_PUBLIC_URL: settings.hostkit_public_url,
      } });
      setSettings(next);
      setSaved(true);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  return <AppShell title="Platform settings" subtitle="Customer signup and panel defaults. Environment variables still take precedence.">
    {error && <Alert tone="danger">{error}</Alert>}
    {saved && <Alert tone="success">Settings saved.</Alert>}
    {settings && <form onSubmit={save}>
      <label className="check-field">
        <Switch checked={settings.hostkit_signup_enabled === "1" || settings.signup_enabled === true}
          onChange={(value) => setSettings({ ...settings, hostkit_signup_enabled: value ? "1" : "0", signup_enabled: value })} />
        Enable public customer signup
      </label>
      <Field label="Available plan IDs" hint="Comma-separated plan IDs. Leave blank to offer every active plan.">
        <Input value={settings.hostkit_signup_plans || ""} onChange={(event) => setSettings({ ...settings, hostkit_signup_plans: event.target.value })} />
      </Field>
      <Field label="Default plan ID"><Input value={settings.hostkit_signup_default_plan || ""} onChange={(event) => setSettings({ ...settings, hostkit_signup_default_plan: event.target.value })} /></Field>
      <label className="check-field">
        <Switch checked={settings.hostkit_signup_require_stripe === "1"} onChange={(value) => setSettings({ ...settings, hostkit_signup_require_stripe: value ? "1" : "0" })} />
        Require Stripe checkout for paid plans
      </label>
      <label className="check-field">
        <Switch checked={settings.hostkit_signup_allow_free !== "0"} onChange={(value) => setSettings({ ...settings, hostkit_signup_allow_free: value ? "1" : "0" })} />
        Allow instant free or trial plan activation
      </label>
      <Button type="submit" loading={busy}>Save settings</Button>
    </form>}
  </AppShell>;
}
