import { Component, Driver, ON } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { Wire } from '../../../main/ets/models/Wire';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const LIST = 'recordings.list';
const DEMO = 'feishu:vendor_demo_0';
const ORGANIZER = 'meetings.rules.organizer.feishu';
const ROLE = 'knowledge.recording.attendance';
const ACTIONS = '/mock/meeting-actions';
const BOOKINGS = '/api/v1/meetings/bookings';

// List items can move when the calendar arrives, and rule cards are replaced after a save.
async function ready(driver: Driver, id: string, container: string = '', startAtTop: boolean = false): Promise<Component> {
  let previous = '';
  let found: Component | undefined;
  let resetTop = startAtTop;
  try {
    const target = container ? ON.id(id).within(ON.id(container)) : ON.id(id);
    // The drawer and library wrap a List; the attendance columns share the detail Scroll.
    const viewport = container === 'shell.spaces.content' || container === 'knowledge.entries'
      ? ON.type('List').within(ON.id(container)) : container === LIST ? ON.id(LIST).within(ON.id('recordings.home'))
      : container === ROLE || container === 'knowledge.recording.meta' ? ON.id('knowledge.recording.detail') : undefined;
    let swipes = 0;
    await waitForMockHubCondition(driver, id, async (): Promise<boolean> => {
      try {
        const scroller = viewport ? await driver.findComponent(viewport) : undefined;
        if (viewport && !scroller) return false;
        if (resetTop && scroller) {
          resetTop = false;
          try { await scroller.scrollToTop(4000); } catch (_) {}
        }
        const item = await driver.findComponent(target);
        if (scroller) {
          const view = await scroller.getBounds();
          const midX = Math.floor((view.left + view.right) / 2);
          const height = view.bottom - view.top;
          const midY = Math.floor((view.top + view.bottom) / 2);
          const searchStep = Math.max(120, Math.floor(height * 0.34));
          const nudgeStep = Math.max(80, Math.floor(height * 0.18));
          if (!item) {
            // Single tall ListItems can stall scrollSearch; use gentle non-flinging swipes so rows are never overshot.
            if (swipes > 0 && swipes % 8 === 0) {
              try { await scroller.scrollToTop(3000); } catch (_) {}
            } else {
              await driver.swipe(midX, midY + searchStep, midX, midY - searchStep, 1400);
            }
            swipes += 1;
            previous = '';
            return false;
          }
          const rect = await item.getBounds();
          if (rect.right <= rect.left || rect.bottom <= rect.top) {
            await driver.swipe(midX, midY + searchStep, midX, midY - searchStep, 1400);
            swipes += 1;
            previous = '';
            return false;
          }
          const y = (rect.top + rect.bottom) / 2;
          if (y >= view.bottom - 16) {
            await driver.swipe(midX, midY + nudgeStep, midX, midY - nudgeStep, 900);
            swipes += 1;
            previous = '';
            return false;
          }
          if (y <= view.top + 16) {
            await driver.swipe(midX, midY - nudgeStep, midX, midY + nudgeStep, 900);
            swipes += 1;
            previous = '';
            return false;
          }
          if (!await item.isEnabled()) return false;
          const bounds = JSON.stringify(rect);
          if (bounds === previous) {
            found = item;
            return true;
          }
          previous = bounds;
          return false;
        }
        if (!item || !await item.isEnabled()) return false;
        const rect = await item.getBounds();
        if (rect.right <= rect.left || rect.bottom <= rect.top) return false;
        found = item;
        return true;
      } catch (_) { previous = ''; }
      return false;
    }, 20000);
    if (!found) throw new Error('Component disappeared');
    return found;
  } catch (error) {
    throw new Error('Could not reach ' + id + ': ' + (error as Error).message);
  }
}

async function openRecordings(driver: Driver): Promise<void> {
  try {
    await ready(driver, 'chat.transcript');
    await (await ready(driver, 'shell.spaces')).click();
    // Phone drawer ignores taps during its slide-in animation (drawerAcceptsTap()).
    await waitForMockHubCondition(driver, 'open recordings home', async (): Promise<boolean> => {
      try {
        if ((await driver.findComponent(ON.id(LIST).within(ON.id('recordings.home')))) != null) return true;
        const entry = await driver.findComponent(ON.id('spaces.recordings').within(ON.id('shell.spaces.content')));
        if (entry && await entry.isEnabled()) await entry.click();
        return (await driver.findComponent(ON.id(LIST).within(ON.id('recordings.home')))) != null;
      } catch (_) { return false; }
    }, 15000);
    await ready(driver, 'meetings.upcoming.row.feishu:live_customer_call_0', LIST);
  } catch (error) {
    throw new Error('Opening Recordings failed: ' + (error as Error).message);
  }
}

async function verifyWrite(driver: Driver, count: number, method: string, path: string, body: string): Promise<void> {
  await waitForMockHubCondition(driver, method + ' ' + path, async (): Promise<boolean> => {
    const requests = Wire.rows(await mockHubGetJson(ACTIONS), 'requests');
    if (requests.length < count) return false;
    expect(requests.length).assertEqual(count);
    const expected = Wire.payload(['method', 'path', 'body'], [method, path, Wire.parse(body)]);
    expect(requests[count - 1]).assertDeepEquals(expected);
    return true;
  });
}

async function bookingAndRules(driver: Driver): Promise<void> {
  try {
    const book = await ready(driver, 'meetings.upcoming.book_once.' + DEMO, LIST);
    expect(await book.getText()).assertEqual('Book once');
    await book.click();
    await verifyWrite(driver, 1, 'POST', BOOKINGS, '{"provider":"feishu","event_id":"vendor_demo_0","repeat":"once"}');
    await waitForMockHubCondition(driver, 'scheduled Vendor demo', async (): Promise<boolean> => {
      const rows = Wire.rows(await mockHubGetJson(BOOKINGS), 'bookings');
      return rows.length === 1 && Wire.text(Wire.object(rows[0], 'next'), 'event_id') === 'vendor_demo_0';
    });
    const booking = Wire.rows(await mockHubGetJson(BOOKINGS), 'bookings')[0];
    const id = Wire.text(booking, 'id');
    expect(id.length > 0).assertTrue();
    // The occurrence's Cancel action requires both the booking and calendar snapshots to be current.
    await ready(driver, 'meetings.upcoming.cancel.' + DEMO, LIST);
    const cancelId = 'meetings.booking.cancel.' + id;
    await ready(driver, 'meetings.booking.row.' + id, LIST, true);
    expect(await (await ready(driver, cancelId, LIST)).getText()).assertEqual('Cancel booking');
    await captureMockHubShot(driver, 'w86_meetings_booking_light');
    await (await ready(driver, cancelId, LIST)).click();
    await verifyWrite(driver, 2, 'DELETE', BOOKINGS + '/' + id + '?repeat=once', '{}');
    await ready(driver, 'meetings.upcoming.book_once.' + DEMO, LIST);
    await ready(driver, 'meetings.booking.submit', LIST, true);
    expect((await driver.findComponent(ON.id('meetings.booking.row.' + id).within(ON.id(LIST)))) == null).assertTrue();
    expect(Wire.rows(await mockHubGetJson(BOOKINGS), 'bookings').length).assertEqual(0);

    const toggle = await ready(driver, ORGANIZER, LIST);
    expect(await toggle.isChecked()).assertFalse();
    await toggle.click();
    await verifyWrite(driver, 3, 'PUT', '/api/v1/meetings/rules',
      '{"provider":"feishu","rules":[{"kind":"organizer","on":true},{"kind":"title","on":false},' +
      '{"kind":"accepted","on":false}],"exclude_keywords":[],"include_private":false,"include_unanswered":false}');
    expect(await (await ready(driver, ORGANIZER, LIST)).isChecked()).assertTrue();
    const sets = Wire.rows(await mockHubGetJson('/api/v1/meetings/rules'), 'sets');
    expect(Wire.bool(Wire.rows(sets[0], 'rules')[0], 'on')).assertTrue();
    expect(Wire.rows(await mockHubGetJson(ACTIONS), 'requests').length).assertEqual(3);
  } catch (error) {
    throw new Error('Booking or auto-join failed: ' + (error as Error).message);
  }
}

async function joinAndOpenDetail(driver: Driver): Promise<string> {
  try {
    await (await ready(driver, 'meetings.upcoming.join.feishu:live_customer_call_0', LIST)).click();
    await verifyWrite(driver, 1, 'POST', '/api/v1/meetings/join', '{"provider":"feishu","event_id":"live_customer_call_0"}');
    await ready(driver, 'meetings.join.open_recording', LIST);
    const ids = Object.keys(Wire.object(await mockHubGetJson('/mock/meetings'), 'joins'));
    expect(ids.length).assertEqual(1);
    const join = await mockHubGetJson('/api/v1/meetings/joins/' + ids[0]);
    expect(Wire.text(join, 'state')).assertEqual('joined');
    const id = Wire.text(join, 'recording_id');
    expect(id.length > 0).assertTrue();
    // Open recording on the join card targets local capture. All Meetings opens the Hub's Knowledge detail.
    await (await ready(driver, LIST, 'recordings.home')).scrollToBottom();
    await waitForMockHubCondition(driver, 'open all meetings', async (): Promise<boolean> => {
      try {
        if ((await driver.findComponent(ON.id('knowledge.entries'))) != null) return true;
        const all = await ready(driver, 'recordings.all', LIST);
        await all.click();
        return (await driver.findComponent(ON.id('knowledge.entries'))) != null;
      } catch (_) { return false; }
    }, 15000);
    await (await ready(driver, 'knowledge.entry.recordings.' + id, 'knowledge.entries')).click();
    await ready(driver, ROLE, 'knowledge.recording.meta');
    return '/api/v1/recordings/' + id;
  } catch (error) {
    throw new Error('Opening the joined bot recording failed: ' + (error as Error).message);
  }
}

async function switchAttendance(driver: Driver, path: string): Promise<void> {
  try {
    expect(await (await ready(driver, ROLE + '.role', ROLE)).getText()).assertEqual('旁听模式'); // i18n-ignore
    const toggle = await ready(driver, ROLE + '.switch', ROLE);
    expect(await toggle.isChecked()).assertFalse();
    await toggle.click();
    await verifyWrite(driver, 2, 'PUT', path + '/attendance', '{"attendance":"participant"}');
    expect(await (await ready(driver, ROLE + '.switch', ROLE)).isChecked()).assertTrue();
    expect(await (await ready(driver, ROLE + '.role', ROLE)).getText()).assertEqual('参会模式'); // i18n-ignore
    expect(Wire.text(await mockHubGetJson(path + '/live?parts=room'), 'attendance')).assertEqual('participant');
    await captureMockHubShot(driver, 'w86_meetings_bot_switch_dark');

    await mockHubGetJson(ACTIONS + '?attendance=refuse');
    await (await ready(driver, ROLE + '.switch', ROLE)).click();
    await verifyWrite(driver, 3, 'PUT', path + '/attendance', '{"attendance":"listener"}');
    const error = await ready(driver, ROLE + '.error', ROLE);
    expect((await error.getText()).includes('切换参会/旁听失败')).assertTrue(); // i18n-ignore
    expect(await (await ready(driver, ROLE + '.role', ROLE)).getText()).assertEqual('参会模式'); // i18n-ignore
    expect((await driver.findComponent(ON.id(ROLE + '.switch').within(ON.id(ROLE)))) == null).assertTrue();
    expect(Wire.text(await mockHubGetJson(path + '/live?parts=room'), 'attendance')).assertEqual('participant');
    expect(Wire.rows(await mockHubGetJson(ACTIONS), 'requests').length).assertEqual(3);
  } catch (error) {
    throw new Error('Live attendance failed: ' + (error as Error).message);
  }
}

export default function meetingsAutoJoinBotE2ETests(): void {
  describe('MeetingsAutoJoinBotE2E', (): void => {
    it('books_an_occurrence_and_saves_auto_join_rules', 0, async (): Promise<void> => {
      try {
        await mockHubReset();
        const driver = Driver.create();
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await openRecordings(driver);
        await bookingAndRules(driver);
      } finally {
        await mockHubReset();
      }
    });

    it('joins_a_live_meeting_and_rolls_back_a_refused_bot_switch', 0, async (): Promise<void> => {
      try {
        await mockHubReset();
        const driver = Driver.create();
        await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
        await openRecordings(driver);
        await switchAttendance(driver, await joinAndOpenDetail(driver));
      } finally {
        await mockHubReset();
      }
    });
  });
}
