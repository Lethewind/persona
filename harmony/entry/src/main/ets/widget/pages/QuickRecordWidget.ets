import { widgetRouteParams } from '../../core/CardRoutes';
import { Tokens } from '../../design/Tokens';

const cardStorage: LocalStorage = LocalStorage.getShared();

@Entry(cardStorage)
@Component
struct QuickRecordWidget {
  @LocalStorageProp('profileId') profileId: string = '';
  @LocalStorageProp('managerId') managerId: string = '';
  @LocalStorageProp('needsYouCount') needsYouCount: number = 0;

  private launchAction(dest: string, autoStart: boolean = false): void {
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: widgetRouteParams('QuickRecordWidget', dest, this.profileId, this.managerId, '', '', '', autoStart)
    });
  }

  build() {
    Column({ space: 8 }) {
      Row({ space: 6 }) {
        Circle()
          .width(8)
          .height(8)
          .fill(this.needsYouCount > 0 ? $r('app.color.persona_needs_mark') : $r('app.color.persona_ai'))
        Text($r('app.string.widget_quick_record_title'))
          .fontSize(Tokens.cappedFontVp('caption', 1, true))
          .fontWeight(FontWeight.Bold)
          .fontColor($r('app.color.persona_ink'))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Button({ type: ButtonType.Normal }) {
        Row({ space: 6 }) {
          SymbolGlyph($r('sys.symbol.mic_fill'))
            .fontSize('17vp')
            .fontColor([$r('app.color.persona_danger')])
          Text($r('app.string.widget_quick_record_meeting'))
            .fontSize(Tokens.cappedFontVp('caption', 1, true))
            .fontWeight(FontWeight.Bold)
            .fontColor($r('app.color.persona_ink'))
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .justifyContent(FlexAlign.Center)
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .constraintSize({ minHeight: 44 })
      .borderRadius(12)
      .backgroundColor($r('app.color.persona_danger_wash'))
      .onClick(() => this.launchAction('recording', true))

      Row({ space: 8 }) {
        Button({ type: ButtonType.Normal }) {
          Column({ space: 3 }) {
            SymbolGlyph($r('sys.symbol.waveform'))
              .fontSize('16vp')
              .fontColor([$r('app.color.persona_ai')])
            Text($r('app.string.widget_quick_record_dictate'))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 48 })
        .borderRadius(12)
        .backgroundColor($r('app.color.persona_ai_wash'))
        .onClick(() => this.launchAction('dictate'))

        Button({ type: ButtonType.Normal }) {
          Column({ space: 3 }) {
            SymbolGlyph($r('sys.symbol.message_fill'))
              .fontSize('16vp')
              .fontColor([$r('app.color.persona_needs')])
            Text($r('app.string.widget_quick_record_chat'))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_ink'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 48 })
        .borderRadius(12)
        .backgroundColor($r('app.color.persona_needs_wash'))
        .onClick(() => this.launchAction('assistant'))
      }
      .width('100%')
      .layoutWeight(1)
    }
    .width('100%')
    .height('100%')
    .padding(12)
    .backgroundColor($r('app.color.persona_surface'))
    .borderRadius(20)
    .border({ width: 0.5, color: $r('app.color.persona_hairline_glass'), radius: 20 })
  }
}
