export function groupSnapshots(snapshots) {
  const groups = new Map();
  for (const snapshot of snapshots) {
    const tag = snapshot.tags?.[0] || "";
    const separator = tag.indexOf(":");
    const kind = separator < 0 ? "other" : tag.slice(0, separator);
    const name = separator < 0 ? tag : tag.slice(separator + 1);
    if (!groups.has(kind)) groups.set(kind, []);
    groups.get(kind).push({ ...snapshot, name });
  }
  return groups;
}
