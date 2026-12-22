import { CapsuleSegmentButtonV2, ColorMetrics, LengthMetrics, SegmentButtonV2Items } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { nativeLookTheme } from '../design/LookTheme';
import { ClientModel } from '../models/ClientModel';
import { DeviceLook } from '../models/DeviceLook';
import { ShellPhoneNavigation } from '../models/ShellPhoneNavigation';
import { ResourceRow, Wire } from '../models/Wire';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { smoothstepLinearColors } from './EdgeFade';

// The page owns the controls and routing. Keep layout inputs as V2 params so an
// already-mounted list or rail follows badge, selection and window changes.
@ComponentV2
export struct ShellNavigationHost {
  @Require @Param model: ClientModel;
  @Require @Param environment: NativeEnvironment;
  @Param rail: boolean = false;
  @Param peer: number = 0;
  @Param projectPlace: boolean = false;
  @Param projectRootRevision: number = 0;
  @Param waitingPersonaCardsCount: number = 0;
  @Param waitingAgentCount: number = 0;
  @Param mainSelected: boolean = false;
  @BuilderParam personaButton: () => void;
  @BuilderParam agentsButton: () => void;
  @BuilderParam expandButton: () => void;
  @BuilderParam palette: () => void;
  @BuilderParam agentsList: () => void;
  @BuilderParam projectRoot: () => void;
  @BuilderParam railEntries: () => void;
  @BuilderParam connectionState: () => void;
  @BuilderParam mainEntry: () => void;
  @BuilderParam sidebarChats: () => void;
  @BuilderParam widePlaces: () => void;

  @Builder personaList() {
    List() {
      if (this.model.error) ListItem() { this.connectionState() }
      ListItemGroup() {
        ListItem() {
          this.mainEntry()
        }.borderRadius(10).backgroundColor(this.mainSelected ? Colors.control : Color.Transparent)
          .selectable(true).selected(this.mainSelected).id('persona.main')
      }.backgroundColor(Colors.surfaceTransparent)
      this.sidebarChats()
      ListItem() {
        Divider().strokeWidth(0.5).color(Colors.divider).margin({ left: 12, right: 12, top: 6, bottom: 6 })
      }
      ListItemGroup() {
        this.widePlaces()
      }.backgroundColor(Color.Transparent)
    }.width('100%').height('100%').backgroundColor(Colors.phoneDrawerSurface).padding({ left: 8, right: 8, bottom: Tokens.listTail })
  }

  @Builder personaRail() {
    List() {
      this.railEntries()
    }
    .width('100%')
    .height('100%')
    .alignListItem(ListItemAlign.Center)
    .scrollBar(BarState.Off)
    .padding({ top: 6, bottom: 12 })
    .backgroundColor(Colors.grouped)
    .id('shell.rail.persona_list')
  }

  @Builder railShell() {
    Column() {
      Column({ space: 2 }) {
        Stack({ alignContent: Alignment.TopEnd }) {
          this.personaButton()
          if (this.waitingPersonaCardsCount > 0 && this.peer !== 0) {
            Circle().width(8).height(8).fill(Colors.needs).stroke(Colors.surface).strokeWidth(1.5)
              .offset({ x: -3, y: 3 }).hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
          }
        }

        Stack({ alignContent: Alignment.TopEnd }) {
          this.agentsButton()
          if (this.waitingAgentCount > 0 && this.peer !== 1) {
            Circle().width(8).height(8).fill(Colors.needs).stroke(Colors.surface).strokeWidth(1.5)
              .offset({ x: -3, y: 3 }).hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
          }
        }
      }
      .padding(4)
      .margin({ top: 10, bottom: 8 })
      .backgroundColor(Colors.surface)
      .borderRadius(22)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.divider, radius: 22 })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .id('shell.rail.peer')

      Divider().strokeWidth(0.5).color(Colors.divider).width(32)

      Column() {
        if (this.peer === 1 && !this.projectPlace) this.agentsList()
        else this.personaRail()
      }.width('100%').layoutWeight(1)

      Divider().strokeWidth(0.5).color(Colors.divider).width(32)

      if (this.model.profile.id) {
        Column() {
          this.palette()
        }.padding({ top: 10 })
      }

      this.expandButton()
    }
    .width('100%')
    .height('100%')
    .alignItems(HorizontalAlign.Center)
    .backgroundColor(Colors.grouped)
    .id('shell.rail')
  }

  build() {
    if (this.rail) {
      this.railShell()
    } else if (this.projectPlace) {
      ForEach([this.projectRootRevision], (_revision: number) => { this.projectRoot() }, (revision: number) => String(revision))
    }
    else if (this.peer === 1) this.agentsList()
    else this.personaList()
  }
}

@ComponentV2
export struct ShellPeerTitle {
  @Param supportsInspector: boolean = false;
  @Param peer: number = 0;
  @Event selectPeer: (index: number) => void = (_index: number): void => {};
  @BuilderParam shellMenu: () => void;

  private colorMetric(color: ResourceColor): ColorMetrics | undefined {
    try {
      return ColorMetrics.resourceColor(color);
    } catch (_) {
      return undefined;
    }
  }

  build() {
    Row({ space: this.supportsInspector ? 0 : Tokens.gap }) {
      CapsuleSegmentButtonV2({ items: new SegmentButtonV2Items([
        { symbol: Symbols.persona, accessibilityText: tr('persona') },
        { symbol: Symbols.agents, accessibilityText: tr('agents') }]),
        selectedIndex: this.peer, $selectedIndex: (index: number) => this.selectPeer(index),
        itemSelectedBackgroundColor: this.colorMetric(Colors.action),
        itemSymbolFontColor: this.colorMetric(Colors.secondary),
        itemSelectedSymbolFontColor: this.colorMetric(Colors.onAction),
        itemSymbolFontSize: LengthMetrics.vp(18),
        buttonBackgroundColor: this.colorMetric(Colors.control),
        itemMinHeight: LengthMetrics.vp(38), buttonMinHeight: LengthMetrics.vp(38) })
        .width(84)
        .flexShrink(0)
        .id('shell.peer')
      if (!this.supportsInspector) {
        Blank().layoutWeight(1)
      }
      this.shellMenu()
    }.width('100%').constraintSize({ minHeight: Tokens.header })
      .justifyContent(this.supportsInspector ? FlexAlign.SpaceBetween : FlexAlign.Start)
      .padding({ left: this.supportsInspector ? Tokens.spaceS : Tokens.page }).alignItems(VerticalAlign.Center)
  }
}

@ComponentV2
export struct ShellPhonePlaces {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Param session: boolean = false;
  @BuilderParam compactPlaces: () => void;

  build() {
    if (this.session) {
      // A tool push retains the session header outside Navigation. Renew only its
      // native resource scope when appearance changes, leaving both destinations mounted.
      ForEach([this.environment.dark], (dark:boolean) => {
        WithTheme({ theme:nativeLookTheme(this.look,this.model.style,dark), colorMode:dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
          this.compactPlaces()
        }
      }, (dark:boolean) => String(dark))
    } else this.compactPlaces()
  }
}

@ComponentV2
export struct ShellPeerSegment {
  @Require @Param phone: ShellPhoneNavigation;
  @Require @Param environment: NativeEnvironment;
  @Param peer: number = 0;
  @Param waitingAgentCount: number = 0;
  @BuilderParam persona: () => void;
  @BuilderParam agents: () => void;

  build() {
    Stack({alignContent:Alignment.Start}) {
      Row().width(this.phone.peerSegmentWidth()).height(this.phone.peerSegmentHeight()).borderRadius((this.phone.peerSegmentHeight()+8)/2)
        .backgroundColor(Colors.styleID==='beautiful' ? Colors.beautifulSurface : (this.environment.dark ? Colors.sheetControl : Colors.control))
        .shadow({radius:Colors.styleID==='beautiful' ? 2 : 4,color:Colors.peerActionShadow,offsetY:1})
        .translate({x:(this.peer+this.phone.peerDrag)*this.phone.peerSegmentWidth()})
        .animation(this.phone.peerDrag === 0 ? Motion.state(this.environment.reduceMotion) : undefined)
        .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
      Row() {
        this.persona()
        Stack({alignContent: Alignment.TopEnd}) {
          this.agents()
          if (this.waitingAgentCount>0) {
            Text(this.waitingAgentCount>99 ? '99+' : String(this.waitingAgentCount))
              .fontSize(Tokens.typeSize('badge',this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontFeature(Tokens.tabularNumerals)
              .maxLines(1)
              .fontWeight(FontWeight.Bold).fontColor(Colors.onAction).textAlign(TextAlign.Center)
              .constraintSize({minWidth:16,minHeight:16}).padding({left:4,right:4}).borderRadius(9)
              .backgroundColor(Colors.action).border({width:1.5,color:Colors.canvas,radius:9})
              .offset({x:2,y:-3}).hitTestBehavior(HitTestMode.None)
              .accessibilityLevel('no').id('shell.agents.waiting')
          }
        }
      }
    }.padding(4).borderRadius((this.phone.peerSegmentHeight()+8)/2).flexShrink(1)
      .backgroundColor(Colors.styleID==='beautiful' ? Colors.beautifulSegmentSurface : Colors.surface)
      .border({width:PhoneStyle.surfaceEdgeWidth(.5),color:Colors.styleID==='beautiful' ? Colors.beautifulSegmentRim : Colors.styleEdge || Colors.divider,radius:(this.phone.peerSegmentHeight()+8)/2})
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }
}

@ComponentV2
export struct ShellTopScrim {
  @Param canvas: boolean = false;
  @Param dark: boolean = false;

  build() {
    Row()
      .width('100%')
      .height(28)
      .linearGradient({
        direction: GradientDirection.Bottom,
        colors: smoothstepLinearColors(this.canvas ? Colors.canvas : Colors.grouped, true, 0, 8, this.dark)
      })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
      .id('shell.header.top_scrim')
  }
}

@ComponentV2
export struct ShellDrawerLabel {
  @Require @Param symbol: Resource;
  @Require @Param title: string;
  @Require @Param kind: string;
  @Param count: number = 0;
  @Param wide: boolean = false;
  @Param compact: boolean = false;
  @Param fontScale: number = 1;

  private drawerMetric(points: number): number {
    return this.wide ? points : PhoneStyle.sidebarMetric(points,this.fontScale);
  }

  build() {
    Row({ space: 16 }) {
      SymbolGlyph(this.symbol).fontSize(String(this.drawerMetric(this.wide ? 20 : 22))+'vp').fontColor([Colors.ink]).width(this.drawerMetric(24))
      Text(this.title)
        .fontSize(Tokens.typeSize('bodyUi',this.compact))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
      if ((this.kind === 'inbox' || this.kind === 'todo') && this.count > 0) {
        Text(this.count>99 ? '99+' : String(this.count))
          .fontSize(Tokens.typeSize('caption',this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .textAlign(TextAlign.Center)
          .constraintSize({ minWidth: 22 })
          .padding({left:6,right:6,top:2,bottom:2}).backgroundColor(Colors.control).borderRadius(16)
          .maxLines(1)
          .accessibilityText(String(this.count)).id('spaces.count.' + this.kind)
      }
    }.padding({left:12,right:12,top:4,bottom:4}).constraintSize({minHeight:this.drawerMetric(44)}).width('100%')
  }
}

@ComponentV2
export struct ShellAssistantLabel {
  @Require @Param row: ResourceRow;
  @Require @Param look: DeviceLook;
  @Param subtitle: string = '';
  @Param minHeight: number = 44;

  build() {
    Row({ space: 8 }) {
      Stack({ alignContent: Alignment.BottomEnd }) {
        Image(this.look.avatarUri || $r('app.media.phone_persona_face')).width(38).height(38).objectFit(ImageFit.Cover).borderRadius(19)
        if (Wire.has(this.row.data(), 'online')) Circle().width(10).height(10)
          .fill(Wire.bool(this.row.data(), 'online') ? Colors.positive : Colors.secondary)
          .stroke(Colors.surface).strokeWidth(2)
      }
      Column({ space: 1 }) {
        Row({ space: 4 }) {
          Text(this.row.title || this.row.id).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('navTitle')).maxFontScale(Tokens.navigationTextMaxScale).fontWeight(FontWeight.Bold).fontColor(Colors.ink)
            .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
          SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary])
        }.width('100%')
        if (this.subtitle) Text(this.subtitle).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.navigationTextMaxScale).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
          .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%')
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
    }.width('100%').constraintSize({ minHeight: this.minHeight })
  }
}

@ComponentV2
export struct ShellDrawerBackdrop {
  @Require @Param phone: ShellPhoneNavigation;

  build() {
    Row() {
      Row().width(this.phone.drawerFraction * this.phone.drawerWidth()).height('100%')
        .background(Colors.phoneDrawerSurface, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
      Stack() {
        Row().width('100%').height('100%').background(Colors.canvas, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
        Row().width('100%').height('100%').opacity(this.phone.drawerFraction)
          .background(Colors.subtleScrim, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
      }.layoutWeight(1).height('100%')
    }.width('100%').height('100%').hitTestBehavior(HitTestMode.None).accessibilityLevel('no-hide-descendants')
  }
}
