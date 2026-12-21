import { useId, useState } from "react";
import { t } from "../../i18n";
import { errorText, type api } from "../../lib/api";
import { toast } from "../../ui/atoms";
import { Group, Row, settingsFieldClass } from "../settings/SettingsParts";

export interface AgentRoutingProfile {
  agent_card_supervision?: string;
  agent_cards_to_owner?: boolean;
}

type Profile = AgentRoutingProfile & { manager?: string };

// The ordinary Agent settings in ask_owner.go affect cards that still need review.
// A dispatched Agent keeps its supervisor in every scope except "off".
const scopes = ["main_only", "supervised", "all", "off"];
const legacyScopes = ["all", "off"];

function scopeOf(info: AgentRoutingProfile): string | undefined {
  if (typeof info.agent_card_supervision === "string") return info.agent_card_supervision;
  // Hubs predating the four choices only support the original on/off switch.
  if (typeof info.agent_cards_to_owner === "boolean") return info.agent_cards_to_owner ? "off" : "all";
  return undefined;
}

export function AgentApprovalRouting({ info, manager, scopedApi, onSaved }: {
  info: Profile;
  manager: string;
  scopedApi: typeof api;
  onSaved: (patch: AgentRoutingProfile) => void;
}) {
  const [busy, setBusy] = useState(false);
  const hintId = useId();
  const scope = scopeOf(info);
  if (scope === undefined) return null;
  const modern = typeof info.agent_card_supervision === "string";
  const choices = modern ? scopes : legacyScopes;
  const known = choices.includes(scope);
  const disabled = busy || info.manager !== manager;
  const save = async (next: string) => {
    if (disabled || next === scope || !choices.includes(next)) return;
    setBusy(true);
    try {
      const json = modern ? { agent_card_supervision: next } : { agent_cards_to_owner: next === "off" };
      const r = await scopedApi<Profile>("/assistant", { method: "PUT", json });
      if (r.manager !== manager || scopeOf(r) !== next) {
        throw new Error(t("settings-agent-approval-routing.unconfirmed"));
      }
      onSaved({ agent_card_supervision: r.agent_card_supervision, agent_cards_to_owner: r.agent_cards_to_owner });
    } catch (error) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(error) }), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Group
      anchor="agent-approval-routing"
      title={t("settings-agent-approval-routing.title")}
      footer={t("settings-agent-approval-routing.boundary", { answered: t("chat-delegate.answered_title") })}
    >
      <Row
        label={known
          ? t(scope === "off" ? "settings-agent-approval-routing.owner" : "settings-agent-approval-routing.supervisor")
          : t("settings-agent-approval-routing.unknown")}
        hint={known ? t(`settings-agent-approval-routing.hint_${scope}`) : undefined}
        hintId={hintId}
        wrapLabel
        wrapHint
        stackOnNarrow
      >
        <select
          className={settingsFieldClass}
          aria-label={t("settings-agent-approval-routing.title")}
          aria-describedby={known ? hintId : undefined}
          value={scope}
          disabled={disabled}
          onChange={(event) => void save(event.target.value)}
        >
          {!known && <option disabled value={scope}>{scope}</option>}
          {choices.map((id) => <option key={id} value={id}>{t(`settings-agent-approval-routing.scope_${id}`)}</option>)}
        </select>
      </Row>
    </Group>
  );
}
