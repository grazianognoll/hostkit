import { wholeNumber } from "./admin-data.mjs";

const bounds = {
  max_sites: [0, 256], max_cron_jobs: [0, 1000], max_domains: [0, 100000], max_databases: [0, 100000],
  max_database_users: [0, 100000], max_database_size_mb: [1, 1000000], max_mailboxes: [0, 2147483647],
  mailcow_mailboxes: [0, 100000], mailcow_mailbox_quota_mb: [0, 1000000], mailcow_quota_mb: [0, 1000000],
  mailcow_aliases: [0, 100000], max_disk_mb: [1, 1048576], max_cpu_cores: [1, 128],
  max_memory_mb: [16, 262144], max_pids: [16, 4096], total_cpu_cores: [1, 128],
  total_memory_mb: [16, 262144], total_pids: [16, 4096], backup_interval_days: [1, 30],
  backup_start_minute_utc: [0, 1439], backup_window_minutes: [1, 1440],
  backup_keep_daily: [1, 365], backup_keep_weekly: [0, 365], backup_keep_monthly: [0, 365],
};

export function limitError(key, value, optional = false) {
  if (optional && value === "") return "";
  const [min, max] = bounds[key] ?? [0, Number.MAX_SAFE_INTEGER];
  return wholeNumber(value, { min, max }) ? "" : `Enter a whole number from ${min} to ${max}.`;
}

export function validatePlan(form, limits) {
  const errors = {};
  if (!form.get("name")?.trim()) errors.name = "Enter a plan name.";
  if (!/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(form.get("slug") ?? "")) errors.slug = "Use lowercase letters, digits and single hyphens.";
  if (!/^[A-Z]{3}$/.test(form.get("currency") ?? "")) errors.currency = "Enter a three-letter currency code.";
  if (!/^\d+(\.\d{1,3})?$/.test(String(form.get("price") ?? form.get("price_cents") ?? ""))) errors.price_cents = "Enter a price of zero or more.";
  if (form.get("stripe_price_id") && !/^price_[A-Za-z0-9]+$/.test(form.get("stripe_price_id"))) errors.stripe_price_id = "Enter a Stripe price ID beginning with price_.";
  for (const key of limits) {
    const message = limitError(key, form.get(key) ?? "");
    if (message) errors[key] = message;
  }
  return errors;
}
