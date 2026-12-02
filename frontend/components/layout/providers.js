"use client";

import { SessionProvider } from "../../hooks/use-session";
import { ToastProvider } from "../ui/feedback";
import { ConfirmProvider } from "../ui/dialog";
import { SessionGate } from "./app-shell";

export function Providers({ children }) {
  return <ToastProvider><ConfirmProvider><SessionProvider>
    <SessionGate>{children}</SessionGate>
  </SessionProvider></ConfirmProvider></ToastProvider>;
}
