import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { IconButton } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Segmented } from "../../assistant/parts";
import { OverviewChart } from "../charts/OverviewChart";
import { Quiet, Rule } from "../MorningParts";
import { fetchAttentionPanel } from "./api";
import {
  closuresChart,
  combineAttentionMetrics,
  decisionAgeChart,
  hasPartialPrimarySource,
  interruptionsChart,
  percent,
  primarySourcesUnavailable,
  responseDuration,
} from "./attention-model";
import type { AttentionMetrics, AttentionWindow } from "./attention-types";

const REFRESH_MS = 10 * 60_000;

type Days = 7 | 30;

export function AttentionMetricsCard() {
  const [days, setDays] = useState<Days>(7);
  const [metrics, setMetrics] = useState<AttentionMetrics | null>(null);
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);

  useEffect(() => {
    let alive = true;
    const ctrl = new AbortController();
    const read = () => {
      void fetchAttentionPanel(ctrl.signal).then(
        (panel) => { if (alive) { setMetrics(combineAttentionMetrics(panel.metrics, panel.pushes)); setFailed(false); } },
        () => { if (alive) setFailed(true); },
      );
    };
    read();
    const every = setInterval(read, REFRESH_MS);
    return () => {
      alive = false;
      ctrl.abort();
      clearInterval(every);
    };
  }, [retry]);

  const window = days === 7 ? metrics?.window_7d : metrics?.window_30d;
  const otherWindow = days === 7 ? metrics?.window_30d : metrics?.window_7d;
  const charts = useMemo(() => window ? [interruptionsChart(window), closuresChart(window), decisionAgeChart(window)] : [], [window]);
  if (!window) {
    if (!failed) return null;
    return (
      <section data-attention-metrics className="mt-10">
        <Rule title={t("overview-attention.title")} />
        <div className="flex items-center gap-3">
          <Quiet>{t("overview-attention.load_failed")}</Quiet>
          <IconButton icon="retry" label={t("overview-attention.retry")} onClick={() => setRetry((n) => n + 1)} />
        </div>
      </section>
    );
  }

  const auto = window.guardrails.auto_close;
  const otherAuto = otherWindow?.guardrails.auto_close;
  const reconcile = window.guardrails.reconcile;
  const otherReconcile = otherWindow?.guardrails.reconcile;
  const automaticClosures = window.todos.auto_closed + window.todos.review_closed;
  const unavailable = primarySourcesUnavailable(window);
  return (
    <section data-attention-metrics data-window={days} className="mt-10" aria-labelledby="attention-metrics-title">
      <Rule title={t("overview-attention.title")} count={window.interruptions.total} />
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <h2 id="attention-metrics-title" className="sr-only">{t("overview-attention.title")}</h2>
        <p className="min-w-0 flex-1 text-meta text-ink-3">{t("overview-attention.subtitle")}</p>
        {/* the shared concentric segments (8 px track, 2 px padding, 6 px thumb), not an 8 px thumb in an 8 px track */}
        <div className="shrink-0">
          <Segmented
            label={t("overview-attention.window")}
            value={String(days) as `${Days}`}
            onChange={(v) => setDays(Number(v) as Days)}
            compact
            options={[{ v: "7", label: t("overview-attention.window_7") }, { v: "30", label: t("overview-attention.window_30") }]}
          />
        </div>
      </div>

      {unavailable ? (
        <Quiet>{t("overview-attention.metrics_unavailable")}</Quiet>
      ) : (
        <>
          <dl className="grid grid-cols-2 gap-2 lg:grid-cols-4">
            <Stat value={window.sources.interruptions === "unavailable" ? "—" : String(window.interruptions.total)} label={t("overview-attention.interruptions")}
              detail={t("overview-attention.interruptions_detail", { held: window.interruptions.held, silenced: window.interruptions.silenced })} />
            <Stat value={String(window.confirmations.auto_authorized)} label={t("overview-attention.auto_decisions")}
              detail={t("overview-attention.decisions_detail", { owner: window.confirmations.user_notified })} />
            <Stat value={String(automaticClosures)} label={t("overview-attention.auto_closures")}
              detail={t("overview-attention.closures_detail", { owner: window.todos.owner_closed })} />
            <ResponseStat window={window} />
          </dl>

          <div className="mt-3 grid gap-2 sm:grid-cols-2" data-attention-guardrails>
            <Guardrail
              label={t("overview-attention.reopen_rate")}
              value={auto.available ? percent(auto.reopen_rate) : "—"}
              detail={auto.available ? t("overview-attention.reopen_detail", { reopened: auto.reopened, closed: auto.closed }) : t("overview-attention.unavailable")}
              caution={auto.available && smallSample(auto.closed) ? t("overview-attention.small_sample_caution", { count: auto.closed }) : undefined}
              comparison={otherWindow && otherAuto?.available && otherAuto.reopen_rate !== undefined ? {
                days: otherWindow.days,
                value: percent(otherAuto.reopen_rate),
                detail: t("overview-attention.reopen_comparison_detail", { reopened: otherAuto.reopened, closed: otherAuto.closed }),
              } : undefined}
            />
            <Guardrail
              label={t("overview-attention.dismissal_rate")}
              value={reconcile.available ? percent(reconcile.dismissal_rate) : "—"}
              detail={reconcile.available ? t("overview-attention.dismissal_detail", { dismissed: reconcile.dismissed, resolved: reconcile.confirmed + reconcile.dismissed }) : t("overview-attention.reconcile_unavailable")}
              caution={reconcile.available && smallSample(reconcile.confirmed + reconcile.dismissed) ? t("overview-attention.small_sample_caution", { count: reconcile.confirmed + reconcile.dismissed }) : undefined}
              comparison={otherWindow && otherReconcile?.available && otherReconcile.dismissal_rate !== undefined ? {
                days: otherWindow.days,
                value: percent(otherReconcile.dismissal_rate),
                detail: t("overview-attention.dismissal_comparison_detail", { dismissed: otherReconcile.dismissed, resolved: otherReconcile.confirmed + otherReconcile.dismissed }),
              } : undefined}
            />
          </div>

          <div className="mt-4 grid gap-x-4 gap-y-2 lg:grid-cols-3">
            {charts.map((item, i) => item && <div key={i} className="min-w-0"><OverviewChart item={item} compact /></div>)}
          </div>
          {charts.every((item) => !item) && <Quiet>{t("overview-attention.no_activity")}</Quiet>}

          <div className="mt-2 flex flex-col gap-1 text-label text-ink-3" aria-live="polite">
            {failed && <span>{t("overview-attention.refresh_failed")}</span>}
            {window.sources.interruptions === "partial" && <span>{t("overview-attention.push_partial")}</span>}
            {hasPartialPrimarySource(window) && <span>{t("overview-attention.source_limited")}</span>}
          </div>
        </>
      )}
    </section>
  );
}

function smallSample(count: number): boolean {
  return count > 0 && count < 10;
}

function ResponseStat({ window }: { window: AttentionWindow }) {
  const decision = window.queue.decision_response_samples > 0 && window.queue.median_decision_response_seconds !== undefined;
  const acceptance = window.queue.acceptance_response_samples > 0 && window.queue.median_acceptance_response_seconds !== undefined;
  if (!decision && !acceptance) {
    return <Stat value={responseDuration(window.queue.median_response_seconds, window.queue.response_samples)} label={t("overview-attention.median_response")}
      detail={t("overview-attention.response_detail", { samples: window.queue.response_samples })} />;
  }
  return (
    <div data-response-breakdown className="min-w-0 rounded-card border border-line bg-surface/60 p-3">
      <dt className="text-meta font-medium text-ink-2">{t("overview-attention.median_response")}</dt>
      <div className="mt-1 flex flex-wrap gap-x-4 gap-y-2">
        {decision && <ResponseValue kind="decision" label={t("overview-attention.decisions")} seconds={window.queue.median_decision_response_seconds} samples={window.queue.decision_response_samples} />}
        {acceptance && <ResponseValue kind="acceptance" label={t("overview-attention.acceptance")} seconds={window.queue.median_acceptance_response_seconds} samples={window.queue.acceptance_response_samples} />}
      </div>
    </div>
  );
}

function ResponseValue({ kind, label, seconds, samples }: { kind: string; label: string; seconds?: number; samples: number }) {
  return (
    <div data-response-kind={kind}>
      <dd className="text-xl font-semibold tracking-tight text-ink">{responseDuration(seconds, samples)}</dd>
      <p className="mt-0.5 text-label text-ink-3">{label} · {t("overview-attention.response_kind_samples", { samples })}</p>
    </div>
  );
}
function Stat({ value, label, detail }: { value: string; label: string; detail: string }) {
  return (
    <div className="min-w-0 rounded-card border border-line bg-surface/60 p-3">
      <dd className="text-2xl font-semibold tracking-tight text-ink">{value}</dd>
      <dt className="mt-0.5 text-meta font-medium text-ink-2">{label}</dt>
      <p className="mt-1 text-label text-ink-3">{detail}</p>
    </div>
  );
}

interface GuardrailComparison {
  days: number;
  value: string;
  detail: string;
}

function Guardrail({ label, value, detail, caution, comparison }: { label: string; value: string; detail: string; caution?: string; comparison?: GuardrailComparison }) {
  return (
    <div className="rounded-card bg-field px-3 py-2.5">
      <div className="flex items-center gap-3">
        <Icon name="shield" size={15} className="shrink-0 text-ink-3" />
        <div className="min-w-0 flex-1">
          <div className="text-meta font-medium text-ink-2">{label}</div>
          <div className="text-label text-ink-3">{detail}</div>
        </div>
        <span className="shrink-0 text-lg font-semibold tabular-nums text-ink">{value}</span>
      </div>
      {caution && <p data-sample-caution className="mt-2 border-t border-line pt-2 text-label text-ink-3">{caution}</p>}
      {comparison && (
        <div data-guardrail-comparison={comparison.days} className="mt-2 flex items-baseline justify-between gap-3 border-t border-line pt-2 text-label">
          <span className="text-ink-3">{t("overview-attention.guardrail_comparison", { days: comparison.days })} · {comparison.detail}</span>
          <strong className="shrink-0 font-semibold tabular-nums text-ink-2">{comparison.value}</strong>
        </div>
      )}
    </div>
  );
}
