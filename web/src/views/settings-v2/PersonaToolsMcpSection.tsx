// Block 2 of Settings v2 Capabilities › Skills & Tools (#28440):
// High-attention Persona Tools & External MCP management with Tabs, sticky search/filter/sort,
// explicit default_state distinction, S2 high-sensitivity lock, tool-visibility toggle,
// custom/extension MCP maintenance, and bounded internal scroll.
import { useId, useMemo, useState } from "react";
import { t } from "../../i18n";
import { bytes, when, whenExact } from "../../lib/format";
import { Button, Collapse, Dialog, IconButton, Loading, SECRET_INPUT, Switch } from "../../ui/atoms";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { TabPanel, Tabs } from "../../ui/Tabs";
import { Group, Pill, RowConfirm, RowFailed, SettingsHint } from "../settings/SettingsParts";
import {
  resolveExtensionDetailJump,
  type ManagerExtensionCatalog,
  type OpenIntegrationHandler,
} from "../settings/extension-detail-jump";
import {
  buildCustomMCPServerUpdate,
  effectiveMCPPinMode,
  formatAvgDuration,
  formatRatePercent,
  isValidMCPEnvKey,
  isValidMCPServerName,
  type CapabilityLoadingState,
  type CapabilityPinMode,
  type CapabilityScene,
  type CapabilityUsageEntry,
  type CustomMCPFormInput,
  type ManagedMCPServer,
  type ManagedMCPServers,
  type MCPServerUpdate,
  type MCPTransport,
} from "./capabilities-api";

type InnerTab = "tools" | "mcp";
type ToolFilter = "all" | "eager" | "recommended" | "disabled";
type ToolSort = "calls" | "fold_rate" | "size" | "name";

const TOOL_FILTERS: readonly ToolFilter[] = ["all", "eager", "recommended", "disabled"];
const PIN_MODES: readonly CapabilityPinMode[] = ["default", "pinned", "folded"];
const TRANSPORTS: readonly MCPTransport[] = ["stdio", "http"];

export interface PersonaToolsMcpSectionProps {
  manager?: string;
  scene: CapabilityScene;
  usageLoading: boolean;
  usageError: string;
  usageUnsupported: boolean;
  toolEntries: readonly CapabilityUsageEntry[];
  mcpUsageByName: ReadonlyMap<string, CapabilityUsageEntry>;
  mcpState: ManagedMCPServers | null;
  mcpLoading: boolean;
  mcpError: string;
  mcpUnsupported: boolean;
  installedExtensions?: ManagerExtensionCatalog | null;
  busyKey: string | null;
  onSetToolPin: (toolName: string, mode: CapabilityPinMode) => Promise<void>;
  onToggleToolVisibility: (toolName: string, enabled: boolean) => Promise<void>;
  onSaveMCPServer: (update: MCPServerUpdate, clearOverride?: boolean) => Promise<void>;
  onOpenIntegration?: OpenIntegrationHandler;
  onInspectTool?: (toolName: string) => void;
  onRetryUsage: () => void;
  onRetryMcp: () => void;
  /** Switches the page from the read-only all-scenes overview back to an editable scene. */
  onSelectEditableScene?: () => void;
}

export function defaultStateLabel(state: CapabilityLoadingState): string {
  switch (state) {
    case "eager":
      return t("settings-v2.cap_default_eager");
    case "folded":
      return t("settings-v2.cap_default_folded");
    case "aggregate":
      return t("settings-v2.cap_default_aggregate");
    case "excluded":
    default:
      return t("settings-v2.cap_default_excluded");
  }
}

function defaultStateShort(state: CapabilityLoadingState): string {
  switch (state) {
    case "eager":
      return t("settings-v2.cap_state_eager");
    case "folded":
      return t("settings-v2.cap_state_folded");
    case "aggregate":
      return t("settings-v2.cap_state_aggregate");
    case "excluded":
    default:
      return t("settings-v2.cap_state_excluded");
  }
}

function sourceLabel(source: string): string {
  switch (source) {
    case "persona":
      return t("settings-v2.cap_source_persona");
    case "extension":
      return t("settings-v2.cap_source_extension");
    case "phone":
      return t("settings-v2.cap_source_phone");
    default:
      return source || t("settings-v2.cap_source_unknown");
  }
}

export function PersonaToolsMcpSection({
  manager,
  scene,
  usageLoading,
  usageError,
  usageUnsupported,
  toolEntries,
  mcpUsageByName,
  mcpState,
  mcpLoading,
  mcpError,
  mcpUnsupported,
  installedExtensions,
  busyKey,
  onSetToolPin,
  onToggleToolVisibility,
  onSaveMCPServer,
  onOpenIntegration,
  onInspectTool,
  onRetryUsage,
  onRetryMcp,
  onSelectEditableScene,
}: PersonaToolsMcpSectionProps) {
  const readOnly = scene === "all";
  const tabBase = useId();
  const [activeTab, setActiveTab] = useState<InnerTab>("tools");
  const [toolQuery, setToolQuery] = useState("");
  const [toolFilter, setToolFilter] = useState<ToolFilter>("all");
  const [toolSort, setToolSort] = useState<ToolSort>("calls");
  const [expandedTool, setExpandedTool] = useState<string | null>(null);

  const [mcpQuery, setMcpQuery] = useState("");
  const [deletingMcp, setDeletingMcp] = useState<string | null>(null);
  const [editingMcp, setEditingMcp] = useState<{ open: boolean; server: ManagedMCPServer | null; nonce: number }>({
    open: false,
    server: null,
    nonce: 0,
  });

  const filteredTools = useMemo(() => {
    const q = toolQuery.trim().toLowerCase();
    // The aggregate view has no single-scene states to filter on; never carry a hidden
    // scene-specific filter into it.
    const filter = readOnly ? "all" : toolFilter;
    const list = toolEntries.filter((entry) => {
      if (filter === "eager" && entry.effective_state !== "eager") return false;
      if (filter === "recommended" && entry.recommendation === "none") return false;
      if (filter === "disabled" && entry.visibility !== "disabled") return false;
      if (!q) return true;
      const hay = `${entry.name} ${entry.source} ${entry.description ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
    return [...list].sort((a, b) => {
      switch (toolSort) {
        case "fold_rate":
          return (b.fold_rate - a.fold_rate) || (b.calls_folded - a.calls_folded) || a.name.localeCompare(b.name);
        case "size":
          return (b.schema_bytes - a.schema_bytes) || a.name.localeCompare(b.name);
        case "name":
          return a.name.localeCompare(b.name);
        case "calls":
        default:
          return (b.calls_total - a.calls_total) || (b.schema_bytes - a.schema_bytes) || a.name.localeCompare(b.name);
      }
    });
  }, [readOnly, toolEntries, toolFilter, toolQuery, toolSort]);

  const mcpServers = mcpState?.mcp_servers ?? [];
  const filteredMcp = useMemo(() => {
    const q = mcpQuery.trim().toLowerCase();
    if (!q) return mcpServers;
    return mcpServers.filter((srv) => {
      const hay = `${srv.name} ${srv.source} ${srv.extension_id ?? ""} ${srv.command ?? ""} ${srv.url_host ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
  }, [mcpQuery, mcpServers]);

  const openAddMcp = () => setEditingMcp((cur) => ({ open: true, server: null, nonce: cur.nonce + 1 }));
  const openEditMcp = (server: ManagedMCPServer) =>
    setEditingMcp((cur) => ({ open: true, server, nonce: cur.nonce + 1 }));

  return (
    <>
      <Group
        anchor="tools-mcp"
        tocTitle={t("settings-v2.cap_tools_mcp_toc")}
        title={t("settings-v2.cap_tools_mcp_title")}
        footer={
          activeTab === "tools"
            ? t(readOnly ? "settings-v2.cap_tools_aggregate_footer" : "settings-v2.cap_tools_footer")
            : t("settings-v2.cap_mcp_footer")
        }
      >
        <div className="sv2-cap-tabs-bar">
          <Tabs
            idBase={tabBase}
            label={t("settings-v2.cap_tools_mcp_tablist")}
            value={activeTab}
            onChange={setActiveTab}
            items={[
              {
                id: "tools",
                label: t("settings-v2.cap_tab_tools"),
                count: toolEntries.length,
                testId: "cap-tab-tools",
              },
              {
                id: "mcp",
                label: t("settings-v2.cap_tab_mcp"),
                count: mcpServers.length,
                testId: "cap-tab-mcp",
              },
            ]}
          />
        </div>

        {activeTab === "tools" && (
          <TabPanel idBase={tabBase} id="tools" data-cap-panel="tools">
            {usageUnsupported ? (
              <SettingsHint>{t("settings-v2.cap_unsupported_hub")}</SettingsHint>
            ) : usageLoading && toolEntries.length === 0 ? (
              <div className="px-4 py-4">
                <Loading />
              </div>
            ) : usageError && toolEntries.length === 0 ? (
              <RowFailed text={usageError} retry={t("settings-skills.retry")} onRetry={onRetryUsage} />
            ) : (
              <div className="sv2-cap-scroll-box" data-cap-tools-scroll="">
                {readOnly && (
                  <div className="sv2-cap-readonly-note" data-cap-aggregate-note="" role="status">
                    <Icon name="info" size={14} className="shrink-0 text-ink-3" />
                    <span className="min-w-0 flex-1">{t("settings-v2.cap_tools_aggregate_hint")}</span>
                    {onSelectEditableScene && (
                      <Button tone="secondary" size="sm" testId="cap-aggregate-edit-tools" onClick={onSelectEditableScene}>
                        {t("settings-v2.cap_aggregate_edit_short")}
                      </Button>
                    )}
                  </div>
                )}
                <div className="sv2-cap-sticky-toolbar">
                  <div className="sv2-cap-toolbar-row">
                    <SearchField
                      value={toolQuery}
                      onChange={setToolQuery}
                      placeholder={t("settings-v2.cap_tools_search_placeholder")}
                      tone="inset"
                      className="min-w-0 flex-1"
                    />
                    <label className="sv2-cap-sort-wrap">
                      <span className="sr-only">{t("settings-v2.cap_sort_label")}</span>
                      <select
                        aria-label={t("settings-v2.cap_sort_label")}
                        data-cap-tool-sort=""
                        value={toolSort}
                        onChange={(e) => setToolSort(e.target.value as ToolSort)}
                        className="sv2-cap-select"
                      >
                        <option value="calls">{t("settings-v2.cap_sort_calls")}</option>
                        <option value="fold_rate">{t("settings-v2.cap_sort_fold_rate")}</option>
                        <option value="size">{t("settings-v2.cap_sort_size")}</option>
                        <option value="name">{t("settings-v2.cap_sort_name")}</option>
                      </select>
                    </label>
                  </div>

                  <div className="sv2-cap-filter-row">
                    {!readOnly && (
                      <SegmentedTrack
                        role="radiogroup"
                        label={t("settings-v2.cap_filter_label")}
                        className="sv2-cap-seg sv2-cap-seg-scroll"
                        thumbClassName="sv2-cap-seg-thumb"
                      >
                        {TOOL_FILTERS.map((f, idx) => {
                          const selected = toolFilter === f;
                          return (
                            <button
                              key={f}
                              type="button"
                              role="radio"
                              aria-checked={selected}
                              data-selected={selected ? "true" : undefined}
                              data-cap-filter={f}
                              tabIndex={selected ? 0 : -1}
                              onClick={() => setToolFilter(f)}
                              onKeyDown={(e) =>
                                onSegmentKey(e, idx, TOOL_FILTERS.length, (j) => setToolFilter(TOOL_FILTERS[j]))
                              }
                              className="sv2-cap-seg-btn"
                            >
                              {f === "all"
                                ? t("settings-v2.cap_filter_all")
                                : f === "eager"
                                  ? t("settings-v2.cap_filter_eager")
                                  : f === "recommended"
                                    ? t("settings-v2.cap_filter_recommended")
                                    : t("settings-v2.cap_filter_disabled")}
                            </button>
                          );
                        })}
                      </SegmentedTrack>
                    )}
                    <span className="sv2-cap-count-label tabular-nums">
                      {t("settings-v2.cap_showing_count", {
                        shown: filteredTools.length,
                        total: toolEntries.length,
                      })}
                    </span>
                  </div>
                </div>

                {filteredTools.length === 0 ? (
                  <SettingsHint>{t("settings-v2.cap_tools_empty")}</SettingsHint>
                ) : (
                  <div className="divide-y divide-line">
                    {filteredTools.map((entry) => {
                      const expanded = expandedTool === entry.name;
                      const isDisabled = entry.visibility === "disabled";
                      const pinBusy = busyKey === `pin:tool:${entry.name}`;
                      const visBusy = busyKey === `vis:${entry.name}`;
                      const stateBadgeText =
                        entry.effective_state === "aggregate"
                          ? defaultStateShort(entry.effective_state)
                          : entry.loading_reason
                            ? defaultStateShort(entry.effective_state)
                            : entry.pin_override === "default"
                              ? defaultStateLabel(entry.default_state)
                              : entry.pin_override === "pinned"
                                ? t("settings-v2.cap_manual_pinned")
                                : t("settings-v2.cap_manual_folded");
                      const stateTone =
                        entry.effective_state === "eager"
                          ? "accent"
                          : entry.effective_state === "excluded"
                            ? undefined
                            : undefined;

                      return (
                        <div
                          key={entry.name}
                          className="sv2-cap-item"
                          data-cap-tool-row={entry.name}
                          data-disabled={isDisabled ? "true" : undefined}
                        >
                          <div className="sv2-cap-row">
                            <button
                              type="button"
                              aria-expanded={expanded}
                              data-cap-tool-expand={entry.name}
                              onClick={() => setExpandedTool((cur) => (cur === entry.name ? null : entry.name))}
                              className="sv2-cap-row-main"
                            >
                              <div className="sv2-cap-title-line">
                                <span className="sv2-cap-name font-mono truncate">{entry.name}</span>
                                <Pill>{sourceLabel(entry.source)}</Pill>
                                <Pill tone={stateTone} data-cap-state-badge={entry.name}>
                                  {stateBadgeText}
                                </Pill>
                                {entry.pin_override !== "default" && (
                                  <span className="sv2-cap-default-ref" data-cap-default-ref={entry.name}>
                                    {t("settings-v2.cap_system_default_ref", {
                                      state: defaultStateShort(entry.default_state),
                                    })}
                                  </span>
                                )}
                                {entry.recommendation === "pin" && (
                                  <Pill tone="green" data-cap-recommend="pin">
                                    {t("settings-v2.cap_recommend_pin")}
                                  </Pill>
                                )}
                                {entry.recommendation === "fold" && (
                                  <Pill tone="orange" data-cap-recommend="fold">
                                    {t("settings-v2.cap_recommend_fold")}
                                  </Pill>
                                )}
                                {isDisabled && (
                                  <Pill tone="red">{t("settings-v2.cap_disabled_badge")}</Pill>
                                )}
                              </div>

                              <div className="sv2-cap-metrics tabular-nums">
                                <span>
                                  {t("settings-v2.cap_metric_calls", {
                                    total: entry.calls_total,
                                    direct: entry.calls_direct,
                                    folded: entry.calls_folded,
                                  })}
                                </span>
                                <span>
                                  {t("settings-v2.cap_metric_fold_rate", {
                                    rate: formatRatePercent(entry.fold_rate),
                                  })}
                                </span>
                                <span className={entry.error_rate > 0 ? "text-red" : undefined}>
                                  {t("settings-v2.cap_metric_error_rate", {
                                    rate: formatRatePercent(entry.error_rate),
                                  })}
                                </span>
                                <span>
                                  {entry.loading_reason
                                    ? t("settings-v2.cap_weighted_tool_size", { bytes: entry.schema_bytes })
                                    : bytes(entry.schema_bytes)}
                                </span>
                                <Icon
                                  name="chevron"
                                  size={11}
                                  stroke={2.2}
                                  className="sv2-skill-chevron"
                                  style={{ transform: expanded ? "rotate(180deg)" : "none" }}
                                />
                              </div>

                              {entry.sensitive_locked && (
                                <div className="sv2-cap-sensitive-note" data-cap-sensitive-note={entry.name}>
                                  <Icon name="lock" size={11} stroke={2.1} className="shrink-0" />
                                  <span>{t("settings-v2.cap_sensitive_locked_hint")}</span>
                                </div>
                              )}
                            </button>

                            <div className="sv2-cap-row-actions">
                              {onInspectTool && (
                                <IconButton
                                  icon="read"
                                  size={26}
                                  iconSize={13}
                                  label={t("settings-v2.cap_inspect_tool_aria", { name: entry.name })}
                                  title={t("settings-v2.cap_inspect_view_content")}
                                  testId={`cap-tool-inspect-${entry.name}`}
                                  onClick={() => onInspectTool(entry.name)}
                                />
                              )}
                              {!readOnly && entry.visibility !== undefined && (
                                <div className="sv2-cap-switch-wrap">
                                  <Switch
                                    on={!isDisabled}
                                    disabled={visBusy}
                                    label={t("settings-v2.cap_tool_toggle_aria", { name: entry.name })}
                                    title={t("settings-v2.cap_tool_toggle_hint", { scene })}
                                    onChange={(nextOn) => void onToggleToolVisibility(entry.name, nextOn)}
                                  />
                                </div>
                              )}

                              {!readOnly && (
                                <PinModeControl
                                  itemName={entry.name}
                                  value={entry.pin_override}
                                  defaultState={entry.default_state}
                                  sensitiveLocked={entry.sensitive_locked}
                                  disabled={pinBusy}
                                  onChange={(nextMode) => void onSetToolPin(entry.name, nextMode)}
                                />
                              )}
                            </div>
                          </div>

                          <Collapse open={expanded} lazy>
                            <div className="sv2-skill-detail" data-cap-tool-detail={entry.name}>
                              {entry.description ? (
                                <p className="sv2-skill-detail-desc">{entry.description}</p>
                              ) : (
                                <p className="sv2-skill-detail-empty">{t("settings-v2.cap_no_description")}</p>
                              )}
                              <dl className="sv2-skill-meta">
                                <dt>{t("settings-v2.cap_detail_last_used")}</dt>
                                <dd title={whenExact(entry.last_used_at) || undefined}>
                                  {when(entry.last_used_at) || t("settings-v2.cap_never_used")}
                                </dd>
                                <dt>{t("settings-v2.cap_detail_avg_duration")}</dt>
                                <dd className="tabular-nums">{formatAvgDuration(entry.avg_duration_ms)}</dd>
                                <dt>{t("settings-v2.cap_detail_default_policy")}</dt>
                                <dd>{defaultStateLabel(entry.default_state)}</dd>
                                {entry.loading_reason && (
                                  <>
                                    <dt>{t("settings-v2.cap_detail_requested")}</dt>
                                    <dd>{t(`settings-v2.cap_requested_${entry.pin_override}`)}</dd>
                                    <dt>{t("settings-v2.cap_detail_loading_reason")}</dt>
                                    <dd>{t(`settings-v2.cap_reason_${entry.loading_reason}`)}</dd>
                                  </>
                                )}
                                {typeof entry.calls_discovered === "number" && (
                                  <>
                                    <dt>{t("settings-v2.cap_detail_discovered")}</dt>
                                    <dd className="tabular-nums">{entry.calls_discovered}</dd>
                                  </>
                                )}
                                <dt>{t("settings-v2.cap_detail_errors")}</dt>
                                <dd className="tabular-nums">{entry.calls_error}</dd>
                              </dl>
                              {onInspectTool && (
                                <div className="sv2-skill-detail-actions">
                                  <Button
                                    tone="secondary"
                                    size="sm"
                                    icon="read"
                                    testId={`cap-tool-inspect-detail-${entry.name}`}
                                    onClick={() => onInspectTool(entry.name)}
                                  >
                                    {t("settings-v2.cap_inspect_tool_full_action")}
                                  </Button>
                                </div>
                              )}
                            </div>
                          </Collapse>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </TabPanel>
        )}

        {activeTab === "mcp" && (
          <TabPanel idBase={tabBase} id="mcp" data-cap-panel="mcp">
            {mcpUnsupported ? (
              <SettingsHint>{t("settings-v2.cap_mcp_unsupported")}</SettingsHint>
            ) : mcpLoading && !mcpState ? (
              <div className="px-4 py-4">
                <Loading />
              </div>
            ) : mcpError && !mcpState ? (
              <RowFailed text={mcpError} retry={t("settings-skills.retry")} onRetry={onRetryMcp} />
            ) : (
              <div className="sv2-cap-scroll-box" data-cap-mcp-scroll="">
                <div className="sv2-cap-sticky-toolbar">
                  <div className="sv2-cap-toolbar-row">
                    <SearchField
                      value={mcpQuery}
                      onChange={setMcpQuery}
                      placeholder={t("settings-v2.cap_mcp_search_placeholder")}
                      tone="inset"
                      className="min-w-0 flex-1"
                    />
                    {!readOnly && (
                      <Button
                        tone="secondary"
                        size="sm"
                        icon="plus"
                        testId="cap-mcp-add"
                        onClick={openAddMcp}
                      >
                        {t("settings-v2.cap_mcp_add")}
                      </Button>
                    )}
                  </div>
                </div>

                {mcpState && !mcpState.extensions_available && (
                  <SettingsHint caution>{t("settings-v2.cap_mcp_extensions_unavailable")}</SettingsHint>
                )}

                {filteredMcp.length === 0 ? (
                  <SettingsHint>{t("settings-v2.cap_mcp_empty")}</SettingsHint>
                ) : (
                  <div className="divide-y divide-line">
                    {filteredMcp.map((srv) => {
                      const stats = mcpUsageByName.get(srv.name);
                      const pinValue = effectiveMCPPinMode(srv);
                      const isCustom = srv.source === "custom";
                      const busy = busyKey === `mcp:${srv.source}:${srv.name}`;
                      const endpoint = srv.transport === "http" ? srv.url_host : srv.command;
                      const extensionJump =
                        !isCustom && srv.enabled && onOpenIntegration
                          ? resolveExtensionDetailJump(manager, srv.extension_id, installedExtensions?.extensions, {
                              catalogManagerId: installedExtensions?.managerId,
                            })
                          : null;
                      return (
                        <div
                          key={`${srv.source}:${srv.extension_id ?? ""}:${srv.name}`}
                          className="sv2-cap-item"
                          data-cap-mcp-row={srv.name}
                          data-mcp-source={srv.source}
                          data-disabled={!srv.enabled ? "true" : undefined}
                        >
                          <div className="sv2-cap-row">
                            <div className="sv2-cap-row-main sv2-cap-row-static">
                              <div className="sv2-cap-title-line">
                                <span className="sv2-cap-name font-mono truncate">{srv.name}</span>
                                <Pill tone={isCustom ? "accent" : undefined}>
                                  {isCustom
                                    ? t("settings-v2.cap_mcp_source_custom")
                                    : srv.extension_id
                                      ? t("settings-v2.cap_mcp_source_extension_id", { id: srv.extension_id })
                                      : t("settings-v2.cap_mcp_source_extension")}
                                </Pill>
                                <Pill tone="outline">{srv.transport}</Pill>
                                {srv.has_secrets && (
                                  <Pill tone="green" data-mcp-has-secrets={srv.name}>
                                    {t("settings-v2.cap_mcp_secrets_saved")}
                                  </Pill>
                                )}
                                {!srv.enabled && <Pill tone="red">{t("settings-v2.cap_disabled_badge")}</Pill>}
                              </div>

                              <div className="sv2-cap-metrics tabular-nums">
                                {endpoint && <span className="font-mono truncate">{endpoint}</span>}
                                {stats && (
                                  <span>
                                    {t("settings-v2.cap_metric_calls_short", { total: stats.calls_total })}
                                  </span>
                                )}
                                {stats && stats.calls_error > 0 && (
                                  <span className="text-red">
                                    {t("settings-v2.cap_metric_error_rate", {
                                      rate: formatRatePercent(stats.error_rate),
                                    })}
                                  </span>
                                )}
                                {!isCustom && (
                                  <span>{t("settings-v2.cap_mcp_extension_readonly_note")}</span>
                                )}
                              </div>

                              {srv.env_keys.length > 0 && (
                                <div className="sv2-cap-env-pills">
                                  {srv.env_keys.map((k) => (
                                    <span key={k} className="sv2-cap-env-chip font-mono">
                                      {k}
                                    </span>
                                  ))}
                                </div>
                              )}
                            </div>

                            {(!readOnly || extensionJump) && (
                            <div className="sv2-cap-row-actions">
                              {extensionJump && onOpenIntegration && (
                                <Button
                                  tone="quiet"
                                  size="sm"
                                  icon="plug"
                                  testId={`cap-mcp-open-ext-${srv.name}`}
                                  data-extension-jump-manager={extensionJump.managerId}
                                  data-extension-jump-id={extensionJump.extensionId}
                                  onClick={() => onOpenIntegration(extensionJump.route)}
                                >
                                  {t("settings-v2.cap_mcp_manage_in_extension")}
                                </Button>
                              )}
                              {!readOnly && (
                              <>
                              <PinModeControl
                                itemName={srv.name}
                                value={pinValue}
                                defaultState="folded"
                                sensitiveLocked={false}
                                disabled={busy}
                                onChange={(nextMode) => {
                                  const update: MCPServerUpdate = isCustom
                                    ? { name: srv.name, source: "custom", pin_mode: nextMode }
                                    : {
                                        name: srv.name,
                                        source: "extension",
                                        extension_id: srv.extension_id,
                                        pin_mode: nextMode,
                                      };
                                  // The parent reports a failed save; consume only the otherwise-unhandled rejection here.
                                  void onSaveMCPServer(update, Boolean(srv.pin_override)).catch(() => undefined);
                                }}
                              />

                              {isCustom && (
                                <>
                                  <Switch
                                    on={srv.enabled}
                                    disabled={busy}
                                    label={t("settings-v2.cap_mcp_toggle_aria", { name: srv.name })}
                                    onChange={(nextOn) =>
                                      void onSaveMCPServer({
                                        name: srv.name,
                                        source: "custom",
                                        enabled: nextOn ? "enabled" : "disabled",
                                      })
                                    }
                                  />
                                  <Button
                                    tone="quiet"
                                    size="sm"
                                    icon="pencil"
                                    disabled={busy}
                                    testId={`cap-mcp-edit-${srv.name}`}
                                    onClick={() => openEditMcp(srv)}
                                  >
                                    {t("settings-v2.cap_mcp_edit")}
                                  </Button>
                                  <RowConfirm
                                    open={deletingMcp === srv.name}
                                    confirm={t("settings-v2.cap_mcp_delete_confirm")}
                                    busy={busy}
                                    onCancel={() => setDeletingMcp(null)}
                                    onConfirm={async () => {
                                      await onSaveMCPServer({
                                        name: srv.name,
                                        source: "custom",
                                        delete: true,
                                      });
                                      setDeletingMcp(null);
                                    }}
                                    trigger={
                                      <Button
                                        tone="quiet"
                                        size="sm"
                                        icon="trash"
                                        disabled={busy}
                                        testId={`cap-mcp-delete-${srv.name}`}
                                        onClick={() => setDeletingMcp(srv.name)}
                                      >
                                        {t("settings-v2.cap_mcp_delete")}
                                      </Button>
                                    }
                                  />
                                </>
                              )}
                              </>
                              )}
                            </div>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </TabPanel>
        )}
      </Group>

      <CustomMCPDialog
        key={editingMcp.nonce}
        open={editingMcp.open}
        server={editingMcp.server}
        onClose={() => setEditingMcp((cur) => ({ ...cur, open: false }))}
        onSubmit={async (update) => {
          await onSaveMCPServer(update);
          setEditingMcp((cur) => ({ ...cur, open: false }));
        }}
      />
    </>
  );
}

function PinModeControl({
  itemName,
  value,
  defaultState,
  sensitiveLocked,
  disabled,
  onChange,
}: {
  itemName: string;
  value: CapabilityPinMode;
  defaultState: CapabilityLoadingState;
  sensitiveLocked: boolean;
  disabled?: boolean;
  onChange: (next: CapabilityPinMode) => void;
}) {
  const defaultTip = defaultStateLabel(defaultState);
  return (
    <div
      role="radiogroup"
      aria-label={t("settings-v2.cap_pin_control_aria", { name: itemName })}
      className="sv2-cap-pin-group"
      data-cap-pin-control={itemName}
    >
      {PIN_MODES.map((mode, idx) => {
        const selected = value === mode;
        const lockBlocked = mode === "pinned" && sensitiveLocked;
        const isBtnDisabled = Boolean(disabled) || lockBlocked;
        const label =
          mode === "default"
            ? t("settings-v2.cap_pin_default")
            : mode === "pinned"
              ? t("settings-v2.cap_pin_pinned")
              : t("settings-v2.cap_pin_folded");
        const tip =
          lockBlocked
            ? t("settings-v2.cap_sensitive_locked_hint")
            : mode === "default"
              ? defaultTip
              : undefined;
        return (
          <button
            key={mode}
            type="button"
            role="radio"
            aria-checked={selected}
            aria-disabled={isBtnDisabled || undefined}
            disabled={isBtnDisabled}
            title={tip}
            tabIndex={selected ? 0 : -1}
            data-cap-pin-opt={`${itemName}:${mode}`}
            data-selected={selected ? "true" : undefined}
            onClick={() => {
              if (!selected && !isBtnDisabled) onChange(mode);
            }}
            onKeyDown={(e) => {
              onSegmentKey(e, idx, PIN_MODES.length, (j) => {
                const candidate = PIN_MODES[j];
                if (candidate === "pinned" && sensitiveLocked) return;
                if (!disabled && candidate !== value) onChange(candidate);
              });
            }}
            className="sv2-cap-pin-btn"
          >
            {lockBlocked && <Icon name="lock" size={10} stroke={2.2} className="shrink-0" />}
            <span>{label}</span>
          </button>
        );
      })}
    </div>
  );
}

function CustomMCPDialog({
  open,
  server,
  onClose,
  onSubmit,
}: {
  open: boolean;
  server: ManagedMCPServer | null;
  onClose: () => void;
  onSubmit: (update: MCPServerUpdate) => Promise<void>;
}) {
  const isEdit = Boolean(server);
  const [name, setName] = useState(server?.name ?? "");
  const [transport, setTransport] = useState<MCPTransport>(server?.transport ?? "stdio");
  const [command, setCommand] = useState("");
  const [argsText, setArgsText] = useState("");
  const [url, setUrl] = useState("");
  const [enabled, setEnabled] = useState(server?.enabled ?? true);
  const [pinMode, setPinMode] = useState<CapabilityPinMode>(server?.pin_mode ?? "default");
  const [existingEnvValues, setExistingEnvValues] = useState<Record<string, string>>({});
  const [removedEnvKeys, setRemovedEnvKeys] = useState<string[]>([]);
  const [newEnvRows, setNewEnvRows] = useState<Array<{ key: string; value: string }>>([]);
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");

  const toggleRemoveExistingKey = (key: string) => {
    setRemovedEnvKeys((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]));
  };

  const handleSave = async () => {
    setFormError("");
    const trimmedName = (server ? server.name : name).trim();
    if (!isEdit && !isValidMCPServerName(trimmedName)) {
      setFormError(t("settings-v2.cap_mcp_err_name"));
      return;
    }
    const transportChanged = Boolean(server && server.transport !== transport);
    if (transport === "stdio") {
      if ((!isEdit || transportChanged) && !command.trim()) {
        setFormError(t("settings-v2.cap_mcp_err_command"));
        return;
      }
      for (const row of newEnvRows) {
        if (!row.key.trim() && !row.value) continue;
        if (!isValidMCPEnvKey(row.key.trim())) {
          setFormError(t("settings-v2.cap_mcp_err_env_key", { key: row.key.trim() || "(empty)" }));
          return;
        }
      }
    } else {
      if ((!isEdit || transportChanged) && !url.trim()) {
        setFormError(t("settings-v2.cap_mcp_err_url"));
        return;
      }
      if (url.trim()) {
        try {
          const parsed = new URL(url.trim());
          if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || !parsed.hostname || parsed.username || parsed.password) {
            setFormError(t("settings-v2.cap_mcp_err_url"));
            return;
          }
        } catch {
          setFormError(t("settings-v2.cap_mcp_err_url"));
          return;
        }
      }
    }

    const envEntries: Array<{ key: string; value: string }> = [];
    for (const [k, v] of Object.entries(existingEnvValues)) {
      if (!removedEnvKeys.includes(k) && v) {
        envEntries.push({ key: k, value: v });
      }
    }
    for (const row of newEnvRows) {
      const k = row.key.trim();
      if (k && row.value) {
        envEntries.push({ key: k, value: row.value });
      }
    }

    const input: CustomMCPFormInput = {
      name: trimmedName,
      transport,
      command,
      argsText,
      url,
      enabled,
      pinMode,
      envEntries,
      removedEnvKeys,
    };
    const payload = buildCustomMCPServerUpdate(input, server);

    setSaving(true);
    try {
      await onSubmit(payload);
    } catch (e) {
      setFormError(e instanceof Error ? e.message : String(e));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!saving) onClose();
      }}
      title={isEdit ? t("settings-v2.cap_mcp_dialog_edit", { name: server?.name ?? "" }) : t("settings-v2.cap_mcp_dialog_add")}
      width={500}
      footer={
        <div className="flex flex-1 items-center justify-end gap-2">
          <Button tone="quiet" disabled={saving} onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={saving} testId="cap-mcp-dialog-save" onClick={() => void handleSave()}>
            {isEdit ? t("settings-v2.cap_mcp_save") : t("settings-v2.cap_mcp_create")}
          </Button>
        </div>
      }
    >
      <div className="flex flex-col gap-3">
        {formError && <ErrorNotice role="alert" message={formError} />}

        <div className="flex flex-col gap-1">
          <label className="text-label font-medium text-ink-2" htmlFor="cap-mcp-name">
            {t("settings-v2.cap_mcp_field_name")}
          </label>
          <input
            id="cap-mcp-name"
            data-testid="cap-mcp-name-input"
            value={name}
            disabled={isEdit}
            onChange={(e) => setName(e.target.value)}
            placeholder="my-mcp-server"
            className="h-8 w-full rounded-control bg-field px-2.5 font-mono text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-60"
          />
        </div>

        <div className="flex items-center justify-between gap-3">
          <span className="text-label font-medium text-ink-2">{t("settings-v2.cap_mcp_field_transport")}</span>
          <SegmentedTrack
            role="radiogroup"
            label={t("settings-v2.cap_mcp_field_transport")}
            className="sv2-cap-seg"
            thumbClassName="sv2-cap-seg-thumb"
          >
            {TRANSPORTS.map((tr, idx) => {
              const selected = transport === tr;
              return (
                <button
                  key={tr}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  data-selected={selected ? "true" : undefined}
                  data-testid={`cap-mcp-transport-${tr}`}
                  tabIndex={selected ? 0 : -1}
                  onClick={() => setTransport(tr)}
                  onKeyDown={(e) =>
                    onSegmentKey(e, idx, TRANSPORTS.length, (j) => setTransport(TRANSPORTS[j]))
                  }
                  className="sv2-cap-seg-btn"
                >
                  {tr}
                </button>
              );
            })}
          </SegmentedTrack>
        </div>

        {transport === "stdio" ? (
          <>
            <div className="flex flex-col gap-1">
              <label className="text-label font-medium text-ink-2" htmlFor="cap-mcp-cmd">
                {t("settings-v2.cap_mcp_field_command")}
              </label>
              <input
                id="cap-mcp-cmd"
                data-testid="cap-mcp-command-input"
                value={command}
                onChange={(e) => setCommand(e.target.value)}
                placeholder={
                  isEdit && server?.command
                    ? t("settings-v2.cap_mcp_keep_current", { current: server.command })
                    : "npx"
                }
                className="h-8 w-full rounded-control bg-field px-2.5 font-mono text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent"
              />
            </div>

            <div className="flex flex-col gap-1">
              <label className="text-label font-medium text-ink-2" htmlFor="cap-mcp-args">
                {t("settings-v2.cap_mcp_field_args")}
              </label>
              <textarea
                id="cap-mcp-args"
                data-testid="cap-mcp-args-input"
                rows={2}
                value={argsText}
                onChange={(e) => setArgsText(e.target.value)}
                placeholder={isEdit ? t("settings-v2.cap_mcp_args_keep_placeholder") : t("settings-v2.cap_mcp_args_placeholder")}
                className="w-full rounded-control bg-field px-2.5 py-1.5 font-mono text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent"
              />
            </div>

            <div className="flex flex-col gap-2">
              <div className="flex items-center justify-between gap-2">
                <span className="text-label font-medium text-ink-2">{t("settings-v2.cap_mcp_field_env")}</span>
                <Button
                  tone="quiet"
                  size="sm"
                  icon="plus"
                  testId="cap-mcp-env-add"
                  onClick={() => setNewEnvRows((rows) => [...rows, { key: "", value: "" }])}
                >
                  {t("settings-v2.cap_mcp_env_add")}
                </Button>
              </div>
              <p className="text-submeta text-ink-3">{t("settings-v2.cap_mcp_env_hint")}</p>

              {isEdit && server && server.env_keys.length > 0 && (
                <div className="flex flex-col gap-1.5">
                  {server.env_keys.map((key) => {
                    const markedDelete = removedEnvKeys.includes(key);
                    return (
                      <div key={key} className="flex items-center gap-2" data-mcp-existing-env={key}>
                        <span
                          className={`min-w-28 shrink-0 font-mono text-submeta ${markedDelete ? "line-through text-ink-3" : "text-ink"}`}
                        >
                          {key}
                        </span>
                        <input
                          {...SECRET_INPUT}
                          type="password"
                          autoComplete="off"
                          disabled={markedDelete}
                          value={existingEnvValues[key] ?? ""}
                          onChange={(e) =>
                            setExistingEnvValues((prev) => ({ ...prev, [key]: e.target.value }))
                          }
                          placeholder={
                            markedDelete
                              ? t("settings-v2.cap_mcp_env_will_delete")
                              : t("settings-v2.cap_mcp_env_leave_blank")
                          }
                          aria-label={key}
                          className="h-8 min-w-0 flex-1 rounded-control bg-field px-2.5 font-mono text-submeta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent disabled:opacity-50"
                        />
                        <Button
                          tone="quiet"
                          size="sm"
                          icon={markedDelete ? "undo" : "trash"}
                          testId={`cap-mcp-env-remove-${key}`}
                          onClick={() => toggleRemoveExistingKey(key)}
                        >
                          {markedDelete ? t("settings-v2.cap_mcp_env_keep") : t("settings-v2.cap_mcp_delete")}
                        </Button>
                      </div>
                    );
                  })}
                </div>
              )}

              {newEnvRows.map((row, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <input
                    value={row.key}
                    onChange={(e) =>
                      setNewEnvRows((prev) =>
                        prev.map((item, i) => (i === idx ? { ...item, key: e.target.value } : item)),
                      )
                    }
                    placeholder="API_TOKEN"
                    aria-label={t("settings-v2.cap_mcp_env_key_aria")}
                    className="h-8 w-36 shrink-0 rounded-control bg-field px-2.5 font-mono text-submeta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent"
                  />
                  <input
                    {...SECRET_INPUT}
                    type="password"
                    autoComplete="off"
                    value={row.value}
                    onChange={(e) =>
                      setNewEnvRows((prev) =>
                        prev.map((item, i) => (i === idx ? { ...item, value: e.target.value } : item)),
                      )
                    }
                    placeholder={t("settings-v2.cap_mcp_env_value_placeholder")}
                    aria-label={t("settings-v2.cap_mcp_env_value_aria")}
                    className="h-8 min-w-0 flex-1 rounded-control bg-field px-2.5 font-mono text-submeta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent"
                  />
                  <Button
                    tone="quiet"
                    size="sm"
                    icon="x"
                    aria-label={t("settings-v2.cap_mcp_delete")}
                    onClick={() => setNewEnvRows((prev) => prev.filter((_, i) => i !== idx))}
                  >
                    {t("settings-v2.cap_mcp_delete")}
                  </Button>
                </div>
              ))}
            </div>
          </>
        ) : (
          <div className="flex flex-col gap-1">
            <label className="text-label font-medium text-ink-2" htmlFor="cap-mcp-url">
              {t("settings-v2.cap_mcp_field_url")}
            </label>
            <input
              id="cap-mcp-url"
              data-testid="cap-mcp-url-input"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder={
                isEdit && server?.url_host
                  ? t("settings-v2.cap_mcp_keep_current", { current: server.url_host })
                  : "https://mcp.example.com/sse"
              }
              className="h-8 w-full rounded-control bg-field px-2.5 font-mono text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-none focus:inset-ring-1 focus:inset-ring-accent"
            />
            <p className="text-submeta text-ink-3">{t("settings-v2.cap_mcp_http_hint")}</p>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-line pt-2.5">
          <div className="flex items-center gap-2">
            <Switch
              on={enabled}
              onChange={setEnabled}
              label={t("settings-v2.cap_mcp_field_enabled")}
            />
            <span className="text-label text-ink-2">{t("settings-v2.cap_mcp_field_enabled")}</span>
          </div>
          <PinModeControl
            itemName={name || "new-mcp"}
            value={pinMode}
            defaultState="folded"
            sensitiveLocked={false}
            onChange={setPinMode}
          />
        </div>
      </div>
    </Dialog>
  );
}
