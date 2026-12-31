import { LengthMetrics } from '@kit.ArkUI';
import { sidebarChatStatusLabelKey } from '../core/SidebarChatStatus';
import { BackgroundPulseMark } from '../design/BackgroundPulseMark';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { assistantChatTitleParts } from '../models/AssistantRecentChats';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

export function assistantSourceSymbol(key: string): Resource {
  switch (key) {
    case 'all': return $r('sys.symbol.list_bullet_square');
    case 'mine': return $r('sys.symbol.person');
    case 'directions': return $r('sys.symbol.compass');
    case 'inbox': return $r('sys.symbol.inbox');
    case 'task': return $r('sys.symbol.alarm');
    case 'lark_agent': return $r('sys.symbol.text_bubble_left_2');
    case 'spawned': return Symbols.persona;
    case 'extension': return Symbols.apps;
    default: return Symbols.gear;
  }
}

@ComponentV2
export struct AssistantChatTitle {
  @Require @Param title: string;
  @Param source: string = '';
  @Require @Param isDirection: boolean;
  @Require @Param showDirectionBadges: boolean;
  @Param gap: number = 4;
  @Param identity: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;
  build() {
    Flex({direction:FlexDirection.Row,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(this.gap)}}) {
      if (this.showDirectionBadges && this.isDirection) SymbolGlyph($r('sys.symbol.compass'))
        .fontSize(Tokens.interfaceFontVp(13,nativeEnvironment.fontScale)).fontColor([Colors.link])
        .flexShrink(0).accessibilityLevel('no').id(this.identity+'.direction')
      Text() {
        Span(assistantChatTitleParts(this.title)[0]).fontColor(Colors.secondary)
        Span(assistantChatTitleParts(this.title)[1]).fontColor(Colors.ink)
      }.fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1).constraintSize({minWidth:0}).id(this.identity+'.title')
      if (this.source === 'lark_agent') Image($r('app.media.brand_lark'))
        .width(PhoneStyle.sidebarMetric(14,nativeEnvironment.fontScale)).aspectRatio(1).objectFit(ImageFit.Contain)
        .flexShrink(0).accessibilityLevel('no').id(this.identity+'.source')
      else if (this.source) SymbolGlyph(assistantSourceSymbol(this.source))
        .fontSize(Tokens.interfaceFontVp(13,nativeEnvironment.fontScale)).fontColor([Colors.secondary])
        .flexShrink(0).accessibilityLevel('no').id(this.identity+'.source')
    }.width('100%')
  }
}

@ComponentV2
export struct AssistantChatStateMark {
  @Require @Param state: string;
  @Param identity: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;
  build() {
    if (this.state === 'working') LoadingProgress()
      .width(PhoneStyle.sidebarMetric(13,this.env.fontScale)).aspectRatio(1)
      .color(Colors.workingMark).accessibilityLevel('no').id(this.identity+'.working')
    else if (this.state === 'background_working') Row() {
      BackgroundPulseMark({
        markSize: PhoneStyle.sidebarMetric(13, this.env.fontScale),
        tint: Colors.secondary
      })
    }
      .accessibilityLevel('no')
      .accessibilityText(tr(sidebarChatStatusLabelKey('background_working')))
      .id(this.identity + '.background_working')
    else if (this.state === 'background_waiting') SymbolGlyph(Symbols.waiting)
      .fontSize(String(PhoneStyle.sidebarMetric(13, this.env.fontScale)) + 'vp')
      .fontColor([Colors.secondary])
      .accessibilityLevel('no')
      .accessibilityText(tr(sidebarChatStatusLabelKey('background_waiting')))
      .id(this.identity + '.background_waiting')
    else if (this.state === 'needs_you' || this.state === 'unread') Circle()
      .width(PhoneStyle.sidebarMetric(8,this.env.fontScale)).aspectRatio(1)
      .fill(this.state === 'needs_you' ? Colors.needsMark : Colors.unreadMark).accessibilityLevel('no').id(this.identity+'.'+this.state)
  }
}
