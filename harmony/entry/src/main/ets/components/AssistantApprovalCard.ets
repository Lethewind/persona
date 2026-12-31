import { ContentItemV2 } from '@kit.ArkUI';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { AgentDecisionQueue, AgentDecisionCard } from '../models/AgentDecisionQueue';
import { InteractionDecisionForm } from './InteractionDecisionForm';
import { OutboundSenderPicker } from './OutboundSenderPicker';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { supportsSecondOpinion } from '../core/CrossModelReview';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Haptics } from '../platform/Haptics';
import { CardDetailsFormat } from './CardDetailsSheet';
import { Disclosure } from './Disclosure';
import type { CardActionState, ReplyDraftCardActions, WriteBackCardActions } from '../core/CardActions';
import {
  foldCardText,
  outwardSafeMarkdown,
  resolveReplyDraftCardActions,
  resolveWriteBackCardActions
} from '../core/CardActions';
import { SupersededInfo } from '../core/AssistantCardText';
import { ClientModel } from '../models/ClientModel';
import { deviceFeatures } from '../models/DeviceFeatures';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { resolveConversationSubtaskRoute } from '../core/ConversationSubtaskRoute';
import { TaskTrayRow } from '../models/AssistantTrays';
import { decodeDirectStartReceipt, dispatchBindingLabel, receiptDispatchLink } from '../core/AssistantDispatch';
import { DecisionPager } from '../models/DecisionPager';
import { Decision, ResourceRow, Wire } from '../models/Wire';
import { MarkdownText } from './MarkdownText';
import { Tokens } from '../design/Tokens';
import { plainPreview } from '../core/AgentRowPreview';
import { Colors } from '../design/Colors';
import { projectCarryoverTask } from '../core/PinnedProgressModel';
import { tr } from '../design/Strings';
import {
  projectAssistantReceipt,
  AssistantReceiptProjection,
  AssistantReceiptCriterion
} from '../models/AssistantReceipt';
import { fastTextHash } from '../core/StreamMarkdown';
import type { ProgressAgentMeta, ProgressMachineInfo } from '../core/ProgressAgentMeta';
import { firstValidIsoTimestamp, resolveProgressAgentMeta } from '../core/ProgressAgentMeta';
import { DispatchBindingLine, dispatchSession, dispatchTodo } from './AssistantPlanCard';
import {
  HandoffAgentAvatar,
  HandoffAgentMetaStrip,
  lookupProgressMachine,
  progressActivityTimeStrings
} from './HandoffAgentVisuals';
import { decisionHashFor } from './AssistantTrayPanel';
import type { CarryoverTaskSummary } from '../core/PinnedProgressModel';

export class TaskQuestionRow {
  readonly todoId:string;
  readonly title:string;
  readonly agent:ResourceRow;
  readonly card:AgentDecisionCard;
  readonly at:number;
  constructor(todoId:string,title:string,agent:ResourceRow,card:AgentDecisionCard,at:number) {
    this.todoId=todoId; this.title=title; this.agent=agent; this.card=card; this.at=at;
  }
}

export function taskQuestionRows(feed: AssistantFeedModel, model: ClientModel, requests: AgentDecisionQueue): TaskQuestionRow[] {
  const questions:TaskQuestionRow[]=[];
  if (!feed.todosReady || feed.owner!==model.profile.manager) return questions;
  const openCards=requests.cards.filter((card:AgentDecisionCard): boolean =>
    !card.supervisorHeld && card.owner===model && card.manager===feed.owner);
  if (!openCards.length) return questions;
  const cardsBySession=new Map<string,AgentDecisionCard[]>();
  for (const card of openCards) {
    const key=card.machine+'\0'+card.session;
    const list=cardsBySession.get(key);
    if (list) list.push(card);
    else cardsBySession.set(key,[card]);
  }
  const tasks=feed.todos.filter((todo:Record<string,Object>): boolean =>
    Wire.text(todo,'origin')===feed.conversationId && Wire.text(todo,'manager',feed.owner)===feed.owner);
  tasks.sort((a:Record<string,Object>,b:Record<string,Object>): number =>
    (Date.parse(Wire.text(b,'created_at')) || 0) - (Date.parse(Wire.text(a,'created_at')) || 0));
  let sessionIndex:Map<string,ResourceRow>|undefined=undefined;
  for (const todo of tasks) {
    const todoId=Wire.text(todo,'id');
    if (!todoId) continue;
    // Each supervising task gets its own turn in the queue. Repeated links inside one task do not.
    const seen=new Set<string>();
    for (const agent of Wire.rows(todo,'agents')) {
      if (Wire.text(agent,'released_at') || Wire.text(agent,'dismissed_at')) continue;
      const machine=Wire.text(agent,'machine_id'), session=Wire.text(agent,'session_id');
      const agentKey=machine+'\0'+session;
      const matchingCards=cardsBySession.get(agentKey);
      if (!matchingCards || !matchingCards.length) continue;
      if (!sessionIndex) {
        sessionIndex=new Map<string,ResourceRow>();
        for (const candidate of model.sessions) {
          if (candidate.manager===feed.owner && (!candidate.group || candidate.group===model.profile.id)) {
            const candidateKey=candidate.machine+'\0'+(candidate.session || candidate.id);
            if (!sessionIndex.has(candidateKey)) sessionIndex.set(candidateKey,candidate);
          }
        }
      }
      const row=sessionIndex.get(agentKey);
      if (!row || model.directoryOwnerFor(row)!==model) continue;
      for (const card of matchingCards) {
        if (seen.has(card.key)) continue;
        seen.add(card.key);
        questions.push(new TaskQuestionRow(todoId,Wire.text(todo,'title'),row,card,card.since));
      }
    }
  }
  return questions.sort((a:TaskQuestionRow,b:TaskQuestionRow): number => a.at-b.at);
}

@Builder
export function summaryEntryContent(environment: NativeEnvironment, selected: () => boolean,
  count: () => number | null, needsLook: () => boolean) {
  Row({ space: 6 }) {
    Circle()
      .width(7.5)
      .height(7.5)
      .fill(selected() ? Colors.onAction : (count() !== null ? Colors.ai : Colors.secondary))
      .opacity(selected() || count() !== null ? 1 : 0.45)
      .accessibilityLevel('no')
    Text(tr('summary_entry_title'))
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(FontWeight.Medium)
      .fontColor(selected()
        ? Colors.onAction
        : (count() !== null || needsLook() ? Colors.ink : Colors.secondary))
    if (count() !== null) {
      Text(String(count()!))
        .fontSize(Tokens.typeSize('badge', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('badge'))
        .maxFontScale(Tokens.typeMaxScale('badge'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Bold)
        .fontColor(selected() ? Colors.onAction : Colors.ai)
        .padding({ left: 6, right: 6, top: 1, bottom: 1 })
        .borderRadius(Tokens.radiusCapsule)
        .backgroundColor(selected() ? Colors.onActionWash : Colors.pressOverlay)
    }
    if (needsLook()) {
      Circle()
        .width(6)
        .height(6)
        .fill(selected() ? Colors.onAction : Colors.link)
        .accessibilityLevel('no')
        .id('chat.tasks.summary.new')
    }
  }
}

export function receiptAgents(todo: Record<string, Object>): Record<string, Object>[] {
  return Wire.rows(todo, 'agents').filter((agent: Record<string, Object>): boolean =>
    !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at'));
}

export function receiptAgentContent(model: ClientModel, row: ResourceRow | undefined, agent: Record<string, Object>): ContentItemV2 {
  const name = Wire.text(agent, 'agent');
  if (!row) return new ContentItemV2({ primaryText: name, secondaryText: name });
  const machine = row.machine ? model.machineName(row.machine) || row.machine : '';
  const detail: string[] = [];
  const place = [machine, row.path].filter((value: string): boolean => !!value).join(' · ');
  if (place) detail.push(place);
  if (row.detail) detail.push(row.detail);
  const plan = Wire.object(row.data(), 'plan');
  const total = Wire.number(plan, 'total'), done = Wire.number(plan, 'done');
  if (total > 0 && done >= 0) detail.push(tr('assistant_feed_progress') + ' ' + String(done) + '/' + String(total));
  return new ContentItemV2({ primaryText: row.title || row.session, secondaryText: detail.join(' · ') || name || machine });
}

@Builder
export function decisionArrow(next: boolean, canMoveDecision: (forward: boolean) => boolean,
  metric: (points: number) => number, environment: NativeEnvironment) {
  Stack() {
    PhoneOutlineIcon({name:'decisionChevron',color:canMoveDecision(next) ? Colors.ink :
      (Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.decision_pager_disabled') : Colors.secondary)})
      .rotate({angle:next ? -90 : 90}).scale({x:Math.min(environment.fontScale,Tokens.interfaceScaleFor(13)),
        y:Math.min(environment.fontScale,Tokens.interfaceScaleFor(13))})
  }.width(metric(28)).height(metric(28))
    .backgroundColor(Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.decision_header_chip') : Colors.control)
    .borderRadius(metric(28)/2)
}

@Builder
export function decisionEntry(shown: () => boolean, count: () => number, arrived: () => number, environment: NativeEnvironment) {
  Row({space:6}) {
    Circle().width(7.5).height(7.5).fill(shown() ? Colors.onAction : Colors.needsMark).accessibilityLevel('no')
    Text(tr('decision_to_decide'))
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(FontWeight.Medium)
      .fontColor(shown() ? Colors.onAction : Colors.ink)
    Text(String(count()))
      .fontSize(Tokens.typeSize('badge', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('badge'))
      .maxFontScale(Tokens.typeMaxScale('badge'))
      .fontFeature(Tokens.tabularNumerals)
      .fontWeight(FontWeight.Bold)
      .fontColor(shown() ? Colors.onAction : Colors.needs)
      .padding({left:6,right:6,top:1,bottom:1}).borderRadius(Tokens.radiusCapsule)
      .backgroundColor(shown() ? Colors.onActionWash : Colors.accentWell)
    SymbolGlyph(shown() ? Symbols.down : Symbols.up).fontSize('11vp').fontColor([shown() ? Colors.onAction : Colors.needs])
    if (arrived()>0) Text('+'+String(arrived()))
      .fontSize(Tokens.typeSize('badge', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('badge'))
      .maxFontScale(Tokens.typeMaxScale('badge'))
      .fontFeature(Tokens.tabularNumerals)
      .fontWeight(FontWeight.Medium).fontColor(shown() ? Colors.onAction : Colors.needs)
  }
}

@ComponentV2
export struct AssistantApprovalCard {
  @Require @Param model: ClientModel;
  @Require @Param requests: AgentDecisionQueue;
  @Require @Param decisionPager: DecisionPager;
  @Require @Param decisionIds: string[];
  @Require @Param shownDecisions: Decision[];
  @Require @Param scope: string;
  @Param supervised: TaskQuestionRow | undefined = undefined;
  @Param actionBarHeight: number = 28;
  @Param dockRoom: number = 400;
  @Param composerHeight: number = 0;
  @Param mainDockSpace:number = -1;
  @Local private measuredDockHeight: number = 0;
  @Local private pagerHeight: number = 28;
  @Local private dragHeight: number = -1;
  private dragStart: number = 0;
  @Local private dragCard: string = '';
  @Local environment: NativeEnvironment = nativeEnvironment;
  @BuilderParam arrowButton: (next: boolean) => void;
  @Event adjustHeight: (up: boolean, low: number, span: number, measured: number) => void = (): void => {};
  @Event moveDecision: (offset: number) => void = (_offset: number): void => {};
  @Event decisionVisible: (request: Decision, scope: string) => boolean = (): boolean => false;
  @Event openQuestionSource: (row: TaskQuestionRow, scope: string) => void = (): void => {};
  @Event onLink: (address: string) => void = (): void => {};
  @Event onScopedLink: (address: string, manager: string) => void = (): void => {};

  private measuredMainPlanRoom():number {
    if (this.mainDockSpace<0 || this.shownDecisions[0]?.kind!=='plan') return 0;
    // The action strip sits below the card. Using its rendered bottom here made
    // its line limit follow the preceding layout when the outer scroll viewport resized.
    const below = this.actionBarHeight + Tokens.page + 2 * Tokens.fine;
    const free = Math.max(44,this.mainDockSpace-below-Tokens.gap-(Tokens.gap+1));
    if (this.dockRoom < 680) {
      if (this.environment && this.environment.fontScale >= 1.30) return free;
      return Math.min(free, Math.min(Math.round(this.dockRoom * 0.44), Math.max(180, free - 156)));
    }
    return Math.min(free,Math.max(this.dockRoom/2,free-72));
  }
  private dockHeightLimit():number {
    // The navigation bar sits outside this pane. Leave the other footer controls, list floor,
    // and a strip of conversation visible as the keyboard and the real window change size.
    const rest=Math.max(0,this.composerHeight)+this.actionBarHeight+20+Tokens.gap*3;
    const free=Math.max(44,this.dockRoom-rest-Tokens.gap-1);
    const compactCap = this.dockRoom < 680
      ? ((this.environment && this.environment.fontScale >= 1.30) ? free : Math.min(Math.round(this.dockRoom * 0.44), Math.max(180, free - 156)))
      : Math.max(this.dockRoom / 2, free - 72);
    const fallback=this.environment.keyboardHeightPx>0 ? free : Math.min(free,compactCap);
    if (this.environment.keyboardHeightPx>0) return fallback;
    if (deviceFeatures.boundTo(this.model) && deviceFeatures.voiceActive) return Math.min(free,Math.max(44,this.dockRoom/2));
    const tallest=this.tallestDock(), shortest=Math.min(150,tallest);
    if (this.dragCard===this.shownDecisions[0]?.id && this.dragHeight>=0) return Math.max(shortest,Math.min(tallest,this.dragHeight));
    const share=this.model.questionCardHeightShare;
    return share<0 ? this.measuredMainPlanRoom() || fallback : shortest+share*(tallest-shortest);
  }
  private tallestDock():number {
    const rest=Math.max(0,this.composerHeight)+this.actionBarHeight+20+Tokens.gap*3;
    return Math.max(44,this.dockRoom-rest-Tokens.gap-1-24);
  }
  private resizeCard(request:Decision,progress:string,delta:number):void {
    if (this.shownDecisions[0]?.id!==request.id || this.environment.keyboardHeightPx>0) return;
    if (progress==='toggle') {
      this.model.setQuestionCardHeight(this.model.questionCardHeightShare===1 ? -1 : 1).catch((): void => {});
      return;
    }
    const top=this.tallestDock(),low=Math.min(150,top),span=top-low;
    if (progress==='up' || progress==='down') {
      this.adjustHeight(progress === 'up', low, span, this.measuredDockHeight);
      return;
    }
    if (progress==='begin') { this.dragStart=this.measuredDockHeight;this.dragCard=request.id; }
    if (this.dragCard!==request.id) return;
    if (progress==='cancel') { this.dragCard='';this.dragHeight=-1;return; }
    this.dragHeight=Math.max(low,Math.min(top,this.dragStart-delta));
    if (progress==='end') {
      const chosen=span>0 ? (this.dragHeight-low)/span : 1;
      this.model.setQuestionCardHeight(chosen).catch((): void => {});this.dragCard='';this.dragHeight=-1;
    }
  }
  @Computed get dockCardLimit():number {
    return Math.max(44,this.dockHeightLimit()-(this.decisionIds.length>1 ? this.pagerHeight+4 : 0));
  }

  @Builder decisionNavigation() {
    Row({space:8}) {
      Text(String(this.decisionPager.position(this.decisionIds)+1)+' / '+String(this.decisionIds.length))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary).id('chat.decisions.position')
      Blank().layoutWeight(1)
      this.arrowButton(false)
      this.arrowButton(true)
    }.width('100%').padding({left:4,right:4}).onAreaChange((_before:Area,area:Area):void => {
      const h=Number(area.height);if (h>0 && Math.abs(h-this.pagerHeight)>0.5) this.pagerHeight=h;
    })
  }

  // The key owns the request revision. Read the live row again if a queue refresh
  // replaces a supervising task without changing the request or its draft.
  @Builder questionCard(request: Decision, scope: string) {
    Column() {
      InteractionDecisionForm({
        model: this.model, request: this.shownDecisions[0] || request, taskAgent: this.supervised?.agent,
        taskCard: this.supervised?.card, taskQueue: this.supervised ? this.requests : undefined,
        docked: true, dockSource: this.supervised?.title || '', draft: this.decisionPager.draft(this.shownDecisions[0] || request),
        draftSession: scope, heightLimit: this.dockCardLimit,
        resizeDock: this.environment.keyboardHeightPx === 0 && this.dockRoom > 0 &&
          !(deviceFeatures.boundTo(this.model) && deviceFeatures.voiceActive),
        onDockResize: (phase: string, delta: number): void => this.resizeCard(request, phase, delta),
        admission: (): boolean => this.decisionVisible(request, scope),
        onDockFold: (): void => { if (this.decisionVisible(request, scope)) this.decisionPager.fold(this.decisionIds); },
        onLater: (): void => { if (this.decisionVisible(request, scope)) this.decisionPager.fold(this.decisionIds); },
        onViewTask: (): void => { if (this.supervised && this.decisionVisible(request, scope)) this.openQuestionSource(this.supervised, scope); },
        onLink: (address: string): void => {
          if (this.decisionVisible(request, scope)) this.onLink(address);
        },
        onScopedLink: (address: string, manager: string): void => {
          if (this.decisionVisible(request, scope)) this.onScopedLink(address, manager || this.supervised?.card.manager || '');
        }
      })
    }.width('100%').id('chat.tasks.question.'+request.id)
      .onAreaChange((_before:Area,area:Area):void => {
        const h=Number(area.height)+(this.decisionIds.length>1 ? this.pagerHeight+4 : 0);
        if (h>0 && Math.abs(this.measuredDockHeight-h)>0.5) this.measuredDockHeight=h;
      }).parallelGesture(PanGesture({fingers:1,direction:PanDirection.Horizontal,distance:24}).onActionEnd((event:GestureEvent): void => {
        if (Math.abs(event.offsetX)>66 && Math.abs(event.offsetX)>2*Math.abs(event.offsetY)) this.moveDecision(event.offsetX<0 ? 1 : -1);
      }))
  }

  build() {
    Column({ space: Tokens.fine }) {
      if (this.shownDecisions.length && this.decisionIds.length > 1) this.decisionNavigation()
      ForEach(this.shownDecisions, (request: Decision): void => {
        this.questionCard(request, this.scope)
      }, (request: Decision): string => this.scope + ':' + request.machine + ':' + request.session + ':' + request.id + ':' + request.revision + ':' +
        (request.status === 'resolved' ? 'resolved' : 'active') + ':' + fastTextHash(request.raw))
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
}

export interface DirectStartPresentation {
  readonly title: string;
  readonly binding: string;
  readonly state: string;
  readonly status: string;
  readonly destination?: ResourceRow;
  readonly meta?: ProgressAgentMeta;
}

/**
 * Resolves the target ResourceRow for a conversation task/subtask tap:
 * opens the most urgent active launchable Agent session unless the task is in `user_check`
 * or has no launchable active Agent, in which case it returns the fallback to-do row.
 */
export function resolveConversationTaskTarget(
  model: ClientModel | undefined,
  feed: AssistantFeedModel | undefined,
  todoRow: ResourceRow | undefined,
  todoData?: Record<string, Object>
): ResourceRow | undefined {
  if (!todoRow) return undefined;
  if (todoRow.kind === 'session') return todoRow;
  const id = todoRow.id;
  let source: Record<string, Object> | undefined = todoData && Object.keys(todoData).length > 0 ? todoData : undefined;
  if (!source && id && feed) {
    const owned = typeof feed.todo === 'function' ? feed.todo(id) : undefined;
    if (owned && Object.keys(owned).length > 0) source = owned;
    else if (Array.isArray(feed.directoryTodos)) {
      source = feed.directoryTodos.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
    }
  }
  if (!source) {
    if (typeof todoRow.readData === 'function') source = todoRow.readData();
    else if (typeof todoRow.data === 'function') source = todoRow.data();
  }
  const owner = feed?.owner || todoRow.manager || model?.profile?.manager || '';
  const group = model?.profile?.id || todoRow.group || '';
  const route = resolveConversationSubtaskRoute({
    todo: source,
    sessions: model?.sessions || [],
    owner,
    group
  });
  if (route.kind === 'session') {
    if (route.session) return route.session;
    if (route.fallback) {
      const fb = route.fallback;
      const sessionRow = new ResourceRow(fb.sessionId, fb.title || fb.sessionId, 'session');
      sessionRow.machine = fb.machineId;
      sessionRow.session = fb.sessionId;
      sessionRow.manager = fb.manager || owner;
      sessionRow.group = fb.group || group;
      sessionRow.path = fb.cwd;
      sessionRow.raw = JSON.stringify(fb.agent);
      return sessionRow;
    }
  }
  return todoRow;
}

/**
 * Returns a copy of `entry` whose `resource` points to the resolved Agent session (or keeps `entry`
 * unchanged when the task is `user_check` or has no launchable active Agent).
 */
export function resolveTrayEntryTarget(
  model: ClientModel | undefined,
  feed: AssistantFeedModel | undefined,
  entry: TaskTrayRow
): TaskTrayRow {
  if (entry.kind !== 'todo' || !entry.resource) return entry;
  const target = resolveConversationTaskTarget(model, feed, entry.resource, entry.data);
  if (!target || target === entry.resource) return entry;
  const routed = new TaskTrayRow(entry.kind, entry.id, entry.bucket, entry.status, entry.title, entry.note, entry.data, target);
  routed.at = entry.at;
  routed.rank = entry.rank;
  routed.order = entry.order;
  routed.groupHeading = entry.groupHeading;
  routed.agentCount = entry.agentCount;
  routed.waitingForOwner = entry.waitingForOwner;
  routed.wireKey = entry.wireKey;
  routed.rootKey = entry.rootKey;
  routed.uncounted = entry.uncounted;
  routed.fresh = entry.fresh;
  return routed;
}

export function directStartPresentation(model: ClientModel, feed: AssistantFeedModel,
  item: Record<string, Object> | undefined): DirectStartPresentation | undefined {
  if (!item) return undefined;
  const receipt = decodeDirectStartReceipt(item);
  if (!receipt) return undefined;
  const todoId = receipt.todoId;
  const todo = dispatchTodo(feed, todoId);
  const link = receiptDispatchLink(todo, Wire.text(item, 'at'));
  const session = dispatchSession(model, feed, link);
  const binding = dispatchBindingLabel(receipt.binding, model.collaborationRolesEnabled, link, session?.readData(),
    model.collaborationRoleCatalog);
  const card = feed.taskCards.find((row: Record<string, Object>): boolean => Wire.text(row, 'todo_id') === todoId);
  const state = card ? Wire.text(card, 'state') : '';
  const status = state && state !== 'not_started' && state !== 'unknown' ? feedStateLabel(state)
    : link ? '' : tr('activity_starting');
  const sessionData = session ? session.readData() : undefined;
  const body = Wire.object(item, 'body');
  const plannedMachine = Wire.text(body, 'machine') || Wire.text(body, 'machine_id');
  const fallbackAt = (session || link)
    ? firstValidIsoTimestamp([
        Wire.text(todo, 'done_at'),
        Wire.text(todo, 'updated_at'),
        Wire.text(item, 'at')
      ])
    : '';
  const meta = resolveProgressAgentMeta({
    session: sessionData,
    sessionMachineId: session?.machine || '',
    sessionState: session?.state || '',
    link,
    binding: receipt.binding,
    plannedMachineId: plannedMachine,
    rolesEnabled: model.collaborationRolesEnabled === true,
    catalog: model.collaborationRoleCatalog ?? null,
    machineLookup: (id: string): ProgressMachineInfo | undefined => lookupProgressMachine(model, id),
    fallbackAt,
    hasAgent: Boolean(session || link),
    nowMs: Date.now(),
    compactTime: nativeEnvironment.isCompactSlab,
    statusHint: state || (link ? '' : 'starting'),
    timeStrings: progressActivityTimeStrings()
  });
  return {
    title: Wire.text(todo, 'title') || tr('assistant_feed_task'),
    binding, state, status,
    destination: session || feed.openTodo(todoId),
    meta
  };
}

function directStartStatusColor(state: string): ResourceColor {
  if (state === 'failed' || state === 'error' || state === 'interrupted') return Colors.danger;
  if (state === 'needs_you') return Colors.needs;
  if (state === 'done' || state === 'accepted') return Colors.positive;
  return Colors.secondary;
}

@Builder
export function directStartCard(receipt: () => DirectStartPresentation | undefined, environment: NativeEnvironment) {
  Row({ space: Tokens.spaceM }) {
    if (receipt()?.meta && receipt()!.meta!.showAvatar) {
      HandoffAgentAvatar({ meta: receipt()!.meta!, surface: Colors.surface })
    } else {
      Stack({ alignContent: Alignment.Center }) {
        SymbolGlyph(Symbols.agent)
          .fontSize('15vp').fontColor([Colors.secondary]).accessibilityLevel('no')
      }.width(28).height(28).flexShrink(0)
    }
    Column({ space: 2 }) {
      Text(receipt()?.title || '')
        .fontSize(Tokens.typeSize('cardTitle', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
        .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%')
      if (receipt()?.meta && (receipt()!.meta!.bindingChip || receipt()!.meta!.deviceName || receipt()!.meta!.timeText)) {
        HandoffAgentMetaStrip({ meta: receipt()!.meta!, compact: environment.isCompactSlab })
      } else if (receipt()?.binding) {
        DispatchBindingLine({ binding: receipt()!.binding, compact: environment.isCompactSlab })
      }
    }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    if (receipt()?.status || receipt()?.destination) {
      Row({ space: Tokens.spaceXs }) {
        if (receipt()?.status) {
          Text(receipt()!.status)
            .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(receipt()?.state === 'failed' || receipt()?.state === 'needs_you' ? FontWeight.Medium : FontWeight.Normal)
            .fontColor(directStartStatusColor(receipt()?.state || ''))
            .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
        }
        if (receipt()?.destination) {
          SymbolGlyph(receipt()?.state === 'done' ? Symbols.check : Symbols.expand)
            .fontSize('12vp')
            .fontColor([receipt()?.state === 'done' ? Colors.positive : Colors.secondary])
            .width(Tokens.spaceL).flexShrink(0).accessibilityLevel('no')
        }
      }.alignItems(VerticalAlign.Center).constraintSize({ maxWidth: '38%' }).flexShrink(0)
    }
  }.width('100%').padding(Tokens.inset).alignItems(VerticalAlign.Center)
}

@Builder
export function taskCarryover(summary: () => CarryoverTaskSummary, label: () => string,
  color: () => ResourceColor, environment: NativeEnvironment) {
  Row({ space: Tokens.spaceS }) {
    Stack({ alignContent: Alignment.Center }) {
      SymbolGlyph($r('sys.symbol.arrowshape_turn_up_right'))
        .fontSize('14vp')
        .fontColor([Colors.secondary])
        .accessibilityLevel('no')
    }
    .width(28)
    .height(28)
    .backgroundColor(Colors.control)
    .borderRadius(Tokens.radiusControl)

    Column({ space: 2 }) {
      Text(summary().title || tr('carryover_handover_title'))
        .fontSize(Tokens.typeSize('secondary', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
      Row({ space: Tokens.spaceXs }) {
        Text(tr('carryover_handover_title'))
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.tertiary)
          .maxLines(1)
        Text('·')
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.tertiary)
        Text(label())
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(color())
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
    }
    .layoutWeight(1)
    .alignItems(HorizontalAlign.Start)

    SymbolGlyph($r('sys.symbol.arrow_up_right'))
      .fontSize('13vp')
      .fontColor([Colors.secondary])
      .accessibilityLevel('no')
  }
  .width('100%')
  .padding(Tokens.inset)
  .alignItems(VerticalAlign.Center)
}

function receiptTone(projection: AssistantReceiptProjection): ResourceColor {
  if (projection.outcome === 'done') return Colors.positive;
  if (projection.outcome === 'failed') return Colors.danger;
  return Colors.secondary;
}

@Builder
export function receiptSummaryContent(projection: AssistantReceiptProjection, environment: NativeEnvironment) {
  Row({ space: Tokens.inset }) {
    SymbolGlyph(projection.outcome === 'done' ? Symbols.check : Symbols.document).fontSize(Tokens.symbolFont)
      .fontColor([receiptTone(projection)])
    Column({ space: Tokens.fine }) {
      Text(plainPreview(projection.title) || tr('assistant_feed_receipt'))
        .fontSize(Tokens.typeSize('cardTitle', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
        .maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
      Text(tr('assistant_detail_receipt_' + projection.outcome))
        .fontSize(Tokens.typeSize('secondary', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(receiptTone(projection))
        .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
      if (projection.summary) Text(plainPreview(projection.summary))
        .fontSize(Tokens.typeSize('bodyUi', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.secondary).width('100%').maxLines(3)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    SymbolGlyph(Symbols.expand).fontSize(Tokens.cappedFontVp('secondary', environment.fontScale, environment.isCompactSlab)).fontColor([Colors.secondary])
  }.width('100%')
}

function reviewVerdictText(rawVerdict: string): string {
  const verdict = (rawVerdict || '').trim().toLowerCase();
  if (['accepted', 'rejected', 'pass', 'fail', 'unknown'].includes(verdict)) {
    return tr('assistant_feed_review_' + verdict);
  }
  if (verdict === 'parked') return tr('todo_wait_kind_parked');
  if (verdict === 'rework') return tr('todo_wait_blocker_changes_requested');
  if (verdict === 'needs_user') return tr('phone_todo_review_needs_user');
  if (verdict === 'cancelled') return tr('phone_todo_row_cancelled');
  return tr('assistant_feed_review_unknown');
}

@Builder
export function asidePillContent(environment: NativeEnvironment) {
  Row({ space: Tokens.spaceXs }) {
    SymbolGlyph(Symbols.inbox).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
    Text(tr('card_action_write_back_aside') + ' · ' + tr('card_action_undo'))
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontColor(Colors.secondary)
      .maxLines(1)
  }
  .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
}

export function feedStateLabel(state: string): string {
  const known: string[] = ['not_started', 'working', 'waiting', 'needs_you', 'interrupted', 'usage_limit', 'unread', 'followup', 'done', 'failed', 'cancelled', 'accepted'];
  return tr(known.includes(state) ? 'assistant_feed_state_' + state : 'assistant_feed_state_unknown');
}

function messageIsWriteBack(item: Record<string, Object>): boolean {
  const body = Wire.object(item, 'body');
  return Wire.text(item, 'kind') === 'write_back' || Wire.text(body, 'kind') === 'write_back' || Wire.has(body, 'offers');
}

function messageReplyActions(item: Record<string, Object>): ReplyDraftCardActions {
  const body = Wire.object(item, 'body');
  return resolveReplyDraftCardActions({ card: body['card'] });
}

function messageWriteBackActions(item: Record<string, Object>): WriteBackCardActions {
  const body = Wire.object(item, 'body');
  const offerKind = Wire.text(body, 'offer_kind') || Wire.text(Wire.object(body, 'offers'), 'kind');
  return resolveWriteBackCardActions({
    card: body['card'],
    offers: body['offers'],
    kind: offerKind,
    handback: Wire.bool(body, 'handback')
  });
}

export function messageAsideLater(item: Record<string, Object>): boolean {
  if (messageIsWriteBack(item)) return !!messageWriteBackActions(item).later;
  return !!messageReplyActions(item).later;
}

export function messageAsideDismiss(item: Record<string, Object>): CardActionState | undefined {
  if (messageIsWriteBack(item)) return messageWriteBackActions(item).dismiss;
  return messageReplyActions(item).dismiss;
}

function messageCanEdit(item: Record<string, Object>): boolean {
  if (!messageIsWriteBack(item)) return true;
  return messageWriteBackActions(item).canEdit;
}

@ComponentV2
export struct AssistantActivityCards {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param item: Record<string, Object>;
  @Param detailOnly: boolean = false;
  @Param active: boolean = false;
  @Param trayMessage: boolean = false;
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Event onLink: (address: string) => void = (): void => {};
  @Event setWaveTrayInputFocus: (focused: boolean) => void = (): void => {};
  @Event openFeedCardDetails: (title: string, body: string, format: CardDetailsFormat, outward: boolean, raw: Object) => void = (): void => {};
  @Event supersededInfoForTodo: (todo: Record<string, Object>, todoId: string) => SupersededInfo | undefined = (): SupersededInfo | undefined => undefined;
  @BuilderParam receiptButton: (item: Record<string, Object>, projection: AssistantReceiptProjection) => void;
  @BuilderParam receiptActions: (item: Record<string, Object>, projection: AssistantReceiptProjection, todoId: string, todo: Record<string, Object>) => void;
  @BuilderParam asideButton: (item: Record<string, Object>) => void;
  @BuilderParam messageTask: (item: Record<string, Object>) => void;
  @BuilderParam messageActions: (item: Record<string, Object>) => void;
  @BuilderParam inboxButton: (item: Record<string, Object>) => void;
  @BuilderParam directButton: (item: Record<string, Object>, receipt: () => DirectStartPresentation | undefined) => void;
  @BuilderParam carryoverButton: (item: Record<string, Object>, summary: () => CarryoverTaskSummary,
    superseded: () => SupersededInfo | undefined, label: () => string, color: () => ResourceColor) => void;

  @Local receiptView: AssistantReceiptProjection = projectAssistantReceipt({}, {}, false);
  @Local receiptViewStamp: string = '';
  aboutToAppear(): void { this.updateReceiptView(); }
  // Refresh by-value host slots on replacement, without rebuilding the editor or sender picker.
  @Local private messageActionRevision: number = 0;
  @Local private suggestionExpanded: boolean = false;
  @Monitor('item') itemChanged(): void {
    this.messageActionRevision++;
    this.suggestionExpanded = false;
    this.updateReceiptView();
  }
  @Monitor('feed.items', 'feed.todos', 'feed.todosReady', 'feed.todoError', 'feed.busyKeys', 'feed.uncertainKeys', 'model.sessions', 'model.machines', 'model.unresolvedWrites', 'model.selected', 'model.profile', 'model.pendingDecisions', 'model.decision', 'model.connected')
  receiptFactsChanged(): void { this.updateReceiptView(); }
  private updateReceiptView(): void {
    if (!this.item || Wire.text(this.item, 'kind') !== 'receipt') return;
    const projection = this.receiptProjection(this.item), todo = Wire.text(this.item, 'ref');
    this.receiptView = projection;
    const task = this.receiptTodo(this.item), agents = Wire.rows(task, 'agents');
    const sessions = this.model.sessions.filter((row: ResourceRow): boolean => agents.some((agent: Record<string, Object>): boolean => Wire.text(agent, 'machine_id') === row.machine && Wire.text(agent, 'session_id') === (row.session || row.id)))
      .map((row: ResourceRow): string[] => {
        const plan = Wire.object(row.data(), 'plan');
        return [row.key(), row.title, row.machine, this.model.machineName(row.machine), row.path, row.detail, String(Wire.number(plan, 'done')), String(Wire.number(plan, 'total'))];
      });
    this.receiptViewStamp = JSON.stringify([Wire.text(this.item, 'id'), todo, projection, this.feed.todosReady, Wire.text(task, 'id'), agents, sessions, this.feed.busyKeys.includes('todo:' + todo)]);
  }

  private reviewDecisionTodoId(item: Record<string, Object>): string {
    return Wire.text(Wire.object(item, 'body'), 'todo_id') || Wire.text(item, 'ref');
  }
  private reviewHasTodoAsk(item: Record<string, Object>): boolean {
    const todoId = this.reviewDecisionTodoId(item);
    if (!todoId) return false;
    return Object.keys(Wire.object(this.feed.todo(todoId), 'ask')).length > 0;
  }
  private reviewDecisionAsk(item: Record<string, Object>): Record<string, Object> {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    const ask = Wire.object(todo, 'ask');
    return Object.keys(ask).length > 0 ? ask : Wire.payload([], []);
  }
  private reviewDecisionTitle(item: Record<string, Object>): string {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    return Wire.text(todo, 'title') || Wire.text(Wire.object(item, 'body'), 'title');
  }
  private reviewDecisionManager(item: Record<string, Object>): string {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    return Wire.text(todo, 'manager') || this.feed.owner;
  }
  @Computed get body(): Record<string, Object> {
    return Wire.object(this.item, 'body');
  }
  private reportText(item: Record<string, Object>): string {
    const body = Wire.object(item, 'body');
    return Wire.text(body, 'detail', Wire.text(body, 'text', Wire.text(body, 'summary')));
  }
  private messageId(item: Record<string, Object>): string { return Wire.text(item, 'id'); }
  private messageState(item: Record<string, Object>): string { return this.feed.messageState(item); }

  private receiptTodo(item: Record<string, Object>): Record<string, Object> { return this.feed.todo(Wire.text(item, 'ref')); }

  private receiptProjection(item: Record<string, Object>): AssistantReceiptProjection {
    const todoId = Wire.text(item, 'ref'), todo = this.receiptTodo(item);
    return projectAssistantReceipt(item, todo, this.feed.todosReady, this.feed.receiptLeadAgent(todoId),
      this.feed.canRetryReceipt(Wire.text(item, 'id'), todoId), this.feed.canContinueReceipt(Wire.text(item, 'id'), todoId), this.model.canApprove());
  }

  @Builder receiptSummary() {
    ForEach([this.receiptViewStamp], (_stamp: string): void => { this.receiptButton(this.item, this.receiptView) }, (stamp: string): string => stamp)
  }

  @Builder receiptCriteriaRow(criterion: AssistantReceiptCriterion) {
    Column({ space: Tokens.fine }) {
      Row({ space: Tokens.gap }) {
        Text(criterion.criterion)
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .layoutWeight(1)
        Text(tr('assistant_detail_criterion_' + criterion.state))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(criterion.state === 'met' ? Colors.positive : Colors.secondary)
      }.width('100%')
      if (criterion.evidence) Text(criterion.evidence)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (criterion.change) Text(criterion.change)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: Tokens.gap, bottom: Tokens.gap })
  }

  @Builder receipt() {
    ForEach([this.receiptViewStamp], (_stamp: string): void => { this.receiptContent(this.item, this.receiptView, Wire.text(this.item, 'ref'), this.receiptTodo(this.item)) }, (stamp: string): string => stamp)
  }

  @Builder receiptContent(item: Record<string, Object>, projection: AssistantReceiptProjection, todoId: string,
    todo: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(projection.title || tr('assistant_feed_receipt'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium).width('100%')
      Text(tr('assistant_detail_receipt_' + projection.outcome))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(projection.outcome === 'done' ? Colors.positive : Colors.secondary)
      if (projection.continued) Text(tr('assistant_detail_continued'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.modelServiceInterruption) Text(tr('assistant_detail_model_service_interruption'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.summary) MarkdownText({ text: projection.summary, onLink: (address: string): void => this.onLink(address) })
      if (projection.error && projection.error !== projection.summary) Text(projection.error)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.pullRequest) MarkdownText({ text: projection.pullRequest, onLink: (address: string): void => this.onLink(address) })
      if (projection.criteria.length > 0) {
        Text(tr('assistant_detail_criteria'))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium).width('100%')
        Text(tr('assistant_detail_criteria_met') + ' ' + String(projection.metCount) + ' / ' + String(projection.criteria.length))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary).width('100%')
        ForEach(projection.criteria, (criterion: AssistantReceiptCriterion): void => this.receiptCriteriaRow(criterion),
          (criterion: AssistantReceiptCriterion): string => criterion.criterion + ':' + criterion.state + ':' + criterion.evidence + ':' + criterion.change)
      }
      if (projection.criteriaMore > 0) Text(tr('assistant_detail_criteria_more') + ' ' + String(projection.criteriaMore))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary).width('100%')
      this.receiptActions(item, projection, todoId, todo)
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }

  @Computed get answerRows(): Record<string, Object>[] {
    return Wire.rows(this.body, 'items');
  }

  @Builder answered() {
    Column({ space: Tokens.gap }) {
      Text(tr('assistant_feed_answered'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
      if (Wire.text(this.body, 'summary')) Text(Wire.text(this.body, 'summary'))
        .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
      if (this.answerRows.length === 0) {
        if (Wire.text(this.body, 'question')) Text(Wire.text(this.body, 'question'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        if (Wire.text(this.body, 'answer')) Text(Wire.text(this.body, 'answer'))
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
      }
      ForEach(this.answerRows, (_entry: Record<string, Object>, index: number): void => {
        Column({ space: Tokens.fine }) {
          if (Wire.text(this.answerRows[index] || {}, 'question')) Text(Wire.text(this.answerRows[index] || {}, 'question'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
          if (Wire.text(this.answerRows[index] || {}, 'answer')) Text(Wire.text(this.answerRows[index] || {}, 'answer'))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        }.width('100%').alignItems(HorizontalAlign.Start)
      }, (_entry: Record<string, Object>, index: number): string => String(index))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }

  private formatFeedMarkdown(text: string, outward: boolean): string {
    if (!text || !outward) return text;
    return outwardSafeMarkdown(text, (host: string): string =>
      tr('card_action_outward_picture').replace('{host}', host)
    );
  }

  @Computed get reviewChecks(): Record<string, Object>[] {
    return Wire.rows(this.body, 'checks');
  }

  private reviewVerdictGlyph(verdict: string): Resource {
    switch (verdict.trim().toLowerCase()) {
      case 'accepted':
      case 'pass':
        return $r('sys.symbol.checkmark_circle_fill');
      case 'rejected':
      case 'fail':
        return $r('sys.symbol.xmark_circle_fill');
      case 'needs_user':
        return $r('sys.symbol.exclamationmark_circle_fill');
      case 'rework':
        return $r('sys.symbol.arrow_clockwise');
      default:
        return $r('sys.symbol.clock');
    }
  }

  private reviewVerdictInk(verdict: string): ResourceColor {
    switch (verdict.trim().toLowerCase()) {
      case 'accepted':
      case 'pass':
        return Colors.positive;
      case 'rejected':
      case 'fail':
        return Colors.danger;
      case 'needs_user':
        return Colors.needs;
      case 'rework':
        return Colors.working;
      default:
        return Colors.secondary;
    }
  }

  private reviewVerdictWash(verdict: string): ResourceColor {
    switch (verdict.trim().toLowerCase()) {
      case 'accepted':
      case 'pass':
        return Colors.positiveWash;
      case 'rejected':
      case 'fail':
        return Colors.dangerWash;
      case 'needs_user':
        return Colors.needsWash;
      case 'rework':
        return Colors.workingWash;
      default:
        return Colors.control;
    }
  }

  @Builder review() {
    Column({ space: Tokens.gap }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(this.reviewVerdictGlyph(Wire.text(this.body, 'verdict', 'unknown')))
          .fontSize('12vp')
          .fontColor([this.reviewVerdictInk(Wire.text(this.body, 'verdict', 'unknown'))])
          .accessibilityLevel('no')
        Text(reviewVerdictText(Wire.text(this.body, 'verdict', 'unknown')))
          .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.reviewVerdictInk(Wire.text(this.body, 'verdict', 'unknown')))
          .maxLines(1)
      }
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 3, bottom: 3 })
      .backgroundColor(this.reviewVerdictWash(Wire.text(this.body, 'verdict', 'unknown')))
      .borderRadius(Tokens.radiusCapsule)
      Text(Wire.text(this.body, 'title', tr('assistant_feed_review')))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
      if (Wire.text(this.body, 'note')) {
        MarkdownText({
          text: foldCardText(this.formatFeedMarkdown(Wire.text(this.body, 'note'), Wire.bool(this.body, 'outward_write')), { maxLines: 6 }).text,
          onLink: (address: string): void => this.onLink(address)
        })
        if (foldCardText(Wire.text(this.body, 'note'), { maxLines: 6 }).truncated || Wire.text(this.body, 'note').length > 320) {
          Disclosure({
            open: false,
            kind: 'details',
            label: tr('disclosure_details'),
            viewId: 'assistant.review.details.' + Wire.text(this.item, 'id'),
            onToggle: (): void => {
              this.openFeedCardDetails(
                Wire.text(this.body, 'title', tr('assistant_feed_review')),
                Wire.text(this.body, 'note'),
                'markdown',
                Wire.bool(this.body, 'outward_write'),
                this.body
              );
            }
          })
        }
      }
      ForEach(this.reviewChecks, (_check: Record<string, Object>, index: number): void => {
        Row({ space: Tokens.gap }) {
          Text(Wire.text(this.reviewChecks[index] || {}, 'criterion'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .layoutWeight(1)
          Text(tr('assistant_feed_check_' + (Wire.bool(this.reviewChecks[index] || {}, 'met') ? 'met' : 'not_met')))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
        }.width('100%')
      }, (_check: Record<string, Object>, index: number): string => String(index))
      if (Wire.text(this.body, 'verdict') === 'needs_user' &&
        supportsSecondOpinion(this.model.features) &&
        this.reviewDecisionTodoId(this.item)) {
        SecondOpinionPanel({
          model: this.model,
          kind: 'decision',
          todoId: this.reviewDecisionTodoId(this.item),
          decisionTitle: this.reviewDecisionTitle(this.item),
          decisionAsk: this.reviewDecisionAsk(this.item),
          askedAt: this.reviewHasTodoAsk(this.item) ? Wire.text(this.reviewDecisionAsk(this.item), 'asked_at') : '',
          currentHash: this.reviewHasTodoAsk(this.item)
            ? decisionHashFor(
                this.reviewDecisionTodoId(this.item),
                this.reviewDecisionTitle(this.item),
                this.reviewDecisionAsk(this.item),
                Wire.text(this.reviewDecisionAsk(this.item), 'asked_at')
              )
            : '',
          manager: this.reviewDecisionManager(this.item),
          readOnly: !this.active || !this.model.canApprove(),
          idPrefix: 'assistant.review.second_opinion.' + this.reviewDecisionTodoId(this.item)
        })
      }
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }

  @Builder routed() {
    Column({ space: Tokens.gap }) {
      Text(Wire.text(this.body, 'from') === 'assistant' ? tr('assistant_feed_persona_message') : tr('assistant_feed_task_message'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
      if (Wire.text(this.body, 'text')) MarkdownText({ text: Wire.text(this.body, 'text'), onLink: (address: string): void => this.onLink(address) })
      if (Wire.bool(this.body, 'interrupted')) Text(tr('assistant_feed_interrupted'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }

  @Builder report() {
    Column({ space: Tokens.gap }) {
      Text(tr('assistant_feed_report'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
      if (this.reportText(this.item)) {
        MarkdownText({
          text: foldCardText(this.formatFeedMarkdown(this.reportText(this.item), Wire.bool(this.body, 'outward_write')), { maxLines: 6 }).text,
          onLink: (address: string): void => this.onLink(address)
        })
        if (foldCardText(this.reportText(this.item), { maxLines: 6 }).truncated || this.reportText(this.item).length > 320) {
          Disclosure({
            open: false,
            kind: 'details',
            label: tr('disclosure_details'),
            viewId: 'assistant.report.details.' + Wire.text(this.item, 'id'),
            onToggle: (): void => {
              this.openFeedCardDetails(
                tr('assistant_feed_report'),
                this.reportText(this.item),
                'markdown',
                Wire.bool(this.body, 'outward_write'),
                this.body
              );
            }
          })
        }
      }
      else Text(tr('assistant_feed_report_unavailable'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
  }

  // Only the message ID is fixed for this mount. All mutable fields come from the live parameter.
  @Builder message(item: Record<string, Object>) {
    if (this.feed.isWriteBackAside(this.messageId(item))) {
      ForEach([this.messageActionRevision], (_revision: number): void => {
        this.asideButton(this.item)
      }, (revision: number): string => String(revision))
    } else {
      Column({ space: Tokens.gap }) {
        Text([Wire.text(this.body, 'sender'), Wire.text(this.body, 'chat')].filter((value: string): boolean => !!value).join(' · ') || tr('assistant_feed_message'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).width('100%')
        if (Wire.text(this.body, 'text')) {
          MarkdownText({
            text: foldCardText(this.formatFeedMarkdown(Wire.text(this.body, 'text'), Wire.bool(this.body, 'outward_write')), { maxLines: 5 }).text,
            onLink: (address: string): void => this.onLink(address)
          })
          if (foldCardText(Wire.text(this.body, 'text'), { maxLines: 5 }).truncated || Wire.text(this.body, 'text').length > 280) {
            Disclosure({
              open: false,
              kind: 'details',
              label: tr('disclosure_details'),
              viewId: 'assistant.message.details.' + this.messageId(item),
              onToggle: (): void => {
                this.openFeedCardDetails(
                  [Wire.text(this.body, 'sender'), Wire.text(this.body, 'chat')].filter((value: string): boolean => !!value).join(' · ') || tr('assistant_feed_message'),
                  Wire.text(this.body, 'text'),
                  'markdown',
                  Wire.bool(this.body, 'outward_write'),
                  this.body
                );
              }
            })
          }
        }
        ForEach([this.messageActionRevision], (_revision: number): void => {
          this.messageTask(this.item)
        }, (revision: number): string => String(revision))
        Text(tr('assistant_feed_message_' + this.messageState(this.item)))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        if (this.messageState(this.item) === 'sent') {
          Text(Wire.text(this.body, 'sent', Wire.text(this.body, 'draft')))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%')
        } else if (messageCanEdit(this.item)) {
          TextArea({ text: this.feed.messageDraft(this.item), placeholder: tr('assistant_feed_draft') })
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .height(Tokens.inputExpanded).enabled(this.messageState(this.item) === 'open' && !this.feed.busyKeys.includes('message:' + this.messageId(item)))
            .onFocus((): void => this.setWaveTrayInputFocus(true))
            .onBlur((): void => this.setWaveTrayInputFocus(false))
            .onChange((value: string): void => this.feed.setMessageDraft(this.messageId(item), value)).id('assistant-feed.draft.' + this.messageId(item))
        } else if (this.feed.messageDraft(this.item)) {
          Text(this.feed.messageDraft(this.item))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontColor(Colors.ink)
            .width('100%')
        }
        if (this.messageState(this.item) === 'open') {
          if (this.feed.messageSenderState(this.item).hasOptions || this.feed.messageSenderState(this.item).loading || this.feed.messageSenderState(this.item).loadFailed) {
            OutboundSenderPicker({
              state: this.feed.messageSenderState(this.item),
              forApproval: false,
              disabled: this.feed.busyKeys.includes('message:' + this.messageId(item)),
              compact: this.environment.isCompactSlab,
              canRetry: true,
              identityPrefix: 'assistant.message.sender.' + this.messageId(item),
              onSelect: (key: string): void => this.feed.selectMessageSender(this.messageId(item), key),
              onRetry: (): void => { void this.feed.loadMessageSenders(this.item, true); }
            })
          }
        }
        ForEach([this.messageActionRevision], (_revision: number): void => {
          this.messageActions(this.item)
          if (Wire.text(this.body, 'filed_at')) Text(tr('assistant_feed_filed_elsewhere'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
          this.inboxButton(this.item)
        }, (revision: number): string => String(revision))
      }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
        .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
    }
  }

  @Builder notice() {
    if (Wire.text(this.body, 'text').trim()) {
      Text(Wire.text(this.body, 'text').trim())
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
        .textAlign(TextAlign.Center)
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
        .id('feed.notice')
    }
  }

  @Builder inboxSuggestion() {
    if (Wire.text(this.body, 'text').trim() || Wire.text(this.body, 'summary').trim() || Wire.text(this.body, 'draft').trim()) {
      Column({ space: Tokens.gap }) {
        if (Wire.text(this.body, 'sender') || Wire.text(this.body, 'chat')) {
          Text([Wire.text(this.body, 'sender'), Wire.text(this.body, 'chat')].filter((value: string): boolean => !!value).join(' · '))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
            .width('100%')
        }
        MarkdownText({
          text: this.suggestionExpanded
            ? this.formatFeedMarkdown(
                Wire.text(this.body, 'summary') || Wire.text(this.body, 'text') || Wire.text(this.body, 'draft'),
                Wire.bool(this.body, 'outward_write')
              )
            : foldCardText(
                this.formatFeedMarkdown(
                  Wire.text(this.body, 'summary') || Wire.text(this.body, 'text') || Wire.text(this.body, 'draft'),
                  Wire.bool(this.body, 'outward_write')
                ),
                { maxLines: 5 }
              ).text,
          onLink: (address: string): void => this.onLink(address)
        })
        if (foldCardText(
          this.formatFeedMarkdown(
            Wire.text(this.body, 'summary') || Wire.text(this.body, 'text') || Wire.text(this.body, 'draft'),
            Wire.bool(this.body, 'outward_write')
          ),
          { maxLines: 5 }
        ).truncated || (Wire.text(this.body, 'summary') || Wire.text(this.body, 'text') || Wire.text(this.body, 'draft')).length > 280) {
          Disclosure({
            open: this.suggestionExpanded,
            kind: 'full',
            viewId: 'assistant.suggestion.details.' + Wire.text(this.item, 'id'),
            onToggle: (): void => {
              Haptics.selection();
              this.suggestionExpanded = !this.suggestionExpanded;
            }
          })
        }
      }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius).clip(true)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
    }
  }

  @Builder unsupported() {
    // Match iOS FeedLine (`case .unknown: EmptyView()`): never pollute the live chat stream with a grey fallback box.
  }

  @Computed get directStartReceipt(): DirectStartPresentation | undefined {
    return directStartPresentation(this.model, this.feed, this.item);
  }

  private carryoverTodos(): readonly Record<string, Object>[] {
    return this.feed.directoryTodos.length > 0 ? this.feed.directoryTodos : this.feed.todos;
  }

  private carryoverSupersededInfo(item: Record<string, Object>): SupersededInfo | undefined {
    const summary = projectCarryoverTask(item, this.carryoverTodos());
    if (!summary.todoId) return undefined;
    return this.supersededInfoForTodo({}, summary.todoId);
  }

  private carryoverStatusLabel(item: Record<string, Object>): string {
    const sup = this.carryoverSupersededInfo(item);
    if (sup) return sup.text;
    const status = projectCarryoverTask(item, this.carryoverTodos()).status;
    return tr(
      status === 'done'
        ? 'carryover_handover_status_done'
        : status === 'failed'
          ? 'carryover_handover_status_failed'
          : status === 'needs_you'
            ? 'carryover_handover_status_waiting'
            : status === 'working'
              ? 'carryover_handover_status_running'
              : 'carryover_handover_status_starting'
    );
  }

  private carryoverStatusColor(item: Record<string, Object>): ResourceColor {
    if (this.carryoverSupersededInfo(item)) return Colors.secondary;
    const status = projectCarryoverTask(item, this.carryoverTodos()).status;
    return status === 'failed'
      ? Colors.danger
      : status === 'needs_you'
        ? Colors.needs
        : Colors.secondary;
  }

  @Builder activity(item: Record<string, Object>) {
    if (this.trayMessage) this.message(item)
    else if (Wire.text(item, 'kind') === 'task') {
      ForEach([this.messageActionRevision], (_revision: number): void => {
        if (this.directStartReceipt) this.directButton(this.item, (): DirectStartPresentation | undefined => this.directStartReceipt)
        else this.carryoverButton(this.item, (): CarryoverTaskSummary => projectCarryoverTask(this.item, this.carryoverTodos()),
          (): SupersededInfo | undefined => this.carryoverSupersededInfo(this.item),
          (): string => this.carryoverStatusLabel(this.item), (): ResourceColor => this.carryoverStatusColor(this.item))
      }, (revision: number): string => String(revision))
    }
    else if (Wire.text(item, 'kind') === 'answered') this.answered()
    else if (Wire.text(item, 'kind') === 'review') this.review()
    else if (Wire.text(item, 'kind') === 'routed') this.routed()
    else if (Wire.text(item, 'kind') === 'report') this.report()
    else if (Wire.text(item, 'kind') === 'notice') this.notice()
    else if (Wire.text(item, 'kind') === 'inbox_suggestion') this.inboxSuggestion()
    else if (Wire.text(item, 'kind') === 'message' || Wire.text(item, 'kind') === 'write_back') this.message(item)
    else this.unsupported()
  }

  // Preserve editor focus and in-flight second opinions across refreshes of the same card.
  private activityKey(item: Record<string, Object>): string {
    return Wire.text(item, 'kind') + ':' + Wire.text(item, 'id');
  }

  build() {
    if (!this.trayMessage && Wire.text(this.item, 'kind') === 'receipt') {
      if (this.detailOnly) this.receipt()
      else this.receiptSummary()
    } else {
      ForEach([this.item], (item: Record<string, Object>): void => {
        this.activity(item)
      }, (item: Record<string, Object>): string => this.activityKey(item))
    }
  }
}
