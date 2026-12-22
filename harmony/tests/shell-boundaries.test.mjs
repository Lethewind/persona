import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const scripts = fileURLToPath(new URL('../scripts/', import.meta.url));
const python = (args, input) => execFileSync('python3', ['-IB', ...args], { cwd: scripts, encoding: 'utf8', input });

function checkCases(cases) {
  return JSON.parse(python(['-c', `
import json, sys
sys.path.insert(0, '.')
from shell_boundaries import check
print(json.dumps([list(check(*case)) for case in json.load(sys.stdin)]))
`], JSON.stringify(cases)));
}

function checkTrees(files, before = {}) {
  return checkCases([[files, before]])[0];
}

// Exercise multiple independent negative cases without launching an interpreter for each.
function assertRejected(cases) {
  const results = checkCases(cases.map(([files, before]) => [files, before]));
  for (const [i, [, , error, label]] of cases.entries()) {
    assert.match(results[i].join('\n'), error, label);
  }
}

const index = 'pages/Index.ets';
const nav = 'components/ShellNavigationHost.ets';
const banner = 'components/ShellBannerOverlayHost.ets';
const sheets = 'components/ShellTransientSheets.ets';
const fold = 'components/ShellFoldWorkbenchHost.ets';
const modals = 'components/ShellModalSheetsHost.ets';
const routes = 'models/ShellRoutes.ets';
const launch = 'models/ShellAgentLaunch.ets';
const models = {
  'models/ShellNavigationCommands.ets': 'executeShellQuickCommand',
  'models/ShellPhoneNavigation.ets': 'ShellPhoneNavigation',
  'models/ShellWorkstation.ets': 'ShellWorkstation',
  [routes]: 'ShellRoutes', [launch]: 'ShellAgentLaunch'
};
const components = {
  [nav]: {
    ShellNavigationHost: 'primaryContent', ShellPhonePlaces: 'themedPhonePlaces', ShellPeerTitle: 'peerTitle',
    ShellPeerSegment: 'compactPlaces', ShellDrawerLabel: 'spaceRowLabel', ShellAssistantLabel: 'assistantHeading',
    ShellTopScrim: 'phoneTopScrollScrim', ShellDrawerBackdrop: 'build'
  },
  [fold]: { ShellFoldWorkbenchHost: 'build', ShellFoldTopPane: 'build', ShellFoldScreenPane: 'build' },
  [modals]: { ShellModalSheetsHost: 'build' },
  [banner]: { ShellBannerOverlayHost: 'build' }, [sheets]: { ShellTransientSheets: 'build' }
};
const slots = {
  ShellNavigationHost: {
    railShell: ['personaButton', 'agentsButton', 'expandButton', 'palette', 'agentsList'],
    personaRail: ['railEntries'], personaList: ['connectionState', 'mainEntry', 'sidebarChats', 'widePlaces'],
    build: ['projectRoot', 'agentsList']
  },
  ShellPeerTitle: { build: ['shellMenu'] }, ShellPhonePlaces: { build: ['compactPlaces', 'compactPlaces'] },
  ShellPeerSegment: { build: ['persona', 'agents'] }, ShellBannerOverlayHost: { build: ['demo', 'activeRecording'] },
  ShellFoldWorkbenchHost: { build: ['panes'] }, ShellFoldTopPane: { build: ['navigation'] },
  ShellFoldScreenPane: { build: ['screen'] },
  ShellModalSheetsHost: {
    quickPaletteSheet: ['palette'], groupEditorSheet: ['editor'], topicsSheetContent: ['topics'],
    phoneSettings: ['settings'], directionPermissionsSheet: ['permissions'], inChatScreenSheetSystem: ['screen'], build: []
  },
  ShellTransientSheets: { autoChatsSheetContent: ['autoChats'], build: [] }, TransientSheetTheme: { build: ['content'] }
};
function leaf(name) {
  const methods = slots[name] ?? { build: [] };
  const fields = [...new Set(Object.values(methods).flat())].map(slot => `@BuilderParam ${slot}: () => void;`);
  const builders = Object.entries(methods).map(([method, calls]) =>
    `${method === 'build' ? '' : '@Builder '}${method}() {${calls.map(slot => `this.${slot}()`).join('; ')}}`);
  return `struct ${name} { ${[...fields, ...builders].join(' ')} }`;
}
const leaves = Object.fromEntries(Object.entries(components).map(([path, entries]) =>
  [path, Object.keys(entries).map(name => `export ${leaf(name)}`).join('\n')]));
leaves[sheets] += leaf('TransientSheetTheme');
const anchors = ['quickPaletteSheet', 'groupEditorSheet', 'topicsSheetContent', 'phoneSettings',
  'directionPermissionsSheet', 'backgroundActivitySheet', 'forwardPickerContent', 'inChatScreenSheetSystem'];
leaves[modals] = leaves[modals].replace('build() {}',
  `build() { ${anchors.map(name => `Column().bindSheet(true, this.${name}(), {})`).join('; ')} }`);
for (const path of Object.keys(models)) leaves[path] = '';

function wireIndex(source) {
  const imports = Object.entries(models).map(([path, name]) => `import { ${name} } from '../${path.slice(0, -4)}';`);
  const calls = new Map();
  for (const [path, entries] of Object.entries(components)) {
    imports.push(`import { ${Object.keys(entries).join(', ')} } from '../${path.slice(0, -4)}';`);
    for (const [name, builder] of Object.entries(entries)) {
      calls.set(builder, [...(calls.get(builder) ?? []), `${name}({})`]);
    }
  }
  const builders = [...calls].map(([builder, sites]) =>
    `${builder === 'build' ? '' : '@Builder '}${builder}() { ${sites.join('; ')} }`);
  return imports.join('\n') + source.replace('struct Index {', `struct Index {\n${builders.join('\n')}\n`);
}

function check(path, current, before = '') {
  return path === index
    ? checkTrees({ ...leaves, [path]: wireIndex(current) }, { ...leaves, [path]: wireIndex(before) })
    : checkTrees({ [path]: current }, { [path]: before });
}

test('all production ArkUI imports and shell mounts respect the shared slot catalog', () => {
  assert.match(python(['shell_boundaries.py']), /0 violations/);
});

test('standalone pages, nested components and Core cannot reach shell internals', () => {
  for (const [path, code, target] of [
    ['pages/Report.ets', "import { Conversation as Chat } from '../components/Conversation.ets'", 'Conversation'],
    ['components/report/View.ets', "import type { ComposerChoice } from '../ConversationComposerTools'", 'ConversationComposerTools'],
    ['components/Feature.ets', "import * as Shell from './sub/../SidebarDirectionEntry'", 'SidebarDirectionEntry'],
    ['features/inbox/Entry.ets', "export { AssistantChatTitle as Title } from '../../components/AssistantChatMarks'", 'AssistantChatMarks'],
    ['modules/index.ts', "export * from '../pages/Index'", 'pages/Index'],
    ['components/Feature.ets', "import './ShellHoverDeck'", 'ShellHoverDeck'],
    ['components/Feature.ets', "const overlay = await import(/* lazy */ './ShellOverlayHost')", 'ShellOverlayHost'],
    ['components/Feature.ets', "import { sidebarGroupColor, SidebarConversationGroups as Groups } from './SidebarConversationGroups'", 'SidebarConversationGroups'],
    ['core/Feature.ts', "import { Report } from '../components/Report'", 'Core cannot import UI'],
    ['components/Conversation.ets', "import { conversationActionLayout as raw } from '../core/ConversationPlacements'", 'ShellHosts']
  ]) {
    assert.ok(check(path, code).some(line => line.includes(target)), code);
  }
});

test('new feature imports, extra mounts and inline menu actions cannot publish shell entries', () => {
  const path = 'pages/Index.ets';
  const before = `import { Reports } from '../components/Reports';
    struct Index {
      @Builder destination() { Reports() }
      @Builder sidebarChats() { Text('Chats') }
    }`;
  for (const code of [
    "import { Sales } from '../pages/Sales';",
    "import { Tool } from '../components/Tool';",
    "import * as Tools from '../components/Tool';"
  ]) assert.ok(check(path, code + before, before).length, code);

  const add = snippet => before.replace("Text('Chats')", snippet);
  assert.match(check(path, add('Reports()'), before).join(), /Reports.*sidebarChats/);
  assert.match(check(path, add("Button('Open').onClick(() => this.openReports())"), before).join(), /openReports/);
  assert.match(check('components/ConversationInteractionHost.ets',
    "struct Chips { @Builder chipMenu() { MenuItem({ content: 'New' }).onClick(() => this.newAction()) } }").join(), /newAction/);
});

test('Core contracts, shared helpers, aliases, comments, copy and layout remain free to change', () => {
  assert.deepEqual(check('components/reports/Page.ets', `
    import { ShellPlacements } from '../../core/ShellHosts';
    import { sidebarGroupColor as color } from '../SidebarConversationGroups';
    const header = new ShellPlacements(read, form).header;
    // import '../ShellOverlayHost'
    /* export * from '../../pages/Index' */
    const prose = "import { Conversation } from '../Conversation'";
    const pattern = /import\\(['"]Conversation/;
  `), []);

  const source = `import { Recent } from '../components/Recent';
    struct Index { @Builder sidebarChats() {
      Recent()
      Button('Help').padding(8).onClick(() => this.openHelp())
    } }`;
  const styled = source.replace('{ Recent }', '{ Recent as Latest }').replace('Recent()', 'Latest()')
    .replace("'Help'", "'Get help'").replace('padding(8)', 'padding(12).fontColor(Colors.ink)');
  assert.deepEqual(check('pages/Index.ets', styled, source), []);
  assert.deepEqual(check('pages/Index.ets', styled.replace('Latest()', ''), source), []);
});

const host = 'components/Conversation.ets';
const child = 'components/ConversationTranscriptList.ets';
const welcome = "import { AssistantWelcome } from './AssistantWelcome';";
const rows = "import { RowCard as Card } from './Rows';";
const edge = "import { ChatEdgeScrubOverlay } from './ChatEdgeScrubOverlay';";
const wire = "import { ConversationTranscriptList } from './ConversationTranscriptList';";
const oldHost = `${welcome} ${rows} ${edge}
  struct Conversation {
    @Builder transcriptList() { AssistantWelcome() Button('More').onClick(() => this.loadMore()) Card() Card() }
    @Builder readingContent() { ChatEdgeScrubOverlay() }
    @Builder messageBody() { Card() }
  }`;
const newHost = `${wire} ${welcome} ${rows}
  struct Conversation {
    @LocalBuilder transcriptWelcomeSlot() { AssistantWelcome() }
    @LocalBuilder transcriptList() { Button('More').onClick(() => this.loadMore()) }
    @Builder readingPane() { ConversationTranscriptList().bindSheet(this.shown, this.questionContent()) }
    @Builder messageBody() { Card() }
  }
  struct MessageTimeTarget {
    @BuilderParam content: () => void;
    build() { if (this.hint) { Column() { this.content() } } else { this.content() } }
  }`;
const newChild = `${rows} ${edge}
  struct ConversationTranscriptList {
    @BuilderParam notice: () => void;
    @BuilderParam welcome: () => void;
    @BuilderParam history: () => void;
    @BuilderParam latest: () => void;
    @BuilderParam unreadSeparatorRow: () => void;
    @BuilderParam message: (entry: Entry) => void;
    @BuilderParam questionCard: (entry: Entry) => void;
    @BuilderParam processHeader: (entry: Entry) => void;
    @BuilderParam workBody: (entry: Entry) => void;
    @Builder transcriptList() {
      Card() Card()
      this.notice() this.welcome() this.history() this.unreadSeparatorRow()
      this.message(entry) this.message(entry) this.message(entry)
      this.message(entry) this.message(entry) this.message(entry)
      this.questionCard(entry) this.questionCard(entry)
      this.processHeader(entry) this.processHeader(entry)
      this.workBody(entry) this.workBody(entry)
    }
    @Builder readingContent() { ChatEdgeScrubOverlay() this.latest() }
  }`;
const baseline = { [host]: oldHost };
const extracted = { [host]: newHost, [child]: newChild };

test('a split conserves original imports and scoped mounts, including shared exports', () => {
  assert.deepEqual(checkTrees(extracted, baseline), []);
  for (const [file, source, match] of [
    [host, newHost.replace('AssistantWelcome()', ''), /loses .*AssistantWelcome.*transcriptWelcomeSlot/],
    [host, newHost.replace("Button('More').onClick(() => this.loadMore())", ''), /loses Button loadMore/],
    [host, newHost.replace('transcriptWelcomeSlot()', 'build()'), /AssistantWelcome.*build/],
    [host, newHost.replace('messageBody()', 'readingContent()'), /RowCard.*readingContent/],
    [child, newChild.replace('Card() Card()', 'Card()'), /loses .*RowCard.*transcriptList/],
    [child, newChild.replace('Card() Card()', 'Card() Card() Card()'), /new .*RowCard.*transcriptList/],
    [child, newChild.replace('transcriptList()', 'build()'), /RowCard.*build/],
    [child, newChild.replace('readingContent()', 'transcriptList()'), /ChatEdgeScrubOverlay.*transcriptList/],
    [child, newChild.replace("'./Rows'", "'./OtherRows'"), /OtherRows.RowCard/],
    [child, newChild.replace('RowCard as Card', 'Other as Card'), /Rows.Other/],
    [child, newChild.replace('RowCard as Card', 'RowCard as Card, Unused'), /Rows.Unused/],
    [host, newHost + edge, /ChatEdgeScrubOverlay.*import/],
    [child, newChild + welcome, /AssistantWelcome.*import/],
    [host, newHost.replace(wire, `export { ConversationTranscriptList } from './ConversationTranscriptList';`), /directly import/],
    [host, newHost.replace('readingPane()', 'readingContent()'), /one direct ConversationTranscriptList import and one mount in readingPane/],
    [host, newHost.replace('@Builder readingPane', 'readingPane'), /one direct ConversationTranscriptList import and one mount in readingPane/],
    [host, newHost.replace('ConversationTranscriptList()', 'Menu() {} ConversationTranscriptList()'), /not a shell action Menu/],
    [host, newHost.replace('ConversationTranscriptList()', 'ConversationTranscriptList() ConversationTranscriptList()'), /one direct ConversationTranscriptList import/],
    [host, newHost.replace(wire, ''), /one direct ConversationTranscriptList import/],
  ]) {
    assert.match(checkTrees({ ...extracted, [file]: source }, baseline).join('\n'), match, source);
  }
  // A shell-host mount cannot follow ordinary rows into the fragment, even in a namesake builder.
  const movedWelcome = {
    [host]: newHost.replace(welcome, '').replace('AssistantWelcome()', ''),
    [child]: welcome + newChild.replace('Card() Card()', 'AssistantWelcome() Card() Card()'),
  };
  assert.match(checkTrees(movedWelcome, baseline).join('\n'), /Conversation\.ets: split loses .*AssistantWelcome.*transcriptWelcomeSlot/);
  // An existing, equally named mount in a *different* builder is not transferable.
  assert.match(checkTrees({ [host]: newHost.replace('Card()', ''), [child]: newChild.replace('Card() Card()', 'Card() Card() Card()') }, baseline).join('\n'), /loses .*RowCard.*messageBody/);
});

test('after extraction both owners ratchet independently; the child never owns actions', () => {
  const changeChild = source => ({ ...extracted, [child]: source });
  // Ordinary removals and alias changes remain legal once the move has been verified.
  assert.deepEqual(checkTrees(changeChild(newChild.replace('Card() Card()', 'Card()')), extracted), []);
  assert.deepEqual(checkTrees(changeChild(newChild.replaceAll('Card()', 'Tile()').replace('as Card', 'as Tile')), extracted), []);
  assert.match(checkTrees({ [host]: newHost + edge, [child]: newChild.replace(edge, '').replace('ChatEdgeScrubOverlay()', '') }, extracted).join('\n'), /Conversation\.ets: new .*ChatEdgeScrubOverlay.*import/);
  const transferred = {
    [host]: newHost.replace('@Builder messageBody() { Card() }', '@Builder messageBody() {}'),
    [child]: newChild.replace('Card() Card()', 'Card() Card() Card()'),
  };
  assert.match(checkTrees(transferred, extracted).join('\n'), /ConversationTranscriptList\.ets: new .*RowCard.*transcriptList/);
  assert.match(checkTrees(changeChild(newChild.replace('RowCard as Card', 'RowCard as Card, Other')), extracted).join('\n'), /Rows.Other.*import/);
  assert.match(checkTrees(changeChild("import { Sales } from '../features/Sales';" + newChild), extracted).join('\n'), /route features\/Sales through Core/);
  assert.match(checkTrees(changeChild("import { conversationActionLayout } from '../core/ConversationPlacements';" + newChild), extracted).join('\n'), /use ShellHosts/);
  assert.match(check('pages/Report.ets', "import { ConversationTranscriptList } from '../components/ConversationTranscriptList';").join('\n'), /only Conversation/);
  for (const [action, match] of [
    ["Button('Close').onClick(() => this.onDismiss())", /keep Button/],
    ['MenuItem({ action: () => this.onClose() })', /keep MenuItem/],
    ['MenuItem({ action: () => this.openReport() })', /page action MenuItem/],
    ['Text().onClick(() => this.openReport())', /page action onClick/],
    ['Menu() { Text() }', /shell action Menu/],
    ["this.menuItems.push('report')", /shell display rule menuItems/],
  ]) {
    const changed = changeChild(newChild.replace('Card() Card()', `Card() Card() ${action}`));
    for (const before of [baseline, extracted, changed]) assert.match(checkTrees(changed, before).join('\n'), match, action);
  }
});


test('the fragment cannot import a private host even when HEAD already contains the import', () => {
  for (const code of [welcome, "import type { ComposerChoice } from './ConversationComposerTools';",
    "export { Conversation } from './Conversation';", "import { sidebarGroupColor } from './SidebarConversationGroups';",
    "const overlay = import('./ShellOverlayHost');"]) {
    const files = { ...extracted, [child]: newChild + code };
    for (const before of [baseline, extracted, files]) {
      assert.match(checkTrees(files, before).join('\n'), /ConversationTranscriptList\.ets: components\/\w+ is a shell implementation/, code);
    }
  }
});

test('private local builders and parameterized readingPane keep mount and action checks', () => {
  const pane = newHost.replace('@Builder readingPane()', '@LocalBuilder private readingPane(active: boolean)');
  const local = newChild.replace('@Builder transcriptList()', '@LocalBuilder protected transcriptList()');
  assert.deepEqual(checkTrees({ [host]: pane, [child]: local }, baseline), []);
  const action = pane.replace('ConversationTranscriptList()', 'Menu() {} ConversationTranscriptList()');
  const files = { [host]: action, [child]: local };
  assert.match(checkTrees(files, files).join('\n'), /readingPane wires the fragment, not a shell action Menu/);
  assert.match(checkTrees({ ...extracted, [child]: local.replace('transcriptList()', 'other()') }, extracted).join('\n'), /RowCard in other/);
});

test('a split preserves declaration and symbol budgets independently, including non-call uses', () => {
  const both = "import { RowCard as Card, Note } from './Rows';";
  const split = rows + "import { Note } from './Rows';";
  const before = { [host]: oldHost.replace(rows, both).replace('Card() Card()', 'Card() Note()')
    .replace('messageBody() { Card() }', 'messageBody() { render(Card, Note) }') };
  const after = {
    [host]: newHost.replace(rows, both).replace('messageBody() { Card() }', 'messageBody() { render(Card, Note) }'),
    [child]: newChild.replace(rows, both).replace('Card() Card()', 'Card() Note()')
  };
  assert.deepEqual(checkTrees(after, before), []);
  for (const file of [host, child]) {
    for (const base of [before, after]) {
      const changed = code => checkTrees({ ...after, [file]: after[file].replace(both, code) }, base).join('\n');
      assert.match(changed(split), /new components\/Rows.named in import declaration/);
      assert.match(changed(both.replace('Note', 'Other')), /new components\/Rows.Other in import/);
      assert.match(changed(both.replace('import', 'import type')), /new components\/Rows.Note in import type/);
      assert.match(changed(both.replace('import', 'export')), /new components\/Rows.Note in export/);
    }
  }
});

test('type imports and re-exports neither supply mounts nor keep a moved value import alive', () => {
  const extra = "import type { RowCard as Shape } from './Rows'; export { RowCard as Card } from './Rows';";
  const before = { [host]: oldHost.replace('messageBody() { Card() }', 'messageBody() {}') + extra };
  const after = { ...extracted, [host]: newHost.replace(rows, '').replace('messageBody() { Card() }', 'messageBody() {}') + extra };
  assert.deepEqual(checkTrees(after, before), []);
  assert.match(checkTrees({ ...after, [host]: rows + after[host] }, before).join('\n'), /new components\/Rows.RowCard in import/);
});

test('inline type specifiers share a declaration but never supply a runtime mount', () => {
  const mixed = "import { RowCard as Card, type RowProps as Props } from './Rows';";
  const before = { [host]: oldHost.replace(rows, mixed) };
  const after = { ...extracted, [host]: newHost.replace(rows, mixed) };
  assert.deepEqual(checkTrees(after, before), []);
  for (const base of [before, after]) {
    const changed = code => checkTrees({ ...after, [host]: after[host].replace(mixed, code) }, base).join('\n');
    assert.match(changed(mixed.replace('type ', '')), /new components\/Rows.RowProps in import\./);
    assert.match(changed(rows + "import { type RowProps as Props } from './Rows';"), /Rows.named in import declaration/);
    assert.match(changed(mixed.replace('RowCard', 'type RowCard')), /new components\/Rows.RowCard in import type/);
  }
  const typed = rows.replace('RowCard', 'type RowCard');
  const original = { [host]: oldHost.replace(rows, typed) };
  const split = { [host]: newHost.replace(rows, typed), [child]: newChild.replace(rows, '').replace('Card() Card()', '') };
  assert.deepEqual(checkTrees(split, original), []);
});

const row = 'components/ConversationMessageRow.ets';
const stream = 'components/ConversationStreamOverlay.ets';
const rowWire = "import { ConversationMessageRow, ConversationMessageBubble, ConversationReplyAttribution } from './ConversationMessageRow';";
const streamWire = "import { ConversationStreamOverlay, ConversationLatestOverlay, ConversationStreamActivity } from './ConversationStreamOverlay';";
const cards = "import { WorkflowCallCard, WorkflowSection, ChildSessionCard } from './WorkflowSubagentCards';";
const markdown = "import { MarkdownText } from './MarkdownText';";
const label = "import { ReplyModelLabel } from './ReplyModelLabel';";
const prior = { ...extracted, [host]: cards + markdown + label + newHost.replace('@Builder messageBody() { Card() }', `
    @Builder messageBody() { WorkflowCallCard() ChildSessionCard() MarkdownText() Button('More').onClick(() => this.more()) }
    @Builder replyAttribution() { ReplyModelLabel() }
    @LocalBuilder readingContent() { WorkflowSection() }
  `).replace(rows, '') };
const messageSplit = {
  [child]: newChild,
  [host]: rowWire + streamWire + cards.replace('WorkflowCallCard, WorkflowSection, ', '') + newHost.replace(rows, '')
    .replace('@Builder messageBody() { Card() }', `
      @LocalBuilder messageRow(entry: RepeatItem<ConversationLine>) { ConversationMessageRow() }
      @Builder messageBody() { ConversationStreamActivity() ConversationMessageBubble() ConversationReplyAttribution() ChildSessionCard() Button('More').onClick(() => this.more()) }
      @LocalBuilder readingContent() { ConversationStreamOverlay() }
      @LocalBuilder readingLatestSlot() { ConversationLatestOverlay() }
    `),
  [row]: markdown + label + cards.replace(', WorkflowSection, ChildSessionCard', '') + `
    struct MessageSurface { @BuilderParam content: () => void; build() { this.content() } }
    struct ConversationMessageRow {
      @BuilderParam inlineEdit: () => void;
      @Builder messageBody() { WorkflowCallCard() this.inlineEdit() }
    }
    struct ConversationMessageBubble { @Builder messageBody() { MarkdownText() } }
    struct ConversationReplyAttribution { build() { ReplyModelLabel() } }`,
  [stream]: cards.replace('WorkflowCallCard, ', '').replace(', ChildSessionCard', '') + `
    struct ConversationStreamOverlay {
      @BuilderParam navigation: () => void;
      @Builder readingContent() { WorkflowSection() this.navigation() }
    }
    struct ConversationLatestOverlay { @BuilderParam latestControl: () => void; build() { this.latestControl() } }
    struct ConversationStreamActivity { build() {} }`,
};

test('message and stream splits conserve each provider, nested builder, shared declaration and host action', () => {
  assert.deepEqual(checkTrees(messageSplit, prior), []);
  const cases = [];
  for (const [path, from, to, error] of [
    [host, 'ChildSessionCard()', '', /split loses .*ChildSessionCard in messageBody/],
    [host, 'ConversationStreamActivity()', '', /split loses .*ConversationStreamActivity in messageBody/],
    [host, "Button('More').onClick(() => this.more())", '', /migration loses Button more/],
    [row, 'ReplyModelLabel()', '', /split loses .*ReplyModelLabel in ConversationReplyAttribution.build/],
    [stream, 'WorkflowSection()', '', /split loses .*WorkflowSection in readingContent/],
    [row, 'WorkflowCallCard()', 'WorkflowCallCard() WorkflowCallCard()', /new .*WorkflowCallCard in messageBody/],
    [row, 'MarkdownText()', 'MarkdownText() MarkdownText()', /new .*MarkdownText in ConversationMessageBubble.messageBody/],
    [row, 'ConversationMessageBubble {', 'Other {', /new .*MarkdownText in Other.messageBody/],
    [stream, 'readingContent()', 'build()', /new .*WorkflowSection in build/],
    [stream, '{ WorkflowSection }', '{ WorkflowSection, WorkflowCallCard }', /new .*WorkflowCallCard in import/],
    [row, markdown, markdown + markdown, /new .*MarkdownText.named in import declaration/],
    [child, 'Card() Card()', 'Card() Card() Card()', /new .*RowCard in transcriptList/],
  ]) {
    const changed = { ...messageSplit, [path]: messageSplit[path].replace(from, to) };
    cases.push([changed, prior, error, from]);
  }
  // After the split, the shared provider cannot be transferred between fragments.
  const switched = { ...messageSplit, [row]: messageSplit[row].replaceAll('WorkflowCallCard', 'WorkflowSection'),
    [stream]: messageSplit[stream].replaceAll('WorkflowSection', 'WorkflowCallCard') };
  cases.push([switched, messageSplit, /ConversationMessageRow\.ets: new .*WorkflowSection in messageBody/, 'row ownership'],
    [switched, messageSplit, /ConversationStreamOverlay\.ets: new .*WorkflowCallCard in readingContent/, 'stream ownership']);
  assertRejected(cases);
});

test('message and stream wiring remains exact, private and action-free even against a shallow HEAD', () => {
  const cases = [];
  for (const path of [row, stream]) {
    const name = path.slice('components/'.length, -4);
    const mount = `${name}()`;
    const direct = path === row ? rowWire : streamWire;
    const changedHost = code => ({ ...messageSplit, [host]: code });
    for (const [from, to, error] of [
      [direct, direct.replace(name, `${name} as Alias`), /only Conversation may directly import/],
      [direct, direct.replace('import', 'export'), /only Conversation may directly import/],
      [mount, mount + ' ' + mount, /expected one direct/],
      [mount, '', /expected one direct/],
      [path === row ? 'messageRow(' : 'readingLatestSlot(', 'other(', /expected one direct/],
      [path === row ? mount : 'ConversationLatestOverlay()', '$& Menu() {}', /not a shell action Menu/],
    ]) {
      const changed = changedHost(messageSplit[host].replace(from, to));
      cases.push([changed, changed, error, from]);
    }
    cases.push([{ 'components/Other.ets': direct }, {}, /only Conversation may directly import/, direct]);
    const missing = { ...messageSplit };
    delete missing[path];
    cases.push([missing, messageSplit, /missing governed fragment/, path]);
    for (const [code, error] of [
      ["import { Conversation } from './Conversation';", /is a shell implementation/],
      ["import { sidebarGroupColor } from './SidebarConversationGroups';", /is a shell implementation/],
      ["export * from '../pages/Index';", /is a shell implementation/],
      ["Button('Close').onClick(() => this.onDismiss())", /keep Button/],
      ['Text().onClick(() => this.openReport())', /page action onClick/],
      ['Menu() { Text() }', /shell action Menu/],
      ["this.menuItems.push('report')", /shell display rule menuItems/],
    ]) {
      const changed = { ...messageSplit, [path]: messageSplit[path] + code };
      cases.push([changed, changed, error, code]);
    }
  }
  assertRejected(cases);
});

test('slots cannot be removed, repeated or moved to a namesake builder, even against HEAD', () => {
  const cases = [];
  for (const [path, slots] of [
    [host, ['content', 'questionContent']],
    [child, ['notice', 'welcome', 'history', 'latest', 'unreadSeparatorRow', 'message', 'questionCard', 'workBody', 'processHeader']],
    [row, ['inlineEdit', 'content']], [stream, ['navigation', 'latestControl']]
  ]) {
    for (const slot of slots) {
      const source = messageSplit[path];
      const call = source.match(new RegExp(`this\\.${slot}\\([^)]*\\)`))[0];
      const scope = slot === 'inlineEdit' ? 'messageBody' : 'build';
      for (const code of [source.replace(call, ''), source.replace(call, `${call} ${call}`),
        source.replace(call, '') + ` struct Other { @Builder ${scope}() { ${call} } }`]) {
        const files = { ...messageSplit, [path]: code };
        cases.push([files, files, new RegExp(`calls to slot ${slot} in `), call]);
      }
    }
  }
  const misplaced = { ...messageSplit, [stream]: messageSplit[stream].replace('this.navigation()', '')
    .replace('WorkflowSection()', 'WorkflowSection() } @Builder elsewhere() { this.navigation()') };
  cases.push([misplaced, prior, /expected 1 calls to slot navigation in readingContent/, 'wrong builder']);
  const missing = { ...messageSplit, [row]: messageSplit[row].replace('@BuilderParam inlineEdit', '@Event inlineEdit') };
  cases.push([missing, missing, /missing @BuilderParam ConversationMessageRow.inlineEdit/, 'missing slot declaration']);
  assertRejected(cases);
});

test('the message model allows measurement and platform APIs, never UI dependencies or mounts', () => {
  const path = 'models/ConversationMessages.ets';
  const model = `import type { UIContext } from '@kit.ArkUI';
    import { LengthMetrics } from '@kit.ArkUI';
    import { i18n } from '@kit.LocalizationKit';
    @ObservedV2 class ConversationMessages {
      @Trace lines: Line[] = [];
      measure(ui: UIContext) { return LengthMetrics.vp(ui.px2vp(1)); }
      language() { return i18n.getSystemLanguage(); }
    }`;
  assert.deepEqual(check(path, model), []);
  const cases = [];
  for (const [code, error] of [
    [markdown.replace('./MarkdownText', '../components/MarkdownText'), /cannot import UI/],
    ["import { sidebarGroupColor } from '../components/SidebarConversationGroups';", /cannot import UI/],
    ["import type { View } from '../pages/View';", /cannot import UI/],
    ["export * from '../modules/Feature';", /cannot import UI/],
    ["const page = import('../features/Feature');", /cannot import UI/],
    ["import { ToolGlyph as glyph } from '../design/ToolGlyph'; glyph({});", /cannot import UI/],
    ["import { Button as Tap } from '@kit.ArkUI';", /only permits .*@kit.ArkUI/],
    ["import { ComposeListItem } from '@ohos.arkui.advanced.ComposeListItem';", /cannot import ArkUI module @ohos\.arkui/],
    ["import * as ui from '@kit.ArkUI';", /only permits .*@kit.ArkUI/],
    ['@Builder function extra() {}', /cannot declare @Builder/],
    ['@LocalBuilder extra() {}', /cannot declare @LocalBuilder/],
    ['@ComponentV2 struct Extra { build() {} }', /cannot declare @ComponentV2/],
    ['Column() { Text("extra") }', /cannot mount Text/],
    ['MarkdownText({})', /cannot mount MarkdownText/],
    ['Button("Close").onClick(() => this.onDismiss())', /keep Button/]
  ]) {
    const files = { [path]: model + code };
    cases.push([files, files, error, code]);
  }
  assertRejected(cases);
});

test('a local value alias cannot bypass unchanged UI mount budgets', () => {
  const cases = [];
  for (const [path, name] of [[row, 'MarkdownText'], [child, 'Card'], [host, 'ConversationMessageRow'], [stream, 'WorkflowSection']]) {
    const source = messageSplit[path];
    const typed = `function typed(value: ${name}): ${name} { return value; }
      function list(): ${name}[] { return []; } let maybe: undefined | ${name};
      function check(candidate: Object): boolean { if (${name} === candidate) return true; return false; }`;
    assert.deepEqual(checkTrees({ ...messageSplit, [path]: source + typed }, messageSplit), []);
    for (const assignment of [`Body = ${name}`, `Body = (${name})`, `Body = identity(${name})`,
      `Body = flag ? ${name} : foo()`, `Body = flag ? foo() : ${name}`, `{ Body } = { Body: ${name} }`]) {
      const files = { ...messageSplit, [path]: source + ` const ${assignment}; Body({});` };
      cases.push([files, files, new RegExp(`do not alias imported control ${name}`), assignment]);
    }
  }
  const toolGlyphSource = "import { ToolGlyph } from '../design/ToolGlyph';\n" + messageSplit[stream];
  const toolGlyphAlias = toolGlyphSource + ' const Glyph = ToolGlyph; Glyph({});';
  cases.push([{ ...messageSplit, [stream]: toolGlyphAlias }, { ...messageSplit, [stream]: toolGlyphSource },
    /do not alias imported control ToolGlyph/, 'ToolGlyph alias']);
  assertRejected(cases);
});

test('only the host can bind presentations, including action-free menus and sheets', () => {
  const cases = [];
  for (const path of [child, row, stream, 'models/ConversationMessages.ets']) {
    for (const modifier of ['bindSheet', 'bindContextMenu', 'bindMenu', 'bindPopup', 'bindSelectionMenu', 'showAlertDialog']) {
      const files = { ...messageSplit, [path]: (messageSplit[path] || '') + ` Text('x').${modifier}({});` };
      cases.push([files, files, new RegExp(`keep ${modifier} in Conversation`), `${path}: ${modifier}`]);
    }
  }
  assertRejected(cases);
});

test('shallow fallback depends on a reachable merge base, never on the ref alone', () => {
  python(['-c', `
import sys
sys.path.insert(0, '.')
from shell_boundaries import CheckError, comparison_base
from unittest.mock import Mock
repo = Mock()
repo.run.return_value = b'true'
repo.merge_base.return_value = 'ancestor'
assert comparison_base(repo, None) == 'ancestor'
repo.merge_base.side_effect = CheckError('unreachable')
assert comparison_base(repo, None) == 'HEAD'
repo.merge_base.assert_called_with('origin/main', 'HEAD')
for shallow, base in [(b'false', None), (b'true', 'explicit')]:
    repo.run.return_value = shallow
    try:
        comparison_base(repo, base)
    except CheckError:
        continue
    raise AssertionError('unexpected fallback')
`]);
});

const legacyImport = "import { ExistingSheet } from '../components/ExistingSheet';";
const legacy = `${legacyImport} struct Index { @Builder existingSheet() { ExistingSheet({}) } }`;
const movedSheet = leaves[sheets].replace('build() {}', '@Builder existingSheet() { Moved({}) } build() {}');
const extractedIndex = { ...leaves, [index]: wireIndex('struct Index {}'),
  [sheets]: `import { ExistingSheet as Moved } from './ExistingSheet'; ${movedSheet}` };

test('only a real transfer from the original Index builder funds a fragment', () => {
  const compare = tree => checkTrees(tree, { [index]: legacy });
  assert.deepEqual(compare(extractedIndex), []);
  for (const [tree, reason] of [
    [{ ...extractedIndex, [index]: wireIndex(legacy) }, /not transferred|new mount/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace('Moved({})', 'Moved({}); Moved({})') }, /new mount/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace('existingSheet()', 'otherSheet()') }, /new mount/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace('Moved({})', 'const Other = Moved; Other({})') }, /indirect mounts/],
    [{ ...extractedIndex, [banner]: extractedIndex[banner] + extractedIndex[sheets] }, /not transferred|new mount/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace('ExistingSheet as', 'OtherExport as') }, /new import/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace("'./ExistingSheet'", "'./OtherSheet'") }, /new import/],
    [{ ...extractedIndex, [sheets]: extractedIndex[sheets].replace("'./ExistingSheet'", "'components/ExistingSheet'") }, /new import/],
    [{ ...extractedIndex, [nav]: extractedIndex[nav] + "import { Foreign } from '../models/Foreign';" }, /new import/],
    [{ ...extractedIndex, [nav]: extractedIndex[nav] + "import { Other } from '@kit.Other';" }, /new import/],
    [{ ...extractedIndex, [nav]: extractedIndex[nav] + "import * as S from './ExistingSheet';" }, /explicit named imports/],
    [{ ...extractedIndex, [nav]: extractedIndex[nav] + 'const lazy = import(prefix + suffix);' }, /computed module/]
  ]) assert.match(compare(tree).join('\n'), reason);
});

test('imported ArkUI controls retain their original mount budget; types do not grant runtime imports', () => {
  const kit = "import { CapsuleSegmentButtonV2 } from '@kit.ArkUI';";
  const type = "import type { State } from '../models/State';";
  const base = { [index]: kit + type + 'struct Index { @Builder peerTitle() { CapsuleSegmentButtonV2({}) } }' };
  const moved = kit + type + leaves[nav].replace('this.shellMenu()', 'CapsuleSegmentButtonV2({}); this.shellMenu()');
  const tree = { ...leaves, [index]: extractedIndex[index], [nav]: moved };
  assert.deepEqual(checkTrees(tree, base), []);
  assert.match(checkTrees({ ...tree, [nav]: moved.replace('({})', '({}); CapsuleSegmentButtonV2({})') }, base).join(), /new mount/);
  assert.match(checkTrees({ ...tree, [nav]: moved.replace('import type', 'import') }, base).join(), /new import.*State/);
  for (const alias of ['const Alt = CapsuleSegmentButtonV2; Alt({})',
    'const controls = { Alt: CapsuleSegmentButtonV2 }; controls.Alt({})',
    'const Alt = flag ? fallback() : CapsuleSegmentButtonV2; Alt({})']) {
    const indirect = moved.replace('CapsuleSegmentButtonV2({})', alias);
    for (const before of [base, tree]) {
      assert.match(checkTrees({ ...tree, [nav]: indirect }, before).join(), /CapsuleSegmentButtonV2 directly; indirect mounts/);
    }
  }
  const typed = moved + 'function accept(control: CapsuleSegmentButtonV2): void {} class Derived extends Base { make(): CapsuleSegmentButtonV2 { return x; } }';
  assert.deepEqual(checkTrees({ ...tree, [nav]: typed }, base), []);
  const context = "import type { UIContext } from '@kit.ArkUI'; function show(ui: UIContext): void {}";
  assert.deepEqual(checkTrees({ ...tree, [banner]: context + leaves[banner] }, base), []);
});

test('builder slots keep exact per-builder counts, even when the fragment is already in HEAD', () => {
  for (const [path, from, to, error] of [
    [modals, 'this.quickPaletteSheet()', 'this.phoneSettings()', /sheet phoneSettings: expected 1 anchors, got 2/],
    [fold, 'this.panes()', 'this.panes(); Row().bindSheet(true, this.screen(), {})', /sheet screen: expected 0 anchors/],
    [fold, 'this.panes()', 'this.panes(); this.panes()', /panes in build: expected 1 calls, got 2/],
    [fold, 'this.navigation()', 'this.screen()', /navigation in ShellFoldTopPane.build/],
    [modals, 'this.settings()', 'this.editor()', /settings in phoneSettings/],
    [modals, 'this.palette()', 'const show = this.palette; show()', /invoke builder slot palette directly/],
    [nav, 'this.expandButton()', 'this.expandButton(); this.expandButton()', /expandButton in railShell: expected 1 calls, got 2/],
    [banner, 'this.activeRecording()', '/* this.activeRecording() */', /activeRecording in build: expected 1 calls, got 0/],
    [nav, 'this.compactPlaces()', '', /compactPlaces in ShellPhonePlaces.build: expected 2/],
    [sheets, 'autoChatsSheetContent()', 'wrongBuilder()', /autoChats in autoChatsSheetContent/],
    [sheets, 'this.content()', 'const again = this.content; again()', /invoke builder slot content directly/]
  ]) {
    const changed = { ...extractedIndex, [path]: extractedIndex[path].replace(from, to) };
    for (const before of [{ [index]: legacy }, changed]) assert.match(checkTrees(changed, before).join(), error);
  }
  const moved = leaves[nav].replace('this.agentsList()', '').replace('this.projectRoot()', 'this.projectRoot(); this.agentsList()');
  assert.match(checkTrees({ ...extractedIndex, [nav]: moved }, extractedIndex).join(), /agentsList in railShell/);
});

test('non-UI model fragments cannot take UI dependencies or mount native or local components', () => {
  for (const path of Object.keys(models)) {
    for (const [code, error] of [
      ["import { ExistingSheet } from '../components/ExistingSheet';", /non-UI fragment cannot import components\/ExistingSheet/],
      ["import { sidebarGroupColor } from '../components/SidebarConversationGroups';", /cannot import components\/SidebarConversationGroups/],
      ["import type { Page } from '../pages/Page';", /non-UI fragment cannot import pages\/Page/],
      ["import { CapsuleSegmentButtonV2 } from '@kit.ArkUI';", /non-UI fragment cannot import runtime symbols from package:@kit\.ArkUI/],
      ["import { Button as Item } from '@ohos.arkui.component';", /non-UI fragment cannot import runtime symbols/],
      ["function render() { Text('extra') }", /non-UI fragment cannot mount Text/],
      ['function render() { ExistingSheet({}) }', /non-UI fragment cannot mount ExistingSheet/]
    ]) {
      const changed = { ...extractedIndex, [path]: code };
      for (const before of [{ [index]: legacy }, changed]) assert.match(checkTrees(changed, before).join(), error);
    }
  }
});

test('model imports come from Index only at extraction, then ratchet against each model alone', () => {
  const [commands, phone] = Object.keys(models);
  const dep = "import { ResourceRow } from './Wire';";
  const base = { [index]: dep.replace('./Wire', '../models/Wire') + legacy };
  const tree = { ...extractedIndex, [commands]: dep };
  assert.deepEqual(checkTrees(tree, base), []);
  assert.deepEqual(checkTrees(tree, tree), []);
  assert.match(checkTrees(tree, { [index]: legacy }).join(), /ShellNavigationCommands.*new import models\/Wire.ResourceRow/);
  assert.match(checkTrees({ ...tree, [commands]: '', [phone]: dep }, tree).join(), /ShellPhoneNavigation.*new import models\/Wire.ResourceRow/);
  assert.match(checkTrees(tree, { ...tree, [commands]: dep.replace('import', 'import type') }).join(), /new import models\/Wire.ResourceRow/);
});

test('not even a shared helper permits a new component or a fragment to import a host', () => {
  const shared = "import { sidebarGroupColor } from './SidebarConversationGroups';";
  const fromHost = "export { Conversation } from './Conversation';";
  for (const path of [nav, banner, sheets, fold, modals, 'components/New.ets']) {
    for (const dep of [shared, fromHost]) {
      assert.match(checkTrees({ ...extractedIndex, [path]: (extractedIndex[path] ?? '') + dep }, { [index]: legacy }).join(),
        /cannot acquire a shell host dependency/);
    }
  }
  for (const path of ['pages/Report.ets', 'components/ShellOverlayHost.ets', 'core/Route.ts']) {
    assert.match(check(path, "export * from '../components/ShellBannerOverlayHost';").join(), /private Index fragment/);
  }
});

test('all fragment mounts are required exactly once in their own Index builders', () => {
  const edit = fn => checkTrees({ ...extractedIndex, [index]: fn(extractedIndex[index]) }, extractedIndex).join('\n');
  for (const entries of Object.values(components)) {
    for (const name of Object.keys(entries)) {
      assert.match(edit(src => src.replace(`${name}({})`, `/* ${name}({}) */`)), new RegExp(`mount .*${name} exactly once`));
    }
  }
  for (const [from, to] of [
    ['ShellDrawerBackdrop({})', 'ShellDrawerBackdrop({}); ShellDrawerBackdrop({})'],
    ['ShellDrawerBackdrop({})', 'ShellDrawerBackdrop({}); const again = ShellDrawerBackdrop; again({})'],
    ['peerTitle()', 'otherTitle()'],
    ["from '../components/ShellNavigationHost'", "from '../components/Other'"],
    ['import { ShellBannerOverlayHost }', 'import { ShellBannerOverlayHost, Foreign }'],
    ['import { ShellTransientSheets }', 'import type { ShellTransientSheets }']
  ]) assert.match(edit(src => src.replace(from, to)), /exactly once|private Index fragment/);
  assert.equal(edit(src => src.replace('ShellPeerTitle,', 'ShellPeerTitle as Title,').replace('ShellPeerTitle({})', 'Title({})')), '');
  const missing = { ...extractedIndex };
  delete missing[nav];
  assert.match(checkTrees(missing, extractedIndex).join(), /missing fragment file/);
});

test('landed fragments ratchet independently and cannot publish new actions anywhere', () => {
  assert.deepEqual(checkTrees(extractedIndex, extractedIndex), []);
  assert.match(checkTrees({ ...extractedIndex, [sheets]: leaves[sheets], [banner]: extractedIndex[banner] + extractedIndex[sheets] }, extractedIndex).join(),
    /new import|new mount/);
  for (const [path, delta, reason] of [
    [nav, 'function extra() { MenuItem({}).onClick(() => this.openReport()) }', /openReport/],
    [sheets, 'struct Extra { build() { Button().onClick(() => this.onConfirm()) } }', /onConfirm/],
    [banner, 'struct Extra { build() { Row().onTouch(() => this.openReport()) } }', /onTouch/],
    [banner, 'function extra() { MenuRow({ action: () => this.openReport() }) }', /openReport/],
    [nav, 'struct Extra { build() { ShellDrawerLabel({}) } }', /only Index can mount/],
    [banner, "import { ShellTopScrim } from './ShellNavigationHost';", /private Index fragment/]
  ]) assert.match(checkTrees({ ...extractedIndex, [path]: extractedIndex[path] + delta }, extractedIndex).join(), reason);
});

const dock = 'components/ConversationDecisionDock.ets';
const dockModel = 'models/ConversationDecisionDockModel.ets';
const pending = "import { AgentPendingCards } from './AgentPendingCards';";
const dockWire = "import { ConversationDecisionDock, ConversationInteractionDock } from './ConversationDecisionDock';";
const dockInput = "import { ConversationDecisionDockModel } from '../models/ConversationDecisionDockModel';";
const priorDock = { ...extracted, [host]: pending + "import { UIContext } from '@kit.ArkUI';" + newHost.replace('struct Conversation {', `struct Conversation {
    @Builder blockingContent() { AgentPendingCards() Button('More').onClick(() => this.more()) }
    @Builder interactionContent() { Button('Retry').onClick(() => this.retry()) }`) };
const dockSplit = {
  ...extracted,
  [host]: dockWire + dockInput + newHost.replace('struct Conversation {', `struct Conversation {
    @Builder decisionDock() { ConversationDecisionDock({ dock: this.dock, history: this.branchReadOnlyComposer, editor: this.composer, tasks: this.taskDock, fallback: this.blockingContent }) }
    @Builder interactionPane() { ConversationInteractionDock({ dock: this.dock, controls: this.interactionContent }) }
    @LocalBuilder blockingContent() { Button('More').onClick(() => this.more()) }
    @LocalBuilder interactionContent() { Button('Retry').onClick(() => this.retry()) }`),
  [dock]: pending + dockInput + `
    @ComponentV2 export struct ConversationDecisionDock {
      @BuilderParam history: () => void;
      @BuilderParam editor: () => void;
      @BuilderParam tasks: () => void;
      @BuilderParam fallback: () => void;
      build() { Column() {
        if (this.pendingHost === 'agent') { AgentPendingCards() this.history() this.editor() }
        else { this.tasks() } this.fallback()
      } }
    }
    @ComponentV2 export struct ConversationInteractionDock {
      @BuilderParam controls: () => void;
      build() { Column() { this.controls() } }
    }`,
  [dockModel]: `import type { UIContext } from '@kit.ArkUI';
    @ObservedV2 export class ConversationDecisionDockModel {
      @Trace height: number = 0;
      measure(ui: UIContext): number { return ui.px2vp(this.height); }
    }`
};

test('the decision dock inherits only the pending card; both action containers stay in Conversation', () => {
  assert.deepEqual(checkTrees(dockSplit, priorDock), []);
  assert.deepEqual(checkTrees(dockSplit, dockSplit), []);
  const withoutModel = { ...dockSplit };
  delete withoutModel[dockModel];
  for (const before of [priorDock, dockSplit]) {
    assert.match(checkTrees(withoutModel, before).join('\n'), /missing governed model/);
  }
  const cases = [];
  for (const [file, from, to, error] of [
    [dock, 'AgentPendingCards()', '', /split loses .*AgentPendingCards/],
    [dock, 'AgentPendingCards()', 'AgentPendingCards() AgentPendingCards()', /new .*AgentPendingCards in build/],
    [host, `Button('Retry').onClick(() => this.retry())`, '', /migration loses Button/],
    [host, 'ConversationDecisionDock({', 'ConversationDecisionDock() ConversationDecisionDock({', /expected one direct ConversationDecisionDock/],
    [host, 'interactionPane()', 'otherPane()', /expected one direct ConversationDecisionDock/],
    [host, 'decisionDock() {', `decisionDock() { Button('More').onClick(() => this.more())`, /decisionDock wires the fragment/],
    [host, 'editor: this.composer', 'editor: this.taskDock', /bind ConversationDecisionDock.editor directly/],
    [host, 'controls: this.interactionContent', 'controls: this.blockingContent', /bind ConversationInteractionDock.controls directly/],
    [host, 'dock: this.dock, history:', 'dock: this.other, history:', /bind ConversationDecisionDock.dock directly/],
    [host, 'dock: this.dock, controls:', 'controls:', /bind ConversationInteractionDock.dock directly/],
    [dock, dockInput, '', /expected one direct dock model input/],
    [dock, dockInput, dockInput.replace('Model }', 'Model as Other }'), /do not alias imported UI/],
    [dock, 'this.tasks() } this.fallback()', 'this.fallback() } this.tasks()', /tasks only in the non-agent branch/],
    [dock, 'this.tasks() } this.fallback()', 'this.tasks() this.fallback() }', /fallback after the branch/],
    [dock, "=== 'agent'", "=== 'assistant'", /tasks only in the non-agent branch/],
    [dock, 'this.editor()', 'this.editor(this.dock)', /dock slot editor must be parameterless/],
    [dock, 'this.editor()', 'this.editor() this.editor()', /expected 1 calls to slot editor in build, found 2/],
    [dock, 'this.controls()', '', /expected 1 calls to slot controls in ConversationInteractionDock.build/],
    [dock, 'this.tasks()', 'const extra = this.tasks;', /invoke slot tasks directly/],
    [dock, 'this.history()', 'this.history() this.controls()', /expected 0 calls to slot controls in build/],
    [dock, '@BuilderParam fallback', '@BuilderParam unexpected', /unexpected or missing @BuilderParam/],
    [dock, pending, "import { AgentPendingCards as Cards } from './AgentPendingCards';", /do not alias imported UI/],
    [dock, 'this.controls()', 'this.controls() const indirect = AgentPendingCards;', /do not alias imported control/],
    [dock, 'this.controls()', 'this.controls() ConversationDecisionDock()', /only Conversation can mount/],
  ]) {
    const after = { ...dockSplit, [file]: dockSplit[file].replace(from, to) };
    cases.push([after, priorDock, error, to || from]);
  }
  for (const code of [dockWire, dockInput, dockInput.replace('import', 'export')]) {
    cases.push([{ ...dockSplit, 'components/Other.ets': code }, dockSplit, /only Conversation/, code]);
  }
  assertRejected(cases);
});

test('a landed dock and model reject UI aliases, new inputs, controls and presentation leaks even at HEAD', () => {
  const cases = [];
  for (const file of [dock, dockModel]) {
    for (const [code, error] of [
      ['this.ui.bindContentCover(true, this.body)', /keep bindContentCover in Conversation/],
      ['AlertDialog.show({})', /keep AlertDialog\.show in Conversation/],
      ['new CustomDialogController({})', /keep CustomDialogController in Conversation/],
      ...['AlertDialog', 'ActionSheet', 'TextPickerDialog', 'DatePickerDialog', 'TimePickerDialog', 'CalendarPickerDialog']
        .map(name => [`${name}?.show?.({})`, new RegExp(`keep ${name}\\.show in Conversation`)]),
      ...['bindSheet', 'bindContextMenu', 'bindMenu', 'bindPopup', 'bindSelectionMenu', 'showAlertDialog', 'bindTips',
        'openCustomDialog', 'openCustomDialogWithOptions', 'updateCustomDialog', 'closeCustomDialog', 'showDialog', 'showActionMenu']
        .map(name => [`this.ui?.${name}?.()`, new RegExp(`keep ${name} in Conversation`)]),
      ["import { Button as B } from '@kit.ArkUI'; B()", /no runtime ArkUI/],
      ["import { ComposeListItem } from '@ohos.arkui.advanced.ComposeListItem';", /no runtime ArkUI/],
      ['Button().onClick(() => this.more())', /keep page action/],
      ['MenuItem({ action: () => this.onDismiss() })', /keep MenuItem/],
      ["this.actionIds.push('extra')", /keep shell display rule/]
    ]) {
      const after = { ...dockSplit, [file]: dockSplit[file] + code };
      cases.push([after, after, error, code]);
    }
    cases.push([{ ...dockSplit, [file]: dockSplit[file] + "import { other } from '../core/Other';" }, dockSplit, /new import core\/Other/, file]);
  }
  for (const [code, error] of [
    ...['components/Other', 'pages/Index', 'features/Chat', 'modules/Other', 'components/ConversationControllers']
      .map(name => [`import type { View } from '../${name}';`, /cannot import UI/]),
    ["import { LengthMetrics } from '@kit.ArkUI';", /no runtime ArkUI/],
    ["import type { Button } from '@kit.ArkUI';", /unapproved ArkUI types/],
    ['@Builder function extra() {}', /cannot declare @Builder/],
    ['@ComponentV2 struct Extra { build() {} }', /cannot declare @ComponentV2/],
    ['Column() { Text(1) }', /cannot mount Column/],
    ['Repeat<Item>(rows)', /cannot mount Repeat/]
  ]) {
    const after = { ...dockSplit, [dockModel]: dockSplit[dockModel] + code };
    cases.push([after, after, error, code]);
  }
  assertRejected(cases);
});

test('governed fragments reject content covers, dialogs and action menus before and after extraction', () => {
  const cases = [];
  for (const path of [fold, modals, routes, launch]) {
    for (const api of ['bindContentCover', 'openCustomDialog', 'showDialog', 'showActionMenu']) {
      const receiver = api === 'bindContentCover' ? 'Row()' : 'promptAction';
      const files = { ...extractedIndex, [path]: extractedIndex[path] + ` function extra() { ${receiver}.${api}({}) }` };
      // Even a landed copy containing the call must not grandfather it.
      for (const before of [{ [index]: legacy }, extractedIndex, files]) {
        cases.push([files, before, new RegExp(`unexpected presentation ${api}`), `${path}: ${api}`]);
      }
    }
  }
  assertRejected(cases);
});

test('workbench and modal inputs are private and new model budgets are independent', () => {
  const dep = "import { ResourceRow } from './Wire';";
  const base = { [index]: dep.replace('./Wire', '../models/Wire') + legacy };
  const tree = { ...extractedIndex, [launch]: dep,
    [fold]: "import { ShellWorkstation } from '../models/ShellWorkstation';" + leaves[fold],
    [modals]: "import { ShellRoutes } from '../models/ShellRoutes';" + leaves[modals] };
  assert.deepEqual(checkTrees(tree, base), []);
  assert.deepEqual(checkTrees(tree, tree), []);
  assert.match(checkTrees({ ...tree, [launch]: '', [routes]: dep }, tree).join(), /ShellRoutes.*new import models\/Wire.ResourceRow/);
  for (const [path, code, failure] of [
    [fold, "import { ShellRoutes } from '../models/ShellRoutes';", /private Index fragment/],
    [modals, "import { ShellWorkstation } from '../models/ShellWorkstation';", /private Index fragment/],
    [fold, "function add() { Button('extra').onClick(() => this.openNew()) }", /fragment cannot publish/],
    [modals, 'function add() { Menu() {} }', /new action/],
    [modals, 'function extra() { Row().bindPopup(true, {}) }', /unexpected presentation bindPopup/],
    [modals, 'function extra() { Row().bindSheet?.(true, content) }', /unexpected optional presentation bindSheet/],
    [fold, "function extra() { Button('Close') }", /fragment cannot publish Button/],
    [fold, "function extra() { Button('Close').onClick(() => this.dismiss()) }", /keep Button in Index/],
    [fold, "import { Panel } from './Panel'; const Alt = enabled ? other() : Panel;", /indirect mounts/],
    [modals, "import { Sheet } from '@kit.ArkUI'; const Alt = enabled ? other() : Sheet;", /indirect mounts/]
  ]) {
    const changed = { ...tree, [path]: code + tree[path] };
    for (const before of [base, changed]) assert.match(checkTrees(changed, before).join(), failure);
  }
});
