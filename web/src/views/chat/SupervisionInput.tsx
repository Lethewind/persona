import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { lazy, Suspense, useMemo, type ReactNode } from "react";
import { t } from "../../i18n";
import { useDirectionName } from "../../lib/direction-names";
import { injectedOf } from "../../lib/injected";
import { clickLink, linkHref } from "../../lib/link-more";
import { sameManager, useLinkManager } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Item, Machine } from "../../lib/types";
import { Markdown } from "../../ui/Markdown";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { useFullText } from "./FullText";
import { Thumb } from "./Steps";
import { shortenBareLinks } from "./short-links";
import { readSupervisionPrompt, supervisionFallbackText, type SupervisionPrompt, type SupervisionTask } from "./supervision-prompt";
import { supervisionTriggerLabel } from "./supervision-trigger";
import { hasSystemEventSummary, splitSystemEventSummaries } from "./system-event-summary";

const SystemEventSummaryText = lazy(() => import("./SystemEventSummaryCard"));

const FALLBACK_ORIGIN = /^Agent System Context Initialization$/i;

function displayOrigin(name: string | undefined, id: string): string | undefined {
  const title = name?.trim();
  return title && !FALLBACK_ORIGIN.test(title) && title !== id && title !== id.slice(0, 8) ? title : undefined;
}

const currentHubURL = (route: Route) => new URL(href(route), location.origin).href;
const LINK_STYLE = "touch-hit hover:underline decoration-line underline-offset-2 [overflow-wrap:anywhere]";

function SummaryLink({ url, className, children }: { url?: string; className?: string; children: ReactNode }) {
  const manager = useLinkManager();
  const resolved = url ? linkHref(url) : undefined;
  if (!url || !resolved) return children;
  return <a className={cx(LINK_STYLE, className)} href={resolved} target="_blank" rel="noopener noreferrer" onClick={(e) => clickLink(e, url, undefined, manager)}>{children}</a>;
}

function matchingMachines(machines: Machine[], name: string | undefined, manager: string | undefined): Machine[] {
  if (!name) return [];
  return machines.filter((m) => sameManager(m.manager, manager) && (m.id === name || m.name === name));
}

function TaskSummary({ task, sid, embedded }: { task: SupervisionTask; sid: string; embedded: boolean }) {
  const rpgIcons = useRpgRoleIcons();
  const manager = useLinkManager();
  const machines = useStore((s) => s.machines);
  const agents = useStore((s) => s.todos.find((todo) => todo.id === task.id && sameManager(todo.manager, manager))?.agents);
  const origin = task.origin?.id === sid ? undefined : task.origin;
  const direction = useDirectionName(origin?.id ?? "");
  const sourceName = origin && (displayOrigin(direction, origin.id) ?? displayOrigin(origin.title, origin.id));
  const sourceURL = origin && (origin.url ?? currentHubURL({ name: "persona", sid: origin.id, manager }));
  const taskURL = task.url ?? (task.id ? currentHubURL({ name: "todos", id: task.id, manager }) : undefined);

  const computers = matchingMachines(machines, task.machine, manager);
  const session = task.session;
  const linked = session ? agents?.filter((a) =>
    (a.session_id === session || (session.length >= 8 && a.session_id.startsWith(session))) &&
    (!computers.length || computers.some((m) => m.id === a.machine_id))) : undefined;
  const agent = linked?.length === 1 ? linked[0] : undefined;
  const computer = agent ? machines.find((m) => m.id === agent.machine_id) : computers.length === 1 ? computers[0] : undefined;
  const mid = agent?.machine_id ?? computer?.id;
  const route: Route | undefined = mid && session ? { name: "session", mid, sid: agent?.session_id ?? session } : undefined;
  const machine = computer?.name ?? task.machine;

  return (
    <section className={cx("flex min-w-0 flex-col", embedded ? "gap-1.5 py-2.5 first:pt-0 last:pb-0"
      : "gap-2.5 rounded-card bg-inset px-3.5 py-3 shadow-hairline")} data-supervision-task>
      <header className={cx("flex min-w-0 flex-col gap-1", !embedded && task.sections.length > 0 && "border-b border-line pb-2.5")}>
        <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 [overflow-wrap:anywhere]">
          <div className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-1">
            <h3 className="flex min-w-0 items-start gap-2 font-semibold text-ink">
              {rpgIcons ? <rpgIcons.RpgRoleIcon role="watcher-eye" size={22} decorative /> : !embedded && <span aria-hidden="true" className="mt-[0.45em] size-1.5 shrink-0 rounded-full bg-ink-3" />}
              <span className="min-w-0 self-baseline"><SummaryLink url={taskURL}>{task.title}</SummaryLink></span>
            </h3>
            <span className="inline-flex min-w-0 items-baseline gap-1">
              <span aria-hidden="true" className={cx("text-[length:var(--chat-secondary)] text-ink-3", !embedded && "hidden sm:inline")}>·</span>
              <span className="text-[length:var(--chat-secondary)] text-ink-3">{supervisionTriggerLabel(task)}</span>
            </span>
          </div>
          {(machine || route) && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
              {machine && <span className="text-[length:var(--chat-secondary)] text-ink-3">{machine}</span>}
              {route && (
                <a className="touch-hit inline-flex items-center gap-0.5 whitespace-nowrap text-[length:var(--chat-secondary)] text-ink-2 transition-colors hover:text-ink motion-reduce:transition-none" href={href(route)} onClick={(e) => onLinkClick(e, route)}>
                  {t("chat-supervision.open_session")}
                  <Icon name="chevronRight" size={12} />
                </a>
              )}
            </div>
          )}
        </div>
        {sourceURL && (
          <div>
            <SummaryLink url={sourceURL} className="text-[length:var(--chat-secondary)] text-ink-3 hover:text-ink-2">
              {sourceName ? t("chat-messages.from", { name: sourceName }) : t("chat-supervision.source")}
            </SummaryLink>
          </div>
        )}
      </header>
      {task.sections.length > 0 && (
        <div className={cx("flex min-w-0 flex-col", embedded ? "gap-1.5" : "gap-3")}>
          {task.sections.map(({ kind, text }, i) => (
            <div className={cx("min-w-0 [overflow-wrap:anywhere]", i > 0 && (embedded ? "border-t border-line pt-1.5" : "border-t border-line/60 pt-2.5"))} key={i} data-supervision-section={kind}>
              {(i > 0 || kind !== "report") && (
                <p className="mb-1 text-[length:var(--chat-secondary)] font-medium text-ink-3">{t(`chat-supervision.section_${kind}`)}</p>
              )}
              <Markdown text={text} small compact lineBreaks />
            </div>
          ))}
        </div>
      )}
    </section>
  );
}

function SupervisionTasks({ prompt, sid, embedded }: { prompt: SupervisionPrompt; sid: string; embedded: boolean }) {
  const { tasks, count, stored } = prompt;
  const linked = tasks.some((task) => task.id || task.url);
  return <div className={cx("flex min-w-0 flex-col", embedded ? "divide-y divide-line" : "gap-2")} data-supervision-summary>
    {tasks.map((task, i) => <TaskSummary key={i} task={task} sid={sid} embedded={embedded} />)}
    {stored && (
      // Only the digest's start reached this conversation; the whole of it is kept on the server.
      <div className={cx("flex min-w-0 flex-col gap-0.5 text-[length:var(--chat-secondary)] text-ink-3 [overflow-wrap:anywhere]", embedded && "pt-2.5")} data-supervision-stored>
        {count > tasks.length && <p>{t("chat-supervision.stored_more", { count: count - tasks.length })}</p>}
        <p>{t(linked ? "chat-supervision.stored_note" : "chat-supervision.stored_note_plain")}</p>
      </div>
    )}
  </div>;
}

/** A supervision digest no reader understands, as words: its title once, its text, any stored summary as a card,
 *  and never a context block or marker written for the model. */
function SupervisionWords({ text, mid, embedded }: { text: string; mid: string; embedded: boolean }) {
  const { title, body } = useMemo(() => supervisionFallbackText(text), [text]);
  const summaries = useMemo(() => hasSystemEventSummary(body) ? splitSystemEventSummaries(body) : undefined, [body]);
  const repeated = summaries?.some((part) => part.kind === "summary" && part.summary.title === title);
  return (
    <div className={cx("flex min-w-0 flex-col gap-1.5 [overflow-wrap:anywhere]", !embedded && !summaries && "rounded-card bg-inset p-3")} data-supervision-words>
      {title && !repeated && <p className="text-[length:var(--chat-secondary)] font-medium text-ink">{title}</p>}
      {summaries ? (
        <Suspense fallback={<div className="h-16" aria-hidden="true" />}>
          <SystemEventSummaryText text={body} mid={mid} excerptMarkdown={shortenBareLinks} />
        </Suspense>
      ) : body && <Markdown text={shortenBareLinks(body)} mid={mid} small compact lineBreaks />}
    </div>
  );
}

function TraceText({ item, mid, sid, embedded }: { item: Item; mid: string; sid: string; embedded: boolean }) {
  const full = useFullText(item, mid, sid);
  const supervision = embedded || injectedOf(item)?.state === "supervise" || item.source?.kind === "supervision";
  const prompt = useMemo(() => supervision ? readSupervisionPrompt(full.text) : undefined, [supervision, full.text]);
  const hasSummary = !supervision && hasSystemEventSummary(full.text);
  return (
    <div className="flex min-w-0 flex-col gap-1" data-items={item.id}>
      {prompt ? (
        <SupervisionTasks prompt={prompt} sid={sid} embedded={embedded} />
      ) : supervision ? <>
        <SupervisionWords text={full.text} mid={mid} embedded={embedded} />
        {full.more}
      </> : hasSummary ? <>
        <span className="text-[length:var(--chat-secondary)] text-ink-3">{t("chat-lines.supervision_input")}</span>
        <Suspense fallback={<div className="h-16" aria-hidden="true" />}>
          <SystemEventSummaryText text={full.text} mid={mid} />
        </Suspense>
        {full.more}
      </> : <>
        <span className="text-[length:var(--chat-secondary)] text-ink-3">{t("chat-lines.supervision_input")}</span>
        <pre className={cx("text-[length:var(--chat-secondary)] whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]", !embedded && "rounded-card bg-inset p-3")}>{full.text}</pre>
        {full.more}
      </>}
    </div>
  );
}

export default function SupervisionInput({ items, mid, sid, prompt, embedded = false }: {
  items: Item[];
  mid: string;
  sid: string;
  prompt?: SupervisionPrompt;
  embedded?: boolean;
}) {
  const text = items.filter((item) => item.kind !== "image" && (item.text?.trim() || item.full_size));
  return (
    <div className="flex min-w-0 flex-col gap-1" data-supervision-input>
      {prompt ? <SupervisionTasks prompt={prompt} sid={sid} embedded={embedded} />
        : text.length ? text.map((item) => <TraceText key={item.id} item={item} mid={mid} sid={sid} embedded={embedded} />)
        : items.filter((item) => item.kind === "image").map((item) => <Thumb key={item.id} item={item} mid={mid} sid={sid} />)}
    </div>
  );
}
