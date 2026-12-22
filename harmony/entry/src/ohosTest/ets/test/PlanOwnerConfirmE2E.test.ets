import { Component, Driver, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubPostJson, waitForMockHubCondition
} from './MockHubHarness';
import { fixtureArgument } from './NativeTransport.test';

const BLOCKED = 'plan.task.permission.blocked';
const CONFIRM = 'plan.task.permission.confirm';
const UNDO = 'plan.task.permission.confirm.undo';
const TRAY_ROWS = 'action-tray.rows';
const TRANSCRIPT = 'chat.transcript';
const PERMISSION_STARTS = '/mock/plan-unverified/starts';

export function assertMockPlanMode(confirmable: boolean): void {
  const mode = fixtureArgument('mockPlanMode');
  if (!mode) throw new Error('Expected -s mockPlanMode confirmable|plain');
  if (mode !== 'confirmable' && mode !== 'plain') throw new Error('Unsupported mockPlanMode');
  if ((mode === 'confirmable') !== confirmable) throw new Error('Permission preview contradicts mockPlanMode: ' + mode);
}

async function requireId(driver: Driver, id: string): Promise<Component> {
  try {
    const component = await driver.waitForComponent(ON.id(id), 12000);
    if (!component) throw new Error('Missing component');
    return component;
  } catch (error) {
    throw new Error('Could not find ' + id + ': ' + (error as Error).message);
  }
}

async function visibleComponent(driver: Driver, target: On, timeout: number): Promise<Component | undefined> {
  try { return await driver.waitForComponent(target, timeout); } catch (_) { return undefined; }
}

// The transcript is a virtualized List. The detail page and the expanded tray each have their own Scroll.
async function reveal(driver: Driver, target: On, label: string, containerId: string): Promise<Component> {
  const visible = await visibleComponent(driver, target, 1500);
  if (visible) return visible;
  let scrollers: Component[];
  try {
    scrollers = containerId ? [await requireId(driver, containerId)] : await driver.findComponents(ON.type('Scroll'));
  } catch (error) {
    throw new Error('Could not find scroll container for ' + label + ': ' + (error as Error).message);
  }
  for (let i = scrollers.length - 1; i >= 0; i--) {
    try {
      const bounds = await scrollers[i].getBounds();
      const height = bounds.bottom - bounds.top;
      if (height < 200) continue;
      const hit = await scrollers[i].scrollSearch(target, true, Math.min(320, Math.floor(height / 4)));
      if (hit) return hit;
    } catch (_) { continue; } // A background Scroll can disappear as the detail page opens.
  }
  throw new Error('Could not reveal ' + label);
}

async function openSummary(driver: Driver): Promise<void> {
  // feed_m9 is just above the newest items. Avoid searching the entire virtualized history from its beginning.
  try {
    const target = ON.id('assistant.detail.plan.feed_m9');
    for (let i = 0; i < 12; i++) {
      const summary = await visibleComponent(driver, target, i === 0 ? 2000 : 350);
      const bounds = await (await requireId(driver, TRANSCRIPT)).getBounds();
      const height = bounds.bottom - bounds.top;
      const y = summary ? (await summary.getBoundsCenter()).y : bounds.top;
      if (summary && y > bounds.top + height * 0.12 && y < bounds.top + height * 0.7) {
        await summary.click();
        return;
      }
      const x = Math.floor((bounds.left + bounds.right) / 2);
      const upper = Math.floor(bounds.top + height * 0.32), lower = Math.floor(bounds.top + height * 0.58);
      if (y >= bounds.top + height * 0.7) await driver.swipe(x, lower, x, upper, 1000);
      else await driver.swipe(x, upper, x, lower, 1000);
      await driver.delayMs(250);
    }
    await (await reveal(driver, target, 'plan_mock_3', TRANSCRIPT)).click();
  } catch (error) {
    throw new Error('Could not open plan summary: ' + (error as Error).message);
  }
}

async function openPlan(driver: Driver, pinned: boolean): Promise<void> {
  try {
    await requireId(driver, TRANSCRIPT);
    if (pinned) {
      await (await requireId(driver, 'chat.tasks.needs')).click();
      await requireId(driver, TRAY_ROWS);
      await (await reveal(driver, ON.id('chat.tasks.plan.plan_mock_3'), 'plan_mock_3', TRAY_ROWS)).click();
      await requireId(driver, 'tray.plan.start');
    } else {
      // The conversation shows a summary, not the actionable detail card.
      await openSummary(driver);
    }
    const container = pinned ? TRAY_ROWS : '';
    await reveal(driver, ON.text('1. 清理旧的发布脚本'), 'plan_mock_3 title', container); // i18n-ignore: mock task
    // Permission previews are explicitly requested by the reviewer on this client.
    const load = await reveal(driver, ON.id('assistant.plan.perm.load'), 'permission preview action', container);
    await load.click();
  } catch (error) {
    throw new Error('Could not request permission preview: ' + (error as Error).message);
  }
}

async function readStarts(path: string = '/mock/plan-starts'): Promise<Record<string, Object>[]> {
  const response = await mockHubGetJson(path);
  if (path === PERMISSION_STARTS) expect(response['legacy_attempts']).assertEqual(0);
  if (!Array.isArray(response['requests'])) throw new Error('Missing plan start log: ' + path);
  return response['requests'] as Record<string, Object>[];
}

async function verifyStart(driver: Driver, rowCount: number, revision: string): Promise<void> {
  await waitForMockHubCondition(driver, 'reviewed plan start', async (): Promise<boolean> => {
    return (await readStarts(PERMISSION_STARTS)).length > 0;
  });
  const starts = await readStarts(PERMISSION_STARTS);
  expect(starts.length).assertEqual(1);
  expect((await readStarts()).length).assertEqual(starts.length);
  const last = starts[starts.length - 1];
  expect(JSON.stringify(last['confirm_unverified'])).assertEqual('[0]');
  const snapshot = last['permissions'] as Record<string, Object>[];
  expect(snapshot.length).assertEqual(rowCount);
  expect(snapshot[0]['revision']).assertEqual(revision);
  expect(last['start_ready_only'] === true).assertFalse();
}

async function confirmInTray(driver: Driver): Promise<void> {
  // Only multi-task plans wait for a separate Start, so Undo is meaningful here.
  try {
    await (await requireId(driver, CONFIRM)).click();
    await (await reveal(driver, ON.id(UNDO), UNDO, TRAY_ROWS)).click();
    const confirm = await reveal(driver, ON.id(CONFIRM), CONFIRM, TRAY_ROWS);
    expect((await readStarts()).length).assertEqual(0);
    await confirm.click();
    await reveal(driver, ON.id(UNDO), UNDO, TRAY_ROWS);
    const start = await requireId(driver, 'tray.plan.start');
    expect(await start.isEnabled()).assertTrue();
    await start.click();
  } catch (error) {
    throw new Error('Pinned tray confirmation failed: ' + (error as Error).message);
  }
}

export default function planOwnerConfirmE2ETests(): void {
  describe('PlanOwnerConfirmE2E', (): void => {
    it('reviews_unverified_permissions_on_the_card_and_pinned_tray', 0, async (): Promise<void> => {
      const preview = await mockHubPostJson('/api/v1/task-plans/plan_mock_3/permission-preview', {});
      const row = (preview['permissions'] as Record<string, Object>[])[0];
      expect(row['reason']).assertEqual('unverified');
      const confirmable = row['owner_confirmable'] === true;
      assertMockPlanMode(confirmable);
      try {
        const driver = Driver.create();
        for (const dark of [false, true]) {
          const pinned = confirmable && dark;
          if (!dark || pinned) {
            await mockHubPostJson('/mock/plan-unverified/reset', { 'multi': pinned });
          }
          await launchMockHubAbility({ appearance: dark ? 'dark' : 'light', language: dark ? 'zh-CN' : 'en-US' });
          await openPlan(driver, pinned);
          const container = pinned ? TRAY_ROWS : '';
          const noteId = confirmable ? BLOCKED : 'plan.task.permission.blocked.detail';
          const note = await reveal(driver, ON.id(noteId), noteId, container);
          expect((await note.getText()).includes(dark ? '验证请求的权限' : 'Couldn’t verify')).assertTrue(); // i18n-ignore
          if (confirmable) {
            const button = await reveal(driver, ON.id(CONFIRM), CONFIRM, container);
            expect(await button.getText()).assertEqual(dark ? '我确认，用完全访问启动' : 'I confirm — start with Full access'); // i18n-ignore
            expect(await button.isEnabled()).assertTrue();
          } else {
            expect((await driver.findComponent(ON.id(CONFIRM))) == null).assertTrue();
          }
          await captureMockHubShot(driver, 'w82_plan_confirm_' + (confirmable ? '' : 'plain_') + (dark ? 'dark' : 'light'));
          expect((await readStarts()).length).assertEqual(0);
          if (confirmable) {
            if (pinned) await confirmInTray(driver);
            else await (await requireId(driver, CONFIRM)).click(); // Single-task confirmation starts immediately.
            await verifyStart(driver, pinned ? 2 : 1, row['revision'] as string);
          }
        }
      } catch (error) {
        throw error as Error;
      }
    });
  });
}
