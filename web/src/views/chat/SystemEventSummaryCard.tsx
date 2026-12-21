import { useMemo } from "react";
import { t } from "../../i18n";
import { clickLink, linkHref } from "../../lib/link-more";
import { useLinkManager } from "../../lib/manager-choice";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import type { ContextLinkClick, ContextLinkProps } from "./ContextDetails";
import { keepLineBreaks } from "../shell/chat/Messages";
import { splitSystemEventSummaries, type SystemEventSummary } from "./system-event-summary";

export interface SystemEventSummaryTextProps extends ContextLinkProps {
  text: string;
  mid?: string;
  /** Keep surrounding non-JSON lines in plain pre-wrap text (for ContextDetails). */
  plain?: boolean;
  /** Draws each excerpt as Markdown after this rewrite (a supervision digest's lines, with short links). */
  excerptMarkdown?: (excerpt: string) => string;
}

function statusLabel(status: string): string {
  switch (status.toLowerCase()) {
    case "relayed":
      return t("chat-system-event.status_relayed");
    case "fyi":
      return t("chat-system-event.status_fyi");
    case "forwarded":
      return t("chat-system-event.status_forwarded");
    case "update":
      return t("chat-system-event.status_update");
    default:
      return status;
  }
}

function SummaryLinkView({
  url,
  title,
  manager,
  resolveHref,
  onClick,
}: {
  url: string;
  title?: string;
  manager: string | undefined;
  resolveHref: (url: string) => string | undefined;
  onClick: ContextLinkClick;
}) {
  const resolved = resolveHref(url);
  if (!resolved) return null;
  return (
    <a
      href={resolved}
      target="_blank"
      rel="noreferrer"
      onClick={(e) => onClick(e, url, title, manager)}
      className="flex w-fit max-w-full min-w-0 items-center gap-1 text-label text-accent hover:underline"
    >
      <Icon name="external" size={12} className="shrink-0" />
      <span className="min-w-0 truncate">{t("chat-system-event.open_link")}</span>
    </a>
  );
}

function DefaultSummaryLink({ url, title, resolveHref }: { url: string; title?: string; resolveHref?: (url: string) => string | undefined }) {
  const manager = useLinkManager();
  return <SummaryLinkView url={url} title={title} manager={manager} resolveHref={resolveHref ?? linkHref} onClick={clickLink} />;
}

function SystemEventCard({
  summary,
  mid,
  excerptMarkdown,
  linkManager,
  resolveLinkHref,
  onLinkClick,
}: { summary: SystemEventSummary } & Pick<SystemEventSummaryTextProps, "mid" | "excerptMarkdown"> & ContextLinkProps) {
  const title = summary.title || t("chat-system-event.untitled");
  const status = summary.status ? statusLabel(summary.status) : "";
  // A stored supervision digest names its source with the server's word for it; people know it by the role's name.
  const source = summary.source === "supervision" ? t("chat-messages.source_supervision") : summary.source;
  const controlledLink = onLinkClick !== undefined || linkManager !== undefined;
  return (
    <section
      className="flex w-full min-w-0 flex-col gap-1.5 rounded-card border border-line bg-surface px-3 py-2.5 text-ink-2 [overflow-wrap:anywhere]"
      data-system-event-summary={summary.eventId}
    >
      <header className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2 gap-y-1">
        <span className="min-w-0 text-[length:var(--chat-secondary)] font-medium text-ink [overflow-wrap:anywhere]">
          {title}
        </span>
        {status && (
          <span
            className="shrink-0 rounded-full bg-inset px-2 py-0.5 text-submeta font-medium text-ink-3"
            data-system-event-status
          >
            {status}
          </span>
        )}
      </header>
      {source && (
        <div className="min-w-0 text-label text-ink-3 [overflow-wrap:anywhere]" data-system-event-source>
          {t("chat-system-event.source", { source })}
        </div>
      )}
      {summary.excerpt && (excerptMarkdown ? (
        <div className="min-w-0 text-ink-2 [overflow-wrap:anywhere]" data-system-event-excerpt>
          <MarkdownOnDemand text={keepLineBreaks(excerptMarkdown(summary.excerpt))} mid={mid} small />
        </div>
      ) : (
        <div
          className="min-w-0 whitespace-pre-wrap text-[length:var(--chat-secondary)] leading-[1.55] text-ink-2 [overflow-wrap:anywhere]"
          data-system-event-excerpt
        >
          {summary.excerpt}
        </div>
      ))}
      {summary.url && (
        controlledLink ? (
          <SummaryLinkView
            url={summary.url}
            title={summary.title || undefined}
            manager={linkManager || undefined}
            resolveHref={resolveLinkHref ?? linkHref}
            onClick={onLinkClick ?? clickLink}
          />
        ) : (
          <DefaultSummaryLink url={summary.url} title={summary.title || undefined} resolveHref={resolveLinkHref} />
        )
      )}
      <p className="m-0 min-w-0 text-submeta leading-[1.45] text-ink-3" data-system-event-note>
        {t("chat-system-event.stored_on_hub")}
      </p>
    </section>
  );
}

export default function SystemEventSummaryText({
  text,
  mid,
  plain,
  excerptMarkdown,
  linkManager,
  resolveLinkHref,
  onLinkClick,
}: SystemEventSummaryTextProps) {
  const parts = useMemo(() => splitSystemEventSummaries(text), [text]);
  return (
    <div className="flex w-full min-w-0 flex-col gap-2" data-system-event-group>
      {parts.map((part, index) =>
        part.kind === "summary" ? (
          <SystemEventCard
            key={`${part.summary.eventId}:${index}`}
            summary={part.summary}
            mid={mid}
            excerptMarkdown={excerptMarkdown}
            linkManager={linkManager}
            resolveLinkHref={resolveLinkHref}
            onLinkClick={onLinkClick}
          />
        ) : plain ? (
          <div key={index} className="whitespace-pre-wrap text-tree-row leading-[1.6] text-ink-3 [overflow-wrap:anywhere]">
            {part.text}
          </div>
        ) : (
          <MarkdownOnDemand key={index} text={keepLineBreaks(part.text)} mid={mid} small />
        ),
      )}
    </div>
  );
}
