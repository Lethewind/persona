import { describe, it, expect } from '@ohos/hypium';
import { util } from '@kit.ArkTS';
import { calendarManager } from '@kit.CalendarKit';
import { reminderAgentManager } from '@kit.BackgroundTasksKit';
import { Wire } from '../../../main/ets/models/Wire';
import { buildCardUri, widgetRouteParams } from '../../../main/ets/core/CardRoutes';
import { parseHomeLaunchWant } from '../../../main/ets/core/HomeShortcuts';
import { MeetingEventFence, parseLockScreenState } from '../../../main/ets/core/LockScreenLiveFormState';
import { deriveMeetingLiveStateFromSchedule, parseLiveViewOpenRoute, reconcileMeetingStateAtTime } from '../../../main/ets/core/FleetLiveState';
import type { MeetingLiveScheduleEntry } from '../../../main/ets/core/FleetLiveState';
import { buildWidgetCardsSnapshot, toCardFormBindingObject } from '../../../main/ets/core/WidgetCards';
import { countdownMs, elapsedSinceMs } from '../../../main/ets/core/WidgetSnapshot';
import { nativeTestContext } from './NativeContext';
import { fixtureArgument } from './NativeTransport.test';
import { HarmonyMeetingCalendar } from '../../../main/ets/platform/NativeMeetingServices';
import { MeetingReminderQueue, MeetingReminderSystem, MeetingOccurrence, PublishedMeetingReminder } from '../../../main/ets/models/MeetingCalendarReminders';

export default function nativeMeetingServicesTests():void {
  describe('NativeMeetingServices',():void => {
    it('rolls_the_widget_and_live_view_at_the_same_epoch_without_tick_drift', 0, (): void => {
      const start = 1800000000000;
      const entries: MeetingLiveScheduleEntry[] = [
        { id: 'a', title: 'First', provider: 'Meet', startMs: start, endMs: start + 180000,
          allDay: false, autoJoinEnabled: true, isPrivate: false },
        { id: 'b', title: 'Second', provider: 'Meet', startMs: start + 90000, endMs: start + 270000,
          allDay: false, autoJoinEnabled: false, isPrivate: true }
      ];
      const cards = buildWidgetCardsSnapshot({ meetings: entries, nowMs: start - 30000 });
      const before = toCardFormBindingObject('PersonaWidgetCard', cards, '2*4', start - 1003);
      expect(before['remainingMs']).assertEqual(1003);
      expect(countdownMs(start, start + 1)).assertEqual(0);
      expect(elapsedSinceMs(start, start - 9000)).assertEqual(0);
      const first = deriveMeetingLiveStateFromSchedule(entries, true, start + 304);
      const delayed = reconcileMeetingStateAtTime(first, start + 81177, 5000);
      expect(delayed.elapsedMs).assertEqual(81177);
      expect(reconcileMeetingStateAtTime(delayed, start + 81177, 5000).elapsedMs).assertEqual(81177);
      const next = deriveMeetingLiveStateFromSchedule(entries, true, start + 90000);
      const binding = toCardFormBindingObject('TodosInteractiveWidget', cards, '2*4', start + 90000);
      expect(next.meetingId).assertEqual('b');
      expect(binding['nextMeetingId']).assertEqual(next.meetingId);
      expect(binding['nextMeetingTitle']).assertEqual('');
      expect(next.lockDetails).assertFalse();
      const fence = new MeetingEventFence();
      expect(fence.accept('owner', first.meetingId, first.startsAtMs, false, start, 1)).assertTrue();
      expect(fence.accept('owner', next.meetingId, next.startsAtMs, false, start + 90000, 2)).assertTrue();
      expect(fence.accept('owner', 'a', start, true, start + 91000, 3)).assertFalse();
      expect(fence.accept('owner', 'a', start, false, start + 92000, 4)).assertFalse();
      expect(fence.accept('owner', 'b', next.startsAtMs, false, start + 93000, 1)).assertFalse();
    });

    it('redacts_private_card_text_and_preserves_scoped_launch_actions', 0, (): void => {
      const privateText = 'Private meeting participant@example.com transcript';
      const params = Wire.payload(['locked', 'lockDetails', 'statusLabel', 'meetingLabel', 'meetingPhase', 'working', 'autoJoin'],
        [true, true, privateText, privateText, 'upcoming', 4, '1']);
      const summary = parseLockScreenState(params);
      expect(summary.redacted).assertTrue();
      expect(summary.workingCount).assertEqual(4);
      expect(summary.autoJoin).assertTrue();
      expect(summary.canApproveOnLockScreen).assertFalse();
      expect(JSON.stringify(summary).includes('Private')).assertFalse();
      const want = widgetRouteParams('AgentsPulseWidget', 'session', 'hub', 'mgr', '', 'mac', 's/1');
      expect(parseHomeLaunchWant(undefined, want)?.session).assertEqual('s/1');
      expect(parseHomeLaunchWant('ohos.want.action.home', want)?.manager).assertEqual('mgr');
      const uri = buildCardUri('liveview', Wire.payload(['dest', 'profile', 'manager', 'meetingId'], ['meetings', 'hub', 'mgr', 'b']));
      const decision = parseLiveViewOpenRoute(Wire.payload(['personaCardUri'], [uri]));
      expect(Wire.text(Wire.parse(decision.routeJson), 'meetingId')).assertEqual('b');
      expect(parseLiveViewOpenRoute(Wire.payload(['personaCardUri'], [uri + '&manager=other'])).kind).assertEqual('none');
      expect(parseHomeLaunchWant('', Wire.payload(['personaCardUri'], ['https://example.com'])) === undefined).assertTrue();
    });

    it('checks_the_OS_reminder_policy_and_the_lifecycle_of_an_isolated_calendar_occurrence',0,async ():Promise<void> => {
      if (fixtureArgument('meetingReminderFixture')!=='synthetic') throw new Error('isolated_fixture_required');
      const context=nativeTestContext(), name='Persona synthetic meeting '+util.generateRandomUUID(), manager=calendarManager.getCalendarManager(context);
      const calendar=await manager.createCalendar({name:name,type:calendarManager.CalendarType.LOCAL});
      const platform=new HarmonyMeetingCalendar(context), queue=new MeetingReminderQueue(), now=Date.now();
      const start=Math.ceil((now+20*60000)/60000)*60000, end=start+1800000;
      const event:calendarManager.Event={type:calendarManager.EventType.NORMAL,title:name,startTime:start,endTime:end};
      const prefix=String(calendar.id)+'/';
      let allow=true;
      // Reads and mutations below belong only to the test's generated calendar and its own reminder.
      const system:MeetingReminderSystem={
        calendar:async ():Promise<MeetingOccurrence[]> => (await platform.occurrences(now,now+36*3600000,calendar.id)),
        existing:async ():Promise<PublishedMeetingReminder[]> => (await platform.existing()).filter((r:PublishedMeetingReminder) => r.key.startsWith('["'+prefix)),
        publish:(item:MeetingOccurrence)=>platform.publish(item),cancel:(id:number)=>platform.cancel(id)
      };
      try {
        const id=await calendar.addEvent(event); const plan=await system.calendar();
        expect(plan.length).assertEqual(1);expect(plan[0].id).assertEqual(prefix+String(id));
        const policy=fixtureArgument('meetingReminderPolicy');
        if (policy!=='allowed' && policy!=='restricted') throw new Error('explicit_platform_policy_required');
        if (policy==='restricted') {
          let code=0;
          try { await queue.refresh(system,()=>allow,()=>'',()=>now); }
          catch (error) { code=Wire.number(error as Object as Record<string,Object>,'code'); }
          expect(code).assertEqual(1700002);expect((await system.existing()).length).assertEqual(0);
          event.id=id;event.title=name+' moved';event.startTime=start+300000;event.endTime=end+300000;await calendar.updateEvent(event);
          const updated=await system.calendar();expect(updated.length).assertEqual(1);expect(updated[0].start).assertEqual(event.startTime);
          allow=false;await queue.refresh(system,()=>allow,()=>'',()=>now);expect((await system.existing()).length).assertEqual(0);
          return;
        }
        await queue.refresh(system,()=>allow,()=>'',()=>now);
        const first=await system.existing();expect(first.length).assertEqual(1);
        const sys=await reminderAgentManager.getAllValidReminders(), initial=sys.find((r:reminderAgentManager.ReminderInfo) => r.reminderId===first[0].systemID);
        if (!initial) throw new Error('reminder_not_published');
        const stamp=(initial.reminderReq as reminderAgentManager.ReminderRequestCalendar).dateTime;
        expect(new Date(stamp.year,stamp.month-1,stamp.day,stamp.hour,stamp.minute,stamp.second || 0).getTime()).assertEqual(start-60000);
        expect(initial.reminderReq.wantAgent?.parameters?.['occurrence']).assertEqual(plan[0].key());
        event.id=id;event.title=name+' moved';event.startTime=start+300000;event.endTime=end+300000;await calendar.updateEvent(event);
        await queue.refresh(system,()=>allow,()=>'',()=>now);
        const moved=await system.existing();expect(moved.length).assertEqual(1);expect(moved[0].title).assertEqual(event.title);
        expect(moved[0].key===first[0].key).assertFalse();
        allow=false;await queue.refresh(system,()=>allow,()=>'',()=>now);expect((await system.existing()).length).assertEqual(0);
      } finally {
        try { for (const item of await system.existing()) await platform.cancel(item.systemID); }
        finally { await manager.deleteCalendar(calendar); }
      }
    });
  });
}
