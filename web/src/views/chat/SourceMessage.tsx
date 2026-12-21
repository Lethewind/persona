import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { lazy, Suspense, useId, useMemo } from "react";
import { replaceContextBlocks } from "../../lib/compatibility";
import { injectedOf } from "../../lib/injected";
import { inboxForwardFallback, isRelayContext, sourceLabel } from "../../lib/message-source";
import { plainMarkdown } from "../../lib/plain-markdown";
import { parseUserText } from "../../lib/turns";
import type { UserMessage } from "../../lib/turns";
import { getState } from "../../lib/store";
import { navigate } from "../../lib/router";
import { conversationPage } from "../../lib/conversation-page";
import { clock } from "../../lib/format";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { CollaborationHeader, ROLE_ACTIVITY_SURFACE, roleActivityBinding } from "./CollaborationHeader";
import { readSupervisionPrompt, supervisionFallbackText, type SupervisionPrompt } from "./supervision-prompt";
import { supervisionTriggerLabel } from "./supervision-trigger";
import { DisclosureButton } from "../../ui/Disclosure";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { useClamped } from "../../ui/use-clamped";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { useFullText } from "./FullText";
import { keepLineBreaks } from "../shell/chat/Messages";
import { useReveal } from "./search-reveal";
import { AttachedPhotos } from "./LazyPhotos";
import { LazyFileCards } from "./LazyFileCards";
import { Thumb } from "./Steps";
import { ContextGroup } from "./ContextGroup";
import { hasSystemEventSummary } from "./system-event-summary";

export type SourceProps = {
  msg: UserMessage;
  mid: string;
  sid: string;
  roleActivity?: { live: boolean; failed: boolean; launcher?: string; model?: string };
};

/** A folded text's last line fading (the class LinkPanel's fold already ships, so it costs the first screen nothing). */
export const FADE = "[mask-image:linear-gradient(to_bottom,black_70%,transparent)]";

// Keep the scheduled-task disclosure and system-event summary card off the startup path.
const ScheduledTaskMessage = lazy(() => import("./ScheduledTaskMessage"));
const SystemEventSummaryText = lazy(() => import("./SystemEventSummaryCard"));
const SupervisionInput = lazy(() => import("./SupervisionInput"));

/** Opens the conversation a relayed message came from (#23779). The lookup happens on press, not on every store
 *  change: first a session row with that id on any computer (the page names its machine), then the assistant's own
 *  main conversation when the id is it, and finally the plain Persona page of that id (the page asks the hub for the
 *  exact row, as conversationPage documents). */
export function openSourceConversation(conversationId: string): void {
  if (!conversationId) return;
  const state = getState();
  const row = [...Object.values(state.sessions).flat(), ...state.sessionSummaries].find((s) => s.session_id === conversationId);
  if (row) {
    // The row is the authoritative location of the source conversation; name its computer so the page opens the
    // exact row even in a single-manager roster (conversationPage otherwise drops the machine for the plain route).
    navigate(conversationPage(conversationId, row.machine_id || undefined, row.manager, undefined, Boolean(row.machine_id)));
    return;
  }
  if (state.assistant?.main === conversationId) {
    navigate({ name: "persona", sid: conversationId });
    return;
  }
  navigate({ name: "persona", sid: conversationId });
}

/** Every item a source message owns, so a search hit opens the disclosure that actually holds it. */
export function sourceItemIds(msg: UserMessage): string[] {
  return msg.rawInput?.length ? msg.rawInput.map((item) => item.id) : [msg.id, ...msg.images.map((item) => item.id)];
}

/** Relayed words and automatic inputs are sources in one chat, never participants or user bubbles. */
export function SourceMessage(props: SourceProps) {
  if (props.msg.source?.kind === "scheduled_task") {
    return <Suspense fallback={<div className="h-24" aria-hidden="true" />}><ScheduledTaskMessage {...props} /></Suspense>;
  }
  if (props.msg.source?.kind === "supervision" && props.roleActivity) {
    return <SupervisionRoleActivity {...props} activity={props.roleActivity} />;
  }
  return <RelayedSourceMessage {...props} />;
}

function compactOneLine(raw: string): string {
  const firstLine = replaceContextBlocks(raw, () => "\n").split(/\r?\n/).find((line) => line.trim()) ?? "";
  return plainMarkdown(firstLine).replace(/^(?:🔔|⏰|📋|⚠️)\s*/u, "").trim();
}

function compactSourceSummary(
  msg: UserMessage,
  header: string,
  label: string,
  supervisionPrompt: SupervisionPrompt | undefined,
  rawSupervision: string,
): string {
  const kind = msg.source?.kind;
  let summary = "";
  if (kind === "supervision") {
    const task = supervisionPrompt?.tasks[0];
    if (supervisionPrompt && supervisionPrompt.count > 1) summary = t("chat-supervision.activity_tasks", { count: supervisionPrompt.count });
    else if (task) summary = task.signal === "review" ? t("chat-supervision.activity_review", { title: task.title }) : t("chat-supervision.activity_task", { title: task.title, signal: supervisionTriggerLabel(task) });
    else {
      const fb = supervisionFallbackText(rawSupervision);
      summary = compactOneLine(fb.title || fb.body);
    }
  } else if (msg.injected?.kind === "extension_event") {
    const candidate = compactOneLine(msg.injected.line || msg.injected.title || "");
    summary = candidate.startsWith(`${label} · `) ? candidate.slice(label.length + 3).trim() : candidate;
  } else if (kind === "patrol" || kind === "followup") {
    const line = compactOneLine(msg.injected?.line || "");
    summary = line && line.toLowerCase() !== label.toLowerCase() ? line : (!msg.promptHidden ? compactOneLine(msg.injected?.detail || msg.text) : line);
  } else if (kind === "notice") {
    if (!inboxForwardFallback(msg.text)) summary = compactOneLine(msg.injected?.line || msg.text);
  } else {
    summary = compactOneLine(msg.text);
  }
  if (!summary) return "";
  const lower = summary.toLowerCase();
  return lower === header.toLowerCase() || lower === label.toLowerCase() ? "" : summary;
}

/** The words of a supervision input without a reader for it, without the markup written for the model. */
function supervisionWords(text: string): string {
  const { title, body } = supervisionFallbackText(text);
  return [title, body].filter(Boolean).join("\n\n");
}

function SupervisionRoleActivity({ msg, mid, sid, activity }: SourceProps & { activity: NonNullable<SourceProps["roleActivity"]> }) {
  const { scope, manager } = useChatContext();
  const detail = useId();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const input = msg.injected?.detail || msg.rawInput?.find((item) => item.kind === "text")?.text || msg.text;
  const prompt = useMemo(() => readSupervisionPrompt(input), [input]);
  const task = prompt?.tasks[0];
  const rpgIcons = useRpgRoleIcons();
  const builtInName = t("chat-messages.source_supervision");
  const role = useCollaborationRole(true, { handle: "supervise", builtInName, engine: activity.launcher }, manager);
  // A stored digest may list only its first tasks: the title counts them all.
  const title = prompt && prompt.count > 1 ? t("chat-supervision.activity_tasks", { count: prompt.count })
    : task ? (task.signal === "review" ? t("chat-supervision.activity_review", { title: task.title })
      : t("chat-supervision.activity_task", { title: task.title, signal: supervisionTriggerLabel(task) }))
    : t("chat-supervision.activity_title");
  const conversation = msg.source?.conversation_id;
  const contexts = msg.contexts.filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const ids = sourceItemIds(msg);
  useReveal(scope, ids, () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  return <section className={cx("min-w-0 overflow-hidden", ROLE_ACTIVITY_SURFACE)} data-role-activity-card data-message-source="supervision" data-items={ids.join(" ")}>
    <CollaborationHeader leading={rpgIcons && <rpgIcons.RpgRoleIcon role="watcher-eye" size={26} decorative />} kind="role" roleActivity name={role.name} title={title} running={activity.live} failed={activity.failed}
      binding={roleActivityBinding(role.engine, activity.model)} meta={clock(msg.ts)} open={open} controls={detail} onToggle={() => setOpen((value) => !value)} />
    <div id={detail} hidden={!open} className="flex min-w-0 flex-col gap-2 border-t border-line px-3.5 py-2.5">
      {open && <>
        <Suspense fallback={null}>
          {prompt || msg.rawInput?.length ? <SupervisionInput embedded items={msg.rawInput ?? []} mid={mid} sid={sid}
            prompt={msg.rawInput?.some((item) => item.full_size) ? undefined : prompt} />
            : <MarkdownOnDemand text={keepLineBreaks(supervisionWords(input || msg.injected?.line || ""))} mid={mid} small />}
        </Suspense>
        {conversation && <button type="button" className="self-start text-label text-accent-ink hover:underline"
          onClick={() => openSourceConversation(conversation)}>{t("chat-messages.open_source_conversation", { name: role.name ?? builtInName })}</button>}
        {contexts.length > 0 && <ContextGroup contexts={contexts} align="start" />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
      </>}
    </div>
  </section>;
}

function RelayedSourceMessage({ msg, mid, sid }: SourceProps) {
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const source = msg.source!;
  const promoted = msg.promotedRelay === true;
  const compactAutomated = msg.compactAutomated === true;
  const collapsed = promoted && !open;
  const detail = useId();
  const ids = sourceItemIds(msg);
  const extEvent = msg.injected?.kind === "extension_event";
  const reveal = msg.revealInput === true;
  const cut = (!msg.injected || promoted || reveal) && !(compactAutomated && extEvent) ? msg.rawInput?.find((item) => item.kind === "text" && item.full_size) : undefined;
  const full = useFullText(cut, mid, sid);
  const original = full.text || ((promoted || reveal) && msg.injected && !msg.injected.detail && !extEvent ? msg.rawInput?.[0]?.text : undefined);
  const parsed = !collapsed && original ? parseUserText(original) : undefined;
  const rawTexts = reveal && msg.rawInput && msg.rawInput.length > 1 ? msg.rawInput.filter((item) => item.kind === "text") : undefined;
  const coalescedPrompt = rawTexts && rawTexts.length > 1
    ? rawTexts.map((item) => {
      const inj = injectedOf(item);
      return inj?.detail || parseUserText(item.text ?? "").text || inj?.line || item.text || "";
    }).filter(Boolean).join("\n\n")
    : undefined;
  // A folded scheduled prompt stays hidden in its trace. Promoted sources and Background Activity drawer disclose their original on request.
  const prompt = msg.promptHidden && !promoted && !reveal ? undefined : (coalescedPrompt || msg.injected?.detail);
  const text = collapsed ? "" : compactAutomated && extEvent ? (msg.injected?.detail || msg.injected?.line || "") : coalescedPrompt || parsed?.text || (prompt || (msg.injected?.line ?? msg.text));
  const hasSummary = !promoted && hasSystemEventSummary(text);
  // folded, the words are clamped to three whole lines (line-clamp counts them across the Markdown's paragraphs; a
  // height cut halved one, #23466); past them (measured, or by their length before a layout) the shared fold's "Show
  // full text" goes under them and the last line fades (DESIGN_SYSTEM 3.10.1). Both classes already ship (first screen).
  const clamp = useClamped<HTMLDivElement>(open || hasSummary, "y", text);
  const long = !hasSummary && (clamp.cut || text.length > 180 || text.split("\n").length > 3);
  useReveal(scope, ids, () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  const label = sourceLabel(promoted && !source.title && msg.injected?.title ? { ...source, title: msg.injected.title } : source);
  const role = source.kind === "supervision";
  const rpgIcons = useRpgRoleIcons();
  const fallback = promoted && source.kind === "notice" && inboxForwardFallback(msg.text);
  const header = role ? `@${label}` : fallback ? `${t("assistant-tasks.inbox_forward_status_fallback")} · ${label}` : label;
  const rawSupervision = compactAutomated && role ? (msg.injected?.detail || msg.rawInput?.find((item) => item.kind === "text")?.text || msg.text) : "";
  const supervisionPrompt = useMemo(() => (compactAutomated && role ? readSupervisionPrompt(rawSupervision) : undefined), [compactAutomated, role, rawSupervision]);
  const compactSummary = useMemo(
    () => (compactAutomated ? compactSourceSummary(msg, header, label, supervisionPrompt, rawSupervision) : ""),
    [compactAutomated, msg, header, label, supervisionPrompt, rawSupervision],
  );
  const headerClass = cx("chat-source-label", role && "text-accent-ink", promoted && "min-w-0", compactSummary && "shrink-0 max-w-[45%]");
  const contexts = (parsed?.contexts ?? msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  const extTone = msg.injected?.state === "critical" ? "text-red" : msg.injected?.state === "warning" ? "text-accent" : "text-ink-3";
  const leadIcon = role && rpgIcons ? <rpgIcons.RpgRoleIcon role="watcher-eye" size={26} decorative />
    : compactAutomated && (source.kind === "patrol" || source.kind === "followup") ? <Icon name="clock" size={12} className="shrink-0 text-ink-3" />
    : compactAutomated && source.kind === "extension" ? <Icon name={msg.injected?.state === "critical" || msg.injected?.state === "warning" ? "warning" : "extension"} size={12} className={cx("shrink-0", extTone)} />
    : compactAutomated && source.kind === "notice" ? <Icon name="info" size={12} className="shrink-0 text-ink-3" />
    : null;
  const caption = leadIcon ? <span className="inline-flex min-w-0 items-center gap-1.5">{leadIcon}<span className="min-w-0 truncate">{header}</span></span> : header;
  const sourceHeader = (!msg.continuedSource || promoted) && (source.conversation_id ? (
    <button
      type="button"
      data-source-conversation-open={source.conversation_id}
      className={cx(headerClass, "chat-source-label-button")}
      title={t("chat-messages.open_source_conversation", { name: label })}
      aria-label={t("chat-messages.open_source_conversation", { name: label })}
      onClick={() => openSourceConversation(source.conversation_id!)}
    >
      {caption}
    </button>
  ) : <span className={headerClass} title={header}>{caption}</span>);
  const toggleExpanded = () => {
    if (!open && promoted && cut) void full.getText().catch(() => {});
    setOpen((value) => !value);
  };
  const toggle = (long || promoted) && <DisclosureButton kind="full" open={open}
    className={promoted ? "ml-auto shrink-0 whitespace-nowrap" : "-ml-2"} controls={promoted ? detail : undefined}
    onToggle={toggleExpanded} />;
  return (
    <div className={cx("chat-source", promoted && "py-1.5")} data-message-source={source.kind} data-compact-automated={compactAutomated ? "true" : undefined} data-source-conversation={source.conversation_id} data-items={ids.join(" ")}>
      {promoted ? (
        <div className="flex w-full min-w-0 items-center gap-2">
          {sourceHeader}
          {compactSummary && <span data-compact-summary className="min-w-0 flex-1 truncate text-[length:var(--chat-secondary)] text-ink-3" title={compactSummary}>{compactSummary}</span>}
          {compactAutomated && msg.ts && <span className="shrink-0 tabular-nums text-[length:var(--chat-secondary)] text-ink-3 max-sm:hidden">{clock(msg.ts)}</span>}
          {toggle}
        </div>
      ) : sourceHeader}
      {collapsed && <div id={detail} hidden />}
      {!collapsed && <div id={promoted ? detail : undefined} ref={clamp.ref} className={cx("chat-source-body", !open && !hasSummary && "line-clamp-3", !open && !hasSummary && clamp.cut && FADE)} data-source-folded={long && !open || undefined}>
        {compactAutomated && role ? (
          <Suspense fallback={null}>
            {supervisionPrompt || msg.rawInput?.length ? (
              <SupervisionInput embedded items={msg.rawInput ?? []} mid={mid} sid={sid}
                prompt={msg.rawInput?.some((item) => item.full_size) ? undefined : supervisionPrompt} />
            ) : (
              <MarkdownOnDemand text={keepLineBreaks(supervisionWords(rawSupervision || msg.injected?.line || ""))} mid={mid} small />
            )}
          </Suspense>
        ) : hasSummary ? (
          <Suspense fallback={<div className="h-16" aria-hidden="true" />}>
            <SystemEventSummaryText text={text} mid={mid} />
          </Suspense>
        ) : (
          <MarkdownOnDemand text={keepLineBreaks(text)} mid={mid} small />
        )}
      </div>}
      {!promoted && toggle}
      {!collapsed && <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} align="start" />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {full.more}
      </>}
    </div>
  );
}
