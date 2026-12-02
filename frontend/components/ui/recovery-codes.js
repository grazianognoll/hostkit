"use client";

import { useId, useState } from "react";
import { api } from "../../lib/api";
import { Button } from "./button";
import { useConfirm } from "./dialog";
import { Alert } from "./feedback";
import { CopyButton } from "./password-input";

export function RecoveryCodes({ onSaved }) {
  const id = useId();
  const confirm = useConfirm();
  const [codes, setCodes] = useState([]);
  const [saved, setSaved] = useState(false);
  const [complete, setComplete] = useState(false);
  // Keep the returned plaintext out of the mutation hook's retained result.
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function generate() {
    if (!await confirm({ title: "Generate recovery codes?", body: "Generating new codes invalidates your existing recovery codes. Store the new codes somewhere you can access if you lose your second factor.", confirmLabel: "Generate codes" })) return;
    setBusy(true);
    setError("");
    try {
      const result = await generateCodes();
      setCodes(result.codes ?? []);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  function download() {
    const url = URL.createObjectURL(new Blob([codes.join("\n") + "\n"], { type: "text/plain" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = "hostkit-recovery-codes.txt";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  if (complete) return <Alert tone="success">Recovery codes saved.</Alert>;
  return <section className="auth-stack" aria-labelledby={id + "-heading"}>
    <h2 id={id + "-heading"}>Recovery codes</h2>
    {error && <Alert tone="danger">{error}</Alert>}
    {codes.length > 0 ? <>
      <Alert tone="warning">Save these one-time codes now. They won’t be displayed again.</Alert>
      <pre className="recovery-codes">{codes.join("\n")}</pre>
      <div className="ui-actions"><CopyButton value={codes.join("\n")} label="Copy codes" />
        <Button size="sm" variant="secondary" onClick={download}>Download .txt</Button></div>
      <div className="check-field"><input id={id} type="checkbox" checked={saved} onChange={(event) => setSaved(event.target.checked)} />
        <label htmlFor={id}>I saved these codes</label></div>
      <Button disabled={!saved} disabledReason="Confirm that you saved the codes."
        onClick={() => { setCodes([]); setComplete(true); onSaved?.(); }}>Done</Button>
    </> : <div><Button variant="secondary" loading={busy} onClick={generate}>Generate recovery codes</Button></div>}
  </section>;
}

async function generateCodes() {
  return api("/api/auth/mfa/recovery-codes", { method: "POST", redirectOnUnauthorized: false });
}
