import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// #30924: on a phone the in-chat screen is a sheet whose content is drawn from `inChatScreenRow`.
// Closing must hide the sheet and keep that row until the sheet has gone, or the sheet empties
// mid-dismissal and never slides down.
const modal = readFileSync(new URL('../entry/src/main/ets/components/ShellModalSheetsHost.ets', import.meta.url), 'utf8');
const indexSrc = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), '../entry/src/main/ets/models/ShellRoutes.ets'), 'utf8');

function method(name) {
  const start = indexSrc.search(new RegExp(`^  (?:private )?${name}\\(`, 'm'));
  assert.ok(start >= 0, `${name} is defined`);
  const end = indexSrc.indexOf('\n  }\n', start);
  return indexSrc.slice(indexSrc.indexOf('{', start) + 1, end);
}

function panel(wide) {
  const state = { inChatScreenOpen: true, inChatScreenRow: { id: 'machine' }, inChatScreenSession: { id: 'session' }, wide: () => wide };
  state.closeInChatScreen = new Function(method('closeInChatScreen')).bind(state);
  state.releaseInChatScreen = new Function(method('releaseInChatScreen')).bind(state);
  state.screenGeneration = 1;
  state.screenPhonePresentationToken = 2;
  state.screenDisappeared = new Function('generation', 'presentationToken', method('screenDisappeared')).bind(state);
  return state;
}

function sheetOptions(routes, presentation = [1, 2]) {
  const marker = 'this.inChatScreenSheetSystem(), ';
  const start = modal.indexOf(marker);
  assert.ok(start >= 0, 'the phone presents the in-chat screen as a sheet');
  const body = modal.slice(start + marker.length, modal.indexOf('\n        })', start)) + '}';
  const factory = new Function('presentation', 'SheetSize', 'SheetType', 'return ' + stripTypeScriptTypes(`(${body})`));
  return factory.call({ routes, wide: false }, presentation, {}, {});
}

test('closing the phone sheet keeps its content until the sheet has gone', () => {
  const state = panel(false);
  state.closeInChatScreen();
  assert.equal(state.inChatScreenOpen, false);
  assert.deepEqual(state.inChatScreenRow, { id: 'machine' }, 'the sheet still has its content while it slides down');
  assert.deepEqual(state.inChatScreenSession, { id: 'session' });

  sheetOptions(state).onDisappear();
  assert.equal(state.inChatScreenRow, undefined, 'the row is released once the sheet has gone');
  assert.equal(state.inChatScreenSession, undefined);
});

test('the wide split pane has no sheet and releases at once', () => {
  const state = panel(true);
  state.closeInChatScreen();
  assert.equal(state.inChatScreenOpen, false);
  assert.equal(state.inChatScreenRow, undefined);
  assert.equal(state.inChatScreenSession, undefined);
});

test('a late onDisappear does not release a panel that was opened again', () => {
  const state = panel(false);
  state.closeInChatScreen();
  state.inChatScreenOpen = true;
  state.inChatScreenRow = { id: 'other' };
  state.releaseInChatScreen();
  assert.deepEqual(state.inChatScreenRow, { id: 'other' });
});

test('a swipe-down dismissal goes through the same close', () => {
  const state = panel(false);
  let dismissals = 0;
  const dismiss = { dismiss: () => dismissals++ };
  sheetOptions(state, [1, 1]).onWillDismiss(dismiss);
  assert.equal(state.inChatScreenOpen, true);
  sheetOptions(state).onWillDismiss(dismiss);
  assert.equal(state.inChatScreenOpen, false);
  assert.equal(dismissals, 2);
  assert.equal(state.inChatScreenRow.id, 'machine');
});
