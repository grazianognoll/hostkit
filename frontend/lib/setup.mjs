export const integrations = [
  {
    id: "smtp", name: "System email (SMTP)", test: "SMTP",
    description: "Send password resets, customer invite links, and backup/health alerts.",
    fields: [["HOSTKIT_SMTP_HOST", "SMTP host"], ["HOSTKIT_SMTP_USERNAME", "Username"],
      ["HOSTKIT_SMTP_PASSWORD", "Password", "password"], ["HOSTKIT_SMTP_FROM", "From address", "email"]],
  },
  {
    id: "mail", name: "Customer email & webmail", test: "hostnames",
    description: "Let customers create @theirdomain.com mailboxes and sign in to webmail.",
    fields: [["HOSTKIT_MAIL_HOST", "Mail server hostname", "text", "mail.yourdomain.com"],
      ["HOSTKIT_WEBMAIL_HOST", "Webmail hostname", "text", "webmail.yourdomain.com"]],
  },
  {
    id: "cloudflare", name: "Automatic DNS (Cloudflare)", test: "Cloudflare",
    description: "Auto-create DNS records for new customer domains and cPanel cutovers.",
    fields: [["HOSTKIT_CLOUDFLARE_TOKEN", "API token", "password"]],
  },
  {
    id: "stripe", name: "Paid plans & billing (Stripe)", test: "Stripe",
    description: "Charge customers for hosting plans through HostKit. Skip if you don't bill through HostKit.",
    fields: [["STRIPE_SECRET_KEY", "Secret key", "password"], ["STRIPE_WEBHOOK_SECRET", "Webhook signing secret", "password"]],
  },
  {
    id: "s3", name: "Offsite backups (S3-compatible)", test: "S3",
    description: "Copy daily backups to AWS S3, Cloudflare R2, or Backblaze B2 in addition to local disk.",
    fields: [["BACKUP_S3_ENDPOINT", "Endpoint", "url"], ["BACKUP_S3_BUCKET", "Bucket"],
      ["BACKUP_S3_ACCESS_KEY", "Access key", "password"], ["BACKUP_S3_SECRET_KEY", "Secret key", "password"]],
  },
];

export function selectedValues(enabled, values) {
  return Object.fromEntries(integrations.filter(({ id }) => enabled[id])
    .flatMap(({ fields }) => fields.filter(([key]) => values[key]?.trim()).map(([key]) => [key, values[key]])));
}

export function webhookURL(host) {
  const name = host.trim();
  return `https://${name.includes(":") ? "[" + name + "]" : name}/api/billing/stripe/webhook`;
}

export function diskMiB(gb) {
  return Math.round(Number(gb) * 1024);
}
