/**
 * Half-folded tabletop hover deck and live approval bar extracted from Index.ets (#23046).
 *
 * Preserves Wave 29B safety guards (ownerApprovalPhrase / secret handoff / TOCTOU snapshot
 * re-verification), fold.hover.* UI hooks, and @ObservedV2/@Trace reactivity.
 */

import { util } from '@kit.ArkTS';
import { ClientModel } from '../models/ClientModel';
import { ActiveRecordingsStore, activeRecordingsStore } from '../models/ActiveRecordingsStore';
import { AgentDecisionCard, AgentDecisionQueue } from '../models/AgentDecisionQueue';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import {
  interactionCanSubmit,
  interactionIsSecretHandoff,
  interactionIsSecretRun,
  interactionOwnerApprovalPhrase,
  interactionRequiresCardInput
} from '../models/InteractionDecision';
import { Decision, ResourceRow, Wire } from '../models/Wire';
import { toastCenter } from '../models/ToastCenter';
import { resolveHoverFlexContext } from '../core/HoverFlexContinuity';
import type { HoverDeckDensity, HoverFlexContext } from '../core/HoverFlexContinuity';
import { sessionDisplayTitle } from '../core/SessionNaming';
import { collectAllFleetSwarmEntries, summarizeActiveFleetSwarms } from '../core/SwarmFoldInspector';
import type { SwarmFleetRowInput } from '../core/SwarmFoldInspector';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NeedsYouPulseDot, WorkingArcSpinner } from './StatusMotionMarks';

export interface HoverPendingTarget {
  source: 'active' | 'queue' | 'session';
  row: ResourceRow;
  title: string;
  preview: string;
  decision?: Decision;
  card?: AgentDecisionCard;
  canQuickDecide: boolean;
}

@ComponentV2
export struct ShellHoverDeck {
  @Require @Param model: ClientModel;
  @Require @Param detailModel: ClientModel;
  @Require @Param environment: NativeEnvironment;
  @Require @Param hoverDecisions: AgentDecisionQueue;
  @Param hoverActive: boolean = false;
  @Param isWide: boolean = false;
  @Param supportsInspector: boolean = false;
  @Param deckHeightVp: number = 0;
  @Param deckDensity: HoverDeckDensity = 'standard';
  @Event onStepRelay: (direction: 1 | -1) => void = () => {};
  @Event onOpenToolsTab: (tab: number) => void = () => {};
  @Event onOpenXiaoYi: () => void = () => {};
  @Event onToggleInspector: () => void = () => {};
  @Event onOpenPickedChat: (row: ResourceRow) => void = () => {};

  @Local private hoverApprovalBusy: boolean = false;
  @Local private activeRecordings: ActiveRecordingsStore = activeRecordingsStore;
  @Local private urgentCalls: UrgentCallCenter = urgentCallCenter;

  private hoverFleetRows(): ResourceRow[] {
    const rows = this.model.directoryReady && this.model.directorySessions.length
      ? this.model.directorySessions
      : this.model.sessions;
    return rows.filter((row: ResourceRow) => {
      if (row.kind !== 'session') return false;
      const data = row.data();
      return !Wire.bool(data, 'archived') && !Wire.bool(data, 'assistant') && !Wire.bool(data, 'hidden_by_directory');
    });
  }

  private hoverRowState(row: ResourceRow): string {
    const data = row.data();
    const raw = row.state || Wire.text(data, 'status');
    if (Wire.bool(data, 'needs_you') || raw === 'needs_you' || raw === 'blocked') return 'needs_you';
    if (Wire.bool(data, 'working') || raw === 'working' || raw === 'running') return 'working';
    if (raw === 'done' || raw === 'unread' || Wire.bool(data, 'unread')) return 'unread';
    return 'idle';
  }

  private hoverActiveSessionTitle(): string {
    const current = this.detailModel.selected;
    if (current && current.id) {
      return sessionDisplayTitle(current.title, current.data(), this.detailModel.useHerdrTabName) || tr('main_chat');
    }
    const working = this.hoverFleetRows().find((r: ResourceRow) => this.hoverRowState(r) === 'working');
    if (working) {
      return sessionDisplayTitle(working.title, working.data(), this.model.useHerdrTabName) || tr('agent_untitled');
    }
    return '';
  }

  private hoverNeedsYouCount(): number {
    return this.hoverFleetRows().filter((r: ResourceRow) => this.hoverRowState(r) === 'needs_you').length;
  }

  private hoverWorkingCount(): number {
    return this.hoverFleetRows().filter((r: ResourceRow) => this.hoverRowState(r) === 'working').length;
  }

  private isSafeHoverQuickDecision(dec: Decision): boolean {
    return dec.kind === 'permission' &&
      !dec.fields.length &&
      interactionCanSubmit(dec) &&
      !interactionRequiresCardInput(dec) &&
      !interactionOwnerApprovalPhrase(dec) &&
      !interactionIsSecretHandoff(dec) &&
      !interactionIsSecretRun(dec);
  }

  private resolveHoverPendingTarget(): HoverPendingTarget | undefined {
    const activeDec = this.detailModel.decision || this.detailModel.pendingDecisions[0];
    if (activeDec && interactionCanSubmit(activeDec) && this.detailModel.selected?.id) {
      const row = this.detailModel.selected;
      return {
        source: 'active',
        row: row,
        title: sessionDisplayTitle(row.title, row.data(), this.detailModel.useHerdrTabName) || tr('agent_untitled'),
        preview: (activeDec.prompt || activeDec.fields[0]?.title || tr('needs_you')).split('\n')[0],
        decision: activeDec,
        canQuickDecide: !this.hoverApprovalBusy &&
          this.detailModel.canApprove() &&
          this.isSafeHoverQuickDecision(activeDec)
      };
    }
    const fleet = this.hoverFleetRows();
    for (const card of this.hoverDecisions.cards) {
      if (card.supervisorHeld || !interactionCanSubmit(card.request)) continue;
      const row = fleet.find((r: ResourceRow) =>
        r.machine === card.machine && (r.session || r.id) === card.session && (!card.manager || r.manager === card.manager)
      );
      if (!row) continue;
      return {
        source: 'queue',
        row: row,
        title: sessionDisplayTitle(row.title, row.data(), this.model.useHerdrTabName) || tr('agent_untitled'),
        preview: card.preview || tr('needs_you'),
        card: card,
        canQuickDecide: !this.hoverApprovalBusy &&
          this.hoverDecisions.enabled(this.model, row, card) &&
          this.isSafeHoverQuickDecision(card.request) &&
          card.quickOptions().includes('allow') &&
          card.quickOptions().includes('deny')
      };
    }
    const fallbackRow = fleet.find((r: ResourceRow) => this.hoverRowState(r) === 'needs_you');
    if (fallbackRow) {
      return {
        source: 'session',
        row: fallbackRow,
        title: sessionDisplayTitle(fallbackRow.title, fallbackRow.data(), this.model.useHerdrTabName) || tr('agent_untitled'),
        preview: fallbackRow.detail || tr('needs_you'),
        canQuickDecide: false
      };
    }
    return undefined;
  }

  private confirmHoverQuickApproval(approve: boolean, snapshot: HoverPendingTarget): void {
    if (!snapshot.canQuickDecide || this.hoverApprovalBusy) return;
    const pinned: HoverPendingTarget = {
      source: snapshot.source,
      row: snapshot.row,
      title: snapshot.title,
      preview: snapshot.preview,
      decision: snapshot.decision,
      card: snapshot.card,
      canQuickDecide: snapshot.canQuickDecide
    };
    this.getUIContext().showAlertDialog({
      title: tr(approve ? 'hover_deck_approve_confirm_title' : 'hover_deck_deny_confirm_title'),
      message: pinned.preview,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr(approve ? 'hover_deck_quick_approve' : 'hover_deck_quick_deny'),
        fontColor: approve ? Colors.link : Colors.danger,
        action: () => {
          void this.executeHoverQuickApproval(approve, pinned);
        }
      }
    });
  }

  private async executeHoverQuickApproval(approve: boolean, snapshot: HoverPendingTarget): Promise<void> {
    if (this.hoverApprovalBusy) return;
    const choice = approve ? 'allow' : 'deny';
    this.hoverApprovalBusy = true;
    try {
      if (snapshot.source === 'active' && snapshot.decision) {
        const expected = snapshot.decision;
        const live = this.detailModel.decision?.id === expected.id
          ? this.detailModel.decision
          : this.detailModel.pendingDecisions.find((d: Decision) => d.id === expected.id);
        if (
          !live ||
          live.raw !== expected.raw ||
          !this.detailModel.canApprove() ||
          !this.isSafeHoverQuickDecision(live)
        ) {
          Haptics.error();
          toastCenter.error(tr('request_updated'));
          return;
        }
        await this.detailModel.answer(choice, {}, live, (): boolean => this.hoverActive && live.raw === expected.raw);
        if (this.detailModel.error) {
          Haptics.error();
          toastCenter.error(trError(this.detailModel.error));
        } else {
          if (approve) Haptics.success(); else Haptics.warning();
          toastCenter.success(tr(approve ? 'hover_deck_approved_toast' : 'hover_deck_denied_toast'));
        }
        return;
      }
      if (snapshot.source === 'queue' && snapshot.card) {
        const expectedCard = snapshot.card;
        const liveCard = this.hoverDecisions.cards.find((c: AgentDecisionCard) =>
          c.key === expectedCard.key && c.request.id === expectedCard.request.id && c.request.raw === expectedCard.request.raw
        );
        if (
          !liveCard ||
          !this.hoverDecisions.enabled(this.model, snapshot.row, liveCard) ||
          !this.isSafeHoverQuickDecision(liveCard.request) ||
          !liveCard.quickOptions().includes(choice)
        ) {
          Haptics.error();
          toastCenter.error(tr('request_updated'));
          return;
        }
        await this.hoverDecisions.answer(
          this.model,
          snapshot.row,
          liveCard,
          choice,
          util.generateRandomUUID(),
          (): boolean => this.hoverActive && liveCard.request.raw === expectedCard.request.raw
        );
        if (this.hoverDecisions.error) {
          Haptics.error();
          toastCenter.error(trError(this.hoverDecisions.error));
        } else {
          if (approve) Haptics.success(); else Haptics.warning();
          toastCenter.success(tr(approve ? 'hover_deck_approved_toast' : 'hover_deck_denied_toast'));
        }
      }
    } catch (_) {
      Haptics.error();
      toastCenter.error(tr('hover_deck_approval_failed'));
    } finally {
      this.hoverApprovalBusy = false;
    }
  }

  @Computed get hoverPendingTarget(): HoverPendingTarget | undefined {
    return this.resolveHoverPendingTarget();
  }

  @Computed get hoverFlexContext(): HoverFlexContext {
    const fleet = this.hoverFleetRows();
    const swarmEntries = collectAllFleetSwarmEntries(fleet.map((row: ResourceRow): SwarmFleetRowInput => ({
      key: row.key(),
      machine: row.machine,
      session: row.session,
      id: row.id,
      title: sessionDisplayTitle(row.title, row.data(), this.model.useHerdrTabName) || tr('agent_untitled'),
      data: row.data()
    })));
    const swarmSummary = summarizeActiveFleetSwarms(swarmEntries);
    const recordings = this.activeRecordings.recordings;
    return resolveHoverFlexContext({
      callActive: this.urgentCalls.hasActiveCall(),
      callElapsedSeconds: this.urgentCalls.elapsedSeconds,
      callTitle: this.urgentCalls.activeCall?.title || '',
      recordingCount: recordings.length,
      recordingTitle: recordings.length > 0 ? (recordings[0].name || '') : '',
      needsYouCount: fleet.filter((r: ResourceRow) => this.hoverRowState(r) === 'needs_you').length,
      pendingDecisionCount: this.hoverDecisions.cards.length,
      workingCount: fleet.filter((r: ResourceRow) => this.hoverRowState(r) === 'working').length,
      swarmCount: swarmSummary.activeCount,
      swarmWorkingCount: swarmSummary.workingCount,
      swarmWaitingCount: 0,
      swarmWorkerCount: swarmSummary.workerCount
    });
  }

  private deckSpacingVp(): number {
    if (this.deckDensity === 'compact') return 4;
    if (this.deckDensity === 'spacious') return 10;
    return 8;
  }

  private deckVerticalPadVp(): number {
    if (this.deckDensity === 'compact') return 6;
    if (this.deckDensity === 'spacious') return 12;
    return 8;
  }

  @Builder hoverDeckPill(label: string, tint: ResourceColor, identity: string, action: () => void) {
    Button(label, { type: ButtonType.Capsule })
      .constraintSize({ minHeight: 34 })
      .padding({ left: 12, right: 12, top: 6, bottom: 6 })
      .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('badge'))
      .maxFontScale(Tokens.typeMaxScale('badge'))
      .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
      .fontWeight(FontWeight.Medium)
      .backgroundColor(Colors.surface)
      .fontColor(tint)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: 17 })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .onClick(() => {
        Haptics.tap();
        action();
      })
      .id(identity)
  }

  @Builder hoverPendingApprovalCard(target: HoverPendingTarget) {
    Row({ space: Tokens.spaceS }) {
      NeedsYouPulseDot({ dotSize: 9, tint: Colors.needs, surface: Colors.surface, bordered: false })
      Column({ space: 2 }) {
        Row({ space: 6 }) {
          Text(target.title)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (this.hoverFlexContext.queueOverflowCount > 0) {
            Text(tr('hover_deck_queue_more').replace('{count}', String(this.hoverFlexContext.queueOverflowCount)))
              .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontColor(Colors.needs)
              .fontFeature(Tokens.tabularNumerals)
              .maxLines(1)
              .padding({ left: 6, right: 6, top: 2, bottom: 2 })
              .backgroundColor(Colors.grouped)
              .borderRadius(Tokens.capsule)
              .id('fold.hover.queue_more')
          }
        }.width('100%').alignItems(VerticalAlign.Center)
        if (target.preview) {
          Text(target.preview)
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)

      if (target.canQuickDecide) {
        Button(tr('hover_deck_quick_deny'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.dangerWash)
          .fontColor(Colors.danger)
          .enabled(!this.hoverApprovalBusy)
          .accessibilityText(tr('hover_deck_quick_deny'))
          .onClick(() => {
            Haptics.warning();
            this.confirmHoverQuickApproval(false, target);
          })
          .id('fold.hover.approval.deny')
        Button(tr('hover_deck_quick_approve'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(600)
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .enabled(!this.hoverApprovalBusy)
          .accessibilityText(tr('hover_deck_quick_approve'))
          .onClick(() => {
            Haptics.impactMedium();
            this.confirmHoverQuickApproval(true, target);
          })
          .id('fold.hover.approval.approve')
      }
      Button(tr('hover_deck_quick_jump'), { type: ButtonType.Capsule })
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Medium)
        .backgroundColor(Colors.control)
        .fontColor(Colors.link)
        .accessibilityText(tr('hover_deck_quick_jump'))
        .onClick(() => {
          Haptics.selection();
          this.onOpenPickedChat(target.row);
        })
        .id('fold.hover.approval.jump')
    }
    .width('100%')
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.needs, radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.environment.dark))
    .alignItems(VerticalAlign.Center)
    .id('fold.hover.approval.card')
  }

  build() {
    Column({ space: this.deckSpacingVp() }) {
      Row({ space: 8 }) {
        Text(tr('fold_posture_hover'))
          .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.link)
          .maxLines(1)
          .padding({ left: 10, right: 10, top: 4, bottom: 4 })
          .backgroundColor(Colors.selection)
          .borderRadius(Tokens.capsule)
        if (this.hoverFlexContext.swarmCount > 0) {
          Text(tr('swarm_fleet_active_tally')
            .replace(/\{count\}/g, String(this.hoverFlexContext.swarmCount))
            .replace(/\{working\}/g, String(this.hoverFlexContext.swarmWorkingCount))
            .replace(/\{total\}/g, String(this.hoverFlexContext.swarmWorkerCount)))
            .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontColor(Colors.working)
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)
            .padding({ left: 8, right: 8, top: 3, bottom: 3 })
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.capsule)
            .id('fold.hover.swarm_badge')
        }
        Row({ space: 6 }) {
          if (this.hoverNeedsYouCount() > 0) {
            NeedsYouPulseDot({ dotSize: 8, tint: Colors.needs, surface: Colors.grouped, bordered: false })
          } else if (this.hoverWorkingCount() > 0) {
            WorkingArcSpinner({ diameter: 13, tint: Colors.working, surface: Color.Transparent, showCoreDot: true })
          } else {
            Circle().width(7).height(7).fill(Colors.positive)
          }
          Text(
            this.hoverNeedsYouCount() > 0
              ? tr('hover_deck_live_waiting').replace('{count}', String(this.hoverNeedsYouCount()))
              : this.hoverWorkingCount() > 0
                ? tr('hover_deck_live_working').replace('{count}', String(this.hoverWorkingCount()))
                : tr('hover_deck_live_caught_up')
          )
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Bold)
            .fontColor(this.hoverNeedsYouCount() > 0 ? Colors.needs : Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .layoutWeight(1)
        .alignItems(VerticalAlign.Center)
        .id('fold.hover.live_status')
        this.hoverDeckPill(tr('fold_relay_prev'), Colors.ink, 'fold.hover.prev', () => this.onStepRelay(-1))
        this.hoverDeckPill(tr('fold_relay_next'), Colors.link, 'fold.hover.next', () => this.onStepRelay(1))
      }.width('100%').alignItems(VerticalAlign.Center)

      if (this.hoverFlexContext.mode === 'live_call' || this.hoverFlexContext.mode === 'recording') {
        Row({ space: 6 }) {
          Circle().width(7).height(7).fill(this.hoverFlexContext.mode === 'live_call' ? Colors.positive : Colors.danger)
          Text(this.hoverFlexContext.mode === 'live_call'
            ? tr('hover_deck_live_call').replace('{elapsed}', this.hoverFlexContext.callElapsedText)
            : tr('hover_deck_live_recording').replace('{title}', this.hoverFlexContext.recordingTitle || tr('knowledge_kind_meetings')))
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: 4, bottom: 4 })
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.capsule)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.capsule })
        .alignItems(VerticalAlign.Center)
        .id('fold.hover.live_context')
      }

      if (this.hoverPendingTarget) {
        this.hoverPendingApprovalCard(this.hoverPendingTarget!)
      } else if (this.hoverActiveSessionTitle()) {
        Row({ space: Tokens.spaceS }) {
          if (this.hoverWorkingCount() > 0) {
            WorkingArcSpinner({ diameter: 14, tint: Colors.working, surface: Color.Transparent, showCoreDot: true })
          } else {
            Circle().width(8).height(8).fill(Colors.positive)
          }
          Text(this.hoverActiveSessionTitle())
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(tr('fold_hover_deck_title'))
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.radiusCard })
        .alignItems(VerticalAlign.Center)
        .id('fold.hover.active_step')
      }

      Row({ space: 8 }) {
        this.hoverDeckPill(tr('files'), Colors.link, 'fold.hover.files', () => this.onOpenToolsTab(0))
        this.hoverDeckPill(tr('git'), Colors.link, 'fold.hover.git', () => this.onOpenToolsTab(1))
        this.hoverDeckPill(tr('terminal'), Colors.link, 'fold.hover.terminal', () => this.onOpenToolsTab(2))
        this.hoverDeckPill(tr('phone_xiaoyi'), Colors.ai, 'fold.hover.xiaoyi', () => this.onOpenXiaoYi())
        if (this.isWide && this.supportsInspector) {
          this.hoverDeckPill(tr('fold_inspector_title'), Colors.ink, 'fold.hover.inspector', () => this.onToggleInspector())
        }
      }.width('100%')
    }
    .width('100%')
    .layoutWeight(1)
    .padding({ left: 16, right: 16, top: this.deckVerticalPadVp(), bottom: this.deckVerticalPadVp() + 2 })
    .justifyContent(FlexAlign.SpaceEvenly)
    .backgroundColor(Colors.grouped)
    .id('fold.hover.deck')
  }
}
