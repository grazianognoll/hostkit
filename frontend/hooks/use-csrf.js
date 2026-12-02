"use client";

import { useEffect, useState } from "react";
import { readCsrf } from "../lib/api";

export function useCsrf() {
  const [csrf, setCsrf] = useState("");
  useEffect(() => { setCsrf(readCsrf()); }, []);
  return csrf;
}
