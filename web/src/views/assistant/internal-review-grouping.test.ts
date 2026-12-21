import { describe, expect, it } from "vitest";
import { displayLines, type DisplayLine } from "../../lib/feed";
import { foldsMainChatBackground } from "../../lib/main-chat-fold";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { groupAssistantLines } from "./Handoff";

const at = (iso: string) => iso;
const reviewInput = (id: string, seq: number, ts: string, source: string): Item => ({
  id, seq, ts, role: "user", kind: "text", client_msg_id: `rev-${seq}`,
  // i18n-ignore: fixed canonical routed-card prompt marker
  text: `请审核这张内部卡片（${source}）。interaction_id=ix_${seq}`,
});
const answer = (id: string, seq: number, ts: string, text: string): Item => ({
  id, seq, ts, role: "assistant", kind: "text", text,
});

function reviewDisplay(id: string, source: string, extra: { user?: Record<string, unknown>; seg?: Record<string, unknown> } = {}): DisplayLine {
  const line = {
    kind: "segment" as const,
    id,
    live: false,
    seg: {
      id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [],
      user: { id: `${id}-u`, text: `请审核这张内部卡片（${source}）。`, images: [], contexts: [], ...(extra.user ?? {}) },
      ...extra.seg,
    },
  };
  return { kind: "chat", id, line: line as unknown as Extract<DisplayLine, { kind: "chat" }>["line"] };
}

function bgDisplay(id: string): DisplayLine {
  const line = {
    kind: "supervision" as const,
    id,
    live: false,
    foldCategory: "supervision" as const,
    lines: [],
  };
  return { kind: "chat", id, line: line as unknown as Extract<DisplayLine, { kind: "chat" }>["line"] };
}

const day = (id: string, date = "2026-12-11"): DisplayLine => ({ kind: "day", id, date: new Date(`${date}T00:00:00Z`) });

function kinds(grouped: ReturnType<typeof groupAssistantLines>) {
  return grouped.map((g) => {
    if (g.kind === "day") return g.id;
    if (g.kind === "background_group") {
      const reviews = g.lines.filter((l) => l.kind === "segment").length;
      const backgrounds = g.lines.filter((l) => l.kind === "supervision").length;
      return `group:${g.lines.length}:r${reviews}:s${backgrounds}`;
    }
    return g.kind;
  });
}

describe("groupAssistantLines internal-review eligibility", () => {
  it("does not aggregate reviews unless the host explicitly opts in (fold switch / Full log gate)", () => {
    const input = [reviewDisplay("a", "agent_permission"), reviewDisplay("b", "agent_permission")];
    expect(kinds(groupAssistantLines(input))).toEqual(["chat", "chat"]);
    expect(kinds(groupAssistantLines(input, { internalReviews: false }))).toEqual(["chat", "chat"]);
    expect(kinds(groupAssistantLines(input, { internalReviews: true }))).toEqual(["group:2:r2:s0"]);
  });

  it("keeps a single eligible review as one plain chat row with no group wrapper", () => {
    const grouped = groupAssistantLines([reviewDisplay("a", "agent_permission")], { internalReviews: true });
    expect(grouped).toHaveLength(1);
    expect(grouped[0]!.kind).toBe("chat");
  });

  it("excludes unanswered (emptyResponse) and interrupted/error-cut reviews so they keep standalone Retry/error rows", () => {
    const input = [
      reviewDisplay("done1", "agent_permission"),
      reviewDisplay("unanswered", "agent_permission", { seg: { emptyResponse: true } }),
      reviewDisplay("cut", "agent_question", { seg: { cut: true } }),
      reviewDisplay("done2", "agent_permission"),
    ];
    const grouped = groupAssistantLines(input, { internalReviews: true });
    // done1 alone (next is excluded) -> chat; unanswered + cut are plain chats; done2 alone -> chat; no group forms.
    expect(grouped.some((g) => g.kind === "background_group")).toBe(false);
    expect(kinds(grouped)).toEqual(["chat", "chat", "chat", "chat"]);
  });

  it("splits around a model apiError line so the error card keeps its own retry row", () => {
    const apiError: DisplayLine = {
      kind: "chat", id: "err1",
      line: { kind: "apiError", id: "err1", item: { id: "e1#0", seq: 9, role: "assistant", kind: "text", text: "API error" } as Item, info: { code: "x" } as never, count: 1 },
    };
    const grouped = groupAssistantLines([
      reviewDisplay("a", "agent_permission"),
      reviewDisplay("b", "agent_permission"),
      apiError,
      reviewDisplay("c", "agent_question"),
      reviewDisplay("d", "agent_question"),
    ], { internalReviews: true });
    expect(kinds(grouped)).toEqual(["group:2:r2:s0", "chat", "group:2:r2:s0"]);
    const middle = grouped[1]!;
    expect(middle.kind === "chat" && middle.line.kind).toBe("apiError");
  });

  it("excludes promoted-relay reviews even when aggregation is enabled", () => {
    const input = [
      reviewDisplay("a", "agent_permission", { user: { promotedRelay: true } }),
      reviewDisplay("b", "agent_permission"),
      reviewDisplay("c", "agent_permission"),
    ];
    const grouped = groupAssistantLines(input, { internalReviews: true });
    // a is promoted -> standalone chat; b+c group
    expect(kinds(grouped)).toEqual(["chat", "group:2:r2:s0"]);
  });
});

describe("groupAssistantLines failed-outbox anchors (P4)", () => {
  it("breaks the run before a later anchored review so the failed bubble stays ahead of it, not earlier reviews", () => {
    const input = [
      reviewDisplay("r1", "agent_permission"),
      reviewDisplay("r2", "agent_permission"),
      reviewDisplay("r3", "agent_permission"),
    ];
    const grouped = groupAssistantLines(input, { internalReviews: true, failedAnchorIds: new Set(["r2"]) });
    // r1 is alone -> plain chat; r2 (anchored, first of its run) + r3 form the group.
    expect(kinds(grouped)).toEqual(["chat", "group:2:r2:s0"]);
    const group = grouped.find((g) => g.kind === "background_group");
    expect(group?.kind === "background_group" && group.lines.map((l) => l.id)).toEqual(["r2", "r3"]);
  });

  it("keeps an anchor on the first member inside the group (its bubble correctly precedes the group)", () => {
    const input = [reviewDisplay("r1", "agent_permission"), reviewDisplay("r2", "agent_permission")];
    const grouped = groupAssistantLines(input, { internalReviews: true, failedAnchorIds: new Set(["r1"]) });
    expect(kinds(grouped)).toEqual(["group:2:r2:s0"]);
  });

  it("breaks a background run before an anchored later background member (B1 -> failed -> B2)", () => {
    const input = [bgDisplay("b1"), bgDisplay("b2")];
    const grouped = groupAssistantLines(input, { internalReviews: true, failedAnchorIds: new Set(["b2"]) });
    expect(kinds(grouped)).toEqual(["group:1:r0:s1", "group:1:r0:s1"]);
    expect(grouped.every((g) => g.kind !== "background_group" || g.lines.length === 1)).toBe(true);
  });
});

describe("groupAssistantLines unifies heterogeneous background rounds, server folds, and internal reviews (#35466)", () => {
  const opts = { internalReviews: true } as const;

  it("B R1 R2 -> one unified heterogeneous background group", () => {
    expect(kinds(groupAssistantLines([bgDisplay("b"), reviewDisplay("r1", "x"), reviewDisplay("r2", "x")], opts)))
      .toEqual(["group:3:r2:s1"]);
  });

  it("R1 B R2 -> one unified heterogeneous background group", () => {
    expect(kinds(groupAssistantLines([reviewDisplay("r1", "x"), bgDisplay("b"), reviewDisplay("r2", "x")], opts)))
      .toEqual(["group:3:r2:s1"]);
  });

  it("B1 B2 R1 -> one unified heterogeneous background group", () => {
    expect(kinds(groupAssistantLines([bgDisplay("b1"), bgDisplay("b2"), reviewDisplay("r1", "x")], opts)))
      .toEqual(["group:3:r1:s2"]);
  });

  it("B day R1 R2 -> bridges empty day divider into one unified background group", () => {
    expect(kinds(groupAssistantLines([bgDisplay("b"), day("day-12-11"), reviewDisplay("r1", "x"), reviewDisplay("r2", "x")], opts)))
      .toEqual(["group:3:r2:s1"]);
  });

  it("R1 day B -> bridges empty day divider into one unified background group", () => {
    expect(kinds(groupAssistantLines([reviewDisplay("r1", "x"), day("day-12-11"), bgDisplay("b")], opts)))
      .toEqual(["group:2:r1:s1"]);
  });

  it("bridges a day divider within a background run and drops tail empty day", () => {
    const grouped = groupAssistantLines([bgDisplay("b1"), day("day-12-11"), bgDisplay("b2")], opts);
    expect(kinds(grouped)).toEqual(["group:2:r0:s2"]);
  });

  it("merges server KindFold(scope='background') with live client rounds and internal reviews into one group", () => {
    const serverFold: DisplayLine = {
      kind: "chat",
      id: "bg-fold:1-50",
      line: {
        kind: "background_fold",
        id: "bg-fold:1-50",
        item: {
          id: "bg-fold:1-50",
          seq: 1,
          role: "system",
          kind: "fold",
          fold: {
            scope: "background",
            items: 80,
            tools: 12,
            thoughts: 3,
            through_seq: 50,
            rounds: 20,
            categories: [{ kind: "patrol", count: 20 }],
          },
        },
      },
    };
    const grouped = groupAssistantLines([serverFold, bgDisplay("b1"), reviewDisplay("r1", "x")], opts);
    expect(grouped).toHaveLength(1);
    expect(grouped[0]!.kind).toBe("background_group");
    if (grouped[0]!.kind === "background_group") {
      expect(grouped[0]!.lines).toHaveLength(3);
      expect(grouped[0]!.entries?.map((e) => e.kind)).toEqual(["server_fold", "chat", "chat"]);
    }
  });
});

describe("groupAssistantLines blockedReviewIds (P2 projection marker loss)", () => {
  it("keeps a host-blocked review standalone even when it looks clean to the predicate", () => {
    const grouped = groupAssistantLines(
      [reviewDisplay("a", "agent_permission"), reviewDisplay("b", "agent_permission")],
      { internalReviews: true, blockedReviewIds: new Set(["b"]) },
    );
    // b is blocked so it is not a fold member; a is a lone review -> both stay plain chat rows.
    expect(kinds(grouped)).toEqual(["chat", "chat"]);
  });
});

describe("fold switches and Full log eligibility (P3)", () => {
  it("the main gate needs background plus push grading; fullLog suppresses the direction fold", () => {
    expect(foldsMainChatBackground({ isMain: true, foldBackground: true, pushGrading: true })).toBe(true);
    expect(foldsMainChatBackground({ isMain: true, foldBackground: true, pushGrading: false })).toBe(false);
    expect(foldsMainChatBackground({ isMain: true, foldBackground: false, pushGrading: true })).toBe(false);
  });

  it("real chatLines in the session-temporary full log keep routed reviews as top-level segments and do not aggregate under the gate", () => {
    const items: Item[] = [
      reviewInput("r1-u#0", 1, at("2026-12-11T09:00:00Z"), "agent_permission"),
      answer("r1-a#0", 2, at("2026-12-11T09:00:05Z"), "One."),
      reviewInput("r2-u#0", 3, at("2026-12-11T09:10:00Z"), "agent_permission"),
      answer("r2-a#0", 4, at("2026-12-11T09:10:05Z"), "Two."),
    ];
    // Full log: no supervision wrapping, every exchange stays a top-level segment.
    const lines = chatLines(items, { main: false, background: true, fullLog: true });
    expect(lines.every((l) => l.kind === "segment")).toBe(true);
    const disp = displayLines(lines, []);
    // ChatView computes inlineBackgroundFold=false in Full log and passes internalReviews:false.
    const grouped = groupAssistantLines(disp, { internalReviews: false });
    expect(grouped.filter((g) => g.kind === "background_group")).toHaveLength(0);
    expect(grouped.filter((g) => g.kind === "chat")).toHaveLength(2);
  });

  it("real supervision-provenance card reviews travel the existing background fold path, not the segment-review path", () => {
    const items: Item[] = [
      {
        id: "s1-u#0", seq: 1, ts: at("2026-12-11T09:00:00Z"), role: "user", kind: "text", source: { kind: "supervision" },
        // i18n-ignore: canonical supervision marker plus routed-card prompt
        text: '📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\n请审核这张内部卡片（agent_permission）。\nInspect fictional task.',
      },
      { id: "s1-tu#0", seq: 2, ts: at("2026-12-11T09:00:02Z"), role: "assistant", kind: "tool_use", tool_use_id: "c1", tool_name: "Read", tool_input: { file_path: "/tmp/fictional.txt" } },
      { id: "s1-tr#0", seq: 3, ts: at("2026-12-11T09:00:03Z"), role: "user", kind: "tool_result", tool_use_id: "c1", text: "ok" },
      answer("s1-a#0", 4, at("2026-12-11T09:00:10Z"), "Reviewed one."),
      {
        id: "s2-u#0", seq: 5, ts: at("2026-12-11T09:20:00Z"), role: "user", kind: "text", source: { kind: "supervision" },
        // i18n-ignore: canonical supervision marker plus routed-card prompt
        text: '📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\n请审核这张内部卡片（agent_permission）。\nInspect fictional task.',
      },
      { id: "s2-tu#0", seq: 6, ts: at("2026-12-11T09:20:02Z"), role: "assistant", kind: "tool_use", tool_use_id: "c2", tool_name: "Read", tool_input: { file_path: "/tmp/fictional2.txt" } },
      { id: "s2-tr#0", seq: 7, ts: at("2026-12-11T09:20:03Z"), role: "user", kind: "tool_result", tool_use_id: "c2", text: "ok" },
      answer("s2-a#0", 8, at("2026-12-11T09:20:10Z"), "Reviewed two."),
    ];
    const lines = chatLines(items, { main: true, background: true, pushGrading: true });
    // Real supervision provenance is projected as supervision rounds, never bare segments.
    expect(lines.some((l) => l.kind === "supervision" && l.foldCategory !== undefined)).toBe(true);
    const disp = displayLines(lines, []);
    const grouped = groupAssistantLines(disp, { internalReviews: true });
    const bg = grouped.filter((g) => g.kind === "background_group");
    expect(bg.length).toBeGreaterThan(0);
    for (const g of bg) {
      if (g.kind === "background_group") expect(g.lines.every((l) => l.kind === "supervision")).toBe(true);
    }
  });
});

describe("day bridging within the unified review group", () => {
  it("bridges a day divider between reviews and keeps the divider for following owner content", () => {
    const items: Item[] = [
      reviewInput("r1-u#0", 1, at("2026-12-10T09:00:00Z"), "agent_permission"),
      answer("r1-a#0", 2, at("2026-12-10T09:00:05Z"), "One."),
      reviewInput("r2-u#0", 3, at("2026-12-11T09:00:00Z"), "agent_permission"),
      answer("r2-a#0", 4, at("2026-12-11T09:00:05Z"), "Two."),
      { id: "u3#0", seq: 5, ts: at("2026-12-11T10:00:00Z"), role: "user", kind: "text", text: "Owner question." },
      answer("a3#0", 6, at("2026-12-11T10:00:10Z"), "Owner answer."),
    ];
    const grouped = groupAssistantLines(displayLines(chatLines(items, { main: true }), []), { internalReviews: true });
    expect(kinds(grouped)).toEqual(["day-2026-12-10", "group:2:r2:s0", "day-2026-12-11", "chat"]);
  });
});
