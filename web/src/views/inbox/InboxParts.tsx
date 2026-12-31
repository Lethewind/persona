// Small pieces the inbox pages share: avatars (chat, mail, document, Moments) with their source mark, tags, counts,
// the AI twin's draft card, a document row's status menu, a chat list's hold on its newest message, and the few glyphs
// the shared icon set does not have.
import { useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from "react";
import { isDone, itemKey, useInbox, withToken, type DocChange, type DocRow, type DocStatus, type InboxItem } from "../../lib/inbox";
import { agentDraft, isLark, movingKey, useDroppedChanges, useUnsentReply } from "../../lib/inbox-more";
import { setDocStatus } from "../../lib/inbox-writes";
import { kindLabel } from "../../lib/inbox-list";
import { useSignedURL } from "../../lib/url-sign";
import { docChangeKey, docChangeLine, keptChanges, KIND_FILTERS, labelIsUrgent } from "../../lib/inbox-page";
import { connectorBrand } from "../../lib/connectors";
import { firstCharacter } from "../../lib/first-character";
import { larkAvatarSrc } from "../../lib/lark-summary";
import { useItemManager, useShownManager, withManager } from "../../lib/manager-choice";
import { managerOf, useRoster } from "../../lib/managers";
import { t } from "../../i18n";
import { Button, cx, Menu, Spinner, useMenu } from "../../ui/atoms";
import { AssistantAvatar } from "../../ui/AssistantAvatar";
import { BrandMark } from "../../ui/BrandMark";
import { Icon, type IconName } from "../../ui/icons";
import { useClamped } from "../../ui/use-clamped";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { useItemReadOnly } from "./item-write-gate";
import { INBOX_DETAIL_STATUS, projectInboxDetailToolbar } from "./inbox-detail-toolbar-placements";
import larkMark from "./lark.svg";

// ── the inbox's own glyph names, each an icon of the library (ui/icon-library) ──

const GLYPHS = {
  sheet: "sheet",
  base: "layout-grid",
  doc: "file-text",
  moments: "aperture",
  hand: "hand",
  question: "message-circle-question",
  undo: "undo-2",
  reply: "reply",
} as const satisfies Record<string, IconName>;
export type GlyphName = keyof typeof GLYPHS;

/** `stroke` is kept so callers type-check; the library sets the stroke from the size. */
export function Glyph({ name, size = 15, className, style }: { name: GlyphName; size?: number; stroke?: number; className?: string; style?: CSSProperties }) {
  return <Icon name={GLYPHS[name]} size={size} className={className} style={style} />;
}

/** ✦ before an AI line (the summary, the AI twin's note); `ai`: in the AI's own color, as a list row's summary marks
 *  its line as the AI's and not as anything said in the chat (R1, 2026-12). */
export function Spark({ size = 11, ai = false }: { size?: number; ai?: boolean }) {
  return <Icon name="spark" size={size} className={cx("mr-1 inline-block shrink-0 align-[-1px]", ai ? "text-ai" : "text-accent")} />;
}

// Feishu's own document colors: sheets green, Bases purple, docs blue. There is no purple token: a blue / red mix
// of the theme's own colors stands in.
const PURPLE = "color-mix(in srgb, var(--accent) 55%, var(--red))";
const tint = (c: string, pct = 16) => `color-mix(in srgb, ${c} ${pct}%, transparent)`;

function docTone(type?: string): CSSProperties {
  const c = type === "sheet" ? "var(--green)" : type === "base" ? PURPLE : "var(--accent)";
  return { color: c, background: tint(c) };
}

// Chat avatars without a picture: never red or orange, so nothing looks like "Needs you".
const MONO: CSSProperties[] = [
  { color: "var(--accent-ink)", background: "var(--accent-tint)" },
  { color: "var(--green)", background: "var(--green-tint)" },
  { color: PURPLE, background: tint(PURPLE) },
  { color: "var(--ink-2)", background: "var(--field)" },
];

/** A tile's corners (a document's, a Moments post's; not an avatar's, which is round): 10px at the 36–44px of a detail
 *  or a card, 7px at a list row's 28px (R1, 2026-12). */
const squareRadius = (size: number) => (size <= 28 ? "rounded-[7px]" : "rounded-[10px]");

function hash(s: string) {
  let h = 0;
  for (const ch of s) h = (h * 31 + (ch.codePointAt(0) ?? 0)) | 0;
  return Math.abs(h);
}

type MonogramProps = { name: string; size?: number; neutral?: boolean; src?: string; avatarURL?: string; manager?: string };

function avatarPixels(size: number): number {
  return Math.ceil(size * (globalThis.devicePixelRatio || 1));
}

/** `manager`: whose item the picture is of (a list row's; inside an item's view, ItemManager tells), so its URL names
 *  that manager (docs/assistant/managers.md "Clients"). Round, a person's and a group's alike (the owner, 2026-12-03: a
 *  group's square picture read as a tile, not a face). */
export function Monogram({ name, size = 40, neutral, src, avatarURL, manager }: MonogramProps) {
  const owner = useItemManager();
  // Feishu paths already name their account; the requested size belongs to the same query.
  const picture = avatarURL?.startsWith("/api/v1/avatars/")
    ? `${avatarURL}${avatarURL.includes("?") ? "&" : "?"}size=${avatarPixels(size)}`
    : src;
  const path = picture && withManager(picture, manager ?? owner);
  const signedSrc = useSignedURL(path ? withToken(path) : undefined);
  const [failed, setFailed] = useState<string>();
  const shape = "rounded-full";
  if (path && signedSrc && failed !== path) return <img src={signedSrc} alt="" width={size} height={size} onError={() => setFailed(path)} className={cx("shrink-0 object-cover shadow-hairline", shape)} style={{ width: size, height: size }} />;
  const first = firstCharacter(name) || "?";
  return (
    <span aria-hidden className={cx("flex shrink-0 items-center justify-center font-semibold", shape)} style={{ width: size, height: size, fontSize: Math.round(size * 0.4), ...(neutral ? MONO[3] : MONO[hash(name) % MONO.length]) }}>
      {first.toUpperCase()}
    </span>
  );
}

/** A gateway from before the shared avatars route has its own thumbnail sizes and account selector. */
export function LarkAvatar({ avatar, avatarURL, account, size = 40, ...rest }: Omit<MonogramProps, "src"> & { avatar?: string; account?: number }) {
  const src = avatar && !avatarURL?.startsWith("/api/v1/avatars/") ? larkAvatarSrc(avatar, account, avatarPixels(size)) : undefined;
  return <Monogram {...rest} size={size} avatarURL={avatarURL} src={src} />;
}

/** The avatar of a row (28px in the list, 36px over an item): chat / sender, or a tinted square for a document or a
 * Moments post; a small mark of where it came from in the corner (Feishu's own, mail a neutral gray). */
/** The assistant's own row wears the assistant's avatar (the one at the sidebar's head), with no source badge. */
function AssistantItemAvatar({ it, size }: { it: InboxItem; size: number }) {
  const roster = useRoster();
  const shown = useShownManager();
  const id = it.manager ?? shown ?? "";
  const m = managerOf(roster, id);
  return (
    <span className="shrink-0" style={{ opacity: isDone(it) ? 0.6 : 1 }}>
      <AssistantAvatar id={m?.id ?? id} name={m?.name ?? it.account_name} isDefault={(m?.id ?? id) === roster?.default} size={size} />
    </span>
  );
}

export function ItemAvatar({ it, size = 40 }: { it: InboxItem; size?: number }) {
  if (it.source === "assistant") return <AssistantItemAvatar it={it} size={size} />;
  const icon = Math.round(size * 0.45);
  let face: ReactNode;
  if (it.doc) {
    face = (
      <span className={cx("flex shrink-0 items-center justify-center", squareRadius(size))} style={{ width: size, height: size, ...docTone(it.doc.type) }}>
        <Glyph name={it.doc.type === "sheet" ? "sheet" : it.doc.type === "base" ? "base" : "doc"} size={icon} stroke={2} />
      </span>
    );
  } else if (it.moment) {
    face = (
      <span className={cx("flex shrink-0 items-center justify-center bg-orange-tint text-orange", squareRadius(size))} style={{ width: size, height: size }}>
        <Glyph name="moments" size={icon} stroke={2} />
      </span>
    );
  } else if (isLark(it)) {
    face = <LarkAvatar name={it.title} size={size} avatarURL={it.avatar_url} avatar={it.avatar} account={it.lark?.ol_account ?? it.lark?.account_id} manager={it.manager} />;
  } else {
    // A connector's thread picture (the other person, a group's own) from the hub's avatars route, asked at the pixels
    // drawn (the route rounds up to the sizes it draws; the browser keeps it, `immutable`); the initial without one or
    // when it cannot be loaded. Inline: the row is on the first screen.
    face = <Monogram name={it.sender || it.title} size={size} neutral avatarURL={it.connector?.avatar_url} manager={it.manager} />;
  }
  // 14px at the detail's 36px and up; a list row's 28px avatar takes 12px, so the mark doesn't cover half of the face
  const badge = Math.max(size <= 28 ? 12 : 14, Math.round(size * 0.42));
  // A connector's own mark on white in the corner; one without a mark a neutral gray, like mail.
  if (it.connector) {
    const brand = connectorBrand(it.source);
    return (
      <span className="relative shrink-0" style={{ width: size, height: size, opacity: isDone(it) ? 0.6 : 1 }}>
        {face}
        <span
          className={cx("absolute flex items-center justify-center rounded-full shadow-[0_0_0_2px_var(--surface)]", brand ? "bg-surface" : "bg-ink-3 text-surface")}
          style={{ width: badge, height: badge, right: -3, bottom: -3 }}
          title={it.account_name || it.source}
        >
          {brand ? <BrandMark brand={brand} size={badge} fit="badge" /> : <Icon name="link" size={Math.round(badge * 0.62)} stroke={2.4} />}
        </span>
      </span>
    );
  }
  return (
    <span className="relative shrink-0" style={{ width: size, height: size, opacity: isDone(it) ? 0.6 : 1 }}>
      {face}
      <span
        className={cx("absolute flex items-center justify-center rounded-full shadow-[0_0_0_2px_var(--surface)]", isLark(it) ? "bg-surface" : "bg-ink-3 text-surface")}
        style={{ width: badge, height: badge, right: -3, bottom: -3 }}
        title={isLark(it) ? t("inbox-inboxparts.source_lark") : t("inbox-inboxparts.source_mail")}
      >
        {isLark(it) ? <img src={larkMark} alt="" className="size-[68%]" /> : <Icon name="mail" size={Math.round(badge * 0.62)} stroke={2.4} />}
      </span>
    </span>
  );
}

// A row's kind as a small mark (R1, 2026-12): @ for a mention in the attention color, a person for a direct chat, chat
// bubbles for a group, then mail, a bot, a document's comment, a Moments post.
const KIND_MARK: Record<string, IconName | "moments"> = { mention: "at", dm: "person", group: "chat", bot: "robot", mail: "mail", doc: "file", moment: "moments" };

/** The kind's mark at the start of a list row's last line, its word (the tag the row had before) said to screen readers
 *  and on hover. A connector's own label is not a kind: the row writes it out, and the mark says the kind under it. */
export function KindMark({ it }: { it: InboxItem }) {
  const urgent = labelIsUrgent(it);
  const mark = urgent ? "at" : KIND_MARK[it.kind];
  const word = (!it.connector && kindLabel(it)) || KIND_FILTERS.find((k) => k.key === it.kind)?.label;
  if (!mark || !word) return null;
  return (
    <span role="img" aria-label={word} title={word} data-kind-mark={it.kind} className={cx("inline-flex shrink-0", urgent ? "text-attention" : "text-ink-3")}>
      {mark === "moments" ? <Glyph name="moments" size={11} stroke={2.2} /> : <Icon name={mark} size={11} stroke={2.2} />}
    </span>
  );
}

export function Tag({ children, urgent }: { children: ReactNode; urgent?: boolean }) {
  return (
    <span className={cx("inline-flex h-[18px] shrink-0 items-center rounded-chip px-1.5 text-[10.5px] font-medium whitespace-nowrap", urgent ? "bg-field text-attention" : "bg-field text-ink-2")}>
      {children}
    </span>
  );
}

/** A message's action bar, over its top right corner: on hover with a mouse; with no hover, a ⋯ there that folds the
 *  buttons out and back. */
export function MessageBar({ className, children }: { className: string; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={cx("absolute z-10 hidden items-center gap-0.5 rounded-[6px] border border-line bg-surface/95 px-1 py-0.5 shadow-hairline backdrop-blur-sm group-hover/msg:flex [@media(hover:none)]:flex", !open && "[@media(hover:none)]:px-0", className)}>
      <div className={cx("contents", !open && "[@media(hover:none)]:hidden")} onClick={() => setOpen(false)}>{children}</div>
      {/* toggles the touch message hover bar */}
      <button type="button" aria-label={t("chat-messageactions.more")} title={t("chat-messageactions.more")} aria-expanded={open} onClick={() => setOpen(!open)} className="touch-hit hidden size-5 items-center justify-center rounded text-ink-3 [@media(hover:none)]:flex">
        <Icon name="more" size={12} />
      </button>
    </div>
  );
}

/** A chat's list at its newest message keeps it in view when the list's box gets shorter (the keyboard, a longer draft)
 *  or its messages grow by themselves (a picture loading). `follows()` is asked at each resize whether to; `mounted`
 *  starts watching once the list is drawn. */
export function useFollowEnd(scroller: RefObject<HTMLElement | null>, follows: () => boolean, mounted = true) {
  const latest = useRef(follows);
  latest.current = follows;
  useEffect(() => {
    const el = scroller.current;
    const content = el?.firstElementChild;
    if (!el || !content || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (latest.current()) el.scrollTop = el.scrollHeight;
    });
    ro.observe(el);
    ro.observe(content);
    return () => ro.disconnect();
  }, [scroller, mounted]);
}

/** A filter or choice that turns on and off: the Inbox's folders, the "Messages" page's Feishu accounts.
 *  One line: a source's name is the connector's own and may be long, so it truncates inside the column rather than
 *  widening the list's scroller (#3262). */
export function Chip({ on, onClick, children, title }: { on: boolean; onClick: () => void; children: ReactNode; title?: string }) {
  return (
    // generic toggle chip primitive used inside projected filter bars
    <button
      type="button"
      title={title}
      aria-pressed={on}
      onClick={onClick}
      className={cx("inline-flex min-h-7 min-w-0 max-w-full items-center overflow-hidden text-ellipsis rounded-control px-2.5 py-1 text-label whitespace-nowrap transition-colors duration-150", on ? "bg-ink font-medium text-surface" : "bg-surface text-ink-2 shadow-btn hover:bg-hover hover:text-ink")}
    >
      {children}
    </button>
  );
}

export function Count({ n }: { n: number }) {
  return (
    <span className="inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-full px-1.5 text-[10.5px] font-semibold tabular-nums bg-field text-ink-2">
      {n > 99 ? "99+" : n}
    </span>
  );
}

/**
 * The AI twin's reply under a row, as "Send" sends it: the edit the draft dialog kept (closed without Cancel, or a
 * Rewrite) in place of the AI's text, and only the proposed changes left ticked there, marked "Edited" when either
 * differs from the AI's. "Edit" opens it in the draft dialog. `onSend` gets the text and changes shown.
 */
export function DraftCard({ it, onEdit, onSend }: { it: InboxItem; onEdit: () => void; onSend: (text: string, changes: DocChange[]) => void }) {
  const readOnly = useItemReadOnly(it);
  const draft = agentDraft(it);
  const key = itemKey(it);
  const sending = useInbox((s) => s.sending.includes(key));
  const kept = useUnsentReply(key);
  const dropped = useDroppedChanges(key);
  // the four lines may cut it: "Show all" shows the rest in place, so it is read before "Send" (#4742)
  // A folded draft needs its full body seen before one-tap Send. Both states are keyed by the draft identity and
  // text, so a new draft or a regenerated body starts folded and unseen on its first render.
  const text = kept ?? draft ?? "";
  const draftBodyKey = `${key}\0${text}`;
  const [seenBodyKey, setSeenBodyKey] = useState<string | null>(null);
  const [expandedBodyKey, setOpen] = useState<string | null>(null);
  const open = expandedBodyKey === draftBodyKey;
  const fullBodySeen = seenBodyKey === draftBodyKey;
  const { ref: textRef, cut: long } = useClamped<HTMLParagraphElement>(open, "y", text);
  if (!draft) return null;
  const changes = keptChanges(it, dropped);
  // as sent: a failed send keeps the text trimmed, and the AI's own draft with a trailing newline is not an edit
  const edited = (kept !== undefined && kept.trim() !== draft.trim()) || dropped.length > 0;
  const needsFullDraftReview = long && !fullBodySeen;
  return (
    <div className="rounded-[10px] bg-inset p-3 shadow-hairline">
      <p className="flex items-center text-submeta font-medium text-accent-ink">
        <Spark />
        {t("inbox-inboxparts.draft_title")}
        {edited && <span data-draft-edited className="ml-1.5 font-normal whitespace-nowrap text-ink-3">{t("inbox-inboxparts.draft_edited")}</span>}
      </p>
      <p ref={textRef} className={cx("mt-1.5 text-tree-row leading-relaxed whitespace-pre-wrap text-ink", !open && "line-clamp-4")} data-draft-text>{text}</p>
      {long && (
        // expands or collapses the draft reply preview
        <button
          type="button"
          onClick={(e) => {
            e.preventDefault();
            e.stopPropagation();
            setOpen(open ? null : draftBodyKey);
            if (!open) setSeenBodyKey(draftBodyKey);
          }}
          aria-expanded={open}
          className="-ml-1 mt-0.5 rounded-[6px] px-1 text-label font-medium whitespace-nowrap text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
        >
          {open ? t("inbox-inboxparts.draft_collapse") : t("inbox-inboxparts.draft_expand")}
        </button>
      )}
      {changes.map((c) => (
        <p key={docChangeKey(c)} className="mt-1 flex items-center gap-1.5 truncate text-submeta text-ink-2">
          <Icon name="chevronRight" size={11} stroke={2.4} className="shrink-0 text-ink-3" />
          <span className="truncate">{docChangeLine(c, it.doc)}</span>
        </p>
      ))}
      {needsFullDraftReview && (
        <p data-draft-read-before-send="" className="mt-1.5 text-right text-submeta text-ink-3">{t("inbox-inboxparts.draft_read_before_send")}</p>
      )}
      <div className="mt-2.5 flex justify-end gap-2" data-ui-protected="true">
        {/* opens the draft reply editor before sending */}
        <Button tone="secondary" onClick={onEdit}>{t("inbox-inboxparts.edit")}</Button>
        {!readOnly &&
          // host-protected draft reply send path (core/inbox.reply-delivery)
          <Button tone="accent" icon="send" busy={sending} disabled={needsFullDraftReview || (!text.trim() && !changes.length)} onClick={() => { if (!readOnly && !needsFullDraftReview) onSend(text.trim(), changes); }} title={needsFullDraftReview ? t("inbox-inboxparts.draft_read_before_send") : t("inbox-inboxparts.send_draft")}>{t("inbox-inboxparts.send")}</Button>}
      </div>
    </div>
  );
}

export function AgentWorking({ it }: { it: InboxItem }) {
  const queued = it.agent?.state === "queued";
  return (
    <p className="flex min-w-0 items-center gap-2 text-submeta text-ink-2">
      <Spinner size={11} />
      <span className="truncate">{queued ? t("inbox-inboxparts.agent_queued") : it.agent?.task ? t("inbox-inboxparts.agent_working_task", { task: it.agent.task }) : t("inbox-inboxparts.agent_working")}</span>
    </p>
  );
}

/** A document's option colors are its own (data, not theme): the dot takes the hue, the capsule a faint tint. */
function optionColor(status: DocStatus, value: string): string | undefined {
  const c = status.options.find((o) => o.name === value)?.color;
  return c && /^#[0-9a-f]{6}$/i.test(c) ? c : undefined;
}

/** A status column's value as a capsule; picking another value writes it into the document. */
export function StatusMenu({ it, row, status, showName }: { it: InboxItem; row: DocRow; status: DocStatus; showName?: boolean }) {
  const publicPlacements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  const detailPlacement = useMemo(
    () => projectInboxDetailToolbar(publicPlacements, phone ? "compact" : "regular"),
    [publicPlacements, phone],
  );
  const menu = useMenu();
  const moving = useInbox((s) => s.moving.includes(movingKey(it, row, status)));
  if (!detailPlacement.showDetailStatus) return null;
  const color = optionColor(status, status.value);
  const value = status.value || t("inbox-inboxparts.status_unset");
  return (
    <>
      {/* renders projected core/inbox.detail-status control */}
      <button
        type="button"
        data-ui-placement={INBOX_DETAIL_STATUS}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          menu.open(e);
        }}
        disabled={moving || isDone(it)}
        aria-label={t("inbox-inboxparts.status_change", { name: status.name, value })}
        className="inline-flex h-6 max-w-full shrink-0 items-center gap-1.5 rounded-full px-2 text-submeta font-medium whitespace-nowrap text-ink transition-[filter] enabled:hover:brightness-95 disabled:opacity-60 dark:enabled:hover:brightness-110"
        style={{ background: color ? tint(color, 30) : "var(--field)" }}
      >
        {moving ? <Spinner size={9} /> : <span className="size-1.5 shrink-0 rounded-full" style={{ background: color ? `color-mix(in srgb, ${color} 75%, var(--ink))` : "var(--ink-3)" }} />}
        <span className="truncate">{showName ? t("inbox-inboxparts.status_value", { name: status.name, value }) : value}</span>
        <Icon name="chevron" size={11} stroke={2.4} className="shrink-0 text-ink-3" />
      </button>
      {menu.anchor && (
        // status value choices for projected core/inbox.detail-status
        <Menu
          anchor={menu.anchor}
          onClose={menu.close}
          header={status.name}
          headerAsWritten
          width={180}
          items={status.options.map((o) => ({ key: o.name, label: o.name, checked: o.name === status.value, onSelect: () => void setDocStatus(it, row, status, o.name) }))}
        />
      )}
    </>
  );
}
