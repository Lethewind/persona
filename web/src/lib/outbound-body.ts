import type { Interaction } from "./types";

/** The eight outward message channels, mirrored from server `proto.OutwardMessageChannel`. */
export const OUTWARD_MESSAGE_CHANNELS: ReadonlySet<string> = new Set([
  "message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli",
]);

/** Mirrors server `proto.OutwardMessageChannel`: trims and lowercases the channel name. */
export function outwardMessageChannel(channel: string | undefined | null): boolean {
  return typeof channel === "string" && OUTWARD_MESSAGE_CHANNELS.has(channel.trim().toLowerCase());
}

/** Mirrors server `proto.Interaction.IsOutwardCard`: outward flag, canonical preview, non-blank editable draft, or an
 *  outward channel tool name. */
export function isOutwardCard(ix: Interaction): boolean {
  return ix.outward_write === true
    || ix.message_preview !== undefined && ix.message_preview !== null
    || trimmed(ix.editable_text) !== null
    || outwardMessageChannel(ix.tool_name);
}

/**
 * One body-completeness judgment for an outward message approval card, shared by the preview rendering and every
 * Allow entry point (button, Enter, confirmation, owner reply). The server `summary` is never treated as the body.
 *
 * A truncated preview without a complete editable draft blocks Allow even when attachments exist. A complete
 * preview with no text but a subject and/or attachments shows them and can be allowed. A complete preview with no
 * body, subject, attachments or editable draft is a missing body and blocks Allow. An outward card with neither a
 * preview nor a non-blank editable draft is missing its body too and blocks Allow by default: only an exact owner
 * proposal (which shows its complete arguments unclipped) and an un-gated built-in non-message outward write (a
 * tainted shell command, device control or browser run with no message metadata) stay approvable, since they show
 * their full command or operation instead. A card without a preview and without an editable draft that is not an
 * outward card keeps its existing behavior.
 */
export interface OutboundBodyReview {
  /** Canonical preview body; null when the preview has no non-blank text. */
  body: string | null;
  subject: string | null;
  attachments: string[];
  truncated: boolean;
  /** Truncation metadata preserved from the preview, shown whenever the preview was cut. */
  truncationReason: string | null;
  originalRunes: number | null;
  /** A non-blank server-frozen editable draft exists and is the text that will be submitted. */
  hasEditableDraft: boolean;
  /** Complete preview without text; the subject and/or attachments are the content. */
  textless: boolean;
  blocked: boolean;
  /** i18n key of the blocking reason (`approval-action.*`); null when Allow is available. */
  reasonKey: string | null;
}

function trimmed(value: string | undefined | null): string | null {
  const text = value?.trim();
  return text ? text : null;
}

/** Built-in non-message outward writes: tainted shell commands, device control and browser runs. Every other
 *  outward card (gated Lark titles, MCP connectors, outward channels or unknown tools) requires a message body. */
const NON_MESSAGE_OUTWARD_TOOL_NAMES = [
  "bash", "exec_command", "shell", "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do",
];
const NON_MESSAGE_OUTWARD_TOOLS: ReadonlySet<string> = new Set(NON_MESSAGE_OUTWARD_TOOL_NAMES);

/** True when the card carries outbound message metadata: an editable draft field (even blank), sender choices, a
 *  default or frozen sender, a frozen draft digest or a voice-lint report. */
function hasOutboundMessageMetadata(ix: Interaction): boolean {
  return typeof ix.editable_text === "string"
    || (ix.sender_options?.length ?? 0) > 0
    || trimmed(ix.default_sender) !== null
    || trimmed(ix.draft_sha256) !== null
    || (ix.lint_report !== undefined && ix.lint_report !== null);
}

/** Exact owner proposals show their complete arguments unclipped (mirrors server ask_cards.go). A blank editable
 *  draft string is still message metadata, so it fails closed instead. */
function isExactOwnerProposal(ix: Interaction): boolean {
  return ix.owner_proposal === true
    && typeof ix.editable_text !== "string"
    && (trimmed(ix.approval_batch_id) !== null || trimmed(ix.tool_name)?.toLowerCase() === "propose_external_actions");
}

/** A built-in non-message outward write shows its full command, and must carry neither a gated command (which can
 *  be a degraded gated Lark send) nor any outbound message metadata. */
function isNonMessageOutwardWrite(ix: Interaction): boolean {
  const tool = trimmed(ix.tool_name)?.toLowerCase();
  return (ix.gated_command === undefined || ix.gated_command === null)
    && !hasOutboundMessageMetadata(ix)
    && tool !== undefined
    && NON_MESSAGE_OUTWARD_TOOLS.has(tool);
}

export function outboundBodyReview(ix: Interaction): OutboundBodyReview | null {
  const preview = ix.message_preview;
  const hasEditableDraft = trimmed(ix.editable_text) !== null;
  if (!preview && !hasEditableDraft) {
    if (!isOutwardCard(ix) || isExactOwnerProposal(ix) || isNonMessageOutwardWrite(ix)) return null;
    return {
      body: null,
      subject: null,
      attachments: [],
      truncated: false,
      truncationReason: null,
      originalRunes: null,
      hasEditableDraft: false,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_missing",
    };
  }

  const body = trimmed(preview?.body) === null ? null : preview?.body ?? null;
  const subject = trimmed(preview?.subject);
  const attachments = (preview?.attachments ?? [])
    .map((name) => name?.trim() ?? "")
    .filter((name) => name.length > 0);
  const truncationReason = trimmed(preview?.truncation_reason);
  const originalRunes = typeof preview?.original_runes === "number" && preview.original_runes > 0 ? preview.original_runes : null;
  const truncated = preview?.truncated === true || truncationReason !== null;

  if (truncated && !hasEditableDraft) {
    return {
      body,
      subject,
      attachments,
      truncated: true,
      truncationReason,
      originalRunes,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_truncated",
    };
  }

  if (!truncated && body === null && subject === null && attachments.length === 0 && !hasEditableDraft) {
    return {
      body: null,
      subject: null,
      attachments: [],
      truncated: false,
      truncationReason,
      originalRunes,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_missing",
    };
  }

  const textless = !truncated && body === null && !hasEditableDraft && (subject !== null || attachments.length > 0);
  return {
    body,
    subject,
    attachments,
    truncated,
    truncationReason,
    originalRunes,
    hasEditableDraft,
    textless,
    blocked: false,
    reasonKey: null,
  };
}

/** True for an allow-shaped resolution only when the outbound body is complete. Deny and clarification pass. */
export function outboundApprovalAllowed(ix: Interaction): boolean {
  return outboundBodyReview(ix)?.blocked !== true;
}
