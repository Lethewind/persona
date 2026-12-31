import {
  directionAttentionCount,
  directionDeferredCount,
  directionDeferredTitles,
  directionHasChildren,
  DirectionAgentLine,
  DirectionAgentNode,
  DirectionFiledSession,
  DirectionNode,
  DirectionTaskNode,
  directionTaskAgents,
  directionTaskLeadAgent,
  directionTaskSingleAgent,
  directionTaskStateLabelKey,
  directionTaskStateTone,
  resolveFiledSessionStanding,
  sortFiledSessions
} from '../core/Directions';
import { matchesConversationPin } from '../core/ConversationPins';
import type { ConversationPin } from '../core/ConversationPins';
import { directionBranchRunLabelKey, resolveDirectionBranchRunKind } from '../core/SidebarChatStatus';
import type { DirectionBranchRunKind } from '../core/SidebarChatStatus';
import { BackgroundPulseMark } from '../design/BackgroundPulseMark';
import { Colors } from '../design/Colors';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { DisclosureChevron } from './Disclosure';
import { WorkingArcSpinner } from './StatusMotionMarks';

interface DirectionBranchTaskData {
  readonly task: DirectionTaskNode;
  readonly agents: DirectionAgentLine[];
}

@ComponentV2
export struct DirectionBranchControl {
  @Param node?: DirectionNode = undefined;
  @Param expanded: boolean = false;
  @Param excludePinned: readonly ConversationPin[] = [];
  @Event onToggle: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private hasVisibleChildren(): boolean {
    return directionHasChildren(this.node);
  }

  build() {
    if (this.hasVisibleChildren()) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        DisclosureChevron({
          open: this.expanded,
          tint: Colors.secondary,
          chevronSize: Tokens.cappedFontVp('label', this.env.fontScale, this.env.isCompactSlab)
        })
      }
      .width(32)
      .height(Tokens.controlTouch)
      .responseRegion({ x: -6, y: 0, width: 44, height: Tokens.controlTouch })
      .padding(0)
      .backgroundColor(Color.Transparent)
      .accessibilityText([this.node?.name || tr(this.node?.secretary ? 'main_chat' : 'phone_new_chat_title'),
        tr(this.expanded ? 'agent_collapse' : 'agent_expand')].join(' · '))
      .accessibilityStateDescription(tr(this.expanded ? 'work_expanded' : 'work_collapsed'))
      .onClick(() => { Haptics.selection(); this.onToggle(); })
      .id('direction.branch.toggle.' + (this.node?.id || 'main'))
    }
  }
}

@ComponentV2
export struct DirectionBranchStatus {
  @Param node?: DirectionNode = undefined;
  @Param running: boolean = false;
  @Param runKind?: DirectionBranchRunKind = undefined;
  @Param attentionCount: number = -1;

  @Computed get effectiveRunKind(): DirectionBranchRunKind {
    return resolveDirectionBranchRunKind(this.runKind, this.running, this.node?.running === true);
  }

  @Computed get attention(): number {
    if (this.attentionCount >= 0) return this.attentionCount;
    return this.node ? directionAttentionCount(this.node) : 0;
  }

  @Computed get verifyCount(): number {
    return this.node?.counts.user_check || 0;
  }

  @Computed get deferredCount(): number {
    return this.node ? directionDeferredCount(this.node) : 0;
  }

  @Computed get deferredTitles(): string[] {
    return this.node ? directionDeferredTitles(this.node) : [];
  }

  private deferredWords(): string {
    const count = tr('directions_count_deferred').replace('{count}', String(this.deferredCount));
    return this.deferredTitles.length > 0 ? count + ' · ' + this.deferredTitles.join(' · ') : count;
  }

  build() {
    if (this.effectiveRunKind !== 'none' || this.attention > 0 || this.verifyCount > 0 || this.deferredCount > 0) {
      Row({ space: Tokens.spaceXs }) {
        if (this.effectiveRunKind === 'foreground') {
          Row() {
            WorkingArcSpinner({ diameter: Tokens.inset, tint: Colors.working, surface: Color.Transparent })
          }
          .accessibilityGroup(true)
          .accessibilityText(tr(directionBranchRunLabelKey('foreground')))
          .id('direction.branch.running.' + (this.node?.id || 'main'))
        } else if (this.effectiveRunKind === 'background_working') {
          Row() {
            BackgroundPulseMark({ markSize: Tokens.inset, tint: Colors.secondary })
          }
          .accessibilityGroup(true)
          .accessibilityText(tr(directionBranchRunLabelKey('background_working')))
          .id('direction.branch.running.' + (this.node?.id || 'main'))
        } else if (this.effectiveRunKind === 'background_waiting') {
          Row() {
            SymbolGlyph(Symbols.waiting)
              .fontSize(String(Tokens.inset) + 'vp')
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
          }
          .accessibilityGroup(true)
          .accessibilityText(tr(directionBranchRunLabelKey('background_waiting')))
          .id('direction.branch.running.' + (this.node?.id || 'main'))
        }
        if (this.attention > 0) {
          PersonaStatusPill({
            tone: 'needs',
            label: String(this.attention),
            showDot: true
          })
          .accessibilityGroup(true)
          .accessibilityText(this.attention === 1 ? tr('directions_count_needs_you_one') :
            tr('directions_count_needs_you').replace('{count}', String(this.attention)))
          .id('direction.branch.attention.' + (this.node?.id || 'main'))
        }
        if (this.verifyCount > 0) {
          PersonaStatusPill({
            tone: 'neutral',
            label: String(this.verifyCount),
            symbol: Symbols.check
          })
          .accessibilityGroup(true)
          .accessibilityText(tr('session_brief_accept_count').replace('{count}', String(this.verifyCount)))
          .id('direction.branch.verify.' + (this.node?.id || 'main'))
        }
        if (this.deferredCount > 0) {
          PersonaStatusPill({
            tone: 'neutral',
            label: String(this.deferredCount),
            symbol: Symbols.waiting
          })
          .accessibilityGroup(true)
          .accessibilityText(this.deferredWords())
          .id('direction.branch.deferred.' + (this.node?.id || 'main'))
        }
      }
    }
  }
}

@ComponentV2
struct DirectionBranchAgentRow {
  @Require @Param sessionId: string;
  @Param title: string = '';
  @Param stateKey: string = '';
  @Param tone: 'needs' | 'working' | 'unread' | 'neutral' = 'neutral';
  @Param depth: number = 0;
  @Event onOpen: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceS }) {
        if (this.tone === 'working') {
          WorkingArcSpinner({ diameter: Tokens.inset, tint: Colors.working, surface: Color.Transparent })
        } else {
          SymbolGlyph(Symbols.agent)
            .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
            .fontColor([this.tone === 'needs' ? Colors.needs : this.tone === 'unread' ? Colors.unread : Colors.secondary])
            .accessibilityLevel('no')
        }
        Column({ space: Tokens.spaceXxs }) {
          Text(this.title || tr('agent_untitled'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.stateKey) {
            Text(tr(this.stateKey))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(this.tone === 'needs' ? Colors.needs : this.tone === 'working' ? Colors.working : Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }
        .alignItems(HorizontalAlign.Start)
        .layoutWeight(1)
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlTouch })
      .padding({ left: Math.min(this.depth, 3) * Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    }
    .layoutWeight(1)
    .padding(0)
    .backgroundColor(Color.Transparent)
    .accessibilityText([this.title || tr('agent_untitled'), this.stateKey ? tr(this.stateKey) : ''].filter(
      (word: string) => word.length > 0).join(' · '))
    .onClick(() => this.onOpen())
    .id('direction.branch.agent.' + this.sessionId)
  }
}

@ComponentV2
struct DirectionBranchTask {
  @Require @Param binding: BoundRow<DirectionBranchTaskData>;
  @Param singleAgentShortcut: boolean = false;
  @Event onOpenSession: (machineId: string, sessionId: string, title: string, assistant: boolean) => void = () => {};
  @Event onOpenTask: (taskId: string, title: string) => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private expanded: boolean = false;
  @Local private agents: BoundRow<DirectionAgentLine>[] = [];

  @Computed get task(): DirectionTaskNode { return this.binding.value.task; }
  @Computed get agentLines(): DirectionAgentLine[] { return this.binding.value.agents; }
  @Computed get single(): DirectionAgentNode | undefined {
    return directionTaskSingleAgent(this.agentLines);
  }
  @Computed get leadAgent(): DirectionAgentNode | undefined {
    return directionTaskLeadAgent(this.agentLines);
  }
  @Computed get title(): string { return this.task.title || tr('directions_untitled_todo'); }

  aboutToAppear(): void { this.syncAgents(); }

  @Monitor('agentLines')
  syncAgents(): void {
    this.agents = reconcileBoundRows(this.agents, this.agentLines,
      (line: DirectionAgentLine) => line.node.machine_id + '/' + line.node.session_id, this, this, '', '');
  }

  private openTask(backingTask: boolean = false): void {
    if (!backingTask) {
      const lead = this.leadAgent;
      if (lead && this.task.state !== 'review') {
        this.onOpenSession(lead.machine_id, lead.session_id, lead.title, false);
        return;
      }
    }
    this.onOpenTask(this.task.id, this.title);
  }

  private openSingle(): void {
    const agent = this.single;
    if (agent) this.onOpenSession(agent.machine_id, agent.session_id, agent.title, false);
  }

  private agentTone(state: string): 'needs' | 'working' | 'unread' | 'neutral' {
    if (state === 'needs_you' || state === 'blocked') return 'needs';
    if (state === 'working' || state === 'running') return 'working';
    if (state === 'unread') return 'unread';
    return 'neutral';
  }

  private agentStateKey(state: string): string {
    const tone = this.agentTone(state);
    if (tone === 'needs') return 'needs_you';
    if (tone === 'working') return 'working';
    if (tone === 'unread') return 'agent_group_unread';
    return state === 'idle' || state === 'offline' ? state : '';
  }

  @Builder private action(opensTask: boolean) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      SymbolGlyph(opensTask ? Symbols.document : Symbols.persona)
        .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
        .fontColor([Colors.link])
        .accessibilityLevel('no')
    }
    .width(Tokens.controlTouch)
    .height(Tokens.controlTouch)
    .padding(0)
    .backgroundColor(Color.Transparent)
    .accessibilityText(tr(opensTask ? 'topics_open_todo' : 'assistant_feed_open_agent') + ' · ' + this.title)
    .onClick(() => { if (opensTask) this.openTask(true); else this.openSingle(); })
    .id((opensTask ? 'direction.branch.backing.task.' : 'direction.branch.task.agent.') + this.task.id)
  }

  build() {
    Column() {
      if (this.singleAgentShortcut && this.single) {
        Row() {
          DirectionBranchAgentRow({
            sessionId: this.single.session_id,
            title: this.single.title,
            stateKey: this.agentStateKey(this.task.state === 'needs_you' ? this.task.state : this.single.state),
            tone: this.agentTone(this.task.state === 'needs_you' ? this.task.state : this.single.state),
            onOpen: () => this.openSingle()
          })
          this.action(true)
        }
        .width('100%')
      } else {
        Row() {
          if (!this.single && this.agents.length > 0) {
            Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
              DisclosureChevron({
                open: this.expanded, tint: Colors.secondary,
                chevronSize: Tokens.cappedFontVp('label', this.env.fontScale, this.env.isCompactSlab)
              })
            }
            .width(Tokens.controlTouch)
            .height(Tokens.controlTouch)
            .padding(0)
            .backgroundColor(Color.Transparent)
            .accessibilityText([tr(this.expanded ? 'agent_collapse' : 'agent_expand'), this.title].join(' · '))
            .accessibilityStateDescription(tr(this.expanded ? 'work_expanded' : 'work_collapsed'))
            .onClick(() => { Haptics.selection(); this.expanded = !this.expanded; })
            .id('direction.branch.task.toggle.' + this.task.id)
          }
          Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph(Symbols.document)
                .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                .fontColor([Colors.secondary])
                .accessibilityLevel('no')
              Column({ space: Tokens.spaceXxs }) {
                Text(this.title)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .maxLines(2)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                PersonaStatusPill({
                  tone: directionTaskStateTone(this.task.state),
                  label: tr(directionTaskStateLabelKey(this.task.state))
                })
              }
              .alignItems(HorizontalAlign.Start)
              .layoutWeight(1)
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlTouch })
            .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
          }
          .layoutWeight(1)
          .padding(0)
          .backgroundColor(Color.Transparent)
          .accessibilityText([this.title, tr(directionTaskStateLabelKey(this.task.state))].join(' · '))
          .onClick(() => this.openTask())
          .id('direction.branch.task.' + this.task.id)
          if (this.single) {
            this.action(false)
          }
        }
        .width('100%')
        if (this.expanded && !this.single) {
          Column() {
            ForEach(this.agents, (row: BoundRow<DirectionAgentLine>) => {
              Row() {
                DirectionBranchAgentRow({
                  sessionId: row.value.node.session_id,
                  title: row.value.node.title,
                  tone: this.agentTone(row.value.node.state),
                  stateKey: this.agentStateKey(row.value.node.state),
                  depth: row.value.depth,
                  onOpen: () => this.onOpenSession(row.value.node.machine_id, row.value.node.session_id, row.value.node.title, false)
                })
              }
              .width('100%')
            }, (row: BoundRow<DirectionAgentLine>) => row.key)
          }
          .width('100%')
          .padding({ left: Tokens.spaceL })
        }
      }
    }
    .width('100%')
  }
}

@ComponentV2
export struct DirectionBranchContents {
  @Param node?: DirectionNode = undefined;
  @Param singleAgentShortcut: boolean = false;
  @Param excludePinned: readonly ConversationPin[] = [];
  @Event onOpenSession: (machineId: string, sessionId: string, title: string, assistant: boolean) => void = () => {};
  @Event onOpenTask: (taskId: string, title: string) => void = () => {};
  @Local private tasks: BoundRow<DirectionBranchTaskData>[] = [];
  @Local private sessions: BoundRow<DirectionFiledSession>[] = [];
  private homeId: string = '';

  aboutToAppear(): void { this.syncRows(); }

  @Monitor('node', 'excludePinned')
  syncRows(): void {
    const home = this.node?.id || '';
    const placed = new Set<string>();
    const tasks = (this.node?.tasks || []).map((task: DirectionTaskNode): DirectionBranchTaskData => ({
      task,
      agents: directionTaskAgents(task, placed)
    }));
    const sessions = sortFiledSessions(this.node?.sessions || []).filter((session: DirectionFiledSession) => {
      if (this.excludePinned.length && matchesConversationPin(this.excludePinned, session.session_id, session.machine_id)) {
        return false;
      }
      const key = JSON.stringify([session.machine_id, session.session_id]);
      if (placed.has(key)) return false;
      placed.add(key);
      return true;
    });
    this.tasks = reconcileBoundRows(this.tasks, tasks, (row: DirectionBranchTaskData) => row.task.id,
      this, this, this.homeId, home);
    this.sessions = reconcileBoundRows(this.sessions, sessions,
      (session: DirectionFiledSession) => session.machine_id + '/' + session.session_id, this, this, this.homeId, home);
    this.homeId = home;
  }

  build() {
    Column() {
      ForEach(this.tasks, (row: BoundRow<DirectionBranchTaskData>) => {
        DirectionBranchTask({
          binding: row,
          singleAgentShortcut: this.singleAgentShortcut,
          onOpenSession: (machineId: string, sessionId: string, title: string, assistant: boolean) =>
            this.onOpenSession(machineId, sessionId, title, assistant),
          onOpenTask: (taskId: string, title: string) => this.onOpenTask(taskId, title)
        })
      }, (row: BoundRow<DirectionBranchTaskData>) => row.key)
      ForEach(this.sessions, (row: BoundRow<DirectionFiledSession>) => {
        Row() {
          DirectionBranchAgentRow({
            sessionId: row.value.session_id,
            title: row.value.title,
            stateKey: resolveFiledSessionStanding(row.value).labelKey,
            tone: resolveFiledSessionStanding(row.value).tone,
            onOpen: () => this.onOpenSession(row.value.machine_id, row.value.session_id, row.value.title, row.value.assistant)
          })
        }
        .width('100%')
      }, (row: BoundRow<DirectionFiledSession>) => row.key)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding({ left: Tokens.spaceL })
    .border({ width: { left: Tokens.divider }, color: Colors.divider })
    .id('direction.branch.contents.' + (this.node?.id || 'main'))
  }
}
