"use client";

import { useEffect, useState } from "react";
import { IntegrationCards } from "../../../components/integrations";
import { integrations, selectedValues } from "../../../lib/setup.mjs";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { Switch } from "../../../components/ui/switch";
import { Tabs } from "../../../components/ui/tabs";
import { NotificationsPanel } from "../notifications/page";
import { api } from "../../../lib/api";
import { useApi } from "../../../hooks/use-api";

export default function AdminSettingsPage() {
  const [settings, setSettings] = useState(null);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState({ enabled: {}, values: {} });
  const plans = useApi("/api/admin/plans");

  useEffect(() => {
    api("/api/admin/settings").then((data) => {
      setSettings(data);
      const values = {};
      for (const { fields } of integrations) {
        for (const [key, , type] of fields) if (type !== "password") values[key] = data[key.toLowerCase()] || "";
      }
      setDraft({ enabled: {}, values });
    }).catch((failure) => setError(failure.message));
  }, []);

  async function save(event, changes) {
    event.preventDefault();
    setBusy(true); setError(""); setSaved(false);
    try {
      const next = await api("/api/admin/settings", { method: "PATCH", body: changes ?? {
        HOSTKIT_SIGNUP_ENABLED: settings.hostkit_signup_enabled,
        HOSTKIT_SIGNUP_PLANS: settings.hostkit_signup_plans,
        HOSTKIT_SIGNUP_DEFAULT_PLAN: settings.hostkit_signup_default_plan,
        HOSTKIT_SIGNUP_REQUIRE_STRIPE: settings.hostkit_signup_require_stripe,
        HOSTKIT_SIGNUP_ALLOW_FREE: settings.hostkit_signup_allow_free,
        HOSTKIT_PANEL_HOST: settings.hostkit_panel_host,
        HOSTKIT_PUBLIC_URL: settings.hostkit_public_url,
      } });
      setSettings(next);
      if (changes && !("require_admin_mfa" in changes)) {
        setDraft({ enabled: {}, values: Object.fromEntries(Object.entries(draft.values).filter(([key]) => !next[key.toLowerCase() + "_configured"])) });
      }
      setSaved(true);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  const selectedPlans = String(settings?.hostkit_signup_plans || "").split(",").map((value) => value.trim()).filter(Boolean);
  return <AppShell title="Platform settings" subtitle="Manage signup, security and integrations.">
    <Tabs onSelect={() => { setError(""); setSaved(false); }} label="Platform settings" tabs={[
      { label: "Settings", content: <>
    {error && <Alert tone="danger">{error}</Alert>}
    {saved && <Alert tone="success">Settings saved.</Alert>}
    {settings && <form onSubmit={save}>
      <label className="check-field">
        <Switch checked={settings.hostkit_signup_enabled === "1" || settings.signup_enabled === true}
          onChange={(value) => setSettings({ ...settings, hostkit_signup_enabled: value ? "1" : "0", signup_enabled: value })} />
        Enable public customer signup
      </label>
      <fieldset>
        <legend>Available plans</legend>
        <p className="ui-hint">Leave every plan unchecked to offer every active plan.</p>
        {(plans.data?.plans ?? []).map((plan) => <label className="check-field" key={plan.id}>
          <input type="checkbox" checked={selectedPlans.includes(String(plan.id))} onChange={(event) => {
            const next = event.target.checked ? [...selectedPlans, String(plan.id)] : selectedPlans.filter((id) => id !== String(plan.id));
            setSettings({ ...settings, hostkit_signup_plans: next.join(",") });
          }} />
          {plan.name}
        </label>)}
      </fieldset>
      <Field label="Default plan"><select value={settings.hostkit_signup_default_plan || ""} onChange={(event) => setSettings({ ...settings, hostkit_signup_default_plan: event.target.value })}>
        <option value="">Choose a plan</option>
        {(plans.data?.plans ?? []).map((plan) => <option key={plan.id} value={plan.id}>{plan.name}</option>)}
      </select></Field>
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
      </> },
      { label: "Security", content: settings && <form className="auth-stack" onSubmit={(event) => save(event, { require_admin_mfa: Boolean(settings.require_admin_mfa) })}>
        {error && <Alert tone="danger">{error}</Alert>}
        {saved && <Alert tone="success">Security settings saved.</Alert>}
        <label className="check-field"><Switch checked={Boolean(settings.require_admin_mfa)}
          onChange={(value) => { setSaved(false); setSettings({ ...settings, require_admin_mfa: value }); }} />
          Require 2FA for administrators
        </label>
        <p className="ui-hint">Applies immediately to administrators and resellers. Password-only sessions must sign in again and enroll a passkey, security key or authenticator app. This overrides the server default.</p>
        <div><Button type="submit" loading={busy}>Save security settings</Button></div>
      </form> },
      { label: "Integrations", content: settings && <form className="auth-stack" onSubmit={(event) => save(event, selectedValues(draft.enabled, draft.values))}>
        <p>Select the integrations to configure. Unselected services keep their current settings. Environment variables take precedence.</p>
        {error && <Alert tone="danger">{error}</Alert>}
        {saved && <Alert tone="success">Integrations saved.</Alert>}
        <IntegrationCards panelHost={settings.hostkit_panel_host} settings={settings} disabled={busy} draft={draft}
          onChange={(next) => { setDraft(next); setSaved(false); }} />
        <div><Button type="submit" loading={busy}>Save integrations</Button></div>
      </form> },
      { label: "Notifications", content: <NotificationsPanel /> },
    ]} />
  </AppShell>;
}
