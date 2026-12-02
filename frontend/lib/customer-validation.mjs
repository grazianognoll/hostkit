const hostnameLabel = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i;
const localPart = /^[a-z0-9_+%-]+(?:\.[a-z0-9_+%-]+)*$/i;
const sshKey = /^(ssh-(rsa|ed25519)|ecdsa-sha2-nistp(256|384|521))\s+[A-Za-z0-9+/=]+(?:\s+.*)?$/;
const byteLength = (value) => new TextEncoder().encode(value).length;

export function hostnameError(name, { verification = false } = {}) {
  if (verification && name.length + "_hostkit-challenge.".length > 253) return "This hostname is too long for its verification record.";
  return name.length <= 253 && name.includes(".") && name.split(".").every((label) => hostnameLabel.test(label))
    ? "" : "Enter a hostname such as example.com. Start and end each label with a letter or number.";
}

export function siteNameError(value) {
  const name = value.trim();
  return name && byteLength(name) <= 128 && ![".", ".."].includes(name) && !/[/\\\p{Cc}]/u.test(name)
    ? "" : "Enter a site name of up to 128 bytes without slashes or control characters.";
}

export function mailboxNameError(value) {
  const name = value.trim();
  return name.length <= 64 && localPart.test(name)
    ? "" : "Use up to 64 letters, numbers, or these symbols: _ + % - and single dots between characters.";
}

export function passwordError(value, minimum, { trim = false, singleLine = false, max = Infinity } = {}) {
  if (byteLength(trim ? value.trim() : value) < minimum) return `Use at least ${minimum} characters.`;
  if (byteLength(value) > max) return `Use at most ${max} bytes.`;
  if (singleLine && /[\r\n]/.test(value)) return "Remove line breaks.";
  if ((singleLine || max !== Infinity) && value.includes("\0")) return "Remove null characters.";
  return "";
}

export function sshKeyError(value) {
  return sshKey.test(value.trim()) ? "" : "Paste a public key starting with ssh-ed25519, ssh-rsa, or ecdsa-sha2.";
}

export function forwardingError(value, source = false) {
  const addresses = source ? [value.trim()] : value.trim().split(",").map((part) => part.trimStart());
  return addresses.every((address) => {
    const at = address.lastIndexOf("@");
    const local = address.slice(0, at);
    return at >= 0 && !/\p{Cc}/u.test(address) && !hostnameError(address.slice(at + 1))
      && ((source && !local) || /^[^\s@<>]+$/.test(local) || /^"(?:[^"\\]|\\.)+"$/.test(local));
  }) ? "" : source ? "Enter a full email address or a catch-all such as @example.com."
    : "Enter one or more full email addresses separated by commas.";
}

export function databaseNameError(value, engine, kind, prefix = "") {
  const name = value.trim().toLowerCase();
  const maximum = (engine === "postgres" ? 63 : kind === "user" ? 32 : 64) - prefix.length;
  return /^[a-z0-9_]+$/.test(name) && name.length <= maximum
    ? "" : `Use up to ${maximum} letters, numbers, or underscores after the account prefix.`;
}
