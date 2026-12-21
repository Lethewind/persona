import { describe, expect, it } from "vitest";
import { reconcileHistoryTail } from "./transcript-reconcile";
import type { Item, ItemsPage } from "./types";

const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({
  id,
  seq,
  role,
  kind: "text",
  text,
});

const emptyExpanded = new Map<string, Item["fold"]>();

describe("reconcileHistoryTail", () => {
  it("preserves earlier loaded pages and hasMore across live-tail graduation with shrunk seqs", () => {
    const prevItems: Item[] = [
      item("u1#0", 1, "old prompt", "user"),
      item("a1#0", 2, "old answer"),
      item("u2#0", 10, "turn 2 prompt", "user"),
      item("a2#0", 11, "turn 2 answer"),
      // Active synthetic turn pushed live (seqs 12..15) before graduation.
      item("u3#0", 12, "live prompt", "user"),
      item("t3#0", 13, "synthetic step 1"),
      item("t3#1", 14, "synthetic step 2"),
      item("a3#0", 15, "live answer"),
    ];
    // Graduated page starts at seq 10 (overlaps committed seq 10..11) and compacts tail to seq 12..13.
    const page: ItemsPage = {
      history: "agy:h2",
      has_more: true,
      to_seq: 13,
      items: [
        item("u2#0", 10, "turn 2 prompt", "user"),
        item("a2#0", 11, "turn 2 answer"),
        item("u3#0", 12, "live prompt", "user"),
        item("a3#0", 13, "graduated answer"),
      ],
    };

    const res = reconcileHistoryTail({
      prevItems,
      prevHistory: "agy:h1",
      prevCommittedToSeq: 11,
      prevHasMore: true,
      expanded: emptyExpanded,
      page,
      pushes: [],
    });

    expect(res.reconciled).toBe(true);
    if (!res.reconciled) return;
    expect(res.nextHasMore).toBe(true);
    expect(res.incomingCommitted).toBe(13);
    expect(res.items.map((i) => `${i.seq}:${i.id}:${i.text}`)).toEqual([
      "1:u1#0:old prompt",
      "2:a1#0:old answer",
      "10:u2#0:turn 2 prompt",
      "11:a2#0:turn 2 answer",
      "12:u3#0:live prompt",
      "13:a3#0:graduated answer",
    ]);
  });

  it("preserves an expanded fold in the verified committed overlap", () => {
    const foldMeta = { items: 2, tools: 1, thoughts: 1, through_seq: 13, through_id: "tool#1" };
    const prevItems: Item[] = [
      item("u1#0", 1, "old", "user"),
      item("u2#0", 10, "turn 2", "user"),
      { id: "thought#1", seq: 11, role: "assistant", kind: "thinking", text: "thinking" },
      { id: "tool#1", seq: 13, role: "assistant", kind: "tool_use", text: "read" },
      item("a2#0", 14, "turn 2 done"),
      item("live#0", 15, "synthetic tail"),
    ];
    const expanded = new Map<string, Item["fold"]>([["fold#1", foldMeta]]);
    const page: ItemsPage = {
      history: "agy:h2",
      has_more: true,
      to_seq: 16,
      items: [
        item("u2#0", 10, "turn 2", "user"),
        { id: "fold#1", seq: 11, role: "assistant", kind: "fold", fold: foldMeta },
        item("a2#0", 14, "turn 2 done"),
        item("a3#0", 16, "graduated turn 3"),
      ],
    };

    const res = reconcileHistoryTail({
      prevItems,
      prevHistory: "agy:h1",
      prevCommittedToSeq: 14,
      prevHasMore: false,
      expanded,
      page,
      pushes: [],
    });

    expect(res.reconciled).toBe(true);
    if (!res.reconciled) return;
    expect(res.nextHasMore).toBe(false);
    expect(res.items.map((i) => i.id)).toEqual(["u1#0", "u2#0", "thought#1", "tool#1", "a2#0", "a3#0"]);
  });

  it("fails closed when committed watermark shrinks (rewind), overlap text changes, or branches appear", () => {
    const prevItems = [
      item("u1#0", 1, "first", "user"),
      item("a1#0", 2, "first answer"),
      item("u2#0", 3, "second", "user"),
      item("a2#0", 4, "second answer"),
    ];

    const rewind = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 2, has_more: false, items: prevItems.slice(0, 2) },
      pushes: [],
    });
    expect(rewind).toEqual({ reconciled: false, reason: "committed_shrank" });

    const untrackedShrink = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: undefined,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 3, has_more: false, items: prevItems.slice(0, 3) },
      pushes: [],
    });
    expect(untrackedShrink).toEqual({ reconciled: false, reason: "untracked_shrink" });

    const sourceRewrite = reconcileHistoryTail({
      prevItems: [item("u1#0", 1, "source", "user"), item("a1#0", 101, "target")],
      prevHistory: "source-h1",
      prevCommittedToSeq: 100,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: {
        history: "logical-h2",
        to_seq: 101,
        has_more: false,
        items: [item("u1#0", 1, "rewritten source", "user"), item("a1#0", 101, "target")],
      },
      pushes: [],
    });
    expect(sourceRewrite).toEqual({ reconciled: false, reason: "overlap_mismatch" });

    const tailBranches = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: {
        history: "h2",
        to_seq: 4,
        has_more: false,
        items: prevItems,
        tail_branches: [{ branch_id: "b1", group_id: "g1", anchor_item_id: "u2#0", kind: "edit", item_count: 1, created_at: "2026-01-01T00:00:00Z" }],
      },
      pushes: [],
    });
    expect(tailBranches).toEqual({ reconciled: false, reason: "tail_branches" });

    const noOverlap = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 10, has_more: true, items: [item("u5#0", 9, "gap"), item("a5#0", 10, "gap reply")] },
      pushes: [],
    });
    expect(noOverlap).toEqual({ reconciled: false, reason: "no_overlap" });

    const fallback = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 4, has_more: false, fallback: true, items: prevItems },
      pushes: [],
    });
    expect(fallback).toEqual({ reconciled: false, reason: "fallback" });

    const empty = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 0, has_more: false, items: [] },
      pushes: [],
    });
    expect(empty).toEqual({ reconciled: false, reason: "empty" });

    const prefixRemoved = reconcileHistoryTail({
      prevItems,
      prevHistory: "h1",
      prevCommittedToSeq: 4,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: { history: "h2", to_seq: 4, has_more: false, items: [prevItems[0]!, prevItems[2]!, prevItems[3]!] },
      pushes: [],
    });
    expect(prefixRemoved).toEqual({ reconciled: false, reason: "prefix_removed" });

    const noCommittedOverlap = reconcileHistoryTail({
      prevItems: [
        ...prevItems,
        item("syn#1", 5, "projected step 1"),
        item("syn#2", 6, "projected step 2"),
      ],
      prevHistory: "h1",
      prevCommittedToSeq: 2,
      prevHasMore: true,
      expanded: emptyExpanded,
      page: {
        history: "h2",
        to_seq: 6,
        has_more: true,
        items: [item("u2#0", 3, "second", "user"), item("a2#0", 4, "second answer")],
      },
      pushes: [],
    });
    expect(noCommittedOverlap).toEqual({ reconciled: false, reason: "no_committed_overlap" });
  });

  it("filters < pageFirstSeq items from pushes, replays >= pageFirstSeq pushes, and strips steps inside page folds", () => {
    const foldMeta = { items: 2, tools: 1, thoughts: 1, through_seq: 13, through_id: "tool#1" };
    const prevItems: Item[] = [
      item("u1#0", 1, "old prompt", "user"),
      { id: "fold-old", seq: 2, role: "assistant", kind: "fold", fold: { items: 1, tools: 1, thoughts: 0, through_seq: 3, through_id: "t-old#0" } },
      item("a1#0", 4, "old answer"),
      item("u2#0", 10, "turn 2", "user"),
      item("a2#0", 11, "turn 2 answer"),
      item("u3#0", 12, "live", "user"),
    ];
    const page: ItemsPage = {
      history: "agy:h2",
      has_more: true,
      to_seq: 14,
      items: [
        item("u2#0", 10, "turn 2", "user"),
        item("a2#0", 11, "turn 2 answer"),
        { id: "fold#3", seq: 12, role: "assistant", kind: "fold", fold: foldMeta },
        item("a3#0", 14, "graduated answer"),
      ],
    };

    // Unfolded from_seq: 0 push dump + genuine newer push (seq 15): < 10 must be filtered, 12..13 inside fold#3 stripped, 15 kept.
    const res = reconcileHistoryTail({
      prevItems,
      prevHistory: "agy:h1",
      prevCommittedToSeq: 11,
      prevHasMore: true,
      expanded: emptyExpanded,
      page,
      pushes: [
        { id: "t-old#0", seq: 3, role: "assistant", kind: "tool_use", tool_use_id: "tu_old", text: "old unfolded tool" },
        { id: "t-new#0", seq: 13, role: "assistant", kind: "tool_use", tool_use_id: "tu_new", text: "folded tool" },
        item("u4#0", 15, "next live prompt", "user"),
      ],
    });

    expect(res.reconciled).toBe(true);
    if (!res.reconciled) return;
    expect(res.items.map((i) => i.id)).toEqual(["u1#0", "fold-old", "a1#0", "u2#0", "a2#0", "fold#3", "a3#0", "u4#0"]);
  });

  it("fails closed when item metadata, before_compact, retired_segment, tool_input, image, compact, or fold counts change", () => {
    const baseUser: Item = { id: "u1#0", seq: 1, role: "user", kind: "text", text: "prompt" };
    const baseTool: Item = {
      id: "t1#0",
      seq: 2,
      role: "assistant",
      kind: "tool_use",
      tool_use_id: "tu_1",
      tool_name: "Bash",
      tool_input: { command: "ls" },
      full_size: 100,
    };
    const baseImg: Item = {
      id: "img1#0",
      seq: 3,
      role: "assistant",
      kind: "image",
      image: { mime: "image/png", lazy: true, size: 10, width: 1, height: 1 },
    };
    const baseCompact: Item = {
      id: "cmp#0",
      seq: 4,
      role: "system",
      kind: "notice",
      text: "compacted",
      compact: { trigger: "auto", pre_tokens: 1000, notes: ["n1"] },
    };
    const baseFold: Item = {
      id: "f1#0",
      seq: 5,
      role: "assistant",
      kind: "fold",
      fold: { items: 2, tools: 1, thoughts: 1, through_seq: 6, through_id: "t2#0", supervision_user: false },
    };
    const prevItems = [baseUser, baseTool, baseImg, baseCompact, baseFold];

    const mutations: Item[][] = [
      [{ ...baseUser, before_compact: true }, baseTool, baseImg, baseCompact, baseFold],
      [{ ...baseUser, retired_segment: true }, baseTool, baseImg, baseCompact, baseFold],
      [{ ...baseUser, queued: true }, baseTool, baseImg, baseCompact, baseFold],
      [{ ...baseUser, wake: true }, baseTool, baseImg, baseCompact, baseFold],
      [baseUser, { ...baseTool, is_error: true }, baseImg, baseCompact, baseFold],
      [baseUser, { ...baseTool, tool_name: "Read" }, baseImg, baseCompact, baseFold],
      [baseUser, { ...baseTool, tool_input: { command: "pwd" } }, baseImg, baseCompact, baseFold],
      [baseUser, { ...baseTool, full_size: 200 }, baseImg, baseCompact, baseFold],
      [baseUser, baseTool, { ...baseImg, image: { mime: "image/jpeg", lazy: true, size: 10, width: 1, height: 1 } }, baseCompact, baseFold],
      [baseUser, baseTool, baseImg, { ...baseCompact, compact: { trigger: "manual", pre_tokens: 1000, notes: ["n1"] } }, baseFold],
      [baseUser, baseTool, baseImg, baseCompact, { ...baseFold, fold: { ...baseFold.fold!, tools: 2 } }],
      [baseUser, baseTool, baseImg, baseCompact, { ...baseFold, fold: { ...baseFold.fold!, supervision_user: true } }],
    ];

    for (const mutated of mutations) {
      const res = reconcileHistoryTail({
        prevItems,
        prevHistory: "h1",
        prevCommittedToSeq: 6,
        prevHasMore: false,
        expanded: emptyExpanded,
        page: { history: "h2", to_seq: 6, has_more: false, items: mutated },
        pushes: [],
      });
      expect(res).toEqual({ reconciled: false, reason: "overlap_mismatch" });
    }
  });

  it("enforces insideFold block boundaries and through_seq <= overlapEnd for expanded folds", () => {
    const foldMeta = { items: 2, tools: 1, thoughts: 1, through_seq: 13, through_id: "tool#1" };
    const expanded = new Map<string, Item["fold"]>([["fold#1", foldMeta]]);

    // 1. Expanded fold extending past overlapEnd (13 > overlapEnd 12) must fail closed.
    const pastOverlap = reconcileHistoryTail({
      prevItems: [
        item("u2#0", 10, "turn 2", "user"),
        { id: "thought#1", seq: 11, role: "assistant", kind: "thinking", text: "thinking" },
        { id: "tool#1", seq: 13, role: "assistant", kind: "tool_use", text: "read" },
      ],
      prevHistory: "h1",
      prevCommittedToSeq: 12,
      prevHasMore: false,
      expanded,
      page: {
        history: "h2",
        to_seq: 14,
        committed_to_seq: 12,
        has_more: false,
        items: [
          item("u2#0", 10, "turn 2", "user"),
          { id: "fold#1", seq: 11, role: "assistant", kind: "fold", fold: foldMeta },
          item("a2#0", 14, "final"),
        ],
      },
      pushes: [],
    });
    expect(pastOverlap).toEqual({ reconciled: false, reason: "overlap_mismatch" });

    // 2. Final answer sharing through_seq=13 with larger block part (#9 > #1) is NOT insideFold:
    // if deleted from page, it must fail closed with prefix_removed rather than being copied via preservedExpanded.
    const boundaryAnswerDeleted = reconcileHistoryTail({
      prevItems: [
        item("u2#0", 10, "turn 2", "user"),
        { id: "thought#1", seq: 11, role: "assistant", kind: "thinking", text: "thinking" },
        { id: "tool#1", seq: 13, role: "assistant", kind: "tool_use", text: "read" },
        item("a2#9", 13, "answer sharing through_seq"),
      ],
      prevHistory: "h1",
      prevCommittedToSeq: 14,
      prevHasMore: false,
      expanded,
      page: {
        history: "h2",
        to_seq: 14,
        has_more: false,
        items: [
          item("u2#0", 10, "turn 2", "user"),
          { id: "fold#1", seq: 11, role: "assistant", kind: "fold", fold: foldMeta },
          item("a3#0", 14, "later"),
        ],
      },
      pushes: [],
    });
    expect(boundaryAnswerDeleted).toEqual({ reconciled: false, reason: "prefix_removed" });

    // P1-06: history reconciliation preserves inherited ownerAlertAttempt/supervisionUser/protectedSpan
    // when an overlapping real item is refreshed by its unmarked wire copy.
    const protectedItem: Item = {
      id: "step-8#0", seq: 8, role: "assistant", kind: "thinking", text: "checking",
      supervisionUser: true, ownerAlertAttempt: true,
      protectedSpan: { from: { seq: 2, id: "fold-2-10" }, through: { seq: 10 } },
    };
    const wireCopy: Item = { id: "step-8#0", seq: 8, role: "assistant", kind: "thinking", text: "checking" };
    const reconciledProtected = reconcileHistoryTail({
      prevItems: [item("u1#0", 1, "relay", "user"), protectedItem, item("a1#0", 11, "done")],
      prevHistory: "h1",
      prevCommittedToSeq: 11,
      prevHasMore: false,
      expanded: emptyExpanded,
      page: {
        history: "h2",
        to_seq: 11,
        has_more: false,
        items: [wireCopy, item("a1#0", 11, "done")],
      },
      pushes: [],
    });
    expect(reconciledProtected.reconciled).toBe(true);
    if (reconciledProtected.reconciled) {
      const kept = reconciledProtected.items.find((i) => i.id === "step-8#0");
      expect(kept?.ownerAlertAttempt).toBe(true);
      expect(kept?.supervisionUser).toBe(true);
      expect(kept?.protectedSpan?.from.seq).toBe(2);
    }
  });
});
