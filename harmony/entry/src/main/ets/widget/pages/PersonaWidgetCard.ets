import { Tokens } from '../../design/Tokens';

const cardStorage: LocalStorage = LocalStorage.getShared();

@Entry(cardStorage)
@Component
struct PersonaWidgetCard {
  @LocalStorageProp('needsYouCount') needsYouCount: number = 0;
  @LocalStorageProp('workingCount') workingCount: number = 0;
  @LocalStorageProp('unreadCount') unreadCount: number = 0;
  @LocalStorageProp('topTitle') topTitle: string = '';
  @LocalStorageProp('todayTokens') todayTokens: string = '0';
  @LocalStorageProp('openTodos') openTodos: number = 0;
  @LocalStorageProp('demoMode') demoMode: boolean = false;
  @LocalStorageProp('dimension') dimension: string = '2*4';
  @LocalStorageProp('profileId') profileId: string = '';
  @LocalStorageProp('managerId') managerId: string = '';
  @LocalStorageProp('swarmActiveCount') swarmActiveCount: number = 0;
  @LocalStorageProp('swarmWorkingCount') swarmWorkingCount: number = 0;
  @LocalStorageProp('swarmTotalCount') swarmTotalCount: number = 0;
  @LocalStorageProp('swarmProgress') swarmProgress: number = 0;
  @LocalStorageProp('swarmTitle') swarmTitle: string = '';
  @LocalStorageProp('nextMeetingId') nextMeetingId: string = '';
  @LocalStorageProp('nextMeetingPhase') nextMeetingPhase: string = 'none';
  @LocalStorageProp('nextMeetingTitle') nextMeetingTitle: string = '';
  @LocalStorageProp('nextMeetingProvider') nextMeetingProvider: string = '';
  @LocalStorageProp('nextMeetingAutoJoin') nextMeetingAutoJoin: boolean = false;
  @LocalStorageProp('nextMeetingRedacted') nextMeetingRedacted: boolean = false;
  @LocalStorageProp('nextMeetingCountdown') nextMeetingCountdown: string = '';

  private hasMeeting(): boolean {
    return this.nextMeetingPhase !== 'none';
  }

  private hasSwarm(): boolean {
    return this.swarmActiveCount > 0;
  }

  private swarmMetricValue(): string {
    return String(this.swarmWorkingCount) + '/' + String(this.swarmTotalCount);
  }

  private openHeroTarget(): void {
    if (this.hasMeeting()) {
      const params: Record<string, Object> = {};
      params['personaWidgetDest'] = 'meetings';
      if (this.nextMeetingId) {
        params['meetingId'] = this.nextMeetingId;
        if (this.profileId) params['profile'] = this.profileId;
        if (this.managerId) params['manager'] = this.managerId;
      }
      postCardAction(this, {
        action: 'router',
        abilityName: 'EntryAbility',
        params: params
      });
      return;
    }
    this.openRoute(this.hasSwarm() ? 'agents' : 'assistant');
  }

  private activeMode(): string {
    if (this.dimension === '2*2' || this.dimension === '2*4' || this.dimension === '4*4') {
      return this.dimension;
    }
    return '2*4';
  }

  private openRoute(dest: string): void {
    if (dest === 'hero') {
      this.openHeroTarget();
      return;
    }
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: {
        personaWidgetDest: dest
      }
    });
  }

  private triggerRefresh(): void {
    postCardAction(this, {
      action: 'call',
      abilityName: 'EntryAbility',
      params: {
        method: 'refreshWidget'
      }
    });
  }

  @Builder headerBar(compact: boolean) {
    Row({ space: 8 }) {
      Row({ space: 6 }) {
        Circle()
          .width(8)
          .height(8)
          .fill(this.needsYouCount > 0 ? $r('app.color.persona_needs_mark') : $r('app.color.persona_working_mark'))
        // ArkUI Form cards do not support Text.minFontScale/maxFontScale (11706006); vp sizes keep widget bounds fixed across font scales.
        Text($r('app.string.widget_fleet_pulse'))
          .fontSize(Tokens.cappedFontVp('caption', 1, compact))
          .fontWeight(FontWeight.Bold)
          .fontColor($r('app.color.persona_ink'))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.demoMode && !compact) {
          Text($r('app.string.widget_demo_badge'))
            .fontSize(Tokens.cappedFontVp('badge', 1, true))
            .fontWeight(FontWeight.Medium)
            .fontColor($r('app.color.persona_ai'))
            .maxLines(1)
            .padding({ left: 6, right: 6, top: 2, bottom: 2 })
            .borderRadius(999)
            .backgroundColor($r('app.color.persona_ai_wash'))
        }
      }
      .layoutWeight(1)
      .constraintSize({ minHeight: 44 })
      .alignItems(VerticalAlign.Center)
      .onClick(() => this.openRoute('assistant'))

      if (!compact) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.arrow_clockwise'))
            .fontSize('15vp')
            .fontColor([$r('app.color.persona_secondary')])
        }
        .width(44)
        .height(44)
        .backgroundColor($r('app.color.persona_control'))
        .accessibilityText($r('app.string.widget_refresh'))
        .onClick(() => this.triggerRefresh())
      }
    }
    .width('100%')
    .alignItems(VerticalAlign.Center)
  }

  @Builder metricTile(label: Resource, value: string, ink: Resource, wash: Resource, dest: string) {
    Column({ space: 2 }) {
      Text(value)
        .fontSize(Tokens.cappedFontVp('pageTitle', 1, true))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Bold)
        .fontColor(ink)
        .maxLines(1)
      Text(label)
        .fontSize(Tokens.cappedFontVp('badge', 1, true))
        .fontWeight(FontWeight.Medium)
        .fontColor($r('app.color.persona_secondary'))
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 48 })
    .padding({ left: 10, right: 10, top: 8, bottom: 8 })
    .borderRadius(12)
    .backgroundColor(wash)
    .alignItems(HorizontalAlign.Start)
    .onClick(() => this.openRoute(dest))
  }

  build() {
    Column({ space: 8 }) {
      this.headerBar(this.activeMode() === '2*2')

      if (this.activeMode() === '2*2') {
        Row({ space: 8 }) {
          this.metricTile(
            $r('app.string.widget_needs_you'),
            String(this.needsYouCount),
            $r('app.color.persona_needs'),
            $r('app.color.persona_needs_wash'),
            'assistant'
          )
          this.metricTile(
            this.hasSwarm() ? $r('app.string.widget_swarm_label') : $r('app.string.widget_working'),
            this.hasSwarm() ? this.swarmMetricValue() : String(this.workingCount),
            this.hasSwarm() ? $r('app.color.persona_ai') : $r('app.color.persona_working'),
            this.hasSwarm() ? $r('app.color.persona_ai_wash') : $r('app.color.persona_working_wash'),
            this.hasSwarm() ? 'agents' : 'assistant'
          )
        }
        .width('100%')
        .layoutWeight(1)
      } else if (this.activeMode() === '2*4') {
        Row({ space: 8 }) {
          this.metricTile(
            $r('app.string.widget_needs_you'),
            String(this.needsYouCount),
            $r('app.color.persona_needs'),
            $r('app.color.persona_needs_wash'),
            'assistant'
          )
          this.metricTile(
            this.hasSwarm() ? $r('app.string.widget_swarm_label') : $r('app.string.widget_working'),
            this.hasSwarm() ? this.swarmMetricValue() : String(this.workingCount),
            this.hasSwarm() ? $r('app.color.persona_ai') : $r('app.color.persona_working'),
            this.hasSwarm() ? $r('app.color.persona_ai_wash') : $r('app.color.persona_working_wash'),
            this.hasSwarm() ? 'agents' : 'assistant'
          )
          this.metricTile(
            $r('app.string.widget_open_todos'),
            String(this.openTodos),
            $r('app.color.persona_unread'),
            $r('app.color.persona_unread_wash'),
            'todos'
          )
        }
        .width('100%')

        Row({ space: 6 }) {
          if (this.hasMeeting()) {
            Text(this.nextMeetingPhase === 'live' ? $r('app.string.widget_meeting_live') : (this.nextMeetingCountdown || $r('app.string.widget_meeting_join')))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Bold)
              .fontColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_positive') : $r('app.color.persona_ai'))
              .padding({ left: 6, right: 6, top: 2, bottom: 2 })
              .borderRadius(999)
              .backgroundColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_working_wash') : $r('app.color.persona_ai_wash'))
              .maxLines(1)
            Text(this.nextMeetingRedacted || !this.nextMeetingTitle ? $r('app.string.widget_meeting_redacted') : this.nextMeetingTitle)
              .fontSize(Tokens.cappedFontVp('caption', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
          } else if (this.hasSwarm()) {
            Text($r('app.string.widget_swarm_label'))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Bold)
              .fontColor($r('app.color.persona_ai'))
              .padding({ left: 6, right: 6, top: 2, bottom: 2 })
              .borderRadius(999)
              .backgroundColor($r('app.color.persona_ai_wash'))
              .maxLines(1)
            Text(this.swarmTitle ? this.swarmTitle : this.swarmMetricValue())
              .fontSize(Tokens.cappedFontVp('caption', 1, true))
              .fontColor($r('app.color.persona_secondary'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
          } else {
            Text(this.topTitle ? this.topTitle : $r('app.string.widget_all_caught_up'))
              .fontSize(Tokens.cappedFontVp('caption', 1, true))
              .fontColor($r('app.color.persona_secondary'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
          }
        }
        .width('100%')
        .constraintSize({ minHeight: 44 })
        .alignItems(VerticalAlign.Center)
        .onClick(() => this.openRoute('hero'))
      } else {
        Row({ space: 8 }) {
          this.metricTile(
            $r('app.string.widget_needs_you'),
            String(this.needsYouCount),
            $r('app.color.persona_needs'),
            $r('app.color.persona_needs_wash'),
            'assistant'
          )
          this.metricTile(
            this.hasSwarm() ? $r('app.string.widget_swarm_label') : $r('app.string.widget_working'),
            this.hasSwarm() ? this.swarmMetricValue() : String(this.workingCount),
            this.hasSwarm() ? $r('app.color.persona_ai') : $r('app.color.persona_working'),
            this.hasSwarm() ? $r('app.color.persona_ai_wash') : $r('app.color.persona_working_wash'),
            this.hasSwarm() ? 'agents' : 'assistant'
          )
          this.metricTile(
            $r('app.string.widget_open_todos'),
            String(this.openTodos),
            $r('app.color.persona_unread'),
            $r('app.color.persona_unread_wash'),
            'todos'
          )
        }
        .width('100%')

        Column({ space: 4 }) {
          if (this.hasMeeting()) {
            Row({ space: 6 }) {
              Text(this.nextMeetingPhase === 'live' ? $r('app.string.widget_meeting_live') : (this.nextMeetingCountdown || $r('app.string.widget_meeting_join')))
                .fontSize(Tokens.cappedFontVp('badge', 1, true))
                .fontWeight(FontWeight.Bold)
                .fontColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_positive') : $r('app.color.persona_ai'))
                .padding({ left: 6, right: 6, top: 2, bottom: 2 })
                .borderRadius(999)
                .backgroundColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_working_wash') : $r('app.color.persona_ai_wash'))
                .maxLines(1)
              if (this.nextMeetingAutoJoin) {
                Text($r('app.string.widget_meeting_auto_join'))
                  .fontSize(Tokens.cappedFontVp('badge', 1, true))
                  .fontWeight(FontWeight.Medium)
                  .fontColor($r('app.color.persona_secondary'))
                  .maxLines(1)
              }
              if (!this.nextMeetingRedacted && this.nextMeetingProvider) {
                Text(this.nextMeetingProvider)
                  .fontSize(Tokens.cappedFontVp('badge', 1, true))
                  .fontColor($r('app.color.persona_secondary'))
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
            }
            .width('100%')
            Text(this.nextMeetingRedacted || !this.nextMeetingTitle ? $r('app.string.widget_meeting_redacted') : this.nextMeetingTitle)
              .fontSize(Tokens.cappedFontVp('cardTitle', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          } else if (this.hasSwarm()) {
            Row({ space: 6 }) {
              Text($r('app.string.widget_swarm_label'))
                .fontSize(Tokens.cappedFontVp('badge', 1, true))
                .fontWeight(FontWeight.Bold)
                .fontColor($r('app.color.persona_ai'))
                .padding({ left: 6, right: 6, top: 2, bottom: 2 })
                .borderRadius(999)
                .backgroundColor($r('app.color.persona_ai_wash'))
                .maxLines(1)
              Text(this.swarmMetricValue() + (this.swarmProgress > 0 ? ' · ' + String(this.swarmProgress) + '%' : ''))
                .fontSize(Tokens.cappedFontVp('badge', 1, true))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor($r('app.color.persona_secondary'))
                .maxLines(1)
            }
            .width('100%')
            Text(this.swarmTitle ? this.swarmTitle : $r('app.string.widget_swarm_label'))
              .fontSize(Tokens.cappedFontVp('cardTitle', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          } else {
            Text(this.topTitle ? this.topTitle : $r('app.string.widget_all_caught_up'))
              .fontSize(Tokens.cappedFontVp('cardTitle', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          }
        }
        .width('100%')
        .constraintSize({ minHeight: 56 })
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .padding({ left: 12, right: 12, top: 8, bottom: 8 })
        .borderRadius(12)
        .backgroundColor($r('app.color.persona_grouped'))
        .onClick(() => this.openRoute('hero'))

        Row({ space: 8 }) {
          this.metricTile(
            $r('app.string.widget_today_tokens'),
            this.todayTokens || '0',
            $r('app.color.persona_ai'),
            $r('app.color.persona_ai_wash'),
            'usage'
          )
          this.metricTile(
            $r('app.string.widget_quick_record_dictate'),
            '↗',
            $r('app.color.persona_working'),
            $r('app.color.persona_working_wash'),
            'dictate'
          )
          this.metricTile(
            $r('app.string.widget_quick_record_meeting'),
            '●',
            $r('app.color.persona_danger'),
            $r('app.color.persona_danger_wash'),
            'recording'
          )
        }
        .width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .padding(14)
    .backgroundColor($r('app.color.persona_surface'))
    .borderRadius(20)
    .border({ width: 0.5, color: $r('app.color.persona_hairline_glass'), radius: 20 })
  }
}
