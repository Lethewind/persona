// One scheduled task in a dialog (the iOS app's AssistantTaskEditor): when (once / every day / every N minutes / a cron
// expression, checked by the hub as it is typed), the
// prompt, permission mode, which conversation runs go into, "Run now", the last result and the task's own runs.
// A new one has "Cancel" / "Add", so trying a template and backing out creates nothing; an existing one is saved with
// "Save" and deleted after an inline confirmation.
import { Suspense, useEffect, useMemo, useState } from "react";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { conversationPage } from "../../lib/conversation-page";
import { otherManager, shownManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import {
  BYPASS, DAY_NAMES, everyLabel, fromLocalInput, grantKinds, INTERVALS, lastRunText, MAX_EVERY, MIN_EVERY, momentLabel, nextRun, normalizeDays,
  parseTime, permissionModeOptions, repeatsLabel, sameTask, taskBody, taskStartsFresh, taskTitle, toLocalInput, untilLabel, validateTask,
  INBOX_SOURCE_LABELS_FEATURE, TASK_CRON_FEATURE, TASK_INBOX_FEATURE, TASK_PUSH_FEATURE, WEEKEND, withPush, withRepeat, WORKDAYS, type GrantKind, type InboxMode, type Push, type Repeat, type Run, type Task, type TaskLauncherName, type RunHistory, historyRuns,
} from "../../lib/routines";
import { getState, hubHas, useStore } from "../../lib/store";
import { Button, cx, Dialog, Spinner, toast, useNow } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { scrollBehavior } from "../../ui/stream/motion";
import { Field, inputClass, Segmented, SectionTitle, Switch, textareaClass } from "./parts";
import { RunLine, RunMark } from "./RunLine";
import { lazyPage } from "../../lib/lazy-page";
import { t } from "../../i18n";
import { CronScheduleFields } from "./CronScheduleFields";

export { RunLine, RunMark };

const TaskPromptEditor = lazyPage(() => import("./TaskPromptEditor").then((m) => m.TaskPromptEditor));
const TaskExecutionFields = lazyPage(() => import("./TaskExecutionFields").then((m) => m.TaskExecutionFields));

/** Brings an inline confirmation into view once, when it appears (stable, so not on every render). */
const reveal = (el: HTMLElement | null) => el?.scrollIntoView({ block: "nearest", behavior: scrollBehavior() });

const everyOk = (m?: number) => Number.isInteger(m) && (m ?? 0) >= MIN_EVERY && (m ?? 0) <= MAX_EVERY;

// The note under a field, and a quick-pick chip (a weekday shortcut, an interval, a cron example), as every one writes them.
const HINT = "mt-1.5 px-1 text-submeta leading-relaxed text-ink-3";
const CHIP = "h-6 whitespace-nowrap rounded-full px-2.5 text-[11.5px] font-medium transition-colors";

export function TaskEditor({
  task,
  sourceLaunchers,
  history,
  latest,
  readOptions,
  manager,
  isCurrent,
  onClose,
  onSaved,
  onDeleted,
}: {
  task: Task;
  sourceLaunchers?: readonly TaskLauncherName[];
  history?: Run[];
  latest?: Task;
  readOptions?: NonNullable<Parameters<typeof api>[1]>;
  manager?: string;
  isCurrent?: () => boolean;
  onClose: () => void;
  onSaved: (t: Task) => void;
  onDeleted: (t: Task) => void;
}) {
  const reqOpts = useMemo(() => readOptions ?? {}, [readOptions]);
  const targetManager = manager ?? shownManager();
  const stillCurrent = () => isCurrent?.() ?? true;
  const creating = !task.id;
  const [draft, setDraft] = useState<Task>(task);
  const [saved, setSaved] = useState<Task | null>(creating ? null : task);
  const [pushTouched, setPushTouched] = useState(false);
  const [busy, setBusy] = useState<"" | "save" | "run" | "delete" | "fresh">("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [askBypass, setAskBypass] = useState(false);
  const [readRuns, setRuns] = useState<Run[]>([]);
  // Reuse the parent’s ordered reads on schedule events and reconnect. Do not replace unsaved edits.
  const runs = history ? history.filter((row) => row.ref_id === saved?.id) : readRuns;
  const nowMs = useNow(30_000);
  const now = useMemo(() => new Date(nowMs), [nowMs]);
  /** The conversation it was scheduled from: "Continue the original chat" can be switched off (and back on before saving). */
  const origin = task.session_id;
  /** "Push when done" shows when the hub takes it (task_push), or the task already has it. */
  const hasPush = useStore((s) => hubHas(s.features, TASK_PUSH_FEATURE)) || task.push === "asked";
  /** "When done, put it in the Inbox" shows when the hub takes it (task_inbox), or the task already has it. */
  const hasInbox = useStore((s) => hubHas(s.features, TASK_INBOX_FEATURE)) || !!task.inbox;
  const hasInboxDestination = useStore((s) => hubHas(s.features, INBOX_SOURCE_LABELS_FEATURE));
  const hasInput = useStore((s) => hubHas(s.features, "task_input"));
  const hasExecution = useStore((s) => hubHas(s.features, "task_execution")) || !!task.execution || !!task.cwd || !!task.launcher || !!task.model;
  /** "Cron" shows when the hub runs cron tasks (task_cron), or the task already is one. */
  const hasCron = useStore((s) => hubHas(s.features, TASK_CRON_FEATURE)) || task.repeat === "cron";

  useEffect(() => {
    if (history || !saved?.id) return;
    let live = true;
    api<RunHistory>(`/assistant/runs?ref=${enc(saved.id)}`, reqOpts)
      .then((r) => live && stillCurrent() && setRuns(historyRuns(r)))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [history, reqOpts, saved?.id, saved?.last_run]);

  /** What the hub said is wrong with the cron expression being typed ("" while it is fine or not checked yet). */
  const [cronProblem, setCronProblem] = useState("");
  const changed = !saved || !sameTask(saved, draft);
  // An unchanged task is already stored by the hub: a pending or failed preview must not block Run now.
  const problem = validateTask(draft, now, saved) || (changed && draft.repeat === "cron" && cronProblem ? cronProblem : null);
  /** The user changed a field since it opened: a new task says what is missing only from then on; until then a grey
   *  Add is enough (a blank one opened in red before anything was typed). */
  const [edited, setEdited] = useState(false);
  const edit = (next: (d: Task) => Task) => {
    setEdited(true);
    setDraft(next);
  };
  const set = (patch: Partial<Task>) => edit((d) => ({ ...d, ...patch }));
  const working = busy !== "";
  /** The time zone the hub reads a daily time and a cron expression in, named as the list's footer names it; "your time
   *  zone" only when the hub doesn't say. */
  const zone = useStore((s) => s.assistant?.timezone);

  /** Saves what changed (adds a new one); returns the task as the hub has it, null when it didn't. */
  const persist = async (): Promise<Task | null> => {
    if (saved && !changed) return saved;
    if (problem) {
      toast(problem, "error");
      return null;
    }
    const body = taskBody(draft, saved);
    const r = saved
      ? await api<{ task: Task }>(`/assistant/tasks/${enc(saved.id)}`, { ...reqOpts, method: "PUT", json: body })
      : await api<{ task: Task }>("/assistant/tasks", { ...reqOpts, method: "POST", json: body });
    if (!stillCurrent()) return null;
    setSaved(r.task);
    // A failed Run now keeps this draft. Reconcile canonical pins without replacing edits made during the save.
    setDraft((current) => {
      if (current === draft) return r.task;
      const next = {
        ...current, id: r.task.id, state_note: r.task.state_note, model_revision: r.task.model_revision,
        execution: r.task.execution, execution_error: r.task.execution_error,
      };
      for (const key of ["launcher", "model", "effort", "cwd", "execution_machine_id"] as const) {
        if (current[key] === draft[key]) next[key] = r.task[key];
      }
      return next;
    });
    onSaved(r.task);
    return r.task;
  };

  const save = async () => {
    setBusy("save");
    try {
      if (await persist()) {
        toast(creating ? t("assistant-taskeditor.added", { title: taskTitle(draft) }) : t("assistant-taskeditor.saved"), "ok");
        onClose();
      }
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy("");
    }
  };

  const runNow = async () => {
    setBusy("run");
    try {
      const task = await persist();
      if (!task) return;
      const r = await api<{ session_id: string; machine_id: string }>(`/assistant/tasks/${enc(task.id)}/run`, { ...reqOpts, method: "POST", json: {} });
      if (!stillCurrent()) return;
      toast(t("assistant-taskeditor.run_started", { title: taskTitle(task) }));
      onClose();
      const assistantMachine = getState().assistant?.machine_id;
      const nameMachine = Boolean((r.machine_id && r.machine_id !== assistantMachine) || otherManager(targetManager));
      navigate(conversationPage(r.session_id, r.machine_id, targetManager, undefined, nameMachine));
    } catch (e) {
      toast(e instanceof ApiError && e.status === 409 ? e.message || t("assistant-taskeditor.still_running") : errorText(e), "error");
    } finally {
      setBusy("");
    }
  };

  const startOver = async () => {
    if (!saved) return;
    setBusy("fresh");
    try {
      const r = await api<{ task: Task }>(`/assistant/tasks/${enc(saved.id)}/fresh`, { ...reqOpts, method: "POST", json: {} });
      if (!stillCurrent()) return;
      setSaved((s) => (s ? { ...s, run_machine_id: r.task.run_machine_id, run_session_id: r.task.run_session_id, run_launcher: r.task.run_launcher } : s));
      onSaved({ ...saved, ...r.task });
      toast(t("assistant-taskeditor.fresh_next"), "ok");
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy("");
    }
  };

  /** Stops one kind from starting without asking in this task's runs (#8045): its next plan of that kind asks again. */
  const [ungranting, setUngranting] = useState("");
  const removeGrant = async (kind: string) => {
    if (!saved || ungranting) return;
    setUngranting(kind);
    try {
      const r = await api<{ task: Task }>(`/assistant/tasks/${enc(saved.id)}/start-grant`, { ...reqOpts, method: "DELETE", json: { kind } });
      if (!stillCurrent()) return;
      // only the grant: what the user is editing stays as it is
      setSaved((s) => (s ? { ...s, start_grant: r.task.start_grant ?? null } : s));
      onSaved(r.task);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setUngranting("");
    }
  };

  const remove = async () => {
    if (!saved) return;
    setBusy("delete");
    try {
      await api(`/assistant/tasks/${enc(saved.id)}`, { ...reqOpts, method: "DELETE" });
      if (!stillCurrent()) return;
      toast(t("assistant-taskeditor.deleted", { title: taskTitle(saved) }), "ok");
      onDeleted(saved);
      onClose();
    } catch (e) {
      toast(errorText(e), "error");
      setBusy("");
    }
  };

  const open = (sid: string, mid?: string) => {
    onClose();
    const resolvedMid = mid
      ?? runs.find((r) => r.session_id === sid && r.machine_id)?.machine_id
      ?? (sid === saved?.run_session_id ? saved.run_machine_id : undefined);
    const assistantMachine = getState().assistant?.machine_id;
    const nameMachine = Boolean((resolvedMid && resolvedMid !== assistantMachine) || otherManager(targetManager));
    navigate(conversationPage(sid, resolvedMid, targetManager, undefined, nameMachine));
  };

  const close = () => {
    if (!working) onClose();
  };

  const footer = confirmDelete ? (
    <>
      <span className="mr-auto min-w-0 text-meta text-ink-2">{t("assistant-taskeditor.delete_confirm")}</span>
      <Button tone="quiet" disabled={working} onClick={() => setConfirmDelete(false)}>{t("common.cancel")}</Button>
      <Button tone="danger" busy={busy === "delete"} onClick={() => void remove()}>{t("assistant-taskeditor.delete")}</Button>
    </>
  ) : (
    <>
      {!creating && (
        <Button tone="quiet" icon="trash" className="text-red enabled:hover:text-red" disabled={working} onClick={() => setConfirmDelete(true)}>{t("assistant-taskeditor.delete")}</Button>
      )}
      <span className={cx("mr-auto min-w-0 truncate text-submeta", problem ? "text-red" : "text-ink-3")}>{(changed || (draft.repeat === "cron" && !!cronProblem)) && (edited || !creating) && problem ? problem : ""}</span>
      <Button tone="quiet" disabled={working} onClick={onClose}>{t("common.cancel")}</Button>
      <Button tone="primary" busy={busy === "save"} disabled={working || !!problem || (!creating && !changed)} onClick={() => void save()}>{creating ? t("assistant-taskeditor.add") : t("common.save")}</Button>
    </>
  );

  const next = nextRun(saved ?? draft);
  const summary = latest ?? saved;
  const last = summary ? lastRunText(summary, now) : null;
  const own = saved?.run_session_id;
  const freshEachRun = taskStartsFresh(draft);

  return (
    <Dialog open onClose={close} width={600} title={creating ? t("assistant-taskeditor.new_title") : taskTitle(saved ?? draft)} footer={footer}>
      <div className="-mx-4 max-h-[min(64vh,680px)] overflow-y-auto px-4 pb-1">
        <div className="flex flex-col gap-5">
          <div className="flex items-end gap-3">
            <div className="min-w-0 flex-1">
              <Field label={t("assistant-taskeditor.title_label")}>
                <input
                  className={inputClass}
                  value={draft.title}
                  autoFocus={creating}
                  placeholder={draft.repeat === "once" ? t("assistant-taskeditor.title_optional") : t("assistant-taskeditor.title_example")}
                  onChange={(e) => set({ title: e.target.value })}
                />
              </Field>
            </div>
            <label className="flex h-9 shrink-0 cursor-pointer items-center gap-2 whitespace-nowrap text-label text-ink-2">
              {t("assistant-taskeditor.enabled")}
              <Switch checked={draft.enabled} label={t("assistant-taskeditor.enabled")} onChange={(on) => set({ enabled: on })} />
            </label>
          </div>

          <section>
            <SectionTitle>{t("assistant-taskeditor.section_when")}</SectionTitle>
            <div className="flex flex-col gap-3 rounded-card bg-inset p-3 shadow-hairline">
              <Segmented<Repeat>
                label={t("assistant-taskeditor.repeat")}
                value={draft.repeat}
                onChange={(r) => edit((d) => {
                  const next = withRepeat(d, r, new Date());
                  return creating && !pushTouched ? withPush(next, r === "once" ? "" : "asked") : next;
                })}
                options={[
                  { v: "once", label: t("assistant-taskeditor.repeat_once") },
                  { v: "daily", label: t("assistant-taskeditor.repeat_daily") },
                  { v: "interval", label: t("assistant-taskeditor.repeat_interval") },
                  ...(hasCron ? [{ v: "cron" as const, label: t("assistant-taskeditor.repeat_cron") }] : []),
                ]}
              />
              {draft.repeat === "once" && <OnceWhen draft={draft} now={now} onChange={(at) => set({ at })} />}
              {draft.repeat === "daily" && <DailyWhen draft={draft} onChange={set} />}
              {draft.repeat === "interval" && <IntervalWhen minutes={draft.every_minutes ?? 0} onChange={(m) => set({ every_minutes: m })} />}
              {draft.repeat === "cron" && <CronScheduleFields cron={draft.cron ?? ""} readOptions={reqOpts} onChange={(cron) => set({ cron })} onProblem={setCronProblem} />}
              {draft.repeat !== "once" && <UntilWhen draft={draft} now={now} onChange={(until) => set({ until })} />}
            </div>
            <p className={HINT}>
              {draft.enabled && next && saved && !changed
                ? t("assistant-taskeditor.next_run", { when: momentLabel(next, now), until: untilLabel(next, now) })
                : draft.repeat === "once"
                  ? t("assistant-taskeditor.once_hint")
                  : draft.repeat === "daily"
                    ? zone
                      ? t("assistant-taskeditor.daily_hint_zone", { days: repeatsLabel(draft.weekdays), time: draft.time || "--:--", zone })
                      : t("assistant-taskeditor.daily_hint", { days: repeatsLabel(draft.weekdays), time: draft.time || "--:--" })
                    : draft.repeat === "cron"
                    ? zone
                      ? t("assistant-taskeditor.cron_hint_named", { zone })
                      : t("assistant-taskeditor.cron_hint", { zone: t("assistant-taskeditor.cron_hint_zone") })
                    : everyOk(draft.every_minutes)
                      ? t("assistant-taskeditor.interval_hint", { every: everyLabel(draft.every_minutes ?? 0) })
                      : t("assistant-taskeditor.interval_hint_blank")}
            </p>
            {draft.repeat !== "once" && (
              <p className={HINT}>{t("assistant-taskeditor.until_hint")}</p>
            )}
          </section>

          {hasExecution && <Suspense fallback={<Spinner />}><TaskExecutionFields draft={draft} sourceLaunchers={sourceLaunchers} saved={saved} manager={manager} disabled={working} onChange={set} /></Suspense>}

          <section>
            <SectionTitle>{t("assistant-taskeditor.section_prompt")}</SectionTitle>
            {hasInput ? <Suspense fallback={<Spinner />}><TaskPromptEditor draft={draft} saved={saved} manager={manager} readOptions={readOptions} isCurrent={isCurrent} disabled={working} onChange={(prompt, prompt_selections) => set({ prompt, prompt_selections })} /></Suspense> : <textarea
              className={textareaClass}
              rows={6}
              value={draft.prompt}
              placeholder={t("assistant-taskeditor.prompt_placeholder")}
              aria-label={t("assistant-taskeditor.prompt_placeholder")}
              onChange={(e) => set({ prompt: e.target.value })}
            />}
            <p className={HINT}>{t("assistant-taskeditor.prompt_hint")}</p>
          </section>

          <Field label={t("assistant-taskeditor.tags_label")} note={t("assistant-taskeditor.tags_note")}>
            <textarea className={textareaClass} rows={2} aria-label={t("assistant-taskeditor.tags_label")} value={(draft.tags ?? []).join("\n")}
              onChange={(event) => set({ tags: event.target.value.split("\n") })} />
          </Field>

          <section>
            <SectionTitle>{t("assistant-taskeditor.section_run")}</SectionTitle>
            {draft.repeat !== "once" && (
              <DisclosureSection data-task-continuity className="mb-3" headerClassName="touch-hit flex w-full min-w-0 items-center gap-2" header={t("assistant-taskeditor.continuity")}>
                <label className="mt-2 flex min-h-11 items-center gap-2">
                  <input
                    type="checkbox"
                    checked={Boolean(draft.fresh_each_run)}
                    onChange={(e) => set({ fresh_each_run: e.target.checked })}
                  />
                  {t("assistant-taskeditor.fresh_each_run")}
                </label>
                <Field label={t("assistant-taskeditor.state_note")}>
                  <textarea
                    className={textareaClass}
                    rows={3}
                    disabled={working}
                    value={draft.state_note?.text ?? ""}
                    onChange={(e) => set({
                      state_note: { revision: draft.state_note?.revision ?? 0, updated_at: draft.state_note?.updated_at ?? "", text: e.target.value },
                    })}
                  />
                </Field>
                <p className={HINT}>{t("assistant-taskeditor.state_note_hint")}</p>
              </DisclosureSection>
            )}
            <div>
              <Field label={t("assistant-taskeditor.permission_label")}>
                <select
                  className={draft.permission_mode === BYPASS ? inputClass.replace(" text-ink ", " font-medium text-red ") : inputClass}
                  value={askBypass ? BYPASS : draft.permission_mode === "default" ? "" : draft.permission_mode ?? ""}
                  onChange={(e) => {
                    const v = e.target.value;
                    if (v === BYPASS && draft.permission_mode !== BYPASS) setAskBypass(true);
                    else {
                      setAskBypass(false);
                      set({ permission_mode: v || undefined });
                    }
                  }}
                >
                  <option value="">{t("assistant-taskeditor.permission_default")}</option>
                  {draft.permission_mode && draft.permission_mode !== "default" && !permissionModeOptions().some((m) => m.id === draft.permission_mode) && (
                    <option value={draft.permission_mode}>{draft.permission_mode}</option>
                  )}
                  {permissionModeOptions().map((m) => (
                    <option key={m.id} value={m.id}>{m.title}</option>
                  ))}
                </select>
              </Field>
            </div>
            {askBypass ? (
              <div ref={reveal} role="alertdialog" aria-label={t("assistant-taskeditor.bypass_title")} className="mt-3 rounded-card bg-red-tint p-3">
                <p className="text-meta font-medium text-red">{t("assistant-taskeditor.bypass_title")}</p>
                <p className="mt-1 text-meta leading-relaxed text-ink-2">
                  {t("assistant-taskeditor.bypass_body")}
                </p>
                <div className="mt-2.5 flex justify-end gap-2">
                  <Button tone="quiet" onClick={() => setAskBypass(false)}>{t("common.cancel")}</Button>
                  <Button
                    tone="danger"
                    onClick={() => {
                      setAskBypass(false);
                      set({ permission_mode: BYPASS });
                    }}
                  >
                    {t("assistant-taskeditor.bypass_confirm")}
                  </Button>
                </div>
              </div>
            ) : draft.permission_mode === BYPASS ? (
              <p className="mt-1.5 flex items-center gap-1.5 px-1 text-submeta text-red">
                <Icon name="info" size={13} />
                {t("assistant-taskeditor.bypass_on")}
              </p>
            ) : (
              <p className={HINT}>
                {t("assistant-taskeditor.permission_hint", { mode: t("lib-session-actions.mode_auto") })}
                {draft.session_id ? t("assistant-taskeditor.permission_hint_resume") : ""}
              </p>
            )}
          </section>

          {saved && <StartGrantSection task={saved} removing={ungranting} onRemove={(kind) => void removeGrant(kind)} />}

          {hasPush && (
            <section>
              <SectionTitle>{t("assistant-taskeditor.section_push")}</SectionTitle>
              <Segmented<Push>
                label={t("assistant-taskeditor.section_push")}
                wrap
                value={draft.push ?? ""}
                onChange={(p) => {
                  setPushTouched(true);
                  edit((d) => withPush(d, p));
                }}
                options={[
                  { v: "", label: t("assistant-taskeditor.push_every") },
                  { v: "asked", label: t("assistant-taskeditor.push_asked") },
                ]}
              />
              <p className={HINT}>
                {draft.push === "asked" ? t("assistant-taskeditor.push_hint_asked") : t("assistant-taskeditor.push_hint_every")}
              </p>
            </section>
          )}

          {hasInbox && (
            <section>
              <SectionTitle>{t("assistant-taskeditor.section_inbox")}</SectionTitle>
              <Segmented<InboxMode>
                label={t("assistant-taskeditor.section_inbox")}
                wrap
                value={draft.inbox ?? ""}
                onChange={(inbox) => set({ inbox })}
                options={[
                  { v: "", label: t("assistant-taskeditor.inbox_off") },
                  { v: "worthy", label: t("assistant-taskeditor.inbox_worthy") },
                  { v: "every", label: t("assistant-taskeditor.inbox_every") },
                ]}
              />
              <p className={HINT}>
                {draft.inbox === "every"
                  ? t("assistant-taskeditor.inbox_hint_every")
                  : draft.inbox === "worthy"
                    ? t("assistant-taskeditor.inbox_hint_worthy")
                    : t("assistant-taskeditor.inbox_hint_off")}
              </p>
              {hasInboxDestination && draft.inbox && (
                <div className="mt-2 grid gap-2">
                  <Field label={t("assistant-taskeditor.inbox_source")}>
                    <input className={inputClass} value={draft.inbox_source ?? ""}
                      placeholder={t("assistant-taskeditor.inbox_source_default")}
                      onChange={(e) => set({ inbox_source: Array.from(e.target.value).slice(0, 24).join("") })} />
                  </Field>
                  <Field label={t("assistant-taskeditor.inbox_folder")}>
                    <input className={inputClass} value={draft.inbox_folder ?? ""}
                      placeholder={t("assistant-taskeditor.inbox_folder_default")}
                      onChange={(e) => set({ inbox_folder: e.target.value })} />
                  </Field>
                </div>
              )}
            </section>
          )}

          <section>
            <SectionTitle>{t("assistant-taskeditor.section_chat")}</SectionTitle>
            <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
              {origin && draft.push !== "asked" && !freshEachRun && (
                <div className="flex items-center gap-3 px-3.5 py-2.5">
                  <span className="min-w-0 flex-1 truncate text-meta text-ink">{t("assistant-taskeditor.resume_chat")}</span>
                  <Switch checked={!!draft.session_id} label={t("assistant-taskeditor.resume_chat")} onChange={(on) => set({ session_id: on ? origin : undefined })} />
                </div>
              )}
              {freshEachRun && own && (
                <LinkRow icon="chat" label={t("assistant-taskeditor.view_last")} onClick={() => open(own)} />
              )}
              {!freshEachRun && !draft.session_id &&
                (own ? (
                  <>
                    <LinkRow icon="chat" label={t("assistant-taskeditor.same_chat")} onClick={() => open(own)} />
                    <LinkRow icon="plus" label={t("assistant-taskeditor.fresh_chat")} busy={busy === "fresh"} disabled={working} onClick={() => void startOver()} chevron={false} />
                  </>
                ) : (
                  <div className="flex items-center gap-2.5 px-3.5 py-2.5 text-meta text-ink-2">
                    <Icon name="chat" size={14} className="text-ink-3" />
                    {t("assistant-taskeditor.same_chat")}
                  </div>
                ))}
            </div>
            <p className={HINT}>
              {freshEachRun
                ? t("assistant-taskeditor.fresh_each_run")
                : draft.session_id
                ? t("assistant-taskeditor.chat_hint_resume")
                : own
                  ? t("assistant-taskeditor.chat_hint_own")
                  : t("assistant-taskeditor.chat_hint_new")}
            </p>
          </section>

          <section>
            <div className="flex flex-wrap items-center gap-2">
              <Button tone="secondary" icon="play" busy={busy === "run"} disabled={working || !!problem} onClick={() => void runNow()}>{t("assistant-taskeditor.run_now")}</Button>
              {saved?.last_session_id && saved.last_session_id !== own && (
                <Button tone="quiet" icon="chat" disabled={working} onClick={() => open(saved.last_session_id!)}>{t("assistant-taskeditor.view_last")}</Button>
              )}
              {last && <span className={cx("text-submeta tabular-nums", last.failed ? "text-red" : "text-ink-3")}>{last.text}</span>}
            </div>
            <p className={cx("mt-1.5 px-1 text-submeta leading-relaxed", last?.failed && summary?.last_error ? "text-red" : "text-ink-3")}>
              {last?.failed && summary?.last_error
                ? t("assistant-taskeditor.last_failed", { error: summary.last_error })
                : creating || changed ? t("assistant-taskeditor.run_now_hint_save") : t("assistant-taskeditor.run_now_hint")}
            </p>
          </section>

          {runs.length > 0 && (
            <section>
              <SectionTitle right={runs.length > 5 ? <span className="text-submeta text-ink-3">{t("assistant-taskeditor.run_total", { count: runs.length })}</span> : undefined}>{t("assistant-taskeditor.section_history")}</SectionTitle>
              <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                {runs.slice(0, 5).map((r) => (
                  <RunLine key={r.id} run={r} now={now} onOpen={open} />
                ))}
              </div>
            </section>
          )}
        </div>
      </div>
    </Dialog>
  );
}

/** "Starts without asking" (#8045): the kinds of task this task's own runs start without the plan card, each with
 *  Remove. Nothing when there are none: only ticking it on one of its runs' cards adds one. */
function StartGrantSection({ task, removing, onRemove }: { task: Task; removing: string; onRemove: (kind: string) => void }) {
  const machines = useStore((s) => s.machines);
  const kinds = grantKinds(task);
  if (!kinds.length) return null;
  const place = (k: GrantKind) => [k.machine && (machines.find((m) => m.id === k.machine)?.name ?? k.machine), k.folder].filter(Boolean).join(" · ");
  return (
    <section data-start-grant>
      <SectionTitle>{t("assistant-taskeditor.section_start_grant")}</SectionTitle>
      <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
        {kinds.map((k) => (
          <div key={k.key} data-start-grant-kind className="flex items-center gap-3 px-3.5 py-2.5">
            <Icon name="folder" size={14} className="shrink-0 text-ink-3" />
            <div className="min-w-0 flex-1">
              <div className="truncate text-meta text-ink" title={place(k)}>{place(k)}</div>
              <div className="text-submeta text-ink-3">{t(k.readonly ? "settings-assistantsettings.trust_read" : "settings-assistantsettings.trust_edit")}</div>
            </div>
            <Button
              tone="quiet"
              size="sm"
              className="text-red enabled:hover:text-red pointer-coarse:min-h-11"
              busy={removing === k.key}
              disabled={!!removing}
              aria-label={t("assistant-taskeditor.start_grant_remove_label", { place: place(k) })}
              onClick={() => onRemove(k.key)}
            >
              {t("assistant-taskeditor.start_grant_remove")}
            </Button>
          </div>
        ))}
      </div>
      <p className={HINT}>{t("assistant-taskeditor.start_grant_note")}</p>
    </section>
  );
}

function LinkRow({ icon, label, onClick, busy, disabled, chevron = true }: { icon: "chat" | "plus"; label: string; onClick: () => void; busy?: boolean; disabled?: boolean; chevron?: boolean }) {
  return (
    <button type="button" disabled={disabled} onClick={onClick} className="flex w-full items-center gap-2.5 whitespace-nowrap px-3.5 py-2.5 text-left text-meta text-accent-ink transition-colors enabled:hover:bg-hover disabled:opacity-50">
      <Icon name={icon} size={14} />
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {busy ? <Spinner /> : chevron ? <Icon name="chevronRight" size={12} stroke={2} className="text-ink-3" /> : null}
    </button>
  );
}

function LocalDateTime({ label, value, now, onChange }: { label: string; value?: string; now: Date; onChange: (iso: string | undefined) => void }) {
  return (
    <Field label={label}>
      <input
        type="datetime-local"
        className={cx(inputClass, "tabular-nums")}
        value={toLocalInput(parseTime(value))}
        min={toLocalInput(now)}
        onChange={(e) => onChange(fromLocalInput(e.target.value)?.toISOString())}
      />
    </Field>
  );
}

function UntilWhen({ draft, now, onChange }: { draft: Task; now: Date; onChange: (until: string | undefined) => void }) {
  const value = toLocalInput(parseTime(draft.until));
  return (
    <div className="flex items-end gap-2">
      <div className="min-w-0 flex-1">
        <LocalDateTime label={t("assistant-taskeditor.until_label")} value={draft.until} now={now} onChange={onChange} />
      </div>
      {value && (
        <Button tone="quiet" className="whitespace-nowrap" onClick={() => onChange(undefined)}>
          {t("assistant-taskeditor.until_clear")}
        </Button>
      )}
    </div>
  );
}

function OnceWhen({ draft, now, onChange }: { draft: Task; now: Date; onChange: (at: string | undefined) => void }) {
  return <LocalDateTime label={t("assistant-taskeditor.time")} value={draft.at} now={now} onChange={onChange} />;
}

function DailyWhen({ draft, onChange }: { draft: Task; onChange: (p: Partial<Task>) => void }) {
  const days = normalizeDays(draft.weekdays);
  const selected = new Set(days.length ? days : [1, 2, 3, 4, 5, 6, 7]);
  const toggle = (d: number) => {
    const s = new Set(selected);
    if (s.has(d)) {
      if (s.size === 1) return; // no days would read as every day
      s.delete(d);
    } else s.add(d);
    onChange({ weekdays: normalizeDays([...s]) });
  };
  const shortcut = (label: string, value: number[]) => {
    const on = repeatsLabel(days) === repeatsLabel(value);
    return (
      <button
        key={label}
        type="button"
        aria-pressed={on}
        onClick={() => onChange({ weekdays: value })}
        className={cx(CHIP, on ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-3 hover:text-ink-2")}
      >
        {label}
      </button>
    );
  };
  return (
    <div className="flex flex-col gap-3">
      <Field label={t("assistant-taskeditor.time")}>
        <input
          type="time"
          className={cx(inputClass.replace("w-full", "w-36"), "tabular-nums")}
          value={draft.time ?? ""}
          onChange={(e) => onChange({ time: e.target.value.slice(0, 5) })}
        />
      </Field>
      <div>
        <span className="mb-1.5 block text-label font-medium text-ink-2">{t("assistant-taskeditor.which_days")}</span>
        <div className="flex flex-wrap items-center gap-1.5">
          {DAY_NAMES.map((n, i) => {
            const on = selected.has(i + 1);
            return (
              <button
                key={n}
                type="button"
                aria-pressed={on}
                aria-label={t("assistant-taskeditor.weekday", { day: n })}
                onClick={() => toggle(i + 1)}
                className={cx(
                  "flex size-8 items-center justify-center rounded-full text-[12.5px] font-medium transition-[background-color,color,transform] duration-150 active:scale-[0.94]",
                  on ? "bg-accent text-white" : "bg-field text-ink-2 hover:bg-hover",
                )}
              >
                {n}
              </button>
            );
          })}
          <span className="mx-1 hidden h-4 w-px bg-line sm:block" />
          {shortcut(t("assistant-taskeditor.every_day"), [])}
          {shortcut(t("assistant-taskeditor.weekdays"), WORKDAYS)}
          {shortcut(t("assistant-taskeditor.weekend"), WEEKEND)}
        </div>
      </div>
    </div>
  );
}

function IntervalWhen({ minutes, onChange }: { minutes: number; onChange: (m: number) => void }) {
  const [text, setText] = useState(String(minutes || ""));
  useEffect(() => setText(String(minutes || "")), [minutes]);
  const bad = !everyOk(minutes);
  return (
    <div className="flex flex-col gap-2">
      <Field label={t("assistant-taskeditor.interval_label")} note={bad ? t("assistant-taskeditor.interval_bad") : undefined} error={bad}>
        <input
          type="number"
          inputMode="numeric"
          min={MIN_EVERY}
          max={MAX_EVERY}
          step={1}
          className={cx(inputClass.replace("w-full", "w-36"), "tabular-nums", bad && "shadow-[inset_0_0_0_1px_var(--red)]")}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            const n = Number(e.target.value);
            onChange(e.target.value.trim() === "" || !Number.isFinite(n) ? 0 : n);
          }}
        />
      </Field>
      <div className="flex flex-wrap gap-1.5">
        {INTERVALS.map((m) => (
          <button
            key={m}
            type="button"
            aria-pressed={m === minutes}
            onClick={() => onChange(m)}
            className={cx(CHIP, m === minutes ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-3 hover:text-ink-2")}
          >
            {m < 60 ? t("assistant-taskeditor.minutes", { count: m }) : m % 1440 === 0 ? t("assistant-taskeditor.days", { count: m / 1440 }) : t("assistant-taskeditor.hours", { count: m / 60 })}
          </button>
        ))}
      </div>
    </div>
  );
}
