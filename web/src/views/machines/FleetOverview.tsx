// The Resources page's load overview (#29570): above the computers' cards, every computer side by side (CPU, memory, load
// per core, working Agents) in the hub's placement order, one chart of their CPU over the last hour, and the hub's
// placement recommendations: which computer to put new work on first and why, and why not the others
// (lib/machine-resources.ts). Every ranking, count and reason is the hub's; this only draws them, shading values by the
// levels the cards use (lib/machine-detail.ts). The chart draws the samples the page already reads (/metrics).
// A hub without the route still gets the side-by-side rows and the chart from the page's samples, with no suggestions.
// In the Machines page's lazy chunk; its styles are fleet.css.
import { useMemo, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { formatRpm, formatTps, useLiveRate, type LiveRateWindow } from "../../lib/live-rate";
import { level, memPercent, percent, type DetailPoint, type Level } from "../../lib/machine-detail";
import { useMachineResources, type MachineResource, type PlacementRecommendation } from "../../lib/machine-resources";
import type { Machine, MachineMetrics } from "../../lib/types";
import { LiveRateCard, type LiveRateMetric } from "./LiveRateCard";
import { MetricChart, type ChartSeries } from "./MetricChart";
import "./fleet.css";

/** The computers' colors in the chart and beside their names, in the rows' order. */
const PALETTE = ["var(--series-1)", "var(--series-2)", "var(--series-3)", "var(--series-4)", "var(--model-5)", "var(--hue-pink)", "var(--hue-teal)", "var(--hue-indigo)", "var(--hue-yellow)"];
const STEP = 60;
const TONE: Record<Level, string> = { normal: "var(--green)", warning: "var(--orange)", critical: "var(--red)" };

/** A point of the chart: a minute, each computer's CPU in it (their samples averaged). */
interface FleetPoint extends DetailPoint {
  by: Record<string, number>;
}

/** One computer's row: the hub's figures, or (a hub without the route) the page's latest sample. */
interface Row {
  id: string;
  name: string;
  online: boolean;
  cpu?: number;
  mem?: number;
  perCore?: number;
  agents?: number;
}

function fromHub(r: MachineResource): Row {
  const used = r.memory_total_bytes && r.memory_available_bytes !== null ? r.memory_total_bytes - r.memory_available_bytes : undefined;
  return {
    id: r.id,
    name: r.name,
    online: r.online,
    cpu: r.cpu_busy_percent ?? undefined,
    mem: memPercent(used, r.memory_total_bytes ?? undefined),
    perCore: r.load_1m !== null && r.cores ? r.load_1m / r.cores : undefined,
    agents: r.working_agents ?? undefined,
  };
}

function fromSample(m: Machine, x?: MachineMetrics): Row {
  const l = x?.latest;
  const cores = x?.system?.cores ?? m.system?.cores;
  return {
    id: m.id,
    name: m.name,
    online: m.online && x?.online !== false,
    cpu: l?.cpu,
    mem: memPercent(l?.mem_used, l?.mem_total ?? x?.system?.memory ?? m.system?.memory),
    perCore: l?.load !== undefined && cores ? l.load / cores : undefined,
  };
}

/** The computers' CPU by the minute over the last hour, from each one's samples. */
function fleetPoints(metrics: MachineMetrics[] | null, ids: string[], since: number): FleetPoint[] {
  const sums = new Map<number, Record<string, { sum: number; n: number }>>();
  for (const x of metrics ?? []) {
    if (!ids.includes(x.machine_id)) continue;
    for (const p of x.points ?? []) {
      if (p.gap || p.cpu === undefined || p.t < since) continue;
      const at = Math.floor(p.t / STEP) * STEP;
      const slot = sums.get(at) ?? {};
      const s = slot[x.machine_id] ?? { sum: 0, n: 0 };
      s.sum += p.cpu;
      s.n++;
      slot[x.machine_id] = s;
      sums.set(at, slot);
    }
  }
  return [...sums.keys()]
    .sort((a, b) => a - b)
    .map((at) => ({ t: at, by: Object.fromEntries(Object.entries(sums.get(at)!).map(([id, s]) => [id, s.sum / s.n])) }));
}

function Bar({ value, tone }: { value?: number; tone: string }) {
  return (
    <span className="fl-bar">
      <i style={{ width: `${Math.max(0, Math.min(100, value ?? 0))}%`, background: tone }} />
    </span>
  );
}

/** A value shaded by its level: the cards' (CPU 75 / 90 %, memory 80 / 90 %, load per core 1 / 2). */
function Shaded({ text, lv }: { text: string; lv: Level }) {
  return <span className="fl-value" style={lv === "normal" ? undefined : { color: TONE[lv] }}>{text}</span>;
}

function Suggestions({ recs, color, onMachine }: { recs: PlacementRecommendation[]; color: Map<string, string>; onMachine: (id: string) => void }) {
  const eligible = recs.filter((r) => r.eligible).sort((a, b) => (a.rank ?? 99) - (b.rank ?? 99));
  const others = recs.filter((r) => !r.eligible);
  const [first, ...also] = eligible;
  const name = (r: PlacementRecommendation, big?: boolean) => (
    <button type="button" className={big ? "fl-pick-name fl-pick-big" : "fl-pick-name"} onClick={() => onMachine(r.machine_id)}>
      <i aria-hidden style={{ background: color.get(r.machine_id) ?? "var(--ink-3)" }} />
      {r.name}
    </button>
  );
  return (
    <section className="fl-card fl-suggest" data-fleet-suggest>
      <h3>{t("machines.fleet_suggest")}</h3>
      {first ? (
        <div className="fl-first" data-fleet-first={first.machine_id}>
          <div className="fl-label">{t("machines.fleet_first")}</div>
          {name(first, true)}
          <p>{first.summary}</p>
        </div>
      ) : (
        <p className="fl-none" data-fleet-none>{t("machines.fleet_none")}</p>
      )}
      {also.length > 0 && (
        <div className="fl-group">
          <div className="fl-label">{t("machines.fleet_also")}</div>
          {also.map((r) => (
            <div key={r.machine_id} className="fl-pick" data-fleet-also={r.machine_id}>
              {name(r)}
              <p>{r.summary}</p>
            </div>
          ))}
        </div>
      )}
      {others.length > 0 && (
        <div className="fl-group">
          <div className="fl-label">{t("machines.fleet_not_now")}</div>
          {others.map((r) => (
            <div key={r.machine_id} className="fl-pick fl-pick-not" data-fleet-not={r.machine_id}>
              {name(r)}
              <ul>
                {(r.exclusions?.length ? r.exclusions.map((x) => x.reason) : [r.summary]).map((why, i) => (
                  <li key={i}>{why}</li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}

export function FleetOverview({ machines, metrics, onMachine }: { machines: Machine[]; metrics: MachineMetrics[] | null; onMachine: (id: string) => void }) {
  const res = useMachineResources();
  const [hover, setHover] = useState<number | null>(null);
  const [liveWindow, setLiveWindow] = useState<LiveRateWindow>("3m");
  const [liveMetric, setLiveMetric] = useState<LiveRateMetric>("tps");
  const live = useLiveRate({ window: liveWindow });
  const machineIdSet = useMemo(() => new Set(machines.map((m) => m.id)), [machines]);
  const liveByMachine = useMemo(
    () => new Map((live.report?.machines ?? []).map((m) => [m.machine, m])),
    [live.report],
  );
  const showLive = Boolean(live.report && live.supported);
  // the hub's placement order (eligible best first, then the rest), then any computer it did not list
  const rows = useMemo(() => {
    const byId = new Map((res?.machines ?? []).map((r) => [r.id, r]));
    const order = (res?.recommendations ?? []).map((r) => r.machine_id).filter((id) => machines.some((m) => m.id === id));
    for (const m of machines) if (!order.includes(m.id)) order.push(m.id);
    return order.map((id) => {
      const hub = byId.get(id);
      const m = machines.find((x) => x.id === id)!;
      return hub ? fromHub(hub) : fromSample(m, metrics?.find((x) => x.machine_id === id));
    });
  }, [res, machines, metrics]);
  const online = rows.filter((r) => r.online);
  // a color each for the online ones (the chart's lines); an offline one is grey everywhere
  const color = useMemo(() => new Map(rows.filter((r) => r.online).map((r, i) => [r.id, PALETTE[i % PALETTE.length]])), [rows]);
  const now = Math.floor(Date.now() / 1000 / STEP) * STEP;
  const onlineIds = online.map((r) => r.id).join("\u0000");
  const points = useMemo(() => fleetPoints(metrics, onlineIds.split("\u0000"), now - 3600), [metrics, onlineIds, now]);
  const series: ChartSeries[] = online.map((r) => ({ name: r.name, color: color.get(r.id)!, read: (p) => (p as FleetPoint).by[r.id], now: r.cpu }));
  // the hub's suggestions for this page's computers (the assistant's own; another's are not drawn here)
  const recs = res?.recommendations?.filter((r) => machines.some((m) => m.id === r.machine_id));
  const basisNote = t("machines-usage.live_basis_note");
  return (
    <div className="fl-grid" data-fleet-overview>
      <section className="fl-card fl-rows" data-fleet-rows>
        <h3>{t("machines.fleet_title")}</h3>
        <div className="fl-table" role="table" aria-label={t("machines.fleet_title")} data-live-rate={showLive || undefined}>
          <div className="fl-head" role="row">
            <span role="columnheader" />
            <span role="columnheader">CPU</span>
            <span role="columnheader">{t("machines.memory")}</span>
            <span role="columnheader" className="fl-num">{t("machines.fleet_col_load")}</span>
            <span role="columnheader" className="fl-num">{t("machines.fleet_col_agents")}</span>
            {showLive && (
              <>
                <span role="columnheader" className="fl-num" title={basisNote}>{t("machines.fleet_col_tps")}</span>
                <span role="columnheader" className="fl-num" title={basisNote}>{t("machines.fleet_col_rpm")}</span>
              </>
            )}
          </div>
          {rows.map((r) => {
            const cl = level(r.cpu, 75, 90), ml = level(r.mem, 80, 90), pl = level(r.perCore, 1, 2);
            const lr = liveByMachine.get(r.id);
            const lrSupported = Boolean(lr?.supported);
            const lrLive = Boolean(lrSupported && lr?.state === "live");
            return (
              <button key={r.id} type="button" role="row" className="fl-row" data-fleet-row={r.id} data-offline={r.online ? undefined : true} onClick={() => onMachine(r.id)}>
                <span role="cell" className="fl-name">
                  <i aria-hidden style={{ background: color.get(r.id) ?? "var(--ink-3)" }} />
                  <span className="truncate">{r.name}</span>
                </span>
                {r.online ? (
                  <>
                    <span role="cell" className="fl-meter fl-cpu">
                      <span className="fl-cell-label">CPU</span>
                      <Bar value={r.cpu} tone={cl === "normal" ? "var(--accent)" : TONE[cl]} />
                      <Shaded text={percent(r.cpu)} lv={cl} />
                    </span>
                    <span role="cell" className="fl-meter fl-mem">
                      <span className="fl-cell-label">{t("machines.memory")}</span>
                      <Bar value={r.mem} tone={ml === "normal" ? "var(--green)" : TONE[ml]} />
                      <Shaded text={percent(r.mem)} lv={ml} />
                    </span>
                    <span className="fl-meta">
                      <span role="cell" className="fl-num fl-load">
                        <span className="fl-cell-label">{t("machines.fleet_col_load")}</span>
                        <Shaded text={r.perCore === undefined ? "—" : formatNumber(r.perCore, { maximumFractionDigits: 1, minimumFractionDigits: 1 })} lv={pl} />
                      </span>
                      <span role="cell" className="fl-num fl-agents">
                        <span className="fl-cell-label">{t("machines.fleet_col_agents")}</span>
                        <span className="fl-value">{r.agents ?? "—"}</span>
                      </span>
                      {showLive && (
                        <>
                          <span
                            role="cell"
                            className="fl-num fl-tps"
                            data-fleet-tps={r.id}
                            title={lrSupported ? basisNote : t("machines.fleet_live_unsupported")}
                          >
                            <span className="fl-cell-label">{t("machines.fleet_col_tps")}</span>
                            <span className={lrLive ? "fl-value fl-rate-cell" : "fl-value fl-rate-cell fl-rate-muted"}>
                              {lrLive && <i aria-hidden className="fl-live-dot fl-live-dot-active" />}
                              {lrSupported ? formatTps(lr?.latest_tps) : "—"}
                            </span>
                          </span>
                          <span
                            role="cell"
                            className="fl-num fl-rpm"
                            data-fleet-rpm={r.id}
                            title={lrSupported ? basisNote : t("machines.fleet_live_unsupported")}
                          >
                            <span className="fl-cell-label">{t("machines.fleet_col_rpm")}</span>
                            <span className={lrLive ? "fl-value" : "fl-value fl-rate-muted"}>
                              {lrSupported ? formatRpm(lr?.latest_rpm) : "—"}
                            </span>
                          </span>
                        </>
                      )}
                    </span>
                  </>
                ) : (
                  <span role="cell" className="fl-offline">{t("machines.res_offline")}</span>
                )}
              </button>
            );
          })}
        </div>
      </section>
      {online.length > 0 && (
        <MetricChart
          className="fl-chart"
          title={t("machines.fleet_cpu_hour")}
          points={points}
          series={series}
          t0={now - 3600}
          t1={now}
          step={STEP}
          percent
          format={percent}
          axisFormat={(v) => `${v}%`}
          hover={hover}
          onHover={setHover}
        />
      )}
      {showLive && live.report && (
        <LiveRateCard
          report={live.report}
          window={liveWindow}
          onWindow={setLiveWindow}
          metric={liveMetric}
          onMetric={setLiveMetric}
          machineIds={machineIdSet}
          color={color}
          onMachine={onMachine}
        />
      )}
      {recs && recs.length > 0 && <Suggestions recs={recs} color={color} onMachine={onMachine} />}
    </div>
  );
}
