import type { PastedBlock } from "../../lib/composer-pasted";
import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal, flushSync } from "react-dom";
import { t } from "../../i18n";
import { countUse } from "../../lib/ui-placement-activation";
import { base64File } from "../../lib/attachments";
import { useCloseOnBack } from "../../lib/back-close";
import { focusComposerInput, isComposerTypingKey, registerPreviewEditor } from "../../lib/dock-focus";
import { addFiles, MAX_FILES } from "../../lib/composer-files";
import type { CommentImagePicker, DraftImage } from "../../lib/drafts";
import { setCommentImages } from "../../lib/comment-draft-edits";
import { composerEntryDrop, parseEntry } from "../../lib/entry-drag";
import { uuid } from "../../lib/format";
import {
  canMarkUp,
  cancelPreparingComposerImage,
  finishPreparingComposerImage,
  fromDraftImage,
  getComposerImages,
  preparingComposerImageKey,
  setComposerImages,
  stageOnAdd,
  startPreparingComposerImage,
  withMarkedUp,
  type SlicedImage,
} from "../../lib/composer-images";
import type { EditState } from "../../lib/image-edit";
import { MAX_PICTURE_SOURCE, type ImageLimits } from "../../lib/image-limits";
import { fittingPrefix, type SliceRoom } from "../../lib/image-slices";
import { enterSends, hasFinePointer, NARROW, useMedia } from "../../lib/viewport";
import { useComposition } from "../../lib/ime";
import { editorText, visibleInlineText, type InlineDocument, type InlineSelection } from "../../lib/inline-mentions";
import { Button, cx, Dialog, EASE, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { placeBeside } from "../../ui/place-beside";
import { useHoverPopover } from "../../ui/useHoverPopover";
import { useModalFocus } from "../../ui/overlay";
import { ComposerField } from "./ComposerField";
import { COMPOSER_DRAFT_PREVIEW, projectComposerDraftTools } from "./composer-draft-placements";
import type { ComposerLayoutPlan } from "./composer-layout/resolve";
import { ComposerDraftPreview } from "../../ui/reply-pictures-context";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { INPUT_MAX } from "./dock";
import { ComposerImageStage, type ComposerImageStageProps } from "./ComposerImageStage";
import type { InlineMentionInputHandle } from "./InlineMentionInput";

/** A picked picture made ready for a message (scaled down as on the iPhone, lib/image-scale.ts), or null when
 *  the page cannot read it or bring it under the limits: it goes as a file. */
export async function fitDraftImage(
  file: File,
  limits: ImageLimits,
  scale?: Promise<typeof import("../../lib/image-scale")>,
): Promise<DraftImage | null> {
  if (file.size > MAX_PICTURE_SOURCE) return null;
  const { fitPicture } = await (scale ?? import("../../lib/image-scale"));
  const fit = await fitPicture(file, limits);
  return fit && { ...fit, name: file.name || "image.png" };
}

/** fitDraftImage for the chat's composer, given the room its message has left: a long picture comes back as its slices
 *  (lib/image-slices.ts, #35106), or as the overflow when not even its first slice fits. */
export async function fitComposerImage(
  file: File,
  limits: ImageLimits,
  room: SliceRoom,
  scale?: Promise<typeof import("../../lib/image-scale")>,
): Promise<(SlicedImage | { overflow: ImageOverflow; sliceTotal: number }) | null> {
  if (file.size > MAX_PICTURE_SOURCE) return null;
  const { fitPicture } = await (scale ?? import("../../lib/image-scale"));
  const fit = await fitPicture(file, limits, undefined, room);
  if (!fit || "overflow" in fit) return fit;
  return { ...fit, name: file.name || "image.png" };
}

export async function readImage(file: File, limits: ImageLimits, scale?: Promise<typeof import("../../lib/image-scale")>) {
  const image = await fitDraftImage(file, limits, scale);
  return image && { ...image, id: uuid(), url: URL.createObjectURL(file), original: file };
}

type ImageOverflow = "count" | "bytes";
interface ImageTarget {
  draftKey: string;
  machineId?: string;
  uploadDest?: string;
  limits: () => ImageLimits;
}

export function showImageRoomError(why: ImageOverflow, limits: ImageLimits) {
  toast(why === "count" ? t("chat-composeroverlays.too_many_images", { max: limits.per_message }) : t("chat-composeroverlays.images_too_large"), "error");
}

function showImageAttachmentError(file: File) {
  const key = file.type === "image/gif" ? "chat-composeroverlays.gif_needs_file" : "chat-composeroverlays.image_unreadable";
  toast(t(key, { name: file.name }), "error");
}

// Pictures past the message limits (#12973) can ride as files on the session's computer.
function spillImageFiles({ draftKey, machineId, uploadDest, limits }: ImageTarget, files: File[], why: ImageOverflow) {
  if (!files.length) return;
  if (!machineId) { showImageRoomError(why, limits()); return; }
  const { tooMany } = addFiles(draftKey, machineId, files, uploadDest);
  const went = files.length - tooMany;
  if (went > 0) toast(why === "count" ? t("chat-composeroverlays.images_as_files", { max: limits().per_message, count: went }) : t("chat-composeroverlays.images_bytes_as_files", { count: went }));
  if (tooMany) toast(t("chat-composeroverlays.too_many_files", { max: MAX_FILES }), "error");
}

// A burst of forwarded pictures gets one notice per limit and conversation.
const forwarded = new WeakMap<ImageTarget, Record<ImageOverflow, File[]>>();
export function spillDraftImage(target: ImageTarget, { name, mime, data }: DraftImage, why: ImageOverflow, current: () => boolean) {
  let batch = forwarded.get(target);
  if (!batch) {
    const pending: Record<ImageOverflow, File[]> = { count: [], bytes: [] };
    forwarded.set(target, pending);
    queueMicrotask(() => {
      forwarded.delete(target);
      if (!current()) return;
      spillImageFiles(target, pending.count, "count");
      spillImageFiles(target, pending.bytes, "bytes");
    });
    batch = pending;
  }
  batch[why].push(base64File(name, mime, data));
}

export interface PickedEntry {
  file: File;
  preparingId?: string;
}

export async function addPickedFiles(picked: readonly (File | PickedEntry)[], target: ImageTarget, {
  current,
  roomForImage,
  startPreparing = (file, key = target.draftKey) => startPreparingComposerImage(key, file),
  attachPreparing,
  onAttached,
  cancelPreparing = cancelPreparingComposerImage,
  preparingKey = preparingComposerImageKey,
  resolveKey,
  imageScale,
  sliceRoom,
}: {
  current: () => boolean;
  roomForImage: (size: number, excludePreparing?: number, key?: string) => "ok" | ImageOverflow;
  startPreparing?: (file: File, key?: string) => { id: string } | null;
  attachPreparing?: (id: string, image: SlicedImage, original: File) => boolean;
  onAttached?: (targetKey: string | undefined, stageId: string | undefined) => void;
  cancelPreparing?: (id: string) => void;
  preparingKey?: (id: string) => string | undefined;
  resolveKey?: () => string;
  imageScale?: Promise<typeof import("../../lib/image-scale")>;
  /** The room a message has left, as roomForImage counts it: given, a long picture is cut into slices (#35106). */
  sliceRoom?: (excludePreparing: number, key: string) => SliceRoom;
}) {
  const finishAttach = attachPreparing ?? ((id: string, image: SlicedImage, original: File) => {
    const targetKey = preparingComposerImageKey(id);
    const ready = finishPreparingComposerImage(id, image, original);
    if (!ready) return false;
    if (machineId && !image.originalPreserved) {
      startComposerOriginalUpload(targetKey ?? draftKey, ready.id, machineId, original, original.name || image.name, uploadDest, current);
    }
    onAttached?.(targetKey, stageOnAdd(ready));
    return true;
  });
  const { draftKey, machineId, uploadDest, limits } = target;
  let activeKey = draftKey;
  const currentTargetKey = () => resolveKey?.() ?? activeKey;
  const entries = picked.map((entry) => (entry instanceof File ? { file: entry } : entry));
  const spills = new Map<string, Record<ImageOverflow, File[]>>();
  const others = new Map<string, File[]>();
  const pushSpill = (key: string, why: ImageOverflow, file: File) => {
    let bucket = spills.get(key);
    if (!bucket) {
      bucket = { count: [], bytes: [] };
      spills.set(key, bucket);
    }
    bucket[why].push(file);
  };
  const pushOther = (key: string, file: File) => {
    const list = others.get(key);
    if (list) list.push(file);
    else others.set(key, [file]);
  };
  const cancelRemaining = (from: number) => {
    for (let i = from; i < entries.length; i++) {
      const id = entries[i].preparingId;
      if (id) cancelPreparing(id);
    }
  };
  for (let i = 0; i < entries.length; i++) {
    const { file } = entries[i];
    let activePreparingId = entries[i].preparingId;
    if (!current()) {
      cancelRemaining(i);
      return;
    }
    if (!activePreparingId) {
      const targetKey = currentTargetKey();
      if (!file.type.startsWith("image/")) {
        if (machineId) pushOther(targetKey, file);
        else toast(t("chat-composeroverlays.images_only"), "error");
        continue;
      }
      if (file.size > MAX_PICTURE_SOURCE) {
        if (machineId) pushOther(targetKey, file);
        else showImageAttachmentError(file);
        continue;
      }
      if (roomForImage(0, 0, targetKey) === "count") {
        pushSpill(targetKey, "count", file);
        continue;
      }
      // A slot freed mid-batch (for example after cancelling a preparing tile): track this image too so Send stays gated.
      activePreparingId = startPreparing(file, targetKey)?.id;
      if (!activePreparingId) continue;
    }
    const beforeKey = preparingKey(activePreparingId);
    if (!beforeKey) continue;
    activeKey = beforeKey;
    let image: SlicedImage | { overflow: ImageOverflow; sliceTotal: number } | null = null;
    try {
      image = sliceRoom
        ? await fitComposerImage(file, limits(), sliceRoom(1, beforeKey), imageScale)
        : await fitDraftImage(file, limits(), imageScale);
    } catch {
      image = null;
    }
    const key = preparingKey(activePreparingId);
    if (!current()) {
      cancelPreparing(activePreparingId);
      cancelRemaining(i + 1);
      return;
    }
    if (!key) continue;
    activeKey = key;
    if (!image) {
      cancelPreparing(activePreparingId);
      if (machineId) pushOther(key, file);
      else showImageAttachmentError(file);
      continue;
    }
    if ("overflow" in image) {
      // not even the first slice of a long picture fits: it goes as a picture past the limits does
      cancelPreparing(activePreparingId);
      pushSpill(key, image.overflow, file);
      continue;
    }
    if (image.slices && sliceRoom) {
      // the room was taken before the slices were made; a picture added meanwhile can leave less of it
      const left = sliceRoom(1, key);
      const kept = fittingPrefix(image.slices.map((slice) => slice.data.length), left);
      if (!kept) {
        cancelPreparing(activePreparingId);
        pushSpill(key, left.count < 1 ? "count" : "bytes", file);
        continue;
      }
      const slices = image.slices.slice(0, kept);
      const total = image.sliceTotal ?? slices.length;
      if (finishAttach(activePreparingId, { ...image, ...slices[0], slices }, file) && kept < total) {
        toast(t("chat-composeroverlays.long_image_partial", { count: kept, total }));
      }
      continue;
    }
    const room = roomForImage(image.data.length, 1, key);
    if (room === "ok") {
      finishAttach(activePreparingId, image, file);
    } else {
      cancelPreparing(activePreparingId);
      pushSpill(key, room, file);
    }
  }
  if (!current()) return;
  for (const [key, bucket] of spills) {
    const keyTarget = key === draftKey ? target : { ...target, draftKey: key };
    spillImageFiles(keyTarget, bucket.count, "count");
    spillImageFiles(keyTarget, bucket.bytes, "bytes");
  }
  if (machineId) {
    let anyTooMany = false;
    let anyTooBig = false;
    for (const [key, list] of others) {
      const result = addFiles(key, machineId, list, uploadDest);
      if (result.tooMany) anyTooMany = true;
      if (result.tooBig.length) anyTooBig = true;
    }
    if (anyTooMany) toast(t("chat-composeroverlays.too_many_files", { max: MAX_FILES }), "error");
    if (anyTooBig) toast(t("chat-composer.file_too_large"), "error");
  }
}

export function resolveEntryDrop(raw: string, target: { mid?: string; cwd?: string }, onPaste: (path: string) => void) {
  const entry = parseEntry(raw);
  if (!entry) return;
  const drop = composerEntryDrop(entry, target);
  if (drop.action === "refuse") toast(drop.toast);
  else onPaste(drop.text.slice(1, -1));
}

export const pickComposerFiles = (
  picked: readonly (File | PickedEntry)[],
  target: ImageTarget,
  current: () => boolean,
  roomForImage: (size: number, excludePreparing?: number, key?: string) => "ok" | ImageOverflow,
  onAttached: (targetKey: string | undefined, stageId: string | undefined) => void,
  resolveKey: () => string,
  imageScale: Promise<typeof import("../../lib/image-scale")> | undefined,
  sliceRoom: (excludePreparing: number, key: string) => SliceRoom,
) => addPickedFiles(picked, target, { current, roomForImage, onAttached, resolveKey, imageScale, sliceRoom });

function startComposerOriginalUpload(
  draftKey: string,
  id: string,
  machineId: string,
  blob: Blob,
  name: string,
  uploadDest: string | undefined,
  canWrite: () => boolean,
) {
  void import("../../lib/image-originals").then(({ startOriginalUpload }) =>
    startOriginalUpload(id, machineId, blob, name, uploadDest).then((path) => {
      if (!path || !canWrite()) return;
      const cur = getComposerImages(draftKey);
      const found = cur.find((a) => a.id === id);
      if (!found || (found.originalPath === path && found.originalMachineId === machineId)) return;
      setComposerImages(draftKey, cur.map((a) => (a.id === id ? { ...a, originalPath: path, originalMachineId: machineId } : a)));
    }),
  ).catch(() => {});
}

export async function runCommentImagePicker(
  target: Parameters<CommentImagePicker>[0],
  files: File[],
  signal: AbortSignal,
  imageTarget: ImageTarget,
  roomForImage: (size: number) => "ok" | "count" | "bytes",
  commentReads: Set<object>,
  releaseLoader: () => void,
  current: (id: string | undefined) => boolean,
) {
  const { draftKey, limits, machineId, uploadDest } = imageTarget;
  const imageRoomError = (why: "count" | "bytes") => showImageRoomError(why, limits());
  releaseLoader();
  let id = typeof target === "string" ? target : undefined;
  for (const file of files) {
    if (!current(id)) return;
    if (!file.type.startsWith("image/")) {
      toast(t("chat-composeroverlays.images_only"), "error");
      continue;
    }
    const room = roomForImage(0);
    if (room !== "ok") {
      imageRoomError(room);
      return;
    }
    const read = {};
    const release = () => commentReads.delete(read);
    commentReads.add(read);
    signal.addEventListener("abort", release, { once: true });
    let image: DraftImage | null = null;
    try {
      image = await fitDraftImage(file, limits());
    } catch {
      // A failed decode or read uses the same message as an unsupported image.
    } finally {
      release();
      signal.removeEventListener("abort", release);
    }
    if (!current(id)) return;
    if (!image) {
      showImageAttachmentError(file);
      continue;
    }
    const fittedRoom = roomForImage(image.data.length);
    if (fittedRoom !== "ok") {
      imageRoomError(fittedRoom);
      continue;
    }
    if (!id && typeof target === "function") id = target();
    if (!id || !current(id)) return;
    const commentImgId = uuid();
    const added = { ...image, id: commentImgId };
    setCommentImages(draftKey, id, (images) => [...images, added]);
    if (machineId && !image.originalPreserved) {
      const quoteId = id;
      void import("../../lib/image-originals").then(({ startOriginalUpload }) =>
        startOriginalUpload(commentImgId, machineId, file, file.name || image.name, uploadDest).then((path) => {
          if (!path || !current(quoteId)) return;
          setCommentImages(draftKey, quoteId, (images) =>
            images.map((item) => (item.id === commentImgId ? { ...item, originalPath: path, originalMachineId: machineId } : item)),
          );
        }),
      ).catch(() => {});
    }
  }
}

type ExpandedProps = {
  editLabel?: string;
  value: InlineDocument;
  placeholder: string;
  selection: [number, number];
  onChange: (v: InlineDocument) => void;
  onCollapse: (sel: [number, number]) => void;
  canSend: boolean;
  blocked: boolean;
  onSend: (sel: [number, number], repeat?: boolean) => void;
};

type SuggestionProps = { text: string; onFill: () => void; onSend?: () => void };
type PasteProps = {
  pastedBlocks: PastedBlock[];
  onRemove: (id: string) => void;
  onExpand: (id: string, text: string) => void;
};
export function attachOriginalFromDraft(
  target: ImageTarget,
  attached: import("../../lib/composer-images").Attachment,
  image: DraftImage,
  editedOriginal: Blob | undefined,
  canWrite: () => boolean,
) {
  if (!editedOriginal || !target.machineId || image.originalPreserved) return;
  void import("../../lib/image-originals").then((m) =>
    m.prepareEditedOriginal(target.draftKey, attached.id, target.machineId!, editedOriginal, image, target.uploadDest, target.limits(), canWrite),
  ).catch(() => {});
}

export async function resolveComposerOutgoingImages(
  sent: readonly import("../../lib/composer-images").Attachment[],
  commentImages: readonly import("../../lib/drafts").CommentImage[],
  target: Pick<ImageTarget, "machineId" | "uploadDest">,
) {
  const needsOriginalResolution =
    sent.some((a) => !a.originalPreserved && Boolean(a.originalPath || a.editedOriginal || (!a.edited && a.original)))
    || commentImages.some((c) => !c.originalPreserved);
  if (!target.machineId || !needsOriginalResolution) return null;
  return (await import("../../lib/image-originals")).resolveOutgoingImages(sent, commentImages, target.machineId, target.uploadDest);
}

export function updateMarkedUpAttachment(
  draftKey: string,
  canWrite: () => boolean,
  id: string,
  img: DraftImage,
  state: EditState,
  opts?: { fullBlob?: Blob; machineId?: string; uploadDest?: string; limits?: () => ImageLimits },
) {
  if (!canWrite()) return;
  const images = getComposerImages(draftKey);
  const old = images.find((a) => a.id === id);
  // a long picture is never marked up: the edit would send it whole, without its slices (#35218)
  if (!old || !canMarkUp(old)) return;
  // Cancel any stale original upload from before this edit.
  void import("../../lib/image-originals").then(({ cancelOriginalUpload }) => cancelOriginalUpload(id)).catch(() => {});
  // the picture as it came stays the source (the first edit's tile URL, kept); the earlier result goes
  const source = old.edited?.source ?? old.url;
  const baseImg: DraftImage = {
    name: img.name,
    mime: img.mime,
    data: img.data,
    ...(img.originalPreserved ? { originalPreserved: true } : {}),
  };
  const updated = fromDraftImage(baseImg, old.id, { source, ...state }, old.original);
  if (opts?.fullBlob) updated.editedOriginal = opts.fullBlob;
  setComposerImages(draftKey, withMarkedUp(images, id, updated));

  const editedBlob = opts?.fullBlob;
  if (!editedBlob || !opts?.machineId || !opts?.limits) return;
  const machineId = opts.machineId;
  const uploadDest = opts.uploadDest;
  const lim = opts.limits();
  void import("../../lib/image-originals").then((m) =>
    m.prepareEditedOriginal(draftKey, id, machineId, editedBlob, { ...baseImg, name: img.name || old.name }, uploadDest, lim, canWrite, (live) => live.edited?.edits === state.edits),
  ).catch(() => {});
}

type ImageStageOverlayProps = {
  imageStage: Omit<ComposerImageStageProps, "onUpdateAttachment"> & {
    onUpdateAttachment?: ComposerImageStageProps["onUpdateAttachment"];
    draftKey?: string;
    imageTarget?: ImageTarget;
    canWriteDraft?: () => boolean;
  };
};
type ConfirmOverlayProps = {
  confirm: {
    word: string;
    message: string;
    onConfirm: () => void;
  };
  onClose: () => void;
};

type PreviewProps = {
  placements: ComposerLayoutPlan["draftTools"];
  preview: boolean;
  input: React.RefObject<InlineMentionInputHandle | null>;
  ime: ReturnType<typeof useComposition>;
  showExpand: boolean;
  draft: InlineDocument;
  mid?: string;
  cwd?: string;
  onSend: React.KeyboardEventHandler<HTMLElement>;
  onPaste: React.ClipboardEventHandler<HTMLElement>;
  onPreview: () => void;
};

export function DraftPreview({ placements, preview, input, ime, showExpand, draft, mid, cwd, onSend, onPaste, onPreview }: PreviewProps) {
  const tools = projectComposerDraftTools(placements);
  const id = useId();
  const pane = useRef<HTMLDivElement>(null);
  const toggleExpanded = () => {
    if (ime.tracker.current.active) return;
    if (preview) input.current?.focus({ preventScroll: true });
    else {
      countUse(COMPOSER_DRAFT_PREVIEW);
      onPreview();
    }
  };
  const onKeyDown = (e: React.KeyboardEvent<HTMLElement>) => {
    if (!preview || e.defaultPrevented || ime.busy(e.nativeEvent)) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      toggleExpanded();
    } else if (e.currentTarget !== pane.current || e.currentTarget.closest("[hidden],[inert],[aria-hidden=true]")) {
      return;
    } else if (enterSends(e, false)) {
      // Plain Enter still activates a focused link. Only the explicit send chord belongs to the draft.
      onSend(e);
    } else if (isComposerTypingKey(e.nativeEvent, e.currentTarget)) {
      // Reopen this editor before the browser inserts the character. Window shortcuts must not reuse the key.
      e.stopPropagation();
      focusComposerInput(e.currentTarget);
    }
  };
  const paste = (e: React.ClipboardEvent<HTMLDivElement>) => {
    if (e.defaultPrevented || ime.tracker.current.active || e.currentTarget.closest("[hidden],[inert],[aria-hidden=true]")) return;
    focusComposerInput(e.currentTarget);
    const field = input.current;
    const el = field?.element;
    if (!field || !el || el !== document.activeElement) return;
    // Files and large text go through the same staging path as a paste in the field.
    onPaste(e);
    if (e.defaultPrevented) return;
    const text = e.clipboardData.getData("text/plain").replace(/\r\n?/g, "\n");
    if (!text) return;
    e.preventDefault();
    // The paste targeted the read-only pane. Use a native edit for textarea undo, or the field's
    // logical selection for inline references and browsers without insertText.
    if (el instanceof HTMLTextAreaElement && document.execCommand?.("insertText", false, text)) return;
    field.replaceRange(field.selection(), [text]);
  };
  useLayoutEffect(() => {
    const region = pane.current;
    if (!region) return;
    region.focus({ preventScroll: true });
    return registerPreviewEditor(region, () => {
      const field = input.current;
      if (!field?.element || field.element.matches(":disabled,[aria-disabled=true],[readonly],[aria-readonly=true]")) {
        region.focus();
        return;
      }
      // The browser's next key action and callers placing the caret need the visible editor before we return.
      flushSync(() => field.focus({ preventScroll: true }));
    });
  }, [preview, input]);

  const label = t(preview ? "chat-composeroverlays.back_to_edit" : "chat-composeroverlays.message_preview");
  return (
    <>
      {preview && (
        <div ref={pane} id={id} data-composer-input="" role="region" aria-label={t("chat-composeroverlays.message_preview")}
          tabIndex={0} onKeyDown={onKeyDown} onPaste={paste} style={{ maxHeight: INPUT_MAX }}
          className="mr-10 overflow-auto overscroll-contain px-2 py-1.5 text-ink [overflow-wrap:anywhere]">
          <ComposerDraftPreview.Provider value>
            <MarkdownOnDemand text={visibleInlineText(draft)} mid={mid} cwd={cwd} readOnly sharePreview />
          </ComposerDraftPreview.Provider>
        </div>
      )}
      {tools.showPreview && (
        <button type="button" data-ui-placement={COMPOSER_DRAFT_PREVIEW}
          disabled={ime.composing} aria-expanded={preview} aria-controls={preview ? id : undefined}
          aria-label={label} title={label} onClick={toggleExpanded} onKeyDown={onKeyDown}
          className={cx("touch-hit absolute top-0.5 flex size-7 items-center justify-center rounded-control text-ink-2 hover:bg-hover hover:text-ink disabled:opacity-50",
            showExpand ? "right-11" : "right-0", preview && "bg-hover text-ink")}>
          <Icon name={preview ? "pencil" : "eye"} size={15} />
        </button>
      )}
    </>
  );
}

function imageStageProps(stage: ImageStageOverlayProps["imageStage"]): ComposerImageStageProps {
  const { draftKey, imageTarget, canWriteDraft, onUpdateAttachment, ...rest } = stage;
  const key = imageTarget?.draftKey ?? draftKey;
  return {
    ...rest,
    onUpdateAttachment:
      onUpdateAttachment ??
      ((id, img, state, fullBlob) => key && canWriteDraft && updateMarkedUpAttachment(key, canWriteDraft, id, img, state, {
        fullBlob,
        machineId: imageTarget?.machineId,
        uploadDest: imageTarget?.uploadDest,
        limits: imageTarget?.limits,
      })),
  };
}

/** Conditional composer extras share one chunk and one first-screen loader. */
export function ComposerOverlay(props: ExpandedProps | SuggestionProps | PasteProps | ImageStageOverlayProps | ConfirmOverlayProps | { dropHint: true }) {
  if ("dropHint" in props) return <DropHint />;
  if ("imageStage" in props) return <ComposerImageStage {...imageStageProps(props.imageStage)} />;
  if ("confirm" in props) return <ConfirmDialog {...props} />;
  if ("pastedBlocks" in props) return <PastedBlocks {...props} />;
  return "value" in props ? <ExpandedComposer {...props} /> : <SuggestionPill {...props} />;
}

function DropHint() {
  return (
    <div className="pointer-events-none absolute inset-0 z-20 flex items-center justify-center rounded-[14px] bg-surface/80 backdrop-blur-[2px]">
      <span className="inline-flex items-center gap-1.5 rounded-full border border-accent/30 bg-surface px-3 py-1 text-xs font-medium text-accent shadow-card">
        <Icon name="image" size={14} />
        {t("chat-composeroverlays.drop_here")}
      </span>
    </div>
  );
}

function ConfirmDialog({ confirm, onClose }: ConfirmOverlayProps) {
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("chat-composeroverlays.confirm_run_title", { word: confirm.word })}
      width={400}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" onClick={confirm.onConfirm}>
            {t("chat-composeroverlays.confirm_ok")}
          </Button>
        </>
      }
    >
      <p className="text-[length:var(--chat-secondary)] leading-relaxed text-ink-2">{confirm.message}</p>
    </Dialog>
  );
}

function PastedBlocks({ pastedBlocks, onRemove, onExpand }: PasteProps) {
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {pastedBlocks.map((block) => (
        <PastedChip key={block.id} text={block.text} onRemove={() => onRemove(block.id)} onExpand={() => onExpand(block.id, block.text)} />
      ))}
    </div>
  );
}

/** A pasted block's chip (the owner, 2026-12-02): a resting pointer or a click opens its whole text in a scrollable card
 *  above it, with its lines and characters and Expand into the box; nothing unfolds inside the composer any more. */
function PastedChip({ text, onRemove, onExpand }: { text: string; onRemove: () => void; onExpand: () => void }) {
  const pop = useHoverPopover();
  const label = t("chat-composeroverlays.pasted_chip", { count: text.length });
  return (
    <span data-pasted-chip className={cx(
      "inline-flex h-7 max-w-full items-center gap-1 rounded-control border pr-1 pl-2 text-label transition-colors",
      pop.open ? "border-accent/40 bg-accent-tint text-accent-ink" : "border-line bg-inset text-ink-2 hover:bg-hover",
    )}>
      <button ref={pop.anchorRef} type="button" aria-expanded={Boolean(pop.open)} aria-haspopup="dialog"
        onPointerEnter={pop.enter} onPointerLeave={pop.leave} onClick={pop.toggle}
        className="inline-flex min-w-0 items-center gap-1.5 truncate" title={t("chat-composeroverlays.pasted_preview_hint")}>
        <Icon name="paste" size={12} className="shrink-0 opacity-75" />
        <span className="truncate">{label}</span>
      </button>
      <button type="button" aria-label={t("chat-composeroverlays.pasted_remove")} title={t("chat-composeroverlays.pasted_remove")} onClick={onRemove}
        className="touch-hit ml-0.5 flex size-5 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover hover:text-ink">
        <Icon name="x" size={11} stroke={2.4} />
      </button>
      {pop.open && (
        <PastedPopover text={text} label={label} anchorRef={pop.anchorRef} popRef={pop.popRef} autoFocus={pop.byKeyboard}
          onExpand={() => { pop.close(); onExpand(); }} onPointerEnter={pop.enter} onPointerLeave={pop.leave} />
      )}
    </span>
  );
}

/** The pasted text in full, above its chip (the composer sits low), scrolling inside a card at most 460 px tall. */
function PastedPopover({ text, label, anchorRef, popRef, autoFocus, onExpand, onPointerEnter, onPointerLeave }: {
  text: string;
  label: string;
  anchorRef: React.RefObject<HTMLButtonElement | null>;
  popRef: React.RefObject<HTMLDivElement | null>;
  autoFocus: boolean;
  onExpand: () => void;
  onPointerEnter: (e: React.PointerEvent) => void;
  onPointerLeave: (e: React.PointerEvent) => void;
}) {
  const [place, setPlace] = useState<ReturnType<typeof placeBeside> | null>(null);
  useLayoutEffect(() => {
    const update = () => {
      const chip = anchorRef.current?.parentElement;
      if (chip) setPlace(placeBeside(chip.getBoundingClientRect(), 560, { prefer: "above", maxHeight: 460 }));
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [anchorRef]);
  useEffect(() => {
    if (autoFocus) popRef.current?.querySelector<HTMLElement>("[data-pasted-text]")?.focus({ preventScroll: true });
  }, [autoFocus, popRef]);
  const lines = text.split(/\r?\n/).length;
  return createPortal(
    <div
      ref={popRef}
      role="dialog"
      aria-label={label}
      data-pasted-popover
      onPointerEnter={onPointerEnter}
      onPointerLeave={onPointerLeave}
      className="fixed z-40 flex flex-col overflow-hidden rounded-[12px] border border-line-strong bg-surface text-ink shadow-overlay"
      style={{
        width: "min(560px, calc(100vw - 16px))",
        left: place?.left ?? 8,
        top: place?.top,
        bottom: place?.bottom,
        maxHeight: place?.maxHeight ?? 320,
        visibility: place ? undefined : "hidden",
        animation: `pop-in 140ms ${EASE} both`,
      }}
    >
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line px-3 py-2 text-label text-ink-3">
        <span>{t("chat-composeroverlays.pasted_stats", { lines, chars: text.length })}</span>
        <button type="button" data-pasted-expand onClick={onExpand} className="font-medium text-accent-ink hover:underline">
          {t("chat-composeroverlays.pasted_expand")}
        </button>
      </div>
      {/* focusable so the keys scroll it */}
      <pre data-pasted-text tabIndex={0} className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 py-2 font-mono text-submeta leading-[1.5] whitespace-pre-wrap text-ink-2 outline-none [overflow-wrap:anywhere]">
        {text}
      </pre>
    </div>,
    document.body,
  );
}

/** The draft full screen on a phone (#5688): collapse at the top right, the text filling the visible height, send at the
 *  bottom right. It edits the box's own draft; closing hands back the caret so the box picks up where this left off. */
function ExpandedComposer({ editLabel, value, placeholder, selection, onChange, onCollapse, canSend, blocked, onSend }: ExpandedProps) {
  const panel = useRef<HTMLDivElement>(null);
  const field = useRef<InlineMentionInputHandle>(null);
  const start = useRef(selection);
  const ime = useComposition();
  useModalFocus(panel);
  useLayoutEffect(() => {
    const el = field.current;
    if (!el) return;
    el.focus({ preventScroll: true });
    el.setSelectionRange(start.current[0], start.current[1]);
  }, []);
  const sel = (): InlineSelection => {
    const end = editorText(value).length;
    return field.current?.selection() ?? [end, end];
  };
  // Back collapses it, as the collapse button does, and stays in the chat
  useCloseOnBack(true, () => onCollapse(sel()), useMedia(NARROW));
  return createPortal(
    <div
      ref={panel}
      role="dialog"
      aria-modal="true"
      aria-label={editLabel ?? t("chat-composer.message")}
      tabIndex={-1}
      data-testid="composer-expanded"
      className="fixed inset-x-0 z-50 flex flex-col bg-surface outline-none"
      style={{ top: "var(--kb-top)", height: "var(--kb-h)", animation: `fade-in 160ms ease-out both` }}
      onKeyDown={(e) => {
        if (e.key === "Escape" && !ime.busy(e.nativeEvent)) {
          e.preventDefault();
          e.stopPropagation();
          onCollapse(sel());
        }
      }}
    >
      <div className="flex justify-end px-2 pt-[max(env(safe-area-inset-top),8px)]">
        <button
          type="button"
          data-testid="composer-collapse"
          aria-label={t("chat-composeroverlays.collapse")}
          title={t("chat-composeroverlays.collapse")}
          onClick={() => onCollapse(sel())}
          className="touch-hit flex size-9 items-center justify-center rounded-[10px] text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="collapse" size={18} stroke={2} />
        </button>
      </div>
      <ComposerField
        inputRef={field}
        value={value}
        onChange={onChange}
        {...ime.handlers}
        onBlur={ime.onBlur}
        onKeyDown={(e) => {
          if (ime.busy(e.nativeEvent)) return;
          // The full editor always keeps plain Enter as a newline; an explicit Mod+Enter sends on any pointer.
          if (editLabel || !enterSends(e, false)) return;
          e.preventDefault();
          if (canSend || blocked) onSend(sel(), e.repeat);
        }}
        placeholder={placeholder}
        label={editLabel ?? t("chat-composer.message")}
        className="relative min-h-0 w-full flex-1 resize-none overflow-y-auto bg-transparent px-5 py-1 text-[16px] leading-[24px] text-ink outline-none [overflow-wrap:anywhere] placeholder:text-ink-3"
      />
      {!editLabel && <div className="flex justify-end px-3 pt-2 pb-[max(env(safe-area-inset-bottom),12px)]">
        <button
          type="button"
          data-testid="composer-expanded-send"
          aria-label={t("chat-composer.send")}
          disabled={!canSend}
          onClick={() => onSend(sel())}
          className="touch-hit flex size-9 shrink-0 items-center justify-center rounded-full transition-[background-color,color,transform] duration-200 enabled:active:scale-[0.94]"
          style={{ background: canSend ? "var(--ink)" : "var(--line-strong)", color: canSend ? "var(--surface)" : "var(--ink-2)" }}
        >
          <Icon name="up" size={18} stroke={2.4} />
        </button>
      </div>}
    </div>,
    document.body,
  );
}

/** The suggested next message over the box (iOS SuggestionPill): the row fills it in, the arrow sends it as it is; a
 *  risky one (no onSend) has no arrow (#4644). */
function SuggestionPill({ text, onFill, onSend }: SuggestionProps) {
  return (
    <div data-testid="composer-suggestion" className="mb-2 flex items-center gap-1 rounded-full bg-surface p-1 pl-1 shadow-card" style={{ animation: `fade-up 200ms ${EASE} both` }}>
      <button
        type="button"
        onMouseDown={(e) => e.preventDefault()}
        onClick={onFill}
        aria-label={t("chat-composeroverlays.suggestion_label", { suggestion: text })}
        title={hasFinePointer() ? t("chat-composeroverlays.suggestion_use_hint") : undefined}
        className="touch-hit flex min-w-0 flex-1 items-center gap-2 rounded-full py-1 pr-1 pl-2.5 text-left transition-colors hover:bg-hover"
      >
        <Icon name="sparkles" size={13} stroke={2} className="shrink-0 text-accent" />
        <span className="min-w-0 flex-1 truncate text-[12.5px] text-ink-2">{text}</span>
        <span className="shrink-0 whitespace-nowrap text-[12px] font-medium text-accent">{t("chat-composeroverlays.suggestion_use")}</span>
      </button>
      {onSend && (
        <button
          type="button"
          onMouseDown={(e) => e.preventDefault()}
          onClick={onSend}
          aria-label={t("chat-composeroverlays.suggestion_send")}
          title={t("chat-composeroverlays.suggestion_send")}
          className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-full text-ink-3 transition-[background-color,color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.94]"
        >
          <Icon name="up" size={15} stroke={2.4} />
        </button>
      )}
    </div>
  );
}
