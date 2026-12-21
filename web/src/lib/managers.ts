// Settings › Managers (docs/assistant/managers.md, docs/protocol/protocol.md "Managers"): the hub's roster of managers (each a whole assistant),
// making one (a one-time install code, and the install commands when the hub gives them), renaming, the default,
// installing one elsewhere and removing one. The hub pushes {"type":"managers"} when the roster changes to a page
// that declared the feature `managers` (CLIENT_FEATURES).
import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { ago } from "./format";
import { BUILTIN_MANAGER, chooseManager, chosenManager, clearConfirmedDefault, notePickedName, noteShownIdentity, onManagerChoice, setRosterDefault, settleRosterDefault, shownManager } from "./manager-choice";
import { getState, onHubEvent, syncConversationFeatures, syncCountsRoster } from "./store";
import type { Machine } from "./types";

export interface Manager {
  id: string;
  name: string;
  online: boolean;
  main?: string;
  main_machine_id?: string;
  module_features?: string[];
  assistant_segments?: boolean;
  assistant_direction_clear?: boolean;
  assistant_new_segment?: boolean;
  default?: boolean;
  /** The assistant the hub runs itself. */
  builtin?: boolean;
  /** The built-in one only: the user asked to keep it out of the switcher while it is not used (#9055). */
  hide?: boolean;
  /** In effect while the built-in is outside the default role, owns no computer and reports nothing in Needs you. */
  hidden?: boolean;
  host?: string;
  /** Host machine's stable UID, when reported by newer managers/hubs (#14963). */
  machine_uid?: string;
  os?: string;
  arch?: string;
  /** How it runs, as it reported: "child" (the hub's own), "service", "docker", "external"… */
  deploy?: string;
  version?: string;
  /** Connected since (online only). */
  since?: string;
  /** Last connected (offline: "Last synced at..."). */
  last_seen?: string;
  /** Not installed yet: when its install code runs out. */
  installing?: string;
  /** Online on a build that reads no settings of its own (no `config.own`): it runs on built-in defaults until updated. */
  needs_update?: boolean;
  /** On-disk personad binary was replaced while this manager was busy; it will restart automatically once idle (#14963). */
  pending_restart?: boolean;
  /** This connected assistant publishes a canonical counts view. Absent on older assistants. */
  counts_view?: boolean;
  /** This connected assistant supports reading a conversation's feed from its newest end. */
  feed_tail?: boolean;
  /** Open inbox items that need the user, including read ones. Absent: not known (offline, installing, an
   *  older hub), counted as none. The hub pushes `managers` when it changes. */
  inbox_needs_you?: number;
  /** Unread open Needs you items only. Older peers omit this rather than reporting zero. */
  inbox_unread_needs_you?: number;
  /** False excludes any open item handed to a conversation. Absence is unknown. */
  inbox_has_open_handoffs?: boolean;
  /** The hub and this connected assistant support their own extension information-access settings. */
  extension_info_access_scoped?: boolean;
  /** The connected assistant advertises the read-only Integrations settings projection. */
  integrations_projection_v1?: boolean;
  /** The connected assistant advertises the unified Capabilities catalog and detail API (#28451). */
  capabilities_catalog_v1?: boolean;
  /** The connected assistant advertises the Core Task Kernel read contract (#19908). */
  tasks_contracts_v1?: boolean;
  /** The connected assistant advertises the Core Task Kernel write routes (#19908). */
  tasks_write_routes_v1?: boolean;
  /** The connected assistant serves decision deferral and restore through Core Tasks. */
  tasks_decision_later_v1?: boolean;
  /** The connected assistant advertises the Task Kernel's Inbox commands (#22810). */
  tasks_inbox_v1?: boolean;
  /** The connected assistant's Task list takes `q`, searching every task's title and notes (#25604). */
  tasks_search_v1?: boolean;
  /** The connected assistant serves paged conversation rounds at `GET /api/v1/tasks/{id}/rounds` (#34745, W2-S3). */
  tasks_rounds_v1?: boolean;
  /** The connected assistant advertises the optional UI placements contract (#28869). */
  ui_placements_v1?: boolean;
}

export interface ManagerList {
  managers: Manager[];
  default: string;
  /** Matching bot identities across managers, without exposing account identifiers or secrets. */
  bot_conflicts?: BotConflict[];
}

/** The main conversation hint from the current manager's online roster row. */
export function rosterMain(roster: ManagerList | null, page: string): { sessionID: string; machineID: string } | null {
  const manager = roster?.managers.find((m) => m.id === (page || roster.default));
  if (!manager?.online || !manager.main || !manager.main_machine_id) return null;
  return { sessionID: manager.main, machineID: manager.main_machine_id };
}

export interface BotConflict {
  platform: "feishu" | "wechat";
  managers: string[];
}

export interface InstallCode {
  code: string;
  expires_at: string;
  /** The install commands, from a hub that gives them; otherwise only the code. */
  commands?: { service?: string; docker?: string };
}

export const listManagers = () => api<ManagerList>("/managers");

/** Whether a hub without the roster (from before it) answered. */
export function unsupported(e: unknown): boolean {
  return e instanceof ApiError && e.status === 404 && !e.code;
}

/** Minutes the install code has left (to the nearest, at least 1 while it lasts: a fresh code says 10), 0 once it ran out. */
export function minutesLeft(until: string, now = Date.now()): number {
  const ms = Date.parse(until) - now;
  return Number.isFinite(ms) && ms > 0 ? Math.max(1, Math.round(ms / 60_000)) : 0;
}

export type Tone = "green" | "grey" | "accent";

/** The status line under the name and its dot's color. */
export function statusLine(m: Manager, now = Date.now()): { text: string; tone: Tone } {
  if (m.installing) {
    const n = minutesLeft(m.installing, now);
    return { text: n > 0 ? t("settings-managers.installing", { count: n }) : t("settings-managers.installing_expired"), tone: "accent" };
  }
  if (m.online) return { text: t("settings-managers.online"), tone: "green" };
  const when = ago(m.last_seen, now);
  return { text: when ? t("settings-managers.offline_since", { time: when }) : t("settings-managers.offline"), tone: "grey" };
}

// ── the roster the other pages go by (step 4: the switcher, grouping, push switches) ──

let roster: ManagerList | null = null;
let rosterLoad: Promise<void> | null = null;
// a read asked for while one was out (a `managers` push, a change made here): once more after it, shared by every ask
// meanwhile, as the hub may have answered the read out before the change it tells about
let rosterAgain: Promise<void> | null = null;
let rosterReset = 0; // resetRoster's count: a read asked for before a reset is not made after it
let rosterWatched = false;
const rosterListeners = new Set<() => void>();

/** How often, and how long apart, a roster read that failed is tried again (besides the next hello). */
export const ROSTER_RETRIES = 3;
export const ROSTER_RETRY_MS = 5_000;
let rosterRetries = 0;
let rosterRetry: ReturnType<typeof setTimeout> | null = null;

/** Reads the roster again (a `managers` push, the socket's hello); a hub without one stays at none. Asked while a read
 *  is out, it reads once more when that one is done, so no push is lost to a read that was already on its way. */
export function loadRoster(): Promise<void> {
  if (rosterLoad) {
    const since = rosterReset;
    rosterAgain ??= rosterLoad.then(() => {
      if (since !== rosterReset) return;
      rosterAgain = null;
      return loadRoster();
    });
    return rosterAgain;
  }
  const features = getState().features;
  rosterLoad = listManagers()
    .then((r) => {
      rosterRetries = 0;
      setRoster({ managers: r.managers ?? [], default: r.default || BUILTIN_MANAGER });
      syncConversationFeatures(features, r.managers?.find((m) => m.id === r.default));
    })
    .catch(rosterFailed)
    .finally(() => void (rosterLoad = null));
  return rosterLoad;
}

/** A roster read that failed: the default is taken as the hub's own assistant for now (settleRosterDefault), so pages
 *  waiting for it don't wait for good. A hub without a roster (404) has only that one. Any other failure (a 503, the
 *  network) is read again a few seconds later, a few times, so a blip on a hub whose default is another manager is
 *  put right without waiting for the next hello (what was routed or cached under the hub's own is evaluated again
 *  when the default moves: onDefaultManager). */
function rosterFailed(e: unknown) {
  // a hub without a roster has one assistant: a pick kept from a newer hub at this address names nobody
  if (unsupported(e)) {
    chooseManager(null);
    noteShownIdentity(null);
  }
  settleRosterDefault();
  const status = (e as { status?: unknown } | null)?.status;
  if (status === 404 || rosterRetries >= ROSTER_RETRIES) {
    rosterRetries = 0;
    return;
  }
  rosterRetries++;
  rosterRetry ??= setTimeout(() => {
    rosterRetry = null;
    void loadRoster();
  }, ROSTER_RETRY_MS);
}

/** The roster as last read, or null until (and unless) the hub has one; for code outside React (useRoster in a view). */
export function currentRoster(): ManagerList | null {
  return roster;
}

/** The initial roster read, if already started. Joining it does not queue another read. */
export function initialRosterRead(): Promise<void> | null {
  return roster ? null : rosterLoad;
}

/** Forgets the roster and any read waiting to be tried again (tests). */
export function resetRoster() {
  if (rosterRetry) clearTimeout(rosterRetry);
  rosterRetry = null;
  rosterRetries = 0;
  rosterLoad = null;
  rosterAgain = null;
  rosterReset++;
  roster = null;
  clearConfirmedDefault();
}

/** Puts a roster in place (tests set one directly); the current assistant follows a default that moved, and goes back
 *  to the default when the one picked left the roster, is not installed, or is hidden from the switcher (#9055). */
export function setRoster(next: ManagerList | null) {
  roster = next;
  syncCountsRoster(next);
  if (next) {
    setRosterDefault(next.default);
    const chosen = chosenManager();
    if (chosen && !switcherManagers(next).some((m) => m.id === chosen)) chooseManager(null);
    noteCurrentAssistant();
  } else {
    clearConfirmedDefault();
  }
  rosterListeners.forEach((l) => l());
}

/** Keeps the pick's name and the head's display-only identity as the roster gives them. The latter includes the
 *  default, and only an installed current manager: an empty or installing-only roster must not show a stale one. */
function noteCurrentAssistant() {
  const picked = chosenManager();
  if (picked && roster) notePickedName(roster.managers.find((m) => m.id === picked)?.name ?? null);
  if (!roster) return;
  const current = installedManagers(roster).find((m) => m.id === shownManager());
  noteShownIdentity(current ? {
    id: current.id,
    name: current.name,
    isDefault: current.id === roster.default,
    line: switcherLine(current),
    tone: statusLine(current).tone,
  } : null);
}
onManagerChoice(noteCurrentAssistant);

/** Reads the roster now and again on every hello and `managers` push. The app calls it once signed in, so the default
 *  is known before the pages that go by it ask anything (an inbox item opened from a link, the sidebar's badges). */
export function watchRoster() {
  if (rosterWatched) return;
  rosterWatched = true;
  onHubEvent("managers", () => void loadRoster());
  onHubEvent("hello", () => void loadRoster());
  void loadRoster();
}

/** Observes roster updates without starting a read. */
export function onRoster(l: () => void) {
  rosterListeners.add(l);
  return () => void rosterListeners.delete(l);
}

export function subscribeRoster(l: () => void) {
  watchRoster();
  return onRoster(l);
}

/** The roster, or null until (and unless) the hub has one. */
export function useRoster(): ManagerList | null {
  return useSyncExternalStore(subscribeRoster, currentRoster, currentRoster);
}

/** The managers that run (or ran): the ones still being installed have nothing to show yet. */
export function installedManagers(list: ManagerList): Manager[] {
  return list.managers.filter((m) => !m.installing);
}

/** The installed managers the switcher lists, in order. A hidden built-in still counts as installed for the Default
 *  tag and ownership of data such as Inbox items and to-dos. */
export function switcherManagers(list: ManagerList): Manager[] {
  return managerOrder(list).filter((m) => !m.hidden);
}

/** Whether the switcher lists more than one installed assistant. */
export function switcherShowsSeveral(list: ManagerList | null): list is ManagerList {
  return !!list && switcherManagers(list).length > 1;
}

/** Whether there is more than one installed manager, including a hidden built-in. */
export function multiManager(list: ManagerList | null): list is ManagerList {
  return !!list && installedManagers(list).length > 1;
}

/** The installed managers in the order the pages show them: the default first, then the roster's order. */
export function managerOrder(list: ManagerList): Manager[] {
  const ms = installedManagers(list);
  const d = ms.find((m) => m.id === list.default);
  return d ? [d, ...ms.filter((m) => m !== d)] : ms;
}

/** The line beside an offline manager's name: "Last synced 3 hours ago"; "" for one online (or never seen). */
export function lastSyncedText(m: Manager, now = Date.now()): string {
  if (m.online || m.installing) return "";
  const when = ago(m.last_seen, now);
  return when ? t("settings-managers.last_synced", { time: when }) : t("settings-managers.offline");
}

/**
 * The manager an offline computer is offline with (several managers only): its own, when that one isn't connected. The
 * hub then shows it offline with its words for an unreachable assistant; the pages name the manager instead, and offer
 * no Reconnect, which goes through that manager.
 */
export function offlineManagerOf(list: ManagerList | null, m: { online: boolean; manager?: string }): Manager | null {
  if (m.online || !multiManager(list)) return null;
  const owner = list.managers.find((x) => x.id === ownerIn(list, m.manager));
  return owner && !owner.online && !owner.installing ? owner : null;
}

/** Which of the shown groups a thing with manager `id` goes in: its own, else (unknown, or none) the default's. */
export function ownerIn(list: ManagerList, id: string | undefined): string {
  return id && installedManagers(list).some((m) => m.id === id) ? id : list.default;
}

// ── the switcher (the sidebar's head): each assistant's avatar, line and count ──

/** A non-default assistant's avatar color, assigned from its ID the same way on every client. */
export const AVATAR_HUES = ["blue", "green", "orange", "pink", "indigo"] as const;

export function avatarColor(id: string): string {
  const sum = new TextEncoder().encode(id).reduce((total, byte) => total + byte, 0);
  return `var(--hue-${AVATAR_HUES[sum % AVATAR_HUES.length]})`;
}

/** The letter on an assistant's avatar: its name's first character (a whole emoji or accented letter), upper case. */
export function avatarInitial(name: string): string {
  return new Intl.Segmenter().segment(name.trim()).containing(0)?.segment.toLocaleUpperCase() ?? "";
}

/** The line under an assistant's name in the switcher: "Online · <computer>", "Offline · last synced …", or
 *  "Installing · code expires in n minutes". */
export function switcherLine(m: Manager, now = Date.now(), hostName = m.host): string {
  const status = statusLine(m, now).text;
  return m.online && !m.installing && hostName ? `${status} · ${hostName}` : status;
}

/** The current assistant's record: the one picked, else the default's; null without a roster. */
export function managerOf(list: ManagerList | null, id: string): Manager | null {
  return list?.managers.find((m) => m.id === id) ?? null;
}

const normHost = (s: string | undefined): string => s?.trim().toLowerCase() ?? "";

type HostMachine = { id: string; hostname?: string; host?: string; machine_uid?: string };

/** The kind of binding, so a caller looking up one host can prefer a UID match over a legacy name match. */
export function managerHostMatch(manager: Manager, machine: HostMachine): "uid" | "host" | undefined {
  const managerUid = normHost(manager.machine_uid);
  const machineUid = normHost(machine.machine_uid);
  if (managerUid && machineUid) return managerUid === machineUid ? "uid" : undefined;
  const managerHost = normHost(manager.host);
  const machineHost = normHost(machine.hostname) || normHost(machine.host) || normHost(machine.id);
  return managerHost && managerHost === machineHost ? "host" : undefined;
}

/** Prefer the stable UID even when a legacy host-name match appears earlier in the list. */
export function managerHostMachine(m: Manager, machines: readonly Machine[] = []): Machine | undefined {
  let legacyHost: Machine | undefined;
  for (const machine of machines) {
    if (machine.trust === "pending") continue;
    const match = managerHostMatch(m, machine);
    if (match === "uid") return machine;
    if (match === "host") legacyHost ??= machine;
  }
  return legacyHost;
}

export function managerHostName(m: Manager, machines?: readonly Machine[]): string | undefined {
  return managerHostMachine(m, machines)?.name?.trim() || m.host;
}
