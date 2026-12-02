const states = {
  deleting: ["info", "Deleting"], deletion_failed: ["danger", "Deletion failed"], deleted: ["neutral", "Deleted"],
  provisioning: ["info", "Provisioning"], pending: ["info", "Pending"],
  queued: ["info", "Queued"], running: ["info", "Running"],
  active: ["success", "Active"], succeeded: ["success", "Succeeded"],
  verified: ["success", "Verified"], live: ["success", "Live"], ok: ["success", "OK"],
  success: ["success", "Success"], draft: ["neutral", "Not deployed"],
  timed_out: ["warning", "Timed out"], interrupted: ["warning", "Interrupted"], unavailable: ["warning", "Unavailable"],
  failed: ["danger", "Failed"], dead: ["danger", "Dead"], error: ["danger", "Error"],
  stopped: ["warning", "Stopped"], suspended: ["warning", "Suspended"],
  expired: ["warning", "Expired"], revoked: ["neutral", "Revoked"],
  inactive: ["neutral", "Inactive"], over_quota: ["warning", "Over quota"],
};

export function statusInfo(value) {
  const key = String(value ?? "").trim().toLowerCase();
  const [tone, label] = Object.hasOwn(states, key) ? states[key]
    : ["neutral", key ? key[0].toUpperCase() + key.slice(1).replace(/[_-]/g, " ") : "Unknown"];
  const icons = { info: "spinner", success: "check", warning: "warning", danger: "warning", neutral: "minus" };
  return { tone, label, icon: icons[tone], busy: tone === "info" };
}
