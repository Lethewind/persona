import { LengthMetrics } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill, PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import {
  DIRECTION_FIRST_COUNT,
  directionActiveCount,
  directionAttentionCount,
  DirectionAgentLine,
  directionDetailPath,
  DirectionDetailRead,
  directionDoneCount,
  DirectionFiledSession,
  directionHasChildren,
  DirectionNode,
  DirectionStandingInfo,
  DirectionTaskNode,
  directionTaskStateLabelKey,
  directionTaskStateTone,
  flattenTaskAgents,
  isDirectionsRouteMissing,
  parseDirectionDetailResponse,
  resolveFiledSessionStanding,
  shownFiledSessions
} from '../core/Directions';
import type { AssistantLeaderInfo } from '../core/MultiComputerLaunch';
import { indexLeaderMachines } from '../core/MultiComputerLaunch';
import { effectiveConversationPins, matchesConversationPin } from '../core/ConversationPins';
import type { DirectionBranchRunKind } from '../core/SidebarChatStatus';
import { assistantChatBranchRunKind, assistantChatState } from '../models/AssistantRecentChats';
import { ClientModel } from '../models/ClientModel';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { ResourceRow, Wire } from '../models/Wire';
import { HttpFailure } from '../platform/HubTransport';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { DirectionBranchContents, DirectionBranchStatus } from './DirectionBranch';
import { DisclosureChevron } from './Disclosure';
import { NeedsYouPulseDot, WorkingArcSpinner } from './StatusMotionMarks';

@ComponentV2
export struct DirectionsSheet {
  @Require @Param model: ClientModel;
  @Require @Param treeModel: DirectionTreeModel;
  @Param initialDirectionId: string = '';
  @Param backRevision: number = 0;
  @Event onCanStepBackChange: (canStepBack: boolean) => void = () => {};
  @Event onOpenSession: (row: ResourceRow) => void = () => {};
  @Event onOpenTask: (taskId: string, title: string) => void = () => {};
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private pullRefreshing: boolean = false;
  @Local private pressedDirId: string = '';
  @Local private directionRows: BoundRow<DirectionNode>[] = [];
  @Local private openedHomes: string[] = [];
  @Local private leaderMachines: Record<string, string> = {};
  @Local private selectedId: string = '';

  // Direction Detail state
  @Local private detail: DirectionDetailRead | undefined = undefined;
  @Local private detailLoading: boolean = false;
  @Local private detailError: string = '';
  @Local private detailGone: boolean = false;
  @Local private showsAllFiled: boolean = false;
  @Local private foldedFiled: boolean = false;
  @Local private openTasks: string[] = [];

  private mounted: boolean = false;
  private treeOwner: ClientModel | undefined = undefined;
  private treeScope: string = '';
  private initialOpened: boolean = false;
  private leadersRevision: number = 0;
  private detailRevision: number = 0;
  private pullRefreshRevision: number = 0;

  private clearDetailState(): void {
    this.detailRevision++;
    this.detail = undefined;
    this.detailLoading = false;
    this.detailError = '';
    this.detailGone = false;
    this.showsAllFiled = false;
    this.foldedFiled = false;
    this.openTasks = [];
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.onCanStepBackChange(!!this.selectedId);
    this.syncTreeRows();
    void this.loadLeaders();
    void this.treeModel.refreshDirectionTree();
  }

  @Monitor('selectedId')
  onSelectedDirectionChanged(): void {
    this.onCanStepBackChange(!!this.selectedId);
  }

  @Monitor('backRevision')
  onBackRequested(): void {
    if (this.selectedId) {
      this.selectedId = '';
      this.clearDetailState();
    }
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.leadersRevision++;
    this.detailRevision++;
    this.pullRefreshRevision++;
    this.detailLoading = false;
    this.pullRefreshing = false;
  }

  @Monitor('model', 'model.connected', 'model.profile')
  onModelChanged(): void {
    this.leaderMachines = {};
    this.syncTreeRows();
    void this.loadLeaders();
    void this.treeModel.refreshDirectionTree();
    if (this.mounted && this.selectedId) {
      if (this.model.connected || this.model.demo) {
        void this.loadDirectionDetail(this.selectedId);
      } else {
        this.detailRevision++;
        this.detailLoading = false;
      }
    }
  }

  @Computed get showsConversationHomes(): boolean {
    return this.treeModel.sidebarConversationTreesEnabled() && this.treeModel.directionTreeConversationHomes;
  }

  @Computed get activeDirection(): DirectionNode | undefined {
    return this.treeModel.directionTree.directions.find((d: DirectionNode) => d.id === this.selectedId);
  }

  @Computed get conversationHomeIds(): Set<string> {
    return new Set<string>(this.treeModel.directionTree.conversations.map((node: DirectionNode) => node.id));
  }

  @Computed get chatsById(): Map<string, ResourceRow> {
    const chats = new Map<string, ResourceRow>();
    for (const row of this.model.conversations) {
      if ((!row.group || row.group === this.model.profile.id) &&
          (!row.manager || row.manager === this.model.profile.manager)) {
        chats.set(row.session || row.id, row);
      }
    }
    return chats;
  }

  @Monitor('treeModel', 'treeModel.directionTree', 'showsConversationHomes')
  syncTreeRows(): void {
    const scope = this.model.scope();
    if (this.treeOwner !== this.model || this.treeScope !== scope) {
      this.selectedId = '';
      this.openedHomes = [];
      this.initialOpened = false;
      this.leaderMachines = {};
      this.pullRefreshRevision++;
      this.pullRefreshing = false;
      this.clearDetailState();
    }
    const tree = this.treeModel.directionTree;
    const rows = this.showsConversationHomes ? tree.directions.concat(tree.conversations) : tree.directions;
    this.directionRows = reconcileBoundRows(this.directionRows, rows, (node: DirectionNode) => node.id,
      this.treeOwner, this.model, this.treeScope, scope);
    this.treeOwner = this.model;
    this.treeScope = scope;
    if (!this.showsConversationHomes) this.openedHomes = [];
    if (this.showsConversationHomes && this.activeDirection?.secretary) {
      this.selectedId = '';
      this.clearDetailState();
    }
    if (this.mounted && this.initialDirectionId && !this.initialOpened &&
        rows.some((d: DirectionNode) => d.id === this.initialDirectionId)) {
      this.initialOpened = true;
      this.selectHome(this.initialDirectionId);
    }
  }

  private async loadLeaders(): Promise<void> {
    const owner = this.model;
    const rev = ++this.leadersRevision;
    if (!owner.connected && !owner.demo) return;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    try {
      if (!owner.repo().isDefaultManager()) return;
      const leaders: AssistantLeaderInfo[] = await owner.fetchAssistantLeaders();
      if (this.mounted && rev === this.leadersRevision && owner === this.model && owner.owns(generation, scope)) {
        this.leaderMachines = indexLeaderMachines(leaders);
      }
    } catch (_) { /* The tree itself still provides names and external machine IDs. */ }
  }

  private inlineHome(dir: DirectionNode): boolean {
    return this.showsConversationHomes && (dir.secretary || this.conversationHomeIds.has(dir.id));
  }

  private homeChat(dir: DirectionNode): ResourceRow | undefined {
    return dir.secretary ? this.model.mainActivityRow() : this.chatsById.get(dir.id);
  }

  private homeRunKind(dir: DirectionNode): DirectionBranchRunKind {
    return assistantChatBranchRunKind(this.homeChat(dir), dir.running);
  }

  private homeRunning(dir: DirectionNode): boolean {
    return this.homeRunKind(dir) === 'foreground';
  }

  private homeAttention(dir: DirectionNode): number {
    const chat = this.homeChat(dir);
    return Math.max(directionAttentionCount(dir), chat ? Wire.number(chat.data(), 'pending_interactions') : 0);
  }

  private selectHome(id: string): void {
    const dir = this.directionRows.find((row: BoundRow<DirectionNode>) => row.value.id === id)?.value;
    if (!dir || this.treeOwner !== this.model || this.treeScope !== this.model.scope()) return;
    if (!this.inlineHome(dir)) {
      this.openDirection(id);
    } else if (directionHasChildren(dir)) {
      Haptics.selection();
      this.openedHomes = this.openedHomes.includes(id)
        ? this.openedHomes.filter((open: string) => open !== id)
        : this.openedHomes.concat([id]);
    }
  }

  private openDirection(id: string): void {
    Haptics.selection();
    this.selectedId = id;
    this.showsAllFiled = false;
    this.foldedFiled = false;
    this.openTasks = [];
    void this.loadDirectionDetail(id);
  }

  private async loadDirectionDetail(id: string): Promise<void> {
    const owner = this.model;
    const rev = ++this.detailRevision;
    this.detail = undefined;
    this.detailError = '';
    this.detailGone = false;
    if (!owner.connected && !owner.demo) {
      this.detailLoading = false;
      this.detailError = tr('offline');
      return;
    }
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const current = (): boolean =>
      this.mounted &&
      rev === this.detailRevision &&
      this.selectedId === id &&
      owner === this.model &&
      owner.owns(generation, scope) &&
      (owner.connected || owner.demo);
    this.detailLoading = true;
    try {
      const res = await owner.repo().call(directionDetailPath(id), 'GET', {}, '', current);
      if (!current()) return;
      this.detail = parseDirectionDetailResponse(res);
    } catch (err) {
      if (!current()) return;
      const status = err instanceof HttpFailure ? err.status : 0;
      const code = err instanceof HttpFailure ? err.code : '';
      if (status === 404 && code === 'direction_not_found') {
        this.detailGone = true;
        return;
      }
      if (isDirectionsRouteMissing(status, code)) {
        this.detailError = tr('directions_unsupported_message');
        return;
      }
      this.detailError = trError((err as Error).message || 'failed');
    } finally {
      if (rev === this.detailRevision) this.detailLoading = false;
    }
  }

  private toggleTask(taskId: string): void {
    Haptics.selection();
    if (this.openTasks.includes(taskId)) {
      this.openTasks = this.openTasks.filter((id: string) => id !== taskId);
    } else {
      this.openTasks = this.openTasks.concat([taskId]);
    }
  }

  private openSessionTarget(machineId: string, sessionId: string, title: string, fallbackKind: string = 'session'): void {
    if (!sessionId || this.treeOwner !== this.model || this.treeScope !== this.model.scope()) return;
    const pool = this.model.conversations.concat(this.model.directorySessions).concat(this.model.sessions);
    const existing = pool.find((r: ResourceRow) =>
      (!r.group || r.group === this.model.profile.id) && (!r.manager || r.manager === this.model.profile.manager) &&
      (!machineId || r.machine === machineId) && (r.session || r.id) === sessionId
    );
    if (existing) {
      Haptics.selection();
      this.onClose();
      this.onOpenSession(existing);
      return;
    }
    const payload = Wire.payload(
      ['id', 'session_id', 'machine_id', 'manager', 'title'],
      [sessionId, sessionId, machineId || this.model.mainMachineId, this.model.profile.manager, title || tr('agent_untitled')]
    );
    const row = ResourceRow.from(payload, fallbackKind);
    row.group = this.model.profile.id;
    row.manager = this.model.profile.manager;
    row.machine = machineId || this.model.mainMachineId;
    row.session = sessionId;
    Haptics.selection();
    this.onClose();
    this.onOpenSession(row);
  }

  private liveStateFor(machineId: string, sessionId: string): string {
    const pool = this.model.directorySessions.concat(this.model.sessions);
    const row = pool.find((r: ResourceRow) =>
      (!machineId || r.machine === machineId) && (r.session || r.id) === sessionId
    );
    return row ? (row.state || Wire.text(row.data(), 'status')) : '';
  }

  private directionMachineId(dir: DirectionNode): string {
    return dir.machine_id || this.leaderMachines[dir.id] || '';
  }

  @Builder liveStatusDot(kind: string, tone: 'needs' | 'working' | 'unread' | 'neutral') {
    if (kind === 'needs_you' || tone === 'needs') {
      NeedsYouPulseDot({ dotSize: 8, tint: Colors.needs, surface: Colors.sheetCard, bordered: false })
    } else if (kind === 'working' || tone === 'working') {
      WorkingArcSpinner({ diameter: 12, tint: Colors.working, surface: Color.Transparent, showCoreDot: true })
    } else {
      Circle().width(8).height(8).fill(tone === 'unread' ? Colors.unread : Colors.secondary)
    }
  }

  @Builder emptyState(symbol: Resource, title: string, message: string, identity: string, showRetry: boolean = false) {
    Column({ space: Tokens.spaceS }) {
      Stack({ alignContent: Alignment.Center }) {
        SymbolGlyph(symbol).fontSize('26vp').fontColor([Colors.secondary])
      }
      .width(56)
      .height(56)
      .borderRadius(Tokens.radiusPanel)
      .backgroundColor(Colors.control)

      Text(title)
        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(600)
        .fontColor(Colors.ink)
        .textAlign(TextAlign.Center)

      if (message) {
        Text(message)
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .constraintSize({ maxWidth: 320 })
      }

      if (showRetry) {
        Button(tr('retry'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: 96, minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .backgroundColor(Colors.needsWash)
          .margin({ top: Tokens.spaceXs })
          .onClick(() => {
            if (this.selectedId) {
              void this.loadDirectionDetail(this.selectedId);
            } else {
              void this.treeModel.refreshDirectionTree();
            }
          })
          .id('directions.retry')
      }
    }
    .width('100%')
    .layoutWeight(1)
    .padding(Tokens.spaceXl)
    .justifyContent(FlexAlign.Center)
    .alignItems(HorizontalAlign.Center)
    .id(identity)
  }

  private homeTitle(dir: DirectionNode): string {
    if (dir.secretary) return tr(this.inlineHome(dir) ? 'main_chat' : 'directions_secretary');
    return dir.name || tr('phone_new_chat_title');
  }

  @Builder private homeRow(binding: BoundRow<DirectionNode>) {
    Column() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceM }) {
          Stack({ alignContent: Alignment.Center }) {
            if (binding.value.running && !this.inlineHome(binding.value)) {
              WorkingArcSpinner({ diameter: 20, tint: Colors.working, surface: Color.Transparent, showCoreDot: true })
            } else {
              SymbolGlyph(this.inlineHome(binding.value) ? Symbols.persona : $r('sys.symbol.pin'))
                .fontSize('20vp').fontColor([Colors.link])
            }
          }
          .width(Tokens.avatar)
          .height(Tokens.avatar)
          .borderRadius(Tokens.radiusControl)
          .backgroundColor(binding.value.running && !this.inlineHome(binding.value) ? Colors.workingWash : Colors.needsWash)
          .flexShrink(0)

          Column({ space: Tokens.spaceSm }) {
            Text(this.homeTitle(binding.value))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .maxLines(this.env.fontScale >= 1.25 ? 2 : 1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })

            if (!this.inlineHome(binding.value) && (binding.value.counts.needs_you > 0 ||
                directionActiveCount(binding.value) > 0 || directionDoneCount(binding.value) > 0 ||
                !!this.directionMachineId(binding.value))) {
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceSm) } }) {
                if (this.directionMachineId(binding.value)) {
                  PersonaStatusPill({
                    tone: 'neutral',
                    label: tr('launch_computer_leader_on').replace('{name}', this.model.machineName(this.directionMachineId(binding.value)))
                  })
                }
                if (binding.value.counts.needs_you > 0) {
                  PersonaStatusPill({
                    tone: 'needs',
                    label: binding.value.counts.needs_you === 1
                      ? tr('directions_count_needs_you_one')
                      : tr('directions_count_needs_you').replace('{count}', String(binding.value.counts.needs_you)),
                    showDot: true
                  })
                }
                if (directionActiveCount(binding.value) > 0) {
                  PersonaStatusPill({
                    tone: 'working',
                    label: tr('directions_count_active').replace('{count}', String(directionActiveCount(binding.value)))
                  })
                }
                if (directionDoneCount(binding.value) > 0) {
                  PersonaStatusPill({
                    tone: 'neutral',
                    label: tr('directions_count_done').replace('{count}', String(directionDoneCount(binding.value)))
                  })
                }
              }
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          if (this.inlineHome(binding.value)) {
            DirectionBranchStatus({
              node: binding.value,
              running: this.homeRunning(binding.value),
              runKind: this.homeRunKind(binding.value),
              attentionCount: this.homeAttention(binding.value)
            })
            if (directionHasChildren(binding.value)) {
              DisclosureChevron({ open: this.openedHomes.includes(binding.value.id), tint: Colors.secondary })
            }
          } else {
            SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary]).opacity(0.65)
          }
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlTouch })
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .padding(0)
      .enabled(!this.inlineHome(binding.value) || directionHasChildren(binding.value))
      .backgroundColor(this.pressedDirId === binding.value.id ? Colors.pressOverlay : Colors.sheetCard)
      .borderRadius(PhoneStyle.cardRadius)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.env.dark),
        radius: PhoneStyle.cardRadius
      })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
      .accessibilityStateDescription(this.inlineHome(binding.value) && directionHasChildren(binding.value)
        ? tr(this.openedHomes.includes(binding.value.id) ? 'work_expanded' : 'work_collapsed') : '')
      .onTouch((event: TouchEvent) => {
        if (event.type === TouchType.Down) this.pressedDirId = binding.value.id;
        else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
          if (this.pressedDirId === binding.value.id) this.pressedDirId = '';
        }
      })
      .onClick(() => this.selectHome(binding.value.id))
      .id('directions.row.' + binding.value.id)

      if (this.inlineHome(binding.value) && this.openedHomes.includes(binding.value.id)) {
        DirectionBranchContents({
          node: binding.value,
          singleAgentShortcut: !binding.value.secretary,
          onOpenSession: (machineId: string, sessionId: string, title: string, assistant: boolean) =>
            this.openSessionTarget(machineId, sessionId, title, assistant ? 'conversation' : 'session'),
          onOpenTask: (taskId: string, title: string) => {
            if (this.treeOwner !== this.model || this.treeScope !== this.model.scope()) return;
            this.onClose();
            this.onOpenTask(taskId, title);
          }
        })
        .margin({ left: Tokens.spaceL, right: Tokens.spaceL })
      }
    }
    .width('100%')
  }

  @Builder treeContent() {
    if (this.directionRows.length === 0 && this.treeModel.directionTreeStatus === 'loading') {
      Column() {
        LoadingProgress().width(32).height(32).color(Colors.link)
      }
      .width('100%')
      .layoutWeight(1)
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Center)
    } else if (this.treeModel.directionTreeStatus === 'unsupported') {
      this.emptyState(
        $r('sys.symbol.pin'),
        tr('directions_unsupported_title'),
        tr('directions_unsupported_message'),
        'directions.unsupported'
      )
    } else if (this.directionRows.length === 0 &&
        (this.treeModel.directionTreeStatus === 'error' || (!this.model.connected && !this.model.demo))) {
      this.emptyState(
        $r('sys.symbol.exclamationmark_triangle_fill'),
        tr('directions_failed_title'),
        trError(this.treeModel.directionTreeError || 'offline'),
        'directions.failed',
        true
      )
    } else if (this.directionRows.length === 0) {
      this.emptyState(
        $r('sys.symbol.pin'),
        tr('directions_empty_title'),
        tr('directions_empty_message'),
        'directions.empty'
      )
    } else {
      Refresh({ refreshing: $$this.pullRefreshing }) {
        List({ space: Tokens.spaceS }) {
          ForEach(this.directionRows, (binding: BoundRow<DirectionNode>) => {
            ListItem() {
              this.homeRow(binding)
            }
          }, (binding: BoundRow<DirectionNode>) => binding.key)
        }
        .width('100%')
        .height('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
      }
      .layoutWeight(1)
      .width('100%')
      .onRefreshing(() => {
        const rev = ++this.pullRefreshRevision;
        this.pullRefreshing = true;
        this.treeModel.refreshDirectionTree().finally(() => {
          if (rev === this.pullRefreshRevision) this.pullRefreshing = false;
        });
      })
    }
  }

  @Builder detailContent() {
    if (this.detailGone) {
      this.emptyState(
        $r('sys.symbol.info_circle'),
        tr('directions_gone_title'),
        tr('directions_gone_message'),
        'directions.detail.gone'
      )
    } else if (!this.activeDirection && this.detailLoading && !this.detail) {
      Column() {
        LoadingProgress().width(32).height(32).color(Colors.link)
      }
      .width('100%')
      .layoutWeight(1)
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Center)
    } else if (!this.activeDirection && this.detailError && !this.detail) {
      this.emptyState(
        $r('sys.symbol.exclamationmark_triangle_fill'),
        tr('directions_failed_title'),
        this.detailError,
        'directions.detail.error',
        true
      )
    } else {
      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.detail?.ended_at) {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph($r('sys.symbol.info_circle')).fontSize('16vp').fontColor([Colors.secondary])
              Text(tr('directions_ended_banner'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .layoutWeight(1)
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.control)
            .borderRadius(PhoneStyle.cardRadius)
            .id('directions.detail.ended')
          }

          if (this.activeDirection && this.activeDirection.tasks.length > 0) {
            Column({ space: Tokens.spaceXs }) {
              PersonaSectionLabel({
                text: tr('directions_in_progress_title'),
                trailing: String(this.activeDirection.tasks.length)
              })
              Column() {
                ForEach(this.activeDirection.tasks, (task: DirectionTaskNode, idx: number) => {
                  if (idx > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  Column({ space: 0 }) {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        if (this.env.fontScale >= 1.35) {
                          Column({ space: Tokens.spaceXs }) {
                            Text(task.title || tr('directions_untitled_todo'))
                              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('bodyUi'))
                              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                              .fontWeight(600)
                              .fontColor(Colors.ink)
                              .maxLines(2)
                              .textOverflow({ overflow: TextOverflow.Ellipsis })
                              .width('100%')
                            PersonaStatusPill({
                              tone: directionTaskStateTone(task.state) as PersonaStatusTone,
                              label: tr(directionTaskStateLabelKey(task.state))
                            })
                          }
                          .layoutWeight(1)
                          .alignItems(HorizontalAlign.Start)
                        } else {
                          Text(task.title || tr('directions_untitled_todo'))
                            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('bodyUi'))
                            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                            .fontWeight(600)
                            .fontColor(Colors.ink)
                            .maxLines(this.env.fontScale >= 1.25 ? 2 : 1)
                            .textOverflow({ overflow: TextOverflow.Ellipsis })
                            .layoutWeight(1)

                          PersonaStatusPill({
                            tone: directionTaskStateTone(task.state) as PersonaStatusTone,
                            label: tr(directionTaskStateLabelKey(task.state))
                          })
                        }

                        if (task.agents.length > 0) {
                          SymbolGlyph(this.openTasks.includes(task.id) ? Symbols.down : Symbols.expand)
                            .fontSize('12vp')
                            .fontColor([Colors.secondary])
                        }
                      }
                      .width('100%')
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
                    }
                    .width('100%')
                    .padding(0)
                    .backgroundColor(Color.Transparent)
                    .onClick(() => {
                      if (task.agents.length > 0) this.toggleTask(task.id);
                    })
                    .id('directions.task.' + task.id)

                    if (this.openTasks.includes(task.id)) {
                      ForEach(flattenTaskAgents(task), (line: DirectionAgentLine) => {
                        Button({ type: ButtonType.Normal }) {
                          Row({ space: Tokens.spaceS }) {
                            this.liveStatusDot(line.node.state, line.node.state === 'needs_you' ? 'needs' : line.node.state === 'working' ? 'working' : 'neutral')
                            Text(line.node.title || line.node.agent || tr('agent_untitled'))
                              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('secondary'))
                              .maxFontScale(Tokens.typeMaxScale('secondary'))
                              .fontColor(Colors.ink)
                              .maxLines(this.env.fontScale >= 1.25 ? 2 : 1)
                              .textOverflow({ overflow: TextOverflow.Ellipsis })
                              .layoutWeight(1)
                            SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.tertiary])
                          }
                          .width('100%')
                          .constraintSize({ minHeight: Tokens.controlBar })
                          .padding({
                            left: Tokens.spaceL + (Math.min(line.depth, 3) + 1) * Tokens.spaceL,
                            right: Tokens.spaceL,
                            top: Tokens.spaceXs,
                            bottom: Tokens.spaceXs
                          })
                        }
                        .width('100%')
                        .padding(0)
                        .backgroundColor(Color.Transparent)
                        .onClick(() => this.openSessionTarget(line.node.machine_id, line.node.session_id, line.node.title))
                        .id('directions.task.agent.' + line.node.session_id)
                      }, (line: DirectionAgentLine) => line.node.machine_id + '/' + line.node.session_id)
                    }
                  }
                }, (task: DirectionTaskNode) => task.id + ':' + task.state + ':' + String(this.openTasks.includes(task.id)))
              }
              .width('100%')
              .backgroundColor(Colors.sheetCard)
              .borderRadius(PhoneStyle.cardRadius)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: PhoneStyle.cardBorder(this.env.dark),
                radius: PhoneStyle.cardRadius
              })
              .clip(true)
            }
            .width('100%')
          }

          // Filed sessions ("Added Here")
          Column({ space: Tokens.spaceXs }) {
            Row() {
              PersonaSectionLabel({
                text: tr('directions_added_here_title'),
                trailing: this.detail && this.detail.sessions.length > 0 ? String(this.detail.sessions.length) : ''
              }).layoutWeight(1)

              if (this.detail && this.detail.sessions.length > 0) {
                Button(tr(this.foldedFiled ? 'directions_expand_all' : 'directions_collapse_all'), { type: ButtonType.Normal })
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceS, right: Tokens.spaceXs })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(600)
                  .fontColor(Colors.link)
                  .backgroundColor(Color.Transparent)
                  .responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
                  .onClick(() => {
                    Haptics.selection();
                    if (this.foldedFiled) {
                      this.foldedFiled = false;
                      this.showsAllFiled = true;
                    } else {
                      this.foldedFiled = true;
                    }
                  })
                  .id('directions.filed.fold')
              }
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)

            Column() {
              if (this.detailLoading && !this.detail) {
                Row() {
                  LoadingProgress().width(24).height(24).color(Colors.link)
                }
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlTouch })
                .justifyContent(FlexAlign.Center)
              } else if (this.detailError && !this.detail) {
                Row({ space: Tokens.spaceS }) {
                  Text(this.detailError)
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.danger)
                    .layoutWeight(1)
                  Button(tr('retry'), { type: ButtonType.Normal })
                    .buttonStyle(ButtonStyleMode.TEXTUAL)
                    .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                    .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontColor(Colors.link)
                    .onClick(() => { void this.loadDirectionDetail(this.selectedId); })
                }
                .width('100%')
                .padding(Tokens.spaceL)
              } else if (this.detail?.sessions_unavailable) {
                Text(tr('directions_sessions_unavailable'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding(Tokens.spaceL)
              } else if (!this.detail || this.detail.sessions.length === 0) {
                Text(tr('directions_filed_empty'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding(Tokens.spaceL)
              } else {
                ForEach(
                  shownFiledSessions(this.detail.sessions, this.showsAllFiled, this.foldedFiled),
                  (filed: DirectionFiledSession, idx: number) => {
                    if (idx > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                    this.filedSessionRow(filed)
                  },
                  (filed: DirectionFiledSession) => filed.machine_id + '/' + filed.session_id + ':' + filed.state
                )

                if (!this.foldedFiled && this.detail.sessions.length > DIRECTION_FIRST_COUNT) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  Button({ type: ButtonType.Normal }) {
                    Text(
                      this.showsAllFiled
                        ? tr('directions_show_first').replace('{count}', String(DIRECTION_FIRST_COUNT))
                        : tr('directions_show_all').replace('{count}', String(this.detail.sessions.length))
                    )
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(Colors.link)
                  }
                    .buttonStyle(ButtonStyleMode.TEXTUAL)
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(Color.Transparent)
                    .onClick(() => {
                      Haptics.selection();
                      this.showsAllFiled = !this.showsAllFiled;
                    })
                    .id('directions.filed.more')
                }
              }
            }
            .width('100%')
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
            .clip(true)
          }
          .width('100%')
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceXl })
      }
      .width('100%')
      .layoutWeight(1)
      .align(Alignment.TopStart)
    }
  }

  private isFiledSessionPinned(filed: DirectionFiledSession): boolean {
    return matchesConversationPin(effectiveConversationPins(Wire.parse(this.model.sidebarConfig)), filed.session_id, filed.machine_id);
  }

  @Builder filedSessionRow(filed: DirectionFiledSession) {
    this.filedSessionRowContent(filed, resolveFiledSessionStanding(filed, this.liveStateFor(filed.machine_id, filed.session_id)))
  }

  @Builder filedSessionRowContent(filed: DirectionFiledSession, standing: DirectionStandingInfo) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceM }) {
        this.liveStatusDot(standing.kind, standing.tone)
        Column({ space: Tokens.spaceXxs }) {
          if (this.env.fontScale >= 1.35) {
            Text(filed.title || tr('agent_untitled'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
            if (standing.labelKey) {
              PersonaStatusPill({
                tone: standing.tone,
                label: tr(standing.labelKey)
              })
            }
            if (this.isFiledSessionPinned(filed)) {
              PersonaStatusPill({
                tone: 'neutral',
                label: tr('phone_sidebar_pinned')
              })
            }
          } else {
            Row({ space: Tokens.spaceS }) {
              Text(filed.title || tr('agent_untitled'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(this.env.fontScale >= 1.25 ? 2 : 1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)

              if (this.isFiledSessionPinned(filed)) {
                PersonaStatusPill({
                  tone: 'neutral',
                  label: tr('phone_sidebar_pinned')
                })
              }
              if (standing.labelKey) {
                PersonaStatusPill({
                  tone: standing.tone,
                  label: tr(standing.labelKey)
                })
              }
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }

          Text(tr(filed.source === 'leader' ? 'directions_added_by_leader' : 'directions_added_by_you'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.tertiary])
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlTouch })
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
      .alignItems(VerticalAlign.Center)
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Color.Transparent)
    .onClick(() => this.openSessionTarget(filed.machine_id, filed.session_id, filed.title))
    .id('directions.filed.' + filed.session_id)
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.selectedId
          ? (this.activeDirection?.name || this.detail?.name || tr('directions_title'))
          : tr('directions_title'),
        leadingMark: this.selectedId ? 'navigationBack' : 'navigationClose',
        closeIdentity: 'directions.sheet.close',
        trailingLabel: this.selectedId ? tr('refresh') : '',
        trailingIdentity: 'directions.detail.refresh',
        showDivider: true,
        onClose: () => {
          if (this.selectedId) {
            this.selectedId = '';
            this.clearDetailState();
          } else {
            this.onClose();
          }
        },
        onTrailing: () => {
          if (this.selectedId) void this.loadDirectionDetail(this.selectedId);
        }
      })

      if (this.selectedId) {
        this.detailContent()
      } else {
        this.treeContent()
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('directions.sheet')
  }
}
