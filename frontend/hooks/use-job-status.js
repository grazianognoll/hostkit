"use client";

import { useState, useEffect, useRef } from "react";

const API = process.env.NEXT_PUBLIC_API_BASE ?? "";

const terminalJobStatuses = new Set(["succeeded", "failed", "dead", "canceled"]);

export function useJobStatus({ scope = "admin", maxAttempts = 15 } = {}) {
  const [jobId, setJobId] = useState(null);
  const [jobStatus, setJobStatus] = useState(null);
  const [jobError, setJobError] = useState(null);
  const intervalRef = useRef(null);

  useEffect(() => {
    if (!jobId) return;
    setJobStatus("pending");
    setJobError(null);

    let attempts = 0;
    let cancelled = false;

    async function poll() {
      attempts++;
      try {
        const res = await fetch(`${API}/api/${scope}/jobs/${jobId}`, {
          credentials: "include",
        });
        if (!res.ok) return;
        const data = await res.json();
        if (cancelled) return;
        const status = data.Status || data.status;
        setJobStatus(status);
        if (terminalJobStatuses.has(status)) {
          if (status === "failed" || status === "dead") {
            setJobError(data.Error || data.error || "Job failed");
          }
          clearInterval(intervalRef.current);
          intervalRef.current = null;
        }
      } catch {
        // ignore poll errors
      } finally {
        if (!cancelled && attempts >= maxAttempts) {
          clearInterval(intervalRef.current);
          intervalRef.current = null;
        }
      }
    }

    poll();
    intervalRef.current = setInterval(poll, 2000);
    return () => {
      cancelled = true;
      if (intervalRef.current) clearInterval(intervalRef.current);
    };
  }, [jobId, scope, maxAttempts]);

  function trackJob(id) {
    if (intervalRef.current) clearInterval(intervalRef.current);
    setJobId(id);
  }

  function jobLabel() {
    if (!jobId) return null;
    if (jobStatus === "succeeded") return `Background task #${jobId} completed`;
    if (jobStatus === "canceled") return `Background task #${jobId} canceled`;
    if (jobStatus === "failed" || jobStatus === "dead") return `Background task #${jobId} failed: ${jobError || "unknown error"}`;
    if (jobStatus === "running") return `Background task #${jobId} running...`;
    if (jobStatus === "pending") return `Background task #${jobId} pending...`;
    return `Background task #${jobId}`;
  }

  return { trackJob, jobId, jobStatus, jobError, jobLabel, isTerminal: terminalJobStatuses.has(jobStatus) };
}
