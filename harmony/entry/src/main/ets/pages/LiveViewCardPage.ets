import type { common } from '@kit.AbilityKit';
import { Colors } from '../design/Colors';
import { Strings, tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';

function readStorageString(storage: LocalStorage | undefined, key: string, fallback: string): string {
  if (!storage) return fallback;
  const value = storage.get<string>(key);
  return typeof value === 'string' && value.length > 0 ? value : fallback;
}

@Entry
@ComponentV2
struct LiveViewCardPage {
  @Local mode: string = 'fleet';
  @Local phase: string = 'working';
  @Local title: string = 'Persona';
  @Local subtitle: string = '';
  @Local needsYou: string = '0';
  @Local working: string = '0';
  @Local unread: string = '0';
  @Local item0: string = '';
  @Local item1: string = '';
  @Local topic: string = '';
  @Local status: string = '';
  @Local total: string = '0';
  @Local progress: string = '0';
  @Local autoJoin: string = '0';
  @Local fontColor: string = '';

  aboutToAppear(): void {
    try {
      const host = this.getUIContext().getHostContext() as common.Context | undefined;
      if (host?.resourceManager) {
        Strings.bind(host.resourceManager);
      }
    } catch (_) {}
    try {
      const storage = this.getUIContext().getSharedLocalStorage();
      this.mode = readStorageString(storage, 'mode', 'fleet');
      this.phase = readStorageString(storage, 'phase', 'working');
      this.title = readStorageString(storage, 'title', 'Persona');
      this.subtitle = readStorageString(storage, 'subtitle', '');
      this.needsYou = readStorageString(storage, 'needsYou', '0');
      this.working = readStorageString(storage, 'working', '0');
      this.unread = readStorageString(storage, 'unread', '0');
      this.item0 = readStorageString(storage, 'item0', '');
      this.item1 = readStorageString(storage, 'item1', '');
      this.topic = readStorageString(storage, 'topic', '');
      this.status = readStorageString(storage, 'status', '');
      this.total = readStorageString(storage, 'total', '0');
      this.progress = readStorageString(storage, 'progress', '0');
      this.autoJoin = readStorageString(storage, 'autoJoin', '0');
      this.fontColor = readStorageString(storage, 'fontColor', '');
    } catch (_) {}
  }

  private primaryTextColor(): ResourceColor {
    if (this.fontColor && /^#[0-9A-Fa-f]{6,8}$/.test(this.fontColor)) return this.fontColor;
    return Colors.ink;
  }

  private recordingAccentColor(): ResourceColor {
    if (this.phase === 'paused') return Colors.working;
    if (this.phase === 'uploading') return Colors.action;
    return Colors.danger;
  }

  private recordingBadgeLabel(): string {
    if (this.phase === 'paused') return tr('live_view_recording_capsule_paused');
    if (this.phase === 'uploading') return tr('live_view_recording_capsule_upload');
    return tr('live_view_card_recording_badge');
  }

  private recordingBadgeFill(): ResourceColor {
    if (this.phase === 'paused') return Colors.workingWash;
    if (this.phase === 'uploading') return Colors.accentWell;
    return Colors.dangerWash;
  }

  private meetingAccentColor(): ResourceColor {
    if (this.phase === 'live') return Colors.positive;
    if (this.phase === 'starting_soon') return Colors.working;
    return Colors.action;
  }

  private meetingBadgeFill(): ResourceColor {
    if (this.phase === 'live') return Colors.positiveWash;
    if (this.phase === 'starting_soon') return Colors.workingWash;
    return Colors.accentWell;
  }

  private meetingBadgeLabel(): string {
    return this.phase === 'live'
      ? tr('live_view_meeting_capsule_live')
      : tr('live_view_meeting_capsule_upcoming');
  }

  private swarmAccentColor(): ResourceColor {
    if (this.phase === 'done') return Colors.positive;
    if (this.phase === 'waiting') return Colors.working;
    return Colors.action;
  }

  private swarmProgressPercent(): number {
    const parsed = Number(this.progress);
    if (!Number.isFinite(parsed) || parsed <= 0) return 0;
    return Math.min(100, Math.round(parsed));
  }

  private swarmTotalLabel(): string {
    const w = (this.working || '').trim();
    const t = (this.total || '').trim();
    const wn = Number(w);
    const tn = Number(t);
    if (!t || (Number.isFinite(wn) && Number.isFinite(tn) && tn < wn)) return w;
    return t;
  }

  private swarmBadgeText(): string {
    const w = (this.working || '').trim();
    const t = this.swarmTotalLabel();
    if (w && t) return w + '/' + t;
    if (w) return w;
    return '';
  }

  private swarmBadgeA11yText(): string {
    const w = (this.working || '').trim();
    const t = this.swarmTotalLabel();
    if (w && t) {
      return tr('live_view_swarm_workers_summary').replace('{working}', w).replace('{total}', t);
    }
    if (w) return tr('live_view_swarm_capsule') + ' ' + w;
    return '';
  }

  @Builder
  private countPill(label: string, count: string, accentText: ResourceColor, accentBg: ResourceColor) {
    Row({ space: Tokens.fine }) {
      Text(count)
        .fontSize(Tokens.typeSize('badge'))
        .minFontScale(Tokens.typeMinScale('badge'))
        .maxFontScale(Tokens.typeMaxScale('badge'))
        .fontWeight(FontWeight.Bold)
        .fontColor(accentText)
      Text(label)
        .fontSize(Tokens.typeSize('label'))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .padding({ left: Tokens.gap, right: Tokens.gap, top: Tokens.fine, bottom: Tokens.fine })
    .borderRadius(Tokens.radiusControl)
    .backgroundColor(accentBg)
    .margin({ right: Tokens.spaceXs, bottom: Tokens.fine })
  }

  build() {
    Column({ space: Tokens.spaceXs }) {
      if (this.mode === 'recording') {
        Row({ space: Tokens.spaceXs }) {
          Circle({ width: Tokens.gap, height: Tokens.gap })
            .fill(this.recordingAccentColor())
          Text(this.topic || this.title || tr('live_view_recording_default_topic'))
            .fontSize(Tokens.typeSize('secondary'))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(this.recordingBadgeLabel())
            .fontSize(Tokens.typeSize('badge'))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.recordingAccentColor())
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.hairline, bottom: Tokens.hairline })
            .borderRadius(Tokens.radiusBadge)
            .backgroundColor(this.recordingBadgeFill())
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.status) {
          Text(this.status)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }
      } else if (this.mode === 'meeting') {
        Row({ space: Tokens.spaceXs }) {
          Circle({ width: Tokens.gap, height: Tokens.gap })
            .fill(this.meetingAccentColor())
          Text(this.topic || this.title || tr('live_view_meeting_redacted'))
            .fontSize(Tokens.typeSize('secondary'))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(this.meetingBadgeLabel())
            .fontSize(Tokens.typeSize('badge'))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.meetingAccentColor())
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.hairline, bottom: Tokens.hairline })
            .borderRadius(Tokens.radiusBadge)
            .backgroundColor(this.meetingBadgeFill())
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.status || this.autoJoin === '1') {
          Text(this.status || tr('live_view_meeting_auto_join'))
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }
      } else if (this.mode === 'swarm') {
        Row({ space: Tokens.spaceXs }) {
          Text(this.title || tr('live_view_swarm_redacted'))
            .fontSize(Tokens.typeSize('secondary'))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (this.swarmBadgeText()) {
            Text(this.swarmBadgeText())
              .fontSize(Tokens.typeSize('badge'))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Bold)
              .fontColor(this.swarmAccentColor())
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.hairline, bottom: Tokens.hairline })
              .borderRadius(Tokens.radiusBadge)
              .backgroundColor(Colors.accentWell)
              .accessibilityText(this.swarmBadgeA11yText())
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.subtitle) {
          Text(this.subtitle)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }

        Stack({ alignContent: Alignment.Start }) {
          Row().width('100%').height(4).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.divider)
          if (this.swarmProgressPercent() > 0) {
            Row()
              .width(String(this.swarmProgressPercent()) + '%')
              .height(4)
              .borderRadius(Tokens.radiusCapsule)
              .backgroundColor(this.swarmAccentColor())
          }
        }.width('100%').height(4).clip(true)
          .accessibilityText(
            this.swarmProgressPercent() > 0
              ? (tr('live_view_swarm_capsule') + ' ' + String(this.swarmProgressPercent()) + '%')
              : ''
          )
          .accessibilityLevel(this.swarmProgressPercent() > 0 ? 'yes' : 'no')
      } else {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          if (Number(this.needsYou) > 0) {
            this.countPill(tr('live_view_card_needs_badge'), this.needsYou, Colors.needs, Colors.needsWash)
          }
          if (Number(this.working) > 0) {
            this.countPill(tr('live_view_card_working_badge'), this.working, Colors.working, Colors.workingWash)
          }
          if (Number(this.unread) > 0) {
            this.countPill(tr('live_view_card_unread_badge'), this.unread, Colors.unread, Colors.unreadWash)
          }
        }
        .width('100%')

        if (this.item0) {
          Text(this.item0)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        } else if (this.subtitle) {
          Text(this.subtitle)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }

        if (this.item1) {
          Text(this.item1)
            .fontSize(Tokens.typeSize('label'))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }
      }
    }
    .width('100%')
    .padding({ top: Tokens.fine, bottom: Tokens.fine })
    .alignItems(HorizontalAlign.Start)
  }
}
