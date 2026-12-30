// @vitest-environment jsdom
// A composer's files (#8361): uploaded three at a time, ready ones go with the message as tags after the words, a
// failed one stays to retry, an older hub's refusal of dest=attachment falls back to the temp directory.
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { clearConversationDeletions, rememberConversationDeleted } from "./conversation-deleted";
import { parseUserText } from "./turns";
import { VideoCompressError } from "./video-compress";

type Upload = { name: string; file: File; dest?: string; resolve: (v: { path: string; name: string; size: number }) => void; reject: (e: unknown) => void };
type CompressJob = {
  file: File;
  signal?: AbortSignal;
  onProgress?: (p: number) => void;
  resolve: (v: { file: File; duration?: number; compressed: boolean; cleanup: () => Promise<void> }) => void;
  reject: (e: unknown) => void;
};
const uploads: Upload[] = [];
const compressions: CompressJob[] = [];
const features: string[] = [];

vi.mock("./file-ops", () => ({
  uploadAttachment: (_mid: string, file: File, opts: { dest?: string }) =>
    new Promise((resolve, reject) => uploads.push({ name: file.name, file, dest: opts.dest, resolve, reject })),
}));
vi.mock("./video-compress", async (original) => {
  const actual = await original<typeof import("./video-compress")>();
  return {
    ...actual,
    compressVideoFile: (file: File, opts?: { signal?: AbortSignal; onProgress?: (p: number) => void }) =>
      new Promise((resolve, reject) => {
        if (opts?.signal?.aborted) {
          reject(new DOMException("aborted", "AbortError"));
          return;
        }
        compressions.push({ file, signal: opts?.signal, onProgress: opts?.onProgress, resolve, reject });
      }),
  };
});
vi.mock("./store", () => ({ getState: () => ({ features }) }));
vi.mock("../ui/atoms", () => ({ toast: vi.fn() }));

const {
  addFiles, fileDestination, fileXML, filesBusy, getComposerFiles, MAX_FILES, readyFiles, removeFile, restoreFiles, retryFile,
  splitFileTags, takeReadyFiles, TOGETHER, trimFailedFileJobs, useComposerFiles, withFiles,
} = await import("./composer-files");

const file = (name: string, size = 7, type = "") => new File([new Uint8Array(size)], name, type ? { type } : undefined);
const sizedFile = (name: string, size: number, type = "") => {
  const f = new File([new Uint8Array(8)], name, type ? { type } : undefined);
  Object.defineProperty(f, "size", { value: size });
  return f;
};
// a few turns of the event loop: the upload code is imported on first use, then each upload settles
const settle = async () => {
  for (let i = 0; i < 20; i++) await new Promise((r) => setTimeout(r, 0));
};
let n = 0;
let key = "";

// the composer imports the upload code on first use: loaded here once, so each test waits only for its own uploads
beforeAll(async () => {
  await import("./file-ops");
});

beforeEach(() => {
  clearConversationDeletions();
  uploads.length = 0;
  compressions.length = 0;
  features.length = 0;
  key = `m/s${++n}`;
});

afterEach(() => getComposerFiles(key).forEach((f) => removeFile(key, f.id)));

describe("composer files", () => {
  it("writes the words as typed, then a tag per file, which the chat reads back as cards", () => {
    const files = [
      { kind: "file", path: "/home/me/.persona/uploads/2026-11-15/q3 report.pdf", name: "q3 report.pdf", size: 2411724 },
      { kind: "file", path: "/home/me/.persona/uploads/2026-11-15/a&b.xlsx", name: "a&b.xlsx", size: 86 },
    ];
    const typed = "Compare these, the third quarter first";
    const message = withFiles(typed, files);
    expect(message).toBe(`${typed}\n\n${fileXML(files[0])}\n${fileXML(files[1])}`);
    expect(fileXML(files[1])).toBe('<persona-file kind="file" path="/home/me/.persona/uploads/2026-11-15/a&amp;b.xlsx" name="a&amp;b.xlsx" size="86"/>');
    const read = parseUserText(message);
    expect(read.text).toBe(typed);
    expect(read.files).toEqual(files.map((f) => ({ ...f, duration: undefined })));
    expect(splitFileTags(message)).toEqual({ text: typed, files: read.files });
    expect(withFiles(typed, [])).toBe(typed);
  });

  it("keeps files where the hub can, or may, and a health conversation's in its reports", () => {
    expect(fileDestination(undefined, ["file_upload", "upload_attachment"])).toBe("attachment");
    expect(fileDestination(undefined, [])).toBe("attachment");
    expect(fileDestination(undefined, ["file_upload"])).toBeUndefined();
    expect(fileDestination("health", ["upload_attachment"])).toBe("health");
  });

  it("uploads three at a time, the rest waiting, and hands the ready ones to the message", async () => {
    features.push("file_upload", "upload_attachment");
    addFiles(key, "m", ["a.pdf", "b.xlsx", "c.zip", "d.docx"].map((x) => file(x)));
    await settle(); // the upload code is loaded on first use
    expect(uploads.map((u) => u.name)).toEqual(["a.pdf", "b.xlsx", "c.zip"]);
    expect(uploads.every((u) => u.dest === "attachment")).toBe(true);
    expect(getComposerFiles(key).map((f) => f.state)).toEqual(["uploading", "uploading", "uploading", "waiting"]);
    expect(filesBusy(key)).toBe(true);
    uploads[0].resolve({ path: "/u/a.pdf", name: "a.pdf", size: 7 });
    await settle();
    expect(uploads.map((u) => u.name)).toEqual(["a.pdf", "b.xlsx", "c.zip", "d.docx"]);
    for (const u of uploads.slice(1)) u.resolve({ path: `/u/${u.name}`, name: u.name, size: 7 });
    await settle();
    expect(filesBusy(key)).toBe(false);
    expect(readyFiles(key).map((f) => f.path)).toEqual(["/u/a.pdf", "/u/b.xlsx", "/u/c.zip", "/u/d.docx"]);
    expect(takeReadyFiles(key)).toHaveLength(4);
    expect(getComposerFiles(key)).toEqual([]);
  });

  it("frees an upload slot immediately on cancellation and ignores late completion", async () => {
    addFiles(key, "m", ["a.txt", "b.txt", "c.txt", "d.txt"].map((name) => file(name)));
    await settle();
    const [first, , , waiting] = getComposerFiles(key);
    expect(waiting.state).toBe("waiting");
    removeFile(key, first.id);
    expect(getComposerFiles(key).find((f) => f.id === waiting.id)?.state).toBe("uploading");
    uploads[0].resolve({ path: "/synthetic/a.txt", name: "a.txt", size: 7 });
    await settle();
    expect(uploads.map((u) => u.name)).toEqual(["a.txt", "b.txt", "c.txt", "d.txt"]);
    expect(getComposerFiles(key).map((f) => f.name)).toEqual(["b.txt", "c.txt", "d.txt"]);
    expect(readyFiles(key)).toEqual([]);
  });

  it("keeps a failed one to try again, and goes to the temp directory when an older hub refuses dest=attachment", async () => {
    addFiles(key, "m", [file("a.pdf"), file("b.pdf")]);
    await settle();
    uploads[0].reject(new ApiError(500, "no space left on device", {}));
    uploads[1].reject(new ApiError(400, "unknown dest", {}));
    await settle();
    expect(uploads[2]).toMatchObject({ name: "b.pdf", dest: undefined });
    uploads[2].resolve({ path: "/tmp/b-20261115-101010.pdf", name: "b-20261115-101010.pdf", size: 7 });
    await settle();
    const [a, b] = getComposerFiles(key);
    expect(a.state).toBe("failed");
    expect(b.file).toMatchObject({ path: "/tmp/b-20261115-101010.pdf", name: "b.pdf" });
    retryFile(key, a.id);
    expect(getComposerFiles(key)[0].state).toBe("uploading");
    await settle();
    uploads[3].resolve({ path: "/u/a.pdf", name: "a.pdf", size: 7 });
    await settle();
    expect(readyFiles(key).map((f) => f.name)).toEqual(["a.pdf", "b.pdf"]);
  });

  it("takes at most ten, refuses non-video files over 200 MB, and puts back as many as fit", async () => {
    const big = sizedFile("big.zip", 300 * 1024 * 1024, "application/zip");
    const r = addFiles(key, "m", [big, ...Array.from({ length: 11 }, (_, i) => file(`${i}.txt`))]);
    expect(r.tooBig).toEqual(["big.zip"]);
    expect(r.tooMany).toBe(2);
    expect(getComposerFiles(key)).toHaveLength(MAX_FILES - 1);
    await settle();
    expect(uploads).toHaveLength(TOGETHER);
    const left = restoreFiles(key, [{ kind: "file", path: "/u/x", name: "x" }, { kind: "file", path: "/u/y", name: "y" }]);
    expect(left.map((f) => f.name)).toEqual(["y"]);
    expect(getComposerFiles(key)).toHaveLength(MAX_FILES);
  });

  it("compresses oversized videos locally, reports progress, preserves originals, and cleans up after upload", async () => {
    const original = sizedFile("demo.mov", 250 * 1024 * 1024, "video/quicktime");
    const compressed = new File([new Uint8Array(4096)], "demo.mp4", { type: "video/mp4" });
    const cleanup = vi.fn(async () => {});
    const r = addFiles(key, "m", [original]);
    expect(r).toEqual({ tooMany: 0, tooBig: [] });
    expect(getComposerFiles(key)[0]).toMatchObject({ name: "demo.mov", state: "compressing", progress: 0 });
    expect(filesBusy(key)).toBe(true);

    await settle();
    expect(compressions).toHaveLength(1);
    expect(compressions[0].file).toBe(original);
    expect(uploads).toHaveLength(0);

    compressions[0].onProgress?.(0.5);
    expect(getComposerFiles(key)[0]).toMatchObject({ state: "compressing", progress: 0.5 });

    compressions[0].resolve({ file: compressed, duration: 12.4, compressed: true, cleanup });
    await settle();
    expect(uploads).toHaveLength(1);
    expect(uploads[0].file).toBe(compressed);
    expect(uploads[0].name).toBe("demo.mp4");
    expect(getComposerFiles(key)[0]).toMatchObject({ name: "demo.mp4", size: 4096, state: "uploading" });
    expect(cleanup).not.toHaveBeenCalled();

    uploads[0].resolve({ path: "/u/demo.mp4", name: "demo.mp4", size: 4096 });
    await settle();
    expect(cleanup).toHaveBeenCalledTimes(1);
    expect(original.name).toBe("demo.mov");
    expect(readyFiles(key)).toEqual([{ kind: "video", path: "/u/demo.mp4", name: "demo.mp4", size: 4096, duration: 12.4 }]);
  });

  it("passes through videos within 200 MB directly to upload without compression", async () => {
    const small = file("short.mp4", 1024, "video/mp4");
    addFiles(key, "m", [small]);
    await settle();
    expect(compressions).toHaveLength(0);
    expect(uploads).toHaveLength(1);
    expect(uploads[0].file).toBe(small);
    uploads[0].resolve({ path: "/u/short.mp4", name: "short.mp4", size: 1024 });
    await settle();
    expect(readyFiles(key)).toEqual([{ kind: "video", path: "/u/short.mp4", name: "short.mp4", size: 1024 }]);
  });

  it("serializes video compression, aborts and cleans up on cancel, and starts the next queued video", async () => {
    const first = sizedFile("a.mov", 240 * 1024 * 1024, "video/quicktime");
    const second = sizedFile("b.mp4", 260 * 1024 * 1024, "video/mp4");
    addFiles(key, "m", [first, second]);
    await settle();
    expect(getComposerFiles(key).map((f) => f.state)).toEqual(["compressing", "waiting"]);
    expect(compressions).toHaveLength(1);

    const [firstTile] = getComposerFiles(key);
    const lateCleanup = vi.fn(async () => {});
    removeFile(key, firstTile.id);
    expect(compressions[0].signal?.aborted).toBe(true);

    // A late resolution after cancellation must immediately clean up and never upload.
    compressions[0].resolve({ file: new File([new Uint8Array(64)], "a.mp4", { type: "video/mp4" }), compressed: true, cleanup: lateCleanup });
    await settle();
    expect(lateCleanup).toHaveBeenCalledTimes(1);
    expect(uploads).toHaveLength(0);
    expect(compressions).toHaveLength(2);
    expect(compressions[1].file).toBe(second);
    expect(getComposerFiles(key)).toMatchObject([{ name: "b.mp4", state: "compressing" }]);
  });

  it("surfaces compression failures cleanly without uploading and reuses prepared copies on upload retry", async () => {
    const unsupported = sizedFile("ac3.mov", 230 * 1024 * 1024, "video/quicktime");
    addFiles(key, "m", [unsupported]);
    await settle();
    compressions[0].reject(new VideoCompressError("audio_unsupported"));
    await settle();
    expect(uploads).toHaveLength(0);
    expect(getComposerFiles(key)[0].state).toBe("failed");
    expect(getComposerFiles(key)[0].error).toBeTruthy();

    // Retry after upload failure skips re-compression and reuses the prepared file until upload succeeds or is evicted.
    const ok = sizedFile("retry.mov", 230 * 1024 * 1024, "video/quicktime");
    const prepared = new File([new Uint8Array(2048)], "retry.mp4", { type: "video/mp4" });
    const cleanup = vi.fn(async () => {});
    addFiles(key, "m", [ok]);
    await settle();
    compressions[1].resolve({ file: prepared, duration: 5, compressed: true, cleanup });
    await settle();
    uploads[0].reject(new ApiError(500, "temporary network error", {}));
    await settle();
    const retryTile = getComposerFiles(key).find((f) => f.name === "retry.mp4")!;
    expect(retryTile.state).toBe("failed");
    expect(cleanup).not.toHaveBeenCalled();

    expect(retryFile(key, retryTile.id)).toBe(true);
    await settle();
    expect(compressions).toHaveLength(2); // not re-compressed
    expect(uploads).toHaveLength(2);
    expect(uploads[1].file).toBe(prepared);
    uploads[1].resolve({ path: "/u/retry.mp4", name: "retry.mp4", size: 2048 });
    await settle();
    expect(cleanup).toHaveBeenCalledTimes(1);
  });

  it("releases failed upload blobs from the oldest unmounted draft when over the job bound", async () => {
    const firstKey = key;
    addFiles(firstKey, "m", [file("old.pdf")]);
    await settle();
    uploads[0].reject(new ApiError(500, "failed", {}));
    await settle();
    const oldId = getComposerFiles(firstKey)[0].id;

    key = "m/failed-other";
    addFiles(key, "m", [file("new.pdf")]);
    await settle();
    uploads[1].reject(new ApiError(500, "failed", {}));
    await settle();

    expect(getComposerFiles(firstKey)[0].state).toBe("failed");
    expect(getComposerFiles(key)[0].state).toBe("failed");
    expect(trimFailedFileJobs(1, Number.POSITIVE_INFINITY)).toEqual([oldId]);
    expect(getComposerFiles(firstKey)).toHaveLength(1);
    expect(getComposerFiles(firstKey)[0]).toMatchObject({ id: oldId, state: "failed", needsFile: true });
    expect(retryFile(firstKey, oldId)).toBe(false);
    expect(getComposerFiles(key)).toHaveLength(1);
    expect(getComposerFiles(key)[0].state).toBe("failed");
  });

  it("counts only the failed job itself, not waiting uploads in the same draft", async () => {
    addFiles(key, "m", ["a.pdf", "b.pdf", "c.pdf", "d.pdf", "e.pdf"].map((name) => file(name)));
    await settle();
    const failedId = getComposerFiles(key).find((f) => f.name === "a.pdf")!.id;
    const waiting = () => getComposerFiles(key).find((f) => f.name === "e.pdf")!;
    expect(waiting().state).toBe("waiting");

    uploads[0].reject(new ApiError(500, "failed", {}));
    await settle();
    expect(waiting().state).toBe("waiting");
    expect(trimFailedFileJobs(0, Number.POSITIVE_INFINITY)).toEqual([failedId]);
    expect(getComposerFiles(key).find((f) => f.id === failedId)).toMatchObject({ state: "failed", needsFile: true });
    expect(waiting()).toMatchObject({ state: "waiting" });
    expect(waiting().needsFile).toBeUndefined();

    for (const upload of uploads.slice(1, 4)) upload.resolve({ path: `/u/${upload.name}`, name: upload.name, size: 7 });
    await settle();
    expect(uploads[4].name).toBe("e.pdf");
    uploads[4].resolve({ path: "/u/e.pdf", name: "e.pdf", size: 7 });
    await settle();
    expect(waiting().state).toBe("ready");
  });
});

// Deleted conversations cannot regain file tiles from an in-flight upload or a refused send.
describe("deleted conversation files", () => {
  it("clears pending and ready files and rejects a late upload completion", async () => {
    addFiles(key, "m", [file("kept-ready.pdf"), file("pending-private.pdf")]);
    await settle();
    uploads[0].resolve({ path: "/synthetic/kept-ready.pdf", name: "kept-ready.pdf", size: 7 });
    await settle();
    expect(readyFiles(key)).toHaveLength(1);
    rememberConversationDeleted("m", key.slice(2));
    uploads[1].resolve({ path: "/synthetic/pending-private.pdf", name: "pending-private.pdf", size: 7 });
    await settle();
    expect(getComposerFiles(key)).toEqual([]);
    expect(readyFiles(key)).toEqual([]);
  });
  it("rejects a late restore and a new pick for a deleted source", async () => {
    rememberConversationDeleted("m", key.slice(2));
    restoreFiles(key, [{ kind: "file", path: "/synthetic/private.pdf", name: "private.pdf", size: 7 }]);
    addFiles(key, "m", [file("new-private.pdf")]);
    await settle();
    expect(getComposerFiles(key)).toEqual([]);
    expect(uploads).toEqual([]);
  });
});

describe("cross-tab storage sync", () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  let host: HTMLDivElement | null = null;
  let root: Root | null = null;

  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    if (root) act(() => root!.unmount());
    root = null;
    host?.remove();
    host = null;
    vi.restoreAllMocks();
    localStorage.clear();
  });

  function mountFiles(draftKey: string): () => string[] {
    let names: string[] = [];
    function Probe() {
      const files = useComposerFiles(draftKey);
      names = files.map((f) => `${f.id}:${f.name}:${f.state}`);
      return null;
    }
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    act(() => root!.render(createElement(Probe)));
    return () => names;
  }

  it("syncs ready files written, updated, or removed in another tab without overwriting localStorage", () => {
    const readMounted = mountFiles(key);
    expect(getComposerFiles(key)).toEqual([]);
    expect(readMounted()).toEqual([]);

    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    const removeItemSpy = vi.spyOn(Storage.prototype, "removeItem");

    const storageKey = `composer-files:${key}`;
    const siblingFiles = [
      {
        id: "f10",
        name: "from-tab-b.pdf",
        size: 42,
        sent: 42,
        state: "ready",
        file: { kind: "file", path: "/u/from-tab-b.pdf", name: "from-tab-b.pdf", size: 42 },
      },
    ];
    localStorage.setItem(storageKey, JSON.stringify(siblingFiles));
    setItemSpy.mockClear();

    // Non-localStorage (sessionStorage) events must be ignored.
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: storageKey,
        newValue: JSON.stringify(siblingFiles),
        storageArea: sessionStorage,
      }));
    });
    expect(getComposerFiles(key)).toEqual([]);

    act(() => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: storageKey,
        newValue: JSON.stringify(siblingFiles),
        storageArea: localStorage,
      }));
    });

    expect(getComposerFiles(key)).toMatchObject([{ id: "f10", name: "from-tab-b.pdf", state: "ready" }]);
    expect(readMounted()).toEqual(["f10:from-tab-b.pdf:ready"]);
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(removeItemSpy).not.toHaveBeenCalled();

    // Sibling tab consumes ready files (removes key from localStorage)
    localStorage.removeItem(storageKey);
    removeItemSpy.mockClear();

    act(() => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: storageKey,
        newValue: null,
        storageArea: localStorage,
      }));
    });

    expect(getComposerFiles(key)).toEqual([]);
    expect(readMounted()).toEqual([]);
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(removeItemSpy).not.toHaveBeenCalled();
  });

  it("handles localStorage.clear() while preserving active local non-ready tiles and keeping key loaded", async () => {
    addFiles(key, "m", [file("pending.pdf"), file("done.pdf")]);
    await settle();
    uploads[1].resolve({ path: "/u/done.pdf", name: "done.pdf", size: 7 });
    await settle();
    expect(getComposerFiles(key).map((f) => `${f.name}:${f.state}`)).toEqual(["pending.pdf:uploading", "done.pdf:ready"]);

    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    const getItemSpy = vi.spyOn(Storage.prototype, "getItem");
    const removeItemSpy = vi.spyOn(Storage.prototype, "removeItem");

    // Non-localStorage (sessionStorage) clear must be ignored.
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: sessionStorage }));
    });
    expect(getComposerFiles(key).map((f) => `${f.name}:${f.state}`)).toEqual(["pending.pdf:uploading", "done.pdf:ready"]);

    // Real localStorage.clear() drops ready tiles, preserves uploading tile, keeps key in `loaded`, and does not persist.
    localStorage.clear();
    getItemSpy.mockClear();
    setItemSpy.mockClear();
    removeItemSpy.mockClear();
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: localStorage }));
    });

    // Even if localStorage still held a stale entry, `key` stayed in `loaded` so `getComposerFiles(key)` does not re-read or clobber it.
    localStorage.setItem(`composer-files:${key}`, JSON.stringify([
      { id: "f99", name: "stale.pdf", size: 5, sent: 5, state: "ready", file: { kind: "file", path: "/u/stale.pdf", name: "stale.pdf", size: 5 } },
    ]));
    setItemSpy.mockClear();

    expect(getComposerFiles(key)).toMatchObject([{ name: "pending.pdf", state: "uploading" }]);
    expect(getItemSpy).not.toHaveBeenCalledWith(`composer-files:${key}`);
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(removeItemSpy).not.toHaveBeenCalled();
  });

  it("resolves ID collisions between local non-ready tiles and external ready tiles without mutating job IDs", async () => {
    addFiles(key, "m", [file("local-uploading.pdf")]);
    await settle();
    const localId = getComposerFiles(key)[0].id;

    // Sibling tab independently generated the same `f<N>` id for a ready file.
    const externalReady = [
      {
        id: localId,
        name: "sibling-ready.pdf",
        size: 19,
        sent: 19,
        state: "ready",
        file: { kind: "file", path: "/u/sibling-ready.pdf", name: "sibling-ready.pdf", size: 19 },
      },
    ];
    const storageKey = `composer-files:${key}`;
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", {
        key: storageKey,
        newValue: JSON.stringify(externalReady),
      }));
    });

    const merged = getComposerFiles(key);
    expect(merged).toHaveLength(2);
    expect(merged[0]).toMatchObject({ id: localId, name: "local-uploading.pdf", state: "uploading" });
    expect(merged[1].id).not.toBe(localId);
    expect(merged[1]).toMatchObject({ name: "sibling-ready.pdf", state: "ready" });

    // Local upload job still resolves cleanly under its original `localId`.
    uploads[0].resolve({ path: "/u/local-uploading.pdf", name: "local-uploading.pdf", size: 7 });
    await settle();
    expect(getComposerFiles(key).map((f) => `${f.name}:${f.state}`)).toEqual([
      "local-uploading.pdf:ready",
      "sibling-ready.pdf:ready",
    ]);
    expect(takeReadyFiles(key).map((f) => f.path)).toEqual(["/u/local-uploading.pdf", "/u/sibling-ready.pdf"]);
  });

  it("ignores persistent file events and clear for a temporary chat", async () => {
    const { beginEphemeralChat } = await import("./ephemeral-chat");
    const controller = new AbortController();
    const temporary = beginEphemeralChat(controller.signal);
    try {
      restoreFiles(temporary, [{ kind: "file", path: "/u/local.pdf", name: "local.pdf" }]);
      window.dispatchEvent(new StorageEvent("storage", { key: "composer-files:" + temporary, storageArea: localStorage }));
      expect(readyFiles(temporary).map((f) => f.name)).toEqual(["local.pdf"]);
      window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: localStorage }));
      expect(readyFiles(temporary).map((f) => f.name)).toEqual(["local.pdf"]);
    } finally {
      controller.abort();
    }
  });

  it("does not resurrect an attachment from a delayed event after the file was sent", () => {
    restoreFiles(key, [{ kind: "file", path: "/u/sent.pdf", name: "sent.pdf" }]);
    const storageKey = "composer-files:" + key;
    const newValue = localStorage.getItem(storageKey);
    expect(newValue).toBeTruthy();
    takeReadyFiles(key);
    window.dispatchEvent(new StorageEvent("storage", { key: storageKey, newValue, storageArea: localStorage }));
    expect(readyFiles(key)).toEqual([]);
  });

  it("leaves uploads in other conversations running when removing a restored tile with the same ID", async () => {
    addFiles(key, "m", [file("upload.pdf")]);
    await settle();
    const id = getComposerFiles(key)[0].id;
    const other = key + "-other";
    const saved = { kind: "file", path: "/u/saved.pdf", name: "saved.pdf" };
    localStorage.setItem("composer-files:" + other, JSON.stringify([{ id, name: saved.name, file: saved }]));
    const tile = getComposerFiles(other)[0];
    expect(tile.id).not.toBe(id);
    removeFile(other, tile.id);
    uploads[0].resolve({ path: "/u/upload.pdf", name: "upload.pdf", size: 7 });
    await settle();
    expect(readyFiles(key).map((f) => f.name)).toEqual(["upload.pdf"]);
  });

  it("does not throw SecurityError on StorageEvent when window.localStorage getter is blocked", async () => {
    addFiles(key, "m", [file("local-kept.pdf")]);
    await settle();
    expect(getComposerFiles(key)).toMatchObject([{ name: "local-kept.pdf", state: "uploading" }]);

    const originalDescriptor = Object.getOwnPropertyDescriptor(window, "localStorage");
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      get() {
        throw new DOMException("Blocked", "SecurityError");
      },
    });
    try {
      expect(() => {
        window.dispatchEvent(new StorageEvent("storage", {
          key: `composer-files:${key}`,
          newValue: "[]",
          storageArea: sessionStorage,
        }));
        window.dispatchEvent(new StorageEvent("storage", {
          key: null,
          storageArea: sessionStorage,
        }));
      }).not.toThrow();
    } finally {
      if (originalDescriptor) Object.defineProperty(window, "localStorage", originalDescriptor);
      else Reflect.deleteProperty(window, "localStorage");
    }

    expect(getComposerFiles(key)).toMatchObject([{ name: "local-kept.pdf", state: "uploading" }]);
  });
});
