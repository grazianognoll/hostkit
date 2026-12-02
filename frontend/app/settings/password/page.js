"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Section, useCustomerOperation } from "../../../components/customer-ui";
import { Button } from "../../../components/ui/button";
import { Field } from "../../../components/ui/field";
import { PasswordInput } from "../../../components/ui/password-input";
import { passwordStrength } from "../../../lib/password.mjs";
import { passwordError } from "../../../lib/customer-validation.mjs";

export default function ChangePasswordPage() {
  const [current, setCurrent] = useState("");
  const [password, setPassword] = useState("");
  const [confirmation, setConfirmation] = useState("");
  const [submitted, setSubmitted] = useState(false);
  const operation = useCustomerOperation();
  const error = passwordError(password, 8);
  const mismatch = confirmation !== password;
  const strength = passwordStrength(password);
  async function save(event) {
    event.preventDefault();
    setSubmitted(true);
    if (error || mismatch) return;
    if (await operation.run("/api/me/password", { body: { current_password: current, new_password: password }, message: "Password changed" })) {
      setCurrent(""); setPassword(""); setConfirmation(""); setSubmitted(false);
    }
  }

  return <AppShell title="Change password" subtitle="Update the password you use to sign in to HostKit.">
    <Section title="Sign-in password">
      <form onSubmit={save}>
        <Field label="Current password" required><PasswordInput value={current} autoComplete="current-password" onChange={(event) => setCurrent(event.target.value)} /></Field>
        <Field label="New password" hint="Use at least eight characters." error={(password || submitted) && error} required>
          <PasswordInput value={password} autoComplete="new-password" copy={Boolean(password)} onGenerate={setPassword} onChange={(event) => setPassword(event.target.value)} />
        </Field>
        {password && <div className="customer-strength">
          <meter aria-label="Estimated password strength" aria-valuetext={strength} value={["Empty", "Weak", "Fair", "Strong"].indexOf(strength)}
            min={0} max={3} low={2} high={3} optimum={3} />
          <span className="ui-hint" aria-live="polite">Estimated strength: {strength}</span>
        </div>}
        <Field label="Confirm new password" error={(confirmation || submitted) && mismatch && "The passwords don’t match."} required>
          <PasswordInput value={confirmation} autoComplete="new-password" onChange={(event) => setConfirmation(event.target.value)} />
        </Field>
        <Button type="submit" loading={operation.busy}>Change password</Button>
      </form>
      {operation.feedback}
    </Section>
  </AppShell>;
}
