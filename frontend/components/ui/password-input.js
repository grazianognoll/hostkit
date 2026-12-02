"use client";

import { useEffect, useRef, useState } from "react";
import { Button, IconButton } from "./button";
import { Input } from "./input";
import { generatePassword, passwordStrength } from "../../lib/password.mjs";

export function CopyButton({ value, label = "Copy" }) {
  const [feedback, setFeedback] = useState("");
  const timer = useRef(null);
  useEffect(() => () => clearTimeout(timer.current), []);
  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setFeedback("Copied");
    } catch { setFeedback("Copy unavailable. Select the text to copy it."); }
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setFeedback(""), 4000);
  }
  return <>
    <Button size="sm" variant="secondary" onClick={copy} disabled={!value}>{label}</Button>
    <span className="ui-hint" role="status">{feedback}</span>
  </>;
}

export function PasswordInput({ value, onChange, onGenerate, copy, strength, ...props }) {
  const [visible, setVisible] = useState(false);
  return <div className="ui-password">
    <div className="ui-password__input">
      <Input {...props} type={visible ? "text" : "password"} value={value} onChange={onChange} />
      <IconButton icon={visible ? "eyeOff" : "eye"} label={visible ? "Hide password" : "Show password"}
        onClick={() => setVisible(!visible)} />
    </div>
    {(onGenerate || copy || (strength && value)) && <div className="ui-actions">
      {onGenerate && <Button variant="secondary" size="sm" onClick={() => onGenerate(generatePassword())}>Generate</Button>}
      {copy && <CopyButton value={value} label="Copy password" />}
      {strength && value && <span className="ui-hint">Estimated strength: {passwordStrength(value)}</span>}
    </div>}
  </div>;
}
