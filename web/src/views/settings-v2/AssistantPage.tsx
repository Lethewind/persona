// Settings v2 Assistant page (#23508, #24153):
// Cleanly focuses on assistant identity, Avatar picker, multi-assistant management,
// and runtime location / working directory ("About me" lives on MemoryPage).
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { mainRuntimeDetails, type MainExecution } from "../../lib/main-runtime";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { Button, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { PersonaPicker } from "../assistant/PersonaPicker";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { ManagersSettings } from "../settings/ManagersSettings";
import { AssistantMachineControl, useAssistantMachine, useAssistantMachines } from "../settings/AssistantMachine";
import { Group, Pill, Row } from "../settings/SettingsParts";
import { QuickStartSetupSection } from "./QuickStartSetupSection";

interface AssistantOverviewState {
  manager?: string;
  machine_id?: string;
  main?: string;
  main_machine_id?: string;
  cwd?: string;
  timezone?: string;
}

export interface AssistantPageProps {
  manager?: string;
  onIntegrations: () => void;
}

export function AssistantPage({ manager, onIntegrations }: AssistantPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <AssistantPageInner
          key={JSON.stringify([target, owner])}
          manager={target}
          linkedManager={manager}
          onIntegrations={onIntegrations}
        />
      )}
    </ConfigurationManager>
  );
}

function AssistantPageInner({
  manager,
  linkedManager,
  onIntegrations,
}: {
  manager: string;
  linkedManager?: string;
  onIntegrations: () => void;
}) {
  const [info, setInfo] = useState<AssistantOverviewState | null>(null);
  const [execution, setExecution] = useState<MainExecution | null>(null);
  const [error, setError] = useState("");
  const persona = usePersona();
  const machines = useAssistantMachines(manager);
  const readAbort = useRef<AbortController | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  const load = useCallback(() => {
    readAbort.current?.abort();
    const ac = new AbortController();
    readAbort.current = ac;
    setError("");
    scopedApi<AssistantOverviewState>("/assistant", { signal: ac.signal }).then(
      (r) => {
        if (!ac.signal.aborted) setInfo(r);
      },
      (e) => {
        if (!ac.signal.aborted && !isAbort(e)) setError(errorText(e));
      },
    );
    scopedApi<MainExecution>("/assistant?view=main-runtime", { signal: ac.signal }).then(
      (r) => {
        if (!ac.signal.aborted) setExecution(r);
      },
      () => {
        if (!ac.signal.aborted) setExecution(null);
      },
    );
  }, [scopedApi]);

  useEffect(() => {
    load();
    return () => readAbort.current?.abort();
  }, [load]);

  const machineSave = useAssistantMachine({ manager, info, setInfo, scopedApi, setError, onSaved: load });
  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";
  // A report routed through another node than the main chat's is not this main chat's.
  const routed = Boolean(info?.main_machine_id && execution?.machine_id && execution.machine_id !== info.main_machine_id);
  const runtime = routed ? {} : mainRuntimeDetails(info?.main, execution ?? undefined);

  if (!info && !error) return <Loading />;

  return (
    <>
      <div className="sv2-assistant-hero" data-settings-assistant-hero="">
        <PersonaAvatar
          size={44}
          fallback={
            <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ink text-surface">
              <Icon name="spark" size={18} />
            </span>
          }
        />
        <div className="min-w-0 flex-1">
          <div className="truncate text-body font-semibold text-ink">{persona.name}</div>
          <div className="truncate text-label text-ink-3">
            {machineName
              ? t("settings-assistantsettings.subtitle_on", { machine: machineName })
              : t("settings-assistantsettings.subtitle")}
          </div>
        </div>
        {machine && (
          <Pill tone={machine.online ? "green" : undefined}>
            {machine.online ? t("settings-assistantsettings.online") : t("settings-assistantsettings.offline")}
          </Pill>
        )}
      </div>

      {error && (
        <div className="mb-4 flex items-center gap-3">
          <p role="alert" className="min-w-0 flex-1 break-words text-meta text-red">
            {error}
          </p>
          <Button icon="retry" onClick={load}>
            {t("settings-assistantsettings.retry")}
          </Button>
        </div>
      )}

      <QuickStartSetupSection
        manager={manager}
        linkedManager={linkedManager}
        onIntegrations={onIntegrations}
      />

      <Group anchor="avatar" title={t("settings.avatar")}>
        <PersonaPicker onExtensions={onIntegrations} />
      </Group>

      <ManagersSettings title={t("settings-v2.section_assistants")} anchor="managers" showFooter={false} />

      <Group anchor="runs-on" title={t("settings-assistantsettings.runs_on_title")} collapsible>
        <Row
          anchor="runs-on-machine"
          label={t("settings-assistantsettings.machine")}
          hint={[
            !machineName ? t("settings-assistantsettings.runs_on_none") : "",
            machines.length > 0 ? t("settings-assistantsettings.machine_hint") : "",
          ].filter(Boolean).join(" ") || undefined}
          wrapHint
          stackOnNarrow={machines.length > 0}
        >
          <AssistantMachineControl
            manager={manager}
            info={info}
            machines={machines}
            saving={machineSave.saving}
            onChange={(nextId) => void machineSave.save(nextId)}
          />
        </Row>
        {runtime.place && (
          <Row label={t("settings-assistantsettings.main_place")}>
            <span data-main-runtime-place className="max-w-56 truncate" title={runtime.place}>
              {runtime.place}
            </span>
          </Row>
        )}
        {runtime.runtime && (
          <Row label={t("settings-assistantsettings.main_runtime")} hint={runtime.note} wrapHint>
            <span data-main-runtime-tool className="max-w-56 truncate" title={runtime.runtime}>
              {runtime.runtime}
            </span>
          </Row>
        )}
        <Row anchor="runs-on-cwd" label={t("settings-assistantsettings.cwd")} mono stackOnNarrow>
          <span className="max-w-72 truncate" title={info?.cwd}>
            {info?.cwd || "~/.persona/assistant"}
          </span>
        </Row>
        {info?.timezone && <Row label={t("settings-assistantsettings.timezone")}>{info.timezone}</Row>}
      </Group>
    </>
  );
}
