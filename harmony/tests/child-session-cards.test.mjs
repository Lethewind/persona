// A child session with no call in its parent's transcript is a card in the parent's chat (web lib/child-cards.ts).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { childCardsOf, childCardStatus, placeChildCards } from '../entry/src/main/ets/core/ChildCards.ts';

const row = (session, data, state = 'idle', machine = 'mac') => ({ machine, session, title: data.title ?? '', state, data });

test('the cards are the rows folded under the chat, its orphan subagents, and no worker, side or embedded subagent', () => {
  const rows = [
    row('codex-child', { folded_under: 'parent', title: 'Port the card', started_at: '2026-12-01T10:05:00Z' }, 'working'),
    row('remote-child', { folded_under: 'parent', folded_under_machine_id: 'mac', started_at: '2026-12-01T10:01:00Z' }, 'idle', 'box'),
    row('orphan', { is_subagent: true, parent_session_id: 'parent', started_at: '2026-12-01T10:03:00Z' }),
    row('worker', { folded_under: 'parent', folded_as: 'worker' }),
    row('side', { folded_under: 'parent', folded_as: 'side' }),
    row('side-child', { folded_under: 'parent', folded_side: 'side' }),
    row('parent@agent', { folded_under: 'parent' }),
    row('elsewhere', { folded_under: 'another' }),
    row('other-machine', { folded_under: 'parent' }, 'idle', 'box'),
    row('called', { folded_under: 'parent' })
  ];
  assert.deepEqual(childCardsOf(rows, 'mac', 'parent', new Set(['called'])).map(c => [c.machine, c.session]),
    [['box', 'remote-child'], ['mac', 'orphan'], ['mac', 'codex-child']]);
});

test('a card says whether its child runs, failed, stopped or is done, as web childStatus does', () => {
  assert.equal(childCardStatus('working', {}), 'running');
  assert.equal(childCardStatus('needs_you', {}), 'running');
  assert.equal(childCardStatus('idle', { background_working: true }), 'running');
  assert.equal(childCardStatus('unread', { turn_error: 'rate limited' }), 'failed');
  assert.equal(childCardStatus('idle', { status: 'interrupted' }), 'stopped');
  assert.equal(childCardStatus('unread', {}), 'completed');
  // the same child, pushed again: its card's status changes, its place does not
  const before = childCardsOf([row('c', { folded_under: 'p', started_at: '2026-12-01T10:00:00Z' }, 'working')], 'mac', 'p');
  const after = childCardsOf([row('c', { folded_under: 'p', started_at: '2026-12-01T10:00:00Z', turn_error: 'boom' }, 'unread')], 'mac', 'p');
  assert.equal(before[0].status, 'running');
  assert.equal(after[0].status, 'failed');
  assert.equal(before[0].at, after[0].at);
});

test('each card sits under the work of the exchange that was going on when its child started', () => {
  const at = iso => Date.parse(iso);
  const messages = [
    { id: 'u1', role: 'user', at: at('2026-12-01T10:00:00Z') },
    { id: 'w1', role: 'work', at: at('2026-12-01T10:00:05Z') },
    { id: 'a1', role: 'assistant', at: at('2026-12-01T10:02:00Z') },
    { id: 'u2', role: 'user', at: at('2026-12-01T11:00:00Z') },
    { id: 'a2', role: 'assistant', at: at('2026-12-01T11:00:30Z') },
    { id: 'u3', role: 'user', at: at('2026-12-01T12:00:00Z') }
  ];
  const card = (session, when) => ({ machine: 'mac', session, title: '', status: 'running', agent: '', model: '', lastText: '', at: when ? at(when) : NaN });
  const placed = placeChildCards(messages, [card('first', '2026-12-01T10:01:00Z'), card('second', '2026-12-01T11:10:00Z'), card('early', '2026-12-01T09:00:00Z'), card('waits', '2026-12-01T12:30:00Z')], false);
  assert.deepEqual([...placed].map(([id, cards]) => [id, cards.map(c => c.session)]), [['w1', ['first']], ['a2', ['second']]]);
  const complete = placeChildCards(messages, [card('early', '2026-12-01T09:00:00Z'), card('untimed')], true);
  assert.deepEqual([...complete].map(([id, cards]) => [id, cards.map(c => c.session)]), [['w1', ['early']]]);
});

test('the chat draws each placed card once, after its message, and opens the child on tap', () => {
  const chat = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  assert.match(chat, /if \(!entry\.item\.joinsNext\) Repeat<ChildCard>\(this\.messages\.childCardPlaces\.get\(entry\.item\.message!\.id\)/);
  assert.match(chat, /ChildSessionCard\(\{ card: child\.item, onOpen: \(machine: string, session: string\): void => this\.openSubagentSession\(session, machine\)/);
  assert.match(readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8'), /r\.raw\.includes\(sid\)/, 'only rows naming the session are parsed');
  const cards = readFileSync(new URL('../entry/src/main/ets/components/WorkflowSubagentCards.ets', import.meta.url), 'utf8');
  assert.match(cards, /export struct ChildSessionCard/);
});

test('the card strings ship in base, en_US, zh_CN and ja_JP', () => {
  const keys = ['child_card_status_running', 'child_card_status_failed', 'child_card_status_stopped', 'child_card_status_completed', 'child_card_untitled'];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const table = Object.fromEntries(JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/child_cards.json`, import.meta.url), 'utf8')).string.map(s => [s.name, s.value]));
    for (const key of keys) assert.ok(table[key], `${locale} ${key}`);
  }
});
