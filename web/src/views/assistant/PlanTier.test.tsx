// @vitest-environment jsdom
// The plan card says what each task runs on (#2225): a task on an Agent preset shows the preset, not "Default model"; an
// explicit model still wins.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import type { PlanTask, TaskPlan } from "../../lib/feed";

const { getState } = await import("../../lib/store");
const { PlanCard } = await import("./Tasks");
const { forgetProviderNames } = await import("../../lib/provider-names");
beforeAll(() => loadPages(), 60_000);

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };
const task = (o: Partial<PlanTask> = {}): PlanTask => ({ title: "补测试", prompt: "补", machine: "m1", cwd: "/w", ...o });
const plan = (tasks: PlanTask[]): TaskPlan => ({ id: "p1", conversation: "c1", state: "open", tasks });
const render = async (...plans: TaskPlan[]) => {
  await act(async () => root.render(plans.map((p) => <PlanCard key={p.id} plan={p} />)));
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const modelConfig = (name = "我的中转 站") => Response.json({ providers: [{ id: "launcher.team-relay", name, kind: "launcher" }] });
const fetchMock = vi.fn(async (_url: string) => modelConfig());
const modelConfigRequests = () => fetchMock.mock.calls.filter(([url]) => url.endsWith("/model-config"));

beforeEach(() => {
  fetchMock.mockReset();
  vi.stubGlobal("fetch", fetchMock);
  seed({ machines: [{ id: "m1", name: "工作机" }] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  seed(before);
  vi.unstubAllGlobals();
  forgetProviderNames();
});

it("names the explicit tool approval mode, preserving inherited and read-only task labels", async () => {
  await render(plan([
    task({ permission: "default" }),
    task({ title: "重构", permission: "auto" }),
    task({ title: "记录" }),
    task({ title: "审查", readonly: true, permission: "bypassPermissions" }),
  ]));
  expect(host.textContent).toContain("逐项确认");
  expect(host.textContent).toContain("自动审批");
  expect(host.textContent).toContain("默认权限");
  expect(host.textContent).toContain("已要求只读");
  expect(host.textContent).not.toContain("完全访问");
});

it("shows presets, explicit models and plain Claude without reading provider names", async () => {
  await render(plan([
    task({ tier: "review" }),
    task({ title: "重构", tier: "review", launcher: "team-relay", model: "gw/model-x" }),
    task({ title: "文档" }),
    task({ title: "审查", launcher: "claude" }),
  ]));
  const text = host.textContent ?? "";
  expect(text).toContain("预设 review");
  expect(text).toContain("gw/model-x");
  expect(text).toContain("默认模型");
  expect(text).toContain("Claude Code");
  expect(modelConfigRequests()).toHaveLength(0);
  await act(async () => forgetProviderNames());
  expect(modelConfigRequests()).toHaveLength(0);
});

it("shares provider names across cards and keeps the launch ID in each named chip's tooltip", async () => {
  await render(
    plan([task({ launcher: "team-relay", tier: "review" }), task({ title: "文档", launcher: "cc_glm" })]),
    { ...plan([task({ launcher: "team-relay" })]), id: "p2" },
  );
  const names = () => [...host.querySelectorAll('[title="team-relay"]')].map((c) => c.textContent);
  expect(names()).toEqual(["我的中转 站 · 预设 review", "我的中转 站"]);
  const alias = [...host.querySelectorAll("span.rounded-full")].find((c) => c.textContent === "cc_glm");
  expect(alias?.getAttribute("title")).toBeNull();
  expect(modelConfigRequests()).toHaveLength(1);

  fetchMock.mockImplementationOnce(async () => modelConfig("新的中转站"));
  await act(async () => forgetProviderNames());
  expect(names()).toEqual(["新的中转站 · 预设 review", "新的中转站"]);
  expect(modelConfigRequests()).toHaveLength(2);
});

it("keeps the launcher ID and the plan controls available during a slow or failed name read", async () => {
  let respond!: (response: Response) => void;
  fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => { respond = resolve; }));
  await render(plan([task({ launcher: "team-relay" })]));
  const start = host.querySelector<HTMLButtonElement>('[data-plan-actions] [data-testid="plan-primary"]');
  const remember = host.querySelector<HTMLInputElement>('input[type="checkbox"]');
  expect(modelConfigRequests()).toHaveLength(1);
  expect(host.textContent).toContain("team-relay");
  expect(start?.disabled).toBe(false);
  await act(async () => remember!.click());
  expect(remember?.checked).toBe(true);

  await act(async () => respond(new Response(null, { status: 404 })));
  expect(host.textContent).toContain("team-relay");
  expect(start?.disabled).toBe(false);
  expect(remember?.checked).toBe(true);
});

it("renders the dispatch reason under why, and hides it for reason=only or absent dispatch", async () => {
  await render(plan([
    task({ title: "无 dispatch", why: "原因 A" }),
    task({ title: "单候选", why: "原因 B", dispatch: { tier: "dev", candidate: 0, of: 1, reason: "only" } }),
    task({
      title: "按打分选",
      why: "原因 C",
      dispatch: {
        tier: "dev",
        candidate: 1,
        of: 3,
        launcher: "example-b",
        model: "model-b",
        reason: "score",
        args: { minutes: 18, first_pass: 60, headroom: 34 },
      },
    }),
    task({ title: "沿用上次", dispatch: { tier: "dev", candidate: 0, of: 2, reason: "kept" } }),
    task({ title: "全部超配速", dispatch: { tier: "dev", candidate: 0, of: 2, reason: "over_pace" } }),
  ]));
  const lines = [...host.querySelectorAll<HTMLElement>('[data-testid="plan-task-dispatch"]')].map((el) => el.textContent);
  expect(lines).toHaveLength(3);
  expect(lines[0]).toContain("dev");
  expect(lines[0]).toContain("第 2 候选"); // candidate index 1 (0-based) is the second candidate
  expect(lines[0]).toContain("18");
  expect(lines[0]).toContain("60%");
  expect(lines[0]).toContain("34%");
  expect(lines[1]).toContain("沿用");
  expect(lines[2]).toContain("超出配额速率");
});
