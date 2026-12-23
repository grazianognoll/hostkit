"use client";

import { useState } from "react";
import { Button } from "./ui/button";
import { Field } from "./ui/field";
import { Input } from "./ui/input";
import { Alert, useToast } from "./ui/feedback";
import { useMutation } from "../hooks/use-api";

export function BrandingForm({ initial, path, onSaved }) {
  const mutation = useMutation(path, { method: "PUT" });
  const toast = useToast();
  const [brandName, setBrandName] = useState(initial?.brand_name ?? "");
  const [domain, setDomain] = useState(initial?.custom_domain ?? "");
  const [logo, setLogo] = useState(initial?.logo_url ?? "");
  const [color, setColor] = useState(initial?.primary_color ?? "");
  const [email, setEmail] = useState(initial?.support_email ?? "");
  const [support, setSupport] = useState(initial?.support_url ?? "");
  async function submit(event) {
    event.preventDefault();
    try {
      await mutation.mutate({
        brand_name: brandName, custom_domain: domain, logo_url: logo, primary_color: color,
        support_email: email, support_url: support,
      });
      toast("Branding saved.");
      onSaved?.();
    } catch { /* shown below */ }
  }
  return <form className="admin-stack" onSubmit={submit}>
    {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
    <Field label="Brand name"><Input value={brandName} onChange={(event) => setBrandName(event.target.value)} /></Field>
    <Field label="Custom domain"><Input value={domain} onChange={(event) => setDomain(event.target.value)} /></Field>
    <Field label="Logo URL"><Input value={logo} onChange={(event) => setLogo(event.target.value)} placeholder="https://" /></Field>
    <Field label="Primary color"><Input value={color} onChange={(event) => setColor(event.target.value)} placeholder="#4434A9" /></Field>
    <Field label="Support email"><Input value={email} onChange={(event) => setEmail(event.target.value)} /></Field>
    <Field label="Support URL"><Input value={support} onChange={(event) => setSupport(event.target.value)} placeholder="https://" /></Field>
    <Button type="submit" loading={mutation.loading}>Save branding</Button>
  </form>;
}
