import { Component, Driver, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { Wire } from '../../../main/ets/models/Wire';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubPostJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const PROBE = '/mock/sharing';
const LINKS = '/api/v1/assistant-shares';
const ASSISTANT = '/api/v1/assistant';
const SHEET = 'agent_share.sheet';
const COMPOSER = 'chat.composer';
const HUB = 'https://hub.example.test';

async function requireComponent(driver: Driver, target: On, label: string): Promise<Component> {
  try {
    const component = await driver.waitForComponent(target, 12000);
    if (!component) throw new Error('Missing component');
    return component;
  } catch (error) {
    throw new Error('Could not find ' + label + ': ' + (error as Error).message);
  }
}

async function inContainer(driver: Driver, container: string, id: string): Promise<Component> {
  try {
    return await requireComponent(driver, ON.id(id).within(ON.id(container)), id);
  } catch (error) { throw error as Error; }
}

async function tapShareOption(driver: Driver, id: string): Promise<void> {
  try {
    const target = ON.id(id).within(ON.id(SHEET));
    let button = await driver.findComponent(target);
    if (!button) {
      const scroll = await requireComponent(driver, ON.type('Scroll').within(ON.id(SHEET)), 'share options');
      button = await scroll.scrollSearch(target, true, 200);
    }
    if (!button) throw new Error('Missing share option: ' + id);
    await button.click();
  } catch (error) { throw error as Error; }
}

// On the main conversation More is the composer's long-press menu, not the session title menu.
async function openShare(driver: Driver): Promise<void> {
  try {
    await requireComponent(driver, ON.id('chat.transcript'), 'main conversation');
    const launcher = await requireComponent(driver, ON.id('chat.attach').enabled(true).within(ON.id(COMPOSER)), 'More');
    await launcher.longClick();
    await (await requireComponent(driver, ON.text('Share'), 'Share')).click();
  } catch (error) {
    throw new Error('Open Share: ' + (error as Error).message);
  }
}

function checkOpening(log: Record<string, Object>, machine: string, session: string, round: number): void {
  const paths = Wire.strings(log, 'reads');
  const expected: string[] = [LINKS + '?machine=' + machine + '&session_id=' + session,
    LINKS + '/conversations/' + machine + '/' + session + '/share-catalog?limit=100', '/api/v1/sharing/site'];
  expect(paths.length).assertEqual(round * 3);
  expect(paths.slice(-3).sort().join('\n')).assertEqual(expected.sort().join('\n'));
}

function checkCreate(row: Record<string, Object>, machine: string, session: string): void {
  expect(Wire.text(row, 'method')).assertEqual('POST');
  expect(Wire.text(row, 'path')).assertEqual(LINKS);
  const body = Wire.object(row, 'body');
  expect(Object.keys(body).length).assertEqual(10);
  expect(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(
    Wire.text(body, 'client_request_id'))).assertTrue();
  expect(Wire.text(body, 'machine')).assertEqual(machine);
  expect(Wire.text(body, 'session_id')).assertEqual(session);
  expect(Wire.text(body, 'snapshot_id')).assertEqual('snapshot-1');
  expect(Wire.text(body, 'snapshot_version')).assertEqual('v1');
  expect(JSON.stringify(Wire.object(body, 'selection'))).assertEqual('{"mode":"all"}');
  expect(Wire.bool(body, 'include_future', true)).assertFalse();
  expect(Wire.bool(body, 'show_tools', true)).assertFalse();
  expect(Wire.text(body, 'open_at')).assertEqual('start');
  expect(Wire.number(body, 'expires_in_days')).assertEqual(3);
}

async function shareDialog(driver: Driver): Promise<void> {
  try {
    const assistant = await mockHubGetJson(ASSISTANT);
    const machine = Wire.text(assistant, 'main_machine_id') || Wire.text(assistant, 'machine_id');
    const session = Wire.text(assistant, 'main');
    const initial = await mockHubPostJson(PROBE, { 'site': 'private' });
    expect(Wire.strings(initial, 'reads').length).assertEqual(0);
    await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
    await openShare(driver);
    const need = await inContainer(driver, SHEET, 'agent_share.need.site');
    expect((await need.getText()).includes('only works on a private network')).assertTrue();
    expect((await driver.findComponents(ON.id(SHEET))).length).assertEqual(1);
    expect((await driver.findComponent(ON.id('agent_share.create').within(ON.id(SHEET)))) == null).assertTrue();
    checkOpening(await mockHubGetJson(PROBE), machine, session, 1);

    // The Hub becomes publicly reachable. Recheck in the same sheet without saving an override.
    await mockHubPostJson(PROBE, { 'site': 'default' });
    await (await inContainer(driver, SHEET, 'agent_share.check')).click();
    const create = await inContainer(driver, SHEET, 'agent_share.create');
    expect(await create.isEnabled()).assertTrue();
    await inContainer(driver, SHEET, 'agent_share.summary');
    expect((await driver.findComponents(ON.id(SHEET))).length).assertEqual(1);
    const ready = await mockHubGetJson(PROBE);
    checkOpening(ready, machine, session, 2);
    const site = Wire.object(ready, 'site');
    expect(Wire.text(site, 'source')).assertEqual('default');
    expect(Wire.text(site, 'default_origin')).assertEqual(HUB);
    expect(Wire.text(site, 'origin')).assertEqual(HUB);
    expect(Wire.rows(ready, 'writes').length).assertEqual(0);
    // With no links yet, a fresh Share action must open the create form directly.
    await (await inContainer(driver, SHEET, 'agent_share.close')).click();
    await waitForMockHubCondition(driver, 'Share dismissed', async (): Promise<boolean> => {
      try { return (await driver.findComponent(ON.id(SHEET))) == null; } catch (_) { return false; }
    });
    await openShare(driver);
    await inContainer(driver, SHEET, 'agent_share.summary');
    expect((await driver.findComponents(ON.id(SHEET))).length).assertEqual(1);
    checkOpening(await mockHubGetJson(PROBE), machine, session, 3);
    await captureMockHubShot(driver, 'w88_share_dialog_light');
    // Reinstalling the HAP preserves the last opening position.
    await tapShareOption(driver, 'agent_share.options');
    await tapShareOption(driver, 'agent_share.open_at.start');
    await (await inContainer(driver, SHEET, 'agent_share.create')).click();
    const link = await inContainer(driver, SHEET, 'agent_share.url.link-1');
    expect(await link.getText()).assertEqual(HUB + '/share/' + 's'.repeat(64));
    const created = Wire.rows(await mockHubGetJson(PROBE), 'writes');
    expect(created.length).assertEqual(1);
    checkCreate(created[0], machine, session);
    await (await inContainer(driver, 'agent_share.link.link-1', 'agent_share.revoke.link-1')).click();
    const title = ON.text('Stop sharing this link?');
    await requireComponent(driver, title, 'stop confirmation');
    expect(Wire.rows(await mockHubGetJson(PROBE), 'writes').length).assertEqual(1);
    await (await requireComponent(driver, ON.text('Stop sharing').isAfter(title), 'confirm stop')).click();
    await inContainer(driver, SHEET, 'agent_share.create');
    const stopped = await mockHubGetJson(PROBE);
    checkOpening(stopped, machine, session, 4);
    const writes = Wire.rows(stopped, 'writes');
    expect(writes.length).assertEqual(2);
    expect(Wire.text(writes[1], 'method')).assertEqual('DELETE');
    expect(Wire.text(writes[1], 'path')).assertEqual(LINKS + '/link-1');
    expect(JSON.stringify(Wire.object(writes[1], 'body'))).assertEqual('{"expected_revision":3}');
    // Leave the sheet visible as a marker until the dark launch replaces the whole navigation stack.
  } catch (error) {
    throw new Error('First-time sharing failed: ' + (error as Error).message);
  }
}

async function conversations(): Promise<Record<string, Object>[]> {
  try { return Wire.rows(await mockHubGetJson(ASSISTANT), 'conversations'); } catch (error) { throw error as Error; }
}

async function voiceStarts(): Promise<Record<string, Object>[]> {
  return Wire.rows(await mockHubGetJson('/mock/voice2'), 'starts');
}

async function allowMicrophone(driver: Driver): Promise<void> {
  for (const id of ['permission_dialog_allow_button', 'Paf.Permission.button_confirm']) {
    try {
      const allow = await driver.findComponent(ON.id(id));
      if (allow) { await allow.click(); return; }
    } catch (_) {}
  }
  for (const bundle of ['com.ohos.permissionmanager', 'com.huawei.hmos.permissioncontroller']) {
    for (const label of ['仅使用期间允许', '允许', 'While using the app', 'Allow']) { // i18n-ignore: system buttons
      try {
        const allow = await driver.findComponent(ON.inWindow(bundle).text(label));
        if (allow) { await allow.click(); return; }
      } catch (_) {}
    }
  }
}

async function checkVoiceHandoff(driver: Driver, machine: string, session: string): Promise<void> {
  try {
    expect(machine.length > 0 && session.length > 0).assertTrue();
    // Main conversation stays mounted behind the pushed side conversation with controlsActive=false;
    // match the foreground enabled Call button directly rather than scoping to the first chat.composer node.
    const phone = ON.id('chat.voice.start').enabled(true);
    const button = await requireComponent(driver, phone, 'Call');
    await captureMockHubShot(driver, 'w88_starter_call_dark');
    // The voice fixture retains starts across /mock/reset, including earlier aa test runs.
    const voiceBaseline = (await voiceStarts()).length;
    await button.click();
    await waitForMockHubCondition(driver, 'new protocol-2 start', async (): Promise<boolean> => {
      if ((await voiceStarts()).length > voiceBaseline) return true;
      await allowMicrophone(driver);
      return false;
    }, 15000);
    const starts = await voiceStarts();
    expect(starts.length).assertEqual(voiceBaseline + 1);
    expect(Wire.number(starts[voiceBaseline], 'protocol')).assertEqual(2);
    const target = Wire.object(starts[voiceBaseline], 'target');
    expect(Wire.text(target, 'machine_id')).assertEqual(machine);
    expect(Wire.text(target, 'session_id')).assertEqual(session);
    // An emulator without an audio device may exit right after protocol-2 ready and restore the composer button.
    let endButton: Component | undefined = undefined;
    await waitForMockHubCondition(driver, 'voice bar or restored phone button', async (): Promise<boolean> => {
      try {
        const end = await driver.findComponent(ON.id('voicebar.end').within(ON.id('voicebar.root')));
        if (end) {
          endButton = end;
          return true;
        }
        return (await driver.findComponent(phone)) != null;
      } catch (_) {
        return false;
      }
    }, 10000);
    if (endButton) {
      await (endButton as Component).click();
      await waitForMockHubCondition(driver, 'call ended', async (): Promise<boolean> => {
        try { return (await driver.findComponent(ON.id('voicebar.root'))) == null; } catch (_) { return false; }
      });
    }
    await requireComponent(driver, phone, 'usable phone after call');
    expect((await voiceStarts()).length).assertEqual(starts.length);
  } catch (error) {
    throw new Error('Voice handoff failed: ' + (error as Error).message);
  } finally {
    // Resetting the HTTP fixture cannot hang up a live call after a failed assertion.
    try {
      const end = await driver.findComponent(ON.id('voicebar.end').within(ON.id('voicebar.root')));
      if (end) await end.click();
    } catch (_) {}
  }
}

async function openIdleConversation(driver: Driver, baseline: number,
  fresh: (row: Record<string, Object>) => boolean): Promise<void> {
  const button = await requireComponent(driver, ON.id('shell.new').enabled(true), 'New conversation');
  try {
    await mockHubPostJson(PROBE, { 'hold_start': true });
    await button.click();
    await waitForMockHubCondition(driver, 'idle conversation request', async (): Promise<boolean> => {
      try { return Wire.rows(await mockHubGetJson(PROBE), 'writes').length > baseline; } catch (error) { throw error as Error; }
    });
    const writes = Wire.rows(await mockHubGetJson(PROBE), 'writes');
    expect(writes.length).assertEqual(baseline + 1);
    expect(Wire.text(writes[baseline], 'method')).assertEqual('POST');
    expect(Wire.text(writes[baseline], 'path')).assertEqual(ASSISTANT + '/conversations');
    const body = Wire.object(writes[baseline], 'body');
    expect(Object.keys(body).length).assertEqual(2);
    expect(Wire.bool(body, 'main', true)).assertFalse();
    expect(Wire.text(body, 'prompt', 'missing')).assertEqual('');
    expect((await conversations()).some(fresh)).assertFalse();
  } catch (error) {
    throw error as Error;
  } finally {
    await mockHubPostJson(PROBE, { 'release_start': true });
  }
}

async function starterCall(driver: Driver): Promise<void> {
  try {
    await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
    await waitForMockHubCondition(driver, 'dark launch replaced Share', async (): Promise<boolean> => {
      try { return (await driver.findComponent(ON.id(SHEET))) == null; } catch (_) { return false; }
    });
    await requireComponent(driver, ON.id('chat.transcript'), 'main conversation');
    const before = (await conversations()).map((row: Record<string, Object>) => Wire.text(row, 'session_id'));
    const fresh = (row: Record<string, Object>): boolean => !before.includes(Wire.text(row, 'session_id'));
    const baseline = Wire.rows(await mockHubGetJson(PROBE), 'writes').length;
    // Harmony opens the idle side conversation before mounting its phone button.
    await openIdleConversation(driver, baseline, fresh);
    await waitForMockHubCondition(driver, 'new side conversation', async (): Promise<boolean> => {
      return (await conversations()).some(fresh);
    }, 45000);
    const added = (await conversations()).filter(fresh);
    expect(added.length).assertEqual(1);
    expect(Wire.text(added[0], 'status')).assertEqual('idle');
    expect(Wire.bool(added[0], 'main', true)).assertFalse();
    await requireComponent(driver, ON.id('shell.back'), 'side conversation header');
    await checkVoiceHandoff(driver, Wire.text(added[0], 'machine_id'), Wire.text(added[0], 'session_id'));
    expect(Wire.rows(await mockHubGetJson(PROBE), 'writes').length).assertEqual(baseline + 1);
  } catch (error) {
    throw new Error('New-conversation call failed: ' + (error as Error).message);
  }
}

export default function shareHubAddressStarterCallE2ETests(): void {
  describe('ShareHubAddressStarterCallE2E', (): void => {
    it('shares_from_one_dialog_and_calls_from_an_empty_new_conversation', 0, async (): Promise<void> => {
      try {
        await mockHubReset();
        const driver = Driver.create();
        await shareDialog(driver);
        await starterCall(driver);
      } finally {
        await mockHubReset();
      }
    });
  });
}
