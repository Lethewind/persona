import { Component, Driver, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const HANDOFF = 'ix_secret_handoff';
const ALLOW = 'interaction.secret_handoff.allow';
const CARD = 'chat.tasks.question.';
const TASK = 'todo_task_tests';
const TRAY = 'action-tray.rows';
const LOG = '/mock/approvals-log';

type MockRow = Record<string, Object>;

async function control(driver: Driver, id: string, scrollContainer: string = ''): Promise<Component> {
  try {
    const target: On = ON.id(id);
    let visible: Component | undefined = undefined;
    try {
      visible = await driver.waitForComponent(target, scrollContainer ? 1500 : 12000);
    } catch (error) {
      if (!scrollContainer) throw error as Error;
    }
    if (visible) return visible;
    if (scrollContainer) {
      const box = await control(driver, scrollContainer);
      const bounds = await box.getBounds();
      const offset = Math.max(1, Math.min(240, Math.floor((bounds.bottom - bounds.top) / 4)));
      const found = await box.scrollSearch(target, true, offset);
      if (found) return found;
    }
    throw new Error('Missing component');
  } catch (error) {
    throw new Error('Could not find ' + id + ': ' + (error as Error).message);
  }
}

async function waitGone(driver: Driver, id: string): Promise<void> {
  await waitForMockHubCondition(driver, 'removal of ' + id, async (): Promise<boolean> => {
    try { return (await driver.findComponent(ON.id(id))) == null; } catch (error) { throw error as Error; }
  });
}

async function rowsAt(path: string, key: string): Promise<MockRow[]> {
  const result = await mockHubGetJson(path);
  if (!Array.isArray(result[key])) throw new Error('Missing ' + key);
  return result[key] as MockRow[];
}

async function pending(id: string): Promise<MockRow | undefined> {
  return (await rowsAt('/api/v1/interactions', 'interactions')).find((row: MockRow) => row['id'] === id);
}

async function attempts(id: string): Promise<number> {
  const log = await mockHubGetJson(LOG);
  return (log['attempts'] as Record<string, number>)[id] || 0;
}

async function resolutions(id: string): Promise<MockRow[]> {
  return (await rowsAt('/mock/resolved', 'resolved')).filter((row: MockRow) => row['id'] === id);
}

// Compare the entire wire object, not a subset. Never print a rejected payload in a test failure.
export function assertResolution(body: Object, question: string, choice: string): void {
  const answers: MockRow = {};
  if (question) answers[question] = choice;
  const expected: MockRow = question ? { 'answers': answers } : { 'allow': true };
  if (JSON.stringify(body) !== JSON.stringify(expected)) throw new Error('Unexpected resolution fields or values');
}

async function verifyResolution(driver: Driver, id: string, question: string = '', choice: string = ''): Promise<void> {
  await waitForMockHubCondition(driver, 'resolution of ' + id, async (): Promise<boolean> => {
    return (await resolutions(id)).length > 0 && !(await pending(id));
  });
  await waitGone(driver, CARD + id);
  const completed = await resolutions(id);
  expect(completed.length).assertEqual(1);
  assertResolution(completed[0]['resolution'], question, choice);
  expect(await attempts(id)).assertEqual(1);
}

async function approveOnce(driver: Driver): Promise<string> {
  const request = await pending(HANDOFF);
  if (!request || request['kind'] !== 'permission' || request['tool_name'] !== 'secret_handoff' || !request['session_id']) {
    throw new Error('Expected a pending mock handoff');
  }
  expect(await attempts(HANDOFF)).assertEqual(0);
  await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
  await control(driver, CARD + HANDOFF);
  try {
    const allow = await control(driver, ALLOW);
    const always = await control(driver, 'interaction.secret_handoff.always');
    const screen = await driver.getDisplaySize();
    expect(await allow.getText()).assertEqual('Allow');
    expect(await allow.isEnabled()).assertTrue();
    expect((await allow.getBounds()).bottom <= screen.y).assertTrue();
    expect((await always.getBounds()).bottom <= screen.y).assertTrue();
    await captureMockHubShot(driver, 'w84_approvals_decision_light');
    await mockHubGetJson('/mock/approvals/mode?mode=hold');
    await allow.doubleClick();
    await waitForMockHubCondition(driver, 'one in-flight handoff', async (): Promise<boolean> => {
      return (await attempts(HANDOFF)) === 1;
    });
    await waitForMockHubCondition(driver, 'disabled handoff button', async (): Promise<boolean> => {
      try {
        const locked = await driver.findComponent(ON.id(ALLOW));
        return !!locked && !await locked.isEnabled();
      } catch (_) { return false; } // The open component may have just been replaced.
    }, 4000);
    expect((await resolutions(HANDOFF)).length).assertEqual(0);
    expect(await attempts(HANDOFF)).assertEqual(1);
    await mockHubGetJson('/mock/approvals/release');
    await verifyResolution(driver, HANDOFF);
  } catch (error) {
    throw error as Error;
  } finally {
    try {
      await mockHubGetJson('/mock/approvals/release');
    } finally {
      await mockHubGetJson('/mock/approvals/mode?mode=ok');
    }
  }
  return request['session_id'] as string;
}

async function ask(session: string, question: string): Promise<string> {
  const response = await mockHubGetJson('/mock/assistant_ask?session=' + encodeURIComponent(session) +
    '&question=' + encodeURIComponent(question));
  const id = response['id'] as string;
  const request = await pending(id);
  if (!id || !request || request['tool_name'] !== 'ask_user' || request['session_id'] !== session) {
    throw new Error('Expected a live Ask-User question');
  }
  return id;
}

async function reply(driver: Driver, id: string, question: string, choice: string): Promise<void> {
  try {
    await control(driver, CARD + id);
    await (await control(driver, 'interaction.question.' + question + '.' + choice)).click();
    const submit = await control(driver, 'interaction.question.submit');
    expect(await submit.getText()).assertEqual('回答'); // i18n-ignore: zh-CN button
    expect(await submit.isEnabled()).assertTrue();
    await submit.click();
    await verifyResolution(driver, id, question, choice);
  } catch (error) {
    throw error as Error;
  }
}

async function task(): Promise<MockRow> {
  const row = (await rowsAt('/api/v1/todos', 'todos')).find((item: MockRow) => item['id'] === TASK);
  if (!row) throw new Error('Missing mock decision task');
  return row;
}

async function dismissInline(driver: Driver): Promise<void> {
  const round = (await task())['ask'] as MockRow;
  expect(round['delivery']).assertEqual('blocked');
  expect(!!round['asked_at']).assertTrue();
  const dismiss = 'tray.decision.blocked_dismiss.' + TASK;
  try {
    await (await control(driver, 'chat.tasks.needs')).click();
    await control(driver, TRAY);
    await (await control(driver, 'chat.tasks.todo.' + TASK, TRAY)).click();
    await control(driver, 'tray.decision.blocked_banner.' + TASK, TRAY);
    const button = await control(driver, dismiss, TRAY);
    expect(await button.isEnabled()).assertTrue();
    await captureMockHubShot(driver, 'w84_ask_dismiss_dark');
    await button.click();
  } catch (error) {
    throw error as Error;
  }
  await waitForMockHubCondition(driver, 'settled decision round', async (): Promise<boolean> => {
    return !(await task())['ask'];
  });
  await waitGone(driver, dismiss);
  const declines = await rowsAt(LOG, 'declines');
  expect(declines.length).assertEqual(1);
  expect(declines[0]['ask']).assertEqual('todo:decision@' + (round['asked_at'] as string));
  expect(JSON.stringify(declines[0]['body']) === '{"outcome":"decline"}').assertTrue();
}

export default function approvalsDecisionsE2ETests(): void {
  describe('ApprovalsDecisionsE2E', (): void => {
    it('locks_approval_answers_two_turns_and_dismisses_the_blocked_round', 0, async (): Promise<void> => {
      try {
        const driver = Driver.create();
        const session = await approveOnce(driver);
        const phase1Attempts = await attempts(HANDOFF);
        const phase1Resolutions = (await resolutions(HANDOFF)).length;
        expect(phase1Attempts).assertEqual(1);
        expect(phase1Resolutions).assertEqual(1);
        await mockHubReset();
        // Reset clears the Ask-User turns, not the one-shot handoff counters.
        expect(await attempts(HANDOFF)).assertEqual(phase1Attempts);
        expect((await resolutions(HANDOFF)).length).assertEqual(phase1Resolutions);
        const first = '要把明早的会挪到下午吗？'; // i18n-ignore: mock question
        const second = '要通知参会人吗？'; // i18n-ignore: mock question
        const firstId = await ask(session, first);
        await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
        await reply(driver, firstId, first, '好'); // i18n-ignore: mock choice
        // Only the initial turn is present at launch. The second must reach the running conversation.
        const secondId = await ask(session, second);
        expect(secondId !== firstId).assertTrue();
        await reply(driver, secondId, second, '先不'); // i18n-ignore: mock choice
        await dismissInline(driver);
        expect(await attempts(firstId)).assertEqual(1);
        expect(await attempts(secondId)).assertEqual(1);
        const totalHandoffResolutions = (await resolutions(HANDOFF)).length;
        expect((await attempts(HANDOFF)) - phase1Attempts).assertEqual(0);
        expect(totalHandoffResolutions - phase1Resolutions).assertEqual(0);
        expect(totalHandoffResolutions).assertEqual(1);
      } catch (error) {
        throw error as Error;
      }
    });
  });
}
