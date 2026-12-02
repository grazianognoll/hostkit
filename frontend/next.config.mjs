/** @type {import('next').NextConfig} */
const nextConfig = {
  experimental: { proxyTimeout: 100_000 },
  async rewrites() {
    const backend = process.env.HOSTKIT_API_UPSTREAM;
    return backend
      ? [
          { source: "/api/:path*", destination: `${backend}/api/:path*` },
          { source: "/hooks/deploy/:token", destination: `${backend}/hooks/deploy/:token` },
          { source: "/llms.txt", destination: `${backend}/llms.txt` },
        ]
      : [];
  },
};

export default nextConfig;
