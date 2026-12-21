import { useState } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import type { ModelPurpose } from "../../lib/model-config";
import { BYPASS_MODE, bypassWarning, type ModeOption } from "../../lib/session-actions";
import { Button, cx } from "../../ui/atoms";

const COMMON_MODES = ["default", "auto", BYPASS_MODE] as const;
const summaryKey: Record<(typeof COMMON_MODES)[number], string> = {
  default: "settings-agent-permissions.mode_ask_detail",
  auto: "settings-agent-permissions.mode_auto_detail",
  [BYPASS_MODE]: "settings-agent-permissions.mode_full_detail",
};

interface Props {
  purpose: ModelPurpose;
  modeOptions: readonly ModeOption[];
  busy: boolean;
  onSave: (mode: string) => void;
  onMore: () => void;
}

export function CodingAgentPermission({ purpose, modeOptions, busy, onSave, onMore }: Props) {
  const persisted = purpose.effective_permission
    ? purpose.effective_permission.mode ?? ""
    : purpose.effective?.permission_mode ?? "";
  const saved = purpose.override?.permission_mode || "";
  const [draft, setDraft] = useState<string>();
  const selected = draft ?? persisted;
  const available = new Set(modeOptions.map((mode) => mode.id));
  const source = purpose.effective_permission?.source_label;

  return (
    <div className="px-4 pb-4 pt-3">
      <p className="mb-3 text-label text-ink-2">{t("settings-agent-permissions.scope")}</p>
      <fieldset className="min-w-0 space-y-2" disabled={busy}>
        <legend className="sr-only">{t("settings-agent-permissions.title")}</legend>
        {COMMON_MODES.map((mode) => (
          <label
            key={mode}
            className={cx(
              "flex min-w-0 items-start gap-2.5 rounded-control border px-3 py-2.5",
              "has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-accent",
              available.has(mode) ? "cursor-pointer hover:bg-hover" : "opacity-60",
              selected === mode ? "border-accent bg-accent-tint" : "border-line bg-surface",
            )}
          >
            <input
              type="radio"
              name="coding-agent-permission-mode"
              value={mode}
              checked={selected === mode}
              disabled={!available.has(mode)}
              onChange={() => setDraft(mode)}
              className="mt-0.5 size-4 shrink-0 accent-[var(--accent)]"
            />
            <span className="min-w-0">
              <span className="block text-label font-semibold text-ink">{agentApprovalModeTitle(mode)}</span>
              <span className="mt-0.5 block text-submeta text-ink-2">{t(summaryKey[mode])}</span>
            </span>
          </label>
        ))}
        {selected && !COMMON_MODES.some((mode) => selected === mode) && (
          <p className="text-label text-ink-2">
            {t("settings-agent-permissions.current_other", { mode: agentApprovalModeTitle(selected) })}
          </p>
        )}
        {available.size === 0 && <p className="text-label text-ink-2">{t("settings-agent-permissions.unavailable")}</p>}
      </fieldset>
      <p className="mt-3 border-t border-line pt-3 text-submeta text-ink-2">
        {t("settings-agent-permissions.persona_task_limit")}
      </p>
      {draft === BYPASS_MODE && persisted !== BYPASS_MODE && (
        <p className="mt-3 text-label text-orange">{bypassWarning()}</p>
      )}
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
        <p className="text-submeta text-ink-2">
          {!saved && source && t("settings-agent-permissions.current_source", { source })}
        </p>
        <div className="flex gap-2">
          <Button size="sm" tone="quiet" disabled={busy} onClick={onMore}>{t("settings-agent-permissions.more")}</Button>
          <Button
            size="sm"
            tone="primary"
            busy={busy}
            disabled={!draft || draft === saved}
            onClick={() => { if (draft) onSave(draft); }}
          >
            {t("common.save")}
          </Button>
        </div>
      </div>
    </div>
  );
}
