// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n, type Lang } from "../../i18n";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { AgentsDirectory } from "./AgentsDirectory";

const drawn = vi.hoisted(() => [] as string[]);
vi.mock("../../ui/CodingAgentAvatar", async (original) => {
  const real = await original<typeof import("../../ui/CodingAgentAvatar")>();
  return {
    ...real,
    CodingAgentAvatar: (props: Parameters<typeof real.CodingAgentAvatar>[0]) => {
      drawn.push((props.session as Session).session_id);
      return real.CodingAgentAvatar(props);
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let prevLang: Lang;

const session = (over: Partial<Session>): Session => ({
  machine_id: "comp-a",
  session_id: "s1",
  title: "Inspect project layout",
  cwd: "/home/example/project",
  agent: "claude",
  status: "idle",
  state: "idle",
  updated_at: new Date().toISOString(),
  last_text: "Checked directory structure.",
  ...over,
});

beforeEach(async () => {
  prevLang = currentLanguage();
  await initI18n("en");
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}"))));
  Object.assign(getState(), {
    loaded: true,
    features: [],
    machines: [
      { id: "comp-a", name: "Workstation A", online: true },
      { id: "comp-b", name: "Laptop B", online: true },
    ],
    sessions: {},
    interactions: [],
    launches: {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { loaded: false, machines: [], sessions: {}, interactions: [] });
  vi.unstubAllGlobals();
  await initI18n(prevLang);
});

describe("AgentsDirectory", () => {
  it("pluralizes a single session as '1 session' and renders title, computer, state, last line, and pending approvals", () => {
    const s1 = session({
      session_id: "s1",
      title: "Inspect project layout",
      state: "needs_you",
      pending_interactions: 1,
      last_text: "Waiting to run find command.",
    });
    const ix: Interaction = {
      id: "ix-1",
      machine_id: "comp-a",
      session_id: "s1",
      kind: "permission",
      tool_name: "Bash",
      summary: "find ~/example-project -maxdepth 3",
    };
    Object.assign(getState(), { sessions: { "comp-a": [s1] }, interactions: [ix] });

    act(() => {
      root.render(
        <AgentsDirectory
          route={{ name: "agent-list" }}
          onNewAgent={() => {}}
          hiddenControl={<button type="button" data-testid="hidden-btn">Include hidden sessions</button>}
        />,
      );
    });

    expect(host.querySelector("[data-session-total]")?.textContent).toBe("1 session");
    expect(host.querySelector('[data-testid="hidden-btn"]')).not.toBeNull();
    const row = host.querySelector('[data-agent-directory-row="comp-a/s1"]')!;
    expect(row.textContent).toContain("Inspect project layout");
    expect(row.textContent).toContain("Workstation A");
    expect(row.textContent).toContain("find ~/example-project -maxdepth 3");
    expect(row.textContent).not.toContain(":  · ");
    expect(row.textContent).toContain("1 pending approval");
  });

  it("renders the latest-message line as plain text without Markdown marks while keeping paths and identifiers", () => {
    const markdown = [
      "`~/persona-test-hub` 顶层内容：",
      "- **两个安装包**：`persona-testhub-app` 和 `persona-testhub-link`",
      "- 配置见 `render_markdown` 与 snake_case_name",
    ].join("\n");
    const s1 = session({
      session_id: "md-1",
      title: "Inspect the test hub",
      state: "idle",
      status: "idle",
      last_text: markdown,
      updated_at: new Date(Date.now() - 60 * 60 * 1000).toISOString(),
    });
    Object.assign(getState(), { sessions: { "comp-a": [s1] }, interactions: [] });

    act(() => {
      root.render(<AgentsDirectory route={{ name: "agent-list" }} onNewAgent={() => {}} />);
    });

    const row = host.querySelector('[data-agent-directory-row="comp-a/md-1"]')!;
    const line = row.querySelector("p")!.textContent ?? "";
    expect(line).not.toContain("**");
    expect(line).not.toContain("`");
    expect(line).not.toContain("\n- ");
    expect(line).toContain("~/persona-test-hub");
    expect(line).toContain("两个安装包");
    expect(line).toContain("persona-testhub-app");
    // Underscores inside identifiers and paths are not emphasis marks.
    expect(line).toContain("render_markdown");
    expect(line).toContain("snake_case_name");
  });

  it("lists multiple sessions sorted by urgency and supports state filters", () => {
    const idle = session({ session_id: "idle-1", title: "Finished notes", machine_id: "comp-b", state: "idle" });
    const working = session({ session_id: "work-1", title: "Refactor API client", machine_id: "comp-b", state: "working", status: "working" });
    const needs = session({ session_id: "needs-1", title: "Approve test run", machine_id: "comp-a", state: "needs_you", pending_interactions: 2 });
    Object.assign(getState(), { sessions: { "comp-a": [needs], "comp-b": [idle, working] } });

    act(() => {
      root.render(<AgentsDirectory route={{ name: "agent-list" }} onNewAgent={() => {}} />);
    });

    expect(host.querySelector("[data-session-total]")?.textContent).toBe("3 sessions");
    const ids = [...host.querySelectorAll("[data-agent-directory-row]")].map((el) => el.getAttribute("data-agent-directory-row"));
    expect(ids).toEqual(["comp-a/needs-1", "comp-b/work-1", "comp-b/idle-1"]);
    expect(host.querySelector('[data-pending-approvals="2"]')?.textContent).toContain("2 pending approvals");

    const workingTab = host.querySelector<HTMLButtonElement>('[data-dir-filter="working"]')!;
    act(() => workingTab.click());
    const filteredIds = [...host.querySelectorAll("[data-agent-directory-row]")].map((el) => el.getAttribute("data-agent-directory-row"));
    expect(filteredIds).toEqual(["comp-b/work-1"]);
  });

  it("draws only the cards a push changed", () => {
    const rows = ["s1", "s2", "s3"].map((id, i) => session({ session_id: id, title: id, updated_at: new Date(Date.now() - (i + 1) * 60_000).toISOString() }));
    const draw = () => act(() => root.render(<AgentsDirectory route={{ name: "agent-list" }} onNewAgent={() => {}} />));
    Object.assign(getState(), { sessions: { "comp-a": rows } });
    drawn.length = 0;
    draw();
    expect(new Set(drawn)).toEqual(new Set(["s1", "s2", "s3"]));

    drawn.length = 0;
    Object.assign(getState(), { sessions: { "comp-a": [rows[0], { ...rows[1], last_text: "Wrote the summary." }, rows[2]] } });
    draw();
    expect(drawn).toEqual(["s2"]);
    expect(host.querySelector('[data-agent-directory-row="comp-a/s2"]')?.textContent).toContain("Wrote the summary.");

    // What a card shows from outside its session still reaches it.
    drawn.length = 0;
    Object.assign(getState(), { interactions: [{ id: "ix-3", machine_id: "comp-a", session_id: "s3", kind: "permission", tool_name: "Bash", summary: "make test" }] });
    draw();
    expect(new Set(drawn)).toEqual(new Set(["s3"]));
    expect(host.querySelector('[data-agent-directory-row="comp-a/s3"] [data-pending-approvals="1"]')).not.toBeNull();
    Object.assign(getState(), { machines: [{ id: "comp-a", name: "Renamed", online: true }] });
    draw();
    expect(host.querySelector('[data-agent-directory-row="comp-a/s1"]')?.textContent).toContain("Renamed");
  });

  it("keeps preview contrast at AA and avoids clipping todo pills or filter chips under large text", () => {
    const bare = session({
      session_id: "bare-1",
      title: "Wide card check",
      machine_id: "comp-a",
      state: "idle",
      todo: { id: "t1", title: "Long task badge title that should truncate cleanly on phones" },
    });
    Object.assign(getState(), { sessions: { "comp-a": [bare] } });

    act(() => {
      root.render(<AgentsDirectory route={{ name: "agent-list" }} onNewAgent={() => {}} />);
    });

    const filterBtn = host.querySelector<HTMLButtonElement>('[data-dir-filter="all"]')!;
    expect(filterBtn.className).toContain("min-h-7");
    const row = host.querySelector('[data-agent-directory-row="comp-a/bare-1"]')!;
    const preview = row.querySelector("p")!;
    expect(preview.className).not.toContain("text-ink-3/70");
    expect(preview.className).toContain("text-ink-3");
    const todoBadge = [...row.querySelectorAll("span")].find((el) => el.textContent?.includes("Long task badge title"))!;
    expect(todoBadge.className).toContain("inline-block");
    expect(todoBadge.className).toContain("max-w-full");
    expect(todoBadge.className).toContain("truncate");
  });
});
