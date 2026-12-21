// @vitest-environment jsdom
// The right-hand workspace's filing of panels under tabs (#30419, lib/workspace.ts).
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { closePanel, getPanel, getPanelHistory, openPanel, type Panel } from "./panel";
import { getState } from "./store";
import type { Session } from "./types";
import { conversationTasks } from "../views/chat/ConversationTasksPanel";
import { chatTasks, chooseSubject, chooseTab, closeTempTab, homeTab, openNewTab, openWorkerTab, pageOfRoute, pickPage, resetWorkspace, watchWorkspace, WORKSPACE_LAB_KEY, workspaceOf } from "./workspace";

const page = { mid: "m1", sid: "s1" };
const files: Panel = { kind: "files", mid: "m1", sid: "s1", cwd: "/code" };
const git: Panel = { kind: "git", mid: "m1", sid: "s1", cwd: "/code" };
const terminal: Panel = { kind: "terminal", mid: "m1", sid: "s1" };
const screen: Panel = { kind: "screen", mid: "m1" };
const link: Panel = { kind: "link", url: "https://example.com/doc" };
const file: Panel = { kind: "file", mid: "m1", path: "/code/a.ts" };
const blank: Panel = { kind: "new-tab", mid: "m1", sid: "s1" };
const own = (tab: string): Panel | undefined => (tab === "files" ? files : tab === "terminal" ? terminal : tab === "screen" ? screen : undefined);

beforeEach(() => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/s/m1/s1");
  Object.assign(getState(), { sessions: { m1: [{ machine_id: "m1", session_id: "s1", cwd: "/code" } as Session] } });
  closePanel();
  resetWorkspace();
  watchWorkspace();
});

afterEach(() => {
  closePanel();
  localStorage.removeItem(WORKSPACE_LAB_KEY);
  history.replaceState(null, "", "/");
});

describe("workspace", () => {
  it("is an Agent chat's page, a subagent link's parent", () => {
    expect(pageOfRoute({ name: "session", mid: "m1", sid: "s1" })).toEqual(page);
    expect(pageOfRoute({ name: "session", mid: "m1", sid: "s1@worker" })).toEqual(page);
    expect(pageOfRoute({ name: "tab", mid: "m1", space: "w1", slot: "w1:t1", sid: "s1" })).toEqual(page);
    expect(pageOfRoute({ name: "tab", mid: "m1", space: "w1", slot: "w1:t1" })).toBeNull();
    expect(pageOfRoute({ name: "agents" } as never)).toBeNull();
  });

  it("files a panel opened from outside under its kind's tab", () => {
    expect(homeTab(page, files)).toBe("files");
    expect(homeTab(page, git)).toBe("files");
    expect(homeTab(page, terminal)).toBe("terminal");
    expect(homeTab(page, screen)).toBe("screen");
    // the overview and a detail it opened (D3); the same detail opened from elsewhere is the temporary tab's
    expect(homeTab(page, { kind: "overview", mid: page.mid, sid: page.sid })).toBe("overview");
    expect(homeTab(page, { kind: "subagent", mid: page.mid, sid: page.sid, from: "overview" })).toBe("overview");
    expect(homeTab(page, { kind: "background", mid: page.mid, sid: page.sid, run: "r1", from: "overview" })).toBe("overview");
    expect(homeTab(page, { kind: "background", mid: page.mid, sid: page.sid, run: "r1" })).toBe("temp");
    expect(homeTab(page, { kind: "terminal", mid: "m1", sid: "other" })).toBe("temp");
    expect(homeTab(page, { kind: "screen", mid: "m2" })).toBe("temp");
    expect(homeTab(page, link)).toBe("temp");
    openPanel(files);
    expect(workspaceOf(page).active).toBe("files");
    openPanel(terminal, { push: false });
    expect(workspaceOf(page).active).toBe("terminal");
  });

  it("keeps one temporary tab, which the next one replaces", () => {
    openPanel(link);
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: link });
    openPanel(file, { push: false });
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: file });
  });

  it("keeps a panel drilled into in the tab it was opened from", () => {
    openPanel(files);
    openPanel(git, { push: true });
    expect(workspaceOf(page).active).toBe("files");
    openPanel(file, { push: true });
    expect(workspaceOf(page)).toMatchObject({ active: "files", temp: undefined });
  });

  it("puts each tab's panels and back stack back when it is chosen again", () => {
    openPanel(files);
    openPanel(file, { push: true });
    chooseTab(page, "terminal", terminal);
    expect(getPanel()).toEqual(terminal);
    expect(getPanelHistory()).toEqual([]);
    chooseTab(page, "files", files);
    expect(getPanel()).toEqual(file);
    expect(getPanelHistory()).toEqual([files]);
    expect(workspaceOf(page).active).toBe("files");
  });

  it("moves a terminal opened from inside another tab to its own tab", () => {
    const agent: Panel = { kind: "agent", mid: "m2", sid: "a1" };
    openPanel(agent);
    expect(workspaceOf(page).active).toBe("temp");
    openPanel(terminal, { push: true });
    expect(workspaceOf(page).active).toBe("terminal");
    expect(getPanelHistory()).toEqual([]);
    chooseTab(page, "temp");
    expect(getPanel()).toEqual(agent);
  });

  it("closes the temporary tab with the panel, and goes back to the last fixed tab when it is closed", () => {
    openPanel(files);
    openPanel(link, { push: false });
    closeTempTab(page, own, true);
    expect(getPanel()).toEqual(files);
    expect(workspaceOf(page)).toMatchObject({ active: "files", temp: undefined });
    openPanel(link, { push: false });
    closePanel();
    expect(workspaceOf(page)).toMatchObject({ active: "files", temp: undefined });
  });

  it("leaves a New tab when the temporary tab was all there was, and closes the panel when that closes (#35847)", () => {
    openPanel(link);
    closeTempTab(page, () => undefined, true);
    expect(getPanel()).toEqual(blank);
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: blank });
    closeTempTab(page, () => undefined, true);
    expect(getPanel()).toBeNull();
    expect(workspaceOf(page)).toMatchObject({ active: undefined, temp: undefined });
    // with the New tab's placement hidden, the panel closes at once, as before
    openPanel(link);
    closeTempTab(page, () => undefined, false);
    expect(getPanel()).toBeNull();
  });

  it("puts a New tab in the temporary tab's place, the other tabs kept as they were (#35847)", () => {
    openPanel(files);
    openPanel(file, { push: true });
    openPanel(link, { push: false });
    openNewTab(page);
    expect(getPanel()).toEqual(blank);
    expect(getPanelHistory()).toEqual([]);
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: blank });
    // a panel opened from outside replaces it, as it does any temporary tab
    openPanel(link, { push: false });
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: link });
    openNewTab(page);
    chooseTab(page, "files", files);
    expect(getPanel()).toEqual(file);
    // still there, to go back to
    expect(workspaceOf(page).temp).toEqual(blank);
  });

  it("shows the tab of a page chosen on the New tab as it was, or puts the page in the New tab's place (#35847)", () => {
    openPanel(files);
    openPanel(file, { push: true });
    openNewTab(page);
    pickPage(page, "files", files);
    expect(getPanel()).toEqual(file);
    expect(getPanelHistory()).toEqual([files]);
    expect(workspaceOf(page)).toMatchObject({ active: "files", temp: undefined });
    // a tab not shown yet opens its own page
    openNewTab(page);
    pickPage(page, "terminal", terminal);
    expect(getPanel()).toEqual(terminal);
    expect(workspaceOf(page)).toMatchObject({ active: "terminal", temp: undefined });
    // a page of no tab of its own takes the New tab's place
    const review: Panel = { kind: "review", mid: "m1", sid: "s1", cwd: "/code" };
    openNewTab(page);
    pickPage(page, "temp", review);
    expect(getPanel()).toEqual(review);
    expect(workspaceOf(page)).toMatchObject({ active: "temp", temp: review });
    // the temporary tab's × goes back to the last fixed tab, as before
    closeTempTab(page, own, true);
    expect(getPanel()).toEqual(terminal);
  });

  it("files nothing while the trial is off", () => {
    localStorage.removeItem(WORKSPACE_LAB_KEY);
    openPanel(link);
    expect(workspaceOf(page)).toMatchObject({ active: undefined, temp: undefined, held: [] });
  });

  // a Persona chat's workspace follows one of its Agents (D12)
  describe("beside a Persona chat", () => {
    const chat = { mid: "", sid: "", persona: true } as const;
    const task: Panel = { kind: "task", todo: "t1", manager: "home", agent: { mid: "m2", sid: "a1" } };
    const tasks: Panel = { kind: "conversation-tasks", mid: "hub", sid: "main", manager: "home" };
    beforeEach(() => {
      history.replaceState(null, "", "/persona");
      closePanel();
      resetWorkspace();
    });

    it("is the chat's page, and files its tasks, Agents, terminals and screens", () => {
      expect(pageOfRoute({ name: "persona" })).toEqual(chat);
      expect(pageOfRoute({ name: "persona", sid: "c7" })).toEqual({ mid: "", sid: "c7", persona: true });
      expect(homeTab(chat, tasks)).toBe("tasks");
      expect(homeTab(chat, task)).toBe("chat");
      expect(homeTab(chat, { kind: "agent", mid: "m2", sid: "a1" })).toBe("chat");
      expect(homeTab(chat, { kind: "terminal", mid: "m2", sid: "a1" })).toBe("terminal");
      for (const panel of [files, git]) {
        expect(homeTab(chat, panel)).toBe("files");
        expect(homeTab(chat, { ...panel, sid: "" })).toBe("temp");
      }
      expect(homeTab(chat, link)).toBe("temp");
    });

    it("resumes the worker's Files stack and treats a later Tasks click as explicit", () => {
      const start = { ...tasks, workspaceDefault: true };
      const worker = { mid: "m1", sid: "s1" };
      const chatPanel = { kind: "agent", ...worker } as const;
      openPanel(start);
      openWorkerTab(chat, worker, chatPanel);
      expect(getPanel()).toEqual(chatPanel);
      chooseTab(chat, "files", files);
      openPanel(git, { push: true });
      closePanel();
      openPanel(start);
      openWorkerTab(chat, worker, chatPanel);
      expect(getPanel()).toEqual(git);
      expect(getPanelHistory()).toEqual([files]);
      chooseTab(chat, "tasks", tasks);
      expect(getPanel()).toMatchObject({ kind: "conversation-tasks", workspaceDefault: false });
      chooseTab(chat, "chat");
      closePanel();
      openPanel(start);
      openWorkerTab(chat, worker, chatPanel);
      expect(getPanel()).toEqual(chatPanel);
    });

    it.each(["files", "git"] as const)("moves %s from a worker chat to Files and preserves the task", (kind) => {
      openPanel(task);
      const panel = { kind, mid: "m2", sid: "a1", cwd: "/trip" };
      openPanel(panel, { push: true });
      expect(workspaceOf(chat)).toMatchObject({ active: "files", subject: { todo: "t1", manager: "home", mid: "m2", sid: "a1" } });
      expect(getPanelHistory()).toEqual([]);
      chooseTab(chat, "chat");
      expect(getPanel()).toEqual(task);
      chooseTab(chat, "files");
      expect(getPanel()).toEqual(panel);
      openPanel(git, { push: false });
      expect(workspaceOf(chat).subject).toEqual({ mid: "m1", sid: "s1" });
    });

    it("pins the worker selected from Tasks and never reopens its Git panel for another task", () => {
      openPanel(tasks);
      const first = { mid: "m1", sid: "s1", todo: "t0", manager: "home" };
      chooseTab(chat, "files", files, first);
      openPanel(git, { push: true });
      expect(workspaceOf(chat).subject).toEqual(first);
      openPanel(task, { push: false });
      expect(workspaceOf(chat).held).not.toContain("files");
      const next: Panel = { kind: "files", mid: "m2", sid: "a1", cwd: "/trip" };
      chooseTab(chat, "files", next);
      expect(getPanel()).toEqual(next);
    });

    it.each([task, { kind: "agent", mid: "m2", sid: "a1" } as const])("opens the $kind selected in Tasks under Chat and forgets the previous worker's Git", (panel) => {
      openPanel(files);
      openPanel(git, { push: true });
      chooseTab(chat, "tasks", tasks);
      openPanel(panel, { push: true });
      expect(workspaceOf(chat)).toMatchObject({ active: "chat", subject: { mid: "m2", sid: "a1" } });
      expect(getPanelHistory()).toEqual([]);
      const next: Panel = { kind: "files", mid: "m2", sid: "a1", cwd: "/trip" };
      chooseTab(chat, "files", next);
      expect(getPanel()).toEqual(next);
      chooseTab(chat, "tasks");
      expect(getPanel()).toEqual(tasks);
      chooseTab(chat, "chat");
      expect(getPanel()).toEqual(panel);
    });

    it("drops the old worker's stacks and falls back to Chat when the new worker has no directory", () => {
      openPanel(task);
      chooseTab(chat, "terminal", { kind: "terminal", mid: "m2", sid: "a1" });
      chooseTab(chat, "files", { kind: "files", mid: "m2", sid: "a1", cwd: "/trip" });
      const next = { mid: "m3", sid: "b1" };
      chooseSubject(chat, next, (tab) => tab === "chat" ? { kind: "agent", ...next } : undefined);
      expect(workspaceOf(chat)).toMatchObject({ active: "chat", subject: next, held: ["chat"] });
      expect(getPanel()).toEqual({ kind: "agent", ...next });
    });

    it("follows the Agent of the task opened, and of its terminal", () => {
      openPanel(task);
      expect(workspaceOf(chat)).toMatchObject({ active: "chat", subject: { todo: "t1", manager: "home", mid: "m2", sid: "a1" } });
      openPanel({ kind: "terminal", mid: "m2", sid: "a1" }, { push: false });
      expect(workspaceOf(chat)).toMatchObject({ active: "terminal", subject: { todo: "t1", mid: "m2", sid: "a1" } });
      openPanel(tasks, { push: false });
      expect(workspaceOf(chat)).toMatchObject({ active: "tasks", subject: { todo: "t1" } });
    });

    it("stays on the tab shown when another Agent is chosen, and forgets the last Agent's panels", () => {
      openPanel(task);
      chooseTab(chat, "terminal", { kind: "terminal", mid: "m2", sid: "a1" });
      const next = { todo: "t2", manager: "home", mid: "m3", sid: "b1" };
      const own = (tab: string): Panel | undefined => tab === "terminal" ? { kind: "terminal", mid: "m3", sid: "b1" } : tab === "chat" ? { kind: "task", todo: "t2", manager: "home", agent: { mid: "m3", sid: "b1" } } : undefined;
      chooseSubject(chat, next, own);
      expect(getPanel()).toEqual({ kind: "terminal", mid: "m3", sid: "b1" });
      expect(workspaceOf(chat)).toMatchObject({ active: "terminal", subject: next });
      expect(workspaceOf(chat).held).not.toContain("chat");
      chooseTab(chat, "chat", own("chat"));
      expect(getPanel()).toEqual(own("chat"));
    });
  });

  it("lists a Persona chat's to-dos by the Tasks panel's rule", () => {
    const todos = [
      { id: "a", origin: "main", manager: "home" },
      { id: "b", origin: "other", supervision: { supervisor: "main" }, manager: "home" },
      { id: "c", origin: "main" },
      { id: "d", origin: "main", manager: "work" },
      { id: "e", origin: "other" },
    ] as unknown as Parameters<typeof conversationTasks>[0];
    for (const [sid, manager, fallback] of [["main", "home", "home"], ["main", "home", "work"], ["main", "work", "home"], ["other", "home", "home"]] as const) {
      expect(chatTasks(todos, sid, manager, fallback).map((x) => x.id)).toEqual(conversationTasks(todos, sid, manager, fallback).map((x) => x.id));
    }
  });
});

