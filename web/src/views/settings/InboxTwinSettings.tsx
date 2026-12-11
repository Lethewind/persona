import { useEffect, useId, useState } from "react";
import { t } from "../../i18n";
import { cx, Loading, Pill, Switch } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import {
  AUTO_START_DELAY_PRESETS,
  CONCURRENCY_OPTIONS,
  GROUP_DEBOUNCE_PRESETS,
  inboxTwinReadOnly,
  MAX_AUTO_START_DELAY_MINUTES,
  MAX_CONCURRENCY,
  MAX_GROUP_DEBOUNCE_SECONDS,
  MIN_CONCURRENCY,
  OFF_HOURS_DELAY_PRESETS,
  type TwinPatch,
  useInboxTwin,
} from "./inbox-twin";
import { Group, Row, RowFailed, settingsFieldClass } from "./SettingsParts";

const PRESET_SET = new Set<number>(AUTO_START_DELAY_PRESETS);
const OFF_HOURS_PRESET_SET = new Set<number>(OFF_HOURS_DELAY_PRESETS);
const DEBOUNCE_PRESET_SET = new Set<number>(GROUP_DEBOUNCE_PRESETS);

export function InboxTwinSettings({ manager, bare = false, onEnabledChange }: {
  manager: string;
  bare?: boolean;
  onEnabledChange?: (enabled: boolean | undefined) => void;
}) {
  const { state, retry, save, readOnly } = useInboxTwin(manager);
  const [pending, setPending] = useState<TwinPatch | null>(null);
  const [saveFailed, setSaveFailed] = useState(false);
  const [customOpen, setCustomOpen] = useState(false);
  const [customDraft, setCustomDraft] = useState("");
  const [delayInvalid, setDelayInvalid] = useState(false);
  const [offCustomOpen, setOffCustomOpen] = useState(false);
  const [offCustomDraft, setOffCustomDraft] = useState("");
  const [offDelayInvalid, setOffDelayInvalid] = useState(false);
  const [debounceCustomOpen, setDebounceCustomOpen] = useState(false);
  const [debounceCustomDraft, setDebounceCustomDraft] = useState("");
  const [debounceInvalid, setDebounceInvalid] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const description = useId();
  const autoStartDescription = useId();
  const delayDescription = useId();
  const offHoursOnlyDescription = useId();
  const offHoursDelayDescription = useId();
  const concurrencyDescription = useId();
  const debounceDescription = useId();
  const advancedPanelId = useId();
  const ready = state?.kind === "ready" ? state : undefined;
  const enabled = ready && (pending?.enabled ?? ready.enabled);
  const autoStartAgent = ready && (pending?.auto_start_agent ?? ready.autoStartAgent);
  const autoStartDelay = ready ? (pending?.auto_start_delay_minutes ?? ready.autoStartDelayMinutes) : undefined;
  const offHoursOnly = ready && (pending?.auto_start_off_hours_only ?? ready.autoStartOffHoursOnly);
  const offHoursDelay = ready
    ? (pending && "auto_start_off_hours_delay_minutes" in pending ? pending.auto_start_off_hours_delay_minutes ?? null : ready.autoStartOffHoursDelayMinutes)
    : null;
  const concurrency = ready ? (pending?.concurrency ?? ready.concurrency) : undefined;
  const groupDebounce = ready ? (pending?.group_debounce_seconds ?? ready.groupDebounceSeconds) : undefined;
  const busy = pending !== null;

  useEffect(() => {
    onEnabledChange?.(enabled);
  }, [enabled, onEnabledChange]);

  useEffect(() => {
    if (ready?.supportsAutoStart) {
      const nonPreset = !PRESET_SET.has(ready.autoStartDelayMinutes);
      setCustomOpen(nonPreset);
      setCustomDraft(String(ready.autoStartDelayMinutes));
      setDelayInvalid(false);
    }
  }, [ready?.supportsAutoStart, ready?.autoStartDelayMinutes]);

  useEffect(() => {
    if (ready?.supportsOffHours) {
      const val = ready.autoStartOffHoursDelayMinutes;
      const nonPreset = val !== null && !OFF_HOURS_PRESET_SET.has(val);
      setOffCustomOpen(nonPreset);
      setOffCustomDraft(val === null ? "" : String(val));
      setOffDelayInvalid(false);
    }
  }, [ready?.supportsOffHours, ready?.autoStartOffHoursDelayMinutes]);

  useEffect(() => {
    if (ready?.supportsGroupDebounce) {
      const nonPreset = !DEBOUNCE_PRESET_SET.has(ready.groupDebounceSeconds);
      setDebounceCustomOpen(nonPreset);
      setDebounceCustomDraft(String(ready.groupDebounceSeconds));
      setDebounceInvalid(false);
    }
  }, [ready?.supportsGroupDebounce, ready?.groupDebounceSeconds]);

  const applyPatch = async (patch: TwinPatch) => {
    if (!ready?.writable || busy) return;
    setPending(patch);
    setSaveFailed(false);
    try {
      await save(patch);
    } catch (error) {
      if (inboxTwinReadOnly(error)) readOnly(ready);
      else setSaveFailed(true);
    } finally {
      setPending(null);
    }
  };

  const selectDelay = (value: string) => {
    if (value === "custom") {
      setCustomOpen(true);
      setCustomDraft(String(autoStartDelay ?? 5));
      setDelayInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_AUTO_START_DELAY_MINUTES) return;
    setCustomOpen(false);
    setDelayInvalid(false);
    void applyPatch({ auto_start_delay_minutes: parsed });
  };

  const commitCustomDelay = () => {
    const trimmed = customDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setDelayInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_AUTO_START_DELAY_MINUTES) {
      setDelayInvalid(true);
      return;
    }
    setDelayInvalid(false);
    if (ready && parsed === ready.autoStartDelayMinutes) {
      if (PRESET_SET.has(parsed)) setCustomOpen(false);
      return;
    }
    void applyPatch({ auto_start_delay_minutes: parsed });
  };

  const selectOffHoursDelay = (value: string) => {
    if (value === "same") {
      setOffCustomOpen(false);
      setOffDelayInvalid(false);
      void applyPatch({ auto_start_off_hours_delay_minutes: null });
      return;
    }
    if (value === "custom") {
      setOffCustomOpen(true);
      setOffCustomDraft(String(offHoursDelay ?? 1));
      setOffDelayInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_AUTO_START_DELAY_MINUTES) return;
    setOffCustomOpen(false);
    setOffDelayInvalid(false);
    void applyPatch({ auto_start_off_hours_delay_minutes: parsed });
  };

  const commitCustomOffHoursDelay = () => {
    const trimmed = offCustomDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setOffDelayInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_AUTO_START_DELAY_MINUTES) {
      setOffDelayInvalid(true);
      return;
    }
    setOffDelayInvalid(false);
    if (ready && parsed === ready.autoStartOffHoursDelayMinutes) {
      if (OFF_HOURS_PRESET_SET.has(parsed)) setOffCustomOpen(false);
      return;
    }
    void applyPatch({ auto_start_off_hours_delay_minutes: parsed });
  };

  const selectConcurrency = (value: string) => {
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < MIN_CONCURRENCY || parsed > MAX_CONCURRENCY) return;
    void applyPatch({ concurrency: parsed });
  };

  const selectDebounce = (value: string) => {
    if (value === "custom") {
      setDebounceCustomOpen(true);
      setDebounceCustomDraft(String(groupDebounce ?? 30));
      setDebounceInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_GROUP_DEBOUNCE_SECONDS) return;
    setDebounceCustomOpen(false);
    setDebounceInvalid(false);
    void applyPatch({ group_debounce_seconds: parsed });
  };

  const commitCustomDebounce = () => {
    const trimmed = debounceCustomDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setDebounceInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_GROUP_DEBOUNCE_SECONDS) {
      setDebounceInvalid(true);
      return;
    }
    setDebounceInvalid(false);
    if (ready && parsed === ready.groupDebounceSeconds) {
      if (DEBOUNCE_PRESET_SET.has(parsed)) setDebounceCustomOpen(false);
      return;
    }
    void applyPatch({ group_debounce_seconds: parsed });
  };

  const readOnlyHint = ready && !ready.writable ? t("settings-inbox-twin.read_only") : undefined;
  const bareHint = readOnlyHint
    ? `${readOnlyHint} ${t("settings-inbox-twin.description")}`
    : t("settings-inbox-twin.description");
  const autoStartHint = enabled
    ? t("settings-inbox-twin.auto_start_agent_hint")
    : t("settings-inbox-twin.auto_start_agent_requires_twin");
  const selectValue = customOpen || (autoStartDelay !== undefined && !PRESET_SET.has(autoStartDelay))
    ? "custom"
    : String(autoStartDelay ?? 5);
  const offSelectValue = offCustomOpen || (offHoursDelay !== null && !OFF_HOURS_PRESET_SET.has(offHoursDelay))
    ? "custom"
    : offHoursDelay === null
      ? "same"
      : String(offHoursDelay);
  const debounceSelectValue = debounceCustomOpen || (groupDebounce !== undefined && !DEBOUNCE_PRESET_SET.has(groupDebounce))
    ? "custom"
    : String(groupDebounce ?? 0);
  const hasOffHoursDelayControl = Boolean(ready?.supportsOffHours && enabled && autoStartAgent);
  const hasConcurrencyControl = Boolean(ready?.supportsConcurrency && enabled);
  const hasGroupDebounceControl = Boolean(ready?.supportsGroupDebounce && enabled);
  const hasAdvancedControls = hasOffHoursDelayControl || hasConcurrencyControl || hasGroupDebounceControl;
  const customSummaryParts: string[] = [];
  if (hasOffHoursDelayControl && offHoursDelay !== null) {
    customSummaryParts.push(
      offHoursDelay === 0
        ? t("settings-inbox-twin.advanced_summary_off_hours_immediate")
        : t("settings-inbox-twin.advanced_summary_off_hours_minutes", { minutes: offHoursDelay }),
    );
  }
  if (hasConcurrencyControl && concurrency !== undefined && concurrency > 1) {
    customSummaryParts.push(t("settings-inbox-twin.concurrency_value", { count: concurrency }));
  }
  if (hasGroupDebounceControl && groupDebounce !== undefined && groupDebounce > 0) {
    customSummaryParts.push(t("settings-inbox-twin.advanced_summary_group_wait", { seconds: groupDebounce }));
  }
  const hasCustomAdvanced = customSummaryParts.length > 0;
  const advancedSummary = hasCustomAdvanced
    ? customSummaryParts.join(" · ")
    : t("settings-inbox-twin.advanced_default");

  const rows = (
    <>
      <Row
        anchor="inbox-twin"
        label={t("settings-inbox-twin.title")}
        wrapHint
        hint={bare ? <span id={description} title={bareHint}>{bareHint}</span> : readOnlyHint}
      >
        {!state && <Loading />}
        {enabled !== undefined && <Switch label={t("settings-inbox-twin.title")} describedBy={description} on={enabled} onChange={(next) => void applyPatch({ enabled: next })}
          disabled={busy || !ready?.writable} />}
        {state?.kind === "legacy" && <span className="text-ink-2">{t("settings-inbox-twin.legacy")}</span>}
      </Row>
      {ready?.supportsAutoStart && (
        <Row
          anchor="inbox-twin-auto-start"
          label={t("settings-inbox-twin.auto_start_agent_title")}
          wrapHint
          hint={<span id={autoStartDescription}>{autoStartHint}</span>}
        >
          <Switch
            label={t("settings-inbox-twin.auto_start_agent_title")}
            describedBy={autoStartDescription}
            on={Boolean(autoStartAgent)}
            onChange={(next) => void applyPatch({ auto_start_agent: next })}
            disabled={busy || !ready.writable || !enabled}
          />
        </Row>
      )}
      {ready?.supportsAutoStart && enabled && autoStartAgent && (
        <Row
          anchor="inbox-twin-auto-start-delay"
          label={t("settings-inbox-twin.auto_start_delay_title")}
          wrapHint
          hint={<span id={delayDescription}>{t("settings-inbox-twin.auto_start_delay_hint")}</span>}
        >
          <div className="flex flex-wrap items-center justify-end gap-2">
            <select
              aria-label={t("settings-inbox-twin.auto_start_delay_title")}
              aria-describedby={delayDescription}
              className={settingsFieldClass}
              value={selectValue}
              disabled={busy || !ready.writable}
              onChange={(e) => selectDelay(e.target.value)}
              data-auto-start-delay-select=""
            >
              {AUTO_START_DELAY_PRESETS.map((minutes) => (
                <option key={minutes} value={String(minutes)}>
                  {minutes === 0
                    ? t("settings-inbox-twin.auto_start_delay_immediate")
                    : t("settings-inbox-twin.auto_start_delay_minutes", { minutes })}
                </option>
              ))}
              <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
            </select>
            {selectValue === "custom" && (
              <div className="flex items-center gap-1.5">
                <input
                  type="number"
                  inputMode="numeric"
                  min={0}
                  max={MAX_AUTO_START_DELAY_MINUTES}
                  step={1}
                  value={customDraft}
                  disabled={busy || !ready.writable}
                  aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                  aria-describedby={delayDescription}
                  aria-invalid={delayInvalid || undefined}
                  className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                  data-auto-start-delay-input=""
                  onChange={(e) => {
                    setCustomDraft(e.target.value);
                    if (delayInvalid) setDelayInvalid(false);
                  }}
                  onBlur={commitCustomDelay}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      commitCustomDelay();
                    }
                  }}
                />
                <span className="text-label text-ink-3">{t("settings-inbox-twin.auto_start_delay_unit")}</span>
              </div>
            )}
          </div>
        </Row>
      )}
      {delayInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.auto_start_delay_range_error")}</p>}
      {ready?.supportsOffHours && enabled && autoStartAgent && (
        <Row
          anchor="inbox-twin-off-hours-only"
          label={t("settings-inbox-twin.off_hours_only_title")}
          wrapHint
          hint={<span id={offHoursOnlyDescription}>{t("settings-inbox-twin.off_hours_only_hint")}</span>}
        >
          <Switch
            label={t("settings-inbox-twin.off_hours_only_title")}
            describedBy={offHoursOnlyDescription}
            on={Boolean(offHoursOnly)}
            onChange={(next) => void applyPatch({ auto_start_off_hours_only: next })}
            disabled={busy || !ready.writable}
          />
        </Row>
      )}
      {hasAdvancedControls && (
        <div data-inbox-twin-advanced="">
          <DisclosureHeader
            open={advancedOpen}
            onToggle={() => setAdvancedOpen((open) => !open)}
            controls={advancedPanelId}
            chevron="end"
            chevronSize={12}
            chevronClassName="text-ink-3"
            className="flex w-full min-w-0 items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
          >
            <span className="min-w-0 flex-1">
              <span className="block truncate text-meta text-ink">{t("settings-inbox-twin.advanced_title")}</span>
              <span data-inbox-twin-advanced-summary="" className="mt-0.5 block truncate text-submeta text-ink-3">
                {advancedSummary}
              </span>
            </span>
            {hasCustomAdvanced && <Pill>{t("settings-inbox-twin.advanced_customized")}</Pill>}
          </DisclosureHeader>
          <DisclosureBody id={advancedPanelId} open={advancedOpen} lazy className="divide-y divide-line border-t border-line bg-inset">
            {hasOffHoursDelayControl && (
              <Row
                anchor="inbox-twin-off-hours-delay"
                label={t("settings-inbox-twin.off_hours_delay_title")}
                wrapHint
                hint={<span id={offHoursDelayDescription}>{t("settings-inbox-twin.off_hours_delay_hint")}</span>}
              >
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <select
                    aria-label={t("settings-inbox-twin.off_hours_delay_title")}
                    aria-describedby={offHoursDelayDescription}
                    className={settingsFieldClass}
                    value={offSelectValue}
                    disabled={busy || !ready?.writable}
                    onChange={(e) => selectOffHoursDelay(e.target.value)}
                    data-off-hours-delay-select=""
                  >
                    <option value="same">{t("settings-inbox-twin.off_hours_delay_same")}</option>
                    {OFF_HOURS_DELAY_PRESETS.map((minutes) => (
                      <option key={minutes} value={String(minutes)}>
                        {minutes === 0
                          ? t("settings-inbox-twin.auto_start_delay_immediate")
                          : t("settings-inbox-twin.auto_start_delay_minutes", { minutes })}
                      </option>
                    ))}
                    <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
                  </select>
                  {offSelectValue === "custom" && (
                    <div className="flex items-center gap-1.5">
                      <input
                        type="number"
                        inputMode="numeric"
                        min={0}
                        max={MAX_AUTO_START_DELAY_MINUTES}
                        step={1}
                        value={offCustomDraft}
                        disabled={busy || !ready?.writable}
                        aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                        aria-describedby={offHoursDelayDescription}
                        aria-invalid={offDelayInvalid || undefined}
                        className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                        data-off-hours-delay-input=""
                        onChange={(e) => {
                          setOffCustomDraft(e.target.value);
                          if (offDelayInvalid) setOffDelayInvalid(false);
                        }}
                        onBlur={commitCustomOffHoursDelay}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            commitCustomOffHoursDelay();
                          }
                        }}
                      />
                      <span className="text-label text-ink-3">{t("settings-inbox-twin.auto_start_delay_unit")}</span>
                    </div>
                  )}
                </div>
              </Row>
            )}
            {offDelayInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.auto_start_delay_range_error")}</p>}
            {hasConcurrencyControl && (
              <Row
                anchor="inbox-twin-concurrency"
                label={t("settings-inbox-twin.concurrency_title")}
                wrapHint
                hint={<span id={concurrencyDescription}>{t("settings-inbox-twin.concurrency_hint")}</span>}
              >
                <select
                  aria-label={t("settings-inbox-twin.concurrency_title")}
                  aria-describedby={concurrencyDescription}
                  className={settingsFieldClass}
                  value={String(concurrency ?? 1)}
                  disabled={busy || !ready?.writable}
                  onChange={(e) => selectConcurrency(e.target.value)}
                  data-concurrency-select=""
                >
                  {CONCURRENCY_OPTIONS.map((count) => (
                    <option key={count} value={String(count)}>
                      {t("settings-inbox-twin.concurrency_value", { count })}
                    </option>
                  ))}
                </select>
              </Row>
            )}
            {hasGroupDebounceControl && (
              <Row
                anchor="inbox-twin-group-debounce"
                label={t("settings-inbox-twin.group_debounce_title")}
                wrapHint
                hint={<span id={debounceDescription}>{t("settings-inbox-twin.group_debounce_hint")}</span>}
              >
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <select
                    aria-label={t("settings-inbox-twin.group_debounce_title")}
                    aria-describedby={debounceDescription}
                    className={settingsFieldClass}
                    value={debounceSelectValue}
                    disabled={busy || !ready?.writable}
                    onChange={(e) => selectDebounce(e.target.value)}
                    data-group-debounce-select=""
                  >
                    {GROUP_DEBOUNCE_PRESETS.map((seconds) => (
                      <option key={seconds} value={String(seconds)}>
                        {seconds === 0
                          ? t("settings-inbox-twin.group_debounce_off")
                          : seconds === 30
                            ? t("settings-inbox-twin.group_debounce_recommended", { seconds })
                            : t("settings-inbox-twin.group_debounce_seconds", { seconds })}
                      </option>
                    ))}
                    <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
                  </select>
                  {debounceSelectValue === "custom" && (
                    <div className="flex items-center gap-1.5">
                      <input
                        type="number"
                        inputMode="numeric"
                        min={0}
                        max={MAX_GROUP_DEBOUNCE_SECONDS}
                        step={1}
                        value={debounceCustomDraft}
                        disabled={busy || !ready?.writable}
                        aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                        aria-describedby={debounceDescription}
                        aria-invalid={debounceInvalid || undefined}
                        className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                        data-group-debounce-input=""
                        onChange={(e) => {
                          setDebounceCustomDraft(e.target.value);
                          if (debounceInvalid) setDebounceInvalid(false);
                        }}
                        onBlur={commitCustomDebounce}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            commitCustomDebounce();
                          }
                        }}
                      />
                      <span className="text-label text-ink-3">{t("settings-inbox-twin.group_debounce_unit")}</span>
                    </div>
                  )}
                </div>
              </Row>
            )}
            {debounceInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.group_debounce_range_error")}</p>}
          </DisclosureBody>
        </div>
      )}
      {state?.kind === "unavailable" && <RowFailed text={t("settings-inbox-twin.load_failed")} retry={t("settings-assistantsettings.retry")} onRetry={retry} />}
      {saveFailed && <p role="alert" className="px-4 py-3 text-label text-red">{t("settings-inbox-twin.save_failed")}</p>}
    </>
  );

  return bare ? rows : <Group footer={<span id={description}>{t("settings-inbox-twin.description")}</span>}>{rows}</Group>;
}
