// What can be done with one item besides reading it (docs/assistant/inbox.md "Item actions"): "AI draft reply" (a reply in the
// user's voice, edited and sent from here) and "Hand to AI" (the item as <persona-context> to Persona or a running agent;
// Persona's main conversation may then write back to the item).
import { defaultManager, otherManager } from "../../lib/manager-choice";
import { BindingDialog } from "../../features/external-sources/BindingDialog";
import type { ExternalSourceBindingEditorProps } from "../../features/external-sources/ExternalSourceBindingEditor";
import { useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, errorText } from "../../lib/api";
import { adoptConversation, sendToSession } from "../../lib/outbox";
import { baseName, sessionTitle, stateOf } from "../../lib/format";
import { agentDraft, connectorReference, draftWithAgent, isLark, itemKey, itemPath, itemRequest, keepDropped, sendReply, useDroppedChanges, setDone, unsentReplies, type InboxHandoff, type InboxItem } from "../../lib/inbox";
import { conversationChoices, conversationChoicesInMenu, sessionTargetPath, startTarget, storedHandOffTarget, type ConversationChoice, type HandOffTarget } from "../../lib/inbox-handoff";
import { docChangeKey, docChangeLine, HANDOFF_PRESETS, handOffContext, handOffMessage, keptChanges, openInboxConversation, recordHandOff } from "../../lib/inbox-page";
import { hasFinePointer } from "../../lib/viewport";
import { machineWithHub } from "../../lib/mesh";
import { navigate } from "../../lib/router";
import { openNewAgent } from "../../lib/new-agent";
import { followedBinding, machineLaunchers, pickerLauncher, type PickerTier, type UnavailableLauncher } from "../../lib/launcher-models";
import { modelPurpose, modelSummary, type ModelBinding } from "../../lib/model-config";
import { formatFollowDetail, resolveFollowBinding } from "../../lib/new-agent-follow";
import type { ModelChoice } from "../../lib/new-agent-panel";
import { readModels } from "../../lib/session-models";
import { launcherBlock } from "../../lib/launcher-health";
import { providersPath } from "../../lib/readiness";
import { settingsHref } from "../settings/nav";
import { NewAgentModel } from "../NewAgentModel";
import { refreshAssistant, useStore } from "../../lib/store";
import type { Launcher, Machine, Session } from "../../lib/types";
import { agentTarget, storedConversationPath } from "../../lib/handoff-memory";
import { t } from "../../i18n";
import { Button, cx, Dialog, Loading, Spinner, toast } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { Icon } from "../../ui/icons";
import { Spark } from "./InboxParts";
import { useItemReadOnly } from "./item-write-gate";
import { handOffAgents, Target, TARGET_SUB } from "./HandOffTargets";
import { handoffContent } from "./handoff-content";
import { hasConversationOverflow, otherConversationChoices, readHandoffConversations, useRememberedConversation } from "./handoff-conversations";
import { handOffs, queueHandOff, recallInboxHandOff, rememberInboxHandOff, targetName } from "./handoff-send";
import { OutboundSenderPicker, useOutboundSenderSelection, useOutboundToneAdapt } from "../chat/outbound-sender";
import { invalidateInboxSenders, isEligibleInboxSenderItem, isSenderInvalidationCode, useInboxSenders } from "./outbound-senders";
import { spaceLabel } from "../../lib/space-name";

export function InboxExternalSourceDialog({ item, source, onClose }: {
  item: InboxItem;
  source: NonNullable<ExternalSourceBindingEditorProps["source"]>;
  onClose: () => void;
}) {
  return <BindingDialog manager={item.manager ?? defaultManager()} source={source} onClose={onClose} />;
}

// A dialog's error under its controls.
const ERROR = "mt-2 text-[12px] text-red";

export function draftTitle(it: InboxItem): string {
  if (it.moment) return t("inbox-inboxdialogs.title_moment");
  if (it.doc) return t("inbox-inboxdialogs.title_comment", { title: it.title });
  if (it.connector) {
    // A pull request / issue is commented on ("Comment #12"); a chat is answered.
    const ref = connectorReference(it);
    return ref ? t("inbox-inboxdialogs.title_comment", { title: ref.split("/").pop() ?? "" }) : t("inbox-inboxdialogs.title_reply_to", { title: it.title });
  }
  return isLark(it) ? t("inbox-inboxdialogs.title_reply_to", { title: it.title }) : t("inbox-inboxdialogs.title_reply_mail");
}

/** The drafted reply, editable; "Rewrite" asks again with an instruction; "Send" replies and files the item as done. */
export function DraftDialog(props: { item: InboxItem; onClose: () => void }) {
  return <DraftEditor key={itemKey(props.item)} {...props} />;
}

function DraftEditor({ item, onClose }: { item: InboxItem; onClose: () => void }) {
  const readOnly = useItemReadOnly(item);
  const machines = useStore((s) => s.machines);
  const assistant = useStore((s) => s.assistant);
  const key = itemKey(item);
  const agentText = agentDraft(item);
  const [draftMode, setDraftMode] = useState<"quick" | "agent">("quick");
  const [text, setText] = useState(() => unsentReplies.get(key) ?? agentText ?? "");
  const [instruction, setInstruction] = useState("");
  // with nothing to show yet it drafts as it opens (below): busy from the first frame, so the text is not offered before it
  const [loading, setLoading] = useState(() => !unsentReplies.has(key) && !agentText);
  const [error, setError] = useState("");
  const larkCLI = item.source === "larkcli" && !!item.connector?.can_reply;
  // unticked proposed changes are kept with the text: the item's draft card shows and sends the same
  const dropped = useDroppedChanges(key);
  const proposed = agentText ? item.agent?.changes ?? [] : [];
  const kept = keptChanges(item, dropped);
  const eligibleSenders = !readOnly && kept.length === 0 && isEligibleInboxSenderItem(item);
  const senders = useInboxSenders({
    itemId: item.id,
    manager: item.manager,
    enabled: eligibleSenders,
  });
  const sender = useOutboundSenderSelection({
    scopeKey: key,
    options: senders.options,
    defaultSender: senders.defaultSender,
    loading: eligibleSenders && senders.loading,
  });
  const generation = useRef(0);
  const agent = item.agent;
  const mid = agent?.machine_id;
  const sid = agent?.session_id;
  const box = useRef<HTMLTextAreaElement>(null);
  const focused = useRef(false);
  const mounted = useRef(true);
  const quickTabRef = useRef<HTMLButtonElement>(null);
  const agentTabRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  // On-demand Agent drafting state (lazily loads inbox.agent launchers & profile tiers only when switched to "agent" mode).
  // Prefer assistant.machine_id only when online (or not yet listed); otherwise fall back to an online machine.
  const agentMachine = useMemo(() => {
    const preferred = assistant?.machine_id;
    if (preferred) {
      const matched = machines.find((m) => m.id === preferred);
      if (!matched || matched.online) return preferred;
    }
    return machines.find((m) => m.online)?.id ?? "";
  }, [assistant?.machine_id, machines]);

  const [agentInstruction, setAgentInstruction] = useState("");
  const [agentLaunchers, setAgentLaunchers] = useState<Launcher[]>([]);
  const [agentUnavailable, setAgentUnavailable] = useState<UnavailableLauncher[]>([]);
  const [agentTiers, setAgentTiers] = useState<PickerTier[]>([]);
  const [agentConfigured, setAgentConfigured] = useState<ModelBinding | null>(null);
  const [agentDefaultLabel, setAgentDefaultLabel] = useState("");
  const [agentLaunchersReady, setAgentLaunchersReady] = useState(false);
  const [agentLaunchersErr, setAgentLaunchersErr] = useState("");
  const [agentReloadSeq, setAgentReloadSeq] = useState(0);
  const [agentChoice, setAgentChoice] = useState<ModelChoice>({ launcher: "", model: "", effort: "" });
  const [agentTier, setAgentTier] = useState<PickerTier | null>(null);
  const [agentSubmitting, setAgentSubmitting] = useState(false);
  const [agentStarted, setAgentStarted] = useState<InboxHandoff | null>(null);
  const [agentError, setAgentError] = useState("");

  useEffect(() => {
    setAgentChoice({ launcher: "", model: "", effort: "" });
    setAgentTier(null);
    setAgentLaunchers([]);
    setAgentUnavailable([]);
    setAgentTiers([]);
    setAgentConfigured(null);
    setAgentDefaultLabel("");
    setAgentLaunchersReady(false);
    setAgentLaunchersErr("");
    setAgentError("");
  }, [agentMachine, item.manager]);

  useEffect(() => {
    if (draftMode !== "agent" || !agentMachine) return;
    const controller = new AbortController();
    const { signal } = controller;
    setAgentLaunchersReady(false);
    setAgentLaunchersErr("");
    const mgr = otherManager(item.manager);
    Promise.all([
      machineLaunchers(agentMachine, { purpose: "inbox.agent", manager: mgr, signal }),
      modelPurpose("inbox.agent", mgr).catch((e) => {
        if (e instanceof ApiError && e.status === 404) return null;
        throw e;
      }),
    ])
      .then(([r, config]) => {
        if (signal.aborted) return;
        const ls = r.launchers ?? [];
        const hasUnified = config !== null || Boolean(r.default);
        const effective = hasUnified ? resolveFollowBinding(r.default, config ? (config.purpose.effective ?? {}) : null) : null;
        setAgentLaunchers(ls);
        setAgentUnavailable(r.unavailable ?? []);
        setAgentTiers(r.tiers ?? []);
        setAgentConfigured(effective);
        setAgentDefaultLabel(config ? modelSummary(config.purpose, config.providers) : "");
        setAgentLaunchersReady(true);
      })
      .catch((e) => {
        if (!signal.aborted) {
          setAgentLaunchersErr(errorText(e));
          setAgentLaunchersReady(true);
        }
      });
    return () => controller.abort();
  }, [draftMode, agentMachine, item.manager, agentReloadSeq]);

  const agentFollowed = followedBinding(agentChoice.launcher, agentConfigured);
  const agentRuns = agentLaunchersReady ? pickerLauncher(agentChoice.launcher, agentFollowed) : "";
  useEffect(() => {
    if (draftMode !== "agent" || !agentMachine || !agentRuns) return;
    void readModels(agentMachine, agentRuns, { first: true });
  }, [draftMode, agentMachine, agentRuns]);

  const agentDefaultLauncher = agentConfigured?.provider?.startsWith("launcher.") ? agentConfigured.provider.slice("launcher.".length) : "";
  const agentDefaultBlock = agentDefaultLauncher ? launcherBlock(agentLaunchers.find((l) => l.name === agentDefaultLauncher)) : undefined;
  const agentFollowDetail = agentConfigured ? formatFollowDetail(agentConfigured, agentDefaultLauncher, undefined, agentLaunchers) : "";
  const noUsableLaunchers = Boolean(agentMachine && agentLaunchersReady && !agentLaunchersErr && agentLaunchers.length === 0);
  const canStartAgent = !readOnly && Boolean(agentMachine) && !agentSubmitting && !noUsableLaunchers;

  const pickAgentChoice = (c: ModelChoice, preset: PickerTier | null = null) => {
    const changed = c.launcher !== agentChoice.launcher || c.model !== agentChoice.model || c.effort !== agentChoice.effort || c.runtime !== agentChoice.runtime || c.channel !== agentChoice.channel;
    if (preset || changed) setAgentTier(preset);
    setAgentChoice(c);
  };
  const pickAgentTier = (x: PickerTier) => {
    pickAgentChoice({ launcher: x.launcher, model: x.model ?? "", effort: x.effort ?? "" }, x);
  };
  const followAgentDefault = () => pickAgentChoice({ launcher: "", model: "", effort: "" }, null);

  // Save as text changes (the draft card shows it): navigation can unmount without onClose, and sendReply owns
  // clearing/restoring on send.
  const keepText = (value: string) => {
    unsentReplies.set(key, value);
    setText(value);
  };
  const tone = useOutboundToneAdapt(sender, {
    scopeKey: key,
    enabled: eligibleSenders && !loading,
    text,
    onApplyText: keepText,
    manager: item.manager,
    headers: itemRequest(item),
    disabled: loading || readOnly,
  });

  const load = async (ask: string) => {
    const request = ++generation.current;
    tone.reset();
    setLoading(true);
    try {
      const r = await api<{ text?: string }>(`${itemPath(item.id)}/draft`, { method: "POST", json: { instruction: ask }, headers: itemRequest(item) });
      if (request !== generation.current) return;
      tone.reset();
      keepText(r.text ?? "");
      setInstruction("");
      setError("");
    } catch (e) {
      if (request === generation.current) setError(errorText(e));
    } finally {
      if (request === generation.current) setLoading(false);
    }
  };

  useEffect(() => {
    if (!unsentReplies.has(key) && !agentText) void load("");
    return () => {
      generation.current++;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  // "Edit" is for changing the words: once they are in, the caret waits at their end (audit item 16). The dialog itself
  // takes the focus first (ui/atoms Dialog), which keeps a phone's keyboard down: a touch screen alone still taps in.
  useEffect(() => {
    if (draftMode !== "quick" || loading || focused.current) return;
    focused.current = true;
    const el = box.current;
    // not over a field taken meanwhile (the instruction, typed while it drafted)
    const at = document.activeElement;
    if (!el || !hasFinePointer() || (at && at !== document.body && at !== el.closest("[role=dialog]"))) return;
    el.focus({ preventScroll: true });
    el.setSelectionRange(el.value.length, el.value.length);
  }, [draftMode, loading]);

  const switchMode = (next: "quick" | "agent") => {
    if (next === draftMode) return;
    if (next === "agent" && loading) {
      generation.current++;
      setLoading(false);
    }
    setDraftMode(next);
  };

  const onTabKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === "ArrowLeft" || e.key === "Home") {
      e.preventDefault();
      switchMode("quick");
      quickTabRef.current?.focus();
    } else if (e.key === "ArrowRight" || e.key === "End") {
      e.preventDefault();
      switchMode("agent");
      agentTabRef.current?.focus();
    }
  };

  const startAgentDraft = async () => {
    if (!canStartAgent) return;
    setAgentSubmitting(true);
    setAgentError("");
    try {
      const r = await draftWithAgent(item, {
        instruction: agentInstruction,
        tier: agentTier?.name,
        launcher: agentChoice.launcher,
        model: agentChoice.model,
        effort: agentChoice.effort,
        machine_id: agentMachine || undefined,
      });
      adoptConversation(item.manager, r.session.session_id, r.session.machine_id);
      void refreshAssistant().catch(() => {});
      toast(t("inbox-inboxdialogs.agent_started"), "ok");
      if (mounted.current) setAgentStarted(r.session);
    } catch (e) {
      if (mounted.current) setAgentError(errorText(e));
    } finally {
      if (mounted.current) setAgentSubmitting(false);
    }
  };

  const cancel = () => {
    // Like manual mail, Cancel discards; incidental dismissal keeps the reply and the unticked changes.
    unsentReplies.delete(key);
    keepDropped(key, []);
    onClose();
  };

  const send = () => {
    if (readOnly || tone.converting || !sender.canSend) return;
    const selectedSender = sender.effectiveSelected;
    const onSendError = eligibleSenders
      ? (code?: string) => {
          if (isSenderInvalidationCode(code)) invalidateInboxSenders(item.id, item.manager);
        }
      : undefined;
    void sendReply(item, text.trim(), kept, undefined, selectedSender, onSendError);
    onClose();
  };
  const canSend = !readOnly && !loading && !tone.converting && sender.canSend && (text.trim().length > 0 || kept.length > 0);
  const replyNote = sender.hasOptions
    ? ""
    : larkCLI
      ? t("inbox-inboxdialogs.lark_sender_default", { chat: item.title })
      : item.connector?.reply_to ? t("inbox-inboxdialogs.reply_goes", { how: item.connector.reply_to }) : "";

  return (
    <Dialog
      open
      onClose={onClose}
      title={<span className="block max-w-[420px] truncate">{draftTitle(item)}</span>}
      width={580}
      footer={
        draftMode === "agent" ? (
          agentStarted ? (
            <>
              <Button tone="quiet" onClick={onClose}>{t("ui-atoms.close")}</Button>
              <Button
                tone="accent"
                icon="list"
                onClick={() => {
                  onClose();
                  openInboxConversation(agentStarted.machine_id, agentStarted.session_id, item.manager);
                }}
              >
                {t("inbox-inboxdialogs.agent_open_session")}
              </Button>
            </>
          ) : (
            <>
              <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
              {!readOnly && (
                <Button tone="accent" icon="spark" disabled={!canStartAgent} busy={agentSubmitting} onClick={() => void startAgentDraft()} testId="draft-agent-submit">
                  {t("inbox-inboxdialogs.agent_submit")}
                </Button>
              )}
            </>
          )
        ) : (
          <>
            <Button tone="quiet" onClick={cancel}>{t("common.cancel")}</Button>
            {!readOnly && <Button tone="accent" icon="send" disabled={!canSend} onClick={send}>{t("inbox-inboxdialogs.send")}</Button>}
          </>
        )
      }
    >
      {!readOnly && (
        <div role="tablist" className="mb-3 inline-flex rounded-control bg-field p-0.5 text-xs" data-testid="draft-mode-tabs">
          <button
            ref={quickTabRef}
            id="draft-tab-quick"
            type="button"
            role="tab"
            aria-selected={draftMode === "quick"}
            aria-controls="draft-panel-quick"
            tabIndex={draftMode === "quick" ? 0 : -1}
            onClick={() => switchMode("quick")}
            onKeyDown={onTabKeyDown}
            className={cx("rounded-[6px] px-2.5 py-1 font-medium transition-colors", draftMode === "quick" ? "bg-surface text-ink shadow-hairline" : "text-ink-3 hover:text-ink")}
          >
            {t("inbox-inboxdialogs.mode_quick")}
          </button>
          <button
            ref={agentTabRef}
            id="draft-tab-agent"
            type="button"
            role="tab"
            aria-selected={draftMode === "agent"}
            aria-controls="draft-panel-agent"
            tabIndex={draftMode === "agent" ? 0 : -1}
            onClick={() => switchMode("agent")}
            onKeyDown={onTabKeyDown}
            className={cx("rounded-[6px] px-2.5 py-1 font-medium transition-colors", draftMode === "agent" ? "bg-surface text-ink shadow-hairline" : "text-ink-3 hover:text-ink")}
          >
            {t("inbox-inboxdialogs.mode_agent")}
          </button>
        </div>
      )}
      {draftMode === "agent" ? (
        <div id="draft-panel-agent" role="tabpanel" aria-labelledby="draft-tab-agent">
          {agentStarted ? (
            <div role="status" className="rounded-[10px] bg-accent-tint px-3.5 py-3 text-xs leading-relaxed text-ink" data-testid="draft-agent-started">
              <p className="font-medium text-accent-ink"><Spark />{t("inbox-inboxdialogs.agent_started")}</p>
              <p className="mt-1 text-ink-2">{t("inbox-inboxdialogs.agent_started_hint")}</p>
            </div>
          ) : (
            <div className="flex flex-col gap-3" data-testid="draft-agent-panel">
              <p className="text-xs leading-relaxed text-ink-2">{t("inbox-inboxdialogs.agent_hint")}</p>
              {!agentMachine ? (
                <p role="alert" className={ERROR}>{t("inbox-inboxdialogs.agent_no_machine")}</p>
              ) : (
                <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 rounded-control bg-field px-3 py-2">
                  <span className="text-xs font-medium text-ink-2">{t("inbox-inboxdialogs.agent_model_label")}</span>
                  <span className="min-w-0 max-w-full" data-testid="draft-agent-model">
                    <NewAgentModel
                      mid={agentMachine}
                      startHost=""
                      launchers={agentLaunchers}
                      ready={agentLaunchersReady}
                      onRetry={agentLaunchersErr ? () => setAgentReloadSeq((n) => n + 1) : undefined}
                      choice={agentChoice}
                      runs={agentRuns}
                      configured={agentConfigured}
                      tiers={agentTiers}
                      unavailable={agentUnavailable}
                      follow={agentConfigured ? { label: t("inbox-inboxdialogs.agent_follow_row"), active: agentChoice.launcher === "" && !agentChoice.runtime && !agentChoice.channel, detail: agentFollowDetail, warning: agentDefaultBlock?.reason } : undefined}
                      fallback={agentDefaultLabel || t("chat-modelpill.default_model")}
                      onChoice={(c) => pickAgentChoice(c, null)}
                      onPreset={(name) => {
                        const x = agentTiers.find((v) => v.name === name);
                        if (x) pickAgentTier(x);
                      }}
                      onFollow={followAgentDefault}
                      onHelp={(name) => {
                        onClose();
                        navigate(providersPath(name));
                      }}
                      onConfigure={() => {
                        onClose();
                        navigate(settingsHref("models", null, false, null, "providers"));
                      }}
                    />
                  </span>
                </div>
              )}
              {noUsableLaunchers && (
                <p role="alert" className={ERROR} data-testid="draft-agent-no-launchers">{t("inbox-inboxdialogs.agent_no_launchers")}</p>
              )}
              {agentLaunchersErr && (
                <p role="alert" className="text-xs text-orange">
                  {t("inbox-inboxdialogs.agent_launchers_failed")}{" "}
                  <button type="button" onClick={() => setAgentReloadSeq((n) => n + 1)} className="text-accent-ink hover:underline">
                    {t("inbox-inboxdialogs.agent_retry")}
                  </button>
                </p>
              )}
              <div>
                <label className="mb-1 block text-xs font-medium text-ink-2" htmlFor="draft-agent-instruction">
                  {t("inbox-inboxdialogs.agent_instruction_label")}
                </label>
                <textarea
                  id="draft-agent-instruction"
                  value={agentInstruction}
                  onChange={(e) => setAgentInstruction(e.target.value)}
                  onKeyDown={(e) => {
                    if ((e.metaKey || e.ctrlKey) && e.key === "Enter" && !e.nativeEvent.isComposing && e.keyCode !== 229) {
                      e.preventDefault();
                      void startAgentDraft();
                    }
                  }}
                  disabled={agentSubmitting}
                  rows={4}
                  placeholder={t("inbox-inboxdialogs.agent_instruction_placeholder")}
                  className="block w-full resize-y rounded-control bg-field px-3 py-2 text-sm leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-50"
                />
              </div>
              {agentError && <p role="alert" className={ERROR}>{agentError}</p>}
            </div>
          )}
        </div>
      ) : (
        <div id="draft-panel-quick" role="tabpanel" aria-labelledby="draft-tab-quick">
          {agentText && agent && (agent.note || agent.session_id) && (
            <div className="mb-3 rounded-[10px] bg-accent-tint px-3 py-2.5">
              {agent.note && <p className="text-[12px] leading-relaxed text-ink-2"><Spark />{agent.note}</p>}
              {mid && sid && (
                <button
                  type="button"
                  onClick={() => {
                    onClose();
                    openInboxConversation(mid, sid, item.manager);
                  }}
                  className="mt-1.5 flex items-center gap-1 text-[12px] font-medium whitespace-nowrap text-accent-ink hover:underline"
                >
                  <Icon name="list" size={12} stroke={2.2} />
                  {t("inbox-inboxdialogs.view_process")}
                </button>
              )}
            </div>
          )}
          {proposed.length > 0 && (
            <div className="mb-3">
              <p className="mb-1 text-[11.5px] font-medium text-ink-3">{t("inbox-inboxdialogs.changes_on_send")}</p>
              {proposed.map((c) => {
                const on = !dropped.includes(docChangeKey(c));
                return (
                  <label key={docChangeKey(c)} className="flex cursor-pointer items-center gap-2 py-1 text-[12.5px] text-ink">
                    <input
                      type="checkbox"
                      checked={on}
                      onChange={() => keepDropped(key, on ? [...dropped, docChangeKey(c)] : dropped.filter((k) => k !== docChangeKey(c)))}
                      className="size-3.5 accent-[var(--accent)]"
                    />
                    <span className={cx("truncate", !on && "text-ink-3 line-through")}>{docChangeLine(c, item.doc)}</span>
                  </label>
                );
              })}
            </div>
          )}
          {eligibleSenders && <OutboundSenderPicker selection={sender} tone={tone} className="mb-3" />}
          {replyNote && <p className="mb-2 text-[11.5px] leading-relaxed text-ink-3">{replyNote}</p>}
          <div className="relative">
            <textarea
              ref={box}
              value={text}
              onChange={(e) => keepText(e.target.value)}
              disabled={loading}
              rows={8}
              aria-label={t("inbox-inboxdialogs.reply_label")}
              placeholder={loading ? "" : t("inbox-inboxdialogs.reply_placeholder")}
              className="block w-full resize-y rounded-control bg-field px-3 py-2.5 text-[13.5px] leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-50"
            />
            {loading && (
              <div className="pointer-events-none absolute top-3 left-3">
                <Loading label={t("inbox-inboxdialogs.drafting")} />
              </div>
            )}
          </div>
          {error && <p className={ERROR}>{error}</p>}
          <form
            className="mt-3 flex items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (!loading) void load(instruction);
            }}
          >
            <input
              value={instruction}
              onChange={(e) => setInstruction(e.target.value)}
              placeholder={t("inbox-inboxdialogs.instruction_placeholder")}
              aria-label={t("inbox-inboxdialogs.instruction_label")}
              className="h-8 min-w-0 flex-1 rounded-control bg-field px-3 text-[12.5px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
            />
            <Button type="submit" tone="secondary" icon="retry" busy={loading}>{t("inbox-inboxdialogs.rewrite")}</Button>
          </form>
        </div>
      )}
    </Dialog>
  );
}

/** "Last time" beside the target this item's source went to last time (#2121). */
function LastTime() {
  return <span className="shrink-0 rounded-full bg-accent px-1.5 text-[10.5px] leading-[16px] font-medium whitespace-nowrap text-white">{t("inbox-inboxdialogs.last_time")}</span>;
}

/** The hub may have taken a hand-off it gave no answer for: the same one asked again is sent once. Any other answer is
 *  kept under its client_id, so a retry after it needs a new one. */

/** The offered agent at "<machine>/<session>", if it is still offered. */
function listedAgent(sessions: Record<string, Session[]>, machines: Machine[], path: string): Session | undefined {
  return handOffAgents(Object.values(sessions).flat(), machines).find((s) => `${s.machine_id}/${s.session_id}` === path);
}

const sameSession = (a: Session, b: Session) => a.machine_id === b.machine_id && a.session_id === b.session_id;
// The name shown on the Agent row, without sessionTitle's localized "untitled" fallback: the manager supplies that instead.
const handOffAgentTitle = (s: Session) => s.title?.trim() || baseName(s.cwd);
const agentChoice = (s: Session, machines: Machine[]): Extract<HandOffTarget, { kind: "agent" }> => ({
  kind: "agent", machine_id: s.machine_id, session_id: s.session_id, title: handOffAgentTitle(s), machine: machineWithHub(s.machine_id, machines),
});

/** Hands the item and the user's ask to a Persona conversation or an Agent. */
export function HandOffDialog({ item, page, onClose, presets = HANDOFF_PRESETS }: { item: InboxItem; page?: InboxItem; onClose: () => void; /** the asks to offer, the first the default: the item's manager's (#19151), else this client's */ presets?: string[] }) {
  const sessions = useStore((s) => s.sessions);
  const machines = useStore((s) => s.machines);
  const [ask, setAsk] = useState("");
  const [remembered] = useState(() => recallInboxHandOff(item));
  const [lastAgent] = useState(() => remembered?.startsWith("agent:") ? listedAgent(sessions, machines, remembered.slice("agent:".length)) : undefined);
  const detail = page ?? (item.handoff ? item : undefined);
  const lastConversation = useRememberedConversation(item, detail, remembered);
  const start = startTarget(remembered, lastAgent ? [agentChoice(lastAgent, machines)] : [], lastConversation.choice ? [lastConversation.choice] : []);
  const [picked, setTarget] = useState<HandOffTarget>();
  const target = picked ?? start.target;
  const checkingTarget = !picked && lastConversation.checking;
  // Off for every target: handing work on does not, by itself, finish the item. The user's own choice stays.
  const [markDone, setMarkDone] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [expanded, setExpanded] = useState(false);
  const [allConversations, setAllConversations] = useState<ConversationChoice[]>();
  const [conversationError, setConversationError] = useState("");

  // The 8 agents worked on most recently, on computers that are online now, and the one this source went to last time.
  const agents = useMemo(() => {
    const latest = handOffAgents(Object.values(sessions).flat(), machines).slice(0, 8);
    return lastAgent && !latest.some((s) => sameSession(s, lastAgent)) ? [lastAgent, ...latest] : latest;
  }, [sessions, machines, lastAgent]);
  const selected = (to: HandOffTarget) => !checkingTarget && storedHandOffTarget(target) === storedHandOffTarget(to);
  const isLast = (to: HandOffTarget) => Boolean(start.resolved?.lastTime) && storedHandOffTarget(start.target) === storedHandOffTarget(to);
  const remember = () => rememberInboxHandOff(item, storedHandOffTarget(target));
  const conversations = conversationChoices(detail?.handoff);
  const recent = conversationChoicesInMenu(conversations, start.target);
  const remaining = otherConversationChoices(allConversations ?? conversations, recent);
  const hasOverflow = hasConversationOverflow(detail);
  const showMore = () => {
    setExpanded(!expanded);
    if (expanded || allConversations || !hasOverflow) return;
    setConversationError("");
    void readHandoffConversations(item, detail).then(setAllConversations, (e) => setConversationError(errorText(e)));
  };
  const conversationRow = (c: ConversationChoice) => {
    const to = { ...c, kind: "conversation" as const };
    return <Target key={sessionTargetPath(c)} on={selected(to)} badge={isLast(to) && <LastTime />} onPick={() => setTarget(to)} title={targetName(to)} className="min-h-11"
      icon={<span className="flex size-6 items-center justify-center rounded-control bg-field text-ink-2"><Icon name="chat" size={12} /></span>} />;
  };
  const main = { kind: "main" } as const;
  const fresh = { kind: "new" } as const;

  // "New agent…" (#5933): New agent over this dialog, with the item as the card over the first message (the same
  // <persona-context> an agent gets here) and the ask, or the first preset, as the message. Nothing is sent before its
  // Start; its Cancel comes back here as it was. Once the agent is going: this source remembers that agent, never "New
  // agent…", and the item is filed only when "Also mark as done" was checked here (off by default).
  const [opening, setOpening] = useState(false);
  const startNewAgent = async () => {
    if (busy || opening) return;
    setOpening(true);
    setError("");
    try {
      const full = await api<InboxItem>(itemPath(item.id), { headers: itemRequest(item) });
      openNewAgent({
        forwards: [handOffContext({ ...item, ...full })],
        prompt: ask.trim() || presets[0] || HANDOFF_PRESETS[0],
        onStarted: (s) => {
          rememberInboxHandOff(item, agentTarget(s.machine_id, s.session_id));
          void recordHandOff(item, s, "agent", handOffAgentTitle(s));
          if (markDone) void setDone(item, true);
          onClose();
        },
      });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setOpening(false);
    }
  };

  const send = async () => {
    if (busy || checkingTarget) return;
    const instruction = ask.trim() || presets[0] || "";
    if (target.kind !== "agent") {
      const job = queueHandOff(item, target, { text: instruction }, { sendNow: true, markDone, page });
      const from = location.href;
      onClose();
      handOffs.view(job, () => location.href === from);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const full = await handoffContent(item, page);
      const text = handOffMessage(full, instruction);
      remember();
      onClose();
      navigate({ name: "session", mid: target.machine_id, sid: target.session_id });
      void sendToSession(target.machine_id, target.session_id, { text }).then((ok) => {
        if (!ok) return;
        void recordHandOff(item, target, "agent", target.title);
        if (markDone) void setDone(item, true);
      });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("inbox-inboxdialogs.handoff_title")}
      width={520}
      footer={
        <>
          <label className="mr-auto flex cursor-pointer items-center gap-2 text-[12.5px] whitespace-nowrap text-ink-2">
            <input
              type="checkbox"
              checked={markDone}
              onChange={(e) => setMarkDone(e.target.checked)}
              className="size-3.5 accent-[var(--accent)]"
            />
            {t("inbox-inboxdialogs.also_done")}
          </label>
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="accent" icon="send" busy={busy} disabled={checkingTarget} onClick={() => void send()}>{t("inbox-inboxdialogs.send")}</Button>
        </>
      }
    >
      <p className="mb-1.5 text-[12px] font-medium text-ink-2">{t("inbox-inboxdialogs.ask_label")}</p>
      <textarea
        value={ask}
        onChange={(e) => setAsk(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing || e.keyCode === 229) return;
          if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
            e.preventDefault();
            if (!busy) void send();
          }
        }}
        rows={3}
        placeholder={presets[0] || HANDOFF_PRESETS[0]}
        aria-label={t("inbox-inboxdialogs.ask_label")}
        className="block w-full resize-none rounded-control bg-field px-3 py-2 text-[13px] leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
      />
      <div className="mt-2 flex flex-wrap gap-1.5">
        {presets.map((p) => (
          <button key={p} type="button" onClick={() => setAsk(p)} className={cx("h-6.5 max-w-full truncate rounded-full px-2.5 text-[11.5px] whitespace-nowrap transition-colors", ask === p ? "bg-ink text-surface" : "bg-field text-ink-2 hover:bg-hover-2 hover:text-ink")}>
            {p}
          </button>
        ))}
      </div>

      <p className="mt-4 mb-1.5 text-[12px] font-medium text-ink-2">{t("inbox-inboxdialogs.target_label")}</p>
      <div role="radiogroup" aria-label={t("inbox-inboxdialogs.target_label")} className="max-h-[300px] divide-y divide-line overflow-y-auto rounded-card bg-surface shadow-card">
        <Target on={selected(main)} badge={isLast(main) && <LastTime />} onPick={() => setTarget(main)} title={t("inbox-inboxdialogs.target_main")} sub={t("inbox-inboxdialogs.target_main_sub")} icon={<span className="flex size-6 items-center justify-center rounded-[7px] bg-accent-tint text-accent-ink"><Icon name="spark" size={12} /></span>} />
        <Target on={selected(fresh)} badge={isLast(fresh) && <LastTime />} onPick={() => setTarget(fresh)} title={t("inbox-inboxdialogs.target_persona")} sub={t("inbox-inboxdialogs.target_persona_sub")} icon={<span className="flex size-6 items-center justify-center rounded-[7px] bg-field text-ink-2"><Icon name="compose" size={12} /></span>} />
        {recent.map(conversationRow)}
        {(remaining.length > 0 || hasOverflow) && (
          <button type="button" aria-expanded={expanded} onClick={showMore} className="flex min-h-11 w-full items-center gap-2.5 px-3 py-2 text-left text-meta text-ink transition-colors hover:bg-hover">
            <Icon name="more" size={13} className="mx-1.5 shrink-0 text-ink-2" />
            <span className="min-w-0 flex-1 truncate">{t("inbox-quick.more_conversations")}</span>
            <Icon name={expanded ? "chevron" : "chevronRight"} size={13} className="shrink-0 text-ink-3" />
          </button>
        )}
        {expanded && (conversationError ? <p className={cx(ERROR, "px-3 py-2")}>{conversationError}</p>
          : hasOverflow && !allConversations ? <div role="status" className="px-3 py-2"><Loading /></div>
          : remaining.length ? remaining.map(conversationRow)
          : <p className="px-3 py-2 text-meta text-ink-3">{t("inbox-quick.no_more_conversations")}</p>)}
        <button type="button" onClick={() => void startNewAgent()} disabled={busy || opening} data-testid="handoff-new-agent" className="flex w-full items-center gap-2.5 px-3 py-2 text-left transition-colors hover:bg-hover disabled:opacity-60">
          <span className="flex size-6 items-center justify-center rounded-[7px] bg-field text-ink-2"><Icon name="plus" size={12} /></span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[13px] text-ink">{t("inbox-inboxdialogs.target_new_agent")}</span>
            <span className={TARGET_SUB}>{t("inbox-inboxdialogs.target_new_agent_sub")}</span>
          </span>
          {opening ? <Spinner size={13} /> : <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />}
        </button>
        {agents.map((s) => {
          const to = agentChoice(s, machines);
          return <Target key={storedHandOffTarget(to)} on={selected(to)} badge={isLast(to) && <LastTime />} onPick={() => setTarget(to)}
            title={sessionTitle(s)} sub={[to.machine, spaceLabel(s)].filter(Boolean).join(" › ")}
            icon={<span className="flex size-6 items-center justify-center"><StatusMark state={stateOf(s)} /></span>} />;
        })}
      </div>
      {checkingTarget && <div role="status" className="mt-2"><Loading /></div>}
      {!picked && start.resolved?.gone && !lastConversation.checking && <p className="mt-2 text-label text-orange" data-testid="handoff-last-gone">{t(storedConversationPath(remembered) ? "inbox-inboxdialogs.last_conversation_gone" : "inbox-inboxdialogs.last_gone")}</p>}
      {error && <p className={ERROR}>{error}</p>}
    </Dialog>
  );
}
