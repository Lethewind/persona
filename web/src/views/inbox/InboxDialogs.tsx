// What can be done with one item besides reading it (docs/assistant/inbox.md "Item actions"): "AI draft reply" (a reply in the
// user's voice, edited and sent from here) and "Hand to AI" (the item as <persona-context> to Persona or a running agent;
// Persona's main conversation may then write back to the item).
import { defaultManager, otherManager } from "../../lib/manager-choice";
import { BindingDialog } from "../../features/external-sources/BindingDialog";
import type { ExternalSourceBindingEditorProps } from "../../features/external-sources/ExternalSourceBindingEditor";
import { useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, errorText } from "../../lib/api";
import { adoptConversation, sendToSession } from "../../lib/outbox";
import { baseName, stateOf } from "../../lib/format";
import { itemKey, unsentReplies, type InboxHandoff, type InboxItem } from "../../lib/inbox";
import { agentDraft, connectorReference, draftWithAgent, isLark, itemPath, itemRequest, keepDropped, useDroppedChanges, setDone } from "../../lib/inbox-more";
import { sendReply } from "../../lib/inbox-writes";
import { generatedReplies } from "./draft-cache";
import { sessionTargetPath, storedHandOffTarget, type HandOffTarget } from "../../lib/inbox-handoff";
import { docChangeKey, docChangeLine, HANDOFF_PRESETS, handOffContext, handOffMessage, keptChanges, openInboxConversation, recordHandOff } from "../../lib/inbox-page";
import { hasFinePointer, PHONE, useMedia } from "../../lib/viewport";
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
import { Segmented } from "../assistant/parts";
import { refreshAssistant, useStore } from "../../lib/store";
import type { Launcher, Session } from "../../lib/types";
import { agentTarget } from "../../lib/handoff-memory";
import { t } from "../../i18n";
import { Button, cx, Dialog, Loading, Spinner, toast } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { Icon } from "../../ui/icons";
import { Spark } from "./InboxParts";
import { useItemReadOnly } from "./item-write-gate";
import { Target, TARGET_SUB } from "./HandOffTargets";
import { handoffContent } from "./handoff-content";
import { HandoffSheet, destinationField } from "./HandoffSheet";
import { HandoffSearch } from "./HandoffSearch";
import { validateAgent } from "./handoff-agents";
import { useHandoffPicker, type PickerChat } from "./handoff-conversations";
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
const ERROR = "mt-2 text-label text-red";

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
/** The reply's text box, for a quick draft and for the Agent's instruction alike (each adds its own size). */
const DRAFT_BOX = "block w-full resize-y rounded-control bg-field px-3 leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-50";
/** A tinted note inside the dialog (what the Agent was asked, that it has started). */
const NOTE = "rounded-[10px] bg-accent-tint";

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
  const [text, setText] = useState(() => unsentReplies.get(key) ?? agentText ?? generatedReplies.get(key) ?? "");
  const [instruction, setInstruction] = useState("");
  // with nothing to show yet it drafts as it opens (below): busy from the first frame, so the text is not offered before it
  const [loading, setLoading] = useState(() => !unsentReplies.has(key) && !agentText && !generatedReplies.has(key));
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
    generatedReplies.delete(key);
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

  const load = async (ask: string, automatic = false) => {
    const request = ++generation.current;
    tone.reset();
    setLoading(true);
    try {
      const r = await api<{ text?: string }>(`${itemPath(item.id)}/draft`, { method: "POST", json: { instruction: ask }, headers: itemRequest(item) });
      if (request !== generation.current) return;
      tone.reset();
      const value = r.text ?? "";
      if (automatic) {
        generatedReplies.set(key, value);
        setText(value);
      } else {
        keepText(value);
      }
      setInstruction("");
      setError("");
    } catch (e) {
      if (request === generation.current) setError(errorText(e));
    } finally {
      if (request === generation.current) setLoading(false);
    }
  };

  // New AI text supersedes only an untouched generation; a real edit or accepted rewrite stays in unsentReplies.
  useEffect(() => {
    if (!agentText || unsentReplies.has(key)) return;
    generatedReplies.delete(key);
    generation.current++;
    setText(agentText);
    setLoading(false);
  }, [key, agentText]);

  useEffect(() => {
    if (!unsentReplies.has(key) && !agentText && !generatedReplies.has(key)) void load("", true);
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
    generatedReplies.delete(key);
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
    generatedReplies.delete(key);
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
        <div className="mb-3 inline-flex">
          <Segmented
            label={t("inbox-inboxdialogs.mode_label")}
            value={draftMode}
            onChange={switchMode}
            options={[
              { v: "quick", label: t("inbox-inboxdialogs.mode_quick"), testId: "draft-mode-quick" },
              { v: "agent", label: t("inbox-inboxdialogs.mode_agent"), testId: "draft-mode-agent" },
            ]}
            compact
            testId="draft-mode-tabs"
          />
        </div>
      )}
      {draftMode === "agent" ? (
        <div id="draft-panel-agent">
          {agentStarted ? (
            <div role="status" className={cx(NOTE, "px-3.5 py-3 text-xs leading-relaxed text-ink")} data-testid="draft-agent-started">
              <p className="text-accent-ink"><Spark />{t("inbox-inboxdialogs.agent_started")}</p>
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
                  className={cx(DRAFT_BOX, "py-2 text-sm")}
                />
              </div>
              {agentError && <p role="alert" className={ERROR}>{agentError}</p>}
            </div>
          )}
        </div>
      ) : (
        <div id="draft-panel-quick">
          {agentText && agent && (agent.note || agent.session_id) && (
            <div className={cx(NOTE, "mb-3 px-3 py-2.5")}>
              {agent.note && <p className="text-label leading-relaxed text-ink-2"><Spark />{agent.note}</p>}
              {mid && sid && (
                <button
                  type="button"
                  onClick={() => {
                    onClose();
                    openInboxConversation(mid, sid, item.manager);
                  }}
                  className="mt-1.5 flex items-center gap-1 text-label font-medium whitespace-nowrap text-accent-ink hover:underline"
                >
                  <Icon name="list" size={12} stroke={2.2} />
                  {t("inbox-inboxdialogs.view_process")}
                </button>
              )}
            </div>
          )}
          {proposed.length > 0 && (
            <div className="mb-3">
              <p className="mb-1 text-submeta font-medium text-ink-3">{t("inbox-inboxdialogs.changes_on_send")}</p>
              {proposed.map((c) => {
                const on = !dropped.includes(docChangeKey(c));
                return (
                  <label key={docChangeKey(c)} className="flex cursor-pointer items-center gap-2 py-1 text-tree-row text-ink">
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
          {replyNote && <p className="mb-2 text-submeta leading-relaxed text-ink-3">{replyNote}</p>}
          <div className="relative">
            <textarea
              ref={box}
              value={text}
              onChange={(e) => keepText(e.target.value)}
              disabled={loading}
              rows={8}
              aria-label={t("inbox-inboxdialogs.reply_label")}
              placeholder={loading ? "" : t("inbox-inboxdialogs.reply_placeholder")}
              className={cx(DRAFT_BOX, "py-2.5 text-[13.5px]")}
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
              className="h-8 min-w-0 flex-1 rounded-control bg-field px-3 text-tree-row text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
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

// The name shown on the Agent row, without sessionTitle's localized "untitled" fallback: the manager supplies that instead.
const handOffAgentTitle = (s: Session) => s.title?.trim() || baseName(s.cwd);

/** Hands the item and the user's ask to a Persona conversation or an Agent. */
export function HandOffDialog({ item, page, onClose, presets = HANDOFF_PRESETS }: { item: InboxItem; page?: InboxItem; onClose: () => void; /** the asks to offer, the first the default: the item's manager's (#19151), else this client's */ presets?: string[] }) {
  const [ask, setAsk] = useState("");
  const [remembered] = useState(() => recallInboxHandOff(item));
  const picker = useHandoffPicker(item, page ?? item, true, remembered);
  const { start } = picker;
  const phone = useMedia(PHONE);
  const sheet = Boolean(picker.panel);
  const [picked, setTarget] = useState<HandOffTarget>();
  const target = picked ?? start.target;
  const checkingTarget = !picked && picker.checking;
  const lookupError = !picked && picker.lookupError;
  const blocked = checkingTarget || Boolean(lookupError);
  const choices = destinationField(picker, phone, blocked ? undefined : target);
  const expand = (event: React.MouseEvent<HTMLButtonElement>) => {
    event.currentTarget.focus({ preventScroll: true });
    picker.expand(choices.group);
  };
  const closeSheet = picker.close;
  const choose = (to: HandOffTarget) => {
    setTarget(to);
    setError("");
    closeSheet();
  };
  // Off for every target: handing work on does not, by itself, finish the item. The user's own choice stays.
  const [markDone, setMarkDone] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const selected = (to: HandOffTarget) => !blocked && storedHandOffTarget(target) === storedHandOffTarget(to);
  const isLast = (to: HandOffTarget) => Boolean(start.resolved?.lastTime) && storedHandOffTarget(start.target) === storedHandOffTarget(to);
  const remember = () => rememberInboxHandOff(item, storedHandOffTarget(target));
  const conversationRow = ({ pinned, snippet, disabledReason, ...c }: PickerChat) => {
    const to = { ...c, kind: "conversation" as const };
    return <Target key={sessionTargetPath(c)} disabled={Boolean(disabledReason)} on={!disabledReason && selected(to)}
      badge={disabledReason ? <span className="shrink-0 text-meta text-ink">{disabledReason}</span> : isLast(to) && <LastTime />}
      onPick={() => choose(to)} title={targetName(to)} sub={snippet} className="min-h-11"
      icon={<span className="flex size-6 items-center justify-center rounded-control bg-field text-ink-2"><Icon name={pinned ? "pin" : "chat"} size={12} /></span>} />;
  };
  const more = (group: "chats" | "agents") => {
    const disclosure = group === "chats" ? picker.chatOverflow : picker.agentOverflow;
    return <button type="button" aria-expanded={disclosure.expanded} onClick={disclosure.expand} className={cx("flex min-h-11 w-full items-center gap-2.5 px-3 py-2 text-left text-meta text-ink transition-colors hover:bg-hover", phone && "sticky bottom-0 bg-surface")}>
      <Icon name="more" size={13} className="mx-1.5 shrink-0 text-ink-2" />
      <span className="min-w-0 flex-1 truncate">{t(group === "chats" ? "inbox-quick.more_conversations" : "inbox-quick.more_agents")}</span>
      <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
    </button>;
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
    closeSheet();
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
    if (busy || blocked) return;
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
      await validateAgent(item, target);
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

  const chatDefaults = (
    <>
      <Target on={selected(main)} badge={isLast(main) && <LastTime />} onPick={() => choose(main)} title={t(phone ? "inbox-quick.target_main" : "inbox-inboxdialogs.target_main")} sub={phone ? undefined : t("inbox-inboxdialogs.target_main_sub")} icon={<span className="flex size-6 items-center justify-center rounded-row bg-accent-tint text-accent-ink"><Icon name="spark" size={12} /></span>} />
      <Target on={selected(fresh)} badge={isLast(fresh) && <LastTime />} onPick={() => choose(fresh)} title={t(phone ? "inbox-quick.target_new" : "inbox-inboxdialogs.target_persona")} sub={phone ? undefined : t("inbox-inboxdialogs.target_persona_sub")} icon={<span className="flex size-6 items-center justify-center rounded-row bg-field text-ink-2"><Icon name="compose" size={12} /></span>} />
    </>
  );
  const newAgent = (
    <button type="button" onClick={() => void startNewAgent()} disabled={busy || opening} data-testid="handoff-new-agent" className="flex w-full items-center gap-2.5 px-3 py-2 text-left transition-colors hover:bg-hover disabled:opacity-60">
      <span className="flex size-6 items-center justify-center rounded-row bg-field text-ink-2"><Icon name="plus" size={12} /></span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta text-ink">{t("inbox-inboxdialogs.target_new_agent")}</span>
        <span className={TARGET_SUB}>{t("inbox-inboxdialogs.target_new_agent_sub")}</span>
      </span>
      {opening ? <Spinner size={13} /> : <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />}
    </button>
  );
  const destinations = (
    <div key={picker.group ?? "root"} role="radiogroup" aria-label={t("inbox-inboxdialogs.target_label")}
      className={phone ? "[&_button]:min-h-11" : "max-h-75 divide-y divide-line overflow-y-auto rounded-card bg-surface shadow-card"}>
      {choices.chats && !picker.group && (phone ? <div className="grid grid-cols-2 gap-1 border-b border-line">{chatDefaults}</div> : chatDefaults)}
      {choices.chats && picker.named.map(conversationRow)}
      {choices.chats && !picker.group && more("chats")}
      {choices.agents && !picker.group && newAgent}
      {choices.agents && picker.agents.map(({ choice, session: s, pinned, disabledReason }) => {
        const to = { kind: "agent" as const, ...choice };
        return <Target key={storedHandOffTarget(to)} disabled={Boolean(disabledReason)} on={!disabledReason && selected(to)}
          badge={disabledReason ? <span className="shrink-0 text-meta text-ink">{disabledReason}</span> : isLast(to) && <LastTime />}
          onPick={() => choose(to)} title={to.title} sub={[to.machine, spaceLabel(s)].filter(Boolean).join(" › ")}
          icon={<span className="flex size-6 items-center justify-center">{pinned ? <Icon name="pin" size={12} /> : <StatusMark state={stateOf(s)} />}</span>} />;
      })}
      {choices.agents && !picker.group && more("agents")}
    </div>
  );

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("inbox-inboxdialogs.handoff_title")}
      width={520}
      footer={
        <>
          <label className="mr-auto flex cursor-pointer items-center gap-2 text-tree-row whitespace-nowrap text-ink-2">
            <input
              type="checkbox"
              checked={markDone}
              onChange={(e) => setMarkDone(e.target.checked)}
              className="size-3.5 accent-[var(--accent)]"
            />
            {t("inbox-inboxdialogs.also_done")}
          </label>
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="accent" icon="send" busy={busy} disabled={blocked} onClick={() => void send()}>{t("inbox-inboxdialogs.send")}</Button>
        </>
      }
    >
      <p className="mb-1.5 text-label font-medium text-ink-2">{t("inbox-inboxdialogs.ask_label")}</p>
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
        className="block w-full resize-none rounded-control bg-field px-3 py-2 text-meta leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
      />
      <div className="mt-2 flex flex-wrap gap-1.5">
        {presets.map((p) => (
          <button key={p} type="button" onClick={() => setAsk(p)} className={cx("h-6.5 max-w-full truncate rounded-full px-2.5 text-submeta whitespace-nowrap transition-colors", ask === p ? "bg-ink text-surface" : "bg-field text-ink-2 hover:bg-hover-2 hover:text-ink")}>
            {p}
          </button>
        ))}
      </div>

      {phone ? (
        <>
          <button type="button" aria-haspopup="dialog" aria-expanded={sheet} disabled={busy || opening}
            onClick={expand}
            className="mt-4 flex min-h-11 w-full items-center gap-2 rounded-control bg-field px-3 text-left text-meta font-medium text-ink">
            <span data-handoff-destination className="min-w-0 flex-1 truncate">
              {blocked ? t("inbox-quick.choose_target") : t("inbox-quick.hand_to", { target: targetName(target) })}
            </span>
            {!blocked && isLast(target) && <LastTime />}
            <Icon name="chevron" className="shrink-0 text-ink-2" />
          </button>
          {sheet && <HandoffSheet field={choices} onClose={closeSheet}>{destinations}</HandoffSheet>}
        </>
      ) : <>
        <div className="mt-4 mb-1.5 flex items-center gap-2 text-meta font-medium text-ink-2">
          <span data-handoff-destination className="min-w-0 wrap-anywhere">
            {blocked ? t("inbox-quick.choose_target") : t("inbox-quick.target_label", { target: targetName(target) })}
          </span>
          {!blocked && isLast(target) && <LastTime />}
        </div>
        {picker.group && <div className="mb-2"><HandoffSearch picker={picker} /></div>}
        {destinations}
      </>}
      {lookupError && <p role="alert" className={ERROR}>{lookupError}</p>}
      {!phone && picker.note && picker.note !== lookupError && <p role="status" className="px-3 py-2 text-meta text-ink-2">{picker.note}</p>}
      {checkingTarget && <div role="status" className="mt-2"><Loading /></div>}
      {error && <p className={ERROR}>{error}</p>}
    </Dialog>
  );
}
