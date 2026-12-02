const numbers = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

export function formatBytes(value) {
  if (value == null || !Number.isFinite(value) || value < 0) return "—";
  const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let index = 0;
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024;
    index++;
  }
  return `${numbers.format(value)} ${units[index]}`;
}

export function formatMiB(value) {
  return value == null || !Number.isFinite(value) || value < 0 ? "—" : `${numbers.format(value)} MiB`;
}

export function formatDate(value, { relative = false, now = Date.now() } = {}) {
  const date = new Date(value);
  if (value == null || !Number.isFinite(date.getTime())) return "—";
  if (!relative) return new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(date);
  const seconds = (date.getTime() - now) / 1000;
  const [unit, divisor] = [["year", 31536000], ["month", 2592000], ["week", 604800],
    ["day", 86400], ["hour", 3600], ["minute", 60], ["second", 1]]
    .find(([, size]) => Math.abs(seconds) >= size) || ["second", 1];
  return new Intl.RelativeTimeFormat(undefined, { numeric: "auto" }).format(Math.round(seconds / divisor), unit);
}

export function formatMoney(minorUnits, currency) {
  try {
    if (!Number.isFinite(minorUnits)) return "—";
    const formatter = new Intl.NumberFormat(undefined, { style: "currency", currency });
    return formatter.format(minorUnits / 10 ** formatter.resolvedOptions().maximumFractionDigits);
  } catch { return "—"; }
}

export function pluralize(count, singular, plural = singular + "s") {
  return `${count} ${count === 1 ? singular : plural}`;
}
