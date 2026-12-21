// @vitest-environment jsdom
// A blocked round on the task page (#25490, #25534): its answer was recorded and the Agent's computer refused it, so the
// card says the answer it kept and offers only to send it again, Later, and Don't handle, which hands the answer to the
// supervisor through the asks route's decline.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse } from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { TaskDetailView } from "./TaskDetailView";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};

const asked = "2026-12-05T01:00:00Z";
const roster = { default: "assistant", managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true, tasks_decision_later_v1: true }] };
let host: HTMLDivElement;
let root: Root;
let posts: { path: string; body: unknown }[];

beforeEach(() => {
  clearTaskCache();
  settleRosterDefault();
  setRoster(roster);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  posts = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  vi.unstubAllGlobals();
});

async function render(ask?: TaskDetailsResponse["task"]["ask"]) {
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, location.origin);
    if (url.pathname === "/api/v1/managers") return Response.json(roster);
    if (init?.method === "POST") {
      posts.push({ path: url.pathname, body: JSON.parse(String(init.body)) });
      return Response.json({ ask: `todo:decision@${asked}`, outcome: "answered", delivered: "none" });
    }
    if (url.pathname === "/api/v1/tasks/todo_b1") {
      const detail: TaskDetailsResponse = {
        task: {
          id: taskID("todo_b1"), manager: taskManagerID("assistant"), title: "Book the ryokan", notes: "", phase: "needs_you",
          created_at: asked, updated_at: asked, done_at: null, quiet: false, agents: [],
          ask: ask ?? { outcome: "decide", verdict: "Which ryokan?", recommend: "Ryokan Hanami", asked_at: asked, delivery: "blocked", chosen: "Kaede",
            options: [{ label: "Ryokan Hanami", leads_to: "" }, { label: "Kaede", leads_to: "" }] },
        } as TaskDetailsResponse["task"],
        criteria: [], rounds: [], decisions: [], links: [], gates: [], handoffs: [],
      };
      return Response.json(detail);
    }
    if (url.pathname === "/api/v1/tasks/todo_b1/timeline") return Response.json({ id: "todo_b1", manager: "assistant", events: [] });
    return Response.json({});
  }));
  act(() => root.render(<TaskDetailView taskId="todo_b1" manager="assistant" canWrite />));
  await flush();
}

const card = () => host.querySelector<HTMLElement>('[data-testid="task-ask-card"]')!;
const button = (label: string) => [...card().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);

it("sends the execution permission shown on a pending task with the specific ask answer", async () => {
  await render({
    outcome: "decide", verdict: "Begin fixes?", asked_at: asked,
    options: [
      { label: "Start fixes", leads_to: "Local changes only", grants_execute: true,
        execution_permission: { mode: "auto", source: "agent", allowed_modes: ["auto"], revision: "v2" } },
      { label: "Keep report", leads_to: "" },
    ],
  });
  expect(card().querySelector("[data-execution-permission]")?.textContent).toContain("Local changes only");
  await act(async () => button("Start fixes")!.click());
  await flush();
  expect(posts).toEqual([{
    path: `/api/v1/tasks/todo_b1/asks/${encodeURIComponent(`todo:decision@${asked}`)}/answer`,
    body: { option: "Start fixes", execution_mode: "auto", execution_revision: "v2" },
  }]);
});

describe("a blocked round on the task page", () => {
  it("says the answer it kept and offers only Send again, Later and Don't handle", async () => {
    await render();
    expect(card().querySelector("[data-ask-kept]")?.textContent).toContain(t("todos.ask_blocked", { option: "Kaede" }));
    expect([...card().querySelectorAll("button")].map((b) => b.textContent)).toEqual([t("todos.ask_resend"), t("tasks-core.ask_dismiss"), t("assistant-task-actions.later")]);
    expect(card().querySelector("input")).toBeNull();
  });

  it("sends the kept answer again, and Don't handle declines through the asks route", async () => {
    await render();
    await act(async () => button(t("todos.ask_resend"))!.click());
    await flush();
    await act(async () => button(t("tasks-core.ask_dismiss"))!.click());
    await flush();
    const ask = `/api/v1/tasks/todo_b1/asks/${encodeURIComponent(`todo:decision@${asked}`)}/answer`;
    expect(posts).toEqual([{ path: ask, body: { option: "Kaede" } }, { path: ask, body: { outcome: "decline" } }]);
  });
});
