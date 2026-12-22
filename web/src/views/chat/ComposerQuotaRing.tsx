import { useLayoutEffect } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { antigravityPoolFamily, localSubscriptionAccount } from "../../lib/panel-quotas";
import type { PillSetup } from "../../lib/session-models";
import { useUsageAlertAt } from "../../lib/sidebar-usage";
import { useStore } from "../../lib/store";
import { liveAccounts, protectReserve, remainingPercent, remainingTone, resetLabel, useUsageWindows, type UsageAccount, type UsageWindow } from "../../lib/usage-windows";
import { cx } from "../../ui/atoms";
import { placeBeside } from "../../ui/place-beside";
import { useHoverPopover } from "../../ui/useHoverPopover";
import { TONE_TEXT } from "../UsageBars";

function applicableWindows(account: UsageAccount, model?: string) {
  const plan = account.windows.filter((w) => !w.model);
  if (plan.length) return plan;
  const exact = account.windows.filter((w) => w.model?.toLowerCase() === model?.toLowerCase());
  if (exact.length) return exact;
  const family = antigravityPoolFamily(model);
  return family ? account.windows.filter((w) => antigravityPoolFamily(w.model) === family) : [];
}

function windowReading(window: UsageWindow, alertAt: number) {
  const remaining = remainingPercent(window.used_percent);
  const tone = remainingTone(remaining, protectReserve(window.protect_percent) ?? 0, alertAt);
  return { remaining, tone };
}

function percent(value: number) {
  return value > 0 && value < 1 ? "<1%" : `${Math.round(value)}%`;
}

export function ComposerQuotaRing({ machineId, selection }: { machineId: string; selection: PillSetup }) {
  const accounts = liveAccounts(useUsageWindows()).filter((a) => a.windows.length);
  const machine = useStore((s) => s.machines.find((m) => m.id === machineId)?.name);
  const account = localSubscriptionAccount(accounts, selection.engine, machine, { machineId, launcherName: selection.provider });
  if (!account) return null;
  const bindings = account.machine_launchers?.[machineId];
  if (bindings?.length && !bindings.includes(selection.provider)) return null;
  const windows = applicableWindows(account, selection.model);
  if (!windows.length) return null;
  const tightest = windows.reduce((best, w) => w.used_percent > best.used_percent ? w : best);
  return <QuotaDisclosure accounts={accounts} active={account} tightest={tightest} />;
}

function QuotaDisclosure({ accounts, active, tightest }: { accounts: UsageAccount[]; active: UsageAccount; tightest: UsageWindow }) {
  const alertAt = useUsageAlertAt();
  const { remaining, tone } = windowReading(tightest, alertAt);
  const pop = useHoverPopover();
  const toggleExpanded = pop.toggle;
  const { open, byKeyboard, anchorRef, popRef } = pop;
  useLayoutEffect(() => {
    const panel = popRef.current;
    const anchor = anchorRef.current;
    if (!open || !panel || !anchor) return;
    const position = () => {
      const { left, bottom, top, maxHeight } = placeBeside(anchor.getBoundingClientRect(), panel.offsetWidth, { prefer: "above" });
      Object.assign(panel.style, {
        left: `${left}px`, maxHeight: `${maxHeight}px`,
        top: top === undefined ? "" : `${top}px`,
        bottom: bottom === undefined ? "" : `${bottom}px`,
      });
    };
    position();
    if (byKeyboard) panel.focus({ preventScroll: true });
    window.addEventListener("resize", position);
    return () => window.removeEventListener("resize", position);
  }, [open, byKeyboard, anchorRef, popRef]);

  return (
    <>
      <button type="button" ref={anchorRef} aria-haspopup="dialog" aria-expanded={!!open}
        aria-label={t("usage.remaining_label", { name: active.name, percent: percent(remaining) })}
        className={cx("touch-hit inline-flex h-7 w-16 shrink-0 items-center justify-center gap-1 rounded-full text-xs tabular-nums hover:bg-hover", open && "bg-hover", TONE_TEXT[tone])}
        onPointerEnter={pop.enter} onPointerLeave={pop.leave} onClick={toggleExpanded}>
        <svg viewBox="0 0 22 22" className="size-5 -rotate-90" fill="none" strokeWidth="3" aria-hidden="true">
          <circle cx="11" cy="11" r="9" stroke={remaining === 0 ? "currentColor" : "var(--line-strong)"} />
          {remaining > 0 && <circle cx="11" cy="11" r="9" stroke="currentColor" strokeLinecap="round" pathLength="100" strokeDasharray={`${remaining} 100`} />}
        </svg>
        <span className={tone === "green" ? "text-ink-2" : undefined}>{percent(remaining)}</span>
      </button>
      {open && createPortal(
        <div role="dialog" aria-label={t("usage.remaining_quota")} tabIndex={-1} ref={popRef}
          onPointerEnter={pop.enter} onPointerLeave={pop.leave}
          className="fixed z-50 w-96 max-w-[95vw] space-y-2 overflow-y-auto rounded-card border border-line-strong bg-surface p-3 text-xs text-ink shadow-overlay">
          <strong className="block font-medium">{t("usage.remaining_quota")}</strong>
          {accounts.map((account) => (
            <section key={account.id} aria-current={account === active}
              className={cx("space-y-1 rounded-control px-2 py-1.5", account === active && "bg-green/5 ring-1 ring-green/40")}>
              <div className="break-words font-medium">{account.name} {account.account_label} {account.stale && t("usage.stale_title")}</div>
              {account.windows.map((w) => <WindowRow key={[w.model, w.label, w.window_minutes, w.group].join(":")} window={w} alertAt={alertAt} />)}
            </section>
          ))}
        </div>, document.body)}
    </>
  );
}

function WindowRow({ window: w, alertAt }: { window: UsageWindow; alertAt: number }) {
  const { remaining, tone } = windowReading(w, alertAt);
  return (
    <div className="flex items-center gap-2 text-submeta text-ink-2">
      <span className="w-1/4 break-words">{w.title || [w.model, w.label].filter(Boolean).join(" ")}</span>
      <span className="h-1.5 flex-1 rounded-full bg-hover">
        <span className={cx("block h-full rounded-full bg-current", TONE_TEXT[tone])} style={{ width: `${remaining}%` }} />
      </span>
      <span className={cx("w-10 text-right tabular-nums", tone !== "green" && TONE_TEXT[tone])}>{percent(remaining)}</span>
      <span className="w-1/3 text-right">{resetLabel(w.resets_at)}</span>
    </div>
  );
}
