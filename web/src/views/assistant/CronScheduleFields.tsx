// A Cron schedule without Cron syntax. The four structured choices compile to the hub's five fields; every other valid
// expression is a custom rule and stays in the open raw editor until its owner deliberately changes it.
import { useEffect, useId, useRef, useState } from "react";
import { api, enc, errorText } from "../../lib/api";
import { CRON_EXAMPLES, type CronPreview } from "../../lib/routines";
import { formatDate, t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { Field, inputClass } from "./parts";
import { compileCronSchedule, cronScheduleSummary, parseCronSchedule, type CronSchedule, type CronScheduleKind } from "./cron-schedule";

const CHIP = "h-6 whitespace-nowrap rounded-full px-2.5 text-xs font-medium transition-colors";
const kinds: CronScheduleKind[] = ["daily", "weekdays", "weekly", "monthly"];

/** The next runs of a preview on the user's clock (its time zone; the browser's when the hub has none). */
function cronMoment(iso: string, zone: string): string {
  const tz = zone && zone !== "Local" ? zone : undefined;
  const opts: Intl.DateTimeFormatOptions = { weekday: "short", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
  try {
    return formatDate(iso, tz ? { ...opts, timeZone: tz } : opts);
  } catch {
    return formatDate(iso, opts); // a zone this browser does not know
  }
}

export function CronScheduleFields({ cron, readOptions, onChange, onProblem }: { cron: string; readOptions?: NonNullable<Parameters<typeof api>[1]>; onChange: (cron: string) => void; onProblem: (problem: string) => void }) {
  const rule = parseCronSchedule(cron);
  const custom = !rule;
  const [advanced, setAdvanced] = useState(custom);
  const [validation, setValidation] = useState<{ cron: string; preview: CronPreview | null; error: string }>({ cron: "", preview: null, error: "" });
  const [timeDraft, setTimeDraft] = useState<{ cron: string; value: string } | null>(null);
  const cronNoteId = useId();
  const checking = cron.trim() !== validation.cron;
  const error = checking ? "" : validation.error;
  const preview = checking ? null : validation.preview;
  const timeError = timeDraft?.cron === cron && !timeDraft.value ? t("assistant-taskeditor.cron_time_required") : "";
  const currentTimeError = useRef("");
  currentTimeError.current = timeError;

  useEffect(() => {
    if (custom) setAdvanced(true);
  }, [custom]);
  useEffect(() => {
    const expr = cron.trim();
    if (!expr) {
      setValidation({ cron: "", preview: null, error: "" });
      onProblem(currentTimeError.current);
      return;
    }
    let live = true;
    if (!expr.startsWith("@") && expr.split(/\s+/).length !== 5) {
      const problem = t("assistant-taskeditor.cron_field_count");
      setValidation({ cron: expr, preview: null, error: problem });
      onProblem(currentTimeError.current || problem);
      return;
    }
    onProblem(currentTimeError.current || t("assistant-taskeditor.cron_checking"));
    const timer = setTimeout(() => {
      api<CronPreview>(`/assistant/tasks/cron?cron=${enc(expr)}`, readOptions)
        .then((p) => {
          if (!live) return;
          setValidation({ cron: expr, preview: p, error: "" });
          onProblem(currentTimeError.current);
        })
        .catch((e) => {
          if (!live) return;
          const problem = errorText(e);
          setValidation({ cron: expr, preview: null, error: problem });
          onProblem(currentTimeError.current || problem);
        });
    }, 300);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [cron, onProblem, readOptions]);

  // Mark an edit pending in the same React update as the value itself; a fast Save must not use the previous validation.
  const change = (next: string) => {
    if (next === cron) return;
    setTimeDraft(null);
    onProblem(next.trim() ? t("assistant-taskeditor.cron_checking") : "");
    onChange(next);
  };
  const compile = (next: CronSchedule) => change(compileCronSchedule(next));
  const chooseKind = (kind: CronScheduleKind | "custom") => {
    if (kind === "custom") return;
    const time = (rule?.time ?? timeDraft?.value) || "09:00";
    if (kind === "weekly") compile({ kind, time, weekdays: [1] });
    else if (kind === "monthly") compile({ kind, time, day: 1 });
    else compile({ kind, time });
    setAdvanced(false);
  };
  const setTime = (time: string) => {
    if (!rule) return;
    if (!time) {
      // Native time inputs use an empty value while editing. Keep the field mounted and the last valid Cron intact.
      setTimeDraft({ cron, value: "" });
      onProblem(t("assistant-taskeditor.cron_time_required"));
    } else compile({ ...rule, time } as CronSchedule);
  };
  const toggleDay = (day: number) => {
    if (rule?.kind !== "weekly") return;
    const selected = new Set(rule.weekdays);
    if (selected.has(day)) {
      if (selected.size === 1) return; // an empty day list would read as every day in Cron
      selected.delete(day);
    } else selected.add(day);
    compile({ ...rule, weekdays: [...selected] });
  };
  const runs = preview?.next_runs ?? [];
  const dayNames = t("lib-routines.day_names").split(",");

  return (
    <div className="flex flex-col gap-3" data-cron-schedule>
      <div className="grid grid-cols-2 gap-3">
        <Field label={t("assistant-taskeditor.cron_frequency")}>
          <select className={inputClass} value={rule?.kind ?? "custom"} onChange={(e) => chooseKind(e.target.value as CronScheduleKind | "custom")}>
            {kinds.map((kind) => <option key={kind} value={kind}>{t(`assistant-taskeditor.cron_frequency_${kind}`)}</option>)}
            {custom && <option value="custom">{t("assistant-taskeditor.cron_frequency_custom")}</option>}
          </select>
        </Field>
        {rule && (
          <Field label={t("assistant-taskeditor.time")} note={timeError || undefined} error={!!timeError}>
            <input type="time" className={cx(inputClass, "tabular-nums")} value={timeDraft?.cron === cron ? timeDraft.value : rule.time} onChange={(e) => setTime(e.target.value)} />
          </Field>
        )}
      </div>

      {rule?.kind === "weekly" && (
        <div role="group" aria-label={t("assistant-taskeditor.which_days")} className="flex flex-wrap items-center gap-1.5">
          {dayNames.map((name, i) => {
            const day = i + 1;
            const on = rule.weekdays.includes(day);
            return (
              <button
                key={name}
                type="button"
                aria-pressed={on}
                aria-label={t("assistant-taskeditor.weekday", { day: name })}
                onClick={() => toggleDay(day)}
                className={cx(
                  "flex size-8 items-center justify-center rounded-full text-xs font-medium transition-colors pointer-coarse:min-h-11 pointer-coarse:min-w-11",
                  on ? "bg-accent text-white" : "bg-field text-ink-2 hover:bg-hover",
                )}
              >
                {name}
              </button>
            );
          })}
        </div>
      )}
      {rule?.kind === "monthly" && (
        <Field label={t("assistant-taskeditor.cron_month_day")} note={t("assistant-taskeditor.cron_monthly_hint")}>
          <select className={cx(inputClass, "tabular-nums")} value={rule.day} onChange={(e) => compile({ ...rule, day: Number(e.target.value) })}>
            {Array.from({ length: 31 }, (_, i) => i + 1).map((day) => <option key={day} value={day}>{day}</option>)}
          </select>
        </Field>
      )}

      {rule ? (
        <p role="status" aria-live="polite" data-cron-summary className="px-1 text-xs leading-relaxed text-ink-2">{cronScheduleSummary(rule)}</p>
      ) : (
        <p data-cron-custom className="rounded-control bg-field px-3 py-2 text-xs leading-relaxed text-ink-2">{t("assistant-taskeditor.cron_custom_hint")}</p>
      )}

      <div data-cron-advanced className="rounded-control bg-field px-3 py-1">
        <DisclosureHeader open={advanced} onToggle={() => setAdvanced(!advanced)} className="flex min-h-9 w-full min-w-0 items-center gap-2 text-xs font-medium text-ink-2 pointer-coarse:min-h-11">
          <span>{t("assistant-taskeditor.cron_advanced")}</span>
          <code className="min-w-0 flex-1 truncate text-right font-mono text-xs font-normal text-ink-3">{cron}</code>
        </DisclosureHeader>
        <DisclosureBody open={advanced} className="flex flex-col gap-2 pb-2">
          <label className="block">
            <span className="mb-1 block text-xs font-medium text-ink-2">{t("assistant-taskeditor.cron_label")}</span>
            <input
              className={cx(inputClass, "bg-surface font-mono tabular-nums", error && "shadow-[inset_0_0_0_1px_var(--red)]")}
              value={cron}
              placeholder={CRON_EXAMPLES[1].cron}
              spellCheck={false}
              autoCapitalize="off"
              autoCorrect="off"
              aria-invalid={error ? true : undefined}
              aria-describedby={error || checking ? cronNoteId : undefined}
              onChange={(e) => change(e.target.value)}
            />
            {error ? (
              <span key="error" id={cronNoteId} role="alert" className="mt-1 block text-xs leading-relaxed text-red">{error}</span>
            ) : checking ? (
              <span key="checking" id={cronNoteId} role="status" className="mt-1 block text-xs leading-relaxed text-ink-3">{t("assistant-taskeditor.cron_checking")}</span>
            ) : null}
          </label>
          <div role="group" aria-label={t("assistant-taskeditor.cron_examples")} className="flex flex-wrap gap-1.5">
            {CRON_EXAMPLES.map((example) => (
              <button
                key={example.cron}
                type="button"
                aria-pressed={example.cron === cron.trim()}
                title={example.cron}
                onClick={() => change(example.cron)}
                className={cx(CHIP, example.cron === cron.trim() ? "bg-accent-tint text-accent-ink" : "bg-surface text-ink-3 hover:text-ink-2")}
              >
                {example.label}
              </button>
            ))}
          </div>
          {preview && !error && (
            <div aria-live="polite" className="flex flex-col gap-1 px-1 text-xs leading-relaxed">
              {preview.text && <p className="text-xs text-ink-2">{preview.text}</p>}
              {runs.length > 0 && (
                <>
                  <p className="text-ink-3">{t("assistant-taskeditor.cron_next", { zone: preview.timezone })}</p>
                  <ul className="flex flex-col gap-0.5 tabular-nums text-ink-2">
                    {runs.map((run) => <li key={run}>{cronMoment(run, preview.timezone)}</li>)}
                  </ul>
                </>
              )}
            </div>
          )}
        </DisclosureBody>
      </div>
    </div>
  );
}
