import { useEffect, useId, useState } from "react";
import { t } from "../../i18n";
import { cx, Loading, Switch } from "../../ui/atoms";
import {
  AUTO_START_DELAY_PRESETS,
  inboxTwinReadOnly,
  MAX_AUTO_START_DELAY_MINUTES,
  type TwinPatch,
  useInboxTwin,
} from "./inbox-twin";
import { Group, Row, RowFailed, settingsFieldClass } from "./SettingsParts";

const PRESET_SET = new Set<number>(AUTO_START_DELAY_PRESETS);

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
  const description = useId();
  const autoStartDescription = useId();
  const delayDescription = useId();
  const ready = state?.kind === "ready" ? state : undefined;
  const enabled = ready && (pending?.enabled ?? ready.enabled);
  const autoStartAgent = ready && (pending?.auto_start_agent ?? ready.autoStartAgent);
  const autoStartDelay = ready ? (pending?.auto_start_delay_minutes ?? ready.autoStartDelayMinutes) : undefined;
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
      {state?.kind === "unavailable" && <RowFailed text={t("settings-inbox-twin.load_failed")} retry={t("settings-assistantsettings.retry")} onRetry={retry} />}
      {saveFailed && <p role="alert" className="px-4 py-3 text-label text-red">{t("settings-inbox-twin.save_failed")}</p>}
    </>
  );

  return bare ? rows : <Group footer={<span id={description}>{t("settings-inbox-twin.description")}</span>}>{rows}</Group>;
}
