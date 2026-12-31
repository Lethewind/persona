import { SymbolGlyphModifier } from '@kit.ArkUI';
import { AssistantChatStateMark, AssistantChatTitle, assistantSourceSymbol } from './AssistantChatMarks';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import {
  AUTO_CONVERSATION_FEATURE,
  AutoConversationFilter,
  AutoConversationGroup,
  AutoConversationInput,
  AutoConversationSourceId,
  AutoConversationsPartition,
  autoConversationSourceLabelKey,
  filterAutoConversations,
  partitionAutoConversations,
  sourceOfAutoConversation
} from '../core/AutoConversations';
import { phoneWhenText } from '../core/PhoneDate';
import { ArrayDataSource } from '../models/ArrayDataSource';
import { AllChatActions, ChatActionTarget, FilingUndo, UndoOutcome } from '../models/AllChatActions';
import { assistantChatState, sidebarConversationTitle, SidebarTaskHistory } from '../models/AssistantRecentChats';
import { ClientModel } from '../models/ClientModel';
import { observeClientConnection } from '../models/ClientConnectionObserver';
import { segment } from '../models/HubRepository';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { i18n } from '@kit.LocalizationKit';

interface BoundAutoConversation extends AutoConversationInput {
  readonly row: ResourceRow;
}

@ComponentV2
export struct AutoConversationsSheet {
  @Require @Param model: ClientModel;
  @Require @Param showDirectionBadges: boolean;
  @Param history?: SidebarTaskHistory = undefined;
  @Param initialFilter: AutoConversationFilter = 'all';
  @Event onOpen: (row: ResourceRow) => void = () => {};
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private filter: AutoConversationFilter = 'all';
  @Local private actions: AllChatActions = new AllChatActions();
  @Local private busyKeys: string[] = [];
  @Local private clock: number = Date.now();
  @Local private paneWidth: number = 0;
  private archiveUndoEntry: FilingUndo | undefined = undefined;
  private archiveUndoAction: (() => void) | undefined = undefined;
  private clockTimer: number = -1;
  @Local private connectionRevision: number = 0;
  private observedModel: ClientModel | undefined = undefined;
  private releaseConnection: (() => void) | undefined = undefined;
  private itemsDataSource: ArrayDataSource<BoundAutoConversation> = new ArrayDataSource<BoundAutoConversation>();
  private mounted: boolean = false;
  private scopeEpoch: number = 0;

  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }

  private itemRenderKey(item: BoundAutoConversation): string {
    return item.row.key() + ':' + (item.updated_at || '') + ':' + String(this.isPinnedConversation(item.row)) + ':' +
      String(this.isBusy(item.row)) + ':' + String(this.canMutate(item.row));
  }

  private syncItemsDataSource(forceNotify: boolean = false): void {
    this.itemsDataSource.replaceAll(this.visibleItems, (item: BoundAutoConversation) => this.itemRenderKey(item), forceNotify);
  }

  @Monitor('visibleItems')
  private onVisibleItemsChanged(): void {
    this.syncItemsDataSource(false);
  }

  @Monitor('busyKeys', 'actions.pending', 'model.sidebarConfig')
  private onItemRenderStateChanged(): void {
    this.syncItemsDataSource(false);
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.onModelReset();
    this.filter = this.initialFilter;
    this.syncItemsDataSource(false);
    if (this.clockTimer !== -1) clearInterval(this.clockTimer);
    this.clockTimer = setInterval(() => { this.clock = Date.now(); }, 60000);
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.scopeEpoch++;
    this.releaseConnection?.();
    this.releaseConnection = undefined;
    this.observedModel = undefined;
    this.busyKeys = [];
    if (this.clockTimer !== -1) {
      clearInterval(this.clockTimer);
      this.clockTimer = -1;
    }
    this.actions.close();
    this.clearArchiveUndoToast();
  }

  @Monitor('model', 'model.profile', 'connectionRevision')
  onModelReset(): void {
    if (!this.mounted) return;
    if (this.observedModel !== this.model) {
      this.releaseConnection?.();
      const owner = this.model;
      this.observedModel = owner;
      this.releaseConnection = observeClientConnection(owner, (): void => {
        if (this.mounted && this.model === owner) this.connectionRevision++;
      });
    }
    this.scopeEpoch++;
    this.filter = 'all';
    this.busyKeys = [];
    this.clearArchiveUndoToast();
    this.actions.bind(this.model);
    if (this.history) {
      this.history.refresh(this.model, true).catch(() => undefined);
    }
  }

  // A newer write clears actions.undo; dismiss only this archive's toast when its own Undo action is invalidated.
  @Monitor('actions.undo')
  onUndoChanged(): void {
    if (!this.archiveUndoAction) return;
    if (this.actions.undo === this.archiveUndoEntry) return;
    this.clearArchiveUndoToast();
  }

  private clearArchiveUndoToast(): void {
    const action = this.archiveUndoAction;
    this.archiveUndoEntry = undefined;
    this.archiveUndoAction = undefined;
    if (action) toastCenter.dismissAction(action);
  }

  @Monitor('model.connected', 'model.conversations', 'model.sidebarConfig', 'model.features')
  onConversationsUpdated(): void {
    if (!this.mounted) return;
    this.actions.bind(this.model);
    if (this.history) {
      this.history.refresh(this.model, true).catch(() => undefined);
    }
  }

  private toInput(row: ResourceRow): BoundAutoConversation {
    const data = row.data();
    const sid = row.session || row.id;
    return {
      row,
      id: row.id,
      session_id: sid,
      machine_id: row.machine,
      group: row.group,
      manager: row.manager,
      title: sidebarConversationTitle(row, tr),
      origin: Wire.text(data, 'origin'),
      kind: Wire.text(data, 'kind'),
      automatic: Wire.bool(data, 'automatic'),
      main: Wire.bool(data, 'main'),
      archived: Wire.bool(data, 'archived'),
      state: Wire.text(data, 'state') || row.state,
      status: Wire.text(data, 'status'),
      updated_at: Wire.text(data, 'updated_at'),
      created_at: Wire.text(data, 'created_at'),
      last_text: Wire.text(data, 'last_text') || row.detail
    };
  }

  @Computed get knownTaskIds(): string[] {
    if (!this.history) return [];
    const _rev = this.history.revision;
    return this.history.known(this.model.scope()).taskSessionIds(this.model.conversations);
  }

  @Computed get partition(): AutoConversationsPartition<BoundAutoConversation> {
    const inputs = this.model.conversations.map((row: ResourceRow) => this.toInput(row));
    return partitionAutoConversations(inputs, {
      mainId: this.model.mainId,
      mainMachineId: this.model.mainMachineId,
      group: this.model.profile.id,
      manager: this.model.profile.manager,
      hubSays: this.model.demo || this.model.features.includes(AUTO_CONVERSATION_FEATURE),
      knownTaskIds: this.knownTaskIds
    });
  }

  @Computed get visibleItems(): BoundAutoConversation[] {
    return filterAutoConversations(this.partition, this.filter);
  }

  private rowSessionId(row: ResourceRow): string {
    return row.session || row.id;
  }

  private rowBusyKey(row: ResourceRow): string {
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), row.machine, this.rowSessionId(row)]);
  }

  private targetOf(row: ResourceRow): ChatActionTarget {
    return new ChatActionTarget(this.model, row);
  }

  private isBusy(row: ResourceRow): boolean {
    const key = this.rowBusyKey(row);
    return this.busyKeys.includes(key) || this.actions.pending.includes(key);
  }

  private isPinnedConversation(row: ResourceRow): boolean {
    return this.actions.isPinnedConversation(this.targetOf(row));
  }

  private canMutate(row: ResourceRow): boolean {
    return this.actions.canChangeChat(this.targetOf(row));
  }

  private sourceOf(item: BoundAutoConversation): string {
    return sourceOfAutoConversation(item, this.knownTaskIds) || '';
  }

  private rowDetail(item: BoundAutoConversation): string {
    const source = this.sourceOf(item);
    const sourceText = this.filter === 'all' && source ? tr(autoConversationSourceLabelKey(source as AutoConversationSourceId)) : '';
    const state = assistantChatState(item.row);
    let activityText = '';
    if (state === 'needs_you') activityText = tr('phone_todo_section_needs');
    else if (state === 'working') activityText = tr('phone_todo_section_working');
    else if (state === 'background_working') activityText = tr('voice_run_held');
    else if (state === 'background_waiting') activityText = tr('agent_group_background');
    else if (state === 'unread') activityText = tr('phone_sidebar_unread');
    else {
      const locale = this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language;
      activityText = phoneWhenText(item.updated_at || item.created_at || '', this.clock, locale);
    }
    return [sourceText, activityText].filter((part: string) => !!part).join(' · ');
  }

  private async runChatAction(action: () => Promise<boolean>): Promise<void> {
    if (!this.mounted) return;
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), epoch = this.scopeEpoch;
    const ok = await action();
    if (!this.mounted || epoch !== this.scopeEpoch || owner !== this.model || !owner.owns(generation, scope)) return;
    if (ok && this.actions.notice && !this.actions.failure) {
      Haptics.success();
      toastCenter.success(tr(this.actions.notice));
    } else if (this.actions.notice && this.actions.failure) {
      Haptics.error();
      toastCenter.error(this.actions.notice === 'from_hub' ? this.actions.detail : trError(this.actions.notice));
    }
  }

  private confirmArchiveRow(row: ResourceRow): void {
    if (!this.mounted || !this.canMutate(row) || this.isBusy(row)) return;
    void this.archiveRow(row);
  }

  private async archiveRow(row: ResourceRow): Promise<void> {
    if (!this.mounted) return;
    const owner = this.model;
    const sid = this.rowSessionId(row);
    if (!this.canMutate(row) || !sid) return;
    const busyKey = this.rowBusyKey(row);
    if (this.busyKeys.includes(busyKey)) return;
    const path = '/api/v1/assistant/conversations/' + segment(sid) + '/archive';
    if (owner.operationBlocked(path)) {
      toastCenter.error(tr('pending_action'));
      return;
    }
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const epoch = this.scopeEpoch;
    this.busyKeys = this.busyKeys.concat([busyKey]);
    try {
      const undoEntry = await this.actions.archive(this.targetOf(row));
      if (!this.mounted || epoch !== this.scopeEpoch || owner !== this.model || !owner.owns(generation, scope)) return;
      if (this.actions.failure && this.actions.notice) {
        Haptics.error();
        toastCenter.error(this.actions.notice === 'from_hub' ? this.actions.detail : trError(this.actions.notice));
      } else if (undoEntry) {
        if (this.actions.undo !== undoEntry || this.actions.notice !== 'phone_chat_archived') return;
        Haptics.success();
        this.clearArchiveUndoToast();
        const undoAction = (): void => {
          if (!this.mounted || epoch !== this.scopeEpoch || owner !== this.model || !owner.owns(generation, scope)) return;
          this.actions.undoEntry(undoEntry).then((outcome: UndoOutcome) => {
            if (!this.mounted || epoch !== this.scopeEpoch || owner !== this.model || !owner.owns(generation, scope)) return;
            if (!outcome.current) return;
            if (outcome.succeeded) {
              Haptics.success();
              toastCenter.success(tr(this.actions.notice));
            } else if (this.actions.failure && this.actions.notice) {
              Haptics.error();
              toastCenter.error(this.actions.notice === 'from_hub' ? this.actions.detail : trError(this.actions.notice));
            }
          }).catch(() => {
            if (this.mounted && epoch === this.scopeEpoch && owner === this.model && owner.owns(generation, scope)) {
              Haptics.error();
              toastCenter.error(trError('failed'));
            }
          });
        };
        this.archiveUndoEntry = undoEntry;
        this.archiveUndoAction = undoAction;
        toastCenter.success(tr('phone_chat_archived'), tr('phone_chat_undo'), undoAction);
      } else if (this.actions.notice === 'phone_chat_archived') {
        Haptics.success();
        toastCenter.success(tr('phone_chat_archived'));
      }
    } finally {
      if (this.mounted) {
        this.busyKeys = this.busyKeys.filter((entry: string) => entry !== busyKey);
      }
    }
  }

  private filterChipSymbol(filterId: AutoConversationFilter): Resource {
    if (filterId === 'all') return Symbols.spaces;
    if (filterId === 'mine') return $r('sys.symbol.person');
    if (filterId === 'automatic') return $r('sys.symbol.wand_and_stars');
    return assistantSourceSymbol(filterId);
  }

  @Builder filterChip(label: string, count: number, filterId: AutoConversationFilter) {
    Button({ type: ButtonType.Capsule }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(this.filterChipSymbol(filterId))
          .fontSize('13vp')
          .fontColor([this.filter === filterId ? Colors.link : Colors.secondary])
        Text(label + ' ' + String(count))
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(this.filter === filterId ? Colors.link : Colors.secondary)
          .maxLines(1)
      }
    }
    .constraintSize({ minHeight: Tokens.controlBar })
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .margin({ right: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(this.filter === filterId ? Colors.needsWash : Colors.control)
    .accessibilitySelected(this.filter === filterId)
    .onClick(() => {
      Haptics.selection();
      this.filter = filterId;
    })
    .id('auto.chats.filter.' + filterId)
  }

  @Builder rowActionsMenu(row: ResourceRow) {
    Menu() {
      if (this.canMutate(row)) {
        if (this.actions.canPinConversation(this.targetOf(row))) {
          MenuItem({
            content: tr('phone_chat_pin_ordinary'),
            symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.pin'))
          })
            .enabled(!this.isBusy(row))
            .onClick(() => { void this.runChatAction(() => this.actions.pinConversation(this.targetOf(row))); })
            .id('auto.chats.menu.pin_ordinary.' + this.rowSessionId(row))
        }
        if (this.actions.canUnpinConversation(this.targetOf(row))) {
          MenuItem({
            content: tr('phone_chat_unpin_ordinary'),
            symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.pin'))
          })
            .enabled(!this.isBusy(row))
            .onClick(() => { void this.runChatAction(() => this.actions.unpinConversation(this.targetOf(row))); })
            .id('auto.chats.menu.unpin_ordinary.' + this.rowSessionId(row))
        }

        MenuItem({
          content: tr('archive'),
          symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.archivebox'))
        })
          .enabled(!this.isBusy(row))
          .onClick(() => this.confirmArchiveRow(row))
          .id('auto.chats.menu.archive.' + this.rowSessionId(row))
      }
    }
  }

  @Builder chatCard(item: BoundAutoConversation) {
    Row({ space: Tokens.spaceM }) {
      Column({ space: Tokens.spaceXxs }) {
        AssistantChatTitle({
          title: item.title || tr('phone_new_chat_title'),
          source: this.sourceOf(item),
          showDirectionBadges: this.showDirectionBadges,
          isDirection: false,
          identity: 'auto.chats.mark.' + (item.session_id || item.id)
        }).width('100%')

        if (this.rowDetail(item)) {
          Text(this.rowDetail(item))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)
      .onClick(() => {
        Haptics.tap();
        this.onClose();
        this.onOpen(item.row);
      })

      AssistantChatStateMark({
        state: assistantChatState(item.row),
        identity: 'auto.chats.state.' + (item.session_id || item.id)
      })

      if (this.canMutate(item.row)) {
        Button({ type: ButtonType.Circle }) {
          if (this.isBusy(item.row)) {
            LoadingProgress().width(14).height(14).color(Colors.link)
          } else {
            Row({ space: 2.5 }) {
              ForEach([0, 1, 2], (_dot: number) => {
                Circle().width(3).height(3).fill(Colors.secondary)
              }, (dot: number) => String(dot))
            }
          }
        }
        .width(Tokens.controlBar)
        .height(Tokens.controlBar)
        .padding(0)
        .backgroundColor(Color.Transparent)
        .accessibilityText(tr('more'))
        .enabled(!this.isBusy(item.row))
        .bindMenu(this.rowActionsMenu(item.row))
        .id('auto.chats.more.' + (item.session_id || item.id))
      }
    }
    .width('100%')
    .constraintSize({ minHeight: Tokens.controlTouch })
    .padding({ left: Tokens.spaceL, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .alignItems(VerticalAlign.Center)
    .id('auto.chats.row.' + (item.session_id || item.id))
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('flow_all_chats'),
        subtitle: this.model.allChatsTotal() ? tr('phone_all_chats_total').replace('{count}', this.model.allChatsTotal()) : '',
        closeIdentity: 'auto.chats.close',
        showDivider: true,
        onClose: () => this.onClose()
      })

      Column({ space: Tokens.spaceS }) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          this.filterChip(tr('all'), this.partition.all.length, 'all')
          this.filterChip(tr('phone_all_chats_mine'), this.partition.mine.length, 'mine')
          this.filterChip(tr('automatic'), this.partition.auto.length, 'automatic')
          ForEach(this.partition.groups, (group: AutoConversationGroup<BoundAutoConversation>) => {
            this.filterChip(tr(autoConversationSourceLabelKey(group.source)), group.sessions.length, group.source)
          }, (group: AutoConversationGroup<BoundAutoConversation>) => group.source + ':' + String(group.sessions.length))
        }
        .width('100%')
        .id('auto.chats.filters')

        if (this.visibleItems.length === 0) {
          Column({ space: Tokens.spaceS }) {
            SymbolGlyph(Symbols.persona).fontSize('26vp').fontColor([Colors.secondary])
            Text(tr('phone_all_chats_empty'))
              .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .textAlign(TextAlign.Center)
            Text(tr('phone_all_chats_empty_detail'))
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .textAlign(TextAlign.Center)
              .constraintSize({ maxWidth: 320 })
          }
          .width('100%')
          .layoutWeight(1)
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
          .id('auto.chats.empty')
        } else {
          List({ space: Tokens.spaceS }) {
            LazyForEach(this.itemsDataSource, (item: BoundAutoConversation) => {
              if (this.canMutate(item.row)) {
                ListItem() {
                  this.chatCard(item)
                }
                .bindContextMenu(this.rowActionsMenu(item.row), ResponseType.LongPress)
              } else {
                ListItem() {
                  this.chatCard(item)
                }
              }
            }, (item: BoundAutoConversation) => this.itemRenderKey(item))
          }
          .cachedCount(6)
          .width('100%')
          .layoutWeight(1)
          .scrollBar(BarState.Auto)
        }
      }
      .width('100%')
      .layoutWeight(1)
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
    })
    .id('auto.chats.sheet')
  }
}
