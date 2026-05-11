"use client";

import { useState, useEffect } from "react";

export function useCsrf() {
  const [csrfToken, setCsrfToken] = useState("");

  useEffect(() => {
    const stored = document.cookie
      .split("; ")
      .find((c) => c.startsWith("hostkit_csrf="));
    if (stored) setCsrfToken(stored.split("=")[1]);
  }, []);

  return csrfToken;
}
