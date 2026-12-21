// Settings › Managers and Machines co-located manager helpers, kept outside lib/managers.ts so the
// first screen only carries the roster read/switch path (src/startup-preload.ts FIRST_SCREEN_BUDGET).
import { t } from "../i18n";
import { api, ApiError, enc, errorText } from "./api";
import {
  managerHostMatch,
  managerHostName,
  managerOrder,
  type InstallCode,
  type Manager,
  type ManagerList,
} from "./managers";
import type { Machine } from "./types";

export const createManager = (name: string) => api<InstallCode & { manager: Manager }>("/managers", { method: "POST", json: { name } });
export const newInstallCode = (id: string) => api<InstallCode>(`/managers/${enc(id)}/code`, { method: "POST" });
export const renameManager = (id: string, name: string) => api<{ manager: Manager }>(`/managers/${enc(id)}`, { method: "PATCH", json: { name } });
export const makeDefault = (id: string) => api<{ manager: Manager }>(`/managers/${enc(id)}`, { method: "PATCH", json: { default: true } });
/** Keeps the built-in assistant out of the switcher while it is not used, or shows it again (#9055). */
export const hideManager = (id: string, hide: boolean) => api<{ manager: Manager }>(`/managers/${enc(id)}`, { method: "PATCH", json: { hide } });
export const deleteManager = (id: string) => api<{ ok: boolean }>(`/managers/${enc(id)}`, { method: "DELETE" });

/**
 * A new install code for manager id. A never-installed one (`fresh`) whose code ran out is gone from the hub's roster
 * (`404 no_manager`, #5564): it is made again with the same name, and the answer says the new id.
 */
export async function renewCode(id: string, name: string, fresh: boolean): Promise<{ id: string; code: InstallCode }> {
  try {
    return { id, code: await newInstallCode(id) };
  } catch (e) {
    if (!fresh || !(e instanceof ApiError) || e.status !== 404 || e.code !== "no_manager") throw e;
    const made = await createManager(name);
    return { id: made.manager.id, code: made };
  }
}

/** Names are 1–40 characters (hub/managers.go managerName). */
export const NAME_MAX = 40;

export function validName(name: string): boolean {
  const n = [...name.trim()].length;
  return n > 0 && n <= NAME_MAX;
}

const OS: Record<string, string> = { darwin: "macOS", linux: "Linux", windows: "Windows" };

/** How it runs, in plain words. */
export function deployText(m: Pick<Manager, "builtin" | "deploy">): string {
  if (m.builtin || m.deploy === "child") return t("settings-managers.deploy_hub");
  switch (m.deploy) {
    case undefined:
    case "":
      return "";
    case "service":
    case "systemd":
    case "launchd":
      return t("settings-managers.deploy_service");
    case "docker":
    case "container":
      return t("settings-managers.deploy_container");
    case "external":
      return t("settings-managers.deploy_external");
    default:
      return m.deploy;
  }
}

/** Where it runs: host · OS · how. Empty for one not installed yet. */
export function whereText(m: Manager, machines?: readonly Machine[]): string {
  const os = m.os ? (OS[m.os] ?? m.os) : "";
  return [managerHostName(m, machines), os, deployText(m)].filter(Boolean).join(" · ");
}

/** Why Delete is off for it, or "" when it can be removed. */
export function deleteBlocked(m: Manager): string {
  if (m.builtin) return t("settings-managers.delete_builtin");
  if (m.default) return t("settings-managers.delete_default");
  return "";
}

/** A failed change, in plain words. */
export function managerError(e: unknown): string {
  if (e instanceof ApiError) {
    switch (e.code) {
      case "default_manager":
        return t("settings-managers.err_default");
      case "builtin_manager":
        return t("settings-managers.err_builtin");
      case "no_manager":
        return t("settings-managers.err_gone");
      case "installing":
        return t("settings-managers.err_installing");
    }
    if (e.status === 400) return t("settings-managers.err_name");
    if (e.status === 403) return t("settings-managers.err_forbidden");
  }
  return errorText(e);
}

type HostMachine = { id: string; hostname?: string; host?: string; machine_uid?: string };

/** Installed managers hosted on `machine`, in display order (default first). Matches by `machine_uid` when both carry
 *  one (never falling back to `host` when two distinct UIDs disagree), and falls back safely to case-insensitive host
 *  matching for older managers or hubs (#14964). */
export function hostedManagersForMachine(
  roster: ManagerList | null,
  machine: HostMachine,
): Manager[] {
  return roster ? managerOrder(roster).filter((m) => managerHostMatch(m, machine)) : [];
}

const NON_COMPARABLE_VERSION = new Set(["", "dev", "unknown"]);
const BUILD_STAMP = /-(\d{12})$/;
const SEMVER = /^v?(\d+)\.(\d+)\.(\d+)/;

/** Whether an online hosted manager is running an older/different version behind the computer's node version.
 *  Comparable build timestamps (`-YYYYMMDDHHMM`) and semver triples flag lag only when the manager is older. */
export function managerVersionLag(manager: Pick<Manager, "online" | "version">, nodeVersion: string | undefined): boolean {
  if (!manager.online) return false;
  const mv = manager.version?.trim() ?? "";
  const nv = nodeVersion?.trim() ?? "";
  if (NON_COMPARABLE_VERSION.has(mv.toLowerCase()) || NON_COMPARABLE_VERSION.has(nv.toLowerCase())) return false;
  if (mv === nv) return false;
  const ms = BUILD_STAMP.exec(mv);
  const ns = BUILD_STAMP.exec(nv);
  if (ms && ns) return ms[1]! < ns[1]!;
  const mvSem = SEMVER.exec(mv);
  const nvSem = SEMVER.exec(nv);
  if (mvSem && nvSem) {
    for (let i = 1; i <= 3; i++) {
      const diff = Number(mvSem[i]) - Number(nvSem[i]);
      if (diff !== 0) return diff < 0;
    }
  }
  return true;
}

export type HostedManagerAttention = "pending_restart" | "version_lag" | null;

/** Attention state for a co-located manager: explicit `pending_restart` takes priority over version lag. */
export function hostedManagerAttention(
  manager: Pick<Manager, "online" | "version" | "pending_restart">,
  nodeVersion: string | undefined,
): HostedManagerAttention {
  if (manager.pending_restart) return "pending_restart";
  if (managerVersionLag(manager, nodeVersion)) return "version_lag";
  return null;
}
