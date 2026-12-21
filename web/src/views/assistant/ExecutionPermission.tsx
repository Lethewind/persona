import { useId, useState, type MouseEvent } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle, codingAgentPermissionHref, ROLE_PERMISSIONS_ANCHOR } from "../../lib/agent-permission-copy";
import { agentName } from "../../lib/agent-kind";
import { engineName } from "../../lib/engine-names";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import type { TodoExecutionPermission } from "../../lib/todo-view-wire";
import { Button, cx } from "../../ui/atoms";

const MODE_EFFECT: Record<string, string> = {
  default: "settings-agent-permissions.mode_ask_detail",
  auto: "settings-agent-permissions.mode_auto_detail",
  bypassPermissions: "settings-agent-permissions.mode_full_detail",
  acceptEdits: "assistant-decisionrow.execution_edits",
};

export function permissionSourceText(source: string): string {
  switch (source) {
    case "agent": return t("assistant-decisionrow.execution_from_agent");
    case "role": return t("assistant-decisionrow.execution_from_role");
    case "global": return t("assistant-decisionrow.execution_from_global");
    case "device": return t("assistant-decisionrow.execution_from_device");
    case "launcher": return t("assistant-decisionrow.execution_from_launcher");
    case "legacy": return t("assistant-decisionrow.execution_from_legacy");
    case "space": return t("assistant-decisionrow.execution_from_space");
    case "explicit": return t("assistant-decisionrow.execution_from_task");
    case "once": return t("assistant-decisionrow.execution_once");
    default: return "";
  }
}

function restrictionText(reason?: string): string {
  if (reason === "unsupported") return t("assistant-decisionrow.execution_unsupported");
  if (reason === "readonly") return t("assistant-decisionrow.execution_readonly");
  return t("assistant-decisionrow.execution_unverified");
}

export function primaryExecutionOption(options: TodoDecisionOption[], recommended?: TodoDecisionOption) {
  const offers = options.filter((option) => option.execution_permission);
  if (offers.length === 1 && (!recommended || recommended === offers[0])) return offers[0];
}

// The selected mode expires with the preview, even if the manager later restores the same configuration.
export function useExecutionChoice(task: string, options: TodoDecisionOption[], round?: string, manager?: string) {
  const id = useId();
  const scope = options.some((option) => option.execution_permission)
    ? JSON.stringify([manager, task, round, options]) : "";
  const [selection, setSelection] = useState<{ scope: string; choices: Record<number, string> }>();
  if (selection && selection.scope !== scope) setSelection(undefined);
  const choices = selection?.scope === scope ? selection.choices : undefined;
  const choiceFor = (option: TodoDecisionOption, index: number) => {
    const offer = option.execution_permission;
    if (!offer) return undefined;
    const modes = Array.isArray(offer.allowed_modes)
      ? offer.allowed_modes.filter((mode) => Object.hasOwn(MODE_EFFECT, mode)) : [];
    const fallback = offer.reason === "unsupported" && modes.length === 1 && modes[0] === "default";
    const mode = choices?.[index] ?? (fallback ? "" : offer.mode);
    return {
      id: `${id}-execution-${index}`,
      key: `${scope}-${index}`,
      manager,
      leadsTo: option.leads_to,
      offer,
      fallback,
      mode,
      modes,
      answer: {
        option: option.label,
        execution_mode: mode,
        ...(offer.revision ? { execution_revision: offer.revision } : {}),
      },
      blocked: !modes.includes(mode) || Boolean(offer.reason && !fallback),
      onChange: (value: string) => setSelection({ scope, choices: { ...choices, [index]: value } }),
    };
  };
  return { choiceFor, scope, choices };
}

type ExecutionChoice = NonNullable<ReturnType<ReturnType<typeof useExecutionChoice>["choiceFor"]>>;

export function ExecutionPermission({ choice, disabled }: { choice: ExecutionChoice; disabled: boolean }) {
  const { id, offer, mode, modes, blocked } = choice;
  const [editing, setEditing] = useState(false);
  const source = !choice.fallback && mode === offer.mode ? offer.source : "once";
  const sourceText = permissionSourceText(source);
  const toggleExpanded = () => setEditing((open) => !open);
  const confirm = (event: MouseEvent<HTMLElement>) => {
    const next = event.currentTarget.dataset.executionMode;
    if (next) choice.onChange(next);
  };
  const openSettings = () => navigate(codingAgentPermissionHref(choice.manager, source === "role" ? ROLE_PERMISSIONS_ANCHOR : undefined));
  return (
    <div id={id} data-execution-permission className="flex min-w-0 flex-col gap-1.5 text-label [overflow-wrap:anywhere]">
      {choice.leadsTo && <p data-decision-leads className="px-1 text-meta leading-relaxed text-ink">{choice.leadsTo}</p>}
      <ExecutionContext offer={offer} />
      <div className={cx("rounded-control border px-3 py-2", blocked ? "border-line bg-orange-tint" : "border-accent/20 bg-accent-tint")}>
        <div className="flex flex-wrap items-center gap-x-2">
          <span className="font-medium text-ink-2">{t("assistant-decisionrow.execution_title")}</span>
          {!blocked && <strong className="text-meta font-semibold text-ink">{agentApprovalModeTitle(mode)}</strong>}
          {!blocked && modes.length > 1 && (
            <button type="button" data-execution-adjust aria-expanded={editing} disabled={disabled}
              onClick={toggleExpanded}
              className="touch-hit ml-auto whitespace-nowrap text-accent-ink underline underline-offset-2 disabled:opacity-45">
              {t(editing ? "assistant-decisionrow.execution_close" : "assistant-decisionrow.execution_adjust")}
            </button>
          )}
        </div>
        {editing && !blocked && modes.length > 1 && (
          <div role="group" data-execution-picker aria-label={t("assistant-decisionrow.execution_adjust")} aria-describedby={`${id}-detail`}
            className="mt-1.5 flex flex-wrap gap-1.5">
            {modes.map((value) => (
              <button key={value} type="button" data-execution-mode={value} aria-pressed={value === mode} disabled={disabled}
                onClick={confirm}
                className={cx("touch-hit rounded-full border px-2.5 py-1 text-label transition-colors disabled:opacity-45",
                  value === mode ? "border-accent bg-surface font-semibold text-ink shadow-hairline" : "border-line bg-field text-ink-2 hover:bg-hover")}>
                {agentApprovalModeTitle(value)}
              </button>
            ))}
          </div>
        )}
        <div id={`${id}-detail`} aria-live="polite" className="mt-0.5 leading-relaxed">
          {blocked ? (
            <>
              <p className="text-orange">{restrictionText(offer.reason)}</p>
              {choice.fallback && (
                <Button tone="secondary" data-execution-mode="default" disabled={disabled} onClick={confirm} className="mt-1">
                  {t("assistant-decisionrow.execution_fallback", { mode: agentApprovalModeTitle("default") })}
                </Button>
              )}
            </>
          ) : (
            <>
              <span className="text-ink-2">{t(MODE_EFFECT[mode])}</span>
              {sourceText && (
                <p className="text-submeta text-ink-2">
                  {source === "agent" || source === "role" ? (
                    <button type="button" data-execution-source className="text-left underline underline-offset-2" onClick={openSettings}>{sourceText}</button>
                  ) : sourceText}
                </p>
              )}
            </>
          )}
        </div>
      </div>
    </div>
  );
}

function ExecutionContext({ offer }: { offer: TodoExecutionPermission }) {
  const machine = useStore((s) => offer.machine ? s.machines.find((item) => item.id === offer.machine) : undefined);
  const runtime = offer.host ? (offer.host === "agy" ? agentName("agy") : engineName(offer.host, machine)) : "";
  const target = [machine?.name || offer.machine, runtime, offer.agent ? agentName(offer.agent) : undefined].filter(Boolean).join(" · ");
  if (!offer.role_label && !offer.workspace && !target) return null;
  return (
    <dl className="grid min-w-0 grid-cols-[auto_1fr] gap-x-3 gap-y-1 px-1 text-ink-2">
      {offer.role_label && <><dt>{t("assistant-decisionrow.execution_role")}</dt><dd className="font-medium text-ink">{offer.role_label}</dd></>}
      {target && <><dt>{t("assistant-decisionrow.execution_target")}</dt><dd className="text-ink">{target}</dd></>}
      {offer.workspace && <><dt>{t("assistant-decisionrow.execution_workspace")}</dt><dd className="font-mono text-ink">{offer.workspace}</dd></>}
    </dl>
  );
}
