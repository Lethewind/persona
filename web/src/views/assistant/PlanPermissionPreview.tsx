import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import type { PlanPermissionPreview, PlanStartOptions, PlanTask, TaskPermissionPreview, TaskPlan } from "../../lib/feed";
import { previewPlanPermissions } from "../../lib/feed-actions";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { permissionSourceText } from "./ExecutionPermission";

export function usePlanPermissionPreview(plan: TaskPlan, selection: string | null) {
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<{ key: string; preview?: PlanPermissionPreview }>({ key: "" });
  const { id, conversation, manager, state } = plan;
  const key = JSON.stringify([manager, conversation, id, state, selection, attempt]);
  useEffect(() => {
    if (!selection) return;
    const [edits, options] = JSON.parse(selection) as [Partial<PlanTask>[] | undefined, PlanStartOptions | undefined];
    const request = new AbortController();
    void previewPlanPermissions({ id, conversation, manager }, edits ?? undefined, options ?? undefined, request.signal).then(
      (preview) => { if (!request.signal.aborted) setResult({ key, preview }); },
      () => { if (!request.signal.aborted) setResult({ key }); },
    );
    return () => request.abort();
  }, [key, id, conversation, manager, selection]);
  return {
    preview: result.key === key ? result.preview : undefined,
    error: Boolean(selection && result.key === key && !result.preview),
    retry: () => setAttempt((value) => value + 1),
  };
}

export function PlanPermissionNotice({ preview, error, changed, retry }: { preview?: PlanPermissionPreview; error: boolean; changed: boolean; retry: () => void }) {
  if (error) return (
    <div role="status" className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-orange-tint px-3 py-2 text-label text-orange">
      {t("assistant-tasks.plan_permission_check_failed")}
      <Button size="sm" tone="quiet" onClick={retry}>{t("assistant-tasks.plan_permission_check_retry")}</Button>
    </div>
  );
  if (!preview?.blocked_count && !changed) return null;
  return (
    <div role="status" data-plan-permission-summary className="flex items-start gap-2 rounded-control bg-orange-tint px-3 py-2.5 text-label text-orange">
      <Icon name="info" size={14} className="mt-0.5 shrink-0" />
      <div className="flex flex-col gap-0.5">
        {changed && <span className="font-semibold">{t("assistant-tasks.plan_permission_changed")}</span>}
        {preview && preview.blocked_count > 0 && <>
          <span className="font-semibold">{t("assistant-tasks.plan_permission_summary", { ready: preview.ready_count, blocked: preview.blocked_count })}</span>
          <span>{t("assistant-tasks.plan_permission_pending_note")}</span>
        </>}
      </div>
    </div>
  );
}

/** The owner's own confirmation of a row whose permission is unverified (owner_confirmable): confirm starts it, or in a
 *  plan of several rows marks it for the card's Start; cancel takes a marked confirmation back. */
export interface OwnerConfirmation {
  confirmed: boolean;
  disabled: boolean;
  confirm: () => void;
  cancel: () => void;
}

/** Why an unverified row can't start and what the owner can do, by the server's unverified_cause (a hub from before it
 *  sends none: the generic sentence). While a row is blocked the card's edit button reads plan_permission_adjust. */
function unverifiedCopy(permission: TaskPermissionPreview, machine: string): { why: string; next: string } {
  const edit = t("assistant-tasks.plan_permission_adjust");
  switch (permission.unverified_cause) {
    case "agent_unknown":
      return {
        why: permission.launcher ? t("assistant-tasks.plan_permission_agent_unknown", { launcher: permission.launcher }) : t("assistant-tasks.plan_permission_agent_unknown_any"),
        next: t("assistant-tasks.plan_permission_agent_unknown_next", { edit }),
      };
    case "computer_offline":
      return { why: t("assistant-tasks.plan_permission_offline", { name: machine }), next: t("assistant-tasks.plan_permission_offline_next", { edit }) };
    case "target_unresolved":
      return { why: t("assistant-tasks.plan_permission_target"), next: t("assistant-tasks.plan_permission_target_next", { edit }) };
  }
  return { why: t("assistant-tasks.plan_permission_unverified", { name: machine }), next: t("assistant-tasks.plan_permission_target_next", { edit }) };
}

export function PlanTaskPermissionNote({ permission, machine, ownerConfirm }: { permission: TaskPermissionPreview; machine: string; ownerConfirm?: OwnerConfirmation }) {
  if (permission.reason === "unverified" && permission.owner_confirmable && ownerConfirm && permission.requested) {
    const mode = agentApprovalModeTitle(permission.requested);
    return ownerConfirm.confirmed ? (
      <div data-plan-permission-confirmed className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2">
        <span className="flex min-w-0 items-start gap-1.5"><Icon name="check" size={12} className="mt-0.5 shrink-0" />{t("assistant-tasks.plan_permission_confirmed", { mode })}</span>
        <Button size="sm" tone="quiet" disabled={ownerConfirm.disabled} onClick={ownerConfirm.cancel}>{t("assistant-tasks.plan_permission_confirm_undo")}</Button>
      </div>
    ) : (
      <div data-plan-permission-confirmable className="flex flex-col items-start gap-1.5">
        <p data-plan-permission-blocked className="flex min-w-0 items-start gap-1.5 text-label text-orange"><Icon name="info" size={12} className="mt-0.5 shrink-0" />{t("assistant-tasks.plan_permission_unverified", { name: machine })}</p>
        <p className="text-submeta text-ink-3">{t("assistant-tasks.plan_permission_confirm_hint")}</p>
        <Button size="sm" tone="secondary" data-plan-permission-confirm="" disabled={ownerConfirm.disabled} onClick={ownerConfirm.confirm}>{t("assistant-tasks.plan_permission_confirm_start", { mode })}</Button>
      </div>
    );
  }
  if (permission.reason === "unverified") {
    const { why, next } = unverifiedCopy(permission, machine);
    return (
      <div data-plan-permission-unverified={permission.unverified_cause || ""} className="flex flex-col items-start gap-1">
        <p data-plan-permission-blocked className="flex min-w-0 items-start gap-1.5 text-label text-orange"><Icon name="info" size={12} className="mt-0.5 shrink-0" />{why}</p>
        <p className="text-submeta text-ink-3">{next}</p>
      </div>
    );
  }
  if (permission.reason) {
    const mode = permission.requested ? agentApprovalModeTitle(permission.requested) : "";
    const copy = permission.reason === "unsupported" && mode
      ? t("assistant-tasks.plan_permission_unsupported", { name: machine, mode })
      : permission.reason === "blocked_dependency"
        ? t("assistant-tasks.plan_permission_dependency")
        : permission.reason === "readonly"
          ? t("assistant-tasks.plan_permission_readonly")
          : t("assistant-tasks.plan_permission_unverified", { name: machine });
    return <p data-plan-permission-blocked className="flex min-w-0 items-start gap-1.5 text-label text-orange"><Icon name="info" size={12} className="mt-0.5 shrink-0" />{copy}</p>;
  }
  const source = permissionSourceText(permission.source ?? "");
  return source ? <p className="text-submeta text-ink-3">{source}</p> : null;
}
