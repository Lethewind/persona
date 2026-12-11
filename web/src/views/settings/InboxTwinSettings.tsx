import { useEffect, useId, useState } from "react";
import { t } from "../../i18n";
import { cx, Loading, Pill, Switch } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import {
  ACTIVE_CHAT_COOLDOWN_PRESETS,
  AUTO_START_DELAY_PRESETS,
  AUTO_START_DELAY_SECONDS_PRESETS,
  CONCURRENCY_OPTIONS,
  DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS,
  DEFAULT_AUTO_START_DELAY_MINUTES,
  DEFAULT_AUTO_START_DELAY_SECONDS,
  DEFAULT_SESSION_REUSE_MINUTES,
  DM_DEBOUNCE_PRESETS,
  GROUP_DEBOUNCE_PRESETS,
  inboxTwinReadOnly,
  MAX_ACTIVE_CHAT_COOLDOWN_SECONDS,
  MAX_AUTO_START_DELAY_MINUTES,
  MAX_AUTO_START_DELAY_SECONDS,
  MAX_CONCURRENCY,
  MAX_DM_DEBOUNCE_SECONDS,
  MAX_GROUP_DEBOUNCE_SECONDS,
  MAX_SESSION_REUSE_MINUTES,
  MIN_CONCURRENCY,
  OFF_HOURS_DELAY_PRESETS,
  SESSION_REUSE_PRESETS,
  type TwinPatch,
  useInboxTwin,
} from "./inbox-twin";
import { Group, Row, RowFailed, settingsFieldClass } from "./SettingsParts";

const PRESET_SET = new Set<number>(AUTO_START_DELAY_PRESETS);
const PRESET_SECONDS_SET = new Set<number>(AUTO_START_DELAY_SECONDS_PRESETS);
const OFF_HOURS_PRESET_SET = new Set<number>(OFF_HOURS_DELAY_PRESETS);
const DEBOUNCE_PRESET_SET = new Set<number>(GROUP_DEBOUNCE_PRESETS);
const DM_DEBOUNCE_PRESET_SET = new Set<number>(DM_DEBOUNCE_PRESETS);
const COOLDOWN_PRESET_SET = new Set<number>(ACTIVE_CHAT_COOLDOWN_PRESETS);
const SESSION_REUSE_PRESET_SET = new Set<number>(SESSION_REUSE_PRESETS);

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
  const [dmDebounceCustomOpen, setDMDebounceCustomOpen] = useState(false);
  const [dmDebounceCustomDraft, setDMDebounceCustomDraft] = useState("");
  const [dmDebounceInvalid, setDMDebounceInvalid] = useState(false);
  const [cooldownCustomOpen, setCooldownCustomOpen] = useState(false);
  const [cooldownCustomDraft, setCooldownCustomDraft] = useState("");
  const [cooldownInvalid, setCooldownInvalid] = useState(false);
  const [reuseCustomOpen, setReuseCustomOpen] = useState(false);
  const [reuseCustomDraft, setReuseCustomDraft] = useState("");
  const [reuseInvalid, setReuseInvalid] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const description = useId();
  const autoStartDescription = useId();
  const delayDescription = useId();
  const offHoursOnlyDescription = useId();
  const offHoursDelayDescription = useId();
  const concurrencyDescription = useId();
  const debounceDescription = useId();
  const dmDebounceDescription = useId();
  const cooldownDescription = useId();
  const reuseDescription = useId();
  const advancedPanelId = useId();
  const ready = state?.kind === "ready" ? state : undefined;
  const enabled = ready && (pending?.enabled ?? ready.enabled);
  const autoStartAgent = ready && (pending?.auto_start_agent ?? ready.autoStartAgent);
  const supportsDelaySeconds = Boolean(ready?.supportsAutoStartSeconds);
  const autoStartDelay = ready
    ? supportsDelaySeconds
      ? (pending?.auto_start_delay_seconds ?? ready.autoStartDelaySeconds)
      : (pending?.auto_start_delay_minutes ?? ready.autoStartDelayMinutes)
    : undefined;
  const offHoursOnly = ready && (pending?.auto_start_off_hours_only ?? ready.autoStartOffHoursOnly);
  const offHoursDelay = ready
    ? (pending && "auto_start_off_hours_delay_minutes" in pending ? pending.auto_start_off_hours_delay_minutes ?? null : ready.autoStartOffHoursDelayMinutes)
    : null;
  const concurrency = ready ? (pending?.concurrency ?? ready.concurrency) : undefined;
  const groupDebounce = ready ? (pending?.group_debounce_seconds ?? ready.groupDebounceSeconds) : undefined;
  const dmDebounce = ready ? (pending?.dm_debounce_seconds ?? ready.dmDebounceSeconds) : undefined;
  const activeChatCooldown = ready ? (pending?.active_chat_cooldown_seconds ?? ready.activeChatCooldownSeconds) : undefined;
  const sessionReuseWindow = ready ? (pending?.session_reuse_window_minutes ?? ready.sessionReuseWindowMinutes) : undefined;
  const busy = pending !== null;

  useEffect(() => {
    onEnabledChange?.(enabled);
  }, [enabled, onEnabledChange]);

  useEffect(() => {
    if (ready?.supportsAutoStart) {
      const current = ready.supportsAutoStartSeconds ? ready.autoStartDelaySeconds : ready.autoStartDelayMinutes;
      const presetSet = ready.supportsAutoStartSeconds ? PRESET_SECONDS_SET : PRESET_SET;
      const nonPreset = !presetSet.has(current);
      setCustomOpen(nonPreset);
      setCustomDraft(String(current));
      setDelayInvalid(false);
    }
  }, [ready?.supportsAutoStart, ready?.supportsAutoStartSeconds, ready?.autoStartDelayMinutes, ready?.autoStartDelaySeconds]);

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

  useEffect(() => {
    if (ready?.supportsDMDebounce) {
      const nonPreset = !DM_DEBOUNCE_PRESET_SET.has(ready.dmDebounceSeconds);
      setDMDebounceCustomOpen(nonPreset);
      setDMDebounceCustomDraft(String(ready.dmDebounceSeconds));
      setDMDebounceInvalid(false);
    }
  }, [ready?.supportsDMDebounce, ready?.dmDebounceSeconds]);

  useEffect(() => {
    if (ready?.supportsActiveChatCooldown) {
      const nonPreset = !COOLDOWN_PRESET_SET.has(ready.activeChatCooldownSeconds);
      setCooldownCustomOpen(nonPreset);
      setCooldownCustomDraft(String(ready.activeChatCooldownSeconds));
      setCooldownInvalid(false);
    }
  }, [ready?.supportsActiveChatCooldown, ready?.activeChatCooldownSeconds]);

  useEffect(() => {
    if (ready?.supportsSessionReuse) {
      const nonPreset = !SESSION_REUSE_PRESET_SET.has(ready.sessionReuseWindowMinutes);
      setReuseCustomOpen(nonPreset);
      setReuseCustomDraft(String(ready.sessionReuseWindowMinutes));
      setReuseInvalid(false);
    }
  }, [ready?.supportsSessionReuse, ready?.sessionReuseWindowMinutes]);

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

  const delayMax = supportsDelaySeconds ? MAX_AUTO_START_DELAY_SECONDS : MAX_AUTO_START_DELAY_MINUTES;
  const delayPresetSet = supportsDelaySeconds ? PRESET_SECONDS_SET : PRESET_SET;
  const delayDefault = supportsDelaySeconds ? DEFAULT_AUTO_START_DELAY_SECONDS : DEFAULT_AUTO_START_DELAY_MINUTES;

  const selectDelay = (value: string) => {
    if (value === "custom") {
      setCustomOpen(true);
      setCustomDraft(String(autoStartDelay ?? delayDefault));
      setDelayInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > delayMax) return;
    setCustomOpen(false);
    setDelayInvalid(false);
    void applyPatch(supportsDelaySeconds ? { auto_start_delay_seconds: parsed } : { auto_start_delay_minutes: parsed });
  };

  const commitCustomDelay = () => {
    const trimmed = customDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setDelayInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > delayMax) {
      setDelayInvalid(true);
      return;
    }
    setDelayInvalid(false);
    const saved = ready ? (supportsDelaySeconds ? ready.autoStartDelaySeconds : ready.autoStartDelayMinutes) : undefined;
    if (saved !== undefined && parsed === saved) {
      if (delayPresetSet.has(parsed)) setCustomOpen(false);
      return;
    }
    void applyPatch(supportsDelaySeconds ? { auto_start_delay_seconds: parsed } : { auto_start_delay_minutes: parsed });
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

  const selectDMDebounce = (value: string) => {
    if (value === "custom") {
      setDMDebounceCustomOpen(true);
      setDMDebounceCustomDraft(String(dmDebounce ?? 15));
      setDMDebounceInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_DM_DEBOUNCE_SECONDS) return;
    setDMDebounceCustomOpen(false);
    setDMDebounceInvalid(false);
    void applyPatch({ dm_debounce_seconds: parsed });
  };

  const commitCustomDMDebounce = () => {
    const trimmed = dmDebounceCustomDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setDMDebounceInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_DM_DEBOUNCE_SECONDS) {
      setDMDebounceInvalid(true);
      return;
    }
    setDMDebounceInvalid(false);
    if (ready && parsed === ready.dmDebounceSeconds) {
      if (DM_DEBOUNCE_PRESET_SET.has(parsed)) setDMDebounceCustomOpen(false);
      return;
    }
    void applyPatch({ dm_debounce_seconds: parsed });
  };

  const selectCooldown = (value: string) => {
    if (value === "custom") {
      setCooldownCustomOpen(true);
      setCooldownCustomDraft(String(activeChatCooldown ?? DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS));
      setCooldownInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACTIVE_CHAT_COOLDOWN_SECONDS) return;
    setCooldownCustomOpen(false);
    setCooldownInvalid(false);
    void applyPatch({ active_chat_cooldown_seconds: parsed });
  };

  const commitCustomCooldown = () => {
    const trimmed = cooldownCustomDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setCooldownInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACTIVE_CHAT_COOLDOWN_SECONDS) {
      setCooldownInvalid(true);
      return;
    }
    setCooldownInvalid(false);
    if (ready && parsed === ready.activeChatCooldownSeconds) {
      if (COOLDOWN_PRESET_SET.has(parsed)) setCooldownCustomOpen(false);
      return;
    }
    void applyPatch({ active_chat_cooldown_seconds: parsed });
  };

  const selectSessionReuse = (value: string) => {
    if (value === "custom") {
      setReuseCustomOpen(true);
      setReuseCustomDraft(String(sessionReuseWindow ?? DEFAULT_SESSION_REUSE_MINUTES));
      setReuseInvalid(false);
      return;
    }
    const parsed = Number(value);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_SESSION_REUSE_MINUTES) return;
    setReuseCustomOpen(false);
    setReuseInvalid(false);
    void applyPatch({ session_reuse_window_minutes: parsed });
  };

  const commitCustomSessionReuse = () => {
    const trimmed = reuseCustomDraft.trim();
    if (!/^\d+$/.test(trimmed)) {
      setReuseInvalid(true);
      return;
    }
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_SESSION_REUSE_MINUTES) {
      setReuseInvalid(true);
      return;
    }
    setReuseInvalid(false);
    if (ready && parsed === ready.sessionReuseWindowMinutes) {
      if (SESSION_REUSE_PRESET_SET.has(parsed)) setReuseCustomOpen(false);
      return;
    }
    void applyPatch({ session_reuse_window_minutes: parsed });
  };

  const readOnlyHint = ready && !ready.writable ? t("settings-inbox-twin.read_only") : undefined;
  const bareHint = readOnlyHint
    ? `${readOnlyHint} ${t("settings-inbox-twin.description")}`
    : t("settings-inbox-twin.description");
  const autoStartHint = enabled
    ? t("settings-inbox-twin.auto_start_agent_hint")
    : t("settings-inbox-twin.auto_start_agent_requires_twin");
  const selectValue = customOpen || (autoStartDelay !== undefined && !delayPresetSet.has(autoStartDelay))
    ? "custom"
    : String(autoStartDelay ?? delayDefault);
  const offSelectValue = offCustomOpen || (offHoursDelay !== null && !OFF_HOURS_PRESET_SET.has(offHoursDelay))
    ? "custom"
    : offHoursDelay === null
      ? "same"
      : String(offHoursDelay);
  const debounceSelectValue = debounceCustomOpen || (groupDebounce !== undefined && !DEBOUNCE_PRESET_SET.has(groupDebounce))
    ? "custom"
    : String(groupDebounce ?? 0);
  const dmDebounceSelectValue = dmDebounceCustomOpen || (dmDebounce !== undefined && !DM_DEBOUNCE_PRESET_SET.has(dmDebounce))
    ? "custom"
    : String(dmDebounce ?? 0);
  const cooldownSelectValue = cooldownCustomOpen || (activeChatCooldown !== undefined && !COOLDOWN_PRESET_SET.has(activeChatCooldown))
    ? "custom"
    : String(activeChatCooldown ?? DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS);
  const reuseSelectValue = reuseCustomOpen || (sessionReuseWindow !== undefined && !SESSION_REUSE_PRESET_SET.has(sessionReuseWindow))
    ? "custom"
    : String(sessionReuseWindow ?? DEFAULT_SESSION_REUSE_MINUTES);
  const hasOffHoursDelayControl = Boolean(ready?.supportsOffHours && enabled && autoStartAgent);
  const hasConcurrencyControl = Boolean(ready?.supportsConcurrency && enabled);
  const hasGroupDebounceControl = Boolean(ready?.supportsGroupDebounce && enabled);
  const hasDMDebounceControl = Boolean(ready?.supportsDMDebounce && enabled);
  const hasActiveChatCooldownControl = Boolean(ready?.supportsActiveChatCooldown && enabled);
  const hasSessionReuseControl = Boolean(ready?.supportsSessionReuse && enabled);
  const hasAdvancedControls = hasOffHoursDelayControl || hasConcurrencyControl || hasGroupDebounceControl || hasDMDebounceControl || hasActiveChatCooldownControl || hasSessionReuseControl;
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
  if (hasDMDebounceControl && dmDebounce !== undefined && dmDebounce > 0) {
    customSummaryParts.push(t("settings-inbox-twin.advanced_summary_dm_wait", { seconds: dmDebounce }));
  }
  if (hasActiveChatCooldownControl && activeChatCooldown !== undefined && activeChatCooldown !== DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS) {
    if (activeChatCooldown === 0) {
      customSummaryParts.push(t("settings-inbox-twin.advanced_summary_cooldown_off"));
    } else if (activeChatCooldown % 60 === 0) {
      customSummaryParts.push(t("settings-inbox-twin.advanced_summary_cooldown_minutes", { minutes: activeChatCooldown / 60 }));
    } else {
      customSummaryParts.push(t("settings-inbox-twin.advanced_summary_cooldown_seconds", { seconds: activeChatCooldown }));
    }
  }
  if (hasSessionReuseControl && sessionReuseWindow !== undefined && sessionReuseWindow !== DEFAULT_SESSION_REUSE_MINUTES) {
    if (sessionReuseWindow === 0) {
      customSummaryParts.push(t("settings-inbox-twin.advanced_summary_session_reuse_off"));
    } else {
      customSummaryParts.push(t("settings-inbox-twin.advanced_summary_session_reuse_minutes", { minutes: sessionReuseWindow }));
    }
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
          hint={<span id={delayDescription}>{t(supportsDelaySeconds ? "settings-inbox-twin.auto_start_delay_seconds_hint" : "settings-inbox-twin.auto_start_delay_hint")}</span>}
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
              {supportsDelaySeconds
                ? AUTO_START_DELAY_SECONDS_PRESETS.map((seconds) => (
                    <option key={seconds} value={String(seconds)}>
                      {seconds === 0
                        ? t("settings-inbox-twin.auto_start_delay_immediate_seconds")
                        : seconds % 60 === 0
                          ? t("settings-inbox-twin.auto_start_delay_minutes", { minutes: seconds / 60 })
                          : t("settings-inbox-twin.auto_start_delay_seconds", { seconds })}
                    </option>
                  ))
                : AUTO_START_DELAY_PRESETS.map((minutes) => (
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
                  max={delayMax}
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
                <span className="text-label text-ink-3">{t(supportsDelaySeconds ? "settings-inbox-twin.auto_start_delay_seconds_unit" : "settings-inbox-twin.auto_start_delay_unit")}</span>
              </div>
            )}
          </div>
        </Row>
      )}
      {delayInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t(supportsDelaySeconds ? "settings-inbox-twin.auto_start_delay_seconds_range_error" : "settings-inbox-twin.auto_start_delay_range_error")}</p>}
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
            {hasDMDebounceControl && (
              <Row
                anchor="inbox-twin-dm-debounce"
                label={t("settings-inbox-twin.dm_debounce_title")}
                wrapHint
                hint={<span id={dmDebounceDescription}>{t("settings-inbox-twin.dm_debounce_hint")}</span>}
              >
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <select
                    aria-label={t("settings-inbox-twin.dm_debounce_title")}
                    aria-describedby={dmDebounceDescription}
                    className={settingsFieldClass}
                    value={dmDebounceSelectValue}
                    disabled={busy || !ready?.writable}
                    onChange={(e) => selectDMDebounce(e.target.value)}
                    data-dm-debounce-select=""
                  >
                    {DM_DEBOUNCE_PRESETS.map((seconds) => (
                      <option key={seconds} value={String(seconds)}>
                        {seconds === 0
                          ? t("settings-inbox-twin.dm_debounce_off")
                          : seconds === 15
                            ? t("settings-inbox-twin.dm_debounce_recommended", { seconds })
                            : t("settings-inbox-twin.group_debounce_seconds", { seconds })}
                      </option>
                    ))}
                    <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
                  </select>
                  {dmDebounceSelectValue === "custom" && (
                    <div className="flex items-center gap-1.5">
                      <input
                        type="number"
                        inputMode="numeric"
                        min={0}
                        max={MAX_DM_DEBOUNCE_SECONDS}
                        step={1}
                        value={dmDebounceCustomDraft}
                        disabled={busy || !ready?.writable}
                        aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                        aria-describedby={dmDebounceDescription}
                        aria-invalid={dmDebounceInvalid || undefined}
                        className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                        data-dm-debounce-input=""
                        onChange={(e) => {
                          setDMDebounceCustomDraft(e.target.value);
                          if (dmDebounceInvalid) setDMDebounceInvalid(false);
                        }}
                        onBlur={commitCustomDMDebounce}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            commitCustomDMDebounce();
                          }
                        }}
                      />
                      <span className="text-label text-ink-3">{t("settings-inbox-twin.group_debounce_unit")}</span>
                    </div>
                  )}
                </div>
              </Row>
            )}
            {dmDebounceInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.group_debounce_range_error")}</p>}
            {hasActiveChatCooldownControl && (
              <Row
                anchor="inbox-twin-active-chat-cooldown"
                label={t("settings-inbox-twin.active_chat_cooldown_title")}
                wrapHint
                hint={<span id={cooldownDescription}>{t("settings-inbox-twin.active_chat_cooldown_hint")}</span>}
              >
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <select
                    aria-label={t("settings-inbox-twin.active_chat_cooldown_title")}
                    aria-describedby={cooldownDescription}
                    className={settingsFieldClass}
                    value={cooldownSelectValue}
                    disabled={busy || !ready?.writable}
                    onChange={(e) => selectCooldown(e.target.value)}
                    data-active-chat-cooldown-select=""
                  >
                    {ACTIVE_CHAT_COOLDOWN_PRESETS.map((seconds) => (
                      <option key={seconds} value={String(seconds)}>
                        {seconds === 0
                          ? t("settings-inbox-twin.active_chat_cooldown_off")
                          : seconds === DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS
                            ? t("settings-inbox-twin.active_chat_cooldown_recommended", { minutes: seconds / 60 })
                            : seconds % 60 === 0
                              ? t("settings-inbox-twin.active_chat_cooldown_minutes", { minutes: seconds / 60 })
                              : t("settings-inbox-twin.group_debounce_seconds", { seconds })}
                      </option>
                    ))}
                    <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
                  </select>
                  {cooldownSelectValue === "custom" && (
                    <div className="flex items-center gap-1.5">
                      <input
                        type="number"
                        inputMode="numeric"
                        min={0}
                        max={MAX_ACTIVE_CHAT_COOLDOWN_SECONDS}
                        step={1}
                        value={cooldownCustomDraft}
                        disabled={busy || !ready?.writable}
                        aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                        aria-describedby={cooldownDescription}
                        aria-invalid={cooldownInvalid || undefined}
                        className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                        data-active-chat-cooldown-input=""
                        onChange={(e) => {
                          setCooldownCustomDraft(e.target.value);
                          if (cooldownInvalid) setCooldownInvalid(false);
                        }}
                        onBlur={commitCustomCooldown}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            commitCustomCooldown();
                          }
                        }}
                      />
                      <span className="text-label text-ink-3">{t("settings-inbox-twin.group_debounce_unit")}</span>
                    </div>
                  )}
                </div>
              </Row>
            )}
            {cooldownInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.active_chat_cooldown_range_error")}</p>}
            {hasSessionReuseControl && (
              <Row
                anchor="inbox-twin-session-reuse"
                label={t("settings-inbox-twin.session_reuse_title")}
                wrapHint
                hint={<span id={reuseDescription}>{t("settings-inbox-twin.session_reuse_hint")}</span>}
              >
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <select
                    aria-label={t("settings-inbox-twin.session_reuse_title")}
                    aria-describedby={reuseDescription}
                    className={settingsFieldClass}
                    value={reuseSelectValue}
                    disabled={busy || !ready?.writable}
                    onChange={(e) => selectSessionReuse(e.target.value)}
                    data-session-reuse-select=""
                  >
                    {SESSION_REUSE_PRESETS.map((minutes) => (
                      <option key={minutes} value={String(minutes)}>
                        {minutes === 0
                          ? t("settings-inbox-twin.session_reuse_off")
                          : minutes === DEFAULT_SESSION_REUSE_MINUTES
                            ? t("settings-inbox-twin.session_reuse_recommended", { minutes })
                            : t("settings-inbox-twin.session_reuse_minutes", { minutes })}
                      </option>
                    ))}
                    <option value="custom">{t("settings-inbox-twin.auto_start_delay_custom")}</option>
                  </select>
                  {reuseSelectValue === "custom" && (
                    <div className="flex items-center gap-1.5">
                      <input
                        type="number"
                        inputMode="numeric"
                        min={0}
                        max={MAX_SESSION_REUSE_MINUTES}
                        step={1}
                        value={reuseCustomDraft}
                        disabled={busy || !ready?.writable}
                        aria-label={t("settings-inbox-twin.auto_start_delay_custom")}
                        aria-describedby={reuseDescription}
                        aria-invalid={reuseInvalid || undefined}
                        className={cx(settingsFieldClass, "w-20 text-right tabular-nums")}
                        data-session-reuse-input=""
                        onChange={(e) => {
                          setReuseCustomDraft(e.target.value);
                          if (reuseInvalid) setReuseInvalid(false);
                        }}
                        onBlur={commitCustomSessionReuse}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") {
                            e.preventDefault();
                            commitCustomSessionReuse();
                          }
                        }}
                      />
                      <span className="text-label text-ink-3">{t("settings-inbox-twin.auto_start_delay_unit")}</span>
                    </div>
                  )}
                </div>
              </Row>
            )}
            {reuseInvalid && <p role="alert" className="px-4 py-2 text-label text-red">{t("settings-inbox-twin.session_reuse_range_error")}</p>}
          </DisclosureBody>
        </div>
      )}
      {state?.kind === "unavailable" && <RowFailed text={t("settings-inbox-twin.load_failed")} retry={t("settings-assistantsettings.retry")} onRetry={retry} />}
      {saveFailed && <p role="alert" className="px-4 py-3 text-label text-red">{t("settings-inbox-twin.save_failed")}</p>}
    </>
  );

  return bare ? rows : <Group footer={<span id={description}>{t("settings-inbox-twin.description")}</span>}>{rows}</Group>;
}
