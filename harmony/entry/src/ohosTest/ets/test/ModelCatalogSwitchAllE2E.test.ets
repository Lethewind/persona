import { Component, Driver, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const HOME = 'settings_v2.home';
const CATALOG = 'settings.model.catalog';
const EDITOR = 'settings.model.editor';
const PROVIDER = 'model-purpose-provider';
const SAVE = 'settings.model.save';
const PICKER = 'assistant.model.list';
const FOLLOWUP = 'settings.agent.configuration';
const SWITCH = 'settings.model_switch_all.';
const CONTROL = '/mock/switch_all';
const PURPOSE = '/api/v1/model-config/purposes/assistant';

// Scope searches to the foreground list/scroll: the transcript stays mounted behind Settings.
async function find(driver: Driver, key: string, container: string = '', text: boolean = false): Promise<Component> {
  try {
    const selector: On = text ? ON.text(key) : ON.id(key);
    const target: On = container ? selector.within(ON.id(container)) : selector;
    if (!container) {
      const visible = await driver.waitForComponent(target, 10000);
      if (visible) return visible;
      throw new Error('Not visible');
    }
    let found: Component | undefined = undefined;
    let swipes = 0;
    let misses = 0;
    await waitForMockHubCondition(driver, key + ' in ' + container, async (): Promise<boolean> => {
      try {
        const scroller = await driver.findComponent(ON.id(container));
        if (!scroller) return false;
        const view = await scroller.getBounds();
        const midX = Math.floor((view.left + view.right) / 2);
        const margin = Math.min(140, Math.floor((view.bottom - view.top) / 5));
        const hit = await driver.findComponent(target);
        if (!hit) {
          // Give async-loaded rows (e.g. provider models) a retry poll before swiping past the top.
          misses += 1;
          if (misses < 2) return false;
          if (swipes > 0 && swipes % 6 === 0) {
            try { await scroller.scrollToTop(4000); } catch (_) {}
          } else {
            await driver.swipe(midX, view.bottom - margin, midX, view.top + margin, 3600);
          }
          swipes += 1;
          return false;
        }
        misses = 0;
        const rect = await hit.getBounds();
        if (rect.right <= rect.left || rect.bottom <= rect.top) {
          await driver.swipe(midX, view.bottom - margin, midX, view.top + margin, 3600);
          swipes += 1;
          return false;
        }
        const y = (rect.top + rect.bottom) / 2;
        if (y >= view.bottom - 16) {
          await driver.swipe(midX, view.bottom - margin, midX, view.top + margin, 3200);
          return false;
        }
        if (y <= view.top + 16) {
          await driver.swipe(midX, view.top + margin, midX, view.bottom - margin, 3200);
          return false;
        }
        found = hit;
        return true;
      } catch (_) {
        return false;
      }
    }, 15000);
    if (found) return found;
    throw new Error('Not visible');
  } catch (error) {
    throw new Error('Missing ' + key + ' in ' + container + ': ' + (error as Error).message);
  }
}

async function tap(driver: Driver, key: string, container: string = '', text: boolean = false): Promise<void> {
  let lastError: Error | undefined = undefined;
  for (let attempt = 0; attempt < 3; attempt++) {
    try {
      const control = await find(driver, key, container, text);
      expect(await control.isEnabled()).assertTrue();
      await control.click();
      return;
    } catch (error) {
      lastError = error as Error;
      if (attempt < 2 && lastError.message.indexOf('NoCandidates') >= 0) {
        await waitForMockHubCondition(driver, 'reacquire ' + key, async (): Promise<boolean> => {
          try {
            const selector: On = text ? ON.text(key) : ON.id(key);
            const target: On = container ? selector.within(ON.id(container)) : selector;
            const item = await driver.findComponent(target);
            return !!item && await item.isEnabled();
          } catch (_) { return false; }
        }, 4000);
        continue;
      }
      break;
    }
  }
  throw new Error('Cannot tap ' + key + ': ' + (lastError ? lastError.message : 'Unknown error'));
}

async function waitEnabled(driver: Driver, id: string, enabled: boolean, container: string): Promise<void> {
  await waitForMockHubCondition(driver, id + ' enabled=' + String(enabled), async (): Promise<boolean> => {
    try {
      const item = await driver.findComponent(ON.id(id).within(ON.id(container)));
      return !!item && await item.isEnabled() === enabled;
    } catch (_) { return false; } // A reload can replace the list item.
  });
}

async function selectMenuOption(driver: Driver, triggerId: string, label: string, container: string): Promise<void> {
  try {
    let baseline = 0;
    try {
      const existing = await driver.findComponents(ON.text(label));
      baseline = existing ? existing.length : 0;
    } catch (_) { baseline = 0; }
    await tap(driver, triggerId, container);
    let choice: Component | undefined = undefined;
    await waitForMockHubCondition(driver, 'Select option ' + label, async (): Promise<boolean> => {
      try {
        const matches = await driver.findComponents(ON.text(label));
        if (!matches || matches.length === 0) return false;
        // Native Select popups append menu items after underlying page labels (e.g. "Automatic").
        if (baseline > 0 && matches.length <= baseline) return false;
        choice = matches[matches.length - 1];
        return true;
      } catch (_) { return false; }
    }, 8000);
    if (!choice) throw new Error('Menu option not found');
    await (choice as Component).click();
  } catch (error) {
    throw new Error('Cannot select ' + label + ' from ' + triggerId + ': ' + (error as Error).message);
  }
}

async function openSettingsHome(driver: Driver): Promise<void> {
  await find(driver, 'chat.transcript');
  await tap(driver, 'shell.spaces');
  // The phone drawer ignores taps during its slide-in animation (drawerAcceptsTap()).
  await waitForMockHubCondition(driver, 'open settings home', async (): Promise<boolean> => {
    try {
      if ((await driver.findComponent(ON.id(HOME))) != null) return true;
      const gear = await driver.findComponent(ON.id('spaces.settings'));
      if (gear && await gear.isEnabled()) await gear.click();
      return (await driver.findComponent(ON.id(HOME))) != null;
    } catch (_) { return false; }
  }, 15000);
}

async function openModels(driver: Driver): Promise<void> {
  await openSettingsHome(driver);
  await tap(driver, 'settings_v2.cat.models', HOME);
  await tap(driver, 'settings_v2.entry.models');
  await find(driver, 'model-purpose-assistant');
}

async function requests(): Promise<Record<string, Object>[]> {
  const log = await mockHubGetJson(CONTROL);
  if (!Array.isArray(log['requests'])) throw new Error('Missing Switch-All request log');
  return log['requests'] as Record<string, Object>[];
}

async function checkWrite(driver: Driver, count: number, route: string, body: Record<string, Object>):
  Promise<Record<string, Object>> {
  await waitForMockHubCondition(driver, route + ' #' + String(count), async (): Promise<boolean> => (await requests()).length >= count);
  const log = await requests();
  expect(log.length).assertEqual(count);
  const entry = log[count - 1];
  expect(entry['route']).assertEqual(route);
  expect(entry['body']).assertDeepEquals(body);
  return entry;
}

async function checkPurpose(driver: Driver, revision: number, expected: string, effective: string,
  providerLabel: string): Promise<void> {
  await checkWrite(driver, revision, 'PATCH purposes/assistant', JSON.parse(expected) as Record<string, Object>);
  await waitForMockHubCondition(driver, 'saved purpose', async (): Promise<boolean> => {
    const detail = await mockHubGetJson(PURPOSE);
    const purpose = detail['purpose'] as Record<string, Object>;
    if (purpose['revision'] !== revision) return false;
    expect((purpose['effective'] as Record<string, Object>)['model']).assertEqual(effective);
    if (revision === 2) expect(Object.keys(purpose['override'] as Record<string, Object>).length).assertEqual(0);
    return true;
  });
  // Save is disabled during the PATCH too. Wait for the editor to accept input again first.
  await find(driver, PROVIDER, EDITOR);
  await waitForMockHubCondition(driver, 'ready provider: ' + providerLabel, async (): Promise<boolean> => {
    try {
      const provider = await driver.findComponent(ON.id(PROVIDER).within(ON.id(EDITOR)));
      if (!provider || !(await provider.isEnabled())) return false;
      const label = await provider.getText();
      if (label === providerLabel || label === 'Provider · ' + providerLabel) return true;
      // Native Select can expose its visible value on the inner Text node.
      return !!(await driver.findComponent(ON.text(providerLabel).withinComponent(provider)));
    } catch (_) { return false; }
  });
  await find(driver, SAVE, EDITOR);
  await waitEnabled(driver, SAVE, false, EDITOR);
}

async function tapSaveInEditor(driver: Driver): Promise<void> {
  try {
    const list = await driver.waitForComponent(ON.id(EDITOR), 4000);
    if (list) {
      try { await list.scrollToBottom(4000); } catch (_) {}
    }
  } catch (_) {}
  await waitEnabled(driver, SAVE, true, EDITOR);
  await tap(driver, SAVE, EDITOR);
}

async function editPurpose(driver: Driver): Promise<void> {
  await tap(driver, 'model-purpose-assistant', CATALOG);
  await find(driver, 'model-purpose-model', EDITOR);
  await selectMenuOption(driver, PROVIDER, 'cc_main', EDITOR);
  await waitEnabled(driver, 'model-purpose-model', true, EDITOR);
  await selectMenuOption(driver, 'model-purpose-model', 'Haiku 5.5', EDITOR);
  await tapSaveInEditor(driver);
  await checkPurpose(driver, 1,
    '{"revision":0,"provider":"launcher.cc_main","model":"haiku","effort":null,"permission_mode":null}', 'haiku', 'cc_main');

  // Verify the reloaded persisted draft holds Haiku 5.5, then clear back to Automatic.
  await find(driver, 'Haiku 5.5', EDITOR, true);
  // Returning the provider to Automatic clears its model too. A literal "default" is a different override.
  await selectMenuOption(driver, PROVIDER, 'Automatic', EDITOR);
  await tapSaveInEditor(driver);
  await checkPurpose(driver, 2,
    '{"revision":1,"provider":null,"model":null,"effort":null,"permission_mode":null}', 'model-chat', 'Automatic');
}

async function waitPickerClosed(driver: Driver): Promise<void> {
  await waitForMockHubCondition(driver, 'model picker dismissed', async (): Promise<boolean> => {
    try { return (await driver.findComponent(ON.id(PICKER))) == null; }
    catch (_) { return false; }
  });
}

async function verifyHandoff(driver: Driver): Promise<void> {
  await find(driver, 'chat.transcript');
  // The composer model chip renders once the composer expands on input focus.
  await tap(driver, 'chat.input');
  await tap(driver, 'chat.composer.mode');
  await find(driver, PICKER);
  const pick: Record<string, Object> = { 'machine_id': 'server', 'launcher': 'claude', 'model': 'haiku' };
  // A same-launcher pick must reach PUT /model rather than pre-staging a cross-engine switch.
  await mockHubGetJson(CONTROL + '?next_pick=404');
  await tap(driver, 'assistant.model.item.haiku', PICKER);
  await find(driver, 'assistant.model.error');
  expect((await checkWrite(driver, 1, 'PUT model', pick))['status']).assertEqual(404);
  try {
    expect((await driver.findComponent(ON.id('assistant.switch.confirm'))) == null).assertTrue();
  } catch (error) { throw error as Error; }

  await mockHubGetJson(CONTROL + '?next_pick=409');
  await tap(driver, 'assistant.model.item.haiku', PICKER);
  await find(driver, 'assistant.switch.confirm');
  expect((await checkWrite(driver, 2, 'PUT model', pick))['status']).assertEqual(409);
  // Refuse the confirmed operation definitively rather than entering the fixture's lost-response retry loop.
  const before = await mockHubGetJson('/mock/model_pick?refuse_next_switch=1');
  expect((before['switch_requests'] as Object[]).length).assertEqual(0);
  await tap(driver, 'assistant.switch.confirm');
  await find(driver, 'assistant.model.error');
  const after = await mockHubGetJson('/mock/model_pick');
  const switches = after['switch_requests'] as Record<string, Object>[];
  expect(switches.length).assertEqual(1);
  const operation = switches[0]['operation_id'] as string;
  expect(operation.length > 0).assertTrue();
  const expected: Record<string, Object> = {
    'operation_id': operation, 'expected_epoch': 1, 'source_machine_id': 'server',
    'machine_id': 'server', 'launcher': 'claude', 'model': 'haiku'
  };
  expect(switches[0]).assertDeepEquals(expected);

  // Both one-shot refusals are consumed. A normal pick should save and dismiss the sheet.
  await tap(driver, 'assistant.model.item.haiku', PICKER);
  await waitPickerClosed(driver);
  const saved = await mockHubGetJson('/mock/model_pick');
  const picks = saved['requests'] as Record<string, Object>[];
  expect(picks.length).assertEqual(1);
  expect(picks[0]['method']).assertEqual('PUT');
  expect(picks[0]['launcher']).assertEqual('claude');
  expect(picks[0]['model']).assertEqual('haiku');
  expect((saved['switch_requests'] as Object[]).length).assertEqual(1);
}

async function openSwitchAll(driver: Driver): Promise<void> {
  await openSettingsHome(driver);
  await tap(driver, 'settings_v2.cat.automation', HOME);
  await tap(driver, 'settings_v2.entry.phone_agent_followup', 'settings_v2.category.automation');
  await find(driver, FOLLOWUP);
  await tap(driver, SWITCH + 'toggle', FOLLOWUP);
  await tap(driver, SWITCH + 'source.launcher.codex', FOLLOWUP);
  await tap(driver, 'GPT-5.5 Codex', FOLLOWUP, true);
  const pin = SWITCH + 'pin.dir-lead-beta';
  await tap(driver, pin, FOLLOWUP);
  const write = await checkWrite(driver, 3, 'PUT direction-pin', {
    'provider': 'launcher.codex', 'model': 'gpt-5.5-codex'
  });
  expect(write['direction']).assertEqual('dir-lead-beta');
  await find(driver, 'launcher.codex · gpt-5.5-codex', FOLLOWUP, true);
  await waitForMockHubCondition(driver, 'pin toggled to unpin', async (): Promise<boolean> => {
    try {
      const btn = await driver.findComponent(ON.id(pin).within(ON.id(FOLLOWUP)));
      return !!btn && await btn.isEnabled() && (await btn.getText()) === '取消固定'; // i18n-ignore: zh-CN unpin
    } catch (_) { return false; }
  });
}

async function verifySwitchAll(driver: Driver): Promise<void> {
  const preview = SWITCH + 'preview', apply = SWITCH + 'apply';
  await waitEnabled(driver, apply, false, FOLLOWUP);
  await tap(driver, preview, FOLLOWUP);
  await waitEnabled(driver, apply, true, FOLLOWUP);
  const body: Record<string, Object> = {
    'provider': 'launcher.codex', 'model': 'gpt-5.5-codex', 'expected_revision': 'rev-1', 'dry_run': true
  };
  await checkWrite(driver, 4, 'POST switch-all', body);
  await tap(driver, SWITCH + 'include_background', FOLLOWUP);
  await waitEnabled(driver, apply, false, FOLLOWUP);
  await tap(driver, preview, FOLLOWUP);
  await waitEnabled(driver, apply, true, FOLLOWUP);
  body['include_background'] = true;
  await checkWrite(driver, 5, 'POST switch-all', body);
  await find(driver, '2 项变更 · 0 个对话', FOLLOWUP, true); // i18n-ignore: zh-CN preview
  await find(driver, '已跳过固定目标（2）', FOLLOWUP, true); // i18n-ignore: both pinned directions
  await captureMockHubShot(driver, 'w85_model_switch_all_dark');

  // Simulate a second editor between Preview and Apply. Only a fresh review can unlock Apply again.
  const external = await mockHubGetJson(CONTROL + '?advance_revision=1');
  await tap(driver, apply, FOLLOWUP);
  body['dry_run'] = false;
  await checkWrite(driver, 6, 'POST switch-all', body);
  await find(driver, '模型设置已发生变化，请重新预览。', FOLLOWUP, true); // i18n-ignore: zh-CN conflict
  await waitEnabled(driver, apply, false, FOLLOWUP);
  await tap(driver, preview, FOLLOWUP);
  await waitEnabled(driver, apply, true, FOLLOWUP);
  body['expected_revision'] = external['revision'];
  body['dry_run'] = true;
  await checkWrite(driver, 7, 'POST switch-all', body);
  await tap(driver, apply, FOLLOWUP);
  body['dry_run'] = false;
  await checkWrite(driver, 8, 'POST switch-all', body);
  await tap(driver, SWITCH + 'undo', FOLLOWUP);
  await checkWrite(driver, 9, 'POST overrides/restore', { 'undo_receipt': 'mock-undo-receipt-1' });
  await find(driver, '已恢复之前的模型设置', FOLLOWUP, true); // i18n-ignore: zh-CN restore
  expect((await mockHubGetJson(CONTROL))['revision']).assertEqual('rev-restored-1');
}

export default function modelCatalogSwitchAllE2ETests(): void {
  describe('ModelCatalogSwitchAllE2E', (): void => {
    it('discloses_catalog_scope_and_saves_then_clears_a_purpose_override', 0, async (): Promise<void> => {
      try {
        const driver = Driver.create();
        await mockHubReset();
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await openModels(driver);
        const scope = await find(driver, 'model-config-scope', CATALOG);
        expect(await scope.getText()).assertEqual('Applies To');
        const uses = '与当前 persona 的直接对话、定时任务'; // i18n-ignore: live mock purpose uses
        expect((await driver.findComponent(ON.text(uses).within(ON.id(CATALOG)))) == null).assertTrue();
        await scope.click();
        await find(driver, uses, CATALOG, true);
        await captureMockHubShot(driver, 'w85_model_catalog_light');
        await tap(driver, 'model-config-scope', CATALOG);
        await editPurpose(driver);
        await tap(driver, 'shell.back');
        await find(driver, CATALOG);
        await find(driver, 'model-purpose-agent.new', CATALOG);
        await find(driver, 'model-purpose-kb', CATALOG);
        await find(driver, 'model-purpose-inbox.triage', CATALOG);
        await find(driver, SWITCH + 'status_card', CATALOG);
        await tap(driver, 'settings-model-providers', CATALOG);
        await find(driver, 'launchers.search');
        await find(driver, 'launcher.row.cc_main');
        expect((await requests()).length).assertEqual(2);
      } catch (error) { throw error as Error; }
    });

    it('gates_handoffs_and_reviews_pins_background_changes_and_undo', 0, async (): Promise<void> => {
      try {
        const driver = Driver.create();
        await mockHubReset();
        await mockHubGetJson('/mock/model_pick?reset=1');
        await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
        await verifyHandoff(driver);
        await openSwitchAll(driver);
        await verifySwitchAll(driver);
      } catch (error) { throw error as Error; }
    });
  });
}
