import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.'))
      return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  }
});

const { nativeActionOrder } = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
const { conversationActionLayout } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const source = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
const methods = ['messageMore', 'messagePinned', 'messageMenuIds', 'liftActions', 'messageFooterIDs',
  'canSelectMessageText', 'canUseMessageRevision', 'messageAction', 'showMenuTranslation', 'runMessageAction', 'sendSideReplyToMain', 'quoteLiftedText', 'forwardLiftedMessage'];
const code = methods.map(name => {
  const start = source.indexOf('  private ' + name + '(');
  assert.ok(start >= 0, name);
  const firstLine = source.slice(start, source.indexOf('\n', start));
  return firstLine.endsWith('}') ? firstLine : source.slice(start, source.indexOf('\n  }', start) + 4);
}).join('\n');
const Host = new Function('nativeActionOrder', 'tr', 'Symbols', '$r', 'translationActionLabel',
  stripTypeScriptTypes('class Host {\n' + code + '\n}') + '\nreturn Host;')(nativeActionOrder, key => key, {}, key => key, () => 'reply_translate');

function fixture() {
  const events = [];
  const owned = { id: 'reply', itemId: 'reply', ownerTarget: 'active-chat', role: 'assistant', text: 'A reply' };
  const host = Object.assign(new Host(), {
    active: true,
    model: { target: () => owned.ownerTarget, canAskOnTheSide: () => false, sideParentRow: () => undefined },
    readAloud: { active: false },
    revisions: { canFork: () => true, canRewind: () => true, canRewindCode: () => true },
    messagePlacements: conversationActionLayout(undefined, 'compact', 'messages'),
    messageEligibility: () => ({}),
    canStarMessage: () => false,
    canForwardMessage: () => true,
    translationEntry: () => undefined,
    offersInlineTranslateButton: () => true,
    isTranslationCandidate: () => true,
    effectiveReplyUsage: () => ({ output: 10 }),
    liftEditLabelKey: () => '',
    messages: { captureRevisionMenuLease: message => events.push(['lease', message.id]) },
    openRewindConfirmation: (message, variant) => events.push([variant, message.id]),
    copyMessage: message => events.push(['copy', message.id]),
  });
  return { host, owned, events };
}

test('the default puts common message actions in the native long press and keeps the existing reply footer', () => {
  const { host, owned } = fixture();
  assert.deepEqual(host.liftActions(owned),
    ['core/message.copy', 'core/message.select-text', 'core/message.quote', 'core/message.forward']);
  assert.deepEqual(host.messageFooterIDs(owned), ['core/message.translate', 'core/message.turn-usage']);
  assert.ok(host.messageMenuIds(owned, true).includes('core/message.copy'));
  assert.ok(host.messageMenuIds(owned, false).includes('core/message.translate'));
  assert.ok(!host.messageMenuIds(owned, false).includes('core/message.turn-usage'));
});

test('moving and hiding message actions changes their native entry points and keeps host revision checks', () => {
  const { host, owned, events } = fixture();
  const layout = host.messagePlacements;
  layout.visibility.set('core/message.copy', 'hidden');
  layout.visibility.set('core/message.translate', 'more');
  layout.visibility.set('core/message.turn-usage', 'more');
  layout.visibility.set('core/message.rewind-code', 'pinned');
  assert.ok(!host.liftActions(owned).includes('core/message.copy'));
  assert.ok(!host.messageMenuIds(owned, false).includes('core/message.copy'));
  assert.deepEqual(host.messageFooterIDs(owned), ['core/message.rewind-code']);
  assert.ok(host.messageMenuIds(owned, true).includes('core/message.turn-usage'));
  assert.ok(host.messageMenuIds(owned, true).includes('core/message.translate'));
  host.runMessageAction(owned, 'core/message.copy');
  host.runMessageAction(owned, 'core/message.rewind-code', undefined, true);
  assert.deepEqual(events, [['lease', 'reply'], ['code_and_conversation', 'reply']]);
  host.viewingHistory = true;
  assert.ok(!host.messageFooterIDs(owned).includes('core/message.rewind-code'));
  host.runMessageAction(owned, 'core/message.rewind-code', undefined, true);
  assert.equal(events.length, 2);
});

test('a live translation toggle follows its selected placement', () => {
  const { host, owned } = fixture();
  const translate = 'core/message.translate';
  host.translationEntry = () => ({ running: true, shown: true });
  assert.ok(host.messageFooterIDs(owned).includes(translate));
  host.messagePlacements.visibility.set(translate, 'more');
  assert.ok(!host.messageFooterIDs(owned).includes(translate));
  assert.ok(host.messageMenuIds(owned, false).includes(translate));
  host.messagePlacements.visibility.set(translate, 'hidden');
  assert.ok(!host.messageFooterIDs(owned).includes(translate));
  assert.ok(!host.messageMenuIds(owned, false).includes(translate));
});

test('side chat and device speech use the same More, pin and click eligibility as other message actions', () => {
  const { host, owned, events } = fixture();
  const ask = 'core/message.ask-on-side', send = 'core/message.send-to-main', read = 'read-aloud';
  host.model.selected = { title: 'Example' };
  host.model.canAskOnTheSide = () => true;
  host.model.sideParentRow = () => ({});
  host.messages = { copyTextForMessage: message => message.text };
  host.openSelectionSideQuestion = text => events.push(text);
  host.quoteSideReply = () => events.push(send);
  host.readMessageAloud = () => events.push(read);
  for (const lifted of [false, true]) {
    assert.deepEqual(host.messageMenuIds(owned, lifted).slice(0, 6), [
      'core/message.copy', 'core/message.use-as-context', ask, send, 'core/message.translate', read
    ]);
    for (const id of [ask, send, read]) {
      assert.ok(!host.messageMenuIds({ ...owned, text: ' ' }, lifted).includes(id));
    }
    assert.deepEqual(host.messageMenuIds({ ...owned, role: 'user' }, lifted).filter(id => [ask, send, read].includes(id)), [ask]);
  }
  for (const id of [ask, send, read]) {
    host.runMessageAction(owned, id);
    host.messagePlacements.visibility.set(id, 'hidden');
    assert.ok(!host.messageMenuIds(owned, true).includes(id));
    assert.ok(!host.messageFooterIDs(owned).includes(id));
    host.runMessageAction(owned, id);
    host.messagePlacements.visibility.delete(id);
    assert.ok(!host.messageMenuIds(owned, false).includes(id));
    host.runMessageAction(owned, id);
  }
  assert.deepEqual(events, [owned.text, send, read]);
  host.messagePlacements.visibility.set(send, 'pinned');
  assert.ok(host.messageFooterIDs(owned).includes(send));
  assert.ok(!host.messageMenuIds(owned, false).includes(send));
  host.runMessageAction(owned, send);
  host.runMessageAction(owned, send, undefined, true);
  host.model.sideParentRow = () => undefined;
  host.runMessageAction(owned, send, undefined, true);
  assert.deepEqual(events, [owned.text, send, read, send]);
  host.messagePlacements.visibility.clear();
  for (const lifted of [true, false]) assert.deepEqual(host.messageMenuIds(owned, lifted), []);
});

test('retained inline and lifted actions recheck the live placement before dispatch', () => {
  const { host, owned, events } = fixture();
  host.model.sideParentRow = () => ({});
  host.quoteSideReply = () => events.push('parent');
  host.currentLift = () => owned;
  host.translationEntry = () => ({ shown: true, switchable: true, hasSpeakableText: true });
  host.sendSideReplyToMain(owned);
  assert.deepEqual(events, ['parent']);
  for (const id of host.messagePlacements.visibility.keys()) host.messagePlacements.visibility.set(id, 'hidden');
  assert.deepEqual(host.messageFooterIDs(owned), []);
  assert.deepEqual(host.liftActions(owned), []);
  host.sendSideReplyToMain(owned);
  host.quoteLiftedText('example');
  host.forwardLiftedMessage(true);
  host.forwardLiftedMessage(false);
  assert.deepEqual(events, ['parent']);
});
