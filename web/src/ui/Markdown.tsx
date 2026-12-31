import { cloneElement, isValidElement, lazy, memo, startTransition, Suspense, useContext, useEffect, useMemo, useRef, useState, type ReactElement } from "react";
import ReactMarkdown, { defaultUrlTransform, type Components, type UrlTransform } from "react-markdown";
import remarkGfm from "./remark-gfm-parse";
import remarkCjkFriendly from "remark-cjk-friendly/parseOnly";
import remarkMath from "remark-math";
import type { Pluggable, PluggableList } from "unified";
import { currentHubAddresses, linkRoute, openLink, type LinkRoute } from "../lib/links";
import { activatePendingLink, auxClickLink, clickLink, linkHref, parseConversationScheme, prefetchLink, resolveConversationMatch } from "../lib/link-more";
import type { LinkRoutingContext } from "../lib/link-routing-engine";
import { canShowLinkRoutingPicker } from "../lib/link-routing-picker-state";
import { useResolvedLink } from "../lib/use-link";
import { isMachineRef, isWindowsDrivePath, resolveRef, windowsFilePath } from "../lib/machine-refs";
import { linkLine } from "../lib/file-links";
import { sameManager, useLinkManager } from "../lib/manager-choice";
import { useReadOnlyFile } from "../lib/panel";
import { larkOn, useStore, type State } from "../lib/store";
import { conversationTitle } from "../lib/conversations";
import { sessionTitle } from "../lib/format";
import type { Session } from "../lib/types";
import { useReviewSourceContext } from "./review-source-context";
import { copyText, toast } from "./atoms";
import { tableHtml, tableToTsv } from "./tableCopy";
import { pinTableScrollbar, SCROLL_BOXES } from "./table-scrollbar";
import "./table-head.css";
import "./table-tools.css";
import { writeRichClipboard } from "./richClipboard";
import { t } from "../i18n";
import { Icon, type IconName } from "./icons";
import { lazyPage } from "../lib/lazy-page";
import { openRestCatalogGate } from "../lib/first-screen-gate";
import { lazyOverlay } from "../views/LazyOverlay";
import { ExternalImage } from "./ExternalImage";
import { outwardPlace } from "./outward-place";
import { ComposerDraftPreview, ReplyPicturesContext } from "./reply-pictures-context";
import { LocalImageRun, ReplyImagesRun, useReplyImages } from "./reply-images-lazy";
import { AssistantCard, CARD_LANGUAGES, CardItem } from "./AssistantCard";
import { assistantBlocks, cardTooLarge, type AssistantBlock } from "../lib/assistant-card-text";
import { MachinePathLink, openPathRef, pathHref, prefixGlyph, textPaths, useFileLabel, writtenText } from "./PathLinks";
import { bareSessionLabel, conversationPrefix, sessionTarget, type SessionTarget } from "./session-links";
import { hasMath } from "./markdown-syntax";
import { loadSerifFontFaces } from "./font-faces";
import { usePathLinks } from "../lib/path-presence";
import { StreamChunk } from "./stream/Chunk";
import type { ChunkPathLinks } from "./stream/chunk-path-links";
import { longMarkdownBlocks, type LongMarkdownBlock } from "./stream/chunks";
import { codeHighlight, hasLanguageFence, HighlightWanted, useAskHighlight, useBlockHighlight, useHighlight } from "./stream/highlight";
import { useKatexStyle, useMath } from "./stream/math";
import { useReplyMotion } from "./stream/reply-motion";
import { createStreamingMarkdownCache, prepareChunkMarkdown } from "./stream/prefix-cache";
import { remarkSoftBreaks } from "./reply-breaks";
import { useThrottledText } from "./stream/throttled-text";
import { whenIdle } from "./stream/idle";
import { createWordFadeState, rememberShown, remainingMs, shownBefore, type WordFadeState } from "./stream/wordFade";
import { getCompiledMarkdown, getPreparedMarkdown, markdownCache, markdownKey, rememberCompiledMarkdown, rememberPreparedMarkdown } from "./markdown-cache";
import { MarkdownFileLinks, MarkdownOverride, MarkdownPartStart } from "./markdown-context";
import { MarkdownText } from "./markdown-text";
import "./markdown-links.css";
import "./stream/stream.css";
import { ReplyQuote, rehypeLinkedCode } from "./ReplyBlocks";
import { ReplyStreaming } from "./reply-streaming";
import { rehypeAgentEmbeds, rehypePathLinks, rehypeTableBreaks } from "./markdown-rehype";
import { applyOverrideRehype, compileMarkdownSync, markdownPrepKey, prepareMarkdown, type MarkdownCompileRequest } from "./markdown-compile";
import type { RenderRoot } from "./markdown-ir";
import { renderMarkdown } from "./markdown-render";
import { compileInWorker, markdownWorkerSupported } from "./markdown-worker";
import { useBlockShare } from "./block-share";
import { CodeTerminal, isShellLanguage } from "./code-terminal";
import { SLOP } from "../lib/drawer";

export { trimURL, splitCode, normalizeMath, linkify, hasMath } from "./markdown-syntax";
export { rehypeTableBreaks } from "./markdown-rehype";
export const LONG_REPLY_BLOCK_VIRTUALIZE_CHARS = 64 * 1024;
// The oversized-reply block virtualizer (and @tanstack/react-virtual) loads on demand, only for a finished reply past
// LONG_REPLY_BLOCK_VIRTUALIZE_CHARS.
const VirtualReplyMarkdown = lazy(() => import("./VirtualReplyMarkdown"));

// App links to a page of Persona's survive (persona://open<path>, persona://session|task|kb…: they open that page,
// docs/protocol/deep-links.md), and Windows drive paths (`C:\…` / `C:/…`) are preserved for local machine files;
// everything else as react-markdown decides (javascript:, file:, data: and other apps' schemes are dropped).
export function markdownUrl(url: string): string {
  if (isWindowsDrivePath(url)) return url;
  if (parseConversationScheme(url)) return url;
  const kind = linkRoute(url).kind;
  return kind === "session" || kind === "app" ? url : defaultUrlTransform(url);
}

function machineMarkdownUrl(url: string, key: string): string {
  if (windowsFilePath(url)) return url;
  // Only authored links may open a POSIX file on the session computer. Keep the
  // path encoded until resolveRef splits off line numbers and decodes it once.
  const local = key === "href" && /^file:\/\/(?:localhost)?(\/(?!\/)[^?#]+)(.*)$/i.exec(url);
  if (local) {
    try {
      const path = decodeURIComponent(local[1]);
      if (!isMachineRef(path) || /[\\\x00-\x1f\x7f]/.test(path) || /%2f/i.test(local[1])) return "";
      return local[1] + local[2];
    } catch {
      return "";
    }
  }
  return markdownUrl(url);
}

// Share preview links are strictly http/https only (no persona://, mailto:, javascript:, data:, file:, or relative paths).
export function sharePreviewUrl(url: string): string {
  const trimmed = url.trim();
  if (!trimmed) return "";
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") return parsed.href;
  } catch {
    return "";
  }
  return "";
}

const ENTITY_GLYPHS: Partial<Record<LinkRoute["kind"], IconName>> = {
  task: "todo",
  agent: "agent",
  conversation: "chat",
  doc: "file",
};

// A web link opens where it belongs (lib/links.ts): Feishu documents in the side panel (read as the chat's manager),
// conversations in place, pages in a new tab. ⌘ / Ctrl / middle click is always the browser's new tab.
// `line`: a path a message names at a line (src/a.ts:12, PathLinks.tsx, or `#L12` in a Markdown link) opens there.
function Link({ href, children, mid, sid, cwd, line, title: hover, detected, readOnly, draft }: { href?: string; children?: React.ReactNode; mid?: string; sid?: string; cwd?: string; line?: number; title?: string; detected?: boolean; readOnly?: boolean; draft?: boolean }) {
  const viewer = useContext(MarkdownFileLinks);
  const sourceCtx = useReviewSourceContext();
  const openFile = draft ? null : viewer;
  const manager = useLinkManager();
  if (!mid && openFile && href && isMachineRef(href)) {
    // Machine paths have no browser destination. Keep the link focusable and activate it in the viewer.
    return (
      <a
        role="link"
        tabIndex={0}
        className="cursor-pointer"
        onClick={(e) => {
          if (!e.defaultPrevented && e.button === 0) openFile(href);
        }}
        onKeyDown={(e) => {
          if (e.key !== "Enter" || e.defaultPrevented || e.nativeEvent.isComposing) return;
          e.preventDefault();
          e.currentTarget.click();
        }}
      >
        {children}
      </a>
    );
  }
  const activeAssistantSid = sourceCtx.assistant ? sourceCtx.sid : undefined;
  const convRef = href ? parseConversationScheme(href) : null;
  const route = href ? (convRef ? { kind: "conversation", ...convRef } as const : linkRoute(href)) : undefined;
  // a conversation, an Agent, or one message of either (?at=): never a file on the chat's computer
  const sessionLink = !detected ? sessionTarget(route) : undefined;
  const path = mid && href && !sessionLink && (!draft || route?.kind === "none") ? resolveRef(cwd ?? "", href) : "";
  if (draft && !path && (!route || route.kind === "none" || route.kind === "system")) return <span>{children}</span>;
  const targetLine = line ?? (path && href ? linkLine(href) : undefined);
  if (path && mid && !readOnly && MD_LINK_PATH.test(path)) {
    return <MarkdownReviewLink mid={mid} cwd={cwd} path={path} address={href!} targetLine={targetLine} hover={hover} detected={detected} sourceSession={activeAssistantSid}>{children}</MarkdownReviewLink>;
  }
  if (mid && href && path) {
    return <MachinePathLink mid={mid} cwd={cwd} path={href} line={targetLine} sid={activeAssistantSid} title={hover} detected={detected} readOnly={readOnly}>{children}</MachinePathLink>;
  }
  // A draft shows exactly the written label, without cached titles or document prefetch.
  const glyph = draft ? undefined : route && ENTITY_GLYPHS[route.kind];
  const label = !draft && typeof children === "string" ? children.trim() : undefined;
  const routingContext: LinkRoutingContext | undefined = mid
    ? { sourceMachineId: mid, sessionId: sid, manager, surface: "message" }
    : undefined;
  const link = { href, hover, glyph, manager, children, draft, routingContext };
  if (route?.kind === "task" && route.id.startsWith("todo_") && label &&
      (label === route.id || label === href || label === `/todos/${route.id}`)) {
    return <CachedTodoLink {...link} id={route.id} manager={route.manager ?? manager} />;
  }
  if (sessionLink && href && label && bareSessionLabel(label, href, sessionLink)) {
    return <CachedSessionLink {...link} route={sessionLink} />;
  }
  return <InlineLink {...link} />;
}

type InlineLinkProps = {
  draft?: boolean;
  href?: string;
  hover?: string;
  glyph?: IconName;
  manager?: string;
  children?: React.ReactNode;
  routingContext?: LinkRoutingContext;
};

const todoByIdCache = new WeakMap<State["todos"], Map<string, State["todos"][number][]>>();
function todosById(todos: State["todos"]): Map<string, State["todos"][number][]> {
  let map = todoByIdCache.get(todos);
  if (!map) {
    map = new Map();
    for (const todo of todos) {
      const bucket = map.get(todo.id);
      if (bucket) bucket.push(todo);
      else map.set(todo.id, [todo]);
    }
    todoByIdCache.set(todos, map);
  }
  return map;
}

const machineNameCache = new WeakMap<State["machines"], Map<string, string>>();
function machineNameById(machines: State["machines"], mid: string): string {
  let map = machineNameCache.get(machines);
  if (!map) {
    map = new Map();
    for (const m of machines) {
      if (!map.has(m.id)) map.set(m.id, m.name);
    }
    machineNameCache.set(machines, map);
  }
  return map.get(mid) || mid;
}

const sessionBySidCache = new WeakMap<Session[], Map<string, Session>>();
function sessionBySid(rows: Session[], sid: string): Session | undefined {
  let map = sessionBySidCache.get(rows);
  if (!map) {
    map = new Map();
    for (const row of rows) {
      if (!map.has(row.session_id)) map.set(row.session_id, row);
    }
    sessionBySidCache.set(rows, map);
  }
  return map.get(sid);
}

const summaryByMidSidCache = new WeakMap<Session[], Map<string, Session>>();
function summaryByMidSid(rows: Session[], mid: string, sid: string): Session | undefined {
  let map = summaryByMidSidCache.get(rows);
  if (!map) {
    map = new Map();
    for (const row of rows) {
      const key = `${row.machine_id}\u001f${row.session_id}`;
      if (!map.has(key)) map.set(key, row);
    }
    summaryByMidSidCache.set(rows, map);
  }
  return map.get(`${mid}\u001f${sid}`);
}

type ConvEntry = { row: Session; owner: string | undefined; sourceMid?: string };
type ConvIndex = {
  sessions: State["sessions"];
  assistant: State["assistant"];
  sessionSummaries: State["sessionSummaries"];
  exactBySid: Map<string, ConvEntry[]>;
  prefix8: Map<string, ConvEntry[]>;
};
let lastConvIndex: ConvIndex | null = null;

function pushConvEntry(map: Map<string, ConvEntry[]>, key: string, entry: ConvEntry): void {
  const bucket = map.get(key);
  if (bucket) bucket.push(entry);
  else map.set(key, [entry]);
}

function conversationIndex(sessions: State["sessions"], assistant: State["assistant"], sessionSummaries: State["sessionSummaries"]): ConvIndex {
  if (lastConvIndex && lastConvIndex.sessions === sessions && lastConvIndex.assistant === assistant && lastConvIndex.sessionSummaries === sessionSummaries) {
    return lastConvIndex;
  }
  const exactBySid = new Map<string, ConvEntry[]>();
  const prefix8 = new Map<string, ConvEntry[]>();
  const add = (row: Session, fromProfile: boolean, sourceMid?: string) => {
    if (row.deleted || (!fromProfile && !row.assistant)) return;
    const entry: ConvEntry = { row, owner: row.manager ?? (fromProfile ? assistant?.manager : undefined), sourceMid };
    pushConvEntry(exactBySid, row.session_id, entry);
    if (row.session_id.length >= 8) pushConvEntry(prefix8, row.session_id.slice(0, 8), entry);
  };
  for (const [m, rows] of Object.entries(sessions)) {
    for (const row of rows) add(row, false, m);
  }
  if (assistant?.conversations) {
    for (const row of assistant.conversations) add(row, true);
  }
  for (const row of sessionSummaries) add(row, false);
  lastConvIndex = { sessions, assistant, sessionSummaries, exactBySid, prefix8 };
  return lastConvIndex;
}

// A bare to-do label can follow a cached row even after the surrounding Markdown tree has been kept. Without a title in
// the cache it says what it opens, never the id (#36373).
function CachedTodoLink({ id, manager, ...link }: InlineLinkProps & { id: string }) {
  const title = useStore((s) => {
    const matches = todosById(s.todos).get(id);
    if (!matches) return undefined;
    const row = manager ? matches.find((todo) => sameManager(todo.manager, manager)) : matches[0];
    return row?.title?.trim();
  });
  return <InlineLink {...link} manager={manager} hover={id}>{title || t("ui-markdown.link_todo")}</InlineLink>;
}

function sessionsOn(sessions: State["sessions"], mid: string): Session[] {
  return Object.hasOwn(sessions, mid) ? sessions[mid] : [];
}

function resolveConvBucket(entries: readonly ConvEntry[] | undefined, sid: string, mid: string | undefined, manager: string | undefined, exactOnly: boolean): Session | null | undefined {
  if (!entries) return undefined;
  let match: Session | undefined;
  let owner: string | undefined;
  let ambiguous = false;
  for (const { row, owner: rowOwner, sourceMid } of entries) {
    if (mid && (row.machine_id !== mid || (sourceMid !== undefined && sourceMid !== mid))) continue;
    if (!exactOnly && !conversationPrefix(sid, row.session_id)) continue;
    if (manager && !sameManager(rowOwner, manager)) continue;
    if (!match) {
      match = row;
      owner = rowOwner;
    } else if (match.session_id !== row.session_id || match.machine_id !== row.machine_id || !sameManager(owner, rowOwner)) {
      // The same row can be in several caches. Only distinct destinations make a prefix ambiguous.
      ambiguous = true;
    } else if ((row.rev ?? 0) > (match.rev ?? 0)) {
      match = row;
    }
  }
  if (!match) return undefined;
  return ambiguous ? null : match;
}

function cachedConversation({ sessions, assistant, sessionSummaries }: State, { sid, mid }: { sid: string; mid?: string }, manager?: string): Session | undefined {
  const index = conversationIndex(sessions, assistant, sessionSummaries);
  const exact = resolveConvBucket(index.exactBySid.get(sid), sid, mid, manager, true);
  if (exact !== undefined) return exact ?? undefined;
  if (sid.length < 8) return undefined;
  const prefixed = resolveConvBucket(index.prefix8.get(sid.slice(0, 8)), sid, mid, manager, false);
  return prefixed ?? undefined;
}

// Without a title in the cache it says what it opens, never the id: a Persona chat, or a session on that computer
// (#36373). A link to one message of either says so after the name.
function CachedSessionLink({ route, ...link }: InlineLinkProps & { route: SessionTarget }) {
  const convRef = link.href ? parseConversationScheme(link.href) : null;
  const view = useStore((s) => {
    if (convRef) {
      const match = resolveConversationMatch(convRef, link.manager, s);
      if (match.target.kind === "conversation") {
        const row = match.row ?? cachedConversation(s, match.target, match.target.manager ?? link.manager);
        const title = row && conversationTitle(row);
        const name = title && title !== t("assistant-conversations.untitled") && title !== row.session_id ? title : t("ui-markdown.link_conversation");
        return { kind: match.target.kind, name };
      }
      const { mid } = match.target;
      const name = match.row && !match.row.deleted ? sessionTitle(match.row) : t("ui-markdown.link_session", { machine: machineNameById(s.machines, mid) });
      return { kind: match.target.kind, name };
    }
    if (route.kind === "conversation") {
      const row = cachedConversation(s, route, route.manager ?? link.manager);
      const title = row && conversationTitle(row);
      const name = title && title !== t("assistant-conversations.untitled") && title !== row.session_id ? title : t("ui-markdown.link_conversation");
      return { kind: route.kind, name };
    }
    const { mid, sid } = route;
    const detail = sessionBySid(sessionsOn(s.sessions, mid), sid);
    const listed = summaryByMidSid(s.sessionSummaries, mid, sid);
    // The paged list can update while an already opened chat still holds an older complete row.
    const row = detail && (detail.rev ?? 0) >= (listed?.rev ?? 0) ? detail : listed;
    const name = row && !row.deleted ? sessionTitle(row) : t("ui-markdown.link_session", { machine: machineNameById(s.machines, mid) });
    return { kind: route.kind, name };
  });
  const glyph = view.kind === "agent" ? "agent" : "chat";
  return <InlineLink {...link} glyph={glyph} hover={route.sid}>{route.at ? t("ui-markdown.link_message", { name: view.name }) : view.name}</InlineLink>;
}

function InlineLink({ href, hover, glyph, manager, children, draft, routingContext }: InlineLinkProps) {
  const resolved = useResolvedLink(href, manager);
  const resolvedHref = resolved?.href;
  const pending = Boolean(resolved?.pending);
  const kind = resolved?.kind;
  const effectiveGlyph = draft ? glyph : kind ? (kind === "agent" ? "agent" : "chat") : glyph;
  const title = textOf(children).trim();
  const label = title && title !== href ? title : undefined;
  const externalWeb = Boolean(href && linkRoute(href).kind === "web");
  const readOnlySession = useStore((s) => s.readOnlySession);
  const routingAvailable = externalWeb && Boolean(routingContext) && !readOnlySession;
  const anchor = (
    <a
      href={resolvedHref}
      role={pending ? "link" : undefined}
      tabIndex={pending ? 0 : undefined}
      title={hover}
      className={effectiveGlyph ? "entity-link" : undefined}
      target="_blank"
      rel="noreferrer noopener"
      onClick={(e) => clickLink(e, href, label, manager, routingContext)}
      onAuxClick={pending ? (e) => auxClickLink(e, href, label, manager) : undefined}
      onKeyDown={pending ? (e) => activatePendingLink(e, href, label, manager) : undefined}
      onContextMenu={routingAvailable ? (e) => {
        if (e.shiftKey) return;
        // When the governed host is hidden or unmounted, do not claim the event: the browser's native menu stays.
        if (!canShowLinkRoutingPicker()) return;
        e.preventDefault();
        e.stopPropagation();
        void import("../lib/link-routing-interaction").then((interaction) =>
          interaction.openLinkRoutingContextMenu({
            url: href!,
            title: label,
            manager,
            context: { ...routingContext!, gesture: "context" },
            openLocal: () => openLink(href!, label, manager),
          }));
      } : undefined}
      onPointerEnter={draft ? undefined : () => prefetchLink(href, manager)}
      onFocus={draft || !pending ? undefined : () => prefetchLink(href, manager)}
    >
      {effectiveGlyph ? prefixGlyph(children, <Icon name={effectiveGlyph} className="path-link-glyph" />) : children}
    </a>
  );
  return anchor;
}

const MD_LINK_PATH = /[^/\\]\.(?:md|markdown|mdx|mkd)$/i;
export const MarkdownReviewPopover = lazyOverlay(() => import("./MarkdownReviewPopover").then((m) => m.MarkdownReviewPopover));

function MarkdownReviewLink({
  mid,
  cwd,
  path,
  address,
  targetLine,
  hover,
  detected,
  sourceSession,
  children,
}: {
  mid: string;
  cwd?: string;
  /** The file, resolved in `cwd`; `address` is the link's own, as written. */
  path: string;
  address: string;
  targetLine?: number;
  hover?: string;
  detected?: boolean;
  sourceSession?: string;
  children?: React.ReactNode;
}) {
  const externalReviewOn = useStore((s) => s.conn === "online" && s.loaded && s.features.includes("modules") && s.features.includes("module.external-review"));
  const [pop, setPop] = useState(false);
  const [mounted, setMounted] = useState(false);
  const { marked, label } = useFileLabel({ mid, cwd, path: address, detected, children });
  const anchorRef = useRef<HTMLAnchorElement>(null);
  const timer = useRef(0);
  const touchRef = useRef(false);

  const open = () => {
    if (!externalReviewOn) return;
    clearTimeout(timer.current);
    setMounted(true);
    setPop(true);
  };
  const closeSoon = () => {
    clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setPop(false), 150);
  };
  const closeNow = () => {
    clearTimeout(timer.current);
    setPop(false);
  };
  useEffect(() => () => clearTimeout(timer.current), []);

  return (
    <>
      <a
        ref={anchorRef}
        href={pathHref(mid, cwd, path, targetLine)}
        title={pop ? undefined : hover}
        aria-label={detected ? hover : undefined}
        className={marked ? "path-link" : undefined}
        data-path={path}
        target="_blank"
        rel="noreferrer noopener"
        onPointerDown={(e) => {
          if (e.pointerType === "touch") touchRef.current = true;
          closeNow();
        }}
        onClick={(e) => {
          closeNow();
          openPathRef(e, mid, cwd, path, targetLine, undefined, sourceSession);
        }}
        onPointerEnter={(e) => {
          if (e.pointerType !== "touch") open();
        }}
        onPointerLeave={(e) => {
          if (e.pointerType !== "touch") closeSoon();
        }}
        onFocus={() => {
          if (touchRef.current) {
            touchRef.current = false;
            return;
          }
          open();
        }}
        onBlur={(e) => {
          if (e.relatedTarget instanceof Element && e.relatedTarget.closest("[data-markdown-review-popover]")) return;
          closeSoon();
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape") closeNow();
        }}
      >
        {label}
      </a>
      {mounted && (
        <MarkdownReviewPopover
          open={pop}
          anchorRef={anchorRef}
          mid={mid}
          cwd={cwd}
          path={path}
          sourceSession={sourceSession}
          onKeepOpen={open}
          onLeaveSoon={closeSoon}
          onClose={closeNow}
        />
      )}
    </>
  );
}

// A ```mermaid block's component (Mermaid.tsx, with lib/mermaid.ts and the words only they read) loads with the first
// block drawn, not with every first screen that can draw a reply. Until it is in, the block shows its source dimmed, as
// the component itself does until the diagram is drawn; once in, every block after draws at once.
export const MermaidDiagram = lazyPage(() => import("./Mermaid").then((m) => m.MermaidBlock));

/** A diagram's source while its component loads: MermaidBlock's own look before its drawing. */
function MermaidPending({ code }: { code: string }) {
  return (
    <div className="group/code relative my-3" data-mermaid="">
      <pre className="opacity-60">
        <code>{code}</code>
      </pre>
      <p className="mt-1 text-label text-ink-2" role="status">{t("common.loading")}</p>
    </div>
  );
}

/** Draws a fenced ```mermaid <pre> via the lazy MermaidBlock chunk, leaving other blocks as plain <pre>. */
export function MermaidPre({ children }: { children?: React.ReactNode }) {
  const isDiagram = codeLanguage(children) === "mermaid";
  useEffect(() => {
    if (isDiagram) openRestCatalogGate();
  }, [isDiagram]);
  if (!isDiagram) return <pre>{children}</pre>;
  const source = textOf(children).replace(/\n$/, "");
  return (
    <Suspense fallback={<MermaidPending code={source} />}>
      <MermaidDiagram code={source} />
    </Suspense>
  );
}

// A formula KaTeX has not drawn yet (it loads when a reply first has one, ui/stream/math.ts): remark-math leaves it as a
// <code class="math-inline"> / <pre><code class="math-display">, shown as the TeX it was written in. Once KaTeX is in,
// rehype-katex turns those into formulas before they get here.
const hasClass = (cls: string | undefined, name: string) => (cls ?? "").split(/\s+/).includes(name);

// Mermaid draws in its own isolated frame and needs layout; a huge diagram source stays a plain code block. Code
// blocks themselves are highlighted at any size now (ui/stream/highlight.ts and the Markdown worker have no cutoff).
const MAX_MERMAID_SOURCE_BYTES = 60_000;
function canHighlightCode(text: string): boolean {
  return text.length < MAX_MERMAID_SOURCE_BYTES / 3 ||
    (text.length < MAX_MERMAID_SOURCE_BYTES && new TextEncoder().encode(text).length < MAX_MERMAID_SOURCE_BYTES);
}

function renderPre(children: React.ReactNode, pending = false) {
  const code = () => textOf(children).replace(/\n$/, "");
  if (hasClass(codeClass(children), "math-display")) return <div className="whitespace-pre-wrap" data-math-pending="display">{`$$\n${code()}\n$$`}</div>;
  const lang = codeLanguage(children);
  if (lang === "mermaid" && canHighlightCode(textOf(children))) return <MermaidPre>{children}</MermaidPre>;
  // the assistant's cards (#1850): drawn with the extensions' components; a block that does not read stays code
  if (CARD_LANGUAGES.includes(lang)) return <AssistantCard lang={lang} code={textOf(children)} fallback={<CodeBlock lang={lang}>{children}</CodeBlock>} pending={pending} />;
  return <CodeBlock lang={lang}>{children}</CodeBlock>;
}

// Cached drafts can appear in different chats. Only their anchors use the current machine and folder.
function markdownAnchor(draft: boolean): Components["a"] {
  return function Anchor({ href, title, children }) {
    const block = useContext(ReplyPicturesContext);
    const source = draft ? block : undefined;
    return <Link href={href} mid={source?.mid} cwd={source?.cwd} title={draft ? title : undefined} readOnly={draft} draft={draft}>{children}</Link>;
  };
}

export const markdownComponents: Components = {
  a: markdownAnchor(false),
  // third-party images stay unloaded until tapped (#8162); the hub's own images render inline
  img: (props) => <ExternalImage {...props} />,
  pre: ({ children, ...props }) => renderPre(children, "data-assistant-card-pending" in props),
  code: ({ className, children, node: _node, "data-linked": linked, ...rest }: React.ComponentProps<"code"> & { node?: unknown; "data-linked"?: unknown }) =>
    hasClass(className, "math-inline") ? (
      <span data-math-pending="inline">${children}$</span>
    ) : (
      // inline code (a block's text ends in a line break) a click copies (#2984); in a link it is the link's
      linked || textOf(children).includes("\n") ? (
        <code className={className} {...rest}>
          {children}
        </code>
      ) : (
        <code className={className} {...rest} role="button" tabIndex={0} title={t("ui-markdown.copy")} onClick={handleInlineCodeCopy} onKeyDown={handleInlineCodeCopy} data-copy-code>
          {children}
        </code>
      )
    ),
  blockquote: ({ children }) => <ReplyQuote>{children}</ReplyQuote>,
  table: ({ children, node: _node, ...rest }) => <TableBlock {...rest}>{children}</TableBlock>,
  // a short cell stays on one line and its column as narrow as its words (styles.css `td[data-fit]`)
  td: ({ children, node, ...rest }) => (
    <td {...rest} data-fit={cellFits(node) ? "" : undefined}>
      {children}
    </td>
  ),
};
/** A link in outward words (`outward`): its words, then where it really goes, so link text cannot hide its address
 *  (the whole of it on hover). A bare address already shows itself. */
function OutwardLink({ href, children }: { href?: string; children?: React.ReactNode }) {
  const place = outwardPlace(href);
  const bare = !href || textOf(children).trim() === href || textOf(children).trim() === place;
  return (
    <>
      <a href={href ? linkHref(href) : undefined} title={href} target="_blank" rel="noreferrer noopener" data-outward-link>{children}</a>
      {!bare && <span className="text-ink-3" data-outward-host>{` (${place})`}</span>}
    </>
  );
}

// A picture in outward words is never loaded: a link naming its host, in its own chunk with its words (OutwardImage.tsx).
const OutwardImage = lazyPage(() => import("./OutwardImage").then((m) => m.OutwardImage));

// Antigravity `<agent-embed src="file:///...html">` renderer: lazy-loaded so the first screen pays nothing.
const AgentEmbed = lazyPage(() => import("./AgentEmbed").then((m) => m.AgentEmbed));

/** What `outward` puts over the components: links that show where they go, pictures that are not loaded. */
const OUTWARD_COMPONENTS: Components = {
  a: ({ href, children }) => <OutwardLink href={href}>{children}</OutwardLink>,
  img: ({ src, alt }) => <Suspense fallback={null}><OutwardImage src={src} alt={alt} /></Suspense>,
};

/** Safe read-only Markdown components for sharing previews: http/https links only, no remote images, no interactive cards/mermaid. */
const SHARE_PREVIEW_COMPONENTS: Components = {
  ...markdownComponents,
  a: ({ href, children, title }) => {
    const safe = href ? sharePreviewUrl(href) : "";
    return safe ? (
      <a href={safe} title={title} target="_blank" rel="noreferrer noopener">
        {children}
      </a>
    ) : (
      <span>{children}</span>
    );
  },
  img: ({ alt }) => (alt ? <span>{`[${alt}]`}</span> : null),
  pre: ({ children }) => {
    const lang = codeLanguage(children);
    const fallback = <CodeBlock lang={lang}>{children}</CodeBlock>;
    if (!CARD_LANGUAGES.includes(lang)) return fallback;
    const code = textOf(children);
    return cardTooLarge(code) ? <AssistantCard lang={lang} code={code} fallback={fallback} preview /> : fallback;
  },
  code: ({ className, children, node: _node, ...rest }: React.ComponentProps<"code"> & { node?: unknown }) => (
    <code className={className} {...rest}>
      {children}
    </code>
  ),
};

// A run of a reply's pictures (#9475), drawn by its own chunk; Components' type lists HTML's elements only.
(markdownComponents as Record<string, unknown>)["reply-images"] = ({ node }: { node?: never }) => <ReplyImagesRun node={node} />;

// A table cell's words fit on one line in what a long cell keeps (7em less its padding, about 5.5em of text): the cell
// doesn't wrap and needs no minimum width, so a column of numbers or names is as narrow as they are (audit item 77).
// A wide character (CJK, full-width, emoji: from U+2E80 on) counts 1em, any other about half; a line break or a picture
// never fits.
type HastNode = { type: string; value?: string; tagName?: string; properties?: Record<string, unknown>; children?: HastNode[] };

export function cellFits(node: unknown): boolean {
  let em = 0;
  const walk = (n: HastNode): boolean => {
    if (n.type === "text") {
      for (const ch of n.value ?? "") if ((em += ch.codePointAt(0)! >= 0x2e80 ? 1 : 0.55) > 5.5) return false;
      return true;
    }
    return n.tagName !== "br" && n.tagName !== "img" && (n.children ?? []).every(walk);
  };
  return Boolean(node) && walk(node as HastNode);
}

/** Whether the page has text selected: a click that ends a selection is the selection's, not a copy. */
function hasTextSelection(): boolean {
  const sel = typeof window !== "undefined" ? window.getSelection?.() : null;
  return sel ? (typeof sel.isCollapsed === "boolean" ? !sel.isCollapsed : Boolean(sel.toString?.())) : false;
}

function handleInlineCodeCopy(e: React.MouseEvent<HTMLElement> | React.KeyboardEvent<HTMLElement>) {
  // Ignore fenced code blocks and code inside links.
  const el = e.currentTarget;
  if (el.closest("pre, a")) return;
  if ("key" in e && e.key !== "Enter" && e.key !== " ") return;
  if (!("key" in e) && hasTextSelection()) return;
  e.preventDefault?.();
  const text = el.textContent ?? "";
  if (!text) return;
  void copyText(text);
}

/** The class of a block's <code>. */
function codeClass(children: React.ReactNode): string {
  const code = Array.isArray(children) ? children[0] : children;
  return code && typeof code === "object" && "props" in code ? String((code as { props: { className?: string } }).props.className ?? "") : "";
}

/** The language a fenced block names (```mermaid → "mermaid"), from its <code>'s class. */
function codeLanguage(children: React.ReactNode): string {
  return /(?:^|\s)language-([\w#+-]+)/.exec(codeClass(children))?.[1]?.toLowerCase() ?? "";
}

function textOf(node: React.ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(textOf).join("");
  if (node && typeof node === "object" && "props" in node) return textOf((node as { props: { children?: React.ReactNode } }).props.children);
  return "";
}

// What a click in a code block's body leaves to itself rather than copying the block.
const BODY_CONTROLS = "a, button, input, select, textarea, label, summary, [role='button'], [role='link'], [contenteditable='true']";

// A fenced block colors itself once the grammars are in and it is near the viewport (stream/highlight.ts, #2465): its
// <code> takes rehype-highlight's classes and tokens. Copying takes its text, which highlighting does not change.
function CodeBlock({ children, lang = "" }: { children: React.ReactNode; lang?: string }) {
  const label = lang || codeLanguage(children);
  const blockRef = useRef<HTMLDivElement>(null);
  const pre = useRef<HTMLPreElement>(null);
  const code = Array.isArray(children) ? (children.length === 1 ? children[0] : null) : children;
  const lit = useBlockHighlight(pre, isValidElement(code) ? codeClass(code) : undefined, textOf(children));
  // Verse starts wrapped; every other fence starts unwrapped. Keep an explicit click separate from that default so a
  // streaming block whose language arrives after it first mounted ("" → poetry) still adopts the verse default.
  const verse = label === "poetry" || label === "poem";
  useEffect(() => {
    if (verse) void loadSerifFontFaces();
  }, [verse]);
  const [wrappedOverride, setWrapped] = useState<boolean | null>(null);
  const wrapped = wrappedOverride ?? verse;
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | undefined>(undefined);
  // a chat's Put in terminal (ui/code-terminal.ts) on a shell's block, once the reply is written: after Copy and Wrap in
  // the DOM (drawn left of them, so neither moves when it comes), saying what happened under the bar
  const chat = useContext(CodeTerminal);
  const streaming = useContext(ReplyStreaming);
  const shareBlock = useBlockShare();
  const terminal = chat && !streaming && isShellLanguage(label) ? chat : null;
  const [notice, setNotice] = useState<HTMLDivElement | null>(null);

  useEffect(() => () => window.clearTimeout(timerRef.current), []);

  const handleCopy = () => {
    void copyText(textOf(children).replace(/\n$/, ""));
    setCopied(true);
    window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => setCopied(false), 1500);
  };

  // a click or tap on the block's body copies it as Copy does (#34241): only one that stayed where it went down (a drag
  // selects or scrolls), left nothing selected, was not a long press (its menu) or taken by the page to scroll, and did
  // not land on a link or control in the block
  const press = useRef<{ x: number; y: number } | null>(null);
  const handleBodyClick = (e: React.MouseEvent<HTMLPreElement>) => {
    const start = press.current;
    press.current = null;
    if (!start || e.defaultPrevented || e.button !== 0 || Math.hypot(e.clientX - start.x, e.clientY - start.y) >= SLOP) return;
    const hit = (e.target as Element).closest(BODY_CONTROLS);
    if ((hit && e.currentTarget.contains(hit)) || hasTextSelection()) return;
    handleCopy();
  };

  // a title bar on top, as Telegram draws it (#2984): the language, line-wrap toggle, and Copy. The bar and the notice
  // under it are the block's head, which stays at the top of the scrolling area while a long block passes under it
  // (#25133, styles.css `[data-code-head]`), so Copy is in reach wherever the block is read and a notice shows by the bar
  return (
    <div
      ref={blockRef}
      className="code-block group/code"
      data-code-block=""
      data-wrap={wrapped ? "true" : undefined}
    >
      <div data-code-head="">
        <div className="flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 bg-ink/[0.05] py-1 pr-1.5 pl-3 text-xs text-ink-3 select-none dark:border-b dark:border-line-strong" data-code-bar>
          {label && <span className="min-w-0 truncate font-mono font-medium">{label}</span>}
          <div className="ml-auto flex shrink-0 flex-row-reverse flex-wrap items-center gap-1">
            <button
              type="button"
              aria-label={t("ui-markdown.copy_code")}
              title={t("ui-markdown.copy_code")}
              data-code-copy
              onClick={handleCopy}
              className={`touch-hit inline-flex min-h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-[6px] px-1.5 py-0.5 transition-colors duration-150 ${
                copied ? "text-green" : "text-ink-3 hover:bg-hover-2 hover:text-ink focus-visible:text-ink"
              }`}
            >
              <Icon name={copied ? "check" : "copy"} size={12.5} stroke={copied ? 2.4 : 1.9} />
              {copied ? t("ui-atoms.copied") : t("ui-markdown.copy")}
            </button>
            <button
              type="button"
              aria-label={t("ui-markdown.toggle_wrap")}
              title={t("ui-markdown.toggle_wrap")}
              aria-pressed={wrapped}
              data-code-wrap
              onClick={() => setWrapped(!wrapped)}
              className={`touch-hit inline-flex min-h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-[6px] px-1.5 py-0.5 transition-colors duration-150 ${
                wrapped ? "bg-hover-2 text-ink" : "text-ink-3 hover:bg-hover-2 hover:text-ink focus-visible:text-ink"
              }`}
            >
              <Icon name="wrap" size={12.5} />
              {t("ui-markdown.wrap")}
            </button>
            {shareBlock && !streaming && (
              <button
                type="button"
                aria-label={t("ui-markdown.share_image")}
                title={t("ui-markdown.share_image")}
                data-code-share
                onClick={() => blockRef.current && shareBlock(blockRef.current)}
                className="touch-hit inline-flex size-6 shrink-0 items-center justify-center whitespace-nowrap rounded-chip text-ink-3 transition-colors duration-150 hover:bg-hover-2 hover:text-ink focus-visible:text-ink"
              >
                <Icon name="share" size={12.5} />
              </button>
            )}
            {terminal && (
              <Suspense fallback={null}>
                <terminal.Action chat={terminal} text={textOf(children)} lang={label} notice={notice} />
              </Suspense>
            )}
          </div>
        </div>
        {terminal && <div ref={setNotice} data-code-notice="" />}
      </div>
      <pre
        ref={pre}
        onPointerDown={(e) => (press.current = e.button === 0 ? { x: e.clientX, y: e.clientY } : null)}
        onPointerCancel={() => (press.current = null)}
        onContextMenu={() => (press.current = null)}
        onClick={handleBodyClick}
      >
        {lit && isValidElement(code) ? cloneElement(code as ReactElement<{ className?: string }>, lit) : children}
      </pre>
    </div>
  );
}

// The same buttons as on a code block, on the table's corner. The wrap is only a positioning box: the table
// keeps its width, scroll and margin (styles.css passes the prose edge rule through). The button is out of the
// table, so a copy does not pick it up as a cell, and it stays put while a wide table scrolls. It is the control's
// own 24px, not the 44px touch pad: it sits on a cell, and that pad would take the tap meant for a corner link.
// It never covers header words (audit item 77): the last header cell keeps room for it (styles.css), and it sits on a
// cap the header row's height and color, so a wide table's header words scrolled under it fade out at the edge
// instead of running under the button. The cap shows with the button (table-tools.css): while the mouse is on the header
// row, on keyboard focus anywhere in the table, and always on a touch screen; not on any focus (a button keeps the focus
// after a click, and the cap would stay over the header with the button taking no clicks).
// The first placement is the ResizeObserver's first report (after layout, before paint), not a read in the effect: that
// read laid out every table's exchange when a long chat opened, the ones skipped off screen too (#2905). A table in a
// skipped exchange is placed when the exchange is drawn; the button only shows on hover, so it is there before it is seen.
// The same report says whether the table overflows its column; a wide one in a chat gets a horizontal scrollbar pinned to
// the chat's bottom edge while its own is below it (table-scrollbar.ts). And it says whether the table is taller than the
// area it scrolls in: the header row of one that is stays at the top of that area, with the buttons (table-head.css).
interface TableCapWrite { pin?: () => void; place: () => void }
/** What each observed element's table reads; one ResizeObserver for every table on the page. Its report reads every
 *  table it names first, then moves the scrollbars, then writes every cap: a long chat's tables were each read after
 *  the last one's writes, and each read laid the page out again, two layouts a table when a chat with tables opened. */
const tableCaps = new Map<Element, Set<() => TableCapWrite | null>>();
let tableCapObserver: ResizeObserver | null = null;
function observeTableCap(els: (Element | null)[], read: () => TableCapWrite | null): () => void {
  tableCapObserver ??= new ResizeObserver((entries) => {
    const reads = new Set<() => TableCapWrite | null>();
    for (const e of entries) for (const r of tableCaps.get(e.target) ?? []) reads.add(r);
    const writes = [...reads].map((r) => r()).filter((w): w is TableCapWrite => w !== null);
    for (const w of writes) w.pin?.();
    for (const w of writes) w.place();
  });
  const observer = tableCapObserver;
  const mine = els.filter((el): el is Element => el !== null);
  for (const el of mine) {
    const set = tableCaps.get(el) ?? new Set();
    if (!set.size) observer.observe(el);
    set.add(read);
    tableCaps.set(el, set);
  }
  return () => {
    for (const el of mine) {
      const set = tableCaps.get(el);
      set?.delete(read);
      if (set && !set.size) {
        tableCaps.delete(el);
        observer.unobserve(el);
      }
    }
    if (!tableCaps.size && tableCapObserver === observer) {
      observer.disconnect();
      tableCapObserver = null;
    }
  };
}
/** Writes a style only when it changes: an equal write still marks the element for a new style pass. */
function setStyle(el: HTMLElement, key: "top" | "right" | "height", value: string) {
  if (el.style[key] !== value) el.style[key] = value;
}

/** Marks a tall table and sets how far down it its header row can go (table-head.css); 0 for any other table. On the
 *  wrap, not the table: a copied table is the table's own markup. */
function setHeadTravel(wrap: HTMLElement, travel: number) {
  const value = travel > 0 ? `${travel}px` : "";
  if (wrap.style.getPropertyValue("--head-travel") === value) return;
  wrap.style.setProperty("--head-travel", value);
  wrap.toggleAttribute("data-tall-table", value !== "");
}

function TableBlock({ children, ref: _ref, ...rest }: React.ComponentProps<"table">) {
  const wrapRef = useRef<HTMLDivElement>(null);
  const tableRef = useRef<HTMLTableElement>(null);
  const capRef = useRef<HTMLSpanElement>(null);
  const shareBlock = useBlockShare();
  const streaming = useContext(ReplyStreaming);
  const canShare = Boolean(shareBlock && !streaming);
  useEffect(() => {
    const table = tableRef.current;
    const cap = capRef.current;
    if (!table || !cap) return;
    const pin = pinTableScrollbar(table);
    // How tall the table was at its own last report, and how far its header can go: a report of the area it scrolls in
    // compares that height, and never reads a table again. A long document's tables off screen are not laid out.
    let tall = 0;
    let travel = 0;
    // That area is looked up each time (a fold that opens is no longer one): the chat or a box in it, else the window.
    const headTravel = () => tall > (table.closest(SCROLL_BOXES) ?? document.documentElement).clientHeight ? travel : 0;
    const areaResized = (): TableCapWrite | null => {
      if (!tall || !cap.parentElement) return null;
      const host = cap.parentElement;
      const far = headTravel();
      return { place: () => setHeadTravel(host, far) };
    };
    const areas: Element[] = [document.documentElement];
    for (let box = table.closest(SCROLL_BOXES); box; box = box.parentElement?.closest(SCROLL_BOXES) ?? null) areas.push(box);
    // Every read first, the writes after: the cap's placement, read in the same report as every other table's.
    const read = (): TableCapWrite | null => {
      const host = cap.parentElement;
      if (!host) return null;
      const wide = table.scrollWidth - table.clientWidth > 1;
      const gap = Math.max(0, host.clientWidth - table.offsetWidth);
      const top = table.offsetTop;
      // the header row, its bottom line left showing
      const head = table.rows[0];
      const height = head ? Math.max(0, head.offsetHeight - 1) : undefined;
      tall = table.offsetHeight;
      travel = table.tHead ? table.clientHeight - table.tHead.offsetHeight : 0;
      const far = headTravel();
      return {
        pin: () => pin?.update(wide),
        place: () => {
          host.toggleAttribute("data-wide-table", wide);
          setStyle(cap, "top", `${top}px`);
          setStyle(cap, "right", `${gap}px`);
          if (height !== undefined) setStyle(cap, "height", `${height}px`);
          setHeadTravel(host, far);
        },
      };
    };
    if (typeof ResizeObserver === "undefined") {
      const write = read();
      write?.pin?.();
      write?.place();
      return pin?.stop;
    }
    const stop = observeTableCap([table, cap.parentElement], read);
    const stopAreas = observeTableCap(areas, areaResized);
    return () => {
      stop();
      stopAreas();
      pin?.stop();
    };
  }, []);
  const tableTool = "flex size-6 shrink-0 items-center justify-center rounded-chip bg-surface text-ink-3 shadow-btn pointer-events-none hover:text-ink [@media(hover:none)]:pointer-events-auto";
  return (
    <div ref={wrapRef} className="md-table relative min-w-0 max-w-full">
      <table {...rest} ref={tableRef}>
        {children}
      </table>
      <span
        ref={capRef}
        data-table-copy
        className={
          canShare
            ? "pointer-events-none absolute top-0 right-0 flex h-9 items-center justify-end gap-1 rounded-tr-card bg-linear-to-r from-transparent to-inset to-30% pl-3 pr-1.5 opacity-0 transition-opacity duration-150 select-none dark:to-hover [@media(hover:none)]:opacity-100"
            : "pointer-events-none absolute top-0 right-0 flex h-9 w-9 items-center justify-end rounded-tr-card bg-linear-to-r from-transparent to-inset to-40% pr-1.5 opacity-0 transition-opacity duration-150 select-none dark:to-hover [@media(hover:none)]:opacity-100"
        }
      >
        {canShare && (
          <button
            type="button"
            data-table-share=""
            aria-label={t("ui-markdown.share_image")}
            title={t("ui-markdown.share_image")}
            onClick={() => wrapRef.current && shareBlock?.(wrapRef.current)}
            className={tableTool}
          >
            <Icon name="share" size={13} />
          </button>
        )}
        <button
          type="button"
          aria-label={t("ui-markdown.copy_table")}
          title={t("ui-markdown.copy_table")}
          onClick={() => {
            const table = tableRef.current;
            if (!table) return;
            const tsv = tableToTsv(table);
            if (tsv === undefined) {
              toast(t("ui-atoms.copy_failed"), "error");
              return;
            }
            const html = tableHtml(table);
            void writeRichClipboard({ text: tsv, html }).then((ok) => {
              toast(ok ? t("ui-atoms.copied") : t("ui-atoms.copy_failed"), ok ? "ok" : "error");
            });
          }}
          className={tableTool}
        >
          <Icon name="copy" size={13} />
        </button>
      </span>
    </div>
  );
}

// A conversation's link components (paths on its machine open in the file panel), one object per machine and directory:
// a kept tree (markdown-cache.ts) and a fresh one then use the same component types, so swapping one for the other
// does not mount the links again.
const linkComponents = new Map<string, Components>();

function componentsFor(mid: string, sid: string | undefined, cwd: string | undefined, readOnly = false): Components {
  const k = `${mid}\0${sid ?? ""}\0${cwd ?? "\u0001"}${readOnly ? "\0ro" : ""}`;
  let c = linkComponents.get(k);
  if (!c) {
    c = {
      ...markdownComponents,
      a: ({ href, children, node }) => {
        const line = Number(node?.properties?.dataLine) || undefined;
        const title = typeof node?.properties?.title === "string" ? node.properties.title : undefined;
        return <Link href={href} mid={mid} sid={sid} cwd={cwd} line={line} title={title} detected={node?.properties?.dataPathLink === true} readOnly={readOnly || undefined}>{children}</Link>;
      },
      img: (props) => {
        const src = typeof props.src === "string" ? props.src : "";
        if (isMachineRef(src)) {
          return (
            <Suspense fallback={null}>
              <LocalImageRun mid={mid} cwd={cwd} src={src} alt={typeof props.alt === "string" ? props.alt : ""} />
            </Suspense>
          );
        }
        return <ExternalImage {...props} />;
      },
    };
    (c as Record<string, unknown>)["agent-embed"] = ({ node }: { node?: HastNode }) => {
      const path = typeof node?.properties?.dataPath === "string" ? node.properties.dataPath : "";
      if (!path) return null;
      return (
        <Suspense fallback={null}>
          <AgentEmbed mid={mid} cwd={cwd} path={path} readOnly={readOnly || undefined} />
        </Suspense>
      );
    };
    linkComponents.set(k, c);
    if (linkComponents.size > 64) linkComponents.delete(linkComponents.keys().next().value!);
  }
  return c;
}

// `compact`: a few lines inside a card (a task's receipt): body size in the card's color, headings as bold body text,
// tight blocks, so a parent's line-clamp shows as much as it can.
// With `mid` (a conversation's machine) the paths the text names that are there link to the file panel; while
// `streaming`, not the last word (a path still being written would be asked about at every step of it).
// `streaming`: the text is still being written (the assistant's delta): rendered at most every 100 ms or so, in chunks
// (only the last is parsed again), what the growing end leaves open closed for the moment, its words fading in.
// `fade`: a block that just arrived whole: its words fade in once, then it is rendered plain. Neither fades with
// "Reply animation" off or reduced motion; at settlement the growing tail is plain, while sealed chunks keep their
// existing fade DOM instead of parsing again.
// `lineBreaks`: a reply, read line by line as it was written (#2088, `reply-breaks.ts`): a single line break is one,
// and steps numbered on from 5 right under a line of text are a list.
// `outward`: words a card will send for others to read once allowed (a GitHub comment, #24195): drawn so that nothing
// that goes out is hidden. A link shows where it really goes beside its words, a picture is never loaded (it would
// tell its host who looked) and shows as a link instead, and raw HTML stays literal text, as everywhere here.
export type MarkdownProps = { text: string; small?: boolean; compact?: boolean; mid?: string; sid?: string; cwd?: string; streaming?: boolean; fade?: boolean; skipFade?: boolean; lineBreaks?: boolean; askImages?: boolean; readOnly?: boolean; replyItem?: string; outward?: boolean; sharePreview?: boolean;
  /** Owning conversation + segment identity for block-level virtualization of an oversized finished reply. */
  virtualSessionKey?: string; virtualSegmentKey?: string; virtualFoldState?: string };
const MAX_RICH_TEXT_CHARS = 250_000;

export const Markdown = memo(function Markdown(props: MarkdownProps) {
  const override = useContext(MarkdownOverride);
  const over = override?.source === props.text ? override : null;
  const replyText = useThrottledText(over?.text ?? props.text, Boolean(props.streaming));
  return renderMarkdownBody(props, replyText, (text, fade = props.fade) => {
    if (text.length > MAX_RICH_TEXT_CHARS) {
      return <LongMarkdown {...props} text={text} pictureText={replyText} over={over} />;
    }
    return <RichMarkdown {...props} text={text} pictureText={replyText} fade={fade} over={over} />;
  });
});

// Keep both ordinary messages and virtual blocks on the same renderer, including its oversized-fence limits.
function renderMarkdownBody(props: MarkdownProps, text: string, render: (text: string, fade?: boolean) => ReactElement) {
  if (props.virtualSessionKey && props.virtualSegmentKey && !props.streaming && text.length >= LONG_REPLY_BLOCK_VIRTUALIZE_CHARS) {
    return (
      <Suspense fallback={null}>
        <VirtualReplyMarkdown text={text} sessionKey={props.virtualSessionKey} segmentIdentity={props.virtualSegmentKey}
          foldState={props.virtualFoldState} render={render} />
      </Suspense>
    );
  }
  return render(text);
}
type RenderProps = MarkdownProps & { pictureText: string; over: React.ContextType<typeof MarkdownOverride> };
type LongPart =
  | { start: number; card: AssistantBlock }
  | { start: number; code: { lang: string; content: string } }
  | { start: number; text: string };

function groupProse(prose: string, offset: number, blocks: LongMarkdownBlock[], maxGroupChars: number): LongPart[] {
  const parts: LongPart[] = [];
  let start = 0;
  let previous = 0;
  const flush = (next: number) => {
    if (next > start) parts.push({ start: offset + start, text: prose.slice(start, next) });
    start = next;
  };
  for (const block of blocks) {
    if (block.end - start > maxGroupChars) flush(previous);
    if (block.code) {
      parts.push({ start: offset + block.start, code: block.code });
      start = block.end;
    } else if (block.end - block.start > maxGroupChars) {
      flush(block.end);
    }
    previous = block.end;
  }
  flush(prose.length);
  return parts;
}

function longParts(text: string): { parts: LongPart[]; definitions: string } {
  const parts: LongPart[] = [];
  const definitions: string[] = [];
  // The Hub's fence scanner owns card ranges and ordinals, even for invalid or unfinished cards.
  const cards = assistantBlocks(text);
  const addProse = (offset: number, end: number) => {
    const prose = text.slice(offset, end).replace(/\r\n?/g, "\n");
    if (!prose.trim()) return;
    if (prose.length <= MAX_RICH_TEXT_CHARS && !/^ {0,3}\[/m.test(prose)) {
      parts.push({ start: offset, text: prose });
      return;
    }
    const scanned = longMarkdownBlocks(prose, MAX_RICH_TEXT_CHARS);
    for (const definition of scanned.definitions) definitions.push(definition);
    for (const part of groupProse(prose, offset, scanned.blocks, MAX_RICH_TEXT_CHARS)) parts.push(part);
  };
  let start = 0;
  for (const card of cards) {
    addProse(start, card.start);
    parts.push({ start: card.start, card });
    start = card.end;
  }
  addProse(start, text.length);
  const prefix = definitions.length ? definitions.join("\n") + "\n\n" : "";
  const maxWithDefinitions = MAX_RICH_TEXT_CHARS - prefix.length;
  if (maxWithDefinitions <= 0 || !prefix) return { parts, definitions: prefix };
  return {
    // Keep space for the shared definitions when several otherwise small blocks fill a group. An indivisible
    // block that fits alone still gets rich rendering even if there is no room for the shared definitions.
    parts: parts.flatMap((part) => {
      if (!("text" in part) || part.text.length <= maxWithDefinitions ||
          part.text.length > MAX_RICH_TEXT_CHARS || !part.text.includes("[")) return [part];
      const { blocks } = longMarkdownBlocks(part.text, MAX_RICH_TEXT_CHARS);
      return groupProse(part.text, part.start, blocks, maxWithDefinitions);
    }),
    definitions: prefix,
  };
}

function LongMarkdown({ text, ...props }: RenderProps) {
  const { parts, definitions } = useMemo(() => longParts(text), [text]);
  const item = useContext(CardItem);
  return (
    <ReplyStreaming.Provider value={Boolean(props.streaming)}>
      {parts.map((part) => {
        if ("text" in part) {
          if (part.text.length > MAX_RICH_TEXT_CHARS) {
            return <MarkdownText key={part.start} text={part.text} small={props.small} compact={props.compact} />;
          }
          // Keep the first definition in source order when more than one span defines the same label.
          const prefix = part.text.includes("[") && definitions.length + part.text.length <= MAX_RICH_TEXT_CHARS ? definitions : "";
          return <MarkdownPartStart.Provider key={part.start} value={part.start}>
            <RichMarkdown {...props} text={prefix + part.text} />
          </MarkdownPartStart.Provider>;
        }
        const proseClass = `prose-j ${props.small ? "prose-sm" : ""} ${props.compact ? "prose-compact" : ""}`;
        if ("card" in part) {
          const { card } = part;
          const code = <div className={proseClass}><CodeBlock lang={card.language}><code>{card.raw}</code></CodeBlock></div>;
          return <AssistantCard key={part.start} lang={card.language} code={card.raw} block={!item || item.text === text ? card : undefined} fallback={code} preview={props.sharePreview} />;
        }
        return <div key={part.start} className={proseClass}><CodeBlock lang={part.code.lang}><code>{part.code.content}</code></CodeBlock></div>;
      })}
    </ReplyStreaming.Provider>
  );
}



function RichMarkdown({ text, pictureText, small, compact, mid, sid, cwd, streaming, fade, skipFade, lineBreaks, askImages, readOnly, replyItem, outward, sharePreview, over }: RenderProps) {
  const inheritedReadOnly = useReadOnlyFile();
  const openFile = useContext(MarkdownFileLinks);
  const ro = Boolean(readOnly || inheritedReadOnly);
  const draftPreview = useContext(ComposerDraftPreview);
  const draftLinks = Boolean(sharePreview && draftPreview && !outward);
  const { components: previewComponents, sharePreviewUrl, REMARK_SHARE_PREVIEW } = draftLinks ? DRAFT_PREVIEW : PUBLIC_PREVIEW;
  const components = useMemo<Components>(() => {
    if (sharePreview) return previewComponents;
    const base = mid ? componentsFor(mid, sid, cwd, ro) : markdownComponents;
    const merged = over ? { ...base, ...over.components } : base;
    return outward ? { ...merged, ...OUTWARD_COMPONENTS } : merged;
  }, [mid, sid, cwd, ro, over, outward, sharePreview, previewComponents]);
  const motion = useReplyMotion() && !skipFade;
  const fadeOnce = Boolean(fade && !streaming) && motion;
  const wordFade = useWordFade(Boolean(streaming) && motion, fadeOnce, text);
  // A whole-block fade draws on the main thread while it runs; when it ends, FinishedMarkdown keeps the same rich
  // fallback in place until the worker-compiled tree is ready, so the block never falls back to raw Markdown.
  const [fadeReadyText, setFadeReadyText] = useState<string | null>(null);
  const fadeFallback = fadeOnce && fadeReadyText !== text;
  // Keep the settled blocks in the same parser slots so their paragraphs and hydrated diagrams stay mounted.
  // splitChunks keeps cross-block references, footnotes and HTML in a single document.
  const streamed = useRef(false);
  useEffect(() => { if (streaming) streamed.current = true; }, [streaming]);
  const keepChunks = Boolean(streaming || streamed.current);
  const cacheOn = markdownCache.on;
  const needsChunks = Boolean(keepChunks || wordFade);
  // Streaming, fading (including the handoff to the finished block) and the rollback switch (markdownCache.on = false)
  // still parse on the main thread; other finished blocks compile in the Markdown worker and only render here.
  const mainThreadMarkdown = needsChunks || !cacheOn || fadeFallback;
  const streamPrepCacheRef = useRef<ReturnType<typeof createStreamingMarkdownCache> | null>(null);
  const prepared = useMemo(() => {
    if (!mainThreadMarkdown) {
      streamPrepCacheRef.current?.reset();
      return { md: "", chunks: null };
    }
    const split = Boolean(needsChunks && keepChunks && !over);
    if (!split) {
      streamPrepCacheRef.current?.reset();
      const md = prepareChunkMarkdown(text, Boolean(streaming), Boolean(lineBreaks), Boolean(sharePreview));
      return { md, chunks: needsChunks ? [{ start: 0, content: md }] : null };
    }
    streamPrepCacheRef.current ??= createStreamingMarkdownCache();
    return streamPrepCacheRef.current.prepareAndSplit(text, {
      streaming: Boolean(streaming),
      lineBreaks: Boolean(lineBreaks),
      sharePreview: Boolean(sharePreview),
      split: true,
    });
  }, [mainThreadMarkdown, needsChunks, keepChunks, over, text, streaming, lineBreaks, sharePreview]);
  const md = prepared.md;
  const settled = streaming ? writtenText(text) : text;
  const paths = useMemo(() => mainThreadMarkdown && !sharePreview && mid
    ? textPaths(settled).filter((path) => !path.startsWith("/") || !sessionTarget(linkRoute(path)))
    : [], [mainThreadMarkdown, settled, mid, sharePreview]);
  const { linkable, key, stat } = usePathLinks(sharePreview ? undefined : mid, cwd, paths);
  // Code is highlighted by its blocks (CodeBlock), or with the switch off by rehype-highlight over the whole reply.
  const fenced = useMemo(() => hasLanguageFence(text), [text]);
  const inBlock = codeHighlight.inBlock;
  const highlight = useHighlight(fenced && !inBlock);
  useAskHighlight(fenced && inBlock);
  const pendingCard = useMemo(() => {
    if (!streaming || sharePreview || !/persona-(?:view|card)/i.test(text)) return undefined;
    const last = assistantBlocks(text).at(-1);
    return last && !last.complete ? last.language : undefined;
  }, [text, streaming, sharePreview]);
  const remarkPlugins = sharePreview ? REMARK_SHARE_PREVIEW : lineBreaks ? REMARK_LINES : REMARK;
  const wantsMath = useMemo(() => mainThreadMarkdown && !sharePreview && hasMath(md), [mainThreadMarkdown, md, sharePreview]);
  const katex = useMath(wantsMath);
  // The step that lifts block pictures into runs, once the text names a web or (with `mid`) local picture (#9475, #12288).
  const wantsReplyImages = useMemo(() => !sharePreview && !outward && (mid ? /!\[[^\]\n]*\]\(/.test(text) : /!\[[^\]\n]*\]\(\s*<?https?:/i.test(text)), [text, mid, outward, sharePreview]);
  const images = useReplyImages(wantsReplyImages)?.rehypeReplyImages;
  const wantsAgentEmbed = useMemo(() => !sharePreview && !outward && Boolean(mid) && /<agent-embed\b/i.test(text), [text, mid, outward, sharePreview]);
  // Keep the viewer scoped to the entire reply even when other blocks are unmounted. Draft link behavior is carried
  // by the dedicated draft anchor/components, not by this picture context.
  const picturesContext = useMemo(() => ({ text: pictureText, ask: Boolean(askImages), mid, cwd, replyItem }), [pictureText, askImages, mid, cwd, replyItem]);
  // Keep file labels intact while the message is being written.
  const compactFileLinks = Boolean(key && !streaming);
  const hub = linkedHub();
  // The plugin list around the path-link step. It does not depend on the path answers, so they leave sealed chunks alone.
  const pluginsWith = useMemo(
    () => (pathLinks: Pluggable[]): PluggableList =>
      sharePreview
        ? [...(highlight ? [highlight] : [])]
        : [...(wantsAgentEmbed ? [rehypeAgentEmbeds] : []), ...(images ? [[images, { local: Boolean(mid) }] as [typeof images, { local: boolean }]] : []), ...(katex ? [katex] : []), ...(highlight ? [highlight] : []), ...pathLinks, rehypeTableBreaks, rehypeLinkedCode, ...(over ? over.rehype : [])],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [highlight, katex, images, wantsAgentEmbed, Boolean(mid), over, sharePreview, hub],
  );
  // The answers as `key` has them, copied: sealed chunks are compared with what they were drawn from.
  const links = useMemo<ChunkPathLinks | null>(
    () => (key ? { linkable, files: new Set(compactFileLinks ? paths.filter((path) => stat(path)?.kind === "file") : []), asked: new Map() } : null),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [key, compactFileLinks],
  );
  const rehypePlugins = useMemo(() => pluginsWith(links ? [rehypePathLinks(links.linkable, (path) => links.files.has(path))] : []), [pluginsWith, links]);
  const urlTransform = sharePreview ? sharePreviewUrl : !outward && (mid || openFile) ? machineMarkdownUrl : markdownUrl;
  const chunks = prepared.chunks;
  const fallback = fadeFallback && cacheOn
    ? <ReactMarkdown remarkPlugins={remarkPlugins} rehypePlugins={rehypePlugins} components={components} urlTransform={urlTransform}>{md}</ReactMarkdown>
    : undefined;
  return (
    <HighlightWanted.Provider value={fenced && inBlock}>
      <ReplyPicturesContext.Provider value={picturesContext}>
      <ReplyStreaming.Provider value={Boolean(streaming)}>
      <div
        className={`prose-j ${small ? "prose-sm" : ""} ${compact ? "prose-compact" : ""}`}
        onClick={(e) => {
          if (sharePreview) return;
          const el = e.target instanceof Element ? e.target.closest("code") : null;
          if (!el || el.closest("pre, a, button")) return;
          const sel = document.getSelection();
          if (sel && !sel.isCollapsed) return;
          const text = el.textContent?.trim();
          if (!text) return;
          void copyText(text).then((ok) => {
            if (ok) toast(t("ui-atoms.copied"), "ok");
          });
        }}
      >
        {chunks ? (
          chunks.map((c, index) => (
            <StreamChunk key={c.start} start={c.start} content={c.content} remarkPlugins={remarkPlugins} rehypePlugins={pluginsWith} links={links} components={components} urlTransform={urlTransform} fade={wordFade} plain={Boolean(wordFade && !streaming)} wholeDocument={chunks.length === 1} streaming={Boolean(streaming)} sealed={index < chunks.length - 1} pendingCard={index === chunks.length - 1 ? pendingCard : undefined} />
          ))
        ) : cacheOn ? (
          <FinishedMarkdown
            text={text}
            small={small}
            compact={compact}
            lineBreaks={Boolean(lineBreaks)}
            sharePreview={Boolean(sharePreview)}
            mid={mid}
            cwd={cwd}
            ro={ro}
            outward={Boolean(outward)}
            openFile={Boolean(openFile)}
            over={over}
            components={components}
            urlTransform={urlTransform}
            highlightPlugin={highlight}
            imagesPlugin={(images ?? null) as unknown as Pluggable | null}
            wantsAgentEmbed={wantsAgentEmbed}
            fallback={fallback}
            onTreeReady={fadeOnce ? setFadeReadyText : undefined}
          />
        ) : (
          <ReactMarkdown remarkPlugins={remarkPlugins} rehypePlugins={rehypePlugins} components={components} urlTransform={urlTransform}>
            {md}
          </ReactMarkdown>
        )}
      </div>
      </ReplyStreaming.Provider>
      </ReplyPicturesContext.Provider>
    </HighlightWanted.Provider>
  );
}

/** What links and pictures read as they are drawn without following it: the hub's addresses and whether Lark is on, known
 *  from its hello on. What is kept from an earlier render is drawn again when this changes. */
const linkedHub = () => `${larkOn()} ${currentHubAddresses().map((a) => a.origin + a.base).join(" ")}`;

type FinishedMarkdownProps = {
  text: string;
  small?: boolean;
  compact?: boolean;
  lineBreaks: boolean;
  sharePreview: boolean;
  mid?: string;
  cwd?: string;
  ro: boolean;
  outward: boolean;
  openFile: boolean;
  over: React.ContextType<typeof MarkdownOverride>;
  components: Components;
  urlTransform: UrlTransform;
  highlightPlugin: Pluggable | null;
  imagesPlugin: Pluggable | null;
  wantsAgentEmbed: boolean;
  /** Rich main-thread Markdown to keep drawn while the first worker compile of this text is pending. */
  fallback?: ReactElement;
  /** Told once a compiled tree for the current text has rendered, so the caller can drop its fallback work. */
  onTreeReady?: (text: string) => void;
};

/** A finished Markdown block: compiled to the render IR in the lazy worker (or synchronously when there is no Worker),
 *  cached in markdown-cache.ts, and drawn here with the lightweight pure renderer (markdown-render.ts). A remount finds
 *  the compiled tree and its preprocessing answer synchronously in the cache and draws immediately without flicker. */
function FinishedMarkdown({
  text,
  small,
  compact,
  lineBreaks,
  sharePreview,
  mid,
  cwd,
  ro,
  outward,
  openFile,
  over,
  components,
  urlTransform,
  highlightPlugin,
  imagesPlugin,
  wantsAgentEmbed,
  fallback,
  onTreeReady,
}: FinishedMarkdownProps) {
  const [worker] = useState(() => markdownWorkerSupported());
  // The last rendered tree for this exact text: a compile-key change (path links, plugin state) keeps it on screen
  // until the new compile lands, and a text change drops it at once.
  const lastTreeRef = useRef<{ text: string; tree: RenderRoot } | null>(null);
  if (lastTreeRef.current && lastTreeRef.current.text !== text) lastTreeRef.current = null;
  const prepKey = markdownPrepKey(text, lineBreaks, sharePreview);
  let prepared = getPreparedMarkdown(prepKey);
  let fallbackPrepared: ReturnType<typeof prepareMarkdown> | undefined;
  if (!worker && !prepared) {
    fallbackPrepared = prepareMarkdown(text, { lineBreaks, sharePreview });
    prepared = rememberPreparedMarkdown(prepKey, { paths: fallbackPrepared.paths, hasMath: fallbackPrepared.hasMath });
  }
  const paths = useMemo(() => {
    if (sharePreview || !mid || !prepared) return [];
    return prepared.paths.filter((path) => !path.startsWith("/") || !sessionTarget(linkRoute(path)));
  }, [sharePreview, mid, prepared]);
  const { linkable, key, stat } = usePathLinks(sharePreview ? undefined : mid, cwd, paths);
  // The worker runs KaTeX itself (katex: auto); the fallback waits for the main-thread rehype-katex plugin as before.
  const hasMathHere = Boolean(prepared?.hasMath);
  const katexPlugin = useMath(!worker && hasMathHere);
  useKatexStyle(worker && hasMathHere);
  const linkablePaths = useMemo(() => (key ? paths.filter((path) => linkable(path)) : []), [key, paths, linkable]);
  const shortenPaths = useMemo(() => (key ? paths.filter((path) => stat(path)?.kind === "file") : []), [key, paths, stat]);
  const imagesMode: "" | "web" | "local" = imagesPlugin ? (mid ? "local" : "web") : "";
  const pluginKey = `${sharePreview ? "sharePreview" : ""}|${lineBreaks ? "lineBreaks" : ""}|${outward ? "outward" : ""}|${openFile ? "file" : ""}|${worker ? "katex:auto" : katexPlugin ? "katex" : ""}|${highlightPlugin ? "highlight" : ""}|${imagesMode ? (mid ? "images:local" : "images") : ""}|${wantsAgentEmbed ? "agent-embed" : ""}|${mid && ro ? "ro" : ""}|${key}${over ? over.key : ""}`;
  const compileKey = markdownKey(text, pluginKey, sharePreview ? undefined : mid, sharePreview ? undefined : cwd);
  const cachedTree = getCompiledMarkdown(compileKey);
  const [asyncState, setAsyncState] = useState<{ key: string; tree: RenderRoot } | null>(null);
  const liveTree = cachedTree ?? (asyncState?.key === compileKey ? asyncState.tree : undefined);
  const request = (): MarkdownCompileRequest => ({
    source: text,
    lineBreaks,
    sharePreview,
    katex: worker ? true : Boolean(katexPlugin),
    highlight: Boolean(highlightPlugin),
    images: imagesMode,
    agentEmbeds: wantsAgentEmbed,
    linkable: linkablePaths,
    shorten: shortenPaths,
  });
  const finalize = (tree: RenderRoot): RenderRoot => (over ? applyOverrideRehype(tree, over.rehype, text) : tree);
  let syncTree: RenderRoot | undefined;
  if (!worker && !liveTree) {
    const result = compileMarkdownSync(request(), {
      katex: katexPlugin,
      highlight: highlightPlugin,
      images: imagesPlugin,
    }, fallbackPrepared);
    syncTree = rememberCompiledMarkdown(compileKey, finalize(result.tree));
  }
  const needsCompile = worker && !liveTree;
  useEffect(() => {
    if (!needsCompile) return;
    const controller = new AbortController();
    void compileInWorker(request(), controller.signal).then(
      (result) => {
        // A finished result is kept even if the block unmounted (or moved on) as it arrived, so a remount is cached.
        rememberPreparedMarkdown(prepKey, { paths: result.paths, hasMath: result.hasMath });
        const tree = rememberCompiledMarkdown(compileKey, finalize(result.tree));
        if (!controller.signal.aborted) setAsyncState({ key: compileKey, tree });
      },
      () => {
        // Aborted (unmount or a newer key), or the client's own main-thread fallback failed: stay on the placeholder.
      },
    );
    return () => controller.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [needsCompile, compileKey, prepKey, text, lineBreaks, sharePreview, imagesMode, wantsAgentEmbed, highlightPlugin, over, mid, cwd, worker]);
  const freshTree = liveTree ?? syncTree;
  const tree = freshTree ?? lastTreeRef.current?.tree;
  if (freshTree) lastTreeRef.current = { text, tree: freshTree };
  useEffect(() => {
    if (freshTree) onTreeReady?.(text);
  }, [freshTree, text, onTreeReady]);
  const hub = linkedHub();
  // A path answer or a plugin load renders this block again while the tree on screen stays the same: with the same
  // elements React skips what is in it.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const drawn = useMemo(() => (tree ? renderMarkdown(tree, components, urlTransform) : null), [tree, components, urlTransform, hub]);
  if (tree) return drawn;
  if (fallback) return fallback;
  return <MarkdownText text={text} small={small} compact={compact} />;
}

// remark-cjk-friendly: **bold** right next to full-width CJK punctuation is still emphasis (CommonMark's flanking rules miss it).
const REMARK: PluggableList = [remarkGfm, remarkMath, remarkCjkFriendly];
const REMARK_LINES: PluggableList = [...REMARK, remarkSoftBreaks];
// Preview media and cards stay inert in both modes. Keep separate remark lists because the finished
// Markdown cache uses their identity to distinguish trees with different link policies.
const PUBLIC_PREVIEW = {
  components: SHARE_PREVIEW_COMPONENTS,
  sharePreviewUrl,
  REMARK_SHARE_PREVIEW: [remarkGfm, remarkCjkFriendly] as PluggableList,
};
const DRAFT_PREVIEW = {
  components: { ...SHARE_PREVIEW_COMPONENTS, a: markdownAnchor(true) } satisfies Components,
  sharePreviewUrl: markdownUrl,
  REMARK_SHARE_PREVIEW: [...PUBLIC_PREVIEW.REMARK_SHARE_PREVIEW],
};

/**
 * The message's fade timeline: while it streams (a fresh one per stream), or for a block that arrived whole until its
 * last word has faded in (`once`, at mount only), after which it renders plain. Null: no fade.
 * A block drawn again (the stream it ends, an earlier mount of the same block: wordFade.ts shownBefore) takes over that
 * timeline: words already in stay in, and a block that is all in is plain from the start. The swap back to plain waits
 * for an idle moment and is a transition: it re-renders the whole block, and typing goes first.
 */
function useWordFade(streaming: boolean, once: boolean, text: string): WordFadeState | null {
  const [before] = useState(() => (once && !streaming ? shownBefore(text) : null));
  const [fadingOnce, setFadingOnce] = useState(once && !before?.done);
  const ref = useRef<WordFadeState | null>(null);
  if (!streaming && !(once && fadingOnce)) ref.current = null;
  else ref.current ??= (!streaming && before?.state) || createWordFadeState();
  if (ref.current) rememberShown(text, ref.current);
  useEffect(() => {
    if (streaming || !once || !fadingOnce || !ref.current) return;
    // after the commit: every word is on the timeline by now
    let cancelIdle = () => {};
    const t = window.setTimeout(() => {
      cancelIdle = whenIdle(() => startTransition(() => setFadingOnce(false)));
    }, remainingMs(ref.current) + 32);
    return () => {
      clearTimeout(t);
      cancelIdle();
    };
  }, [streaming, once, fadingOnce, text]);
  return ref.current;
}
