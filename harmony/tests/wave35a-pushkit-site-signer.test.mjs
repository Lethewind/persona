import test from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(testDir, '../..');
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');
const resRoot = resolve(mainRoot, 'resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

const sdkMock = {
  token: 'A1B2C3D4E5F6G7H8I9J0W9X0',
  shouldThrow: false,
  getTokenCalls: 0,
  hilogCalls: []
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.PushKit') return { url: 'w35a-kit:push', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w35a-kit:ability', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w35a-kit:hilog', shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (specifier.endsWith('.ts') || specifier.endsWith('.ets')) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(base.href + '.ts');
      try {
        readFileSync(tsUrl);
        return { url: tsUrl.href, shortCircuit: true };
      } catch {
        return { url: base.href + '.ets', shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w35a-kit:push') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const pushService = {
            async getToken() {
              globalThis.__w35aSdk.getTokenCalls++;
              if (globalThis.__w35aSdk.shouldThrow) throw new Error('push unavailable');
              return globalThis.__w35aSdk.token;
            },
            on() {},
            off() {},
            receiveMessage() {}
          };
        `
      };
    }
    if (url === 'w35a-kit:ability') {
      return { format: 'module', shortCircuit: true, source: 'export {};' };
    }
    if (url === 'w35a-kit:hilog') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = {
            info(...args) { globalThis.__w35aSdk.hilogCalls.push(args); },
            warn(...args) { globalThis.__w35aSdk.hilogCalls.push(args); },
            error(...args) { globalThis.__w35aSdk.hilogCalls.push(args); }
          };
        `
      };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

globalThis.__w35aSdk = sdkMock;

const {
  buildPushKitDiagnosticsSnapshot,
  maskPushKitToken,
  normalizePushKitStatus
} = await import('../entry/src/main/ets/core/PushKitDiagnostics.ts');

const { NativePushKit } = await import('../entry/src/main/ets/platform/NativePushKit.ets');

test('1. PushKitDiagnostics masks tokens without distinguishing equal-length values', () => {
  assert.equal(maskPushKitToken(''), '');
  assert.equal(maskPushKitToken('ab'), '[redacted]');
  assert.equal(maskPushKitToken('abcd1234'), '[redacted]');
  assert.equal(maskPushKitToken('A1B2C3MNO9W9X0'), '[redacted]');

  const idleSnap = buildPushKitDiagnosticsSnapshot({ status: 'idle', registered: false, token: '' });
  assert.equal(idleSnap.status, 'idle');
  assert.equal(idleSnap.hasToken, false);
  assert.equal(idleSnap.registered, false);
  assert.equal(idleSnap.maskedToken, '');
  assert.equal(idleSnap.tokenLength, 0);

  const readySnap = buildPushKitDiagnosticsSnapshot({
    status: 'token_ready',
    registered: false,
    token: '  A1B2C3MNO9W9X0  ',
    lastCheckedAtMs: 12345,
    messageCount: 3
  });
  assert.equal(readySnap.status, 'token_ready');
  assert.equal(readySnap.hasToken, true);
  assert.equal(readySnap.registered, false);
  assert.equal(readySnap.maskedToken, '[redacted]');
  assert.equal(readySnap.tokenLength, 14);
  assert.deepEqual(readySnap, buildPushKitDiagnosticsSnapshot({
    registered: false, token: 'A1B2C3MNO9W9X1', lastCheckedAtMs: 12345, messageCount: 3
  }));
  assert.equal(readySnap.lastCheckedAtMs, 12345);
  assert.equal(readySnap.messageCount, 3);

  const regSnap = buildPushKitDiagnosticsSnapshot({
    status: 'registered',
    registered: true,
    token: 'A1B2C3MNO9W9X0'
  });
  assert.equal(regSnap.status, 'registered');
  assert.equal(regSnap.registered, true);

  assert.equal(normalizePushKitStatus('registered', false, true), 'token_ready');
  const mismatchedSnap = buildPushKitDiagnosticsSnapshot({
    status: 'registered',
    registered: false,
    token: 'A1B2C3MNO9W9X0'
  });
  assert.equal(mismatchedSnap.status, 'token_ready');
  assert.equal(mismatchedSnap.registered, false);
});

test('2. NativePushKit.inspectToken() reads locally on-demand, preserves registered state on transient offline failure, and reports rotation without rebinding', async () => {
  sdkMock.token = 'A1B2C3D4E5F6G7H8I9J0W9X0';
  sdkMock.shouldThrow = false;
  sdkMock.getTokenCalls = 0;
  sdkMock.hilogCalls = [];

  // Cold empty inspectToken() failure -> unavailable
  const coldPush = new NativePushKit();
  sdkMock.shouldThrow = true;
  const coldUnavailable = await coldPush.inspectToken();
  assert.equal(coldUnavailable.status, 'unavailable');
  assert.equal(coldUnavailable.hasToken, false);
  assert.equal(coldUnavailable.registered, false);
  assert.equal(coldPush.getTokenForCopy(), '');
  sdkMock.shouldThrow = false;

  let hubRegisterCalls = 0;
  const registrationEvents = [];
  const push = new NativePushKit();
  await push.registerWithHub(async () => {
    hubRegisterCalls++;
    return true;
  });
  assert.equal(hubRegisterCalls, 0);

  const beforeSnap = push.diagnosticsSnapshot();
  assert.equal(beforeSnap.status, 'idle');

  // Bind callbacks via initialize(), then swap token and inspectToken()
  await push.initialize(
    {},
    {
      registerToken: async () => {
        hubRegisterCalls++;
        return true;
      },
      onRegistrationChange: (registered, token) => {
        registrationEvents.push({ registered, token });
      }
    }
  );
  assert.equal(hubRegisterCalls, 1);
  assert.equal(registrationEvents.length, 1);
  assert.equal(push.registered, true);

  // Diagnostics report the observed token without touching the active registration.
  sdkMock.token = 'Z9Y8X7W6V5U4T3S2R1Q0K9L0';
  const callsBeforeInspect = hubRegisterCalls;
  const inspected = await push.inspectToken();

  assert.equal(hubRegisterCalls, callsBeforeInspect, 'inspectToken must NEVER send token to Hub');
  assert.equal(sdkMock.hilogCalls.length, 0, 'inspectToken must NEVER log raw tokens to hilog');
  assert.equal(inspected.hasToken, true);
  assert.equal(inspected.maskedToken, '[redacted]');
  assert.equal(inspected.status, 'token_ready');
  assert.equal(inspected.registered, false);
  assert.equal(registrationEvents.length, 1);
  assert.equal(push.isRegisteredForHub(''), true);
  assert.equal(push.token, 'A1B2C3D4E5F6G7H8I9J0W9X0');
  assert.equal(push.getTokenForCopy(), 'Z9Y8X7W6V5U4T3S2R1Q0K9L0');

  // Re-register with Hub, then verify same token preserves registered state
  assert.equal(await push.refreshToken(), true);
  assert.equal(hubRegisterCalls, callsBeforeInspect + 1);
  assert.deepEqual(registrationEvents.at(-1), { registered: true, token: sdkMock.token });
  const reInspected = await push.inspectToken();
  assert.equal(reInspected.status, 'registered');
  assert.equal(reInspected.registered, true);

  // Offline/transient failure while already registered preserves token & registered === true
  const eventsBeforeOffline = registrationEvents.length;
  sdkMock.shouldThrow = true;
  const offlineThrowSnap = await push.inspectToken();
  assert.equal(offlineThrowSnap.status, 'registered');
  assert.equal(offlineThrowSnap.registered, true);
  assert.equal(offlineThrowSnap.hasToken, true);
  assert.equal(offlineThrowSnap.maskedToken, '[redacted]');
  assert.equal(push.getTokenForCopy(), 'Z9Y8X7W6V5U4T3S2R1Q0K9L0');
  assert.equal(registrationEvents.length, eventsBeforeOffline);

  sdkMock.shouldThrow = false;
  sdkMock.token = '';
  const offlineEmptySnap = await push.inspectToken();
  assert.equal(offlineEmptySnap.status, 'registered');
  assert.equal(offlineEmptySnap.registered, true);
  assert.equal(push.getTokenForCopy(), 'Z9Y8X7W6V5U4T3S2R1Q0K9L0');
  assert.equal(registrationEvents.length, eventsBeforeOffline);
});

test('3. SettingsPage & ClientModel PushKit Diagnostics obey privacy, a11y >=44vp, FlexWrap, and 4-Morph invariants', () => {
  const clientSrc = readFileSync(resolve(etsRoot, 'models/ClientModel.ets'), 'utf8');
  assert.match(clientSrc, /pushKitDiagnosticsSnapshot\(\):\s*PushKitDiagnosticsSnapshot/);
  assert.match(clientSrc, /async inspectPushKitToken\(\):\s*Promise<PushKitDiagnosticsSnapshot>/);
  assert.match(clientSrc, /getPushKitTokenForCopy\(\):\s*string/);

  const settingsSrc = readFileSync(resolve(etsRoot, 'components/SettingsPage.ets'), 'utf8');
  assert.match(settingsSrc, /\.id\('settings\.diagnostics\.pushkit'\)/);
  assert.match(settingsSrc, /\.id\('settings\.diagnostics\.pushkit\.inspect'\)/);
  assert.match(settingsSrc, /\.id\('settings\.diagnostics\.pushkit\.copy'\)/);
  assert.match(settingsSrc, /Tokens\.controlBar/);
  assert.match(settingsSrc, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  assert.match(settingsSrc, /accessibilityText\(this\.pushKitInspectBusy \? tr\('pushkit_diag_inspecting_button'\) : tr\('pushkit_diag_inspect_button'\)\)/);
  assert.match(settingsSrc, /accessibilityText\(tr\('pushkit_diag_copy_button'\)\)/);
  assert.match(settingsSrc, /pasteboard\.getSystemPasteboard\(\)/);
  assert.doesNotMatch(settingsSrc, /@Local\s+private\s+pushKitSnapshot/);
  assert.match(settingsSrc, /private pushKitSnapshotView\(\):\s*PushKitDiagnosticsSnapshot\s*\{\s*return this\.model\.pushKitDiagnosticsSnapshot\(\);/);

  // Must not auto-inspect on appear or page load
  const appearSlice = settingsSrc.slice(settingsSrc.indexOf('aboutToAppear():'), settingsSrc.indexOf('private async loadLook()'));
  assert.doesNotMatch(appearSlice, /inspectPushKit/);
  const loadSlice = settingsSrc.slice(settingsSrc.indexOf('private async loadSettingsPage()'), settingsSrc.indexOf('private openDetail('));
  assert.doesNotMatch(loadSlice, /inspectPushKit/);

  // PushKit UI block never renders raw token in Text()
  const pushUiStart = settingsSrc.indexOf("tr('pushkit_diag_title')");
  const pushUiEnd = settingsSrc.indexOf(".id('settings.diagnostics.pushkit')", pushUiStart);
  assert.ok(pushUiStart > 0 && pushUiEnd > pushUiStart);
  const pushUiBlock = settingsSrc.slice(pushUiStart, pushUiEnd);
  assert.match(pushUiBlock, /maskedToken/);
  assert.doesNotMatch(pushUiBlock, /fingerprint/i);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const path = resolve(mainRoot, 'resources', locale, 'element/pushkit_diagnostics.json');
    const preview = JSON.parse(readFileSync(path, 'utf8')).string.find(s => s.name === 'pushkit_diag_token_preview');
    assert.deepEqual(preview.value.match(/\{\w+\}/g), ['{masked}', '{length}', '{messages}']);
  }
  assert.doesNotMatch(pushUiBlock, /getPushKitTokenForCopy/);

  // Zero hilog calls in NativePushKit.ets or PushKitDiagnostics.ts
  const nativePushSrc = readFileSync(resolve(etsRoot, 'platform/NativePushKit.ets'), 'utf8');
  const diagCoreSrc = readFileSync(resolve(etsRoot, 'core/PushKitDiagnostics.ts'), 'utf8');
  assert.doesNotMatch(nativePushSrc, /hilog|console\.log/);
  assert.doesNotMatch(diagCoreSrc, /hilog|console\.log|http/);
});

test('4. harmony/scripts/sign-release-hap.sh passes bash -n, fails closed on missing inputs, and masks passwords in --dry-run', () => {
  const scriptPath = resolve(repoRoot, 'harmony/scripts/sign-release-hap.sh');
  execFileSync('bash', ['-n', scriptPath], { stdio: 'pipe' });

  const cleanEnv = { ...process.env };
  for (const k of [
    'HARMONY_KEYSTORE_PATH',
    'HARMONY_KEYSTORE_PASS',
    'HARMONY_KEY_ALIAS',
    'HARMONY_KEY_PASS',
    'HARMONY_CERT_PATH',
    'HARMONY_PROFILE_PATH',
    'HARMONY_HAP_SIGN_TOOL',
    'DEVECO_SDK_HOME'
  ]) {
    delete cleanEnv[k];
  }

  // Missing env fails closed
  const missingRes = spawnSync('bash', [scriptPath, '--dry-run', '--input', 'in.hap', '--output', 'out.hap'], {
    env: cleanEnv,
    encoding: 'utf8'
  });
  assert.notEqual(missingRes.status, 0);
  assert.match(missingRes.stderr, /HARMONY_KEYSTORE_PATH/);

  // Missing file fails closed without leaking password
  const tmp = mkdtempSync(join(tmpdir(), 'w35a-signer-'));
  try {
    const keystore = join(tmp, 'release.p12');
    const cert = join(tmp, 'release.cer');
    const profile = join(tmp, 'release.p7b');
    const tool = join(tmp, 'hap-sign-tool.jar');
    const inputHap = join(tmp, 'entry-unsigned.hap');
    const outputHap = join(tmp, 'entry-signed.hap');
    for (const f of [keystore, cert, profile, tool, inputHap]) {
      writeFileSync(f, 'placeholder');
    }

    const secretKsPass = 'SuperSecretStorePass!99';
    const secretKeyPass = 'SuperSecretKeyPass!88';

    const missingFileRes = spawnSync(
      'bash',
      [scriptPath, '--dry-run', '--input', join(tmp, 'nonexistent.hap'), '--output', outputHap],
      {
        env: {
          ...cleanEnv,
          HARMONY_KEYSTORE_PATH: keystore,
          HARMONY_KEYSTORE_PASS: secretKsPass,
          HARMONY_KEY_ALIAS: 'persona_release',
          HARMONY_KEY_PASS: secretKeyPass,
          HARMONY_CERT_PATH: cert,
          HARMONY_PROFILE_PATH: profile,
          HARMONY_HAP_SIGN_TOOL: tool
        },
        encoding: 'utf8'
      }
    );
    assert.notEqual(missingFileRes.status, 0);
    assert.ok(!missingFileRes.stderr.includes(secretKsPass));
    assert.ok(!missingFileRes.stderr.includes(secretKeyPass));

    const dryRunRes = spawnSync(
      'bash',
      [scriptPath, '--dry-run', '--input', inputHap, '--output', outputHap],
      {
        env: {
          ...cleanEnv,
          HARMONY_KEYSTORE_PATH: keystore,
          HARMONY_KEYSTORE_PASS: secretKsPass,
          HARMONY_KEY_ALIAS: 'persona_release',
          HARMONY_KEY_PASS: secretKeyPass,
          HARMONY_CERT_PATH: cert,
          HARMONY_PROFILE_PATH: profile,
          HARMONY_HAP_SIGN_TOOL: tool
        },
        encoding: 'utf8'
      }
    );
    assert.equal(dryRunRes.status, 0, dryRunRes.stderr);
    assert.match(dryRunRes.stdout, /DRY_RUN:/);
    assert.match(dryRunRes.stdout, /sign-app/);
    assert.match(dryRunRes.stdout, /-keyPwd \*\*\*/);
    assert.match(dryRunRes.stdout, /-keystorePwd \*\*\*/);
    assert.ok(!dryRunRes.stdout.includes(secretKsPass), 'keystore password must be masked in --dry-run');
    assert.ok(!dryRunRes.stdout.includes(secretKeyPass), 'key password must be masked in --dry-run');
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

test('5. 4-locale pushkit_diagnostics.json parity and zero key collisions', () => {
  const placeholders = (s) => [...s.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort();
  const baseCatalog = JSON.parse(readFileSync(resolve(resRoot, 'base/element/pushkit_diagnostics.json'), 'utf8'));
  assert.ok(Array.isArray(baseCatalog.string) && baseCatalog.string.length >= 10);
  const baseMap = new Map(baseCatalog.string.map((e) => [e.name, e.value]));

  for (const loc of LOCALES) {
    const dir = resolve(resRoot, loc, 'element');
    const seen = new Set();
    for (const file of readdirSync(dir).filter((f) => f.endsWith('.json'))) {
      const j = JSON.parse(readFileSync(resolve(dir, file), 'utf8'));
      if (!Array.isArray(j.string)) continue;
      for (const entry of j.string) {
        assert.equal(seen.has(entry.name), false, `${loc}/${file} duplicate key ${entry.name}`);
        seen.add(entry.name);
      }
    }
    const cat = JSON.parse(readFileSync(resolve(dir, 'pushkit_diagnostics.json'), 'utf8'));
    const locMap = new Map(cat.string.map((e) => [e.name, e.value]));
    assert.deepEqual([...locMap.keys()].sort(), [...baseMap.keys()].sort(), `${loc} keys differ from base`);
    for (const [k, v] of locMap.entries()) {
      assert.ok(v.trim().length > 0, `${loc}:${k} empty`);
      assert.deepEqual(placeholders(v), placeholders(baseMap.get(k)), `${loc}:${k} placeholders differ`);
      if (loc === 'zh_CN') {
        assert.doesNotMatch(v, /[\u3040-\u30ff]/, `zh_CN:${k} contains Japanese kana`);
      }
    }
  }
});
