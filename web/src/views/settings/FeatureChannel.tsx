// Settings › Labs: the assistant's feature channel (docs/architecture/feature-channels.md, #35374). The manager decides
// which features are on; this page only shows its decision and writes the owner's choices: the channel, after a
// confirmation listing what it turns on and off, a feature back to its default, and a kept feature to its new version.
// Part of the Labs page, so it loads with it, never on the first screen.
import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { api, ApiError } from "../../lib/api";
import { ConfigurationError } from "../../lib/configuration/contract";
import { devModeSince } from "../../lib/dev-probe";
import { MANAGER_HEADER, sameManager } from "../../lib/manager-choice";
import { resolveFeaturePlacement } from "../../lib/settings/feature-targets";
import { getState, onHubEvent, patchAssistant, refreshAssistant, useStore } from "../../lib/store";
import type { AssistantInfo, FeatureChannel, FeatureDecision } from "../../lib/types";
import { Button, Dialog, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Segmented } from "../assistant/parts";
import { categoryLabel, categoryMeta } from "../settings-v2/registry";
import { problemText, type FieldMarks } from "./configuration/ConfigurationForm";
import { Group } from "./SettingsParts";

export const FEATURE_CHANNELS = "feature_channels";

const CHANNELS = ["stable", "beta", "dev"] as const;
const CHANNEL_LABEL = {
  stable: "settings-labs.channel_stable",
  beta: "settings-labs.channel_beta",
  dev: "settings-labs.channel_dev",
} as const;

/** Each lab this page shows that spec/features.yaml registers: its title, and the Labs form and field that switch it
 *  (`<document id>/<field id>`). The channel lists every feature the manager decides, the iPhone's too; the web shows
 *  and counts only these (`clients`). */
export const WEB_FEATURES: Readonly<Record<string, { title: string; field: string }>> = {
  timeline_highlights: { title: "settings-labs.timeline_highlights_title", field: "assistant-timeline-highlights/timeline_highlights" },
  agents_highlights: { title: "settings-labs.agents_highlights_title", field: "assistant-agents-highlights/agents_highlights" },
  collaboration_roles: { title: "settings-labs.collaboration_roles_title", field: "assistant-collaboration-workspace/collaboration_roles" },
  workspace_checkpoint_rewind: { title: "settings-labs.checkpoint_rewind_title", field: "assistant-collaboration-workspace/workspace_checkpoint_rewind" },
  worktree_build_cache: { title: "settings-labs.worktree_build_cache_title", field: "assistant-collaboration-workspace/worktree_build_cache" },
  covered_by_task: { title: "settings-labs.covered_by_task_title", field: "assistant-covered-by-task/covered_by_task" },
  focused_directions: { title: "settings-labs.focused_directions_title", field: "focused_directions/focused_directions" },
  task_detail_tabs: { title: "settings-labs.task_tabs_title", field: "task_detail_tabs/task_detail_tabs" },
  rpg_role_icons: { title: "settings-labs.rpg_role_icons_title", field: "rpg_role_icons/rpg_role_icons" },
  intelligent_ui_v1: { title: "settings-labs.intelligent_ui_v1_title", field: "assistant-visual-answers/intelligent_ui_v1" },
  visual_answers_lane2b: { title: "settings-labs.visual_answers_lane2b_title", field: "assistant-visual-answers/visual_answers_lane2b" },
  main_context_menu: { title: "settings-labs.main_context_menu_title", field: "assistant-main-context-menu/main_context_menu" },
  readable_work_rows: { title: "settings-labs.readable_work_rows_title", field: "assistant-readable-work-rows/readable_work_rows" },
  health_strength_atlas: { title: "settings-labs.health_strength_atlas_title", field: "assistant-health-strength-atlas/health_strength_atlas" },
  todo_detail_layout: { title: "settings-labs.todo_detail_title", field: "todo-detail-layout/layout" },
  health_main_chat: { title: "settings-labs.health_main_chat_title", field: "health-main-chat/health_main_chat" },
  sidebar_keep_place: { title: "settings-labs.sidebar_keep_place_title", field: "sidebar-keep-place/keep_place" },
  code_projects: { title: "settings-labs.code_projects_title", field: "code-projects/enabled" },
  sidebar_derived_nav: { title: "settings-labs.sidebar_derived_nav_title", field: "sidebar-derived-nav/derived_nav" },
  verify_drawer: { title: "settings-labs.verify_drawer_title", field: "verify-drawer/enabled" },
  review_report: { title: "settings-labs.review_report_title", field: "review-report/review_report" },
  graph_narrow: { title: "settings-labs.graph_narrow_title", field: "graph-narrow/graph_narrow" },
  kb_topic_tree: { title: "settings-labs.kb_topic_tree_title", field: "kb-topic-tree/topic_tree" },
  side_workspace: { title: "settings-labs.side_workspace_title", field: "side-workspace/enabled" },
  session_insights: { title: "settings-labs.session_insights_title", field: "session-insights/session_insights" },
  selection_menu: { title: "settings-labs.selection_menu_title", field: "selection-menu/enabled" },
  terminal_webgl: { title: "settings-labs.terminal_renderer", field: "terminal/renderer" },
  terminal_local_output: { title: "settings-labs.terminal_local_output_title", field: "terminal-local-output/local_output" },
  health_workspace: { title: "settings-labs.health_workspace_title", field: "health-workspace/layout" },
  health_dashboard: { title: "settings-labs.health_dashboard_title", field: "health-dashboard/health-dashboard" },
};

const BY_FIELD = new Map(Object.entries(WEB_FEATURES).map(([id, f]) => [f.field, id]));

/** Whether the channel turning `id` on or off changes it in this browser. */
const follows = (id: string) => Boolean(WEB_FEATURES[id]) && !BROWSER_FEATURES.has(id);

/** The labs a browser keeps on its own (spec/features.yaml `scope: device`). The browser still reads only its own choice
 *  for them ("Not yet" in the doc's status), so the confirmation and the count leave them out; their cards show the
 *  stage alone. */
export const BROWSER_FEATURES: ReadonlySet<string> = new Set([
  "graph_narrow", "kb_topic_tree", "side_workspace", "session_insights", "selection_menu", "terminal_webgl",
  "terminal_local_output", "health_workspace", "health_dashboard",
]);

interface Channels {
  channel: FeatureChannel;
  features: FeatureDecision[];
  changes: NonNullable<AssistantInfo["feature_channel_changes"]>;
}

/** The manager's channel and decisions while it names `feature_channels`. The global store holds only the shown
 *  manager; a linked manager opened by `?manager=` (e.g. `/settings?tab=agents&manager=work`) is read through the same
 *  manager-routed `/assistant` projection the feature forms use, without replacing the global assistant. Identical
 *  in-flight reads coalesce in `api`, so the marks and the settled-control gate share one projection. */
export function useFeatureChannels(manager: string): Channels | null {
  const on = useStore(({ features }) => features.includes(FEATURE_CHANNELS));
  const assistant = useStore(({ assistant }) => assistant);
  const storeMatches = Boolean(assistant && sameManager(assistant.manager, manager));
  const [linked, setLinked] = useState<AssistantInfo | null>(null);

  useEffect(() => {
    if (!manager || storeMatches) return;
    let alive = true;
    const controller = new AbortController();
    const load = () => {
      api<AssistantInfo>("/assistant", { headers: { [MANAGER_HEADER]: manager }, signal: controller.signal })
        .then((view) => { if (alive) setLinked(view); })
        .catch(() => {
          // An unavailable linked projection leaves the settled control hidden, matching the store-miss path.
        });
    };
    load();
    const unsubscribe = onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) load();
    });
    return () => {
      alive = false;
      controller.abort();
      unsubscribe();
    };
  }, [manager, storeMatches]);

  const view = storeMatches ? assistant : linked;
  if (!on || !view?.feature_channel || !view.features || !sameManager(view.manager, manager)) return null;
  return { channel: view.feature_channel, features: view.features, changes: view.feature_channel_changes ?? {} };
}

/** A PUT of feature fields to `manager`'s settings; the answer's channel fields at once, the rest with the next read. */
async function writeFeatures(manager: string, json: Record<string, unknown>): Promise<void> {
  const view = await api<AssistantInfo>("/assistant", { method: "PUT", headers: { [MANAGER_HEADER]: manager }, json });
  if (view.features && sameManager(manager, getState().assistant?.manager)) {
    patchAssistant({
      feature_channel: view.feature_channel, features: view.features, feature_channel_changes: view.feature_channel_changes,
      ...(view.settings_revision && { settings_revision: view.settings_revision }),
    });
  }
  void refreshAssistant();
}

function failure(e: unknown): string {
  return problemText(e instanceof ApiError ? ConfigurationError.fromBody(e.body, e.status) : { code: "failed" });
}

/** How many labs still in testing the channel has on: the footer's count. */
function earlyOn(features: readonly FeatureDecision[]): number {
  return features.filter((f) => follows(f.id) && f.effective && (f.stage === "beta" || f.stage === "dev")).length;
}

/** The channel at the top of Labs, with what it turns on below the choice. */
export function FeatureChannelChoice({ manager }: { manager: string }) {
  const view = useFeatureChannels(manager);
  const [target, setTarget] = useState<FeatureChannel | null>(null);
  // Without channels the page starts with its labs; Settings search still lands at its top.
  if (!view) return <div data-settings-group="labs" />;
  // In development is offered only while Developing Persona is on here, or when the assistant is already on it.
  const options = CHANNELS.filter((c) => c !== "dev" || view.channel === "dev" || devModeSince())
    .map((c) => ({ v: c, label: t(CHANNEL_LABEL[c]) }));
  const footer = view.channel === "stable"
    ? t("settings-labs.channel_footer_stable")
    : t(view.channel === "beta" ? "settings-labs.channel_footer_beta" : "settings-labs.channel_footer_dev", { count: earlyOn(view.features) });
  return (
    <Group anchor="labs" title={t("settings-labs.channel_title")} footer={footer}>
      <div data-feature-channel={view.channel} className="px-4 py-2.5">
        <Segmented<FeatureChannel> label={t("settings-labs.channel_title")} value={view.channel} options={options}
          onChange={(c) => { if (c !== view.channel) setTarget(c); }} />
      </div>
      {target && <ChannelConfirm manager={manager} view={view} target={target} onClose={() => setTarget(null)} />}
    </Group>
  );
}

function ChannelConfirm({ manager, view, target, onClose }: { manager: string; view: Channels; target: FeatureChannel; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const change = view.changes[target];
  const on = (change?.on ?? []).filter(follows);
  const off = (change?.off ?? []).filter(follows);
  const model = (id: string) => view.features.some((f) => f.id === id && f.cost === "model");
  const save = async () => {
    setBusy(true);
    setError(null);
    try {
      await writeFeatures(manager, { feature_channel: target, expected_feature_channel: view.channel });
      onClose();
    } catch (e) {
      setError(failure(e));
      void refreshAssistant();
    } finally {
      setBusy(false);
    }
  };
  const list = (title: string, ids: readonly string[]) => ids.length > 0 && (
    <section className="mt-3">
      <h3 className="text-submeta font-medium text-ink-3">{title}</h3>
      <ul className="mt-1 flex flex-col gap-1">
        {ids.map((id) => (
          <li key={id} data-feature-change={id} className="flex items-center justify-between gap-3 text-meta text-ink">
            <span className="min-w-0">{t(WEB_FEATURES[id].title)}</span>
            {model(id) && (
              <span className="flex shrink-0 items-center gap-1 text-submeta text-orange">
                <Icon name="sparkle" size={12} />
                {t("settings-labs.uses_model")}
              </span>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
  return (
    <Dialog open onClose={() => { if (!busy) onClose(); }} width={480}
      title={t("settings-labs.channel_confirm_title", { channel: t(CHANNEL_LABEL[target]) })}
      footer={<>
        <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
        <Button tone="primary" busy={busy} onClick={() => { void save(); }}>{t("settings-labs.channel_confirm_switch")}</Button>
      </>}>
      <div data-feature-channel-confirm={target}>
        <p className="text-meta leading-snug text-ink-2">{t("settings-labs.channel_confirm_note")}</p>
        {list(t("settings-labs.channel_confirm_on", { count: on.length }), on)}
        {list(t("settings-labs.channel_confirm_off", { count: off.length }), off)}
        {error && <p role="alert" className="mt-3 text-submeta leading-snug text-red">{error}</p>}
      </div>
    </Dialog>
  );
}

/** The marks Labs adds to a registered lab's field: its stage, a choice of the owner's own with the way back to the
 *  default, and a feature kept on its previous version with the way to the new one. */
export type FeatureMarks = (doc: string, field: string) => FieldMarks | undefined;

/** One manager projection shared by the settled-control gate and its field marks, so a screen that needs both reads
 *  the target manager once instead of owning two linked projections. */
export function useFeatureProjection(manager: string): { channels: Channels | null; marks: FeatureMarks | null } {
  const channels = useFeatureChannels(manager);
  return { channels, marks: useFeatureMarksView(manager, channels) };
}

export function useFeatureMarks(manager: string): FeatureMarks | null {
  return useFeatureMarksView(manager, useFeatureChannels(manager));
}

function useFeatureMarksView(manager: string, view: Channels | null): FeatureMarks | null {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<{ id: string; text: string } | null>(null);
  if (!view) return null;
  const run = async (id: string, json: Record<string, unknown>) => {
    setBusy(id);
    setError(null);
    try {
      await writeFeatures(manager, json);
    } catch (e) {
      setError({ id, text: failure(e) });
    } finally {
      setBusy(null);
    }
  };
  // The context menu keeps its own Labs write (the manager refuses it in feature_overrides).
  const choose = (d: FeatureDecision, value: boolean | null) => run(d.id, d.id === "main_context_menu"
    ? { main_context_menu: value, expected_ui_labs: { main_context_menu: d.source === "override" ? d.effective : null } }
    : { feature_overrides: { [d.id]: value }, expected_feature_overrides: { [d.id]: d.source === "override" ? d.effective : null } });
  return (doc, field) => {
    const id = BY_FIELD.get(`${doc}/${field}`);
    const d = id ? view.features.find((f) => f.id === id) : undefined;
    if (!d) return undefined;
    const browser = BROWSER_FEATURES.has(d.id);
    const own = !browser && d.source === "override";
    const stage = d.stage === "beta" || d.stage === "dev" ? d.stage : null;
    const failed = error?.id === d.id ? <p role="alert" className="mt-1.5 text-submeta leading-snug text-red">{error.text}</p> : null;
    const badge: ReactNode = (stage || own) && (
      <>
        {stage && <Pill tone={stage === "dev" ? "orange" : "accent"} data-feature-stage={stage}>{t(CHANNEL_LABEL[stage])}</Pill>}
        {own && (
          <span role="img" aria-label={t("settings-labs.set_by_you")} title={t("settings-labs.set_by_you")} data-feature-own="" className="text-ink-3">
            <Icon name="user" size={12} />
          </span>
        )}
      </>
    );
    if (browser) return { badge };
    const notice = d.source === "kept_previous" && (
      <div data-feature-kept="" className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-control bg-inset px-3 py-2">
        <p className="min-w-0 flex-1 text-submeta leading-snug text-ink-2">{t("settings-labs.kept_previous")}</p>
        <Button size="sm" tone="quiet" busy={busy === d.id} onClick={() => { void choose(d, true); }}>{t("settings-labs.kept_previous_use_new")}</Button>
      </div>
    );
    const rule = stage && t(stage === "dev" ? "settings-labs.default_dev" : "settings-labs.default_beta");
    const placement = resolveFeaturePlacement(d.id, view.features);
    const windowTarget = d.display_placement === "labs" && placement.placement === "labs" && placement.target
      ? placement.target
      : undefined;
    const details = (rule || own || windowTarget) && (
      <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1">
        {rule && <span className="min-w-0 text-submeta leading-snug text-ink-3">{rule}</span>}
        {windowTarget && (
          <span data-feature-settings-target={windowTarget.target} className="min-w-0 text-submeta leading-snug text-ink-3">
            {t("settings-labs.window_target_hint", { destination: categoryLabel(categoryMeta(windowTarget.category)) })}
          </span>
        )}
        {own && (
          <Button size="sm" tone="quiet" icon="undo" busy={busy === d.id} testId="feature-default"
            onClick={() => { void choose(d, null); }}>{t("settings-labs.back_to_default")}</Button>
        )}
      </div>
    );
    return { badge, notice: notice || failed ? <>{notice}{failed}</> : undefined, details, ownDefault: true };
  };
}
