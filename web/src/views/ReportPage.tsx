// Task-private Markdown report page for decision/acceptance card links (#32747). The server
// stored the local report's bytes under the task; this page fetches them with the normal
// authenticated API and renders the full text with the shared Markdown renderer.
import { useCallback, useEffect, useState } from "react";
import { t } from "../i18n";
import { errorText, isAbort } from "../lib/api";
import { navigate, type Route } from "../lib/router";
import { MANAGER_HEADER } from "../lib/manager-choice";
import { apiTaskTwinBlob } from "../lib/task-twin";
import { Markdown } from "../ui/Markdown";
import { Button, Loading } from "../ui/atoms";
import { Icon } from "../ui/icons";

type ReportRoute = Extract<Route, { name: "report" }>;

type Phase = { kind: "loading" } | { kind: "ready"; text: string; mime: string } | { kind: "error"; message: string; notFound?: boolean };

export function ReportPage({ route }: { route: ReportRoute }) {
  const [phase, setPhase] = useState<Phase>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  // Only an explicit `manager` in the minted URL names the owner. Without it, send no manager
  // scope (and skip the browser's implicit pick) so the hub's byTodo infers the owning manager
  // from the task; forcing the roster default could route another manager's report to the wrong
  // assistant and 404 on multi-manager hubs (#33237).
  const manager = route.manager?.trim() || undefined;

  const goBack = useCallback(() => {
    navigate({ name: "todos", id: route.todoId }, true);
  }, [route.todoId]);

  const retry = useCallback(() => setAttempt((n) => n + 1), []);

  useEffect(() => {
    const ac = new AbortController();
    setPhase({ kind: "loading" });
    const taskPath = `/tasks/${encodeURIComponent(route.todoId)}/reports/${encodeURIComponent(route.reportId)}`;
    const legacyPath = `/todos/${encodeURIComponent(route.todoId)}/reports/${encodeURIComponent(route.reportId)}`;
    void (async () => {
      try {
        // W2-S5a: read the report bytes from the canonical /tasks twin first; a pre-handler route absence on an
        // N-1 hub falls back once to /todos. The report pattern stays in the hub's byTodo owner route, so the
        // manager-less request keeps skipManagerSelection and the explicit manager header keeps its scope.
        const blob = await apiTaskTwinBlob(taskPath, legacyPath, {
          signal: ac.signal,
          ...(manager
            ? { headers: { [MANAGER_HEADER]: manager } }
            : { skipManagerSelection: true }),
        });
        const text = await blob.text();
        if (ac.signal.aborted) return;
        setPhase({ kind: "ready", text, mime: blob.type });
      } catch (err) {
        if (ac.signal.aborted || isAbort(err)) return;
        const status = (err as { status?: number })?.status;
        setPhase({ kind: "error", message: errorText(err), notFound: status === 404 });
      }
    })();
    // The effect owns the controller and aborts the previous request on report/manager change
    // or unmount, so a slow stale response cannot overwrite the current report (#33237).
    return () => ac.abort();
  }, [route.todoId, route.reportId, manager, attempt]);

  return (
    <main className="mx-auto flex min-h-dvh w-full max-w-3xl flex-col bg-bg px-4 py-6 sm:px-8">
      <header className="mb-4 flex items-center justify-between gap-3">
        <button
          type="button"
          onClick={goBack}
          className="inline-flex min-w-0 items-center gap-1.5 rounded-control text-label font-medium text-accent-ink hover:underline"
        >
          <Icon name="back" size={14} />
          <span className="truncate">{t("report.back_to_task")}</span>
        </button>
      </header>

      {phase.kind === "loading" && (
        <div className="flex flex-1 items-center justify-center py-24">
          <Loading label={t("report.loading")} />
        </div>
      )}

      {phase.kind === "error" && (
        <div className="flex flex-col items-center gap-3 py-24 text-center">
          <Icon name="info" size={22} className="text-red" />
          <p className="text-meta text-red" role="alert">
            {phase.notFound ? t("report.not_found") : t("report.failed", { error: phase.message })}
          </p>
          <div className="flex flex-wrap justify-center gap-2">
            <Button tone="primary" onClick={retry}>
              {t("report.retry")}
            </Button>
            <Button tone="secondary" onClick={goBack}>
              {t("report.back_to_task")}
            </Button>
          </div>
        </div>
      )}

      {phase.kind === "ready" && (
        <article className="rounded-card bg-surface p-5 shadow-card sm:p-8">
          {phase.mime.includes("plain") ? (
            <pre className="whitespace-pre-wrap break-words font-mono text-meta leading-relaxed text-ink">{phase.text}</pre>
          ) : (
            <Markdown text={phase.text} />
          )}
        </article>
      )}
    </main>
  );
}
