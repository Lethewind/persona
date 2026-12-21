// Settings › Labs (#9877, docs/web/web.md "Labs") admits a temporary trial or a stable/new implementation choice.
// Start with the stable default, and keep a lossless rollback for at least one stable release after the default flips.
// Link a tracking issue with a plan to graduate or remove the trial.
// Put permanent module switches in General and other lasting preferences in their owning category. Keep irreversible
// changes, internal debug controls and placeholder demos out of Labs. ConfigurationForm draws each trial's source.
import { Fragment, lazy, Suspense, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type ComponentProps, type ReactNode } from "react";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import { navigate } from "../../lib/router";
import type { ConfigurationDocument, ConfigurationGroup, ConfigurationSource } from "../../lib/configuration/contract";
import { ConfigurationController, type FormState } from "../../lib/configuration/controller";
import type { ConfigurationGuidance } from "../../lib/configuration/guidance";
import { TERMINAL_LABS_ID, TERMINAL_LOCAL_OUTPUT_LABS_ID, unseenLabs, visibleLabs, type LabId } from "../../lib/labs-catalog";
import { labsProfileMatches, useLabsInputs } from "../../lib/labs-seen";
import { markLabsSeen } from "../../lib/labs-seen-write";
import { agentsHighlightsLabsSource } from "../../lib/labs-agents-highlights";
import { kbTopicTreeLabsSource } from "../../lib/labs-kb-topic-tree";
import { collaborationRolesSettingsHref, collaborationWorkspaceLabsSource } from "../../lib/labs-collaboration-workspace";
import { coveredByTaskLabsSource } from "../../lib/labs-covered-by-task";
import { sidebarKeepPlaceLabsSource } from "../../lib/labs-sidebar-keep-place";
import { codeProjectsLabsSource } from "../../lib/labs-code-projects";
import { sidebarDerivedNavLabsSource } from "../../lib/labs-sidebar-derived-nav";
import { DerivedClickPopoverOption } from "./DerivedClickPopoverOption";
import { verifyDrawerLabsSource } from "../../lib/labs-verify-drawer";
import { uiLabSource } from "../../lib/ui-lab-source";
import { todoDetailLayoutLabsSource } from "../../lib/labs-todo-detail-layout";
import { reviewReportLabsSource } from "../../lib/labs-review-report";
import { sessionInsightsLabsSource } from "../../lib/labs-session-insights";
import { graphNarrowLabsSource } from "../../lib/labs-graph-narrow";
import { readableWorkRowsLabsSource } from "../../lib/labs-readable-work-rows";
import { timelineHighlightsLabsSource } from "../../lib/labs-timeline-highlights";
import { mainContextMenuLabsSource } from "../../lib/labs-main-context-menu";
import { normalizeVisualAnswersDensity, visualAnswersLabsSource } from "../../lib/labs-visual-answers";
import { healthMainChatLabsSource } from "../../lib/labs-health-main-chat";
import { healthStrengthAtlasLabsSource } from "../../lib/labs-health-strength-atlas";
import { useChosenManager, useKnownDefault, useShownManager, sameManager } from "../../lib/manager-choice";
import { resolveFeaturePlacement, settledAdvancedFeatureIds } from "../../lib/settings/feature-targets";
import { MODEL_ROLES_FEATURE } from "../../lib/model-profiles";
import { useStore } from "../../lib/store";
import { workspaceLabsSource } from "../../lib/labs-workspace";
import { selectionAutofocusLabsSource } from "../../lib/labs-selection-autofocus";
import { selectionMenuLabsSource } from "../../lib/labs-selection-menu";
import { meetingAutoJoinLabsSource } from "./labs-meeting-auto-join";
import { onlineMeetingsLabsSource } from "./labs-online-meetings";
import { TERMINAL_LABS_FIELD, TERMINAL_LOCAL_OUTPUT_FIELD, terminalLabsSource, terminalLocalOutputLabsSource } from "../../lib/labs-terminal";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { Button, cx, Dialog, Loading } from "../../ui/atoms";
import { ConfigurationForm, ConfigurationFormView, FieldMarksContext } from "./configuration/ConfigurationForm";
import { FeatureChannelChoice, useFeatureMarks } from "./FeatureChannel";
import { CollaborationWorkspacePreview, type CollaborationWorkspacePreviewField } from "./CollaborationWorkspacePreviews";
import { VisualCardStylePreview, VisualDensityPreview } from "./VisualAnswerPreviews";
import { HEALTH_DASHBOARD_ID, healthDashboardLabsSource } from "../../lib/labs-health-dashboard";
import { HealthDashboardPreview } from "./HealthDashboardPreview";
import { HealthWorkspaceLab } from "./HealthWorkspaceLab";
import { GraphNarrowPreview } from "./GraphNarrowPreview";
import { categoryLabel, V2_CATEGORIES, type V2CategoryId } from "../settings-v2/registry";
import { Group, Pill } from "./SettingsParts";
import { useTocItem } from "./SettingsToc";

export interface LabsModule {
  source: ConfigurationSource;
  guidance?: ConfigurationGuidance;
}

const terminal = terminalLabsSource();
const terminalLocalOutput = terminalLocalOutputLabsSource();
const kbTopicTree = kbTopicTreeLabsSource();
const sideWorkspace = workspaceLabsSource();
const sessionInsights = sessionInsightsLabsSource();
const graphNarrow = graphNarrowLabsSource();
const selectionMenu = selectionMenuLabsSource();
const selectionAutofocus = selectionAutofocusLabsSource();
const meetingAutoJoin = meetingAutoJoinLabsSource();
const onlineMeetings = onlineMeetingsLabsSource();
function labTocTitle(doc: ConfigurationDocument, group: ConfigurationGroup): string | undefined {
  if (group.title && group.title !== t("settings-labs.trial")) return group.title;
  if (group.fields.length === 1 && group.fields[0].title) return group.fields[0].title;
  return group.title || doc.title || undefined;
}

function VisualAnswersLab({ manager, labCard }: { manager: string; labCard: boolean }) {
  const [ctl, setCtl] = useState<ConfigurationController | null>(null);
  useEffect(() => {
    const controller = new ConfigurationController(visualAnswersLabsSource(manager));
    setCtl(controller);
    controller.start();
    return () => controller.dispose();
  }, [manager]);

  if (!ctl) return <Group><div className="px-4 py-3"><Loading /></div></Group>;

  return (
    <ConfigurationFormView
      ctl={ctl}
      labCard={labCard}
      tocTitle={labTocTitle}
      fieldExtra={(field, _ctl, state) => {
        const value = state.fields[field.id]?.pending ?? state.doc?.values[field.id];
        if (field.id === "visual_answers_density") {
          const density = normalizeVisualAnswersDensity(value);
          return <VisualDensityPreview key={density} density={density} />;
        }
        if (field.id === "intelligent_ui_v1") return <VisualCardStylePreview frameless={value === true} />;
      }}
    />
  );
}

/** The graph-card lab with its live Before / After miniature (docs/design/PRINCIPLES.md, "Visual and layout switches"),
 *  following the pending choice before it is saved. */
function GraphNarrowLab({ labCard }: { labCard: boolean }) {
  const [ctl, setCtl] = useState<ConfigurationController | null>(null);
  useEffect(() => {
    const controller = new ConfigurationController(graphNarrow);
    setCtl(controller);
    controller.start();
    return () => controller.dispose();
  }, []);
  if (!ctl) return <Group><div className="px-4 py-3"><Loading /></div></Group>;
  return (
    <ConfigurationFormView
      ctl={ctl}
      labCard={labCard}
      tocTitle={labTocTitle}
      fieldExtra={(field, _ctl, state) => {
        if (field.id !== "graph_narrow") return undefined;
        return <GraphNarrowPreview on={(state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true} />;
      }}
    />
  );
}

function FocusedDirectionsLab({ manager, fresh, labCard }: { manager: string; fresh: boolean; labCard: boolean }) {
  const [controller, setController] = useState<ConfigurationController | null>(null);
  useEffect(() => {
    const ctl = new ConfigurationController(uiLabSource(manager, "focused_directions"));
    setController(ctl);
    ctl.start();
    return () => ctl.dispose();
  }, [manager]);
  if (!controller) return <Loading />;
  return (
    <ConfigurationFormView
      ctl={controller}
      labCard={labCard}
      tocTitle={labTocTitle}
      fieldBadge={fresh ? { id: "focused_directions", content: <Pill tone="accent">{t("settings-labs.new_badge")}</Pill> } : undefined}
      fieldExtra={(field, _, state) => {
        const on = (state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true;
        const active = t("settings-labs.focused_directions_sample");
        const loose = t("settings-labs.focused_directions_uncategorized");
        const past = t("settings-labs.focused_directions_past");
        return (
          <div className="mt-2 grid grid-cols-2 gap-2 text-submeta text-ink-2" data-settings-preview={field.id}>
            {[false, true].map((after) => (
              <div key={String(after)} aria-current={on === after} className="min-w-0 rounded-control bg-inset p-2 aria-current:ring-1 aria-current:ring-accent">
                <div className="mb-1 font-medium text-ink">{t(after ? "settings-labs.graph_preview_after" : "settings-labs.graph_preview_before")}</div>
                {(after ? [active, loose, past] : [loose, past, active]).map((name) => (
                  <div className="flex items-center gap-1" key={name}>
                    <Icon name={after && name !== active ? "chevronRight" : "chevron"} size={10} />
                    <span className="truncate">{name}</span>
                  </div>
                ))}
                <div className="mt-1 flex items-center gap-1 overflow-hidden whitespace-nowrap border-t border-line pt-1">
                  {t("settings-labs.focused_directions_overview")}
                  {after ? <span className="ml-auto truncate">{t("settings-labs.focused_directions_more")}</span>
                    : (["checklist", "warning", "merge", "sliders"] as const).map((name) => <Icon name={name} key={name} size={11} />)}
                </div>
              </div>
            ))}
          </div>
        );
      }}
    />
  );
}

function TaskTabsPreview({ on }: { on: boolean }) {
  const notes = t("tasks-core.section_notes");
  const progress = t("tasks-core.tab_progress");
  const criteria = t("tasks-core.brief_criteria");
  return (
    <div className="mt-2 grid grid-cols-2 gap-2 text-submeta text-ink-2" data-settings-preview="task-detail-tabs" data-preview-value={on ? "on" : "off"}>
      {[false, true].map((tabs) => (
        <div key={String(tabs)} aria-current={tabs === on || undefined}
          className={`flex min-w-0 flex-col gap-1.5 rounded-control bg-surface p-2 ${tabs === on ? "ring-1 ring-accent" : "border border-line"}`}>
          <strong>{t(tabs ? "settings-labs.graph_preview_after" : "settings-labs.graph_preview_before")}</strong>
          {tabs ? (
            <>
              <span className="rounded-chip border border-line bg-inset p-1">{notes}</span>
              <span className="flex flex-wrap gap-x-2 text-ink-3"><span className="border-b border-ink text-ink">{t("tasks-core.tab_overview")}</span>{progress}</span>
              <span>{criteria}</span>
            </>
          ) : <><span>{progress}</span><span>{criteria}</span><span>{notes}</span></>}
        </div>
      ))}
    </div>
  );
}

const DERIVED_NAV_PREVIEW_SURFACE = "mt-2 rounded-control border border-line bg-inset p-2.5 text-submeta leading-snug text-ink-2";
const DERIVED_NAV_PREVIEW_SIDES = { gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 13.5rem), 1fr))" };

/** Live Before / After miniature for "Separate chats and work in the sidebar" (#34228). */
function SidebarDerivedNavPreview({ on }: { on: boolean }) {
  return (
    <div className={DERIVED_NAV_PREVIEW_SURFACE} data-settings-preview="sidebar-derived-nav" data-preview-value={on ? "on" : "off"}>
      <p className="mb-1.5 font-medium">{t("settings-labs.preview")}</p>
      <p className="sr-only">
        {t(on ? "settings-labs.sidebar_derived_nav_preview_on" : "settings-labs.sidebar_derived_nav_preview_off")}
      </p>
      <div className="grid gap-2" style={DERIVED_NAV_PREVIEW_SIDES}>
        {[false, true].map((after) => {
          const current = after === on;
          return (
            <div
              key={String(after)}
              data-preview-side={current ? "current" : undefined}
              data-preview-option={after ? "after" : "before"}
              aria-current={current ? "true" : undefined}
              className={cx(
                "flex min-w-0 flex-col gap-1.5 rounded-control bg-surface p-2",
                current ? "ring-1 ring-accent" : "border border-line",
              )}
            >
              <span className={cx("text-submeta font-medium", current ? "text-accent-ink" : "text-ink-3")}>
                {t(after ? "settings-labs.graph_preview_after" : "settings-labs.graph_preview_before")}
              </span>
              {after ? (
                <div aria-hidden className="flex min-w-0 flex-col gap-1 rounded-control border border-line bg-inset p-1.5">
                  <div className="flex min-w-0 items-center justify-between gap-1 rounded-chip border border-line bg-surface px-1.5 py-0.5">
                    <span className="flex min-w-0 items-center gap-1.5">
                      <StatusMark state="working" size="sm" label={false} />
                      <span className="min-w-0 truncate font-medium text-ink">{t("sidebar.main_chat")}</span>
                    </span>
                    <span className="shrink-0 rounded-chip bg-accent-tint/50 px-1 font-medium tabular-nums text-accent-ink">3</span>
                  </div>
                  <div className="grid grid-cols-3 gap-0.5 rounded-chip border border-line bg-surface p-0.5 text-center">
                    <span className="truncate px-1 py-0.5 text-ink-3">{t("sidebar.camp_chats")}</span>
                    <span className="truncate rounded-chip bg-accent-tint/50 px-1 py-0.5 font-medium text-accent-ink">{t("sidebar.camp_dispatched")}</span>
                    <span className="truncate px-1 py-0.5 text-ink-3">{t("sidebar.camp_local")}</span>
                  </div>
                  <div className="flex items-center gap-2 border-b border-line px-1 pb-0.5 text-ink-3">
                    <span className="border-b border-accent font-medium text-ink">{t("sidebar.task_tab_active")}</span>
                    <span>{t("sidebar.task_tab_done")}</span>
                  </div>
                  <div className="flex min-w-0 items-center justify-between gap-1 rounded-chip bg-surface px-1.5 py-0.5">
                    <span className="flex min-w-0 items-center gap-1.5">
                      <StatusMark state="working" size="sm" label={false} />
                      <span className="min-w-0 truncate font-medium text-ink">{t("settings-labs.sidebar_derived_nav_preview_task")}</span>
                    </span>
                    <span className="flex shrink-0 items-center gap-0.5 rounded-chip border border-line px-1 text-ink-2">
                      <span>{t("settings-labs.sidebar_derived_nav_preview_derived")}</span>
                      <Icon name="chevronRight" size={9} />
                    </span>
                  </div>
                  <div className="ml-2 flex min-w-0 flex-col gap-0.5 rounded-chip border border-accent/30 bg-surface px-1.5 py-1">
                    <span className="flex min-w-0 items-center gap-1 font-medium text-accent-ink">
                      <Icon name="arrowLeft" size={9} className="shrink-0" />
                      <span className="min-w-0 truncate">{t("settings-labs.sidebar_derived_nav_preview_origin")}</span>
                    </span>
                    <span className="flex min-w-0 items-center gap-1.5 text-ink-2">
                      <StatusMark state="working" size="sm" label={false} />
                      <span className="min-w-0 truncate">{t("settings-labs.sidebar_derived_nav_preview_agent")}</span>
                    </span>
                  </div>
                </div>
              ) : (
                <div aria-hidden className="flex min-w-0 flex-col gap-1 rounded-control border border-line bg-inset p-1.5">
                  <span className="truncate font-medium text-ink-3">{t("sidebar.persona_chats")}</span>
                  <div className="flex min-w-0 items-center gap-1.5 rounded-chip bg-surface px-1.5 py-0.5 text-ink">
                    <StatusMark state="working" size="sm" label={false} />
                    <span className="min-w-0 truncate font-medium">{t("sidebar.main_chat")}</span>
                  </div>
                  <div className="flex min-w-0 items-center gap-1.5 px-1.5 py-0.5 text-ink-2">
                    <span className="size-1.5 shrink-0 rounded-full bg-ink-3/50" />
                    <span className="min-w-0 truncate">{t("settings-labs.sidebar_derived_nav_preview_chat")}</span>
                  </div>
                  <div className="mt-0.5 border-t border-line pt-1">
                    <span className="block truncate font-medium text-ink-3">{t("agentspage.title")}</span>
                    <div className="mt-0.5 flex min-w-0 items-center gap-1.5 px-1.5 py-0.5 text-ink-2">
                      <StatusMark state="working" size="sm" label={false} />
                      <span className="min-w-0 truncate">{t("settings-labs.sidebar_derived_nav_preview_task")}</span>
                    </div>
                    <div className="flex min-w-0 items-center gap-1.5 px-1.5 py-0.5 text-ink-2">
                      <StatusMark state="idle" size="sm" label={false} />
                      <span className="min-w-0 truncate">{t("settings-labs.sidebar_derived_nav_preview_agent")}</span>
                    </div>
                  </div>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}

const RoleIconOverridesPanel = lazy(() => import("./RoleIconOverridesPanel"));

const WORKSPACE_FIELDS = ["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"] as const;
type WorkspaceField = (typeof WORKSPACE_FIELDS)[number];

const NO_FORM_STATE: FormState = {
  phase: "loading", doc: null, writable: false, readError: null, busy: null, confirmation: null,
  refreshing: false, blocked: null, formError: null, fields: {},
};
const subscribeNothing = () => () => {};
const snapshotNothing = () => NO_FORM_STATE;

/** The one trial card for the concurrent orchestration plane: each switch keeps its own key, default and compare-and-swap
 *  write, while a summary and two quiet shortcuts make the group easy to see and to switch together. */
function CollaborationWorkspaceLab({ manager, fresh, labCard }: { manager: string; fresh: boolean; labCard: boolean }) {
  const [ctl, setCtl] = useState<ConfigurationController | null>(null);
  // A shortcut shows its target at once, before the one write answers; a failed write falls back to the document.
  const [optimistic, setOptimistic] = useState<Partial<Record<WorkspaceField, boolean>> | null>(null);
  useEffect(() => {
    const controller = new ConfigurationController(collaborationWorkspaceLabsSource(manager));
    setCtl(controller);
    controller.start();
    return () => controller.dispose();
  }, [manager]);
  const state = useSyncExternalStore(ctl?.subscribe ?? subscribeNothing, ctl?.snapshot ?? snapshotNothing, ctl?.snapshot ?? snapshotNothing);
  useEffect(() => {
    if (!state.busy && optimistic) setOptimistic(null);
  }, [state.busy, optimistic]);
  const doc = state.doc;
  // A pending choice counts at once; a field an older manager omits is not offered and never enters a write.
  const valueOf = (field: WorkspaceField): boolean | undefined => {
    if (optimistic && field in optimistic) return optimistic[field];
    if (!doc) return undefined;
    const known = doc.groups.flatMap((group) => group.fields).find((f) => f.id === field && f.kind === "toggle");
    if (!known) return undefined;
    return (state.fields[field]?.pending ?? doc.values[field]) === true;
  };
  const fields = doc?.groups.flatMap((group) => group.fields) ?? [];
  const supportedFields = WORKSPACE_FIELDS.filter((field) =>
    fields.some((f) => f.id === field && f.kind === "toggle" && !f.read_only && !f.disabled_reason));
  const on = supportedFields.filter((field) => valueOf(field) === true).length;
  const turn = (value: boolean) => WORKSPACE_FIELDS.filter((field) => !!ctl?.canWrite(field) && valueOf(field) !== value);
  const setAll = (value: boolean) => {
    if (!ctl) return;
    const changes: Record<string, boolean> = {};
    for (const field of turn(value)) changes[field] = value;
    if (!Object.keys(changes).length) return;
    setOptimistic(changes);
    ctl.chooseMany(changes);
  };
  const canEnable = turn(true);
  const canDisable = turn(false);
  const rolesOn = supportedFields.includes("collaboration_roles") && valueOf("collaboration_roles") === true;
  // The editor only draws when the hub offers model roles for the selected assistant (ModelConfiguration's gate).
  const rolesReachable = useStore(({ features, assistant }) =>
    features.includes(MODEL_ROLES_FEATURE)
    && assistant?.collaboration_roles === true
    && sameManager(assistant.manager, manager));
  const status = on === 0
    ? t("settings-labs.collaboration_workspace_status_off")
    : t("settings-labs.collaboration_workspace_status", { count: on, total: supportedFields.length });
  if (!ctl) return <Group><div className="px-4 py-3"><Loading /></div></Group>;
  return (
    <ConfigurationFormView
      ctl={ctl}
      labCard={labCard}
      tocTitle={labTocTitle}
      fieldBadge={fresh ? { id: "collaboration_roles", content: <Pill tone="accent">{t("settings-labs.new_badge")}</Pill> } : undefined}
      fieldExtra={(field) => WORKSPACE_FIELDS.includes(field.id as WorkspaceField)
        ? <CollaborationWorkspacePreview field={field.id as CollaborationWorkspacePreviewField} on={valueOf(field.id as WorkspaceField) === true} />
        : undefined}
      beforeFields={(
        <div data-collaboration-workspace-summary className="px-4 py-2.5">
          <p className="text-submeta leading-snug text-ink-3">{t("settings-labs.collaboration_workspace_intro")}</p>
          <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">
            <span data-collaboration-workspace-status className="text-submeta font-medium tabular-nums text-ink-2">{status}</span>
            <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" disabled={!canEnable.length} data-collaboration-workspace-enable onClick={() => setAll(true)}>
              {t("settings-labs.collaboration_workspace_enable_all")}
            </Button>
            <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" disabled={!canDisable.length} data-collaboration-workspace-disable onClick={() => setAll(false)}>
              {t("settings-labs.collaboration_workspace_disable_all")}
            </Button>
          </div>
        </div>
      )}
      afterFields={rolesOn && rolesReachable ? <CollaborationRolesLink manager={manager} /> : null}
    />
  );
}

/** The standard way into the role catalog, which lives on Models & engines › By use. */
function CollaborationRolesLink({ manager }: { manager: string }) {
  const target = collaborationRolesSettingsHref(manager);
  return (
    <a
      data-collaboration-roles-link
      href={BASE + target}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
        e.preventDefault();
        navigate(target);
      }}
      className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
    >
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta text-ink">{t("settings-labs.collaboration_workspace_manage_roles")}</span>
        <span className="mt-0.5 block text-submeta leading-snug text-ink-3">{t("settings-labs.collaboration_workspace_manage_roles_hint")}</span>
      </span>
      <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
    </a>
  );
}

function LabCategory({ category, title, children }: { category: V2CategoryId; title: string; children: ReactNode }) {
  const anchor = `labs-category-${category}`;
  const section = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const { mode } = useTocItem(anchor, section, heading, true, title);
  return (
    <section ref={section} id={anchor} aria-labelledby={`${anchor}-heading`}
      className={cx("mb-8", mode === "pills" ? "scroll-mt-14" : "scroll-mt-6")}>
      <h2 ref={heading} id={`${anchor}-heading`} className="mb-2 px-1 text-label font-semibold text-ink">{title}</h2>
      {children}
    </section>
  );
}

function LabCards({ manager, newIds = [], labCard }: { manager: string; newIds?: readonly LabId[]; labCard: boolean }) {
  const healthManager = useKnownDefault();
  const decisions = useStore(({ assistant }) =>
    assistant && (!manager || sameManager(assistant.manager, manager)) ? assistant.features : undefined);
  const agentsHighlightsPlacement = resolveFeaturePlacement("agents_highlights", decisions);
  const sidebarKeepPlacePlacement = resolveFeaturePlacement("sidebar_keep_place", decisions);
  const badge = (id: LabId, field: string = id) => newIds.includes(id)
    ? { id: field, content: <Pill tone="accent">{t("settings-labs.new_badge")}</Pill> }
    : undefined;
  const form = (source: ConfigurationSource, props?: Pick<ComponentProps<typeof ConfigurationForm>, "fieldBadge" | "fieldExtra">) => (
    <ConfigurationForm key={source.key} source={source} labCard={labCard} tocTitle={labTocTitle} {...props} />
  );
  const anchored = (group: string, child: ReactNode) => (
    <div data-settings-group={group} className={labCard ? undefined : "mb-6"}>{child}</div>
  );
  const targeted = (target: string | undefined, child: ReactNode) => (
    <div data-settings-target={target}>{child}</div>
  );

  // The order here also preserves the existing full Labs dialog.
  const cards = {
    timeline_highlights: manager && form(timelineHighlightsLabsSource(manager), { fieldBadge: badge("timeline_highlights") }),
    agents_highlights: manager && agentsHighlightsPlacement.placement === "labs"
      ? targeted(agentsHighlightsPlacement.target?.target, form(agentsHighlightsLabsSource(manager), { fieldBadge: badge("agents_highlights") }))
      : null,
    collaboration_workspace: manager && anchored("collaboration-workspace-lab",
      <CollaborationWorkspaceLab key={manager} manager={manager} fresh={newIds.includes("collaboration_workspace")} labCard={labCard} />),
    covered_by_task: manager && anchored("covered-by-task-lab", form(coveredByTaskLabsSource(manager))),
    focused_directions: manager && <FocusedDirectionsLab key={manager} manager={manager} fresh={newIds.includes("focused_directions")} labCard={labCard} />,
    task_detail_tabs: manager && anchored("task-detail-tabs-lab", form(uiLabSource(manager, "task_detail_tabs"), {
      fieldBadge: badge("task_detail_tabs"),
      fieldExtra: (field, _ctl, state) => <TaskTabsPreview on={(state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true} />,
    })),
    rpg_role_icons: manager && anchored("rpg-role-icons-lab", form(uiLabSource(manager, "rpg_role_icons"), {
      fieldBadge: badge("rpg_role_icons"),
      fieldExtra: (field, _ctl, state) => state.doc?.values[field.id] === true
        ? <Suspense fallback={null}><RoleIconOverridesPanel /></Suspense> : null,
    })),
    visual_answers: manager && <VisualAnswersLab key={manager} manager={manager} labCard={labCard} />,
    main_context_menu: manager && anchored("main-context-menu-lab", form(mainContextMenuLabsSource(manager), { fieldBadge: badge("main_context_menu") })),
    meeting_auto_join: anchored("meeting-auto-join-lab", form(meetingAutoJoin)),
    online_meetings: anchored("online-meetings-lab", form(onlineMeetings)),
    readable_work_rows: manager && anchored("readable-work-rows-lab", form(readableWorkRowsLabsSource(manager))),
    health_strength_atlas: healthManager && form(healthStrengthAtlasLabsSource(healthManager)),
    todo_detail_layout: anchored("todo-detail-layout-lab", form(todoDetailLayoutLabsSource(manager), { fieldBadge: badge("todo_detail_layout", "layout") })),
    health_main_chat: healthManager && anchored("health-main-chat-lab",
      form(healthMainChatLabsSource(healthManager))),
    health_workspace: anchored("health-workspace-lab", <HealthWorkspaceLab labCard={labCard} />),
    health_dashboard: (
      <div data-settings-group="health-dashboard-lab" className={labCard ? "ml-2 border-l border-line pl-2" : "mb-6 ml-3"}>
        {form(healthDashboardLabsSource, {
          fieldExtra: (field, _ctl, state) => field.id === HEALTH_DASHBOARD_ID && (
            <HealthDashboardPreview on={(state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true} />
          ),
        })}
      </div>
    ),
    terminal: form(terminal, { fieldBadge: badge(TERMINAL_LABS_ID, TERMINAL_LABS_FIELD) }),
    terminal_local_output: form(terminalLocalOutput, { fieldBadge: badge(TERMINAL_LOCAL_OUTPUT_LABS_ID, TERMINAL_LOCAL_OUTPUT_FIELD) }),
    sidebar_keep_place: sidebarKeepPlacePlacement.placement === "labs"
      ? targeted(sidebarKeepPlacePlacement.target?.target, form(sidebarKeepPlaceLabsSource(manager), { fieldBadge: badge("sidebar_keep_place", "keep_place") }))
      : null,
    kb_topic_tree: form(kbTopicTree),
    code_projects: form(codeProjectsLabsSource(manager), { fieldBadge: badge("code_projects", "enabled") }),
    sidebar_derived_nav: form(sidebarDerivedNavLabsSource(manager), {
      fieldExtra: (field, _ctl, state) => field.id === "derived_nav" ? (
        <>
          <SidebarDerivedNavPreview on={(state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true} />
          {(state.fields[field.id]?.pending ?? state.doc?.values[field.id]) === true
            ? <DerivedClickPopoverOption manager={manager} />
            : null}
        </>
      ) : undefined,
    }),
    verify_drawer: anchored("verify-drawer-lab", form(verifyDrawerLabsSource(manager), { fieldBadge: badge("verify_drawer", "enabled") })),
    side_workspace: anchored("side-workspace-lab", form(sideWorkspace)),
    review_report: anchored("review-report-lab", form(reviewReportLabsSource(manager), { fieldBadge: badge("review_report") })),
    session_insights: anchored("session-insights-lab", form(sessionInsights)),
    graph_narrow: anchored("graph-narrow-lab", <GraphNarrowLab labCard={labCard} />),
    selection_menu: anchored("selection-menu-lab", form(selectionMenu)),
    selection_autofocus: anchored("selection-autofocus-lab", form(selectionAutofocus)),
  };

  if (!labCard) {
    return (
      <>
        {!manager && <Loading />}
        {Object.entries(cards).map(([id, card]) => card && <div key={id} className="mb-6">{card}</div>)}
      </>
    );
  }

  const categoryCards: Partial<Record<V2CategoryId, readonly (keyof typeof cards)[]>> = {
    appearance: ["rpg_role_icons", "visual_answers", "readable_work_rows", "graph_narrow"],
    "interface-layout": ["focused_directions", "sidebar_keep_place", "code_projects", "sidebar_derived_nav", "side_workspace", "todo_detail_layout", "task_detail_tabs", "verify_drawer"],
    assistant: ["timeline_highlights", "main_context_menu", "session_insights", "selection_menu", "selection_autofocus"],
    knowledge: ["kb_topic_tree"],
    automation: ["collaboration_workspace", "covered_by_task", "review_report"],
    agents: ["agents_highlights", "terminal", "terminal_local_output"],
    integrations: ["meeting_auto_join", "online_meetings", "health_main_chat", "health_workspace", "health_dashboard", "health_strength_atlas"],
  };
  return (
    <>
      {!manager && <Loading />}
      {V2_CATEGORIES.map((category) => {
        const ids = categoryCards[category.id]?.filter((id) => Boolean(cards[id]));
        return ids?.length ? (
          <LabCategory key={category.id} category={category.id} title={categoryLabel(category)}>
            {ids.map((id) => <Fragment key={id}>{cards[id]}</Fragment>)}
          </LabCategory>
        ) : null;
      })}
    </>
  );
}

const NO_LABS: readonly LabId[] = [];

function LabsVisit({ manager }: { manager: string }) {
  const shown = useShownManager();
  const confirmed = useStore(({ assistant, labsSeen }) => labsProfileMatches(assistant, shown) ? labsSeen : undefined);
  const { fallback, waiting, terminal } = useLabsInputs(shown, confirmed === null);
  const visible = useStore(({ assistant }) => labsProfileMatches(assistant, shown) ? visibleLabs(assistant) : NO_LABS);
  const unseen = useStore(({ assistant, labsSeen }) => labsSeen !== undefined && labsProfileMatches(assistant, shown)
    ? unseenLabs(assistant, terminal, labsSeen ?? fallback, waiting) : NO_LABS);
  // Settled trials leave Labs for an advanced destination: drop them from both the new badges and the
  // seen-remnant write so they neither light the dot nor linger in visit tracking (#35626 review).
  const settled = useStore(({ assistant }) =>
    labsProfileMatches(assistant, shown) ? [...settledAdvancedFeatureIds(assistant.features)] : NO_LABS);
  const settledSet = new Set<string>(settled);
  const visibleInLabs = visible.filter((id) => !settledSet.has(id));
  const unseenInLabs = unseen.filter((id) => !settledSet.has(id));
  const seen = confirmed ?? fallback;
  const [entry, setEntry] = useState<{ unseen: readonly LabId[]; remaining: LabId[]; synced: boolean } | null>(null);
  if (entry === null && manager && confirmed !== undefined) {
    setEntry({ unseen: unseenInLabs, remaining: visibleInLabs.filter((id) => !seen.includes(id) && !waiting.includes(id)), synced: Array.isArray(confirmed) });
  }
  useLayoutEffect(() => {
    if (entry) void markLabsSeen(manager, entry.remaining, entry.synced);
  }, [entry, manager]);
  // What was new when the visit began stays marked until the visit ends.
  return <LabCards manager={manager} newIds={entry?.unseen} labCard />;
}

export function LabsSettings({ modules, trackVisit = true, inDialog = false }: { modules?: readonly LabsModule[]; trackVisit?: boolean; inDialog?: boolean } = {}) {
  const chosen = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = chosen ?? knownDefault;
  // The feature channel heads the page and marks each registered lab (docs/architecture/feature-channels.md).
  const marks = useFeatureMarks(manager);
  return (
    <FieldMarksContext value={marks}>
      {!modules && <FeatureChannelChoice manager={manager} />}
      {modules ? modules.map(({ source, guidance }) => (
        <div key={source.key} className="mb-6">
          <ConfigurationForm source={source} guidance={guidance} tocTitle={labTocTitle} />
        </div>
      )) : trackVisit ? <LabsVisit key={manager} manager={manager} /> : <LabCards manager={manager} labCard={!inDialog} />}
    </FieldMarksContext>
  );
}

/** Labs over the current page (a sheet on a phone), opened from a feature's own menu (Terminal settings › Renderer): the
 *  same page as Settings › Labs, without leaving, so nothing open behind it (a chat's draft) is unmounted. */
export function LabsDialog({ open, onClose, modules }: { open: boolean; onClose: () => void; modules?: readonly LabsModule[] }) {
  return (
    <Dialog open={open} onClose={onClose} title={t("settings-nav.tab_labs")} width={600}>
      <div data-labs-dialog className="-mb-6">
        <LabsSettings modules={modules} trackVisit={false} inDialog />
      </div>
    </Dialog>
  );
}
