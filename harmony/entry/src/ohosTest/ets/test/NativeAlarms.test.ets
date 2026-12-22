import { describe, it, expect } from '@ohos/hypium';
import { util } from '@kit.ArkTS';
import { reminderAgentManager } from '@kit.BackgroundTasksKit';
import { PhoneAlarm, nativeAlarmPlan, nativeAlarmRows, cancelNativeAlarm, phoneAlarmGranted } from '../../../main/ets/platform/NativePhoneAlarms';
import { Wire } from '../../../main/ets/models/Wire';
import { parseAndValidateBackupManifestForRestore, sanitizeBackupManifestForExport } from '../../../main/ets/core/BackupMigrationPolicy';
import { buildPushKitDiagnosticsSnapshot } from '../../../main/ets/core/PushKitDiagnostics';
import { PUSH_TOKEN_MAX_RETRIES, pushTokenRetryDelayMs } from '../../../main/ets/core/PushNotificationPolicy';
import {
  WIDGET_REFRESH_WORK_ID, WORK_SCHEDULER_ABILITY_NAME, defaultWorkSchedulerHealth, isWidgetRefreshWork,
  recordWorkSchedulerOutcome, shouldBackOffWork, workRefreshConstraints
} from '../../../main/ets/core/WorkSchedulerPolicy';
import { type HealthSyncCursor, nextHealthSyncBatch } from '../../../main/ets/core/HealthKitBridge';
import { type HealthSnapshotBacking, type HealthWatchedTypeSnapshot, nativeHealthSync } from '../../../main/ets/platform/NativeHealthSync';
import { nativeTestContext } from './NativeContext';
import { fixtureArgument } from './NativeTransport.test';

export default function nativeAlarmsTests():void {
  // No alarm entitlement, paired Hub, or personal health data is needed for these API 26 cases.
  describe('NativeBackgroundRuntime', (): void => {
    it('migrates_only_known_settings_and_rejects_truncated_or_newer_backups', 0, (): void => {
      const stores: Record<string, Record<string, Object>> = {};
      stores['persona_dictation'] = Wire.payload(['choice', 'lastLocale', 'transcript'], ['auto', 'private', 'private']);
      const backup = sanitizeBackupManifestForExport(stores, 100, 10);
      expect(backup.exportedKeys).assertEqual(1);
      expect(backup.json.includes('private')).assertFalse();
      const restored = parseAndValidateBackupManifestForRestore(backup.json, 11, 101, 10);
      expect(restored.ok).assertTrue();
      expect(restored.entries['persona_dictation']['choice']).assertEqual('auto');
      expect(parseAndValidateBackupManifestForRestore(backup.json.slice(0, -1), 11).ok).assertFalse();
      expect(parseAndValidateBackupManifestForRestore(backup.json, 9).ok).assertFalse();
    });
    it('caps_push_retry_jitter_and_suppresses_private_diagnostics', 0, (): void => {
      expect(pushTokenRetryDelayMs(0, 0)).assertEqual(500);
      expect(pushTokenRetryDelayMs(1, 1)).assertEqual(2000);
      expect(pushTokenRetryDelayMs(PUSH_TOKEN_MAX_RETRIES, 1)).assertEqual(0);
      const token = 'me@example.com';
      const snapshot = buildPushKitDiagnosticsSnapshot({ token: token, registered: false, status: token });
      expect(snapshot.maskedToken).assertEqual('[redacted]');
      expect(JSON.stringify(snapshot).includes(token)).assertFalse();
    });
    it('respects_work_ownership_power_gates_and_failure_backoff', 0, (): void => {
      expect(isWidgetRefreshWork(WIDGET_REFRESH_WORK_ID, WORK_SCHEDULER_ABILITY_NAME)).assertTrue();
      expect(isWidgetRefreshWork(WIDGET_REFRESH_WORK_ID, 'Other')).assertFalse();
      const constraints = workRefreshConstraints(true, false);
      expect(constraints.chargingOnly && constraints.wifiOnly && constraints.idleOnly).assertTrue();
      const failed = recordWorkSchedulerOutcome(defaultWorkSchedulerHealth(), { nowMs: 100, ok: false });
      expect(shouldBackOffWork(failed, 101)).assertTrue();
      expect(shouldBackOffWork(failed, 100 + 3600000)).assertFalse();
    });
    it('keeps_the_health_cursor_behind_durable_delivery', 0, async (): Promise<void> => {
      const cursor: HealthSyncCursor = { id: 'b', endMs: 10 };
      const samples: HealthSyncCursor[] = [
        { id: 'a', endMs: 9 }, cursor, { id: 'c', endMs: 10 }, { id: 'c', endMs: 10 }, { id: 'd', endMs: 11 }
      ];
      const page = nextHealthSyncBatch(samples, cursor, 11, 1);
      expect(page.length).assertEqual(1);
      expect(page[0].id).assertEqual('c');
      let row = '';
      let offline = true;
      const backing: HealthSnapshotBacking = {
        get: async (_key: string): Promise<string> => row,
        put: async (_key: string, value: string): Promise<void> => {
          if (offline) throw new Error('storage_unavailable');
          row = value;
        },
        remove: async (_key: string): Promise<void> => { row = ''; }
      };
      const batch: HealthWatchedTypeSnapshot = {
        type: 'hr', asOfMs: 11, samples: [{ id: page[0].id, endMs: page[0].endMs, json: Wire.payload(['value'], [1]) }]
      };
      const save = (): Promise<boolean> => nativeHealthSync.saveWatchedSampleSnapshot(backing, 'hr', batch, 'fixture');
      expect(await save()).assertFalse();
      expect(row).assertEqual('');
      offline = false;
      expect(await save()).assertTrue();
      expect(await save()).assertFalse();
      const saved = await nativeHealthSync.loadWatchedSampleSnapshot(backing, 'hr', 'fixture');
      expect(saved?.cursor?.id).assertEqual('c');
    });
  });
  describe('NativePersonaAlarms',():void=>{
    it('reads_a_real_isolated_timer_and_alarm_or_the_exact_OS_publish_refusal_then_restores_the_native_set',0,async():Promise<void>=>{
      if (fixtureArgument('alarmFixture')!=='synthetic') throw new Error('isolated_fixture_required');
      const context=nativeTestContext();
      if (!context.abilityInfo.bundleName.endsWith('.visualqa')) throw new Error('isolated_bundle_required');
      const label='Persona QA '+util.generateRandomUUID();
      const before=(await reminderAgentManager.getAllValidReminders()).map((r:reminderAgentManager.ReminderInfo)=>r.reminderId).sort();
      const observed=fixtureArgument('alarmPolicy');
      if (!['allowed','quota','notifications-off'].includes(observed)) throw new Error('explicit_platform_policy_required');
      const granted=await phoneAlarmGranted();expect(granted).assertEqual(observed!=='notifications-off');
      const idTag=(row:PhoneAlarm):boolean=>row.label===label+' timer' || row.label===label+' alarm';
      try {
        const timer=await nativeAlarmPlan(context,'phone_timer_start',Wire.payload(['seconds','label'],[3600,label+' timer']));
        let denied=false;try {await timer.execute(()=>false);} catch (_) {denied=true;}
        expect(denied).assertTrue();expect((await nativeAlarmRows()).some(idTag)).assertFalse();
        if (observed==='notifications-off') {
          let error='';try {await timer.execute(()=>true);} catch (e) {error=(e as Error).message;}
          expect(error).assertEqual('notifications_denied');return;
        }
        if (observed==='quota') {
          let code=0;try {await timer.execute(()=>true);} catch (e) {code=Wire.number(e as Object as Record<string,Object>,'code');}
          expect(code).assertEqual(1700002);return;
        }
        const made=await timer.execute(()=>true);
        const later=new Date(Date.now()+2*3600000).toISOString();
        const plan=await nativeAlarmPlan(context,'phone_alarm_create',Wire.payload(['time','label'],[later,label+' alarm']));
        const clock=await plan.execute(()=>true);
        const rows=(await nativeAlarmRows()).filter(idTag);
        expect(rows.length).assertEqual(2);
        const storedTimer=rows.find((row:PhoneAlarm)=>row.id===Wire.text(made,'id'));
        const storedClock=rows.find((row:PhoneAlarm)=>row.id===Wire.text(clock,'id'));
        if (!storedTimer || !storedClock) throw new Error('native_alarm_identity_mismatch');
        expect(storedTimer.kind).assertEqual('timer');expect(storedTimer.seconds).assertEqual(3600);
        expect(storedClock.kind).assertEqual('alarm');expect(Math.abs(Date.parse(storedClock.time)-Date.parse(later))<1000).assertTrue();
        const remove=await nativeAlarmPlan(context,'phone_alarm_cancel',Wire.payload(['id'],[storedTimer.id]));
        let cancelled=false;try {await remove.execute(()=>false);} catch (_) {cancelled=true;}
        expect(cancelled).assertTrue();expect((await nativeAlarmRows()).filter(idTag).length).assertEqual(2);
        await remove.execute(()=>true);expect((await nativeAlarmRows()).filter(idTag).length).assertEqual(1);
      } finally {
        for (const row of (await nativeAlarmRows()).filter(idTag)) await cancelNativeAlarm(row,()=>true);
        const after=(await reminderAgentManager.getAllValidReminders()).map((r:reminderAgentManager.ReminderInfo)=>r.reminderId).sort();
        expect(JSON.stringify(after)).assertEqual(JSON.stringify(before));
      }
    });
  });
}
