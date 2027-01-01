import { beforeEach, expect, it } from "vitest";
import { buildRepoMachineTree, repositorySearchText, sessionWorkspace } from "./agent-repos";
import type { Machine, Session } from "./types";
import type { HostWorkspace } from "./workspace-catalog";

const machines: Machine[] = [{ id: "m", name: "Computer", online: true }];
const reads = { cwd: 0, machine_id: 0 };
/** A workspace that counts how often its folder and its computer are read. */
const workspace = (id: string, cwd: string): HostWorkspace => {
  const w: HostWorkspace = { id, machine_id: "m", source: "directory", source_id: id, title: id, cwd };
  for (const k of ["cwd", "machine_id"] as const) {
    const value = w[k];
    Object.defineProperty(w, k, { enumerable: true, get: () => (reads[k]++, value) });
  }
  return w;
};
const agents = (n: number, cwd: string): Session[] => Array.from({ length: n }, (_, i) => ({ session_id: `${cwd}-${i}`, machine_id: "m", title: `Agent ${i}`, cwd, state: "idle", status: "idle" }));
const catalog = () => [workspace("app", "/code/app/"), workspace("web", "/code/app/./web"), workspace("lib", "/code/lib"), workspace("none", "")];
const tree = (sessions: Session[], workspaces: HostWorkspace[], navigationSessions = sessions) =>
  buildRepoMachineTree(sessions, machines, { owner: "o", manager: "", workspaces, navigationSessions }).flatMap((m) => m.repos.flatMap((r) => r.worktrees));
beforeEach(() => { reads.cwd = reads.machine_id = 0; });

it("reads a workspace's folder once however many Agents are matched against it", () => {
  const workspaces = catalog(), all = [...agents(20, "/code/app/web/src"), ...agents(20, "/code/app"), ...agents(20, "/elsewhere")];
  const match = () => all.map((s) => repositorySearchText(s, { workspaces, manager: "" }));
  const first = match();
  expect(reads.cwd).toBe(workspaces.length);
  expect(match()).toEqual(first);
  expect(reads.cwd).toBe(workspaces.length);
  expect([first[0], first[20], first[40]]).toEqual(["web", "app", ""]);
});

it("reads a changed workspace again", () => {
  const workspaces = catalog(), [s] = agents(1, "/code/lib/src");
  expect(sessionWorkspace(s, workspaces)?.id).toBe("lib");
  const moved = [workspaces[0], workspaces[1], workspace("lib", "/code/other")];
  expect(sessionWorkspace(s, moved)).toBeUndefined();
  expect(sessionWorkspace({ ...s, cwd: "/code/other" }, moved)).toBe(moved[2]);

  const placed = (catalog: HostWorkspace[]) => tree([s], catalog).flatMap((w) => (w.workspace ? [...w.sessions, ...w.directSessions!] : []));
  expect(placed(workspaces)).toEqual([s, s]);
  expect(placed(moved)).toEqual([]);
});

it("places an Agent of both lists once, and one only in the navigation list as well", () => {
  const cost = (n: number) => {
    // None of them is in "lib": each look at it is one Agent being placed.
    const [app, web, lib] = catalog(), plain = [app, web].map((w) => ({ ...w }));
    const all = [...agents(n, "/code/app"), ...agents(n, "/elsewhere")];
    reads.machine_id = 0;
    tree(all, [...plain, lib]);
    return reads.machine_id;
  };
  expect(cost(20) - cost(10)).toBeLessThanOrEqual(20);

  const drawn = agents(2, "/code/app"), pinned = agents(1, "/code/app/web");
  const rows = tree(drawn, catalog(), [...drawn, ...pinned]);
  const of = (id: string) => rows.find((w) => w.workspace?.id === id);
  expect([of("app")?.sessions, of("app")?.directSessions]).toEqual([drawn, drawn]);
  expect([of("web")?.sessions, of("web")?.directSessions]).toEqual([[], pinned]);
});
