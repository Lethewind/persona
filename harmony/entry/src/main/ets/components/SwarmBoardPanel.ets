/**
 * Read-only Live Swarm Board view (`#34448`, `#34453`).
 * Intentionally contains zero interactive Button / onClick elements to keep Core UI Governance clean.
 */
import { LengthMetrics } from '@kit.ArkUI';
import {
  formatSwarmMessageTime,
  selectVisibleSwarmMessages,
  summarizeSwarmBoard,
  type SwarmBoardView,
  type SwarmMemberView,
  type SwarmMessageView,
  type SwarmPlanThreadView
} from '../core/SwarmBoard';
import { swarmMemberBreakdownText } from '../core/SwarmFoldInspector';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { SwarmBoardModel } from '../models/SwarmBoardModel';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct SwarmBoardPanel {
  @Require @Param swarmModel: SwarmBoardModel;
  @Param compact: boolean = false;
  @Param triFoldExpanded: boolean = false;
  @Local private environment: NativeEnvironment = nativeEnvironment;

  private memberStateColor(state: string): ResourceColor {
    if (state === 'working') return Colors.working;
    if (state === 'waiting') return Colors.needs;
    return Colors.secondary;
  }

  private memberStateLabel(state: string): string {
    if (state === 'working') return tr('swarm_state_working');
    if (state === 'waiting') return tr('swarm_state_waiting');
    if (state === 'stopped') return tr('swarm_state_stopped');
    return tr('swarm_state_unknown');
  }

  private workersTallyText(board: SwarmBoardView): string {
    const counts = summarizeSwarmBoard(board);
    return tr('swarm_workers_tally')
      .replace('{working}', String(counts.workingCount))
      .replace('{total}', String(counts.workerCount));
  }

  private visibleSwarmMessages(board: SwarmBoardView): SwarmMessageView[] {
    return selectVisibleSwarmMessages(board.messages);
  }

  @Computed private get breakdownText(): string {
    const board = this.swarmModel.board;
    if (!board || !board.present) return '';
    return swarmMemberBreakdownText(board, {
      working: tr('swarm_state_working'),
      waiting: tr('swarm_state_waiting'),
      stopped: tr('swarm_state_stopped')
    });
  }

  build() {
    if (!this.swarmModel.unavailable && !this.swarmModel.forbidden &&
      ((this.swarmModel.board && this.swarmModel.board.present) || this.swarmModel.errorCode !== '')) {
      Column({ space: 10 }) {
        if (this.swarmModel.errorCode !== '') {
          Text(tr('swarm_load_failed'))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
            .borderRadius(Tokens.radiusControl)
            .backgroundColor(Colors.dangerWash)
            .width('100%')
            .id('swarm.board.error')
        }

        if (this.swarmModel.board && this.swarmModel.board.present) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(8), cross: LengthMetrics.vp(6) } }) {
            Row({ space: 6 }) {
              Circle({ width: 8, height: 8 })
                .fill(this.swarmModel.board.active ? Colors.working : Colors.secondary)
                .accessibilityText(tr(this.swarmModel.board.active ? 'swarm_state_working' : 'swarm_state_stopped'))
              Text(this.swarmModel.board.title || tr('swarm_board_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.compact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }.flexBasis(160).flexGrow(1).alignItems(VerticalAlign.Center)

            Text(this.workersTallyText(this.swarmModel.board))
              .fontSize(Tokens.typeSize('label', this.compact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.link)
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
              .borderRadius(Tokens.radiusCapsule)
              .backgroundColor(Colors.accentWell)
          }.width('100%')

          if (this.breakdownText !== '') {
            Text(this.breakdownText)
              .fontSize(Tokens.typeSize('label', this.compact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .width('100%')
          }

          if (this.swarmModel.board.goalTitle || this.swarmModel.board.goalLine) {
            Text(this.swarmModel.board.goalTitle || this.swarmModel.board.goalLine)
              .fontSize(Tokens.typeSize('secondary', this.compact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .maxLines(this.triFoldExpanded ? 5 : 3)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          }

          if (this.swarmModel.board.threads.length > 0) {
            Text(tr('swarm_threads_heading'))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
            ForEach(this.swarmModel.board.threads.slice(), (thread: SwarmPlanThreadView) => {
              Column({ space: 2 }) {
                Text(thread.title || thread.goal || thread.id)
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                if (thread.workerNames.length > 0) {
                  Text(thread.workerNames.join(' · '))
                    .fontSize(Tokens.typeSize('label', this.compact))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .borderRadius(Tokens.radiusControl)
              .backgroundColor(Colors.v35Wash)
            }, (thread: SwarmPlanThreadView, index: number) => (thread.id || 'thread') + ':' + String(index) + ':' + String(this.swarmModel.revision))
          }

          if (this.swarmModel.board.members.length > 0) {
            Text(tr('swarm_roster_heading'))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
            ForEach(this.swarmModel.board.members.slice(), (member: SwarmMemberView, index: number) => {
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(8), cross: LengthMetrics.vp(4) } }) {
                Row({ space: 8 }) {
                  Circle({ width: 7, height: 7 }).fill(this.memberStateColor(member.state))
                  Text(member.name)
                    .fontSize(Tokens.typeSize('secondary', this.compact))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }.flexBasis(120).flexGrow(1).alignItems(VerticalAlign.Center)
                if (member.role === 'coordinator') {
                  Text(tr('swarm_role_coordinator'))
                    .fontSize(Tokens.typeSize('label', this.compact))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
                if (member.appliedModel || member.model) {
                  Text(member.appliedModel || member.model)
                    .fontSize(Tokens.typeSize('label', this.compact))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }
                Text(this.memberStateLabel(member.state))
                  .fontSize(Tokens.typeSize('label', this.compact))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(Colors.secondary)
              }.width('100%').accessibilityGroup(true)
            }, (member: SwarmMemberView, index: number) => (member.sessionId || member.conversationId || member.name) + ':' + member.role + ':' + String(index) + ':' + String(this.swarmModel.revision))
          }

          if (this.visibleSwarmMessages(this.swarmModel.board).length > 0) {
            Text(tr('swarm_messages_heading'))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
            ForEach(this.visibleSwarmMessages(this.swarmModel.board), (msg: SwarmMessageView) => {
              Column({ space: 2 }) {
                Text(msg.agent + (msg.time ? ' · ' + formatSwarmMessageTime(msg.time) : ''))
                  .fontSize(Tokens.typeSize('label', this.compact))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.secondary)
                Text(msg.text)
                  .fontSize(Tokens.typeSize('secondary', this.compact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .maxLines(this.triFoldExpanded ? 6 : 4)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .borderRadius(Tokens.radiusControl)
              .backgroundColor(Colors.v35Wash)
            }, (msg: SwarmMessageView, index: number) => (msg.seq > 0 ? String(msg.seq) : 'msg-' + String(index)) + ':' + String(this.swarmModel.revision))
          }

          if (this.swarmModel.board.truncated) {
            Text(tr('swarm_truncated_notice'))
              .fontSize(Tokens.typeSize('label', this.compact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .borderRadius(Tokens.radiusCapsule)
              .backgroundColor(Colors.control)
              .id('swarm.board.truncated')
          }
        }
      }
      .width('100%')
      .padding(this.environment.morphMetrics.cardPaddingVp)
      .borderRadius(PhoneStyle.cardRadius)
      .backgroundColor(Colors.surface)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .id('swarm.board.panel')
    }
  }
}
