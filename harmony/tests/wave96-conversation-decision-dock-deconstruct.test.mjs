import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { canSendQueueNow, extractComposerQueue, hasVisibleComposerQueue } from '../entry/src/main/ets/core/ComposerQueue.ts';
import { insertMentionTrigger } from '../entry/src/main/ets/core/MentionMenu.ts';
import { mergeDroppedTextIntoDraft } from '../entry/src/main/ets/core/DragDropPayload.ts';
import { compactDraftRoom, composerTypeSample, composerReadingSize, restingComposerSize } from '../entry/src/main/ets/core/ComposerSize.ts';

const read = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');
const host = read('components/Conversation');
const surfaces = read('components/ConversationDecisionDock');
const model = read('models/ConversationDecisionDockModel');
const reader = read('models/ConversationTranscriptReading');
const list = read('components/ConversationTranscriptList');
const strip = read('components/ComposerTopStrip');

test('one persistent dock model serves two single-root surfaces, with host-bound slots and live inputs', () => {
  assert.ok(host.trimEnd().split('\n').length < 3500);
  assert.equal(host.split('new ConversationDecisionDockModel({').length, 2);
  assert.match(host, /@Local private dock: ConversationDecisionDockModel/);
  assert.match(model, /@ObservedV2\s+export class ConversationDecisionDockModel/);
  assert.doesNotMatch(host.slice(host.indexOf('struct TranscriptNavigation')), /this\.dock\./);
  assert.match(host, /messages: \(\): ConversationMessages => this\.messages/);
  const contract = model.match(/interface DockHost \{([^}]+)\}/)[1];
  for (const line of contract.trim().split('\n')) assert.match(line.trim(), /^\w+: \([^)]*\) => .+;$/);
  for (const field of ['fieldFocused', 'draftEditorOpen', 'modeMenuOpen']) {
    assert.ok(model.includes(`@Trace ${field}:`));
    assert.ok(host.includes(`'dock.${field}'`));
  }
  for (const [name, builder] of [['ConversationDecisionDock', 'decisionDock'], ['ConversationInteractionDock', 'interactionPane']]) {
    assert.equal(host.split(`${name}({`).length, 2);
    const adapter = host.split(`@Builder ${builder}() {`)[1].split('\n  }')[0];
    assert.ok(adapter.includes(`${name}({`));
    const body = surfaces.split(`@ComponentV2\nexport struct ${name} {`)[1].split('\n}')[0];
    const root = body.split('  build() {\n')[1];
    assert.match(root, /^    Column\(\{ space: Tokens\.gap \}\) \{\n      (?:if|this\.)/);
    assert.equal(root.match(/^    [A-Za-z]/gm)?.length, 1);
    assert.match(root, /\.constraintSize\(\{ maxWidth: Tokens\.readingMax/);
  }
  for (const [slot, owner] of Object.entries({ history: 'branchReadOnlyComposer', editor: 'composer', tasks: 'taskDock',
    fallback: 'blockingContent', controls: 'interactionContent' })) {
    assert.ok(host.includes(`@LocalBuilder ${owner}()`));
    assert.ok(host.includes(`${slot}: this.${owner}`));
    assert.ok(surfaces.includes(`@BuilderParam ${slot}: () => void;`));
    assert.equal(surfaces.split(`this.${slot}()`).length, 2);
  }
  assert.equal(host.match(/if \(this\.pendingHost !== 'none'\) this\.decisionDock\(\)/g)?.length, 2);
  assert.match(surfaces, /if \(this\.pendingHost === 'agent'\) \{\s*AgentPendingCards\([\s\S]*shownSide: this\.shownSide/);
  assert.match(surfaces, /if \(this\.dock\.viewingHistory\)[\s\S]*this\.history\(\)[\s\S]*else if \(this\.dock\.composerAvailable\(\)\)[\s\S]*this\.editor\(\)/);
  assert.doesNotMatch(host, /AgentPendingCards\(|private agentCardsRoom\(|private nativeDraftLines\(/);
  assert.doesNotMatch(surfaces + model, /\b(?:Button|MenuItem)\(|\.onClick\(|\.(?:bindSheet|bindContextMenu|bindMenu|bindPopup|bindSelectionMenu|showAlertDialog|id)\(/);
  assert.doesNotMatch(model, /@(?:Builder|Component)|\bstruct\b|from ['"][^'"]*(?:components|pages|modules|features)\//);
});

test('all Conversation id expressions, including both fallback anchors, stay in the host', () => {
  const ids = [...host.matchAll(/\.id\((.+?)\)(?=\s*(?:\.|$))/gm)].map(m => m[1]);
  assert.equal(host.match(/\.(?:bindSheet|bindContextMenu|bindMenu|bindPopup|bindSelectionMenu|bindTips|showAlertDialog)\(/g)?.length, 38);
  assert.deepEqual(ids, [
    'this.attachmentNodeId', 'this.messageMenuItemID(action)', "'chat.turn.process.' + entry.item.processReply!.itemId",
    "'chat.sentTime.' + message.id", "'chat.attachmentTime.' + message.id", "'chat.pick.'+(entry.item.message!.itemId || entry.item.message!.id)",
    "'chat.history.more'", "'chat.engine.earlier_more'", "'chat.inline_edit.updating'", "'chat.inline_edit.send_failed.error'",
    "'chat.inline_edit.send_failed.cancel'", "'chat.inline_edit.retry_send'", "'chat.inline_edit.send_failed'",
    "'chat.starred.badge.' + (entry.item.message!.itemId || entry.item.message!.id)", "'chat.aside.send_to_main.' + entry.item.message!.id",
    "'chat.unread.separator'", 'this.questionNodeId', "page ? 'chat.editor.keyboard' : 'chat.keyboard'", "'chat.editor.collapse'",
    "'chat.editor.input'", "'chat.editor.send'", "'chat.editor'", 'this.pageSheetNodeId', "'chat.composer.identity'", "'chat.expand'",
    "'chat.slash.' + cmd.name.slice(1)", "'chat.slash.overlay'", "'chat.composer.drop_chip.remove.' + String(index)",
    "'chat.composer.drop_chip.' + String(index)", "'chat.composer.drop_chips'", "'chat.composer.drop_hint'", "'chat.input'",
    "'chat.composer.hold_catcher'", 'this.editorAnchorId', "'chat.send'", "'chat.composer'", "'chat.more.fallback'", "'chat.more.fallback'",
    "'chat.takeover'", "'chat.continue'", "'chat.side.split_pane'", "'chat.latest'", "'chat.diagnostics.screen'", "'chat.turn.prev'", "'chat.turn.next'"
  ]);
  assert.match(host, /\.bindSheet\(this\.questions\.shown, this\.questionContent\(\)/);
  assert.match(host, /\.bindSheet\(\$\$this\.dock\.draftEditorOpen,this\.draftPage\(\)/);
  assert.match(host, /\.bindPopup\(this\.chooser\.shown && this\.chooser\.session\?\.preserveInput === true/);
  assert.match(read('components/AgentPendingCards'), /\.id\('chat\.pending\.card\.' \+ request\.id\)/);
  const form = read('components/InteractionDecisionForm');
  assert.match(form, /\.id\('interaction\.action\.' \+ value\)/);
  assert.match(form, /\.id\('interaction\.question\.' \+ field\.key/);
});

test('the queue remains inside the measured composer, outside the transcript and latest FAB clearance', () => {
  assert.match(host, /@Builder composerContent\(\) \{\s*Column\([^\n]*\{\s*if \(hasVisibleComposerQueue\(this\.dock\.composerQueueState\)\) \{\s*ComposerTopStrip\(/);
  assert.match(host, /onSendNow: \(\) => \{ void this\.sendQueuedNow\(\); \}/);
  assert.match(host, /this\.queueSendNowTarget = v;\s*if \(v\) this\.reading\.jumpToLatest\(\)/);
  for (const id of ['strip', 'send_now', 'toggle', 'list', 'move_up.', 'move_down.', 'edit.', 'delete.']) {
    assert.ok(strip.includes(`.id('composer.queue.${id}'`));
  }
  assert.match(host, /Column\(\) \{ this\.readingSection\(\) \}\.width\('100%'\)\.layoutWeight\(1\)\.clip\(true\)[\s\S]*else Column\(\) \{ this\.interactionPane\(\) \}/);
  assert.equal(host.match(/bottom: this\.reading\.latestBottom/g)?.length, 2);
  assert.match(list, /\.contentEndOffset\(this\.reading\.transcriptEndInset\(\)\)/);
  assert.match(reader, /return Math\.max\(this\.dockInset\(\), this\.latestBottom \+ this\.latestDiameter \+ Tokens\.gap\)/);
});

// Exercise the full observed model with replaceable host inputs, not copied formulas.
const Tokens = new Function('return (' + stripTypeScriptTypes(read('design/Tokens').replace('export class', 'class')) + ')')();
const paste = read('models/ConversationWave38Support').match(/export (async function executeInlinePasteAction\([\s\S]*?^})/m)[1];
const executeInlinePasteAction = new Function('Haptics', 'Tokens', 'mergeDroppedTextIntoDraft', 'toastCenter', 'tr',
  'return ' + stripTypeScriptTypes(paste))({ tap() {} }, Tokens, mergeDroppedTextIntoDraft, { success() {} }, key => key);
const store = read('models/ChatAttachments');
const attachmentDeps = { util: { generateRandomUUID: () => 'paste-id' }, fileUri: { getUriFromPath: path => path },
  image: { createImagePacker: () => ({ packToData: pixels => pixels.bytes, release() {} }) },
  attachmentExtension: () => 'png', estimateLongImageSliceCount: () => 1 };
const ChatAttachments = new Function(...Object.keys(attachmentDeps), stripTypeScriptTypes(store.slice(store.indexOf('const MAX_FILES:'))
  .replace(/@(?:Trace|ObservedV2)\s+|^export /gm, '')) + '\nreturn ChatAttachments;')(...Object.values(attachmentDeps));
const deps = { Tokens, compactDraftRoom, composerTypeSample, insertMentionTrigger, executeInlinePasteAction,
  previewAttachment: host => host.preview(), composerReadingSize, restingComposerSize, extractComposerQueue, composerQueueRow: owner => owner.selected,
  MentionMenuModel: class {}, clipboardOfferWatcher: {}, ConversationFrame: class { constructor(action) { this.run = action; } } };
const Dock = new Function(...Object.keys(deps), stripTypeScriptTypes(model.replace(/^import .*$/gm, '')
  .replace(/@(?:Trace|ObservedV2|Computed)\s+|^export /gm, '')) + '\nreturn ConversationDecisionDockModel;')(...Object.values(deps));

function fixture(controller) {
  const heights = [], frames = [], focus = [], selections = [], sends = [], removed = [];
  const owner = { selected: { id: 'one', kind: 'session', machine: 'local' }, connected: true, offlineQueueOptIn: false, pendingDecisions: [],
    draft: '', sourceContext: '', scope: () => 'scope', connectionGeneration: () => 1, target: () => owner.selected.id,
    owns: (generation, scope) => generation === owner.connectionGeneration() && scope === owner.scope(),
    updateDraft: text => { owner.draft = text; }, isChat: () => true, restoreLocalDelivery: async () => {},
    prepareMessageText: text => text, send: async (_current, text) => { sends.push(text ?? owner.draft); return true; },
    sendPrepared: async prepared => { sends.push(prepared); return true; },
    canCompose: () => true, canSend: () => true, decisionBlocksMessage: () => false, canStop: () => false,
    stopPending: () => false, hasSendableContext: () => false };
  const environment = { keyboardHeightPx: 0, fontScale: 1 };
  const messages = { model: owner, active: true, mounted: true, viewingHistory: false, environment,
    reading: { dockHeightChanged: () => heights.push(dock.controlsHeight) } };
  const attachments = controller ?? Object.assign(new ChatAttachments(), { attachments: [], busy: false, opened: [], prepared: [],
    close() { this.busy = false; this.attachments = []; this.errorKey = ''; this.demoMode = false; },
    async open(_model, _ui, row) { this.opened.push(row.id); this.busy = false; },
    openDemo() { this.demoMode = true; }, removeDemoCopy: path => removed.push(path),
    async prepareSend() { this.prepared.push(...this.attachments); return this.attachments.slice(); } });
  const ui = { getHostContext: () => ({}), postFrameCallback: frame => frames.push(frame),
    getFocusController: () => ({ requestFocus: id => focus.push(id) }) };
  const inline = { stopEditing() {}, setTextSelection: (...range) => selections.push(range) };
  const page = { setTextSelection() {}, stops: 0, stopEditing() { this.stops++; } };
  const dock = new Dock({ messages: () => messages, attachments: () => attachments, admission: () => true,
    chooser: () => ({}), actionsVisible: () => false, attachmentSheet: () => false, tryHandleSlashSubmit: () => false,
    shouldAutoRestoreFocus: () => true, closeAttachmentSheet() {}, retireAnnotation() {},
    inlineField: () => inline, pageField: () => page, getUIContext: () => ui });
  const select = id => { owner.selected = { ...owner.selected, id }; };
  return { dock, owner, messages, attachments, heights, environment, frames, focus, ui, selections, sends, removed, page, inline, select };
}

const settle = () => new Promise(resolve => setImmediate(resolve));
const file = (id, revision = 1) => ({ id, revision, name: id, kind: 'file', localPath: `${id}-${revision}` });

test('switching before the monitor or without an ability cannot prepare the previous file', async () => {
  const { dock, owner, attachments, select, ui, sends } = fixture();
  dock.syncAttachments();
  await settle();
  attachments.attachments = [file('one')];
  owner.draft = 'second chat';
  select('two');
  await dock.sendDraft();
  assert.deepEqual(sends, []);
  let atLookup;
  ui.getHostContext = () => { atLookup = attachments.attachments.slice(); return undefined; };
  dock.syncAttachments();
  assert.deepEqual(atLookup, []);
  assert.equal(dock.attachmentKey, '');
  assert.deepEqual(attachments.attachments, []);
  await dock.sendDraft();
  assert.deepEqual(attachments.prepared, []);
  assert.deepEqual(sends, ['second chat']);
});

async function pasteFixture(t) {
  const { dock, owner, messages, attachments } = fixture(new ChatAttachments());
  t.after(() => attachments.close());
  const events = [];
  Object.assign(owner, { profile: { id: 'hub' }, pairingRevision: () => 1, imageLimits: () => ({ maxSide: 1600 }) });
  const register = attachments.registerPreparingPlaceholder.bind(attachments);
  Object.assign(attachments, {
    ensureStorageDirectory() {}, openStorage: async () => ({ get: async () => '', revision: () => 1, accepts: () => true }),
    registerPreparingPlaceholder(...args) { events.push('placeholder'); return register(...args); },
    writeOwnedBytes() { events.push('file'); return 1; }, copyIntoSandbox() { events.push('file'); return { size: 1 }; },
    inspectImage: async () => ({ mime: 'image/png', width: 1, height: 1 }), removeOwnedCopy() { events.push('removed'); },
    async saveDraft() { events.push('saved'); }
  });
  dock.syncAttachments(); await settle();
  assert.equal(dock.attachmentKey, owner.target());
  const pasteImage = payload => {
    dock.clipboardOffer = { readInlinePasteOnTap: async () => payload };
    return dock.executeInlinePaste({ kind: 'image' });
  };
  return { dock, owner, messages, attachments, events, pasteImage };
}

test('image paste before sync cannot touch a different live owner, even at the same target; text still works', async t => {
  const { dock, owner, messages, attachments, events, pasteImage } = await pasteFixture(t);
  const other = fixture().owner;
  messages.model = other; // Both models still own the same generation, scope and target.
  const image = { pixelMap: { bytes: new ArrayBuffer(1) } };
  await pasteImage(image);
  await pasteImage({ uri: 'file:///image.png' });
  assert.deepEqual(events, []);
  assert.deepEqual(attachments.attachments, []);
  dock.clipboardOffer = { readInlinePasteOnTap: async () => ({ text: 'pasted' }) };
  await dock.executeInlinePaste({ kind: 'text' });
  assert.equal(other.draft, 'pasted');
  assert.equal(owner.draft, '');
  messages.model = owner;
  await pasteImage(image);
  assert.deepEqual(events, ['placeholder', 'file', 'saved']);
  assert.equal(attachments.attachments[0].status, 'selected');
});

test('image paste cannot follow a same-owner rebind during the clipboard read', async t => {
  const { dock, events, pasteImage } = await pasteFixture(t);
  const clipboard = Promise.withResolvers();
  const reading = pasteImage(clipboard.promise);
  dock.syncAttachments(true); await settle();
  clipboard.resolve({ pixelMap: { bytes: new ArrayBuffer(1) } });
  await reading;
  assert.deepEqual(events, []);
});

test('a live owner switch during image packing or inspection cancels paste before saving', async t => {
  const { messages, attachments, events, pasteImage } = await pasteFixture(t);
  const packing = Promise.withResolvers(), inspecting = Promise.withResolvers();
  const queued = pasteImage({ pixelMap: { bytes: packing.promise } });
  await settle();
  assert.equal(attachments.hasPreparing(), true);
  const original = messages.model;
  messages.model = fixture().owner;
  packing.resolve(new ArrayBuffer(1)); await queued;
  assert.deepEqual(events, ['placeholder']);
  assert.equal(attachments.hasPreparing(), false);
  messages.model = original;
  attachments.inspectImage = () => inspecting.promise;
  const decoding = pasteImage({ uri: 'file:///image.png' });
  await settle();
  messages.model = fixture().owner;
  inspecting.resolve({ mime: 'image/png', width: 1, height: 1 }); await decoding;
  assert.deepEqual(events, ['placeholder', 'placeholder', 'file', 'removed']);
  assert.deepEqual(attachments.attachments, []);
});

test('the attachment owner is not ready during open; a same-chat retry fences a late rejection', async () => {
  const { dock, owner, attachments, sends } = fixture();
  const gate = Promise.withResolvers();
  attachments.open = () => { attachments.busy = false; attachments.attachments = [file('restoring')]; return gate.promise; };
  dock.syncAttachments(); await settle();
  dock.clipboardOffer = { readInlinePasteOnTap: () => assert.fail('image paste requires a ready binding') };
  await dock.executeInlinePaste({ kind: 'image' });
  await dock.sendDraft();
  assert.deepEqual(attachments.prepared, []);
  assert.equal(dock.primaryEnabled(), false);
  attachments.open = async () => { attachments.busy = false; attachments.attachments = [file('restored')]; };
  dock.syncAttachments(true); await settle();
  gate.reject(new Error('late open')); await settle();
  assert.equal(dock.attachmentKey, owner.target());
  assert.equal(attachments.errorKey, '');
  assert.equal(attachments.busy, false);
  await dock.sendDraft();
  assert.deepEqual(sends, [[file('restored')]]);
});

test('a paused picker can resume in a new connection only for the same local draft', async () => {
  const { dock, owner, attachments, messages, select } = fixture();
  dock.syncAttachments(); await settle();
  attachments.picking = true;
  attachments.attachments = [file('picked')];
  messages.active = false; dock.syncAttachments();
  owner.connectionGeneration = () => 2;
  messages.active = true; dock.syncAttachments();
  attachments.picking = false;
  await dock.sendDraft();
  assert.deepEqual(attachments.prepared, [file('picked')]);
  attachments.picking = true;
  messages.active = false; select('two'); dock.syncAttachments();
  assert.deepEqual(attachments.attachments, []);
});

test('a retained draft sheet cannot stop editing or send the newly selected draft', async () => {
  const { dock, owner, select, sends, page } = fixture();
  dock.fieldFocused = true;
  dock.expandDraftEditor();
  select('two');
  owner.draft = 'not submitted';
  assert.equal(dock.triggerShortcutSend(), false);
  assert.equal(page.stops, 0);
  assert.equal(dock.draftEditorOpen, true);
  assert.deepEqual(sends, []);
  dock.draftEditorContextChanged();
  dock.expandDraftEditor();
  assert.equal(dock.triggerShortcutSend(), true);
  await settle();
  assert.deepEqual(sends, ['not submitted']);
});

test('A → B → A: obsolete restores and previews cannot poison a newer ready collection', async () => {
  for (const outcome of ['resolve', 'reject']) {
    const { dock, owner, select, attachments, ui, sends } = fixture();
    const first = Promise.withResolvers(), second = Promise.withResolvers(), preview = Promise.withResolvers();
    const restores = [first, second];
    owner.restoreLocalDelivery = () => owner.target() === 'one' ? restores.shift().promise : Promise.resolve();
    dock.syncAttachments();
    select('two'); dock.syncAttachments();
    select('one'); dock.syncAttachments();
    second.resolve(); await settle();
    attachments.attachments = [file('new')];
    if (outcome === 'reject') first.reject(new Error('obsolete')); else first.resolve();
    await settle();
    assert.deepEqual(attachments.opened, ['one']);
    assert.equal(attachments.busy, false);
    assert.equal(attachments.errorKey, '');
    assert.equal(dock.primaryEnabled(), true);
    await dock.sendDraft();
    assert.deepEqual(sends, [[file('new')]]);
    ui.getHostContext = () => ({ preview: () => preview.promise });
    const showing = dock.preview(attachments.attachments[0]);
    owner.restoreLocalDelivery = async () => {};
    select('two'); dock.syncAttachments();
    select('one'); dock.syncAttachments(); await settle();
    preview.reject(new Error('obsolete')); await showing;
    assert.equal(attachments.errorKey, '');
  }
});

test('demo completion retires only submitted file revisions and the unchanged draft/context pair', async () => {
  for (const edit of ['text', 'context', 'neither']) {
    const { dock, owner, attachments, removed } = fixture();
    owner.demo = true;
    dock.syncAttachments();
    owner.draft = 'first'; owner.sourceContext = 'quote';
    attachments.attachments = [file('sent'), file('edited')];
    const gate = Promise.withResolvers();
    owner.send = (_admit, text) => { assert.equal(text, 'first'); return gate.promise; };
    const sending = dock.sendDraft();
    if (edit === 'text') owner.updateDraft('second');
    if (edit === 'context') owner.sourceContext = 'new quote';
    attachments.attachments = [file('sent'), file('edited', 2), file('next')];
    gate.resolve(true); await sending;
    assert.deepEqual(removed, ['sent-1']);
    assert.deepEqual(attachments.attachments, [file('edited', 2), file('next')]);
    assert.equal(owner.draft, edit === 'text' ? 'second' : edit === 'context' ? 'first' : '');
    assert.equal(owner.sourceContext, edit === 'context' ? 'new quote' : edit === 'text' ? 'quote' : '');
  }
});

const invalidate = {
  generation: f => { f.owner.connectionGeneration = () => 2; }, scope: f => { f.owner.scope = () => 'other'; },
  target: f => f.select('two'), mounted: f => { f.messages.mounted = false; }, active: f => { f.messages.active = false; },
  owner: f => { f.messages.model = { ...f.owner }; }
};

for (const [reason, retire] of Object.entries(invalidate)) {
  test(`attachment admission, late restore and preview reject changes to ${reason}`, async () => {
    for (const stage of ['restore', 'ready', 'preview']) {
      const f = fixture(), gate = Promise.withResolvers();
      if (stage === 'restore') f.owner.restoreLocalDelivery = () => gate.promise;
      f.dock.syncAttachments(); await settle();
      f.attachments.attachments = [file('one')];
      f.ui.getHostContext = () => ({ preview: () => gate.promise });
      const showing = stage === 'preview' ? f.dock.preview(f.attachments.attachments[0]) : undefined;
      retire(f);
      if (stage === 'ready') await f.dock.sendDraft();
      else gate.reject(new Error('stale'));
      await showing; await settle();
      assert.equal(f.attachments.errorKey, '');
      assert.deepEqual(f.attachments.prepared, []);
      assert.deepEqual(f.sends, []);
    }
  });

  test(`mention frames, pending picks and inline paste reject changes to ${reason}`, async () => {
    for (const action of ['trigger', 'pick', 'pending pick', 'paste']) {
      const f = fixture(), gate = Promise.withResolvers();
      f.dock.mentionMenu = { onDraftChange() {}, pickRow: () => gate.promise };
      f.dock.clipboardOffer = { readInlinePasteOnTap: () => gate.promise };
      let pending;
      if (action === 'trigger') f.dock.triggerMentionInput();
      else if (action === 'paste') pending = f.dock.executeInlinePaste({ kind: 'text' });
      else {
        pending = f.dock.pickMentionRow({});
        if (action === 'pick') { gate.resolve({ nextDraft: 'chosen' }); await pending; }
      }
      const draft = f.owner.draft;
      assert.equal(f.frames.length, ['trigger', 'pick'].includes(action) ? 1 : 0);
      retire(f);
      gate.resolve({ nextDraft: 'late', text: 'late' }); await pending;
      for (const frame of f.frames) frame.run();
      assert.equal(f.owner.draft, draft);
      assert.deepEqual(f.focus, []);
      assert.deepEqual(f.selections, []);
    }
  });
}

test('mention focus follows the submitted text only, and current paste still edits the draft', async () => {
  const { dock, owner, frames, focus, selections } = fixture();
  dock.mentionMenu = { onDraftChange() {} };
  dock.triggerMentionInput();
  owner.updateDraft('new'); frames.shift().run();
  assert.deepEqual(focus, []); assert.deepEqual(selections, []);
  dock.triggerMentionInput(); frames.shift().run();
  assert.deepEqual(focus, ['chat.input']);
  assert.deepEqual(selections, [[owner.draft.length, owner.draft.length]]);
  dock.clipboardOffer = { readInlinePasteOnTap: async () => ({ text: 'pasted' }) };
  await dock.executeInlinePaste({ kind: 'text' });
  assert.match(owner.draft, /pasted$/);
});

test('the attach signal invalidates both native measurement fallbacks before reading the draft header', () => {
  assert.match(model, /@Trace private uiRevision: number/);
  assert.match(host, /aboutToAppear\(\).+\{\s*this\.mounted = true;\s*this\.dock\.attach\(\);\s*this\.onLongDraftHeader/);
  const { dock, ui, environment } = fixture();
  Object.assign(environment, { isFullScreen: true, windowWidthPx: 360, windowHeightPx: 800, safeTopPx: 60, safeBottomPx: 770 });
  assert.equal(dock.compactDraftSpace, undefined);
  assert.equal(dock.draftTracking, 0);
  ui.px2vp = px => px;
  ui.getMeasureUtils = () => ({ measureText: () => 1000 });
  dock.attach();
  assert.equal(dock.compactDraftSpace.bottomLift, 4);
  assert.ok(dock.draftTracking < 0);
  const attached = dock.uiRevision;
  dock.attach();
  assert.ok(dock.uiRevision > attached);
});

test('failed layout subscription can retry, and detached controllers do not break editor transitions', () => {
  const method = host.slice(host.indexOf('  private focusInlineEditor()'), host.indexOf('  private releaseInlineLayout()'));
  const Editor = new Function('return ' + stripTypeScriptTypes(`class Editor { ${method} }`))();
  const { dock, page, inline } = fixture();
  let attempts = 0;
  const observer = { on(event) { assert.equal(event, 'didLayout'); if (++attempts === 1) throw new Error('detached'); } };
  const editor = Object.assign(new Editor(), { dock, readInlineLayout() {}, getUIContext: () => ({ getUIObserver: () => observer }) });
  editor.focusInlineEditor(); assert.equal(editor.inlineLayoutObserver, undefined);
  editor.focusInlineEditor(); editor.focusInlineEditor();
  assert.equal(editor.inlineLayoutObserver, observer); assert.equal(attempts, 2);
  page.stopEditing = inline.stopEditing = () => { throw new Error('detached'); };
  dock.expandDraftEditor(); dock.finishPageInput();
  assert.equal(dock.draftEditorOpen, true);
});

test('decision measurement switches fold ratios once and ordinary queue changes notify the reader once per resize', () => {
  const { dock, owner, heights, environment } = fixture();
  owner.selected.kind = 'conversation';
  owner.decision = { id: 'approval', kind: 'approval' };
  dock.availableHeight = 800;
  assert.equal(dock.ordinarySplitRatio(), 1);
  for (const height of [0, NaN, -1, Infinity]) dock.measureDecision(height);
  assert.equal(dock.measuredDecision, '');
  dock.measureDecision(200);
  assert.equal(dock.ordinarySplitRatio(), 3);
  dock.measureDecision(201);
  owner.decision = { id: 'answer', kind: 'question' };
  assert.equal(dock.maxControlsHeight(), 728);
  dock.measureDecision(200);
  assert.equal(dock.measuredDecision, 'answer');
  owner.decision = undefined;
  dock.measureDecision(300);
  assert.equal(dock.measureControls(300), true);
  assert.equal(dock.measureControls(300.5), false);
  assert.equal(dock.measureControls(80), true);
  assert.deepEqual(heights, [200, 300, 80]);
  environment.keyboardHeightPx = 400;
  assert.equal(dock.maxControlsHeight(), 800);
});

test('steering, readiness and draft ownership track the live session, not a captured sheet owner', () => {
  const { dock, owner, messages, attachments, frames, focus } = fixture();
  owner.selected.readData = () => ({ queued: ['next'], capabilities: { send: true, queue_send_now: true } });
  assert.equal(canSendQueueNow(dock.composerQueueState), true);
  const key = dock.queueSendNowKey();
  owner.draft = 'Continue';
  owner.decision = { id: 'question', kind: 'question' };
  assert.equal(dock.primaryEnabled(), true);
  attachments.hasPreparing = () => true;
  assert.equal(dock.primaryEnabled(), false);
  attachments.hasPreparing = () => false;
  dock.expandDraftEditor();
  dock.focusDraftPage();
  assert.equal(dock.draftEditorCurrent(), true);
  owner.selected = { ...owner.selected, id: 'two', readData: () => ({}) };
  assert.notEqual(dock.queueSendNowKey(), key);
  assert.equal(hasVisibleComposerQueue(dock.composerQueueState), false);
  frames.shift().run();
  assert.deepEqual(focus, []);
  dock.draftEditorContextChanged();
  assert.equal(dock.draftEditorOpen, false);
  messages.viewingHistory = true;
  assert.equal(dock.composerAvailable(), false);
  messages.viewingHistory = false;
  owner.decisionBlocksMessage = () => true;
  assert.equal(dock.composerAvailable(), false);
  messages.active = false;
  assert.equal(dock.sendCurrent(), false);
});


test('growing a queue follows only a pinned reader and leaves one stable FAB lane', () => {
  const methods = ['dockHeightChanged', 'transcriptEndInset'].map(name =>
    reader.match(new RegExp(`^  ${name}\\(\\)[\\s\\S]*?^  }`, 'm'))[0]);
  const Reading = new Function('Tokens', 'return ' + stripTypeScriptTypes(`class Reading { ${methods.join('\n')} }`))(Tokens);
  const { dock, messages } = fixture();
  const follows = [];
  const reading = Object.assign(new Reading(), { lines: [{}], active: true, atEnd: true, readingRestoring: false,
    latestBottom: Tokens.page, dockInset: () => 44, showWelcome: () => false,
    followReading: () => follows.push(dock.controlsHeight) });
  messages.reading = reading;
  for (const diameter of [54, 66.7]) {
    reading.latestDiameter = diameter;
    for (const [height, pinned] of [[128, true], [240, false], [80, true]]) {
      reading.atEnd = pinned;
      dock.measureControls(height);
      const viewport = 800 - dock.controlsHeight;
      const progressBottom = viewport - reading.transcriptEndInset();
      const fabTop = viewport - reading.latestBottom - diameter;
      assert.ok(Math.abs(fabTop - progressBottom - Tokens.gap) < 0.001);
    }
  }
  assert.deepEqual(follows, [128, 80, 128, 80]);
  reading.readingRestoring = true;
  dock.measureControls(200);
  assert.equal(follows.length, 4);
});
