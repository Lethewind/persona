// Pure display formatters and thumbnail micro-component for the Interface Layout workbench (#28869 Phase 10-5).
import { formatLocale, t } from "../../../i18n";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import { MESSAGE_BACKGROUND_ACTIVITY } from "../../chat/message-process-blocks-placements";
import type {
  WorkbenchItemDef,
  WorkbenchManagementLink,
  WorkbenchPlatform,
  WorkbenchRegionDef,
  WorkbenchVariantDef,
} from "../interface-layout-catalog";
import type { LayoutHistoryEntry, LayoutSnapshotReason } from "../interface-layout-history";

export const SAVED_PROMPTS_MANAGEMENT_LINK: WorkbenchManagementLink = {
  labelKey: "settings-ui-layout.item_saved_prompts",
  targetNameKey: "settings-ui-layout.item_saved_prompts",
  route: { category: "skills", anchor: "saved-prompts" },
  assistantScoped: true,
};

export function historyReasonLabel(reason: LayoutSnapshotReason): string {
  switch (reason) {
    case "pre_edit":
      return t("settings-ui-layout.history_reason_pre_edit");
    case "settled":
      return t("settings-ui-layout.history_reason_settled");
    case "before_restore":
      return t("settings-ui-layout.history_reason_before_restore");
    case "before_rollback":
      return t("settings-ui-layout.history_reason_before_rollback");
  }
}

export function formatHistoryRelativeTime(createdAt: number, nowMs: number): string {
  const diffSec = Math.max(0, Math.floor((nowMs - createdAt) / 1000));
  if (diffSec < 60) return t("settings-ui-layout.history_time_just_now");
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return t("settings-ui-layout.history_time_minutes_ago", { count: diffMin });
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return t("settings-ui-layout.history_time_hours_ago", { count: diffHr });
  const diffDays = Math.floor(diffHr / 24);
  return t("settings-ui-layout.history_time_days_ago", { count: diffDays });
}

export function formatHistoryExactTime(createdAt: number, nowMs: number): { short: string; full: string } {
  const date = new Date(createdAt);
  const nowDate = new Date(nowMs);
  const sameDay =
    date.getFullYear() === nowDate.getFullYear() &&
    date.getMonth() === nowDate.getMonth() &&
    date.getDate() === nowDate.getDate();
  try {
    const loc = formatLocale();
    const short = new Intl.DateTimeFormat(
      loc,
      sameDay
        ? { hour: "2-digit", minute: "2-digit", hour12: false }
        : { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false },
    ).format(date);
    const full = new Intl.DateTimeFormat(loc, {
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    }).format(date);
    return { short, full };
  } catch {
    const iso = date.toISOString();
    return { short: iso.slice(11, 16), full: iso };
  }
}

export function formatHistorySummary(entry: LayoutHistoryEntry): string {
  const parts: string[] = [];
  if (entry.summary.publicRegions > 0) {
    parts.push(
      t("settings-ui-layout.history_summary_regions", { count: entry.summary.publicRegions }),
      t("settings-ui-layout.history_summary_overrides", { count: entry.summary.publicOverrides }),
    );
  }
  if (entry.summary.hasPrivateOverrides) {
    parts.push(t("settings-ui-layout.history_summary_private"));
  }
  if (entry.summary.hasSidebarCustom) {
    parts.push(t("settings-ui-layout.history_summary_sidebar"));
  }
  if (entry.summary.hasOverviewCustom) {
    parts.push(t("settings-ui-layout.history_summary_overview"));
  }
  return parts.length > 0 ? parts.join(" · ") : t("settings-ui-layout.history_summary_default");
}

export function visibilityModesFor(region: WorkbenchRegionDef, item?: WorkbenchItemDef): readonly UIPlacementVisibility[] {
  if (item?.id === MESSAGE_BACKGROUND_ACTIVITY) return ["hidden", "pinned"];
  if (item?.menuOnly) return ["more", "hidden"];
  if (region.containerKind === "ordered_with_more") return ["pinned", "more", "hidden"];
  return ["pinned", "hidden"];
}

export function visibilityLabelFor(region: WorkbenchRegionDef, mode: UIPlacementVisibility, itemId?: string): string {
  if (itemId === MESSAGE_BACKGROUND_ACTIVITY) {
    return t(
      mode === "pinned"
        ? "settings-ui-layout.vis_background_pinned"
        : "settings-ui-layout.vis_background_hidden",
    );
  }
  if (region.id === "core/navigation.mobile-tab-bar") {
    return t(mode === "pinned" ? "settings-ui-layout.vis_tab_pinned" : "settings-ui-layout.vis_tab_hidden");
  }
  return t(`settings-ui-layout.vis_${mode}`);
}

export function formatClients(clients: readonly WorkbenchPlatform[]): string {
  return clients.map((c) => t(`settings-ui-layout.platform_${c}`)).join(" · ");
}

export function formatLimitTextFor(region: WorkbenchRegionDef, opt: number): string {
  return opt === 0
    ? t(
        region.id === "core/navigation.sidebar-conversations"
          ? "settings-ui-layout.limit_all_items"
          : "settings-ui-layout.limit_unlimited",
      )
    : t("settings-ui-layout.limit_unit", { count: opt });
}

export function formatManagementLinkTitle(link: WorkbenchManagementLink, assistantName: string): string {
  if (link.assistantScoped && link.targetNameKey) {
    return t("settings-ui-layout.link_manage_assistant_item", {
      assistant: assistantName,
      item: t(link.targetNameKey),
    });
  }
  return t(link.labelKey);
}

export function formatManagementLinkText(link: WorkbenchManagementLink, assistantName: string, compact: boolean): string {
  if (link.assistantScoped && link.targetNameKey && !compact) {
    return t("settings-ui-layout.link_manage_assistant_item", {
      assistant: assistantName,
      item: t(link.targetNameKey),
    });
  }
  return t(link.labelKey);
}

export function VariantThumb({ kind }: { kind: WorkbenchVariantDef["thumb"] }) {
  return (
    <span className="uil-style-thumb" data-thumb={kind} aria-hidden="true">
      {kind === "rail" ? (
        <>
          <span className="uil-th-rail" />
          <span className="uil-th-body" />
        </>
      ) : kind === "pill" ? (
        <span className="uil-th-pill" />
      ) : kind === "compact" ? (
        <>
          <span className="uil-th-bar uil-th-bar-slim" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : kind === "enhanced" ? (
        <>
          <span className="uil-th-bar uil-th-bar-accent" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      ) : (
        <>
          <span className="uil-th-bar" />
          <span className="uil-th-lines">
            <span className="uil-th-line" />
            <span className="uil-th-line uil-th-line-short" />
          </span>
        </>
      )}
    </span>
  );
}
