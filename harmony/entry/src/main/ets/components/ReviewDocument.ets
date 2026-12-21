import { ConversationMarkdownCache } from '../core/Markdown';
import { rewriteMathMarkdown } from '../core/MathMarkdown';
import { indexReviewMarkdown, REVIEW_PAGE_CHARS, reviewParseFits, reviewTreeFits } from '../core/ReviewMarkdownPages';
import type { ReviewMarkdownRange } from '../core/ReviewMarkdownPages';
import { MAX_REVIEW_ASSETS, rewriteReviewMarkdownAssets } from '../core/ReviewShares';
import type { ReviewDetailBundle } from '../core/ReviewShares';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PhoneIconButton } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { planMemoryTrim } from '../core/RuntimeMemoryBudget';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeMemoryOptimizer } from '../platform/NativeMemoryOptimizer';
import { MarkdownText } from './MarkdownText';

@ComponentV2
export struct ReviewDocument {
  @Require @Param detail: ReviewDetailBundle;
  @Event onLink: (url: string) => void = () => {};
  @Local private pageIndex: number = 0;
  @Local private pageCount: number = 1;
  @Local private rich: boolean = false;
  @Local private sourceMode: boolean = false;
  @Local private rawPage: string = '';
  @Local private pageText: string = '';
  private snapshotId: string = '';
  private source: string = '';
  private ranges: ReviewMarkdownRange[] = [];
  private documents: ConversationMarkdownCache = new ConversationMarkdownCache();
  private detachMemoryTrim: (() => void) | undefined = undefined;

  aboutToAppear(): void {
    this.detailChanged();
    if (!this.detachMemoryTrim) {
      this.detachMemoryTrim = nativeMemoryOptimizer.addTrimListener((level: number): void => {
        const plan = planMemoryTrim(level, nativeEnvironment.activePaneCount, true);
        this.documents.trimToBudget(plan.markdownDocMaxEntries, plan.markdownDocMaxChars);
      });
    }
  }

  aboutToDisappear(): void {
    if (this.detachMemoryTrim) {
      this.detachMemoryTrim();
      this.detachMemoryTrim = undefined;
    }
  }

  @Monitor('detail') private detailChanged(): void {
    const review = this.detail.review, changedShare = review.id !== this.snapshotId;
    if (changedShare) this.sourceMode = false;
    if (!this.ranges.length || changedShare || this.source !== review.markdown) {
      this.snapshotId = review.id;
      this.source = review.markdown;
      this.ranges = indexReviewMarkdown(this.source);
      this.documents.clear();
      this.pageCount = this.ranges.length;
      this.pageIndex = changedShare ? 0 : Math.min(this.pageIndex, this.pageCount - 1);
    }
    this.showPage();
  }

  private selectPage(index: number): void {
    const next = Math.max(0, Math.min(index, this.pageCount - 1));
    if (next === this.pageIndex) return;
    this.pageIndex = next;
    this.showPage();
  }

  private showPage(): void {
    const range = this.ranges[this.pageIndex], raw = this.source.slice(range.start, range.end);
    if (range.rich && this.detail.assets.length <= MAX_REVIEW_ASSETS &&
      !this.detail.assets.some(asset => asset.filename.length > REVIEW_PAGE_CHARS || asset.original_ref.length > REVIEW_PAGE_CHARS)) {
      const input = range.header + raw;
      if (reviewParseFits(input)) {
        const mapped = rewriteReviewMarkdownAssets(input, this.detail.assets);
        if (reviewParseFits(mapped)) {
          // MarkdownText uses the same math preprocessing and cache; the checked projection is the one it renders.
          const prepared = rewriteMathMarkdown(mapped);
          if (reviewParseFits(prepared) && reviewTreeFits(this.documents.parse(prepared))) {
            this.pageText = mapped;
            this.rich = true;
            this.rawPage = raw;
            return;
          }
        }
      }
    }
    this.rawPage = raw;
    this.pageText = '';
    this.rich = false;
    this.sourceMode = false;
  }

  private pageLabel(index: number): string {
    return tr('w44c_review_page').replace('{page}', String(index + 1)).replace('{total}', String(this.pageCount));
  }

  @Builder navigation() {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Center, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      if (this.pageCount > 2) {
        Button('1').attributeModifier(ButtonStyles.secondary)
          .accessibilityText(this.pageLabel(0)).enabled(this.pageIndex > 0)
          .onClick(() => this.selectPage(0)).id('review_center.doc.first')
      }
      PhoneIconButton({ symbol: Symbols.collapse, label: tr('decision_previous'), active: this.pageIndex > 0,
        identity: 'review_center.doc.previous', action: () => this.selectPage(this.pageIndex - 1) })
      Text(String(this.pageIndex + 1) + ' / ' + String(this.pageCount))
        .fontSize(Tokens.typeSize('caption', nativeEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS }).accessibilityText(this.pageLabel(this.pageIndex))
      PhoneIconButton({ symbol: Symbols.expand, label: tr('decision_next'), active: this.pageIndex + 1 < this.pageCount,
        identity: 'review_center.doc.next', action: () => this.selectPage(this.pageIndex + 1) })
      if (this.pageCount > 2) {
        Button(String(this.pageCount)).attributeModifier(ButtonStyles.secondary)
          .accessibilityText(this.pageLabel(this.pageCount - 1)).enabled(this.pageIndex + 1 < this.pageCount)
          .onClick(() => this.selectPage(this.pageCount - 1)).id('review_center.doc.last')
      }
    }.width('100%')
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      if (this.pageCount > 1) { this.navigation() }
      if (this.rich && !this.sourceMode) {
        MarkdownText({ text: this.pageText, chatReply: true, documents: this.documents, onLink: this.onLink })
      } else {
        Text(this.rawPage)
          .width('100%').fontSize(Tokens.typeSize('bodyUi', nativeEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).wordBreak(WordBreak.BREAK_WORD).copyOption(CopyOptions.LocalDevice).enableDataDetector(false)
      }
      if (this.rich) {
        Button(tr(this.sourceMode ? 'preview' : 'reply_translate_show_original')).attributeModifier(ButtonStyles.quiet)
          .onClick(() => { this.sourceMode = !this.sourceMode; }).id('review_center.doc.source')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
}
