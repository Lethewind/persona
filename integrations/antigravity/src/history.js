// Full-catalog history enumeration helpers for the Antigravity CLI (`agy`) and Antigravity Desktop
// (`antigravity-desktop`) companions. The live list is bounded by rt.recent (7/14 days, 80 rows) and skips
// archived conversations; driver.listHistory instead scans every conversation on disk and lets the shared
// runtime-sdk `rt.history` helper apply the window, ordering and cursor paging (docs/integrations/runtimes.md
// "History"). Every timestamp here is a real disk/metadata/step time: this module never stamps a historical row
// with Date.now().

import { readdirSync, statSync } from "node:fs";
import { join } from "node:path";

// Antigravity conversation ids are lowercase UUIDs (the CLI's brain directories and the Desktop's cascade ids).
export const AGY_CONVERSATION_ID = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

// historyMs normalizes an RFC 3339 string, a Date or a Unix ms number to Unix milliseconds. It returns 0 for
// missing, garbage or implausible values (including the year-0000/0001 timestamps some native records carry, and
// the space-separated Go zero form "0001-01-01 00:00:00+00:00" that V8's legacy Date.parse mis-reads as 2001).
// Input is trimmed first so leading whitespace cannot bypass the zero-year prefix guard.
export function historyMs(value) {
  if (value instanceof Date) {
    const t = value.getTime();
    return Number.isFinite(t) && t > 0 && t <= 8.64e15 ? t : 0;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) && value > 0 && value <= 8.64e15 ? value : 0;
  }
  if (typeof value === "string") {
    const s = value.trim();
    if (s && !/^000[01]-/.test(s)) {
      const t = Date.parse(s);
      return Number.isFinite(t) && t > 0 && t <= 8.64e15 ? t : 0;
    }
  }
  return 0;
}

// fileMtimeMs returns a file's mtime in Unix ms, or 0 when the file is absent or unreadable.
export function fileMtimeMs(path) {
  try {
    return statSync(path).mtimeMs || 0;
  } catch {
    return 0;
  }
}

// scanBrainIds lists the UUID-named directories under <root>/brain. A missing brain root (a fresh install or a
// companion that has never run) is an empty catalog, not a failure; any other read error (for example `brain`
// being a file) is thrown so the caller can answer complete:false instead of claiming the window is fully listed.
export function scanBrainIds(brainRoot) {
  let entries;
  try {
    entries = readdirSync(brainRoot, { withFileTypes: true });
  } catch (err) {
    if (err?.code === "ENOENT") return [];
    throw err;
  }
  const ids = [];
  for (const entry of entries) {
    if (entry.isDirectory() && AGY_CONVERSATION_ID.test(entry.name)) {
      ids.push(entry.name);
    }
  }
  return ids;
}

// desktopDiskMs is the newest real time observable for one Desktop conversation: its brain transcript logs' mtimes
// plus the hub conversation/trajectory timestamps the caller parsed. Returns 0 when no time source is readable.
export function desktopDiskMs(base, rawId, hubTimes = []) {
  const logs = join(base, "brain", rawId, ".system_generated", "logs");
  return Math.max(
    ...hubTimes.map(historyMs),
    fileMtimeMs(join(logs, "transcript_full.jsonl")),
    fileMtimeMs(join(logs, "transcript.jsonl")),
  );
}
