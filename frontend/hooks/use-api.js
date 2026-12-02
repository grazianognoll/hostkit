"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../lib/api";

export function useApi(path, { interval = 0, pauseWhenHidden = true, redirectOnUnauthorized = true } = {}) {
  const [state, setState] = useState({});
  const refreshRef = useRef(null);
  const refresh = useCallback(() => refreshRef.current?.(), []);
  useEffect(() => {
    if (!path) return;
    let controller;
    let active = true;
    let inFlight = false;
    async function load() {
      if (inFlight || !active) return;
      inFlight = true;
      controller = new AbortController();
      setState((previous) => ({ ...(previous.path === path ? previous : {}), path, refreshing: true }));
      try {
        const options = { signal: controller.signal, redirectOnUnauthorized };
        let data;
        if (Array.isArray(path)) {
          data = [];
          for (let offset = 0; offset < path.length; offset += 6) {
            if (controller.signal.aborted) return;
            const batch = await Promise.allSettled(path.slice(offset, offset + 6).map((item) => api(item, options)));
            data.push(...batch);
          }
        } else {
          data = await api(path, options);
        }
        if (active) setState({ path, data, updatedAt: Date.now() });
      } catch (error) {
        if (active) setState((previous) => ({ ...previous, path, error, refreshing: false }));
      } finally { inFlight = false; }
    }
    function poll() {
      if (!pauseWhenHidden || !document.hidden) void load();
    }
    refreshRef.current = load;
    void load();
    const timer = interval > 0 ? setInterval(poll, interval) : null;
    if (timer && pauseWhenHidden) document.addEventListener("visibilitychange", poll);
    return () => {
      active = false;
      controller?.abort();
      refreshRef.current = null;
      if (timer) clearInterval(timer);
      document.removeEventListener("visibilitychange", poll);
    };
  }, [path, interval, pauseWhenHidden, redirectOnUnauthorized]);
  const current = state.path === path ? state : {};
  return { ...current, loading: Boolean(path && current.data === undefined && !current.error), refresh };
}

export function useMutation(path, defaults) {
  const [state, setState] = useState({ loading: false });
  const pending = useRef(null);
  function mutate(body, options) {
    if (pending.current) return pending.current;
    setState({ loading: true });
    pending.current = api(path, { method: "POST", ...defaults, ...options, body })
      .then((data) => {
        setState({ loading: false, data });
        return data;
      })
      .catch((error) => {
        setState({ loading: false, error });
        throw error;
      })
      .finally(() => { pending.current = null; });
    return pending.current;
  }
  return { ...state, mutate };
}
