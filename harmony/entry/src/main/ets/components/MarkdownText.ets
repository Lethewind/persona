import {
  ColorMetrics,
  LengthMetrics,
  SelectionContainer,
  SelectionContainerAttribute,
  SelectionContainerController,
  SelectionContainerEditMenuOptions,
  SelectionContainerInstance,
  Theme
} from '@kit.ArkUI';
import { drawing } from '@kit.ArkGraphics2D';
import { image } from '@kit.ImageKit';
import { pasteboard } from '@kit.BasicServicesKit';
import { tr } from '../design/Strings';
import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { StreamTailCaret } from './StatusMotionMarks';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import {
  IncrementalMarkdownCache,
  KeyedMarkdownBlock,
  countCodeLines,
  fastTextHash,
  formatCodeLanguageBadge,
  formatCodeLineCount,
  inlineNodeContentKey,
  isMarkdownMessageReplacement,
  markdownBlockContentKey,
  markdownTableCellKey,
  markdownTableRowKey,
  trimCodeForCopy
} from '../core/StreamMarkdown';
import { ClientModel } from '../models/ClientModel';
import { ReplyTranslationEntry, ReplyTranslationSlot } from '../models/ReplyTranslationStore';
import { chatCodeRuns } from '../core/ChatCode';
import type { CodeInk, CodeRun } from '../core/ChatCode';
import { formatMathFallback, renderCacheKey } from '../core/MarkdownRenderCache';
import { rewriteMathMarkdown } from '../core/MathMarkdown';
import {
  createMarkdownRenderCancelHandle,
  markdownRenderQueue
} from '../platform/MarkdownRenderQueue';
import type { MarkdownRenderRequestHandle } from '../platform/MarkdownRenderQueue';
import { MarkdownDiagramView } from './MarkdownDiagramView';
import { TranscriptImage } from './TranscriptImage';
import { conversationImageKey, messageImageGalleryWindow } from '../core/MessageImageGallery';
import type { ConversationPhotoRequest, LoadedMessageImage, MessageImageGalleryEntry } from '../core/MessageImageGallery';
import { BoundedLruMap, CODE_BLOCK_CACHE_LIMIT } from '../core/RuntimeMemoryBudget';
import { MarkdownBlock, MarkdownInline, MarkdownProseRun, MarkdownTableRow, agentReplyBodySize, hasHanProse, markdownProseRuns, parseInlines, parseMarkdown, parseMarkdownEntityRoute, recapGlyphSize, markdownProseText, markdownCodeSelection, ConversationMarkdownCache, chatImagePath, markdownLinkProvider, markdownMediaRuns, MarkdownMediaRun, markdownImagePaths, chatFilePath, markdownInlineText, markdownVisibleText, markdownTableWidths, collectMessageShortFileLabels, shortenedFileLinkLabel, outwardLinkHostSuffix, outwardImageLabel, safeHttpUrl } from '../core/Markdown';
import type { MarkdownEntityRoute } from '../core/Markdown';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { nativeEnvironment, NativeEnvironment } from '../platform/NativeEnvironment';

interface CodeBlockMetrics {
  readonly trimmed: string;
  readonly lineCount: number;
}

interface TableFitPlan {
  readonly widths: number[];
  readonly overflows: boolean;
}

interface InlineMathSlot {
  readonly pixelMap: image.PixelMap;
  readonly widthVp: number;
  readonly heightVp: number;
}

const NOOP_SELECTION_ACTION: (text: string) => void = (_text: string): void => {};

function inlinePlainText(nodes: MarkdownInline[]): string {
  let out = '';
  for (let i = 0; i < nodes.length; i++) {
    const node = nodes[i];
    if (node.children && node.children.length > 0) out += inlinePlainText(node.children);
    else out += node.text;
  }
  return out;
}

function isCjkCodePoint(cp: number): boolean {
  return (cp >= 0x2e80 && cp <= 0x9fff) || (cp >= 0xf900 && cp <= 0xfaff) ||
    (cp >= 0xac00 && cp <= 0xd7af) || (cp >= 0x20000 && cp <= 0x323af) ||
    (cp >= 0xff01 && cp <= 0xff60);
}

function estimateTextWidthVp(text: string, fontSize: number, bold: boolean): number {
  if (!text) return 0;
  let width = 0;
  for (const ch of text) {
    const cp = ch.codePointAt(0) ?? 32;
    if (isCjkCodePoint(cp)) width += fontSize * 1.02;
    else if (cp === 32 || cp === 9) width += fontSize * 0.34;
    else if ('!.,:;\'"()[]{}|/\\-_`'.includes(ch)) width += fontSize * 0.42;
    else if ((cp >= 65 && cp <= 90) || (cp >= 48 && cp <= 57)) width += fontSize * 0.64;
    else width += fontSize * 0.54;
  }
  return width * (bold ? 1.05 : 1.0);
}

function longestUnbrokenTokenWidthVp(text: string, fontSize: number, bold: boolean): number {
  if (!text) return 0;
  let maxToken = 0;
  const parts = text.split(/\s+/);
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    let run = '';
    for (const ch of part) {
      const cp = ch.codePointAt(0) ?? 32;
      if (isCjkCodePoint(cp)) {
        if (run) {
          maxToken = Math.max(maxToken, estimateTextWidthVp(run, fontSize, bold));
          run = '';
        }
        maxToken = Math.max(maxToken, fontSize * 1.02 * (bold ? 1.05 : 1.0));
      } else {
        run += ch;
      }
    }
    if (run) maxToken = Math.max(maxToken, estimateTextWidthVp(run, fontSize, bold));
  }
  return maxToken;
}

function referenceMark(url: string): Resource | undefined {
  switch (markdownLinkProvider(url)) {
    case 'github': return $r('app.media.reference_github');
    case 'figma': return $r('app.media.reference_figma');
    case 'notion': return $r('app.media.reference_notion');
    case 'linear': return $r('app.media.reference_linear');
    case 'googledrive': return $r('app.media.reference_googledrive');
    default: return undefined;
  }
}

@ComponentV2
struct MarkdownTranslationSlot {
  @Require @Param slot: ReplyTranslationSlot;
  @Require @Param entry: ReplyTranslationEntry;
  @Param heading: boolean = false;
  @Param tableCell: boolean = false;
  @Param alignment: TextAlign = TextAlign.Start;
  @Param copyable: boolean = true;
  @Event onLink: (url: string) => void = (_url: string) => {};
  @Local private environment: NativeEnvironment = nativeEnvironment;

  private slotFontSizeVp(): number {
    return this.tableCell
      ? Tokens.typeSize('caption', this.environment.isCompactSlab)
      : Tokens.typeSize('secondary', this.environment.isCompactSlab);
  }

  private slotCodeSizeVp(): number {
    return this.tableCell
      ? Tokens.typeSize('label', this.environment.isCompactSlab)
      : Tokens.typeSize('caption', this.environment.isCompactSlab);
  }

  private inlineNodes(): MarkdownInline[] {
    return parseInlines(this.slot.text);
  }

  @Builder
  private slotLeaf(value: string, bold: boolean, italic: boolean, url: string, strike: boolean = false) {
    if (url) {
      Span(markdownProseText(value))
        .fontColor(Colors.reference)
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Medium)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: Colors.reference })
        .onClick(() => this.onLink(url))
    } else {
      Span(markdownProseText(value))
        .fontColor(Colors.secondary)
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: Colors.secondary })
    }
  }

  @Builder
  private slotInlineNode(node: MarkdownInline, bold: boolean = false, italic: boolean = false, url: string = '', strike: boolean = false) {
    if (node.kind === 'bold') {
      ForEach(node.children, (child: MarkdownInline) => this.slotInlineNode(child, true, italic, url, strike),
        (child: MarkdownInline, idx: number) => String(idx) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'italic') {
      ForEach(node.children, (child: MarkdownInline) => this.slotInlineNode(child, bold, true, url, strike),
        (child: MarkdownInline, idx: number) => String(idx) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'strikethrough') {
      ForEach(node.children, (child: MarkdownInline) => this.slotInlineNode(child, bold, italic, url, true),
        (child: MarkdownInline, idx: number) => String(idx) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'link') {
      ForEach(node.children, (child: MarkdownInline) => this.slotInlineNode(child, bold, italic, node.url, strike),
        (child: MarkdownInline, idx: number) => String(idx) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'math') {
      Span(formatMathFallback(node.text))
        .fontFamily('monospace')
        .fontSize(this.slotCodeSizeVp())
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: url ? Colors.reference : Colors.inlineCode })
        .fontColor(url ? Colors.reference : Colors.inlineCode)
    } else if (node.kind === 'code') {
      if (node.gapBefore) Span('\u2009').fontSize(this.slotFontSizeVp())
      Span(node.text)
        .fontFamily('monospace')
        .fontSize(this.slotCodeSizeVp())
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: url ? Colors.reference : Colors.inlineCode })
        .fontColor(url ? Colors.reference : Colors.inlineCode)
        .onClick(url ? () => this.onLink(url) : undefined)
      if (node.gapAfter) Span('\u2009').fontSize(this.slotFontSizeVp())
    } else if (node.kind === 'image' || node.kind === 'file') {
      this.slotLeaf(markdownInlineText(node.children) || tr(node.kind === 'image' ? 'image' : 'file'), bold, italic, url, strike)
    } else {
      this.slotLeaf(node.text, bold, italic, url, strike)
    }
  }

  build() {
    if (this.slot.ended && this.slot.kept) {
      // Kept unchanged (already target language / code / identifier).
    } else if (this.slot.text.length > 0) {
      Text() {
        ForEach(this.inlineNodes(), (node: MarkdownInline) => this.slotInlineNode(node, false, false, ''),
          (node: MarkdownInline, idx: number) => String(idx) + ':' + inlineNodeContentKey(node))
      }
        .fontSize(this.slotFontSizeVp())
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.environment.isCompactSlab))
        .fontColor(Colors.secondary)
        .textAlign(this.alignment)
        .wordBreak(WordBreak.BREAK_WORD)
        .copyOption(this.copyable ? CopyOptions.LocalDevice : CopyOptions.None)
        .width(this.tableCell ? '100%' : undefined)
        .padding({ top: this.tableCell ? 2 : (this.heading ? 2 : 3) })
        .id('markdown.translation.slot.' + this.slot.id)
    } else if (!this.slot.ended && this.entry.running) {
      Row()
        .width(this.tableCell ? '68%' : '56%')
        .height(10)
        .margin({ top: this.tableCell ? 3 : 4, bottom: 2 })
        .borderRadius(Tokens.radiusCapsule)
        .backgroundColor(Colors.pressOverlay)
        .accessibilityLevel('no')
        .id('markdown.translation.pending.' + this.slot.id)
    }
  }
}

@ComponentV2
struct MarkdownTable {
  @Require @Param table: MarkdownBlock;
  @BuilderParam cellText: (nodes: MarkdownInline[], header: boolean, alignment: TextAlign, slotId?: string) => void;
  @Param environment: NativeEnvironment = nativeEnvironment;
  @Local viewport: number = 0;

  @Computed get measured(): number[] {
    const scale = this.environment.fontScale;
    const measured = this.table.alignments.map(() => 0);
    const ui = this.getUIContext();
    for (const row of this.table.rows.slice(0, 48)) {
      row.cells.forEach((cell: MarkdownInline[], column: number) => {
        for (const line of markdownInlineText(cell).slice(0, 64).split('\n')) {
          const px = ui.getMeasureUtils().measureText({ textContent: line, fontSize: '15fp',
            fontWeight: row.header ? FontWeight.Medium : FontWeight.Normal });
          measured[column] = Math.max(measured[column], ui.px2vp(px));
        }
      });
    }
    return measured.map((n: number) => Math.min(n, 320 * scale));
  }
  @Computed get widths(): number[] {
    return markdownTableWidths(this.measured, Math.max(0, this.viewport - 2 * Tokens.hairline), this.environment.fontScale);
  }
  @Computed get total(): number { return this.widths.reduce((a: number, b: number) => a + b, 0); }
  private alignment(index: number): TextAlign {
    const a = this.table.alignments[index];
    return a === 'center' ? TextAlign.Center : a === 'end' ? TextAlign.End : TextAlign.Start;
  }
  build() {
    Scroll() {
      Column() {
        ForEach(this.table.rows, (row: MarkdownTableRow, rowIndex: number) => {
          if (rowIndex > 0) Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
          Flex({ direction: FlexDirection.Row, alignItems: ItemAlign.Stretch }) {
            ForEach(row.cells, (cell: MarkdownInline[], col: number) => {
              Column() { this.cellText(cell, row.header, this.alignment(col), row.cellSlotIds ? row.cellSlotIds[col] : '') }
                .width(this.widths[col]).flexShrink(0).alignItems(HorizontalAlign.Start)
                .padding({ left: col === 0 ? 0 : 9, right: col === this.widths.length - 1 ? 0 : 9,
                  top: Tokens.gap, bottom: Tokens.gap })
                .id('markdown.table.cell.' + rowIndex + '.' + col)
            }, (cell: MarkdownInline[], col: number) => String(col) + ':' + markdownTableCellKey(cell) + ':' + (row.cellSlotIds ? (row.cellSlotIds[col] || '') : ''))
          }.width(this.total)
        }, (row: MarkdownTableRow, index: number) => String(index) + ':' + markdownTableRowKey(row) + ':' + (row.cellSlotIds ? row.cellSlotIds.join(',') : ''))
      }.width(this.total).alignItems(HorizontalAlign.Start)
    }.width('100%').align(Alignment.TopStart).scrollable(ScrollDirection.Horizontal)
      .scrollBar(this.total > this.viewport + 1 ? BarState.Auto : BarState.Off).clip(true)
      .onAreaChange((_old: Area, area: Area) => {
        const width = Number(area.width);
        if (width > 0 && Math.abs(width - this.viewport) > 0.5) this.viewport = width;
      }).id('markdown.table')
  }
}

@ComponentV2
struct UserPassage {
  @Require @Param preview: string;
  @Require @Param limit: number;
  @Require @Param overflow: boolean;
  @Require @Param ink: ResourceColor;
  @Require @Param actionInk: ResourceColor;
  @Require @Param proseSize: number;
  @Require @Param identity: string;
  @BuilderParam full: () => void;
  @Event hold: (change: () => void) => void = change => change();
  @Event onReveal: () => void = () => {};
  @Event onBodyTap?: () => void;
  @Local open: boolean = false;
  @Monitor('identity') reset(): void { this.open = false; }

  build() {
    Column({ space: 3 }) {
      if (this.overflow && !this.open) {
        Text(this.preview).width('100%').fontSize(this.proseSize).minFontScale(Tokens.typeMinScaleFor(this.proseSize)).maxFontScale(Tokens.interfaceScaleFor(this.proseSize)).fontColor(this.ink)
          .lineHeight(String(Math.round(this.proseSize * Tokens.replyBodyLeading)) + 'fp').wordBreak(WordBreak.BREAK_WORD)
          .maxLines(this.limit).textOverflow({overflow:TextOverflow.Ellipsis}).copyOption(CopyOptions.LocalDevice).onClick(this.onBodyTap)
      } else { this.full() }
      if (this.overflow) {
        Button({type:ButtonType.Normal,buttonStyle:ButtonStyleMode.TEXTUAL}) {
          Row({space:4}) {
            Text(tr(this.open ? 'user_passage_less' : 'user_passage_more')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontWeight(FontWeight.Medium).fontColor(this.actionInk)
            SymbolGlyph($r('sys.symbol.chevron_down')).fontSize('12vp').fontColor([this.actionInk]).rotate({angle:this.open ? 180 : 0})
          }
        }.constraintSize({ minHeight: 34 }).padding(0).backgroundColor(Color.Transparent)
          .accessibilityText(tr(this.open ? 'user_passage_less' : 'user_passage_more'))
          .accessibilityStateDescription(tr(this.open ? 'work_expanded' : 'work_collapsed'))
          .onClick(() => this.hold(() => { this.open = !this.open; if (this.open) this.onReveal(); })).id('chat.passage.toggle.' + this.identity)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
}

@ComponentV2
export struct MarkdownText {
  @Require @Param text: string;
  @Param streaming: boolean = false;
  @Param fitContent: boolean = false;
  @Param nativeTextSelection: boolean = true;
  @Param fixedType: boolean = false;
  @Param agentPrompt: boolean = false;
  @Param chatReply: boolean = false;
  @Param compactHeadings: boolean = false;
  @Param agentReply: boolean = false;
  @Param agentFontScale: number = 1;
  @Param recapReading: boolean = false;
  @Param profileReading: boolean = false;
  @Param dockPlan: boolean = false;
  @Param paragraphLineSpacingEm: number = 0.26;
  @Param compact: boolean = false;
  @Param ownMessage: boolean = false;
  @Param narration: boolean = false;
  @Event onBodyTap?: () => void;
  @Param messageInk: ResourceColor | undefined = undefined;
  @Param messageQuoteInk: ResourceColor | undefined = undefined;
  @Param ownWidth: number = 0;
  @Param quoteInk: boolean = false;
  @Param messageId: string = '';
  @Param clipped: boolean = false;
  @Event readOriginal: () => Promise<string> = async (): Promise<string> => '';
  @Local original: string = '';
  @Local pending: boolean = false;
  @Local unavailable: boolean = false;
  @Param maxReadingScale: number = 3.0;
  @Param forceTheme: 'auto' | 'light' | 'dark' = 'auto';
  @Event onQuoteSelection: (text: string) => void = NOOP_SELECTION_ACTION;
  @Event onCreateTodoSelection: (text: string) => void = NOOP_SELECTION_ACTION;
  @Event onReadAloudSelection: (text: string) => void = NOOP_SELECTION_ACTION;
  private cache: IncrementalMarkdownCache = new IncrementalMarkdownCache();
  private selectionController: SelectionContainerController = new SelectionContainerController();
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private containerWidth: number = 0;
  @Local private copiedCodeKey: string = '';
  @Local private pressedCodeKey: string = '';
  @Local private wrappedCodeKeys: string[] = [];
  private copyResetTimer: number = -1;
  private disposed: boolean = false;
  private readSequence: number = 0;
  @Event hold: (change: () => void) => void = change => change();
  @Param transcript: boolean = false;
  @Param agentTranscript: boolean = false;
  @Param documents: ConversationMarkdownCache | undefined = undefined;
  @Param workspaceRoot: string = '';
  @Param mediaModel: ClientModel | undefined = undefined;
  @Param mediaTarget: string = '';
  @Param mediaWidth: number = 0;
  @Event onEditImage: (image: LoadedMessageImage) => void = () => {};
  @Param mediaActive: boolean = false;
  @Param translation: ReplyTranslationEntry | undefined = undefined;
  @Param extractTranslationSlots: boolean = false;
  @Event onPreview: (request: ConversationPhotoRequest) => void = () => {};
  @Event onOpenFile: (path: string) => void = (_path: string) => {};
  @Param linksEnabled: boolean = true;
  @Param outward: boolean = false;
  @Event onLink: (url: string) => void = (_url: string) => {};
  @Event onSelectionChange: (selected: boolean) => void = (_selected: boolean) => {};
  @Local blocks: BoundRow<MarkdownBlock>[] = [];
  private prevText: string = '';
  private prevExtractSlots: boolean = false;
  private attachedTranslation: ReplyTranslationEntry | undefined = undefined;
  private detachTranslation: (() => void) | undefined = undefined;
  private codeMetricsCache: BoundedLruMap<string, CodeBlockMetrics> = new BoundedLruMap<string, CodeBlockMetrics>(CODE_BLOCK_CACHE_LIMIT);
  private codeRunsCache: BoundedLruMap<string, CodeRun[]> = new BoundedLruMap<string, CodeRun[]>(CODE_BLOCK_CACHE_LIMIT);
  private shortFileLabels: Map<string, string> = new Map();
  @Local private shortFileRevision: number = 0;
  @Local private inlineMathRevision: number = 0;
  private inlineMathSlots: Map<string, InlineMathSlot> = new Map();
  private inlineMathPending: Map<string, MarkdownRenderRequestHandle> = new Map();
  @Local foreground: ResourceColor = $r('sys.color.font_primary');
  @Local secondary: ResourceColor = $r('sys.color.font_secondary');
  @Local emphasize: ResourceColor = $r('sys.color.font_emphasize');
  @Local codeFill: ResourceColor = $r('sys.color.comp_background_tertiary');
  onWillApplyTheme(theme: Theme): void {
    this.foreground = theme.colors.fontPrimary; this.secondary = theme.colors.fontSecondary;
    this.emphasize = theme.colors.fontEmphasize; this.codeFill = theme.colors.compBackgroundTertiary;
  }

  private releaseTranslationAttachment(): void {
    if (this.detachTranslation) {
      this.detachTranslation();
      this.detachTranslation = undefined;
    }
    this.attachedTranslation = undefined;
  }

  private syncTranslationAttachment(): void {
    if (this.attachedTranslation === this.translation) return;
    this.releaseTranslationAttachment();
    this.attachedTranslation = this.translation;
    if (this.translation && !this.disposed) {
      this.detachTranslation = this.translation.attach();
    }
  }

  aboutToAppear(): void { this.disposed = false;
    this.prevText = this.text; this.prevExtractSlots = this.extractTranslationSlots; this.parseBlocks(); this.syncTranslationAttachment(); }
  aboutToReuse(): void {
    this.disposed = false;
    this.blocks = [];
    this.prevText = this.text;
    this.prevExtractSlots = this.extractTranslationSlots;
    this.parseBlocks();
    this.syncTranslationAttachment();
  }
  aboutToRecycle(): void {
    this.releaseTranslationAttachment();
    this.clearSelectionSafely();
    this.releaseInlineMath();
    this.prevText = '';
    this.prevExtractSlots = false;
    this.wrappedCodeKeys = [];
    this.copiedCodeKey = '';
    this.pressedCodeKey = '';
    this.codeMetricsCache.clear();
    this.codeRunsCache.clear();
    this.shortFileLabels.clear();
  }
  aboutToDisappear(): void {
    this.disposed = true; this.readSequence++; this.pending = false;
    this.releaseTranslationAttachment();
    this.clearSelectionSafely();
    this.releaseInlineMath();
    this.prevText = '';
    this.prevExtractSlots = false;
    this.wrappedCodeKeys = [];
    this.copiedCodeKey = '';
    this.pressedCodeKey = '';
    this.codeMetricsCache.clear();
    this.codeRunsCache.clear();
    this.shortFileLabels.clear();
    if (this.copyResetTimer !== -1) {
      clearTimeout(this.copyResetTimer);
      this.copyResetTimer = -1;
    }
  }
  @Monitor('translation') translationChanged(): void {
    this.syncTranslationAttachment();
  }
  @Monitor('environment.fontScale') fontScaleChanged(): void {
    if (!this.ownMessage && !this.compact && this.blocks.length > 0) {
      this.prefetchInlineMath(this.blocks.map((b: BoundRow<MarkdownBlock>) => b.value));
    }
  }
  @Monitor('streaming', 'workspaceRoot') fileLinkScopeChanged(): void {
    if (this.blocks.length > 0) {
      this.refreshShortFileLabels(this.blocks.map((b: BoundRow<MarkdownBlock>) => b.value));
    }
  }
  @Monitor('text', 'messageId', 'extractTranslationSlots') textChanged(): void {
    const nextText = this.text;
    const nextExtract = this.extractTranslationSlots;
    const modeChanged = this.prevExtractSlots !== nextExtract || this.prevText.includes('\uE010') !== nextText.includes('\uE010');
    const replaced = modeChanged || isMarkdownMessageReplacement(this.prevText, nextText);
    this.prevText = nextText;
    this.prevExtractSlots = nextExtract;
    // A replaced text (a recycled bubble now showing another message) must not keep the old block wrappers:
    // their ForEach items were built from the old values and would go on showing the earlier message.
    if (replaced) { this.clearSelectionSafely(); this.cache.reset(); this.blocks = []; }
    this.readSequence++; this.original = ''; this.pending = false; this.unavailable = false;
    this.parseBlocks();
  }
  private codeMetrics(text: string): CodeBlockMetrics {
    const cached = this.codeMetricsCache.get(text);
    if (cached) return cached;
    const trimmed = trimCodeForCopy(text);
    const metrics: CodeBlockMetrics = { trimmed: trimmed, lineCount: countCodeLines(trimmed) };
    this.codeMetricsCache.set(text, metrics);
    return metrics;
  }
  @Computed get scaleAgentProse(): boolean { return Math.abs(this.agentFontScale - 1) > 0.001; }
  @Computed get recapProse(): boolean { return this.recapReading && this.chatReply && !this.dockPlan; }
  @Computed get agentBodyVp(): number { return agentReplyBodySize(this.agentFontScale); }
  @Computed get agentHanVp(): number { return agentReplyBodySize(this.agentFontScale, true); }
  // The recording profile uses MarkdownUI's display face at larger reading sizes. Its standard face already matches.
  @Computed get profileDisplayProse():boolean { return this.profileReading && this.agentBodyVp >= 20; }
  @Computed get promptBodyVp(): number { return Math.min(53, Math.max(14, Tokens.body * this.agentFontScale)); }

  private inlineSpacing(size: number, lineSpacingEm: number, readingBody:boolean = false): number {
    if (this.recapProse || readingBody && this.profileDisplayProse) return 0;
    if (this.recapReading) return this.readingPoints(size) * (this.dockPlan ? 0.37 : lineSpacingEm);
    return 0;
  }

  private inlineLineHeight(size: number, readingBody: boolean, spacingEm: number, nodes: MarkdownInline[], promptBody: boolean = false): string | undefined {
    // Theme.Level.body uses a 1.45-em advance. On ArkUI a fixed advance keeps its first and last lines at their intrinsic height.
    if (promptBody) return String(this.promptBodyVp * 1.45) + 'vp';
    // The native recap advances 23.5 pt at standard type and 66.5 pt at the largest reading size.
    if (readingBody && this.recapProse) return String(this.readingPoints(size) * (1.125 + spacingEm)) + 'vp';
    if (readingBody && this.agentBodyVp >= 17 && this.agentBodyVp <= 20) {
      // The system text face precedes the CJK Display crossover. Its two- and four-line replies
      // measure 44.7/93.3pt at standard type and 50.7/106pt at the next native category.
      const points = this.agentBodyVp;
      const advance = points <= 19 ? 73/3 + (points-17) * 11/6 : 28 + points-19;
      return String(advance) + 'vp';
    }
    if (readingBody && this.scaleAgentProse) {
      // SwiftUI adds ReplyMetrics.lineSpacing to the system body line advance.
      // The display CJK face advances 69.3pt per line of 48pt mixed prose in the native chat.
      const points = this.agentBodyVp;
      if (points >= 20 && hasHanProse(nodes)) {
        // The measured iPhone display sizes advance by 29, 38 and 45pt at 20, 26 and 31pt.
        // its largest display face advances by 69⅓pt. Retain the requested leading between those native sizes.
        const advance = points <= 26 ? 29 + (points-20)*1.5 :
          points <= 31 ? 38 + (points-26)*1.4 : 45 + (points-31)*(73/3)/17;
        return String(advance + points*(spacingEm-0.26)) + 'vp';
      }
      return String(points * (1.19 + spacingEm)) + 'vp';
    }
    return this.chatReply && !this.recapReading ? String(Math.ceil(size * 1.45)) + 'fp' : undefined;
  }

  private readingPoints(size: number): number {
    const rawScale = nativeEnvironment.fontScale;
    const scale = this.dockPlan ? Math.min(1.65, rawScale) : rawScale;
    // MarkdownUI uses a metric relative to body: 17 points at standard type and 48 at AX5.
    const readingScale = scale <= 1 ? scale : 1 + (scale - 1) * (48 / 17 - 1) / (3.2 - 1);
    return size * readingScale;
  }
  private readingFont(size: number): number | string {
    return this.recapReading ? String(this.readingPoints(size)) + 'vp' : size;
  }
  private proseFont(han: boolean): string | undefined {
    if (this.recapProse) return String(recapGlyphSize(this.readingPoints(Tokens.body), han)) + 'vp';
    if (this.profileDisplayProse && !han) return String(this.agentBodyVp) + 'vp';
    return han ? String(this.agentHanVp) + 'vp' : undefined;
  }
  private recapTopInset(): number {
    // The smaller display face loses 5 vp of intrinsic first-line ascent at the largest reading size.
    return Math.max(0, this.readingPoints(Tokens.body) - Tokens.body) * 5 / (48 - Tokens.body);
  }
  private refreshShortFileLabels(parsed: readonly MarkdownBlock[]): void {
    this.shortFileLabels = collectMessageShortFileLabels(parsed, this.workspaceRoot, this.streaming);
    this.shortFileRevision++;
  }

  private displayFileLabel(node: MarkdownInline): string {
    // Keep reference to reactive revision so streaming -> complete recomputes inline Spans cleanly.
    const _rev = this.shortFileRevision;
    void _rev;
    return shortenedFileLinkLabel(node, this.shortFileLabels, this.workspaceRoot, this.streaming);
  }

  private parseBlocks(): void {
    const rawSource = this.original || this.text;
    const extractSlots = this.extractTranslationSlots;
    const source = !this.ownMessage && !this.compact && !extractSlots ? rewriteMathMarkdown(rawSource) : rawSource;
    const entries = this.streaming && !extractSlots ? this.cache.update(source, true) : undefined;
    const parsed = entries ? entries.map((entry: KeyedMarkdownBlock) => entry.block) :
      this.documents ? this.documents.parse(source, extractSlots) : parseMarkdown(source, extractSlots);
    this.refreshShortFileLabels(parsed);
    const keys = new Map<MarkdownBlock, string>();
    parsed.forEach((block: MarkdownBlock, index: number) => {
      const value = block.kind === 'table' ? block.kind : block.source;
      keys.set(block, entries ? entries[index].key : String(index) + ':' + value + (extractSlots ? ':slotted' : ''));
    });
    this.blocks = reconcileBoundRows(this.blocks, parsed, (b: MarkdownBlock) => keys.get(b)!, this, this, 'text', 'text');
    if (!this.ownMessage && !this.compact) {
      this.prefetchInlineMath(parsed);
    }
  }

  private releaseInlineMath(): void {
    this.inlineMathPending.forEach((handle: MarkdownRenderRequestHandle): void => {
      handle.cancel();
    });
    this.inlineMathPending.clear();
    this.inlineMathSlots.forEach((slot: InlineMathSlot): void => {
      try { void slot.pixelMap.release(); } catch (_) {}
    });
    this.inlineMathSlots.clear();
  }

  private collectInlineMathTex(nodes: MarkdownInline[], out: string[]): void {
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      if (node.kind === 'math' && node.text.trim()) {
        if (!out.includes(node.text)) out.push(node.text);
      } else if (node.children && node.children.length > 0) {
        this.collectInlineMathTex(node.children, out);
      }
    }
  }

  private collectBlockMathTex(blocks: MarkdownBlock[], out: string[]): void {
    for (let i = 0; i < blocks.length; i++) {
      const block = blocks[i];
      if (block.inlines.length > 0) this.collectInlineMathTex(block.inlines, out);
      if (block.children.length > 0) this.collectBlockMathTex(block.children, out);
      if (block.items.length > 0) this.collectBlockMathTex(block.items, out);
      for (const row of block.rows) {
        for (const cell of row.cells) {
          this.collectInlineMathTex(cell, out);
        }
      }
    }
  }

  private inlineMathPoints(): number {
    const scale = this.fixedType ? 1 : Math.min(Tokens.typeMaxScale('bodyReading'), Math.max(0.85, this.environment.fontScale));
    return Math.max(12, Math.round(this.proseSize * scale));
  }

  private inlineMathTargetVp(size: number): number {
    if (this.fixedType) return size;
    const scale = Math.min(Tokens.interfaceScaleFor(size), Math.max(Tokens.typeMinScaleFor(size), this.environment.fontScale));
    return size * scale;
  }

  private prefetchInlineMath(blocks: MarkdownBlock[]): void {
    if (this.disposed || this.ownMessage || this.compact) return;
    const formulas: string[] = [];
    this.collectBlockMathTex(blocks, formulas);
    if (formulas.length === 0) return;
    const dark = this.isDarkTheme();
    const pts = this.inlineMathPoints();
    const hostCtx = this.getUIContext().getHostContext();
    for (let i = 0; i < formulas.length; i++) {
      const tex = formulas[i];
      const key = renderCacheKey('inlineMath', tex, dark, pts);
      if (this.inlineMathSlots.has(key) || this.inlineMathPending.has(key)) continue;
      const handle = createMarkdownRenderCancelHandle();
      this.inlineMathPending.set(key, handle);
      void markdownRenderQueue.render('inlineMath', tex, dark, pts, hostCtx, handle)
        .then((entry): Promise<void> => markdownRenderQueue.decodePixelMap(entry).then((pm): void => {
          this.inlineMathPending.delete(key);
          if (this.disposed || handle.cancelled || !pm) {
            try { void pm?.release(); } catch (_) {}
            return;
          }
          const prev = this.inlineMathSlots.get(key);
          if (prev) {
            try { void prev.pixelMap.release(); } catch (_) {}
          }
          if (this.inlineMathSlots.size >= 48) {
            const oldestKey = this.inlineMathSlots.keys().next().value as string | undefined;
            if (oldestKey) {
              const old = this.inlineMathSlots.get(oldestKey);
              this.inlineMathSlots.delete(oldestKey);
              try { void old?.pixelMap.release(); } catch (_) {}
            }
          }
          this.inlineMathSlots.set(key, { pixelMap: pm, widthVp: entry.widthVp, heightVp: entry.heightVp });
          this.inlineMathRevision++;
        }))
        .catch((): void => {
          this.inlineMathPending.delete(key);
        });
    }
  }

  private inlineMathSlot(tex: string, sizeVp: number): InlineMathSlot | undefined {
    void this.inlineMathRevision;
    if (this.ownMessage || this.compact) return undefined;
    const pts = this.inlineMathPoints();
    const key = renderCacheKey('inlineMath', tex, this.isDarkTheme(), pts);
    const slot = this.inlineMathSlots.get(key);
    if (!slot) return undefined;
    const ratio = sizeVp / pts;
    return {
      pixelMap: slot.pixelMap,
      widthVp: Math.max(8, Math.round(slot.widthVp * ratio)),
      heightVp: Math.max(10, Math.round(slot.heightVp * ratio))
    };
  }

  private mathTintFilter(): DrawingColorFilter {
    const color = ColorMetrics.resourceColor(this.effectiveInk());
    return drawing.ColorFilter.createBlendModeColorFilter(
      { alpha: 255, red: color.red, green: color.green, blue: color.blue },
      drawing.BlendMode.SRC_IN
    );
  }
  private async loadOriginal(): Promise<void> {
    if (!this.clipped || this.original || this.pending) return;
    const sequence = ++this.readSequence;
    this.pending = true; this.unavailable = false;
    try {
      const text = await this.readOriginal();
      if (sequence === this.readSequence && text) this.hold(() => { this.original = text; this.parseBlocks(); });
    } catch (_) {
      if (sequence === this.readSequence) this.unavailable = true;
    } finally {
      if (sequence === this.readSequence) this.pending = false;
    }
  }

  @Computed get replyProse(): boolean { return this.transcript && !this.compact && !this.ownMessage && !this.quoteInk && !this.narration; }
  @Computed get proseSize(): number {
    if (this.compact) return Tokens.toolLabel;
    if (this.ownMessage || this.quoteInk) return Tokens.userBody;
    return this.narration ? Tokens.progressBody : Tokens.body;
  }
  @Computed get primaryInk(): ResourceColor { return this.messageInk ?? (this.narration ? Colors.progress : this.foreground); }
  @Computed get quotedInk(): ResourceColor { return this.messageQuoteInk ?? this.secondary; }
  private measuredHeight(text: string, size: number, lines: number): number {
    return Number(this.getUIContext().getMeasureUtils().measureTextSize({ textContent:text, fontSize:size + 'fp',
      constraintWidth:this.ownWidth + 'vp', lineHeight:Math.round(size * Tokens.replyBodyLeading) + 'fp',
      wordBreak:WordBreak.BREAK_WORD, maxLines:lines }).height);
  }
  private overflows(text: string, size: number, limit: number): boolean {
    if (!text || this.ownWidth <= 0 || nativeEnvironment.fontScale <= 0) return false;
    return this.measuredHeight(text,size,limit + 1) > this.measuredHeight(text,size,limit) + 0.5;
  }
  @Computed get userPreview(): string {
    if (!this.ownMessage || this.blocks.some(row => row.value.kind === 'quote')) return '';
    return markdownVisibleText(this.blocks.map(row => row.value));
  }
  @Computed get longUserMessage(): boolean { return !!this.userPreview && (this.clipped || this.overflows(this.userPreview, Tokens.userBody, 6)); }

  private codeTokenInk(kind: CodeInk): ResourceColor {
    if (this.forceTheme === 'light') {
      if (kind === 'keyword') return Colors.exportCardLightCodeKeyword;
      if (kind === 'string') return Colors.exportCardLightCodeString;
      if (kind === 'literal') return Colors.exportCardLightCodeLiteral;
      if (kind === 'comment') return Colors.exportCardLightSecondary;
      if (kind === 'added') return Colors.exportCardLightPositive;
      if (kind === 'removed') return Colors.exportCardLightDanger;
      return Colors.exportCardLightInk;
    }
    if (this.forceTheme === 'dark') {
      if (kind === 'keyword') return Colors.exportCardDarkCodeKeyword;
      if (kind === 'string') return Colors.exportCardDarkCodeString;
      if (kind === 'literal') return Colors.exportCardDarkCodeLiteral;
      if (kind === 'comment') return Colors.exportCardDarkSecondary;
      if (kind === 'added') return Colors.exportCardDarkPositive;
      if (kind === 'removed') return Colors.exportCardDarkDanger;
      return Colors.exportCardDarkInk;
    }
    if (kind === 'keyword') return Colors.codeKeyword;
    if (kind === 'string') return Colors.codeString;
    if (kind === 'literal') return Colors.codeLiteral;
    if (kind === 'comment') return this.effectiveSecondary();
    if (kind === 'added') return this.effectivePositive();
    if (kind === 'removed') return Colors.danger;
    return this.effectiveInk();
  }

  private codeBlockRuns(trimmed: string, language: string): CodeRun[] {
    const cacheKey = language + '\u0000' + trimmed;
    const hit = this.codeRunsCache.get(cacheKey);
    if (hit) return hit;
    const runs = chatCodeRuns(trimmed, language);
    this.codeRunsCache.set(cacheKey, runs);
    return runs;
  }

  private isDarkTheme(): boolean {
    return this.forceTheme === 'auto' ? this.environment.dark : this.forceTheme === 'dark';
  }
  private effectiveInk(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightInk;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkInk;
    return this.foreground;
  }
  private effectiveSecondary(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightSecondary;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkSecondary;
    return this.secondary;
  }
  private effectiveCodeCanvas(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBg;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBg;
    return Colors.codeCanvas;
  }
  private effectiveCodeCanvasFadeStart(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBgTransparent;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBgTransparent;
    return Colors.codeCanvasTransparent;
  }
  private effectiveCodeHunk(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightSurface;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkSurface;
    return Colors.codeHunk;
  }
  private effectiveTableSurface(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightSurface;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkSurface;
    return Colors.surface;
  }
  private effectiveTableSurfaceFadeStart(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightSurfaceTransparent;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkSurfaceTransparent;
    return Colors.surfaceTransparent;
  }
  private effectiveLink(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBubble;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBubble;
    return Colors.link;
  }
  private effectivePressOverlay(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightPress;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkPress;
    return Colors.pressOverlay;
  }
  private effectiveSelection(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightSelection;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkSelection;
    return Colors.selection;
  }
  private effectivePositive(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightPositive;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkPositive;
    return Colors.positive;
  }
  private effectiveUnreadWash(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightPositiveWash;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkPositiveWash;
    return Colors.unreadWash;
  }
  private effectiveCardBorder(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBorder;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBorder;
    return PhoneStyle.cardBorder(this.isDarkTheme());
  }
  private effectiveTableHeader(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBg;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBg;
    return Colors.subtle;
  }
  private effectiveTableStripe(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBg;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBg;
    return this.environment.dark ? Colors.pressOverlay : Colors.codeSurface;
  }
  private effectiveBorder(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBorder;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBorder;
    return Colors.styleEdge || (this.environment.dark ? Colors.hairlineGlass : Colors.divider);
  }
  private effectiveDivider(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightBorder;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkBorder;
    return this.environment.dark ? Colors.hairlineGlass : Colors.divider;
  }
  private effectiveInlineCodeInk(): ResourceColor {
    if (this.forceTheme === 'light') return Colors.exportCardLightInk;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkInk;
    return this.recapProse ? Colors.inlineCodeInk : this.chatReply ? Colors.inlineCodeInk : this.secondary;
  }
  private effectiveInlineCodeBg(): ResourceColor {
    if (this.recapProse) return Color.Transparent;
    if (this.forceTheme === 'light') return Colors.exportCardLightPress;
    if (this.forceTheme === 'dark') return Colors.exportCardDarkPress;
    return this.chatReply ? Colors.pressOverlay : this.codeFill;
  }

  private headingSize(level: number): number {
    const compact = this.environment.isCompactSlab;
    if (this.fixedType && !this.agentReply && !this.agentPrompt) {
      if (level <= 1) return 19;
      if (level === 2) return 17;
      if (level === 3) return 16;
      return 15;
    }
    if (this.transcript) {
      if (level <= 1) return Tokens.replyHeading1;
      if (level === 2) return Tokens.replyHeading2;
      if (level === 3) return Tokens.title;
      return level === 4 ? Tokens.replyHeading4 : Tokens.body;
    }
    if (this.chatReply || this.compactHeadings) {
      if (level <= 1) return compact ? 20 : 22;
      if (level === 2) return compact ? 17.5 : 19;
      if (level === 3) return compact ? 16 : 17;
      return compact ? 15 : 15.5;
    }
    if (level <= 1) return Tokens.typeSize('largeTitle', compact);
    if (level === 2) return Tokens.typeSize('display', compact);
    if (level === 3) return Tokens.typeSize('pageTitle', compact);
    if (level === 4) return Tokens.typeSize('cardTitle', compact);
    if (level === 5) return Tokens.typeSize('bodyUi', compact);
    return Tokens.typeSize('secondary', compact);
  }

  private scaledLineHeightVp(base: number, ratio: number, minScale: number, maxScale: number): string {
    const raw = this.environment.fontScale;
    const scale = Number.isFinite(raw) && raw > 0 ? raw : 1;
    const clamped = Math.max(minScale, Math.min(maxScale, scale));
    return String(Math.round(base * clamped * ratio * 10) / 10) + 'vp';
  }

  private inlineCodeFontSize(): number | string {
    if (this.fixedType && !this.agentReply && !this.agentPrompt) return '13.5vp';
    const base = this.environment.isCompactSlab ? 14 : 14.5;
    if (this.recapReading) return this.readingFont(base);
    const raw = this.environment.fontScale;
    const scale = Number.isFinite(raw) && raw > 0 ? raw : 1;
    const maxScale = Math.min(Tokens.typeMaxScale('inlineCode'), this.textRoleMaxScale(0, false));
    const clamped = Math.max(Tokens.typeMinScale('inlineCode'), Math.min(maxScale, scale));
    return String(Math.round(base * clamped * 10) / 10) + 'vp';
  }

  private textRoleFontSize(size: number, readingBody: boolean, promptBody: boolean, headingLevel: number, isTableCell: boolean): number | string {
    if (promptBody) return String(this.promptBodyVp) + 'vp';
    if (readingBody && (this.scaleAgentProse || (this.fixedType && this.agentReply))) return String(this.agentBodyVp) + 'vp';
    if (this.recapReading) return this.readingFont(size);
    if (this.fixedType) {
      if (headingLevel > 0) return String(this.headingSize(headingLevel)) + 'vp';
      if (isTableCell) return '13.5vp';
      return Tokens.cappedFontVp('secondary', 1, false);
    }
    if (headingLevel > 0) return this.headingSize(headingLevel);
    if (isTableCell) return this.environment.isCompactSlab ? 14 : 14.5;
    return Tokens.typeSize('bodyReading', this.environment.isCompactSlab);
  }

  private textRoleMinScale(headingLevel: number, isTableCell: boolean): number {
    if (this.recapReading || this.fixedType) return 1;
    if (headingLevel > 0) {
      if (this.chatReply || this.compactHeadings) {
        if (headingLevel <= 1) return Tokens.typeMinScale('pageTitle');
        if (headingLevel === 2) return 0.88;
        if (headingLevel === 3) return Tokens.typeMinScale('cardTitle');
        return 0.90;
      }
      return Tokens.typeMinScaleFor(this.headingSize(headingLevel));
    }
    if (isTableCell) return Tokens.typeMinScale('secondary');
    return Tokens.typeMinScale('bodyReading');
  }

  private textRoleMaxScale(headingLevel: number, isTableCell: boolean): number {
    if (this.recapReading || this.fixedType) return 1;
    const readingCap = (typeof this.maxReadingScale === 'number' && Number.isFinite(this.maxReadingScale) && this.maxReadingScale > 0)
      ? Math.min(Tokens.typeMaxScale('bodyReading'), this.maxReadingScale)
      : Tokens.typeMaxScale('bodyReading');
    if (headingLevel > 0) {
      if (this.chatReply || this.compactHeadings) {
        if (headingLevel <= 1) return Math.min(readingCap, 2.65);
        if (headingLevel === 2) return Math.min(readingCap, 2.75);
        if (headingLevel === 3) return Math.min(readingCap, 3.00);
        return Math.min(readingCap, 2.60);
      }
      if (headingLevel <= 1) return Math.min(readingCap, 2.65);
      if (headingLevel === 2) return Math.min(readingCap, 2.75);
      if (headingLevel === 3) return Math.min(readingCap, 2.85);
      return Math.min(readingCap, 2.60);
    }
    if (isTableCell) return Math.min(readingCap, 1.85);
    return readingCap;
  }

  private textRoleLineHeight(size: number, readingBody: boolean, spacingEm: number, nodes: MarkdownInline[], promptBody: boolean,
    headingLevel: number, isTableCell: boolean): string | undefined {
    if (promptBody || this.recapReading || (readingBody && (this.scaleAgentProse || (this.fixedType && (this.agentReply || this.agentPrompt))))) {
      if (readingBody && this.fixedType && !this.scaleAgentProse && !promptBody && !this.recapReading) {
        return String(Math.round(this.agentBodyVp * 1.45 * 10) / 10) + 'vp';
      }
      return this.inlineLineHeight(size, readingBody, spacingEm, nodes, promptBody);
    }
    const compact = this.environment.isCompactSlab;
    if (this.fixedType) {
      if (headingLevel > 0) return String(Math.round(this.headingSize(headingLevel) * 1.28 * 10) / 10) + 'vp';
      if (isTableCell) return '19vp';
      return Tokens.typeLineHeightVp('secondary', 1, false);
    }
    if (headingLevel > 0) {
      const hSize = this.headingSize(headingLevel);
      const minS = (this.chatReply || this.compactHeadings)
        ? (headingLevel <= 1 ? Tokens.typeMinScale('pageTitle') : headingLevel === 2 ? 0.88 : headingLevel === 3 ? Tokens.typeMinScale('cardTitle') : 0.90)
        : Tokens.typeMinScaleFor(hSize);
      const maxS = this.textRoleMaxScale(headingLevel, false);
      const ratio = (this.chatReply || this.compactHeadings)
        ? (headingLevel <= 1 ? 1.26 : headingLevel === 2 ? 1.28 : headingLevel === 3 ? 1.32 : 1.35)
        : 1.24;
      return this.scaledLineHeightVp(hSize, ratio, minS, maxS);
    }
    if (isTableCell) {
      return this.scaledLineHeightVp(compact ? 14 : 14.5, 1.38, Tokens.typeMinScale('secondary'), this.textRoleMaxScale(0, true));
    }
    return this.chatReply
      ? this.scaledLineHeightVp(Tokens.typeSize('bodyReading', compact), Tokens.typeLineHeightRatio('bodyReading'), Tokens.typeMinScale('bodyReading'), this.textRoleMaxScale(0, false))
      : undefined;
  }

  /** Inline code keeps the ink of words drawn in an ink of their own (a quote, quiet agent words, a bubble), else a step quieter than the body. */
  private codeInk(bold: boolean): ResourceColor {
    if (this.quoteInk) return this.quotedInk;
    if (this.messageInk !== undefined) return this.messageInk;
    return this.narration && !bold ? Colors.progress : Colors.inlineCode;
  }
  private isCodeWrapped(key: string): boolean {
    return this.wrappedCodeKeys.includes(key);
  }

  private toggleCodeWrap(key: string): void {
    Haptics.selection();
    Motion.run(this.getUIContext(), Motion.state(this.environment.reduceMotion), () => {
      this.wrappedCodeKeys = this.isCodeWrapped(key)
        ? this.wrappedCodeKeys.filter((entry: string) => entry !== key)
        : this.wrappedCodeKeys.concat([key]);
    });
  }

  private copyCode(text: string, key: string): void {
    try {
      const board = pasteboard.getSystemPasteboard();
      const data = pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, trimCodeForCopy(text));
      void board.setData(data).then(() => {
        if (this.disposed) return;
        Haptics.selection();
        this.copiedCodeKey = key;
        if (this.copyResetTimer !== -1) clearTimeout(this.copyResetTimer);
        this.copyResetTimer = setTimeout(() => {
          if (!this.disposed && this.copiedCodeKey === key) this.copiedCodeKey = '';
          this.copyResetTimer = -1;
        }, 1600);
        toastCenter.show(tr('copied'));
      }, () => {
        if (this.disposed) return;
        Haptics.error();
        toastCenter.error(tr('failed'));
      });
    } catch (_) {
      if (this.disposed) return;
      Haptics.error();
      toastCenter.error(tr('failed'));
    }
  }

  private tableColumnCount(table: MarkdownBlock): number {
    return Math.max(1, table.rows.reduce((max: number, row: MarkdownTableRow) => Math.max(max, row.cells.length), 0));
  }

  private tableEffectiveCellFontVp(): number {
    const base = this.fixedType ? 13.5 : (this.environment.isCompactSlab ? 14 : 14.5);
    if (this.fixedType) return base;
    const raw = this.environment.fontScale;
    const scale = Number.isFinite(raw) && raw > 0 ? raw : 1;
    return base * Math.max(Tokens.typeMinScale('secondary'), Math.min(this.textRoleMaxScale(0, true), scale));
  }

  private tableFit(table: MarkdownBlock): TableFitPlan {
    const cols = this.tableColumnCount(table);
    const fontVp = this.tableEffectiveCellFontVp();
    const minWidths: number[] = [];
    const idealWidths: number[] = [];
    for (let c = 0; c < cols; c++) {
      let minW = 56;
      let idealW = 68;
      for (let r = 0; r < table.rows.length; r++) {
        const row = table.rows[r];
        if (c >= row.cells.length) continue;
        const txt = inlinePlainText(row.cells[c]);
        const nat = estimateTextWidthVp(txt, fontVp, row.header) + Tokens.spaceM * 2;
        const tok = longestUnbrokenTokenWidthVp(txt, fontVp, row.header) + Tokens.spaceM * 2;
        idealW = Math.max(idealW, Math.min(260, Math.ceil(nat)));
        minW = Math.max(minW, Math.min(132, Math.ceil(tok)));
      }
      minWidths.push(minW);
      idealWidths.push(Math.max(minW, idealW));
    }

    if (this.fitContent) {
      return {
        widths: idealWidths.map((w: number) => Math.min(Tokens.markdownTableCell, Math.max(64, w))),
        overflows: cols >= 4
      };
    }

    const avail = this.containerWidth > 0 ? Math.max(120, Math.floor(this.containerWidth - 2)) : (cols <= 2 ? 320 : 340);
    let totalMin = 0;
    let totalIdeal = 0;
    for (let c = 0; c < cols; c++) {
      totalMin += minWidths[c];
      totalIdeal += idealWidths[c];
    }

    if (totalMin > avail) {
      return {
        widths: idealWidths.map((w: number, c: number) => Math.max(minWidths[c], Math.min(w, 210))),
        overflows: true
      };
    }

    const floatWidths: number[] = [];
    if (totalIdeal <= avail) {
      const extra = avail - totalIdeal;
      const denom = Math.max(1, totalIdeal);
      for (let c = 0; c < cols; c++) {
        floatWidths.push(idealWidths[c] + extra * (idealWidths[c] / denom));
      }
    } else {
      for (let c = 0; c < cols; c++) floatWidths.push(minWidths[c]);
      let remaining = avail - totalMin;
      for (let iter = 0; iter < cols && remaining > 0.1; iter++) {
        let deficitSum = 0;
        for (let c = 0; c < cols; c++) {
          if (floatWidths[c] < idealWidths[c]) deficitSum += idealWidths[c] - floatWidths[c];
        }
        if (deficitSum <= 0.1) break;
        const ratio = Math.min(1, remaining / deficitSum);
        let used = 0;
        for (let c = 0; c < cols; c++) {
          if (floatWidths[c] < idealWidths[c]) {
            const delta = (idealWidths[c] - floatWidths[c]) * ratio;
            floatWidths[c] += delta;
            used += delta;
          }
        }
        remaining -= used;
      }
    }

    const widths: number[] = [];
    let sum = 0;
    let widestIdx = 0;
    for (let c = 0; c < cols; c++) {
      const rounded = Math.max(minWidths[c], Math.floor(floatWidths[c]));
      widths.push(rounded);
      sum += rounded;
      if (floatWidths[c] > floatWidths[widestIdx]) widestIdx = c;
    }
    if (sum < avail && cols > 0) {
      widths[widestIdx] += avail - sum;
    }
    return { widths, overflows: false };
  }

  private tableCellWidth(table: MarkdownBlock, column: number = 0): number {
    if (this.fitContent) return Tokens.markdownTableCell;
    const fit = this.tableFit(table);
    return fit.widths[column] ?? Tokens.markdownTableCell;
  }

  private tableOverflows(table: MarkdownBlock): boolean {
    if (this.fitContent) return this.tableColumnCount(table) >= 4;
    if (this.containerWidth <= 0) return this.tableColumnCount(table) >= 4;
    return this.tableFit(table).overflows;
  }

  private cellNeedsBreakAll(cell: MarkdownInline[], colWidth: number, bold: boolean): boolean {
    const contentWidth = Math.max(24, colWidth - Tokens.spaceM * 2);
    return longestUnbrokenTokenWidthVp(inlinePlainText(cell), this.tableEffectiveCellFontVp(), bold) > contentWidth;
  }

  private showStreamCaret(): boolean {
    if (!this.streaming) return false;
    const last = this.blocks[this.blocks.length - 1]?.value;
    return !last || (last.kind !== 'code' && last.kind !== 'table');
  }

  @Builder rightEdgeFade(fadeStart: ResourceColor, fadeEnd: ResourceColor) {
    Row()
      .width(28)
      .height('100%')
      .linearGradient({
        direction: GradientDirection.Right,
        colors: [
          [fadeStart, 0],
          [fadeEnd, 0.82],
          [fadeEnd, 1]
        ]
      })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
  }

  @Builder codeBlockCard(block: MarkdownBlock, blockKey: string) {
    this.codeBlockCardWithMetrics(block, blockKey, this.codeMetrics(block.text))
  }

  @Builder codeBlockCardWithMetrics(block: MarkdownBlock, blockKey: string, metrics: CodeBlockMetrics) {
    Column({ space: 0 }) {
      Row({ space: 8 }) {
        Text(formatCodeLanguageBadge(block.language))
          .fontFamily('monospace')
          .fontSize(this.fixedType ? Tokens.cappedFontVp('badge', 1, false) : Tokens.typeSize('badge', this.environment.isCompactSlab))
          .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('badge'))
          .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('badge'))
          .fontWeight(FontWeight.Medium)
          .letterSpacing(0.6)
          .fontColor(this.effectiveSecondary())
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (metrics.lineCount > 0) {
          Text(formatCodeLineCount(metrics.lineCount))
            .fontFamily('monospace')
            .fontSize(this.fixedType ? Tokens.cappedFontVp('label', 1, false) : Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('label'))
            .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(this.effectiveSecondary())
            .maxLines(1)
        }
        Blank().layoutWeight(1)
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph(this.isCodeWrapped(blockKey) ? $r('sys.symbol.arrow_left_arrow_right') : $r('sys.symbol.textformat'))
              .fontSize('12vp')
              .fontColor([this.isCodeWrapped(blockKey) ? this.effectiveLink() : this.effectiveSecondary()])
            Text(tr(this.isCodeWrapped(blockKey) ? 'code_unwrap_lines' : 'code_wrap_lines'))
              .fontSize(this.fixedType ? Tokens.cappedFontVp('label', 1, false) : Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('label'))
              .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('label'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.isCodeWrapped(blockKey) ? this.effectiveLink() : this.effectiveSecondary())
              .maxLines(1)
          }
        }
          .constraintSize({ minHeight: 26 })
          .padding({ left: 9, right: 9, top: 4, bottom: 4 })
          .backgroundColor(this.isCodeWrapped(blockKey)
            ? this.effectiveSelection()
            : Color.Transparent)
          .border({
            width: this.isCodeWrapped(blockKey) ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
            color: this.isCodeWrapped(blockKey) ? this.effectiveLink() : Color.Transparent,
            radius: Tokens.radiusCapsule
          })
          .responseRegion({ x: 0, y: -9, width: '100%', height: Tokens.controlBar })
          .accessibilityText(tr(this.isCodeWrapped(blockKey) ? 'code_unwrap_lines' : 'code_wrap_lines'))
          .bindTips(tr(this.isCodeWrapped(blockKey) ? 'code_unwrap_lines' : 'code_wrap_lines'))
          .onClick(() => this.toggleCodeWrap(blockKey))
          .id('markdown.code.wrap')
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph(this.copiedCodeKey === blockKey ? Symbols.check : IconActions.symbol('copy'))
              .fontSize('12.5vp')
              .fontColor([this.copiedCodeKey === blockKey ? this.effectivePositive() : this.effectiveSecondary()])
              .symbolEffect(new ReplaceSymbolEffect(EffectScope.WHOLE, ReplaceEffectType.CROSS_FADE), !this.environment.reduceMotion && this.copiedCodeKey === blockKey ? 1 : 0)
            Text(this.copiedCodeKey === blockKey ? tr('copied') : tr('copy'))
              .fontSize(this.fixedType ? Tokens.cappedFontVp('label', 1, false) : Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('label'))
              .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('label'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.copiedCodeKey === blockKey ? this.effectivePositive() : this.effectiveSecondary())
              .maxLines(1)
          }
        }
          .constraintSize({ minHeight: 26 })
          .padding({ left: 10, right: 10, top: 4, bottom: 4 })
          .backgroundColor(this.copiedCodeKey === blockKey
            ? this.effectiveUnreadWash()
            : Color.Transparent)
          .border({
            width: this.copiedCodeKey === blockKey ? 0.5 : 0,
            color: this.copiedCodeKey === blockKey
              ? this.effectivePositive()
              : Color.Transparent,
            radius: Tokens.radiusCapsule
          })
          .responseRegion({ x: -6, y: -9, width: 76, height: Tokens.controlBar })
          .scale({
            x: this.pressedCodeKey === blockKey ? MotionTokens.pressScale : 1,
            y: this.pressedCodeKey === blockKey ? MotionTokens.pressScale : 1
          })
          .animation(Motion.release(this.environment.reduceMotion))
          .onTouch((event: TouchEvent) => {
            if (event.type === TouchType.Down) this.pressedCodeKey = blockKey;
            else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
              if (this.pressedCodeKey === blockKey) this.pressedCodeKey = '';
            }
          })
          .accessibilityText(tr('copy') + (block.language ? ' ' + block.language : ''))
          .bindTips(tr('copy'))
          .onClick(() => this.copyCode(metrics.trimmed, blockKey))
          .id('markdown.code.copy')
      }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: 10, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(this.effectiveCodeHunk())
        .alignItems(VerticalAlign.Center)
      Divider().strokeWidth(Tokens.divider).color(this.effectiveDivider())
      if (this.isCodeWrapped(blockKey)) {
        Text() {
          ForEach(this.codeBlockRuns(metrics.trimmed, block.language), (run: CodeRun) => {
            Span(run.text).fontColor(this.codeTokenInk(run.ink))
          }, (run: CodeRun) => String(run.offset) + ':' + run.ink + ':' + run.text)
        }
          .fontFamily('monospace')
          .fontSize(this.fixedType ? '12.5vp' : Tokens.typeSize('codeBlock', this.environment.isCompactSlab))
          .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('codeBlock'))
          .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('codeBlock'))
          .lineHeight(this.fixedType ? '18vp' : Tokens.typeLineHeightVp('codeBlock', this.environment.fontScale, this.environment.isCompactSlab))
          .fontColor(this.effectiveInk())
          .wordBreak(WordBreak.BREAK_WORD)
          .copyOption(this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None)
          .onTextSelectionChange((start: number, end: number) => {
            if (!this.usesSelectionContainer()) this.onSelectionChange(end > start);
          })
          .padding({ left: 14, right: 14, top: 12, bottom: 12 })
          .width('100%')
      } else {
        Scroll() {
          Text() {
            ForEach(this.codeBlockRuns(metrics.trimmed, block.language), (run: CodeRun) => {
              Span(run.text).fontColor(this.codeTokenInk(run.ink))
            }, (run: CodeRun) => String(run.offset) + ':' + run.ink + ':' + run.text)
          }
            .fontFamily('monospace')
            .fontSize(this.fixedType ? '12.5vp' : Tokens.typeSize('codeBlock', this.environment.isCompactSlab))
            .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('codeBlock'))
            .maxFontScale(this.fixedType ? 1 : Tokens.typeMaxScale('codeBlock'))
            .lineHeight(this.fixedType ? '18vp' : Tokens.typeLineHeightVp('codeBlock', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(this.effectiveInk())
            .copyOption(this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None)
            .onTextSelectionChange((start: number, end: number) => {
              if (!this.usesSelectionContainer()) this.onSelectionChange(end > start);
            })
            .padding({ left: 14, right: 20, top: 12, bottom: 12 })
        }
          .scrollable(ScrollDirection.Horizontal)
          .align(Alignment.TopStart)
          .scrollBar(BarState.Auto)
          .width('100%')
          .overlay(this.rightEdgeFade(this.effectiveCodeCanvasFadeStart(), this.effectiveCodeCanvas()), { align: Alignment.End })
      }
    }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .backgroundColor(this.effectiveCodeCanvas())
      .borderRadius(Tokens.radiusCard)
      .clip(true)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: this.effectiveBorder(),
        radius: Tokens.radiusCard
      })
      .shadow(this.chatReply ? PhoneStyle.cardElevation(this.isDarkTheme()) : { radius: 0, color: Color.Transparent })
  }

  private copyInlineCode(value: string): void {
    const prompt = this.getUIContext().getPromptAction();
    pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, value))
      .then(() => prompt.showToast({ message: tr('ev_code_copied') }))
      .catch(() => prompt.showToast({ message: tr('ev_code_copy_failed') }));
  }
  @Computed get hasMediaOwner(): boolean {
    return !!this.mediaModel && !!this.mediaTarget && this.mediaModel.target() === this.mediaTarget;
  }
  @Computed get replyImages(): MessageImageGalleryEntry[] {
    if (!this.hasMediaOwner) return [];
    return markdownImagePaths(this.blocks.map(row => row.value), this.workspaceRoot).map((path: string): MessageImageGalleryEntry =>
      ({key:conversationImageKey(this.mediaTarget,this.messageId,'markdown',path),itemId:'',remotePath:path,target:this.mediaTarget}));
  }
  private openImage(path: string): void {
    const model = this.mediaModel;
    if (!model || !this.mediaActive || !this.hasMediaOwner) return;
    const gallery = messageImageGalleryWindow(this.replyImages, this.replyImages.findIndex(entry => entry.remotePath === path));
    if (gallery) this.onPreview({gallery, scope:model.scope(), hub:model.profile.hubId || model.profile.id});
  }
  private entityRoute(url: string): MarkdownEntityRoute | undefined {
    return url ? parseMarkdownEntityRoute(url) : undefined;
  }
  private entitySymbol(kind: string): Resource {
    if (kind === 'task') return Symbols.calendar;
    if (kind === 'agent') return Symbols.agents;
    if (kind === 'conversation') return Symbols.persona;
    return Symbols.document;
  }
  private linkedTextColor(isCode: boolean, isEntity: boolean): ResourceColor {
    if (isCode) return this.effectiveLink();
    if (this.transcript && !this.ownMessage) return isEntity ? Colors.reference : this.effectiveLink();
    return this.emphasize;
  }
  private linkDecorationType(isCode: boolean, isEntity: boolean, strike: boolean): TextDecorationType {
    if (strike) return TextDecorationType.LineThrough;
    if (isCode || isEntity) return TextDecorationType.None;
    return TextDecorationType.Underline;
  }
  @Computed get linkInk(): ResourceColor {
    return this.transcript && !this.ownMessage ? Colors.reference : this.emphasize;
  }
  @Builder webLink(node: MarkdownInline, mark: Resource | undefined, size: number, bold: boolean, italic: boolean, code: boolean, strike: boolean = false) {
    if (mark && this.linksEnabled) {
      ImageSpan(mark).width((size - 2) + 'fp').height((size - 2) + 'fp').verticalAlign(ImageSpanAlignment.CENTER)
        .margin({right:3}).onClick(() => this.onLink(node.url))
    } else if (this.linksEnabled && !this.outward && this.entityRoute(node.url)) {
      SymbolSpan(this.entitySymbol(this.entityRoute(node.url)!.kind)).fontSize(Math.max(10, size - 2))
        .fontColor([this.linkedTextColor(false, true)]).onClick(() => this.onLink(node.url))
      Span('\u00A0').fontSize(size).onClick(() => this.onLink(node.url))
    }
    ForEach(node.children, (child: MarkdownInline) => this.inlineNode(child, bold, italic, code, this.linksEnabled ? node.url : '', size, strike),
      (child: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(child))
    if (this.outward && outwardLinkHostSuffix(markdownInlineText(node.children), node.url)) {
      Span(outwardLinkHostSuffix(markdownInlineText(node.children), node.url))
        .fontSize(size)
        .fontColor(this.secondary)
    }
  }
  @Builder inlineText(nodes: MarkdownInline[], size: number = Tokens.body, bold: boolean = false, alignment: TextAlign = TextAlign.Start, fillCell: boolean = false) {
    if (!this.outward && this.hasMediaOwner && this.replyImages.length) {
      ForEach(markdownMediaRuns(nodes, this.workspaceRoot), (run: MarkdownMediaRun) => {
        if (run.path) {
          TranscriptImage({ model:this.mediaModel!, active:this.mediaActive, remotePath:run.path, label:run.label,
            sourceKey:conversationImageKey(this.mediaTarget,this.messageId,'markdown',run.path), galleryEntries:this.replyImages,
            galleryIndex:this.replyImages.findIndex(entry => entry.remotePath === run.path),
            maximumThumbnailWidth:Math.max(Tokens.touch,this.mediaWidth),maximumThumbnailHeight:260,thumbnailEdge:1024,
            onPreview:this.onPreview, onEdit:this.onEditImage }).margin({top:4,bottom:4}).id('chat.markdown.image')
        } else { this.prose(run.nodes,size,bold,alignment,fillCell) }
      }, (run: MarkdownMediaRun, i: number) => String(i) + ':' + run.path + ':' + run.nodes.map((n: MarkdownInline) => inlineNodeContentKey(n)).join('|'))
    } else { this.prose(nodes,size,bold,alignment,fillCell) }
  }

  private copyMenu(nodes: MarkdownInline[]): EditMenuOptions {
    return {
      onCreateMenu: (items: TextMenuItem[]): TextMenuItem[] => items,
      onMenuItemClick: (item: TextMenuItem, range: TextRange): boolean => {
        if (!this.transcript || !item.id.equals(TextMenuItemId.COPY) || range.start === undefined || range.end === undefined) return false;
        const text = markdownCodeSelection(nodes,range.start,range.end,this.transcript,this.workspaceRoot,this.hasMediaOwner,this.shortFileLabels,this.streaming);
        if (text === undefined) return false;
        pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN,text)).catch(() => {});
        return true;
      }
    };
  }
  @Builder prose(nodes: MarkdownInline[], size: number = Tokens.body, bold: boolean = false, alignment: TextAlign = TextAlign.Start, fillCell: boolean = false) {
    Text() {
      ForEach(nodes, (node: MarkdownInline) => this.inlineNode(node, bold, false, false, '', size),
        (node: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(node))
    }
      .fontSize(size).minFontScale(Tokens.typeMinScaleFor(size)).maxFontScale(Tokens.interfaceScaleFor(size)).fontColor(this.foreground).fontWeight(bold ? FontWeight.Bold : FontWeight.Normal)
      .lineHeight(this.transcript ? String(Math.round(size * (size > Tokens.body ? Tokens.replyHeadingLeading : this.replyProse && size === Tokens.body ? 1.52 : Tokens.replyBodyLeading))) + 'fp' : undefined)
      .textAlign(alignment).wordBreak(WordBreak.BREAK_WORD)
      .lineBreakStrategy(this.ownMessage && this.fitContent && this.text.length < 200 && !this.longUserMessage ? LineBreakStrategy.BALANCED :
        this.transcript && !this.ownMessage ? LineBreakStrategy.HIGH_QUALITY : LineBreakStrategy.GREEDY)
      .copyOption(CopyOptions.LocalDevice).editMenuOptions(this.copyMenu(nodes)).onClick(this.onBodyTap).width(this.fitContent && !fillCell ? undefined : '100%')
  }

  @Builder inlineNode(node: MarkdownInline, bold: boolean = false, italic: boolean = false, code: boolean = false, url: string = '', size: number = Tokens.body, strike: boolean = false) {
    if (node.kind === 'bold') {
      ForEach(node.children, (child: MarkdownInline) => this.inlineNode(child, true, italic, code, url, size, strike),
        (child: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'italic') {
      ForEach(node.children, (child: MarkdownInline) => this.inlineNode(child, bold, true, code, url, size, strike),
        (child: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(child))
    } else if (node.kind === 'strikethrough') {
      ForEach(node.children, (child: MarkdownInline) => this.inlineNode(child, bold, italic, code, url, size, true),
        (child: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(child))
    } else if (url) {
      Span(node.text).fontFamily(node.kind === 'code' ? 'monospace' : undefined)
        .fontSize(node.kind === 'code' ? this.readingFont(this.chatReply ? 16 : Tokens.meta) : undefined)
        .fontWeight(bold ? FontWeight.Bold : (node.kind !== 'code' && (this.entityRoute(url) || this.transcript)) ? FontWeight.Medium : FontWeight.Normal)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .fontColor(this.linkedTextColor(node.kind === 'code', !!this.entityRoute(url)))
        .textBackgroundStyle({ color: node.kind === 'code' ? Colors.aiWash : Color.Transparent, radius: node.kind === 'code' ? Tokens.radiusBadge : Tokens.fine })
        .decoration({
          type: this.linkDecorationType(node.kind === 'code', !!this.entityRoute(url), strike),
          color: this.linkedTextColor(node.kind === 'code', !!this.entityRoute(url))
        })
        .onClick(() => this.onLink(url))
    } else if (node.kind === 'math') {
      if (this.inlineMathSlot(node.text, this.inlineMathTargetVp(size))) {
        ImageSpan(this.inlineMathSlot(node.text, this.inlineMathTargetVp(size))!.pixelMap)
          .width(String(this.inlineMathSlot(node.text, this.inlineMathTargetVp(size))!.widthVp) + 'vp')
          .height(String(this.inlineMathSlot(node.text, this.inlineMathTargetVp(size))!.heightVp) + 'vp')
          .objectFit(ImageFit.Contain)
          .verticalAlign(ImageSpanAlignment.CENTER)
          .colorFilter(this.mathTintFilter())
          .margin({ left: 2, right: 2 })
      } else {
        this.inlineLeaf(formatMathFallback(node.text), bold, italic, true, '', size, node.gapBefore, node.gapAfter, strike)
      }
    } else if (node.kind === 'code') {
      this.inlineLeaf(node.text, bold, italic, true, url, size, node.gapBefore, node.gapAfter, strike)
    } else if (node.kind === 'image') {
      if (this.outward && node.url) {
        this.inlineLeaf(outwardImageLabel(tr('outward_markdown_image'), markdownInlineText(node.children), node.url), bold, italic, false, this.linksEnabled ? node.url : '', size, false, false, strike)
      } else if (safeHttpUrl(node.url)) {
        this.inlineLeaf(node.source, bold, italic, false, '', size, false, false, strike)
      } else {
        this.inlineLeaf(markdownInlineText(node.children) || tr('image'), bold, italic, false, '', size, false, false, strike)
      }
    } else if (node.kind === 'file' && this.linksEnabled && this.hasMediaOwner && chatImagePath(node.url, this.workspaceRoot)) {
      SymbolSpan($r('sys.symbol.picture')).fontSize(size - 2).fontColor([this.linkInk])
        .onClick(() => this.openImage(chatImagePath(node.url, this.workspaceRoot)))
      Span(' ' + (markdownInlineText(node.children) || tr('image'))).fontSize(size).fontColor(this.linkInk).fontWeight(bold ? FontWeight.Bold : FontWeight.Medium)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.linkInk })
        .onClick(() => this.openImage(chatImagePath(node.url, this.workspaceRoot)))
    } else if (node.kind === 'file') {
      if (this.linksEnabled && chatFilePath(node.url, this.workspaceRoot)) {
        Span(this.displayFileLabel(node)).fontSize(size).fontColor(this.linkInk).fontWeight(bold ? FontWeight.Bold : FontWeight.Medium)
          .decoration({ type: strike ? TextDecorationType.LineThrough : (this.transcript ? TextDecorationType.None : TextDecorationType.Underline), color: this.linkInk })
          .onClick(() => this.onOpenFile(chatFilePath(node.url, this.workspaceRoot)))
      } else {
        this.inlineLeaf(markdownInlineText(node.children), bold, italic, true, '', size, node.gapBefore, node.gapAfter, strike)
      }
    } else if (node.kind === 'link') {
      this.webLink(node, this.transcript ? referenceMark(node.url) : undefined, size, bold, italic, code, strike)
    } else {
      this.inlineLeaf(node.text, bold, italic, code, url, size, false, false, strike)
    }
  }

  @Builder inlineLeaf(value: string, bold: boolean, italic: boolean, code: boolean, url: string, size: number,
    gapBefore: boolean = false, gapAfter: boolean = false, strike: boolean = false) {
    if (code && this.transcript && url) {
      if (gapBefore) Span('\u2009').fontSize(size)
      Span(value).fontFamily('monospace').fontSize(Math.round(size * Tokens.inlineCodeScale))
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .fontColor(this.effectiveLink())
        .textBackgroundStyle({ color: Colors.aiWash, radius: Tokens.radiusBadge })
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.effectiveLink() })
        .onClick(() => this.onLink(url))
      if (gapAfter) Span('\u2009').fontSize(size)
    } else if (code && this.transcript) {
      // No box or padding (DESIGN_SYSTEM 3.11): the monospaced face a little smaller than the body, in its own ink,
      // with a thin space outside the code where it meets a CJK letter. A tap on it in a reply copies it.
      if (gapBefore) Span('\u2009').fontSize(size)
      Span(value).fontFamily('monospace').fontSize(Math.round(size * Tokens.inlineCodeScale))
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .fontColor(this.codeInk(bold))
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.codeInk(bold) })
        .onClick(this.ownMessage ? undefined : () => this.copyInlineCode(value))
      if (gapAfter) Span('\u2009').fontSize(size)
    } else if (code) {
      Span(value).fontFamily('monospace').fontSize(Tokens.meta)
        .fontWeight(bold ? FontWeight.Bold : FontWeight.Normal).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .fontColor(url ? this.effectiveLink() : this.foreground)
        .decoration({type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: url ? this.effectiveLink() : this.foreground})
        .textBackgroundStyle({ color: url ? Colors.aiWash : this.codeFill, radius: url ? Tokens.radiusBadge : Tokens.fine })
        .onClick(url ? () => this.onLink(url) : undefined)
    } else if (url) {
      Span(this.transcript ? markdownProseText(value) : value)
        .fontColor(this.linkedTextColor(false, !!this.entityRoute(url)))
        .fontWeight(bold ? FontWeight.Bold : this.transcript ? FontWeight.Medium : FontWeight.Normal)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({
          type: this.linkDecorationType(false, !!this.entityRoute(url), strike),
          color: this.linkedTextColor(false, !!this.entityRoute(url))
        })
        .onClick(() => this.onLink(url))
    } else {
      Span(this.transcript ? markdownProseText(value) : value).fontColor(this.quoteInk ? this.quotedInk : bold && this.narration ? this.foreground : this.primaryInk).fontWeight(bold ? FontWeight.Bold : FontWeight.Normal).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.quoteInk ? this.quotedInk : bold && this.narration ? this.foreground : this.primaryInk })
    }
  }

  @Builder tableCellContent(nodes: MarkdownInline[], size: number, header: boolean, align: TextAlign, slotId: string = '') {
    if (slotId && this.translation && this.extractTranslationSlots) {
      Column({ space: 2 }) {
        this.inlineText(nodes, size, header, align, true)
        MarkdownTranslationSlot({
          slot: this.translation.slot(slotId),
          entry: this.translation,
          tableCell: true,
          alignment: align,
          copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
          onLink: (address: string): void => this.onLink(address)
        })
      }.width('100%').alignItems(HorizontalAlign.Start)
    } else {
      this.inlineText(nodes, size, header, align, true)
    }
  }

  @Builder blockView(block: MarkdownBlock, path: string = '') {
    if (block.kind === 'paragraph') {
      if (block.slotId && this.translation && this.extractTranslationSlots) {
        Column({ space: 2 }) {
          this.inlineText(block.inlines, this.proseSize, false, TextAlign.Start, false)
          MarkdownTranslationSlot({
            slot: this.translation.slot(block.slotId),
            entry: this.translation,
            copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
            onLink: (address: string): void => this.onLink(address)
          })
        }.width(this.fitContent ? undefined : '100%').alignItems(HorizontalAlign.Start)
      } else {
        this.inlineText(block.inlines, this.proseSize, false, TextAlign.Start, false)
      }
    } else if (block.kind === 'heading') {
      if (block.slotId && this.translation && this.extractTranslationSlots) {
        Column({ space: 2 }) {
          this.inlineText(block.inlines, this.compact ? Tokens.meta : this.headingSize(block.level), true)
          MarkdownTranslationSlot({
            slot: this.translation.slot(block.slotId),
            entry: this.translation,
            heading: true,
            copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
            onLink: (address: string): void => this.onLink(address)
          })
        }.width(this.fitContent ? undefined : '100%').alignItems(HorizontalAlign.Start)
      } else {
        this.inlineText(block.inlines, this.compact ? Tokens.meta : this.headingSize(block.level), true)
      }
    } else if (block.kind === 'code' && !this.ownMessage && !this.compact && (block.language === 'mermaid' || block.language === 'math')) {
      MarkdownDiagramView({
        kind: block.language === 'mermaid' ? 'mermaid' : 'displayMath',
        source: block.text,
        points: this.proseSize,
        forceTheme: this.forceTheme,
        inkColor: this.effectiveInk()
      })
    } else if (block.kind === 'code') {
      this.codeBlockCard(block, path || 'code')
    } else if (block.kind === 'raw') {
      Text(block.text).fontSize(Tokens.body).minFontScale(Tokens.typeMinScaleFor(Tokens.body)).maxFontScale(Tokens.interfaceScaleFor(Tokens.body)).fontColor(this.foreground).wordBreak(WordBreak.BREAK_WORD)
        .copyOption(this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None)
      .onTextSelectionChange((start: number, end: number) => { if (!this.usesSelectionContainer()) this.onSelectionChange(end > start); }).onClick(this.onBodyTap).width('100%')
    } else if (block.kind === 'rule') {
      Divider().strokeWidth(Tokens.hairline).color(this.transcript ? Colors.divider : this.secondary).width('100%')
        .margin({ top: Tokens.gap, bottom: Tokens.gap })
    } else if (block.kind === 'quote' && this.ownMessage) {
      UserPassage({ preview:markdownVisibleText(block.children), limit:2, overflow:this.clipped || this.overflows(markdownVisibleText(block.children),16,2),
        ink:this.quotedInk, actionInk:this.primaryInk, proseSize:16, identity:this.messageId + '.quote.' + path, hold:this.hold, onBodyTap:this.onBodyTap, onReveal:() => { void this.loadOriginal(); } }) {
        MarkdownText({ text:block.children.map(b => b.source).join('\n\n'), documents:this.documents, transcript:true, agentTranscript:this.agentTranscript, quoteInk:true, outward:this.outward, linksEnabled:this.linksEnabled, messageInk:this.primaryInk, messageQuoteInk:this.quotedInk,
          workspaceRoot:this.workspaceRoot, onOpenFile:this.onOpenFile, onLink:this.onLink, onBodyTap:this.onBodyTap })
      }
    } else if (block.kind === 'quote') {
      Column({ space: Tokens.gap }) {
        ForEach(block.children, (child: MarkdownBlock, i: number) => this.blockView(child, path + '.q' + i),
          (child: MarkdownBlock, index: number) => 'quote.' + String(index) + '.' + markdownBlockContentKey(child))
      }
        .padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
        .backgroundColor(this.transcript ? Color.Transparent : this.codeFill)
        .border({ width: this.transcript ? { left: Tokens.fine } : Tokens.hairline, color: this.transcript ? Colors.divider : this.emphasize, radius: Tokens.fine })
    } else if (block.kind === 'list') {
      Column({ space: this.replyProse ? Tokens.fine : Tokens.gap }) {
        ForEach(block.items, (item: MarkdownBlock, i: number) => this.listItem(item, path + '.l' + i),
          (item: MarkdownBlock, index: number) => 'list.' + String(index) + '.' + markdownBlockContentKey(item))
      }.width('100%').alignItems(HorizontalAlign.Start)
        .padding({top:this.dockPlan && path !== '0' ? Math.max(0,this.readingPoints(Tokens.body)*0.2-6) : 0})
    } else if (block.kind === 'table') {
      MarkdownTable({ table: block, cellText: (nodes: MarkdownInline[], header: boolean, align: TextAlign, slotId: string = ''): void =>
        this.tableCellContent(nodes, 15, header, align, slotId) })
    }
  }

  @Builder listItem(item: MarkdownBlock, path: string) {
    Row({ space: this.replyProse ? 6 : Tokens.inset }) {
      Text(item.marker).fontSize(this.proseSize).minFontScale(Tokens.typeMinScaleFor(this.proseSize)).maxFontScale(Tokens.interfaceScaleFor(this.proseSize)).fontColor(this.secondary)
      Column({ space: Tokens.gap }) {
        ForEach(item.children, (child: MarkdownBlock, i: number) => this.blockView(child, path + '.i' + i),
          (child: MarkdownBlock, index: number) => 'item.' + String(index) + '.' + markdownBlockContentKey(child))
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    }.width('100%').alignItems(VerticalAlign.Top).padding({left:this.dockPlan ? this.readingPoints(Tokens.body)*0.65 : 0})
  }


  @Builder contents() {
    Column({ space: this.compact ? Tokens.fine : this.replyProse ? Tokens.replyParagraphGap : Tokens.gap }) {
      ForEach(this.blocks, (row: BoundRow<MarkdownBlock>) => this.blockView(row.value, row.key), (row: BoundRow<MarkdownBlock>) => row.key)
      if (this.streaming) StreamTailCaret()
    }.width(this.fitContent ? undefined : '100%').alignItems(HorizontalAlign.Start)
  }
  private systemTableTextAlign(table: MarkdownBlock, column: number): TextAlign {
    const alignment = table.alignments[column] || 'start';
    if (alignment === 'center') return TextAlign.Center;
    if (alignment === 'end') return TextAlign.End;
    return TextAlign.Start;
  }
  @Builder systemInlineText(nodes: MarkdownInline[], lineSpacingEm: number, size: number = Tokens.body, weight: FontWeight | number = FontWeight.Normal,
    alignment: TextAlign = TextAlign.Start, breakAll: boolean = false, quiet: boolean = false, readingBody: boolean = false,
    promptBody: boolean = false, italicDefault: boolean = false, headingLevel: number = 0, isTableCell: boolean = false) {
    Text() {
      ForEach(nodes, (node: MarkdownInline) => this.systemInlineNode(node, weight, italicDefault, '', quiet, readingBody),
        (node: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(node))
    }
      .fontSize(this.textRoleFontSize(size, readingBody, promptBody, headingLevel, isTableCell))
      .minFontScale(this.textRoleMinScale(headingLevel, isTableCell))
      .maxFontScale(this.textRoleMaxScale(headingLevel, isTableCell))
      .fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk()).fontWeight(weight)
      .lineHeight(this.textRoleLineHeight(size, readingBody, lineSpacingEm, nodes, promptBody, headingLevel, isTableCell))
      .lineSpacing(LengthMetrics.vp(this.inlineSpacing(size, lineSpacingEm, readingBody)), { onlyBetweenLines: true })
      .fontFeature(isTableCell ? Tokens.tabularNumerals : Tokens.proportionalNumerals)
      .textAlign(alignment).wordBreak(breakAll ? WordBreak.BREAK_ALL : WordBreak.BREAK_WORD)
      .copyOption(this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None)
      .onTextSelectionChange((start: number, end: number) => {
        if (!this.usesSelectionContainer()) this.onSelectionChange(end > start);
      })
      .width(this.fitContent ? undefined : '100%')
  }
  @Builder systemInlineNode(node: MarkdownInline, weight: FontWeight | number, italic: boolean, url: string, quiet: boolean, readingBody: boolean, strike: boolean = false) {
    if (node.kind === 'bold' || node.kind === 'italic' || node.kind === 'strikethrough' || node.kind === 'link') {
      if (node.kind === 'link' && this.linksEnabled && !this.outward && this.entityRoute(node.url)) {
        SymbolSpan(this.entitySymbol(this.entityRoute(node.url)!.kind)).fontSize(Math.max(10, Tokens.meta - 1))
          .fontColor([this.linkedTextColor(false, true)]).onClick(() => this.onLink(node.url))
        Span('\u00A0').onClick(() => this.onLink(node.url))
      }
      ForEach(node.children, (child: MarkdownInline) => this.systemInlineNode(child,
        node.kind === 'bold' ? (this.chatReply || this.compactHeadings ? 600 : FontWeight.Bold) : weight,
        italic || node.kind === 'italic', node.kind === 'link' && this.linksEnabled ? node.url : url,
        quiet, readingBody, strike || node.kind === 'strikethrough'),
        (child: MarkdownInline, index: number) => String(index) + ':' + inlineNodeContentKey(child))
      if (node.kind === 'link' && this.outward && outwardLinkHostSuffix(markdownInlineText(node.children), node.url)) {
        Span(outwardLinkHostSuffix(markdownInlineText(node.children), node.url))
          .fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk())
          .fontWeight(weight)
      }
    } else if (url) {
      Span(node.text).fontFamily(node.kind === 'code' ? 'monospace' : undefined)
        .fontSize(node.kind === 'code' ? this.inlineCodeFontSize() : undefined)
        .fontWeight(node.kind !== 'code' && (this.entityRoute(url) || this.transcript) ? FontWeight.Medium : weight)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .fontColor(this.linkedTextColor(node.kind === 'code', !!this.entityRoute(url)))
        .textBackgroundStyle({ color: node.kind === 'code' ? Colors.aiWash : Color.Transparent, radius: node.kind === 'code' ? Tokens.radiusBadge : Tokens.fine })
        .decoration({
          type: this.linkDecorationType(node.kind === 'code', !!this.entityRoute(url), strike),
          color: this.linkedTextColor(node.kind === 'code', !!this.entityRoute(url))
        })
        .onClick(() => this.onLink(url))
    } else if (node.kind === 'math') {
      if (this.inlineMathSlot(node.text, this.inlineMathPoints())) {
        ImageSpan(this.inlineMathSlot(node.text, this.inlineMathPoints())!.pixelMap)
          .width(String(this.inlineMathSlot(node.text, this.inlineMathPoints())!.widthVp) + 'vp')
          .height(String(this.inlineMathSlot(node.text, this.inlineMathPoints())!.heightVp) + 'vp')
          .objectFit(ImageFit.Contain)
          .verticalAlign(ImageSpanAlignment.CENTER)
          .colorFilter(this.mathTintFilter())
          .margin({ left: 2, right: 2 })
      } else {
        Span(formatMathFallback(node.text)).fontFamily('monospace').fontSize(this.inlineCodeFontSize())
          .fontWeight(weight).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.effectiveInlineCodeInk() })
          .fontColor(this.effectiveInlineCodeInk())
          .textBackgroundStyle({ color: this.effectiveInlineCodeBg(), radius: Tokens.radiusBadge - 1 })
      }
    } else if (node.kind === 'code') {
      Span(node.text).fontFamily('monospace').fontSize(this.inlineCodeFontSize())
        .fontWeight(weight).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.effectiveInlineCodeInk() })
        .fontColor(this.effectiveInlineCodeInk())
        .textBackgroundStyle({
          color: this.effectiveInlineCodeBg(),
          radius: Tokens.radiusBadge - 1
        })
    } else if (node.kind === 'image') {
      if (this.outward && node.url) {
        Span(outwardImageLabel(tr('outward_markdown_image'), markdownInlineText(node.children), node.url))
          .fontColor(this.linksEnabled ? this.emphasize : (quiet ? this.effectiveSecondary() : this.effectiveInk()))
          .fontWeight(weight)
          .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : (this.linksEnabled ? TextDecorationType.Underline : TextDecorationType.None), color: this.linksEnabled ? this.emphasize : this.effectiveInk() })
          .onClick(() => { if (this.linksEnabled) this.onLink(node.url); })
      } else if (safeHttpUrl(node.url)) {
        Span(node.source).fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk()).fontWeight(weight)
          .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: quiet ? this.effectiveSecondary() : this.effectiveInk() })
      } else {
        Span(markdownInlineText(node.children) || tr('image')).fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk()).fontWeight(weight)
          .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: quiet ? this.effectiveSecondary() : this.effectiveInk() })
      }
    } else if (node.kind === 'file') {
      if (this.linksEnabled && chatFilePath(node.url, this.workspaceRoot)) {
        Span(this.displayFileLabel(node))
          .fontColor(this.emphasize)
          .fontWeight(weight === FontWeight.Bold || weight === 600 ? weight : FontWeight.Medium)
          .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : (this.transcript ? TextDecorationType.None : TextDecorationType.Underline), color: this.emphasize })
          .onClick(() => this.onOpenFile(chatFilePath(node.url, this.workspaceRoot)))
      } else {
        Span(markdownInlineText(node.children)).fontFamily('monospace').fontSize(this.inlineCodeFontSize())
          .fontWeight(weight).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: this.effectiveInlineCodeInk() })
          .fontColor(this.effectiveInlineCodeInk())
          .textBackgroundStyle({ color: this.effectiveInlineCodeBg(), radius: Tokens.radiusBadge - 1 })
      }
    } else if (readingBody && (this.scaleAgentProse || this.recapProse)) {
      ForEach(markdownProseRuns(node.text), (run: MarkdownProseRun) => {
        Span(run.text).fontSize(this.proseFont(run.han))
          .fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk()).fontWeight(weight).fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
          .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: quiet ? this.effectiveSecondary() : this.effectiveInk() })
      }, (run: MarkdownProseRun, index: number) => String(index) + ':' + (run.han ? 'h:' : 'l:') + fastTextHash(run.text))
    } else {
      Span(node.text).fontColor(quiet ? this.effectiveSecondary() : this.effectiveInk()).fontWeight(weight)
        .fontStyle(italic ? FontStyle.Italic : FontStyle.Normal)
        .decoration({ type: strike ? TextDecorationType.LineThrough : TextDecorationType.None, color: quiet ? this.effectiveSecondary() : this.effectiveInk() })
    }
  }
  @Builder systemBlockView(block: MarkdownBlock, first: boolean = false, blockKey: string = '', quoted: boolean = false) {
    if (block.kind === 'paragraph') {
      Column({ space: 2 }) {
        this.systemInlineText(block.inlines, this.profileDisplayProse ? 0.26 : this.paragraphLineSpacingEm, Tokens.body, FontWeight.Normal,
          TextAlign.Start, false, quoted, !quoted && (this.recapProse || this.profileDisplayProse), false, quoted)
        if (block.slotId && this.translation && this.extractTranslationSlots) {
          MarkdownTranslationSlot({
            slot: this.translation.slot(block.slotId),
            entry: this.translation,
            copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
            onLink: (address: string): void => this.onLink(address)
          })
        }
      }.alignItems(HorizontalAlign.Start).width(this.fitContent ? undefined : '100%')
    } else if (block.kind === 'heading') {
      Column({ space: 2 }) {
        this.systemInlineText(block.inlines, 0.26, this.headingSize(block.level),
          (this.chatReply || this.compactHeadings) ? (block.level <= 2 ? FontWeight.Bold : 600) : FontWeight.Bold,
          TextAlign.Start, false, quoted || ((this.chatReply || this.compactHeadings) && block.level >= 4), false, false, quoted, block.level)
        if (block.slotId && this.translation && this.extractTranslationSlots) {
          MarkdownTranslationSlot({
            slot: this.translation.slot(block.slotId),
            entry: this.translation,
            heading: true,
            copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
            onLink: (address: string): void => this.onLink(address)
          })
        }
      }.alignItems(HorizontalAlign.Start).width(this.fitContent ? undefined : '100%')
        .padding({ top: (this.chatReply || this.compactHeadings) && !first ? (block.level <= 1 ? 14 : block.level === 2 ? 12 : 10) : 0 })
    } else if (block.kind === 'code' && !this.ownMessage && !this.compact && (block.language === 'mermaid' || block.language === 'math')) {
      MarkdownDiagramView({
        kind: block.language === 'mermaid' ? 'mermaid' : 'displayMath',
        source: block.text,
        points: Tokens.body,
        forceTheme: this.forceTheme,
        inkColor: this.effectiveInk()
      })
    } else if (block.kind === 'code') {
      this.codeBlockCard(block, blockKey || 'code')
    } else if (block.kind === 'raw') {
      Text(block.text)
        .fontSize(this.fixedType ? Tokens.cappedFontVp('secondary', 1, false) : Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(this.fixedType ? 1 : Tokens.typeMinScale('bodyReading'))
        .maxFontScale(this.fixedType ? 1 : this.textRoleMaxScale(0, false))
        .lineHeight(this.fixedType ? Tokens.typeLineHeightVp('secondary', 1, false) : this.textRoleLineHeight(Tokens.body, false, 0.26, [], false, 0, false))
        .fontColor(quoted ? this.effectiveSecondary() : this.effectiveInk()).wordBreak(WordBreak.BREAK_WORD)
        .fontStyle(quoted ? FontStyle.Italic : FontStyle.Normal)
        .copyOption(this.nativeTextSelection && !this.usesSelectionContainer() ? CopyOptions.LocalDevice : CopyOptions.None)
        .onTextSelectionChange((start: number, end: number) => {
          if (!this.usesSelectionContainer()) this.onSelectionChange(end > start);
        }).width('100%')
    } else if (block.kind === 'rule') {
      Divider().strokeWidth(0.5).color(this.effectiveDivider()).width('100%')
        .margin({ top: Tokens.gap, bottom: Tokens.gap })
    } else if (block.kind === 'quote') {
      Column() {
        Column({ space: Tokens.gap }) {
          ForEach(block.children, (child: MarkdownBlock, index: number) => this.systemBlockView(child, index === 0, blockKey + '.q' + String(index), true),
            (child: MarkdownBlock, index: number) => 'quote.' + String(index) + '.' + markdownBlockContentKey(child))
        }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding({ left: 12, top: 2, bottom: 2 })
          .border({ width: { left: 3.5 }, color: Colors.interfaceAccent, radius: { topLeft: 2, bottomLeft: 2 } })
      }
        .padding({ left: 10, right: 14, top: 10, bottom: 10 })
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .backgroundColor(Colors.recapTint)
        .borderRadius(12)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.effectiveBorder(), radius: 12 })
    } else if (block.kind === 'list') {
      Column({ space: this.dockPlan ? this.readingPoints(Tokens.body)*0.2 : Tokens.gap }) {
        ForEach(block.items, (item: MarkdownBlock, index: number) => this.systemListItem(item, blockKey + '.l' + String(index), quoted),
          (item: MarkdownBlock, index: number) => 'list.' + String(index) + '.' + markdownBlockContentKey(item))
      }.width('100%').alignItems(HorizontalAlign.Start)
        .padding({top:this.dockPlan && !first ? Math.max(0,this.readingPoints(Tokens.body)*0.2-6) : 0})
    } else if (block.kind === 'table') {
      if (this.tableOverflows(block)) {
        Scroll() {
          Column({ space: 0 }) {
            ForEach(block.rows, (row: MarkdownTableRow, rowIndex: number) => this.systemTableRow(row, block, rowIndex),
              (row: MarkdownTableRow, index: number) => 'row.' + String(index) + '.' + markdownTableRowKey(row))
          }
            .backgroundColor(this.effectiveTableSurface())
            .borderRadius(12)
            .clip(true)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: this.effectiveBorder(),
              radius: 12
            })
        }
          .scrollable(ScrollDirection.Horizontal).align(Alignment.TopStart).scrollBar(BarState.Auto).width('100%')
          .padding({ bottom: 1 })
          .overlay(this.rightEdgeFade(this.effectiveTableSurfaceFadeStart(), this.effectiveTableSurface()), { align: Alignment.End })
      } else {
        Column({ space: 0 }) {
          ForEach(block.rows, (row: MarkdownTableRow, rowIndex: number) => this.systemTableRow(row, block, rowIndex),
            (row: MarkdownTableRow, index: number) => 'row.' + String(index) + '.' + markdownTableRowKey(row))
        }
          .width(this.fitContent ? undefined : '100%')
          .backgroundColor(this.effectiveTableSurface())
          .borderRadius(12)
          .clip(true)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: this.effectiveBorder(),
            radius: 12
          })
      }
    }
  }
  @Builder systemListItem(item: MarkdownBlock, itemKey: string = '', quoted: boolean = false) {
    Row({ space: this.dockPlan ? 10 : Tokens.inset }) {
      Text(item.marker)
        .fontSize(this.dockPlan ? this.readingFont(Tokens.body) : this.fixedType ? Tokens.cappedFontVp('secondary', 1, false) : Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(this.dockPlan || this.fixedType ? 1 : Tokens.typeMinScale('bodyReading'))
        .maxFontScale(this.dockPlan || this.fixedType ? 1 : this.textRoleMaxScale(0, false))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(this.effectiveSecondary())
      Column({ space: Tokens.gap }) {
        ForEach(item.children, (child: MarkdownBlock, index: number) => this.systemBlockView(child, index === 0, itemKey + '.i' + String(index), quoted),
          (child: MarkdownBlock, index: number) => 'item.' + String(index) + '.' + markdownBlockContentKey(child))
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    }.width('100%').alignItems(VerticalAlign.Top).padding({left:this.dockPlan ? this.readingPoints(Tokens.body)*0.65 : 0})
  }
  @Builder systemTableRow(row: MarkdownTableRow, table: MarkdownBlock, rowIndex: number) {
    Column({ space: 0 }) {
      if (rowIndex > 0) {
        Divider()
          .strokeWidth(rowIndex === 1 ? 0.75 : Tokens.divider)
          .color(this.effectiveDivider())
      }
      Flex({ direction: FlexDirection.Row, alignItems: ItemAlign.Stretch }) {
        ForEach(row.cells, (cell: MarkdownInline[], index: number) => this.systemTableCell(cell, table, index, row.header, row.cellSlotIds ? row.cellSlotIds[index] : ''),
          (cell: MarkdownInline[], index: number) => 'cell.' + String(index) + '.' + markdownTableCellKey(cell))
      }
        .backgroundColor(row.header
          ? this.effectiveTableHeader()
          : rowIndex % 2 === 0
            ? this.effectiveTableStripe()
            : this.effectiveTableSurface())
    }
  }
  @Builder systemTableCell(cell: MarkdownInline[], table: MarkdownBlock, index: number, header: boolean, slotId: string = '') {
    Column({ space: 2 }) {
      this.systemInlineText(cell, 0.22, this.chatReply ? 14.5 : Tokens.meta, header ? 600 : FontWeight.Normal,
        this.systemTableTextAlign(table, index),
        this.cellNeedsBreakAll(cell, this.tableCellWidth(table, index), header),
        false, false, false, false, 0, true)
      if (slotId && this.translation && this.extractTranslationSlots) {
        MarkdownTranslationSlot({
          slot: this.translation.slot(slotId),
          entry: this.translation,
          tableCell: true,
          alignment: this.systemTableTextAlign(table, index),
          copyable: this.nativeTextSelection && !this.usesSelectionContainer(),
          onLink: (address: string): void => this.onLink(address)
        })
      }
    }
      .width(this.tableCellWidth(table, index))
      .flexShrink(0)
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: 9, bottom: 9 })
      .alignItems(HorizontalAlign.Start)
      .border(index > 0 ? { width: { left: Tokens.divider }, color: this.effectiveDivider() } : { width: 0 })
  }

  private hasQuoteSelection(): boolean {
    return typeof this.onQuoteSelection === 'function' && this.onQuoteSelection !== NOOP_SELECTION_ACTION;
  }

  private hasCreateTodoSelection(): boolean {
    return typeof this.onCreateTodoSelection === 'function' && this.onCreateTodoSelection !== NOOP_SELECTION_ACTION;
  }

  private hasReadAloudSelection(): boolean {
    return typeof this.onReadAloudSelection === 'function' && this.onReadAloudSelection !== NOOP_SELECTION_ACTION;
  }

  private hasCustomSelectionActions(): boolean {
    return this.hasQuoteSelection() || this.hasCreateTodoSelection() || this.hasReadAloudSelection();
  }

  private usesSelectionContainer(): boolean {
    return this.nativeTextSelection && this.chatReply && this.forceTheme === 'auto';
  }

  private clearSelectionSafely(): void {
    try {
      this.selectionController.clearTextSelection();
    } catch (_) {}
    this.onSelectionChange(false);
  }

  private selectionMenuOptions(): SelectionContainerEditMenuOptions {
    return {
      onCreateMenu: (menuItems: Array<TextMenuItem>): Array<TextMenuItem> => {
        const customItems: Array<TextMenuItem> = [];
        if (this.hasQuoteSelection()) {
          customItems.push({ content: tr('chat_lift_quote'), id: TextMenuItemId.of('persona.quote') });
        }
        if (this.hasCreateTodoSelection()) {
          customItems.push({ content: tr('create_todo'), id: TextMenuItemId.of('persona.todo') });
        }
        if (this.hasReadAloudSelection()) {
          customItems.push({ content: tr('read_aloud'), id: TextMenuItemId.of('persona.read_aloud') });
        }
        if (customItems.length === 0) return menuItems;
        const next: Array<TextMenuItem> = menuItems.slice();
        for (let i = 0; i < customItems.length; i++) {
          const item = customItems[i];
          if (!next.some((existing: TextMenuItem) => existing.id.equals(item.id))) {
            next.push(item);
          }
        }
        return next;
      },
      onMenuItemClick: (menuItem: TextMenuItem, value: string): boolean => {
        const selected = (value || '').trim();
        if (this.hasQuoteSelection() && menuItem.id.equals(TextMenuItemId.of('persona.quote'))) {
          if (selected) this.onQuoteSelection(selected);
          this.clearSelectionSafely();
          return true;
        }
        if (this.hasCreateTodoSelection() && menuItem.id.equals(TextMenuItemId.of('persona.todo'))) {
          if (selected) this.onCreateTodoSelection(selected);
          this.clearSelectionSafely();
          return true;
        }
        if (this.hasReadAloudSelection() && menuItem.id.equals(TextMenuItemId.of('persona.read_aloud'))) {
          if (selected) this.onReadAloudSelection(selected);
          this.clearSelectionSafely();
          return true;
        }
        return false;
      }
    };
  }

  @Builder systemReading() {
    Column({ space: this.dockPlan ? 6 : Tokens.gap }) {
      ForEach(this.blocks, (entry: BoundRow<MarkdownBlock>, index: number) => {
        if (this.agentReply && entry.value.kind === 'paragraph') {
          Column() {
            this.systemInlineText(entry.value.inlines, this.paragraphLineSpacingEm, Tokens.body, FontWeight.Normal,
              TextAlign.Start, false, false, true)
          }.width('100%').alignItems(HorizontalAlign.Start)
            .padding({ top: index > 0 && this.blocks[index - 1]?.value.kind === 'paragraph' ? 10 - Tokens.gap : 0 })
        } else if (this.agentPrompt && entry.value.kind === 'paragraph') {
          this.systemInlineText(entry.value.inlines, this.paragraphLineSpacingEm, Tokens.body, FontWeight.Normal,
            TextAlign.Start, false, false, false, true)
        } else {
          this.systemBlockView(entry.value, index === 0, entry.key)
        }
      }, (entry: BoundRow<MarkdownBlock>) => entry.key)
      if (this.showStreamCaret()) StreamTailCaret()
    }.width(this.fitContent ? undefined : '100%').alignItems(HorizontalAlign.Start)
      .padding({ top: this.recapProse ? this.recapTopInset() : 0 })
      .onAreaChange((_before: Area, area: Area) => {
        if (this.fitContent) return;
        const w = Number(area.width);
        if (Number.isFinite(w) && w > 0 && Math.abs(w - this.containerWidth) > 0.5) {
          this.containerWidth = w;
        }
      })
  }
  build() {
    if (this.recapProse || this.dockPlan || this.profileDisplayProse) { this.systemReading() }
    else if (this.usesSelectionContainer()) {
      SelectionContainer({ controller: this.selectionController }) { this.readingColumn() }
        .width(this.longUserMessage ? this.ownWidth : this.fitContent ? undefined : '100%')
        .copyOption(CopyOptions.LocalDevice)
        .enableHapticFeedback(true)
        .onTextSelectionChange((selected: Array<string>) => {
          this.onSelectionChange(selected.some((part: string) => part.length > 0));
        })
        .editMenuOptions(this.hasCustomSelectionActions() ? this.selectionMenuOptions() : undefined)
    } else { this.readingColumn() }
  }

  @Builder readingColumn() {
    Column({ space:Tokens.fine }) {
      if (this.longUserMessage) {
        UserPassage({ preview:this.userPreview, limit:6, overflow:true, ink:this.primaryInk, actionInk:this.primaryInk,
          proseSize:Tokens.userBody, identity:this.messageId + '.body', hold:this.hold, onBodyTap:this.onBodyTap, onReveal:() => { void this.loadOriginal(); } }) { this.contents() }
      } else { this.contents() }
      if (this.pending) Text(tr('loading')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(this.quotedInk)
      if (this.unavailable) {
        Button(tr('retry'), { type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL })
          .fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(this.primaryInk).backgroundColor(Color.Transparent)
          .onClick(() => { void this.loadOriginal(); })
      }
    }.width(this.longUserMessage ? this.ownWidth : this.fitContent ? undefined : '100%').alignItems(HorizontalAlign.Start)
  }
}
