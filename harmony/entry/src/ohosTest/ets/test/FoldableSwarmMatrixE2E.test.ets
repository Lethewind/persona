import type { BusinessError } from '@kit.BasicServicesKit';
import { ConfigurationConstant } from '@kit.AbilityKit';
import { abilityDelegatorRegistry, Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import type { Rect } from '@kit.TestKit';
import { describe, it } from '@ohos/hypium';
import { parseAuthoritativeSwarmBoard, swarmBoardPath } from '../../../main/ets/core/SwarmBoard';
import type { SwarmBoardView, SwarmMemberView } from '../../../main/ets/core/SwarmBoard';
import { extractDriverDescriptor, resolveDriverDisplayTitle } from '../../../main/ets/core/DriverDescriptor';
import { Wire } from '../../../main/ets/models/Wire';
import { fixtureArgument } from './NativeTransport.test';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubPostJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const INSPECTOR = 'fold.inspector.panel';
const BOARD = 'swarm.board.panel';
const TABS = 'fold.workbench.tabs';
const RAIL = 'shell.rail';
const COMPOSER = 'chat.composer';
const TRANSCRIPT = 'chat.transcript';
const SHEET = 'tasks-board';
const TASK = 'todo_task_widget';

interface Region {
  name: string;
  bounds: Rect;
}

function inside(parent: Rect, child: Rect): boolean {
  return parent.left <= child.left && child.left < child.right && child.right <= parent.right &&
    parent.top <= child.top && child.top < child.bottom && child.bottom <= parent.bottom;
}

// Compare peers only. Nested controls must fit their own parent, not avoid it.
export function assertRegions(parent: Rect, peers: Region[]): void {
  for (let i = 0; i < peers.length; i++) {
    const a = peers[i].bounds;
    if (!inside(parent, a)) throw new Error('Out of bounds: ' + JSON.stringify(peers[i]) + ' in ' + JSON.stringify(parent));
    for (let j = 0; j < i; j++) {
      const b = peers[j].bounds;
      if (a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom) {
        throw new Error('Overlap: ' + JSON.stringify(peers[i]) + ' and ' + JSON.stringify(peers[j]));
      }
    }
  }
}

function stale(error: BusinessError): boolean {
  return error.code === 17000004 || /NoCandidates|17000004/.test(error.message);
}

// UiTest can return null rather than an empty array when nothing matches.
function components(list: Component[] | null): Component[] {
  return Array.isArray(list) ? list : [];
}

async function find(driver: Driver, name: string, scope: string = '', text: boolean = false): Promise<Component | undefined> {
  try {
    const target: On = text ? ON.text(name) : ON.id(name);
    if (scope) return await driver.findComponent(target.within(ON.id(scope)));
    // A second copy of the dock can be mounted in the first transcript item.
    // Choose the bottom copy, then independently require it to be outside the transcript.
    if (name === 'chat.tasks.needs' || name === 'chat.tasks.progress') {
      let pinned: Component | undefined = undefined;
      let bottom = -1;
      for (const node of components(await driver.findComponents(target))) {
        const box = await node.getBounds();
        if (box.bottom > bottom) {
          bottom = box.bottom;
          pinned = node;
        }
      }
      return pinned;
    }
    return await driver.findComponent(target);
  } catch (error) {
    if (stale(error as BusinessError)) return undefined;
    throw error as Error;
  }
}

async function tap(driver: Driver, id: string, scope: string = ''): Promise<void> {
  await waitForMockHubCondition(driver, 'enabled ' + id, async (): Promise<boolean> => {
    try {
      const button = await find(driver, id, scope);
      if (!button || !await button.isEnabled()) return false;
      await button.click();
      return true;
    } catch (error) {
      if (stale(error as BusinessError)) return false;
      throw error as Error;
    }
  });
}

async function waitGone(driver: Driver, id: string): Promise<void> {
  await waitForMockHubCondition(driver, 'dismissal of ' + id, async (): Promise<boolean> => {
    try {
      return (await driver.findComponent(ON.id(id))) == null;
    } catch (error) {
      if (stale(error as BusinessError)) return false;
      throw error as Error;
    }
  });
}

// Bounds arrive over separate IPC calls. Only assert geometry after two complete, identical polls.
async function stableRegions(driver: Driver, viewport: Rect, description: string,
  read: () => Promise<Region[]>): Promise<Region[]> {
  let previous: string = '';
  let rows: Region[] = [];
  await waitForMockHubCondition(driver, 'stable ' + description, async (): Promise<boolean> => {
    rows = await read();
    const current: string = JSON.stringify(rows);
    if (rows.length > 0 && current === previous) return true;
    previous = current;
    return false;
  }, 15000);
  assertRegions(viewport, rows);
  return rows;
}

async function measure(driver: Driver, parent: Rect, ids: string[], scope: string = '', texts: string[] = [],
  scrollContent: boolean = false): Promise<Region[]> {
  const names: string[] = ids.concat(texts);
  return stableRegions(driver, parent, names.join(', '), async (): Promise<Region[]> => {
    try {
      const peers: Region[] = [];
      for (let i = 0; i < names.length; i++) {
        const node = await find(driver, names[i], scope, i >= ids.length);
        if (!node) return [];
        const bounds: Rect = await node.getBounds();
        peers.push({ name: names[i], bounds: scrollContent ? visibleSlice(parent, bounds) : bounds });
      }
      return peers;
    } catch (error) {
      if (stale(error as BusinessError)) return [];
      throw error as Error;
    }
  });
}

// Vertical scroll content may straddle the viewport. Never clip horizontal overflow or fixed controls.
export function visibleSlice(viewport: Rect, bounds: Rect): Rect {
  return { left: bounds.left, right: bounds.right, top: Math.max(viewport.top, bounds.top),
    bottom: Math.min(viewport.bottom, bounds.bottom) };
}

// Compare the visible list items, not the recycled rows above or below the scroll window.
export async function visibleRows(driver: Driver, viewport: Rect, scope: string, prefix: string): Promise<void> {
  await stableRegions(driver, viewport, 'visible rows in ' + scope, async (): Promise<Region[]> => {
    try {
      const target: On = ON.id(prefix, MatchPattern.STARTS_WITH).within(ON.id(scope));
      const rows: Region[] = [];
      for (const node of components(await driver.findComponents(target))) {
        const bounds: Rect = await node.getBounds();
        if (bounds.bottom <= viewport.top || bounds.top >= viewport.bottom) continue;
        rows.push({ name: await node.getId(), bounds: visibleSlice(viewport, bounds) });
      }
      return rows;
    } catch (error) {
      if (stale(error as BusinessError)) return [];
      throw error as Error;
    }
  });
}

// Scroll only the active surface. A retained Scroll can reopen below the goal, so search both directions.
export async function reveal(driver: Driver, container: string, scope: string, name: string, text: boolean,
  last: string = '', startAbove: boolean = false): Promise<Rect> {
  let viewport: Rect = { left: 0, top: 0, right: 0, bottom: 0 };
  let steps = 0;
  await waitForMockHubCondition(driver, 'visible ' + name, async (): Promise<boolean> => {
    try {
      const scroll = await driver.findComponent(ON.type('Scroll').within(ON.id(container)));
      if (!scroll) return false;
      viewport = await scroll.getBounds();
      const target = await find(driver, name, scope, text);
      const end = last ? await find(driver, last, scope, text) : target;
      const firstBox = target ? await target.getBounds() : undefined;
      const lastBox = end ? await end.getBounds() : undefined;
      const height = viewport.bottom - viewport.top;
      if (height <= 0) return false;
      if (firstBox && lastBox && inside(viewport, firstBox) && inside(viewport, lastBox)) return true;
      const x = Math.floor((viewport.left + viewport.right) / 2);
      const y = Math.floor((viewport.top + viewport.bottom) / 2);
      const offset = Math.floor(height / 6);
      let back = startAbove;
      if (firstBox) back = firstBox.top < viewport.top;
      else if (lastBox) back = true;
      else if (Math.floor(steps++ / 8) % 2 === 1) back = !back;
      await driver.swipe(x, back ? y - offset : y + offset, x, back ? y + offset : y - offset, 800);
      return false;
    } catch (error) {
      if (stale(error as BusinessError)) return false;
      throw error as Error;
    }
  }, 15000);
  return viewport;
}

interface LiveFixture {
  board: SwarmBoardView;
  workerLabel: string;
}

export async function liveBoard(get: (path: string) => Promise<Record<string, Object>> = mockHubGetJson): Promise<LiveFixture> {
  const manager = Wire.text(await get('/api/v1/managers'), 'default');
  const assistant = await get('/api/v1/assistant?manager=' + encodeURIComponent(manager));
  const sid = Wire.text(assistant, 'main');
  const mid = Wire.text(assistant, 'main_machine_id') || Wire.text(assistant, 'machine_id');
  if (!sid || !mid) throw new Error('Missing main conversation');
  const path = swarmBoardPath({ mid: mid, sid: sid, assistant: true }, 0, 200);
  const board = parseAuthoritativeSwarmBoard(await get(path));
  if (!board || !board.present || !board.active || !board.title || !board.goalTitle || !board.threads.length ||
    !board.messages.length || !board.members.length) throw new Error('Expected a live MOCK_SWARM board');
  const tasks = Wire.rows(await get('/api/v1/todos'), 'todos');
  const task = tasks.find((row: Record<string, Object>) => Wire.text(row, 'id') === TASK);
  if (!task || Wire.text(task, 'origin') !== sid) throw new Error('Missing Swarm worker task');
  const agents = Wire.rows(task, 'agents');
  const worker = board.members.find(member => member.role === 'worker' && agents.some((agent: Record<string, Object>) =>
    member.machineId === Wire.text(agent, 'machine_id') && member.sessionId === Wire.text(agent, 'session_id')));
  if (!worker) throw new Error('Task is not linked to the Swarm');
  const sessions = Wire.rows(await get('/api/v1/sessions'), 'sessions');
  const session = sessions.find((row: Record<string, Object>) => Wire.text(row, 'machine_id') === worker.machineId &&
    Wire.text(row, 'session_id') === worker.sessionId);
  if (!session) throw new Error('Missing worker session');
  const sessionManager = Wire.text(session, 'manager');
  if (sessionManager && sessionManager !== manager) {
    throw new Error('Worker session manager mismatch (pass MOCK_MANAGERS=1)');
  }
  const workerLabel = resolveDriverDisplayTitle({ agent: Wire.text(session, 'agent'), launcher: Wire.text(session, 'launcher'),
    agentLabel: Wire.text(session, 'agent_label'), driver: extractDriverDescriptor(session) }, 'compact');
  if (!workerLabel) throw new Error('Missing worker label');
  return { board: board, workerLabel: workerLabel };
}

async function conversation(driver: Driver, screen: Rect, chrome: string[]): Promise<Region[]> {
  const peers = await measure(driver, screen, [TRANSCRIPT, COMPOSER, 'chat.tasks.needs', 'chat.tasks.progress'].concat(chrome));
  await visibleRows(driver, peers[0].bounds, TRANSCRIPT, 'chat.line.');
  const controls = ['chat.input', 'chat.attach'];
  // Talk is hidden when expanded. Send is hidden without a draft or active turn.
  for (const id of ['composer.talk.toggle', 'chat.send']) {
    if (await find(driver, id, COMPOSER)) controls.push(id);
  }
  await measure(driver, peers[1].bounds, controls, COMPOSER);
  return peers;
}

// Authors can have the same names as roster members. Only count rows between the two headings.
export async function checkRoster(driver: Driver, roster: string, updates: string, names: string[]): Promise<void> {
  const viewport: Rect = await reveal(driver, INSPECTOR, BOARD, roster, true, updates);
  const headings: Region[] = await measure(driver, viewport, [], BOARD, [roster, updates]);
  const area: Rect = { left: viewport.left, right: viewport.right,
    top: headings[0].bounds.bottom, bottom: headings[1].bounds.top };
  await stableRegions(driver, area, 'roster: ' + names.join(', '), async (): Promise<Region[]> => {
    try {
      const rows: Region[] = [];
      for (const name of names) {
        // ArkUI may expose the name alone or group it with the role and state.
        const target: On = ON.text(name, MatchPattern.STARTS_WITH).within(ON.id(BOARD));
        for (const node of components(await driver.findComponents(target))) {
          const bounds: Rect = await node.getBounds();
          if (!inside(area, bounds)) continue;
          const label: string = await node.getText();
          if (label !== name && !label.startsWith(name + ',')) continue;
          rows.push({ name: name, bounds: bounds });
          break;
        }
      }
      return rows.length === names.length ? rows : [];
    } catch (error) {
      if (stale(error as BusinessError)) return [];
      throw error as Error;
    }
  });
}

async function wideInspector(driver: Driver, screen: Rect, board: SwarmBoardView, dark: boolean): Promise<void> {
  // The X7 starts with two panes. Opening Pulse trades the expanded master for a rail, not an overlay.
  if (await find(driver, INSPECTOR)) {
    await tap(driver, 'fold.inspector.close', INSPECTOR);
    await waitGone(driver, INSPECTOR);
  }
  const split = await conversation(driver, screen, ['shell.peer', 'shell.fold.inspector', 'persona.main']);
  if (split[6].bounds.right > split[0].bounds.left) throw new Error('Expected a leading sidebar');
  await tap(driver, 'shell.fold.inspector');
  await tap(driver, 'fold.workbench.tab.pulse', TABS);
  // The X7 must collapse to a rail; a triple-width workbench can keep the full sidebar.
  const expanded = screen.right / screen.bottom > 1.25;
  const peers = await conversation(driver, screen, expanded ? ['persona.main', INSPECTOR, 'shell.peer', 'shell.fold.inspector'] : [RAIL, INSPECTOR]);
  const leading = peers[4].bounds;
  const panel = peers[5].bounds;
  if (leading.right > peers[0].bounds.left || peers[0].bounds.right > panel.left) throw new Error('Expected sidebar, chat, inspector');
  if (!expanded) {
    const rail = await measure(driver, leading, ['shell.rail.peer', 'shell.rail.persona_list', 'shell.quick.palette', 'shell.rail.expand'], RAIL);
    await measure(driver, rail[0].bounds, ['shell.rail.persona', 'shell.rail.agents'], 'shell.rail.peer');
    await measure(driver, rail[1].bounds, ['shell.rail.main'], 'shell.rail.persona_list');
  }
  const header = await measure(driver, panel, [TABS, 'fold.inspector.close'], INSPECTOR);
  await measure(driver, header[0].bounds, ['fold.workbench.tab.pulse', 'fold.workbench.tab.code', 'fold.workbench.tab.machines'], TABS);
  const threads = dark ? '任务线' : 'Threads'; // i18n-ignore: localized board heading
  const roster = dark ? '成员' : 'Members'; // i18n-ignore: localized board heading
  const viewport = await reveal(driver, INSPECTOR, BOARD, board.title, true, board.threads[0].title);
  assertRegions(panel, header.concat([{ name: 'Pulse', bounds: viewport }]));
  const boardPanel = (await measure(driver, viewport, [BOARD], INSPECTOR, [], true))[0];
  if (await find(driver, 'swarm.board.error', BOARD)) throw new Error('Swarm board refresh failed');
  await measure(driver, boardPanel.bounds, [], BOARD, [board.title, board.goalTitle, threads, board.threads[0].title]);
  await reveal(driver, INSPECTOR, BOARD, board.threads[0].title, true, roster);
  await measure(driver, viewport, [], BOARD, [board.threads[0].title, board.threads[0].workerNames.join(' · '), roster]);
  const updates = dark ? '看板动态' : 'Board updates'; // i18n-ignore: localized board heading
  await checkRoster(driver, roster, updates, board.members.map((member: SwarmMemberView): string => member.name));
  const update = board.messages[board.messages.length - 1].text;
  await reveal(driver, INSPECTOR, BOARD, updates, true, update);
  await measure(driver, viewport, [], BOARD, [updates, board.messages[0].text, update]);
  if (dark) {
    // A live poll must append the new message without dropping the previous one.
    const advanced = await mockHubPostJson('/mock/swarm/advance', {});
    if (Wire.number(advanced, 'latest_seq') !== board.latestSeq + 1) throw new Error('Expected one board update');
    const next = (await liveBoard()).board;
    const latest = next.messages[next.messages.length - 1].text;
    if (next.latestSeq !== board.latestSeq + 1 || latest === update) throw new Error('Missing board update');
    await reveal(driver, INSPECTOR, BOARD, update, true, latest);
    await measure(driver, viewport, [], BOARD, [update, latest]);
  } else {
    await reveal(driver, INSPECTOR, BOARD, board.title, true, board.threads[0].title, true);
    await measure(driver, viewport, [], BOARD, [board.title, board.goalTitle, threads, board.threads[0].title]);
  }
}

// Compact shells have no fold inspector. Follow the same worker in the conversation's All Tasks sheet.
async function compactSheet(driver: Driver, screen: Rect, workerLabel: string, dark: boolean): Promise<void> {
  const chrome = ['shell.spaces', 'shell.quick.palette'];
  // Merged navigation has neither tab; separate navigation must expose both.
  if (await find(driver, 'shell.persona') || await find(driver, 'shell.agents')) chrome.push('shell.persona', 'shell.agents');
  await conversation(driver, screen, chrome);
  for (const id of ['shell.peer', 'persona.main', 'shell.fold.inspector', RAIL, INSPECTOR, BOARD]) {
    await waitGone(driver, id);
  }
  await tap(driver, 'chat.tasks.needs');
  const tray = await measure(driver, screen, ['chat.tasks.tray', COMPOSER]);
  await measure(driver, tray[0].bounds, ['action-tray.title', 'action-tray.board', 'action-tray.close', 'action-tray.rows'], 'chat.tasks.tray');
  await tap(driver, 'action-tray.board', 'chat.tasks.tray');
  const sheet = (await measure(driver, screen, [SHEET]))[0].bounds;
  const title = dark ? '任务' : 'Task'; // i18n-ignore: localized sheet title
  const row = 'tasks-board.todo.' + TASK;
  const viewport = await reveal(driver, SHEET, SHEET, row, false);
  const header = await measure(driver, sheet, ['tasks-board-close'], SHEET, [title]);
  assertRegions(sheet, header.concat([{ name: 'Tasks', bounds: viewport }]));
  const card = (await measure(driver, viewport, [row], SHEET))[0];
  await visibleRows(driver, viewport, SHEET, 'tasks-board.');
  await waitForMockHubCondition(driver, 'resolved worker subtitle', async (): Promise<boolean> => {
    try {
      const label = await driver.findComponent(ON.text(workerLabel, MatchPattern.CONTAINS).within(ON.id(row)));
      if (!label) return false;
      assertRegions(card.bounds, [{ name: 'worker', bounds: await label.getBounds() }]);
      return true;
    } catch (error) {
      if (stale(error as BusinessError)) return false;
      throw error as Error;
    }
  });
}

export function requestedWide(): boolean {
  const form: string = fixtureArgument('mockHubForm') || 'compact';
  if (form !== 'wide' && form !== 'compact') throw new Error('Expected -s mockHubForm wide or compact');
  return form === 'wide';
}

async function exercise(driver: Driver, fixture: LiveFixture, wide: boolean, dark: boolean): Promise<void> {
  try {
    await launchMockHubAbility({ appearance: dark ? 'dark' : 'light', language: dark ? 'zh-CN' : 'en-US' });
    const mode = dark ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT;
    await waitForMockHubCondition(driver, dark ? 'dark EntryAbility' : 'light EntryAbility', async (): Promise<boolean> => {
      try {
        const top = await abilityDelegatorRegistry.getAbilityDelegator().getCurrentTopAbility();
        return top?.context?.abilityInfo?.name === 'EntryAbility' && top.context.config.colorMode === mode;
      } catch (_) {
        // No top ability while the debug launch is replacing the test window.
        return false;
      }
    });
    const size = await driver.getDisplaySize();
    const screen: Rect = { left: 0, top: 0, right: size.x, bottom: size.y };
    await measure(driver, screen, [TRANSCRIPT, COMPOSER]);
    if (wide) await wideInspector(driver, screen, fixture.board, dark);
    else await compactSheet(driver, screen, fixture.workerLabel, dark);
    await captureMockHubShot(driver, dark ? 'w89_foldable_inspector_dark' : 'w89_foldable_swarm_light');
    if (wide) await tap(driver, 'fold.inspector.close', INSPECTOR);
    else await tap(driver, 'tasks-board-close', SHEET);
    await waitGone(driver, wide ? INSPECTOR : SHEET);
  } catch (error) {
    throw error as Error;
  }
}

export default function foldableSwarmMatrixE2ETests(): void {
  describe('FoldableSwarmMatrixE2E', (): void => {
    it('checks_live_swarm_and_worker_geometry_in_both_themes', 0, async (): Promise<void> => {
      const wide: boolean = requestedWide();
      try {
        await mockHubReset();
        const driver: Driver = Driver.create();
        const fixture: LiveFixture = await liveBoard();
        await exercise(driver, fixture, wide, false);
        await exercise(driver, fixture, wide, true);
      } catch (error) {
        throw error as Error;
      } finally {
        await mockHubReset();
      }
    });
  });
}
