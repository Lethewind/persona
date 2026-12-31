import { useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { conversationAPIPath, conversationSwitchState, waitForConversationSwitch } from "../../lib/conversation-switch";
import type { FreshSessionChange } from "../../lib/compaction";
import { FRESH_SESSION_EVENT } from "../../lib/compaction-outcome";
import { uuid } from "../../lib/format";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, Dialog, toast } from "../../ui/atoms";

type SegmentMode = "continue" | "none";

function carryToMode(carry: string | undefined): SegmentMode | undefined {
  if (carry === "none") return "none";
  if (carry === "summary" || carry === "reference") return "continue";
  return undefined;
}

// Mounted for one opening. Pin the epoch the owner is confirming and reuse the operation on a lost response.
export function NewSegmentDialog({ open, session, blocked, onClose }: {
  open: boolean;
  session: Session;
  blocked: boolean;
  onClose: () => void;
}) {
  const { machine_id, session_id, manager } = session;
  const direction = useStore((s) => s.assistant?.leaders?.includes(session_id));
  const [carry, setCarry] = useState<SegmentMode>();
  const [reference, setReference] = useState(false);
  const [epoch, setEpoch] = useState<number>();
  // An "active" switch already activated the new segment; its handoff waits for the first real input (#14488).
  // When replaceable (zero-turn non-batch segment), the owner can still change carry mode via ReplaceIdleOperation;
  // otherwise (batch switch, clear, or already dispatched) guide the owner to send the first message.
  const [activeReady, setActiveReady] = useState(false);
  const [activeReplaceable, setActiveReplaceable] = useState(false);
  const [activeCarry, setActiveCarry] = useState<SegmentMode>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [operation, setOperation] = useState("");
  const controller = useRef<AbortController | null>(null);
  const submitting = useRef(false);

  useLayoutEffect(() => {
    const request = new AbortController();
    controller.current = request;
    const { signal } = request;
    void conversationSwitchState({ machine_id, session_id }, signal, manager).then((state) => {
      if (signal.aborted) return;
      if (!state.enabled || !Number.isSafeInteger(state.epoch) || state.epoch < 1) {
        setError(t("assistant-assistantchat.segment_unavailable"));
      } else if (state.switch?.phase === "active") {
        setActiveReady(true);
        const canReplace = state.switch.replaceable !== false;
        setActiveReplaceable(canReplace);
        if (canReplace) {
          setActiveCarry(carryToMode(state.switch.carry));
          setReference(state.reference_carry === true);
          setEpoch(state.epoch);
        }
      } else if (state.switch) {
        setError(t("assistant-assistantchat.segment_busy"));
      } else {
        setReference(state.reference_carry === true);
        setEpoch(state.epoch);
      }
    }).catch((e) => { if (!signal.aborted) setError(errorText(e)); });
    return () => request.abort();
  }, [machine_id, session_id, manager]);

  async function confirm(mode: SegmentMode) {
    const signal = controller.current?.signal;
    if (!signal || signal.aborted || !epoch || (activeReady && !activeReplaceable) || activeCarry === mode || submitting.current || blocked) return;
    submitting.current = true;
    setBusy(true);
    setError("");
    const id = operation || uuid();
    setOperation(id);
    setCarry(mode);
    const choice = mode === "none" ? "none" : reference ? "reference" : "summary";
    const notify = (phase: FreshSessionChange["phase"]) => window.dispatchEvent(new CustomEvent<FreshSessionChange>(
      FRESH_SESSION_EVENT, { detail: { mid: machine_id, sid: session_id, manager, operation: id, epoch, carry: choice, phase } },
    ));
    notify("starting");
    try {
      await api(`${conversationAPIPath(session)}/new-segment`, {
        method: "POST", signal, headers: manager ? { [MANAGER_HEADER]: manager } : undefined,
        json: { machine_id, expected_epoch: epoch, operation_id: id, carry: choice },
      });
      await waitForConversationSwitch(session, id, signal, { manager });
      if (signal.aborted) return;
      notify("ready");
      onClose();
      toast(t("assistant-assistantchat.segment_done"), "ok");
    } catch (e) {
      notify("failed");
      if (!signal.aborted) setError(errorText(e));
    } finally {
      submitting.current = false;
      if (!signal.aborted) setBusy(false);
    }
  }

  const activeModeLabel = activeCarry === "continue"
    ? t("assistant-assistantchat.segment_summary")
    : activeCarry === "none" ? t("assistant-assistantchat.segment_none") : undefined;
  const activeStatus = !activeReady ? ""
    : !activeReplaceable ? t("assistant-assistantchat.segment_active_ready")
    : activeModeLabel ? t("assistant-assistantchat.segment_active_replaceable_mode", { mode: activeModeLabel })
    : t("assistant-assistantchat.segment_active_replaceable");

  return (
    <Dialog open={open} title={t("assistant-assistantchat.segment_title")} onClose={() => !busy && onClose()}
      footer={<Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>}>
      <p className="text-sm leading-relaxed text-ink-2">
        {direction ? t("assistant-assistantchat.segment_direction") : t("assistant-assistantchat.segment_body")}
      </p>
      {activeStatus && !blocked && (
        <p role="status" className="mt-3 rounded-control bg-field px-3 py-2 text-xs leading-relaxed text-ink-2">
          {activeStatus}
        </p>
      )}
      <div className="mt-4 space-y-4">
        {(["continue", "none"] as const).map((mode) => {
          const chosen = busy && carry === mode;
          const sameAsActive = activeReplaceable && activeCarry === mode && !operation;
          const tone = activeReplaceable && activeCarry
            ? (activeCarry === mode ? "secondary" : "primary")
            : (mode === "continue" ? "primary" : "secondary");
          return (
            <div key={mode}>
              <Button tone={tone} className="w-full" busy={chosen}
                disabled={!epoch || (activeReady && !activeReplaceable) || sameAsActive || blocked || busy || Boolean(carry && carry !== mode)}
                onClick={() => void confirm(mode)}>
                {chosen ? t("assistant-assistantchat.segment_starting")
                  : operation && !busy && carry === mode ? t("personaassistant.retry")
                  : mode === "continue" ? t("assistant-assistantchat.segment_summary") : t("assistant-assistantchat.segment_none")}
              </Button>
              <p className="mt-1 text-center text-xs leading-relaxed text-ink-3">
                {mode === "continue" ? t("assistant-assistantchat.segment_summary_hint") : t("assistant-assistantchat.segment_none_hint")}
              </p>
            </div>
          );
        })}
      </div>
      {(error || (blocked && !busy)) && <p role="alert" className="mt-3 text-sm text-red">{error || t("assistant-assistantchat.segment_busy")}</p>}
    </Dialog>
  );
}
