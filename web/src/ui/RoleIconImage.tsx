import type { TodoAgent } from "../lib/todos";
import type { Session, StatusMarkState } from "../lib/types";
import { t } from "../i18n";
import {
  normalizeRoleSlot,
  SLOT_TO_RPG_ROLE,
  useRoleIconSrc,
  type RoleIconId,
  type RoleIconSlot,
} from "../lib/role-icons";
import { cx } from "./atoms";
import { Icon } from "./icons";
import { PersonaProgressOrbit, StatusMark } from "./StatusMark";

const ROLE_SLOT_LABEL_KEY: Record<RoleIconSlot, Parameters<typeof t>[0]> = {
  main_chat: "settings-labs.rpg_role_wizard",
  direction_lead: "settings-labs.rpg_role_wraith",
  task_leader: "settings-labs.rpg_role_orc",
  worker: "settings-labs.rpg_role_goblin",
  subagent: "settings-labs.rpg_role_skeleton",
  supervision: "settings-labs.rpg_role_watcher_eye",
  scheduled_task: "settings-labs.rpg_role_courier",
};

export function rpgRoleLabel(role: RoleIconId): string {
  return t(ROLE_SLOT_LABEL_KEY[normalizeRoleSlot(role)]);
}

export interface RpgRoleStatusBadge {
  result?: boolean;
  state?: StatusMarkState;
  awaiting?: boolean;
  finished?: boolean;
  waiting?: boolean;
  background?: boolean;
  title?: string;
}

export function RpgRoleIcon({
  role,
  size = 16,
  className,
  title,
  decorative = false,
  slot: framed = false,
  orbit = false,
  orbitBackground = false,
  status,
}: {
  role: RoleIconId;
  size?: number;
  className?: string;
  title?: string;
  decorative?: boolean;
  /** Wrap in a 20×20 centered slot with optional concentric working orbit and compact corner status badge. */
  slot?: boolean;
  orbit?: boolean;
  /** Render the concentric orbit as a calm neutral breathing ring for background-only work. */
  orbitBackground?: boolean;
  status?: RpgRoleStatusBadge;
}) {
  const roleSlot = normalizeRoleSlot(role);
  const rpgRole = SLOT_TO_RPG_ROLE[roleSlot];
  const src = useRoleIconSrc(roleSlot);
  const label = title ?? rpgRoleLabel(roleSlot);
  const framePadding = size <= 16 || size >= 24 ? "p-[1px]" : "p-[1.5px]";
  const img = (
    <img
      src={src}
      width={size}
      height={size}
      alt={decorative ? "" : label}
      aria-hidden={decorative || undefined}
      title={label}
      decoding="async"
      draggable={false}
      data-rpg-role={rpgRole}
      data-role-slot={roleSlot}
      style={{ width: size, height: size, imageRendering: "auto" }}
      className={cx(
        "box-border inline-block shrink-0 select-none rounded-tile bg-ink/[0.03] object-contain dark:bg-ink/[0.07] dark:ring-1 dark:ring-inset dark:ring-line/70",
        framePadding,
        className,
      )}
    />
  );
  if (!framed && !orbit && !status) return img;
  const resultLabel = status?.result ? t("sidebar.unseen_result") : "";
  return (
    <span className="relative inline-flex size-5 shrink-0 items-center justify-center">
      {img}
      {orbit && <PersonaProgressOrbit shape="tile" size={size <= 18 ? 22 : 24} background={orbitBackground} />}
      {status?.result ? (
        <span className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-canvas p-px">
          <span data-unseen-result="" role="img" aria-label={resultLabel} title={resultLabel} className="inline-flex shrink-0 text-[var(--status-unread)]">
            <Icon name="check" size={11} stroke={2.4} />
          </span>
        </span>
      ) : status?.state ? (
        <span className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-canvas p-px">
          <StatusMark state={status.state} size="sm" awaiting={status.awaiting} finished={status.finished} waiting={status.waiting} background={status.background} title={status.title} />
        </span>
      ) : null}
    </span>
  );
}

export function isTaskLeaderSession(session?: Partial<Session>): boolean {
  return session?.space_role === "leader" || (session?.children?.workers ?? 0) > 0;
}

export function isSubagentSession(session?: Partial<Session>, spawned = false): boolean {
  if (!session || isTaskLeaderSession(session) || session.space_role === "worker" || session.folded_as) return false;
  return Boolean(session.is_subagent || session.subagent_origin || session.folded_under || session.parent_session_id || spawned);
}

export function sessionRpgRole(session?: Partial<Session>, spawned = false): "orc" | "goblin" | "skeleton" {
  if (isTaskLeaderSession(session)) return "orc";
  return isSubagentSession(session, spawned) ? "skeleton" : "goblin";
}

export function taskRpgRole(lead?: Partial<Session>, agents?: readonly TodoAgent[], hasSubtasks = false): "orc" | "goblin" {
  const delegated = agents?.some((a) => a.session_id && !a.released_at && a.source === "space");
  return isTaskLeaderSession(lead) || hasSubtasks || delegated ? "orc" : "goblin";
}
