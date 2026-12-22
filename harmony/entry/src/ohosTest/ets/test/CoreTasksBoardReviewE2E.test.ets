import type { BusinessError } from '@kit.BasicServicesKit';
import { Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { Wire } from '../../../main/ets/models/Wire';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const BOARD = 'core_tasks.root';
const REPORT = 'core_tasks.row.todo_demo_report';
const DETAIL = 'core_tasks.detail.scroll';
const REPOSITORIES = 'agents.list.repo';
const CHECKOUT = '/Users/me/code/weather';
const WORKSPACE = CHECKOUT + '/.worktrees/previous-report';
const MACHINE = '/api/v1/machines/macbook';
const TASK = '/api/v1/tasks/todo_demo_report';
const GATE = TASK + '/gates/blk_demo_prep';
const FILE = 'Sources/App/main.swift';
const PATCH = 'session.git.patch';
const START_SESSION = '检查 PR #42 的改动'; // i18n-ignore: mock Hub session title
const REVIEW_SESSION = 'Twelve hours of rain';

function staleComponent(error: BusinessError): boolean {
  return error.code === 17000004 || /17000004|NoCandidates|component.*destroyed|destroyed.*component/i.test(error.message);
}

function selector(value: string, container: string, text: boolean): On {
  try {
    const target = text ? ON.text(value, MatchPattern.CONTAINS) : ON.id(value);
    return container ? target.within(ON.id(container)) : target;
  } catch (error) {
    throw new Error('Invalid selector for ' + value + ': ' + (error as Error).message);
  }
}

async function visible(driver: Driver, id: string, container: string = ''): Promise<boolean> {
  try {
    return !!(await driver.findComponent(selector(id, container, false)));
  } catch (error) {
    throw new Error('Cannot inspect ' + id + ': ' + (error as Error).message);
  }
}

function scrollOwner(container: string): string {
  if (container === 'core_tasks.detail.blocked_by' || container === 'core_tasks.detail.blocks' ||
    container === 'core_tasks.detail.link.group') {
    return DETAIL;
  }
  return container;
}

// Only scroll the owning list. A sheet can leave another copy of a title on the board behind it.
async function find(driver: Driver, value: string, container: string = '', text: boolean = false,
  scroll: boolean = false, requireEnabled: boolean = false): Promise<Component> {
  let found: Component | undefined = undefined;
  let swipes = 0;
  let misses = 0;
  let diag = 'init';
  try {
  await waitForMockHubCondition(driver, value + ' in ' + container, async (): Promise<boolean> => {
    try {
      const target = selector(value, container, text);
      const hit = await driver.findComponent(target);
      const scrollerId = scroll ? scrollOwner(container) : '';
      if (scrollerId) {
        const scroller = await driver.findComponent(ON.id(scrollerId));
        if (!scroller) { diag = 'no-scroller'; return false; }
        const view = await scroller.getBounds();
        const midX = Math.floor((view.left + view.right) / 2);
        const midY = Math.floor((view.top + view.bottom) / 2);
        const fraction = scrollerId === DETAIL ? 3 : 2;
        const step = Math.max(120, Math.floor((view.bottom - view.top) / fraction));
        const half = Math.floor(step / 2);
        const rect = hit ? await hit.getBounds() : undefined;
        const emptyRect = !rect || rect.right <= rect.left || rect.bottom <= rect.top;
        if (!hit || emptyRect) {
          diag = (hit ? 'empty rect=' + JSON.stringify(rect) : 'miss=' + String(misses + 1)) +
            ' swipes=' + String(swipes) + ' view=' + JSON.stringify(view);
          misses += 1;
          if (misses < 2) return false;
          if (swipes > 0 && swipes % 12 === 0) {
            try { await scroller.scrollToTop(2000); } catch (_) {}
          } else {
            await driver.swipe(midX, midY + half, midX, midY - half, scrollerId === DETAIL ? 1200 : 2400);
          }
          swipes += 1;
          return false;
        }
        misses = 0;
        diag = 'hit rect=' + JSON.stringify(rect) + ' view=' + JSON.stringify(view) + ' swipes=' + String(swipes);
        const y = (rect.top + rect.bottom) / 2;
        if (y >= view.bottom - 20) {
          await driver.swipe(midX, midY + half, midX, midY - half, 1000);
          swipes += 1;
          return false;
        }
        if (y <= view.top + 20) {
          await driver.swipe(midX, midY - half, midX, midY + half, 1000);
          swipes += 1;
          return false;
        }
      }
      if (!hit || (requireEnabled && !(await hit.isEnabled()))) return false;
      found = hit;
      return true;
    } catch (error) {
      // A virtual list may be replaced between the lookup and the scroll.
      if (staleComponent(error as BusinessError)) return false;
      throw new Error('Cannot find ' + value + ': ' + (error as Error).message);
    }
  }, 15000);
  } catch (error) {
    throw new Error((error as Error).message + ' [' + diag + ']');
  }
  if (!found) throw new Error('Missing ' + value);
  return found;
}

async function tap(driver: Driver, value: string, container: string = '', text: boolean = false,
  scroll: boolean = false): Promise<void> {
  for (let attempt = 1; attempt <= 3; attempt++) {
    const hit = await find(driver, value, container, text, scroll, true);
    try {
      await hit.click();
      return;
    } catch (error) {
      if (attempt === 3 || !staleComponent(error as BusinessError)) {
        throw new Error('Cannot tap ' + value + ': ' + (error as Error).message);
      }
      // A refresh invalidated the handle. Reacquire the enabled foreground widget.
      try { await driver.delayMs(200); } catch (_) {}
    }
  }
}

async function selectQuickCommand(driver: Driver, query: string, value: string, text: boolean = false): Promise<void> {
  await tap(driver, 'shell.quick.palette');
  const sheet = 'quick.palette.sheet';
  const search = await find(driver, 'quick.palette.search', sheet);
  try {
    await search.inputText(query, { paste: true, addition: false });
  } catch (error) {
    throw new Error('Palette input failed: ' + (error as Error).message);
  }
  await tap(driver, value, sheet, text);
  await waitForMockHubCondition(driver, 'palette dismissed', async (): Promise<boolean> => !await visible(driver, sheet));
}

async function openSpace(driver: Driver, space: string): Promise<void> {
  await selectQuickCommand(driver, space, 'quick.palette.item.workspace:' + space);
}

async function probe(): Promise<Record<string, Object>> {
  try {
    return await mockHubGetJson('/mock/core-tasks-review');
  } catch (error) {
    throw new Error('Cannot read task review probe: ' + (error as Error).message);
  }
}

function matches(row: Record<string, Object>, method: string, path: string): boolean {
  return Wire.text(row, 'method') === method && Wire.text(row, 'path') === path;
}

async function checkBoard(driver: Driver): Promise<void> {
  await openSpace(driver, 'todos');
  const prep = 'core_tasks.row.todo_demo_prep';
  const release = 'core_tasks.row.todo_demo_release';
  await find(driver, 'Active', 'core_tasks.filter.active', true);
  await find(driver, 'Needs you', 'core_tasks.filter.needs_you', true);
  await find(driver, 'Closed', 'core_tasks.filter.closed', true);
  await find(driver, 'Organize the test data', prep, true);
  await find(driver, 'Idle', prep, true);
  await find(driver, 'Generate the report', REPORT, true);
  await find(driver, 'Waiting', REPORT, true);
  await find(driver, 'Blocked by Organize the test data', REPORT, true);
  await find(driver, 'Release check', release, true);
  await find(driver, 'Waiting for the deploy', release, true);
  await captureMockHubShot(driver, 'w87_core_tasks_board_light');
  const activeRows = [prep, REPORT, release];
  await tap(driver, 'core_tasks.filter.needs_you', BOARD);
  await find(driver, 'Nothing needs you right now', BOARD, true);
  for (const id of activeRows) expect(await visible(driver, id, BOARD)).assertFalse();
  await tap(driver, 'core_tasks.filter.closed', BOARD);
  await find(driver, 'No closed Core Tasks', BOARD, true);
  for (const id of activeRows) expect(await visible(driver, id, BOARD)).assertFalse();
  await tap(driver, 'core_tasks.filter.active', BOARD);
  for (const id of activeRows) await find(driver, id, BOARD);
}

async function waitForSessionHeader(driver: Driver, title: string): Promise<void> {
  await waitForMockHubCondition(driver, 'active chat: ' + title, async (): Promise<boolean> => {
    try {
      if (!await visible(driver, 'chat.title.more')) return false;
      // PhoneSessionHeading can expose its title as a child or as grouped accessibility text.
      if (await driver.findComponent(ON.text(title).within(ON.id('chat.title')))) return true;
      if (await driver.findComponent(ON.id('chat.title').text(title, MatchPattern.CONTAINS))) return true;
      // Split navigation puts the session title and its menu in the native destination bar.
      return !!(await driver.findComponent(ON.text(title).within(ON.type('TitleBar'))));
    } catch (error) {
      if (staleComponent(error as BusinessError)) return false;
      throw new Error('Cannot inspect chat header: ' + (error as Error).message);
    }
  });
}

async function checkDependency(driver: Driver): Promise<void> {
  // The starting session shares the checkout, so a working Git view alone cannot prove navigation.
  await selectQuickCommand(driver, 'PR #42', START_SESSION, true);
  await waitForSessionHeader(driver, START_SESSION);
  await openSpace(driver, 'todos');
  await tap(driver, REPORT, BOARD);
  await find(driver, 'Generate the report', DETAIL, true);
  const prerequisite = 'core_tasks.detail.blocker.task.blk_demo_prep';
  await find(driver, prerequisite, DETAIL, false, true);
  await find(driver, 'Organize the test data', prerequisite, true);
  await tap(driver, prerequisite, 'core_tasks.detail.blocked_by', false, true);
  await find(driver, 'core_tasks.detail.blocks.task.todo_demo_report', DETAIL, false, true);
  await tap(driver, 'core_tasks.detail.blocks.task.todo_demo_report', 'core_tasks.detail.blocks', false, true);
  await find(driver, 'core_tasks.detail.blocker.remove.blk_demo_prep', DETAIL, false, true);
  const reads = Wire.rows(await probe(), 'requests');
  const prepIndex = reads.findIndex(row => matches(row, 'GET', '/api/v1/tasks/todo_demo_prep'));
  expect(prepIndex > 0 && reads.slice(0, prepIndex).some(row => matches(row, 'GET', TASK)) &&
    reads.slice(prepIndex + 1).some(row => matches(row, 'GET', TASK))).assertTrue();
  await tap(driver, 'core_tasks.detail.blocker.remove.blk_demo_prep', DETAIL, false, true);
  await waitForMockHubCondition(driver, 'gate removal and detail and board reloads', async (): Promise<boolean> => {
    const rows = Wire.rows(await probe(), 'requests');
    const writes = rows.filter(row => matches(row, 'DELETE', GATE));
    if (!writes.length) return false;
    expect(writes.length).assertEqual(1);
    expect(Wire.text(writes[0], 'manager')).assertEqual('assistant');
    expect(Wire.bool(writes[0], 'empty_object')).assertTrue();
    const after = rows.slice(rows.indexOf(writes[0]) + 1);
    return after.some(row => matches(row, 'GET', TASK)) && after.some(row => matches(row, 'GET', '/api/v1/tasks')) &&
      !await visible(driver, 'core_tasks.detail.blocked_by', DETAIL);
  });
  await find(driver, '空闲', DETAIL, true, true); // i18n-ignore: zh-CN idle badge
  const sheet = await visible(driver, 'core_tasks.detail.close');
  if (sheet) {
    await tap(driver, 'core_tasks.detail.close');
    await waitForMockHubCondition(driver, 'detail closed', async (): Promise<boolean> =>
      !await visible(driver, DETAIL) && !await visible(driver, 'core_tasks.detail.close'));
  }
  await find(driver, '空闲', REPORT, true); // i18n-ignore: refreshed zh-CN board row
  if (sheet) {
    await tap(driver, REPORT, BOARD);
    await find(driver, 'Generate the report', DETAIL, true);
  }
  await find(driver, REVIEW_SESSION, DETAIL, true, true);
  await find(driver, '执行轮次：2', DETAIL, true, true); // i18n-ignore: zh-CN rounds summary
  await find(driver, 'core_tasks.detail.link.1', DETAIL, false, true);
  await find(driver, 'Review forecast changes', 'core_tasks.detail.link.0', true);
  await find(driver, 'Forecast report', 'core_tasks.detail.link.1', true);
  await tap(driver, 'core_tasks.detail.link.0', 'core_tasks.detail.link.group', false, true);
  await waitForMockHubCondition(driver, 'detail dismissed on deliverable open', async (): Promise<boolean> =>
    !(await visible(driver, 'core_tasks.detail.close')));
  await waitForSessionHeader(driver, REVIEW_SESSION);
}

async function checkPatchRow(driver: Driver, sign: '-' | '+', body: string): Promise<void> {
  try {
    const line = await find(driver, body, PATCH, true);
    const text = await line.getText();
    if (text === sign + body) return;
    // Compact WorkspacePatch strips the prefix and renders a separate gutter on the same row.
    expect(text).assertEqual(body);
    const bounds = await line.getBounds();
    const marker = sign === '-' ? '−' : '+';
    const raw = await driver.findComponents(ON.text(marker, MatchPattern.CONTAINS).within(ON.id(PATCH)));
    const gutters: Component[] = Array.isArray(raw) ? raw : [];
    for (const gutter of gutters) {
      const center = await gutter.getBoundsCenter();
      if (center.x < bounds.left && center.y >= bounds.top && center.y < bounds.bottom &&
        (await gutter.getText()).trim().endsWith(marker)) return;
    }
  } catch (error) {
    throw new Error('Checking ' + sign + ' patch row failed: ' + (error as Error).message);
  }
  throw new Error('Missing ' + sign + ' marker on patch row: ' + body);
}

async function checkDiff(driver: Driver): Promise<void> {
  await tap(driver, 'chat.title.more');
  await tap(driver, 'workspace.mode.git');
  const files = 'session.git.files';
  await find(driver, 'main.swift', files, true, true);
  await find(driver, 'README.md', files, true, true);
  await tap(driver, 'session.git.' + FILE, files, false, true);
  await find(driver, '@@ -1,3 +1,4 @@', PATCH, true);
  await checkPatchRow(driver, '-', 'print("Weather: sunny")');
  await checkPatchRow(driver, '+', 'let city = CommandLine.arguments.dropFirst().first ?? "Paris"');
  await checkPatchRow(driver, '+', 'print("Weather for \\(city): sunny, 21°C")');
  const rows = Wire.rows(await probe(), 'requests');
  expect(rows.some(row => {
    const query = Wire.object(row, 'query');
    return matches(row, 'GET', MACHINE + '/git/diff') && Wire.strings(query, 'cwd')[0] === CHECKOUT &&
      Wire.strings(query, 'path')[0] === FILE && Wire.strings(query, 'staged')[0] === '0';
  })).assertTrue();
  await captureMockHubShot(driver, 'w87_core_tasks_detail_review_dark');
}

async function checkReclaim(driver: Driver): Promise<void> {
  await openSpace(driver, 'agents');
  if (!await visible(driver, REPOSITORIES)) {
    await tap(driver, 'agents.grouping.quick');
    await tap(driver, 'agents.grouping.repo');
  }
  await tap(driver, 'Workspace cleanup on MacBook', REPOSITORIES, true, true);
  await find(driver, WORKSPACE, REPOSITORIES, true, true);
  await find(driver, 'Ready to reclaim', REPOSITORIES, true, true);
  await tap(driver, 'Review cleanup', REPOSITORIES, true, true);
  await find(driver, 'Reclaim the workspace at ' + WORKSPACE + '?', REPOSITORIES, true, true);
  const reclaim = MACHINE + '/storage/reclaim';
  const inventory = MACHINE + '/storage/git';
  const preview = await probe();
  const issued = Wire.text(preview, 'preview');
  expect(issued.length > 0).assertTrue();
  const before = Wire.rows(preview, 'requests');
  const previews = before.filter(row => matches(row, 'POST', reclaim));
  expect(previews.length).assertEqual(1);
  expect(before.some(row => matches(row, 'GET', inventory))).assertTrue();
  expect(Wire.bool(Wire.object(previews[0], 'body'), 'dry_run')).assertTrue();
  await tap(driver, 'Reclaim workspace', REPOSITORIES, true, true);
  await find(driver, 'Removal of ' + WORKSPACE + ' confirmed', REPOSITORIES, true, true);
  await find(driver, 'There are no managed workspaces on this computer.', REPOSITORIES, true, true);
  const after = Wire.rows(await probe(), 'requests').slice(before.length);
  const confirmations = after.filter(row => matches(row, 'POST', reclaim));
  expect(confirmations.length).assertEqual(1);
  const body = Wire.object(confirmations[0], 'body');
  expect(Wire.bool(body, 'confirm')).assertTrue();
  const selections = Wire.rows(body, 'selections');
  expect(selections.length).assertEqual(1);
  expect(Wire.text(selections[0], 'resource_id')).assertEqual('87'.repeat(32));
  expect(Wire.text(selections[0], 'preview_token') === issued).assertTrue();
  expect(after.slice(after.indexOf(confirmations[0]) + 1).some(row => matches(row, 'GET', inventory))).assertTrue();
}

export default function coreTasksBoardReviewE2ETests(): void {
  describe('CoreTasksBoardReviewE2E', (): void => {
    it('reviews_the_report_dependency_and_reclaims_the_previewed_workspace', 0, async (): Promise<void> => {
      try {
        const driver = Driver.create();
        await mockHubReset();
        await probe();
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await checkBoard(driver);
        await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
        await waitForMockHubCondition(driver, 'light board retired', async (): Promise<boolean> => !await visible(driver, BOARD));
        await checkDependency(driver);
        await checkDiff(driver);
        // Re-enter the Assistant without resetting the Hub or relying on the depth of the Git sheet stack.
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await waitForMockHubCondition(driver, 'dark diff retired', async (): Promise<boolean> => !await visible(driver, PATCH));
        await checkReclaim(driver);
      } catch (error) {
        throw new Error('Core Tasks live flow failed: ' + (error as Error).message);
      } finally {
        await mockHubReset();
      }
    });
  });
}
