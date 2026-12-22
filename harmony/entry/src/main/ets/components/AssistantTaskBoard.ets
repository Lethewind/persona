import { Symbols } from '../design/Symbols';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { TaskTrayRow } from '../models/AssistantTrays';
import { tr } from '../design/Strings';
import { NeedsYouTimePart, NeedsYouTimeTone } from '../core/NeedsYouTime';

@Builder
function boardMark(row: TaskTrayRow) {
  Stack({alignContent:Alignment.Center}) {
    if (row.bucket==='failed' || row.bucket==='done' || row.bucket==='unread') {
      SymbolGlyph(row.bucket==='failed' ? $r('sys.symbol.exclamationmark_circle_fill') : $r('sys.symbol.checkmark_circle_fill'))
        .fontSize('13vp').fontColor([row.bucket==='failed' ? Colors.danger : row.bucket==='done' ? Colors.secondary : Colors.positive])
    } else {
      Circle().width(9).height(9).fill(row.bucket==='needs' ? Colors.needsMark : row.bucket==='working' ? Colors.workingMark : Colors.tertiary)
    }
  }.width(16).accessibilityLevel('no')
}

@Builder
export function boardRowContent(row: TaskTrayRow, environment: NativeEnvironment,
  time: () => NeedsYouTimePart, tint: (tone: NeedsYouTimeTone) => ResourceColor) {
  Row({space:12}) {
    boardMark(row)
    Column({space:2}) {
      Text(row.title).fontColor(Colors.ink)
        .fontSize(Tokens.typeSize('bodyUi', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      Row({space:5}) {
        if (row.kind==='agent') SymbolGlyph(Symbols.agents).fontSize('13vp').fontColor([Colors.secondary])
        Text(row.note).fontColor(Colors.secondary)
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      }.constraintSize({minHeight:14})
      if (time().text) {
        Text(time().text)
          .fontSize(Tokens.typeSize('label', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(tint(time().tone))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
    }.alignItems(HorizontalAlign.Start).layoutWeight(1)
    SymbolGlyph(Symbols.expand).fontSize('11vp').fontColor([Colors.tertiary])
  }.width('100%').padding({left:20,right:20,top:14,bottom:14}).constraintSize({minHeight:row.note ? 67.5 : 66})
}

@ComponentV2
export struct AssistantTaskBoard {
  @Require @Param boardRows: TaskTrayRow[];
  @Param boardBucketFilter: string = '';
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Event timeKey: (row: TaskTrayRow) => string = (_row: TaskTrayRow): string => '';
  @BuilderParam closeButton: () => void;
  @BuilderParam rowButton: (bucket: string, row: TaskTrayRow) => void;

  private boardSectionTitle(bucket: string): string {
    return tr(bucket==='needs' ? 'needs_you' : bucket==='working' ? 'working' : bucket==='failed' ? 'tray_did_not_start' :
      bucket==='done' ? 'done' : bucket==='unread' ? 'agent_task_state_unread' : 'todo_state_followup');
  }

  private boardBucketsOrder(): string[] {
    if (this.boardBucketFilter === 'progress' && this.boardRows.some((row: TaskTrayRow) => row.bucket === 'working')) {
      return ['working'];
    }
    return ['needs', 'working', 'unread', 'followup', 'done', 'failed'];
  }

  @Builder taskBoard() {
    Column() {
      Row().width(36).height(5).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.tertiary).margin({top:5,bottom:6}).accessibilityLevel('no')
      Stack({alignContent:Alignment.Center}) {
        Text(tr('task'))
          .fontSize(Tokens.typeSize('navTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
        Row() {
          this.closeButton()
          Blank()
        }.width('100%')
      }.width('100%').constraintSize({minHeight:56}).padding({left:20,right:20,top:8,bottom:8})
      if (!this.boardRows.length) {
        Blank()
        Text(tr('tray_empty_tasks'))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
        Text(tr('tray_empty_tasks_detail'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).textAlign(TextAlign.Center).padding(12)
        Blank()
      } else {
        Scroll() {
          Column({space:18}) {
            ForEach(this.boardBucketsOrder(),(bucket:string) => {
              if (this.boardRows.some((row:TaskTrayRow) => row.bucket===bucket)) {
                Column() {
                  Text(this.boardSectionTitle(bucket)+' · '+this.boardRows.filter((row:TaskTrayRow) => row.bucket===bucket).length)
                    .fontSize(Tokens.typeSize('sectionHeader', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('sectionHeader'))
                    .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontWeight(FontWeight.Medium).fontColor(Colors.secondary)
                    .padding({left:20,top:12,bottom:10}).constraintSize({minHeight:40}).id('tasks-board.section.'+bucket)
                  Column() {
                    ForEach(this.boardRows.filter((row:TaskTrayRow) => row.bucket===bucket),(row:TaskTrayRow,index:number) => {
                      if (index>0) Divider().strokeWidth(0.5).color(Colors.divider).margin({left:48})
                      this.rowButton(bucket, row)
                    }, (row: TaskTrayRow, index: number): string => String(index) + ':' + row.key() + ':' +
                      row.title + ':' + row.note + ':' + row.status + this.timeKey(row))
                  }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusCard).clip(true)
                }.width('100%').alignItems(HorizontalAlign.Start)
              }
            },(bucket:string) => bucket)
          }.width('100%').padding({left:16,right:16,bottom:24})
        }.layoutWeight(1).width('100%').align(Alignment.Top)
      }
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('tasks-board')
  }

  build() {
    this.taskBoard()
  }
}
