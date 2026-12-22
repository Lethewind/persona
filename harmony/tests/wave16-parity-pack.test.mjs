import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  buildCloseSpaceConfirmRequest,
  buildCloseSpacePreviewRequest,
  buildCloseSpaceUndoRequest,
  describeCloseSpaceError,
  parseSpaceCloseDone,
  parseSpaceClosePreview,
  parseSpaceCloseUndone
} from '../entry/src/main/ets/core/CloseSpace.ts';
import {
  extractSessionContextDiagnostic,
  findAdjacentUserTurnIndex,
  findFirstUnreadLineIndex,
  parseReplyTokenUsage
} from '../entry/src/main/ets/core/ChatDiagnostics.ts';
import {
  buildTerminalSubscribePayload,
  canSendTerminalKeysFallback
} from '../entry/src/main/ets/core/TerminalFit.ts';

test('CloseSpace parsers and request builders match iOS protocol', () => {
  const target = {
    group: 'hub1',
    manager: 'm1',
    machineId: 'mac1',
    name: 'ReleaseDesk',
    sessions: ['s1', 's2'],
    workspaceId: 'ws-1',
    kind: 'herdr'
  };
  assert.deepEqual(buildCloseSpacePreviewRequest(target), {
    preview: true,
    sessions: ['s1', 's2'],
    workspace_id: 'ws-1',
    kind: 'herdr'
  });
  assert.deepEqual(buildCloseSpaceConfirmRequest('tok-1'), { token: 'tok-1' });
  assert.deepEqual(buildCloseSpaceUndoRequest('undo-1'), { undo_token: 'undo-1' });

  const preview = parseSpaceClosePreview({
    ready: true,
    token: 'tok-1',
    agents: [{ session_id: 's1', title: 'Audit', outcome: 'close', archived: false }],
    workspace: { workspace_id: 'ws-1', action: 'close', dirty: 3 }
  });
  assert.equal(preview.ready, true);
  assert.equal(preview.token, 'tok-1');
  assert.equal(preview.agents[0].outcome, 'close');
  assert.equal(preview.workspace?.dirty, 3);

  const done = parseSpaceCloseDone({
    agents: [{ session_id: 's1', outcome: 'closed', archived: true }],
    undo_token: 'undo-99'
  });
  assert.equal(done.undoToken, 'undo-99');

  const undone = parseSpaceCloseUndone({ restored: ['s1'], failed: [] });
  assert.deepEqual(undone.restored, ['s1']);
  assert.equal(describeCloseSpaceError(404, '', 'not found'), 'close_space_too_old');
  assert.equal(describeCloseSpaceError(409, 'space_changed', 'changed'), 'space_changed');
});

test('ChatDiagnostics computes context usage, prompt cache hit rate, per-reply usage, unread separator, and turn jumps', () => {
  const now = Date.UTC(2026, 11, 1, 12, 0, 0);
  const diag = extractSessionContextDiagnostic({
    context_tokens: 170000,
    context_window: 200000,
    prompt_cache: { cache_read: 90000, cache_write: 5000, in: 5000, expires_at: new Date(now - 1000).toISOString() }
  }, now);
  assert.ok(diag);
  assert.equal(diag.usedPercent, 85);
  assert.equal(diag.tier, 'warn');
  assert.equal(diag.cacheHitPercent, 90);
  assert.equal(diag.cacheExpired, true);
  assert.equal(diag.compactLabel, '170K / 200K (85%) · 90% cache');

  const dangerDiag = extractSessionContextDiagnostic({ context_tokens: 190000, context_window: 200000 }, now);
  assert.equal(dangerDiag?.tier, 'danger');
  assert.equal(extractSessionContextDiagnostic({}, now), null);

  const replyUsage = parseReplyTokenUsage([{ in: 500, out: 300, cache_read: 9000, cache_write: 500 }]);
  assert.ok(replyUsage);
  assert.equal(replyUsage.total, 10300);
  assert.equal(replyUsage.hitRatePercent, 90);
  assert.equal(replyUsage.compactLabel, '10.3K tok · 300 out · 90% cache');

  const lines = [
    { id: 'u1', role: 'user', at: 1000 },
    { id: 'a1', role: 'assistant', at: 2000 },
    { id: 'u2', role: 'user', at: 3000 },
    { id: 'a2', role: 'assistant', at: 4000, unread: true }
  ];
  assert.equal(findFirstUnreadLineIndex(lines, 2500), 3);
  assert.equal(findAdjacentUserTurnIndex(lines, 3, -1), 2);
  assert.equal(findAdjacentUserTurnIndex(lines, 1, -1), 0);
  assert.equal(findAdjacentUserTurnIndex(lines, 0, 1), 2);
});

test('TerminalFit sends fit:true when terminal_fit supported and allows /keys fallback', () => {
  const payload = buildTerminalSubscribePayload({
    machineId: 'm1',
    sessionId: 's1',
    controlRequested: true,
    cols: 44,
    rows: 30,
    takeover: false,
    continuing: false,
    epoch: '',
    seq: 0,
    features: ['terminal_stream', 'terminal_control', 'terminal_fit']
  });
  assert.deepEqual(payload, {
    type: 'terminal_subscribe',
    machine_id: 'm1',
    session_id: 's1',
    control: { cols: 44, rows: 30 },
    fit: true
  });

  const withoutFit = buildTerminalSubscribePayload({
    machineId: 'm1',
    sessionId: 's1',
    controlRequested: true,
    cols: 44,
    rows: 30,
    takeover: true,
    continuing: false,
    epoch: '',
    seq: 0,
    features: ['terminal_stream', 'terminal_control']
  });
  assert.equal(withoutFit.fit, undefined);
  assert.equal(withoutFit.takeover, true);

  assert.equal(canSendTerminalKeysFallback('fitted', false), true);
  assert.equal(canSendTerminalKeysFallback('unsupported', false), true);
  assert.equal(canSendTerminalKeysFallback('off', true), true);
  assert.equal(canSendTerminalKeysFallback('off', false), false);
});

test('Wave 16 UI wiring: bottom-docked toasts, Inbox /retry, keep_seen_unread, Close Space, and Orca terminal fit', () => {
  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  const toastSrc = readFileSync(new URL('../entry/src/main/ets/components/FloatingToastOverlay.ets', import.meta.url), 'utf8');
  const inboxModelSrc = readFileSync(new URL('../entry/src/main/ets/models/InboxWorkspace.ets', import.meta.url), 'utf8');
  const inboxPageSrc = readFileSync(new URL('../entry/src/main/ets/components/InboxWorkspacePage.ets', import.meta.url), 'utf8');
  const clientModelSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  const connectionSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientConnectionController.ets', import.meta.url), 'utf8');
  const storeSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientSessionStore.ets', import.meta.url), 'utf8');
  const settingsSrc = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  const sessionWsSrc = readFileSync(new URL('../entry/src/main/ets/models/SessionWorkspace.ets', import.meta.url), 'utf8');
  const sessionToolsSrc = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');

  const overlayHostSrc = readFileSync(new URL('../entry/src/main/ets/components/ShellOverlayHost.ets', import.meta.url), 'utf8');
  const routeStateSrc = readFileSync(new URL('../entry/src/main/ets/core/ShellRouteState.ts', import.meta.url), 'utf8');

  assert.match(toastSrc, /@Param dockedBottom:\s*boolean\s*=\s*false/);
  assert.match(indexSrc, /isWide:\s*this\.wide\(\)/);
  assert.match(overlayHostSrc, /dockedBottom:\s*!this\.isWide/);
  assert.match(indexSrc, /toastBottomOffset:\s*this\.overlayToastBottom\(\)/);
  assert.match(indexSrc, /private overlayToastBottom\(\): number \{\s*try \{ return toastBottomOffset\(this\.getUIContext\(\), this\.environment, this\.phoneBottomBarRoom\(\)\)/);
  assert.match(overlayHostSrc, /bottomOffset:\s*this\.toastBottomOffset/);
  assert.match(routeStateSrc, /if \(keyboardVp > 0\) return 16;/);
  assert.match(readFileSync(new URL('../entry/src/main/ets/components/ShellBannerOverlayHost.ets', import.meta.url), 'utf8'), /windowHeightPx - environment\.safeBottomPx/);

  const topicsSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationTopicsSection.ets', import.meta.url), 'utf8');
  assert.match(topicsSrc, /SheetKeyboardAvoidMode\.RESIZE_ONLY/);
  assert.match(topicsSrc, /id\('overview\.topics\.empty'\)/);
  assert.match(connectionSrc, /conversationTopicsStore\.reconnect\(this\.model\)/);

  assert.match(inboxModelSrc, /retryInboxItem\(/);
  assert.match(inboxModelSrc, /this\.targetActionPath\(row,\s*'retry'\)/);
  assert.match(inboxModelSrc, /inbox_retry_stale/);
  assert.match(inboxPageSrc, /id\('inbox\.handling\.retry'\)/);

  assert.match(clientModelSrc, /setKeepSeenUnread\(/);
  assert.match(storeSrc, /keep_seen_unread/);
  assert.match(settingsSrc, /id\('appearance\.keep-seen-unread'\)/);

  assert.match(sessionWsSrc, /buildTerminalSubscribePayload\(/);
  assert.match(sessionWsSrc, /nextState === 'fitted'/);
  assert.match(sessionWsSrc, /nextState === 'taken'/);
  assert.match(sessionWsSrc, /type === 'terminal\.end'/);
  assert.match(sessionToolsSrc, /terminalControlState === 'fitted'/);
});
