"use client";

import { useState } from "react";
import { integrations, selectedValues, webhookURL } from "../lib/setup.mjs";
import { Button } from "./ui/button";
import { Alert } from "./ui/feedback";
import { Field } from "./ui/field";
import { Input } from "./ui/input";
import { PasswordInput } from "./ui/password-input";
import { Switch } from "./ui/switch";

export function IntegrationCards({ panelHost, draft, onChange, validate, settings, disabled }) {
  const { enabled, values } = draft;
  const [testing, setTesting] = useState("");
  const [feedback, setFeedback] = useState({});
  async function test(id) {
    setTesting(id);
    try {
      await validate(id, selectedValues({ [id]: true }, values));
      setFeedback({ id, message: ["smtp", "cloudflare"].includes(id) ? "Connection succeeded." : "Settings passed validation." });
    } catch (failure) { setFeedback({ id, error: failure.message }); }
    finally { setTesting(""); }
  }
  return integrations.map(({ id, name, description, fields, test: label }) => (
    <section className="integration-card" key={id}>
      <label className="check-field">
        <Switch aria-label={name} checked={Boolean(enabled[id])} disabled={disabled || Boolean(testing)}
          onChange={(value) => { setFeedback({}); onChange({ values, enabled: { ...enabled, [id]: value } }); }} />
        <span><strong>{name}</strong><span className="ui-hint">{description}</span></span>
      </label>
      {enabled[id] && <div className="auth-stack">
        {id === "cloudflare" && <p className="ui-hint"><a href="https://dash.cloudflare.com/profile/api-tokens" target="_blank" rel="noreferrer">Create a token</a> with Zone → DNS → Edit permission.</p>}
        {id === "stripe" && panelHost && <p className="ui-hint">Stripe webhook URL<br /><code>{webhookURL(panelHost)}</code></p>}
        {fields.map(([key, title, type, placeholder]) => {
          const Control = type === "password" ? PasswordInput : Input;
          const saved = settings?.[key.toLowerCase() + "_configured"];
          return <Field key={key} label={title} hint={saved ? "Already saved. Leave blank to keep it." : undefined}
            required={!saved && !["HOSTKIT_SMTP_USERNAME", "HOSTKIT_SMTP_PASSWORD"].includes(key)}>
            <Control type={type} placeholder={placeholder} autoComplete={type === "password" ? "new-password" : "off"}
              disabled={disabled || Boolean(testing)} value={values[key] ?? ""}
              onChange={(event) => { setFeedback({}); onChange({ enabled, values: { ...values, [key]: event.target.value } }); }} />
          </Field>;
        })}
        {validate && <Button variant="secondary" disabled={disabled || Boolean(testing)} loading={testing === id}
          onClick={() => test(id)}>Test {label}</Button>}
        {feedback.id === id && <Alert tone={feedback.error ? "danger" : "success"}>{feedback.error || feedback.message}</Alert>}
      </div>}
    </section>
  ));
}
