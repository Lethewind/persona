// @vitest-environment jsdom
import { beforeAll, describe, expect, it } from "vitest";
import { setConfirmationEnabled } from "./approval-confirmation";
import { approvalRules } from "./approval-impact-load";
import { needsFieldValues, quickAnswers, requiresReview, withHeld, type HeldRow } from "./quick-answers";
import type { Interaction } from "./types";

const ix = (o: Partial<Interaction>): Interaction => ({ id: "i", machine_id: "m", session_id: "s", kind: "permission", ...o }) as Interaction;
const opts = (n: number) => Array.from({ length: n }, (_, i) => ({ label: `选项 ${i + 1}` }));
const CONFIRM_KEY = "persona.confirmOutwardActions";
function withOutwardConfirmationOff(run: () => void) {
  const previous = localStorage.getItem(CONFIRM_KEY);
  localStorage.setItem(CONFIRM_KEY, "0");
  setConfirmationEnabled(false);
  try {
    run();
  } finally {
    setConfirmationEnabled(previous !== "0");
    if (previous === null) localStorage.removeItem(CONFIRM_KEY);
    else localStorage.setItem(CONFIRM_KEY, previous);
  }
}


// the approval rules a permission row reads come in a chunk of their own (lib/approval-impact-load.ts, #18057)
beforeAll(() => approvalRules.load());

describe("quickAnswers (#4090, as iOS's 需要你 cards)", () => {
  it("allows or denies a permission with the chat card's bodies", () => {
    const q = quickAnswers(ix({ tool_name: "Bash", tool_input: { command: "git status" } }))!;
    expect(q.map((c) => c.label)).toEqual(["允许", "拒绝"]);
    expect(q[0].body).toEqual({ allow: true });
    expect(q[1].body).toEqual({ allow: false, message: "用户已拒绝" });
  });

  it("leaves a permission with fields to fill in to its chat", () => {
    expect(quickAnswers(ix({ fields: [{ key: "password", label: "授权码", secret: true }] }))).toBeNull();
  });

  it("keeps quick Deny but drops one-tap Allow for a review-required card, from either wire field", () => {
    const top = ix({ requires_review: true });
    const mirrored = ix({ card: { requires_review: true } });
    expect(needsFieldValues(top)).toBe(true);
    expect(needsFieldValues(mirrored)).toBe(true);
    expect(requiresReview(top)).toBe(true);
    expect(requiresReview(mirrored)).toBe(true);
    for (const card of [top, mirrored]) {
      const choices = quickAnswers(card)!;
      expect(choices.map((c) => c.key)).toEqual(["deny"]);
      expect(choices.some((c) => c.body.allow === true)).toBe(false);
      expect(choices[0]?.body.allow).toBe(false);
    }
  });

  it("keeps quick answers for an ordinary permission when review is absent or false", () => {
    const cases = [
      ix({}),
      ix({ requires_review: false }),
      ix({ card: { requires_review: false } }),
    ];
    for (const card of cases) {
      expect(requiresReview(card)).toBe(false);
      expect(needsFieldValues(card)).toBe(false);
      expect(quickAnswers(card)).not.toBeNull();
    }
  });

  it("leaves a permission with sender_options to its chat so the owner inspects the sender picker", () => {
    const withSenders = ix({
      tool_name: "message_send",
      sender_options: [
        { key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" },
      ],
      default_sender: "larkcli:bot",
    });
    expect(quickAnswers(withSenders)).toBeNull();
    expect(quickAnswers(ix({ tool_name: "Bash", tool_input: { command: "git status" }, sender_options: [] }))).not.toBeNull();
  });

  it("keeps quick Deny but drops one-tap Allow for outward cards and incomplete outward bodies", () => {
    const cases = [
      ix({ tool_name: "message_send", message_preview: { body: "Ship it" } }),
      ix({ tool_name: "larkcli", outward_write: true }),
      ix({ tool_name: "Bash", outward_write: true }),
      ix({ tool_name: "Bash", message_preview: { body: "cut", truncated: true, truncation_reason: "preview_cap" } }),
      ix({ tool_name: "Bash", editable_text: "draft" }),
    ];
    for (const card of cases) {
      const choices = quickAnswers(card)!;
      expect(choices.map((c) => c.key)).toEqual(["deny"]);
      expect(choices.some((c) => c.body.allow === true)).toBe(false);
    }
    const status = quickAnswers(ix({ tool_name: "Bash", tool_input: { command: "git status" } }))!;
    expect(status.map((c) => c.key)).toEqual(["allow", "deny"]);
  });

  it("keeps quick Deny only for tainted shell outward writes, exact owner proposals and previewless message cards", () => {
    for (const card of [
      ix({ tool_name: "Bash", outward_write: true, requires_review: true, decision_class: "outward", tool_input: { command: "git push origin main" } }),
      ix({ tool_name: "remote_vcs", outward_write: true }),
      ix({ tool_name: "mcp__feishu__send_message", outward_write: true }),
      ix({ tool_name: "飞书", outward_write: true, gated_command: { risk: "write", line_count: 1 } }), // i18n-ignore: server-supplied gated command title
      ix({ tool_name: "message_send", outward_write: true, owner_proposal: true, approval_batch_id: "batch_1", owner_approval_phrases: ["approve"] }),
      ix({ tool_name: "larkx_send", outward_write: true }),
      ix({ tool_name: "mail_send", outward_write: true }),
    ]) {
      const choices = quickAnswers(card)!;
      expect(choices.map((c) => c.key)).toEqual(["deny"]);
      expect(choices.some((c) => c.body.allow === true)).toBe(false);
    }
  });

  it("keeps only Deny for outward cards when outward confirmation is explicitly off", () => {
    withOutwardConfirmationOff(() => {
      for (const card of [
        ix({ tool_name: "message_send", message_preview: { body: "Ship it" } }),
        ix({ tool_name: "message_send" }),
        ix({ tool_name: "larkcli", outward_write: true }),
        ix({ tool_name: "Bash", message_preview: { body: "cut", truncated: true, truncation_reason: "preview_cap" } }),
      ]) {
        const choices = quickAnswers(card)!;
        expect(choices.map((c) => c.key)).toEqual(["deny"]);
        expect(choices.some((c) => c.body.allow === true)).toBe(false);
      }
      const status = quickAnswers(ix({ tool_name: "Bash", tool_input: { command: "git status" } }))!;
      expect(status.map((c) => c.key)).toEqual(["allow", "deny"]);
    });
  });

  it("leaves a permission with voice-lint hard blocks to its chat for review and acknowledgement", () => {
    const blocked = ix({
      tool_name: "Bash",
      tool_input: { command: "git status" },
      lint_report: {
        lang: "en",
        hard_blocks: [{ code: "POLARITY_FLIP", msg: "Polarity reversed" }],
      },
    });
    expect(quickAnswers(blocked)).toBeNull();
    const softOnly = ix({
      tool_name: "Bash",
      tool_input: { command: "git status" },
      lint_report: {
        lang: "en",
        soft_hints: [{ code: "EN_MSG_FILLER", msg: "Filler phrase" }],
      },
    });
    expect(quickAnswers(softOnly)).not.toBeNull();
  });

  it("answers one single-choice question of up to four options, by its wording", () => {
    const q = quickAnswers(ix({ kind: "question", questions: [{ question: "用哪个？", options: opts(2) }] }))!;
    expect(q.map((c) => c.label)).toEqual(["选项 1", "选项 2"]);
    expect(q[1].body).toEqual({ answers: { "用哪个？": "选项 2" } });
    expect(quickAnswers(ix({ kind: "question", questions: [{ question: "多", options: opts(4) }] }))).toHaveLength(4);
  });

  it("leaves several questions, ticks, more than four options or none to the chat", () => {
    const one = { question: "a", options: opts(2) };
    expect(quickAnswers(ix({ kind: "question", questions: [one, { ...one, question: "b" }] }))).toBeNull();
    expect(quickAnswers(ix({ kind: "question", questions: [{ ...one, multi_select: true }] }))).toBeNull();
    expect(quickAnswers(ix({ kind: "question", questions: [{ question: "a", options: opts(5) }] }))).toBeNull();
    expect(quickAnswers(ix({ kind: "question", questions: [{ question: "a", options: [] }] }))).toBeNull();
    // a free-text question as the hub sends it (#1573: a Go nil slice)
    expect(quickAnswers(ix({ kind: "question", questions: [{ question: "a", options: null }] }))).toBeNull();
  });

  it("presses a terminal dialog's plain options only, and only a dialog the hub read", () => {
    const options = [{ key: "1", label: "Yes" }, { key: "2", label: "No" }, { key: "3", label: "Type here", kind: "type_something" }];
    const q = quickAnswers(ix({ kind: "screen", dialog: { question: "继续？", options } }))!;
    expect(q.map((c) => c.body)).toEqual([{ option: "1" }, { option: "2" }]);
    expect(quickAnswers(ix({ kind: "screen", screen: "raw" }))).toBeNull();
    expect(quickAnswers(ix({ kind: "screen", dialog: { multi: true, options } }))).toBeNull();
    // a question with several steps read off the terminal, or its review tab, is several questions: the chat
    expect(quickAnswers(ix({ kind: "screen", dialog: { options, steps: [{ label: "a", done: false }, { label: "b", done: false }] } }))).toBeNull();
    expect(quickAnswers(ix({ kind: "screen", dialog: { options, review: true } }))).toBeNull();
  });

  it("offers Claude Code's Bypass Permissions confirmation as its two choices, each sending its option", () => {
    // the dialog as the hub reads it off a fresh pane (claude-2.1.322-bypass-confirm-160.txt)
    const dialog = {
      question: "WARNING: Claude Code running in Bypass Permissions mode",
      options: [
        { key: "1", label: "No, exit" },
        { key: "2", label: "Yes, I accept" },
      ],
    };
    const q = quickAnswers(ix({ kind: "screen", dialog }))!;
    expect(q.map((c) => c.label)).toEqual(["No, exit", "Yes, I accept"]);
    expect(q.map((c) => c.body)).toEqual([{ option: "1" }, { option: "2" }]);
    expect(q.some((c) => c.primary)).toBe(false); // neither choice is made to look like the default
  });

  it("never answers a plan or an MCP form in one tap", () => {
    expect(quickAnswers(ix({ kind: "plan", plan: "# 计划" }))).toBeNull();
    expect(quickAnswers(ix({ kind: "elicitation" }))).toBeNull();
  });
});

describe("withHeld", () => {
  const a = ix({ id: "a" }), b = ix({ id: "b" }), c = ix({ id: "c" });
  const d = ix({ id: "d" });
  const held = (x: Interaction, index: number, before?: string): HeldRow => ({ ix: x, index, before, phase: "done", pick: "allow", body: { allow: true } });

  it("keeps an answered card in its slot after the hub took it off the list", () => {
    expect(withHeld([a, c], [held(b, 1)]).map((r) => r.ix.id)).toEqual(["a", "b", "c"]);
    expect(withHeld([b, c], [held(a, 0)]).map((r) => [r.ix.id, Boolean(r.held)])).toEqual([["a", true], ["b", false], ["c", false]]);
  });

  it("keeps two answered in a row in place when the first goes (review of #4090)", () => {
    // A, B, C, D: A answered (before B), then B (before C); A folds away first
    expect(withHeld([c, d], [held(a, 0, "b"), held(b, 1, "c")]).map((r) => r.ix.id)).toEqual(["a", "b", "c", "d"]);
    expect(withHeld([c, d], [held(b, 1, "c")]).map((r) => r.ix.id)).toEqual(["b", "c", "d"]);
    // the row it stood before is gone too: its old slot
    expect(withHeld([a, d], [held(b, 1, "c")]).map((r) => r.ix.id)).toEqual(["a", "b", "d"]);
  });

  it("does not show a card twice while it is still on the list, and puts a slot past the end last", () => {
    expect(withHeld([a, b, c], [held(b, 1)]).map((r) => r.ix.id)).toEqual(["a", "b", "c"]);
    expect(withHeld([a], [held(c, 5)]).map((r) => r.ix.id)).toEqual(["a", "c"]);
  });
});
