import { useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { t } from "../../i18n";
import { api, errorText, isAbort } from "../../lib/api";
import { machineBelongsToManager } from "../../lib/manager-choice";
import { machineWithHub } from "../../lib/mesh";
import { useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { settingsInputClass } from "./SettingsParts";

export interface AssistantMachineProfile {
  manager?: string;
  machine_id?: string;
}

/** The selected assistant's computers; an unowned record belongs only to the default assistant. */
export function useAssistantMachines(manager: string): Machine[] {
  const machines = useStore((state) => state.machines);
  return useMemo(() => machines.filter((machine) => machineBelongsToManager(machine, manager)), [machines, manager]);
}

/** Keep the picker optimistic, but never let a save for an older assistant change the one now on screen. */
export function useAssistantMachine<T extends AssistantMachineProfile>({
  manager,
  info,
  setInfo,
  scopedApi,
  setError,
  onSaved,
}: {
  manager: string;
  info: T | null;
  setInfo: Dispatch<SetStateAction<T | null>>;
  scopedApi: typeof api;
  setError: (message: string) => void;
  onSaved?: () => void;
}) {
  const [pending, setPending] = useState<{ manager: string; generation: number; token: symbol } | null>(null);
  const pendingRef = useRef<typeof pending>(null);
  const generation = useRef(0);
  const managerRef = useRef(manager);
  const saveAbort = useRef<AbortController | null>(null);
  managerRef.current = manager;

  useEffect(() => () => {
    generation.current++;
    saveAbort.current?.abort();
  }, [manager]);

  const save = async (nextId: string) => {
    const active = pendingRef.current;
    if (!info || info.manager !== manager || !nextId || nextId === info.machine_id ||
      (active?.manager === manager && active.generation === generation.current)) return;
    const previous = info.machine_id ?? "";
    const started = generation.current;
    const token = Symbol("assistant-machine-save");
    const ac = new AbortController();
    saveAbort.current?.abort();
    saveAbort.current = ac;
    pendingRef.current = { manager, generation: started, token };
    setPending(pendingRef.current);
    setError("");
    setInfo((current) => current && current.manager === manager ? { ...current, machine_id: nextId } : current);
    const current = () => managerRef.current === manager && generation.current === started && pendingRef.current?.token === token;
    try {
      const saved = await scopedApi<T>("/assistant", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ machine_id: nextId }),
        signal: ac.signal,
      });
      if (!current()) return;
      if (saved.manager !== manager || saved.machine_id !== nextId) {
        throw new Error(t("settings-assistantsettings.machine_unconfirmed"));
      }
      setInfo((value) => value && value.manager === manager ? { ...value, machine_id: saved.machine_id } : value);
      setError("");
      onSaved?.();
    } catch (e) {
      if (!current() || isAbort(e)) return;
      setInfo((value) => value && value.manager === manager ? { ...value, machine_id: previous } : value);
      setError(t("settings-assistantsettings.save_failed", { error: errorText(e) }));
    } finally {
      if (pendingRef.current?.token === token) {
        pendingRef.current = null;
        if (managerRef.current === manager && generation.current === started) setPending(null);
      }
      if (saveAbort.current === ac) saveAbort.current = null;
    }
  };

  return {
    saving: pending?.manager === manager && pending.generation === generation.current,
    save,
  };
}

export function AssistantMachineControl({
  manager,
  info,
  machines,
  saving,
  onChange,
}: {
  manager: string;
  info: AssistantMachineProfile | null;
  machines: Machine[];
  saving: boolean;
  onChange: (machineId: string) => void;
}) {
  const current = info?.machine_id ?? "";
  const machine = machines.find((item) => item.id === current);
  const machineName = machine?.name || current;
  if (machines.length === 0) {
    return <span className="max-w-56 truncate">{machineName || t("settings-assistantsettings.machine_none")}</span>;
  }
  return (
    <select
      aria-label={t("settings-assistantsettings.machine")}
      aria-busy={saving || undefined}
      value={current}
      disabled={!info || info.manager !== manager || saving}
      className={cx(settingsInputClass, "pointer-coarse:min-h-11 sm:max-w-56")}
      onChange={(event) => onChange(event.target.value)}
    >
      {!current && <option value="" disabled>{t("settings-assistantsettings.machine_none")}</option>}
      {current && !machine && <option value={current} disabled>{current}</option>}
      {machines.map((item) => (
        <option key={item.id} value={item.id}>
          {machineWithHub(item.id, machines)} · {t(item.online ? "settings-assistantsettings.online" : "settings-assistantsettings.offline")}
        </option>
      ))}
    </select>
  );
}
