import { widgetRouteParams } from '../../core/CardRoutes';
import { Tokens } from '../../design/Tokens';

const cardStorage: LocalStorage = LocalStorage.getShared();

@Entry(cardStorage)
@Component
struct UsageComputersWidget {
  @LocalStorageProp('profileId') profileId: string = '';
  @LocalStorageProp('managerId') managerId: string = '';
  @LocalStorageProp('todayTokens') todayTokens: string = '0';
  @LocalStorageProp('onlineComputers') onlineComputers: number = 0;
  @LocalStorageProp('totalComputers') totalComputers: number = 0;
  @LocalStorageProp('topComputerName') topComputerName: string = '';
  @LocalStorageProp('demoMode') demoMode: boolean = false;

  private openDestination(dest: string): void {
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: widgetRouteParams('UsageComputersWidget', dest, this.profileId, this.managerId)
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

  private computersValue(): string {
    if (this.totalComputers > 0) {
      return String(this.onlineComputers) + '/' + String(this.totalComputers);
    }
    return String(this.onlineComputers);
  }

  build() {
    Column({ space: 6 }) {
      Row({ space: 8 }) {
        Row({ space: 6 }) {
          SymbolGlyph($r('sys.symbol.computer'))
            .fontSize('15vp')
            .fontColor([$r('app.color.persona_ai')])
          Text($r('app.string.widget_usage_title'))
            .fontSize(Tokens.cappedFontVp('caption', 1, false))
            .fontWeight(FontWeight.Bold)
            .fontColor($r('app.color.persona_ink'))
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 44 })
        .alignItems(VerticalAlign.Center)
        .onClick(() => this.openDestination('usage'))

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
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Row({ space: 8 }) {
        Column({ space: 2 }) {
          Text(this.todayTokens || '0')
            .fontSize(Tokens.cappedFontVp('pageTitle', 1, true))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Bold)
            .fontColor($r('app.color.persona_ai'))
            .maxLines(1)
          Text($r('app.string.widget_today_tokens'))
            .fontSize(Tokens.cappedFontVp('badge', 1, true))
            .fontWeight(FontWeight.Medium)
            .fontColor($r('app.color.persona_secondary'))
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 52 })
        .padding({ left: 10, right: 10, top: 8, bottom: 8 })
        .borderRadius(12)
        .backgroundColor($r('app.color.persona_ai_wash'))
        .alignItems(HorizontalAlign.Start)
        .onClick(() => this.openDestination('usage'))

        Column({ space: 2 }) {
          Text(this.computersValue())
            .fontSize(Tokens.cappedFontVp('pageTitle', 1, true))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Bold)
            .fontColor(this.onlineComputers > 0 ? $r('app.color.persona_positive') : $r('app.color.persona_secondary'))
            .maxLines(1)
          Text($r('app.string.widget_usage_computers'))
            .fontSize(Tokens.cappedFontVp('badge', 1, true))
            .fontWeight(FontWeight.Medium)
            .fontColor($r('app.color.persona_secondary'))
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .constraintSize({ minHeight: 52 })
        .padding({ left: 10, right: 10, top: 8, bottom: 8 })
        .borderRadius(12)
        .backgroundColor(this.onlineComputers > 0 ? $r('app.color.persona_unread_wash') : $r('app.color.persona_control'))
        .alignItems(HorizontalAlign.Start)
        .onClick(() => this.openDestination('machines'))
      }
      .width('100%')

      Row({ space: 6 }) {
        Circle()
          .width(7)
          .height(7)
          .fill(this.onlineComputers > 0 ? $r('app.color.persona_positive') : $r('app.color.persona_secondary'))
        Text(this.topComputerName ? this.topComputerName : $r('app.string.widget_usage_no_computers'))
          .fontSize(Tokens.cappedFontVp('caption', 1, true))
          .fontColor($r('app.color.persona_secondary'))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
      }
      .width('100%')
      .constraintSize({ minHeight: 44 })
      .alignItems(VerticalAlign.Center)
      .onClick(() => this.openDestination('machines'))
    }
    .width('100%')
    .height('100%')
    .padding(12)
    .backgroundColor($r('app.color.persona_surface'))
    .borderRadius(20)
    .border({ width: 0.5, color: $r('app.color.persona_hairline_glass'), radius: 20 })
  }
}
