import { api, enc } from "./api";
import { uuid } from "./format";
import { t } from "../i18n";
// base64File and releaseAttachments, which the first screen reads (the composer's kept pictures and the store), are in
// lib/attachment-reads.ts, so this module loads only with the composer's attach and send.
export * from "./attachment-reads";

export const MAX_IMAGE = 8 * 1024 * 1024;
export const MAX_FILE = 200 * 1024 * 1024;

export interface LocalAttachment {
  id: string;
  name: string;
  mime: string;
  file: File;
  url?: string;
}

/** Pictures use the caller's image limit, which defaults to MAX_IMAGE. GIFs can use the full file limit to preserve animation. */
export function pickAttachment(file: File, imageLimit = MAX_IMAGE): LocalAttachment {
  const image = file.type.startsWith("image/");
  const useImageLimit = image && file.type !== "image/gif";
  if (file.size > (useImageLimit ? imageLimit : MAX_FILE)) {
    throw new Error(t(useImageLimit ? "lib-attachments.too_big_image" : "lib-attachments.too_big_file", { name: file.name }));
  }
  return { id: uuid(), name: file.name || "image.png", mime: file.type || "application/octet-stream", file,
    url: image && file.size <= imageLimit ? URL.createObjectURL(file) : undefined };
}

export async function imagePayload(file: Blob): Promise<{ mime: string; data: string }> {
  const bytes = new Uint8Array(await file.arrayBuffer());
  let bin = "";
  for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return { mime: file.type || "image/png", data: btoa(bin) };
}

/**
 * Sends a file to machine `mid` (POST /machines/{mid}/files, docs/protocol/protocol.md "Sending files"): the chat's attachments, a new
 * agent's files and the terminal's pasted ones. Resolves to the file's absolute path on that machine.
 */
export async function sendFile(mid: string, file: File, opts: { name?: string; dest?: "terminal" | "health"; signal?: AbortSignal } = {}): Promise<string> {
  const query = `name=${enc(opts.name ?? file.name)}${opts.dest ? `&dest=${opts.dest}` : ""}`;
  const r = await api<{ path: string }>(`/machines/${enc(mid)}/files?${query}`, {
    method: "POST",
    signal: opts.signal,
    body: file,
    headers: { "Content-Type": "application/octet-stream" },
  });
  return r.path;
}

export function quotePath(path: string) {
  return /[\s'"\\$`]/.test(path) ? `'${path.replace(/'/g, `'\\''`)}'` : path;
}
