// Settings v2 polished Agents page (Refs #23508, #24153):
// Frequency-ordered high-cohesion cards with 1:1 <Group> right-rail TOC registration:
// 1. Agent Preferences (opening mode, terminal view, sidebar terminals, details, workflow board)
// 2. List Display (AgentsDisplayRow: turn changes, BotMux, tab naming, sorting, unread behavior)
// 3. CLI Engines (single tabbed card across Claude Code / Codex / Antigravity / omp / Grok)
// 4. Agent Folders (HiddenAgentDirs) & Named Sessions (HerdrSessions) when computers exist
// (Repositories lives on its own dedicated Capabilities › Repositories page.)
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { AGENT_TEXT } from "../../lib/agent-settings";
import { ApiError, errorText } from "../../lib/api";
import { setAgentDetails, useAgentDetails } from "../../lib/context-usage";
import { useScopedMachines } from "../../lib/current-assistant";
import { showTurnedOnPage } from "../../lib/sidebar-page-more";
import { setSidebarTerminals, useSidebarTerminals } from "../../lib/sidebar-terminals";
import { setShellEntry, useHomeShells, useShellEntrySetting } from "../../lib/shell-entry";
import { setPutInTerminal, usePutInTerminalSetting } from "../../lib/put-in-terminal-pref";
import { useStore } from "../../lib/store";
import { setWorkspaceBoardEnabled, useWorkspaceBoardSetting } from "../../lib/workspace-board-setting";
import { Spinner, toast } from "../../ui/atoms";
import { Tabs } from "../../ui/Tabs";
import { AgentOpenRow } from "../settings/AgentOpenSetting";
import { AgentsDisplayRow } from "../settings/AgentsDisplayRow";
import { AgentDetailsPreview } from "../settings/AgentSettingPreviews";
import { AgentSettings } from "../settings/AgentSettings";
import { DefaultLauncherHealthBanner } from "../DefaultLauncherHealthBanner";
import { HerdrSessions } from "../settings/HerdrSessions";
import { HiddenAgentDirs } from "../settings/HiddenAgentDirs";
import { AGENT_KINDS, type AgentTab, type SettingsSection } from "../settings/nav";
import { CompactRowHints, Group, Row, RowFailed, Switch } from "../settings/SettingsParts";
import { SettledFeatureSetting } from "../settings/SettledFeatureSetting";
import { TerminalModeRow } from "../settings/TerminalModeSetting";

export interface AgentsPageProps {
  section: SettingsSection | null;
  manager?: string;
}

function isAgentTab(section: SettingsSection | null): section is AgentTab {
  return section !== null && (AGENT_KINDS as readonly string[]).includes(section);
}

export function AgentsPage({ section, manager }: AgentsPageProps) {
  const machines = useScopedMachines();

  return (
    <div className="sv2-agents-page" data-sv2-agents-page="">
      <DefaultLauncherHealthBanner />
      <AgentPreferencesCard />

      <Group title={t("settings-v2.section_list_display")} anchor="agents-display" collapsible>
        <AgentsDisplayRow />
        <SettledFeatureSetting target="agents.highlights" manager={manager} />
      </Group>

      <AgentEnginesCard section={section} />

      <HiddenAgentDirs />

      {machines.length > 0 && (
        <Group title={t("settings-v2.section_named_sessions")} anchor="herdr-sessions">
          <div className="sv2-flat-groups sv2-herdr-card" data-sv2-flat-groups="" data-sv2-herdr-card="">
            <HerdrSessions />
          </div>
        </Group>
      )}
    </div>
  );
}

function AgentPreferencesCard() {
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const sidebarTerminals = useSidebarTerminals();
  const homeShells = useHomeShells();
  const shellEntry = useShellEntrySetting();
  const putInTerminal = usePutInTerminalSetting();
  const agentDetails = useAgentDetails();

  return (
    <Group title={t("settings.agent_preferences")} anchor="agent-preferences">
      <AgentOpenRow />
      <TerminalModeRow />
      <CompactRowHints.Provider value={false}>
        {!workBrowserReady && (
          <Row label={t("settings-agents.sidebar_terminals")} hint={<>{t("settings.sidebar_terminals_hint")}{" "}{t("settings-agents.sidebar_terminals_off")}</>} wrapHint wrapLabel>
            <Switch on={sidebarTerminals} onChange={setSidebarTerminals} label={t("settings-agents.sidebar_terminals")} />
          </Row>
        )}
        {homeShells && (
          <Row label={t("settings-agents.sidebar_shell")} hint={t("settings-agents.sidebar_shell_hint")} wrapHint wrapLabel anchor="sidebar-shell">
            <Switch on={shellEntry} onChange={setShellEntry} label={t("settings-agents.sidebar_shell")} />
          </Row>
        )}
      </CompactRowHints.Provider>
      {homeShells && (
        <Row label={t("settings.put_in_terminal")} hint={t("settings.put_in_terminal_hint")} wrapHint anchor="put-in-terminal">
          <Switch on={putInTerminal} onChange={setPutInTerminal} label={t("settings.put_in_terminal")} />
        </Row>
      )}
      <CompactRowHints.Provider value={false}>
        <div>
          <Row label={t("context.details")} hint={t("context.details_hint")} wrapHint wrapLabel anchor="agent-details">
            <Switch on={agentDetails} onChange={setAgentDetails} label={t("context.details")} />
          </Row>
          <AgentDetailsPreview shown={agentDetails} />
        </div>
      </CompactRowHints.Provider>
      <WorkflowBoardRow />
    </Group>
  );
}

function WorkflowBoardRow() {
  const board = useWorkspaceBoardSetting();
  const toggle = (on: boolean) => {
    if (on) showTurnedOnPage("workspace-board");
    void setWorkspaceBoardEnabled(on).catch((e) => toast(errorText(e), "error"));
  };
  const missing = board.error instanceof ApiError && board.error.status === 404;
  const readonly = board.enabled !== null && !board.canWrite && !board.error;

  if (board.enabled === null && board.error) {
    return (
      <RowFailed
        text={t("workspaceboard.setting_failed", { error: errorText(board.error) })}
        retry={t("workspaceboard.retry")}
        onRetry={() => void board.retry()}
      />
    );
  }

  return (
    <Row
      anchor="workflow-board"
      label={t("workspace-board.setting_label")}
      hint={
        missing
          ? t("workspaceboard.setting_unsupported")
          : readonly
            ? t("workspace-board.setting_readonly")
            : t("workspace-board.setting_hint")
      }
      wrapHint={missing}
    >
      {board.enabled === null ? (
        <Spinner />
      ) : missing ? undefined : (
        <Switch
          on={board.enabled}
          onChange={toggle}
          disabled={readonly}
          label={t("workspace-board.setting_label")}
        />
      )}
    </Row>
  );
}

// The engines' tabs and panels keep the ids Settings search and links go to (#settings-claude).
const ENGINE_IDS = { tab: (id: AgentTab) => `settings-${id}`, panel: (id: AgentTab) => `settings-${id}-panel` };

function AgentEnginesCard({ section }: { section: SettingsSection | null }) {
  const [activeAgent, setActiveAgent] = useState<AgentTab>(() => (isAgentTab(section) ? section : "claude"));

  useEffect(() => {
    if (isAgentTab(section)) setActiveAgent(section);
  }, [section]);

  return (
    <Group title={t("settings-v2.section_cli_engines")} anchor="agent-engines" collapsible reveal={isAgentTab(section)}>
      <div className="sv2-engine-bar">
        {/* the engines' settings, one panel at a time; the tabs keep their ids, which Settings search and links go to */}
        <Tabs
          label={t("settings-v2.section_cli_engines")}
          value={activeAgent}
          onChange={setActiveAgent}
          elementIds={ENGINE_IDS}
          items={AGENT_KINDS.map((id) => ({ id, label: AGENT_TEXT[id].name, testId: `agent-engine-tab-${id}` }))}
        />
        <p className="sv2-engine-hint">{t("settings-v2.agents_engines_hint")}</p>
      </div>
      <div
        id={`settings-${activeAgent}-panel`}
        role="tabpanel"
        aria-labelledby={`settings-${activeAgent}`}
        className="sv2-flat-groups"
        data-sv2-flat-groups=""
        data-agent-engine-panel={activeAgent}
      >
        <AgentSettings key={activeAgent} agent={activeAgent} hideDefaultLauncherHealth />
      </div>
    </Group>
  );
}
