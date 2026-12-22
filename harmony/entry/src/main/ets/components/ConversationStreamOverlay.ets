import { ToolGlyph } from '../design/ToolGlyph';
import { ConversationMessages } from '../models/ConversationMessages';
import { ConversationLine } from '../models/ConversationTranscriptReading';
import { Tokens } from '../design/Tokens';
import { tr, trError } from '../design/Strings';
import { Colors } from '../design/Colors';
import { CloseoutCard } from './CloseoutCard';
import { WorkflowSection } from './WorkflowSubagentCards';
import { BotmuxExternalTriggerBanner } from './BotmuxMessagesView';

@ComponentV2
export struct ConversationStreamOverlay {
  @Require @Param messages: ConversationMessages;
  @Require @Param revisionResult: string;
  @Require @Param revisionCacheError: string;
  @Require @Param showHandoff: boolean;
  @BuilderParam navigation: () => void;
  @Event onLink: (address: string) => void = (): void => {};
  @Event openSubagentSession: (sessionId: string) => void = (): void => {};

  @Builder readingContent() {
    Column() {
      if (this.messages.sessionDiagnostics !== null || this.messages.userTurnCount >= 2 || this.showHandoff) {
        Row({ space: Tokens.spaceS }) {
          if (this.messages.sessionDiagnostics !== null) {
            Text(this.messages.sessionDiagnosticText())
              .fontSize(Tokens.typeSize('label', this.messages.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals).fontWeight(FontWeight.Medium)
              .fontColor(this.messages.sessionDiagnostics?.tier === 'danger' ? Colors.danger : this.messages.sessionDiagnostics?.tier === 'warn' ? Colors.working : Colors.secondary)
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .backgroundColor(Colors.control).borderRadius(Tokens.radiusCapsule).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
              .id('chat.diagnostics.context')
          }
          Blank().layoutWeight(1)
          this.navigation()
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs }).alignItems(VerticalAlign.Center)
      }
      if (!this.messages.viewingHistory && this.messages.isBotmuxSession && this.messages.botmuxExternalTrigger) {
        Column() {
          BotmuxExternalTriggerBanner({ trigger: this.messages.botmuxExternalTrigger! })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (!this.messages.viewingHistory && this.messages.model.selected.kind === 'session' && this.messages.visibleHeaderWorkflows.length > 0) {
        Column() {
          WorkflowSection({
            runs: this.messages.visibleHeaderWorkflows,
            onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId)
          })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (!this.messages.viewingHistory && this.messages.showsCloseoutCard && this.messages.currentSessionData) {
        Column() {
          CloseoutCard({
            sessionData: this.messages.currentSessionData!,
            startsOpen: this.messages.visibleHeaderWorkflows.length === 0,
            maxHeight: 280,
            onOpenLink: (url: string): void => this.onLink(url),
            onNeedDetail: (): void => { void this.messages.model.refreshSessionDetail(this.messages.model.selected); }
          })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (this.messages.revisions.forkState === 'branching' ||
        (this.messages.revisions.rewindState === 'rewinding' && this.messages.revisions.editState === 'idle')) {
        LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      }
      if (this.revisionResult || this.messages.revisions.forkError || (this.messages.revisions.rewindError && this.messages.revisions.editState === 'idle')) Text(trError(this.messages.revisions.forkError || (this.messages.revisions.editState === 'idle' ? this.messages.revisions.rewindError : '') || this.revisionResult))
        .fontSize(Tokens.typeSize('secondary', this.messages.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .padding(Tokens.inset).width('100%')
      if (this.revisionCacheError) Text(tr(this.revisionCacheError))
        .fontSize(Tokens.typeSize('secondary', this.messages.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset).width('100%')
    }.width('100%')
  }
  build() { this.readingContent() }
}

@ComponentV2
export struct ConversationLatestOverlay {
  @BuilderParam latestControl: () => void;
  build() { this.latestControl() }
}

@ComponentV2
export struct ConversationStreamActivity {
  @Require @Param line: ConversationLine;
  @Require @Param fontScale: number;

  build() {
    Row({ space:6 }) {
      if (this.line.message!.providerRetry) ToolGlyph({ name:'wifi', ink:Colors.activity }).id('chat.live.provider.retry')
      Text(this.line.message!.text).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
        .lineHeight(Tokens.typeLineHeightVp('caption', this.fontScale)).wordBreak(WordBreak.BREAK_WORD).layoutWeight(1)
    }.width('100%').alignItems(VerticalAlign.Center).padding({top:4,bottom:4}).id('chat.live.activity')
  }
}
