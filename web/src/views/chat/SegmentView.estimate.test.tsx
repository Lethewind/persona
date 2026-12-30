// @vitest-environment jsdom
// A finished exchange's first-draw estimate (`--seg-est`, docs/web/web.md "Long chats"; the chat's measured-height
// cache takes over once it is mounted): the model change divider in it (#5034) is part of that estimate, so an
// unmounted exchange's reserved slot does not jump when it comes in.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { segments, type Segment } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { preloadAfterPaint } from "../after-paint";
import { ENGINE_DIVIDER_HEIGHT, MODEL_DIVIDER_HEIGHT, NOTIFY_USER_CARD_HEIGHT, PROMOTED_RELAY_SOURCE_HEIGHT, ROLE_ACTIVITY_SOURCE_HEIGHT, SegmentView, segmentHeight, TOOL_VIEW_HEIGHT } from "./SegmentView";
import type { UserMessage } from "../../lib/turns";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

// the engine switch line comes in a chunk of its own
beforeAll(async () => { await preloadAfterPaint(); });
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const user: Item = { id: "u1#0", seq: 1, role: "user", kind: "text", text: "sort the results by time" };
const call: Item = { id: "t2#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "c2", tool_name: "Bash", tool_input: { command: "ls" }, model: "claude-sonnet-4-5" };
// no answer: the exchange's steps are the very array the view groups, so only the mark differs between the two
const plain: Segment = segments([user, call])[0];
// only a refusal's fallback draws the divider (#26534)
const divided: Segment = { ...plain, modelChange: { from: "claude-opus-5-5", to: "claude-sonnet-4-5", refusal: { category: "frontier_llm" } } };

const estimate = () => parseFloat(host.querySelector<HTMLElement>("[data-segment]")!.style.getPropertyValue("--seg-est"));
// the same callbacks every time, as the chat passes them: only the exchange changes between draws
const expandFold = async () => {};
const draw = (seg: Segment) => act(() => root.render(<SegmentView seg={seg} live={false} mid="m" sid="s" expandFold={expandFold} />));

describe("an exchange's guessed height", () => {
  it("adds the divider as drawn, and the gap before the next block", () => {
    expect(MODEL_DIVIDER_HEIGHT).toBe(42.5); // measured in Chrome: 8 + 1 + 4 + 16.5 + 4 + 1 + 8
    const nodes = [{ kind: "group", id: "g", children: [] }] as never[];
    // the exchange's blocks stand 14 px apart (`gap-3.5`, cindy's stream)
    expect(segmentHeight(undefined, nodes, true) - segmentHeight(undefined, nodes)).toBe(Math.round(28 + 42.5 + 14) - 28);
    const msg = segments([user])[0].user;
    expect(segmentHeight(msg, nodes, true) - segmentHeight(msg, nodes)).toBeGreaterThanOrEqual(56);
    expect(segmentHeight(msg, nodes, true) - segmentHeight(msg, nodes)).toBeLessThanOrEqual(57);
  });

  it("adds the engine switch divider folded (#5054) like the model one", () => {
    expect(ENGINE_DIVIDER_HEIGHT).toBe(42.5); // the same row: 8 + 1 + 4 + 16.5 + 4 + 1 + 8
    const nodes = [{ kind: "group", id: "g", children: [] }] as never[];
    const msg = segments([user])[0].user;
    expect(segmentHeight(msg, nodes, false, true) - segmentHeight(msg, nodes)).toBe(segmentHeight(msg, nodes, true) - segmentHeight(msg, nodes));
    const switched: Segment = { ...plain, engineSwitch: { from: "claude", to: "codex", resumed: false, text: "summary" } };
    draw(plain);
    const without = estimate();
    draw(switched);
    expect(host.querySelector("[data-engine-switch]")).not.toBeNull();
    expect(estimate() - without).toBeGreaterThanOrEqual(56);
    expect(estimate() - without).toBeLessThanOrEqual(57);
  });

  it("follows the mark when it comes in or goes", () => {
    draw(plain);
    const without = estimate();
    draw(divided);
    expect(host.querySelector("[data-model-change]")).not.toBeNull();
    expect(estimate() - without).toBeGreaterThanOrEqual(56);
    expect(estimate() - without).toBeLessThanOrEqual(57);
    draw(plain);
    expect(estimate()).toBe(without);
  });

  it("estimates a promoted relay's collapsed source row, not its hidden original text", () => {
    const relayed: Item = { ...user, text: "Synthetic relay transport details\n".repeat(8).trim(), source: { kind: "conversation", title: "Synthetic source" } };
    const ordinary = segments([relayed])[0].user;
    const promoted = { ...ordinary!, promotedRelay: true };
    expect(segmentHeight(promoted, [])).toBeLessThan(segmentHeight(ordinary, []));
    expect(segmentHeight(promoted, [])).toBe(40);
  });

  it("includes compact tool_views height and gap in segmentHeight estimate", () => {
    const nodes = [{ kind: "group", id: "g", children: [] }] as never[];
    const msg = segments([user])[0].user;
    expect(segmentHeight(msg, nodes, false, false, 1) - segmentHeight(msg, nodes, false, false, 0)).toBe(TOOL_VIEW_HEIGHT + 14);
    expect(segmentHeight(msg, nodes, false, false, 2) - segmentHeight(msg, nodes, false, false, 1)).toBe(TOOL_VIEW_HEIGHT + 8);
  });

  const longPrompt = "terminal line under review\n".repeat(40);
  const supervision = (overrides: Partial<UserMessage> = {}): UserMessage => ({
    id: "sup-u1",
    text: longPrompt,
    images: [],
    contexts: [],
    source: { kind: "supervision", title: "Supervision" },
    ...overrides,
  });

  it("estimates a collapsed supervision role card, not the ten-line bubble, in a role session", () => {
    // The role-activity card is a two-line header (54 px measured in Chrome); the same long prompt as an ordinary
    // bubble folds to ten lines (~260 px).
    expect(segmentHeight(supervision(), [], false, false, 0, { collaborationRoles: true })).toBe(ROLE_ACTIVITY_SOURCE_HEIGHT);
    expect(segmentHeight(supervision(), [], false, false, 0, { collaborationRoles: true })).toBeLessThan(
      segmentHeight({ ...supervision(), source: undefined }, []),
    );
  });

  it("estimates a promoted supervision/patrol strip at its single-row height", () => {
    expect(segmentHeight(supervision({ promotedRelay: true }), [])).toBe(PROMOTED_RELAY_SOURCE_HEIGHT);
    const patrol = supervision({ source: { kind: "patrol", title: "Patrol" } });
    expect(segmentHeight(patrol, [], false, false, 0, { collaborationRoles: true })).toBeGreaterThan(PROMOTED_RELAY_SOURCE_HEIGHT);
  });

  it("clamps a non-promoted automated source card to three body lines plus its disclosure", () => {
    // Header 21 + 3 * 22.4 body + padding 24 + two 6 px gaps + 28 px disclosure = 152 px (Chrome measured).
    const clamped = segmentHeight(supervision(), []);
    expect(clamped).toBe(152);
    expect(clamped).toBeLessThan(segmentHeight({ ...supervision(), source: undefined }, []));
  });

  it("keeps the ordinary long user bubble estimate at ten lines", () => {
    const ordinary: UserMessage = { id: "u2", text: longPrompt, images: [], contexts: [] };
    expect(segmentHeight(ordinary, [])).toBe(260);
  });

  it("adds compact notify_user cards separately from full declarative tool views", () => {
    const nodes = [{ kind: "group", id: "g", children: [] }] as never[];
    const msg = segments([user])[0].user;
    const base = segmentHeight(msg, nodes);
    expect(segmentHeight(msg, nodes, false, false, 0, { notifyViews: 1 }) - base).toBe(NOTIFY_USER_CARD_HEIGHT + 14);
    expect(segmentHeight(msg, nodes, false, false, 0, { notifyViews: 2 }) - base).toBe(
      2 * NOTIFY_USER_CARD_HEIGHT + 8 + 14,
    );
    // The two card regions are separate flex blocks, so the gap before each is counted.
    expect(segmentHeight(msg, nodes, false, false, 1, { notifyViews: 1 }) - base).toBe(
      TOOL_VIEW_HEIGHT + NOTIFY_USER_CARD_HEIGHT + 2 * 14,
    );
  });
});
