import type { UIContext } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { i18n } from '@kit.LocalizationKit';
import { shouldYieldPhonePanToChild } from '../core/AssistantStripSwipe';
import { usesSystemStyleColors } from '../core/DeviceLook';
import { resolveCompactPeerIndex } from '../core/ShellRouteState';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import type { ClientModel } from './ClientModel';
import { conversationTopicsStore } from './ConversationTopicsStore';
import type { DeviceLook } from './DeviceLook';
import { completesPhonePeerPan, phonePanIntent, finishesPhonePan } from './PhoneNavigation';
import { ResourceRow, Wire } from './Wire';

// The window owns routes and overlays. Read them at gesture time, including when
// a drag finishes after the user has switched to a different place or profile.
export interface ShellPhoneHost {
  readonly model: ClientModel;
  readonly look: DeviceLook;
  readonly environment: NativeEnvironment;
  detail: () => ClientModel;
  phoneTop: () => string;
  pinnedCount: () => number;
  getUIContext: () => UIContext;
  wide: () => boolean;
  phoneAtRoot: () => boolean;
  phonePeer: () => boolean;
  overlayOpen: () => boolean;
  spacesShown: () => boolean;
  setSpacesShown: (shown: boolean) => void;
  moreShown: () => boolean;
  setMoreShown: (shown: boolean) => void;
  setMoreDrag: (fraction: number) => void;
  browsePeer: (index: number) => void;
  menuTime: () => number;
}

@ObservedV2
export class ShellPhoneNavigation {
  private readonly host: ShellPhoneHost;
  @Trace peerDrag: number = 0;
  @Trace drawerFraction: number = 0;
  @Trace drawerMounted: boolean = false;
  @Trace phoneWidth: number = 0;
  @Trace phoneHeight: number = 0;
  private gestureKind: string = '';
  private gestureScope: string = '';
  private gesturePlace: number = -1;
  private drawerFrom: number = 0;
  private drawerAnimation: number = 0;
  private drawerVelocity: number = 0;
  private drawerTapBlockedUntil: number = 0;

  constructor(host: ShellPhoneHost) {
    this.host = host;
  }

  updateSize(now: Area): boolean {
    const width = Number(now.width), height = Number(now.height);
    const changed = width !== this.phoneWidth || height !== this.phoneHeight;
    this.phoneWidth = width;
    this.phoneHeight = height;
    return changed;
  }

  private compactPeerIndex(): number { return resolveCompactPeerIndex(this.host.model.section); }
  private mergedPhone(): boolean { return !this.host.wide() && this.host.look.phoneNavigation === 'merged'; }

  peerSegmentFontSize(): number { return this.host.environment.isCompactSlab ? 14.5 : 15.5; }
  peerActionSize(): number {
    return this.host.environment.isCompactSlab
      ? PhoneStyle.formSize(38, 44, this.host.environment.fontScale)
      : PhoneStyle.formSize(Tokens.controlBar, 57.7, this.host.environment.fontScale);
  }
  compactChromeGap(): number { return this.host.environment.isCompactSlab ? 4 : 6; }
  compactBarHorizontalPadding(): number { return this.host.environment.isCompactSlab ? 10 : 16; }
  sessionActionSize(): number { return PhoneStyle.formSize(44,57.7,this.host.environment.fontScale); }
  peerSegmentHeight(): number { return PhoneStyle.formSize(39.7,47.3,this.host.environment.fontScale); }
  private hasCompactTopicsBadge(): boolean {
    const owner = this.host.detail();
    if (owner.selected.kind !== 'conversation') return false;
    const convId = owner.selected.session || owner.selected.id;
    if (!convId) return false;
    if (!(this.host.phonePeer() && this.compactPeerIndex() === 0 || this.host.phoneTop() === 'conversation')) return false;
    const groupId = owner.profile.id || (owner.demo ? 'demo' : '');
    return conversationTopicsStore.cell(groupId, convId).badge.shown;
  }
  peerSegmentWidth(): number {
    const action = this.peerActionSize();
    const gap = this.compactChromeGap();
    const paletteReserve = this.host.phonePeer() && this.host.model.profile.id ? action + gap : 0;
    const topicsReserve = this.hasCompactTopicsBadge() ? (this.host.environment.isCompactSlab ? 38 : Tokens.controlBar) + gap : 0;
    const showPinned = this.host.phonePeer() && this.compactPeerIndex() === 0 || this.host.phoneTop() === 'conversation';
    const pinnedCount = showPinned ? this.host.pinnedCount() : 0;
    const pinnedReserve = pinnedCount * (action + gap);
    const chromeBudget = this.compactBarHorizontalPadding() * 2 + 2 * action + paletteReserve + topicsReserve + pinnedReserve + 8 + gap * 4;
    const room = (this.phoneWidth - chromeBudget) / 2;
    return Math.max(44, Math.min(PhoneStyle.formSize(98,114,this.host.environment.fontScale), room));
  }
  compactFormHeight(): number | SheetSize {
    if (!this.fullHeightPhone()) return SheetSize.LARGE;
    const ui = this.host.getUIContext(), env = this.host.environment;
    // Leave the status area visible and retain a margin above a taller native cutout.
    return ui.px2vp(env.windowHeightPx) - Math.max(Tokens.compactStatusInset, ui.px2vp(env.safeTopPx) + 8);
  }
  fullHeightPhone(): boolean {
    const ui = this.host.getUIContext(), env = this.host.environment;
    const width = ui.px2vp(env.windowWidthPx), height = ui.px2vp(env.windowHeightPx);
    return env.isFullScreen && !env.nativeHoverAvailable && width > 0 && width < 600 && height >= 600 && height > width;
  }
  compactNavigationInset(): number {
    if (!this.host.model.profile.id || !this.fullHeightPhone() || this.host.environment.safeTopPx <= 0) return 0;
    return Math.max(0, Tokens.compactStatusInset - this.host.getUIContext().px2vp(this.host.environment.safeTopPx));
  }

  drawerWidth(): number { return Math.min(380, Math.max(1,this.phoneWidth * 0.82)); }

  drawerStateChanged(): void {
    if (this.host.wide()) { this.drawerFraction = 0; this.drawerMounted = false; this.drawerVelocity = 0; return; }
    const velocity = this.drawerVelocity;
    this.drawerVelocity = 0;
    this.settlePhoneDrawer(this.host.spacesShown(), velocity);
  }
  private settlePhoneDrawer(open:boolean, velocity:number = 0): void {
    const revision = ++this.drawerAnimation;
    if (this.host.environment.reduceMotion) {
      this.drawerFraction = open ? 1 : 0;
      this.drawerMounted = open;
      return;
    }
    if (open) this.drawerMounted = true;
    const param = Motion.drawer(this.host.environment.reduceMotion, velocity, this.drawerWidth(), (): void => {
      if (revision === this.drawerAnimation && !this.host.spacesShown()) this.drawerMounted = false;
    });
    this.host.getUIContext().animateTo(param, (): void => { this.drawerFraction = open ? 1 : 0; });
  }
  startPhonePan(event:GestureEvent): void {
    this.gestureKind = '';
    if (this.host.wide() || !this.host.model.profile.id || this.host.overlayOpen()) return;
    const finger = event.fingerList[0];
    if (!finger) return;
    const x = finger.localX - event.offsetX, y = finger.localY - event.offsetY;
    this.gestureKind = phonePanIntent(this.mergedPhone() ? -1 : this.compactPeerIndex(),this.host.phoneAtRoot(),this.host.spacesShown(),x,y,this.phoneWidth,this.phoneHeight,event.offsetX,event.offsetY,{navigationMode:this.host.look.phoneNavigation,moreShown:this.host.moreShown(),moreEnabled:true});
    this.gestureScope = this.host.model.scope(); this.gesturePlace = this.host.model.section;
    this.drawerFrom = this.drawerFraction;
    if (this.mergedPhone() && (this.gestureKind === 'persona' || this.gestureKind === 'agents')) this.gestureKind = '';
    if (this.gestureKind === 'open' || this.gestureKind === 'close') {
      this.drawerAnimation++; this.drawerMounted = true;
    }
  }
  drawerAcceptsTap():boolean {
    return this.host.wide() || this.host.spacesShown() && this.gestureKind !== 'close' && Date.now() >= this.drawerTapBlockedUntil;
  }
  movePhonePan(dx:number): void {
    if (this.host.environment.reduceMotion) return;
    if (this.gestureKind === 'open' || this.gestureKind === 'close')
      this.drawerFraction = Math.max(0,Math.min(1,this.drawerFrom + dx / this.drawerWidth()));
    else if (this.gestureKind === 'more' || this.gestureKind === 'leave_more') {
      const w = Math.max(this.phoneWidth, 1);
      this.host.setMoreDrag(Math.max(0.001, Math.min(1, this.gestureKind === 'more' ? -dx / w : 1 - Math.max(0, dx) / w)));
    } else if (this.gestureKind === 'agents' || this.gestureKind === 'persona') {
      const here = this.compactPeerIndex();
      const dir = -1;
      this.peerDrag = Math.max(-here, Math.min(1 - here, dir * dx / Math.max(this.phoneWidth, 1)));
    }
  }
  endPhonePan(dx:number,vx:number): void {
    const kind = this.gestureKind; this.gestureKind = '';
    if (!kind) return;
    if (kind === 'agents' || kind === 'persona') this.peerDrag = 0;
    if (kind === 'more' || kind === 'leave_more') this.host.setMoreDrag(0);
    if (this.gestureScope !== this.host.model.scope() || this.host.model.section !== this.gesturePlace) {
      this.settlePhoneDrawer(this.host.spacesShown()); this.host.setMoreShown(false); return;
    }
    const done = finishesPhonePan(dx,vx,kind === 'open' || kind === 'close' ? this.drawerWidth() : this.phoneWidth);
    if (kind === 'close') this.drawerTapBlockedUntil = Date.now() + 200;
    if (kind === 'open' || kind === 'close') {
      const open = done ? kind === 'open' && dx > 0 || kind === 'close' && dx >= 0 : this.host.spacesShown();
      if (open !== this.host.spacesShown()) { Haptics.selection(); this.drawerVelocity = vx; this.host.setSpacesShown(open); }
      else this.settlePhoneDrawer(open, vx);
    } else if (done && (kind === 'more' && dx < 0 || kind === 'leave_more' && dx > 0)) {
      Haptics.selection(); this.host.setMoreShown(kind === 'more');
    } else if (this.host.phonePeer() && completesPhonePeerPan(kind, dx, vx, this.phoneWidth)) {
      Haptics.selection();
      this.host.browsePeer(kind === 'agents' ? 1 : 0);
    }
  }
  judgePhonePan(event: BaseGestureEvent, current: GestureRecognizer, peers: GestureRecognizer[]): GestureJudgeResult {
    if (current.getTag() !== 'phone.shell.pan') return GestureJudgeResult.CONTINUE;
    const dx = (event as PanGestureEvent).offsetX;
    const finger = event.fingerList[0];
    const startX = finger ? finger.localX - dx : -1;
    const leftEdgeOpen = !this.host.wide() && this.host.phoneAtRoot() && !this.host.spacesShown() && !this.host.moreShown() && !this.host.overlayOpen() && dx > 0 && startX >= 0 && startX < 28;
    if (leftEdgeOpen) {
      for (const peer of peers) {
        if (peer.isBuiltIn() && peer instanceof PanRecognizer && peer.getDirection() === PanDirection.Horizontal) peer.preventBegin();
      }
      return GestureJudgeResult.CONTINUE;
    }
    for (const peer of peers) {
      if (!(peer instanceof PanRecognizer)) continue;
      const target = peer.getEventTargetInfo();
      const scrollable = target instanceof ScrollableTargetInfo;
      const isHoriz = (peer.getDirection() & PanDirection.Horizontal) !== 0;
      if (shouldYieldPhonePanToChild(isHoriz, target.getId(), scrollable, scrollable ? target.isBegin() : true, scrollable ? target.isEnd() : true, dx, startX)) {
        return GestureJudgeResult.REJECT;
      }
    }
    return GestureJudgeResult.CONTINUE;
  }

  managerLine(row: ResourceRow): string {
    const data = row.data(), now = this.host.menuTime();
    if (row.isInstallingManager()) {
      const expiry = Date.parse(Wire.text(data,'installing'));
      if (!Number.isFinite(expiry)) return tr('admin_manager_installing');
      return expiry <= now ? tr('phone_switcher_expired') : tr('phone_switcher_expiry').replace('{minutes}',String(Math.max(1,Math.round((expiry-now)/60000))));
    }
    if (!Wire.has(data,'online')) return '';
    if (Wire.bool(data,'online')) {
      const host = Wire.text(data,'host');
      return host ? tr('admin_manager_online') + ' · ' + host : tr('admin_manager_online');
    }
    const seen = Date.parse(Wire.text(data,'last_seen'));
    if (!Number.isFinite(seen)) return tr('offline');
    const locale = this.host.model.language === 'default' ? i18n.System.getSystemLanguage() : this.host.model.language;
    const seconds = (seen-now)/1000, elapsed = Math.abs(seconds);
    const units: Intl.RelativeTimeFormatUnit[] = ['second','minute','hour','day','week','month','year'];
    const sizes: number[] = [1,60,3600,86400,7*86400,30.44*86400,365.25*86400];
    const next = sizes.findIndex((duration: number): boolean => elapsed < duration);
    const index = next < 0 ? sizes.length-1 : Math.max(0,next-1);
    const relative = new Intl.RelativeTimeFormat(locale,{numeric:'auto',style:'long'}).format(Math.round(seconds/sizes[index]),units[index]);
    return tr('phone_switcher_synced').replace('{time}',relative);
  }
  assistantMenuWidth(): number {
    const available = this.phoneWidth || this.host.getUIContext().px2vp(this.host.environment.windowWidthPx);
    return Math.min(PhoneStyle.sidebarMetric(300, this.host.environment.fontScale), Math.max(1, available - 20));
  }
  assistantMenuTint(): ResourceColor {
    return this.host.look.accentId === 'style' && usesSystemStyleColors(this.host.model.style) ? $r('app.color.persona_needs_mark') : Colors.link;
  }
  assistantWell(): number { return PhoneStyle.sidebarMetric(36, this.host.environment.fontScale); }
  assistantAvatarColor(row: ResourceRow): ResourceColor {
    if (row.id === this.host.model.rosterDefaultId || !this.host.model.rosterDefaultId) return $r('app.color.persona_switcher_avatar');
    const hues: ResourceColor[] = [Colors.avatarHue0, Colors.avatarHue1, Colors.avatarHue2, Colors.avatarHue3, Colors.avatarHue4];
    const hue = new util.TextEncoder().encodeInto(row.id).reduce((sum: number, byte: number): number => sum + byte, 0);
    return hues[hue % hues.length];
  }
}
