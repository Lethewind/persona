// Settings v2 polished Models page (Refs #23508):
// Reuses native ModelsSettings + Models (preserving sub-view switching, purpose/translation jumps,
// and ProviderWizard/ProviderImport lazy boundaries) with unified 13.5px L2 headings, compact
// captions, and a consolidated Context Compaction card when the assistant profile exposes it.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { Models } from "../settings/ModelProviders";
import { AutoCompactSettings, type AutoCompactProfile } from "../settings/AutoCompactSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import type { OpenIntegrationHandler } from "../settings/extension-detail-jump";
import type { ModelsPage } from "../settings/models-pages";
import { ModelsSettings } from "../settings/ModelsSettings";
import { AGENT_KINDS, type AgentTab } from "../settings/nav";
import { Group } from "../settings/SettingsParts";
import type { V2CategoryId } from "./registry";

export interface ModelsPageV2Props {
  requested: ModelsPage;
  manager?: string;
  linkedManager?: string;
  purpose: string | null;
  onNavigate: (cat: V2CategoryId, opts?: { sub?: string | null; view?: ModelsPage; anchor?: string }) => void;
  onOpenIntegration?: OpenIntegrationHandler;
}

type AssistantCompactionState = AutoCompactProfile & { manager?: string };

function hasCompactionFields(info: AssistantCompactionState | null): info is AssistantCompactionState {
  if (!info) return false;
  return (
    typeof info.main_compact_window === "number" ||
    typeof info.idle_auto_compact === "boolean" ||
    typeof info.agy_idle_auto_compact === "boolean" ||
    typeof info.idle_release_minutes === "number"
  );
}

export function ModelsPageV2({ requested, manager, linkedManager, purpose, onNavigate, onOpenIntegration }: ModelsPageV2Props) {
  return (
    <div className="sv2-models-page" data-sv2-models-page="">
      <ModelsSettings
        requested={requested}
        onPage={(view) => onNavigate("models", { view })}
        manager={linkedManager ?? manager}
        providers={<Models />}
        purpose={purpose}
        onPurpose={(id) => onNavigate("models", id ? { sub: id } : { view: "uses" })}
        onProviders={() => onNavigate("models", { view: "connections", anchor: "settings-providers" })}
        onOpenIntegration={onOpenIntegration}
        onJump={(target) => {
          if (target === "providers") {
            onNavigate("models", { view: "connections", anchor: "settings-providers" });
          } else if (target.startsWith("purpose:")) {
            onNavigate("models", { sub: target.slice("purpose:".length) });
          } else if (target.startsWith("agent:")) {
            const ag = target.slice("agent:".length);
            if ((AGENT_KINDS as readonly string[]).includes(ag)) {
              onNavigate("agents", { anchor: `settings-${ag as AgentTab}` });
            }
          }
        }}
      />
      <ModelsAutoCompactBlock manager={linkedManager} />
    </div>
  );
}

function ModelsAutoCompactBlock({ manager }: { manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => <ModelsAutoCompactInner key={`${target}:${owner}`} manager={target} />}
    </ConfigurationManager>
  );
}

function ModelsAutoCompactInner({ manager }: { manager: string }) {
  const [info, setInfo] = useState<AssistantCompactionState | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    let dead = false;
    setInfo(null);
    api<AssistantCompactionState>("/assistant", { headers: { [MANAGER_HEADER]: manager } })
      .then((res) => {
        if (!dead && res && typeof res === "object") setInfo(res);
      })
      .catch(() => {
        if (!dead) setInfo(null);
      });
    return () => {
      dead = true;
    };
  }, [manager]);

  if (!hasCompactionFields(info)) return null;

  const saveAutoCompact = async (patch: AutoCompactProfile): Promise<AutoCompactProfile> => {
    const saved = await api<AssistantCompactionState>("/assistant", {
      method: "PUT",
      json: patch,
      headers: { [MANAGER_HEADER]: manager },
    });
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) {
      return saved as unknown as AutoCompactProfile;
    }
    if ((saved.manager || info.manager) && saved.manager !== manager) {
      throw new Error(t("settings-autocompact.wrong_assistant"));
    }
    if (mountedRef.current) {
      const fields = Object.keys(patch) as (keyof AutoCompactProfile)[];
      const confirmed = Object.fromEntries(fields.map((field) => [field, saved[field]]));
      setInfo((cur) => (cur ? { ...cur, ...confirmed } : saved));
    }
    return saved;
  };

  return (
    <div className="sv2-models-compaction" data-sv2-models-compaction="">
      <Group title={t("settings-v2.section_context_compaction")} anchor="auto-compaction" collapsible>
        <div className="sv2-flat-groups" data-sv2-flat-groups="">
          <AutoCompactSettings
            key={manager}
            profile={info}
            readOnly={Boolean(info.manager && info.manager !== manager)}
            onSave={saveAutoCompact}
          />
        </div>
      </Group>
    </div>
  );
}
