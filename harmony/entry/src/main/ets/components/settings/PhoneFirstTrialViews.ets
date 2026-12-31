import { LengthMetrics } from '@kit.ArkUI';
import { readConversationGroups } from '../../core/ConversationGroups';
import type { ConversationGroup, GroupColor } from '../../core/ConversationGroups';
import { conversationPinsSupported, isConversationPinned } from '../../core/ConversationPins';
import {
  filterPhoneHistoryRows,
  formatPhoneBarAccessibilityLabel,
  partitionPhoneChatHistory,
  PHONE_CHATS_FIXED_LEADING_ID,
  PHONE_CHATS_FIXED_TRAILING_ID,
  PHONE_CHATS_MIN_TOUCH_TARGET_VP,
  PHONE_CHATS_RESTING_INPUT_HEIGHT_VP,
  PHONE_CHATS_TAB_HEIGHT_VP,
  PhoneBarOrder,
  resolvePhoneHistorySwipeAction
} from '../../core/PhoneChats';
import type {
  PhoneBarCard,
  PhoneHistoryGroupSection,
  PhoneHistoryPartition,
  PhoneHistoryRowInput,
  PhoneHistorySectionKind
} from '../../core/PhoneChats';
import { isDeletedConversation } from '../../core/RemovalRules';
import { Colors } from '../../design/Colors';
import { ButtonStyles } from '../../design/Controls';
import { Motion } from '../../design/Motion';
import { PhoneIconButton, PhoneStyle } from '../../design/PhoneStyle';
import { tr } from '../../design/Strings';
import { Symbols } from '../../design/Symbols';
import { Tokens } from '../../design/Tokens';
import { AllChatActions, ChatActionTarget, ConversationGroupActions } from '../../models/AllChatActions';
import { assistantChatSource, assistantChatState, sidebarConversationTitle, SidebarTaskHistory } from '../../models/AssistantRecentChats';
import { ClientModel } from '../../models/ClientModel';
import { DeviceLook } from '../../models/DeviceLook';
import { PhoneChatsController } from '../../models/PhoneChatsController';
import { ResourceRow, Wire } from '../../models/Wire';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

function groupDotColor(color: GroupColor): ResourceColor {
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

function phoneBarSymbol(card: PhoneBarCard): Resource {
  const id = card.id;
  if (id === PHONE_CHATS_FIXED_LEADING_ID || id === 'persona') return Symbols.persona;
  if (id === PHONE_CHATS_FIXED_TRAILING_ID || id === 'more') return $r('sys.symbol.square_grid_2x2');
  if (id === 'agents') return Symbols.agents;
  if (id === 'home' || id === 'overview') return $r('sys.symbol.sun_max');
  if (id === 'inbox') return $r('sys.symbol.inbox');
  if (id === 'todos' || id === 'todo') return $r('sys.symbol.list_checkmark');
  if (id === 'kb' || id === 'knowledge') return $r('sys.symbol.book');
  if (id === 'health') return $r('sys.symbol.heart');
  if (id === 'routines' || id === 'schedules') return $r('sys.symbol.alarm');
  if (id === 'recordings') return Symbols.agents;
  if (id === 'machines' || id === 'resources' || id === 'devices') return $r('sys.symbol.matebook_and_phone_fill');
  if (id === 'projects') return Symbols.folder;
  if (id === 'applications') return Symbols.apps;
  if (id === 'review-center' || id === 'review_center') return $r('sys.symbol.text_bubble_left_2');
  return Symbols.spaces;
}

function phoneBarTint(card: PhoneBarCard): ResourceColor {
  const id = card.id;
  if (id === 'agents') return Colors.indigo;
  if (id === 'inbox') return Colors.working;
  if (id === 'todos' || id === 'todo') return Colors.link;
  if (id === 'kb' || id === 'knowledge') return Colors.ai;
  if (id === 'health') return Colors.danger;
  if (id === 'machines' || id === 'resources' || id === 'devices') return Colors.teal;
  if (id === 'home' || id === 'overview') return Colors.workingMark;
  return Colors.ink;
}

function stateDotColor(state: string): ResourceColor {
  if (state === 'needs_you') return Colors.needs;
  if (state === 'working') return Colors.working;
  if (state === 'background_working' || state === 'background_waiting') return Colors.secondary;
  if (state === 'unread') return Colors.unread;
  return Color.Transparent;
}

/**
 * Two-stroke history glyph matching iOS `HistoryMark` (#42803 / #43491).
 */
@ComponentV2
export struct PhoneHistoryMark {
  @Param roomy: boolean = false;
  @Param tint: ResourceColor = Colors.ink;

  build() {
    Column({ space: this.roomy ? 5 : 4 }) {
      Row()
        .width(this.roomy ? 18 : 16)
        .height(2)
        .borderRadius(1)
        .backgroundColor(this.tint)
      Row()
        .width(this.roomy ? 12 : 10)
        .height(2)
        .borderRadius(1)
        .backgroundColor(this.tint)
    }
    .alignItems(HorizontalAlign.Start)
    .justifyContent(FlexAlign.Center)
    .accessibilityLevel('no')
  }
}

/**
 * Before/After visual preview thumbnail for Settings › Labs › This Device › Chats first.
 */
@ComponentV2
export struct PhoneChatsLabPreview {
  @Param enabled: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Builder private miniPhone(isTrial: boolean, selected: boolean) {
    Column({ space: 6 }) {
      Row({ space: 4 }) {
        if (isTrial) {
          PhoneHistoryMark({ roomy: false, tint: Colors.ink })
        } else {
          Circle().width(10).height(10).fill(Colors.action)
        }
        Blank().layoutWeight(1)
        SymbolGlyph(Symbols.edit).fontSize('11vp').fontColor([Colors.secondary]).accessibilityLevel('no')
      }
      .width('100%')
      .padding({ left: 6, right: 6, top: 6 })

      Column({ space: 4 }) {
        Row()
          .width('68%')
          .height(6)
          .borderRadius(3)
          .backgroundColor(Colors.control)
        Row()
          .width('52%')
          .height(6)
          .borderRadius(3)
          .backgroundColor(isTrial ? Colors.aiWash : Colors.control)
      }
      .width('100%')
      .padding({ left: 6, right: 6 })
      .alignItems(HorizontalAlign.Start)
      .layoutWeight(1)
      .justifyContent(FlexAlign.Center)

      Row({ space: 6 }) {
        SymbolGlyph(isTrial ? Symbols.persona : Symbols.agents)
          .fontSize('10vp')
          .fontColor([isTrial ? Colors.action : Colors.secondary])
          .accessibilityLevel('no')
        if (!isTrial) {
          SymbolGlyph(Symbols.spaces).fontSize('10vp').fontColor([Colors.secondary]).accessibilityLevel('no')
        }
        SymbolGlyph(Symbols.more).fontSize('10vp').fontColor([Colors.secondary]).accessibilityLevel('no')
      }
      .width('100%')
      .justifyContent(FlexAlign.SpaceEvenly)
      .padding({ top: 4, bottom: 5 })
      .backgroundColor(Colors.grouped)
      .borderRadius({ bottomLeft: 10, bottomRight: 10 })
    }
    .layoutWeight(1)
    .height(74)
    .backgroundColor(Colors.canvas)
    .borderRadius(10)
    .border({
      width: selected ? 1.5 : 0.5,
      color: selected ? Colors.action : PhoneStyle.cardBorder(this.env.dark),
      radius: 10
    })
    .accessibilityGroup(true)
    .accessibilityText(tr(isTrial ? 'labs_phone_chats_title' : 'labs_phone_chats_preview_default'))
    .accessibilitySelected(selected)
  }

  build() {
    Row({ space: Tokens.spaceM }) {
      this.miniPhone(false, !this.enabled)
      this.miniPhone(true, this.enabled)
    }
    .width('100%')
    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceM })
    .id('settings.labs.phone_chats.preview')
  }
}

/**
 * Bottom shortcut strip for opt-in Chats-first mode:
 * Fixed `Chats` (leading) and `More` (trailing) ends + up to 4 editable shortcuts.
 * No duplicate alert badge on `More`; screen readers announce waiting work.
 */
@ComponentV2
export struct PhoneChatsBarStrip {
  @Require @Param controller: PhoneChatsController;
  @Param activeChoiceId: string = PHONE_CHATS_FIXED_LEADING_ID;
  @Event onSelectTab: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onBeginDragFromBar: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onUnpinQuick: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private stripRectX: number = 0;
  @Local private stripRectY: number = 0;
  @Local private stripWidth: number = 0;
  @Local private stripHeight: number = PHONE_CHATS_TAB_HEIGHT_VP;

  private tabAccessibilityLabel(card: PhoneBarCard): string {
    return formatPhoneBarAccessibilityLabel(
      card,
      this.controller.displayWaiting,
      this.controller.editingBar,
      this.controller.canMoveCard(card.id),
      {
        waitingForYou: tr('phone_chats_waiting_for_you'),
        needsYouCount: (count: number): string => tr('phone_chats_needs_you_count').replace('{count}', String(count)),
        edit: tr('edit'),
        separator: ', '
      }
    );
  }

  private showBadge(card: PhoneBarCard): boolean {
    if (this.controller.editingBar) return false;
    if (card.id === PHONE_CHATS_FIXED_TRAILING_ID) return false;
    return card.needs && card.count > 0;
  }

  @Builder private tabContextMenu(card: PhoneBarCard) {
    Menu() {
      if (!this.controller.editingBar && this.controller.canMoveCard(card.id)) {
        MenuItem({ content: tr('phone_chats_return_to_more') })
          .onClick(() => {
            Haptics.selection();
            this.onUnpinQuick(card);
          })
          .id('phone_chats.tab.menu.unpin.' + card.id)
      }
    }
  }

  build() {
    Row({ space: 0 }) {
      ForEach(this.controller.displayTabs, (card: PhoneBarCard) => {
        Button({ type: ButtonType.Normal }) {
          Stack({ alignContent: Alignment.Center }) {
            if (card.id === this.activeChoiceId && !this.controller.editingBar) {
              Row()
                .width(56)
                .height(38)
                .borderRadius(19)
                .backgroundColor(Colors.control)
                .hitTestBehavior(HitTestMode.None)
                .accessibilityLevel('no')
            }
            Stack({ alignContent: Alignment.TopEnd }) {
              SymbolGlyph(phoneBarSymbol(card))
                .fontSize('21vp')
                .fontColor([
                  this.controller.editingBar
                    ? (this.controller.canMoveCard(card.id) ? Colors.ink : Colors.secondary)
                    : (card.id === this.activeChoiceId ? Colors.action : Colors.secondary)
                ])
                .accessibilityLevel('no')
              if (this.showBadge(card)) {
                Text(card.count > 99 ? '99+' : String(card.count))
                  .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('badge'))
                  .maxFontScale(Tokens.typeMaxScale('badge'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontWeight(FontWeight.Bold)
                  .fontColor(Colors.onAction)
                  .textAlign(TextAlign.Center)
                  .constraintSize({ minWidth: 16, minHeight: 16 })
                  .padding({ left: 4, right: 4 })
                  .borderRadius(9)
                  .backgroundColor(Colors.action)
                  .border({ width: 1.5, color: Colors.canvas, radius: 9 })
                  .offset({ x: 10, y: -6 })
                  .hitTestBehavior(HitTestMode.None)
                  .accessibilityLevel('no')
                  .id('phone_chats.tab.badge.' + card.id)
              }
            }
            .width(34)
            .height(34)
            .alignContent(Alignment.Center)
          }
          .width('100%')
          .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_TAB_HEIGHT_VP })
        }
        .layoutWeight(1)
        .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_TAB_HEIGHT_VP })
        .padding(0)
        .backgroundColor(Color.Transparent)
        .enabled(!this.controller.editingBar || this.controller.canMoveCard(card.id))
        .opacity(this.controller.liftCardId === card.id ? 0.35 : 1)
        .accessibilityText(this.tabAccessibilityLabel(card))
        .accessibilitySelected(card.id === this.activeChoiceId && !this.controller.editingBar)
        .bindContextMenu(this.tabContextMenu(card), ResponseType.LongPress)
        .gesture(
          GestureGroup(
            GestureMode.Sequence,
            LongPressGesture({ duration: 240 })
              .onAction(() => {
                if (!this.controller.canMoveCard(card.id)) return;
                Haptics.tap();
                this.onBeginDragFromBar(card);
                this.controller.beginCardDrag(card.id, true);
              }),
            PanGesture({ fingers: 1, distance: 4 })
              .onActionUpdate((event: GestureEvent) => {
                if (this.controller.liftCardId !== card.id) return;
                const finger = event.fingerList[0];
                if (!finger) return;
                const others = Math.max(0, this.controller.displayTabs.length - 3);
                const slot = PhoneBarOrder.slotAtPoint(
                  finger.windowX,
                  finger.windowY,
                  { minX: this.stripRectX, minY: this.stripRectY, width: this.stripWidth, height: this.stripHeight },
                  others,
                  false
                );
                this.controller.updateCardDragSlot(slot);
              })
              .onActionEnd((event: GestureEvent) => {
                if (this.controller.liftCardId !== card.id) return;
                const draggedUp = event.offsetY < -44;
                if (this.controller.endCardDrag(false, draggedUp)) {
                  Haptics.selection();
                }
              })
              .onActionCancel(() => {
                if (this.controller.liftCardId === card.id) {
                  this.controller.endCardDrag(true, false);
                }
              })
          )
        )
        .onClick(() => {
          Haptics.tap();
          if (this.controller.editingBar) {
            this.controller.chooseBarCard(card.id);
          } else {
            this.onSelectTab(card);
          }
        })
        .id('phone_chats.tab.' + card.id)
      }, (card: PhoneBarCard) => card.id + ':' + String(card.count) + ':' + (this.controller.editingBar ? 'e' : 'n'))
    }
    .width('100%')
    .constraintSize({ minHeight: PHONE_CHATS_TAB_HEIGHT_VP })
    .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 2, bottom: 4 })
    .backgroundColor(Colors.canvas)
    .border({ width: { top: PhoneStyle.surfaceEdgeWidth(0.5) }, color: Colors.divider })
    .animation(this.env.reduceMotion ? undefined : Motion.state(false))
    .onAreaChange((_old: Area, area: Area) => {
      this.stripWidth = Number(area.width) || 0;
      this.stripHeight = Number(area.height) || PHONE_CHATS_TAB_HEIGHT_VP;
      this.stripRectX = Number(area.globalPosition?.x) || 0;
      this.stripRectY = Number(area.globalPosition?.y) || 0;
    })
    .id('phone_chats.bar')
  }
}

/**
 * Transactional More page for Chats-first mode:
 * - Two-stroke History button + Settings (or Cancel / Done while editing).
 * - Two-column card grid (Agents directly reachable when not on the bar).
 * - Long-press drag and tap-based controls (Add, Move Left, Move Right, Return to More).
 * - Resting search input aligned with the chat composer (`PHONE_CHATS_RESTING_INPUT_HEIGHT_VP`).
 */
@ComponentV2
export struct PhoneChatsMorePage {
  @Require @Param controller: PhoneChatsController;
  @Event onOpenHistory: () => void = (): void => {};
  @Event onOpenSettings: () => void = (): void => {};
  @Event onOpenCard: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onConfirmEdit: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  private searchController: TextInputController = new TextInputController();

  private adjustingCard(): PhoneBarCard | undefined {
    if (!this.controller.adjustingCardId) return undefined;
    return this.controller.displayTabs.find((item: PhoneBarCard) => item.id === this.controller.adjustingCardId);
  }

  @Builder private cardTile(card: PhoneBarCard) {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceM }) {
        Row({ space: Tokens.spaceXs }) {
          Text(card.title)
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (card.needs && card.count > 0) {
            Text(card.count > 99 ? '99+' : String(card.count))
              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.onAction)
              .padding({ left: 6, right: 6, top: 2, bottom: 2 })
              .borderRadius(Tokens.radiusCapsule)
              .backgroundColor(Colors.action)
              .maxLines(1)
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Top)

        Blank().layoutWeight(1)

        Row() {
          SymbolGlyph(phoneBarSymbol(card))
            .fontSize('26vp')
            .fontColor([phoneBarTint(card)])
            .accessibilityLevel('no')
          Blank().layoutWeight(1)
          if (this.controller.editingBar && this.controller.canMoveCard(card.id) && !this.controller.displayFull) {
            SymbolGlyph(Symbols.plus)
              .fontSize('16vp')
              .fontColor([Colors.action])
              .accessibilityLevel('no')
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Bottom)
      }
      .width('100%')
      .constraintSize({ minHeight: 112 })
      .padding(Tokens.spaceL)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.env.dark),
        radius: PhoneStyle.cardRadius
      })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Color.Transparent)
    .enabled(!this.controller.editingBar || (this.controller.canMoveCard(card.id) && !this.controller.displayFull))
    .opacity(this.controller.liftCardId === card.id ? 0.35 :
      (this.controller.editingBar && (this.controller.displayFull || !this.controller.canMoveCard(card.id)) ? 0.55 : 1))
    .accessibilityText(
      card.title +
      (card.needs && card.count > 0 ? ', ' + tr('phone_chats_needs_you_count').replace('{count}', String(card.count)) : '') +
      (this.controller.editingBar && this.controller.canMoveCard(card.id) ? ', ' + tr('phone_chats_pin_to_bar') : '')
    )
    .gesture(
      GestureGroup(
        GestureMode.Sequence,
        LongPressGesture({ duration: 280 })
          .onAction(() => {
            if (!this.controller.canMoveCard(card.id) || (this.controller.editingBar && this.controller.displayFull)) return;
            this.searchController.stopEditing();
            Haptics.tap();
            this.controller.beginCardDrag(card.id, false);
          }),
        PanGesture({ fingers: 1, distance: 4 })
          .onActionUpdate((event: GestureEvent) => {
            if (this.controller.liftCardId !== card.id) return;
            const towardBar = event.offsetY > 40;
            const middleCount = Math.max(0, this.controller.displayTabs.length - 2);
            this.controller.updateCardDragSlot(towardBar ? middleCount : null);
          })
          .onActionEnd(() => {
            if (this.controller.liftCardId !== card.id) return;
            if (this.controller.endCardDrag(false, false)) {
              Haptics.selection();
            }
          })
          .onActionCancel(() => {
            if (this.controller.liftCardId === card.id) {
              this.controller.endCardDrag(true, false);
            }
          })
      )
    )
    .onClick(() => {
      Haptics.tap();
      if (this.controller.editingBar) {
        if (this.controller.chooseBarCard(card.id) === 'added') {
          Haptics.selection();
        }
      } else {
        this.searchController.stopEditing();
        this.onOpenCard(card);
      }
    })
    .id('phone_chats.more.card.' + card.id)
  }

  @Builder private cardGrid(cards: PhoneBarCard[]) {
    Grid() {
      ForEach(cards, (card: PhoneBarCard) => {
        GridItem() {
          this.cardTile(card)
        }
      }, (card: PhoneBarCard) => card.id + ':' + String(card.count) + ':' + (this.controller.editingBar ? 'e' : 'n') + ':' + (this.controller.displayFull ? 'f' : 'o'))
    }
    .columnsTemplate(this.env.fontScale >= 1.75 ? '1fr' : '1fr 1fr')
    .columnsGap(Tokens.spaceM)
    .rowsGap(Tokens.spaceM)
    .width('100%')
  }

  @Builder private headerBar() {
    Row({ space: Tokens.spaceS }) {
      if (this.controller.editingBar) {
        Button(tr('cancel'), { type: ButtonType.Normal })
          .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
          .backgroundColor(Color.Transparent)
          .fontColor(Colors.secondary)
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onClick(() => {
            Haptics.selection();
            this.controller.cancelBarEdit();
          })
          .id('phone_chats.bar.cancel')

        Blank().layoutWeight(1)

        Button(tr('done'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: 72, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .fontWeight(FontWeight.Medium)
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .enabled(!this.controller.liftCardId)
          .onClick(() => {
            Haptics.tap();
            this.onConfirmEdit();
          })
          .id('phone_chats.bar.done')
      } else {
        Button({ type: ButtonType.Circle }) {
          PhoneHistoryMark({ roomy: true, tint: Colors.ink })
        }
        .width(PHONE_CHATS_MIN_TOUCH_TARGET_VP)
        .height(PHONE_CHATS_MIN_TOUCH_TARGET_VP)
        .padding(0)
        .backgroundColor(Colors.surface)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: 24 })
        .accessibilityText(tr('phone_chats_history'))
        .onClick(() => {
          Haptics.tap();
          this.searchController.stopEditing();
          this.onOpenHistory();
        })
        .id('phone_chats.more.history')

        Blank().layoutWeight(1)

        PhoneIconButton({
          symbol: Symbols.gear,
          label: tr('settings'),
          identity: 'phone_chats.more.settings',
          controlDiameter: PHONE_CHATS_MIN_TOUCH_TARGET_VP,
          action: () => {
            this.searchController.stopEditing();
            this.onOpenSettings();
          }
        })
      }
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .alignItems(VerticalAlign.Center)
  }

  @Builder private adjustmentControls(card: PhoneBarCard) {
    Column({ space: Tokens.spaceS }) {
      Text(card.title)
        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.ink)
        .width('100%')

      Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
        if (this.controller.canStepCard(card.id, -1)) {
          Button(tr('phone_chats_move_left'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => {
              Haptics.selection();
              this.controller.stepCard(card.id, -1);
            })
            .id('phone_chats.bar.move_left')
        }
        if (this.controller.canStepCard(card.id, 1)) {
          Button(tr('phone_chats_move_right'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => {
              Haptics.selection();
              this.controller.stepCard(card.id, 1);
            })
            .id('phone_chats.bar.move_right')
        }
        Button(tr('phone_chats_return_to_more'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .backgroundColor(Colors.dangerWash)
          .fontColor(Colors.danger)
          .onClick(() => {
            Haptics.selection();
            this.controller.placeCard(card.id, null);
          })
          .id('phone_chats.bar.return_to_more')
        Button(tr('close'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: PHONE_CHATS_MIN_TOUCH_TARGET_VP, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .backgroundColor(Colors.control)
          .fontColor(Colors.secondary)
          .onClick(() => {
            this.controller.dismissAdjusting();
          })
          .id('phone_chats.bar.adjust_close')
      }
      .width('100%')
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .id('phone_chats.bar.adjust_panel')
  }

  build() {
    Column() {
      this.headerBar()

      Scroll() {
        Column({ space: Tokens.spaceL }) {
          if (this.controller.editingBar && this.adjustingCard()) {
            this.adjustmentControls(this.adjustingCard()!)
          }

          if (this.controller.displayMain.length > 0) {
            this.cardGrid(this.controller.displayMain)
          }

          if (this.controller.displayAway.length > 0) {
            Text(tr('phone_chats_put_away'))
              .fontSize(Tokens.typeSize('sectionHeader', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
              .padding({ top: Tokens.spaceS })
            this.cardGrid(this.controller.displayAway)
          }

          if (this.controller.displayMain.length === 0 && this.controller.displayAway.length === 0 && this.controller.moreQuery.trim()) {
            Text(tr('no_results'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.secondary)
              .width('100%')
              .textAlign(TextAlign.Center)
              .padding({ top: Tokens.spaceXl, bottom: Tokens.spaceXl })
          }

          if (!this.controller.editingBar && !this.controller.moreQuery.trim()) {
            Row() {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph(Symbols.edit).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
                  Text(tr('phone_chats_edit_tab_bar'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
              }
              .backgroundColor(Color.Transparent)
              .accessibilityText(tr('phone_chats_edit_tab_bar'))
              .onClick(() => {
                Haptics.tap();
                this.searchController.stopEditing();
                this.controller.beginBarEdit();
              })
              .id('phone_chats.bar.edit')
            }
            .width('100%')
            .justifyContent(FlexAlign.Center)
          }
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceL })
      }
      .layoutWeight(1)
      .width('100%')
      .scrollBar(BarState.Off)

      if (this.controller.editingBar) {
        Row() {
          Text(tr(this.controller.displayFull ? 'phone_chats_bar_full_hint' : 'phone_chats_bar_edit_hint'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .textAlign(TextAlign.Center)
            .width('100%')
        }
        .width('100%')
        .constraintSize({ minHeight: PHONE_CHATS_RESTING_INPUT_HEIGHT_VP })
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .alignItems(VerticalAlign.Center)
      } else {
        Row({ space: Tokens.spaceS }) {
          Row({ space: Tokens.spaceS }) {
            SymbolGlyph(Symbols.search)
              .fontSize('17vp')
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
            TextInput({
              text: this.controller.moreQuery,
              placeholder: tr('search'),
              controller: this.searchController
            })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .placeholderFont({ size: Tokens.typeSize('bodyUi', this.env.isCompactSlab) })
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
              .backgroundColor(Color.Transparent)
              .padding(0)
              .layoutWeight(1)
              .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
              .onChange((value: string) => {
                this.controller.setMoreQuery(value);
              })
              .id('phone_chats.more.search')
            if (this.controller.moreQuery.length > 0) {
              Button({ type: ButtonType.Circle }) {
                SymbolGlyph($r('sys.symbol.xmark')).fontSize('13vp').fontColor([Colors.secondary]).accessibilityLevel('no')
              }
              .width(36)
              .height(36)
              .responseRegion(ButtonStyles.touchRegion(36))
              .padding(0)
              .backgroundColor(Color.Transparent)
              .accessibilityText(tr('clear'))
              .onClick(() => {
                this.controller.setMoreQuery('');
              })
              .id('phone_chats.more.search_clear')
            }
          }
          .layoutWeight(1)
          .constraintSize({ minHeight: PHONE_CHATS_RESTING_INPUT_HEIGHT_VP })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceM })
          .backgroundColor(Colors.surface)
          .borderRadius(PHONE_CHATS_RESTING_INPUT_HEIGHT_VP / 2)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.cardBorder(this.env.dark),
            radius: PHONE_CHATS_RESTING_INPUT_HEIGHT_VP / 2
          })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .id('phone_chats.more_page')
  }
}

interface BoundHistoryRow extends PhoneHistoryRowInput {
  readonly row: ResourceRow;
}

/**
 * Full-screen conversation history layer over a stationary chat for Chats-first mode:
 * - Main Chat row, Pinned section, existing custom conversation groups, Chats section, search & New Chat
 * - Swiping a pinned row offers Unpin only (never Archive) and blocks archive during optimistic unpin
 * - Respects Reduce Motion and Reduce Transparency
 */
@ComponentV2
export struct PhoneChatsHistoryLayer {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param controller: PhoneChatsController;
  @Require @Param taskHistory: SidebarTaskHistory;
  @Param groupActions: ConversationGroupActions | undefined = undefined;
  @Param selectedConversationKey: string = '';
  @Param visible: boolean = false;
  @Param progress: number = 1;
  @Param reduceTransparency: boolean = false;
  @Event onClose: () => void = (): void => {};
  @Event onOpenChat: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onOpenMain: () => void = (): void => {};
  @Event onNewChat: () => void = (): void => {};
  @Event onOpenSettings: () => void = (): void => {};
  @Event onOpenAllChats: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private actions: AllChatActions = new AllChatActions();
  private searchController: TextInputController = new TextInputController();
  private mounted: boolean = false;

  aboutToAppear(): void {
    this.mounted = true;
    this.actions.bind(this.model);
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.actions.close();
  }

  @Monitor('model', 'model.profile', 'model.connected', 'visible')
  private syncActions(): void {
    this.actions.bind(this.model);
    if (!this.visible && this.controller.historySearch) {
      this.controller.historySearch = '';
    }
  }

  private parsedSidebarConfig(): Record<string, Object> {
    return Wire.parse(this.model.sidebarConfig);
  }

  private parsedGroups(): ConversationGroup[] {
    try {
      return readConversationGroups(this.parsedSidebarConfig()).groups;
    } catch (_) {
      return [];
    }
  }

  private buildPartition(): PhoneHistoryPartition<BoundHistoryRow> {
    const config = this.parsedSidebarConfig();
    const groups = this.parsedGroups();
    const knownTasks = this.taskHistory.known(this.model.scope());
    const wrapped: BoundHistoryRow[] = this.model.conversations.map((row: ResourceRow): BoundHistoryRow => {
      const data = row.readData();
      const id = row.session || row.id;
      const state = assistantChatState(row);
      return {
        row,
        id,
        machine: row.machine || '',
        group: row.group || '',
        manager: row.manager || '',
        title: sidebarConversationTitle(row, tr),
        lastText: Wire.text(data, 'last_text'),
        updatedAt: Wire.text(data, 'updated_at'),
        archived: Wire.bool(data, 'archived'),
        deleted: isDeletedConversation(data),
        unlisted: Wire.bool(data, 'unlisted'),
        isAside: Wire.text(data, 'origin').trim() === 'aside',
        isTaskChat: assistantChatSource(row, knownTasks) === 'task',
        listedInAgents: Wire.bool(data, 'listed_in_agents'),
        needsYou: state === 'needs_you',
        tags: Wire.strings(data, 'tags')
      };
    });
    return partitionPhoneChatHistory(wrapped, {
      mainId: this.model.mainId,
      mainMachineId: this.model.mainMachineId,
      sidebarConfig: config,
      groups,
      order: this.model.conversationOrder,
      includeTasks: Wire.bool(config, 'recent_task_chats'),
      scopeGroup: this.model.profile.id,
      scopeManager: this.model.profile.manager
    });
  }

  private isMainSelected(): boolean {
    if (!this.model.mainId) return false;
    return this.selectedConversationKey === this.model.mainId ||
      this.model.selected.kind === 'conversation' && (this.model.selected.session || this.model.selected.id) === this.model.mainId;
  }

  private canWrite(): boolean {
    return this.model.connected && !this.model.demo &&
      (this.model.viewerRole === undefined || this.model.viewerRole === 'full');
  }

  private swipeActionFor(entry: BoundHistoryRow, section: PhoneHistorySectionKind): 'none' | 'unpin' | 'archive' {
    const config = this.parsedSidebarConfig();
    const bg = Wire.text(config, 'background_supervisor');
    const isMain = entry.id === this.model.mainId && (!this.model.mainMachineId || entry.machine === this.model.mainMachineId);
    const target = new ChatActionTarget(this.model, entry.row);
    const currentlyPinned = isConversationPinned(config, entry.id, entry.tags);
    const pinWritePending = this.actions.pending.includes(target.key);
    const groupWritePending = Boolean(this.groupActions?.busy);
    return resolvePhoneHistorySwipeAction({
      section,
      isMain,
      isBackgroundSupervisor: !!bg && entry.id === bg,
      canWrite: this.canWrite(),
      pinsSupported: conversationPinsSupported(config),
      currentlyPinned,
      pinWritePending,
      groupWritePending,
      optimisticUnpinActive: this.controller.isOptimisticUnpinActive(entry.id)
    });
  }

  private async runUnpin(entry: BoundHistoryRow): Promise<void> {
    const target = new ChatActionTarget(this.model, entry.row);
    const owner = this.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const admit = (): boolean => this.mounted && this.visible && this.model === owner && owner.owns(generation, scope);
    this.controller.markOptimisticUnpin(entry.id, true);
    try {
      await this.actions.unpinConversation(target, admit);
    } finally {
      this.controller.markOptimisticUnpin(entry.id, false);
    }
  }

  private async runPin(entry: BoundHistoryRow): Promise<void> {
    const target = new ChatActionTarget(this.model, entry.row);
    const owner = this.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const admit = (): boolean => this.mounted && this.visible && this.model === owner && owner.owns(generation, scope);
    await this.actions.pinConversation(target, admit);
  }

  private async runArchive(entry: BoundHistoryRow, section: PhoneHistorySectionKind): Promise<void> {
    if (this.swipeActionFor(entry, section) !== 'archive') return;
    const target = new ChatActionTarget(this.model, entry.row);
    const owner = this.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const admit = (): boolean => this.mounted && this.visible && this.model === owner && owner.owns(generation, scope) &&
      !this.controller.isOptimisticUnpinActive(entry.id) &&
      !isConversationPinned(this.parsedSidebarConfig(), entry.id, entry.tags);
    await this.actions.archive(target, admit);
  }

  @Builder private swipeTrailing(entry: BoundHistoryRow, section: PhoneHistorySectionKind) {
    if (this.swipeActionFor(entry, section) === 'unpin') {
      Button(tr('phone_chat_unpin_ordinary'), { type: ButtonType.Normal })
        .constraintSize({ minWidth: 76, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
        .height('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(Colors.action)
        .fontColor(Colors.onAction)
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .onClick(() => {
          Haptics.selection();
          void this.runUnpin(entry);
        })
        .id('phone_chats.history.swipe.unpin.' + entry.id)
    } else if (this.swipeActionFor(entry, section) === 'archive') {
      Button(tr('archive'), { type: ButtonType.Normal })
        .constraintSize({ minWidth: 76, minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
        .height('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(Colors.action)
        .fontColor(Colors.onAction)
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .onClick(() => {
          Haptics.selection();
          void this.runArchive(entry, section);
        })
        .id('phone_chats.history.swipe.archive.' + entry.id)
    }
  }

  @Builder private rowContextMenu(entry: BoundHistoryRow, section: PhoneHistorySectionKind) {
    Menu() {
      if (this.swipeActionFor(entry, section) === 'unpin') {
        MenuItem({ content: tr('phone_chat_unpin_ordinary') })
          .onClick(() => { void this.runUnpin(entry); })
          .id('phone_chats.history.menu.unpin.' + entry.id)
      } else if (this.swipeActionFor(entry, section) === 'archive') {
        if (conversationPinsSupported(this.parsedSidebarConfig())) {
          MenuItem({ content: tr('phone_chat_pin_ordinary') })
            .onClick(() => { void this.runPin(entry); })
            .id('phone_chats.history.menu.pin.' + entry.id)
        }
        MenuItem({ content: tr('archive') })
          .onClick(() => { void this.runArchive(entry, section); })
          .id('phone_chats.history.menu.archive.' + entry.id)
      }
    }
  }

  @Builder private sectionHeading(title: string, color?: ResourceColor) {
    ListItem() {
      Row({ space: Tokens.spaceS }) {
        if (color !== undefined) {
          Circle().width(8).height(8).fill(color).accessibilityLevel('no')
        }
        Text(title)
          .fontSize(Tokens.typeSize('sectionHeader', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceM, bottom: Tokens.spaceXs })
    }
  }

  @Builder private historyRowItem(entry: BoundHistoryRow, section: PhoneHistorySectionKind) {
    ListItem() {
      Row({ space: Tokens.spaceS }) {
        if (stateDotColor(assistantChatState(entry.row)) !== Color.Transparent) {
          Circle()
            .width(8)
            .height(8)
            .fill(stateDotColor(assistantChatState(entry.row)))
            .accessibilityLevel('no')
        }
        Column({ space: 2 }) {
          Text(entry.title || tr('new_chat'))
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontWeight(entry.id === this.selectedConversationKey ? FontWeight.Bold : FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
          if (entry.lastText) {
            Text(entry.lastText.replace(/\n+/g, ' '))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        if (entry.id === this.selectedConversationKey) {
          SymbolGlyph($r('sys.symbol.checkmark'))
            .fontSize('15vp')
            .fontColor([Colors.action])
            .accessibilityLevel('no')
        }
      }
      .width('100%')
      .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .borderRadius(PhoneStyle.cardRadius)
      .backgroundColor(entry.id === this.selectedConversationKey ? Colors.phoneDrawerSelection : Color.Transparent)
    }
    .swipeAction({
      end: this.swipeActionFor(entry, section) !== 'none'
        ? { builder: (): void => { this.swipeTrailing(entry, section); } }
        : undefined
    })
    .bindContextMenu(this.rowContextMenu(entry, section), ResponseType.LongPress)
    .accessibilityText(entry.title || tr('new_chat'))
    .accessibilitySelected(entry.id === this.selectedConversationKey)
    .onClick(() => {
      Haptics.tap();
      this.searchController.stopEditing();
      this.onOpenChat(entry.row);
    })
    .id('phone_chats.history.row.' + entry.id)
  }

  build() {
    Column() {
      Row({ space: Tokens.spaceXs }) {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.spaceS }) {
            Image(this.look.avatarUri || $r('app.media.phone_persona_face'))
              .width(28)
              .height(28)
              .objectFit(ImageFit.Cover)
              .borderRadius(14)
              .accessibilityLevel('no')
            Text(tr('main_chat'))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
            if (this.isMainSelected()) {
              SymbolGlyph($r('sys.symbol.checkmark'))
                .fontSize('15vp')
                .fontColor([Colors.action])
                .accessibilityLevel('no')
            }
          }
          .width('100%')
          .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
          .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
        }
        .layoutWeight(1)
        .padding(0)
        .backgroundColor(Color.Transparent)
        .accessibilityText(tr('main_chat'))
        .accessibilitySelected(this.isMainSelected())
        .onClick(() => {
          Haptics.tap();
          this.searchController.stopEditing();
          this.onOpenMain();
        })
        .id('phone_chats.history.main')

        PhoneIconButton({
          symbol: Symbols.gear,
          label: tr('settings'),
          identity: 'phone_chats.history.settings',
          controlDiameter: PHONE_CHATS_MIN_TOUCH_TARGET_VP,
          action: () => {
            this.searchController.stopEditing();
            this.onOpenSettings();
          }
        })

        PhoneIconButton({
          symbol: 'navigationClose',
          label: tr('close'),
          identity: 'phone_chats.history.close',
          controlDiameter: PHONE_CHATS_MIN_TOUCH_TARGET_VP,
          action: () => {
            this.searchController.stopEditing();
            this.onClose();
          }
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceXs })
      .alignItems(VerticalAlign.Center)

      List({ space: 2 }) {
        if (!this.controller.historySearch.trim()) {
          if (this.buildPartition().pinned.length > 0) {
            this.sectionHeading(tr('phone_sidebar_pinned'))
            ForEach(this.buildPartition().pinned, (entry: BoundHistoryRow) => {
              this.historyRowItem(entry, 'pinned')
            }, (entry: BoundHistoryRow) => 'pin:' + entry.machine + ':' + entry.id + ':' + entry.title + ':' + String(entry.id === this.selectedConversationKey))
          }

          ForEach(this.buildPartition().groups, (grp: PhoneHistoryGroupSection<BoundHistoryRow>) => {
            this.sectionHeading(grp.group.tag, groupDotColor(grp.group.color))
            ForEach(grp.rows, (entry: BoundHistoryRow) => {
              this.historyRowItem(entry, 'group')
            }, (entry: BoundHistoryRow) => 'grp:' + grp.group.tag + ':' + entry.machine + ':' + entry.id + ':' + entry.title + ':' + String(entry.id === this.selectedConversationKey))
          }, (grp: PhoneHistoryGroupSection<BoundHistoryRow>) => 'group:' + grp.group.tag + ':' + String(grp.rows.length))

          if (this.buildPartition().chats.length > 0) {
            this.sectionHeading(tr('phone_chats_history_chats'))
            ForEach(this.buildPartition().chats, (entry: BoundHistoryRow) => {
              this.historyRowItem(entry, 'chats')
            }, (entry: BoundHistoryRow) => 'chat:' + entry.machine + ':' + entry.id + ':' + entry.title + ':' + String(entry.id === this.selectedConversationKey))
          }

          ListItem() {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph(Symbols.persona).fontSize('18vp').fontColor([Colors.secondary]).accessibilityLevel('no')
              Text(tr('flow_all_chats'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary]).accessibilityLevel('no')
            }
            .width('100%')
            .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          }
          .onClick(() => {
            Haptics.tap();
            this.onOpenAllChats();
          })
          .id('phone_chats.history.all_chats')
        } else {
          ForEach(
            filterPhoneHistoryRows(
              this.buildPartition().pinned
                .concat(this.buildPartition().groups.flatMap((g: PhoneHistoryGroupSection<BoundHistoryRow>) => g.rows))
                .concat(this.buildPartition().chats),
              this.controller.historySearch
            ),
            (entry: BoundHistoryRow) => {
              this.historyRowItem(
                entry,
                isConversationPinned(this.parsedSidebarConfig(), entry.id, entry.tags) ? 'pinned' : 'chats'
              )
            },
            (entry: BoundHistoryRow) => 'hit:' + entry.machine + ':' + entry.id + ':' + entry.title
          )
        }
      }
      .cachedCount(8)
      .width('100%')
      .layoutWeight(1)
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, bottom: Tokens.spaceS })
      .scrollBar(BarState.Off)

      Row({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: 6 }) {
            SymbolGlyph(Symbols.edit).fontSize('16vp').fontColor([Colors.onAction]).accessibilityLevel('no')
            Text(tr('phone_new_chat_title'))
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.onAction)
              .maxLines(1)
          }
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
        }
        .backgroundColor(Colors.action)
        .accessibilityText(tr('phone_new_chat_title'))
        .onClick(() => {
          Haptics.tap();
          this.searchController.stopEditing();
          this.onNewChat();
        })
        .id('phone_chats.history.new_chat')

        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.search).fontSize('16vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          TextInput({
            text: this.controller.historySearch,
            placeholder: tr('search'),
            controller: this.searchController
          })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .placeholderFont({ size: Tokens.typeSize('bodyUi', this.env.isCompactSlab) })
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .backgroundColor(Color.Transparent)
            .padding(0)
            .layoutWeight(1)
            .constraintSize({ minHeight: PHONE_CHATS_MIN_TOUCH_TARGET_VP })
            .onChange((value: string) => {
              this.controller.historySearch = value;
            })
            .id('phone_chats.history.search')
          if (this.controller.historySearch.length > 0) {
            Button({ type: ButtonType.Circle }) {
              SymbolGlyph($r('sys.symbol.xmark')).fontSize('12vp').fontColor([Colors.secondary]).accessibilityLevel('no')
            }
            .width(32)
            .height(32)
            .responseRegion(ButtonStyles.touchRegion(32))
            .padding(0)
            .backgroundColor(Color.Transparent)
            .accessibilityText(tr('clear'))
            .onClick(() => {
              this.controller.historySearch = '';
            })
            .id('phone_chats.history.search_clear')
          }
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: PHONE_CHATS_RESTING_INPUT_HEIGHT_VP })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceS })
        .backgroundColor(Colors.surface)
        .borderRadius(PHONE_CHATS_RESTING_INPUT_HEIGHT_VP / 2)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.5),
          color: PhoneStyle.cardBorder(this.env.dark),
          radius: PHONE_CHATS_RESTING_INPUT_HEIGHT_VP / 2
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceM })
      .alignItems(VerticalAlign.Center)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(this.reduceTransparency ? Colors.canvas : Colors.phoneDrawerSurface)
    .backgroundBlurStyle(this.reduceTransparency ? BlurStyle.NONE : BlurStyle.COMPONENT_THIN)
    .expandSafeArea([SafeAreaType.SYSTEM], [SafeAreaEdge.TOP, SafeAreaEdge.BOTTOM])
    .opacity(this.progress)
    .translate({ x: this.env.reduceMotion ? 0 : -(1 - this.progress) * 50 })
    .animation(this.env.reduceMotion ? undefined : Motion.state(false))
    .accessibilityLevel(this.visible ? 'auto' : 'no-hide-descendants')
    .id('phone_chats.history_layer')
  }
}

/**
 * Unified opt-in Chats-first host mounted through `ShellOverlayHost` when the device switch
 * is enabled on compact phones. Renders nothing when off, preserving default layout unchanged.
 */
@ComponentV2
export struct PhoneChatsTrialHost {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param controller: PhoneChatsController;
  @Require @Param taskHistory: SidebarTaskHistory;
  @Param groupActions: ConversationGroupActions | undefined = undefined;
  @Param activeChoiceId: string = PHONE_CHATS_FIXED_LEADING_ID;
  @Param selectedConversationKey: string = '';
  @Param showBar: boolean = false;
  @Param showHistory: boolean = false;
  @Param historyProgress: number = 0;
  @Param bottomBarRoomVp: number = 0;
  @Param compactNavInset: number = 0;
  @Event onSelectTab: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onBeginDragFromBar: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onUnpinQuick: (card: PhoneBarCard) => void = (_card: PhoneBarCard): void => {};
  @Event onOpenHistory: () => void = (): void => {};
  @Event onCloseHistory: () => void = (): void => {};
  @Event onOpenChat: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onOpenMain: () => void = (): void => {};
  @Event onNewChat: () => void = (): void => {};
  @Event onOpenSettings: () => void = (): void => {};
  @Event onOpenAllChats: () => void = (): void => {};
  @Event onConfirmEdit: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Stack({ alignContent: Alignment.TopStart }) {
      if (this.controller.activeMoreShown) {
        Column() {
          PhoneChatsMorePage({
            controller: this.controller,
            onOpenHistory: () => this.onOpenHistory(),
            onOpenSettings: () => this.onOpenSettings(),
            onOpenCard: (card: PhoneBarCard) => this.onSelectTab(card),
            onConfirmEdit: () => this.onConfirmEdit()
          }).layoutWeight(1)
        }
        .width('100%')
        .height('100%')
        .padding({ top: this.compactNavInset, bottom: this.bottomBarRoomVp })
      }
      if (this.showBar) {
        Column() {
          Blank().layoutWeight(1).hitTestBehavior(HitTestMode.None)
          PhoneChatsBarStrip({
            controller: this.controller,
            activeChoiceId: this.activeChoiceId,
            onSelectTab: (card: PhoneBarCard) => this.onSelectTab(card),
            onBeginDragFromBar: (card: PhoneBarCard) => this.onBeginDragFromBar(card),
            onUnpinQuick: (card: PhoneBarCard) => this.onUnpinQuick(card)
          })
        }
        .width('100%')
        .height('100%')
        .hitTestBehavior(HitTestMode.Transparent)
      }
      if (this.showHistory) {
        PhoneChatsHistoryLayer({
          model: this.model,
          look: this.look,
          controller: this.controller,
          taskHistory: this.taskHistory,
          groupActions: this.groupActions,
          selectedConversationKey: this.selectedConversationKey,
          visible: this.showHistory,
          progress: this.historyProgress > 0 ? this.historyProgress : 1,
          reduceTransparency: this.env.reduceMotion,
          onClose: () => this.onCloseHistory(),
          onOpenChat: (row: ResourceRow) => this.onOpenChat(row),
          onOpenMain: () => this.onOpenMain(),
          onNewChat: () => this.onNewChat(),
          onOpenSettings: () => this.onOpenSettings(),
          onOpenAllChats: () => this.onOpenAllChats()
        })
      }
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.Transparent)
    .id('phone_chats.trial_host')
  }
}
