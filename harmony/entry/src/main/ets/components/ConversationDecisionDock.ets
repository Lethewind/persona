import { ConversationDecisionDockModel } from '../models/ConversationDecisionDockModel';
import type { DecisionHost } from '../core/ShellHosts';
import { Motion } from '../design/Motion';
import { Tokens } from '../design/Tokens';
import { AgentPendingCards } from './AgentPendingCards';

// The decision stack replaces the scrolling footer. Both measure their full
// contents (including the queued strip), never an inset inside the transcript.
@ComponentV2
export struct ConversationDecisionDock {
  @Require @Param dock: ConversationDecisionDockModel;
  @Require @Param pendingHost: DecisionHost;
  @Require @Param shownSide: string;
  @BuilderParam history: () => void;
  @BuilderParam editor: () => void;
  @BuilderParam tasks: () => void;
  @BuilderParam fallback: () => void;
  @Event onLink: (address: string) => void = (): void => {};
  @Event onScopedLink: (address: string, manager: string) => void = (): void => {};
  @Event onViewTerminal: () => void = (): void => {};

  build() {
    Column({ space: Tokens.gap }) {
      if (this.pendingHost === 'agent') {
        AgentPendingCards({
          model: this.dock.model, room: this.dock.agentCardsRoom(), keyboard: this.dock.environment.keyboardHeightPx > 0,
          shownSide: this.shownSide,
          onCountHeight: (height: number): void => {
            if (Math.abs(height - this.dock.agentCountHeight) > 0.5) this.dock.agentCountHeight = height;
          },
          admission: (): boolean => this.dock.sendCurrent(),
          onLink: (address: string): void => this.onLink(address),
          onScopedLink: (address: string, manager: string): void => this.onScopedLink(address, manager),
          onViewTerminal: (): void => this.onViewTerminal()
        }).padding({ left: 12, right: 12 })
        if (this.dock.viewingHistory) {
          Column() { this.history() }.width('100%').padding(this.dock.controlsPadding()).animation(Motion.keyboard(this.dock.environment))
        } else if (this.dock.composerAvailable()) {
          Column() { this.editor() }.width('100%').padding(this.dock.controlsPadding()).animation(Motion.keyboard(this.dock.environment))
            .onAreaChange((_old: Area, area: Area): void => {
              const height = Number(area.height);
              if (Number.isFinite(height) && Math.abs(height - this.dock.agentComposerHeight) > 0.5) this.dock.agentComposerHeight = height;
            })
        }
      } else {
        this.tasks()
      }
      this.fallback()
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax, maxHeight: this.dock.maxControlsHeight() })
      .padding(this.dock.model.selected.kind === 'session' ? 0 : { left: Tokens.inset, right: Tokens.inset, bottom: Tokens.footer, top: Tokens.gap })
      .onAreaChange((_before: Area, area: Area): void => { this.dock.measureDecision(Number(area.height)); })
  }
}

@ComponentV2
export struct ConversationInteractionDock {
  @Require @Param dock: ConversationDecisionDockModel;
  @BuilderParam controls: () => void;
  @Event onOverflow: () => void = (): void => {};

  build() {
    Column({ space: Tokens.gap }) {
      this.controls()
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).padding(this.dock.controlsPadding())
      .animation(Motion.keyboard(this.dock.environment))
      .onAreaChange((_before: Area, area: Area): void => {
        if (this.dock.measureControls(Number(area.height))) this.onOverflow();
      })
  }
}
