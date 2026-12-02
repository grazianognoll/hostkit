"use client";

import { useEffect, useId, useState } from "react";
import { Icon } from "../ui/icons";

export const modes = ["system", "light", "dark"];

export function ThemePicker() {
  const id = useId();
  const [mode, setMode] = useState("system");
  useEffect(() => {
    const current = document.documentElement.dataset.theme;
    if (modes.includes(current)) setMode(current);
  }, []);
  function change(event) {
    const value = event.target.value;
    setMode(value);
    document.documentElement.dataset.theme = value;
    try { localStorage.setItem("hostkit-theme", value); } catch { /* Storage can be disabled. */ }
  }
  return <div className="theme-picker">
    <Icon name="theme" />
    <label className="sr-only" htmlFor={id}>Color theme</label>
    <select id={id} value={mode} onChange={change}>
      <option value="system">System</option><option value="light">Light</option><option value="dark">Dark</option>
    </select>
  </div>;
}
