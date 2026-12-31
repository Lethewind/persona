import { describe, expect, it } from "vitest";
import { isOutwardCard, outboundApprovalAllowed, outboundBodyReview } from "./outbound-body";
import type { Interaction } from "./types";

const base: Interaction = {
  id: "ix", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
};
const ordinary: Interaction = { ...base, tool_name: "Bash" };
const OUTWARD_CHANNELS = ["message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli"];

describe("outboundBodyReview", () => {
  it("shows a complete body and allows it", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "first\n\nlast ZEBRA" } });
    expect(r?.blocked).toBe(false);
    expect(r?.body).toContain("last ZEBRA");
    expect(outboundApprovalAllowed({ ...base, message_preview: { body: "ok" } })).toBe(true);
  });

  it("blocks a truncated preview without an editable draft, even with attachments", () => {
    const ix: Interaction = { ...base, message_preview: { body: "prefix", truncated: true, attachments: ["a.pdf"] } };
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_truncated");
    expect(outboundApprovalAllowed(ix)).toBe(false);
  });

  it("blocks truncation without an original rune count", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "prefix", truncated: true } });
    expect(r?.blocked).toBe(true);
  });

  it("allows a complete attachment-only preview and lists every name", () => {
    const r = outboundBodyReview({ ...base, message_preview: { attachments: ["a.pdf", "b.xlsx"] } });
    expect(r?.blocked).toBe(false);
    expect(r?.textless).toBe(true);
    expect(r?.attachments).toEqual(["a.pdf", "b.xlsx"]);
  });

  it("allows a complete subject-only preview", () => {
    const r = outboundBodyReview({ ...base, message_preview: { subject: "Weekly", body: "" } });
    expect(r?.blocked).toBe(false);
    expect(r?.subject).toBe("Weekly");
    expect(r?.textless).toBe(true);
  });

  it("blocks a complete preview with no body, subject, attachments or draft", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "   " } });
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
  });

  it("treats a complete editable draft as the trusted full text even if the preview was cut, keeping its metadata", () => {
    const ix: Interaction = {
      ...base,
      editable_text: "full draft",
      message_preview: { body: "cut", truncated: true, truncation_reason: "preview_cap", original_runes: 9001 },
    };
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(false);
    expect(r?.truncated).toBe(true);
    expect(r?.truncationReason).toBe("preview_cap");
    expect(r?.originalRunes).toBe(9001);
    expect(outboundApprovalAllowed(ix)).toBe(true);
  });

  it("blocks a message card missing a preview and a non-blank editable draft", () => {
    for (const ix of [
      ...OUTWARD_CHANNELS.map((tool_name) => ({ ...base, tool_name })),
      { ...base, tool_name: "Bash", outward_write: true, editable_text: "   \n\t" },
      { ...base, outward_write: true, editable_text: "" },
      { ...base, tool_name: "Bash", outward_write: true, sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
      { ...base, tool_name: "Bash", outward_write: true, default_sender: "larkcli:bot" },
      { ...base, tool_name: "Bash", outward_write: true, draft_sha256: "abc123" },
      { ...base, tool_name: "Bash", outward_write: true, lint_report: { lang: "en" as const, soft_hints: [{ code: "EN_MSG_FILLER" as const, msg: "Filler phrase" }] } },
    ]) {
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("blocks a degraded gated Lark card without a preview, whether titled as a gate or as Bash", () => {
    for (const tool_name of ["飞书", "Bash"]) { // i18n-ignore: server-supplied gated command title
      for (const ix of [
        { ...base, tool_name, outward_write: true, gated_command: { risk: "write" as const, references: ["lark"], line_count: 1 } },
        { ...base, tool_name, outward_write: true, gated_command: { risk: "unknown" as const, line_count: 3 } },
      ]) {
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
        expect(isOutwardCard(ix)).toBe(true);
      }
    }
  });

  it("blocks a generic MCP outward connector without a preview", () => {
    for (const tool_name of ["mcp__feishu__send_message", "mcp__slack__post_message", "mcp__mail__send"]) {
      const ix: Interaction = { ...base, tool_name, outward_write: true, decision_class: "outward" };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
      expect(isOutwardCard(ix)).toBe(true);
    }
  });

  it("blocks an unknown outward_write tool without a preview by default", () => {
    for (const tool_name of ["remote_vcs", "github_comment", "computer_run_extra", "custom_deploy"]) {
      const ix: Interaction = { ...base, tool_name, outward_write: true };
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("does not require a message preview for a built-in non-message outward write", () => {
    for (const tool_name of ["Bash", "exec_command", "shell", "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do"]) {
      for (const ix of [
        { ...base, tool_name, outward_write: true },
        { ...base, tool_name, outward_write: true, requires_review: true },
      ]) {
        expect(outboundBodyReview(ix)).toBeNull();
        expect(outboundApprovalAllowed(ix)).toBe(true);
        expect(isOutwardCard(ix)).toBe(true);
      }
    }
    for (const ix of [
      { ...base, tool_name: "Bash", outward_write: true, tool_input: { command: "git push origin main" } },
      { ...base, tool_name: "Bash", outward_write: true, decision_class: "outward" },
      { ...base, tool_name: " bash ", outward_write: true },
    ]) {
      expect(outboundBodyReview(ix)).toBeNull();
      expect(outboundApprovalAllowed(ix)).toBe(true);
    }
  });

  it("fails closed for a built-in non-message outward write with a blank draft string or any message metadata", () => {
    for (const tool_name of ["Bash", "computer_run"]) {
      for (const extra of [
        { editable_text: "   \n\t" },
        { editable_text: "" },
        { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
        { default_sender: "larkcli:bot" },
        { draft_sha256: "abc123" },
        { lint_report: { lang: "en" as const, soft_hints: [{ code: "EN_MSG_FILLER" as const, msg: "Filler phrase" }] } },
      ]) {
        const ix: Interaction = { ...base, tool_name, outward_write: true, ...extra };
        const r = outboundBodyReview(ix);
        expect(r?.blocked).toBe(true);
        expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
        expect(outboundApprovalAllowed(ix)).toBe(false);
      }
    }
  });

  it("exempts an exact owner proposal without a preview even on an outward message tool", () => {
    for (const ix of [
      { ...base, owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, tool_name: "message_send", owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, tool_name: "Bash", owner_proposal: true, approval_batch_id: "batch_1", outward_write: true },
      { ...base, owner_proposal: true, approval_batch_id: " batch_1 ", outward_write: true },
      { ...base, tool_name: "propose_external_actions", owner_proposal: true, outward_write: true },
      { ...base, tool_name: " propose_external_actions ", owner_proposal: true, outward_write: true },
    ]) {
      expect(outboundBodyReview(ix)).toBeNull();
      expect(outboundApprovalAllowed(ix)).toBe(true);
      expect(isOutwardCard(ix)).toBe(true);
    }
    expect(outboundBodyReview({ ...base, tool_name: "message_send", owner_proposal: true, outward_write: true })?.reasonKey).toBe("approval-action.message_preview_missing");
    expect(outboundBodyReview({ ...base, tool_name: "message_send", owner_proposal: true, approval_batch_id: "  ", outward_write: true })?.blocked).toBe(true);
    for (const ix of [
      { ...base, owner_proposal: true, approval_batch_id: "batch_1", editable_text: "   ", outward_write: true },
      { ...base, tool_name: "propose_external_actions", owner_proposal: true, editable_text: "", outward_write: true },
    ]) {
      const r = outboundBodyReview(ix);
      expect(r?.blocked).toBe(true);
      expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix)).toBe(false);
    }
  });

  it("does not gate decision_class alone or ordinary preview-less cards", () => {
    expect(outboundBodyReview({ ...ordinary, decision_class: "outward" })).toBeNull();
    expect(outboundBodyReview(ordinary)).toBeNull();
    expect(outboundApprovalAllowed({ ...ordinary, decision_class: "outward" })).toBe(true);
    expect(outboundBodyReview({ ...ordinary, editable_text: "  " })).toBeNull();
  });

  it("detects outward cards from the flag, preview, non-blank editable text or outward channel", () => {
    expect(isOutwardCard(ordinary)).toBe(false);
    expect(isOutwardCard({ ...ordinary, outward_write: true })).toBe(true);
    expect(isOutwardCard({ ...ordinary, message_preview: { body: "" } })).toBe(true);
    expect(isOutwardCard({ ...ordinary, editable_text: " draft " })).toBe(true);
    expect(isOutwardCard({ ...ordinary, editable_text: "  " })).toBe(false);
    expect(isOutwardCard({ ...ordinary, tool_name: " LARKCLI " })).toBe(true);
    for (const tool_name of OUTWARD_CHANNELS) expect(isOutwardCard({ ...ordinary, tool_name })).toBe(true);
  });
});
