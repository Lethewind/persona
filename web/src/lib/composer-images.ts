import { useEffect, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { credentialOwner, onCredentialChange, subscribeCredentialOwner } from "./api";
import { base64File, releaseAttachments } from "./attachment-reads";
import { forgetImageDraftMarker, hasImageDraft, imageDraftMarkers, imageDraftOwner, imageDraftPrefix } from "./composer-images-index";
import { conversationDeletionScope, conversationKeyDeleted, onConversationDeleted } from "./conversation-deleted";
import type { DraftImage } from "./drafts";
import { uuid } from "./format";
import type { EditedImage } from "./image-edit";
import type { PictureSlice } from "./image-slices";
import { MountReferences } from "./mount-references";

export interface Attachment extends DraftImage {
  id: string;
  url: string;
  edited?: EditedImage;
  /** A picked file can have a full-size original and a smaller send payload. */
  original?: Blob;
  /** A long picture cut into slices (#35106): the pictures sent, in reading order (`data` is the first). */
  slices?: PictureSlice[];
  /** How many slices it was cut into; more than `slices` when only the first ones fit the message. */
  sliceTotal?: number;
}

/** A long picture's slices as a fitted picture carries them (lib/image-scale.ts MessagePicture). */
export type SlicedImage = DraftImage & Pick<Attachment, "slices" | "sliceTotal">;

/** The pictures an attachment sends, in order: a long one's slices, else itself. */
export function attachmentPictures(image: SlicedImage): PictureSlice[] {
  return image.slices?.length ? image.slices : [{ mime: image.mime, data: image.data }];
}

/** How many pictures `images` put in a message, a long one counting each slice: where pictures added after them (a
 *  comment's) are numbered from (#35218). */
export function sentPictureCount(images: readonly SlicedImage[]): number {
  return images.reduce((n, image) => n + attachmentPictures(image).length, 0);
}

/** Whether a picture can be marked up: not a long one cut into slices (#35218). The editor redraws one whole picture,
 *  which would drop the slices and their order note, as Android does not offer it either. */
export function canMarkUp(image: SlicedImage): boolean {
  return !image.slices?.length;
}

/** `images` with the picture `id` replaced by its edit `updated`; unchanged when that picture is a long one (canMarkUp). */
export function withMarkedUp<T extends SlicedImage & { id: string }>(images: readonly T[], id: string, updated: T): T[] {
  return images.map((image) => (image.id === id && canMarkUp(image) ? updated : image));
}

/** The picture an open markup stage moves to when `image` is added: it, unless it is a long one the stage does not
 *  show (#35244); then the stage stays where it was. */
export function stageOnAdd<T extends SlicedImage & { id: string }>(image: T): string | undefined {
  return canMarkUp(image) ? image.id : undefined;
}

/** The picture the markup stage moves to when `id` leaves `images`, counted among the pictures it shows (canMarkUp):
 *  the next one, else the one before; undefined when none is left (#35244). */
export function stageAfterRemove<T extends SlicedImage & { id: string }>(images: readonly T[], id: string): string | undefined {
  const shown = images.filter(canMarkUp);
  const at = shown.findIndex((image) => image.id === id);
  const rest = shown.filter((image) => image.id !== id);
  return rest.length ? rest[Math.min(Math.max(at, 0), rest.length - 1)].id : undefined;
}

/** The words with a line for each long picture cut into slices (#35106), in the pictures' order, as a paragraph after
 *  them: the Agent reads the slices as one picture in order, and knows when only the first ones came. */
export function withSliceNotes(words: string, images: readonly SlicedImage[]): string {
  const notes = images.flatMap(({ slices, sliceTotal }) => {
    if (!slices?.length) return [];
    const total = sliceTotal ?? slices.length;
    return slices.length < total
      ? [t("chat-composer.long_image_partial", { count: slices.length, total })]
      : [t("chat-composer.long_image_split", { count: total })];
  });
  if (!notes.length) return words;
  return words.trim() ? `${words}\n\n${notes.join("\n")}` : notes.join("\n");
}

export interface PreparingAttachment {
  id: string;
  name: string;
  url: string;
}

export function fromDraftImage(image: DraftImage, id = uuid(), edited?: EditedImage, original?: Blob): Attachment {
  const preview = (!edited && original) || base64File(image.name, image.mime, image.data);
  return { ...image, id, url: URL.createObjectURL(preview), edited, original };
}

const EMPTY: Attachment[] = [];
const EMPTY_PREPARING: PreparingAttachment[] = [];
interface ImageDraft {
  scope: string;
  generation: number;
  images: Attachment[];
  pending: number;
  /** A disk read that a carry must join before merging with an unhydrated target. */
  hydration?: Promise<void>;
}
interface PreparingDraft {
  scope: string;
  items: PreparingAttachment[];
}
interface ImageMemoryLimits {
  maxDrafts: number;
  maxBytes: number;
}
let memoryLimits: ImageMemoryLimits = { maxDrafts: 30, maxBytes: 64 * 1024 * 1024 };
const drafts = new Map<string, ImageDraft>();
const preparingDrafts = new Map<string, PreparingDraft>();
const preparingKeys = new Map<string, string>();
const tileOrder = new Map<string, number>();
let tileSeq = 0;
const mounted = new MountReferences();
const listeners = new Set<() => void>();
const sending = new Set<{ key: string; images: Attachment[] }>();
const scope = () => `${credentialOwner()}/${conversationDeletionScope()}`;
const emit = () => listeners.forEach((listener) => listener());
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

export function composerImageOrder(id: string): number {
  return tileOrder.get(id) ?? 0;
}

function pruneTileOrder(removed: readonly { id: string }[], keep?: ReadonlySet<string>) {
  for (const item of removed) if (!keep?.has(item.id)) tileOrder.delete(item.id);
}

function clearPreparingKey(key: string): boolean {
  const draft = preparingDrafts.get(key);
  if (!draft) return false;
  preparingDrafts.delete(key);
  for (const item of draft.items) {
    preparingKeys.delete(item.id);
    tileOrder.delete(item.id);
  }
  releaseAttachments(draft.items);
  return true;
}

export function getComposerPreparingImages(key: string): PreparingAttachment[] {
  const draft = preparingDrafts.get(key);
  return draft && draft.scope === scope() && !conversationKeyDeleted(key) ? draft.items : EMPTY_PREPARING;
}

export function useComposerPreparingImages(key: string | null): PreparingAttachment[] {
  return useSyncExternalStore(subscribe, () => key === null ? EMPTY_PREPARING : getComposerPreparingImages(key), () => EMPTY_PREPARING);
}

/** Synchronously register a preparing placeholder tile before async decode/scaling starts. */
export function startPreparingComposerImage(key: string, file: File): PreparingAttachment | null {
  if (conversationKeyDeleted(key)) return null;
  const currentScope = scope();
  const existing = preparingDrafts.get(key);
  if (existing && existing.scope !== currentScope) clearPreparingKey(key);
  for (const ready of getComposerImages(key)) {
    if (!tileOrder.has(ready.id)) tileOrder.set(ready.id, ++tileSeq);
  }
  const item: PreparingAttachment = { id: uuid(), name: file.name || "image.png", url: URL.createObjectURL(file) };
  tileOrder.set(item.id, ++tileSeq);
  preparingKeys.set(item.id, key);
  const items = preparingDrafts.get(key)?.items ?? EMPTY_PREPARING;
  preparingDrafts.set(key, { scope: currentScope, items: [...items, item] });
  emit();
  return item;
}

/** Current draft key for an in-flight preparing image (tracks carryDraft moves), or undefined once cancelled/cleared. */
export function preparingComposerImageKey(id: string): string | undefined {
  const key = preparingKeys.get(id);
  if (!key) return undefined;
  const draft = preparingDrafts.get(key);
  if (!draft || draft.scope !== scope() || conversationKeyDeleted(key)) {
    if (draft) clearPreparingKey(key);
    return undefined;
  }
  return key;
}

/** Cancel and remove an in-flight preparing image, revoking its preview URL immediately. */
export function cancelPreparingComposerImage(id: string): boolean {
  const key = preparingKeys.get(id);
  if (!key) return false;
  preparingKeys.delete(id);
  tileOrder.delete(id);
  const draft = preparingDrafts.get(key);
  if (!draft) return false;
  const item = draft.items.find((entry) => entry.id === id);
  if (!item) return false;
  const next = draft.items.filter((entry) => entry.id !== id);
  if (next.length) preparingDrafts.set(key, { scope: draft.scope, items: next });
  else preparingDrafts.delete(key);
  releaseAttachments([item]);
  emit();
  return true;
}

/** Promote a preparing image to a ready attachment in-place, reusing its id and object URL without double-revoking. */
export function finishPreparingComposerImage(id: string, image: SlicedImage, original?: Blob): Attachment | null {
  const key = preparingComposerImageKey(id);
  if (!key) return null;
  const draft = preparingDrafts.get(key);
  const item = draft?.items.find((entry) => entry.id === id);
  if (!draft || !item) return null;
  preparingKeys.delete(id);
  const remaining = draft.items.filter((entry) => entry.id !== id);
  if (remaining.length) preparingDrafts.set(key, { scope: draft.scope, items: remaining });
  else preparingDrafts.delete(key);

  const ready: Attachment = { ...image, id: item.id, url: item.url, original };
  const current = getComposerImages(key);
  const seq = composerImageOrder(item.id);
  const insertAt = seq > 0 ? current.findIndex((existing) => composerImageOrder(existing.id) > seq) : -1;
  const next = insertAt >= 0 ? [...current.slice(0, insertAt), ready, ...current.slice(insertAt)] : [...current, ready];
  put(key, next);
  return ready;
}

function draftBytes(draft: ImageDraft): number {
  return draft.images.reduce((sum, image) =>
    sum + 2 * (image.data.length + image.name.length + image.mime.length + slicesLength(image)) + (image.original?.size ?? 0), 0);
}

/** The base64 characters a long picture's slices hold beyond `data` (the first slice). */
function slicesLength(image: SlicedImage): number {
  return (image.slices ?? []).slice(1).reduce((sum, slice) => sum + slice.data.length, 0);
}

/** Evicts unmounted, settled drafts oldest first. The newest draft and in-flight disk reads/writes are retained. */
export function trimComposerImageMemory(maxDrafts = memoryLimits.maxDrafts, maxBytes = memoryLimits.maxBytes): string[] {
  let total = 0;
  for (const draft of drafts.values()) total += draftBytes(draft);
  const evicted: string[] = [];
  while (drafts.size > 1 && (drafts.size > maxDrafts || total > maxBytes)) {
    const victim = [...drafts.entries()].find(([key, draft]) => !mounted.has(key) && draft.pending === 0);
    if (!victim) break;
    const [key, draft] = victim;
    total -= draftBytes(draft);
    releaseAttachments(draft.images);
    pruneTileOrder(draft.images);
    drafts.delete(key);
    evicted.push(key);
  }
  if (evicted.length) emit();
  return evicted;
}

/** Tests use small budgets instead of allocating dozens of megabytes. */
export function setComposerImageMemoryLimitsForTests(next: Partial<ImageMemoryLimits>) {
  memoryLimits = { ...memoryLimits, ...next };
}

export function getComposerImages(key: string): Attachment[] {
  const draft = drafts.get(key);
  return draft && draft.scope === scope() && !conversationKeyDeleted(key) ? draft.images : EMPTY;
}

let disk: Promise<typeof import("./composer-images-idb")> | undefined;
const loadDisk = () => disk ??= import("./composer-images-idb").catch((error) => {
  disk = undefined;
  throw error;
});

let generation = 0;

function putDraft(key: string, images: Attachment[]): ImageDraft {
  const draft = { scope: scope(), generation: ++generation, images, pending: 0 };
  drafts.delete(key); // insertion order is the memory LRU
  drafts.set(key, draft);
  return draft;
}

// A later mutation supersedes both reads and writes, even if the draft is empty again by the time the read returns.
async function withDisk(key: string, draft: ImageDraft, work: (store: Awaited<ReturnType<typeof loadDisk>>, current: () => boolean) => Promise<void>) {
  const current = () => drafts.get(key)?.generation === draft.generation && scope() === draft.scope;
  draft.pending++;
  try {
    const store = await loadDisk();
    if (current()) await work(store, current);
  } catch {
    // Storage is optional. The live draft is still usable.
  } finally {
    draft.pending--;
    if (!draft.images.length && drafts.get(key) === draft) drafts.delete(key);
    trimComposerImageMemory();
  }
}

export function hydrateComposerImages(key: string) {
  const existing = drafts.get(key);
  if (existing && existing.scope === scope()) return existing.hydration;
  if (existing) {
    releaseAttachments(existing.images);
    pruneTileOrder(existing.images);
    drafts.delete(key);
  }
  if (conversationKeyDeleted(key) || !hasImageDraft(key)) return;
  const draft = putDraft(key, EMPTY);
  const hydration = withDisk(key, draft, async (store, current) => {
    const images = await store.readImageDraft(key, current);
    if (!images.length) return;
    if (!current()) { releaseAttachments(images); return; }
    draft.images = images;
    emit();
  });
  draft.hydration = hydration;
  return hydration;
}

export function useComposerImages(key: string | null): Attachment[] {
  const images = useSyncExternalStore(subscribe, () => key === null ? EMPTY : getComposerImages(key), () => EMPTY);
  useEffect(() => {
    if (key === null) return;
    mounted.retain(key);
    return () => { mounted.release(key); };
  }, [key]);
  useEffect(() => { if (key !== null) void hydrateComposerImages(key); }, [key]);
  return images;
}

function put(key: string, images: Attachment[]) {
  if (!images.length && !drafts.has(key) && !hasImageDraft(key)) return;
  if (!images.length) forgetImageDraftMarker(key);
  const draft = putDraft(key, images);
  void withDisk(key, draft, (store, current) => store.writeImageDraft(key, images, current));
  trimComposerImageMemory();
  emit();
}

export function setComposerImages(key: string, images: Attachment[]) {
  const previous = drafts.get(key)?.images ?? EMPTY;
  if (conversationKeyDeleted(key)) {
    releaseAttachments(images.filter((image) => !previous.includes(image)));
    images = EMPTY;
  }
  if (preparingDrafts.has(key)) {
    for (const image of images) if (!tileOrder.has(image.id)) tileOrder.set(image.id, ++tileSeq);
  }
  releaseAttachments(previous, new Set(images.flatMap(({ url, edited }) => edited ? [url, edited.source] : [url])));
  pruneTileOrder(previous, new Set(images.map((image) => image.id)));
  put(key, images);
}

export function moveComposerImages(from: string, to: string) {
  if (from === to || conversationKeyDeleted(to)) return;
  const images = getComposerImages(from);
  const preparing = getComposerPreparingImages(from);
  const hadDisk = !images.length && hasImageDraft(from);
  if (!images.length && !preparing.length && !hadDisk) return;
  if (preparing.length) {
    const currentScope = scope();
    const targetPreparing = getComposerPreparingImages(to);
    preparingDrafts.delete(from);
    for (const item of preparing) preparingKeys.set(item.id, to);
    preparingDrafts.set(to, { scope: currentScope, items: Array.of(...preparing, ...targetPreparing) });
  }
  if (!getComposerImages(to).length && hasImageDraft(to)) {
    const targetHydration = hydrateComposerImages(to);
    if (targetHydration) {
      const moveScope = scope();
      void targetHydration.then(() => {
        if (scope() !== moveScope || conversationKeyDeleted(from) || conversationKeyDeleted(to)) return;
        // A failed read must not replace an unknown target disk draft with only the source images.
        if (!getComposerImages(to).length && hasImageDraft(to)) return;
        moveComposerImages(from, to);
      });
      if (preparing.length) emit();
      return;
    }
  }
  if (images.length) {
    put(from, EMPTY);
    put(to, [...images, ...getComposerImages(to)]);
  } else if (hadDisk) {
    const moveScope = scope();
    const fromDraft = putDraft(from, EMPTY);
    void withDisk(from, fromDraft, async (store, current) => {
      const moved = await store.readImageDraft(from, current);
      if (!current() || scope() !== moveScope || conversationKeyDeleted(to)) {
        releaseAttachments(moved);
        return;
      }
      forgetImageDraftMarker(from);
      if (moved.length) put(to, [...moved, ...getComposerImages(to)]);
      // Give the moved URLs an owner before an asynchronous source delete can fail or be superseded.
      await store.writeImageDraft(from, EMPTY, current);
    });
    if (preparing.length) emit();
  } else {
    emit();
  }
}

/** Remove the sent snapshot optimistically. Keep its URLs alive until delivery settles or its owner is cleared. */
export function takeComposerImages(key: string, sent: Attachment[]): (restore: boolean) => void {
  const owner = scope();
  const live = getComposerImages(key);
  const send = { key, images: live.filter((image) => sent.includes(image)) };
  if (send.images.length) sending.add(send);
  put(key, live.filter((image) => !sent.includes(image)));
  return (restore) => {
    if (!sending.delete(send)) return;
    if (restore && scope() === owner && !conversationKeyDeleted(key)) put(key, [...send.images, ...getComposerImages(key)]);
    else {
      releaseAttachments(send.images);
      pruneTileOrder(send.images);
    }
  };
}

onConversationDeleted((mid, sid) => {
  const key = `${mid}/${sid}`;
  const clearedPreparing = clearPreparingKey(key);
  setComposerImages(key, EMPTY);
  for (const send of sending) {
    if (send.key !== key) continue;
    sending.delete(send);
    releaseAttachments(send.images);
    pruneTileOrder(send.images);
  }
  if (clearedPreparing) emit();
});

function clearOwner() {
  const changed = drafts.size > 0 || preparingDrafts.size > 0;
  for (const draft of drafts.values()) releaseAttachments(draft.images);
  for (const draft of preparingDrafts.values()) releaseAttachments(draft.items);
  for (const send of sending) releaseAttachments(send.images);
  drafts.clear();
  preparingDrafts.clear();
  preparingKeys.clear();
  tileOrder.clear();
  sending.clear();
  if (disk || imageDraftMarkers().length) {
    const owner = imageDraftOwner();
    void loadDisk().then((store) => store.removeOtherImageOwners(owner)).catch(() => {});
  }
  if (changed) emit();
}

if (typeof window === "undefined") onCredentialChange(clearOwner);
else {
  subscribeCredentialOwner(clearOwner);
  window.addEventListener("storage", (e) => {
    if (e.key === null) {
      let changed = false;
      for (const [key, draft] of drafts) {
        if (preparingDrafts.has(key)) continue;
        releaseAttachments(draft.images);
        pruneTileOrder(draft.images);
        drafts.delete(key);
        changed = true;
      }
      if (changed) emit();
      return;
    }
    if (!e.key.startsWith(imageDraftPrefix)) return;
    const key = e.key.slice(imageDraftPrefix.length);
    if (conversationKeyDeleted(key) || preparingDrafts.has(key)) return;
    const existing = drafts.get(key);
    if (e.newValue === null) {
      if (!existing) return;
      // Removal also supersedes an unfinished local write; otherwise its completion can recreate the marker.
      forgetImageDraftMarker(key);
      releaseAttachments(existing.images);
      pruneTileOrder(existing.images);
      drafts.delete(key);
      emit();
      return;
    }
    if (existing && existing.pending > 0) return;
    if (e.newValue !== imageDraftOwner() || !mounted.has(key)) return;
    const previous = existing?.images ?? EMPTY;
    const nextDraft = putDraft(key, previous);
    const hydration = withDisk(key, nextDraft, async (store, current) => {
      const hydrated = await store.readImageDraft(key, current);
      if (!current()) { releaseAttachments(hydrated); return; }
      releaseAttachments(previous);
      pruneTileOrder(previous, new Set(hydrated.map((image) => image.id)));
      nextDraft.images = hydrated;
      emit();
    });
    nextDraft.hydration = hydration;
  });
}
