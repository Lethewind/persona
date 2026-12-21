import { useEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { ApiError, errorText } from "../lib/api";
import { spaceCloseScope, type SpaceCloseRequest } from "../lib/close-space-request";
import { confirmSpaceClose, incompleteSpaceClose, previewSpaceClose, spaceCloseActionError, spaceCloseNeedsPreview, undoSpaceClose, type SpaceCloseAgent, type SpaceClosePreview, type SpaceCloseResult } from "../lib/close-space";
import { runtimeAgents, runtimeSessions } from "../lib/runtime-list";
import { retryFullAgentSessions } from "../lib/sessions";
import { refresh } from "../lib/store";
import { refreshWorkspaceCatalog } from "../lib/workspace-catalog-more";
import { Button, Dialog, Loading, toast } from "../ui/atoms";

function refreshLists() {
  runtimeAgents.invalidate();
  runtimeSessions.invalidate();
  retryFullAgentSessions();
  void refresh().catch(() => {});
  void refreshWorkspaceCatalog();
}

function offerUndo(request: SpaceCloseRequest, result: SpaceCloseResult, incomplete: boolean, workspaceKept: boolean) {
  const undoToken = result.undo_token;
  const expires = Date.parse(result.undo_expires_at ?? "");
  const remaining = Number.isFinite(expires) ? expires - Date.now() : 10 * 60_000;
  const message = incomplete ? "close-space.partial" : workspaceKept ? "close-space.sessions_done" : "close-space.done";
  toast(t(message), incomplete ? "info" : "ok",
    undoToken && remaining > 0 ? {
      label: t("close-space.undo"), durationMs: remaining,
      run: () => {
        if (request.scope !== spaceCloseScope()) return;
        toast(t("close-space.undo_working"));
        void undoSpaceClose(request.target, undoToken).then(({ failed }) => {
          if (request.scope !== spaceCloseScope()) return;
          refreshLists();
          toast(t(failed?.length ? "close-space.undo_partial" : "close-space.undone"), failed?.length ? "error" : "ok");
        }, (error: unknown) => {
          if (request.scope !== spaceCloseScope()) return;
          refreshLists();
          const expired = error instanceof ApiError && error.status === 410 && error.code === "undo_expired";
          toast(t(expired ? "close-space.undo_expired" : "close-space.undo_failed"), "error");
        });
      },
    } : undefined);
}

function agentOutcome(agent: SpaceCloseAgent): string {
  switch (agent.outcome) {
    case "close": return t("close-space.agent_closes");
    case "archive": return t("close-space.agent_archives");
    case "gone": return t("close-space.agent_gone");
    case "closed": return t("close-space.agent_closed");
    case "not_running": return t("close-space.agent_archived");
    default:
      return agent.archived
        ? t("close-space.agent_archived_open", { reason: agent.reason || t("close-space.agent_stays") })
        : agent.reason || t("close-space.agent_stays");
  }
}

function SpaceOutcomes({ agents, workspace }: Pick<SpaceClosePreview, "agents" | "workspace">) {
  const dirty = workspace?.dirty ?? 0;
  return <div className="flex flex-col gap-3">
    <ul aria-label={t("close-space.agents")} className="divide-y divide-line">
      {agents.map((agent) => <li key={agent.session_id} className="py-2">
        <p className="break-words text-label font-medium text-ink">{agent.title || t("lib-format.untitled_session")}</p>
        <p className="text-submeta text-ink-2">{agentOutcome(agent)}</p>
      </li>)}
    </ul>
    {workspace && <section className="rounded-control border border-line bg-inset p-3">
      <h3 className="text-label font-medium text-ink">{t("close-space.workspace")}</h3>
      <p className="text-submeta text-ink-2">{workspace.action === "close" ? t("close-space.workspace_closes")
        : workspace.action === "closed" ? t("close-space.workspace_closed")
        : workspace.reason || t("close-space.workspace_stays")}</p>
      {dirty > 0 && <p className="mt-1 text-submeta text-attention">{t("close-space.dirty", { count: dirty })}</p>}
    </section>}
  </div>;
}

type Phase = { type: "loading" } | { type: "preview"; preview: SpaceClosePreview }
  | { type: "confirming"; preview: SpaceClosePreview } | { type: "error"; message: string; retry: boolean }
  | { type: "partial"; result: SpaceCloseResult };

export function CloseSpaceDialog({ request, onClose }: { request: SpaceCloseRequest; onClose: () => void }) {
  const { target } = request;
  const [phase, setPhase] = useState<Phase>({ type: "loading" });
  const [attempt, setAttempt] = useState(0);
  const confirming = useRef(false);
  useEffect(() => {
    const controller = new AbortController();
    const scopeCurrent = () => !controller.signal.aborted && request.scope === spaceCloseScope();
    void previewSpaceClose(request, controller.signal).then((preview) => {
      if (scopeCurrent()) setPhase({ type: "preview", preview });
    }, (error: unknown) => {
      if (!scopeCurrent()) return;
      const denied = error instanceof ApiError && [403, 404, 501].includes(error.status);
      setPhase({ type: "error", message: spaceCloseActionError(error) || errorText(error), retry: !denied });
    });
    return () => controller.abort();
  }, [attempt, request]);

  const preview = phase.type === "preview" || phase.type === "confirming" ? phase.preview : undefined;
  const retry = () => {
    if (confirming.current) return;
    setPhase({ type: "loading" });
    setAttempt((i) => i + 1);
  };
  const confirm = async () => {
    const token = preview?.token;
    if (!preview?.ready || !token || confirming.current || request.scope !== spaceCloseScope()) return;
    confirming.current = true;
    setPhase({ type: "confirming", preview });
    try {
      const result = await confirmSpaceClose(target, token);
      if (request.scope !== spaceCloseScope()) return;
      refreshLists();
      const incomplete = incompleteSpaceClose(result, preview);
      offerUndo(request, result, incomplete, preview.workspace?.action === "keep");
      if (incomplete) setPhase({ type: "partial", result });
      else onClose();
    } catch (error) {
      if (request.scope !== spaceCloseScope()) return;
      const retry = spaceCloseNeedsPreview(error);
      if (!retry) refreshLists();
      setPhase({ type: "error", message: spaceCloseActionError(error) || t("close-space.unconfirmed"), retry });
    } finally {
      confirming.current = false;
    }
  };
  const busy = phase.type === "confirming";
  const close = () => { if (!confirming.current) onClose(); };
  const previewBlocked = phase.type === "preview" && (!phase.preview.ready || !phase.preview.token);
  const buttonLabel = phase.type === "partial" || phase.type === "error" && !phase.retry ? t("common.close") : t("common.cancel");
  return <Dialog open onClose={close} title={t(phase.type === "partial" ? "close-space.result_title" : "close-space.title", { name: target.name })} footer={<>
    <Button tone="quiet" disabled={busy} onClick={close}>{buttonLabel}</Button>
    {phase.type === "error" && phase.retry && <Button onClick={retry}>{t("close-space.retry")}</Button>}
    {preview && <Button tone="danger" busy={busy} disabled={busy || !preview.ready || !preview.token} onClick={() => { void confirm(); }}>{t("close-space.confirm")}</Button>}
  </>}>
    {phase.type === "loading" && <Loading label={t("close-space.previewing")} />}
    {phase.type === "error" && <div className="space-y-2 text-label" role="alert">
      <p className="text-danger">{phase.message}</p>
      {phase.retry && <p className="text-ink-2">{t("close-space.preview_again")}</p>}
    </div>}
    {preview && <>
      {busy && <p className="text-label text-ink-2" role="status">{t("close-space.closing")}</p>}
      {previewBlocked && <div className="mb-2 flex flex-wrap items-center gap-2">
        <p className="text-label text-attention" role="status">{t("close-space.blocked")}</p>
        <Button tone="quiet" onClick={retry}>{t("close-space.retry")}</Button>
      </div>}
      <SpaceOutcomes {...preview} />
    </>}
    {phase.type === "partial" && <>
      <p className="text-label text-attention" role="status">{t("close-space.partial")}</p>
      <SpaceOutcomes {...phase.result} />
    </>}
  </Dialog>;
}
