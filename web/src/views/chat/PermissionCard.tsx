// Tool approval is not part of the chat's first screen: load the complete card with the first permission interaction,
// as CommandScreenCard does. Its optional question editor is a further chunk loaded only when that action opens.
import { Suspense, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type MouseEvent } from "react";
import { formatList, t } from "../../i18n";
import { useApprovalReview } from "./ApprovalReview";
import { cardChatName } from "../../lib/format";
import { dropInteractionCardDrafts } from "../../lib/card-drafts";
import { offersHandBack } from "../../lib/card-actions";
import { approvalAction, approvalCommand, isDangerousConfirmImpact, sentenceCaseActions } from "../../lib/approval-action";
import { alwaysScope, offersAlways } from "../../lib/always-scope";
import { autoAllowChoice, autoAllowDetail, autoAllowLabel } from "../../lib/auto-allow";
import { useComposition } from "../../lib/ime";
import { gatedCommandRiskLabel } from "../../lib/inbox";
import { lazyPage } from "../../lib/lazy-page";
import { ownerApprovalAttempt, replyOwnerApproval } from "../../lib/owner-approval";
import { stripPermissionProtocol, type PermissionContext } from "../../lib/permission-context";
import { draftSha256 } from "../../lib/sha256";
import { outboundApprovalAllowed, outboundBodyReview } from "../../lib/outbound-body";
import { cardToolName } from "../../lib/turn-words";
import type { AutoAllowOption, Interaction } from "../../lib/types";
import { Button, cx, Kbd, Menu, SECRET_INPUT, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Disclosure } from "../../ui/Disclosure";
import { ErrorDetailsText } from "../../ui/ErrorNotice";
import { useClamped } from "../../ui/use-clamped";
import { isCommandInput, permissionDetail, permissionReason, summaryExtra } from "../../lib/tool-detail";
import { DIFF_TOOLS, diffStats, editDiffs, lineDiff } from "./ActionRow";
import { DiffBlocks } from "./DiffBlocks";
import { useChatCardTapGuard } from "./card-tap-guard";
import { DecisionCardContext, useDecisionEditor } from "./decision-card";
import { CommandInputCard } from "./CommandInputCard";
import { RowConfirm } from "../settings/SettingsParts";
import { Card, permissionFrom, resolve, useCardKeys } from "./Interactions";
import { CardDetails, CardFold, CardText, WholeText } from "./CardDetails";
import { SettingsApprovalDiff, settingsApprovalDiff } from "./SettingsApprovalDiff";
import { useOutboundToneAdapt } from "./outbound-sender";
import { usePermissionSender } from "./permission-sender";
import { permissionActionKeys } from "./permission-action-keys";
import { usePermissionText } from "./permission-text";
import { useApprovalExplanation } from "./approval-explanation";
import { VoiceLintBanner } from "./VoiceLintBanner";

const ApprovalQuestion = lazyPage(() => import("./ApprovalQuestion").then((m) => m.ApprovalQuestion));

const OUTWARD_MESSAGE_CHANNELS = new Set([
  "message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli",
]);

/** Mirrors server proto.OutwardMessageChannel so edited cards bind the digest wherever the server requires it. */
function outwardMessageChannel(channel?: string): boolean {
  return channel !== undefined && OUTWARD_MESSAGE_CHANNELS.has(channel.trim().toLowerCase());
}

/** Mirrors server outboundvoice.outwardPreviewCard(ix). */
function outwardPreviewCard(ix: Interaction): boolean {
  if (outwardMessageChannel(ix.tool_name)) return true;
  const preview = ix.message_preview;
  return Boolean(preview && (preview.editable || outwardMessageChannel(preview.channel)));
}

/** A permission card: a command waiting for a line (#14527) has a card of its own, in this chunk so the chat's first
 *  screen carries none of it; any other is a tool approval. */
export function PermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  return isCommandInput(ix) ? <CommandInputCard ix={ix} /> : <ToolPermissionCard ix={ix} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />;
}

/** Where the "which subagent asks" line leads: with `sourceHref` it is a link; `onOpenSource` takes a plain click or
 *  Enter in the page instead of a navigation. Without `sourceHref` the line stays plain text. */
type SourceLink = { sourceLabel?: string; sourceHref?: string; onOpenSource?: () => void };

function ToolPermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  const [busy, setBusy] = useState<"allow" | "always" | "deny" | "deny-inline" | "dismiss" | null>(null);
  const [replyBusy, setReplyBusy] = useState(false);
  const [autoMenu, setAutoMenu] = useState<HTMLElement | null>(null);
  const autoPick = useRef<AutoAllowOption | null>(null);
  const [ackHardBlocks, setAckHardBlocks] = useState(false);
  const [values, setValues] = useState<Record<string, string>>({});
  const fieldIme = useComposition();
  const fieldInputs = useRef(new Map<string, HTMLInputElement>());
  useLayoutEffect(() => {
    const inputs = fieldInputs.current;
    setValues({});
    setAckHardBlocks(false);
    return () => { for (const input of inputs.values()) input.value = ""; };
  }, [ix.id, ix.created_at]);
  const question = useDecisionEditor(ix.created_at ?? "", ix);
  const questionOpen = Boolean(ix.can_clarify && question.value.open);
  const closeQuestion = () => question.change();
  const sending = useRef(false);
  const replyAttempt = useRef<{ target: string; id: string } | null>(null);
  const anyBusy = busy !== null || replyBusy;
  const sender = usePermissionSender(ix, { busy: anyBusy });
  const review = useApprovalReview(ix, sender.reviewToken);
  const decisionCard = useContext(DecisionCardContext);
  const action = approvalAction(ix);
  const impactLine = action.impact;
  const confirming = review.choice !== null;
  const go = async (body: Record<string, unknown>, kind: "allow" | "always" | "deny" | "deny-inline" | "dismiss") => {
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    setValues({});
    try {
      if (await resolve(ix, body)) dropInteractionCardDrafts(ix.id, ix.manager);
    } finally {
      sending.current = false;
      setBusy(null);
    }
  };
  const hasHardBlocks = Boolean(ix.lint_report?.hard_blocks?.length);
  const goAllow = async (body: Record<string, unknown>, kind: "allow" | "always") => {
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    setValues({});
    try {
      const payload: Record<string, unknown> = { ...body };
      if (hasHardBlocks && ackHardBlocks) {
        payload.ack_hard_blocks = true;
      }
      const editedText = typeof payload.edited_text === "string" && payload.edited_text !== "";
      const needsDigest = Boolean(ix.draft_sha256 || ix.lint_report) || (editedText && outwardPreviewCard(ix));
      if (needsDigest) {
        const effective = typeof payload.edited_text === "string" ? payload.edited_text : (ix.editable_text ?? "");
        const sha = effective !== "" ? await draftSha256(effective) : ix.draft_sha256;
        if (sha) payload.approved_text_sha256 = sha;
      }
      if (await resolve(ix, payload)) dropInteractionCardDrafts(ix.id, ix.manager);
    } finally {
      sending.current = false;
      setBusy(null);
    }
  };
  const editable = usePermissionText(ix, {
    reviewing: confirming,
    busy: anyBusy,
    denying: busy === "deny-inline",
    onDeny: (body) => void go(body, "deny-inline"),
  });
  useEffect(() => {
    setAckHardBlocks(false);
  }, [editable.text]);
  const tone = useOutboundToneAdapt(sender.selection, {
    scopeKey: sender.scopeKey,
    enabled: ix.editable_text !== undefined,
    text: editable.text,
    onApplyText: editable.applyText,
    manager: ix.manager,
    disabled: anyBusy || confirming,
  });
  const hardBlockSatisfied = !hasHardBlocks || editable.changed || ackHardBlocks;
  const canAllow = hardBlockSatisfied && editable.canAllow && sender.canAllow && !tone.converting && !(ix.fields ?? []).some((field) => !field.optional && !(values[field.key] ?? "").trim()) && outboundApprovalAllowed(ix);
  const { cancel: cancelReview } = review;
  useEffect(() => {
    if (confirming && !canAllow) cancelReview();
  }, [confirming, canAllow, cancelReview]);
  const allowResolution = () => {
    if (!canAllow) return null;
    const body = editable.allow();
    const senderBody = sender.payload();
    if (!body || !senderBody) return null;
    return { ...body, ...senderBody, ...(ix.fields?.length ? { values: Object.fromEntries(ix.fields.map((field) => [field.key, values[field.key] ?? ""])) } : {}) };
  };
  const replyPhrase = ix.owner_proposal ? ix.owner_approval_phrases?.[0] : undefined;
  const canReply = Boolean(replyPhrase) && canAllow && (!sender.hasOptions || sender.selectedKey === ix.default_sender);
  const reply = async () => {
    if (!replyPhrase || !canReply || sending.current) return;
    sending.current = true;
    setReplyBusy(true);
    try {
      const attempt = ownerApprovalAttempt(ix, replyAttempt.current);
      replyAttempt.current = attempt;
      const error = await replyOwnerApproval(ix, replyPhrase, attempt.id);
      if (error) toast(error, "error");
      else replyAttempt.current = null;
    } finally {
      sending.current = false;
      setReplyBusy(false);
    }
  };
  const approve = (asReply = false) => {
    if (anyBusy || sending.current || (asReply ? !canReply : !canAllow)) return;
    if (review.request(asReply ? "reply" : "allow")) return;
    if (asReply) {
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void goAllow(body, "allow");
  };
  const allowAlways = () => {
    if (anyBusy || sending.current || !canAllow || editable.changed || sender.hasOptions || hasHardBlocks || ix.fields?.length) return;
    if (review.request("always")) return;
    const body = allowResolution();
    if (body) void goAllow({ ...body, always: true }, "always");
  };
  // An auto-allow choice (#30587): the hub offered it (auto_allow_options) and checks the pick against the card again.
  const allowAuto = (option: AutoAllowOption) => {
    setAutoMenu(null);
    if (anyBusy || sending.current || !canAllow || editable.changed || sender.hasOptions || hasHardBlocks || ix.fields?.length) return;
    autoPick.current = option;
    if (review.request("auto")) return;
    const body = allowResolution();
    if (body) void goAllow({ ...body, always_allow: autoAllowChoice(option) }, "always");
  };
  const confirm = () => {
    if (!confirming || anyBusy || sending.current || !canAllow) return;
    const choice = review.choice;
    review.cancel();
    if (choice === "reply") {
      if (!canReply) return;
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    if (choice === "always") {
      void goAllow({ ...body, always: true }, "always");
      return;
    }
    if (choice === "auto") {
      if (autoPick.current) void goAllow({ ...body, always_allow: autoAllowChoice(autoPick.current) }, "always");
      return;
    }
    void goAllow(body, "allow");
  };
  // Enter allows (the Allow button), except while the independent question
  // editor is open, text/deny editing is active, or allowing is disabled. Deny is never a card-level key away.
  const keysPaused = confirming || anyBusy || questionOpen || editable.composing || tone.converting || !!autoMenu;
  const canEnter = !keysPaused && canAllow;
  const keys = useCardKeys({
    enter: () => {
      if (!canEnter || sending.current) return false;
      approve();
    },
  });
  // Opening confirmation is deliberate. Keep the guard for the incoming request, so its first confirmation tap lands.
  const tapGuard = useChatCardTapGuard(ix);
  const gated = ix.gated_command;
  const settings = ix.tool_name === "persona_settings";
  const title = settings && action.verbs.length === 1
    ? t("approval-action.action_settings")
    : action.verbs[0] === "unknown" && !gated && (!ix.tool_input || impactLine === "local_change")
      ? t("chat-interactions.permission_title", { tool: cardToolName(ix) })
      : t("approval-action.sentence", { actions: formatList(sentenceCaseActions(action.verbs.map(verb => t(`approval-action.action_${verb}`)))) });
  const subtitleParts = settings && impactLine === "local_change" ? [] : [
    impactLine === "local_read" || impactLine === "local_change"
      ? t(`approval-action.${impactLine}`) : t(`approval-impact.${impactLine}`),
  ];
  if (gated?.risk === "unknown" && impactLine !== "unknown") subtitleParts.push(t("chat-interactions.gated_script_unknown"));
  if (gated?.local_files) subtitleParts.push(t("chat-interactions.gated_local_files"));
  if (ix.read_paths_unconfirmed) subtitleParts.push(t("chat-interactions.read_paths_unconfirmed"));
  const dangerousConfirm = isDangerousConfirmImpact(review.impact);
  const canOfferAlways = !dangerousConfirm && !hasHardBlocks && !ix.fields?.length && !sender.hasOptions && offersAlways(ix) && !editable.changed;
  // The hub's own choices: offered also for outward actions, since each one is scoped, expires or is revocable, and
  // money, credentials and deletions never get any (server-side).
  const autoOptions = ix.auto_allow_options ?? [];
  const canOfferAuto = autoOptions.length > 0 && !hasHardBlocks && !ix.fields?.length && !sender.hasOptions && !editable.changed;
  const dotTone = impactLine === "local_read" || impactLine === "local_change" && !review.impact ? "needs" : "warm";
  return (
    <Card
      compact
      dotTone={dotTone}
      kicker={t("chat-interactions.permission_kicker")}
      title={title}
      subtitle={subtitleParts.join(" · ")}
      subtitleRole="status"
      subtitleTone={review.impact ? "attention" : undefined}
      previewWhenTitleHidden={gated?.script}
      cardKeys={{ ...keys, root: { ...keys.root, onKeyDown: (event) => permissionActionKeys(event, keysPaused, keys.root.onKeyDown) } }}
      tapGuard={tapGuard}
      onDismiss={!offersHandBack(ix) ? undefined : () => void go({ dismiss: true }, "dismiss")}
      busy={anyBusy}
      footer={
        <>
          {!confirming && ix.can_clarify && (
            <Button
              tone="quiet"
              disabled={anyBusy || question.value.sending}
              aria-expanded={questionOpen}
              onClick={() => questionOpen ? closeQuestion() : question.change({ ...question.value, open: true })}
              className="-ml-2 rounded-control px-2 text-ink-3 enabled:hover:text-ink"
            >
              {t("chat-interactions.have_question")}
            </Button>
          )}
          <span className="ml-auto flex flex-wrap items-center justify-end gap-2">
            <Button
              data-permission-action="deny"
              tone={editable.hasDenyNote ? (editable.denyOpen ? "secondary" : "primary") : "secondary"}
              busy={busy === "deny"}
              disabled={anyBusy}
              onClick={() => void go(editable.deny(), "deny")}
              className={cx("rounded-control", !editable.hasDenyNote && "bg-transparent text-ink-2 enabled:hover:bg-danger-wash enabled:hover:text-red")}
            >
              {t("chat-interactions.deny")}
            </Button>
            <RowConfirm open={confirming && canAllow} onCancel={review.cancel} onConfirm={confirm} alignEnd
              confirm={t("approval-impact.confirm")} busy={anyBusy} trigger={<span className="flex flex-wrap items-center justify-end gap-2">
              {/* Only where an Always is kept (offersAlways): never on the manager's own cards, fields, sender-option cards, or dangerous outward actions while confirmation is on. */}
              {canOfferAlways && (
                <Button data-permission-action="always" tone="secondary" busy={busy === "always"} disabled={anyBusy || !canAllow} onClick={allowAlways} className="rounded-control">
                  {t("chat-interactions.always_allow")}
                </Button>
              )}
              {canOfferAuto && (
                <Button data-permission-action="auto" tone="secondary" busy={busy === "always"} disabled={anyBusy || !canAllow} aria-haspopup="menu" aria-expanded={autoMenu !== null}
                  onClick={(event) => setAutoMenu(autoMenu ? null : event.currentTarget)} className="rounded-control">
                  {t("chat-interactions.auto_allow")}
                </Button>
              )}
              {replyPhrase && (
                <Button data-permission-action="reply" tone="secondary" busy={replyBusy} disabled={anyBusy || !canReply} onClick={() => approve(true)} className="rounded-control">
                  {t("chat-interactions.owner_reply", { phrase: replyPhrase })}
                </Button>
              )}
              <Button data-permission-action="allow" tone={editable.hasDenyNote ? "secondary" : "primary"} busy={busy === "allow"} disabled={anyBusy || !canAllow} onClick={() => approve()} className="rounded-control">
                {t("chat-interactions.allow")}
                {keys.focused && canEnter && <Kbd>Enter</Kbd>}
              </Button>
            </span>} />
          </span>
        </>
      }
    >
      <PermissionContextBlock ix={ix} context={decisionCard?.permissionContext} onJump={decisionCard?.viewSource} />
      <VoiceLintBanner
        report={ix.lint_report}
        acked={ackHardBlocks}
        onAckChange={setAckHardBlocks}
        edited={editable.changed}
        disabled={anyBusy || confirming}
      />
      <PermissionBody ix={ix} complex={action.complex} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} editedBody={ix.editable_text !== undefined ? editable.text : undefined} />
      {sender.renderPicker(tone)}
      {ix.fields?.map((field) => (
        <label key={field.key} className="mt-2 flex flex-col gap-1 text-meta font-medium text-ink">
          {field.label}
          <input
            ref={(input) => { if (input) fieldInputs.current.set(field.key, input); else fieldInputs.current.delete(field.key); }}
            type={field.secret ? "password" : "text"}
            value={values[field.key] ?? ""}
            onChange={(event) => setValues((current) => ({ ...current, [field.key]: event.target.value }))}
            {...fieldIme.handlers}
            onBlur={fieldIme.onBlur}
            onKeyDown={(event) => {
              if (event.key !== "Enter" || event.defaultPrevented || fieldIme.busy(event.nativeEvent)) return;
              event.preventDefault();
              event.stopPropagation();
              event.currentTarget.blur();
            }}
            placeholder={field.placeholder}
            disabled={anyBusy}
            required={!field.optional}
            autoComplete={field.secret ? "one-time-code" : "off"}
            autoCapitalize={field.secret ? "off" : undefined}
            autoCorrect={field.secret ? "off" : undefined}
            {...(field.secret ? SECRET_INPUT : {})}
            className="h-8 w-full min-w-0 rounded-control bg-surface px-2.5 text-meta text-ink shadow-btn outline-none placeholder:text-ink-3"
          />
        </label>
      ))}
      {editable.editor}
      {questionOpen && <Suspense fallback={null}><ApprovalQuestion ix={ix} busy={anyBusy} onClose={closeQuestion} editor={question} /></Suspense>}
      {canOfferAlways && alwaysScope(ix) && <p className="mt-2 text-label leading-relaxed text-ink-3">{alwaysScope(ix)}</p>}
      {canOfferAuto && <p className="mt-2 text-label leading-relaxed text-ink-3">{t("chat-interactions.auto_allow_footer")}</p>}
      {canOfferAuto && autoMenu && (
        <Menu anchor={autoMenu} onClose={() => setAutoMenu(null)} align="right" side="top" width={300} header={t("chat-interactions.auto_allow_menu")}
          items={autoOptions.map((option) => ({
            key: `${option.scope}:${option.duration}`,
            label: autoAllowLabel(option),
            detail: autoAllowDetail(option, cardToolName(ix)),
            onSelect: () => allowAuto(option),
          }))} />
      )}
    </Card>
  );
}

const SETTINGS_DIFF_MIN_CHARS = 80;

interface SettingsTextChange {
  setting: string;
  before: string;
  after: string;
  note?: string;
  truncated: boolean;
}

/** Extract a non-sensitive long or multi-line persona_settings change for line-level diff preview and full-text
 *  expansion. Short single-line settings stay compact on the hub's summary; redacted or secret-field cards never
 *  render plaintext diffs. */
function settingsTextChange(ix: Interaction): SettingsTextChange | null {
  if (ix.tool_name !== "persona_settings") return null;
  if (ix.fields?.some((f) => f.secret)) return null;
  const input = ix.tool_input;
  if (!input || typeof input !== "object" || input.redacted === true) return null;
  if (typeof input.before !== "string" || typeof input.after !== "string") return null;
  const { before, after } = input;
  const longOrMultiline =
    before.includes("\n") || after.includes("\n") || before.length > SETTINGS_DIFF_MIN_CHARS || after.length > SETTINGS_DIFF_MIN_CHARS;
  if (!longOrMultiline) return null;
  const setting =
    typeof input.setting === "string" && input.setting.trim()
      ? input.setting.trim()
      : typeof input.key === "string"
        ? input.key.trim()
        : "";
  const note = typeof input.note === "string" && input.note.trim() ? input.note.trim() : undefined;
  return { setting, before, after, note, truncated: input.truncated === true };
}

/** The card's source and original evidence. */
export function PermissionBody({ ix, sourceLabel, sourceHref, onOpenSource, complex = approvalAction(ix).complex, editedBody }: { ix: Interaction; complex?: boolean; editedBody?: string } & SourceLink) {
  // a subagent's call (Claude Code sends its parent's session with agent_id and agent_type): say which one asks
  // (#4376); the main session's own cards (agent_type alone, as `claude --agent x` sets it, or "main") say nothing
  const from = sourceLabel ?? permissionFrom(ix);
  // a plain left click or a keyboard Enter goes to onOpenSource; modifier and middle clicks, and a link with no
  // callback, keep the browser's own navigation (new tab, new window, copy link)
  const openSource = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!onOpenSource || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    onOpenSource();
  };
  return (
    <div className="flex flex-col gap-2">
      {from &&
        (sourceHref ? (
          <p data-permission-from title={from} className="flex min-w-0 text-label leading-snug text-ink-3">
            <a
              href={sourceHref}
              onClick={openSource}
              className="relative -my-4 flex w-full min-w-0 items-center rounded-sm py-4 underline underline-offset-2 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
            >
              <span className="truncate">{from}</span>
            </a>
          </p>
        ) : (
          <p data-permission-from title={from} className="truncate text-[12px] leading-snug text-ink-3">{from}</p>
        ))}
      <MessagePreviewBlock ix={ix} editedBody={editedBody} />
      {ix.gated_command || (ix.tool_name !== "persona_settings" && ix.tool_input && Object.keys(ix.tool_input).length > 0)
        ? <ApprovalDetails ix={ix} complex={complex} />
        : <ToolPermissionDetails ix={ix} />}
    </div>
  );
}

/** The outgoing message of a single send/reply, up front: who or which chat it goes to, who it @-mentions, and its
 *  full text with line breaks. The body is shown in place, never folded: Allow is gated on the same completeness
 *  review (`outboundBodyReview`), and a server cut or a missing body blocks Allow until the content is complete. */
function MessagePreviewBlock({ ix, editedBody }: { ix: Interaction; editedBody?: string }) {
  const review = outboundBodyReview(ix);
  const preview = ix.message_preview;
  if (!review) return null;
  const target = preview?.target_name?.trim() || preview?.target_id?.trim() || "";
  const mentions = (preview?.mentions ?? []).filter((m) => m.trim());
  const replyPreview = preview?.reply_preview?.trim() || preview?.reply_to?.trim() || "";
  // After an edit the collapsed body shows the draft that will actually be submitted; a blank edit falls back.
  const edited = editedBody?.trim() ? editedBody : null;
  const body = edited ?? review.body;
  const hasContent = Boolean(target || mentions.length || review.subject || replyPreview || review.attachments.length || body || review.blocked);
  const truncationReason = review.truncationReason ?? t("approval-action.message_preview_truncated_reason_unknown");
  const truncationNotice = review.originalRunes !== null
    ? t("approval-action.message_preview_truncated_meta", { reason: truncationReason, original: review.originalRunes })
    : t("approval-action.message_preview_truncated_meta_unknown_length", { reason: truncationReason });
  if (!hasContent) return null;
  return (
    <div data-message-preview="" className="flex min-w-0 flex-col gap-1.5 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
      {target && (
        <p data-message-preview-target={preview?.target_kind || ""} className="flex min-w-0 items-baseline gap-1.5 text-label text-ink-2">
          <span className="shrink-0 text-submeta font-medium text-ink-3">{t("approval-action.message_preview_to")}</span>
          <span className="min-w-0 break-words font-medium text-ink">{target}</span>
        </p>
      )}
      {mentions.length > 0 && (
        <p data-message-preview-mentions="" className="flex min-w-0 flex-wrap items-center gap-1 text-label text-ink-2">
          <span className="shrink-0 text-submeta font-medium text-ink-3">{t("approval-action.message_preview_mentions")}</span>
          {mentions.map((m) => (
            <span key={m} className="rounded-control bg-surface px-1.5 py-0.5 text-submeta text-ink shadow-hairline">@{m}</span>
          ))}
        </p>
      )}
      {review.subject && (
        <p data-message-preview-subject="" className="flex min-w-0 items-baseline gap-1.5 text-label text-ink-2">
          <span className="shrink-0 text-submeta font-medium text-ink-3">{t("approval-action.message_preview_subject")}</span>
          <span className="min-w-0 break-words font-medium text-ink">{review.subject}</span>
        </p>
      )}
      {replyPreview && (
        <p data-message-preview-reply="" className="flex min-w-0 items-baseline gap-1.5 text-label text-ink-2">
          <span className="shrink-0 text-submeta font-medium text-ink-3">{t("approval-action.message_preview_reply")}</span>
          <span className="min-w-0 break-words text-ink">{replyPreview}</span>
        </p>
      )}
      {review.attachments.length > 0 && (
        <div data-message-preview-attachments="" className="flex min-w-0 flex-col gap-1">
          <span className="text-submeta font-medium text-ink-3">{t("approval-action.message_preview_attachments")}</span>
          {review.attachments.map((name, index) => (
            <span key={index} className="min-w-0 break-words text-meta leading-relaxed text-ink">{name}</span>
          ))}
        </div>
      )}
      {body && (
        <p role="group" aria-label={t("approval-action.message_preview_body")} data-message-preview-body=""
          className="min-w-0 whitespace-pre-wrap break-words text-meta leading-relaxed text-ink">
          {body}
        </p>
      )}
      {review.textless && (
        <p data-message-preview-no-body="" className="text-submeta text-ink-3">{t("approval-action.message_preview_no_body")}</p>
      )}
      {review.blocked && review.reasonKey && (
        <p data-message-preview-blocked="" data-message-preview-truncated={review.truncated || undefined}
          className="text-submeta leading-relaxed text-attention">
          {t(review.reasonKey)}
        </p>
      )}
      {review.truncated && (
        <p data-message-preview-truncated-note="" data-message-preview-truncation-reason={review.truncationReason ?? undefined}
          data-message-preview-original-runes={review.originalRunes ?? undefined}
          className="text-submeta leading-relaxed text-attention">
          {truncationNotice}
          {review.hasEditableDraft && !review.blocked && ` ${t("approval-action.message_preview_truncated_editable")}`}
        </p>
      )}
    </div>
  );
}

/** The background that motivated the call: the assistant's own explanation just before it (or the node-supplied
 *  context_text when the transcript is not loaded), with a jump to that message in the chat. Detached dock cards
 *  otherwise show only the command and leave the owner guessing why it runs. */
function PermissionContextBlock({ ix, context, onJump }: { ix: Interaction; context?: PermissionContext; onJump?: () => void }) {
  const rationale = context?.rationale?.text?.trim() ?? "";
  const request = context?.request?.text?.trim() ?? "";
  const serverText = stripPermissionProtocol(ix.context_text ?? "");
  // Prefer the transcript-derived text (it anchors a real message); the hook's context_text covers surfaces without items.
  const text = rationale || serverText || request;
  if (!text) return null;
  const jumpable = Boolean(onJump && context?.sourceItemId);
  return (
    <div data-permission-context="" className="flex min-w-0 flex-col gap-1 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
      <div className="flex min-w-0 items-center gap-1 text-submeta font-medium text-ink-3">
        <Icon name="quote" size={12} className="shrink-0" />
        <span className="truncate">{t("chat-interactions.permission_context_label")}</span>
        {jumpable && (
          <button
            type="button"
            data-permission-context-jump=""
            onClick={onJump}
            className="touch-hit ml-auto inline-flex shrink-0 items-center gap-1 rounded-sm font-sans font-medium whitespace-nowrap text-ink-3 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
          >
            <Icon name="cornerDownRight" size={12} />
            {t("chat-interactions.permission_context_jump")}
          </button>
        )}
      </div>
      <CardText
        id={`${ix.id}:context-background`}
        title={detailsTitle(ix)}
        text={text}
        look="markdown"
        lines={3}
      />
    </div>
  );
}

/** Raw material under its own fold inside Details (DESIGN_SYSTEM 3.10.1 "Original"): closed by default, with Copy. */
function Original({ text, testId, label }: { text: string; testId: string; label?: string }) {
  return (
    <div className="flex min-w-0 flex-col">
      {label && <p className="mb-1 text-submeta text-ink-3">{label}</p>}
      <Disclosure kind="raw" testId={testId}>
        <ErrorDetailsText text={text} />
      </Disclosure>
    </div>
  );
}

/** What the card's title says it is for, in its own words: the panel's title. */
function detailsTitle(ix: Interaction): string {
  return cardChatName(ix) || cardToolName(ix) || t("ui-disclosure.details");
}

const VOICE_LINT_FALLBACK_WARNING_PREFIX =
  /^(?:\[Check before sending\]|\[Pre-send check\]|【发送前核对】|【送信前確認】|【送信前チェック】)[^\n]*(?:(?:\r?\n){1,2}|$)/;

/** Strip the N-1 plain-text hard-block prefix prepended by the server once the structured VoiceLintBanner renders it. */
function summaryForPermissionBody(ix: Interaction): string | undefined {
  const summary = ix.summary;
  if (!summary || !ix.lint_report?.hard_blocks?.length) return summary;
  const stripped = summary.replace(VOICE_LINT_FALLBACK_WARNING_PREFIX, "");
  return stripped.trim() ? stripped : undefined;
}

function ApprovalDetails({ ix, complex }: { ix: Interaction; complex: boolean }) {
  const explanation = useApprovalExplanation(ix, complex);
  const gated = ix.gated_command;
  const command = approvalCommand(ix);
  // Array-form commands keep their argument boundaries.
  const commandText = Array.isArray(command) ? JSON.stringify(command) : command;
  const input = ix.tool_input ?? {};
  const commandKey = typeof command === "string" ? (input.command === command ? "command" : "cmd") : undefined;
  const parameters = commandKey ? Object.fromEntries(Object.entries(input).filter(([key]) => key !== commandKey)) : input;
  const diffs = DIFF_TOOLS.has(ix.tool_name ?? "")
    ? editDiffs({ id: ix.id, seq: 0, role: "assistant", kind: "tool_use", tool_name: ix.tool_name, tool_input: input })
    : null;
  const reason = permissionReason(ix.agent, ix.reason);
  // On a card of Antigravity Desktop the reason says that the last answer went wrong: that is said on the card itself.
  const notice = ix.agent === "antigravity-desktop" ? reason : "";
  const summary = summaryForPermissionBody(ix);
  // Extensions can supply the recipient and message in the hub's summary, while their raw arguments carry IDs.
  const context = !gated && !command && !permissionDetail(ix.tool_name, input) ? summary : undefined;
  const look = ix.format === "markdown" ? "markdown" : "text";
  const outward = ix.outward_write === true;
  const trusted = summary && !context && summary !== command && (!gated || !gated.script && gated.risk !== "unknown") ? summary : undefined;
  const title = detailsTitle(ix);
  const explanationLabel = explanation && t("approval-action.ai_label");
  return (
    <>
      {notice && <p data-approval-notice="" className="text-meta leading-relaxed whitespace-pre-wrap text-ink-2">{notice}</p>}
      {/* the hub's sentence, a few lines of it: its whole text is in Details, with the rest */}
      {context && <CardText id={`${ix.id}:context`} title={title} text={context} look={look} outward={outward} details={false} data-approval-context="" />}
      {explanation && (
        <div className="flex min-w-0 flex-col gap-0.5">
          <p className="text-submeta font-medium text-ink-2">{explanationLabel}</p>
          <CardText id={`${ix.id}:explanation`} title={title} text={explanation} lines={2} details={false} data-approval-explanation-preview="" />
        </div>
      )}
      {commandText && (
        <ApprovalCommandPreview key={ix.id} commandText={commandText} />
      )}
      <div className="flex flex-wrap items-center gap-x-2 text-label">
        {gated && <span data-gated-risk={gated.risk} className="text-ink-2">{gatedCommandRiskLabel(gated.risk)}</span>}
        <CardDetails id={`${ix.id}:details`} title={title} testId="approval-details-toggle" className={gated ? "ml-0" : undefined}>
          <div aria-live="polite" data-approval-details>
            {explanation && <div className="text-label text-ink-2" data-approval-explanation>
              <p className="font-medium">{explanationLabel}</p>
              <p className="break-words">{explanation}</p>
            </div>}
          </div>
          {context && <WholeText text={context} look={look} outward={outward} />}
          {ix.tool_name && <p className="break-words text-label text-ink-3">{ix.tool_name}</p>}
          {gated?.references?.length && (gated.script || !command) ? (
            <p className="break-words text-label text-ink-3">{gated.references.join(" · ")}</p>
          ) : null}
          {/* the complete command, including any trailing line breaks in shell text */}
          {commandText !== undefined && <pre className={COMMAND_WELL} data-gated-command={gated ? "" : undefined} data-approval-command>{commandText}</pre>}
          {diffs && diffs.length > 0 && <div className="flex flex-col gap-2"><DiffBlocks diffs={diffs} wrap /></div>}
          {reason && !notice && <p className="whitespace-pre-wrap text-label text-ink-2">{reason}</p>}
          {trusted && <p className="whitespace-pre-wrap text-label text-ink-2" data-gated-trusted-summary={gated ? "" : undefined}>{trusted}</p>}
          {Object.keys(parameters).length > 0 && (
            <div data-approval-parameters>
              <Original text={JSON.stringify(parameters, null, 2)} testId="approval-parameters-original" label={t("chat-interactions.gated_parameters")} />
            </div>
          )}
          {context && look === "markdown" && <Original text={context} testId="approval-context-original" />}
        </CardDetails>
      </div>
    </>
  );
}

/** Compact single-line collapsible command row inside `ApprovalDetails`: long or multi-line commands fold to one
 *  truncated monospace line by default with an understated Expand / Collapse toggle, while short single-line commands
 *  render cleanly on one line without extra chrome. */
function ApprovalCommandPreview({ commandText }: { commandText: string }) {
  const full = commandText.replace(/\s+$/, "");
  const lines = full.split("\n");
  const multiline = lines.length > 1;
  const previewLine = multiline ? (lines.find((line) => line.trim()) ?? lines[0]) : full;
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => {
    setExpanded(false);
  }, [full]);
  const clamp = useClamped<HTMLDivElement>(expanded, "x", previewLine);
  const collapsible = multiline || clamp.cut;
  const bodyId = useId();
  const expandFromRow = () => {
    if (!collapsible || expanded) return;
    if (typeof window !== "undefined" && window.getSelection?.()?.toString()) return;
    setExpanded(true);
  };
  return (
    <div
      data-approval-command-row=""
      data-expanded={expanded ? "true" : "false"}
      className={cx(
        "flex min-w-0 gap-2 rounded-control bg-inset px-2.5 py-1.5 shadow-hairline",
        expanded ? "items-start" : "items-center",
      )}
    >
      <div
        id={bodyId}
        ref={clamp.ref}
        data-approval-command-preview=""
        onClick={!expanded && collapsible ? expandFromRow : undefined}
        className={cx(
          "min-w-0 flex-1 font-mono text-submeta leading-relaxed",
          expanded
            ? "whitespace-pre-wrap break-words text-ink"
            : cx("truncate text-ink-2", collapsible && "cursor-pointer"),
        )}
      >
        {expanded ? full : previewLine}
      </div>
      {collapsible && (
        <button
          type="button"
          data-approval-command-toggle=""
          aria-expanded={expanded}
          aria-controls={bodyId}
          onClick={() => setExpanded((value) => !value)}
          className="touch-hit shrink-0 rounded-sm font-sans text-submeta font-medium leading-relaxed whitespace-nowrap text-ink-3 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 motion-reduce:transition-none"
        >
          {t(expanded ? "ui-disclosure.collapse" : "ui-disclosure.expand")}
        </button>
      )}
    </div>
  );
}

/** A command in the Details panel: the code well, wrapped, never scrolling (the panel scrolls). */
const COMMAND_WELL = "rounded-control bg-inset px-2.5 py-2 font-mono text-label leading-relaxed whitespace-pre-wrap break-words text-ink-2 shadow-hairline";

/** Regular tools keep their field-by-field preview; their raw parameters are the Original under Details. */
function ToolPermissionDetails({ ix }: { ix: Interaction }) {
  const input = ix.tool_input ?? {};
  const hasInput = Object.keys(input).length > 0;
  const detail = permissionDetail(ix.tool_name, input);
  const approvalDiff = settingsApprovalDiff(ix);
  const settingsChange = approvalDiff ? null : settingsTextChange(ix);
  const settingsDiffs = useMemo(
    () => (settingsChange ? [lineDiff(settingsChange.before, settingsChange.after)] : null),
    [settingsChange?.before, settingsChange?.after],
  );
  const settingsStats = useMemo(() => (settingsDiffs ? diffStats(settingsDiffs) : null), [settingsDiffs]);
  const reason = permissionReason(ix.agent, ix.reason);
  const summary = summaryForPermissionBody(ix);
  const extra = detail ? summaryExtra(summary, detail.fields) : "";
  const extraShown = extra && extra !== detail?.note && extra !== reason && !detail?.fields.some((f) => f.value === extra);
  const lead = detail || approvalDiff || settingsChange ? undefined : summary?.trim();
  const hasPreview = Boolean(detail || approvalDiff || settingsChange || lead);
  const look = ix.format === "markdown" ? "markdown" : "text";
  const outward = ix.outward_write === true;
  const title = detailsTitle(ix);
  // The optional presentation never falls through into Original for an unreadable or redacted card.
  const originalInput = ix.tool_name === "persona_settings" && Object.hasOwn(input, "settings_diff")
    ? Object.fromEntries(Object.entries(input).filter(([key]) => key !== "settings_diff"))
    : input;
  const inputText = hasInput ? JSON.stringify(originalInput, null, 2) : "";
  // the card's Details hold the whole lead with the raw input: the lead offers none of its own then
  const leadInDetails = Boolean(lead) && (hasInput || look === "markdown");
  const structuredPreview = approvalDiff && <SettingsApprovalDiff diff={approvalDiff} />;
  return (
    <>
      {reason && <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink-2">{reason}</p>}
      {detail?.note && <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink">{detail.note}</p>}
      {detail?.fields.map((f) => (
        <div key={f.label}>
          <div className="mb-1 text-submeta font-medium text-ink-3">{t(`chat-interactions.field_${f.label}`)}</div>
          <CardText id={`${ix.id}:field:${f.label}`} title={title} text={f.value} look="code" lines={4} />
        </div>
      ))}
      {structuredPreview && (
        <CardFold id={`${ix.id}:structured-settings`} title={title} always whole={
          <>
            {structuredPreview}
            <Original text={inputText} testId="permission-input-original" />
          </>
        }>
          {structuredPreview}
        </CardFold>
      )}
      {settingsChange && settingsDiffs && (
        <div className="flex flex-col gap-2" data-settings-change>
          {(settingsChange.setting || (settingsStats && (settingsStats.add > 0 || settingsStats.del > 0))) && (
            <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5" data-settings-diff-header>
              {settingsChange.setting && <span className="min-w-0 text-xs font-medium text-ink">{settingsChange.setting}</span>}
              {settingsStats && (settingsStats.add > 0 || settingsStats.del > 0) && (
                <span className="flex items-center gap-1.5 font-mono text-xs tabular-nums">
                  {settingsStats.add > 0 && <span className="text-diff-add-fg">+{settingsStats.add}</span>}
                  {settingsStats.del > 0 && <span className="text-diff-del-fg">−{settingsStats.del}</span>}
                </span>
              )}
            </div>
          )}
          {settingsChange.note && <p className="text-xs leading-relaxed whitespace-pre-wrap text-ink-2">{settingsChange.note}</p>}
          <div>
            <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_changes")}</div>
            {/* what changes, as many rows as fit; the whole change and the exact before and after are in Details */}
            <CardFold
              id={`${ix.id}:settings`}
              title={title}
              always
              data-settings-diff=""
              whole={
                <>
                  <DiffBlocks diffs={settingsDiffs} wrap />
                  <div className="flex flex-col gap-3" data-settings-full-change>
                    <Original text={settingsChange.before || t("chat-interactions.empty_value")} testId="settings-before-original" label={t("chat-interactions.field_before")} />
                    <Original text={settingsChange.after || t("chat-interactions.empty_value")} testId="settings-after-original" label={t("chat-interactions.field_after")} />
                  </div>
                  {hasInput && <Original text={inputText} testId="permission-input-original" />}
                </>
              }
            >
              <DiffBlocks diffs={settingsDiffs} wrap />
            </CardFold>
          </div>
          {settingsChange.truncated && <p className="text-submeta text-ink-3">{t("chat-interactions.diff_truncated")}</p>}
        </div>
      )}
      {extraShown && <p className="text-label leading-relaxed whitespace-pre-wrap text-ink-2">{extra}</p>}
      {lead && <CardText id={`${ix.id}:lead`} title={title} text={lead} look={look} outward={outward} details={!leadInDetails} data-approval-lead="" />}
      {/* nothing else says what it asks: its parameters, a few lines of them */}
      {!hasPreview && hasInput && <CardText id={`${ix.id}:input`} title={title} text={inputText} look="code" lines={4} data-permission-input="" />}
      {/* the raw parameters (and a Markdown text's source) under Details, where there is something to say beside them */}
      {hasPreview && !approvalDiff && !settingsChange && (hasInput || (lead && look === "markdown")) && (
        <CardDetails id={`${ix.id}:details`} title={title} testId="permission-details-toggle">
          {lead && <WholeText text={lead} look={look} outward={outward} />}
          {hasInput && <Original text={inputText} testId="permission-input-original" />}
          {lead && look === "markdown" && <Original text={lead} testId="permission-lead-original" />}
        </CardDetails>
      )}
    </>
  );
}
