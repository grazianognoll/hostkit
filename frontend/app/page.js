import Link from "next/link";
import { AppShell } from "../components/layout/app-shell";
import { Badge } from "../components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";

const links = [
  { href: "/login", title: "Login", copy: "Authenticate and trigger passkey/TOTP MFA." },
  { href: "/mfa/totp", title: "TOTP Setup", copy: "Enroll and verify one-time codes." },
  { href: "/mfa/passkey", title: "Passkey Setup", copy: "Run full WebAuthn registration flow." },
  { href: "/settings/access", title: "Access Settings", copy: "Manage SFTP password mode and SSH keys." },
  { href: "/sites/domains", title: "Sites & Domains", copy: "Create sites, attach domains, and run DNS checks." },
  { href: "/email/forwarding", title: "Email Forwarding", copy: "Configure email forwarding rules via the mail server." },
  { href: "/admin/jobs", title: "Admin Jobs", copy: "Queue agent actions and inspect lifecycle status." }
];

export default function HomePage() {
  return (
    <AppShell
      title="HostKit Control Surface"
      subtitle="A local-first cockpit for auth, access, and infrastructure jobs."
    >
      <div style={{ marginBottom: "1rem", display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
        <Badge>Milestone 3 Ready</Badge>
        <Badge variant="warning">Local Stack</Badge>
      </div>
      <div className="grid-2">
        {links.map((item) => (
          <Card key={item.href}>
            <CardHeader>
              <CardTitle>{item.title}</CardTitle>
              <CardDescription>{item.copy}</CardDescription>
            </CardHeader>
            <CardContent>
              <Link href={item.href}>Open →</Link>
            </CardContent>
          </Card>
        ))}
      </div>
    </AppShell>
  );
}
