// A row's texts lose their Markdown once, however many keys are typed in Cmd+K, and are read anew when its preview changes.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
const stripped = vi.hoisted(() => ({ texts: [] as string[] }));
vi.mock("./plain-markdown", async (original) => {
  const real = await original<typeof import("./plain-markdown")>();
  return { ...real, plainMarkdown: (md: string) => { stripped.texts.push(md); return real.plainMarkdown(md); } };
});
import { initI18n } from "../i18n";
import { matchesSearchScope, scopeHaystacks, type EvalContext } from "./agent-chatlist-filter";
import { agentSearchHit } from "./agent-search";
import { NO_PINS } from "./pins";
import type { Session } from "./types";

const NOW = Date.parse("2026-11-09T12:00:00Z");
const ctx: EvalContext = { machines: [], pins: NO_PINS, interactions: [], now: NOW };
const session = (id: string, patch: Partial<Session> = {}) => ({ machine_id: "m", session_id: id, title: `Session ${id}`, cwd: "/work", status: "idle", agent: "codex", ...patch }) as Session;
const agentText = (s: Session) => scopeHaystacks(s, "all", ctx).find((h) => h.role === "agent")!.text;

beforeEach(() => { stripped.texts = []; });
afterEach(() => { vi.useRealTimers(); });

it("strips each text once over a whole word typed, and builds the prose only for the scopes that read it", () => {
  const rows = Array.from({ length: 20 }, (_, i) => session(`s${i}`, { last_text: `Fixed the **palette** in \`row-${i}.ts\`` }));
  for (const query of ["p", "pa", "pal", "pale", "palet", "palett", "palette"]) {
    for (const row of rows) expect(agentSearchHit(row, query, ctx).score).toBe(40);
  }
  expect(stripped.texts).toHaveLength(rows.length);
  stripped.texts = [];
  for (const scope of ["title", "user", "errors"] as const) matchesSearchScope(rows[0], ["palette"], scope, ctx);
  expect(stripped.texts).toEqual([]);
  expect(matchesSearchScope(rows[0], ["palette"], "assistant", ctx)).toBe(true);
});

it("gives equal texts of two sessions, a replaced row and a row without words what each says", () => {
  const a = session("a", { last_text: "**One** thing" }), b = session("b", { last_text: "**One** thing" }), none = session("c");
  expect(agentText(a)).toContain("One thing");
  expect(agentText(b)).toContain("One thing");
  const next = { ...a, last_text: "*Another* thing" };
  expect(agentText(next)).toContain("Another thing");
  expect(agentText(next)).not.toContain("One");
  expect(agentText(none)).not.toContain("undefined");
});

it("follows a preview that changes with the clock and the language while the session stays the same", async () => {
  vi.useFakeTimers({ now: NOW, toFake: ["Date"] });
  const s = session("limited", { state: "idle", turn_error: "usage limit", turn_error_kind: "usage_limit", turn_error_resets_at: new Date(NOW + 3_600_000).toISOString(), last_text: "**Last** words" });
  await initI18n("en");
  const english = agentText(s);
  expect(english).toContain("Last words"); // searched beside the preview shown instead of them
  await initI18n("zh-Hans");
  const chinese = agentText(s);
  expect(chinese).not.toBe(english);
  vi.setSystemTime(NOW + 7_200_000);
  expect(agentText(s)).not.toBe(chinese);
  expect(agentText(s)).toContain("Last words");
});
