const panelOrigin = "https://hostkit.invalid";

export function safeRedirect(value) {
  if (typeof value !== "string" || !value.startsWith("/") || value.startsWith("//") ||
      /[\\\u0000-\u0020\u007f]/.test(value)) return null;
  const url = new URL(value, panelOrigin);
  if (url.origin !== panelOrigin || /^\/(?:\/|%2f|%5c)/i.test(url.pathname)) return null;
  return url.pathname + url.search + url.hash;
}

export function loginDestination(next, role) {
  const path = safeRedirect(next);
  return path && !/^\/(?:login|auth)(?:[/?#]|$)/i.test(path)
    ? path : role === "admin" ? "/admin/dashboard" : role === "reseller" ? "/reseller" : "/";
}
