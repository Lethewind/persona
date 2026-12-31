/**
 * Shared 28vp Agent avatar + status corner badge and compact metadata strip
 * (engine/role chip + monitor icon/machine name + offline indicator + relative active time)
 * for HarmonyOS chat handoff cards and Progress tray rows, aligned with Web HandoffCard (#51695).
 */
import { LengthMetrics } from '@kit.ArkUI';
import { agentBrand, agentBrandColor } from '../design/AgentBrand';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import type {
  ProgressActivityTimeStrings,
  ProgressAgentMeta,
  ProgressAvatarStatus,
  ProgressMachineInfo
} from '../core/ProgressAgentMeta';
import {
  firstValidIsoTimestamp,
  formatProgressMetaAccessibility,
  resolveProgressAgentMeta,
  selectPrimaryTodoAgent,
  trayRowUsesHandoffStyle
} from '../core/ProgressAgentMeta';
import type { DispatchBinding, DispatchLink } from '../core/AssistantDispatch';
import { decodePlanDispatchBinding } from '../core/AssistantDispatch';
import type { AssistantFeedModel } from '../models/AssistantFeed';
import type { TaskTrayRow } from '../models/AssistantTrays';
import type { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { NeedsYouPulseDot, SessionWorkingDot, WorkingArcSpinner } from './StatusMotionMarks';

export function progressActivityTimeStrings(): ProgressActivityTimeStrings {
  return {
    activeNow: tr('handoff_active_now'),
    lastActiveTemplate: tr('handoff_last_active'),
    notActive: tr('handoff_not_active'),
    justNow: tr('agent_time_just_now'),
    minuteSuffix: tr('agent_time_minute_suffix'),
    hourSuffix: tr('agent_time_hour_suffix'),
    daySuffix: tr('agent_time_day_suffix')
  };
}

export function lookupProgressMachine(model: ClientModel | undefined, id: string): ProgressMachineInfo | undefined {
  const cleanId = (id || '').trim();
  if (!cleanId || !model) return undefined;
  const list = Array.isArray(model.machines) ? model.machines : [];
  const profileId = model.profile?.id || '';
  const manager = model.profile?.manager || '';
  const found = list.find((item: ResourceRow): boolean =>
    item.id === cleanId &&
    (!item.group || !profileId || item.group === profileId) &&
    (!item.manager || !manager || item.manager === manager)
  ) || list.find((item: ResourceRow): boolean => item.id === cleanId);
  if (found) {
    const raw = typeof found.readData === 'function' ? found.readData() : (typeof found.data === 'function' ? found.data() : {});
    const hasOnline = Wire.has(raw, 'online');
    return {
      id: cleanId,
      title: found.title || (typeof model.machineName === 'function' ? model.machineName(cleanId) : '') || cleanId,
      online: hasOnline ? Wire.bool(raw, 'online', true) : undefined
    };
  }
  const fallbackTitle = typeof model.machineName === 'function' ? model.machineName(cleanId) : '';
  return { id: cleanId, title: fallbackTitle || cleanId };
}

function findPlannedTaskForTodo(feed: AssistantFeedModel | undefined, todoId: string, planId: string): Record<string, Object> | undefined {
  if (!feed || !todoId || !feed.plans) return undefined;
  const plans = feed.plans as Record<string, Object>;
  const checkPlan = (rawPlan: Object | undefined): Record<string, Object> | undefined => {
    const plan = Wire.record(rawPlan);
    if (Wire.text(plan, 'state') === 'dismissed') return undefined;
    for (const task of Wire.rows(plan, 'tasks')) {
      if (Wire.text(task, 'todo_id') === todoId) return task;
    }
    return undefined;
  };
  if (planId) {
    const hit = checkPlan(plans[planId]);
    if (hit) return hit;
  }
  const keys = Object.keys(plans);
  for (let i = 0; i < keys.length; i++) {
    const hit = checkPlan(plans[keys[i]]);
    if (hit) return hit;
  }
  return undefined;
}

function findSessionForLink(
  model: ClientModel | undefined,
  feed: AssistantFeedModel | undefined,
  machineId: string,
  sessionId: string
): ResourceRow | undefined {
  if (!model || !machineId || !sessionId || !Array.isArray(model.sessions)) return undefined;
  const owner = feed?.owner || model.profile?.manager || '';
  const group = model.profile?.id || '';
  return model.sessions.find((row: ResourceRow): boolean =>
    row.machine === machineId &&
    (row.session || row.id) === sessionId &&
    (!row.group || !group || row.group === group) &&
    (!row.manager || !owner || row.manager === owner)
  );
}

/**
 * Resolves Agent avatar + metadata for a Progress tray row (either a running `todo` or an independent `agent`).
 * Returns `undefined` when the row is outside the Progress bucket, non-agent (mail/message/plan/question),
 * finished/failed/cancelled, or carries no Agent identity.
 */
export function resolveTrayRowAgentMeta(
  model: ClientModel | undefined,
  feed: AssistantFeedModel | undefined,
  entry: TaskTrayRow,
  nowMs: number,
  compactTime: boolean
): ProgressAgentMeta | undefined {
  if (entry.bucket !== 'progress' || (entry.kind !== 'todo' && entry.kind !== 'agent')) return undefined;
  if (!trayRowUsesHandoffStyle(entry.bucket, entry.kind, entry.status, true)) return undefined;
  const timeStrings = progressActivityTimeStrings();
  const machineLookup = (id: string): ProgressMachineInfo | undefined => lookupProgressMachine(model, id);

  if (entry.kind === 'agent') {
    const sessionRow = entry.resource;
    const sessionData = sessionRow
      ? (typeof sessionRow.readData === 'function' ? sessionRow.readData() : sessionRow.data())
      : entry.data;
    const meta = resolveProgressAgentMeta({
      session: sessionData,
      sessionMachineId: sessionRow?.machine || Wire.text(entry.data, 'machine_id'),
      sessionState: sessionRow?.state || entry.status || 'working',
      rolesEnabled: false,
      machineLookup,
      fallbackAt: firstValidIsoTimestamp([
        Wire.text(sessionData, 'activity_at'),
        Wire.text(sessionData, 'updated_at'),
        Wire.text(sessionData, 'state_since')
      ]),
      hasAgent: true,
      nowMs,
      compactTime,
      statusHint: entry.status || 'working',
      timeStrings
    });
    return trayRowUsesHandoffStyle(entry.bucket, entry.kind, entry.status, meta.showAvatar) ? meta : undefined;
  }

  const todo = entry.data;
  const primaryAgent = selectPrimaryTodoAgent(todo);
  const link: DispatchLink | undefined = primaryAgent
    ? {
        machineId: Wire.text(primaryAgent, 'machine_id'),
        sessionId: Wire.text(primaryAgent, 'session_id'),
        agent: Wire.text(primaryAgent, 'agent')
      }
    : undefined;
  const sessionRow = link && link.machineId && link.sessionId
    ? findSessionForLink(model, feed, link.machineId, link.sessionId)
    : undefined;
  const sessionData = sessionRow
    ? (typeof sessionRow.readData === 'function' ? sessionRow.readData() : sessionRow.data())
    : undefined;
  const planned = findPlannedTaskForTodo(feed, entry.id, Wire.text(todo, 'plan_id'));
  const binding: DispatchBinding | undefined = planned ? decodePlanDispatchBinding(planned) : undefined;
  const placement = planned ? Wire.object(planned, 'placement') : {};
  const plannedMachine = Wire.text(placement, 'choice') || Wire.text(placement, 'target') || Wire.text(planned || {}, 'machine');
  const hasAgent = Boolean(sessionRow || (link && link.sessionId));
  const fallbackAt = hasAgent
    ? firstValidIsoTimestamp([
        Wire.text(todo, 'done_at'),
        primaryAgent ? Wire.text(primaryAgent, 'released_at') : '',
        Wire.text(todo, 'updated_at'),
        primaryAgent ? Wire.text(primaryAgent, 'linked_at') : ''
      ])
    : '';
  const meta = resolveProgressAgentMeta({
    session: sessionData,
    sessionMachineId: sessionRow?.machine || '',
    sessionState: sessionRow?.state || '',
    link,
    binding,
    plannedMachineId: plannedMachine,
    rolesEnabled: model?.collaborationRolesEnabled === true,
    catalog: model?.collaborationRoleCatalog ?? null,
    machineLookup,
    fallbackAt,
    hasAgent,
    nowMs,
    compactTime,
    statusHint: entry.status,
    timeStrings
  });
  return trayRowUsesHandoffStyle(entry.bucket, entry.kind, entry.status, meta.showAvatar) ? meta : undefined;
}

export function formatTrayRowA11y(
  entry: TaskTrayRow,
  detail: string,
  note: string,
  meta: ProgressAgentMeta | undefined
): string {
  const metaText = meta ? formatProgressMetaAccessibility(meta, tr('offline')) : '';
  return [entry.title, metaText, detail, note].filter((v: string): boolean => !!v).join('、');
}

export function formatDirectStartA11y(
  title: string | undefined,
  binding: string | undefined,
  status: string | undefined,
  meta: ProgressAgentMeta | undefined
): string {
  const metaText = meta ? formatProgressMetaAccessibility(meta, tr('offline')) : binding;
  return [title, metaText, status].filter((line: string | undefined): boolean => !!line).join(' · ');
}

function avatarBadgeTint(status: ProgressAvatarStatus): ResourceColor {
  switch (status) {
    case 'error': return Colors.danger;
    case 'needs_you': return Colors.needs;
    case 'done': return Colors.positive;
    case 'offline': return Colors.switcherOffline;
    case 'idle': return Colors.secondary;
    default: return Colors.working;
  }
}

/**
 * 28vp Agent avatar container with bottom-right live status badge, matching Web's
 * `CodingAgentAvatar` (`size={28} ring="surface"`).
 */
@ComponentV2
export struct HandoffAgentAvatar {
  @Require @Param meta: ProgressAgentMeta;
  @Param surface: ResourceColor = Colors.surface;
  @Param active: boolean = true;

  @Computed get brandIcon(): Resource | undefined {
    return this.meta.brandKey ? agentBrand(this.meta.brandKey) : undefined;
  }

  @Computed get brandTint(): ResourceColor {
    return this.meta.brandKey ? agentBrandColor(this.meta.brandKey) : Colors.secondary;
  }

  @Computed get badgeTint(): ResourceColor {
    return avatarBadgeTint(this.meta.avatarStatus);
  }

  build() {
    Stack({ alignContent: Alignment.BottomEnd }) {
      Stack({ alignContent: Alignment.Center }) {
        if (this.brandIcon) {
          Image(this.brandIcon)
            .width(16)
            .height(16)
            .objectFit(ImageFit.Contain)
            .fillColor(this.brandTint)
        } else if (this.meta.brandGlyph && this.meta.brandGlyph !== '?') {
          Text(this.meta.brandGlyph)
            .fontSize('13vp')
            .minFontScale(1)
            .maxFontScale(1)
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
        } else {
          SymbolGlyph(Symbols.agent)
            .fontSize('14vp')
            .fontColor([Colors.secondary])
        }
      }
      .width(28)
      .height(28)
      .backgroundColor(Colors.subtle)
      .borderRadius(14)
      .opacity(this.meta.hasLiveSession ? 1 : 0.75)

      if (this.meta.avatarStatus === 'starting') {
        WorkingArcSpinner({
          diameter: 10,
          tint: this.badgeTint,
          surface: this.surface,
          showCoreDot: false,
          active: this.active
        }).offset({ x: 2, y: 2 })
      } else if (this.meta.avatarStatus === 'working') {
        SessionWorkingDot({
          diameter: 10,
          tint: this.badgeTint,
          surface: this.surface,
          active: this.active
        }).offset({ x: 2, y: 2 })
      } else if (this.meta.avatarStatus === 'needs_you') {
        NeedsYouPulseDot({
          dotSize: 8,
          tint: this.badgeTint,
          surface: this.surface,
          bordered: true
        }).offset({ x: 3, y: 3 })
      } else if (this.meta.avatarStatus === 'done') {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph($r('sys.symbol.checkmark_circle_fill'))
            .fontSize('11vp')
            .fontColor([Colors.positive])
        }
        .width(12)
        .height(12)
        .backgroundColor(this.surface)
        .borderRadius(6)
        .offset({ x: 2, y: 2 })
      } else {
        Circle()
          .width(10)
          .height(10)
          .fill(this.badgeTint)
          .stroke(this.surface)
          .strokeWidth(1.8)
          .offset({ x: 1, y: 1 })
      }
    }
    .width(28)
    .height(28)
    .flexShrink(0)
    .accessibilityLevel('no-hide-descendants')
  }
}

/**
 * Compact metadata strip beneath the title: engine/role capsule + computer icon + machine name
 * (with `· Offline` when offline) + relative active time.
 */
@ComponentV2
export struct HandoffAgentMetaStrip {
  @Require @Param meta: ProgressAgentMeta;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed get hasAnyMeta(): boolean {
    return Boolean(this.meta.bindingChip || this.meta.deviceName || this.meta.timeText);
  }

  @Computed get isCompact(): boolean {
    return this.compact || this.env.isCompactSlab;
  }

  build() {
    if (this.hasAnyMeta) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(3) }
      }) {
        if (this.meta.bindingChip) {
          Text(this.meta.bindingChip)
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .padding({ left: 6, right: 6, top: 1, bottom: 1 })
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusBadge)
            .flexShrink(0)
        }
        if (this.meta.deviceName) {
          Row({ space: 3 }) {
            SymbolGlyph(Symbols.machine)
              .fontSize(Tokens.interfaceFontVp(11, this.env.fontScale))
              .fontColor([Colors.tertiary])
              .flexShrink(0)
              .accessibilityLevel('no')
            Text(this.meta.deviceName)
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .flexShrink(1)
              .constraintSize({ minWidth: 0 })
            if (this.meta.deviceOffline) {
              Text('·')
                .fontSize(Tokens.typeSize('label', this.isCompact))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(Colors.tertiary)
                .maxLines(1)
                .flexShrink(0)
              Text(tr('offline'))
                .fontSize(Tokens.typeSize('label', this.isCompact))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(Colors.tertiary)
                .maxLines(1)
                .flexShrink(0)
            }
          }
          .alignItems(VerticalAlign.Center)
          .constraintSize({ maxWidth: '100%' })
          .flexShrink(1)
        }
        if (this.meta.timeText) {
          Text(this.meta.timeText)
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.tertiary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .flexShrink(0)
        }
      }
      .width('100%')
      .margin({ top: 1 })
    }
  }
}
