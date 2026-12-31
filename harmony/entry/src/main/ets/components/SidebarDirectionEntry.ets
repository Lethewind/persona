import type { DirectionHome, DirectionNode } from '../core/Directions';
import { directionAttentionCount } from '../core/Directions';
import { effectiveConversationPins } from '../core/ConversationPins';
import type { ConversationPin } from '../core/ConversationPins';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { Colors } from '../design/Colors';
import { Symbols } from '../design/Symbols';
import type { DirectionBranchRunKind } from '../core/SidebarChatStatus';
import { assistantChatBranchRunKind } from '../models/AssistantRecentChats';
import { ClientModel } from '../models/ClientModel';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { ResourceRow, Wire } from '../models/Wire';
import { DirectionBranchContents, DirectionBranchControl, DirectionBranchStatus } from './DirectionBranch';

@ComponentV2
export struct SidebarConversationLabel {
  @Require @Param model: ClientModel;
  @Require @Param row: ResourceRow;
  @Require @Param showDirectionBadges: boolean;
  @Param compact: boolean = false;
  @Param showDetail: boolean = false;

  @Computed get detail(): string {
    if (this.row.kind !== 'session') return this.row.detail;
    return [this.model.machineName(this.row.machine), this.model.shortPath(this.row.path), this.row.state ? tr(this.row.state) : '']
      .filter((value: string) => value.length > 0).join(' · ');
  }

  @Computed get showsDirectionBadge(): boolean {
    return this.showDirectionBadges && false;
  }

  build() {
    Row({ space: Tokens.inset }) {
      SymbolGlyph(this.showsDirectionBadge ? $r('sys.symbol.compass') : Symbols.spaces)
        .fontSize(Tokens.symbolFont)
        .fontColor([this.showsDirectionBadge ? Colors.link : Colors.secondary])
        .width(Tokens.symbol)
      Column({ space: Tokens.fine }) {
        Text(this.row.title || this.row.id)
          .fontSize(Tokens.typeSize('bodyUi', this.compact))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).width('100%').maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.showDetail && this.detail) {
          Text(this.detail).fontSize(Tokens.typeSize('secondary', this.compact))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
            .width('100%').maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    }.padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.inset, bottom: Tokens.inset })
      .constraintSize({ minHeight: Tokens.touch }).width('100%')
  }
}

@ComponentV2
export struct SidebarDirectionEntry {
  @Require @Param model: ClientModel;
  @Require @Param tree: DirectionTreeModel;
  @Require @Param home: DirectionHome;
  @Param row: ResourceRow | undefined = undefined;
  @Param label: string = '';
  @Param selected: boolean = false;
  @Event onActivate: () => void = () => {};
  @Event onTarget: (row: ResourceRow) => void = () => {};
  @Event onHeaderVisibility: (visible: boolean, ratio: number) => void = () => {};
  @BuilderParam content: () => void;

  @Computed get homeId(): string { return this.row ? this.row.session || this.row.id : this.model.mainId; }
  @Computed get node(): DirectionNode | undefined { return this.tree.node(this.home, this.homeId); }
  @Computed get showsBranch(): boolean {
    return this.home === 'pinned' ? this.node !== undefined : this.tree.sidebarConversationTreesEnabled();
  }
  @Computed get chat(): ResourceRow | undefined { return this.row || this.model.mainActivityRow(); }
  @Computed get runKind(): DirectionBranchRunKind {
    return assistantChatBranchRunKind(this.chat, this.node?.running === true);
  }
  @Computed get running(): boolean {
    return this.runKind === 'foreground';
  }
  @Computed get attention(): number {
    const direct = this.chat && this.home !== 'pinned' ? Wire.number(this.chat.data(), 'pending_interactions', 0) : 0;
    return Math.max(this.node ? directionAttentionCount(this.node) : 0, direct);
  }
  @Computed get sidebarPinnedEntries(): ConversationPin[] {
    return effectiveConversationPins(Wire.parse(this.model.sidebarConfig));
  }

  private openAgent(machineId: string, sessionId: string, title: string, assistant: boolean): void {
    if (!sessionId) return;
    const owner = this.model;
    const matches = (row: ResourceRow): boolean => (!row.group || row.group === owner.profile.id) &&
      (!row.manager || row.manager === owner.profile.manager) && (row.session || row.id) === sessionId &&
      (!machineId || row.machine === machineId);
    const existing = owner.conversations.find(matches) || (!assistant ? owner.sessions.concat(owner.directorySessions).find(matches) : undefined);
    if (existing) {
      this.onTarget(existing);
      return;
    }
    const machine = machineId || (assistant ? owner.mainMachineId : '');
    if (!machine) return;
    const row = new ResourceRow(sessionId, title || tr('agent_untitled'), assistant ? 'conversation' : 'session');
    row.machine = machine;
    row.session = sessionId;
    row.group = owner.profile.id;
    row.manager = owner.profile.manager;
    this.onTarget(row);
  }

  private openTask(id: string, title: string): void {
    const existing = this.model.todos.find((row: ResourceRow) => row.id === id);
    this.onTarget(existing || new ResourceRow(id, title, 'todo'));
  }

  build() {
    Column() {
      Row() {
        Row() { this.content() }
          .layoutWeight(1)
          .accessibilityGroup(true)
          .accessibilityText(this.label || this.row?.title || tr('main_chat'))
          .accessibilitySelected(this.selected)
          .onClick(() => this.onActivate())
        if (this.showsBranch) {
          DirectionBranchStatus({ node: this.node, running: this.running, runKind: this.runKind, attentionCount: this.attention })
          DirectionBranchControl({
            node: this.node,
            expanded: this.tree.isExpanded(this.home, this.homeId),
            excludePinned: this.sidebarPinnedEntries,
            onToggle: () => this.tree.toggle(this.home, this.homeId)
          })
        }
      }
      .width('100%')
      .padding({ right: this.showsBranch ? 2 : 0 })
      .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => this.onHeaderVisibility(visible, ratio))
      .onDisAppear(() => this.onHeaderVisibility(false, 0))
      if (this.showsBranch && this.tree.isExpanded(this.home, this.homeId)) {
        DirectionBranchContents({
          node: this.node,
          singleAgentShortcut: this.home === 'conversation',
          excludePinned: this.sidebarPinnedEntries,
          onOpenSession: (machine: string, session: string, title: string, assistant: boolean) =>
            this.openAgent(machine, session, title, assistant),
          onOpenTask: (id: string, title: string) => this.openTask(id, title)
        })
      }
    }.width('100%')
  }
}
