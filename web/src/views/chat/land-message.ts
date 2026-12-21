// Search hits, deep links and forwarded originals share the final seek after any paging or fold expansion.
import { t } from "../../i18n";
import { fetchFoldsForSearch, untilStill } from "../../lib/chat-search-history";
import { ApiError, fullItem, READ_TIMEOUT_MS } from "../../lib/api";
import { rangeInMessage, textOf, turnCommentReply } from "../../lib/comment-marks";
import type { TextAnchor } from "../../lib/comments";
import { plainMarkdown } from "../../lib/plain-markdown";
import type { BranchRef, Item } from "../../lib/types";
import { insideFold } from "../../lib/turns";
import { toast } from "../../ui/atoms";
import { revealItem } from "./search-reveal";
import { openFoldRange } from "./expanded";
import type { Transcript } from "./useTranscript";
import { loadFold } from "./useFoldSearch";

const LANDING_WAIT_MS = 5000;
const FIND_ROW_MS = 400;
const SETTLE_ROW_MS = 2000;
const nextFrame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

/** Guarded links keep the identity even after reloading or opening in another tab. */
export function readStarTarget(target: string) {
  const match = /^star:([a-f0-9]{32}):(line[0-9]+#[0-9]+)$/.exec(target);
  return match ? { fingerprint: match[1]!, item: match[2]! } : undefined;
}

interface LandingProof {
  selector: string;
  matches: (items: readonly Item[]) => boolean;
  unavailable: () => void;
}

export interface MessageView {
  scope: string;
  transcript: () => Transcript;
  lineFor: (id: string) => string | undefined;
  beginSeek: () => HTMLElement | null;
  endSeek?: () => void;
  land: (row: HTMLElement, scroller: HTMLElement) => void;
  /** Opens a read-only archived branch when an item was moved off the active branch (#18238). */
  openBranch?: (ref: BranchRef) => Promise<boolean>;
  openEarlierItem?: (item: Item, current: () => boolean) => Promise<boolean>;
  /** Routes hits located in detached Background activity to the drawer instead of falling back to a nearby timeline row. */
  openDetached?: (itemId: string, fold?: Item) => boolean;
}

async function seekItem(view: MessageView, itemId: string, current: () => boolean, quiet = false, proof?: LandingProof, fold?: Item) {
  if (!current()) return;
  const sourceMatches = () => !proof || proof.matches(view.transcript().items);
  if (!sourceMatches()) return proof?.unavailable();
  if (view.openDetached?.(itemId, fold)) {
    view.endSeek?.();
    return;
  }
  const sc = view.beginSeek();
  if (!sc) return;
  const finishReveal = revealItem(view.scope, itemId);
  const result = await untilStill<HTMLElement>({
    frame: nextFrame, now: () => performance.now(), cancelled: () => !current(), giveUpMs: SETTLE_ROW_MS,
    // Give opening rows a few frames before falling back to the line that owns the item.
    locate: (waited) => {
      if (!sourceMatches()) return null;
      const exact = sc.querySelector<HTMLElement>(`[data-items~="${CSS.escape(itemId)}"]${proof?.selector ?? ""}`);
      const lineId = exact || proof || waited <= FIND_ROW_MS ? undefined : view.lineFor(itemId);
      const el = exact ?? (lineId ? sc.querySelector(`[data-line="${CSS.escape(lineId)}"]`)?.firstElementChild : null);
      return el instanceof HTMLElement ? { y: el.getBoundingClientRect().top - sc.getBoundingClientRect().top + sc.scrollTop, value: el } : null;
    },
  });
  finishReveal();
  if (!current() || result === "cancelled") return;
  if (proof && (result === "missing" || !sourceMatches() || !result.value.matches(proof.selector))) {
    view.endSeek?.();
    return proof.unavailable();
  }
  if (result === "missing") {
    view.endSeek?.();
    if (!quiet) toast(t("chat-chatview.search_not_found"));
    return;
  }
  view.land(result.value, sc);
}

export async function landSearchHit(item: string, fold: Item | undefined, view: MessageView, current: () => boolean) {
  if (!current()) return;
  if (fold?.fold) {
    openFoldRange(view.scope, fold.seq, fold.fold.through_seq);
    try {
      await view.transcript().expandFold(fold);
      await nextFrame();
    } catch {
      if (current()) {
        view.endSeek?.();
        toast(t("chat-chatview.search_not_found"));
      }
      return;
    }
  }
  await seekItem(view, item, current, false, undefined, fold);
}

interface Landing {
  target: string;
  mid: string;
  sid: string;
  view: MessageView;
  fromLink: boolean;
  current: () => boolean;
  loadEarlier: (stop: () => boolean) => Promise<unknown>;
  missing?: () => void;
}

export function landCommentPassage(message: HTMLElement, scroller: HTMLElement, anchor: TextAnchor,
  land: (row: HTMLElement | Range, offset: number) => void, light: (message: HTMLElement) => void, flash: (range?: Range) => void) {
  const reply = anchor.turn ? turnCommentReply(message) : message;
  if (reply) message = reply;
  const viewport = scroller.getBoundingClientRect();
  const row = message.getBoundingClientRect();
  const offset = -scroller.clientHeight / 3;
  if (row.top >= viewport.bottom || row.bottom <= viewport.top) {
    scroller.scrollTop += row.top - viewport.top + offset;
  }
  const words = reply && (anchor.turn || message.dataset.items?.split(/\s+/).includes(anchor.item)) ? rangeInMessage(message, anchor) : null;
  if (words?.getClientRects().length) {
    land(words, offset);
    flash(words);
  } else {
    light(message);
    land(message, offset);
  }
}

const commentWords = (text: string) => text.replace(/\s+/g, "");

/** Old drafts may only have the displayed quote. Search the same bounded history as in-chat search and never pick
 * one of several replies that repeat the quote. Rendered replies also cover a translation the page still shows. */
async function findCommentReply(options: Landing, quote: string) {
  const wanted = commentWords(quote);
  if (!wanted) return;
  const hits = new Map<string, { id: string; fold?: Item }>();
  const scan = (items: readonly Item[], fold?: Item) => {
    for (const item of items) {
      if (item.role !== "assistant" || item.kind !== "text" || !item.text) continue;
      if (commentWords(item.text).includes(wanted) || commentWords(plainMarkdown(item.text)).includes(wanted)) {
        hits.set(item.id, { id: item.id, fold });
      }
    }
  };
  const { view, current } = options;
  const scroller = view.beginSeek();
  if (!scroller) return;
  for (const row of scroller.querySelectorAll<HTMLElement>("[data-answer][data-items]")) {
    if (row.dataset.items && commentWords(textOf(row)).includes(wanted)) hits.set(row.dataset.items, { id: row.dataset.items });
  }
  scan(view.transcript().items);
  if (!hits.size && view.transcript().hasMore) {
    await options.loadEarlier(() => {
      if (!current()) return true;
      scan(view.transcript().items);
      return hits.size > 0;
    });
    scan(view.transcript().items);
  }
  if (!hits.size && current()) {
    await fetchFoldsForSearch({
      folds: view.transcript().items,
      load: (fold) => loadFold(options.mid, options.sid, fold),
      onFold: (fold, items) => scan(items, fold),
      stopped: () => !current() || hits.size > 1,
    });
  }
  if (current() && hits.size === 1) return hits.values().next().value;
}

export async function landComment(options: Landing, anchor: TextAnchor | undefined, quote: string,
  land: (row: HTMLElement | Range, offset: number) => void, light: (message: HTMLElement) => void, flash: (range?: Range) => void) {
  // Cached history can render before the first read finishes, with loading already false. Resolve the draft against
  // the first read or replacement, within the same timeout as a transcript read.
  const until = performance.now() + READ_TIMEOUT_MS;
  while (options.current() && performance.now() < until) {
    const transcript = options.view.transcript();
    if (transcript.firstRead && !transcript.loading && !transcript.replacing) break;
    await nextFrame();
  }
  if (!options.current()) return;
  const resolved = anchor ? undefined : await findCommentReply(options, quote).catch(() => undefined);
  if (!options.current()) return;
  const target = anchor ?? (resolved ? { item: resolved.id, start: 0, end: 0, exact: quote } : undefined);
  if (!target) {
    options.view.endSeek?.();
    toast(t("chat-chatview.search_not_found"));
    return;
  }
  const view = { ...options.view, land: (message: HTMLElement, scroller: HTMLElement) => {
    landCommentPassage(message, scroller, target, land, light, (range) => {
      if (!anchor && typeof Highlight === "undefined") light(message);
      else flash(range);
    });
  } };
  if (resolved?.fold) return landSearchHit(target.item, resolved.fold, view, options.current);
  return landMessage({ ...options, target: target.item, view, missing: anchor ? () => {
    void landComment(options, undefined, quote, land, light, flash);
  } : undefined });
}

export async function landMessage({ target, mid, sid, view, fromLink, current, loadEarlier, missing }: Landing) {
  const { transcript, scope } = view;
  if (!current()) return;
  const saved = readStarTarget(target);
  const item = saved?.item ?? target;
  const proof: LandingProof | undefined = saved ? {
    selector: `[data-source-fingerprint="${saved.fingerprint}"]`,
    matches: (items) => items.some((entry) => entry.id === item && entry.source_fingerprint === saved.fingerprint),
    unavailable: () => toast(t("starred.source_unavailable")),
  } : undefined;
  const open = (quiet = false, fold?: Item) => requestAnimationFrame(() => void seekItem(view, item, current, quiet, proof, fold));
  const holds = () => transcript().items.some((i) => i.id === item);
  let verified: Item | undefined;
  if (saved) {
    // A page can still hold the old item after an equal-length rewrite. Check the raw line even for an item
    // already on screen, including when the user opened this link directly.
    try {
      verified = await fullItem(mid, sid, item);
      if (!current()) return;
      if (verified.id !== item || verified.source_fingerprint !== saved.fingerprint) {
        view.endSeek?.();
        return proof?.unavailable();
      }
    } catch (error) {
      if (current()) {
        view.endSeek?.();
        toast(t(error instanceof ApiError && error.status === 404 ? "starred.source_unavailable" : "starred.source_failed"));
      }
      return;
    }
  }
  if (holds()) return void open(!saved);
  if (transcript().hasMore) {
    // Older pages may already be loading to fill the viewport. Wait, then give the target a bounded search back.
    try {
      for (let page = 0, until = performance.now() + LANDING_WAIT_MS; page < 3 && current() && transcript().hasMore && !holds(); page++) {
        while ((transcript().loading || transcript().loadingEarlier) && performance.now() < until && current()) await nextFrame();
        if (current()) await loadEarlier(() => !current() || holds());
      }
      if (!current()) return;
      if (holds()) return void open();
    } catch {
      if (!current()) return;
    }
  }
  try {
    // A folded reply is not on screen. Open the fold (or archived historical branch) that holds the original.
    const whole = verified ?? await fullItem(mid, sid, item);
    if (!current()) return;
    if (await view.openEarlierItem?.(whole, current)) {
      if (current()) open();
      return;
    }
    if (!current()) return;
    if (whole.branch_ref && view.openBranch) {
      const opened = await view.openBranch(whole.branch_ref);
      if (!current()) return;
      if (opened) {
        toast(t("chat-rewind-edit.archived_jump_notice", { current: whole.branch_ref.version_index, total: whole.branch_ref.total }), "info");
        open();
        return;
      }
    }
    const fold = transcript().items.find((f) => insideFold(whole, f));
    if (!fold) {
      view.endSeek?.();
      if (fromLink) toast(t("chat-land-message.message_further_up"));
      return;
    }
    openFoldRange(scope, fold.seq, fold.fold!.through_seq);
    await transcript().expandFold(fold);
    open(false, fold);
  } catch (error) {
    if (!current()) return;
    const unavailable = error instanceof ApiError && error.status === 404;
    if (unavailable && !saved && missing) {
      if (fromLink) missing();
      return;
    }
    view.endSeek?.();
    if (!fromLink) return;
    if (saved) toast(t(unavailable ? "starred.source_unavailable" : "starred.source_failed"));
    else if (unavailable) toast(t("chat-chatview.search_not_found"));
  }
}
