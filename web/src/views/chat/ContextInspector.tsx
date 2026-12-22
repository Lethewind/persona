import { useState } from "react";
import { t } from "../../i18n";
import { segmentPreview, type buildContextInspector, type ContextSegment, type InspectorBucketKey } from "../../lib/context-inspector";
import { formatTokens, USAGE_COLOR } from "../../lib/tokens";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export const INSPECTOR_COLORS: Record<InspectorBucketKey, string> = {
  system_and_rules: USAGE_COLOR.cache_write,
  tools_and_mcp: USAGE_COLOR.cache_read,
  persona_context: USAGE_COLOR.in,
  turns_and_outputs: USAGE_COLOR.out,
  conversation: USAGE_COLOR.in,
  tool_outputs: USAGE_COLOR.out,
};
export const inspectorColor = (key: InspectorBucketKey, lab?: boolean): string =>
  key === "persona_context" && lab ? "var(--hue-amber)" : INSPECTOR_COLORS[key];
export const formatShare = (pct: number): string => {
  const clamped = Math.min(100, Math.max(0, Number.isFinite(pct) ? pct : 0));
  if (clamped > 0 && clamped < 0.5) return "<1%";
  return `${Math.round(clamped)}%`;
};
export const inspectorLabel = (key: InspectorBucketKey) =>
  key === "conversation" || key === "tool_outputs"
    ? t(`chat-sessioninsights.breakdown_${key}`)
    : t(`chat-sessioninsights.inspector_${key}`);
const segmentLabel = (segment: ContextSegment) => segment.label || t(`chat-sessioninsights.inspector_kind_${segment.kind}`);

function segmentBadge(segment: ContextSegment, assistant?: boolean, lab?: boolean): string | null {
  if (segment.flag === "estimated") return t("chat-sessioninsights.breakdown_source_estimated");
  if (lab) {
    if (segment.kind === "tool" && segment.flag === "RW+") return null;
    return t(`chat-sessioninsights.inspector_label_${segment.flag}`);
  }
  return assistant ? t(`chat-sessioninsights.inspector_label_${segment.flag}`) : segment.flag;
}

function Segment({ segment, total, assistant, lab, unavailable, onJumpToItem }: {
  segment: ContextSegment;
  total: number;
  assistant?: boolean;
  lab?: boolean;
  unavailable?: boolean;
  onJumpToItem?: (id: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const preview = open ? segmentPreview(segment) : null;
  const badge = segmentBadge(segment, assistant, lab);
  return (
    <div className="min-w-0 border-b border-line last:border-b-0" data-inspector-segment={segment.kind}>
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
        className="flex min-h-11 w-full items-center gap-2 rounded-lg px-2 py-2 text-left hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">
        <Icon name="chevron" size={12} className={cx("shrink-0 text-ink-3", !open && "-rotate-90")} />
        <span className="min-w-0 flex-1 break-words">{segmentLabel(segment)}</span>
        {badge && (
          <span
            className="shrink-0 rounded-chip bg-hover-2 px-1.5 py-0.5 text-submeta text-ink-3"
            title={t(`chat-sessioninsights.inspector_flag_${segment.flag}`)}
          >
            {badge}
          </span>
        )}
        <span className="shrink-0 text-right text-submeta tabular-nums text-ink-3">
          {unavailable
            ? t("chat-sessioninsights.breakdown_not_reported")
            : segment.weight === 0
              ? t("chat-sessioninsights.inspector_unmeasured")
              : t("chat-sessioninsights.inspector_size", { tokens: formatTokens(segment.tokens) })}
          {!unavailable && segment.weight > 0 && <span className="block">{formatShare(total > 0 ? (segment.tokens / total) * 100 : 0)}</span>}
        </span>
      </button>
      {preview && <div className="min-w-0 space-y-2 px-2 pb-3" data-inspector-payload>
        {!lab && <p className="text-submeta text-ink-3">{t(`chat-sessioninsights.inspector_flag_${segment.flag}`)}</p>}
        {segment.kind === "runtime" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_runtime_missing")}</p>}
        {segment.kind === "tools" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_tools_missing")}</p>}
        {preview.text ? <pre className={cx("overflow-y-auto whitespace-pre-wrap break-words rounded-lg bg-inset p-2.5 font-mono text-submeta text-ink [overflow-wrap:anywhere]", lab ? "max-h-56" : "max-h-48")}>{preview.text}</pre>
          : segment.kind !== "runtime" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_payload_missing")}</p>}
        {preview.truncated && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_truncated")}</p>}
        {segment.itemId && onJumpToItem && <button type="button" onClick={() => onJumpToItem(segment.itemId!)}
          className="min-h-9 rounded-lg px-2 text-accent hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">{t("chat-sessioninsights.inspector_jump")}</button>}
      </div>}
    </div>
  );
}

export function ContextInspector({ data, selected, assistant, lab, onSelect, onBack, onJumpToItem }: {
  data: ReturnType<typeof buildContextInspector>;
  selected: InspectorBucketKey;
  assistant?: boolean;
  lab?: boolean;
  onSelect: (key: InspectorBucketKey) => void;
  onBack: () => void;
  onJumpToItem?: (id: string) => void;
}) {
  const bucket = data.buckets.find((b) => b.key === selected) ?? data.buckets[0];
  const activeKey = bucket?.key ?? selected;
  const bucketSegments = bucket?.segments ?? [];
  const inventory = bucket?.inventory;
  const topSegments = data.top.filter((segment) =>
    segment.bucket ? segment.bucket === activeKey : activeKey === "turns_and_outputs",
  );
  const topIds = lab ? new Set(topSegments.map((s) => s.id)) : null;
  const remainingSegments = topIds ? bucketSegments.filter((s) => !topIds.has(s.id)) : bucketSegments;
  const showTop = topSegments.length > 0 && (!lab || remainingSegments.length > 0);
  const mapSegments = lab && showTop ? remainingSegments : bucketSegments;
  const bucketUnavailable = Boolean(bucket?.unavailable);

  return <div className="flex min-h-0 flex-1 flex-col" data-context-inspector>
    <div className={cx("shrink-0 border-b border-line px-4", lab ? "py-2.5" : "space-y-2 py-3")}>
      {!lab && (
        <button type="button" onClick={onBack} className="min-h-9 rounded px-2 text-ink-3 hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">
          {t("chat-sessioninsights.inspector_back")}
        </button>
      )}
      <div
        className={lab ? "flex flex-wrap gap-1.5" : "grid grid-cols-2 gap-1"}
        role="group"
        aria-label={t("chat-sessioninsights.breakdown_section")}
      >
        {data.buckets.map((b) => {
          const isSelected = b.key === activeKey;
          return (
            <button
              type="button"
              key={b.key}
              aria-pressed={isSelected}
              onClick={() => onSelect(b.key)}
              className={cx(
                "flex items-center gap-1.5 rounded-lg text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent",
                lab
                  ? cx(
                      "min-h-8 max-w-full border px-2 py-1 text-submeta transition-colors",
                      isSelected ? "border-line-strong bg-hover-2 font-medium text-ink" : "border-transparent text-ink-3 hover:bg-hover hover:text-ink",
                    )
                  : cx(
                      "min-h-11 px-2 py-1",
                      isSelected ? "bg-hover-2 font-medium" : "text-ink-3 hover:bg-hover",
                    ),
              )}
            >
              <span aria-hidden className="size-2 shrink-0 rounded-full" style={{ backgroundColor: inspectorColor(b.key, lab) }} />
              <span className="min-w-0 truncate" title={inspectorLabel(b.key)}>{inspectorLabel(b.key)}</span>
            </button>
          );
        })}
      </div>
    </div>
    <div className="min-h-0 overflow-y-auto overscroll-contain px-4 py-3" key={activeKey}>
      {!lab && <h3 className="font-medium">{inspectorLabel(activeKey)}</h3>}
      <p className={cx("text-submeta text-ink-3", lab ? "mb-2.5" : "my-2")}>
        {inventory ? t("chat-sessioninsights.inspector_inventory_scope")
          : t(lab ? "chat-sessioninsights.inspector_scope_short" : "chat-sessioninsights.inspector_scope")}
      </p>
      {bucketUnavailable && (
        <p className="mb-2.5 rounded-lg bg-inset px-2.5 py-2 text-submeta text-ink-3" data-inspector-unavailable>
          {t("chat-sessioninsights.inspector_unavailable")}
        </p>
      )}
      {inventory && <div className="mb-2" data-inspector-inventory>
        <dl className="divide-y divide-line">
          {inventory.map((entry, index) => {
            const server = "name" in entry ? entry : null;
            const label = "name" in entry ? entry.name
              : entry.label === "skills" ? t("chat-sessioninsights.inspector_skills")
              : entry.label.startsWith("global ") ? t("chat-sessioninsights.inspector_global", { file: entry.label.slice(7) }) : entry.label;
            return <div key={index} className="flex items-center justify-between gap-2 px-2 py-2">
              <dt className="min-w-0 [overflow-wrap:anywhere]">
                {label}
                {server && <span className="block text-submeta text-ink-3">
                  {server.configured_only ? t("chat-sessioninsights.inspector_configured")
                    : t("chat-sessioninsights.inspector_tool_counts", { eager: server.eager_tools, lazy: server.lazy_tools })}
                </span>}
              </dt>
              <dd className="shrink-0 text-submeta tabular-nums text-ink-2">
                {server?.configured_only ? t("chat-sessioninsights.inspector_unmeasured")
                  : t("chat-sessioninsights.inspector_size", { tokens: formatTokens(entry.estimated_tokens) })}
              </dd>
            </div>;
          })}
        </dl>
        {activeKey === "tools_and_mcp" && <p className="mt-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_trim")}</p>}
      </div>}
      {showTop && <section className="mb-3 rounded-lg bg-inset p-2" data-inspector-top>
        <h4 className="mb-1 px-1 font-medium">{t("chat-sessioninsights.inspector_top")}</h4>
        {topSegments.map((segment) => (
          <Segment
            key={segment.id}
            segment={segment}
            total={bucket?.tokens ?? 0}
            assistant={assistant}
            lab={lab}
            unavailable={bucketUnavailable}
            onJumpToItem={onJumpToItem}
          />
        ))}
      </section>}
      {bucket && mapSegments.length > 0 && (
        <div className="border-l-2 border-line pl-2" data-inspector-map>
          {mapSegments.map((segment) => (
            <Segment
              key={segment.id}
              segment={segment}
              total={bucket.tokens}
              assistant={assistant}
              lab={lab}
              unavailable={bucketUnavailable}
              onJumpToItem={lab ? onJumpToItem : undefined}
            />
          ))}
        </div>
      )}
      {!inventory && !bucketSegments.length && (
        <p className="py-3 text-ink-3">{t("chat-sessioninsights.inspector_empty")}</p>
      )}
      {data.limited && <p className="mt-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_limited")}</p>}
    </div>
  </div>;
}
