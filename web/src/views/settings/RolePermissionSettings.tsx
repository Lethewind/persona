import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle, ROLE_PERMISSIONS_ANCHOR } from "../../lib/agent-permission-copy";
import { ApiError, errorText, getToken } from "../../lib/api";
import type { ModelProvider } from "../../lib/model-config";
import { permissionModesForLauncher } from "../../lib/model-config-execution";
import { modelRoleKind, modelRoles, saveModelRole, type ModelRoles } from "../../lib/model-profiles";
import { modelProviderAgent } from "../../lib/model-provider-labels";
import { BYPASS_MODE, bypassWarning } from "../../lib/session-actions";
import { Button, Dialog, Pill, toast } from "../../ui/atoms";
import { Group, Row, settingsInputClass } from "./SettingsParts";

// How much a mode lets the Agent do without asking, to tell an owner that a role is stricter than the Agent default.
// Modes not listed (an engine's own) are not compared.
const MODE_REACH: Record<string, number> = { plan: 0, default: 1, acceptEdits: 2, auto: 3, [BYPASS_MODE]: 4 };
export function stricterThan(mode: string, defaultMode: string | undefined): boolean {
  const a = MODE_REACH[mode];
  const b = defaultMode ? MODE_REACH[defaultMode] : undefined;
  return a !== undefined && b !== undefined && a < b;
}

export function RolePermissionSettings({ manager, owner, providers, isCurrent, defaultMode }: {
  manager: string;
  owner: string;
  providers: ModelProvider[];
  isCurrent: () => boolean;
  /** The Agent default permission's mode in effect, which roles without their own mode follow. */
  defaultMode?: string;
}) {
  const [catalog, setCatalog] = useState<ModelRoles | null>(null);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<string>();
  const [draft, setDraft] = useState("");
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState(0);
  const token = useRef(getToken()).current;

  useEffect(() => {
    const stop = new AbortController();
    const current = () => isCurrent() && !stop.signal.aborted;
    void modelRoles(manager, { signal: stop.signal, token, tokenOwner: owner, isAuthContextCurrent: current, dedupe: false })
      .then((data) => {
        if (!current()) return;
        setCatalog(data);
        setError("");
      })
      .catch((reason: unknown) => { if (current()) setError(errorText(reason)); });
    return () => stop.abort();
  }, [manager, owner, retry, token]);

  const entries = Object.entries(catalog?.roles ?? {}).filter(([id, role]) =>
    modelRoleKind(id, role) === "worker" && !role.inherited,
  ).sort(([a], [b]) => Number(b === catalog?.effective_default_role) - Number(a === catalog?.effective_default_role) || a.localeCompare(b));
  const target = selected ? entries.find(([id]) => id === selected) : undefined;
  const targetRole = target?.[1];
  const primary = targetRole?.candidates?.[0] ?? targetRole;
  const existingMode = primary?.permission_mode || "";
  const provider = providers.find((item) => item.id === `launcher.${primary?.launcher}`);
  const options = permissionModesForLauncher(provider, provider ? modelProviderAgent(provider) : "claude");
  if (!entries.length && !error) return null;

  const save = async (entry = target, mode = draft) => {
    if (!entry || !catalog || busy || !isCurrent()) return;
    setBusy(true);
    setError("");
    const [id, role] = entry;
    const { effective_resolved, role_kind, built_in, inherited, ...saved } = role;
    try {
      const permission_mode = mode || undefined;
      const next = await saveModelRole(id, {
        ...saved,
        revision: catalog.revision,
        permission_mode,
        candidates: saved.candidates?.map((candidate, index) => index === 0 ? { ...candidate, permission_mode } : candidate),
      }, manager, { token, tokenOwner: owner, isAuthContextCurrent: isCurrent });
      if (!isCurrent()) return;
      setCatalog(next);
      setSelected(undefined);
      toast(t("settings-collaborationroles.saved"), "ok");
    } catch (reason) {
      if (!isCurrent()) return;
      setSelected(undefined);
      if (reason instanceof ApiError && reason.status === 409) {
        setRetry((count) => count + 1);
        toast(t("settings-collaborationroles.conflict"), "error");
      } else {
        setError(errorText(reason));
      }
    } finally {
      if (isCurrent()) setBusy(false);
    }
  };

  return (
    <Group title={t("settings-agent-permissions.role_title")} footer={t("settings-agent-permissions.role_hint")} anchor={ROLE_PERMISSIONS_ANCHOR}>
      {entries.map((entry) => {
        const [id, role] = entry;
        const current = (role.candidates?.[0] ?? role).permission_mode || "";
        const exception = !role.readonly && Boolean(current) && current !== defaultMode;
        const stricter = exception && stricterThan(current, defaultMode);
        const mode = role.readonly ? t("settings-collaborationroles.readonly_badge")
          : current ? agentApprovalModeTitle(current)
          : defaultMode ? t("settings-agent-permissions.role_follow", { mode: agentApprovalModeTitle(defaultMode) })
          : t("settings-agent-permissions.by_task");
        return (
          <div key={id} data-role-permission={id}>
            <Row label={role.display_name || id} hint={id === catalog?.effective_default_role ? t("settings-collaborationroles.default_badge") : undefined}
              onClick={role.readonly ? undefined : () => { setDraft(current); setSelected(id); }} wrapValue>
              {exception && <Pill size="sm" tone={stricter ? "orange" : "outline"} data-role-permission-exception="">{t("settings-agent-permissions.role_exception")}</Pill>}
              <span>{mode}</span>
            </Row>
            {stricter && (
              <div data-role-permission-stricter="" className="flex flex-wrap items-center justify-between gap-2 px-4 pb-2.5">
                <p className="min-w-0 text-submeta text-orange">{t("settings-agent-permissions.role_stricter")}</p>
                <Button size="sm" tone="quiet" disabled={busy} onClick={() => void save(entry, "")}>{t("settings-agent-permissions.role_reset")}</Button>
              </div>
            )}
          </div>
        );
      })}
      {error && <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-2">
        <p role="alert" className="text-label text-red">{error}</p>
        <Button size="sm" tone="quiet" onClick={() => setRetry((count) => count + 1)}>{t("settings-modelconfiguration.retry")}</Button>
      </div>}
      {target && <Dialog open title={t("settings-agent-permissions.role_editor_title", { role: target[1].display_name || target[0] })}
        onClose={() => { if (!busy) setSelected(undefined); }} width={440}
        footer={<>
          <Button tone="quiet" disabled={busy} onClick={() => setSelected(undefined)}>{t("common.cancel")}</Button>
          <span className="flex-1" />
          <Button tone="primary" busy={busy} disabled={draft === existingMode} onClick={() => void save()}>{t("common.save")}</Button>
        </>}>
        <label className="block">
          <span className="mb-1 block text-label text-ink">{t("settings-agent-permissions.title")}</span>
          <select className={settingsInputClass} value={draft} disabled={busy} onChange={(event) => setDraft(event.target.value)}>
            <option value="">{t("settings-agent-permissions.by_task")}</option>
            {existingMode && !options.some((mode) => mode.id === existingMode) && <option value={existingMode}>{agentApprovalModeTitle(existingMode)}</option>}
            {options.map((mode) => <option key={mode.id} value={mode.id}>{agentApprovalModeTitle(mode.id)}</option>)}
          </select>
        </label>
        <p className="mt-2 text-label text-ink-2">{t("settings-agent-permissions.role_editor_hint")}</p>
        {draft === BYPASS_MODE && <p className="mt-2 text-label text-orange">{bypassWarning()}</p>}
      </Dialog>}
    </Group>
  );
}
