import { ephemeralChat, expiredChat, onEphemeralEnd } from "./ephemeral-chat";
// The input reads the same draft before, during and after an upload. Keeping this store synchronous
// lets the composer restore tiles and guard Send without loading the upload queue on first paint.
import { useEffect, useSyncExternalStore } from "react";
import { credentialOwner, onCredentialChange } from "./api";
import { conversationDeletionScope, conversationKeyDeleted, onConversationDeleted } from "./conversation-deleted";
import { FILE_RE } from "./compatibility";
import type { AttachedFile } from "./turns";
import { MountReferences } from "./mount-references";
import { registerSignInPreserver } from "./sign-in-preservation";
import { credentialChangeTracker } from "./credential-change";

/** How many files one message takes. */
export const MAX_FILES = 10;

export interface ComposerFile {
  id: string;
  name: string;
  size: number;
  sent: number;
  state: "waiting" | "compressing" | "uploading" | "ready" | "failed";
  /** Local video compression progress (0..1) while `state === "compressing"`. */
  progress?: number;
  /** Why it did not get there (failed). */
  error?: string;
  /** The retained error tile has no Blob; the retry action must ask the user to choose the file again. */
  needsFile?: boolean;
  /** Set once it is on the machine: what the message carries. */
  file?: AttachedFile;
}

interface Job {
  key: string;
  owner: string;
  mid: string;
  blob?: File;
  /** Compressed local copy held until upload succeeds, cancels, or is evicted; original `blob` stays intact. */
  prepared?: File;
  /** Duration in seconds for a prepared video, if known. */
  duration?: number;
  /** Cleans up any temporary OPFS copy produced during local compression. */
  cleanup?: () => Promise<void> | void;
  dest?: string;
  ctl?: AbortController;
  /** Only a queued file can release an upload slot. Ready or restored tiles need no uploader. */
  pump: (key: string) => void;
}

const lists = new Map<string, ComposerFile[]>();
const jobs = new Map<string, Job>();
const owners = new Map<string, string>();
const loaded = new Set<string>();
const STORAGE_PREFIX = "composer-files:";
const currentOwner = () => {
  let owner = "";
  try { owner = typeof localStorage === "undefined" ? "" : credentialOwner(); } catch { owner = ""; }
  return JSON.stringify([owner, conversationDeletionScope()]);
};
const listeners = new Set<() => void>();
const mounted = new MountReferences();
const EMPTY: ComposerFile[] = [];
let seq = 0;
const nextId = () => `f${++seq}`;

function emit() {
  listeners.forEach((l) => l());
}

function persist(key: string, list: readonly ComposerFile[]) {
  if (ephemeralChat(key)) return;
  try {
    const ready = list.filter((file) => file.file).map((file) => ({ ...file, state: "ready" as const }));
    const storageKey = STORAGE_PREFIX + key;
    if (ready.length) localStorage.setItem(storageKey, JSON.stringify(ready));
    else localStorage.removeItem(storageKey);
  } catch {
    // Storage may be unavailable or full; the current page's tiles and the sign-in work check still protect them.
  }
}

function set(key: string, list: ComposerFile[]) {
  if (expiredChat(key) || conversationKeyDeleted(key)) list = [];
  loaded.add(key);
  if (list.length) { lists.set(key, list); owners.set(key, currentOwner()); }
  else { lists.delete(key); owners.delete(key); }
  persist(key, list);
  emit();
}

function parseStoredReadyFiles(raw: string | null): ComposerFile[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter((file): file is ComposerFile => Boolean(file && typeof file === "object" && file.file && typeof file.id === "string"))
      .map((file) => ({ ...file, state: "ready" as const }));
  } catch {
    // Ignore an unreadable draft index; file sending continues to work with the live store.
    return [];
  }
}

// Jobs are indexed by ID across all conversations. Keep their IDs stable and remap only incoming tiles.
function mergeReady(local: ComposerFile[], raw: string | null): ComposerFile[] {
  const ready = parseStoredReadyFiles(raw);
  for (const { id } of ready) {
    const match = /^f(\d{1,15})$/.exec(id);
    if (match) seq = Math.max(seq, Number(match[1]));
  }
  const used = new Set(local.map((file) => file.id));
  for (const file of ready) {
    if (jobs.has(file.id) || used.has(file.id)) file.id = nextId();
    used.add(file.id);
  }
  return [...local, ...ready];
}

function load(key: string) {
  if (ephemeralChat(key) || loaded.has(key)) return;
  loaded.add(key);
  try {
    const ready = mergeReady([], localStorage.getItem(STORAGE_PREFIX + key));
    if (ready.length) { lists.set(key, ready); owners.set(key, currentOwner()); }
  } catch {
    // Ignore an unreadable draft index; file sending continues to work with the live store.
  }
}

function syncStoredDraft(key: string, raw: string | null) {
  const owner = currentOwner();
  const local = owners.get(key) === owner ? lists.get(key)?.filter((f) => !f.file) ?? [] : [];
  const combined = conversationKeyDeleted(key) ? [] : mergeReady(local, raw);
  if (combined.length) {
    lists.set(key, combined);
    owners.set(key, owner);
  } else {
    lists.delete(key);
    owners.delete(key);
    loaded.delete(key);
  }
}

function handleStorage(event: StorageEvent) {
  if (event.key !== null && !event.key.startsWith(STORAGE_PREFIX)) return;
  try {
    if (event.storageArea && event.storageArea !== localStorage) return;
    if (event.key === null) {
      // clear() only affects persisted tiles. A live upload still owns its slot.
      for (const key of loaded) {
        if (!ephemeralChat(key)) syncStoredDraft(key, null);
      }
    } else {
      const key = event.key.slice(STORAGE_PREFIX.length);
      if (ephemeralChat(key) || !loaded.has(key)) return;
      // A later edit may already have superseded this queued event.
      const raw = event.storageArea ? event.storageArea.getItem(event.key) : event.newValue;
      syncStoredDraft(key, raw);
    }
  } catch {
    // Browser policy can block the localStorage getter or a read.
    return;
  }
  emit();
}

if (typeof window !== "undefined") {
  window.addEventListener("storage", handleStorage);
}

function update(key: string, id: string, change: Partial<ComposerFile>) {
  const list = lists.get(key);
  if (!list?.some((f) => f.id === id)) return;
  set(key, list.map((f) => (f.id === id ? { ...f, ...change } : f)));
}

/** Shared with the uploader, which is reached only through the picker or a file tile. */
export const uploadState = {
  jobs, currentOwner, mounted, nextId, set, update,
  isFailed: (key: string, id: string) => lists.get(key)?.some((file) => file.id === id && file.state === "failed"),
  hasCompressing: () => [...lists.values()].some((list) => list.some((file) => file.state === "compressing")),
  waitingKeys: () => [...lists.entries()].filter(([, list]) => list.some((file) => file.state === "waiting")).map(([key]) => key),
};

export function getComposerFiles(key: string): ComposerFile[] {
  load(key);
  return !conversationKeyDeleted(key) && owners.get(key) === currentOwner() ? lists.get(key) ?? EMPTY : EMPTY;
}

export function useComposerFiles(key: string): ComposerFile[] {
  useEffect(() => {
    mounted.retain(key);
    return () => { mounted.release(key); };
  }, [key]);
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => getComposerFiles(key),
    () => getComposerFiles(key),
  );
}

/** The files on the machine, in the order picked: what the message carries. */
export function readyFiles(key: string): AttachedFile[] {
  return getComposerFiles(key).flatMap((f) => (f.file ? [f.file] : []));
}

/** True while a file tile is queued, compressing locally, or uploading. */
export function isComposerFileBusy(file: Pick<ComposerFile, "state">): boolean {
  return file.state === "waiting" || file.state === "compressing" || file.state === "uploading";
}

/** One still on its way: the message waits for it. */
export function filesBusy(key: string): boolean {
  return getComposerFiles(key).some(isComposerFileBusy);
}

/** Cancels one on its way, or takes it off the message. */
export function removeFile(key: string, id: string) {
  const job = jobs.get(id);
  job?.ctl?.abort();
  const cleanup = job?.cleanup;
  if (job) {
    job.cleanup = undefined;
    job.prepared = undefined;
  }
  jobs.delete(id);
  void cleanup?.();
  set(key, getComposerFiles(key).filter((f) => f.id !== id));
  job?.pump(key);
}

/** The message went with the ready ones; a failed one stays to try again or remove. */
export function takeReadyFiles(key: string): AttachedFile[] {
  const list = getComposerFiles(key);
  const ready = list.filter((f) => f.file);
  ready.forEach((f) => jobs.delete(f.id));
  if (ready.length) set(key, list.filter((f) => !f.file));
  return ready.map((f) => f.file!);
}

/** Files already on the machine, ready tiles again (a send that did not go, a queued message taken back), as many as
 *  fit; returns the ones that did not. */
export function restoreFiles(key: string, files: AttachedFile[]): AttachedFile[] {
  if (conversationKeyDeleted(key)) return files;
  const room = Math.max(0, MAX_FILES - getComposerFiles(key).length);
  const back = files.slice(0, room).map((file) => ({ id: nextId(), name: file.name, size: file.size ?? 0, sent: file.size ?? 0, state: "ready" as const, file }));
  if (back.length) set(key, [...back, ...getComposerFiles(key)]);
  return files.slice(room);
}

/** The words of a message whose `<persona-file>` tags were taken out, and those files (an edit of the last message). */
export function splitFileTags(text: string): { text: string; files: AttachedFile[] } {
  const files: AttachedFile[] = [];
  const rest = text.replace(FILE_RE, (_, attrs: string) => {
    const a: Record<string, string> = {};
    for (const m of attrs.matchAll(/(\w+)="([^"]*)"/g)) a[m[1]] = unescapeAttr(m[2]);
    if (!a.path) return "";
    const num = (v?: string) => (v !== undefined && Number.isFinite(Number(v)) ? Number(v) : undefined);
    files.push({ kind: a.kind || "file", path: a.path, name: a.name || a.path.split("/").pop() || a.path, size: num(a.size), duration: num(a.duration) });
    return "\n";
  });
  return { text: files.length ? rest.trim() : text, files };
}

function escAttr(s: string) {
  return s.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function unescapeAttr(s: string) {
  return s.replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
}

/** `<persona-file kind="file" path="…" name="…" size="…"/>`, as the phone writes it (iOS AttachedFile.xml). */
export function fileXML(f: AttachedFile): string {
  const d = f.duration !== undefined ? ` duration="${f.duration.toFixed(1)}"` : "";
  return `<persona-file kind="${escAttr(f.kind)}" path="${escAttr(f.path)}" name="${escAttr(f.name)}" size="${f.size ?? 0}"${d}/>`;
}

/** The message to send: what was typed, then a tag per file after a blank line. */
export function withFiles(text: string, files: AttachedFile[]): string {
  return files.length ? `${text}\n\n${files.map(fileXML).join("\n")}` : text;
}

// Retire the picked blobs as well as their tiles; an ignored abort must not restore the old conversation.
function clearDraftKey(key: string) {
  for (const [id, job] of jobs) {
    if (job.key === key) {
      job.ctl?.abort();
      const cleanup = job.cleanup;
      job.cleanup = undefined;
      job.prepared = undefined;
      jobs.delete(id);
      void cleanup?.();
    }
  }
  set(key, []);
  loaded.delete(key);
}
onConversationDeleted((mid, sid) => clearDraftKey(`${mid}/${sid}`));
onEphemeralEnd(clearDraftKey);
const noteCredentialPublication = credentialChangeTracker();
onCredentialChange(() => {
  const changed = noteCredentialPublication();
  // Restoring the saved credential on a non-main route does not change the token/epoch; stored tiles must survive.
  if (!changed) return;
  for (const job of jobs.values()) {
    job.ctl?.abort();
    const cleanup = job.cleanup;
    job.cleanup = undefined;
    job.prepared = undefined;
    void cleanup?.();
  }
  jobs.clear(); lists.clear(); owners.clear(); loaded.clear(); emit();
  try {
    for (let i = localStorage.length - 1; i >= 0; i--) {
      const key = localStorage.key(i);
      if (key?.startsWith(STORAGE_PREFIX)) localStorage.removeItem(key);
    }
  } catch {
    // Storage may be unavailable; the in-memory private tiles are already cleared.
  }
});

registerSignInPreserver({
  flush() {
    for (const [key, list] of lists) persist(key, list);
  },
  hasWork() {
    if (lists.size) return true;
    if (typeof localStorage === "undefined") return false;
    try {
      for (let i = 0; i < localStorage.length; i++) {
        if (localStorage.key(i)?.startsWith(STORAGE_PREFIX)) return true;
      }
    } catch {
      return true;
    }
    return false;
  },
});
