// What the first screen reads of lib/attachments.ts: a base64 picture as a file and freeing the pictures' object URLs
// (the composer's kept pictures and the store). lib/attachments.ts re-exports them; picking, resizing and sending a
// file stay there and load with the composer's attach and send.

/** A picture held as base64 (a forwarded or a draft one, lib/drafts.ts DraftImage) as a file, to send as a file. */
export function base64File(name: string, mime: string, data: string): File {
  const bin = atob(data);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return new File([bytes], name, { type: mime });
}

/** Frees the pictures' object URLs, an edited one's source too (lib/image-edit.ts EditedImage): the composer made
 *  every `blob:` source it holds (a picture in the chat edited from the viewer keeps its own URL, never a blob). */
export function releaseAttachments(attachments: { url?: string; edited?: { source: string } }[], keep?: ReadonlySet<string>) {
  for (const { url, edited } of attachments) {
    if (url && !keep?.has(url)) URL.revokeObjectURL(url);
    const source = edited?.source;
    if (source?.startsWith("blob:") && source !== url && !keep?.has(source)) URL.revokeObjectURL(source);
  }
}
