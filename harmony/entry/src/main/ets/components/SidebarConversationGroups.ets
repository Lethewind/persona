import { CapsuleSegmentButtonV2, LengthMetrics, SegmentButtonV2Items, SymbolGlyphModifier } from '@kit.ArkUI';
import { conversationGroupOf, sidebarGroups, groupTagChoices, GROUPS_MAX } from '../core/ConversationGroups';
import { sidebarRecentLimit } from '../core/SecondaryPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import type { ConversationGroup, GroupColor, GroupTagChoice, SidebarGroup } from '../core/ConversationGroups';
import { isConversationPinned, isDirectionLeader, pinnedConversationIds } from '../core/ConversationPins';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { formatCountWith } from '../core/LocalePluralize';
import { tr } from '../design/Strings';
import { ChatActionTarget, ConversationGroupActions, GroupEditorTarget, GroupOwner } from '../models/AllChatActions';
import type { GroupActionSnapshot } from '../models/AllChatActions';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { ResourceRow, Wire } from '../models/Wire';
import { toastCenter } from '../models/ToastCenter';
import { orderedOpenConversationRows, assistantChatSource, assistantChatState, SidebarChats, ScheduledChatOrigins } from '../models/AssistantRecentChats';
import { orthogonalSidebarChats } from '../models/OrthogonalSidebarChats';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { SidebarDirectionEntry } from './SidebarDirectionEntry';
import { ClientModel } from '../models/ClientModel';
import { canToggleOrdinaryConversationPin, captureConversationOrderOwner, moveRecentConversation, PhoneRecentChatMenu, recentSessionIds, resetRecentConversationOrder, stepRecentConversation, toggleOrdinaryConversationPin } from './PhoneRecentChatMenu';
import type { RecentOrderSnapshot } from './PhoneRecentChatMenu';

interface RecentDrag extends RecentOrderSnapshot {
  readonly owner: GroupOwner;
  readonly current: () => boolean;
  readonly orderKeys: string[];
  readonly orderIds: string[];
  readonly from: number;
  readonly keys: string[];
}

interface OrderMenuView {
  readonly owner?: GroupOwner;
  readonly current: () => boolean;
}

export function sidebarGroupColor(color: GroupColor): ResourceColor {
  switch (color) {
    case 'gray': return Colors.secondary;
    case 'blue': return Colors.chartBlue;
    case 'green': return Colors.positive;
    case 'amber': return Colors.v35OchreFormula;
    case 'orange': return Colors.workingMark;
    case 'pink': return Colors.healthRose;
    case 'purple': return Colors.v35Iris;
    case 'teal': return Colors.teal;
  }
}

async function showGroupResult(actions: ConversationGroupActions, owner: GroupOwner, current: () => boolean, request: Promise<string>): Promise<void> {
  const error = await request;
  if (error && actions.current(owner) && current()) toastCenter.error(tr(error));
}

/** ArkUI can reproject the sidebar while a native menu is open. Keep the action that opened it. */
@ComponentV2
struct ConversationGroupHeadingMenu {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param @Once action: GroupActionSnapshot;
  @Require @Param @Once tag: string;
  @Require @Param @Once current: () => boolean;

  private index(): number { return this.action.groups.findIndex(group => group.tag === this.tag); }

  private edit(): void {
    if (this.current() && this.actions.editable(this.action.owner) && !this.actions.busy)
      this.actions.editor = new GroupEditorTarget(this.action, this.tag);
  }

  private step(delta: -1 | 1): void {
    if (this.current()) void showGroupResult(this.actions, this.action.owner, this.current, this.actions.step(this.action, this.tag, delta));
  }

  private async ungroup(): Promise<void> {
    const action = this.action, tag = this.tag, actions = this.actions, current = this.current;
    if (!current()) return;
    const error = await actions.ungroup(action, tag);
    if (!current() || !actions.current(action.owner)) return;
    if (error) toastCenter.error(tr(error));
    else toastCenter.info(tr('conversation_groups_ungrouped_toast').replace('{name}', tag), tr('undo'),
      () => { if (current()) void showGroupResult(actions, action.owner, current, actions.restore(action, tag)); });
  }

  build() {
    Menu() {
      MenuItem({ content: tr('conversation_groups_edit_group') }).onClick(() => this.edit())
      MenuItem({ content: tr('conversation_order_move_up') }).enabled(this.index() > 0 && !this.actions.busy).onClick(() => this.step(-1))
      MenuItem({ content: tr('conversation_order_move_down') }).enabled(this.index() < this.action.groups.length - 1 && !this.actions.busy)
        .onClick(() => this.step(1))
      MenuItem({ content: tr('conversation_groups_ungroup') }).enabled(!this.actions.busy).onClick(() => { void this.ungroup(); })
    }
  }
}

@ComponentV2
export struct NewConversationGroupItem {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param @Once action: GroupActionSnapshot;
  @Param @Once target: ChatActionTarget | undefined = undefined;
  @Require @Param @Once current: () => boolean;

  private openNew(): void {
    if (this.current() && this.actions.editable(this.action.owner) && !this.actions.busy &&
        (!this.target || this.actions.chatRow(this.action.owner, this.target))) {
      this.actions.editor = new GroupEditorTarget(this.action, '', this.target);
    }
  }

  build() {
    MenuItem({ content: tr('conversation_groups_new_group') })
      .enabled(!this.actions.busy && this.action.groups.length < GROUPS_MAX).onClick(() => this.openNew())
  }
}

@ComponentV2
struct ConversationGroupRowMenu {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param @Once action: GroupActionSnapshot;
  @Require @Param @Once target: ChatActionTarget;
  @Require @Param bindings: BoundRow<ResourceRow>[];
  @Require @Param @Once view: OrderMenuView;

  private currentGroup(): string {
    const row = this.actions.chatRow(this.action.owner, this.target);
    return row ? conversationGroupOf(this.actions.tags(row), this.action.groups) : '';
  }

  private move(tag: string): void {
    if (this.view.current()) void showGroupResult(this.actions, this.action.owner, this.view.current, this.actions.move(this.action, this.target, tag));
  }

  private step(delta: -1 | 1): void {
    const row = this.actions.chatRow(this.action.owner, this.target);
    if (row) void stepRecentConversation(this.action.owner.client, this.bindings, row, delta, this.view.owner, this.view.current);
  }

  private orderIndex(): number { return recentSessionIds(this.bindings).indexOf(this.target.session); }
  private groupTagNames(): string[] { return this.action.groups.map((group: ConversationGroup): string => group.tag); }
  private isRowPinned(): boolean {
    const row = this.actions.chatRow(this.action.owner, this.target);
    return isConversationPinned(Wire.parse(this.action.owner.client.sidebarConfig), this.target.session,
      row ? this.actions.tags(row) : undefined, this.groupTagNames());
  }

  @Builder newGroupItem() {
    NewConversationGroupItem({ actions: this.actions, action: this.action, target: this.target, current: this.view.current })
  }

  @Builder destinations() {
    Menu() {
      Repeat<ConversationGroup>(this.action.groups).each((entry: RepeatItem<ConversationGroup>) => {
        MenuItem({ content: entry.item.tag,
          symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.circle_fill')).fontColor([sidebarGroupColor(entry.item.color)]) })
          .selectIcon(true).selected(this.currentGroup() === entry.item.tag).accessibilitySelected(this.currentGroup() === entry.item.tag)
          .onClick(() => this.move(entry.item.tag))
      }).key((group: ConversationGroup) => group.tag)
      this.newGroupItem()
    }
  }

  build() {
    Menu() {
      if (this.actions.chatRow(this.action.owner, this.target) && canToggleOrdinaryConversationPin(this.action.owner.client, this.actions.chatRow(this.action.owner, this.target)!)) {
        MenuItem({
          content: tr(this.isRowPinned() ? 'phone_chat_unpin_ordinary' : 'phone_chat_pin_ordinary'),
          symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.pin'))
        })
          .enabled(!this.actions.busy && !!this.view.owner?.active())
          .onClick(() => {
            const row = this.actions.chatRow(this.action.owner, this.target);
            if (row) void toggleOrdinaryConversationPin(this.action.owner.client, row, this.view.owner, this.view.current, this.groupTagNames());
          })
          .id(this.isRowPinned() ? 'conversation.group.action.unpin_ordinary' : 'conversation.group.action.pin_ordinary')
      }
      this.newGroupItem()
      if (this.action.groups.length) MenuItem({ content: tr('conversation_groups_move_to_group'), builder: () => { this.destinations(); } })
        .enabled(!this.actions.busy)
      if (this.currentGroup() && !this.isRowPinned()) MenuItem({ content: tr('conversation_groups_remove_from_group') })
        .enabled(!this.actions.busy).onClick(() => this.move(''))
      if (!this.isRowPinned() && this.view.owner?.active() && (this.bindings.length > 1 || this.action.owner.client.conversationOrder.length > 0)) {
        MenuItem({ content: tr('conversation_order_move_up') }).enabled(this.orderIndex() > 0)
          .onClick(() => this.step(-1)).id('conversation.group.order.move_up')
        MenuItem({ content: tr('conversation_order_move_down') }).enabled(this.orderIndex() >= 0 && this.orderIndex() < this.bindings.length - 1)
          .onClick(() => this.step(1)).id('conversation.group.order.move_down')
      }
      if (!this.isRowPinned() && this.view.owner?.active() && this.action.owner.client.conversationOrder.length) MenuItem({ content: tr('conversation_order_reset') })
        .onClick(() => void resetRecentConversationOrder(this.action.owner.client, this.view.owner, this.view.current)).id('conversation.group.order.reset_order')
    }
  }
}

/** Group the entire ordered roster before applying the five-row Recent window. */
@ObservedV2
export class SidebarGroupList {
  @Trace sections: SidebarGroup<BoundRow<ResourceRow>>[] = [];
  @Trace choices: GroupTagChoice[] = [];
  /** Reorderable roster, independent of the Recent window and any running tree homes. */
  @Trace orderBindings: BoundRow<ResourceRow>[] = [];
  @Trace action?: GroupActionSnapshot;
  private owner?: ClientModel;
  private scope: string = '';
  private recentLimit?: number;

  budgetChanged(model: ClientModel, formFactor: UIPlacementFormFactor): boolean {
    return this.recentLimit !== sidebarRecentLimit(model.publicPlacementRead, formFactor);
  }

  private isContinuation(row: ResourceRow): boolean {
    const data = row.readData();
    if (Wire.text(data, 'continued_from')) return true;
    // Older servers identify continuations by their generated titles.
    return /^(接上旧主对话|旧主对话(?:\s*·|$))/.test(row.title.trim()); // i18n-ignore
  }

  private sameActionSnapshot(a: GroupActionSnapshot | undefined, b: GroupActionSnapshot | undefined): boolean {
    if (a === b) return true;
    if (!a || !b || a.owner !== b.owner || a.groups.length !== b.groups.length) return false;
    for (let i = 0; i < a.groups.length; i++) {
      if (a.groups[i].tag !== b.groups[i].tag || a.groups[i].color !== b.groups[i].color) return false;
    }
    return true;
  }

  private sameSections(a: SidebarGroup<BoundRow<ResourceRow>>[], b: SidebarGroup<BoundRow<ResourceRow>>[]): boolean {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) {
      if (a[i].group.tag !== b[i].group.tag || a[i].group.color !== b[i].group.color || a[i].rows.length !== b[i].rows.length) return false;
      for (let j = 0; j < a[i].rows.length; j++) {
        if (a[i].rows[j] !== b[i].rows[j]) return false;
      }
    }
    return true;
  }

  project(model: ClientModel, rows: ResourceRow[], history: ScheduledChatOrigins, actions: ConversationGroupActions,
    filter: number, runningIds?: ReadonlySet<string>, formFactor: UIPlacementFormFactor = 'compact'): SidebarChats {
    const config = Wire.parse(model.sidebarConfig);
    const background = Wire.text(config, 'background_supervisor');
    const groupedCandidateIds = new Set<string>();
    if (filter < 0 && actions.groups.length) {
      for (const row of rows) {
        const id = row.session || row.id;
        if (!id || id === background || id === model.mainId) continue;
        if (conversationGroupOf(actions.tags(row), actions.groups)) groupedCandidateIds.add(id);
      }
    }
    const ordinaryPins = new Set(pinnedConversationIds(config, groupedCandidateIds));
    const filtered = filter < 0 ? rows : rows.filter(row => {
      const id = row.session || row.id;
      const source = id === background ? 'task' : assistantChatSource(row, history);
      if (source === 'task') return filter === 2;
      if (this.isContinuation(row)) return filter === 1;
      return filter === 0 && !source;
    });
    if (filter === 2) config['recent_task_chats'] = true;
    const scope = model.scope() + '/' + model.connectionGeneration();
    const tagsOf = (binding: BoundRow<ResourceRow>): string[] => actions.tags(binding.value);
    const grouped = new Set<ResourceRow>();
    const groupedIds = new Set<string>();
    const arranged = orderedOpenConversationRows(rows, model.mainId, model.mainMachineId, model.profile.id,
      model.profile.manager, model.conversationOrder);
    const all = arranged.filter((row: ResourceRow) => {
      const id = row.session || row.id;
      return !ordinaryPins.has(id) && id !== background;
    });
    const nextOrder = reconcileBoundRows(this.orderBindings, all, row => row.key(), this.owner, model, this.scope, scope);
    if (nextOrder !== this.orderBindings) this.orderBindings = nextOrder;
    const nextAction = actions.actionSnapshot();
    if (!this.sameActionSnapshot(this.action, nextAction)) this.action = nextAction;
    if (filter < 0 && (actions.groups.length || actions.editor)) {
      const visible = new Set(filtered);
      const nextSections = sidebarGroups(this.orderBindings.filter(binding => visible.has(binding.value) &&
        !ordinaryPins.has(binding.value.session || binding.value.id) &&
        (Wire.bool(config, 'recent_task_chats') || assistantChatSource(binding.value, history) !== 'task')), actions.groups, tagsOf);
      if (!this.sameSections(this.sections, nextSections)) this.sections = nextSections;
      for (const section of nextSections) {
        for (const binding of section.rows) {
          grouped.add(binding.value);
          groupedIds.add(binding.value.session || binding.value.id);
        }
      }
      const chat = actions.editor?.chat;
      const nextChoices = actions.editor && !actions.editor.tag ? groupTagChoices(this.orderBindings, actions.editor.snapshot.groups, tagsOf,
        binding => !!chat && chat.machine === binding.value.machine && chat.session === (binding.value.session || binding.value.id)) : [];
      if (nextChoices.length > 0 || this.choices.length > 0) this.choices = nextChoices;
    } else {
      if (this.sections.length > 0) this.sections = [];
      if (this.choices.length > 0) this.choices = [];
    }
    this.owner = model;
    this.scope = scope;
    this.recentLimit = sidebarRecentLimit(model.publicPlacementRead, formFactor);
    return orthogonalSidebarChats(filtered.filter(row => !grouped.has(row)), model.mainId, model.mainMachineId, config,
      history, model.profile.id, model.profile.manager, model.conversationOrder, runningIds, groupedIds, this.recentLimit);
  }
}

@ComponentV2
export struct SidebarConversationGroups {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param model: ClientModel;
  @Require @Param tree: DirectionTreeModel;
  @Param treeEnabled: boolean = false;
  @Param groupAction: GroupActionSnapshot | undefined = undefined;
  @Require @Param sections: SidebarGroup<BoundRow<ResourceRow>>[];
  @Require @Param recent: BoundRow<ResourceRow>[];
  @Param order: BoundRow<ResourceRow>[] = [];
  @Param directions: BoundRow<ResourceRow>[] = [];
  @Param pinned: BoundRow<ResourceRow>[] = [];
  @Param drawer: boolean = false;
  @Param expanded: boolean = true;
  @Param search: string = '';
  @Param selectedKey: string = '';
  @Param derived: boolean = false;
  @Param filter: number = 0;
  @Event onSelectFilter: (index: number) => void = () => {};
  @Event onToggle: () => void = () => {};
  @Event onOpen: (row: ResourceRow) => void = () => {};
  @Event onTreeTarget: (row: ResourceRow) => void = () => {};
  @Event onVisible: (row: ResourceRow, ratio: number) => void = () => {};
  @Require @Param label: (row: ResourceRow) => string;
  @Require @Param recentChatMenuAvailable: (row: BoundRow<ResourceRow>) => boolean;
  @BuilderParam tile: (binding: BoundRow<ResourceRow>, showState: boolean) => void;
  @Local private folded: string[] = [];
  @Local private snap: number = 0;
  private viewRevision: number = 0;
  private recentDrag?: RecentDrag;
  @Monitor('actions.owner') resetFolds(): void { this.folded = []; this.retireView(); }
  @Monitor('treeEnabled') treeModeChanged(): void { this.retireView(); }
  private retireView(): void { this.viewRevision++; this.recentDrag = undefined; }

  aboutToAppear(): void { this.viewRevision++; }
  aboutToDisappear(): void { this.retireView(); }

  private toggle(tag: string): void {
    this.folded = this.folded.includes(tag) ? this.folded.filter(name => name !== tag) : this.folded.concat([tag]);
  }

  private currentOrderView(owner: GroupOwner | undefined, revision: number): boolean {
    return revision === this.viewRevision && !!owner && owner.client === this.model && owner.active();
  }

  private menuGuard(owner: GroupOwner | undefined): () => boolean {
    const revision = this.viewRevision, selected = this.selectedKey, search = this.search, filter = this.filter, derived = this.derived;
    const tree = this.tree, enabled = this.treeEnabled, projection = enabled ? tree.directionTree : undefined;
    const roster = this.model.conversations;
    // A new roster or tree response can retire a row before the sidebar bindings update.
    return (): boolean => this.currentOrderView(owner, revision) && this.model.conversations === roster &&
      this.selectedKey === selected && this.search === search && this.filter === filter && this.derived === derived &&
      this.tree === tree && this.treeEnabled === enabled && tree.sidebarConversationTreesEnabled() === enabled &&
      (!enabled || tree.directionTree === projection);
  }

  private orderMenuView(row: ResourceRow): OrderMenuView {
    const owner = captureConversationOrderOwner(this.model), current = this.menuGuard(owner);
    const key = row.key(), session = row.session || row.id;
    return { owner, current: (): boolean => current() &&
      (this.order.some(binding => binding.value.key() === key && (binding.value.session || binding.value.id) === session) ||
       this.pinned.some(binding => binding.value.key() === key && (binding.value.session || binding.value.id) === session)) };
  }

  private edit(action: GroupActionSnapshot, group: ConversationGroup): void {
    if (this.actions.editable(action.owner) && !this.actions.busy) this.actions.editor = new GroupEditorTarget(action, group.tag);
  }

  @Builder menu(action: GroupActionSnapshot, tag: string) {
    ConversationGroupHeadingMenu({ actions: this.actions, action, tag, current: this.menuGuard(action.owner) })
  }

  private foldedActivity(rows: BoundRow<ResourceRow>[]): string {
    const counts = new Map<string, number>();
    for (const row of rows) {
      const state = assistantChatState(row.value);
      counts.set(state, (counts.get(state) || 0) + 1);
    }
    const labels: string[] = [];
    for (const state of ['needs_you', 'working', 'background_working', 'background_waiting', 'unread']) {
      const count = counts.get(state);
      if (count) labels.push(String(count) + ' ' + tr(
        state === 'unread' ? 'phone_sidebar_unread' :
        state === 'working' ? 'phone_todo_section_working' :
        state === 'background_working' ? 'voice_run_held' :
        state === 'background_waiting' ? 'agent_group_background' : 'phone_todo_section_needs'
      ));
    }
    return labels.join(' · ');
  }

  private heading(section: SidebarGroup<BoundRow<ResourceRow>>): string {
    return formatCountWith(tr, 'wave117_conversation_groups_group_count_one', 'conversation_groups_group_count',
      section.rows.length, ['name'], [section.group.tag]);
  }

  @Builder capsule(section: SidebarGroup<BoundRow<ResourceRow>>) {
    Stack() {
      Row().width('100%').height('100%').borderRadius(Tokens.radiusCapsule).backgroundColor(sidebarGroupColor(section.group.color)).opacity(0.18)
      Row({ space: Tokens.fine }) {
        SymbolGlyph(this.folded.includes(section.group.tag) ? Symbols.expand : Symbols.down).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        Text(section.group.tag).fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).layoutWeight(1)
        if (this.folded.includes(section.group.tag) && this.foldedActivity(section.rows)) Text(this.foldedActivity(section.rows))
          .fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary).maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
        Text(String(section.rows.length)).fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals).fontColor(Colors.ink)
      }.padding({ left: Tokens.inset, right: Tokens.inset }).width('100%')
    }.constraintSize({ minHeight: Tokens.touch }).layoutWeight(1).accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.BUTTON)
      .accessibilityText([this.heading(section), tr(this.folded.includes(section.group.tag) ? 'agent_task_collapsed' : 'agent_task_expanded'),
        this.folded.includes(section.group.tag) ? this.foldedActivity(section.rows) : ''].filter(value => !!value).join(', '))
      .onClick(() => this.toggle(section.group.tag))
  }

  @Builder headingRow(section: SidebarGroup<BoundRow<ResourceRow>>, action: GroupActionSnapshot | undefined) {
    Row({ space: Tokens.fine }) {
      if (action && this.actions.editable(action.owner)) {
        Row() { this.capsule(section) }.layoutWeight(1)
          .bindContextMenu(this.menu(action, section.group.tag), ResponseType.LongPress)
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.edit).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        }.width(Tokens.touch).height(Tokens.touch).padding(0).backgroundColor(Colors.surfaceTransparent)
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .accessibilityText(tr('conversation_groups_edit_named').replace('{name}', section.group.tag)).enabled(!this.actions.busy)
          .onClick(() => this.edit(action, section.group))
      } else this.capsule(section)
    }.width('100%')
  }

  @Builder recentChatMenu(action: GroupActionSnapshot | undefined, target: ChatActionTarget, row: ResourceRow, view: OrderMenuView) {
    if (action && this.actions.editable(action.owner) && this.actions.chatRow(action.owner, target)) {
      ConversationGroupRowMenu({ actions: this.actions, action, target, bindings: this.order, view })
    } else PhoneRecentChatMenu({ model: this.model, row, bindings: this.order, orderOwner: view.owner, current: view.current })
  }

  @Builder rowTile(binding: BoundRow<ResourceRow>, color: GroupColor | undefined, showState: boolean) {
    Row() {
      if (color) Rect().width(2).alignSelf(ItemAlign.Stretch).fill(sidebarGroupColor(color)).accessibilityLevel('no')
      this.tile(binding, showState)
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).borderRadius(Tokens.radiusControl)
  }

  private matchesSearch(binding: BoundRow<ResourceRow>): boolean {
    return !this.search || binding.value.title.toLowerCase().includes(this.search.trim().toLowerCase());
  }

  private visibleRows(rows: BoundRow<ResourceRow>[]): BoundRow<ResourceRow>[] {
    if (!this.search) return rows;
    return rows.filter((binding: BoundRow<ResourceRow>) => this.matchesSearch(binding));
  }

  private isDirectionRow(row: ResourceRow): boolean {
    const config = Wire.parse(this.model.sidebarConfig);
    const id = row.session || row.id;
    const groupTags = this.actions.groups.map((group: ConversationGroup): string => group.tag);
    return isConversationPinned(config, id, this.actions.tags(row), groupTags) || isDirectionLeader(config, id);
  }

  private hasRowContextMenu(binding: BoundRow<ResourceRow>): boolean {
    return this.recentChatMenuAvailable(binding) ||
      canToggleOrdinaryConversationPin(this.model, binding.value) ||
      !!(this.groupAction && this.actions.editable(this.groupAction.owner) &&
        this.actions.chatRow(this.groupAction.owner, new ChatActionTarget(this.model, binding.value)));
  }

  @Builder chatHeader(binding: BoundRow<ResourceRow>, pinned: boolean, color: GroupColor | undefined) {
    if (this.hasRowContextMenu(binding)) {
      Row() { this.rowTile(binding, color, (pinned || this.isDirectionRow(binding.value)) ? !this.tree.node('pinned', binding.value.session || binding.value.id) : !this.treeEnabled) }
        .bindContextMenu(this.recentChatMenu(this.groupAction, new ChatActionTarget(this.model, binding.value), binding.value, this.orderMenuView(binding.value)), ResponseType.LongPress)
    } else this.rowTile(binding, color, (pinned || this.isDirectionRow(binding.value)) ? !this.tree.node('pinned', binding.value.session || binding.value.id) : !this.treeEnabled)
  }

  @Builder chat(binding: BoundRow<ResourceRow>, prefix: string, color?: GroupColor) {
    ListItem() {
      SidebarDirectionEntry({ model: this.model, tree: this.tree, row: binding.value,
        home: (prefix === 'spaces.direction.' || this.isDirectionRow(binding.value)) ? 'pinned' : 'conversation', label: this.label(binding.value),
        selected: !this.drawer && this.selectedKey === this.model.target(binding.value), onActivate: () => this.onOpen(binding.value),
        onTarget: (row: ResourceRow) => this.onTreeTarget(row), content: () => { this.chatHeader(binding, prefix === 'spaces.direction.', color); },
        onHeaderVisibility: (visible: boolean, ratio: number) => { if (!this.drawer) this.onVisible(binding.value, visible ? ratio : -1); } })
    }.borderRadius(Tokens.radiusControl)
      .backgroundColor(!this.drawer && this.selectedKey === this.model.target(binding.value) ? Colors.control : Colors.surfaceTransparent)
      .selectable(!this.drawer).selected(!this.drawer && this.selectedKey === this.model.target(binding.value)).id(prefix + binding.value.id)
  }

  private beginRecentDrag(from: number): void {
    const model = this.model, owner = captureConversationOrderOwner(model);
    this.recentDrag = undefined;
    if (this.search || !owner?.active() || !this.recent[from]) return;
    // The sidebar omits pinned, background and filtered rows. Preserve their places in the write.
    const roster = model.conversations, saved = model.conversationOrder.slice();
    const arranged = orderedOpenConversationRows(roster, model.mainId, model.mainMachineId, model.profile.id,
      model.profile.manager, saved, 'arrange').map((row: ResourceRow): string => row.session || row.id);
    this.recentDrag = { owner, from, current: this.menuGuard(owner),
      orderKeys: this.order.map(binding => binding.key), orderIds: recentSessionIds(this.order),
      keys: this.recent.map(binding => binding.key), ids: recentSessionIds(this.recent), arranged, saved };
  }

  private async moveRecent(from: number, to: number): Promise<void> {
    const drag = this.recentDrag;
    this.recentDrag = undefined; // Native onMove consumes one drag; the next gesture must capture a new owner.
    if (!drag || !drag.current()) return;
    if (drag.from !== from || this.recent.length !== drag.keys.length ||
        this.order.length !== drag.orderKeys.length || !this.order.every((row, i) => row.key === drag.orderKeys[i] &&
          (row.value.session || row.value.id) === drag.orderIds[i]) ||
        !this.recent.every((row, i) => row.key === drag.keys[i] && (row.value.session || row.value.id) === drag.ids[i])) {
      this.snap++;
      return;
    }
    if (!await moveRecentConversation(drag.owner.client, drag, from, to, drag.owner, drag.current) && drag.current()) this.snap++;
  }

  @Builder retry(owner: GroupOwner) {
    ListItem() {
      Button(tr('conversation_groups_retry'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.quiet)
        .constraintSize({ minHeight: Tokens.controlBar })
        .accessibilityText(tr('conversation_groups_retry'))
        .onClick(() => { void this.actions.refresh(owner); })
    }.width('100%')
  }

  build() {
    ListItemGroup() {
      if (this.derived) ListItem() { SidebarConversationFilter({ selected: this.filter, onSelect: this.onSelectFilter }) }
      if (this.visibleRows(this.directions).length) ListItem() {
        Text(tr('phone_sidebar_directions')).fontSize(Tokens.typeSize('sectionHeader')).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontColor(Colors.secondary).fontWeight(FontWeight.Medium).padding(Tokens.inset).id('spaces.directions')
      }
      ForEach(this.visibleRows(this.directions), (row: BoundRow<ResourceRow>) => { this.chat(row, 'spaces.direction.') }, (row: BoundRow<ResourceRow>) => row.key)
      if (this.visibleRows(this.pinned).length) ListItem() {
        Text(tr('phone_sidebar_pinned')).fontSize(Tokens.typeSize('sectionHeader')).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontColor(Colors.secondary).fontWeight(FontWeight.Medium).padding(Tokens.inset).id('spaces.pinned_section')
      }
      ForEach(this.visibleRows(this.pinned), (row: BoundRow<ResourceRow>) => { this.chat(row, 'spaces.pinned.') }, (row: BoundRow<ResourceRow>) => row.key)
      if (this.actions.loadFailed && this.actions.owner) this.retry(this.actions.owner)
      Repeat<SidebarGroup<BoundRow<ResourceRow>>>(this.sections).each((entry: RepeatItem<SidebarGroup<BoundRow<ResourceRow>>>) => {
        ListItem() { this.headingRow(entry.item, this.groupAction) }
        if (!this.folded.includes(entry.item.group.tag)) {
          if (!entry.item.rows.length) ListItem() {
            Text(tr('conversation_groups_empty')).fontSize(Tokens.typeSize('secondary')).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).padding(Tokens.inset)
          }
          Repeat<BoundRow<ResourceRow>>(this.visibleRows(entry.item.rows)).each((item: RepeatItem<BoundRow<ResourceRow>>) => {
            this.chat(item.item, 'spaces.group.chat.', entry.item.group.color)
          }).key((row: BoundRow<ResourceRow>) => row.key)
        }
      }).key((section: SidebarGroup<BoundRow<ResourceRow>>) => section.group.tag)
      if (this.drawer && this.recent.length) ListItem() {
        Row() {
          Text(tr('phone_drawer_recent')).fontSize(Tokens.typeSize('sectionHeader')).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.secondary).layoutWeight(1)
          SymbolGlyph(this.expanded ? Symbols.down : Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset })
          .accessibilityText(tr('phone_drawer_recent')).onClick(() => this.onToggle()).id('spaces.recent')
      }
      if (!this.drawer || this.expanded || this.search) ForEach(this.visibleRows(this.recent), (row: BoundRow<ResourceRow>) => {
        this.chat(row, 'spaces.recent.')
      }, (row: BoundRow<ResourceRow>) => row.key + ':' + this.snap + ':' + this.recentChatMenuAvailable(row))
        .onMove(this.search ? undefined : (from: number, to: number): void => { void this.moveRecent(from, to); }, {
          onDragStart: (index: number): void => this.beginRecentDrag(index)
        })
    }.backgroundColor(Colors.surfaceTransparent)
  }
}

@ComponentV2
struct SidebarConversationFilter {
  @Param selected: number = 0;
  @Event onSelect: (index: number) => void = () => {};
  build() {
    CapsuleSegmentButtonV2({
      items: new SegmentButtonV2Items([{ text: tr('phone_all_chats_mine') }, { text: tr('conversation_groups_continued') }, { text: tr('phone_drawer_schedules') }]),
      selectedIndex: this.selected, $selectedIndex: this.onSelect,
      itemFontSize: LengthMetrics.fp(Tokens.typeSize('label')), itemSelectedFontSize: LengthMetrics.fp(Tokens.typeSize('label')),
      itemMinHeight: LengthMetrics.vp(Tokens.touch), buttonPadding: LengthMetrics.vp(Tokens.fine)
    }).width('100%').accessibilityText(tr('conversation_groups_filter'))
  }
}
