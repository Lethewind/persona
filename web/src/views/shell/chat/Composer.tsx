import { countUse, withUse } from "../../../lib/ui-placement-activation";
import { conversationDeletionScope, conversationKeyDeleted } from "../../../lib/conversation-deleted";
import { ephemeralChat, expiredChat } from "../../../lib/ephemeral-chat";
// Beautiful UI's Prompt Bar, wired to a session: multi-line input, / commands, @ files and sessions, image attachments
// (paste, drop, pick; click one to mark it up), files uploaded to the session's machine, send — and stop while the
// agent works and nothing is typed. Quotes, edits and edited images from the chat arrive as draft events (drafts.ts).
// Its bottom row is cindy's toolbar (#5324, at the owner's request): a bare round + that opens the + / @ panel
// (ComposerPanel.tsx) and the `leading` permission picker on the left; the model pill, a module's action, dictation,
// and the Stop and Send / Queue controls on the right.
import { Fragment, memo, Suspense, useCallback, useContext, useEffect, useId, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type Ref } from "react";
import { createPortal } from "react-dom";
import { useQuickPrompts } from "../../../lib/extension-declared";
import { promptCommands, type ComposerCommand as Command } from "../../../lib/extension-prompts";
import { AGENT_COMMANDS } from "../../../lib/composer-default-commands";
import { shownManager, useShownManager } from "../../../lib/manager-choice";
import { useSavedPromptRowSnapshot } from "../../../lib/saved-prompt-rows";
import { privatePlacementsGeneration, usePrivateUIPlacements, usePrivateUIPlacementsGeneration } from "../../../lib/ui-placements-client";
import { ComposerBottomActionSlot, ComposerLayout, StandaloneLayout, StatusControl } from "./composer-layout/host";
import { COMPOSER_VOICE_CALL, isMenuAction, isStatusControl } from "../../chat/composer-layout/resolve";
import { projectComposerDraftTools } from "../../chat/composer-draft-placements";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  projectPinnedComposerSavedPrompts,
  resolvePinnedComposerSavedPrompts,
  type PinnedSavedPromptAction,
} from "../../chat/composer-saved-prompt-placements";
import { isLoopDraft, LOOP_TEXT } from "../../../lib/loop-command";
import { credentialOwner } from "../../../lib/api";
import { registerSignInPreserver } from "../../../lib/sign-in-preservation";
import { baseName } from "../../../lib/format";
import { lazyPage } from "../../../lib/lazy-page";
import { onDemand } from "../../../lib/on-demand";
import { enterSends, hasFinePointer, PHONE, useMedia } from "../../../lib/viewport";
import { focusTaken } from "../../../lib/dock-focus";
import { overlayAbove } from "../../../lib/overlay-open";
import { useComposition } from "../../../lib/ime";
import { COMPACT_COMPOSER, COMPOSER_LINES, lineCount, offersExpand } from "../../chat/composer-grow";
import type { FollowUpDeliveryMode, FollowUpOverride } from "../../chat/follow-up-delivery";
import { markComposerDraftRecovery, wasEdgeAuthRejected, type Outgoing } from "../../../lib/composer-outgoing";
import { FollowUpModeToggle, type FollowUpModeToggleProps } from "../../chat/FollowUpModeToggle";
import { INPUT_MAX } from "../../chat/dock";
import { ComposerStagedArea } from "../../chat/ComposerStagedArea";
import { imageLimitsFor, MAX_PICTURE_SOURCE, pictureBudget, pictureRoom } from "../../../lib/image-limits";
import { filesBusy, getComposerFiles, isComposerFileBusy, readyFiles, removeFile, restoreFiles, splitFileTags, takeReadyFiles, useComposerFiles, withFiles } from "../../../lib/composer-file-drafts";
import {
  attachmentPictures,
  canMarkUp,
  cancelPreparingComposerImage,
  composerImageOrder,
  fromDraftImage,
  flushComposerImages,
  getComposerImages,
  getComposerPreparingImages,
  moveComposerImages,
  sentPictureCount,
  setComposerImages,
  stageAfterRemove,
  startPreparingComposerImage,
  takeComposerImages,
  useComposerImages,
  useComposerPreparingImages,
  withSliceNotes,
  type Attachment,
} from "../../../lib/composer-images";
import { hasImageDraft } from "../../../lib/composer-images-index";
import { addComposerPasted, getComposerPasted, getComposerPastedKeys, moveComposerPasted, removeComposerPasted, takeComposerPasted, useComposerPasted, type PastedBlock } from "../../../lib/composer-pasted";
import { activateComposer, addContext, flushContexts, getContexts, moveContexts, newContext, registerComposer, removeContext, useContexts, withContexts, type ContextRef, type ComposerHandle } from "../../../lib/links";
import { addQuote, flushQuotePayloads, getQuotes, hasDraftListener, linkTextKeepsDraft, moveQuotes, onDraftEvent, onStoredDraftChange, parseQuotes, removeQuote, replaceNeedsConfirm, restoreQuotes, sendDraft, setQuotes, splitQuotes, storeDraft, storedPageDraft, useQuotes, withQuoteBlock, type CommentImagePicker, type DraftEvent } from "../../../lib/drafts";
import { mentionAt, slashSkillAt, type MentionToken } from "../../../lib/mentions";
import { skillContext, skillDraft, splitSkillDraft } from "../../../lib/skill-mentions";
import { contextXML } from "../../../lib/context-xml";
import {
  draftText, editorText, inlineMessage, INLINE_TRAILER_START, joinInline, loadInlineMessage, readInlineDraft, sliceInline,
  writeInlineDraft, type InlineDocument, type InlineSelection,
} from "../../../lib/inline-mentions";
import { parseUserText } from "../../../lib/turns";
import { AttachmentTiles } from "../../../ui/AttachmentTray";
import { FileTiles } from "../../chat/FileTiles";
import { cx, EASE, Spinner, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { ContextChips, ContextChipList } from "../../link/ContextChips";
import { ForwardBars } from "../../chat/ForwardCard";
import { ComposerDictation, dictationAvailable } from "../../chat/ComposerDictation";
import { useDictationConfig } from "../../../lib/dictation-config";
import { ComposerField, preloadInlineField } from "../../chat/ComposerField";
import type { ComposerImageStageHandle } from "../../chat/ComposerImageStage";
import type { InlineMentionInputHandle } from "../../chat/InlineMentionInput";
import type { ComposerPanelHandle, MentionRow, MentionSource, PanelPick } from "./ComposerPanel";
import { OverlayBoundary } from "../../LazyOverlay";
import type { PlanMode } from "../../chat/PermissionPicker";
import { useSendHistory } from "../../chat/useSendHistory";
import { PERMISSIONS_COMMAND, requestPermissionPicker } from "../../../lib/permissions-command";
import { hasSlashSkillQuery, openPickerCommand, rankCommands, SLASH_LIMIT } from "../../../lib/composer-commands";
import { applyComposerListContinuation } from "../../../lib/composer-list";
import { escapeCountsForEdit, upStartsEdit, type EditLastBox } from "../../../lib/edit-last-key";
import { t } from "../../../i18n";
import type { ComposerAction } from "../../../core/module-host";

// The + / @ panel loads on picker intent.
const ComposerPanel = lazyPage(() => import("./ComposerPanel").then((m) => m.ComposerPanel));
const AssistantComposerPanel = lazyPage(() => import("../../chat/AssistantComposerPanel").then((m) => m.AssistantComposerPanel));
// Promoted + menu shortcuts stay lazy so chat-composerpanel keys never enter client-early.
const ComposerPinnedTool = lazyPage(() => import("./ComposerPinnedTool").then((m) => m.ComposerPinnedTool));
// The quote tray and its labels only load for a draft that has a quote or comment.
const QuoteBars = lazyPage(() => import("../../chat/ComposerQuoteBars").then((m) => m.QuoteBars));
// What a /loop draft will do, in words, loads with the first such draft.
const loopHintModule = onDemand(() => import("../../../lib/loop-hint"));
const composerOverlays = onDemand(() => import("../../chat/ComposerOverlays"));
const loadComposerOverlays = composerOverlays.load;
let imageScaleMod: Promise<typeof import("../../../lib/image-scale")> | undefined;
const loadImageScale = () => (imageScaleMod ??= import("../../../lib/image-scale").catch((error) => {
  imageScaleMod = undefined;
  throw error;
}));
const ComposerOverlay = lazyPage(() => loadComposerOverlays().then((m) => m.ComposerOverlay));
const preloadComposerOverlay = () => void ComposerOverlay.preload().catch(() => {});
const preloadImagePipeline = () => {
  preloadComposerOverlay();
  void loadImageScale().catch(() => {});
};
const SlashSkillEntry = lazyPage(() => import("../../chat/SlashSkillView").then((m) => m.SlashSkillEntry));
// Skill-aware history labels are needed only when recall search opens, not on the first screen.
const HistorySearch = lazyPage(() => import("../../chat/HistorySearch").then((m) => m.HistorySearch));
// The shared picker shell is already idle-preloaded with @. Load slash-specific rows when the user types /.
const SlashPalette = lazyPage(() => import("../../chat/SlashPalette").then((m) => m.SlashPalette));
/** How long "Not sent yet" stays under the box after Enter was pressed while blocked. */
const NUDGE_MS = 4000;

export type { Attachment } from "../../../lib/composer-images";

// The shared send shape lives in lib/composer-outgoing so start flows and business pages can name it without the host.
export type { Outgoing };

interface ConfirmState {
  word: string;
  message: string;
  text: string;
  draftKey: string;
  draft: InlineDocument;
}

const PASTE_CHIP_CHARS = 800;
const PASTE_CHIP_LINES = 12;
const ENTRY_DRAG_TYPE = "application/x-persona-file";

// The default command catalogue lives in lib/composer-default-commands so task editors can filter it without the host.
export { AGENT_COMMANDS };

function parseSlash(draft: string) {
  const m = /^\/([^\s/]*)$/.exec(draft);
  return m ? m[1].toLowerCase() : null;
}

// Large pastes live on chips until send. Preview and send must read them in the same order.
function messageDocument(value: InlineDocument, blocks: readonly PastedBlock[]): InlineDocument {
  if (!blocks.length) return value;
  const prefix = blocks.map((block) => block.text).join("\n\n");
  return editorText(value).trim() ? joinInline([prefix, "\n\n"], value) : [prefix];
}

function joinDrafts(first: InlineDocument, second: InlineDocument): InlineDocument {
  return first.length && second.length ? joinInline(first, ["\n"], second) : first.length ? first : second;
}

// memo: a chat renders again for each transcript item, and this box takes none of them (ChatView keeps its props stable)
export const Composer = memo(function Composer(props: React.ComponentProps<typeof ComposerBody>) {
  const plan = useContext(ComposerLayout);
  const body = <ComposerBody {...props} />;
  return plan ? body : <StandaloneLayout>{body}</StandaloneLayout>;
});


/** The height of the last empty composer box of each kind (compact or not, an image's preview open or not). */
const emptyBoxHeight = new Map<string, number>();
/** A fresh page for the tests: every empty box is measured again. */
export function resetEmptyBoxHeightsForTests() {
  emptyBoxHeight.clear();
}

function ComposerBody({
  draftKey,
  draftPreview,
  commentImagesRef,
  editor,
  placeholder,
  machineId,
  agent,
  uploadDest,
  working,
  needsYou,
  deliveryMode = "send",
  canSteer,
  followUpMode: rawFollowUpMode,
  disabled,
  keepDraftFocus,
  commands = AGENT_COMMANDS,
  onSend = async () => false,
  onStop,
  onSendNow,
  onEditLastMessage,
  loadingDraft,
  stopping,
  autoFocus,
  carryDraft,
  footer,
  expandedFooter,
  leading,
  trailing,
  suggestion,
  suggestionRisky,
  suggestionHidden,
  mention,
  planMode,
  onFocusChange,
  blocked,
  action: offeredAction,
  top,
}: {
  draftKey: string;
  draftPreview?: boolean;
  commentImagesRef?: Ref<CommentImagePicker | null>;
  /** Prompt editing shares the draft document format and keeps its own wire serialization. */
  editor?: { text: string; refs: ContextRef[]; onChange: (text: string, refs: ContextRef[]) => void; label: string };
  placeholder: string;
  machineId?: string;
  /** The session's agent (Session.agent): which of the hub's image limits its messages are held to (lib/image-limits.ts);
   *  none for a conversation not started yet. */
  agent?: string;
  /** Where a file sent to machineId lands: "health" keeps it in the health space's reports/ (docs/assistant/health.md "Checkup reports"). */
  uploadDest?: "health";
  working?: boolean;
  /** Waits on a question, plan or approval card: no suggestion pill then (iOS status.isActive). */
  needsYou?: boolean;
  /** The chat's expected delivery for a normal send, independent of whether its Stop button is visible. */
  deliveryMode?: FollowUpDeliveryMode;
  /** Whether Cmd/Ctrl+Enter can override this busy turn's follow-up mode via the single `steer` wire field. */
  canSteer?: boolean;
  /** Subtle busy-turn toggle between Queue and Steer (synced with PUT /api/v1/assistant). Omitted when idle or guarded. */
  followUpMode?: FollowUpModeToggleProps;
  disabled?: boolean;
  /** The active chat lost its send capability during editing. Keep only the local text field open. */
  keepDraftFocus?: boolean;
  commands?: Command[];
  /** False: it did not go and nothing shows it (the chat keeps one that failed as a failed bubble, true), so the words go
   *  back into the box. */
  onSend?: (m: Outgoing) => Promise<boolean>;
  onStop?: () => void;
  /** Ctrl/⌘+Enter in queue mode: after the message is queued, hands the queue over now (the queue panel's
   *  Send now). Absent where the agent cannot take messages now; Ctrl/⌘+Enter then queues as Enter does. */
  onSendNow?: () => void | Promise<void>;
  /** Starts editing the last editable message in place (↑ in an empty box, Esc twice; #4503, #2945, #18238). */
  onEditLastMessage?: () => void;
  /** An in-place edit or rewind is running: prevent typing or sending until it finishes. */
  loadingDraft?: boolean;
  /** A stop is on its way: the button shows it and takes no more presses. */
  stopping?: boolean;
  autoFocus?: boolean;
  /** A new `draftKey` can be the same conversation at a newly known address (the assistant's chat, whose computer is
   *  read after a cached first view; PersonaAssistant): the words and pictures in the box stay rather than being swapped. */
  carryDraft?: boolean;
  /** In the bottom row's flexible middle (no chat passes one since #5324: the source and folder are under the box). */
  footer?: React.ReactNode;
  /** Fallback footer shown only in the full-screen expanded overlay when the inline bar already displays the reason elsewhere. */
  expandedFooter?: React.ReactNode;
  /** Right after the +: an Agent's or a Persona conversation's permission picker (#5324, PermissionPicker.tsx). Keep it the
   *  same object while nothing in it changes, as `trailing`. */
  leading?: React.ReactNode;
  /** At the right of the bottom row, before the action / Stop / Send: an Agent's model pill (#5032, ModelPill.tsx). It sizes
   *  itself by the card's width (the card is the `composer` container); keep it the same object while nothing in it
   *  changes, as `footer`. */
  trailing?: React.ReactNode;
  suggestion?: string;
  /** The suggestion is risky (Session.suggestion_risky): it is only filled in, with no one-tap send. */
  suggestionRisky?: boolean;
  /** A card waits in the chat's dock (a question, an approval, a task decision): the suggestion is not offered, so the
   *  card stays the one place to answer it (#23226). Unlike `needsYou` it changes nothing about sending. */
  suggestionHidden?: boolean;
  /** Turns on the @ menu: the chat's files and folder, and other sessions. */
  mention?: MentionSource;
  /** The + / @ panel's Plan mode check row (#5324, PermissionPicker.tsx `usePlanMode`), where the session has modes. */
  planMode?: PlanMode;
  /** The text box gains / loses focus (on a phone: the keyboard comes up / goes down). */
  onFocusChange?: (focused: boolean) => void;
  /** The main conversation cannot answer yet (docs/assistant/onboarding.md 4.4): the send button says what to do first and opens
   *  it; the box still takes typing and keeps the draft, nothing is sent or queued. */
  blocked?: { label: string; onClick?: () => void; onNudge?: () => void };
  /** A module's action (core/module-host.ts `composer.trailingAction`, ChatView useComposerAction): a primary one takes
   *  the send button's place, round, with an empty box and an idle agent; otherwise it is a plain icon before send / stop. */
  action?: ComposerAction;
  /** The framed queue in a wide chat, between suggestions and the editor. */
  top?: React.ReactNode;
}) {
  // Deferred saves and failed sends still belong to this account and conversation after unmount.
  const canWriteDraft = useMemo(() => {
    const owner = credentialOwner(), scope = conversationDeletionScope();
    return () => !expiredChat(draftKey) && owner === credentialOwner() && scope === conversationDeletionScope() && !conversationKeyDeleted(draftKey);
  }, [draftKey]);
  const [chatDraft, setDraft] = useState<InlineDocument>(() => editor ? [] : readInlineDraft(splitSkillDraft(storedPageDraft(draftKey)).text));
  const promptDoc = useMemo(() => readInlineDraft(editor?.text ?? ""), [editor?.text]);
  const doc = editor ? promptDoc : chatDraft;
  const draft = useMemo(() => editorText(doc), [doc]);
  const hasInline = doc.some((part) => typeof part !== "string");
  const editingPrompt = Boolean(editor);
  const atts = useComposerImages(editingPrompt ? null : draftKey);
  const preparing = useComposerPreparingImages(editingPrompt ? null : draftKey);
  const preparingImages = preparing.length > 0;
  // the pictures the markup stage shows and steps through: a long one is not marked up (#35218)
  const stageAttachments = useMemo(() => atts.filter(canMarkUp), [atts]);
  const trayAttachments = useMemo(() => {
    // a long picture is one tile labelled with its slice count (#35106); it does not open the markup stage (#35218)
    const ready = atts.map((a) => (a.slices ? { ...a, parts: a.slices.length, openable: false } : a));
    return preparing.length
      ? [...ready, ...preparing.map((item) => ({ ...item, preparing: true as const }))].sort((a, b) => composerImageOrder(a.id) - composerImageOrder(b.id))
      : ready;
  }, [atts, preparing]);
  // The suggestion just sent with its arrow: it stays on the hub until the agent starts, and each tap would be a new message.
  const [sentPill, setSentPill] = useState<string | null>(null);
  useEffect(() => {
    if (working) setSentPill(null);
  }, [working]);
  // "Quote" and comments (lib/comments.ts): bars above the input, sent as `> ` blocks in front of the message (lib/drafts.ts)
  const quotes = useQuotes(draftKey).list;
  // files picked for this conversation (lib/composer-files.ts, #8361): tiles above the input, uploading or there
  const files = useComposerFiles(draftKey);
  const uploading = files.some(isComposerFileBusy);
  const filesReady = files.some((f) => f.file);
  const pastedBlocks = useComposerPasted(editingPrompt ? null : draftKey);
  const [confirmState, setConfirmState] = useState<ConfirmState | null>(null);
  const pendingConfirmation = useRef<ConfirmState | null>(null);
  const closeConfirmation = useCallback(() => {
    pendingConfirmation.current = null;
    setConfirmState(null);
  }, []);
  const [dismissed, setDismissed] = useState(false);
  const [active, setActive] = useState(0);
  const [dragging, setDragging] = useState(false);
  const [caret, setCaret] = useState(0);
  const [focused, setFocused] = useState(false);
  // the + panel (#5324): open while its search box has the keys
  const [plusOpen, setPlusOpen] = useState(false);
  const atListId = useId();
  const [atActiveId, setAtActiveId] = useState<string | undefined>();
  const [mentionAnnouncement, setMentionAnnouncement] = useState("");
  const mentionAnnounce = useRef<{ open: boolean; text: string; timer?: ReturnType<typeof setTimeout> }>({ open: false, text: "" });
  const clearMentionAnnounceTimer = useCallback(() => {
    clearTimeout(mentionAnnounce.current.timer);
    mentionAnnounce.current.timer = undefined;
  }, []);
  const panel = useRef<ComposerPanelHandle>(null);
  // `dock`: the composer's height where it sits, read before the stage lifts it (and the expanded box grows): the
  // placeholder keeps exactly that room, so the chat above neither jumps when the stage opens nor when it goes
  const [imagePreview, setImagePreview] = useState<{ id: string; closing?: boolean; dock?: number } | null>(null);
  const imageExpanded = Boolean(imagePreview && !imagePreview.closing);
  const dockSlot = useRef<HTMLDivElement>(null);
  const stageHandle = useRef<ComposerImageStageHandle | null>(null);
  // Enter while blocked (#4480): a line says why nothing went, the button and the card light up; it fades after a while
  const [nudge, setNudge] = useState(0);
  useEffect(() => {
    if (!nudge) return;
    const timer = setTimeout(() => setNudge(0), NUDGE_MS);
    return () => clearTimeout(timer);
  }, [nudge]);
  const nudgeBlocked = (repeat?: boolean) => {
    setNudge((n) => n + 1);
    // held down, the key repeats: one fresh ask, not one per repeat
    if (!repeat) blocked?.onNudge?.();
  };
  const input = useRef<InlineMentionInputHandle>(null);
  // an input method's composition (CJK): its Enter picks a candidate, and "/" or "@" typed in it opens no menu yet
  const ime = useComposition();
  const lastEscape = useRef<number | null>(null);
  useEffect(() => { lastEscape.current = null; }, [draftKey, working, disabled, onEditLastMessage]);
  const box = useRef<HTMLDivElement>(null);
  // The box grows to six lines, then scrolls; the dock's CSS cap protects exceptionally short viewports.
  // Cache only the measured height cap and overflow, shared by both widths; phones also offer Expand.
  const [dictating, setDictating] = useState(false);
  const compact = useMedia(COMPACT_COMPOSER);
  const [grow, setGrow] = useState({ cap: 0, over: false });
  const [expandedKey, setExpandedKey] = useState<string>();
  if (expandedKey && expandedKey !== draftKey) setExpandedKey(carryDraft ? draftKey : undefined);
  const expanded = expandedKey === draftKey;
  const setExpanded = useCallback((open: boolean) => {
    if (open) ime.onBlur();
    setExpandedKey(open ? draftKey : undefined);
  }, [draftKey, ime.onBlur]);
  const [previewExpanded, setPreviewExpanded] = useState(false);
  // the caret to put back in the box when the full editor closes
  const collapsedSel = useRef<[number, number] | null>(null);
  const wasExpanded = useRef(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const reselectFile = useRef<string | null>(null);
  const filePickerKey = useRef<string | null>(null);
  const carriedTo = useRef<Map<string, string>>(new Map());
  const submittingPreFlight = useRef(false);
  const awaitingSync = useRef<{ key: string; text: string } | null>(null);
  // text picked in the link panel waits here (lib/links.ts), and "AI edit" sends through this composer
  const chatContexts = useContexts(draftKey);
  const contexts = editor?.refs ?? chatContexts;
  const changeDocument = (value: InlineDocument) => {
    if (editor) editor.onChange(writeInlineDraft(value), contexts);
    else {
      awaitingSync.current = null;
      setDraft(value);
    }
  };
  const changeText = (text: string) => changeDocument(readInlineDraft(text));
  const restoreSkills = (text: string) => {
    const split = splitSkillDraft(text);
    getContexts(draftKey).filter((r) => r.kind === "skill").forEach((r) => removeContext(draftKey, r.id));
    split.skills.forEach((r) => addContext(draftKey, r));
    return readInlineDraft(split.text);
  };
  const storedText = useMemo(() => skillDraft(contexts, writeInlineDraft(doc)), [contexts, doc]);
  const history = useSendHistory({
    draftKey,
    draft: storedText,
    doc,
    editorText: draft,
    replaceDraft: (text) => {
      awaitingSync.current = null;
      const next = restoreSkills(text);
      setDraft(next);
      return next;
    },
    setCaret,
    input,
    disabled: disabled || !!editor || ephemeralChat(draftKey),
  });
  const recall = history.recall;
  const skillEnvironment = editingPrompt && !mention ? "" : JSON.stringify([machineId, mention?.cwd, mention?.skills]);
  const catalogMemory = useMemo<import("../../chat/useSkillCatalog").CatalogMemory>(() => ({}), [skillEnvironment, draftKey]);
  const previousSkillEnvironment = useRef(skillEnvironment);
  useEffect(() => {
    setActive(0);
    if (editingPrompt && !skillEnvironment) return;
    if (previousSkillEnvironment.current && previousSkillEnvironment.current !== skillEnvironment && [...contexts, ...doc].some((part) => typeof part !== "string" && part.kind === "skill")) {
      toast(t("chat-composer.skills_changed"), "error");
    }
    previousSkillEnvironment.current = skillEnvironment;
  }, [skillEnvironment, draftKey]);
  const sendNow = useRef<(text: string) => Promise<boolean>>(async () => false);
  sendNow.current = async (text) => (disabled || blocked || loadingDraft ? false : onSend({ text, images: [] }));
  const canTake = useRef(!disabled);
  canTake.current = !disabled && !blocked;
  const handle = useMemo<ComposerHandle>(() => ({ key: draftKey, send: (text) => sendNow.current(text), focus: () => input.current?.focus({ preventScroll: true }), ready: () => canTake.current }), [draftKey]);
  useEffect(() => editor ? undefined : registerComposer(handle), [handle, editingPrompt]);

  const quote = quotes.length > 0;
  const hasAttachments = atts.length > 0 || preparingImages || files.length > 0;
  const commentReads = useMemo(() => new Set<object>(), [draftKey]);
  const limits = () => imageLimitsFor(agent);
  // the base64 lengths of the pictures in the box (a long one's slices each, #35106), the comments' and those being read
  const heldPictures = (excludePreparing: number, key: string) => {
    const comments = getQuotes(key).list.flatMap((q) => q.images ?? []);
    const held = [...getComposerImages(key).flatMap(attachmentPictures), ...comments].map((a) => a.data.length);
    const pending = Math.max(0, getComposerPreparingImages(key).length - excludePreparing) + (key === draftKey ? commentReads.size : 0);
    return [...held, ...Array<number>(pending).fill(0)];
  };
  // whether a picture of `size` base64 characters fits beside those in the box and those being read (#12973)
  const roomForImage = (size: number, excludePreparing = 0, key = draftKey) => pictureRoom(heldPictures(excludePreparing, key), size, limits());
  const sliceRoom = (excludePreparing: number, key: string) => pictureBudget(heldPictures(excludePreparing, key), limits());
  const imageRoomError = (why: "count" | "bytes") =>
    void loadComposerOverlays().then((m) => m.showImageRoomError(why, limits()));
  const imageTarget = { draftKey, machineId, uploadDest, limits };
  const showStagePick = (pick: string | undefined) => {
    preloadComposerOverlay();
    if (pick) setImagePreview((cur) => (cur && !cur.closing ? { ...cur, id: pick } : cur));
  };
  const appendImage = (a: Attachment) => {
    setComposerImages(draftKey, [...getComposerImages(draftKey), a]);
    if (!alive()) return;
    // an open stage moves to the new picture, unless it is a long one it does not show (#35244)
    showStagePick(canMarkUp(a) ? a.id : undefined);
  };
  const closeImagePreview = () => {
    setImagePreview((cur) => (cur && ComposerOverlay.ready() ? { ...cur, closing: true } : null));
  };
  const openImagePreview = (id: string) => {
    const picked = getComposerImages(draftKey).find((a) => a.id === id);
    if (picked && !canMarkUp(picked)) return;
    preloadComposerOverlay();
    setExpanded(false);
    if (stageHandle.current && imageExpanded) stageHandle.current.select(id);
    else setImagePreview({ id, dock: box.current?.offsetHeight || undefined });
  };
  const removeAttachment = (id: string) => {
    if (!canWriteDraft()) return;
    if (cancelPreparingComposerImage(id)) return;
    const images = getComposerImages(draftKey);
    if (!images.some((a) => a.id === id)) return;
    setComposerImages(draftKey, images.filter((a) => a.id !== id));
    // the stage shows only pictures that can be marked up (#35218)
    const after = stageAfterRemove(images, id);
    setImagePreview((cur) => {
      if (!cur) return null;
      if (!after) return ComposerOverlay.ready() ? { ...cur, closing: true } : null;
      return cur.id !== id ? cur : { ...cur, id: after };
    });
  };
  const focusBox = () => input.current?.focus({ preventScroll: true });
  const focusCaret = (pos: number) => {
    requestAnimationFrame(() => {
      const el = input.current;
      if (!el || !alive()) return;
      focusBox();
      el.setSelectionRange(pos, pos);
      setCaret(pos);
    });
  };
  const keyNow = useRef(draftKey);
  keyNow.current = draftKey;
  const mounted = useRef(true);
  const alive = (key = draftKey) => mounted.current && keyNow.current === key;
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  // a different conversation: its own draft
  const shownKey = useRef(draftKey);
  const didInitDraft = useRef(false);
  const wasEditingPrompt = useRef(editingPrompt);
  const persistedDraft = useRef<{ key: string; text: string } | null>(null);
  const storedTextRef = useRef(storedText);
  storedTextRef.current = storedText;
  const recallRef = useRef(recall);
  recallRef.current = recall;
  useEffect(() => {
    const prevEditing = wasEditingPrompt.current;
    wasEditingPrompt.current = editingPrompt;
    if (editingPrompt) return;
    const from = shownKey.current;
    shownKey.current = draftKey;
    const switched = from !== draftKey;
    if (switched) {
      reselectFile.current = null;
      ime.reset();
      setPreviewExpanded(false);
      closeConfirmation();
      setDismissed(true);
    }
    if (carryDraft && switched && (doc.length || getComposerImages(from).length || getComposerPreparingImages(from).length || hasImageDraft(from) || getComposerPasted(from).length || getQuotes(from).list.length || getContexts(from).length)) {
      // the same conversation re-addressed: what is being typed stays, saved under its new key only
      carriedTo.current.set(from, draftKey);
      const previous = history.previousDraft(doc);
      const carriedText = previous ?? skillDraft(getContexts(from), writeInlineDraft(doc));
      if (previous !== "") {
        storeDraft(draftKey, carriedText);
        storeDraft(from, "");
      }
      moveComposerImages(from, draftKey);
      moveComposerPasted(from, draftKey);
      moveQuotes(from, draftKey);
      moveContexts(from, draftKey);
      if (previous === undefined) {
        persistedDraft.current = { key: draftKey, text: carriedText };
        awaitingSync.current = carriedText !== storedTextRef.current ? { key: draftKey, text: carriedText } : null;
        return;
      }
    }
    if (switched || !didInitDraft.current || prevEditing) {
      didInitDraft.current = true;
      const restored = restoreSkills(storedPageDraft(draftKey));
      const synced = skillDraft(getContexts(draftKey), writeInlineDraft(restored));
      persistedDraft.current = { key: draftKey, text: synced };
      awaitingSync.current = synced !== storedTextRef.current ? { key: draftKey, text: synced } : null;
      if (switched || prevEditing || writeInlineDraft(restored) !== writeInlineDraft(draftNow.current)) {
        setDraft(restored);
      }
      setPlusOpen(false);
      setImagePreview(null);
    }
  }, [draftKey, editingPrompt, closeConfirmation, ime.reset]);

  const onFocusChangeRef = useRef(onFocusChange);
  onFocusChangeRef.current = onFocusChange;
  useEffect(() => () => {
    onFocusChangeRef.current?.(false);
  }, []);

  // Re-sync focus ownership when draftKey changes while the same live editor for this draftKey keeps DOM focus.
  useEffect(() => {
    if (wasExpanded.current && !expanded && !collapsedSel.current) return;
    const active = document.activeElement;
    const expandedHost = active?.closest<HTMLElement>('[data-testid="composer-expanded"]');
    const inCurrentExpanded = expanded && expandedHost?.dataset.draftKey === draftKey;
    if (!disabled && focused && (active === input.current?.element || inCurrentExpanded)) {
      onFocusChange?.(true);
    }
  }, [draftKey, disabled, focused, expanded, onFocusChange]);

  // not on a touch screen alone or in headset spatial mode: there autoFocus ambushes the user with a floating virtual
  // keyboard over the conversation just opened. Nor when the person already went to another field or a dialog by then.
  useEffect(() => {
    if (editingPrompt || !autoFocus || !hasFinePointer() || document.documentElement.classList.contains("is-spatial")) return;
    const timer = setTimeout(() => {
      const el = input.current;
      if (el && !focusTaken(document.activeElement, el.element)) el.focus({ preventScroll: true });
    }, 0);
    return () => clearTimeout(timer);
  }, [draftKey, autoFocus, editingPrompt]);

  // What is typed goes into the conversation's stored draft 250 ms after the last key; one still waiting is written at
  // once when the box goes away or moves to another conversation, and when the page is hidden (closed, reloaded,
  // backgrounded or the screen locked — mobile WebViews often skip pagehide there), so the last words typed before
  // switching are not lost (#4591).
  const unsaved = useRef<{ key: string; text: string; current: () => boolean } | null>(null);
  const pastedFlushed = useRef<Map<string, { hiddenOnly: boolean; typed: string }>>(new Map());
  const saveDraft = useCallback(() => {
    const u = unsaved.current;
    if (!u) return;
    unsaved.current = null;
    if (u.current()) {
      pastedFlushed.current.delete(u.key);
      storeDraft(u.key, u.text);
      if (persistedDraft.current?.key === u.key) persistedDraft.current = { key: u.key, text: u.text };
    }
  }, []);

  // "Quote" / "Edit" / a queued message pulled back / an edited picture, from the chat (lib/drafts.ts)
  const draftNow = useRef(doc);
  draftNow.current = doc;
  const recoverUnsent = (value: InlineDocument, extraRefs: readonly ContextRef[] = []) => {
    awaitingSync.current = null;
    const shown = draftNow.current;
    const previous = history.previousDraft(shown);
    const kept = previous === undefined ? shown : restoreSkills(previous);
    extraRefs.forEach((r) => addContext(draftKey, r));
    const next = joinDrafts(value, kept);
    draftNow.current = next;
    unsaved.current = { key: draftKey, text: skillDraft(getContexts(draftKey), writeInlineDraft(next)), current: canWriteDraft };
    setDraft((cur) => joinDrafts(value, cur === shown ? kept : cur));
  };
  useEffect(() => {
    if (editingPrompt) return;
    let lastReplace = 0;
    function applyEvent(e: DraftEvent) {
      if (e.type === "focus" || !canWriteDraft()) return;
      // a send from an earlier box of this conversation failed: its words come back even while sending is off
      if (e.type === "unsent") {
        const split = splitSkillDraft(e.text);
        recoverUnsent(readInlineDraft(split.text), split.skills);
        if (!getComposerPasted(draftKey).length) saveDraft();
        return;
      }
      // a link's prefilled text (lib/link-text.ts) is only words in the box, so it lands while sending is off too: an
      // empty box takes it, a draft keeps its words with the text under them (and says so), the same words stay as typed
      if (e.type === "link") {
        const typed = writeInlineDraft(draftNow.current);
        const keeps = linkTextKeepsDraft(typed, e.text);
        if (keeps) toast(t("chat-composer.link_text_added"), "ok");
        const next = !draftText(typed).trim() ? readInlineDraft(e.text) : keeps ? joinDrafts(draftNow.current, readInlineDraft(e.text)) : draftNow.current;
        awaitingSync.current = null;
        setDraft(next);
        setDismissed(false);
        focusCaret(editorText(next).length);
        return;
      }
      if (!canTake.current) return;
      if (e.type === "image") {
        const room = roomForImage(e.image.data.length);
        if (room !== "ok") {
          void loadComposerOverlays().then((m) => m.spillDraftImage(imageTarget, e.image, room, canWriteDraft));
          return;
        }
        const attached = fromDraftImage(e.image, undefined, e.edited);
        if (e.editedOriginal) {
          attached.editedOriginal = e.editedOriginal;
          void loadComposerOverlays().then((m) => m.attachOriginalFromDraft(imageTarget, attached, e.image, e.editedOriginal, canWriteDraft)).catch(() => {});
        }
        appendImage(attached);
        focusBox();
        return;
      }
      if (e.type === "quote") {
        // the input keeps what is typed; the bar shows the quote, a new one in place of the last
        addQuote(draftKey, { text: e.text.trim(), from: e.from, ts: e.ts, task: e.task }, false);
        requestAnimationFrame(() => {
          if (alive()) focusBox();
        });
        return;
      }
      // "Edit as new" a message sent with files: they go back to their tiles (#8361), the words to the input
      const sentFiles = e.type === "replace" ? splitFileTags(e.text) : null;
      const overflow = sentFiles ? restoreFiles(draftKey, sentFiles.files) : [];
      // "Edit" a message sent with a quote: the quote goes back to the bar, the words to the input
      const selected = sentFiles ? splitSkillDraft(withFiles(sentFiles.text, overflow)) : null;
      const parsed = sentFiles?.text.includes(INLINE_TRAILER_START) ? parseUserText(sentFiles.text) : null;
      const restored = parsed?.inlineTrailer && inlineMessage()?.readInlineBody(parsed.text + parsed.inlineTrailer, parsed.contexts);
      const replaced = restored ? joinDrafts(restored.document, readInlineDraft(withFiles("", overflow))) : readInlineDraft(selected?.text ?? "");
      const replacementText = editorText(replaced);
      const split = e.type === "replace" ? splitQuotes(replacementText) : null;
      const nextQuotes = e.type === "replace" ? (split ? parseQuotes(split.quotes) : []) : null;
      const next = split ? sliceInline(replaced, replacementText.length - split.rest.length) : selected ? replaced : joinDrafts(draftNow.current, readInlineDraft(e.text));
      // "Edit" or a rewind over unsent words, quotes or comments puts the message in at once, with no question first:
      // the notice's Undo brings back what was typed, the quotes on the bar and where the caret was (#2450). An empty
      // bar, or one that would send the same blocks, loses nothing.
      const before = getQuotes(draftKey).list;
      const dropsQuotes = before.length > 0 && withQuoteBlock(before, "") !== withQuoteBlock(nextQuotes ?? [], "");
      const kept =
        nextQuotes && (replaceNeedsConfirm(writeInlineDraft(draftNow.current), writeInlineDraft(next)) || dropsQuotes || getContexts(draftKey).some((r) => r.kind === "skill"))
          ? { text: writeInlineDraft(draftNow.current), skills: getContexts(draftKey).filter((r) => r.kind === "skill"), quotes: before, caret: input.current?.selection()[0] ?? editorText(draftNow.current).length }
          : null;
      if (kept) {
        toast(t("chat-composer.replaced"), "ok", {
          label: t("chat-composer.undo"),
          run: () => {
            if (!canWriteDraft()) return;
            setQuotes(draftKey, kept.quotes);
            const previous = restoreSkills(skillDraft(kept.skills, kept.text));
            // the box went away or shows another conversation: the words go back to this one's stored draft
            if (!alive()) {
              storeDraft(draftKey, skillDraft(kept.skills, kept.text));
              return;
            }
            awaitingSync.current = null;
            setDraft(previous);
            setDismissed(false);
            requestAnimationFrame(() => {
              const el = input.current;
              if (!el || !alive()) return;
              focusBox();
              el.setSelectionRange(kept.caret, kept.caret);
              setCaret(kept.caret);
            });
          },
        });
      }
      if (nextQuotes) setQuotes(draftKey, nextQuotes);
      if (restored && parsed) {
        restoreSkills("");
        for (const ref of parsed.contexts) if (!restored.used.has(ref)) {
          addContext(draftKey, { ...newContext(ref.kind as ContextRef["kind"], ref.title ?? "", ref.url ?? "", ref.text), attrs: ref.attrs });
        }
      } else if (selected) restoreSkills(skillDraft(selected.skills, selected.text));
      awaitingSync.current = null;
      setDraft(next);
      setDismissed(false);
      focusCaret(editorText(next).length);
    }
    const unsubscribe = onDraftEvent(draftKey, (e) => {
      if (e.type !== "replace") return applyEvent(e);
      const request = ++lastReplace;
      if (!e.text.includes(INLINE_TRAILER_START) || inlineMessage()) return applyEvent(e);
      void loadInlineMessage().then(() => {
        if (request === lastReplace) applyEvent(e);
      }, () => {
        if (request !== lastReplace || !canWriteDraft()) return;
        toast(t("chat-composer.reference_load_failed"), "error");
      });
    });
    return () => { lastReplace++; unsubscribe(); };
  }, [draftKey, canWriteDraft, editingPrompt]);

  const foldPastedIntoDraft = (base: string, blocks: readonly PastedBlock[]): string => {
    const split = splitSkillDraft(base);
    const body = readInlineDraft(split.text);
    const hasBody = editorText(body).trim().length > 0;
    return skillDraft(
      split.skills,
      writeInlineDraft(joinInline([blocks.map((b) => b.text).join("\n\n")], hasBody ? ["\n\n"] : [], hasBody ? body : [])),
    );
  };
  const flushForHide = useCallback((hiddenOnly: boolean) => {
    if (canWriteDraft()) {
      // A successful debounce may already have cleared unsaved.current while storage was full. The live editor is
      // still authoritative for nonempty text, so put it back on the synchronous save path before a reload decision.
      if (!editingPrompt && !recallRef.current) {
        const liveText = skillDraft(getContexts(draftKey), writeInlineDraft(draftNow.current));
        if (draftText(liveText).trim()) unsaved.current = { key: draftKey, text: liveText, current: canWriteDraft };
      }
      // Text is only one part of an unsent message. Re-write the context refs, quote metadata/pictures and attachment
      // snapshots in the same hide/auth-reload pass; their stores are otherwise updated only on their own events.
      flushContexts(draftKey);
      flushQuotePayloads(draftKey);
      flushComposerImages(draftKey);
    }
    const pasted = editingPrompt || recallRef.current ? [] : getComposerPasted(draftKey);
    if (!pasted.length) {
      saveDraft();
    } else if (canWriteDraft()) {
      const u = unsaved.current;
      unsaved.current = null;
      const base = u && u.key === draftKey ? u.text : storedTextRef.current;
      const merged = foldPastedIntoDraft(base, pasted);
      storeDraft(draftKey, merged);
      if (persistedDraft.current?.key === draftKey) persistedDraft.current = { key: draftKey, text: merged };
      pastedFlushed.current.set(draftKey, { hiddenOnly, typed: base });
    }
    if (!hiddenOnly && canWriteDraft()) {
      for (const otherKey of getComposerPastedKeys()) {
        if (otherKey === draftKey || hasDraftListener(otherKey)) continue;
        const blocks = getComposerPasted(otherKey);
        if (!blocks.length) continue;
        const prior = pastedFlushed.current.get(otherKey);
        const base = prior ? prior.typed : storedPageDraft(otherKey);
        storeDraft(otherKey, foldPastedIntoDraft(base, blocks));
        pastedFlushed.current.set(otherKey, { hiddenOnly: false, typed: base });
      }
    }
  }, [draftKey, editingPrompt, canWriteDraft, saveDraft]);
  useEffect(() => registerSignInPreserver({
    flush: () => { if (canWriteDraft()) flushForHide(false); },
    hasWork: () => Boolean(
      unsaved.current?.key === draftKey
      || getComposerPasted(draftKey).length
      || getComposerImages(draftKey).length
      || getComposerPreparingImages(draftKey).length
      || getContexts(draftKey).length
      || getQuotes(draftKey).list.length
      || getComposerFiles(draftKey).length
      || (!editingPrompt && !recallRef.current && Boolean(draftText(
        skillDraft(getContexts(draftKey), writeInlineDraft(draftNow.current)),
      ).trim())),
    ),
  }), [draftKey, canWriteDraft, flushForHide]);
  // The render that moves the box to another conversation still holds the old words: they are not that one's draft
  // (the box reads its own next, and this runs again if it differs).
  const savedFor = useRef(draftKey);
  useEffect(() => {
    if (editingPrompt) return;
    if (savedFor.current !== draftKey) {
      savedFor.current = draftKey;
      return;
    }
    if (persistedDraft.current?.key !== draftKey) return;
    if (awaitingSync.current?.key === draftKey) {
      if (storedText === awaitingSync.current.text) awaitingSync.current = null;
      return;
    }
    // A recall leaves any pending real draft intact, including one Ctrl+R temporarily replaced.
    if (recall) return saveDraft();
    if (storedText === persistedDraft.current.text) {
      if (unsaved.current?.key === draftKey) unsaved.current = null;
      return;
    }
    unsaved.current = { key: draftKey, text: storedText, current: canWriteDraft };
    const t = setTimeout(saveDraft, 250);
    return () => clearTimeout(t);
  }, [doc, draftKey, saveDraft, storedText, recall, canWriteDraft, editingPrompt]);
  useLayoutEffect(() => {
    // visibilitychange to hidden reaches mobile WebViews that never fire pagehide; saveDraft is a no-op without unsaved words.
    // Collapsed pasted blocks live only in memory, so pagehide / hidden folds them into the stored draft to survive reload
    // (e.g. edge sign-in expiry), while returning visible or switching conversations after a hidden event restores typed-only
    // storage so in-memory blocks are not duplicated.
    const flushOnPageHide = () => flushForHide(false);
    const flushOnHidden = () => {
      if (document.visibilityState === "hidden") flushForHide(true);
      else if (canWriteDraft() && pastedFlushed.current.size) {
        const flushed = new Map(pastedFlushed.current);
        pastedFlushed.current.clear();
        for (const [key, entry] of flushed) {
          if (!getComposerPasted(key).length) continue;
          const next = key === draftKey ? (unsaved.current?.key === draftKey ? unsaved.current.text : storedTextRef.current) : entry.typed;
          storeDraft(key, next);
          if (persistedDraft.current?.key === key) persistedDraft.current = { key, text: next };
        }
      }
    };
    addEventListener("pagehide", flushOnPageHide);
    document.addEventListener("visibilitychange", flushOnHidden);
    return () => {
      removeEventListener("pagehide", flushOnPageHide);
      document.removeEventListener("visibilitychange", flushOnHidden);
      const entry = pastedFlushed.current.get(draftKey);
      if (entry?.hiddenOnly && getComposerPasted(draftKey).length && canWriteDraft()) {
        pastedFlushed.current.delete(draftKey);
        const next = unsaved.current?.key === draftKey ? unsaved.current.text : storedTextRef.current;
        unsaved.current = null;
        storeDraft(draftKey, next);
        if (persistedDraft.current?.key === draftKey) persistedDraft.current = { key: draftKey, text: next };
        return;
      }
      // only this conversation's: on a switch the box still holds the old words under the new key for one render
      if (unsaved.current?.key === draftKey) saveDraft();
    };
  }, [draftKey, canWriteDraft, saveDraft, flushForHide]);
  useEffect(() => {
    if (editingPrompt) return;
    return onStoredDraftChange(draftKey, (next) => {
      if (!alive() || !canWriteDraft()) return;
      if (unsaved.current?.key === draftKey || ime.tracker.current.active || recallRef.current) return;
      if (next === storedTextRef.current) {
        persistedDraft.current = { key: draftKey, text: next };
        return;
      }
      const restored = restoreSkills(next);
      const synced = skillDraft(getContexts(draftKey), writeInlineDraft(restored));
      persistedDraft.current = { key: draftKey, text: synced };
      awaitingSync.current = synced !== storedTextRef.current ? { key: draftKey, text: synced } : null;
      draftNow.current = restored;
      setDraft(restored);
    });
  }, [draftKey, canWriteDraft, editingPrompt, ime.tracker]);

  const composerPlacements = useContext(ComposerLayout)!;
  const showPreview = projectComposerDraftTools(composerPlacements.draftTools).showPreview && Boolean(draftPreview) &&
    !editor && !disabled && !dictating && !imagePreview && !expanded &&
    Boolean(draft.trim() || pastedBlocks.some((block) => block.text.trim()));
  const previewing = showPreview && previewExpanded;
  const previewTools = composerOverlays.useModule(showPreview);
  // the words the box was last sized for, in which box and conversation: while it only grows past the cap, it is not
  // measured again
  const sizedFor = useRef({ draft: "", compact, imageExpanded, el: null as HTMLElement | null, key: draftKey });
  useLayoutEffect(() => {
    const el = input.current?.element;
    if (!el || previewing) return;
    const was = sizedFor.current;
    const breaks = (text: string) => text.split("\n").length;
    const grows = was.compact === compact && was.imageExpanded === imageExpanded && draft.length >= was.draft.length && breaks(draft) >= breaks(was.draft);
    // Mid-composition, or past the six-line cap and only growing, the box is not collapsed to measure: its scrollHeight
    // already covers the words, and a collapse would throw its scroll to the top and make the IME's candidates flicker.
    // It shrinks when the composition ends (this runs again then).
    if (ime.composing || (grow.over && grows)) {
      const h = el.scrollHeight;
      if (h > el.clientHeight) el.style.height = `${h}px`;
      return;
    }
    // Under the cap, words only added to this box's words cannot make it shorter: while they still fit, it keeps its
    // height unmeasured. The collapse below makes the page lay out four times, and in a heavy page that was most of a
    // key's time (docs/lessons/web.md "Composer: one layout per key").
    if (was.el === el && was.key === draftKey && grows && draft.length > was.draft.length && el.scrollHeight <= el.clientHeight) {
      sizedFor.current = { ...was, draft };
      return;
    }
    // An empty box (a switch to a chat with no draft, a message just sent) is as tall as the last empty box of its kind:
    // written, not measured. Measuring after a switch read the new page, collapsed the box and read it again, two of the
    // switch's layouts (#37046). The first empty box of a kind is measured below and kept.
    const emptyKey = `${compact}|${imageExpanded}`;
    const empty = draft === "" ? emptyBoxHeight.get(emptyKey) : undefined;
    if (empty !== undefined) {
      sizedFor.current = { draft, compact, imageExpanded, el, key: draftKey };
      if (el.style.height !== `${empty}px`) el.style.height = `${empty}px`;
      setGrow((g) => (g.over ? { cap: g.cap, over: false } : g));
      return;
    }
    // Measuring collapses the box to 0 for one layout: its parent holds its height meanwhile. Otherwise the chat above
    // grows by the box's height for that layout, the browser clamps the chat's scroll offset to the taller view, and
    // with the box back the chat sits that much above its newest line (#5375). Under the cap the chat's own
    // ResizeObserver brought the end back; at the cap the chat's height no longer changes, so every key left it there.
    // Every read comes before the first write, so they share one layout; the collapse costs one more. Read after a
    // write, each read laid the page out again: four layouts per measure, on every switch of conversation (#36378).
    const holder = el.parentElement;
    const held = holder?.style.minHeight ?? "";
    const holderHeight = holder?.getBoundingClientRect().height;
    // the collapse resets the box's own scroll: put it back, or a long draft jumps to its first line on every key
    const top = el.scrollTop;
    const css = getComputedStyle(el);
    const line = parseFloat(css.lineHeight) || 24;
    const pad = (parseFloat(css.paddingTop) || 0) + (parseFloat(css.paddingBottom) || 0);
    if (holder) holder.style.minHeight = `${holderHeight}px`;
    sizedFor.current = { draft, compact, imageExpanded, el, key: draftKey };
    el.style.height = "0px";
    const h = el.scrollHeight;
    // Both widths use the measured six-line cap before paint; CSS leaves room for Send in very short viewports.
    // Longer drafts scroll inside the same native textarea.
    el.style.height = `${Math.max(h, 24)}px`;
    if (draft === "") emptyBoxHeight.set(emptyKey, Math.max(h, 24));
    // writing a scroll offset lays the page out: a box at its top keeps it without one
    if (top) el.scrollTop = top;
    if (holder) holder.style.minHeight = held;
    const cap = COMPOSER_LINES * line + pad;
    const over = offersExpand(lineCount(h - pad, line), COMPOSER_LINES);
    setGrow((g) => (g.cap === cap && g.over === over ? g : { cap, over }));
  }, [doc, compact, grow.over, ime.composing, imageExpanded, previewing]);
  useLayoutEffect(() => {
    if (!showPreview) setPreviewExpanded(false);
  }, [showPreview]);
  const showExpand = compact && grow.over && !disabled && !imagePreview && !previewing;
  useEffect(() => {
    if (!compact || (disabled && !keepDraftFocus)) setExpanded(false);
  }, [compact, disabled, keepDraftFocus]);
  // Back from the full editor: the caret where it was there, in the box; otherwise release stale focus ownership.
  useEffect(() => {
    const closed = wasExpanded.current && !expanded;
    wasExpanded.current = expanded;
    if (expanded) return;
    if (collapsedSel.current) {
      const el = input.current;
      const [a, b] = collapsedSel.current;
      collapsedSel.current = null;
      if (!el) return;
      el.focus({ preventScroll: true });
      el.setSelectionRange(a, b);
      return;
    }
    if (closed && document.activeElement !== input.current?.element) {
      setFocused(false);
      onFocusChangeRef.current?.(false);
    }
  }, [expanded]);
  // Browsers do not fire blur when the focused expand button unmounts before entering full-screen: release focus
  // ownership unless focus is in the inline editor or this draft's expanded dialog.
  const wasShowExpand = useRef(false);
  useEffect(() => {
    const removed = wasShowExpand.current && !showExpand;
    wasShowExpand.current = showExpand;
    if (!removed || !focused) return;
    const active = document.activeElement;
    const inCurrentExpanded = expanded && active?.closest<HTMLElement>('[data-testid="composer-expanded"]')?.dataset.draftKey === draftKey;
    if (active !== input.current?.element && !inCurrentExpanded) {
      setFocused(false);
      onFocusChangeRef.current?.(false);
    }
  }, [showExpand, expanded, focused, draftKey]);

  const quickPrompts = useQuickPrompts(draft.startsWith("/"));
  const activeManager = useShownManager();
  const bottomActionEl = useContext(ComposerBottomActionSlot)?.[0];
  const actionBase = offeredAction && composerPlacements.trailingActions.has(offeredAction.placementId)
    ? (composerPlacements.inComposerRight.some(({ id }) => id === offeredAction.placementId) ? offeredAction : { ...offeredAction, primary: false })
    : undefined;
  const action = actionBase
    ? (() => {
        const next = { ...actionBase };
        next.onClick = withUse(actionBase.placementId, actionBase.onClick, !composerPlacements.inComposerRight.some(({ id }) => id === actionBase.placementId));
        return next;
      })()
    : undefined;
  const followUpMode = rawFollowUpMode && {
    ...rawFollowUpMode,
    onToggle: withUse("core/composer.follow-up-mode", rawFollowUpMode.onToggle, !composerPlacements.inComposer.some(({ id }) => id === "core/composer.follow-up-mode")),
  };
  const followUpControl = followUpMode && !editor && !blocked && !disabled
    ? <FollowUpModeToggle key="core/composer.follow-up-mode" {...followUpMode} />
    : null;
  const privatePlacements = usePrivateUIPlacements();
  const privateGeneration = usePrivateUIPlacementsGeneration();
  const phoneViewport = useMedia(PHONE);
  const placementFormFactor = phoneViewport ? "compact" : "regular";
  const [overflowDictating, setOverflowDictating] = useState(false);
  const handleDictationActive = useCallback((active: boolean) => {
    setDictating(active);
    if (!active) setOverflowDictating(false);
  }, []);
  useEffect(() => {
    setOverflowDictating(false);
  }, [draftKey]);
  const hasPlusTrigger = composerPlacements.needsOverflowTrigger || composerPlacements.inComposer.some(({ id }) =>
    id === "core/composer.reference-file" || id === "core/composer.reference-session" || id === "core/composer.reference-skill",
  );
  useEffect(() => {
    if (!hasPlusTrigger) setPlusOpen(false);
  }, [hasPlusTrigger]);
  const pinnedPromptEntries = useMemo(
    () => (editingPrompt ? [] : projectPinnedComposerSavedPrompts(privatePlacements, placementFormFactor, activeManager)),
    [editingPrompt, privatePlacements, placementFormFactor, activeManager],
  );
  // your saved prompts (#7329) after the chat's own commands, read once a box has the focus, a "/", or a pinned shortcut
  const savedPromptCatalog = useSavedPromptRowSnapshot(focused || draft.startsWith("/") || pinnedPromptEntries.length > 0);
  const savedPrompts = savedPromptCatalog.rows;
  const pinnedSavedPrompts = useMemo(
    () => resolvePinnedComposerSavedPrompts(pinnedPromptEntries, savedPromptCatalog, activeManager, privateGeneration),
    [pinnedPromptEntries, activeManager, privateGeneration, savedPromptCatalog],
  );
  const allCommands = useMemo(() => [...commands, ...savedPrompts, ...promptCommands(quickPrompts)], [commands, savedPrompts, quickPrompts]);
  const leadingSlashQuery = dismissed || hasInline || recall ? null : parseSlash(draft);
  const inlineSlashToken = leadingSlashQuery === null && Boolean(mention?.skills) && focused && !dismissed && shownKey.current === draftKey && !recall && caret >= 0 && caret <= draft.length
    ? slashSkillAt(draft, caret)
    : null;
  const slashToken: MentionToken | null = leadingSlashQuery !== null
    ? { start: 0, end: draft.length, query: leadingSlashQuery }
    : inlineSlashToken;
  const query = leadingSlashQuery ?? (inlineSlashToken ? inlineSlashToken.query.toLowerCase() : null);
  const commandSlash = leadingSlashQuery !== null;
  // A /loop draft gets a line under the box saying what it will do (only where the menu offers /loop: Claude agents).
  const loopDraft = isLoopDraft(draft) && commands.some((c) => c.text === LOOP_TEXT);
  const loopHints = loopHintModule.useModule(loopDraft);
  const loop = loopDraft ? loopHints?.loopHint(draft) : null;
  // Keep bare "/" focused on commands; a non-empty "/<keyword>" also matches against the active skill catalog.
  const slashSkillActive = Boolean(mention?.skills) && hasSlashSkillQuery(query);
  // A menu already open stays through a composition; none opens in the middle of one (it would cover the candidates).
  const menusShown = useRef({ slash: false, at: false });
  const slashOpen = !disabled && !previewing && query !== null && ((commandSlash && allCommands.length > 0) || slashSkillActive) && (!ime.composing || menusShown.current.slash);
  const closeSlash = useCallback(() => setDismissed(true), []);
  const [heldSlashRow, setHeldSlashRow] = useState<{ query: string; row: Command }>();
  const rows = useMemo(() => {
    const ranked = slashOpen && commandSlash ? rankCommands(allCommands, query) : [];
    if (heldSlashRow?.query === query && ranked.length === SLASH_LIMIT && allCommands.includes(heldSlashRow.row) && !ranked.includes(heldSlashRow.row)) {
      ranked[SLASH_LIMIT - 1] = heldSlashRow.row;
    }
    return ranked;
  }, [slashOpen, commandSlash, query, allCommands, heldSlashRow]);
  useEffect(() => { setActive(0); setHeldSlashRow(undefined); }, [query, draftKey]);
  const [previousSlash, setPreviousSlash] = useState({ query, rows, quickPrompts });
  if (rows !== previousSlash.rows) {
    setPreviousSlash({ query, rows, quickPrompts });
    // Keep the command selected before the command or skill palette sees the new ranking.
    const selected = query === previousSlash.query && quickPrompts !== previousSlash.quickPrompts ? previousSlash.rows[active] : undefined;
    if (selected) {
      const index = rows.findIndex((row) => (row.key ?? row.word) === (selected.key ?? selected.word));
      if (index >= 0 && index !== active) setActive(index);
      // A late match can push the selected command past the cap.
      if (index < 0 && query !== null && rows.length === SLASH_LIMIT && allCommands.includes(selected)) {
        setHeldSlashRow({ query, row: selected });
        setActive(SLASH_LIMIT - 1);
      }
    }
  }

  // @: the token just before the caret (lib/mentions.ts)
  const canMention = Boolean(mention && !disabled);
  const atToken = canMention && focused && !dismissed && shownKey.current === draftKey && !recall && query === null && caret >= 0 && caret <= draft.length ? mentionAt(draft, caret) : null;
  const token = atToken && (!ime.composing || menusShown.current.at) ? atToken : null;
  const mOpen = Boolean(token);
  const activeMentionId = mOpen ? atActiveId : undefined;
  menusShown.current = { slash: slashOpen, at: mOpen };
  useEffect(() => {
    if (!mOpen) {
      clearMentionAnnounceTimer();
      mentionAnnounce.current.open = false;
      mentionAnnounce.current.text = "";
      setMentionAnnouncement("");
    }
    return clearMentionAnnounceTimer;
  }, [mOpen, clearMentionAnnounceTimer]);
  const reportMentionStatus = useCallback((next: string) => {
    clearMentionAnnounceTimer();
    const m = mentionAnnounce.current;
    if (!next || !m.open) {
      if (next) m.open = true;
      m.text = next;
      setMentionAnnouncement(next);
      return;
    }
    if (next === m.text) return;
    m.timer = setTimeout(() => {
      m.timer = undefined;
      if (next === m.text) return;
      m.text = next;
      setMentionAnnouncement(next);
    }, 300);
  }, [clearMentionAnnounceTimer]);
  useEffect(() => {
    const picking = mOpen || slashSkillActive || plusOpen;
    if (picking) preloadInlineField();
    if ((picking || hasInline) && !inlineMessage()) void loadInlineMessage().catch(() => {});
  }, [mOpen, slashSkillActive, plusOpen, hasInline]);

  const trackCaret = ([from, to]: InlineSelection) => setCaret(from === to ? from : -1);

  // what ↑ and Esc Esc may start an edit from (lib/edit-last-key.ts); the page's dialogs are looked up only for those keys
  const editBox = (): EditLastBox => ({
    offered: Boolean(onEditLastMessage),
    busy: Boolean(working || needsYou || disabled || blocked || loadingDraft),
    holds: Boolean(draft || pastedBlocks.length || hasAttachments || contexts.length || quotes.length),
    menu: Boolean(slashOpen || mOpen || history.searching || imageExpanded || overlayAbove(box.current)),
  });

  const replaceAtCaret = (insert: InlineDocument, at: MentionToken | null, space = false) => {
    if (ime.tracker.current.active) return;
    const [from, to] = at ? [at.start, at.end] : input.current?.selection() ?? [draft.length, draft.length];
    const lead = space && (!at || (typeof insert[0] !== "string" && (insert[0]?.kind === "file" || insert[0]?.kind === "skill"))) && from > 0 && !/\s/.test(draft[from - 1]) ? " " : "";
    const end = space && draft[to] === " " ? to + 1 : to;
    const addition = joinInline([lead], insert, space ? [" "] : []);
    input.current?.replaceRange([from, end], addition);
  };

  const fileReference = (path: string, title: string): ContextRef => ({
    id: `file:${path}`, kind: "file", title, url: "", text: path,
    attrs: { path, ...(mention?.referenceFiles ?? { ...(machineId ? { machine: machineId } : {}), ...(mention?.cwd ? { cwd: mention.cwd } : {}) }) },
  });

  // Replace the query from @ or /, or use the selection the field kept while the + search had focus.
  const pickRow = (r: MentionRow, at: MentionToken | null) => {
    if (r.kind === "role") {
      replaceAtCaret([`@${r.handle}`], at, true);
      if (hasFinePointer()) requestAnimationFrame(focusBox);
      return;
    }
    let ref: ContextRef | undefined;
    if ("toContext" in r) {
      const { kind, title, url, text, attrs } = r.toContext();
      ref = { ...newContext(kind, title, url, text), attrs };
    } else if (r.kind === "skill") {
      ref = skillContext(r.skill);
    } else if (r.kind === "file") {
      if (r.dir && mention?.referenceFiles) return;
      ref = fileReference(r.insert.slice(1, r.dir ? undefined : -1), r.name);
    }
    if (ref) replaceAtCaret([ref], at, true);
  };
  // The panel's own rows: the file picker, Plan mode. From a typed @ the token goes first, as cindy's.
  const openFilePicker = () => {
    filePickerKey.current = draftKey;
    fileInput.current?.click();
  };
  const pickPanel = (p: PanelPick, at: MentionToken | null) => {
    if (p.kind === "browse") return replaceAtCaret([p.insert], at);
    const overflow = !at;
    if (p.kind === "row") {
      countUse(`core/composer.reference-${p.row.kind}`, overflow);
      if (overflow) setPlusOpen(false);
      return pickRow(p.row, at);
    }
    if (at) replaceAtCaret([], at);
    else setPlusOpen(false);
    if (p.action === "attach") {
      countUse("core/composer.attach-local", overflow);
      reselectFile.current = null;
      openFilePicker();
      // from the +, the caret goes back to the box as after any other pick (the dialog hands the focus back to it)
      if (!at && hasFinePointer()) requestAnimationFrame(focusBox);
    } else {
      countUse("core/composer.attach-plan", overflow);
      planMode?.toggle();
      requestAnimationFrame(focusBox);
    }
  };
  const closeAt = useCallback((refocus: boolean) => {
    setDismissed(true);
    if (refocus) {
      focusBox();
    } else if (document.activeElement !== input.current?.element) {
      setFocused(false);
      onFocusChange?.(false);
    }
  }, [onFocusChange]);
  const closePlus = useCallback((refocus: boolean) => {
    setPlusOpen(false);
    if (refocus) focusBox();
  }, []);
  const togglePlus = () => {
    if (plusOpen) return setPlusOpen(false);
    countUse("core/composer.open-attachments");
    setPlusOpen(true);
    // one panel at a time: the / palette (and a typed @'s panel) close until the box is typed in again
    setDismissed(true);
    // a touch screen alone: the keyboard goes down and the search box waits for a tap, so no key lands in the covered box
    if (!hasFinePointer()) input.current?.blur();
  };
  // a box turned off takes its + panel and expanded image stage with it
  useEffect(() => {
    if (disabled) {
      setPlusOpen(false);
      setImagePreview(null);
    }
  }, [disabled]);

  // A Files panel entry dropped on the box becomes the same reference as a picker result.
  const dropEntry = (e: React.DragEvent): boolean => {
    const raw = e.dataTransfer.getData(ENTRY_DRAG_TYPE);
    if (!raw) return false;
    if (!disabled && !editor) {
      void loadComposerOverlays().then((m) => {
        if (!alive() || !canWriteDraft()) return;
        m.resolveEntryDrop(raw, { mid: machineId, cwd: mention?.cwd }, (path) => {
          if (!alive() || !canWriteDraft()) return;
          replaceAtCaret([fileReference(path, baseName(path.replace(/\/$/, "")) || path)], null, true);
        });
      });
    }
    return true;
  };

  const resolveCarriedKey = (key: string) => {
    let cur = key;
    const seen = new Set<string>();
    while (carriedTo.current.has(cur) && !seen.has(cur)) {
      seen.add(cur);
      cur = carriedTo.current.get(cur)!;
    }
    return cur;
  };

  const addFiles = async (picked: FileList | File[]) => {
    if (disabled || editor || !canWriteDraft()) return;
    const files = Array.from(picked);
    if (!files.length) return;
    const entries: { file: File; preparingId?: string }[] = [];
    let hasPreparing = false;
    for (const file of files) {
      if (file.type.startsWith("image/") && file.size <= MAX_PICTURE_SOURCE && roomForImage(0) !== "count") {
        const entry = startPreparingComposerImage(draftKey, file);
        if (entry) {
          hasPreparing = true;
          entries.push({ file, preparingId: entry.id });
          continue;
        }
      }
      entries.push({ file });
    }
    const overlaysPromise = loadComposerOverlays();
    const scalePromise = hasPreparing ? loadImageScale() : undefined;
    if (scalePromise) void scalePromise.catch(() => {});
    let overlays: typeof import("../../chat/ComposerOverlays");
    try {
      overlays = await overlaysPromise;
    } catch {
      for (const entry of entries) if (entry.preparingId) cancelPreparingComposerImage(entry.preparingId);
      return;
    }
    await overlays.pickComposerFiles(
      entries, imageTarget, canWriteDraft, roomForImage,
      (targetKey, pick) => { if (alive(targetKey ?? draftKey)) showStagePick(pick); },
      () => resolveCarriedKey(draftKey), scalePromise, sliceRoom,
    );
  };

  const addCommentImages: CommentImagePicker = async (target, files, signal) => {
    if (disabled || editor || loadingDraft) return;
    const read = {};
    const release = () => commentReads.delete(read);
    commentReads.add(read);
    signal.addEventListener("abort", release, { once: true });
    try {
      await (await loadComposerOverlays()).runCommentImagePicker(
        target, files, signal, imageTarget, roomForImage, commentReads, release,
        (id) => !signal.aborted && alive() && canWriteDraft() && (!id || getQuotes(draftKey).list.some((q) => q.id === id && q.comment)),
      );
    } finally {
      release();
      signal.removeEventListener("abort", release);
    }
  };
  useImperativeHandle(commentImagesRef, () => addCommentImages);

  const canSend = !dictating && (draft.trim().length > 0 || pastedBlocks.length > 0 || atts.length > 0 || filesReady || contexts.length > 0 || quote) && !uploading && !preparingImages && !disabled && !loadingDraft;
  // Claude's suggested next message (iOS SuggestionPill): while the box is empty and the agent waits for a message
  // (not working, not on a card); a tap fills it
  // in, "Send now" sends it as it is (the node drops it once the agent works again)
  const pill = suggestion && suggestion !== sentPill && !blocked && !draft && !pastedBlocks.length && !atts.length && !preparingImages && !contexts.length && !quote && !working && !needsYou && !suggestionHidden && !disabled ? suggestion : null;
  const fillDraft = (next: InlineDocument, closeMenu = false) => {
    awaitingSync.current = null;
    setDraft(next);
    setDismissed(true);
    if (closeMenu) setPlusOpen(false);
    const end = editorText(next).length;
    setCaret(end);
    focusCaret(end);
  };
  // Pinned saved prompts (`saved-prompt/fill_draft/<id>`): verify active assistant generation and target box, fill draft only.
  const fillSavedPromptDraft = (item: PinnedSavedPromptAction) => {
    if (editingPrompt || disabled || loadingDraft || dictating) return;
    if (!alive() || !canWriteDraft()) return;
    if (!input.current) return;
    if (item.manager !== shownManager() || item.generation !== privatePlacementsGeneration()) return;
    countUse(item.placementId);
    fillDraft(readInlineDraft(item.text), true);
  };
  const typed = Boolean(draft.trim() || pastedBlocks.length || hasAttachments || contexts.length || quote);
  const showStop = working && onStop && (typed ? !blocked : !editor);
  const queues = deliveryMode === "queue";
  // an empty box and an idle agent: a primary action takes the send button's place (it would be off anyway), as on iOS
  const roundAction = Boolean(action?.primary) && !canSend && !preparingImages && !(working && onStop) && !blocked && !disabled;
  const actionAttrs = action ? { "data-ui-placement": action.placementId, ...action.attributes } : undefined;
  const actionNode = action && !roundAction ? (
    // renders the composer's module action slot
    <button
      key="composer-module-action"
      type="button"
      data-testid="composer-action"
      {...actionAttrs}
      aria-label={action.name}
      title={action.label}
      onClick={action.onClick}
      className={cx(TOOL, action.primary ? "text-ink-2" : "text-ink-3")}
    >
      <Icon name={action.icon} size={15} stroke={2} />
    </button>
  ) : null;
  const preloadImages = () => { if (!editor && !disabled) preloadImagePipeline(); };
  let plusButton: ReactNode = null;
  plusButton = composerPlacements.needsOverflowTrigger && (
    // projected attachment menu trigger
    <button
      type="button"
      data-composer-plus
      data-ui-placement="core/composer.open-attachments"
      aria-label={t("chat-composer.add_more")}
      title={t("chat-composer.more_actions")}
      aria-haspopup="listbox"
      aria-expanded={plusOpen}
      disabled={disabled || Boolean(editor && !mention)}
      onPointerDown={preloadImages}
      onFocus={preloadImages}
      onMouseDown={(e) => e.preventDefault()}
      onClick={togglePlus}
      className={cx(TOOL, "text-ink-2 disabled:opacity-50")}
    >
      {uploading ? <Spinner /> : <Icon name="plus" size={15} stroke={2} />}
    </button>
  );

  // `/model` alone opens the model panel (where the agent switches models), `/permissions` alone the permission menu
  // (#6476), from Enter and the send buttons alike. Where the chat has no such picker, the words are sent as typed.
  const pickerCommand = (text: string) => {
    const opened = openPickerCommand(draftKey, text);
    if (opened) {
      awaitingSync.current = null;
      setDraft([]);
    }
    return opened;
  };

  const submit = async (value = doc, now = false) => {
    if (disabled || dictating || submittingPreFlight.current) return;
    if (!canWriteDraft() || ime.tracker.current.active) return;
    const liveDraft = value === doc;
    const text = editorText(value);
    if (pickerCommand(text)) return;
    let codec = inlineMessage();
    submittingPreFlight.current = true;
    try {
      if (!codec && hasInline) {
        try {
          codec = await loadInlineMessage();
        } catch {
          if (alive() && canWriteDraft()) toast(t("chat-composer.reference_load_failed"), "error");
          return;
        }
        if (!alive() || (liveDraft && draftNow.current !== value) || !canWriteDraft()) return;
      }
      const pendingEdits = stageHandle.current?.flush();
      if (pendingEdits && (!(await pendingEdits) || !alive() || (liveDraft && draftNow.current !== value) || !canWriteDraft())) return;
    } finally {
      submittingPreFlight.current = false;
    }
    const refs = getContexts(draftKey);
    const q = getQuotes(draftKey).list;
    if (commentReads.size || getComposerPreparingImages(draftKey).length) {
      toast(t("chat-comments.preparing_images"));
      return;
    }
    // a file still on its way holds the message, as a video does on the phone (#8361); the words stay in the box
    if (filesBusy(draftKey)) {
      toast(t("chat-composer.files_uploading"));
      return;
    }
    const hasFiles = readyFiles(draftKey).length > 0;
    const sent = getComposerImages(draftKey);
    const sentPasted = getComposerPasted(draftKey);
    const fullDoc = messageDocument(value, sentPasted);
    const fullText = codec?.inlineBody(fullDoc, !draftPreview) ?? editorText(fullDoc);
    const selected = codec?.inlineReferences(value) ?? [];
    if (editor || disabled || blocked || loadingDraft || (!fullText.trim() && !sent.length && !hasFiles && !refs.length && !q.length)) return;
    setDismissed(true);
    setPlusOpen(false);
    const commentImages = q.flatMap((quote) => quote.images ?? []);
    let images: Outgoing["images"] = [...sent.flatMap(attachmentPictures), ...commentImages].map(({ mime, data }) => ({ mime, data }));
    const lastImage = images.at(-1);
    if (lastImage) {
      const room = pictureRoom(images.slice(0, -1).map((a) => a.data.length), lastImage.data.length, limits());
      if (room !== "ok") {
        imageRoomError(room);
        return;
      }
    }
    // Any message spends the suggestion shown: it stays on the hub until the agent starts (#4644).
    if (suggestion) setSentPill(suggestion);
    // The message shows at once, so the box empties at once too: waiting for the hub to
    // hand it to the agent (seconds when it starts up) left the same words in both places. A send that never went
    // (onSend false) puts them back; one that failed stays in the chat as a failed bubble.
    const sentFiles = takeReadyFiles(draftKey);
    setDraft([]);
    draftNow.current = [];
    unsaved.current = null;
    persistedDraft.current = { key: draftKey, text: "" };
    awaitingSync.current = storedTextRef.current ? { key: draftKey, text: "" } : null;
    storeDraft(draftKey, "");
    const settleImages = takeComposerImages(draftKey, sent);
    const settlePasted = takeComposerPasted(draftKey, sentPasted);
    closeImagePreview();
    refs.forEach((r) => removeContext(draftKey, r.id));
    setQuotes(draftKey, []);
    // Ready for the next message now, not when the hub answers (the chat sends them in order). Back to the box only with
    // a precise pointer and if the focus has not gone elsewhere: on a touch screen it would raise the keyboard and fold
    // the waiting cards (dock.ts).
    const at = document.activeElement;
    if (hasFinePointer() && (!at || at === document.body || box.current?.contains(at))) focusBox();
    const needsOriginalResolution =
      sent.some((a) => !a.originalPreserved && Boolean(a.originalPath || a.editedOriginal || (!a.edited && a.original)))
      || commentImages.some((c) => !c.originalPreserved);
    if (machineId && needsOriginalResolution) {
      try {
        images = (await (await loadComposerOverlays()).resolveComposerOutgoingImages(sent, commentImages, imageTarget)) ?? images;
      } catch {}
    }
    // picked contexts ride in front as <persona-context> tags (docs/protocol/protocol.md "Tags in messages"), the quote as `> ` lines,
    // files after the words as <persona-file> tags, the words as typed (with none, a line saying to look at them)
    const said = withSliceNotes(!fullText.trim() && !images.length && sentFiles.length ? t("chat-composer.see_files") : fullText, sent);
    // a comment's pictures come after every sent picture, a long one counting each slice (#35218)
    const body = withFiles(withQuoteBlock(q, said, sentPictureCount(sent)), sentFiles);
    const quoteReply = q.some((x) => !x.comment);
    const leading = [...refs.filter((r) => r.kind !== "skill" || !selected.some((s) => s.kind === "skill" && s.attrs?.ref === r.attrs?.ref)),
      ...selected.filter((r) => r.kind !== "file")];
    // Only scheduled prompts can execute leading file selections. Live chats keep their native @path, with the
    // file's display metadata after the prose where promptcontent.Files does not see a selection.
    const liveFiles = selected.filter((r) => r.kind === "file");
    const wire = withContexts(leading, body, images.length > 0, draftPreview) + (liveFiles.length ? `\n\n${liveFiles.map(contextXML).join("\n")}` : "");
    const followUpOverride: FollowUpOverride | undefined = now && canSteer
      ? (deliveryMode === "queue" ? "immediate" : deliveryMode === "immediate" ? "queue" : undefined)
      : undefined;
    const bypassQueue = !followUpOverride && now && queues && Boolean(onSendNow);
    const payload = markComposerDraftRecovery({ text: wire, images,
      ...(commentImages.length || q.some((quote) => quote.comment?.image) ? { restoreCommentDraft: true } : {}),
      ...(followUpOverride ? { followUpOverride } : {}),
      ...(bypassQueue ? { sendNow: true } : {}),
      ...(quoteReply ? { quoteReply: true } : {}) });
    const ok = await onSend(payload).catch((error) => {
      settleImages(false);
      settlePasted(false);
      throw error;
    });
    const current = canWriteDraft();
    const edgeAuthFoldUnmountedPasted = !ok && current && !alive() && sentPasted.length > 0 && wasEdgeAuthRejected(payload);
    settleImages(!ok && current);
    settlePasted(!ok && current && !edgeAuthFoldUnmountedPasted);
    if (!current) return;
    if (ok && bypassQueue) await onSendNow?.();
    if (ok) {
      history.record(skillDraft(refs, writeInlineDraft(fullDoc)));
    } else {
      // the box closed or shows another conversation now: the words go back to this conversation's draft (its open
      // box, or the stored one).
      if (alive()) {
        awaitingSync.current = null;
        recoverUnsent(value, refs);
        if (sentPasted.length && wasEdgeAuthRejected(payload)) flushForHide(true);
        else if (!sentPasted.length) saveDraft();
      } else {
        const unsent = skillDraft(refs, writeInlineDraft(edgeAuthFoldUnmountedPasted ? fullDoc : value));
        if (unsent) sendDraft(draftKey, { type: "unsent", text: unsent });
        refs.forEach((r) => addContext(draftKey, r));
      }
      // the files back above this conversation's box: they are on the machine, ready to go again; ones over the
      // tile limit stay in the draft as tags rather than disappearing
      const overflow = restoreFiles(draftKey, sentFiles);
      if (overflow.length) {
        const restored = withFiles("", overflow);
        if (alive()) {
          awaitingSync.current = null;
          setDraft((cur) => joinDrafts([restored], cur));
        }
        else sendDraft(draftKey, { type: "unsent", text: restored });
      }
      // the quotes back above this conversation's box (kept for it when the box shows another one or closed)
      restoreQuotes(draftKey, q);
    }
  };

  const canSendNow = Boolean(canSteer || onSendNow);
  const allowKeyboardSend = (e: React.KeyboardEvent<HTMLElement>) => {
    e.preventDefault();
    // Any Enter while blocked says why, even for an empty draft or attachments alone.
    if (blocked) nudgeBlocked(e.repeat);
    return !blocked && !e.repeat;
  };

  const paste = (e: React.ClipboardEvent<HTMLElement>) => {
    if (editor || disabled) return;
    const files = Array.from(e.clipboardData.files ?? []);
    if (!files.length) {
      for (const item of Array.from(e.clipboardData.items ?? [])) {
        if (item.kind !== "file") continue;
        const file = item.getAsFile();
        if (file) files.push(file);
      }
    }
    if (files.length) {
      e.preventDefault();
      void addFiles(files);
      return;
    }
    const text = e.clipboardData.getData("text/plain");
    if (text && (text.length > PASTE_CHIP_CHARS || text.split(/\r?\n/).length > PASTE_CHIP_LINES)) {
      e.preventDefault();
      addComposerPasted(draftKey, text);
    }
  };

  const confirmCommand = (confirmation: ConfirmState) => {
    if (pendingConfirmation.current !== confirmation) return;
    closeConfirmation();
    const { text } = confirmation;
    if (draftKey !== confirmation.draftKey || draftNow.current !== confirmation.draft || !canWriteDraft()) return;
    if (working || needsYou || disabled || blocked || loadingDraft || editor || dictating || ime.tracker.current.active) return;
    if (!commands.some((command) => command.text === text && command.confirm)) return;

    // The send path includes draft materials. Leave them in the box for a separate Send.
    if (getComposerPasted(draftKey).length || getComposerFiles(draftKey).length || getComposerImages(draftKey).length ||
        getComposerPreparingImages(draftKey).length || getContexts(draftKey).length || getQuotes(draftKey).list.length || commentReads.size || stageHandle.current) {
      changeText(text);
      focusBox();
      return;
    }
    void submit([text]);
  };

  const pick = (c: Command | MentionRow) => {
    if ("kind" in c) {
      setDismissed(true);
      // Replace the active /word token (leading or inline at caret), preserving surrounding prose and chips.
      pickRow(c, slashToken ?? { start: 0, end: draft.length, query: "" });
      return;
    }
    setDismissed(true);
    if (c.confirm) {
      preloadComposerOverlay();
      const confirmation = { word: c.word, message: c.confirm, text: c.text, draftKey, draft: doc };
      pendingConfirmation.current = confirmation;
      setConfirmState(confirmation);
      return;
    }
    // `/permissions` opens the permission menu at once; where the chat has no picker it goes in the box as any command
    if (c.text === PERMISSIONS_COMMAND && requestPermissionPicker(draftKey)) {
      awaitingSync.current = null;
      setDraft([]);
      return;
    }
    if (c.key?.startsWith("saved:") && savedPromptCatalog.manager === shownManager()) {
      countUse(`saved-prompt/fill_draft/${c.key.slice(6)}`, true);
    }
    changeText(c.text);
    focusBox();
  };

  const MentionPanel = mention?.workspaces || mention?.repositories || mention?.directions ? AssistantComposerPanel : ComposerPanel;
  const slashProps = {
    rows, active, onHover: setActive, onPick: pick, onClose: closeSlash,
    query, source: mention, machineId, within: box, memory: catalogMemory, ime: ime.tracker,
  };
  const commandPalette = () => <SlashPalette {...slashProps} active={Math.min(active, Math.max(rows.length - 1, 0))} />;
  const innerOverlay = Boolean(slashOpen || mOpen || plusOpen || history.searching || confirmState || expanded);
  const drag = {
    onDragOver: (e: React.DragEvent) => {
      if (!editor && (e.dataTransfer.types.includes("Files") || e.dataTransfer.types.includes(ENTRY_DRAG_TYPE))) {
        e.preventDefault();
        if (e.dataTransfer.types.includes("Files")) preloadImagePipeline();
        else preloadComposerOverlay();
        setDragging(true);
      }
    },
    onDragLeave: (e: React.DragEvent) => {
      const r = e.relatedTarget as Node | null;
      if (r && (e.currentTarget.contains(r) || box.current?.contains(r) || (r instanceof Element && r.closest("[data-composer-image-stage]")))) return;
      setDragging(false);
    },
    onDrop: (e: React.DragEvent) => {
      e.preventDefault();
      setDragging(false);
      if (!dropEntry(e)) void addFiles(e.dataTransfer.files);
    },
  };
  return (
    <>
      {imagePreview && (
        <>
          <div ref={dockSlot} aria-hidden="true" data-composer-placeholder="" className="pointer-events-none shrink-0" style={{ height: imagePreview.dock }} />
          <Suspense fallback={null}>
            <ComposerOverlay
              imageStage={{
                attachments: stageAttachments,
                activeId: imagePreview.id,
                closing: Boolean(imagePreview.closing),
                compact,
                composerRef: box,
                slotRef: dockSlot,
                handleRef: stageHandle,
                innerOverlayOpen: innerOverlay,
                dragging,
                drag,
                onSelect: (id) => setImagePreview((cur) => (cur && !cur.closing ? { ...cur, id } : cur)),
                imageTarget,
                canWriteDraft,
                onClose: closeImagePreview,
                onCloseComplete: () => setImagePreview((cur) => (cur?.closing ? null : cur)),
              }}
            />
          </Suspense>
        </>
      )}
      <div
        ref={box}
        data-draft-key={draftKey}
        data-composer-image-expanded={imageExpanded ? "" : undefined}
        className="relative"
        inert={loadingDraft || undefined}
        {...drag}
      >
      {slashOpen && (
        <Suspense fallback={null}>
          {slashSkillActive ? (
            <OverlayBoundary open onClose={closeSlash} fallback={commandPalette()}>
              <Suspense fallback={commandPalette()}>
                <SlashSkillEntry {...slashProps} />
              </Suspense>
            </OverlayBoundary>
          ) : commandPalette()}
        </Suspense>
      )}

      {history.searching && <Suspense fallback={null}><HistorySearch onPick={history.pick} onClose={history.closeSearch} /></Suspense>}

      {token && (
        <Suspense fallback={null}>
          <MentionPanel key={skillEnvironment} memory={catalogMemory} from="at" query={token.query} source={mention} machineId={machineId} attach={disabled || editor ? undefined : machineId ? "files" : "images"} plan={planMode} listId={atListId} onActiveOptionChange={setAtActiveId} onStatusChange={reportMentionStatus} onPick={(p) => pickPanel(p, token)} onClose={closeAt} handle={panel} />
        </Suspense>
      )}
      {plusOpen && !disabled && (
        <Suspense fallback={null}>
          <MentionPanel
            key={skillEnvironment}
            memory={catalogMemory}
            from="plus"
            source={mention}
            machineId={machineId}
            attach={editor ? undefined : machineId ? "files" : "images"}
            plan={planMode}
            menuPlacements={composerPlacements}
            renderOverflowControl={(entry) => {
              const { id } = entry;
              if (id === "module/voice/dictation") return !compact && !editor && !disabled && !blocked && !loadingDraft && (
                <OverflowDictationButton key={id} onStart={() => {
                  countUse("module/voice/dictation", true);
                  setPlusOpen(false);
                  setOverflowDictating(true);
                }} />
              );
              if (isStatusControl(id)) return <StatusControl key={id} entry={entry} />;
              if (id === "core/composer.follow-up-mode") return followUpControl;
              if (id === COMPOSER_VOICE_CALL) return actionNode;
              if (id === "core/composer.model") return <Fragment key={id}>{trailing}</Fragment>;
              if (id === "core/composer.permission-mode") return <Fragment key={id}>{leading}</Fragment>;
              return null;
            }}
            onPick={(p) => pickPanel(p, null)}
            onClose={closePlus}
          />
        </Suspense>
      )}

      {pill && <Suspense fallback={null}><ComposerOverlay text={pill} onFill={() => fillDraft([pill])} onSend={suggestionRisky ? undefined : () => { setSentPill(pill); void submit([pill]); }} /></Suspense>}

      {top}
      <div
        data-composer-surface
        // Reserve space for the status row, collapse control and dock padding at every width. The preview and staged items scroll inside.
        style={previewing ? { maxHeight: "max(var(--spacing) * 26, var(--dock-max, var(--kb-h)) - var(--spacing) * 24)" } : undefined}
        className={cx(
          // a container: what sits in its bottom row (the model pill) takes its width modes from the card's own width
          "@container/composer relative flex flex-col gap-1.5 rounded-card bg-surface/95 p-1.5 backdrop-blur-md transition-shadow duration-150 focus-within:shadow-[0_0_0_1px_var(--line-strong)]",
          imageExpanded ? "shadow-overlay ring-1 ring-line-strong" : "shadow-card",
          dragging && "ring-2 ring-accent",
        )}
      >
        {dragging && <Suspense fallback={null}><ComposerOverlay dropHint /></Suspense>}
        {/* #29430: attachments, then references, then pasted text, the order the sent bubble draws them in */}
        {(hasAttachments || contexts.length > 0 || quote || pastedBlocks.length > 0) && (
          <ComposerStagedArea>
            {hasAttachments && (
              <div data-composer-attachments className="flex flex-wrap items-center gap-1.5 empty:hidden">
                <AttachmentTiles
                  attachments={trayAttachments}
                  activeId={imageExpanded ? imagePreview?.id : undefined}
                  keepFocus
                  onOpen={openImagePreview}
                  onRemove={removeAttachment}
                />
                <FileTiles
                  draftKey={draftKey}
                  files={files}
                  onReselect={(id) => { reselectFile.current = id; openFilePicker(); }}
                />
              </div>
            )}
            {editor ? <ContextChipList refs={contexts} onRemove={(id) => editor.onChange(editor.text, contexts.filter((r) => r.id !== id))} /> : <ContextChips draftKey={draftKey} />}
            <ForwardBars draftKey={draftKey} onRemove={() => input.current?.focus()} />
            {quote && (
              <Suspense fallback={null}>
                <QuoteBars
                  draftKey={draftKey}
                  quotes={quotes}
                  onAddCommentImages={disabled || editor || loadingDraft ? undefined : addCommentImages}
                  onRemove={(id) => {
                    removeQuote(draftKey, id);
                    input.current?.focus();
                  }}
                />
              </Suspense>
            )}
            {pastedBlocks.length > 0 && (
              <div data-composer-staged className="flex flex-col gap-1.5">
                <Suspense fallback={null}><ComposerOverlay pastedBlocks={pastedBlocks}
                  onRemove={(id) => removeComposerPasted(draftKey, id)}
                  onExpand={(id, text) => {
                    changeDocument(joinInline(doc, [draft ? "\n\n" : "", text]));
                    removeComposerPasted(draftKey, id);
                    input.current?.focus();
                  }} /></Suspense>
              </div>
            )}
          </ComposerStagedArea>
        )}
        {/* a field that turns disabled loses focus with no blur event: the keyboard is down, say so */}
        <DisabledBlur disabled={Boolean(disabled)} focused={focused && !keepDraftFocus} onBlur={() => { setFocused(false); onFocusChange?.(false); }} />
        <div className={cx("relative", previewing && "flex min-h-9 flex-col")}>
        <ComposerField
          inputRef={input}
          composerInput={!previewing}
          onRequestEdit={previewing ? () => setPreviewExpanded(false) : undefined}
          value={doc}
          resetKey={editingPrompt ? undefined : draftKey}
          disabled={disabled}
          keepDraftFocus={keepDraftFocus}
          {...ime.handlers}
          readOnly={loadingDraft || dictating}
          aria-haspopup={canMention ? "listbox" : undefined}
          aria-autocomplete={canMention ? "list" : undefined}
          aria-controls={mOpen ? atListId : undefined}
          aria-activedescendant={activeMentionId}
          onFocus={() => {
            if (!editor) {
              activateComposer(handle);
              if (!disabled) preloadImagePipeline();
            }
            setFocused(true);
            onFocusChange?.(true);
          }}
          onBlur={(e) => {
            const next = e.relatedTarget as Element | null;
            lastEscape.current = null;
            ime.onBlur();
            if (next && (next.closest('[data-testid="composer-expanded"]') ||
              (box.current?.contains(next) && next.closest('[data-composer-panel="at"], [data-slash-palette], [data-testid="composer-expand"]')))) return;
            setFocused(false);
            onFocusChange?.(false);
          }}
          onChange={(next, selection) => {
            const nextText = editorText(next);
            const nextHasInline = next.some((part) => typeof part !== "string");
            const nextCaret = selection[0] === selection[1] ? selection[0] : -1;
            const nextLeading = nextHasInline ? null : parseSlash(nextText);
            const nextQuery = nextLeading ?? (mention?.skills && nextCaret >= 0 && nextCaret <= nextText.length ? slashSkillAt(nextText, nextCaret)?.query.toLowerCase() ?? null : null);
            if (nextQuery !== query) setActive(0);
            changeDocument(next);
            setDismissed(false);
            trackCaret(selection);
          }}
          onSelectionChange={trackCaret}
          onPaste={paste}
          onKeyDown={(e) => {
            const stop = () => {
              e.preventDefault();
              e.stopPropagation();
            };
            const previousEscape = lastEscape.current;
            lastEscape.current = null;
            if (loadingDraft) return stop();
            // also the Enter macOS Safari sends right after compositionend, which committed the candidate (lib/ime.ts)
            if (ime.busy(e.nativeEvent)) {
              // the IME's own Escape (cancelling a candidate) must not reach ChatView's interrupt on the window
              if (e.key === "Escape") e.stopPropagation();
              return;
            }
            if (disabled) {
              if (enterSends(e, hasFinePointer())) e.preventDefault();
              return;
            }
            // Backspace in an empty box takes its last comment off (the owner, 2026-12-02), as a tag field drops its
            // last tag. A held key's repeats stop at the typed text, so clearing words never eats a comment, and Undo
            // puts the comment back where it was
            if (e.key === "Backspace" && !e.repeat && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey && !editor && !draft) {
              const list = getQuotes(draftKey).list;
              const comments = list.filter((q) => q.comment);
              const last = comments.at(-1);
              if (last?.id) {
                e.preventDefault();
                const at = list.indexOf(last);
                removeQuote(draftKey, last.id);
                toast(t("chat-composer.comment_removed", { n: comments.length }), "ok", {
                  label: t("chat-composer.undo"),
                  run: () => {
                    const now = getQuotes(draftKey).list;
                    if (!now.some((q) => q.id === last.id)) setQuotes(draftKey, [...now.slice(0, at), last, ...now.slice(at)]);
                  },
                });
                return;
              }
            }
            const send = !editor && enterSends(e, hasFinePointer());
            // Mod+Enter sends rather than choosing a slash/@ row; Mod+Alt/Shift falls through to the window unchanged.
            const modEnter = e.ctrlKey || e.metaKey;
            // a plain Enter picks the highlighted row; Shift+Enter or Alt+Enter is always a new line
            const pickEnter = e.key === "Enter" && !modEnter && !e.shiftKey && !e.altKey;
            // `/model` or `/permissions` alone opens its picker, ahead of the slash palette's Enter, which would pick its row
            if (send && !e.repeat && pickerCommand(draft)) {
              e.preventDefault();
              return;
            }
            // ↑ in an empty box edits the last message where Edit last message is on offer (#4503); else the history's
            if (e.key === "ArrowUp" && onEditLastMessage && upStartsEdit(e, editBox())) {
              e.preventDefault();
              onEditLastMessage();
              return;
            }
            if (history.onKeyDown(e)) return;
            if (mOpen) {
              // ↑ ↓ move in the panel, unmodified Enter / Tab pick its row (none while it is empty or still loading)
              const browseFolder = e.key === "ArrowRight" && !e.shiftKey && !e.altKey && !modEnter && caret === draft.length;
              if ((e.key === "ArrowDown" || e.key === "ArrowUp" || browseFolder || pickEnter || e.key === "Tab") && panel.current?.key(e.key)) {
                e.preventDefault();
                return;
              }
              if (e.key === "Escape") {
                stop();
                setDismissed(true);
                return;
              }
            }
            if (slashOpen) {
              // The command-only fallback keeps the keys working while the skill chunk is on its way.
              if ((e.key === "ArrowDown" || e.key === "ArrowUp") && rows.length) {
                e.preventDefault();
                setActive((a) => (a + (e.key === "ArrowDown" ? 1 : rows.length - 1)) % rows.length);
                return;
              }
              // with nothing matching, Enter sends the words as they are: the list holds only a few of the agent's commands
              if ((pickEnter || e.key === "Tab") && rows.length) {
                e.preventDefault();
                pick(rows[Math.min(active, rows.length - 1)]);
                return;
              }
              if (e.key === "Escape") {
                // closing the menu only: keep it from ChatView's interrupt on the window
                stop();
                setDismissed(true);
                return;
              }
            }
            if (e.key === "Escape" && imageExpanded && !innerOverlay && !overlayAbove(box.current)) {
              if (!stageHandle.current) {
                stop();
                closeImagePreview();
              }
              return;
            }
            if (e.key === "Escape" && !innerOverlay && !dictating && !overlayAbove(box.current) && history.dismissOnEscape(e)) return;
            if (e.key === "Escape" && onEditLastMessage && escapeCountsForEdit(e, editBox())) {
              stop();
              const now = performance.now();
              if (previousEscape !== null && now - previousEscape <= 500) onEditLastMessage();
              else lastEscape.current = now;
              return;
            }
            if (e.key === "Tab" && pill) {
              e.preventDefault();
              fillDraft([pill]);
              return;
            }
            // Alt+Enter, which sends on a desktop, never sends the half-typed "/com" or "@file" an open menu is completing:
            // the menu's rows take only a plain Enter, and Mod+Enter stays the explicit send
            if (send && (slashOpen || mOpen) && e.altKey && !modEnter) return;
            // a touch keyboard's return is a new line there; the send button sends (a hardware keyboard with a
            // trackpad, an iPad's, sends on Enter)
            if (send) {
              if (allowKeyboardSend(e)) void submit(doc, modEnter && canSendNow);
              return;
            }
            if (!dictating && e.key === "Enter" && !modEnter && !e.altKey && applyComposerListContinuation(input.current, draft)) {
              e.preventDefault();
            }
          }}
          placeholder={pill && hasFinePointer() ? t("chat-composer.suggestion", { suggestion: pill }) : placeholder}
          label={editor?.label ?? t("chat-composer.message")}
          style={{
            display: previewing ? "none" : undefined,
            minHeight: imageExpanded ? (compact ? 44 : 64) : undefined,
            maxHeight: imageExpanded ? "min(240px, calc(var(--kb-h) * 0.28))" : grow.cap ? `min(${grow.cap}px, ${INPUT_MAX})` : INPUT_MAX,
          }}
          className={cx("min-h-[calc(1lh+var(--spacing)*1.5)] w-full resize-none overflow-y-auto bg-transparent px-2 pt-1.5 text-[14px] leading-[21px] text-ink outline-none [@media(pointer:coarse)]:text-[16px] [@media(pointer:coarse)]:leading-[24px] [overflow-wrap:anywhere] placeholder:text-ink-3 disabled:opacity-50 aria-disabled:opacity-50", showPreview ? (showExpand ? "pr-20" : "pr-10") : showExpand && "pr-8")}
        />
        {showPreview && previewTools && (
          <previewTools.DraftPreview key={draftKey} placements={composerPlacements.draftTools} preview={previewing} input={input} ime={ime} showExpand={showExpand}
            mid={machineId} cwd={mention?.cwd} onPaste={paste}
            onSend={(e) => {
              if (allowKeyboardSend(e)) void submit(doc, canSendNow);
            }}
            draft={previewing ? messageDocument(doc, pastedBlocks) : doc} onPreview={() => {
              setDismissed(true);
              setPlusOpen(false);
              setPreviewExpanded(true);
            }} />
        )}
        {showExpand && (
          <button
            type="button"
            data-testid="composer-expand"
            aria-label={t("chat-composer.expand")}
            title={t("chat-composer.expand")}
            onPointerDown={preloadComposerOverlay}
            onFocus={preloadComposerOverlay}
            onBlur={(e) => {
              const next = e.relatedTarget as Element | null;
              if (next && (next === input.current?.element || next.closest('[data-testid="composer-expanded"]') ||
                (box.current?.contains(next) && next.closest('[data-composer-panel="at"], [data-slash-palette]')))) return;
              setFocused(false);
              onFocusChange?.(false);
            }}
            onClick={() => setExpanded(true)}
            className="touch-hit absolute top-0.5 right-0 flex size-7 items-center justify-center rounded-[8px] text-ink-3 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="expand" size={14} stroke={2} />
          </button>
        )}
        </div>
        {loop && (
          <div role="status" className={cx("flex items-center gap-1.5 px-2 text-[11.5px]", loop.missing ? "text-ink-3" : "text-ink-2")}>
            <Icon name="loop" size={12} stroke={2.2} className="shrink-0" />
            <span className="min-w-0 truncate">{loop.text}</span>
          </div>
        )}
        <div className={cx("flex items-center justify-between gap-2 px-2 text-xs text-ink-2", !recall && "sr-only")}>
          {recall && (
            <span role="status">{t("composer.history_list")}{recall.count > 0 && ` · ${recall.position}/${recall.count}`}</span>
          )}
          {recall && (
            // Restores the draft from before history recall.
            <button type="button" aria-label={t("composer.recall_clear")} onClick={history.clear} onKeyDown={history.dismissOnEscape} className={TOOL}>
              <Icon name="x" size={14} />
            </button>
          )}
        </div>
        {nudge > 0 && blocked && (
          <div role="status" data-testid="composer-nudge" className="flex items-center gap-1.5 px-2 text-[11.5px] text-ink-2" style={{ animation: "fade-in 160ms ease-out both" }}>
            <Icon name="info" size={12} stroke={2.2} className="shrink-0 text-accent-ink" />
            <span className="min-w-0 truncate">{t("chat-composer.blocked_hint", { label: blocked.label })}</span>
          </div>
        )}
        {!editingPrompt && !dictating && pinnedSavedPrompts.length > 0 && (
          <div
            data-testid="composer-saved-prompts"
            data-ui-region={COMPOSER_SAVED_PROMPTS_REGION}
            role="group"
            aria-label={t("chat-composer.saved_prompts_bar")}
            className="flex min-w-0 items-center gap-1 overflow-x-auto px-1 py-0.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
          >
            {pinnedSavedPrompts.map((item) => (
              // renders a projected assistant-private saved prompt
              <button
                key={item.placementId}
                type="button"
                data-testid={`composer-saved-prompt-${item.promptId}`}
                data-ui-placement={item.placementId}
                data-ui-action="fill_draft"
                disabled={disabled || loadingDraft}
                title={`/${item.name}`}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => fillSavedPromptDraft(item)}
                className={COMPOSER_SAVED_PROMPT_CHIP_CLASS}
              >
                <Icon name="spark" size={11} stroke={2} className="shrink-0 text-ink-3" />
                <span className="truncate">{item.name}</span>
              </button>
            ))}
          </div>
        )}
        <div data-composer-toolbar data-dictating={dictating || undefined} className={cx("flex min-w-0 flex-nowrap items-center", dictating && "[&>*:not([data-dictation-control])]:!hidden")}>
          <input
            ref={fileInput}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const picked = e.target.files;
              const openedFor = filePickerKey.current;
              filePickerKey.current = null;
              const replacing = reselectFile.current;
              reselectFile.current = null;
              if (openedFor !== null && openedFor !== draftKey) {
                e.target.value = "";
                return;
              }
              if (replacing && picked?.length) removeFile(draftKey, replacing);
              if (picked?.length) void addFiles(picked).finally(() => (e.target.value = ""));
              else e.target.value = "";
            }}
          />
          {(() => {
            const makeDictationNode = (autoStart: boolean) => (!compact && !editor && !disabled && !blocked && !loadingDraft ? (
              <ComposerDictation
                key={draftKey}
                className={TOOL}
                autoStart={autoStart}
                onActive={handleDictationActive}
                draft={{
                  key: draftKey,
                  keyNow,
                  docNow: draftNow,
                  input,
                  canWrite: canWriteDraft,
                  apply: (next) => {
                    awaitingSync.current = null;
                    draftNow.current = next;
                    setDraft(next);
                    const text = history.previousDraft(next) ?? skillDraft(getContexts(draftKey), writeInlineDraft(next));
                    unsaved.current = null;
                    if (persistedDraft.current?.key === draftKey) persistedDraft.current = { key: draftKey, text };
                    storeDraft(draftKey, text);
                  },
                }}
              />
            ) : null);
            const dictationNode = makeDictationNode(false);
            const toolbar = composerPlacements.inComposer;
            const rendered = new Map<string, ReactNode>();
            toolbar.map((entry) => {
              const { id } = entry;
              if (isStatusControl(id)) return <StatusControl key={id} entry={entry} />;
              if (id === "core/composer.follow-up-mode") return followUpControl;
              if (id === "core/composer.permission-mode") return <Fragment key={id}>{leading}</Fragment>;
              if (id === "core/composer.model") return <Fragment key={id}>{trailing}</Fragment>;
              if (id === "module/voice/dictation") return <Fragment key={id}>{dictationNode}</Fragment>;
              if (!isMenuAction(id)) return null;
              return (
                <Suspense key={id} fallback={null}>
                  <ComposerPinnedTool
                    id={id}
                    className={TOOL}
                    disabled={disabled || Boolean(editor && !mention)}
                    editor={editingPrompt}
                    machineId={machineId}
                    planMode={planMode}
                    hasMention={Boolean(mention)}
                    hasSessions={mention?.sessions !== false}
                    hasSkills={Boolean(mention?.skills)}
                    onAttachLocal={() => {
                      preloadImages();
                      reselectFile.current = null;
                      openFilePicker();
                    }}
                    onOpenPanel={() => {
                      preloadImages();
                      togglePlus();
                    }}
                  />
                </Suspense>
              );
            }).forEach((node, idx) => {
              if (node !== null) rendered.set(toolbar[idx]!.id, node);
            });
            const { inComposerLeft, inComposerRight, bottomBar } = composerPlacements;
            const slotNode = (id: string) =>
              id === "core/composer.open-attachments" ? <Fragment key={id}>{plusButton}</Fragment>
              : id === COMPOSER_VOICE_CALL ? actionNode
              : rendered.get(id) ?? null;
            return (
              <>
                {!toolbar.some((e) => e.id === "core/composer.open-attachments") && plusButton}
                {inComposerLeft.map(({ id }) => slotNode(id))}
                {/* not overflow-hidden: the chips' tap areas reach past this row (touch-hit); the footer truncates its own text */}
                <div title={typeof footer === "string" ? footer : undefined} className={cx("min-w-0 flex-1 text-[11.5px] whitespace-nowrap text-ink-3", footer ? "truncate px-1" : "-mx-[calc(var(--tool-gap)/2)]")}>{footer}</div>
                {inComposerRight.map(({ id }) => slotNode(id))}
                {!toolbar.some((e) => e.id === "module/voice/dictation") && (dictating || overflowDictating) && makeDictationNode(overflowDictating)}
                {bottomActionEl && actionNode && bottomBar.some((e) => e.id === COMPOSER_VOICE_CALL) ? createPortal(actionNode, bottomActionEl) : null}
              </>
            );
          })()}
          {showStop && <StopButton stopping={stopping} onStop={onStop!} />}
          {editor || (showStop && !typed) ? null : roundAction ? (
            // module action occupying the delivery slot
            <button
              type="button"
              data-testid="composer-action"
              {...action!.attributes}
              aria-label={action!.name}
              title={action!.label}
              onClick={action!.onClick}
              className={ROUND}
              style={{ animation: `pop-in 200ms ${EASE} both` }}
            >
              <Icon name={action!.icon} size={15} stroke={2.2} />
            </button>
          ) : blocked ? (
            // The button shows the reason even when there is no action to take.
            <button
              key={nudge}
              type="button"
              data-testid="composer-blocked"
              onClick={blocked.onClick}
              disabled={!blocked.onClick}
              className="touch-hit flex h-7 max-w-[60%] shrink-0 items-center gap-1 rounded-full bg-ink px-3 text-[12px] font-medium whitespace-nowrap text-surface transition-[opacity,transform] duration-150 enabled:hover:opacity-90 enabled:active:scale-[0.96] disabled:opacity-40"
              style={{ animation: nudge ? `nudge-x 420ms ease-out both` : `pop-in 200ms ${EASE} both` }}
            >
              <span className="truncate">{blocked.label}</span>
              <Icon name="chevronRight" size={11} stroke={2.4} className="shrink-0" />
            </button>
          ) : (
            <button
              type="button"
              data-testid="composer-send"
              aria-label={queues ? t("chat-composer.queue") : deliveryMode === "immediate" ? t("chat-composer.send_immediately") : t("chat-composer.send")}
              title={queues ? t("chat-composer.queue_hint") : deliveryMode === "immediate" ? t("chat-composer.send_immediately_hint") : t("chat-composer.send_hint")}
              disabled={!canSend}
              onClick={() => void submit()}
              className={ROUND}
            >
              <Icon name="up" size={16} stroke={2.4} />
            </button>
          )}
        </div>
      </div>
      {expanded && (
        <Suspense fallback={null}>
          <ComposerOverlay
            draftKey={draftKey}
            editLabel={editor?.label}
            value={doc}
            placeholder={placeholder}
            footer={footer ?? expandedFooter}
            selection={input.current?.selection() ?? [draft.length, draft.length]}
            onChange={(v) => {
              changeDocument(v);
              setDismissed(false);
            }}
            onCollapse={(sel) => {
              collapsedSel.current = sel;
              setExpanded(false);
            }}
            onFocusChange={(next) => {
              setFocused(next);
              onFocusChange?.(next);
            }}
            canSend={Boolean(canSend) && !blocked}
            blocked={Boolean(blocked) && !disabled}
            onSend={(sel, repeat) => {
              collapsedSel.current = sel;
              setExpanded(false);
              if (blocked) nudgeBlocked(repeat);
              else void submit();
            }}
          />
        </Suspense>
      )}
      {confirmState && (
        <Suspense fallback={null}>
          <ComposerOverlay confirm={{ ...confirmState, onConfirm: () => confirmCommand(confirmState) }} onClose={closeConfirmation} />
        </Suspense>
      )}
      {canMention && (
        <div aria-live="polite" aria-atomic="true" className="sr-only" data-mention-live>
          {mentionAnnouncement}
        </div>
      )}
      </div>
    </>
  );
}

// The toolbar uses bare tools and a solid primary action (#5324).
import { COMPOSER_ROUND_CLASS, COMPOSER_SAVED_PROMPT_CHIP_CLASS } from "../../chat/ChatControlAtoms";
const TOOL = "touch-hit flex size-composer-tool shrink-0 items-center justify-center rounded-full border border-transparent transition-colors duration-150 hover:border-line-strong hover:bg-hover aria-expanded:border-line-strong aria-expanded:bg-hover";
const ROUND = COMPOSER_ROUND_CLASS;

/** A quiet interrupt control that keeps Send visually primary. */
export function StopButton({ stopping, onStop }: { stopping?: boolean; onStop: () => void }) {
  const label = stopping ? t("chat-composer.stopping") : t("chat-composer.interrupt");
  return (
    <button
      type="button"
      data-testid="composer-stop"
      aria-label={label}
      title={stopping ? label : t("chat-composer.interrupt_hint")}
      onClick={onStop}
      disabled={stopping}
      className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-full bg-hover text-red transition-colors hover:bg-hover-2"
    >
      {stopping ? <Spinner /> : <Icon name="stop" size={20} />}
    </button>
  );
}

/** Overflow dictation button rendered inside the `+` panel when `module/voice/dictation` is set to `more`. */
function OverflowDictationButton({ onStart }: { onStart: () => void }) {
  useDictationConfig();
  if (!dictationAvailable()) return null;
  return (
    // projected dictation action in the attachment menu
    <button
      type="button"
      data-ui-placement="module/voice/dictation"
      aria-label={t("chat-composer.dictate")}
      title={t("chat-composer.dictate")}
      onMouseDown={(e) => e.preventDefault()}
      onClick={onStart}
      className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control px-2 text-xs text-ink-2 transition-colors hover:bg-hover hover:text-ink"
    >
      <Icon name="mic" size={14} stroke={2} className="shrink-0" />
      <span>{t("chat-composer.dictate")}</span>
    </button>
  );
}

/** Reports the blur a focused field misses when it is disabled (browsers send none). */
function DisabledBlur({ disabled, focused, onBlur }: { disabled: boolean; focused: boolean; onBlur: () => void }) {
  const blur = useRef(onBlur);
  blur.current = onBlur;
  useEffect(() => {
    if (disabled && focused) blur.current();
  }, [disabled, focused]);
  return null;
}
