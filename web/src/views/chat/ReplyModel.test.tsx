// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { replyAliases } from "../../lib/session-models";
import { effectiveRequestedModel } from "../../lib/model-change";
import { setHideReplyModelMismatch } from "../../lib/settings/reply-model-warning";
import { chatLines, type ChatLinesOptions } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ReplyCardContext } from "./reply-card";
import { ReplyModelLabel, replyModelText } from "./ReplyModel";
import { SegmentView } from "./SegmentView";

// The model that wrote a reply, under it (#26534): quiet by name, "Switched to …" after a switch, loud when it is not
// the model picked; a switch is never a message the owner typed. Tests run in zh-Hans.
const user = (seq: number, text: string): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text });
const said = (seq: number, model: string, text: string): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text, model });
const switched = (seq: number, model: string): Item => ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: `Set model to ${model}`, model_switch: model });
const ROUTED = "model_api/seed-serving-dev-test-20261128";
const ORCHESTRATOR = "gemini-pro-orchestrator-neon";
const ANSWERED = "gemini-4-neon-high";
const exchange = (seq: number, model: string): Item[] => [user(seq, `Question ${seq}`), said(seq + 1, model, `Answer ${seq}`)];
const replyModels = (items: Item[], opts?: ChatLinesOptions) =>
  chatLines(items, opts).flatMap((l) => l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []);

const draw = (items: Item[], asked?: string, replyModelAgent?: string) =>
  chatLines(items, { asked, replyModelAgent }).map((l) => (l.kind === "segment" ? renderToStaticMarkup(<SegmentView seg={l.seg} live={false} mid="m" sid="s" expandFold={async () => {}} />) : "")).join("");

describe("the reply's model label", () => {
  it.each(["route/claude-opus-5-5-fast-lane[1m]", "claude-opus-5-5-fast-lane"])("keeps the gateway spelling %s of a versioned tier quiet when the catalog lists it, without losing either raw ID", (picked) => {
    const answered = "claude-opus-5-5-20261124";
    const items = exchange(1, answered);
    const listed = replyAliases([{ id: picked, name: "Example" }], picked);
    expect(listed).toEqual([picked]);
    expect(replyModels(items, { asked: picked, askedAliases: listed })).toEqual([{ picked, answered }]);
    const folded = replyAliases([{ id: picked, name: "Example", aliases: ["opus"] }], picked);
    expect(replyModels(items, { asked: picked, askedAliases: folded })).toEqual([{ picked, answered }]);
    const mapped = replyAliases([{ id: picked, name: "Example", resolved: "another-model" }], picked);
    expect(replyModels(items, { asked: picked, askedAliases: mapped })).toEqual([{ picked, answered, off: true }]);
    expect(replyModels(exchange(1, "claude-opus-5-4"), { asked: picked, askedAliases: listed })).toEqual([{ picked, answered: "claude-opus-5-4", off: true }]);
    expect(replyModels(exchange(1, "claude-sonnet-5-5"), { asked: picked, askedAliases: listed })).toEqual([{ picked, answered: "claude-sonnet-5-5", off: true }]);
  });

  it.each(["claude-opus-5-5-other-model", "route/claude-opus-5-5-fast-lane[1m]"])("warns for the longer spelling %s when the catalog does not list it: it may be a model of its own", (picked) => {
    const answered = "claude-opus-5-5";
    // No catalog read yet, an ID the owner typed, and a catalog that lists only the base model.
    expect(replyModels(exchange(1, answered), { asked: picked })).toEqual([{ picked, answered, off: true }]);
    expect(draw(exchange(1, answered), picked)).toContain('data-reply-model="off"');
    const typed = replyAliases([{ id: picked, name: picked, custom: true }], picked);
    expect(typed).toBeUndefined();
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: typed })).toEqual([{ picked, answered, off: true }]);
    expect(replyAliases([{ id: answered, name: "Example" }], picked)).toBeUndefined();
  });

  it("uses the requested model's declared aliases, not a shared prefix or display name", () => {
    const picked = "sample-2-blue-route";
    const answered = "upstream/sample-2-20261124";
    const aliases = replyAliases([{ id: picked, name: "Example", resolved: "sample-2", aliases: ["second-name"] }], picked);
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: aliases })).toEqual([{ picked, answered }]);
    expect(replyModels(exchange(1, "second-name"), { asked: picked, askedAliases: aliases })).toEqual([{ picked, answered: "second-name" }]);
    expect(replyModels(exchange(1, "sample-2-mini"), { asked: picked, askedAliases: aliases })).toEqual([{ picked, answered: "sample-2-mini", off: true }]);
  });

  it("keeps effort downgrades and recorded fallbacks visible even on folded rows", () => {
    const picked = "sample-2-high";
    const answered = "sample-2-low";
    const row = { id: "sample-2", name: "Example", aliases: [picked, answered], effort_models: { low: answered, high: picked } };
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: replyAliases([row], picked) }))
      .toEqual([{ picked, answered, off: true }]);
    const fallback = { subtype: "model_refusal_fallback", original_model: picked, fallback_model: answered, scope: "session" };
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: [answered], activeModelFallback: fallback }))
      .toEqual([{ picked, answered, off: true }]);
  });

  it.each(["vendor/sample-2-high", "sample-2-high[1m]", "Vendor/Sample-2-High[1m]"])("keeps an effort downgrade visible when the request is the routed or windowed effort ID %s", (picked) => {
    const answered = "sample-2";
    const row = { id: answered, name: "Example", aliases: ["sample-2-high", "sample-2-low"], effort_models: { low: "sample-2-low", high: "sample-2-high" } };
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: replyAliases([row], picked) }))
      .toEqual([{ picked, answered, off: true }]);
    expect(replyAliases([row], picked)).toBeUndefined();
  });

  it.each([
    [{ effort_models: { high: "sample-2-high" } }],
    [{ effort_options: [{ id: "high", model: "sample-2-high" }] }],
  ])("drops a routed spelling of an effort variant from the base row's aliases", (efforts) => {
    const picked = "sample-2";
    const answered = "vendor/sample-2-high";
    const row = { id: picked, name: "Example", aliases: ["second-name", answered, "sample-2-high[1m]"], ...efforts };
    expect(replyModels(exchange(1, answered), { asked: picked, askedAliases: replyAliases([row], picked) }))
      .toEqual([{ picked, answered, off: true }]);
    expect(replyModels(exchange(1, "second-name"), { asked: picked, askedAliases: replyAliases([row], picked) }))
      .toEqual([{ picked, answered: "second-name" }]);
    expect(replyAliases([row], picked)).toEqual([picked, "second-name"]);
  });

  it.each([
    ["sample-2-mini", "sample-2"], ["sample-2-pro-max", "sample-2"],
    ["claude-opus-5-5-high", "claude-opus-5-5"], ["claude-opus-5-5", "claude-opus-5"],
    ["claude-opus-5-5", "claude-opus-5-5-other-model"], ["claude-opus-5-5-thinking-high", "claude-opus-5-5"],
  ])("still warns for distinct models %s and %s", (picked, answered) => {
    expect(draw(exchange(1, answered), picked)).toContain('data-reply-model="off"');
  });

  it("compares only the dedicated supervision reply with its turn request", () => {
    const helium = "gemini-helium-medium";
    const review = { ...said(2, helium, "Review"), turn_model: helium };
    const opts = { asked: ANSWERED, replyModelAgent: "agy" };
    const quiet = { answered: helium, picked: helium };
    expect(replyModels([user(1, "Review"), review], opts)).toEqual([quiet]);
    expect(replyModels([user(1, "Review"), review, ...exchange(3, helium)], opts)).toEqual([
      quiet, { answered: helium, picked: ANSWERED, off: true },
    ]);
    expect(replyModels([user(1, "Review"), { ...review, model: ANSWERED }], opts)).toEqual([
      { answered: ANSWERED, picked: helium, off: true },
    ]);
    expect(replyModels([user(1, "Review"), review, ...exchange(3, ANSWERED)], opts)).toEqual([
      quiet, { answered: ANSWERED, picked: ANSWERED },
    ]);
  });

  it("names the model that answered for people, quietly, its reported id on hover", () => {
    const html = renderToStaticMarkup(<ReplyModelLabel model={{ answered: ROUTED }} />);
    expect(html).toContain("Seed Serving Dev Test");
    expect(html).toContain(`title="${ROUTED}"`);
    expect(html).toContain('aria-haspopup="dialog"');
    expect(html).not.toContain("text-orange");
  });

  it("names a 6-digit dated snapshot quietly without a false mismatch warning while keeping raw id on hover", () => {
    const dated = "gemini-4-neon-261118";
    const html = draw(exchange(1, dated), "gemini-4-neon");
    expect(html).toContain("Gemini 4 Neon");
    expect(html).toContain(`title="${dated}"`);
    expect(html).not.toContain('data-reply-model="off"');
  });

  it("says plainly when the model that answered is not the one picked", () => {
    const model = { answered: ROUTED, picked: "seed-ultrafast[1m]", off: true };
    expect(replyModelText(model)).toBe(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Ultrafast" }));
    const html = renderToStaticMarkup(<ReplyModelLabel model={model} />);
    expect(html).toContain('role="note"');
    expect(html).toContain("text-orange");
    expect(html).toContain(t("chat-lines.reply_model_details"));
  });

  it("a conversation re-routed by its gateway: every reply since says so, the pick by its name", () => {
    const html = draw([...exchange(1, ROUTED), ...exchange(3, ROUTED)], "seed-ultrafast[1m]");
    expect(html.match(/data-reply-model="off"/g)).toHaveLength(2);
    expect(html).toContain("Seed Ultrafast");
  });

  it("a switch of the model is no message: the next reply says it", () => {
    const items = [user(1, "three places"), said(2, ROUTED, "Cascais"), switched(3, "seed-lite"), user(4, "which one"), said(5, "seed-lite-20261124-1", "Ericeira")];
    const lines = chatLines(items, { asked: "seed-lite" });
    expect(lines.some((l) => l.kind === "segment" && l.seg.user?.text.startsWith("/model"))).toBe(false);
    const notice = lines.find((l) => l.kind === "notice");
    expect(notice).toMatchObject({ onDivider: true });
    const html = draw(items, "seed-lite");
    expect(html).toContain('data-reply-model="switched"');
    expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
    // the reply before the switch: its own model, nothing compared (what was picked then is not known)
    expect(html).not.toContain('data-reply-model="off"');
    expect(html.indexOf("Seed Serving Dev Test")).toBeLessThan(html.indexOf("which one"));
  });

  it("the replies before a change nothing explains are not compared with the model asked for now", () => {
    const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2"), said(4, "claude-sonnet-5-5", "a2")];
    const lines = chatLines(items, { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }, { answered: "claude-sonnet-5-5", picked: "claude-sonnet-5-5" }]);
  });

  it("while the latest exchange has no reply yet, the model asked for may be the next one's: nothing is compared", () => {
    const lines = chatLines([user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2")], { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }]);
  });

  it("retired-segment replies are not compared with the zero-turn segment's asked model (#41644)", () => {
    const retired = (seq: number) => ({ ...said(seq, ROUTED, `old ${seq}`), retired_segment: true });
    const items = [user(1, "q1"), retired(2), user(3, "q2"), retired(4)];
    const html = draw(items, "seed-lite");
    expect(html).not.toContain('data-reply-model="off"');
    expect(html).not.toContain(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Lite" }));

    // Once the new segment answers itself, only that reply keeps the mismatch warning.
    const withAnswer = [...items, user(5, "q3"), said(6, ROUTED, "new")];
    const mixed = draw(withAnswer, "seed-lite");
    expect(mixed.match(/data-reply-model="off"/g)).toHaveLength(1);
  });

  // An older conversation recorded the switch as Claude Code confirmed it ("Set model to `seed Lite`"): the same model
  // as "seed-lite", in another case and with Markdown around it. No warning, and never a name with backticks.
  it("a switch recorded as Claude Code confirmed it is the model that answered, not a mismatch", () => {
    for (const recorded of ["`seed Lite`", "seed Lite", "`seed Lite` and saved as your default for new sessions"]) {
      const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), switched(3, recorded), user(4, "q2"), said(5, "seed-lite", "a2"), user(6, "q3"), said(7, "passthrough/model_api/seed-lite", "a3")];
      for (const asked of [undefined, "seed-lite", "seed Lite"]) {
        const html = draw(items, asked);
        expect(html).not.toContain('data-reply-model="off"');
        expect(html).not.toContain("`");
        expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
      }
    }
    // the model the conversation was started with, as an older hub stored it: compared by what it names
    expect(draw([user(1, "q1"), said(2, "seed-lite", "a1")], "seed Lite")).not.toContain('data-reply-model="off"');
  });

  it("a real mismatch still says so, both models by their names", () => {
    const items = [user(1, "q1"), switched(2, "`seed Lite`"), user(3, "q2"), said(4, ROUTED, "a2")];
    const html = draw(items);
    expect(html).toContain('data-reply-model="off"');
    expect(html).toContain(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Lite" }));
    expect(html).not.toContain("`");
  });
});

describe("Orchestrator reply attribution", () => {
  const orchestratedModels = (items: Item[], opts?: ChatLinesOptions) =>
    replyModels(items, { replyModelAgent: "agy", ...opts });
  const other = "gemini-4-hydrogen-low";
  const answers = [ANSWERED, other, ANSWERED, other];
  const alternating = answers.flatMap((model, i) => exchange(i * 2 + 1, model));
  const recorded = [switched(0, ORCHESTRATOR), ...alternating];
  const pair = { answered: ANSWERED, picked: ORCHESTRATOR };
  const fallback = (model: string) =>
    ({ subtype: "model_refusal_fallback", original_model: ORCHESTRATOR, fallback_model: model, scope: "session" });
  const refusal = (seq: number, model: string): Item =>
    ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: "Upstream refused", model_refusal: fallback(model) });

  it("shows each alternating answer quietly under an explicit Orchestrator selection", () => {
    expect(orchestratedModels(recorded)).toEqual(answers.map((answered) => ({ answered, picked: ORCHESTRATOR })));
    const markup = draw(recorded, undefined, "agy");
    expect(markup.match(/data-reply-model=""/g)).toHaveLength(4);
    expect(markup).not.toContain('data-reply-model="off"');
  });

  it("opens both exact IDs from each quiet model label", async () => {
    const models = orchestratedModels(recorded);
    const host = document.body.appendChild(document.createElement("div"));
    const root = createRoot(host);
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    try {
      await act(async () => root.render(<>{models.map((model, i) => <ReplyModelLabel key={i} model={model} />)}</>));
      const buttons = Array.from(host.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="dialog"]'));
      expect(buttons.map((button) => button.title)).toEqual(answers);
      for (const [i, button] of buttons.entries()) {
        await act(async () => {
          button.click();
          await import("./ReplyModelDetail");
        });
        const detail = document.querySelector('[data-reply-model-detail][role="dialog"]');
        expect(Array.from(detail?.querySelectorAll("code") ?? [], (el) => el.textContent)).toEqual([answers[i], ORCHESTRATOR]);
        expect(detail?.querySelector('button[aria-label]')).not.toBeNull();
        await act(async () => button.click());
      }
    } finally {
      await act(async () => root.unmount());
      host.remove();
      vi.unstubAllGlobals();
    }
  });

  it("keeps ordinary mismatch warnings when another or an unknown runtime uses the same selected ID", () => {
    const items = [...exchange(1, ANSWERED), ...exchange(3, ANSWERED)];
    for (const replyModelAgent of ["claude", undefined]) {
      expect(replyModels(items, { asked: ORCHESTRATOR, replyModelAgent })).toEqual([
        { ...pair, off: true }, { ...pair, off: true },
      ]);
    }
  });

  it("keeps recorded picks across role-model changes and restores warnings when leaving Orchestrator", () => {
    const next = "gemini-pro-orchestrator-carbon";
    const direct = "gemini-4-argon-medium";
    const items = [
      ...recorded, switched(9, next), ...exchange(10, ANSWERED), ...exchange(12, other),
      switched(14, direct), ...exchange(15, ANSWERED), ...exchange(17, ANSWERED),
    ];
    expect(orchestratedModels(items, { asked: "another-model" })).toEqual([
      ...answers.map((answered) => ({ answered, picked: ORCHESTRATOR })),
      { answered: ANSWERED, picked: next }, { answered: other, picked: next },
      { answered: ANSWERED, picked: direct, switched: direct, off: true },
      { answered: ANSWERED, picked: direct, off: true },
    ]);
  });

  it("uses a fresh live Orchestrator pick for the newest reply only", () => {
    const historical = answers.map((answered) => ({ answered }));
    expect(orchestratedModels(alternating, { asked: ORCHESTRATOR })).toEqual([
      ...historical.slice(0, -1), { answered: other, picked: ORCHESTRATOR },
    ]);
    expect(orchestratedModels([...exchange(1, ANSWERED), ...exchange(3, ANSWERED)], { asked: ORCHESTRATOR })).toEqual([
      { answered: ANSWERED }, pair,
    ]);
    expect(orchestratedModels(alternating, { asked: ORCHESTRATOR, stale: true })).toEqual(historical);
    expect(orchestratedModels([...alternating, switched(9, ORCHESTRATOR)], { asked: ORCHESTRATOR })).toEqual(historical);
    expect(orchestratedModels([...alternating, user(9, "Pending reply")], { asked: ORCHESTRATOR })).toEqual(historical);
  });

  it("does not carry current attribution over an engine handoff, even when the answering model is the same", () => {
    const handoff = '<persona-context kind="engine-switch" from="claude" to="agy">Handoff</persona-context>';
    const items = [
      switched(0, ORCHESTRATOR), ...exchange(1, ANSWERED),
      user(3, `${handoff}\n\nContinue here`), said(4, ANSWERED, "Continued"), ...exchange(5, ANSWERED),
    ];
    expect(orchestratedModels(items, { asked: ORCHESTRATOR })).toEqual([
      { ...pair, switched: ORCHESTRATOR, off: true }, { answered: ANSWERED }, pair,
    ]);
  });

  it.each([ANSWERED, other])("keeps the explicit fallback warning when the report is %s", (target) => {
    const fallbackNotice = refusal(5, target);
    const items = [switched(0, ORCHESTRATOR), ...exchange(1, ANSWERED), ...exchange(3, target), fallbackNotice, ...exchange(6, target)];
    expect(orchestratedModels(items)).toEqual([
      pair, { ...pair, answered: target, off: true }, { ...pair, answered: target, off: true },
    ]);
    expect(chatLines(items).some((l) => l.kind === "notice" && l.item.model_refusal === fallbackNotice.model_refusal)).toBe(true);
    const next = target === ANSWERED ? other : ANSWERED;
    expect(orchestratedModels([...items, ...exchange(8, next)]).at(-1)).toEqual({ ...pair, answered: next });
  });

  it("applies a matching active fallback only to the newest reply and only when the transcript is current", () => {
    expect(orchestratedModels(recorded, { activeModelFallback: fallback(other) })).toEqual([
      ...answers.slice(0, -1).map((answered) => ({ ...pair, answered })),
      { ...pair, answered: other, off: true },
    ]);
    for (const options of [{ activeModelFallback: fallback(ANSWERED) }, { activeModelFallback: fallback(other), stale: true }]) {
      expect(orchestratedModels(recorded, options)).toEqual(answers.map((answered) => ({ ...pair, answered })));
    }
    expect(orchestratedModels(alternating, { asked: other, activeModelFallback: fallback(other) })).toEqual([
      ...answers.slice(0, -1).map((answered) => ({ answered })),
      { ...pair, answered: other, off: true },
    ]);
  });
});

describe("Antigravity folded variant reply attribution", () => {
  const NEON_MEDIUM = "gemini-test-neon-medium";
  const NEON_XHIGH = "gemini-test-neon-xhigh";
  const HYDROGEN_LOW = "gemini-test-hydrogen-low";

  it("does not falsely warn when a legacy misaligned agy pick (medium + xhigh) answers with xhigh", () => {
    const asked = effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: NEON_XHIGH,
      requested_model: NEON_MEDIUM,
      model_pick: { launcher: "agy", model: NEON_MEDIUM, effort: "xhigh" },
    });
    const html = draw(exchange(1, NEON_XHIGH), asked, "agy");
    expect(html).not.toContain('data-reply-model="off"');
    expect(replyModels(exchange(1, NEON_XHIGH), { asked, replyModelAgent: "agy" })).toEqual([
      { answered: NEON_XHIGH, picked: NEON_XHIGH },
    ]);
  });

  it("still warns on a genuine effort downgrade from xhigh to medium (both legacy misaligned and clean picks)", () => {
    const legacyAsked = effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: NEON_MEDIUM,
      requested_model: NEON_MEDIUM,
      model_pick: { launcher: "agy", model: NEON_MEDIUM, effort: "xhigh" },
    });
    expect(replyModels(exchange(1, NEON_MEDIUM), { asked: legacyAsked, replyModelAgent: "agy" })).toEqual([
      { answered: NEON_MEDIUM, picked: NEON_XHIGH, off: true },
    ]);
    expect(draw(exchange(1, NEON_MEDIUM), legacyAsked, "agy")).toContain('data-reply-model="off"');

    const cleanAsked = effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: NEON_MEDIUM,
      requested_model: NEON_XHIGH,
      model_pick: { launcher: "agy", model: NEON_XHIGH },
    });
    expect(replyModels(exchange(1, NEON_MEDIUM), { asked: cleanAsked, replyModelAgent: "agy" })).toEqual([
      { answered: NEON_MEDIUM, picked: NEON_XHIGH, off: true },
    ]);
    expect(draw(exchange(1, NEON_MEDIUM), cleanAsked, "agy")).toContain('data-reply-model="off"');
  });

  it("still warns on a genuine cross-family fallback", () => {
    const asked = effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: HYDROGEN_LOW,
      requested_model: NEON_MEDIUM,
      model_pick: { launcher: "agy", model: NEON_MEDIUM, effort: "xhigh" },
    });
    expect(replyModels(exchange(1, HYDROGEN_LOW), { asked, replyModelAgent: "agy" })).toEqual([
      { answered: HYDROGEN_LOW, picked: NEON_XHIGH, off: true },
    ]);
    expect(draw(exchange(1, HYDROGEN_LOW), asked, "agy")).toContain('data-reply-model="off"');
  });

  it("suppresses false-positive warning for configured gateway alias -> reported_model while keeping real downgrades orange and raw IDs in detail popover (#43195)", async () => {
    const ALIAS = "gateway/team-model-alpha-cc[1m]";
    const REPORTED = "model-alpha-20261118";
    const DOWNGRADE = "model-beta-20261118";
    const reportedModels = { "gateway/team-model-alpha-cc": REPORTED };

    // Expected alias match stays quiet and keeps both original IDs intact.
    const [matched] = replyModels(exchange(1, REPORTED), { asked: ALIAS, reportedModels });
    expect(matched).toEqual({ answered: REPORTED, picked: ALIAS });
    expect(matched.off).toBeUndefined();

    // Detail popover still shows both raw IDs and copy button when opened.
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    try {
      await act(async () => {
        root.render(<ReplyModelLabel model={matched} />);
      });
      const trigger = host.querySelector<HTMLButtonElement>("button")!;
      expect(trigger.getAttribute("title")).toBe(REPORTED);
      await act(async () => {
        trigger.click();
        await Promise.resolve();
      });
      // Allow lazy ReplyModelDetail to resolve.
      await act(async () => {
        await new Promise((r) => setTimeout(r, 20));
      });
      const detail = document.body.querySelector("[data-reply-model-detail]");
      expect(detail?.textContent).toContain(REPORTED);
      expect(detail?.textContent).toContain(ALIAS);
      expect(detail?.querySelector('button[aria-label]')).not.toBeNull();
    } finally {
      await act(async () => { root.unmount(); });
      host.remove();
    }

    // Real downgrade still renders the orange warning note.
    const [downgraded] = replyModels(exchange(1, DOWNGRADE), { asked: ALIAS, reportedModels });
    expect(downgraded).toEqual({ answered: DOWNGRADE, picked: ALIAS, off: true });
    expect(renderToStaticMarkup(<ReplyModelLabel model={downgraded} />)).toContain('data-reply-model="off"');
  });

  it("hides the orange mismatch warning when the browser preference is enabled while keeping quiet attribution and detail access", () => {
    const mismatch = { answered: ROUTED, picked: "seed-ultrafast", off: true };
    try {
      expect(renderToStaticMarkup(<ReplyModelLabel model={mismatch} />)).toContain('data-reply-model="off"');
      setHideReplyModelMismatch(true);
      const quiet = renderToStaticMarkup(<ReplyModelLabel model={mismatch} />);
      expect(quiet).not.toContain('data-reply-model="off"');
      expect(quiet).toContain('data-reply-model=""');
      expect(quiet).toContain("Seed Serving Dev Test");
      expect(renderToStaticMarkup(
        <ReplyCardContext.Provider value="card">
          <ReplyModelLabel model={mismatch} />
        </ReplyCardContext.Provider>,
      )).toBe("");
    } finally {
      setHideReplyModelMismatch(false);
    }
    expect(renderToStaticMarkup(<ReplyModelLabel model={mismatch} />)).toContain('data-reply-model="off"');
  });
});

