import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { foldRunningTaskIds } from '../../entry/src/main/ets/core/AssistantCardText.ts';
import { collectBlockedOfferGuidance, formatOfferBlockedGuidance, parseExecutionPermission, resolveExecutionChoice } from '../../entry/src/main/ets/core/ExecutionPermission.ts';
import { blockedDecisionChoice, resolveBlockedDecisionControls, resolveBlockedDecisionRound } from '../../entry/src/main/ets/core/CardActions.ts';
import { DEFAULT_NEEDS_YOU_TIME_STRINGS, formatNeedsYouTimeLine, todoAskNeedsYouTime } from '../../entry/src/main/ets/core/NeedsYouTime.ts';
import { plainPreview } from '../../entry/src/main/ets/core/AgentRowPreview.ts';
import { resolveConversationSubtaskRoute } from '../../entry/src/main/ets/core/ConversationSubtaskRoute.ts';

const read = path => readFileSync(new URL(`../../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const cards = read('components/AssistantCards');
const panel = read('components/AssistantTrayPanel');
const board = read('components/AssistantTaskBoard');

export function member(source, name) {
  const match = source.match(new RegExp(`^  (?:private (?:async )?|@Builder )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, `missing ${name}`);
  return match[0].replace('@Builder ', '');
}

function helper(source, name, bindings = {}) {
  const fn = source.match(new RegExp(`function ${name}\\([^]*?^}`, 'm'))[0];
  return new Function(...Object.keys(bindings), `return ${stripTypeScriptTypes(fn)}`)(...Object.values(bindings));
}

const Wire = new Function(`return ${stripTypeScriptTypes(read('models/Wire').match(/class Wire \{[^]*?^}/m)[0])}`)();
const todoDecisionOptions = helper(panel, 'todoDecisionOptions', { Wire });
const todoIsUserCheck = helper(panel, 'todoIsUserCheck', { Wire });
const trayTimeInfo = helper(panel, 'trayTimeInfo', { todoAskNeedsYouTime, formatNeedsYouTimeLine,
  needsYouTimeStrings: () => DEFAULT_NEEDS_YOU_TIME_STRINGS });

// Run production builders, replacing ArkUI containers with blocks and recording modifier chains.
// Keep the actual ForEach filters, keys, host slot closures and click handlers intact.
function component(source, names, bindings) {
  const methods = names.map(name => member(source, name)).join('\n')
    .replace(/^( +)Button\(\{[^\n]+?\}\) \{(.*?)\}$/gm, '$1Button(() => {$2})')
    .replace(/^( +)Button\(\{[^\n]+?\}\) \{\n([^]*?)^\1\}/gm, '$1Button(() => {\n$2$1})')
    .replace(/\b(?:Column|Row|Stack|Scroll)\([^)]*?\) \{|\bFlex\(\{[^]*?\}\) \{/g, '{')
    .replace(/\}(\s*)\.(width|layoutWeight|constraintSize)\(/g, '}; node()$1.$2(');
  const code = stripTypeScriptTypes(`class View {\n${methods}\n}`);
  return new (new Function(...Object.keys(bindings), `return ${code}`)(...Object.values(bindings)))();
}

export function harness(presentation = null) {
  const buttons = new Map(), labels = [], keys = [], rows = [], areas = [], cardsShown = [];
  const starts = [], strips = [];
  // Re-evaluate reactive children against the original item, not a replacement with the same key.
  // Each retained parent (bucket, task) owns its nested list (tasks, options).
  const boardList = new Map(), trayList = new Map();
  let list;
  function ForEach(items, render, key) {
    const parent = list;
    const next = new Map();
    items.forEach((item, i) => {
      const id = key(item, i);
      keys.push(id);
      const mounted = parent.get(id) ?? { item, i, children: new Map() };
      next.set(id, mounted);
      list = mounted.children;
      render(mounted.item, mounted.i);
      list = parent;
    });
    parent.clear();
    next.forEach((value, id) => parent.set(id, value));
  }
  function node(record = {}) {
    const chain = new Proxy({}, { get: (_, name) => value => {
      if (name === 'id' && record.button) buttons.set(value, record);
      if (name === 'onAreaChange') areas.push(value);
      record[name] = value;
      return chain;
    }});
    return chain;
  }
  const ui = {
    node, Blank: node, Row: node, Divider: node, SymbolGlyph: () => node(), $r: key => key,
    Button: content => {
      if (typeof content === 'function') content();
      return node({ button: true, label: content });
    },
    Text: label => { labels.push(label); return node(); }, tr: key => key,
    Tokens: node(), PhoneStyle: node(), Motion: node(), ButtonStyles: node(), Haptics: node(),
    Colors: { danger: 'danger', working: 'working' }, Color: {}, ButtonType: {}, FontWeight: {}, TextAlign: {},
    Alignment: {}, HorizontalAlign: {}, BlurStyle: {}, BarState: {}, WordBreak: {},
    ForEach, Wire, plainPreview, todoDecisionOptions, todoIsUserCheck, resolveBlockedDecisionRound,
    TaskTrayStartActions: props => starts.push(props),
    boardRowContent: (row, env, time, tint) => rows.push({ row, text: time().text, tint: tint(time().tone) }),
    trayRowContent: (row, env, state, detail, note, time, expandable, expanded, agentMeta) =>
      rows.push({ row, detail, note, expandable, expanded, agentMeta }),
    resolveTrayRowAgentMeta: () => undefined,
    formatTrayRowA11y: (entry, detail, note) => [entry.title, detail, note].filter(v => !!v).join('、'),
    summaryTrayHeaderText: title => title, summaryTrayTitle: () => 'Summary', summaryEntryCount: () => 1,
    summaryEnvelopeItem: view => view, AssistantViewCard: props => cardsShown.push(props), PinnedProgressActionStrip: props => strips.push(props)
  };
  ui.needsTimeTint = helper(panel, 'needsTimeTint', { Colors: ui.Colors });
  const taskBoard = component(board, ['taskBoard', 'boardBucketsOrder', 'boardSectionTitle'], ui);
  const tray = component(panel, ['trayHeader', 'trayList', 'trayEmptyText', 'taskRow', 'trayDetail', 'rowNote',
    'isTrayRowExpandableInPlace', 'trayTodoExpanded', 'todoIsDecisionInteractive', 'todoHasNeedsUserDecision',
    'trayTodoDecisionBody', 'decisionReceipt', 'decisionRoundSuffix', 'summarySnapshotKey', 'summaryStrip'], ui);
  Object.assign(tray, {
    summaryViewIds: new WeakMap(), nextSummaryViewId: 1,
    decisionVisualEvidenceSection() {}, decisionInlineImagesSection() {}
  });
  const host = component(cards, ['renderTrayPanel', 'renderTaskBoard', 'boardCloseButton', 'boardRowButton',
    'openConversationTask', 'openBoardRow', 'trayRowButton', 'activateTray', 'visibleTrayRows', 'runningFoldedResult', 'needsTimeInfo',
    'blockedChoiceFor', 'blockedControlsFor', 'resendBlockedDecision', 'blockedButtons', 'todoFixedResponses', 'decisionButtons',
    'optionExecChoice', 'optionExecBlocked', 'runProgressStripAction'], {
    ...ui, foldRunningTaskIds, allFeedTodos: () => [], trayTimeInfo, blockedDecisionChoice, resolveBlockedDecisionControls,
    collectBlockedOfferGuidance, formatOfferBlockedGuidance, parseExecutionPermission, resolveExecutionChoice, AssistantViewModel: { acquire: () => presentation },
    resolveConversationTaskTarget: (model, feed, todoRow, todoData) => {
      if (!todoRow || todoRow.kind === 'session') return todoRow;
      const route = resolveConversationSubtaskRoute({
        todo: todoData && Object.keys(todoData).length > 0 ? todoData : undefined,
        sessions: model?.sessions || [],
        owner: feed?.owner || todoRow.manager || '',
        group: model?.profile?.id || todoRow.group || ''
      });
      if (route.kind === 'session') return route.session || { kind: 'session', id: route.fallback.sessionId, machine: route.fallback.machineId, session: route.fallback.sessionId, title: route.fallback.title };
      return todoRow;
    },
    resolveTrayEntryTarget: (model, feed, entry) => {
      if (!entry || entry.kind !== 'todo' || !entry.resource) return entry;
      const route = resolveConversationSubtaskRoute({
        todo: entry.data && Object.keys(entry.data).length > 0 ? entry.data : undefined,
        sessions: model?.sessions || [],
        owner: feed?.owner || entry.resource.manager || '',
        group: model?.profile?.id || entry.resource.group || ''
      });
      if (route.kind === 'session') {
        const target = route.session || { kind: 'session', id: route.fallback.sessionId, machine: route.fallback.machineId, session: route.fallback.sessionId, title: route.fallback.title };
        return { ...entry, resource: target };
      }
      return entry;
    },
    moreDotsGlyph() {},
    AssistantTaskBoard: props => Object.assign(taskBoard, props), AssistantTrayPanel: props => Object.assign(tray, props)
  });
  const feed = component(read('models/AssistantTodoController'), ['decisionRoundKey', 'isDecisionArmed', 'armDecisionOption'], {});
  feed.model = { decisionArmedKey: '' };
  Object.assign(host, {
    boardRows: [], trayRows: [], environment: {}, needsTimeNow: Date.parse('2026-12-01T10:00:00Z'),
    feed: Object.assign(feed, {
      decisionBlocker() {}, decisionOutcome: () => '', decisionReplyState: () => '',
      isDecisionPutAside: () => false, decisionError: () => ''
    }),
    machineLabel: machine => machine, hasBlockedTerminalTarget: () => false,
    decisionActionsFor: () => ({}), decisionMenuContent() {}, expandedTaskButtons() {}, active: true, trayOpen: true, boardOpen: true, expandedEntry: '',
    trayOwner: 'a', trayScope: () => 'a', trayHeight: () => 180, trayCount: () => 1, trayTitleHasCount: () => false,
    trayLabel: bucket => bucket, headerButtons() {}, images: { prefetchDecisionImages() {}, decisionAskText: () => '' },
    supersededInfoForTodo: () => ({ text: 'Updated' }), rowState: () => 'Ready', rowStepsFor: () => ({ opens: true })
  });
  function renderBoard() {
    list = boardList;
    if (!host.boardRows.length) list.clear();
    buttons.clear();
    host.renderTaskBoard(); taskBoard.environment = {}; taskBoard.taskBoard();
  }
  let lastTrayWasSummary = false;
  function renderTray() {
    list = trayList;
    const isSummary = host.trayBucket === 'summary';
    if (isSummary !== lastTrayWasSummary) list.clear();
    lastTrayWasSummary = isSummary;
    buttons.clear();
    host.renderTrayPanel(); tray.environment = {}; tray.trayList();
  }
  return { host, tray, renderBoard, renderTray, buttons, labels, keys, rows, areas, cardsShown, starts, strips };
}
