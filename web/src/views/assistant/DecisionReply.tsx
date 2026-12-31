import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, enc, errorText, isTransient } from "../../lib/api";
import { reconcileTodoAnswerRow } from "../../lib/accept-brief";
import { answerTaken, recordedRefusal } from "../../lib/answer-taken";
import { canonicalAskRound, sameAskRound } from "../../lib/ask-round";
import { dropDecisionReplyDraft, readDecisionReplyDraft, writeDecisionReplyDraft } from "../../lib/card-drafts";
import { preloadRoutedAnswer, sendRoutedAnswer } from "../../lib/feed";
import { useComposition } from "../../lib/ime";
import { apiOpTaskTwin } from "../../lib/ops-task-twin";
import { taskOwnerHeaders } from "../../lib/task-twin";
import { getState, hubHas, refreshTodos, useStore } from "../../lib/store";
import type { TodoAskAnswered, TodoAskAnswerImage } from "../../lib/todo-view-wire";
import type { Todo, TodoAsk } from "../../lib/todos";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, Spinner, cx } from "../../ui/atoms";
import { DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT, fitAutoTextarea } from "../../ui/AutoGrowingTextarea";
import { Icon } from "../../ui/icons";
import { CONVERSATION_DECISION_REPLY_IMAGES, projectConversationTaskTray } from "./conversation-task-tray-placements";
import type { ReplyImageItem } from "./decision-reply-images";

export type ReplyTodo = Pick<Todo, "id" | "origin" | "manager" | "view"> & { title?: string };
export type ReplyTarget = { askId: string } | { conversation: string };

const DECISION_REPLY_IMAGES_FEATURE = "decision_reply_images";
const loadReplyImages = () => import("./decision-reply-images");

export { sameAskRound } from "../../lib/ask-round";

const MAX_REPLY_HEIGHT = DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT;

export function decisionReplyTarget(
  todo: ReplyTodo,
  ask: TodoAsk,
  supportsTodoAsks = hubHas(getState().features, "todo_asks"),
): ReplyTarget | undefined {
  const projected = todo.view?.asks?.find(
    (item) =>
      item.home === "todo" &&
      item.kind === "decision" &&
      Boolean(item.id) &&
      !item.id.startsWith("step:") &&
      sameAskRound(item.round, ask.asked_at),
  );
  if (projected) return { askId: projected.id };
  if (todo.origin) return { conversation: todo.origin };
  const askedAt = ask.asked_at?.trim();
  if (supportsTodoAsks && askedAt) return { askId: `todo:decision@${askedAt}` };
  return undefined;
}

/** What the reply says of an answer the hub took (#25289): on its way while recorded and not yet with the Agent, recorded
 *  for the supervisor when no Agent could take it, else recorded as the Agent's. */
function answerReceipt(taken: "accepted" | "recorded" | "pending"): string {
  if (taken === "pending") return t("assistant-brief.recorded_pending_delivery");
  return t(taken === "recorded" ? "assistant-brief.recorded_not_delivered" : "assistant-decisionrow.answer_recorded");
}

function revokeURL(url: string | undefined) {
  if (url && typeof URL.revokeObjectURL === "function") {
    try { URL.revokeObjectURL(url); } catch { /* ignore */ }
  }
}

/** The inline custom-instruction composer shared by a decision row and the to-do's own card. */
export function DecisionReply({
  id,
  todo,
  ask,
  target,
  admission,
  disabled = false,
  onBusyChange,
  onUncertainChange,
  onActiveChange,
  onFocus,
  onAnswered,
  autoFocus = false,
  onClose,
}: {
  id: string;
  todo: ReplyTodo;
  ask: TodoAsk;
  target: ReplyTarget;
  admission?: { current: boolean };
  disabled?: boolean;
  onBusyChange?: (busy: boolean) => void;
  onUncertainChange?: (uncertain: boolean) => void;
  onActiveChange?: (active: boolean) => void;
  onFocus?: () => void;
  onAnswered?: () => void;
  /** Opened on request (#23364): the field takes the focus as it appears. */
  autoFocus?: boolean;
  /** Escape on an empty field puts it away again; absent where the field is always there. */
  onClose?: () => void;
}) {
  const ime = useComposition();
  const fieldRef = useRef<HTMLTextAreaElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const hasFindingDrop = Boolean(ask.options?.some((o) => o.drops_findings?.length));
  const canAttachImages = useStore((s) => hubHas(s.features, DECISION_REPLY_IMAGES_FEATURE)) && !hasFindingDrop;
  const phone = useMedia(PHONE);
  const publicPlacements = usePublicUIPlacements();
  const taskTrayPlacements = useMemo(() => projectConversationTaskTray(publicPlacements, phone ? "compact" : "regular"), [publicPlacements, phone]);
  const roundKey = `${todo.manager ?? ""}\u0000${todo.id}\u0000${canonicalAskRound(ask.asked_at)}`;
  const [scope, setScope] = useState<{ key: string; epoch: number }>(() => ({ key: roundKey, epoch: 1 }));
  const [draft, setDraft] = useState(() => readDecisionReplyDraft(todo.id, ask.asked_at, todo.manager));
  const [images, setImages] = useState<ReplyImageItem[]>([]);
  const [loadingImages, setLoadingImages] = useState(0);
  const [dragging, setDragging] = useState(false);
  const [focused, setFocused] = useState(false);
  const [busy, setBusy] = useState(false);
  const [receipt, setReceipt] = useState("");
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(false);
  if (scope.key !== roundKey) {
    setScope({ key: roundKey, epoch: scope.epoch + 1 });
    setDraft(readDecisionReplyDraft(todo.id, ask.asked_at, todo.manager));
    setImages([]);
    setLoadingImages(0);
    setDragging(false);
    setFocused(false);
    setBusy(false);
    setReceipt("");
    setError("");
    setUncertain(false);
  }
  const ownAdmission = useRef(false);
  const sending = admission ?? ownAdmission;
  const activeEpoch = useRef(0);
  const requestSeq = useRef(0);
  const imageSeq = useRef(0);
  const imagesRef = useRef(images);
  const pendingLoadsRef = useRef(0);
  const imageQueueRef = useRef(Promise.resolve());
  const liveUrlsRef = useRef(new Set<string>());
  const ownedLock = useRef<{ epoch: number; seq: number; target: { current: boolean }; settled: boolean } | null>(null);
  const reportedUncertain = useRef(false);
  const text = draft.trim();
  const readyImages = images.filter((x): x is ReplyImageItem & { mime: string; data: string } => !x.preparing && Boolean(x.mime && x.data));
  const preparingImages = loadingImages > 0 || images.some((x) => x.preparing);
  const hasContent = Boolean(text || readyImages.length);
  const active = !receipt && (focused || Boolean(draft) || Boolean(images.length) || loadingImages > 0 || busy || Boolean(error) || uncertain);

  useLayoutEffect(() => {
    imagesRef.current = images;
  }, [images]);

  const onBusyChangeRef = useRef(onBusyChange);
  const onUncertainChangeRef = useRef(onUncertainChange);
  const onActiveChangeRef = useRef(onActiveChange);
  const onAnsweredRef = useRef(onAnswered);
  useLayoutEffect(() => {
    onBusyChangeRef.current = onBusyChange;
    onUncertainChangeRef.current = onUncertainChange;
    onActiveChangeRef.current = onActiveChange;
    onAnsweredRef.current = onAnswered;
  }, [onBusyChange, onUncertainChange, onActiveChange, onAnswered]);

  useLayoutEffect(() => {
    if (autoFocus) fieldRef.current?.focus();
  }, [autoFocus]);

  useLayoutEffect(() => {
    activeEpoch.current = scope.epoch;
    pendingLoadsRef.current = 0;
    imageQueueRef.current = Promise.resolve();
    return () => {
      activeEpoch.current = 0;
      pendingLoadsRef.current = 0;
      for (const url of liveUrlsRef.current) revokeURL(url);
      liveUrlsRef.current.clear();
      const held = ownedLock.current;
      if (held && held.epoch === scope.epoch) {
        ownedLock.current = null;
        held.target.current = false;
        onBusyChangeRef.current?.(false);
      }
      if (reportedUncertain.current) {
        reportedUncertain.current = false;
        onUncertainChangeRef.current?.(false);
      }
    };
  }, [scope.epoch]);

  useLayoutEffect(() => {
    onActiveChangeRef.current?.(active);
  }, [active]);
  useLayoutEffect(() => () => onActiveChangeRef.current?.(false), []);

  const routed = "conversation" in target;
  useEffect(() => {
    if (routed) void preloadRoutedAnswer();
  }, [routed]);

  // Keep the focused input inside the scroll viewport after releasing sticky positioning.
  useEffect(() => {
    if (!focused) return;
    fieldRef.current?.scrollIntoView?.({ block: "nearest" });
    const frame = requestAnimationFrame(() => {
      if (document.activeElement === fieldRef.current) {
        fieldRef.current?.scrollIntoView?.({ block: "nearest" });
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [focused]);

  useLayoutEffect(() => {
    if (receipt) return;
    writeDecisionReplyDraft(todo.id, ask.asked_at, draft, todo.manager);
  }, [todo.id, ask.asked_at, todo.manager, draft, receipt]);

  useLayoutEffect(() => {
    const el = fieldRef.current;
    if (el) fitAutoTextarea(el, draft, ime.composing, MAX_REPLY_HEIGHT);
  }, [draft, ime.composing, scope.epoch]);

  const updateImages = (updater: (prev: ReplyImageItem[]) => ReplyImageItem[]) => {
    setImages((prev) => {
      const next = updater(prev);
      imagesRef.current = next;
      return next;
    });
  };

  const dismiss = (imageId: string) => {
    if (busy || uncertain) return;
    updateImages((prev) => {
      const item = prev.find((x) => x.id === imageId);
      if (item) {
        liveUrlsRef.current.delete(item.url);
        revokeURL(item.url);
      }
      return prev.filter((x) => x.id !== imageId);
    });
  };

  const addImageFiles = (picked: FileList | File[]) => {
    const runEpoch = scope.epoch;
    if (!canAttachImages || disabled || busy || uncertain || receipt || activeEpoch.current !== runEpoch) return;
    const files = Array.from(picked);
    if (!files.length) return;
    pendingLoadsRef.current += 1;
    setLoadingImages(pendingLoadsRef.current);
    const run = async () => {
      try {
        const helper = await loadReplyImages();
        if (activeEpoch.current !== runEpoch) return;
        await helper.processReplyImageBatch(files, {
          isCurrent: () => activeEpoch.current === runEpoch,
          getImages: () => imagesRef.current,
          setImages: updateImages,
          nextId: () => `dr-img-${++imageSeq.current}`,
          trackUrl: (u) => { liveUrlsRef.current.add(u); },
          untrackUrl: (u) => { liveUrlsRef.current.delete(u); },
          setError,
        });
      } catch {
        if (activeEpoch.current === runEpoch) setError(t("assistant-decisionrow.reply_images_invalid"));
      } finally {
        if (activeEpoch.current === runEpoch) {
          pendingLoadsRef.current = Math.max(0, pendingLoadsRef.current - 1);
          setLoadingImages(pendingLoadsRef.current);
        }
      }
    };
    imageQueueRef.current = imageQueueRef.current.then(run, run);
  };

  const send = async () => {
    const runEpoch = scope.epoch;
    if (!hasContent || preparingImages || pendingLoadsRef.current > 0 || disabled || sending.current || receipt || uncertain || activeEpoch.current !== runEpoch) return;
    const wireImages: TodoAskAnswerImage[] = readyImages.map((item) => ({
      mime: item.mime,
      data: item.data,
      ...(item.name ? { name: item.name } : {}),
    }));
    const runSeq = ++requestSeq.current;
    const lockTarget = sending;
    lockTarget.current = true;
    ownedLock.current = { epoch: runEpoch, seq: runSeq, target: lockTarget, settled: false };
    const isCurrent = () => activeEpoch.current === runEpoch && ownedLock.current?.seq === runSeq;
    setBusy(true);
    setError("");
    onBusyChangeRef.current?.(true);
    let settled = false;
    try {
      if ("askId" in target) {
        const owner = credentialOwner();
        const encodedTodo = enc(todo.id);
        // W2-S5b: canonical /tasks twin first with the strict pre-handler N-1 fallback to /todos. The op id and
        // owner selector are preserved across both attempts and gap retries (apiOpTaskTwin).
        const ownerHeaders = taskOwnerHeaders(encodedTodo, todo.manager);
        const payload: { text?: string; images?: TodoAskAnswerImage[] } = {};
        if (text) payload.text = text;
        if (wireImages.length > 0) payload.images = wireImages;
        const result = await apiOpTaskTwin<TodoAskAnswered>(
          `/tasks/${encodedTodo}/asks/${enc(target.askId)}/answer`,
          `/todos/${encodedTodo}/asks/${enc(target.askId)}/answer`,
          {
            method: "POST",
            headers: ownerHeaders,
            json: payload,
            isAuthContextCurrent: () => credentialOwner() === owner && isCurrent(),
          },
        );
        if (!isCurrent()) return;
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        dropDecisionReplyDraft(todo.id, ask.asked_at, todo.manager);
        setReceipt(answerReceipt(answerTaken(result.delivered)));
        onAnsweredRef.current?.();
        void refreshTodos();
      } else {
        const delivered = await sendRoutedAnswer(target.conversation, text, {
          todoId: todo.id,
          askedAt: ask.asked_at,
          manager: todo.manager,
          ...(wireImages.length > 0 ? { images: wireImages } : {}),
        });
        if (!isCurrent()) return;
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        dropDecisionReplyDraft(todo.id, ask.asked_at, todo.manager);
        setReceipt(answerReceipt(answerTaken(delivered)));
        onAnsweredRef.current?.();
      }
    } catch (e) {
      if (!isCurrent()) return;
      if (recordedRefusal(e)) { // kept, refused before anything was typed: not a failed answer; sending again resends it
        setError(t("assistant-brief.recorded_refused"));
      } else if (e instanceof ApiError && e.code === "ask_stale") {
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        dropDecisionReplyDraft(todo.id, ask.asked_at, todo.manager);
        const row = e.body?.todo as Todo | undefined;
        if (row) reconcileTodoAnswerRow(row, todo.id, todo.manager);
        setReceipt(t("assistant-brief.handled"));
        onAnsweredRef.current?.();
        void refreshTodos();
      } else if (e instanceof ApiError && e.code === "send_in_doubt") {
        setError(errorText(e));
        setUncertain(true);
        reportedUncertain.current = true;
        onUncertainChangeRef.current?.(true);
        void refreshTodos();
      } else if (isTransient(e)) {
        setError(t("assistant-decisionrow.reply_unconfirmed"));
        setUncertain(true);
        reportedUncertain.current = true;
        onUncertainChangeRef.current?.(true);
        void refreshTodos();
      } else {
        setError(t("assistant-decisionrow.failed", { error: errorText(e) }));
      }
    } finally {
      if (isCurrent()) {
        setBusy(false);
        if (!settled) {
          ownedLock.current = null;
          lockTarget.current = false;
          onBusyChangeRef.current?.(false);
        }
      }
    }
  };

  const ariaLabel = todo.title
    ? t("assistant-decisionrow.another_row", { title: todo.title })
    : t("assistant-decisionrow.reply_label");

  if (receipt) return <p id={id} role="status" data-decision-done className="text-label text-ink-2">{receipt}</p>;
  return (
    <form
      id={id}
      aria-label={ariaLabel}
      data-decision-reply
      onDragOver={(e) => {
        if (canAttachImages && !disabled && !busy && !uncertain && e.dataTransfer?.types?.includes("Files")) {
          e.preventDefault();
          setDragging(true);
        }
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDragging(false);
      }}
      onDrop={(e) => {
        if (!canAttachImages || disabled || busy || uncertain || !e.dataTransfer?.files?.length) return;
        e.preventDefault();
        e.stopPropagation();
        setDragging(false);
        addImageFiles(e.dataTransfer.files);
      }}
      className={cx("flex min-w-0 flex-col pt-1", dragging && "rounded-control bg-accent-tint/30 ring-1 ring-accent")}
      onSubmit={(e) => {
        e.preventDefault();
        void send();
      }}
    >
      {images.length > 0 && (
        <div className="mb-1.5 flex flex-wrap gap-1.5" data-decision-reply-attachments>
          {images.map((item) => (
            <span
              key={item.id}
              data-attachment-id={item.id}
              data-preparing={item.preparing ? "" : undefined}
              aria-busy={item.preparing || undefined}
              title={item.name}
              className="group/att relative size-[52px] shrink-0 rounded-control bg-field p-px ring-1 ring-inset ring-line"
            >
              {item.url && (
                <img
                  src={item.url}
                  alt={item.name}
                  className={cx("size-full rounded-control object-cover", item.preparing && "opacity-50 blur-[2px]")}
                />
              )}
              {item.preparing && (
                <span aria-hidden="true" className="pointer-events-none absolute inset-0 flex items-center justify-center">
                  <span className="flex size-5 items-center justify-center rounded-full bg-surface/85 shadow-hairline">
                    <Spinner size={12} />
                  </span>
                </span>
              )}
              {!busy && !uncertain && (
                <button
                  type="button"
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => dismiss(item.id)}
                  aria-label={t("ui-attachmenttray.remove", { name: item.name })}
                  className="absolute -top-1.5 -right-1.5 flex size-5 items-center justify-center rounded-full border border-line bg-surface text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink"
                >
                  <Icon name="x" size={11} />
                </button>
              )}
            </span>
          ))}
        </div>
      )}
      <div className="flex min-w-0 items-end gap-1.5">
        {canAttachImages && taskTrayPlacements.showDecisionReplyImages && (
          <>
            <input
              ref={fileInputRef}
              type="file"
              accept="image/*"
              multiple
              hidden
              data-decision-reply-file-input
              onChange={(e) => {
                if (e.target.files) void addImageFiles(e.target.files);
                e.target.value = "";
              }}
            />
            {/* picks image attachments for the Needs-you custom reply composer (core/conversation.decision-reply-images) */}
            <button
              type="button"
              data-ui-placement={CONVERSATION_DECISION_REPLY_IMAGES}
              data-decision-reply-attach
              onClick={() => fileInputRef.current?.click()}
              disabled={disabled || busy || uncertain}
              aria-label={t("assistant-decisionrow.reply_add_images")}
              title={t("assistant-decisionrow.reply_add_images")}
              className="touch-hit flex size-8 shrink-0 items-center justify-center rounded-control border border-line bg-surface text-ink-2 transition-colors duration-150 enabled:hover:bg-hover enabled:hover:text-ink disabled:opacity-45 max-sm:size-11 @max-md/decision:size-11"
            >
              <Icon name="clip" size={15} />
            </button>
          </>
        )}
        <textarea
          ref={fieldRef}
          aria-label={ariaLabel}
          placeholder={t("assistant-decisionrow.reply_placeholder")}
          rows={1}
          enterKeyHint="send"
          value={draft}
          disabled={disabled}
          readOnly={busy || uncertain}
          onFocus={() => {
            setFocused(true);
            onFocus?.();
          }}
          onBlur={() => {
            ime.onBlur();
            setFocused(false);
          }}
          onChange={(e) => setDraft(e.target.value)}
          onPaste={(e) => {
            if (!canAttachImages || disabled || busy || uncertain) return;
            const raw = e.clipboardData;
            const files = raw?.files?.length
              ? Array.from(raw.files)
              : Array.from(raw?.items ?? []).flatMap((i) => (i.kind === "file" ? [i.getAsFile()].filter((f): f is File => Boolean(f)) : []));
            const imageFiles = files.filter((f) => f.type.startsWith("image/"));
            if (!imageFiles.length) return;
            e.preventDefault();
            addImageFiles(imageFiles);
          }}
          {...ime.handlers}
          onKeyDown={(e) => {
            if (ime.busy(e.nativeEvent)) return;
            if (e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              e.nativeEvent.stopPropagation();
              e.currentTarget.blur();
              // nothing typed or attached: the field goes away again, as it was opened on request (#23364)
              if (!draft && images.length === 0 && onClose) onClose();
              return;
            }
            if (e.key === "Enter" && ((!e.shiftKey && !e.altKey) || e.metaKey || e.ctrlKey)) {
              e.preventDefault();
              void send();
            }
          }}
          className="min-h-8 max-h-28 min-w-0 flex-1 resize-none overflow-y-auto scroll-my-14 rounded-control border border-line bg-surface px-2.5 py-1.5 text-meta leading-5 text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
        />
        <Button
          tone={hasContent ? "primary" : "secondary"}
          className="touch-hit shrink-0 max-sm:min-h-11 @max-md/decision:min-h-11"
          busy={busy}
          disabled={!hasContent || preparingImages || disabled || uncertain}
          type="submit"
        >
          {t("assistant-decisionrow.reply_send")}
        </Button>
      </div>
      <p role="status" className={busy ? "mt-1 text-label text-ink-2" : "sr-only"}>
        {busy ? t("assistant-decisionrow.reply_sending") : ""}
      </p>
      {hasFindingDrop && !error && (
        <p data-finding-drop-reply-note className="mt-1 text-label text-ink-2">
          {t("assistant-decisionrow.finding_drop_reply_note")}
        </p>
      )}
      {error && <p role="alert" className="mt-1 text-label text-red [overflow-wrap:anywhere]">{error}</p>}
    </form>
  );
}
