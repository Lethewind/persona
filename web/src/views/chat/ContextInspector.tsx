import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { segmentPreview, type buildContextInspector, type ContextSegment, type InspectorBucketKey } from "../../lib/context-inspector";
import { formatHitRate, type SessionInsights } from "../../lib/session-insights";
import { formatTokens, USAGE_COLOR } from "../../lib/tokens";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { useModalFocus } from "../../ui/overlay";

export const INSPECTOR_COLORS: Record<InspectorBucketKey, string> = {
  system_and_rules: USAGE_COLOR.cache_write,
  skills: "var(--hue-amber)",
  tools_and_mcp: USAGE_COLOR.cache_read,
  injections: USAGE_COLOR.in,
  turns_and_outputs: USAGE_COLOR.out,
  conversation: "var(--hue-purple)",
  tool_outputs: USAGE_COLOR.out,
};
export const inspectorColor = (key: InspectorBucketKey) => INSPECTOR_COLORS[key];
export const formatShare = (pct: number): string => {
  const clamped = Math.min(100, Math.max(0, Number.isFinite(pct) ? pct : 0));
  if (clamped > 0 && clamped < 0.5) return "<1%";
  return `${Math.round(clamped)}%`;
};
export const inspectorLabel = (key: InspectorBucketKey) =>
  key === "conversation" || key === "tool_outputs"
    ? t(`chat-sessioninsights.breakdown_${key}`)
    : t(`chat-sessioninsights.inspector_${key}`);

function segmentLabel(s: ContextSegment) {
  if (s.kind === "runtime") return t(s.id.startsWith("system") ? "chat-sessioninsights.inspector_prompt" : "chat-sessioninsights.inspector_builtin_tools");
  if (s.label === "skills" && !s.document && s.kind === "system") return t("chat-sessioninsights.inspector_skills");
  if (s.label?.startsWith("global ")) return t("chat-sessioninsights.inspector_global", { file: s.label.slice(7) });
  return s.label || t(`chat-sessioninsights.inspector_kind_${s.kind}`);
}

const history = (key: InspectorBucketKey) => key === "turns_and_outputs" || key === "conversation" || key === "tool_outputs";
const scopeLabel = (s: ContextSegment) => s.document ? t(`chat-sessioninsights.inspector_scope_${s.document.scope}`) : "";
const size = (tokens: number) => t("chat-sessioninsights.inspector_size", { tokens: formatTokens(tokens) });
const counts = (s: ContextSegment) => s.server && t("chat-sessioninsights.inspector_tool_counts", { eager: s.server.eager_tools, lazy: s.server.lazy_tools });

function Reader({ segment: s, onJumpToItem }: { segment: ContextSegment; onJumpToItem?: (id: string) => void }) {
  const { text, truncated } = segmentPreview(s);
  const server = s.server;
  const badge = scopeLabel(s) || (server ? t(server.configured_only ? "chat-sessioninsights.inspector_configured" : "chat-sessioninsights.inspector_tools_and_mcp")
    : s.flag !== "estimated" ? t(`chat-sessioninsights.inspector_label_${s.flag}`) : null);
  return <div className="mx-auto max-w-prose space-y-4 [overflow-wrap:anywhere]" data-inspector-payload>
    <div className="flex flex-wrap items-center gap-2 text-label text-ink-3">
      {badge && <span className="rounded-chip bg-hover-2 px-2 py-1">{badge}</span>}
      {s.tokens > 0 && <span className="tabular-nums">{size(s.tokens)}</span>}
      {s.itemId && onJumpToItem && <button type="button" onClick={() => onJumpToItem(s.itemId!)}
        className="ml-auto min-h-9 rounded-lg px-2 text-accent hover:bg-hover">{t("chat-sessioninsights.inspector_jump")}</button>}
    </div>
    <h3 className="text-card-title font-semibold">{segmentLabel(s)}</h3>
    {s.document?.description && <p className="leading-relaxed text-ink-2">{s.document.description}</p>}
    {server ? <>
      <p className="text-label text-ink-3">{server.configured_only ? t("chat-sessioninsights.inspector_configured_hint") : counts(s)}</p>
      {(["eager", "lazy"] as const).map(kind => {
        const names = server[`${kind}_tool_names`];
        if (!names?.length) return null;
        return <section key={kind} className="space-y-2">
          <h4 className="text-label font-medium text-ink-2">{t(`chat-sessioninsights.inspector_${kind}`)} · {names.length}</h4>
          <div className="flex flex-wrap gap-1.5">{names.map(name =>
            <code key={name} className="rounded-md bg-inset px-2 py-1 text-label">{name}</code>)}</div>
        </section>;
      })}
      <p className="text-label text-ink-3">{t("chat-sessioninsights.inspector_trim")}</p>
    </> : <>
      {s.kind === "tools" && <p className="text-label text-ink-3">{t("chat-sessioninsights.inspector_tools_missing")}</p>}
      {text ? <pre className="whitespace-pre-wrap font-sans leading-relaxed text-ink-2">{text}</pre>
        : <p className="text-ink-3">{t(s.kind === "runtime" ? "chat-sessioninsights.inspector_runtime_missing" : "chat-sessioninsights.inspector_payload_missing")}</p>}
      {truncated && <p className="text-label text-ink-3">{t("chat-sessioninsights.inspector_truncated")}</p>}
    </>}
  </div>;
}

export function ContextInspector({ data, selected, title, current: currentTokens, model, insights, loading, compact, bar, onSelect, onBack, onJumpToItem }: {
  data: ReturnType<typeof buildContextInspector>;
  selected: InspectorBucketKey;
  title: string;
  current: number;
  model?: string;
  insights: SessionInsights;
  loading: boolean;
  compact: ReactNode;
  bar: (select: (key: InspectorBucketKey) => void) => ReactNode;
  onSelect: (key: InspectorBucketKey) => void;
  onBack: () => void;
  onJumpToItem?: (id: string) => void;
}) {
  const root = useRef<HTMLDivElement>(null);
  const tree = useRef<HTMLDivElement>(null);
  const heading = useId();
  useModalFocus(root);
  const [query, setQuery] = useState("");
  const [choice, setChoice] = useState<{ key: InspectorBucketKey; id: string }>();
  const [reading, setReading] = useState(false);
  const [collapsed, setCollapsed] = useState(() => new Set(data.buckets.filter(b => history(b.key) && b.key !== selected).map(b => b.key)));
  const filter = query.trim().toLowerCase();
  const groups = useMemo(() => data.buckets.map(b => {
    const matches = (s: ContextSegment) => !filter || [segmentLabel(s), scopeLabel(s), s.document?.description,
      s.server?.eager_tool_names?.join(" "), s.server?.lazy_tool_names?.join(" "), segmentPreview(s).text]
      .some(value => value?.toLowerCase().includes(filter));
    const top = history(b.key) ? data.top.filter(s => s.bucket === b.key && matches(s)) : [];
    const segments = b.segments.filter(s => !top.includes(s) && matches(s));
    return { ...b, top, segments, rows: [...top, ...segments] };
  }), [data, filter]);
  const current = groups.find(b => b.key === selected);
  const active = choice?.key === selected && current?.rows.find(s => s.id === choice.id) || current?.rows[0]
    || (filter ? groups.find(b => b.rows.length)?.rows[0] : undefined);
  const { context, tokens } = insights;
  const hit = tokens && formatHitRate(tokens.cacheHitRate);

  useEffect(() => {
    if (filter || choice) return;
    tree.current?.querySelector(`[data-inspector-group="${selected}"]`)?.scrollIntoView?.({ block: "start" });
  }, [selected, loading, filter, choice]);

  const select = (key: InspectorBucketKey) => {
    setQuery("");
    setChoice(undefined);
    setReading(false);
    setCollapsed(old => { const next = new Set(old); next.delete(key); return next; });
    onSelect(key);
    tree.current?.querySelector(`[data-inspector-group="${key}"]`)?.scrollIntoView?.({ block: "start" });
  };
  const row = (s: ContextSegment, key: InspectorBucketKey) => {
    const excerpt = s.itemId ? s.parts[0]?.text?.slice(0, 240) : undefined;
    const subtitle = s.document?.description || (s.server?.configured_only ? t("chat-sessioninsights.inspector_configured") : counts(s))
      || (s.flag === "INJ" ? excerpt?.replace(/^<[^>]+>/, "").replace(/<\/[^>]+>$/, "") : excerpt);
    return <button type="button" data-inspector-segment={s.kind} key={s.id} aria-pressed={active === s}
      onClick={() => { setChoice({ key, id: s.id }); onSelect(key); setReading(true); }}
      className={cx("flex min-h-10 w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-label",
        active === s ? "bg-hover-2 text-ink" : "text-ink-2 hover:bg-hover")}>
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium">{segmentLabel(s)}</span>
        {subtitle && <span className="line-clamp-2 text-submeta text-ink-3 [overflow-wrap:anywhere]">{subtitle}</span>}
      </span>
      {s.tokens > 0 && <span className="shrink-0 text-submeta tabular-nums text-ink-3">{formatTokens(s.tokens)}</span>}
    </button>;
  };

  return <div ref={root} role="dialog" tabIndex={-1} aria-labelledby={heading} data-context-inspector
    className="@container absolute inset-0 z-40 flex min-w-0 flex-col overflow-hidden bg-surface text-ink outline-none">
    <header className="space-y-3 border-b border-line px-4 py-3 @min-[44rem]:px-6">
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" data-insights-back onClick={onBack} className="-ml-2 inline-flex min-h-9 items-center gap-1 rounded-lg px-2 text-label text-ink-2 hover:bg-hover">
          <Icon name="chevronLeft" size={15} />{t("chat-sessioninsights.inspector_back")}
        </button>
        <h2 id={heading} className="text-meta font-semibold">{t("chat-sessioninsights.inspector_title")}</h2>
        <span className="min-w-0 flex-1 truncate text-label text-ink-3">{title}</span>
        {model && <span className="max-w-40 truncate rounded-chip bg-inset px-2 py-1 text-submeta text-ink-2">{model}</span>}
        <input type="search" value={query} onChange={e => { setQuery(e.target.value); setReading(false); }}
          aria-label={t("chat-sessioninsights.inspector_search")} placeholder={t("chat-sessioninsights.inspector_search")}
          className="min-h-9 min-w-0 flex-auto rounded-lg border border-line bg-inset px-3 text-label @min-[56rem]:max-w-64" />
        {compact}
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-label tabular-nums text-ink-3">
        <div className="min-w-32 flex-1 basis-full @min-[44rem]:basis-32">
          {bar(select)}
        </div>
        {context && <span className="font-medium text-ink">{formatTokens(context.tokens)} / {formatTokens(context.window)} ({context.used}%)</span>}
        {!context && currentTokens > 0 && <span>{t("context.current_tokens", { tokens: formatTokens(currentTokens) })}</span>}
        {hit && <span>{t("chat-sessioninsights.cache_hit_rate")} {hit}</span>}
        {tokens && <span>{t("chat-sessioninsights.tokens_section")} {formatTokens(tokens.total)}</span>}
      </div>
    </header>
    <div className="flex min-h-0 flex-1">
      <div ref={tree} data-inspector-tree className={cx("w-full overflow-y-auto overscroll-contain p-3 @min-[44rem]:block @min-[44rem]:w-[34%] @min-[44rem]:min-w-72 @min-[44rem]:max-w-sm @min-[44rem]:border-r @min-[44rem]:border-line", reading && "hidden")}>
        {loading && <p role="status" className="px-2 py-1 text-label text-ink-3">{t("chat-sessioninsights.inspector_loading")}</p>}
        {groups.map(b => {
          if (filter && !b.rows.length) return null;
          const open = !collapsed.has(b.key) || Boolean(filter);
          return <section key={b.key} data-inspector-group={b.key} className="mb-2">
            <button type="button" aria-expanded={open} disabled={Boolean(filter)} onClick={() => {
              if (!open) select(b.key);
              else setCollapsed(old => new Set(old).add(b.key));
            }} className="flex min-h-10 w-full items-center gap-2 rounded-lg px-2 text-left text-label font-semibold hover:bg-hover">
              <Icon name="chevron" size={12} className={cx("shrink-0 text-ink-3", !open && "-rotate-90")} />
              <span className="size-2 shrink-0 rounded-full" style={{ backgroundColor: inspectorColor(b.key) }} />
              <span className="min-w-0 flex-1 truncate">{inspectorLabel(b.key)}</span>
              {(() => {
                const count = (b.key === "skills" || b.key === "tools_and_mcp") ? b.rows.filter(s => s.document || s.server).length : 0;
                const tok = b.unavailable ? "—" : formatTokens(b.tokens);
                return <span className="shrink-0 text-submeta font-normal tabular-nums text-ink-3">
                  {count > 0 ? `${count} · ${tok}` : tok}
                </span>;
              })()}
            </button>
            {open && <div className="pl-3">
              {b.top.length > 0 && <div data-inspector-top>
                <p className="px-3 py-1 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_top")}</p>
                {b.top.map(s => row(s, b.key))}
              </div>}
              {b.segments.map((s, index) => <div key={s.id}>
                {s.document && s.document.scope !== b.segments[index - 1]?.document?.scope &&
                  <p className="px-3 py-1 text-submeta font-medium text-ink-3">{scopeLabel(s)}</p>}
                {row(s, b.key)}
              </div>)}
              {!loading && !b.rows.length && <p className="px-3 pb-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_empty")}</p>}
            </div>}
          </section>;
        })}
        {filter && !active && <p className="p-3 text-label text-ink-3">{t("chat-sessioninsights.inspector_no_results")}</p>}
        {data.limited && <p className="p-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_limited")}</p>}
        <p className="p-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_scope")}</p>
      </div>
      <div key={active?.id} data-inspector-reader className={cx("min-w-0 flex-1 overflow-y-auto overscroll-contain p-5 @min-[44rem]:block @min-[44rem]:p-8", !reading && "hidden")}>
        <button type="button" onClick={() => setReading(false)} className="mb-4 inline-flex min-h-9 items-center text-label text-accent @min-[44rem]:hidden">
          <Icon name="chevronLeft" size={14} />{t("chat-sessioninsights.breakdown_section")}
        </button>
        {active ? <Reader segment={active} onJumpToItem={onJumpToItem} />
          : <p className="text-label text-ink-3">{t(loading ? "chat-sessioninsights.inspector_loading" : filter ? "chat-sessioninsights.inspector_no_results" : "chat-sessioninsights.inspector_empty")}</p>}
      </div>
    </div>
  </div>;
}
