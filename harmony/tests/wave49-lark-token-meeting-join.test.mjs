import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier === '../platform/HubTransport') {
      return { url: 'wave49:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave49:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8')
      .replace(/@ObservedV2\s*/g, '')
      .replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
  }
});

const tokenSrc = await import('../entry/src/main/ets/core/LarkBotTokenSource.ts');
const meetingJoin = await import('../entry/src/main/ets/core/LarkMeetingJoin.ts');
const fleet = await import('../entry/src/main/ets/core/SupervisionFleet.ts');
const registry = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const { LarkMeetingJoinModel } = await import('../entry/src/main/ets/models/LarkMeetingJoinModel.ets');
const { HttpFailure } = await import('wave49:transport');

const harmonyRoot = resolve(import.meta.dirname, '..');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');

test('Pillar A1 (#31910/#31925/#32121): LarkBotTokenSource decodes secret/extension modes, larkcli hints & turn_off_warnings', () => {
  // Older hub fallback: has_secret=true without configured/secret_stored
  const legacy = tokenSrc.parseLarkBotCredentialsState({
    enabled: true,
    app_id: 'cli_a1',
    has_secret: true,
    connected: true
  });
  assert.equal(legacy.configured, true);
  assert.equal(legacy.secretStored, true);
  assert.equal(legacy.tokenSource.source, 'secret');
  assert.equal(legacy.tokenSource.configTokenSourceInvalid, false);

  // Extension mode: configured=true, secret_stored=false, larkcli kept profile, token_status, config flags
  const ext = tokenSrc.parseLarkBotCredentialsState({
    enabled: true,
    app_id: 'cli_a2',
    domain: 'https://open.feishu.cn',
    has_secret: true,
    configured: true,
    secret_stored: false,
    token_source: 'extension',
    token_provider: 'feishu-auth/provider',
    token_providers: [{ id: 'feishu-auth/provider', name: 'Feishu Auth Extension', extension: 'feishu-auth' }],
    token_status: { at: 1765900000, ok: true, call: 'tenant' },
    config_secret_ignored: true,
    config_token_source_invalid: true,
    larkcli: { managed_profile_kept: true, managed_profile_active: true }
  });
  assert.equal(ext.configured, true);
  assert.equal(ext.secretStored, false);
  assert.equal(ext.tokenSource.source, 'extension');
  assert.equal(ext.tokenSource.provider, 'feishu-auth/provider');
  assert.equal(ext.tokenSource.providerName, 'Feishu Auth Extension');
  assert.equal(ext.tokenSource.status?.ok, true);
  assert.equal(ext.tokenSource.configSecretIgnored, true);
  assert.equal(ext.tokenSource.configTokenSourceInvalid, true);
  assert.equal(ext.managedProfileKept, true);
  assert.equal(ext.managedProfileActive, true);
  assert.equal(tokenSrc.isLarkTokenSwitchAgain(ext.tokenSource, 'feishu-auth/provider'), true);
  assert.equal(tokenSrc.isLarkTokenSwitchAgain(ext.tokenSource, 'other/provider'), false);

  // Payloads never carry app_secret
  const switchPayload = tokenSrc.buildSwitchTokenSourcePayload('feishu-auth/provider', 'cli_a2', 'feishu');
  assert.deepEqual(switchPayload, { provider: 'feishu-auth/provider', app_id: 'cli_a2', domain: 'feishu' });
  assert.equal(tokenSrc.buildSwitchTokenSourcePayload('', 'cli_a2'), null);
  assert.deepEqual(tokenSrc.buildClearLarkAppPayload(), { app_id: '' });

  // Extension turn_off_warnings parsing (strings + objects, deduplicated)
  const warnings = tokenSrc.parseExtensionTurnOffWarnings({
    turn_off_warnings: ['Bot loses token access', { message: 'Reconnect required' }, 'Bot loses token access', '']
  });
  assert.deepEqual(warnings, ['Bot loses token access', 'Reconnect required']);
  assert.match(tokenSrc.formatExtensionTurnOffWarningMessage('Feishu Auth', warnings), /Feishu Auth\n\nBot loses token access\nReconnect required/);
});

test('Pillar A2: SettingsPage wires turn_off_warnings in extension detail, remove & toggle confirmations', () => {
  const settingsSrc = readFileSync(resolve(etsRoot, 'components/SettingsPage.ets'), 'utf8');
  assert.match(settingsSrc, /parseExtensionTurnOffWarnings/);
  assert.match(settingsSrc, /extension\.turn_off_warnings/);
  assert.match(settingsSrc, /handleExtensionToggle/);
  assert.equal((settingsSrc.match(/id\('extension\.turn_off_warnings'\)/g) || []).length, 1);
});

test('Pillar B1 (#32149/#32152): LarkMeetingJoin validates 9-digit numbers/links, closed enums & password-free storage', () => {
  assert.equal(meetingJoin.isLarkMeetingJoinSupported(['lark_meeting_join']), true);
  assert.equal(meetingJoin.isLarkMeetingJoinSupported([]), false);

  assert.equal(meetingJoin.extractLarkMeetingNumber('123 456 789'), '123456789');
  assert.equal(meetingJoin.extractLarkMeetingNumber('123-456-789'), '123456789');
  assert.equal(meetingJoin.extractLarkMeetingNumber('https://vc.feishu.cn/j/987654321?from=copy'), '987654321');
  assert.equal(meetingJoin.extractLarkMeetingNumber('12345'), '');
  assert.equal(meetingJoin.buildLarkMeetingJoinRequest('987654321', 'x'.repeat(65)), null);
  assert.deepEqual(meetingJoin.buildLarkMeetingJoinRequest('123-456-789', 'pass', 'ev_1'), {
    meeting_no: '123456789',
    password: 'pass',
    event_id: 'ev_1'
  });

  const parsedUpcoming = meetingJoin.parseLarkUpcomingMeetings({
    calendar: 'needs_grant',
    grant_pending: true,
    grant_link: 'https://open.feishu.cn/grant/1',
    events: [{ event_id: 'ev1', title: 'Standup', meeting_no: '111222333', in_progress: true, is_organizer: true, private: false }]
  });
  assert.equal(parsedUpcoming.calendar, 'needs_grant');
  assert.equal(parsedUpcoming.grantPending, true);
  assert.equal(parsedUpcoming.grantLink, 'https://open.feishu.cn/grant/1');
  assert.equal(parsedUpcoming.events[0].meetingNo, '111222333');

  // grant_link cleared when grant_pending is false
  assert.equal(meetingJoin.parseLarkUpcomingMeetings({ calendar: 'needs_grant', grant_pending: false, grant_link: 'stale' }).grantLink, '');

  // Unknown action decodes to 'none'
  const joined = meetingJoin.parseLarkMeetingJoin({
    recording_id: 'rec-1',
    state: 'failed',
    reason: 'password_required',
    message: 'Enter password',
    retryable: true,
    action: 'future_action'
  });
  assert.equal(joined.action, 'none');
  assert.equal(joined.retryable, true);
  assert.equal(meetingJoin.shouldHideLarkMeetingJoinForError(meetingJoin.decodeLarkMeetingJoinErrorCode('lark_meeting_join_off')), true);

  // Relaunch serialization excludes passwords
  const serialized = meetingJoin.serializePersistedLarkJoin({
    hubId: 'hub-1',
    manager: 'personal',
    recordingId: 'rec-1',
    meetingNo: '123 456 789',
    title: 'Design sync',
    state: 'waiting',
    giveUpAt: '2026-12-17T12:00:00Z'
  });
  assert.equal(serialized.includes('password'), false);
  const restored = meetingJoin.deserializePersistedLarkJoin(serialized);
  assert.equal(restored?.recordingId, 'rec-1');
  assert.equal(restored?.meetingNo, '123456789');
});

test('Pillar B2: LarkMeetingJoinModel manages upcoming, calendar-grant idempotency, join, poll, stop & configure', async () => {
  const calls = [];
  const state = { gen: 1, scope: 'hub-1/personal' };
  const model = {
    connected: true,
    features: ['lark_meeting_join'],
    scope: () => state.scope,
    connectionGeneration: () => state.gen,
    owns: (g, s) => g === state.gen && s === state.scope,
    repo: () => ({
      call: async (path, method = 'GET', body = {}) => {
        calls.push({ path, method, body });
        if (path === '/api/v1/meetings/lark/upcoming') {
          return { calendar: 'needs_grant', events: [], grant_pending: false };
        }
        if (path === '/api/v1/meetings/lark/calendar-grant') {
          return { link: 'https://open.feishu.cn/auth/grant-xyz' };
        }
        if (path === '/api/v1/meetings/lark/join') {
          return { recording_id: 'rec-join-1', state: 'waiting', reason: 'not_started', message: 'Waiting' };
        }
        if (path === '/api/v1/meetings/lark/join/rec-join-1') {
          throw new HttpFailure(404, 'join_not_found');
        }
        if (path === '/api/v1/recordings/rec-join-1/stop') {
          return { stopped: true };
        }
        if (path === '/api/v1/bots/feishu/meetings/configure') {
          return { ok: true, apply_url: 'https://open.feishu.cn/apply' };
        }
        return {};
      }
    })
  };

  const coordinator = new LarkMeetingJoinModel();
  await coordinator.refreshUpcoming(model);
  assert.equal(coordinator.visible, true);
  assert.equal(coordinator.calendar, 'needs_grant');

  // calendar-grant called once; subsequent call while grantPending reuses grantLink without POST
  assert.equal(await coordinator.requestCalendarGrant(model), 'https://open.feishu.cn/auth/grant-xyz');
  assert.equal(await coordinator.requestCalendarGrant(model), 'https://open.feishu.cn/auth/grant-xyz');
  assert.equal(calls.filter((c) => c.path === '/api/v1/meetings/lark/calendar-grant').length, 1);

  const joined = await coordinator.join(model, '123456789', 'secret-pass');
  assert.equal(joined?.state, 'waiting');
  assert.equal(JSON.stringify(coordinator).includes('secret-pass'), false);

  assert.equal(await coordinator.cancelWait(model), true);
  assert.equal(coordinator.activeJoin?.state, 'cancelled');

  // Poll 404 join_not_found clears lost join cleanly
  await coordinator.join(model, '123456789');
  assert.equal(await coordinator.pollOnce(model), null);
  assert.equal(coordinator.activeJoin, null);

  assert.equal(await coordinator.enableMeetingPermissions(model), true);
  assert.equal(coordinator.permissionApplyUrl, 'https://open.feishu.cn/apply');

  // Recording elsewhere lark device label & Settings v2 search coverage
  assert.equal(fleet.recordingDeviceLabelKey('lark'), 'supervision_device_lark');
  const ctx = { pairedHub: true, features: [], hasScreenSharing: true, hasAlarms: true, advanced: true, recordingModule: true };
  assert.equal(registry.searchSettingsV2('feishu', ctx).entries.some((m) => m.entry.id === 'integrations'), true);
});

test('Wave 49 4-locale string files are complete with zero duplicate key collisions', () => {
  const expectedKeys = [
    'extension_turn_off_warning_title',
    'lark_token_source_title',
    'lark_token_source_secret',
    'lark_token_source_extension',
    'lark_token_source_test_switch',
    'lark_token_source_use_another_app',
    'lark_token_source_invalid_config',
    'lark_token_source_managed_profile_kept',
    'lark_meeting_join_title',
    'lark_meeting_join_action',
    'lark_meeting_join_number_placeholder',
    'lark_meeting_join_password_placeholder',
    'lark_meeting_join_waiting',
    'lark_meeting_join_joined',
    'lark_meeting_join_fallback_device',
    'lark_meeting_join_enable_permissions'
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const filePath = resolve(resRoot, `${locale}/element/wave49_lark_token_meeting.json`);
    assert.equal(existsSync(filePath), true, `Missing locale file: ${filePath}`);
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
    const keys = new Map();
    for (const entry of parsed.string || []) {
      assert.equal(typeof entry.value, 'string');
      assert.notEqual(entry.value.trim(), '', `Empty translation for ${locale}:${entry.name}`);
      keys.set(entry.name, entry.value);
    }
    for (const key of expectedKeys) {
      assert.equal(keys.has(key), true, `Missing key ${key} in ${locale}`);
    }
    const elemDir = resolve(resRoot, `${locale}/element`);
    for (const fileName of readdirSync(elemDir)) {
      if (fileName === 'wave49_lark_token_meeting.json' || !fileName.endsWith('.json')) continue;
      const other = JSON.parse(readFileSync(resolve(elemDir, fileName), 'utf8'));
      for (const entry of other.string || []) {
        assert.equal(keys.has(entry.name), false, `Duplicate key ${entry.name} in ${locale}/element/${fileName}`);
      }
    }
  }
});

test('LarkMeetingJoin validates https grant_link URLs and rejects traversal/surrogate recordingId path segments', () => {
  const validGrantLinks = [
    'https://open.feishu.cn/grant/1',
    'https://open.larksuite.com:8443/grant?code=1&user=me@example.com',
    'https://[2001:db8::1]:8443/grant'
  ];
  for (const link of validGrantLinks) {
    const res = meetingJoin.parseLarkUpcomingMeetings({
      calendar: 'needs_grant',
      grant_pending: true,
      grant_link: link,
      events: []
    });
    assert.equal(res.grantLink, link, `expected valid https grant_link to be kept: ${link}`);
  }

  const unsafeGrantLinks = [
    'javascript:alert(1)',
    'data:text/html,<script>alert(1)</script>',
    'file:///etc/passwd',
    'http://open.feishu.cn/grant/1',
    'https://user:secret@example.com/grant/1',
    'https://open.feishu.cn/grant/1\r\nX-Injected: 1',
    'https://open.feishu.cn/grant 1',
    'https://open.feishu.cn/grant\\1',
    'https://open.feishu.cn:0/grant/1',
    'https://open.feishu.cn:65536/grant/1',
    'https://..bad../grant/1',
    'https://[bad]/grant/1'
  ];
  for (const link of unsafeGrantLinks) {
    const res = meetingJoin.parseLarkUpcomingMeetings({
      calendar: 'needs_grant',
      grant_pending: true,
      grant_link: link,
      events: []
    });
    assert.equal(res.grantLink, '', `expected unsafe grant_link to be rejected: ${link}`);
  }

  assert.equal(meetingJoin.larkMeetingJoinPollPath('rec-1'), '/api/v1/meetings/lark/join/rec-1');
  assert.equal(meetingJoin.larkMeetingJoinStopPath('rec-1'), '/api/v1/recordings/rec-1/stop');
  assert.equal(meetingJoin.larkMeetingJoinPollPath('rec_2026:abc'), '/api/v1/meetings/lark/join/rec_2026%3Aabc');
  assert.equal(meetingJoin.larkMeetingJoinStopPath('rec_2026:abc'), '/api/v1/recordings/rec_2026%3Aabc/stop');

  const unsafeRecordingIds = [
    '',
    '   ',
    '.',
    '..',
    ' .. ',
    'rec/../../admin',
    'rec\\evil',
    'rec\r\nX-Hdr: 1',
    'rec\u0000id',
    'rec\ud800',
    'rec\udc00'
  ];
  for (const badId of unsafeRecordingIds) {
    assert.equal(meetingJoin.larkMeetingJoinPollPath(badId), '', `expected poll path to reject ${JSON.stringify(badId)}`);
    assert.equal(meetingJoin.larkMeetingJoinStopPath(badId), '', `expected stop path to reject ${JSON.stringify(badId)}`);
  }
});
