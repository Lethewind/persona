import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const index = read('pages/Index');
const nav = read('components/ShellNavigationHost');
const banner = read('components/ShellBannerOverlayHost');
const sheets = read('components/ShellTransientSheets');

function struct(source, name) {
  const match = source.match(new RegExp(`@ComponentV2\\s+export struct ${name} \\{[^]*?^}`, 'm'));
  assert.ok(match, `missing V2 component ${name}`);
  return match[0];
}

function method(source, name) {
  const match = source.match(new RegExp(`^  (?:@Builder )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, `missing ${name}`);
  return match[0].replace('@Builder ', '');
}

// Run the real branch predicates and slot calls on the same instance across updates.
// Only ArkUI container syntax and the native modifier chains need stand-ins.
function view(methods, bindings) {
  const body = methods.join('\n')
    .replace(/WithTheme\(([^\n]+)\) \{/g, 'WithTheme($1); {')
    .replace(/\b(?:Column|Stack|Row|List|ListItem|ListItemGroup)\([^()\n]*\) \{/g, '{')
    .replace(/}\s*\.(width|padding|backgroundColor|borderRadius)\(/g, '}; node().$1(');
  const node = () => new Proxy({}, { get: () => node });
  const scope = { node, Row: node, Divider: node, Colors: {}, Color: {}, Tokens: {}, ListItemAlign: {},
    BarState: {}, HorizontalAlign: {}, HitTestMode: {}, PhoneStyle: node(), tr: key => key, ...bindings };
  const code = stripTypeScriptTypes(`class View {\n${body}\n}`);
  const View = new Function(...Object.keys(scope), `return ${code}`)(...Object.values(scope));
  return new View();
}

test('Index stays below 5,500 lines and owns the registered controls passed through V2 slots', () => {
  assert.ok(index.trimEnd().split('\n').length < 5500);
  const primary = method(index, 'primaryContent');
  const navigation = struct(nav, 'ShellNavigationHost');
  const strips = struct(banner, 'ShellBannerOverlayHost');
  for (const [slot, call] of Object.entries({
    personaButton: 'railPersonaButton()', agentsButton: 'railAgentsButton()', expandButton: 'railExpandButton()',
    palette: 'quickPaletteButton(40)', agentsList: 'agentsList()', projectRoot: "projectPage('projects', '')",
    railEntries: 'personaRail()', connectionState: 'connectionState()', mainEntry: 'mainEntry()',
    sidebarChats: 'sidebarChats(false)', widePlaces: 'widePlaces()'
  })) {
    assert.ok(navigation.includes(`@BuilderParam ${slot}: () => void;`), slot);
    assert.ok(primary.includes(`${slot}: (): void => this.${call}`), call);
  }
  for (const field of ['rail', 'peer', 'waitingPersonaCardsCount', 'waitingAgentCount', 'projectPlace',
    'projectRootRevision', 'mainSelected']) {
    assert.match(navigation, new RegExp(`@Param ${field}: (?:number|boolean)`));
    assert.ok(primary.includes(`${field}: this.`));
  }
  assert.match(strips, /@Require @Param workstation: ShellWorkstation;/);
  assert.match(strips, /@BuilderParam demo: \(\) => void;\s+@BuilderParam activeRecording: \(\) => void;/);
  assert.match(method(strips, 'build'), /^  build\(\) \{\s+Column\(\{ space: 0 }\) \{[^]*?\n    }\.width\('100%'\)\n  }$/);
  assert.match(index, /ShellBannerOverlayHost\(\{ workstation: this\.workstation,\s+demo: \(\): void => this\.demoBanner\(\), activeRecording: \(\): void => this\.activeRecordingWorkspaceBanner\(\) }\)\s+if \(!this\.wide\(\)[^\n]+this\.phoneHeader\(\)\s+Navigation\(this\.stack\)/);
  for (const leaf of [nav, banner, sheets]) {
    assert.doesNotMatch(leaf, /\b(?:Button|MenuItem)\(|\.onClick\(|\b(?:any|unknown)\b/);
  }
});

test('phone, rail, drawer and focus identifiers have exactly one rendering owner', () => {
  const all = [index, nav, banner, sheets].join('\n');
  for (const [owner, ids] of [
    [index, ['shell.spaces', 'shell.quick.palette', 'shell.fold.inspector', 'shell.rail.main', 'shell.rail.persona',
      'shell.rail.agents', 'shell.rail.expand', 'shell.spaces.content', 'spaces.dismiss', 'shell.chat_search']],
    [nav, ['shell.peer', 'shell.rail', 'shell.rail.peer', 'shell.rail.persona_list', 'persona.main',
      'shell.agents.waiting', 'shell.header.top_scrim']],
    [banner, ['workstation.pane.focus_ring']]
  ]) {
    for (const id of ids) {
      const literal = `.id('${id}')`;
      assert.ok(owner.includes(literal), id);
      assert.equal(all.split(literal).length - 1, 1, id);
    }
  }
  assert.ok(index.includes(".id('shell.rail.space.' + kind)"));
  const label = method(struct(nav, 'ShellDrawerLabel'), 'build');
  assert.ok(label.includes("this.kind === 'inbox' || this.kind === 'todo'"));
  assert.ok(label.includes(".id('spaces.count.' + this.kind)"));
  assert.equal(method(index, 'placeButton').split('.id(identity)').length - 1, 2);
  for (const [i, name] of ['persona', 'agents'].entries()) {
    assert.ok(method(index, 'compactPlaces').includes(`, ${i}, 'shell.${name}', (): void => this.browsePeer(${i})`));
  }
});

test('retained rail responds to both peer counts, profile, project and wide-list routing', () => {
  const source = struct(nav, 'ShellNavigationHost');
  const events = [];
  const chain = new Proxy({}, { get: () => () => chain });
  const host = view(['build', 'railShell', 'personaRail', 'personaList'].map(name => method(source, name)), {
    Circle: () => { events.push('dot'); return chain; },
    ForEach: ([revision], render, key) => { events.push(key(revision)); render(revision); }
  });
  for (const [, name] of source.matchAll(/@BuilderParam (\w+):/g)) host[name] = () => events.push(name);
  Object.assign(host, { rail: true, model: { profile: { id: '' } }, environment: {}, peer: 0,
    waitingPersonaCardsCount: 1, waitingAgentCount: 0, projectPlace: false });
  const render = () => { host.build(); return events.splice(0); };
  assert.deepEqual(render(), ['personaButton', 'agentsButton', 'railEntries', 'expandButton']);
  host.model.profile.id = 'profile';
  host.waitingAgentCount++;
  assert.deepEqual(render(), ['personaButton', 'agentsButton', 'dot', 'railEntries', 'palette', 'expandButton']);
  host.peer = 1;
  assert.deepEqual(render(), ['personaButton', 'dot', 'agentsButton', 'agentsList', 'palette', 'expandButton']);
  host.waitingPersonaCardsCount = 0;
  host.projectPlace = true;
  assert.deepEqual(render(), ['personaButton', 'agentsButton', 'railEntries', 'palette', 'expandButton']);
  host.rail = false;
  for (const revision of [7, 8]) {
    host.projectRootRevision = revision;
    assert.deepEqual(render(), [String(revision), 'projectRoot']);
  }
  host.projectPlace = false;
  assert.deepEqual(render(), ['agentsList']);
  host.peer = 0;
  host.model.error = 'offline';
  assert.deepEqual(render(), ['connectionState', 'mainEntry', 'sidebarChats', 'widePlaces']);
});

test('a retained session renews its header theme only on appearance changes', () => {
  const events = [];
  let previous;
  const phone = view([method(struct(nav, 'ShellPhonePlaces'), 'build')], {
    ForEach: ([value], render, key) => {
      if (previous !== key(value)) render(value);
      previous = key(value);
    },
    nativeLookTheme: (_look, style, dark) => ({ style, dark }),
    ThemeColorMode: { DARK: 'dark', LIGHT: 'light' },
    WithTheme: ({ theme, colorMode }) => events.push([theme.style, theme.dark, colorMode])
  });
  Object.assign(phone, { session: true, model: { style: 'system' }, environment: { dark: false },
    compactPlaces: () => events.push('places') });
  phone.build();
  phone.build();
  phone.environment.dark = true;
  phone.build();
  phone.session = false;
  phone.build();
  assert.deepEqual(events, [['system', false, 'light'], 'places', ['system', true, 'dark'], 'places', 'places']);
});

test('focus, demo and recording strips react independently without changing order', () => {
  const events = [];
  const host = view([method(banner, 'build'), method(index, 'demoBanner'), method(index, 'activeRecordingWorkspaceBanner')], {
    DemoModeStrip: () => events.push('demo'), IndexActiveRecordingBanner: props => events.push(props.recordings[0])
  });
  let wide = true;
  const workstation = { wide: () => wide, focusedPane: 'master', paneFocusRingVisible: true,
    effectiveMasterWidthVp: () => { events.push('focus'); return 300; } };
  Object.assign(host, { workstation, demo: host.demoBanner, activeRecording: host.activeRecordingWorkspaceBanner,
    model: { demo: true, profile: { id: 'profile' } }, otherActiveRecordings: () => ['recording'] });
  const render = () => { host.build(); return events.splice(0); };
  assert.deepEqual(render(), ['focus', 'demo', 'recording']);
  workstation.focusedPane = 'workbench';
  assert.deepEqual(render(), ['demo', 'recording']);
  workstation.focusedPane = 'chat';
  host.phoneTop = 'recordings';
  assert.deepEqual(render(), ['focus', 'demo']);
  workstation.paneFocusRingVisible = false;
  host.model.demo = false;
  assert.deepEqual(render(), []);
  workstation.paneFocusRingVisible = true;
  wide = false;
  host.phoneTop = '';
  assert.deepEqual(render(), ['recording']);
  host.model.profile.id = '';
  assert.deepEqual(render(), []);
});

test('late sheet and modal dismissals from scan A leave scan B open and pending', async () => {
  let scan;
  const state = sheets.match(/export (class ShellSheetState \{[^]*?^})/m)[1].replaceAll('@Trace ', '');
  const SheetState = new Function('documentScanBridge', 'ResourceRow', `return ${stripTypeScriptTypes(state)}`)(
    { registerInteractiveScanner: handler => { scan = handler; } }, class {});
  const binding = index.match(/ForEach\(\[this\.sheets\.docScanGeneration\][^]*?^    }, .*$/m)[0];
  let modal, dismiss;
  const column = { width: () => column, height: () => column, bindSheet(open, _, options) {
    assert.equal(open, true);
    dismiss = options.onDisappear;
  } };
  const host = view([method(index, 'docScannerSheet'), `build() { ${binding} }`], {
    ForEach: ([generation], render) => render(generation), Column: () => column, SheetSize: {}, SheetType: {},
    IndexDocScannerModal: props => { modal = props; }
  });
  host.sheets = new SheetState();
  host.sheets.registerDocumentScanner();
  const first = scan({ docType: 'doc', maxPages: 1 });
  host.build();
  const dismissA = dismiss, modalA = modal;
  modalA.onFinish(['a'], modalA.scanGeneration);
  assert.deepEqual(await first, ['a']);

  const second = scan({ docType: 'sheet', maxPages: 2 });
  host.build();
  assert.notEqual(modal.scanGeneration, modalA.scanGeneration);
  dismissA();
  modalA.onFinish([], modalA.scanGeneration);
  assert.equal(host.sheets.docScanSheetOpen, true);
  assert.equal(await Promise.race([second, Promise.resolve('pending')]), 'pending');
  modal.onFinish(['b'], modal.scanGeneration);
  assert.deepEqual(await second, ['b']);

  const third = scan({ docType: 'doc', maxPages: 1 });
  host.build();
  dismiss();
  assert.deepEqual(await third, []);
  assert.equal(host.sheets.docScanSheetOpen, false);
});

test('clipboard completion reads the current detail owner; recording callbacks reject stale connections', async () => {
  const helpers = stripTypeScriptTypes(banner.slice(banner.indexOf('export function toastBottomOffset')).replaceAll('export ', ''));
  const events = [];
  const { insertClipboardOffer, confirmStopWorkspaceRecording } = new Function('tr', 'Colors', 'Haptics', 'toastCenter',
    `${helpers}\nreturn { insertClipboardOffer, confirmStopWorkspaceRecording }`)(key => key, {}, { attention() {} },
    { success() {}, error: key => events.push(key) });
  let detail = { insertDraftText: () => assert.fail('stale owner') };
  const pending = insertClipboardOffer({ insertOfferIntoChat: async () => 'text' }, () => detail);
  detail = { insertDraftText: text => events.push(text) };
  await pending;
  let generation = 0;
  let stop;
  const owner = { scope: () => 'scope', connectionGeneration: () => generation,
    owns: (gen, scope) => gen === generation && scope === 'scope' };
  const open = () => confirmStopWorkspaceRecording({ showAlertDialog: dialog => { stop = dialog.secondaryButton.action; } },
    owner, { lastError: 'error', stopRecording: async (_, id) => { events.push(id); return ''; } }, { id: 'meeting' });
  open();
  generation++;
  stop();
  assert.deepEqual(events, ['text']);
  open();
  stop();
  generation++;
  await Promise.resolve();
  assert.deepEqual(events, ['text', 'meeting']);
  open();
  stop();
  await Promise.resolve();
  assert.deepEqual(events, ['text', 'meeting', 'meeting', 'error']);
});
