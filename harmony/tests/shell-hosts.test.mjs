import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const root = new URL('../entry/src/main/ets/', import.meta.url);
const source = path => readFileSync(new URL(path, root), 'utf8');
registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('.') && context.parentURL?.startsWith(root.href))
      return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  }
});
const { ShellPlacements, decisionHost, showDirectionBadges } = await import('../entry/src/main/ets/core/ShellHosts.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');
const { conversationPlacementRows, deviceChatToolRows } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { secondaryPlacementRows } = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');

function hiddenLayout(form) {
  const sections = ['header', 'composer', 'messages'].map(section => conversationPlacementRows(undefined, form, 'legacy', section));
  for (const section of ['sidebarConversations', 'agentDirectory', 'workspaceTabs'])
    sections.push(secondaryPlacementRows(undefined, form, 'legacy', section));
  const baseline = sections.map(rows => ({
    region_id: rows[0].region.id, scope: 'global',
    entries: rows.map(({ id }) => ({ id, visibility: 'hidden', binding: { hosts: ['harmony'] } }))
  }));
  const owner = { kind: 'hub_public', manager_id: 'assistant', hub_scope: 'example' };
  return { layout: { owner, revision: '1', baseline, overrides: [] }, recommendation: { digest: '1', baseline } };
}

test('the shell follows the current owner, accepted window and legacy defaults', async () => {
  for (const form of ['compact', 'regular']) {
    const response = hiddenLayout(form);
    const owner = response.layout.owner;
    const hello = { hub_id: owner.hub_scope, ui_placements_owner: owner, features: ['ui_placements_v1'] };
    let read;
    const reads = new UIPlacementReads(value => { read = value; });
    const defaults = new ShellPlacements(undefined, form);
    assert.equal(defaults.newChatInTitle, true);
    assert.equal(defaults.newAgentInTitle, true);
    assert.equal(showDirectionBadges(undefined, form, true), false);
    await reads.connect(hello, owner.hub_scope, async () => ({
      ...response, layout: { ...response.layout, baseline: [] }
    }));
    const upgraded = new ShellPlacements(read, form);
    assert.deepEqual(upgraded.header, defaults.header);
    assert.deepEqual(upgraded.messages([]).visibility, defaults.messages([]).visibility);
    assert.deepEqual(upgraded.composer([]).visibility, defaults.composer([]).visibility);
    await reads.connect(hello, owner.hub_scope, async () => response);
    const shell = new ShellPlacements(read, form);
    assert.equal(shell.newChatInTitle, false);
    assert.equal(shell.newAgentInTitle, false);
    assert.deepEqual(shell.header.pinned, []);
    assert.equal(showDirectionBadges(read, form, true), false);
    const hidden = deviceChatToolRows(form, [], true).map(row => row.id);
    for (const host of [shell.header, shell.workspaceTabs, shell.messages(hidden), shell.composer(hidden)]) {
      assert.ok(host.visibility.size > 0);
      assert.deepEqual(new Set(host.visibility.values()), new Set(['hidden']));
    }
    await reads.connect({}, 'older', async () => assert.fail('legacy Hub must not be queried'));
    assert.equal(read, undefined);
    assert.deepEqual(new ShellPlacements(read, form).header, defaults.header);
  }
});

const conversation = source('components/Conversation.ets');
// Exercise the actual ArkUI getters and click handler without loading the device runtime.
const dock = source('models/ConversationDecisionDockModel.ets');
function member(input, name) {
  const start = input.indexOf('  ' + name + '(');
  assert.ok(start >= 0, name);
  const line = input.slice(start, input.indexOf('\n', start));
  return (line.endsWith('}') ? line : input.slice(start, input.indexOf('\n  }', start) + 4))
    .replace('@Computed ', '');
}
const methods = [
  ...['shellPlacements', 'composerPlacements', 'messagePlacements', 'pendingHost']
    .map(name => member(conversation, '@Computed get ' + name)),
  ...['composerAvailable', 'primaryStop', 'primaryEnabled', 'hasComposerAction', 'sendCurrent']
    .map(name => member(dock, name))
];
const button = conversation.slice(0, conversation.indexOf(".id('chat.send')"));
const click = button.slice(button.lastIndexOf('.onClick(') + '.onClick('.length, -1);
const Host = new Function('ShellPlacements', 'decisionHost', 'Haptics', 'return ' +
  stripTypeScriptTypes('class Host { get dock() { return this; } get host() { return this; }\n' + methods.join('\n') + '\n click = ' + click + ';\n}'))(
  ShellPlacements, decisionHost, { warning() {}, impactMedium() {} });

test('hiding every optional action leaves send, stop, pending decisions and recovery with the host', () => {
  for (const form of ['compact', 'regular']) {
    const events = [];
    const model = {
      publicPlacementRead: hiddenLayout(form), selected: { kind: 'session' }, draft: 'Hello',
      canCompose: () => true, canSend: () => true, canStop: () => !model.draft,
      hasSendableContext: () => false, stopPending: () => false, stop: admit => { if (admit()) events.push('stop'); }
    };
    const host = Object.assign(new Host(), {
      model, placementFormFactor: form, look: { hiddenChatTools: deviceChatToolRows(form, [], true).map(row => row.id) },
      active: true, mounted: true, viewingHistory: false, admission: () => true, attachments: { attachments: [] },
      sendDraft: () => events.push('send')
    });
    for (const actions of [host.composerPlacements, host.messagePlacements])
      assert.deepEqual(new Set(actions.visibility.values()), new Set(['hidden']));
    for (const draft of ['Hello', '']) {
      model.draft = draft;
      assert.ok(host.hasComposerAction() && host.primaryEnabled());
      host.click();
    }
    host.active = false;
    host.click();
    assert.deepEqual(events, ['send', 'stop']);
    host.active = true;
    assert.equal(host.pendingHost, 'none');
    for (const kind of ['approval', 'question']) {
      model.decision = { kind };
      model.selected.kind = 'session';
      assert.equal(host.pendingHost, 'agent');
      model.selected.kind = 'conversation';
      assert.equal(host.pendingHost, 'assistant');
    }
    host.viewingHistory = true;
    assert.equal(host.pendingHost, 'none');
  }
  assert.equal(conversation.match(/if \(this\.pendingHost !== 'none'\) this\.decisionDock\(\)/g).length, 2);
  assert.match(source('components/ConversationDecisionDock.ets'), /if \(this\.pendingHost === 'agent'\)\s*\{\s*AgentPendingCards\(/);
  assert.match(conversation, /if \(this\.model\.itemsPageError\)\s*\{\s*this\.itemsLoadErrorBanner\(/);
  const interaction = source('components/ConversationInteractionHost.ets');
  assert.match(interaction, /\.enabled\(!this\.model\.itemsRetrying && this\.model\.connected\)[\s\S]*?this\.model\.retryTranscriptLoad\(\)/);
});
