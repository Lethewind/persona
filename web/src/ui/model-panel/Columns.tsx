// The model panel's wide columns (#12315): launcher-first three columns (LauncherColumn · models · LevelColumn) by
// default, with an optional advanced Engine × Channel view (AxisColumn, lib/route-axes.ts) that lists only compatible
// channels without greyed-out mismatch clutter. Forms use the chips (AxisChips).
import { useState } from "react";
import { t } from "../../i18n";
import { shownEffort, speedLabel, type PanelProvider, type PanelRow, type PanelState } from "../../lib/model-panel";
import { quotaReset, weeklyQuota, type LauncherQuotaAnswer, type QuotaPoolSummary } from "../../lib/quota";
import { runtimeName, sourceRuntime, type AxisOption } from "../../lib/route-axes";
import type { SpeedOption } from "../../lib/session-speed";
import { effortTitle } from "../../lib/session-actions";
import { AUTO_EFFORT } from "../../lib/session-models";
import { cx, Menu, useMenu, type MenuItem } from "../atoms";
import { Icon } from "../icons";
import { PriceDetails } from "./Price";
import { DirectApiTag } from "./DirectApiTag";
import { isDirectApiEngine, ProviderMark } from "./ProviderMark";
import { isAgyAccount } from "../../lib/agy-account-group";
import { SpeedMark } from "./SpeedMark";

/** The left column's entry for the saved setups (favorites, then recent) and the presets. */
export const SAVED_SIDE = "\nsaved";

const ENTRY =
  "flex min-h-8 w-full min-w-0 shrink-0 items-center gap-2 rounded-control px-2.5 py-1 text-left text-meta outline-none transition-colors duration-150 enabled:hover:bg-hover-2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed";

function formatPoolSummaries(pools: readonly QuotaPoolSummary[] | undefined): string {
  if (!pools || pools.length <= 1) return "";
  return pools.map((pool) => t("ui-modelpanel.weekly_left", { label: pool.name, percent: pool.remaining })).join(" · ");
}

/** Compact trigger + app menu to restore launchers hidden in this browser for the current machine. */
export function HiddenLaunchersButton({
  providers,
  frozen,
  onRestore,
  onRestoreAll,
  className,
}: {
  providers: readonly PanelProvider[];
  frozen: boolean;
  onRestore: (id: string) => void;
  onRestoreAll?: () => void;
  className?: string;
}) {
  const menu = useMenu();
  if (!providers.length) return null;
  const items: MenuItem[] = providers.map((p) => {
    const direct = isDirectApiEngine(p.engine, p.direct);
    return {
      key: p.id,
      label: p.name,
      ...(direct ? { tag: t("ui-modelpanel.direct_api_badge") } : {}),
      lead: <ProviderMark engine={p.engine} label={p.engineLabel} direct={p.direct} size={14} />,
      hint: t("ui-modelpanel.restore_launcher"),
      detail: p.unavailable || p.locked || undefined,
      onSelect: () => onRestore(p.id),
    };
  });
  if (providers.length > 1 && onRestoreAll) {
    items.push({
      key: "__restore_all__",
      label: t("ui-modelpanel.restore_all_launchers"),
      icon: "eye",
      divider: true,
      onSelect: onRestoreAll,
    });
  }
  return (
    <>
      <button
        type="button"
        data-panel-hidden-launchers
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        disabled={frozen}
        onClick={menu.open}
        className={cx(
          "flex min-h-7 w-full min-w-0 shrink-0 items-center gap-1.5 rounded-control px-2.5 py-1 text-left text-submeta text-ink-3 outline-none transition-colors duration-150 enabled:hover:bg-hover-2 enabled:hover:text-ink focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed",
          className,
        )}
      >
        <Icon name="eye" size={12} className="shrink-0" />
        <span className="min-w-0 flex-1 truncate">{t("ui-modelpanel.hidden_launchers", { count: providers.length })}</span>
      </button>
      {!frozen && menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="left" width={236} items={items} />}
    </>
  );
}

export function LauncherColumn({
  providers,
  accountCount,
  state,
  quotas,
  side,
  saved,
  frozen,
  onSide,
  canHide,
  onHide,
  hiddenProviders,
  onRestore,
  onRestoreAll,
}: {
  providers: PanelProvider[];
  accountCount?: number | null;
  state: PanelState;
  quotas?: Readonly<Record<string, LauncherQuotaAnswer>>;
  /** The entry chosen: a provider's id or SAVED_SIDE. */
  side: string;
  /** There are saved setups or presets to list. */
  saved: boolean;
  frozen: boolean;
  onSide: (side: string) => void;
  canHide?: (provider: PanelProvider) => boolean;
  onHide?: (providerId: string) => void;
  hiddenProviders?: readonly PanelProvider[];
  onRestore?: (providerId: string) => void;
  onRestoreAll?: () => void;
}) {
  const [inspectedId, setInspectedId] = useState<string | null>(null);
  // Group configured launchers by engine when any engine has more than one launcher; single-launcher setups stay flat.
  const groups: { runtime: string; label: string; items: PanelProvider[] }[] = [];
  for (const p of providers) {
    const runtime = sourceRuntime(p) || p.id;
    let group = groups.find((g) => g.runtime === runtime);
    if (!group) groups.push((group = { runtime, label: runtimeName(runtime), items: [] }));
    group.items.push(p);
  }
  const grouped = groups.some((g) => g.items.length > 1);
  const inspectedPools = inspectedId ? quotas?.[inspectedId]?.quota?.pool_summaries : undefined;

  const renderProvider = (p: PanelProvider) => {
    const product = isAgyAccount(p.id);
    const label = product && accountCount !== undefined ? "Antigravity" : p.name;
    const named = p.idNote ? `${label} (${p.idNote})` : label;
    const unavailable = p.unavailable && p.unavailableUntil
      ? `${p.unavailable} · ${t("ui-modelpanel.quota_reset_estimate", { reset: quotaReset(p.unavailableUntil) })}`
      : p.unavailable;
    const why = unavailable || p.locked;
    const current = state.current?.provider === p.id;
    const answer = product ? undefined : quotas?.[p.id];
    const quota = weeklyQuota(answer);
    const poolText = formatPoolSummaries(answer?.quota?.pool_summaries);
    const description = [why, poolText].filter(Boolean).join(" · ") || undefined;
    const titleText = [why ? `${named}: ${why}` : named, poolText].filter(Boolean).join(" · ");
    const chosen = side === p.id;
    const hideable = Boolean(onHide && canHide?.(p));
    const button = (
      <button
        key={hideable ? undefined : p.id}
        type="button"
        data-panel-side={p.id}
        aria-pressed={chosen}
        aria-description={description}
        title={titleText}
        disabled={frozen}
        onClick={() => onSide(p.id)}
        onMouseEnter={() => poolText && setInspectedId(p.id)}
        onMouseLeave={() => setInspectedId((was) => (was === p.id ? null : was))}
        onFocus={() => poolText && setInspectedId(p.id)}
        onBlur={() => setInspectedId((was) => (was === p.id ? null : was))}
        className={cx(ENTRY, product ? "!gap-1 !pl-1.5 text-label" : "gap-1.5", chosen && "bg-hover-2 font-medium", why && !chosen && "text-ink-3", hideable && "flex-1 group-hover/side:pr-6 group-focus-within/side:pr-6 [@media(pointer:coarse)]:pr-6")}
      >
        <ProviderMark engine={p.engine} label={p.engineLabel} direct={p.direct} size={16} />
        <span className="flex min-w-0 flex-1 items-center gap-1">
          <span className="min-w-0 truncate">{label}</span>
          <DirectApiTag engine={p.engine} direct={p.direct} />
          {product && accountCount != null && accountCount > 1 && <span className="rounded-full bg-inset px-1.5 text-submeta tabular-nums">{accountCount}</span>}
        </span>
        {current && <span aria-label={t("ui-modelpanel.current_launcher")} title={t("ui-modelpanel.current_launcher")} className="size-1.5 shrink-0 rounded-full bg-accent" />}
        {quota && (
          <span
            title={poolText || t("ui-modelpanel.weekly_left", { label: quota.window.label, percent: quota.remaining })}
            aria-label={poolText || t("ui-modelpanel.weekly_left", { label: quota.window.label, percent: quota.remaining })}
            className={cx("shrink-0 text-submeta tabular-nums", quota.tone === "red" ? "text-red" : quota.tone === "orange" ? "text-orange" : "text-ink-3")}
          >
            {quota.remaining}%
          </span>
        )}
        {why && <Icon name="info" size={12} className="shrink-0 text-ink-3" />}
      </button>
    );
    if (!hideable) return button;
    return (
      <div key={p.id} className="group/side relative flex min-w-0 shrink-0 items-center">
        {button}
        <button
          type="button"
          data-panel-hide-launcher={p.id}
          aria-label={t("ui-modelpanel.hide_launcher", { provider: label })}
          title={t("ui-modelpanel.hide_launcher", { provider: label })}
          disabled={frozen}
          onClick={() => onHide!(p.id)}
          className="absolute right-1 flex size-5 shrink-0 items-center justify-center rounded-control text-ink-3 opacity-0 transition-opacity duration-150 group-hover/side:opacity-100 group-focus-within/side:opacity-100 hover:bg-hover hover:text-ink focus-visible:opacity-100 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed [@media(pointer:coarse)]:opacity-100"
        >
          <Icon name="eyeOff" size={11} />
        </button>
      </div>
    );
  };

  return (
    <div role="group" aria-label={t("ui-modelpanel.launchers")} data-panel-launchers className="flex w-[160px] shrink-0 flex-col gap-px overflow-y-auto overscroll-contain border-r border-line p-1.5">
      {saved && (
        <button type="button" data-panel-side={SAVED_SIDE} aria-pressed={side === SAVED_SIDE} disabled={frozen} onClick={() => onSide(SAVED_SIDE)} className={cx(ENTRY, side === SAVED_SIDE && "bg-hover-2 font-medium")}>
          <span className="flex size-4 shrink-0 items-center justify-center text-favorite-star">
            <Icon name="star" size={14} className="fill-current" />
          </span>
          <span className="min-w-0 flex-1 truncate">{t("ui-modelpanel.quick_picks")}</span>
        </button>
      )}
      {/* one engine's launchers together, set apart by a hairline: each launcher's mark already says its engine, and a
          heading repeated its own launcher's name ("Claude Code" over "Claude Code", #26534) */}
      {grouped
        ? groups.map((g, i) => (
            <div key={g.runtime} role="group" aria-label={g.label} data-panel-launcher-group={g.runtime} className={cx("flex flex-col gap-px", (i > 0 || saved) && "mt-1 border-t border-line pt-1")}>
              {g.items.map(renderProvider)}
            </div>
          ))
        : providers.map(renderProvider)}
      {inspectedPools && inspectedPools.length > 1 && (
        <div data-panel-quota-pools role="status" aria-live="polite" className="mt-auto shrink-0 border-t border-line px-2 pt-1.5 pb-1 text-submeta leading-[1.4] text-ink-3">
          {inspectedPools.map((pool) => (
            <div key={pool.name} className="flex items-center justify-between gap-1.5">
              <span className="min-w-0 truncate">{pool.name}</span>
              <span className="shrink-0 tabular-nums">{pool.remaining}%</span>
            </div>
          ))}
        </div>
      )}
      {hiddenProviders && hiddenProviders.length > 0 && onRestore && (
        <div className={cx("shrink-0 border-t border-line pt-1", !(inspectedPools && inspectedPools.length > 1) && "mt-auto")}>
          <HiddenLaunchersButton providers={hiddenProviders} frozen={frozen} onRestore={onRestore} onRestoreAll={onRestoreAll} />
        </div>
      )}
    </div>
  );
}

export function LevelColumn({ row, disabled, onLevel, all, showPrice, waiting }: {
  /** The model under the pointer, else the one that runs, else the list's first; none: nothing to show. */
  row?: PanelRow;
  disabled: boolean;
  onLevel: (effort: string) => void;
  /** Every level the engine and channel offer (four-dimension picker): the ones this model doesn't take are listed greyed with why. */
  all?: readonly string[];
  /** Under the levels, the model's reference price or that it is unknown (an Agents panel's; Price.tsx). */
  showPrice?: boolean;
  /** The level that waits to run (a model picked while the Agent works, #38181): a clock beside it. */
  waiting?: string;
}) {
  const model = row?.model;
  const own = model?.efforts ?? [];
  // a model listed per level or with no levels of its own keeps its own list; else its levels, then the engine's others greyed
  const levels = model && own.length && !model.variants && all?.some((e) => !own.includes(e)) ? [...own, ...all.filter((e) => !own.includes(e))] : own;
  const shown = row && model ? shownEffort(row.setup, model) : "";
  // "auto" is no effort of its own: the model decides, as before one was set (#26534)
  const now = shown === AUTO_EFFORT ? "" : shown;
  const note = model?.effortUnavailable || model?.effortNote;
  // with no effort set and none the model recommends, the current choice is the model's own default: said and ticked
  const unset = Boolean(model && levels.length > 0 && !model.variants && !model.defaultEffort);
  return (
    // the levels' group and, after it, the model's price: they keep their height (*:shrink-0), so a model with more
    // levels and a price than the column holds scrolls rather than squeezing a level's reason line over the next entry
    <div data-panel-levels className="flex w-[156px] shrink-0 flex-col overflow-y-auto overscroll-contain border-l border-line p-1.5 *:shrink-0">
      <div role="group" aria-label={t("ui-modelpanel.effort")} className="flex flex-col gap-px">
        {/* the title on a line of its own, and under it the model the levels are for (a provider's Default row: the
            model it runs), never cut into "Thinking effort see…" (#26534) */}
        <div className="flex min-w-0 flex-col px-2.5 pt-1 pb-1.5 text-submeta text-ink-3">
          <span className="truncate">{t("ui-modelpanel.effort")}</span>
          {model && <span data-panel-levels-model title={model.runs || model.name} className="truncate text-ink-2">{model.runs || model.name}</span>}
        </div>
        {unset && (
          <button
            type="button"
            data-panel-level=""
            aria-pressed={!now}
            disabled={disabled || Boolean(model?.effortUnavailable)}
            onClick={() => now && onLevel("")}
            className={cx(ENTRY, "disabled:opacity-50")}
          >
            <span className="min-w-0 truncate">{t("ui-modelpanel.effort_default")}</span>
            {!now && <Icon name="check" size={13} stroke={2.5} className="ml-auto shrink-0 text-ink" />}
          </button>
        )}
        {model && levels.length > 0 &&
          levels.map((e) => {
            const unavailable = model.variants?.levels.find((level) => level.effort === e)?.unavailable;
            const reason = unavailable || (!own.includes(e) ? t("ui-modelpanel.axis_effort_not_model") : undefined);
            const off = Boolean(reason);
            return (
            <button
              key={e}
              type="button"
              data-panel-level={e}
              aria-pressed={e === now}
              aria-disabled={off || undefined}
              aria-description={reason}
              disabled={disabled || Boolean(model.effortUnavailable || unavailable)}
              onClick={() => !off && onLevel(e)}
              className={cx(ENTRY, "flex-wrap", unavailable ? "text-ink-3" : "disabled:opacity-50", off && !unavailable && "cursor-not-allowed text-ink-3 opacity-60")}
            >
              <span className="shrink-0">{effortTitle(e)}</span>
              {((e === model.defaultEffort && !model.variants) || e === now || (e === waiting && e !== now)) && (
                <span className="ml-auto flex shrink-0 items-center gap-1.5">
                  {e === model.defaultEffort && !model.variants && (
                    <span title={t("ui-modelpanel.recommended")} className="truncate text-submeta text-ink-3">{t("ui-modelpanel.recommended")}</span>
                  )}
                  {e === waiting && e !== now && <span role="img" data-panel-level-waiting aria-label={t("ui-modelpanel.waiting")} title={t("ui-modelpanel.waiting")} className="flex shrink-0 text-ink-3"><Icon name="clock" size={12} stroke={2} /></span>}
                  {e === now && <Icon name="check" size={13} stroke={2.5} className="shrink-0 text-ink" />}
                </span>
              )}
              {off && <span data-panel-axis-reason className="w-full text-submeta leading-[1.35] whitespace-normal text-ink-3">{reason}</span>}
            </button>
            );
          })}
        {model && !levels.length && !note && <p className="px-2.5 text-label leading-[1.4] text-ink-3">{t("ui-modelpanel.no_levels")}</p>}
        {note && <p className="px-2.5 pt-2 text-label leading-[1.4] text-ink-3">{note}</p>}
      </div>
      {/* what the model costs, under its levels and outside their group: the figures per one million tokens, or that
          the price is unknown */}
      {showPrice && model && <PriceDetails model={model} className="mt-auto border-t border-line px-2.5 pt-2 pb-1 text-label leading-[1.6]" />}
    </div>
  );
}

/** The same compact control in the columns and the narrow flyout. */
export function SpeedSwitch({ options, speed, disabled, onSpeed }: {
  options: readonly SpeedOption[];
  speed?: string;
  disabled?: boolean;
  onSpeed: (speed: string) => void;
}) {
  return (
    <div role="group" aria-label={t("ui-modelpanel.speed")} className="inline-flex w-fit max-w-full shrink-0 flex-wrap items-center rounded-control bg-hover-2 p-0.5">
      {options.map((option) => {
        const { id } = option;
        const label = speedLabel(option);
        const selected = speed === id;
        const detail = option.description || (id === "fast" ? t("ui-modelpanel.fast") : id === "ultrafast" ? t("ui-modelpanel.ultrafast") : label);
        return (
          <button
            key={id}
            type="button"
            data-panel-speed={id}
            aria-pressed={selected}
            aria-label={label}
            title={detail}
            aria-disabled={disabled || undefined}
            onClick={() => !disabled && !selected && onSpeed(id)}
            className={cx(
              "flex min-h-7 max-w-full shrink-0 items-center gap-1 rounded-[6px] px-2.5 text-label whitespace-nowrap transition-colors duration-150 focus-visible:-outline-offset-2! aria-disabled:cursor-not-allowed aria-disabled:opacity-50 [@media(pointer:coarse)]:min-h-11",
              selected ? "bg-surface text-ink" : "text-ink-2 hover:text-ink",
            )}
          >
            <SpeedMark speed={id} size={12} />
            <span className="truncate">{label}</span>
          </button>
        );
      })}
    </div>
  );
}

/** One route dimension (engine or channel) as a column on a wide screen: real runtimes only in the engine
 *  column, gateways and launchers only in the channel column (lib/route-axes.ts). A greyed option can't be chosen with
 *  the other dimensions picked now and says why on a line of its own, not only in a tooltip. */
export function AxisColumn({ axis, title, options, selected, frozen, saved, savedOn, onSaved, onSelect }: {
  axis: "runtime" | "channel";
  title: string;
  options: readonly AxisOption[];
  selected?: string;
  frozen: boolean;
  /** The engine column leads with the saved setups (favorites, recent, presets) when there are any. */
  saved?: boolean;
  savedOn?: boolean;
  onSaved?: () => void;
  onSelect: (id: string) => void;
}) {
  return (
    <div role="group" aria-label={title} data-panel-axis={axis} className={cx(axis === "runtime" ? "w-[160px]" : "w-[148px]", "flex shrink-0 flex-col gap-px overflow-y-auto overscroll-contain border-r border-line p-1.5")}>
      <div className="px-2.5 pt-1 pb-1.5 text-submeta text-ink-3">{title}</div>
      {saved && (
        <button type="button" data-panel-side={SAVED_SIDE} aria-pressed={Boolean(savedOn)} disabled={frozen} onClick={onSaved} className={cx(ENTRY, savedOn && "bg-hover-2 font-medium")}>
          <span className="flex size-4 shrink-0 items-center justify-center text-favorite-star">
            <Icon name="star" size={14} className="fill-current" />
          </span>
          <span className="min-w-0 flex-1 truncate">{t("ui-modelpanel.axis_saved")}</span>
        </button>
      )}
      {options.map((o) => {
        const chosen = selected === o.id;
        return (
          <button
            key={o.id}
            type="button"
            data-panel-axis-option={o.id}
            aria-pressed={chosen}
            aria-disabled={o.disabled || undefined}
            aria-description={o.reason || undefined}
            title={o.reason ? `${o.label}: ${o.reason}` : undefined}
            disabled={frozen}
            onClick={() => !o.disabled && !chosen && onSelect(o.id)}
            className={cx(ENTRY, "flex-wrap aria-disabled:cursor-not-allowed", chosen && "bg-hover-2 font-medium", (o.disabled || o.muted) && "text-ink-3", o.disabled && "opacity-60")}
          >
            {axis === "runtime" && <ProviderMark engine={o.id} size={16} />}
            <span className="min-w-0 flex-1 truncate">{o.label}</span>
            {chosen && <Icon name="check" size={13} stroke={2.5} className="shrink-0 text-ink" />}
            {o.reason && <span data-panel-axis-reason className="w-full text-submeta leading-[1.35] break-words whitespace-normal text-ink-3">{o.reason}</span>}
          </button>
        );
      })}
    </div>
  );
}

/** The same dimension on a narrow screen: a labelled wrap of chips above the models, never clipped sideways. A greyed
 *  chip's reason follows the chips as one line per chip. */
export function AxisChips({ axis, title, options, selected, frozen, onSelect }: {
  axis: "runtime" | "channel";
  title: string;
  options: readonly AxisOption[];
  selected?: string;
  frozen: boolean;
  onSelect: (id: string) => void;
}) {
  const greyed = options.filter((o) => o.reason);
  return (
    <div role="group" aria-label={title} data-panel-axis={axis} className="flex w-0 min-w-full flex-col gap-1 px-1.5 pb-1.5">
      <span className="px-1 text-submeta text-ink-3">{title}</span>
      <div className="flex min-w-0 flex-wrap gap-1.5">
        {options.map((o) => {
          const chosen = selected === o.id;
          return (
            <button
              key={o.id}
              type="button"
              data-panel-axis-option={o.id}
              aria-pressed={chosen}
              aria-disabled={o.disabled || undefined}
              aria-description={o.reason || undefined}
              disabled={frozen}
              onClick={() => !o.disabled && !chosen && onSelect(o.id)}
              className={cx(
                "flex min-h-8 max-w-full min-w-0 items-center gap-1.5 rounded-control border px-2.5 text-label whitespace-nowrap transition-colors duration-150 aria-disabled:cursor-not-allowed [@media(pointer:coarse)]:min-h-11",
                chosen ? "border-accent bg-hover-2 font-medium text-ink" : "border-line text-ink-2",
                o.disabled && "opacity-50",
                o.muted && !chosen && "text-ink-3",
              )}
            >
              {axis === "runtime" && <ProviderMark engine={o.id} size={14} />}
              <span className="min-w-0 truncate">{o.label}</span>
            </button>
          );
        })}
      </div>
      {greyed.map((o) => (
        <p key={o.id} data-panel-axis-reason className="px-1 text-submeta leading-[1.4] break-words text-ink-3">
          {`${o.label}: ${o.reason}`}
        </p>
      ))}
    </div>
  );
}
