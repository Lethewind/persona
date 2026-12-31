import { t } from "../i18n";
import { normalizedHubURL, rosterForHub, useHubRosters } from "../lib/desktop-hub-rosters";
import { here, hubTitle } from "../lib/hubs";
import { AssistantAvatar } from "../ui/AssistantAvatar";
import type { MenuItem } from "../ui/atoms";
import { hubMenuItems, useHubs } from "./hub-menu";

const PHASE_COLOR = { online: "bg-green", connecting: "bg-orange", offline: "bg-line-strong" } as const;

function withHubHeading(rows: readonly MenuItem[], label: string, phase: keyof typeof PHASE_COLOR): MenuItem[] {
  const [first, ...rest] = rows;
  if (!first) return [];
  const lead = <span aria-hidden data-hub-phase={phase} className={`size-1.5 shrink-0 rounded-full ${PHASE_COLOR[phase]}`} />;
  return [{ ...first, section: { label, lead } }, ...rest];
}

export function useGroupedHubItems(
  hasAssistant: boolean,
  otherHubRows: readonly MenuItem[],
): ((localRows: readonly MenuItem[]) => MenuItem[]) | undefined {
  const hubs = useHubs();
  const currentURL = here();
  const rosters = useHubRosters({ enabled: hasAssistant && hubs.length > 1 });
  const current = rosterForHub(currentURL, rosters);
  if (!current) return undefined;

  const seen = new Set([current]);
  const remoteRows = hubs.flatMap((hub) => {
    const roster = rosterForHub(hub.url, rosters);
    if (roster && seen.has(roster)) return [];
    if (!roster && normalizedHubURL(hub.url) === normalizedHubURL(currentURL)) return [];
    if (roster) seen.add(roster);
    if (!roster?.hasRoster || !roster.assistants.length) {
      return otherHubRows.filter((item) => item.key === `hub:${hub.url}`);
    }
    const several = roster.assistants.filter((item) => !item.installing).length > 1;
    const assistants = roster.assistants.flatMap((assistant) =>
      hubMenuItems([hub], { hubs, current: currentURL, managerId: assistant.installing ? undefined : assistant.id }).map((row): MenuItem => ({
        ...row,
        key: `hub:${roster.url}:assistant:${assistant.id}`,
        label: assistant.name,
        detail: assistant.statusLine,
        hint: undefined,
        icon: undefined,
        divider: false,
        // the status is the line under the name (detail), the row's count its one mark: no dot on the 28 px face
        lead: <AssistantAvatar id={assistant.id} name={assistant.name} isDefault={assistant.isDefault} remote size={28} />,
        dim: !assistant.online && !assistant.installing,
        tag: assistant.isDefault && several ? t("settings-managers.default") : undefined,
        badge: assistant.badge,
        badgeLabel: t("sidebar.switcher_count", { count: assistant.badge }),
      })),
    );
    return withHubHeading(assistants, hub.label?.trim() || roster.label || hubTitle(hub), roster.phase);
  });
  return (localRows) => [...withHubHeading(localRows, current.label, current.phase), ...remoteRows];
}
