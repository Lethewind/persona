import { IconActions } from '../design/IconActions';
import { ATTACHMENT_STATUS_PREPARING, ChatAttachment } from '../models/ChatAttachments';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { tr } from '../design/Strings';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct AttachmentStrip {
  @Require @Param attachments: ChatAttachment[];
  @Param errorKey: string = '';
  @Param actionsEnabled: boolean = true;
  @Event onRemove: (id: string) => void = () => {};
  @Event onEdit: (id: string) => void = () => {};
  @Event onPreview: (item: ChatAttachment) => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Builder imageMenu(item: ChatAttachment) {
    Menu() {
      MenuItem({ content: tr('annotate') }).enabled(this.actionsEnabled).onClick(() => this.onEdit(item.id)).id('chat.attachment.edit.' + item.id)
    }
  }
  @Builder preparingTile(item: ChatAttachment) {
    Stack({ alignContent: Alignment.TopEnd }) {
      Stack({ alignContent: Alignment.Bottom }) {
        Stack({ alignContent: Alignment.Center }) {
          if (item.previewUri) {
            Image(item.previewUri)
              .width(50)
              .height(50)
              .borderRadius(Tokens.radiusBadge)
              .objectFit(ImageFit.Cover)
              .opacity(0.5)
              .blur(4)
          }
          Stack() {
            Circle().width(20).height(20).fill(Colors.surface)
            LoadingProgress().width(12).height(12).color(Colors.action)
          }
        }
        .width(50)
        .height(50)
        .borderRadius(Tokens.radiusBadge)
        .backgroundColor(Colors.control)
        .clip(true)

        Row() {
          Rect()
            .width('55%')
            .height(2)
            .fill(Colors.action)
            .borderRadius(Tokens.radiusCapsule)
        }
        .width(38)
        .height(2)
        .margin({ bottom: 4 })
        .borderRadius(Tokens.radiusCapsule)
        .backgroundColor(Colors.divider)
        .clip(true)
      }
      .width(52)
      .height(52)
      .padding(1)
      .borderRadius(Tokens.radiusBadge)
      .backgroundColor(Colors.control)
      .border({ width: Tokens.hairline, color: Colors.divider, radius: Tokens.radiusBadge })
      .hitTestBehavior(HitTestMode.None)

      Button({ type: ButtonType.Circle }) {
        SymbolGlyph(IconActions.symbol('remove'))
          .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([Colors.ink])
      }
      .width(20)
      .height(20)
      .padding(0)
      .margin({ top: 2, right: 2 })
      .backgroundColor(Colors.surface)
      .responseRegion(ButtonStyles.touchRegion(20))
      .accessibilityText(tr('attachment_cancel').replace('{name}', item.name))
      .bindTips(tr('attachment_cancel').replace('{name}', item.name))
      .onClick(() => this.onRemove(item.id))
      .id('chat.attachment.cancel.' + item.id)
    }
    .width(52)
    .height(52)
    .accessibilityText(tr('attachment_preparing').replace('{name}', item.name))
    .id('chat.attachment.' + item.id)
  }
  @Builder item(item: ChatAttachment) {
    if (item.status === ATTACHMENT_STATUS_PREPARING) {
      this.preparingTile(item)
    } else {
    Row({ space: Tokens.gap }) {
      if (item.kind === 'image') {
        Stack({ alignContent: Alignment.BottomEnd }) {
          Image(item.previewUri).width(42).height(42).borderRadius(Tokens.radiusBadge).objectFit(ImageFit.Cover)
            .accessibilityText(item.name).onClick(() => this.onPreview(item)).bindContextMenu(this.imageMenu(item), ResponseType.LongPress)
          if (item.sliceCount > 1) {
            Text(tr('chat_long_image_slices_badge').replace('{count}', String(item.sliceCount)))
              .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.onAction)
              .backgroundColor(Colors.action)
              .borderRadius(Tokens.radiusCapsule)
              .padding({ left: 4, right: 4, top: 1, bottom: 1 })
              .margin({ right: 2, bottom: 2 })
              .hitTestBehavior(HitTestMode.None)
          }
        }.width(42).height(42)
      }
      else SymbolGlyph(Symbols.document).fontSize(Tokens.symbolFont).fontColor([Colors.link])
      Column({ space: Tokens.fine }) {
        Text(item.name)
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%').onClick(() => this.onPreview(item))
        if (item.status === 'unknown' || item.status === 'uploading')
          Text(tr(item.status === 'uploading' ? 'chat_attachment_uploading' : 'chat_attachment_upload_unknown'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('remove')).fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab)).fontColor([Colors.secondary]) }.width(26).height(26).padding(0).backgroundColor(Colors.surface).responseRegion(ButtonStyles.touchRegion(26)).accessibilityText(tr('remove') + ' ' + item.name).bindTips(tr('remove') + ' ' + item.name).enabled(this.actionsEnabled).onClick(() => this.onRemove(item.id))
    }.width(183).constraintSize({ minHeight: Tokens.touch }).padding({left:6,right:8,top:3,bottom:3})
      .borderRadius(Tokens.radiusControl).backgroundColor(Colors.control).alignItems(VerticalAlign.Center).id('chat.attachment.' + item.id)
    }
  }
  build() {
    if (this.attachments.length > 0 || this.errorKey) Column({ space: Tokens.gap }) {
      if (this.errorKey && !this.attachments.some((item: ChatAttachment) => item.status === 'unknown' || item.status === 'uploading'))
        Text(tr(this.errorKey))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger).width('100%')
      if (this.attachments.length) Scroll() {
        Row({space:6}) {
          ForEach(this.attachments, (item: ChatAttachment) => this.item(item),
            (item: ChatAttachment) => item.id + ':' + item.status + ':' + item.name + ':' + item.previewUri + ':' + String(item.sliceCount))
        }
      }.width('100%').align(Alignment.Start).scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).id('chat.attachments')

    }.width('100%')
  }
}
