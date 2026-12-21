import { Tokens } from '../../design/Tokens';

interface CardTodoRow {
  id: string;
  title: string;
  done: boolean;
  urgent: boolean;
  dueLabel: string;
}

const cardStorage: LocalStorage = LocalStorage.getShared();

function parseCardTodos(raw: string, limit: number): CardTodoRow[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const arr = parsed as Object[];
    const out: CardTodoRow[] = [];
    for (let i = 0; i < arr.length && out.length < limit; i++) {
      const entry = arr[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const rec = entry as Record<string, Object>;
      const id = typeof rec['id'] === 'string' ? rec['id'].trim() : '';
      const title = typeof rec['title'] === 'string' ? rec['title'].trim() : '';
      if (!id || !title) continue;
      out.push({
        id: id,
        title: title,
        done: rec['done'] === true,
        urgent: rec['urgent'] === true,
        dueLabel: typeof rec['dueLabel'] === 'string' ? rec['dueLabel'] : ''
      });
    }
    return out;
  } catch (_) {
    return [];
  }
}

@Entry(cardStorage)
@Component
struct TodosInteractiveWidget {
  @LocalStorageProp('todosJson') todosJson: string = '[]';
  @LocalStorageProp('openTodos') openTodos: number = 0;
  @LocalStorageProp('pendingToggleCount') pendingToggleCount: number = 0;
  @LocalStorageProp('demoMode') demoMode: boolean = false;
  @LocalStorageProp('dimension') dimension: string = '2*4';
  @LocalStorageProp('profileId') profileId: string = '';
  @LocalStorageProp('managerId') managerId: string = '';
  @LocalStorageProp('nextMeetingId') nextMeetingId: string = '';
  @LocalStorageProp('nextMeetingPhase') nextMeetingPhase: string = 'none';
  @LocalStorageProp('nextMeetingTitle') nextMeetingTitle: string = '';
  @LocalStorageProp('nextMeetingProvider') nextMeetingProvider: string = '';
  @LocalStorageProp('nextMeetingAutoJoin') nextMeetingAutoJoin: boolean = false;
  @LocalStorageProp('nextMeetingRedacted') nextMeetingRedacted: boolean = false;
  @LocalStorageProp('nextMeetingCountdown') nextMeetingCountdown: string = '';

  private hasMeeting(): boolean {
    return this.nextMeetingPhase !== 'none';
  }

  private isLarge(): boolean {
    return this.dimension === '4*4';
  }

  private visibleRows(): CardTodoRow[] {
    const limit = this.isLarge()
      ? (this.hasMeeting() ? 4 : 5)
      : (this.hasMeeting() ? 1 : 2);
    return parseCardTodos(this.todosJson, limit);
  }

  private openNextMeeting(): void {
    const params: Record<string, Object> = {};
    params['personaWidgetDest'] = 'meetings';
    if (this.nextMeetingId) {
      params['meetingId'] = this.nextMeetingId;
      if (this.profileId) params['profile'] = this.profileId;
      if (this.managerId) params['manager'] = this.managerId;
    }
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: params
    });
  }

  private toggleTodo(todoId: string): void {
    if (!todoId) return;
    postCardAction(this, {
      action: 'message',
      params: {
        op: 'toggle_todo',
        todoId: todoId
      }
    });
  }

  private openTodo(todoId: string): void {
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: {
        personaWidgetDest: 'todos',
        personaTodoId: todoId
      }
    });
  }

  private openAllTodos(openMeeting: boolean = false): void {
    if (openMeeting) {
      this.openNextMeeting();
      return;
    }
    postCardAction(this, {
      action: 'router',
      abilityName: 'EntryAbility',
      params: {
        personaWidgetDest: 'todos'
      }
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

  @Builder headerBar() {
    Row({ space: 8 }) {
      Row({ space: 6 }) {
        SymbolGlyph($r('sys.symbol.list_checkmark'))
          .fontSize('15vp')
          .fontColor([$r('app.color.persona_needs')])
        // ArkUI Form cards do not support Text.minFontScale/maxFontScale (11706006); vp sizes keep widget bounds fixed.
        Text($r('app.string.widget_todos_title'))
          .fontSize(Tokens.cappedFontVp('caption', 1, false))
          .fontWeight(FontWeight.Bold)
          .fontColor($r('app.color.persona_ink'))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(String(this.openTodos))
          .fontSize(Tokens.cappedFontVp('badge', 1, true))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Bold)
          .fontColor($r('app.color.persona_needs'))
          .maxLines(1)
          .padding({ left: 6, right: 6, top: 2, bottom: 2 })
          .borderRadius(999)
          .backgroundColor($r('app.color.persona_needs_wash'))
        if (this.pendingToggleCount > 0) {
          Row({ space: 3 }) {
            Text(String(this.pendingToggleCount))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_working'))
              .maxLines(1)
            Text($r('app.string.widget_todos_pending_sync'))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Medium)
              .fontColor($r('app.color.persona_working'))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          .padding({ left: 6, right: 6, top: 2, bottom: 2 })
          .borderRadius(999)
          .backgroundColor($r('app.color.persona_working_wash'))
          .accessibilityText($r('app.string.widget_todos_pending_sync'))
        }
      }
      .layoutWeight(1)
      .constraintSize({ minHeight: 44 })
      .alignItems(VerticalAlign.Center)
      .onClick(() => this.openAllTodos())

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
  }

  @Builder todoItemRow(item: CardTodoRow) {
    Row({ space: 8 }) {
      Button({ type: ButtonType.Circle }) {
        SymbolGlyph(item.done ? $r('sys.symbol.checkmark_circle_fill') : $r('sys.symbol.circle'))
          .fontSize('18vp')
          .fontColor([item.done ? $r('app.color.persona_positive') : (item.urgent ? $r('app.color.persona_needs') : $r('app.color.persona_secondary'))])
      }
      .width(44)
      .height(44)
      .backgroundColor(Color.Transparent)
      .accessibilityText($r('app.string.widget_todos_toggle_a11y'))
      .onClick(() => this.toggleTodo(item.id))

      Column({ space: 2 }) {
        Text(item.title)
          .fontSize(Tokens.cappedFontVp('caption', 1, true))
          .fontWeight(FontWeight.Medium)
          .fontColor(item.done ? $r('app.color.persona_secondary') : $r('app.color.persona_ink'))
          .decoration({ type: item.done ? TextDecorationType.LineThrough : TextDecorationType.None })
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
        if (item.urgent || item.dueLabel === 'today' || item.dueLabel === 'overdue') {
          Text(item.urgent ? $r('app.string.widget_todos_urgent_badge') : $r('app.string.widget_todos_today_badge'))
            .fontSize(Tokens.cappedFontVp('badge', 1, true))
            .fontWeight(FontWeight.Medium)
            .fontColor(item.urgent ? $r('app.color.persona_needs') : $r('app.color.persona_working'))
            .maxLines(1)
        }
      }
      .layoutWeight(1)
      .constraintSize({ minHeight: 44 })
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Start)
      .onClick(() => this.openTodo(item.id))
    }
    .width('100%')
    .padding({ left: 2, right: 8 })
    .borderRadius(12)
    .backgroundColor($r('app.color.persona_grouped'))
    .alignItems(VerticalAlign.Center)
  }

  build() {
    Column({ space: 6 }) {
      this.headerBar()

      if (this.hasMeeting()) {
        Row({ space: 6 }) {
          Text(this.nextMeetingPhase === 'live' ? $r('app.string.widget_meeting_live') : (this.nextMeetingCountdown || $r('app.string.widget_meeting_join')))
            .fontSize(Tokens.cappedFontVp('badge', 1, true))
            .fontWeight(FontWeight.Bold)
            .fontColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_positive') : $r('app.color.persona_ai'))
            .padding({ left: 6, right: 6, top: 2, bottom: 2 })
            .borderRadius(999)
            .backgroundColor(this.nextMeetingPhase === 'live' ? $r('app.color.persona_working_wash') : $r('app.color.persona_ai_wash'))
            .maxLines(1)
          Text(this.nextMeetingRedacted || !this.nextMeetingTitle ? $r('app.string.widget_meeting_redacted') : this.nextMeetingTitle)
            .fontSize(Tokens.cappedFontVp('caption', 1, true))
            .fontWeight(FontWeight.Medium)
            .fontColor($r('app.color.persona_ink'))
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (this.nextMeetingId.length > 0) {
            Text($r('app.string.widget_meeting_join'))
              .fontSize(Tokens.cappedFontVp('badge', 1, true))
              .fontWeight(FontWeight.Bold)
              .fontColor($r('app.color.persona_ai'))
              .maxLines(1)
          }
        }
        .width('100%')
        .constraintSize({ minHeight: 44 })
        .padding({ left: 10, right: 10 })
        .borderRadius(12)
        .backgroundColor($r('app.color.persona_ai_wash'))
        .alignItems(VerticalAlign.Center)
        .onClick(() => this.openAllTodos(true))
      }

      if (this.visibleRows().length === 0) {
        Column() {
          Text($r('app.string.widget_todos_empty'))
            .fontSize(Tokens.cappedFontVp('caption', 1, true))
            .fontColor($r('app.color.persona_secondary'))
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .alignItems(HorizontalAlign.Center)
      } else {
        Column({ space: 6 }) {
          ForEach(this.visibleRows(), (item: CardTodoRow) => {
            this.todoItemRow(item)
          }, (item: CardTodoRow) => item.id + ':' + (item.done ? '1' : '0'))
        }
        .width('100%')
        .layoutWeight(1)
      }
    }
    .width('100%')
    .height('100%')
    .padding(12)
    .backgroundColor($r('app.color.persona_surface'))
    .borderRadius(20)
    .border({ width: 0.5, color: $r('app.color.persona_hairline_glass'), radius: 20 })
  }
}
