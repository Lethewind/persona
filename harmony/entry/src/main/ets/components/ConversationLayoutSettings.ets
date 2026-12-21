import { composerModelEditor, deviceChatToolRows, conversationPlacementReset, conversationPlacementRows, modelID } from '../core/ConversationPlacements';
import type { ComposerModelChoice, ComposerModelEditor, ComposerModelVariant, ConversationHeaderAction, ConversationPlacementSection } from '../core/ConversationPlacements';
import { savedPromptPlacementReset, savedPromptPlacementRows } from '../core/SavedPromptPlacements';
import { secondaryPlacementReset, secondaryPlacementRows, secondaryPlacementSections, secondarySectionLabel } from '../core/SecondaryPlacements';
import type { SecondaryPlacementGroup, SecondaryPlacementSection } from '../core/SecondaryPlacements';
import { placementEditorWritable, placementMovePatch } from '../core/UIPlacementProjection';
import type { UIPlacementChoice, UIPlacementFormFactor, UIPlacementRow } from '../core/UIPlacementProjection';
import type { UIPlacementEditorStatus } from '../core/UIPlacementReads';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { ClientModel } from '../models/ClientModel';
import { savedPromptsFor, SavedPromptsStore } from '../models/SavedPromptsStore';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { ComposerModelLabel } from './ComposerModelLabel';
import { SidebarLayoutSettings } from './SidebarLayoutSettings';
import { LayoutMoveButtons } from './LayoutMoveButtons';

type LayoutSection = ConversationPlacementSection | SecondaryPlacementSection | 'prompts' | 'device';
const secondaryGroups: SecondaryPlacementGroup[] = ['inbox', 'tasks', 'agents', 'terminal', 'files'];
function groupLabel(group: SecondaryPlacementGroup): string {
  return group === 'tasks' ? 'conversation_layout_tasks' : group;
}

@ComponentV2
export struct ConversationLayoutSettings {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param active: boolean;
  @Local private look: DeviceLook = deviceLook;
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private expandedGroup: SecondaryPlacementGroup | undefined = undefined;
  @Local private styleOpen: boolean = false;
  @Local private pendingStyle: ComposerModelVariant | undefined = undefined;
  @Local private styleInset: number = 0;
  private styleOwner: string = '';
  private get promptStore(): SavedPromptsStore { return savedPromptsFor(this.model); }

  private rows(section: LayoutSection): UIPlacementRow[] {
    if (section === 'device') return deviceChatToolRows(this.formFactor, this.look.hiddenChatTools, this.look.ready);
    if (section === 'prompts') return this.promptRows;
    const read = this.model.publicPlacementRead, status = this.model.publicPlacementEditorStatus;
    if (section === 'header' || section === 'messages' || section === 'composer') {
      return conversationPlacementRows(read, this.formFactor, status, section);
    }
    return secondaryPlacementRows(read, this.formFactor, status, section);
  }

  @Computed get promptRows(): UIPlacementRow[] {
    return savedPromptPlacementRows(this.model.activePrivatePlacements(), this.formFactor,
      this.model.privatePlacementEditorStatus, this.promptStore.promptsFor(this.model));
  }

  aboutToAppear(): void {
    this.model.setPlacementFormFactor(this.formFactor);
    this.loadPrompts();
  }

  @Monitor('active', 'model', 'model.profile', 'model.connected')
  loadPrompts(): void {
    if (this.active) this.promptStore.configure(this.model);
  }

  private noticeKey(status: UIPlacementEditorStatus): string {
    switch (status) {
      case 'loading': return 'conversation_layout_checking';
      case 'saving': return 'saving';
      case 'legacy': return 'conversation_layout_legacy';
      case 'offline':
      case 'unavailable': return 'conversation_layout_offline';
      case 'conflict': return 'conversation_layout_conflict';
      case 'failed': return 'conversation_layout_unconfirmed';
      case 'ready': return '';
    }
  }

  private choices(row: UIPlacementRow): UIPlacementChoice[] {
    if (row.id === 'core/navigation.conversation-row-direction-badge') {
      return row.canRestore ? ['pinned', 'hidden', 'restore'] : ['pinned', 'hidden'];
    }
    if (row.menuOnly) return row.canRestore ? ['more', 'hidden', 'restore'] : ['more', 'hidden'];
    return row.canRestore ? ['pinned', 'more', 'hidden', 'restore'] : ['pinned', 'more', 'hidden'];
  }

  private positionLabel(choice: UIPlacementChoice, section: LayoutSection): string {
    switch (choice) {
      case 'pinned':
        if (section === 'prompts') return tr('conversation_layout_above_draft');
        if (section === 'messages') return tr('conversation_layout_below_message');
        if (section === 'header') return tr('conversation_layout_in_title');
        return tr(section === 'composer' ? 'conversation_layout_in_composer' : 'conversation_layout_shown');
      case 'more':
        if (section === 'prompts') return tr('conversation_layout_in_quick_commands');
        if (section === 'messages') return tr('conversation_layout_in_message_menu');
        return tr(section === 'composer' ? 'conversation_layout_in_tool_menu' : 'conversation_layout_in_more');
      case 'hidden': return tr('conversation_layout_hidden');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private editorKey(): string {
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.formFactor]);
  }

  @Computed get modelStyle(): ComposerModelEditor | undefined {
    return composerModelEditor(this.model.publicPlacementRead, this.formFactor);
  }

  @Computed get modelRow(): UIPlacementRow | undefined {
    return this.rows('composer').find((row: UIPlacementRow) => row.id === modelID);
  }

  @Monitor('active', 'model', 'model.profile', 'model.connected', 'model.publicPlacementRead', 'formFactor')
  closeStaleStyle(): void {
    if (!this.active || !this.model.connected || this.styleOwner !== this.editorKey() || !this.modelStyle) {
      this.styleOpen = false;
      this.pendingStyle = undefined;
    }
  }

  @Monitor('environment.safeBottomPx')
  measureStyleSheet(): void {
    if (this.styleOpen) this.styleInset = nativeSheetInset(this.getUIContext(), 'settings.model.sheet', this.environment.safeBottomPx);
  }

  private modelStyleLabel(choice: ComposerModelVariant): string {
    return tr(choice === 'full' ? 'conversation_layout_model_full' : 'conversation_layout_model_compact');
  }

  private canEditStyle(): boolean {
    return this.active && this.model.connected && this.model.viewerRole === 'full' &&
      placementEditorWritable(this.model.publicPlacementEditorStatus);
  }

  private async editModelStyle(choice: ComposerModelChoice): Promise<void> {
    const key = this.editorKey();
    if (!this.styleOpen || key !== this.styleOwner || !this.canEditStyle() ||
      !this.modelStyle?.choices.includes(choice) || choice === this.modelStyle.variant) return;
    this.pendingStyle = choice === 'restore' ? undefined : choice;
    try {
      await this.model.editComposerModelVariant(this.formFactor, choice);
    } finally {
      if (this.styleOwner === key) this.pendingStyle = undefined;
    }
  }

  private async editBackgroundFold(folded: boolean): Promise<void> {
    if (!this.active || !this.model.connected || this.model.viewerRole !== 'full') return;
    await this.model.setBackgroundFolded(folded, this.formFactor);
  }

  private edit(row: UIPlacementRow, index: number, key: string, section: LayoutSection): void {
    const choice = this.choices(row)[index];
    if (!this.active || key !== this.editorKey() || !choice || choice === row.visibility) return;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (current?.canEdit && current.visibility === row.visibility && (choice !== 'restore' || current.canRestore)) {
      if (section === 'device') void this.look.setChatToolVisible(row.id, choice === 'more');
      else if (section === 'prompts') void this.model.editSavedPromptPlacement(this.formFactor, row.id, choice);
      else if (section === 'header') void this.model.editConversationHeader(this.formFactor, row.id as ConversationHeaderAction, choice);
      else if (section === 'messages' || section === 'composer') void this.model.editConversationActions(this.formFactor, section, row.id, choice);
      else void this.model.editSecondaryPlacement(this.formFactor, section, row.id, choice);
    }
  }

  private move(row: UIPlacementRow, delta: -1 | 1, key: string, section: LayoutSection): void {
    if (!this.active || key !== this.editorKey()) return;
    const read = section === 'prompts' ? this.model.activePrivatePlacements() : this.model.publicPlacementRead;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (!read || !current || current.visibility !== row.visibility ||
      current.moveUp !== row.moveUp || current.moveDown !== row.moveDown) return;
    const patch = placementMovePatch(read, this.formFactor, current, delta);
    if (patch) void this.model.movePlacement(patch);
  }

  private canReset(section: ConversationPlacementSection | 'prompts'): boolean {
    if (!this.active) return false;
    const rows = this.rows(section);
    if (!rows.some((row: UIPlacementRow) => row.canEdit)) return false;
    if (section === 'prompts') {
      const read = this.model.activePrivatePlacements();
      return read !== undefined && savedPromptPlacementReset(read, this.formFactor, rows.map((row: UIPlacementRow) => row.id)) !== undefined;
    }
    const read = this.model.publicPlacementRead;
    return read !== undefined && conversationPlacementReset(read, this.formFactor, section) !== undefined;
  }

  private reset(section: ConversationPlacementSection | 'prompts', key: string): void {
    if (key !== this.editorKey() || !this.canReset(section)) return;
    if (section === 'prompts') {
      void this.model.resetSavedPromptPlacements(this.formFactor, this.promptRows.map((row: UIPlacementRow) => row.id));
    } else {
      void this.model.resetConversationPlacements(this.formFactor, section);
    }
  }

  private groupEditable(group: SecondaryPlacementGroup): boolean {
    return secondaryPlacementSections(group).some((section: SecondaryPlacementSection) =>
      this.rows(section).some((row: UIPlacementRow) => row.canEdit));
  }

  private canResetGroup(group: SecondaryPlacementGroup): boolean {
    const read = this.model.publicPlacementRead;
    return this.active && read !== undefined && this.groupEditable(group) && secondaryPlacementReset(read, this.formFactor, group) !== undefined;
  }

  @Builder detail(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary)
      .width('100%')
  }

  @Builder rowTitle(label: string) {
    Text(label)
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .constraintSize({ maxWidth: '100%' })
      .padding({ right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
  }

  @Builder modelSample(variant: ComposerModelVariant) {
    ComposerModelLabel({ compact: variant === 'compact', name: tr('conversation_layout_sample_model'), effort: tr('medium') })
      .padding(Tokens.gap).backgroundColor(Colors.control).borderRadius(Tokens.capsule).accessibilityLevel('no')
  }

  @Builder modelStyleRow(row: UIPlacementRow) {
    Button({ type: ButtonType.Normal }) {
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        this.rowTitle(tr('model') + ' · ' + this.positionLabel(row.visibility, 'composer'))
        Row({ space: Tokens.gap }) {
          this.modelSample(this.modelStyle?.variant ?? 'full')
          SymbolGlyph(Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }
      }.width('100%')
    }.attributeModifier(ButtonStyles.quiet).width('100%').enabled(this.active && this.model.connected)
      .accessibilityText(tr('conversation_layout_model_style') + ' · ' + this.positionLabel(row.visibility, 'composer') +
        ' · ' + this.modelStyleLabel(this.modelStyle?.variant ?? 'full'))
      .accessibilityDescription(tr('conversation_layout_model_hint'))
      .onClick(() => { this.styleOwner = this.editorKey(); this.styleOpen = true; })
      .id('settings.conversation-layout.model-style')
  }

  @Builder styleChoice(variant: ComposerModelVariant) {
    Button({ type: ButtonType.Normal }) {
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Row({ space: Tokens.gap }) {
          this.rowTitle(this.modelStyleLabel(variant))
          if ((this.pendingStyle ?? this.modelStyle?.variant) === variant) {
            SymbolGlyph(Symbols.check).fontSize(Tokens.symbolFont).fontColor([Colors.link]).accessibilityLevel('no')
          }
        }
        this.modelSample(variant)
      }.width('100%')
    }.attributeModifier(ButtonStyles.quiet).width('100%').enabled(this.canEditStyle())
      .accessibilityText(this.modelStyleLabel(variant))
      .accessibilityDescription(tr(variant === 'compact' ? 'conversation_layout_compact_hint' : 'conversation_layout_full_hint'))
      .accessibilitySelected((this.pendingStyle ?? this.modelStyle?.variant) === variant)
      .onClick(() => { void this.editModelStyle(variant); })
      .id('settings.model.style.' + variant)
  }

  @Builder styleSheet() {
    Scroll() {
      Column({ space: Tokens.gap }) {
        if (this.noticeKey(this.model.publicPlacementEditorStatus)) this.detail(this.noticeKey(this.model.publicPlacementEditorStatus))
        if (this.modelStyle && this.modelRow) {
          this.modelSample(this.pendingStyle ?? this.modelStyle.variant)
          this.detail('conversation_layout_model_hint')
          this.positionRow(this.modelRow, tr('model'), this.styleOwner, 'composer')
          Divider().strokeWidth(Tokens.divider).color(Colors.divider)
          if (this.modelStyle.choices.includes('full')) this.styleChoice('full')
          if (this.modelStyle.choices.includes('compact')) this.styleChoice('compact')
          if (this.modelStyle.choices.includes('restore')) {
            Button(tr('conversation_layout_restore_style')).attributeModifier(ButtonStyles.quiet)
              .enabled(this.canEditStyle()).onClick(() => { void this.editModelStyle('restore'); })
              .id('settings.model.style.restore')
          }
        }
      }.width('100%').padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.page + this.styleInset })
    }.width('100%').id('settings.model.sheet').onAreaChange(() => this.measureStyleSheet())
  }

  @Builder positionRow(row: UIPlacementRow, label: string, key: string, section: LayoutSection) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(label)
      Select(this.choices(row).map((choice: UIPlacementChoice): SelectOption => ({ value: this.positionLabel(choice, section) })))
        .attributeModifier(SelectStyles.inline)
        .selected(this.choices(row).indexOf(row.visibility))
        .value(this.positionLabel(row.visibility, section))
        .enabled(this.active && row.canEdit)
        .accessibilityText(label + ' · ' + this.positionLabel(row.visibility, section))
        .accessibilityDescription(tr('conversation_layout_position_hint'))
        .onSelect((index: number) => this.edit(row, index, key, section))
        .id('settings.conversation-layout.' + row.id)
      if (row.moveUp || row.moveDown) {
        LayoutMoveButtons({ label: label + ' · ' + this.positionLabel(row.visibility, section),
          identity: 'settings.conversation-layout.' + row.id,
          canMoveUp: this.active && row.canEdit && !!row.moveUp, canMoveDown: this.active && row.canEdit && !!row.moveDown,
          onMove: (delta: -1 | 1) => this.move(row, delta, key, section) })
      }
    }.width('100%').padding(Tokens.inset)
  }

  private backgroundFoldOptions(): SelectOption[] {
    return [
      { value: tr('conversation_layout_background_fold') },
      { value: tr('agent_expand') },
    ];
  }

  private backgroundFoldLabel(folded: boolean): string {
    return folded ? tr('conversation_layout_background_fold') : tr('agent_expand');
  }

  @Builder backgroundActivityRow() {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(tr('background_activity'))
      Select(this.backgroundFoldOptions())
        .attributeModifier(SelectStyles.inline)
        .selected(this.model.backgroundFoldEnabled() ? 0 : 1)
        .value(this.backgroundFoldLabel(this.model.backgroundFoldEnabled()))
        .enabled(this.active && this.model.connected && this.model.viewerRole === 'full')
        .accessibilityText(tr('background_activity') + ' · ' +
          this.backgroundFoldLabel(this.model.backgroundFoldEnabled()))
        .accessibilityDescription(tr('conversation_layout_background_activity_hint'))
        .onSelect((index: number) => { void this.editBackgroundFold(index === 0); })
        .id('settings.conversation-layout.background-activity')
    }.width('100%').padding(Tokens.inset)
  }

  @Builder backgroundActivitySection() {
    Column({ space: Tokens.gap }) {
      this.sectionHeading('background_activity')
      Column() {
        this.backgroundActivityRow()
      }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
      this.detail('conversation_layout_background_activity_hint')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder placementRows(section: LayoutSection) {
    Column() {
      ForEach(this.rows(section), (row: UIPlacementRow, index: number) => {
        if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        if (section === 'composer' && row.id === modelID && this.modelStyle) {
          this.modelStyleRow(row)
        } else {
          this.positionRow(row, section === 'prompts' ? row.label : tr(row.label), this.editorKey(), section)
        }
      }, (row: UIPlacementRow, index: number) => this.editorKey() + ':' + row.id + ':' +
        (section === 'prompts' ? row.label : tr(row.label)) + ':' + this.positionLabel(row.visibility, section) +
        ':' + String(row.canEdit) + ':' + String(row.canRestore) + ':' + String(index === 0) + ':' +
        JSON.stringify([row.moveUp, row.moveDown]))
    }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
  }

  @Builder sectionHeading(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .accessibilityGroup(true)
  }

  @Builder areaHeading(key: string) {
    Text(tr(key)).fontSize(Tokens.typeSize('pageTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('pageTitle')).maxFontScale(Tokens.typeMaxScale('pageTitle'))
      .fontWeight(FontWeight.Bold).fontColor(Colors.ink).accessibilityGroup(true)
  }

  @Builder restoreSection(section: ConversationPlacementSection | 'prompts', title: string, key: string) {
    Button(tr('conversation_layout_restore_section'))
      .attributeModifier(ButtonStyles.quiet)
      .enabled(this.canReset(section))
      .accessibilityText(tr(title) + ' · ' + tr('conversation_layout_restore_section'))
      .onClick(() => this.reset(section, key))
      .id('settings.conversation-layout.restore.' + section)
  }

  @Builder secondaryGroup(group: SecondaryPlacementGroup, key: string) {
    Column({ space: Tokens.gap }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.gap }) {
          this.sectionHeading(groupLabel(group))
          Blank().layoutWeight(1)
          SymbolGlyph(this.expandedGroup === group ? Symbols.up : Symbols.down)
            .fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }.width('100%').padding(Tokens.inset)
      }
      .attributeModifier(ButtonStyles.secondary)
      .width('100%').constraintSize({ minHeight: Tokens.touch })
      .accessibilityText(tr(groupLabel(group)))
      .accessibilityDescription(tr(this.expandedGroup === group ? 'agent_collapse' : 'agent_expand'))
      .onClick(() => { this.expandedGroup = this.expandedGroup === group ? undefined : group; })
      .id('settings.conversation-layout.group.' + group)
      if (this.expandedGroup === group) {
        ForEach(secondaryPlacementSections(group), (section: SecondaryPlacementSection) => {
          this.sectionHeading(secondarySectionLabel(section))
          this.placementRows(section)
        }, (section: SecondaryPlacementSection) => section)
        if (this.model.publicPlacementEditorStatus === 'ready' && !this.groupEditable(group)) this.detail('conversation_layout_legacy')
        Button(tr('conversation_layout_restore_group'))
          .attributeModifier(ButtonStyles.quiet)
          .enabled(this.canResetGroup(group))
          .accessibilityText(tr(groupLabel(group)) + ' · ' + tr('conversation_layout_restore_group'))
          .onClick(() => {
            if (this.editorKey() === key && this.canResetGroup(group)) void this.model.resetSecondaryPlacements(this.formFactor, group);
          })
          .id('settings.conversation-layout.restore-group.' + group)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder publicSection(section: ConversationPlacementSection, title: string) {
    Column({ space: Tokens.gap }) {
      this.sectionHeading(title)
      this.placementRows(section)
      if (section === 'header') this.detail('conversation_layout_title_overflow')
      if (this.model.publicPlacementEditorStatus === 'ready' &&
        this.rows(section).every((row: UIPlacementRow) => !row.canEdit)) this.detail('conversation_layout_legacy')
      this.restoreSection(section, title, this.editorKey())
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder promptSection() {
    this.sectionHeading('conversation_layout_prompt_shortcuts')
    this.detail('conversation_layout_prompt_scope')
    if (this.promptRows.length > 0) {
      this.placementRows('prompts')
      this.restoreSection('prompts', 'conversation_layout_prompt_shortcuts', this.editorKey())
    } else if (this.promptStore.state === 'ready') {
      this.detail('conversation_layout_no_prompts')
    }
    if (this.noticeKey(this.model.privatePlacementEditorStatus)) {
      this.detail(this.noticeKey(this.model.privatePlacementEditorStatus))
    }
    if (this.promptStore.state === 'failed') {
      Text(this.promptStore.error)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
    }
    if (this.model.privatePlacementEditorStatus === 'unavailable' || this.promptStore.state === 'failed') {
      Button(tr('retry')).attributeModifier(ButtonStyles.quiet).enabled(this.active)
        .onClick(() => {
          if (!this.active) return;
          if (this.model.privatePlacementEditorStatus === 'unavailable') void this.model.retryPrivatePlacements();
          if (this.promptStore.state === 'failed') void this.promptStore.refresh(this.model);
        }).id('settings.conversation-layout.prompts.retry')
    }
  }

  build() {
    Scroll() {
      Column({ space: Tokens.inset }) {
        this.areaHeading('conversation_layout_sidebar')
        SidebarLayoutSettings({ model: this.model, active: this.active, collapsible: true })
        this.sectionHeading(secondarySectionLabel('sidebarConversations'))
        this.placementRows('sidebarConversations')
        this.areaHeading('conversation_layout_chat')
        this.detail(this.formFactor === 'compact' ? 'conversation_layout_scope_compact' : 'conversation_layout_scope_regular')
        if (this.noticeKey(this.model.publicPlacementEditorStatus)) this.detail(this.noticeKey(this.model.publicPlacementEditorStatus))
        if (this.model.publicPlacementEditorStatus === 'unavailable') {
          Button(tr('retry'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(this.active)
            .onClick(() => { if (this.active) void this.model.retryPublicPlacements(); })
            .id('settings.conversation-layout.retry')
        }
        this.publicSection('composer', 'conversation_layout_composer')
        this.publicSection('header', 'conversation_layout_header')
        this.publicSection('messages', 'conversation_layout_messages')
        this.backgroundActivitySection()
        this.promptSection()
        this.sectionHeading('meeting_this_device')
        this.placementRows('device')
        if (this.look.error === 'device_look_storage_failed') this.detail(this.look.error)
        this.areaHeading('conversation_layout_other')
        ForEach(secondaryGroups, (group: SecondaryPlacementGroup) => {
          this.secondaryGroup(group, this.editorKey())
        }, (group: SecondaryPlacementGroup) => this.editorKey() + ':' + group)
      }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
    }.width('100%').height('100%').align(Alignment.TopStart)
      .backgroundColor(Colors.sheetBackground)
      .id('settings.conversation-layout')
      .bindSheet($$this.styleOpen, this.styleSheet(), {
        title: { title: tr('conversation_layout_model_style') }, height: SheetSize.MEDIUM, showClose: true,
        onAppear: () => this.measureStyleSheet()
      })
  }
}
