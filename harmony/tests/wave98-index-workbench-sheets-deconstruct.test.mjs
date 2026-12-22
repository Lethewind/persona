import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as startup from '../entry/src/main/ets/core/NewAgentStart.ts';
import * as worktrees from '../entry/src/main/ets/core/AgentWorktree.ts';
import { resolveInChatScreenMode } from '../entry/src/main/ets/core/SupervisionFleet.ts';
import { isInspectorMaximizedForPosture } from '../entry/src/main/ets/core/WorkstationLayout.ts';

const read = name => readFileSync(new URL(`../entry/src/main/ets/${name}.ets`, import.meta.url), 'utf8');
const index = read('pages/Index');
const fold = read('components/ShellFoldWorkbenchHost');
const modals = read('components/ShellModalSheetsHost');
const routes = read('models/ShellRoutes');
const launch = read('models/ShellAgentLaunch');

function component(source, name) {
  const match = source.match(new RegExp(`@ComponentV2\\s+export struct ${name} \\{[^]*?^}`, 'm'));
  assert.ok(match, name);
  return match[0];
}

function method(source, name) {
  const match = source.match(new RegExp(`^  (?:private )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, name);
  return match[0];
}

// Execute the real builders with only native containers and their modifiers stubbed.
function instance(body, scope) {
  const code = stripTypeScriptTypes(`class Host { ${body} }`);
  const Host = new Function(...Object.keys(scope), `return ${code}`)(...Object.values(scope));
  return new Host();
}

test('Index is below 4,000 lines and delegates each V2 surface once with a single container root', () => {
  assert.ok(index.trimEnd().split('\n').length < 4000);
  for (const [file, name, root] of [
    [fold, 'ShellFoldWorkbenchHost', 'Row'], [fold, 'ShellFoldTopPane', 'Column'],
    [fold, 'ShellFoldScreenPane', 'Row'], [modals, 'ShellModalSheetsHost', 'Stack']
  ]) {
    const body = method(component(file, name), 'build');
    assert.equal(index.split(`${name}({`).length - 1, 1, name);
    assert.match(body, new RegExp(`^  build\\(\\) \\{\\n    ${root}\\(\\) \\{`));
    assert.deepEqual(body.split('\n').filter(line => /^    [^ .}]/.test(line)), [`    ${root}() {`]);
    assert.equal(body.split('\n').filter(line => /^    }/.test(line)).length, 1);
  }
  assert.match(index, /if \(this\.routes\.showInChatSplitScreen\(\)\) \{\s+ShellFoldScreenPane\(\{ screen: \(\): void => this\.inChatScreenPanelContent\(false\)/);
  assert.match(index, /if \(this\.workstation\.showDetachedCodePane\(\) && !this\.hoverSplit\.active\)/);
  assert.match(index, /if \(this\.hoverSplit\.active\) \{[^]*?ShellHoverDeck\(\{[^]*?deckHeightVp: this\.hoverSplit\.bottomPaneHeightVp/);
  for (const [, paths] of index.matchAll(/@Monitor\(([^)]+)\)/g)) {
    for (const [, root] of paths.matchAll(/'(\w+)/g)) {
      assert.match(index, new RegExp(`@(?:Local (?:private )?|Computed get )${root}\\b`), root);
    }
  }
  for (const [owner, source] of [['routes', routes], ['launch', launch]]) {
    assert.match(source, /@ObservedV2\s+export class Shell/);
    for (const [, paths] of index.matchAll(/@Monitor\(([^)]+)\)/g)) {
      for (const [, name] of paths.matchAll(new RegExp(`'${owner}\\.(\\w+)`, 'g'))) {
        assert.match(source, new RegExp(`@Trace ${name}:`), `${owner}.${name}`);
      }
    }
  }
  for (const source of [routes, launch, fold, modals]) {
    assert.doesNotMatch(source, /\b(?:Button|MenuItem|Menu)\(|\.onClick\(|\.id\(|\b(?:any|unknown)\b/);
  }
});

test('Wave 97 action bindings, placement sources and all 121 hook expressions retain their owners', () => {
  // Sorted multisets from 368eeae24f, not just counts. No history required in a shallow checkout.
  const snapshot = JSON.parse(execFileSync('python3', ['-IB', '-c', `
import hashlib, json, sys
sys.path.insert(0, '.')
from shell_boundaries import CATALOG, ROOT, ETS, native
p = native.INDEX
text = (ROOT / p).read_text()
actions = native.snapshot({p: text}, CATALOG, native.Source, {p})
placements = native.projections(p, native.Source(text, 'ets'))
hooks = []
for path in ['pages/Index', 'components/ShellNavigationHost', 'components/ShellBannerOverlayHost', 'components/ShellTransientSheets']:
    src = native.Source((ROOT / ETS / (path + '.ets')).read_text(), 'ets')
    w = src.words
    hooks.extend((path, ''.join(w[i+2:src.ends[i+1]])) for i, t in enumerate(w)
                 if t == 'id' and w[i-1] == '.' and w[i+1] == '(')
def stamp(entries):
    rows = sorted(entries)
    return len(rows), hashlib.sha256(json.dumps(rows).encode()).hexdigest()
print(json.dumps([stamp(actions.elements()), stamp(placements), stamp(hooks)]))
`], { cwd: new URL('../scripts/', import.meta.url), encoding: 'utf8' }));
  assert.deepEqual(snapshot, [
    [155, '009e2abb1734ae137e4177f72cd51df81b0567841d2f5d013f70249b12d6c76c'],
    [40, '24244f86bd65b760138b714c97d750d52ec47f04e53ffe13dcaefd04f48ed977'],
    [121, '3800bd96fa19aaa2f982c3771b024ac9fe8f1eb7d065d13ec8670c0fa73d15bf']
  ]);
});

test('retained workbench follows posture, focus, window, tab and detail-owner updates', () => {
  let panel;
  const events = [];
  const body = method(component(fold, 'ShellFoldWorkbenchHost'), 'build')
    .replace('Row() {', '{').replace("}.width('100%').height('100%')", '}');
  const host = instance(body, { FoldInspectorPanel: props => { panel = props; }, isInspectorMaximizedForPosture });
  const workstation = {
    showFoldInspector: () => workstation.open, activeFoldLayout: { posture: 'wide', detailMin: 420 },
    workstationLayout: { maximizedByPosture: { tri: true }, codeDetached: false },
    effectiveInspectorWidth: () => 320, effectiveMasterWidthVp: () => 260, effectiveWindowWidthVp: () => 1400,
    foldPostureLabel: () => 'wide', isTriFoldPosture: () => workstation.activeFoldLayout.posture === 'tri',
    canDetachCodeNow: () => true, canPopOutWindowNow: () => true, canFloatPulseNow: () => false, wide: () => true,
    foldWorkbenchTab: 1, foldWorkbenchTabSignal: 0, paneFocusRingVisible: true, focusedPane: 'master',
    persistFoldWorkbenchTab: tab => events.push(tab), togglePopOutWindow: (...args) => events.push(args),
    setFoldInspectorOpen: open => { workstation.open = open; }
  };
  Object.assign(host, { workstation, floatWindow: {}, panes: () => events.push('panes'), onOpenTools: tab => events.push(tab) });
  host.build();
  assert.equal(panel, undefined);
  workstation.open = true;
  host.build();
  assert.equal(panel.paneFocused, false);
  assert.equal(panel.isMaximized, false);
  panel.onFocusPane();
  panel.onTabChanged(1);
  panel.onTabChanged(2);
  panel.onOpenToolsTab(3);
  Object.assign(workstation, { activeFoldLayout: { posture: 'tri', detailMin: 510 }, foldWorkbenchTab: 2, foldWorkbenchTabSignal: 1 });
  host.floatWindow.screenSubWindowMachineId = 'machine';
  host.shownName = 'tools';
  host.detailModel = { selectWorkspaceTab: tab => events.push(['detail', tab]) };
  host.build();
  assert.deepEqual([panel.isTriFold, panel.isMaximized, panel.paneFocused, panel.detailMinVp, panel.initialTab,
    panel.tabSignal, panel.screenWindowMachineId], [true, true, true, 510, 2, 1, 'machine']);
  panel.onOpenToolsTab(4);
  panel.onPopOutScreenWindow('target');
  panel.onClose();
  assert.equal(workstation.open, false);
  assert.deepEqual(events, ['panes', 'panes', 2, 3, 'panes', ['detail', 4], ['screen', 'target']]);
});

test('the same top pane switches between weighted navigation and measured tabletop height', () => {
  const changes = [];
  const chain = { width: () => chain, height: h => { changes.push(h); return chain; }, layoutWeight: w => changes.push(w) };
  const body = method(component(fold, 'ShellFoldTopPane'), 'build').replace('Column() {', '{').replace('}\n    .width', '}; chain.width');
  const host = instance(body, { chain });
  host.navigation = () => changes.push('navigation');
  host.workstation = { hoverSplit: { active: false } };
  host.build();
  host.workstation.hoverSplit = { active: true, topPaneHeightVp: 430 };
  host.build();
  assert.deepEqual(changes, ['navigation', 'auto', 1, 'navigation', 430, 0]);
});

test('modal back, picker detents and late phone screen dismissals use the current window and generation', () => {
  const state = instance(['openInChatScreen', 'closeInChatScreen', 'releaseInChatScreen', 'screenDisappeared', 'showInChatSplitScreen']
    .map(name => method(routes, name)).join('\n'), { resolveInChatScreenMode });
  const anchors = new Map();
  const chain = { width: () => chain, height: () => chain, bindSheet: (visible, name, options) => anchors.set(name, { visible, options }) };
  const builder = method(modals, 'build').replaceAll('$$this.', 'this.').replace('Stack() {', '{').replace('}.width(0).height(0)', '}');
  assert.match(modals, /@Monitor\('wide'\)\s+private screenLayoutChanged\(/);
  let anchorKey;
  const host = instance(method(modals, 'screenLayoutChanged') + '\n' + builder, { Column: () => chain,
    ForEach: (values, render, key) => values.forEach(value => { anchorKey = key(value); render(value); }),
    SheetType: {}, SheetSize: { LARGE: 'large' }, Colors: {}, DismissReason: { PRESS_BACK: 'back' }, tr: key => key,
    forwardRestingDetent: modals.match(/const forwardRestingDetent = '([^']+)'/)[1] });
  for (const [, name] of modals.matchAll(/@Builder (\w+)\(/g)) host[name] = () => name;
  Object.assign(host, { routes: state, unpaired: true, wide: false, chatForward: { expanded: false }, conversationGroupActions: {} });
  Object.assign(state, { screenPhonePresentationToken: 0, wide: () => host.wide, shownName: 'session', detailModel: { connected: true }, screenGeneration: 0,
    phoneSettingsShown: true, phoneSettingsPage: 'machines', backPhoneSetting: () => { state.phoneSettingsPage = ''; } });
  const row = id => ({ id, kind: 'machine', key: () => id });
  state.openInChatScreen(row('first'), { id: 'chat' });
  host.build();
  const first = anchors.get('inChatScreenSheetSystem');
  assert.ok(first.visible);
  assert.equal(anchors.get('forwardPickerContent').options.detentSelection, '56.875%');
  const dismiss = { reason: 'back', count: 0, dismiss() { this.count++; } };
  const settings = anchors.get('phoneSettings').options;
  settings.onWillDismiss(dismiss);
  assert.equal(state.phoneSettingsPage, '');
  assert.equal(dismiss.count, 0);
  settings.onWillDismiss(dismiss);
  assert.equal(dismiss.count, 1);
  assert.equal(state.phoneSettingsShown, false);
  first.options.onWillDismiss(dismiss);
  assert.equal(state.inChatScreenOpen, false);
  assert.equal(state.inChatScreenRow.id, 'first');
  state.openInChatScreen(row('second'), { id: 'other' });
  host.chatForward.expanded = true;
  host.build();
  assert.equal(anchors.get('forwardPickerContent').options.detentSelection, 'large');
  first.options.onWillDismiss(dismiss);
  first.options.onDisappear();
  assert.equal(state.inChatScreenRow.id, 'second');
  assert.equal(state.inChatScreenOpen, true);
  const second = anchors.get('inChatScreenSheetSystem');
  host.wide = true;
  host.screenLayoutChanged();
  host.build();
  second.options.onDisappear();
  assert.equal(anchors.get('inChatScreenSheetSystem').visible, false);
  assert.equal(state.showInChatSplitScreen(), true);
  const generation = state.screenGeneration, token = state.screenPhonePresentationToken, oldKey = anchorKey;
  host.wide = false;
  host.screenLayoutChanged();
  host.build();
  assert.equal(state.screenGeneration, generation);
  assert.ok(state.screenPhonePresentationToken > token);
  assert.notEqual(anchorKey, oldKey, 'ArkUI must recreate the phone anchor');
  second.options.onWillDismiss(dismiss);
  second.options.onDisappear();
  assert.equal(state.inChatScreenOpen, true, 'a late phone dismissal cannot close a second presentation of the same screen');
  assert.equal(state.inChatScreenRow.id, 'second');
  assert.equal(state.inChatScreenSession.id, 'other');
  host.wide = true;
  host.screenLayoutChanged();
  state.closeInChatScreen();
  assert.equal(state.inChatScreenRow, undefined);
  host.wide = false;
  state.openInChatScreen(row('third'), { id: 'third' });
  host.build();
  const third = anchors.get('inChatScreenSheetSystem');
  third.options.onWillDismiss(dismiss);
  host.wide = true;
  third.options.onDisappear();
  assert.equal(state.inChatScreenRow, undefined, 'unfold during dismissal releases the closed screen');
  assert.equal(state.inChatScreenSession, undefined);
});


test('sheet cleanup cannot cancel a replacement launch or dismiss a busy form', () => {
  const events = [];
  const controller = instance(method(launch, 'formDisappeared') + '\n' + method(launch, 'clearFormTransientState'), {});
  Object.assign(controller, { sheetKind: 'newagent', agentFormRevision: 1, agentWaitingForReconnect: true,
    newAgentAttachments: { cancelUploads: () => events.push('cancel'), reset: () => events.push('reset') },
    agentReconnectRetry: { disarm: () => events.push('disarm') }, closeAgentPanel: () => events.push('panel') });
  const page = instance(method(index, 'formSheetOptions'), { SheetKeyboardAvoidMode: { RESIZE_ONLY: 'resize' } });
  Object.assign(page, { sheetKind: 'newagent', launch: controller, usesCustomSheetHeader: () => true,
    phone: { compactFormHeight: () => 500 }, creatingAgent: true });
  Object.defineProperty(page, 'agentFormRevision', { get: () => controller.agentFormRevision });
  const old = page.formSheetOptions(true);
  const dismiss = { dismiss: () => events.push('dismiss') };
  old.onWillDismiss(dismiss);
  assert.deepEqual(events, []);
  page.creatingAgent = false;
  page.agentPanel = 'folder';
  old.onWillDismiss(dismiss);
  controller.agentFormRevision++;
  old.onWillDismiss(dismiss);
  old.onDisappear();
  assert.deepEqual(events, ['panel']);
  assert.equal(controller.agentWaitingForReconnect, true);
  page.agentPanel = '';
  const current = page.formSheetOptions(true);
  current.onWillDismiss(dismiss);
  current.onDisappear();
  assert.deepEqual(events, ['panel', 'dismiss', 'cancel', 'reset', 'disarm']);
  assert.equal(controller.agentWaitingForReconnect, false);
});

// Run the real observed classes, including initial field values and getters. Replace only
// ArkUI decorators, native services and unrelated catalogs at the boundary.
function nativeClass(source, name, deps = {}, prelude = '') {
  const body = source.match(new RegExp(`export class ${name} \\{[^]*?^}`, 'm'))[0];
  const code = stripTypeScriptTypes(prelude + '\n' + body.replace('export ', '').replace(/@(Trace|Computed) /g, ''));
  return new Function(...Object.keys(deps), `${code}\nreturn ${name};`)(...Object.values(deps));
}
const Wire = nativeClass(read('models/Wire'), 'Wire');
const ResourceRow = nativeClass(read('models/Wire'), 'ResourceRow');
const util = { generateRandomUUID: () => 'message-op' };
const NewAgentAttachments = nativeClass(read('models/NewAgentAttachments'), 'NewAgentAttachments', {
  ...startup, util, ChatImagePayload: class { constructor(mime, data) { Object.assign(this, { mime, data }); } }
});
const machine = id => ({ id, group: 'group', manager: 'manager', data: () => ({ home: `/home/${id}` }) });
function account() {
  return {
    connected: true, generation: 1, profile: { id: 'group', manager: 'manager' }, directoryMachines: [machine('a'), machine('b')],
    scope() { return this.profile.id + ':' + this.profile.manager; }, connectionGeneration() { return this.generation; },
    owns(generation, scope) { return generation === this.generation && scope === this.scope(); },
    operationBlocked: () => false, saved: [], async saveView(key, data) { this.saved.push([key, data]); },
    async loadView() { return ''; }, async viewFor() { return this; }, imageLimits: () => ({ requestBytes: 4096 }),
    errors: [], reportError(error) { this.errors.push(error.message); }, async createAgent() { return { id: 'session' }; }
  };
}
const ShellAgentLaunch = nativeClass(launch, 'ShellAgentLaunch', {
  ...startup, ...worktrees, Wire, NewAgentAttachments, client: { windowModel: account },
  AgentLaunchChoices: class { clear() {} startEfforts() { return []; } }, RecentAgentSetup: class {},
  rememberAgentSetup: (_, setup) => [setup], recentLaunchDirectories: () => [],
  WorktreeActions: class {
    close() {}
    static createAgentWorktree(owner) { return owner.add(); }
    static removeAgentWorktree(owner, ...args) { return owner.remove(...args); }
  }
});
function launchFixture() {
  const owner = account(), events = [], catalog = { projects: [], refresh() {} };
  const host = {
    model: () => owner, projectCatalog: () => catalog, closeReader() {}, intent: 1, navigationIntent: () => host.intent,
    chatForward: () => ({ clearNew() {}, newFor() {}, newPrompt: (_, note) => note, newAllows: () => true }),
    projectPlace: () => false, openPickedChat: row => events.push(row.id), promptOptional: () => false
  };
  const form = Object.assign(new ShellAgentLaunch(host), {
    showSheet: true, sheetKind: 'newagent', agentModel: owner, directory: '/project', newTask: 'first',
    loadAgentLaunchers() {}, loadRecentSetups() {}
  });
  form.agentMachineKey = form.machineKey(owner.directoryMachines[0]);
  return { form, owner, events, host };
}

test('scope and sheet replacement retire uploads and reconnect before advancing the revision', () => {
  const scopeChange = index.match(/@Monitor\('model.profile'\) (scopeChanged\(\).*?)$/m)[1];
  for (const action of ['scope', 'sheet']) {
    const { form, owner } = launchFixture(), calls = [];
    const noop = () => {}, shell = new Proxy({}, { get: () => noop });
    const page = instance(scopeChange + '\n' + method(index, 'openSheet'), { deviceFeatures: shell });
    Object.assign(page, { model: owner, launch: form, sheetKind: 'newagent', showSheet: true, creatingAgent: true,
      workstation: shell, extensionConversation: shell, closeInChatScreen: noop, floatWindow: { reconcileScope: async () => {} },
      sheets: {}, hoverDecisions: shell, routes: { navigationIntent: 0, resetInboxTabToInbox: noop, restoreScope: noop },
      urgentCalls: { hasActiveCall: () => false }, chatForward: shell, projectCatalog: shell, agentWorkspace: shell,
      dismissChatActions: noop, detailModel: shell, bindDeviceOwner: noop, syncConversationRows: noop,
      notificationsStore: shell, activeRecordings: shell, settingsV2Store: shell });
    Object.defineProperty(page, 'agentFormRevision', { get: () => form.agentFormRevision, set: v => { form.agentFormRevision = v; } });
    form.agentReconnectRetry.arm('first', false, 1);
    form.agentWaitingForReconnect = true;
    for (const [target, name] of [[form.newAgentAttachments, 'cancelUploads'], [form.newAgentAttachments, 'reset'],
      [form.agentReconnectRetry, 'disarm']]) {
      const original = target[name].bind(target);
      target[name] = () => { calls.push([name, form.agentFormRevision]); original(); };
    }
    if (action === 'scope') page.scopeChanged(); else page.openSheet('hub');
    assert.deepEqual(calls, [['cancelUploads', 0], ['reset', 0], ['disarm', 0]]);
    assert.equal(form.agentFormRevision, 1);
    assert.equal(form.agentWaitingForReconnect || form.agentReconnectRetry.armed, false);
    assert.equal(page.creatingAgent, false);
    form.formDisappeared(0);
    assert.equal(calls.length, 3);
  }
});

test('retired picker results and upload completions cannot alter the new attachment tray', async () => {
  const owner = account(), gate = Promise.withResolvers();
  const Picker = class { select() { return gate.promise; } };
  const Attachments = nativeClass(read('models/NewAgentAttachments'), 'NewAgentAttachments', {
    ...startup, Wire, util, StagedAgentFile: nativeClass(read('models/NewAgentAttachments'), 'StagedAgentFile'),
    segment: encodeURIComponent, picker: { DocumentSelectOptions: class {}, DocumentViewPicker: Picker },
    photoAccessHelper: { PhotoSelectOptions: class {}, PhotoViewPicker: Picker, PhotoViewMIMETypes: {} }
  });
  const tray = new Attachments();
  const file = tray.pickFiles(owner, 'a', 'a', 'A'), photo = tray.pickPhotos(owner, 'a', 'a', 'A');
  const upload = Promise.withResolvers();
  owner.repo = () => ({ upload: () => upload.promise });
  const pending = tray.uploadRawFile(owner, 'a', 'a', 'A', 'file', new ArrayBuffer(4), tray.sessionEpoch);
  assert.equal(tray.uploadingCount, 1);
  tray.cancelUploads(); tray.reset(); tray.uploadingCount = 1;
  gate.resolve(Object.assign(['file'], { photoUris: ['image'] })); upload.resolve({ path: '/old' });
  await Promise.all([file, photo, pending]);
  assert.equal(tray.uploadingCount, 1);
  assert.equal(tray.errorKey, '');
  assert.deepEqual([tray.files, tray.photos], [[], []]);
});

test('only a definitive session rejection rolls back a new worktree on its original connection', async () => {
  for (const [message, fields, remove] of [
    ['invalid_cwd', {}, true], ['rejected', { status: 422 }, true], ['rejected', { code: 'invalid_launcher' }, true],
    ['network_drop', {}, false], ['timeout', { status: 400 }, false], ['bad_gateway', { status: 502 }, false],
    ['invalid_cwd', { resultUnknown: true }, false], ['rejected', { status: 400, resultPending: true }, false],
    ['invalid_response', {}, false], ['bad_request', { blocked: true }, false]
  ]) {
    const { form, owner } = launchFixture(), removed = [];
    form.startInNewWorktree = true;
    owner.add = async () => ({ path: '/child', workspace_id: 'child' });
    owner.remove = async (...args) => removed.push(args);
    owner.createAgent = async () => {
      owner.operationBlocked = () => !!fields.blocked;
      throw Object.assign(new Error(message), fields);
    };
    await form.createAgent();
    assert.deepEqual(removed, remove ? [['a', '/child', 'herdr', true, false]] : [], message);
    assert.equal(form.startFailureDefinitive, remove, message);
    assert.equal(form.showSheet, true);
  }
  for (const phase of ['add', 'create']) for (const change of ['revision', 'generation', 'scope', 'disconnect']) {
    const { form, owner } = launchFixture(), gate = Promise.withResolvers(), entered = Promise.withResolvers();
    const removed = [];
    form.startInNewWorktree = true;
    owner.add = async () => {
      if (phase === 'add') { entered.resolve(); await gate.promise; }
      return { path: '/child' };
    };
    owner.createAgent = async () => { entered.resolve(); await gate.promise; throw new Error('invalid_directory'); };
    owner.remove = async (...args) => removed.push(args);
    const pending = form.createAgent();
    await entered.promise;
    form.agentFormRevision++;
    if (change === 'generation') owner.generation++;
    if (change === 'scope') owner.profile.id = 'other';
    if (change === 'disconnect') owner.connected = false;
    gate.resolve(); await pending;
    assert.equal(removed.length, change === 'revision' ? 1 : 0, `${phase}: ${change}`);
  }
});

test('a proven admission refusal removes the checkout but an ambiguous request_updated does not', async () => {
  for (const refused of [true, false]) {
    const { owner, form, events } = launchFixture();
    form.startInNewWorktree = true;
    owner.add = async () => ({ path: '/child' });
    owner.remove = async () => events.push('removed');
    owner.createAgent = async (_prompt, _machine, _cwd, _launcher, _todo, admit) => {
      form.agentFormRevision++;
      if (refused) assert.equal(admit(), false);
      throw Error('request_updated');
    };
    await form.createAgent();
    assert.deepEqual(events, refused ? ['removed'] : []);
  }
});

test('a reconnect during creation leaves the same draft dismissible without rolling back or navigating', async () => {
  const { form, owner, events } = launchFixture();
  form.startInNewWorktree = true;
  owner.add = async () => ({ path: '/child' });
  owner.remove = async () => events.push('removed');
  owner.createAgent = async () => { owner.generation++; throw Error('request_updated'); };
  await form.createAgent();
  assert.equal(form.showSheet, true);
  assert.equal(form.creatingAgent, false);
  assert.equal(form.newTask, 'first');
  assert.deepEqual(events, []);
});

test('a consumed reconnect retry remains cancellable across both awaits and final readiness', async () => {
  for (const phase of ['launchers', 'directory']) {
    for (const change of ['none', 'form', 'disarm', 'rearm', 'edit', 'owner', 'generation', 'scope', 'intent', 'machine', 'close', 'last check']) {
      const { form, owner } = launchFixture(), gate = Promise.withResolvers(), calls = [];
      const retry = form.agentReconnectRetry;
      retry.arm('first', false, 0);
      assert.equal(retry.shouldAutoRetry(true, 1, 'first'), true);
      form.launchListReady = phase === 'directory'; form.directory = '';
      form.loadAgentLaunchers = () => gate.promise;
      form.loadInitialAgentDirectory = () => { calls.push('dirs'); return gate.promise; };
      form.canStartAgent = () => { if (change === 'last check') retry.disarm(); return true; };
      form.createAgent = async () => calls.push('start');
      const pending = form.autoStartAfterReconnect();
      if (change === 'form') { form.agentFormRevision++; form.newTask = 'second'; }
      if (change === 'disarm') retry.disarm();
      if (change === 'rearm') retry.arm('second', true, 1);
      if (change === 'edit') retry.onFingerprintChanged('edited');
      if (change === 'owner') form.agentModel = account();
      if (change === 'generation') owner.generation++;
      if (change === 'scope') owner.profile.id = 'other';
      if (change === 'intent') form.machineIntent++;
      if (change === 'machine') form.agentMachineKey = form.machineKey(owner.directoryMachines[1]);
      if (change === 'close') form.showSheet = false;
      gate.resolve(); await pending;
      assert.equal(calls.includes('start'), change === 'none', `${phase}: ${change}`);
      if (phase === 'launchers' && !['none', 'last check'].includes(change)) assert.deepEqual(calls, []);
    }
  }
});

test('accepted delivery retains only the submitted batch and cannot clear, dismiss or navigate over a newer form', async () => {
  for (const change of ['none', 'during create', 'during send', 'navigation', 'scope', 'failed send']) {
    const { form, owner, events, host } = launchFixture();
    const create = Promise.withResolvers(), send = Promise.withResolvers(), entered = Promise.withResolvers();
    const attachments = form.newAgentAttachments;
    attachments.photos = [{ mime: 'image/png', data: 'first' }];
    attachments.files = [{ status: 'ready', remotePath: '/first' }];
    owner.createAgent = async prompt => { assert.equal(prompt, ''); return create.promise; };
    owner.repo = () => ({ send: (row, text, op, _, images, valid) => {
      entered.resolve({ row, text, images, valid }); return send.promise;
    } });
    const replace = () => {
      form.agentFormRevision++; form.showSheet = true; form.newTask = 'second'; form.creatingAgent = true;
      attachments.photos = [{ data: 'second' }]; attachments.files = [];
    };
    const pending = form.createAgent();
    if (change === 'during create') replace();
    create.resolve({ id: 'accepted' });
    const batch = await entered.promise;
    assert.equal(batch.text, 'first\n/first');
    assert.equal(batch.images[0].data, 'first');
    assert.equal(batch.row.id, 'accepted');
    if (change === 'during create') assert.deepEqual(owner.saved, []);
    else {
      assert.equal(form.showSheet, false);
      assert.equal(attachments.hasItems, false);
      form.formDisappeared(form.agentFormRevision);
    }
    if (change === 'during send' || change === 'failed send') replace();
    if (change === 'navigation') host.intent++;
    if (change === 'scope') owner.profile.id = 'other';
    assert.equal(batch.valid(), change !== 'scope');
    if (change === 'failed send') send.reject(Error('upload')); else send.resolve();
    await pending;
    assert.deepEqual(events, change === 'none' ? ['accepted'] : []);
    if (form.agentFormRevision) {
      assert.equal(form.newTask, 'second'); assert.equal(form.showSheet, true); assert.equal(form.creatingAgent, true);
      assert.equal(attachments.photos[0].data, 'second');
      assert.deepEqual(owner.errors, change === 'failed send' ? ['upload'] : []);
    }
  }
});

function forwardFixture() {
  const { form, owner, host, events } = launchFixture();
  const Forward = nativeClass(read('models/PhoneChatForward'), 'PhoneChatForward', {
    Wire, util, withSourceContext: (note, refs) => JSON.parse(refs).contexts[0].msg + ':' + note
  });
  const forward = Object.assign(new Forward(), { source: owner, group: owner.profile.id, generation: owner.generation,
    scope: owner.scope(), newDraft: { transfer: 'transfer', refs: [{ msg: 'original' }], images: [{ mime: 'image/png', data: 'first' }] } });
  host.chatForward = () => forward;
  owner.canForwardTo = row => row.id === 'accepted';
  owner.repo = () => ({ send: async (row, text, _op, _context, images, valid) => events.push([row.id, text, images[0].data, valid()]) });
  return { form, owner, host, events, forward };
}

test('the submitted forward goes to its accepted row even when the sheet is replaced before the reply', async () => {
  const { form, owner, host, events, forward } = forwardFixture();
  owner.createAgent = async prompt => {
    assert.equal(prompt, '');
    form.agentFormRevision++; form.sheetKind = 'connect'; host.intent++;
    forward.newDraft = { refs: [], images: [{ data: 'next' }] };
    return { id: 'accepted' };
  };
  await form.createAgent();
  assert.deepEqual(events, [['accepted', 'original:first', 'first', true]]);
  assert.equal(forward.newDraft.images[0].data, 'next');
  assert.equal(form.showSheet, true);
});

test('navigation during receiveForward sends once without selecting or editing the new destination', async () => {
  for (const preExistingDraft of [false, true]) {
    const { form, owner, host, events, forward } = forwardFixture();
    const entered = Promise.withResolvers(), resume = Promise.withResolvers(), removed = [];
    const client = read('models/ClientModel');
    const existingRef = { kind: 'forward', msg: 'other', local_transfer: 'older-transfer' };
    const methods = instance(method(client, 'async receiveForward') + '\n' + method(client, 'draftContexts'), {
      Wire, scopeKey: () => owner.scope(), ChatDraftStore: class {
        async appendForwards(key, _refs, _images, transfer, admit) {
          entered.resolve(admit);
          await resume.promise;
          const contexts = preExistingDraft ? [existingRef, { local_transfer: transfer }] : [{ local_transfer: transfer }];
          return { text: preExistingDraft ? 'keep draft' : '', context: JSON.stringify({ contexts }), revision: transfer };
        }
        async removeForwardTransfer(key, transfer) {
          removed.push([JSON.parse(key), transfer]);
          return {
            text: preExistingDraft ? 'keep draft' : '',
            context: preExistingDraft ? JSON.stringify({ contexts: [existingRef] }) : '',
            revision: preExistingDraft ? transfer + ':settled' : ''
          };
        }
      }
    });
    const targetKey = JSON.stringify([owner.scope(), 'session', 'a', 'accepted']);
    const liveView = {
      selected: { id: 'accepted' }, draftTimer: -1,
      target: () => targetKey, retired: false, draftLoading: false,
      draft: preExistingDraft ? 'keep draft' : '',
      sourceContext: '', draftRevision: '',
      draftContexts: methods.draftContexts
    };
    Object.assign(owner, { selected: {}, target: () => '', views: new Map([['v', liveView]]), receiveForward: methods.receiveForward, draftContexts: methods.draftContexts });
    owner.createAgent = async () => ({ id: 'accepted', machine: 'a', kind: 'session' });
    owner.select = async row => { events.push('select'); owner.selected = row; };
    owner.updateDraft = () => events.push('edit');
    owner.send = async () => events.push('send from selection');
    const pending = form.createAgent();
    const admit = await entered.promise;
    host.intent++;
    owner.selected = { id: 'elsewhere' };
    resume.resolve();
    await pending;
    assert.equal(admit(), true);
    assert.deepEqual(events, [['accepted', 'original:first', 'first', true]]);
    assert.deepEqual(removed, [[[owner.scope(), 'session', 'a', 'accepted'], 'transfer']]);
    assert.equal(owner.selected.id, 'elsewhere');
    assert.equal(forward.newDraft, undefined);
    assert.deepEqual(owner.errors, []);
    assert.equal(liveView.draft, preExistingDraft ? 'keep draft' : '');
    assert.equal(liveView.sourceContext, preExistingDraft ? JSON.stringify({ contexts: [existingRef] }) : '');
  }
});

test('stale navigation before afterNew skips receiveForward staging completely and delivers detached once', async () => {
  const { form, owner, host, events, forward } = forwardFixture();
  let staged = 0;
  owner.receiveForward = async () => { staged++; return async () => true; };
  owner.createAgent = async () => {
    host.intent++;
    return { id: 'accepted', machine: 'a', kind: 'session' };
  };
  await form.createAgent();
  assert.equal(staged, 0);
  assert.deepEqual(events, [['accepted', 'original:first', 'first', true]]);
  assert.equal(forward.newDraft, undefined);
});

test('acknowledge prunes delivered transfer from a live view even when storage already shed it', async () => {
  const { owner } = forwardFixture();
  const client = read('models/ClientModel');
  const existingRef = { kind: 'forward', msg: 'other', local_transfer: 'transfer-b' };
  const deliveredRef = { kind: 'forward', msg: 'sent', local_transfer: 'transfer-a' };
  const targetKey = JSON.stringify([owner.scope(), 'session', 'a', 'accepted']);
  const methods = instance(method(client, 'async receiveForward') + '\n' + method(client, 'draftContexts'), {
    Wire, scopeKey: () => owner.scope(), ChatDraftStore: class {
      async appendForwards() {
        return { text: 'keep text', context: JSON.stringify({ contexts: [existingRef, deliveredRef] }), revision: 'rev-b' };
      }
      async removeForwardTransfer() { return undefined; }
    }
  });
  const liveView = {
    selected: { id: 'accepted' }, draftTimer: -1,
    target: () => targetKey, retired: false, draftLoading: false,
    draft: 'keep text',
    sourceContext: JSON.stringify({ contexts: [existingRef, deliveredRef] }),
    draftRevision: 'rev-b',
    draftContexts: methods.draftContexts
  };
  Object.assign(owner, { selected: {}, target: () => '', views: new Map([['v', liveView]]), receiveForward: methods.receiveForward, draftContexts: methods.draftContexts });
  const ack = await owner.receiveForward({ id: 'accepted', machine: 'a', kind: 'session' }, [{ msg: 'sent' }], [], 'transfer-a', () => true, true);
  assert.equal(await ack(), true);
  assert.equal(liveView.draft, 'keep text');
  assert.equal(liveView.sourceContext, JSON.stringify({ contexts: [existingRef] }));
  assert.equal(liveView.draftRevision, 'rev-b');
});

test('opening a different sheet while the agent draft loads supersedes the pending form', async () => {
  const { form, host, owner } = launchFixture(), draft = Promise.withResolvers();
  form.sheetKind = ''; form.showSheet = false;
  const page = instance(method(index, 'openSheet'), {});
  page.routes = { navigationIntent: 0 };
  host.navigationIntent = () => page.routes.navigationIntent;
  for (const key of ['sheetKind', 'showSheet']) {
    Object.defineProperty(page, key, { get: () => form[key], set: value => { form[key] = value; } });
  }
  owner.loadView = () => draft.promise;
  const pending = form.prepareAgent();
  page.openSheet('tour');
  draft.resolve(JSON.stringify({ task: 'late' }));
  await pending;
  assert.equal(form.sheetKind, 'tour');
  assert.equal(form.showSheet, true);
  assert.equal(form.newTask, '');
  assert.deepEqual(owner.errors, []);
});

test('automatic fallback keeps the prompt but uses the available computer’s own folder and settings', async () => {
  for (const reason of ['offline', 'removed']) {
    const { form, owner } = launchFixture();
    if (reason === 'offline') owner.directoryMachines[0].state = 'offline';
    else owner.directoryMachines.shift();
    owner.loadView = async () => JSON.stringify({ machine: 'a', task: 'note', directory: '/a/project', tree: 'tree-a',
      launcher: 'custom', preset: 'saved', model: 'model', effort: 'high' });
    owner.repo = () => ({ call: async () => ({}) });
    await form.prepareAgent();
    await form.loadInitialAgentDirectory();
    assert.equal(form.chosenAgentMachine()?.id, 'b', reason);
    assert.equal(form.newTask, 'note');
    assert.deepEqual([form.directory, form.pickedAgentTree, form.launcher, form.agentPreset, form.agentModelId, form.agentEffort],
      ['/home/b', '', '', '', '', '']);
  }
});

test('explicit computer lookup cannot publish a fallback or inherit a different machine setup', async () => {
  for (const id of ['missing', 'a', 'b']) {
    const { form, owner } = launchFixture(), opened = [];
    owner.loadView = async () => JSON.stringify({ machine: 'a', task: 'note', directory: '/a/project', tree: 'tree-a',
      launcher: 'custom', preset: 'saved', model: 'model', effort: 'high' });
    Object.defineProperty(form, 'showSheet', { get: () => opened.length > 0, set: value => { if (value) opened.push(form.chosenAgentMachine()?.id); } });
    await form.prepareAgent(undefined, undefined, false, undefined, machine(id));
    if (id === 'missing') {
      assert.deepEqual(opened, []); assert.deepEqual(owner.errors, ['request_updated']); continue;
    }
    assert.deepEqual(opened, [id]); assert.equal(form.newTask, 'note');
    assert.deepEqual([form.directory, form.pickedAgentTree, form.launcher, form.agentPreset, form.agentModelId, form.agentEffort],
      id === 'a' ? ['/a/project', 'tree-a', 'custom', 'saved', 'model', 'high'] : ['', '', '', '', '', '']);
  }
});

test('directory success and failure both require the same live request before using a machine home', async () => {
  for (const fail of [true, false]) for (const change of ['none', 'revision', 'intent', 'closed', 'kind', 'machine', 'owner', 'generation', 'scope']) {
    const { owner, form } = launchFixture(), gate = Promise.withResolvers();
    form.directory = ''; owner.repo = () => ({ call: () => gate.promise });
    const pending = form.loadInitialAgentDirectory();
    if (change === 'revision') form.agentFormRevision++;
    if (change === 'intent') form.machineIntent++;
    if (change === 'closed') form.showSheet = false;
    if (change === 'kind') form.sheetKind = 'hub';
    if (change === 'machine') form.agentMachineKey = form.machineKey(machine('b'));
    if (change === 'owner') form.agentModel = account();
    if (change === 'generation') owner.generation++;
    if (change === 'scope') owner.profile.id = 'other';
    if (fail) gate.reject(Error('offline')); else gate.resolve({});
    await pending;
    assert.equal(form.directory, change === 'none' ? '/home/a' : '', `${fail}: ${change}`);
  }
});

class NavPathStack {
  rows = [];
  size() { return this.rows.length; }
  clear() { this.rows = []; }
  pushPath(row) { this.rows.push(row); }
  getAllPathName() { return this.rows.map(row => row.name); }
  getParamByIndex(i) { return this.rows[i].param; }
}
const ShellRoutes = nativeClass(routes, 'ShellRoutes', {
  Wire, ResourceRow, NavPathStack, client: { windowModel: account }, nativeMeetingServices: {},
  ExtensionNavigation: class {}, InboxSourcesNavigation: class {}, ProjectCatalog: class {}, AgentWorkspace: class {},
  NavigationContext: { destination: row => row.kind, rowFrom: param => ({ data: () => Wire.parse(Wire.parse(param).raw) }) },
  SideLandingTarget: class {
    constructor(parent, side) { Object.assign(this, { parent, side }); }
  }, util: { generateRandomUUID() { throw Error('unavailable'); } }
}, routes.match(/^const sectionSpaces:.*;$/m)[0]);
function routeFixture() {
  const owner = account(), host = { current: owner, model: () => host.current };
  const state = new ShellRoutes(host);
  state.ensureMainDestination = () => {};
  const change = kind => {
    if (kind === 'owner') host.current = account();
    if (kind === 'generation') owner.generation++;
    if (kind === 'scope') owner.profile.id = 'other';
    if (kind === 'intent') state.navigationIntent++;
    if (kind === 'stack') state.stack = new NavPathStack();
  };
  return { owner, state, change };
}
const routeChanges = ['none', 'owner', 'generation', 'scope', 'intent', 'stack'];

test('side session success and fallback belong to the initiating account, stack and navigation intent', async () => {
  for (const fail of [false, true]) for (const kind of routeChanges) {
    const { state, owner, change } = routeFixture(), gate = Promise.withResolvers(), opened = [];
    const parent = { kind: 'session', key: () => 'parent' }, side = { key: () => 'side' }, view = { sessions: [side] };
    owner.sessions = [side]; owner.viewFor = () => gate.promise;
    state.openRow = row => opened.push(row);
    state.openUnreadSideSession(parent, 'side');
    change(kind);
    state.model.sessions = [side];
    if (fail) gate.reject(Error('offline')); else gate.resolve(view);
    await new Promise(resolve => setImmediate(resolve));
    const expected = kind === 'none' ? (fail ? owner : view) : undefined;
    assert.deepEqual(opened, expected ? [parent] : [], `${fail}: ${kind}`);
    for (const target of [owner, state.model, view]) assert.equal(target.sideLanding?.side, target === expected ? side : undefined);
  }
});

test('new conversation completion cannot clear the stack, write a draft or push after navigation changes', async () => {
  for (const kind of routeChanges) {
    const { state, owner, change } = routeFixture(), gate = Promise.withResolvers(), events = [];
    owner.selected = { id: 'row', key: () => 'row' };
    owner.updateDraft = text => events.push(text);
    owner.newConversation = () => gate.promise;
    state.pushChat = row => events.push(row.id);
    const initial = state.stack;
    initial.pushPath({ name: 'keep' });
    const pending = state.newConversation('', 'draft');
    change(kind);
    if (state.stack !== initial) state.stack.pushPath({ name: 'new' });
    gate.resolve(owner.selected); await pending;
    assert.equal(state.creatingConversations.size, 0);
    assert.equal(initial.size(), kind === 'none' ? 0 : 1);
    assert.equal(state.stack.size(), kind === 'none' ? 0 : 1);
    assert.deepEqual(events, kind === 'none' ? ['draft', 'row'] : [], kind);
  }
});

test('a superseded new conversation cannot select behind a later route; a double tap keeps the first intent', async () => {
  const client = read('models/ClientModel').match(/^  async newConversation\([^]*?^  }/m)[0];
  for (const change of ['intent', 'stack', 'double tap']) {
    const { owner, state, change: switchTo } = routeFixture();
    const gate = Promise.withResolvers(), events = [];
    owner.newConversation = instance(client, { util }).newConversation;
    owner.startGate = { tryAcquire: () => 1, release() {} };
    owner.repository = { newConversation() { events.push('create'); return gate.promise; } };
    owner.repo = () => owner.repository;
    owner.refresh = async () => {};
    owner.select = async (row, _open, wanted) => {
      assert.equal(wanted(), true); events.push('select'); owner.selected = row;
    };
    state.pushChat = () => events.push('push');
    const pending = state.newConversation();
    if (change === 'double tap') await state.newConversation(); else switchTo(change);
    gate.resolve({ title: 'new', key: () => 'new' }); await pending;
    assert.deepEqual(events, change === 'double tap' ? ['create', 'select', 'push'] : ['create']);
    assert.deepEqual(owner.errors, []);
  }
});

test('Overview and Resources round-trip their active section and independent stacks', async () => {
  for (const active of [12, 13]) {
    const { state, owner } = routeFixture();
    state.activeScope = state.navigationRestoredScope = owner.scope();
    for (const [section, name] of [[12, 'overview'], [13, 'resources_hub']]) {
      owner.section = section;
      state.stack = new NavPathStack();
      state.stack.pushPath({ name, param: 'saved-' + section });
      state.savePath();
    }
    owner.section = active; state.stack = state.paths.get(`${owner.scope()}:${active}`); state.savePath();
    const restored = routeFixture();
    restored.owner.section = 0;
    restored.owner.loadView = async () => owner.saved.at(-1)[1];
    await restored.state.restoreScope();
    assert.equal(restored.owner.section, active);
    assert.equal(restored.state.stack.getParamByIndex(0), 'saved-' + active);
    for (const section of [12, 13]) assert.deepEqual(restored.state.paths.get(`${owner.scope()}:${section}`).rows,
      state.paths.get(`${owner.scope()}:${section}`).rows);
  }
});

test('UUID fallback skips persisted extension instances after restoring navigation', async () => {
  const { owner, state } = routeFixture();
  owner.section = 0;
  const param = JSON.stringify({ id: 'extension', kind: 'extension', raw: JSON.stringify({ ui: 'view', instance: 'local-1' }) });
  owner.loadView = async () => JSON.stringify({ section: 1, tabs: [{ index: 1, routes: [{ name: 'extension', param }] }] });
  await state.restoreScope();
  assert.equal(state.stack.getParamByIndex(0), param);
  state.openExtension(owner, 'extension', 'view', 'title');
  const next = JSON.parse(JSON.parse(state.stack.getParamByIndex(1)).raw).instance;
  assert.ok(next);
  assert.notEqual(next, 'local-1');
});

test('UUID failure still opens distinct extension instances and bad tools data cannot push a broken route', () => {
  const { owner, state } = routeFixture();
  state.savePath = () => {};
  for (let i = 0; i < 2; i++) state.openExtension(owner, 'extension', 'view', 'title');
  const instances = state.stack.rows.map(entry => JSON.parse(JSON.parse(entry.param).raw).instance);
  assert.equal(new Set(instances).size, 2);
  assert.ok(instances.every(Boolean));
  state.detailModel = owner; owner.selected = { id: 'chat' };
  state.openTools('file', 2);
  assert.deepEqual(JSON.parse(state.stack.rows.at(-1).param), { id: 'chat', open_file: 'file', entry_tab: 2 });
  assert.deepEqual(owner.selected, { id: 'chat' });
  owner.selected.cycle = owner.selected;
  state.openTools();
  assert.equal(state.stack.size(), 3);
  assert.equal(owner.errors.length, 1);
});
