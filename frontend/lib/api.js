import { ApiError } from "./api-error.mjs";

export { ApiError };
export const SESSION_EXPIRED = "hostkit:session-expired";
const API_BASE = process.env.NEXT_PUBLIC_API_BASE ?? "http://localhost:8080";

export function apiURL(path) {
  const target = API_BASE + path;
  return typeof window === "undefined" ? target : new URL(target, window.location.origin).href;
}

export function readCsrf() {
  return typeof document === "undefined" ? "" : document.cookie.match(/(?:^|;\s*)hostkit_csrf=([^;]*)/)?.[1] || "";
}

export async function api(path, { method = "GET", body, signal, csrf, headers, redirectOnUnauthorized = true } = {}) {
  method = method.toUpperCase();
  const requestHeaders = new Headers(headers);
  const multipart = typeof FormData !== "undefined" && body instanceof FormData;
  if (body !== undefined && !multipart) requestHeaders.set("Content-Type", "application/json");
  if (method !== "GET" && method !== "HEAD") {
    const token = csrf || readCsrf();
    if (token) requestHeaders.set("X-CSRF-Token", token);
  }
  let response;
  try {
    response = await fetch(API_BASE + path, {
      method, credentials: "include", cache: "no-store", signal,
      headers: requestHeaders, body: multipart || body === undefined ? body : JSON.stringify(body),
    });
  } catch (error) {
    if (signal?.aborted) throw error;
    throw new ApiError(0);
  }
  const payload = response.status === 204 ? null : await response.json().catch(() => null);
  if (!response.ok) {
    if (response.status === 401 && redirectOnUnauthorized && typeof window !== "undefined") {
      window.dispatchEvent(new Event(SESSION_EXPIRED));
    }
    throw new ApiError(response.status, payload);
  }
  return payload;
}

export function storeCsrf(token) {
  if (token && !/^[\w-]+$/.test(token)) return;
  const secure = location.protocol === "https:" ? "; Secure" : "";
  document.cookie = `hostkit_csrf=${token || ""}; Path=/; SameSite=Lax${secure}${token ? "" : "; Max-Age=0"}`;
}
