/** @type {import('next').NextConfig} */
function panelConnectSrc() {
  const sources = new Set(["'self'", "http://localhost:8080", "http://127.0.0.1:8080"]);
  const api = process.env.NEXT_PUBLIC_API_BASE;
  if (api) {
    try {
      sources.add(new URL(api).origin);
    } catch {
      // Ignore a malformed public API origin; same-origin requests still work.
    }
  }
  return [...sources].join(" ");
}

const panelSecurityHeaders = [
  { key: "X-Frame-Options", value: "DENY" },
  { key: "X-Content-Type-Options", value: "nosniff" },
  { key: "Referrer-Policy", value: "strict-origin-when-cross-origin" },
  { key: "Permissions-Policy", value: "camera=(), microphone=(), geolocation=(), payment=()" },
  {
    key: "Content-Security-Policy",
    value: [
      "default-src 'self'",
      "script-src 'self' 'unsafe-inline'",
      "style-src 'self' 'unsafe-inline'",
      "img-src 'self' data: blob:",
      "font-src 'self' data:",
      `connect-src ${panelConnectSrc()}`,
      "frame-ancestors 'none'",
      "base-uri 'self'",
      "form-action 'self'",
      "object-src 'none'",
    ].join("; "),
  },
];

const nextConfig = {
  poweredByHeader: false,
  experimental: { proxyTimeout: 100_000 },
  async headers() {
    return [{ source: "/(.*)", headers: panelSecurityHeaders }];
  },
  async rewrites() {
    const backend = process.env.HOSTKIT_API_UPSTREAM;
    return backend
      ? [
          { source: "/api/:path*", destination: `${backend}/api/:path*` },
          { source: "/hooks/deploy/:token", destination: `${backend}/hooks/deploy/:token` },
          { source: "/llms.txt", destination: `${backend}/llms.txt` },
          { source: "/mcp", destination: `${backend}/mcp` },
        ]
      : [];
  },
};

export default nextConfig;
