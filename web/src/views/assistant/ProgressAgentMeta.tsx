// Shared Agent metadata row (engine/role chip + device monitor + last active time) for Progress tray rows,
// matching the chat stream's HandoffCard visual language while staying strictly inside the lazy tray chunk.
import { t } from "../../i18n";
import { collaborationAgentName, isMarked, markId, providerAgent, sessionAgent } from "../../lib/agent-kind";
import { roleMention } from "../../lib/collaboration-role-reads";
import { when } from "../../lib/format";
import { executionMachineId, machineWithHub } from "../../lib/mesh";
import type { CodingAgentAvatarSession } from "../../lib/coding-agent-avatar";
import type { Machine, Session } from "../../lib/types";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { PHONE, useMedia } from "../../lib/viewport";
import { avatarParts } from "../../ui/CodingAgentAvatar";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ROLE_ACTIVITY_CHIP } from "../chat/CollaborationHeader";

/** "last active 3 minutes ago", from the Agent's latest step or update; mirrors HandoffGroup's lastActive without
 *  pulling HandoffGroup into the tray chunk. */
export function progressLastActive(
  session: Pick<Session, "activity_at" | "updated_at"> | undefined,
  now = Date.now(),
  compact = false,
): string | undefined {
  const at = session?.activity_at || session?.updated_at;
  const ts = at ? Date.parse(at) : NaN;
  if (!Number.isFinite(ts)) return undefined;
  if (compact) return when(at, now) || undefined;
  if (now - ts < 45_000) return t("assistant-tasks.handoff_active_now");
  const words = when(at, now);
  return words ? t("assistant-tasks.handoff_last_active", { when: words }) : undefined;
}

export interface ProgressAgentIdentityInput {
  session?: Session;
  machineId?: string;
  agentKind?: string;
  launcher?: string;
  preset?: string;
  presetDisplayName?: string;
  rolesEnabled: boolean;
  manager?: string;
  machines: Machine[];
  fallbackAt?: string;
  hasAgent: boolean;
}

export interface ProgressAgentIdentity {
  avatarSession: CodingAgentAvatarSession;
  showAvatar: boolean;
  binding: string;
  srOnlyAgent?: string;
  machine?: Machine;
  deviceName: string;
  deviceOffline: boolean;
  timeText?: string;
}

/** Resolves the avatar session, role/engine chip, device label, and last-active text for a progress row, matching HandoffCard. */
export function useProgressAgentIdentity({
  session,
  machineId: rawMachineId,
  agentKind,
  launcher,
  preset,
  presetDisplayName,
  rolesEnabled,
  manager,
  machines,
  fallbackAt,
  hasAgent,
}: ProgressAgentIdentityInput): ProgressAgentIdentity {
  const launcherKind = launcher && markId(launcher);
  const knownKind = agentKind && agentKind !== "unknown"
    ? agentKind
    : launcherKind && (isMarked(launcherKind) || launcherKind === "omp")
      ? launcherKind
      : undefined;
  const runningAgent = session && sessionAgent(session);
  const hasRunningAgent = Boolean(runningAgent && (runningAgent.agent || runningAgent.label || !knownKind));
  const recordedEngine = hasRunningAgent
    ? runningAgent!.agent
    : knownKind && providerAgent(knownKind, launcher);
  const role = useCollaborationRole(rolesEnabled && Boolean(preset), {
    handle: preset,
    presetDisplayName,
    engine: recordedEngine,
  }, manager);
  const engine = rolesEnabled ? role.engine : recordedEngine;
  const executionAgent = hasRunningAgent || engine ? collaborationAgentName(engine ?? "", runningAgent?.label) : undefined;
  const targetAgent = recordedEngine ?? engine ?? "";
  const avatarSession: CodingAgentAvatarSession = session ?? { agent: targetAgent, launcher };
  const parts = avatarParts.useModule();
  const avatarIdentity = parts?.resolveCodingAgentAvatar(avatarSession);
  const avatarAgent = sessionAgent(avatarSession);
  const hasBrandMark = Boolean(avatarIdentity ? avatarIdentity.mark : isMarked(markId(avatarAgent.agent, avatarAgent.label)));
  const roleChip = rolesEnabled && role.name ? roleMention(role.name) : undefined;
  const binding = hasBrandMark && roleChip ? roleChip : [roleChip, executionAgent].filter(Boolean).join(" · ");
  const srOnlyAgent = hasBrandMark && roleChip && executionAgent ? executionAgent : undefined;

  const machineId = (session ? executionMachineId(session) : "") || rawMachineId || "";
  const machine = machineId ? machines.find((m) => m.id === machineId) : undefined;
  const deviceName = machineId ? machineWithHub(machineId, machines) : "";
  const deviceOffline = machine?.online === false;
  const phone = useMedia(PHONE);
  const active = progressLastActive(session, Date.now(), phone)
    ?? (fallbackAt ? progressLastActive({ updated_at: fallbackAt }, Date.now(), phone) : undefined);
  const timeText = hasAgent ? (active ?? t("assistant-tasks.handoff_not_active")) : undefined;
  const showAvatar = Boolean(session || targetAgent || agentKind || launcher || preset);

  return {
    avatarSession,
    showAvatar,
    binding,
    srOnlyAgent,
    machine,
    deviceName,
    deviceOffline,
    timeText,
  };
}

/** Compact horizontal metadata strip matching HandoffCard's second line: engine/role chip + monitor/device + last active. */
export function ProgressAgentMetaLine({
  binding,
  srOnlyAgent,
  rolesEnabled,
  deviceName,
  deviceOffline,
  rerouteFrom,
  rerouteReason,
  timeText,
}: {
  binding: string;
  srOnlyAgent?: string;
  rolesEnabled?: boolean;
  deviceName: string;
  deviceOffline: boolean;
  rerouteFrom?: string;
  rerouteReason?: string;
  timeText?: string;
}) {
  if (!binding && !deviceName && !timeText) return null;
  const rerouteBadge = rerouteFrom ? t("assistant-tasks.handoff_device_rerouted", { from: rerouteFrom }) : undefined;
  const deviceTitle = [
    deviceName,
    rerouteReason || rerouteBadge,
    deviceOffline ? t("assistant-tasks.handoff_device_offline") : undefined,
  ].filter(Boolean).join(" · ");
  return (
    <span data-task-agent-meta className="mt-0.5 flex min-w-0 flex-nowrap items-center gap-x-1.5 overflow-hidden text-label leading-4 text-ink-2">
      {binding && (
        <>
          <span
            data-task-binding
            data-role-activity-binding={rolesEnabled || undefined}
            title={binding}
            className={cx(ROLE_ACTIVITY_CHIP, "shrink-0")}
          >
            {binding}
          </span>
          {srOnlyAgent && <span className="sr-only">{srOnlyAgent}</span>}
        </>
      )}
      {deviceName && (
        <span
          data-task-device
          data-task-device-offline={deviceOffline || undefined}
          data-task-device-rerouted={Boolean(rerouteBadge) || undefined}
          title={deviceTitle}
          className="inline-flex min-w-0 shrink items-center gap-1"
        >
          <Icon name="monitor" size={12} stroke={2} className="shrink-0 text-ink-3" />
          <span className="min-w-0 truncate">{deviceName}</span>
          {rerouteBadge && (
            <>
              <span aria-hidden className="shrink-0 text-ink-3">·</span>
              <span data-task-reroute className="min-w-0 truncate text-ink-3">{rerouteBadge}</span>
            </>
          )}
          {deviceOffline && (
            <>
              <span aria-hidden className="shrink-0 text-ink-3">·</span>
              <span className="shrink-0 text-ink-3">{t("assistant-tasks.handoff_device_offline")}</span>
            </>
          )}
        </span>
      )}
      {timeText && (
        <span
          data-task-time
          title={timeText}
          className="shrink-0 text-ink-3 tabular-nums max-[420px]:hidden"
        >
          {timeText}
        </span>
      )}
    </span>
  );
}
