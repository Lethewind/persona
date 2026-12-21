import { useState } from "react";
import { t } from "../i18n";
import { removeAgentSession, togglePin, type AgentSession, isDefaultView, providerLabel, updateAgentPrefs, viewOf, type AgentPrefs, type GroupBy, type ShowMode, type SortBy } from "../lib/agents";
import { assignSection, personalHideDeps, addSection, GROUP_LABEL, resetView, setView, SHOW_LABEL, SORT_LABEL, toggleProvider } from "../lib/agent-more";
import { navigate } from "../lib/router";
import { Menu, type MenuItem } from "../ui/atoms";

type MenuPage = "root" | "group" | "sort" | "show";
function agentViewItems(page: MenuPage, setPage: (p: MenuPage) => void, p: AgentPrefs, providers: string[]): MenuItem[] {
  const v = viewOf(p);
  const back: MenuItem = { key: "back", label: t("sidebar.back"), keepOpen: true, onSelect: () => setPage("root") };
  if (page === "group")
    return [back, ...(Object.keys(GROUP_LABEL) as GroupBy[]).map((g, i) => ({ key: g, label: GROUP_LABEL[g], divider: i === 0, checked: v.group === g, onSelect: () => updateAgentPrefs((x) => setView(x, { group: g })) }))];
  if (page === "sort")
    return [back, ...(Object.keys(SORT_LABEL) as SortBy[]).map((s, i) => ({ key: s, label: SORT_LABEL[s], divider: i === 0, checked: v.sort === s, onSelect: () => updateAgentPrefs((x) => setView(x, { sort: s })) }))];
  if (page === "show")
    return [
      back,
      ...(Object.keys(SHOW_LABEL) as ShowMode[]).map((s, i) => ({ key: s, label: SHOW_LABEL[s], divider: i === 0, checked: v.show === s, keepOpen: true, onSelect: () => updateAgentPrefs((x) => setView(x, { show: s })) })),
      ...providers.map((pr, i) => ({ key: `p:${pr}`, label: providerLabel(pr), hint: i === 0 ? t("sidebar.sources") : undefined, divider: i === 0, checked: !v.providers.length || v.providers.includes(pr), keepOpen: true, onSelect: () => updateAgentPrefs((x) => (viewOf(x).providers.length ? toggleProvider(x, pr) : setView(x, { providers: providers.filter((y) => y !== pr) }))) })),
    ];
  const showHint = v.show !== "all" ? SHOW_LABEL[v.show] : v.providers.length ? t("sidebar.source_count", { count: v.providers.length }) : SHOW_LABEL.all;
  return [
    { key: "group", label: t("sidebar.group_by"), hint: GROUP_LABEL[v.group], submenu: true, onSelect: () => setPage("group") },
    { key: "sort", label: t("sidebar.sort_by"), hint: SORT_LABEL[v.sort], submenu: true, onSelect: () => setPage("sort") },
    { key: "show", label: t("sidebar.show"), hint: showHint, submenu: true, onSelect: () => setPage("show") },
    {
      key: "section",
      label: t("sidebar.new_group"),
      icon: "plus",
      divider: true,
      onSelect: () => {},
      // the row turns into the name's input (Enter adds the group, Esc leaves it), not the browser's prompt()
      rename: { value: "", placeholder: t("sidebar.group_name"), commit: (name) => updateAgentPrefs((x) => addSection(x, name)) },
    },
    { key: "reset", label: t("sidebar.reset_view"), divider: true, disabled: isDefaultView(p), onSelect: () => updateAgentPrefs(resetView) },
    { key: "all", label: t("sidebar.view_all"), onSelect: () => navigate({ name: "agents" }) },
  ];
}

// Row actions (⋯ and right click): pin, move to a custom section, remove a section, remove from the list.
function agentRowItems(s: AgentSession, p: AgentPrefs): MenuItem[] {
  const pinned = p.pins.includes(s.id);
  const cur = p.assign[s.id];
  return [
    { key: "pin", label: pinned ? t("sidebar.unpin") : t("sidebar.pin"), icon: "pin", onSelect: () => updateAgentPrefs((x) => togglePin(x, s.id)) },
    ...p.sections.map((sec, i) => ({ key: `sec:${sec.id}`, label: t("sidebar.move_to_group", { name: sec.name }), divider: i === 0, checked: cur === sec.id, onSelect: () => updateAgentPrefs((x) => assignSection(x, s.id, cur === sec.id ? null : sec.id)) })),
    ...(cur ? [{ key: "unsec", label: t("sidebar.remove_from_group"), onSelect: () => updateAgentPrefs((x) => assignSection(x, s.id, null)) }] : []),
    { key: "hide", label: t("lib-agents.remove"), icon: "archive", divider: true, onSelect: () => void removeAgentSession(s, personalHideDeps) },
  ];
}

export default function PersonalAgentMenu({ anchor, onClose, prefs, providers, session }: {
  anchor: HTMLElement;
  onClose: () => void;
  prefs: AgentPrefs;
} & ({ providers: string[]; session?: never } | { session: AgentSession; providers?: never })) {
  const [page, setPage] = useState<MenuPage>("root");
  if (session) return <Menu anchor={anchor} onClose={onClose} align="right" width={200} items={agentRowItems(session, prefs)} />;
  return <Menu anchor={anchor} onClose={onClose} align="right" width={220} items={agentViewItems(page, setPage, prefs, providers)} />;
}
