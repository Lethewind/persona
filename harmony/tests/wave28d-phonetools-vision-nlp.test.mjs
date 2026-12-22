import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import {
  makeClient,
  native,
  permission,
  waitFor
} from './support/device-runtime.mjs';
import { testFixture } from './support/test-resources.mjs';

const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
const { resetPausedTimersMemory } = await import('../entry/src/main/ets/platform/NativePhoneAlarms.ets');
const {
  prepareCalendarWrite,
  openNativeCalendarEventEditPage
} = await import('../entry/src/main/ets/platform/NativePhoneWrites.ets');
const { nativeHealthSync } = await import('../entry/src/main/ets/platform/NativeHealthSync.ets');
const { resetCachedPersonaDataSourceId } = await import('../entry/src/main/ets/platform/NativePhoneToolsExtended.ets');
const { documentScanBridge } = await import('../entry/src/main/ets/platform/NativeVisionTools.ets');
const { NativeNlpEntities } = await import('../entry/src/main/ets/platform/NativeNlpEntities.ets');
const { clipboardOfferWatcher } = await import('../entry/src/main/ets/platform/NativeClipboardOffer.ets');
const {
  buildPhoneToolsCatalog,
  chunkTimeWindows,
  isAllowedPhotoOrVisionUri,
  simplifyRoutePolyline,
  validateHealthWriteSample,
  computeWorkoutSplits,
  computeWorkoutHeartRates,
  sanitizeHubHost
} = await import('../entry/src/main/ets/core/PhoneToolsCatalog.ts');
const {
  parseMapsToolResult,
  formatRouteDistance,
  formatRouteDuration,
  projectRoutePolylineToViewport
} = await import('../entry/src/main/ets/core/MapsRoutePresenter.ts');
const {
  extractFallbackEntities,
  buildTodoPrefillFromEntities
} = await import('../entry/src/main/ets/core/NlpEntityFallback.ts');
const {
  selectClipboardTarget,
  shouldOfferClipboard,
  clipboardPatternSummaryKey
} = await import('../entry/src/main/ets/core/ClipboardOffer.ts');

const createDevice = testFixture(DeviceFeatures, (device) => device.background());

function makeContext() {
  return {
    abilityInfo: { bundleName: 'com.example.persona.harmony', name: 'EntryAbility' },
    async startAbility(want) {
      native.startedAbilities.push(want);
    }
  };
}

function makeMemoryBacking() {
  const map = new Map();
  return {
    map,
    async get(key) { return map.get(key) || ''; },
    async put(key, value) { map.set(key, value); },
    async remove(key) { map.delete(key); }
  };
}

async function bindFullDevice() {
  native.reset();
  native.enableAllCapabilities();
  native.alarmAllowed = true;
  native.setPermission(permission.photosRead, 'granted');
  resetPausedTimersMemory();
  nativeHealthSync.resetMemoryCache();
  resetCachedPersonaDataSourceId();
  const fixture = makeClient();
  const backing = makeMemoryBacking();
  const confirmations = [];
  const context = makeContext();
  const device = createDevice();
  device.setHealthSnapshotStore(backing);
  device.bind(fixture.model, context, (title, message, approve, deny) => {
    confirmations.push({ title, message, approve, deny });
  });
  await device.sync();
  const callTool = async (id, name, args = {}, autoApprove = false) => {
    const beforeConfirms = confirmations.length;
    fixture.state.deviceEvent(JSON.stringify({ type: 'tool_call', call_id: id, name, args }));
    if (autoApprove) {
      await waitFor(() => confirmations.length > beforeConfirms);
      confirmations[confirmations.length - 1].approve();
    }
    await waitFor(() => fixture.state.transport.sent.some((f) => f.type === 'tool_result' && f.call_id === id));
    const frame = fixture.state.transport.sent.filter((f) => f.type === 'tool_result' && f.call_id === id).at(-1);
    return {
      frame,
      json: () => JSON.parse(frame.content[0].text)
    };
  };
  return { device, fixture, confirmations, context, backing, callTool };
}

test('PhoneToolsCatalog registers all 41 phone_* MCP tools with valid JSON schemas', async () => {
  const catalog = buildPhoneToolsCatalog();
  assert.ok(catalog.length >= 34, `expected 34+ tools, got ${catalog.length}`);
  assert.equal(catalog.length, 41);
  const names = new Set(catalog.map((t) => t.name));
  assert.equal(names.size, catalog.length, 'every tool name must be unique');

  const requiredTools = [
    'phone_device_info',
    'phone_alarms_list', 'phone_alarm_create', 'phone_timer_start', 'phone_alarm_cancel', 'phone_alarm_pause', 'phone_alarm_resume',
    'phone_contacts_search', 'phone_contacts_create', 'phone_contacts_update',
    'phone_calendar_events', 'phone_calendar_create_event', 'phone_calendar_update_event', 'phone_calendar_delete_event',
    'phone_location_search', 'phone_location_current',
    'phone_clipboard_get', 'phone_clipboard_set',
    'phone_health_summary', 'phone_health_write_sample', 'phone_health_types', 'phone_health_samples',
    'phone_health_sources', 'phone_health_request_access', 'phone_health_watch',
    'phone_workouts_recent', 'phone_workout_detail',
    'phone_photos_recent', 'phone_photo_get',
    'phone_maps_search_nearby', 'phone_maps_navigate', 'phone_maps_route',
    'phone_notify',
    'phone_media_play', 'phone_media_control', 'phone_media_open', 'phone_music_snapshot',
    'phone_call_start', 'phone_messages_compose',
    'phone_vision_ocr', 'phone_document_scan'
  ];
  for (const name of requiredTools) {
    assert.ok(names.has(name), `missing tool ${name}`);
  }
  for (const spec of catalog) {
    assert.equal(spec.inputSchema.type, 'object', `${spec.name} schema must be object`);
    assert.equal(spec.inputSchema.additionalProperties, false, `${spec.name} must forbid extra properties`);
    assert.ok(spec.description.length > 20, `${spec.name} needs a clear description`);
  }

  const { device, fixture } = await bindFullDevice();
  const reg = fixture.state.transport.sent.filter((f) => f.type === 'register_phone').at(-1);
  assert.equal(reg.tools.length, 41);
  assert.equal(device.toolCount, 41);
});

test('phone_device_info includes build metadata and sanitized runtime hub diagnostics', async () => {
  const { callTool } = await bindFullDevice();
  const res = await callTool('dev-info', 'phone_device_info', {});
  assert.equal(res.frame.is_error, false);
  const body = res.json();
  assert.equal(body.app_channel, 'debug');
  assert.equal(body.build.bundle_id, 'com.example.persona.harmony');
  assert.equal(body.build.configuration, 'debug');
  assert.equal(body.runtime.hub_host, 'hub.example.com:8443');
  assert.ok(!JSON.stringify(body).includes('secret-must-not-leak'), 'hub token must never leak into device info');
  assert.equal(body.runtime.hub_connection, 'connected');
  assert.ok(typeof body.runtime.launched_at === 'string' && body.runtime.launched_at.length > 10);
  assert.equal(sanitizeHubHost('https://user:pass@hub.example.com:8443/path?token=abc'), 'hub.example.com:8443');
});

test('Health & Workouts tools cover summary, locked snapshot cache, writes, types, samples, sources, watch, and workouts', async () => {
  const { device, callTool, confirmations, backing, context } = await bindFullDevice();
  const now = Date.now();
  const oneHourAgo = now - 3600000;
  native.healthSamples = [
    {
      dataType: { id: 1001 },
      dataSourceId: 'com.huawei.health',
      startTime: oneHourAgo,
      endTime: now,
      fields: { step: 4200, distance: 3100, calorie: 215000 }
    },
    {
      dataType: { id: 1002 },
      dataSourceId: 'com.huawei.watch',
      startTime: oneHourAgo,
      endTime: now,
      fields: { bpm: 72 }
    },
    {
      dataType: { id: 1003 },
      dataSourceId: 'com.huawei.watch',
      startTime: oneHourAgo,
      endTime: now,
      fields: { restBpm: 58 }
    }
  ];
  native.healthSleep = [
    {
      dataType: { id: 3001 },
      dataSourceId: 'com.huawei.watch',
      startTime: now - 8 * 3600000,
      endTime: now - 3600000,
      summaries: { fallAsleepTime: now - 8 * 3600000, wakeupTime: now - 3600000, duration: 25200 }
    }
  ];
  native.healthWorkouts = [
    {
      exerciseType: { id: 258 },
      dataSourceId: 'com.huawei.health',
      startTime: now - 3600000,
      endTime: now - 1800000,
      duration: 1800000,
      summaries: {
        distance: { totalDistance: 5000 },
        calorie: { totalCalories: 320000 },
        altitude: { totalAscent: 45 },
        exerciseHeartRate: { avg: 152, max: 174, min: 120 }
      },
      details: {
        distance: [
          { startTime: now - 3600000, endTime: now - 3240000, distance: 1000 },
          { startTime: now - 3240000, endTime: now - 2880000, distance: 1000 },
          { startTime: now - 2880000, endTime: now - 2520000, distance: 1000 }
        ],
        hr: [
          { startTime: now - 3600000, bpm: 140 },
          { startTime: now - 3540000, bpm: 155 }
        ]
      }
    }
  ];

  // 1. Live summary populates locked-phone snapshot in LocalStore backing (verifying cal->kcal /1000, bpm, restBpm, sleep duration s->h)
  const summaryRes = await callTool('h-sum-live', 'phone_health_summary', {
    metrics: ['steps', 'active_energy', 'heart_rate', 'resting_heart_rate', 'sleep'],
    days: 7
  });
  assert.equal(summaryRes.frame.is_error, false);
  const summary = summaryRes.json();
  assert.equal(summary.source, 'live');
  assert.equal(summary.data[0].steps, 4200);
  assert.equal(summary.data[0].active_energy, 215);
  assert.equal(summary.data[0].heart_rate.average, 72);
  assert.equal(summary.data[0].resting_heart_rate, 58);
  assert.equal(summary.data[0].sleep, 7);
  assert.ok(backing.map.has('health:snapshot:hub:personal:summary'), 'summary snapshot must be scoped and persisted to LocalStore');

  // Verify partial subsequent read merges rather than clobbering existing cached metrics
  const stepsOnly = await callTool('h-sum-steps', 'phone_health_summary', { metrics: ['steps'], days: 7 });
  assert.equal(stepsOnly.frame.is_error, false);

  // 2. Locked phone serves merged cached snapshot even while backgrounded (preserving heart_rate too!)
  device.setDeviceLockedForTest(true);
  await device.background();
  const lockedRes = await callTool('h-sum-locked', 'phone_health_summary', { metrics: ['steps', 'heart_rate'], days: 7 });
  assert.equal(lockedRes.frame.is_error, false);
  const locked = lockedRes.json();
  assert.equal(locked.source, 'snapshot');
  assert.ok(locked.as_of);
  assert.equal(locked.data[0].steps, 4200);
  assert.equal(locked.data[0].heart_rate.average, 72);
  assert.equal(locked.data[0].partial, true);

  // Locked with no snapshot fails with device_locked
  backing.map.clear();
  nativeHealthSync.resetMemoryCache();
  const lockedEmpty = await callTool('h-sum-empty', 'phone_health_summary', { metrics: ['steps'], days: 7 });
  assert.equal(lockedEmpty.frame.is_error, true);
  assert.match(lockedEmpty.frame.content[0].text, /device_locked/);

  // Return to foreground unlocked
  device.setDeviceLockedForTest(false);
  await device.foreground();

  // 3. Health write sample requires confirmation + validates input
  const badWrite = await callTool('h-write-bad', 'phone_health_write_sample', {
    metric: 'steps', value: 12.5, start: new Date(now - 60000).toISOString()
  });
  assert.equal(badWrite.frame.is_error, true);
  assert.equal(confirmations.length, 0);

  const writeRes = await callTool('h-write-ok', 'phone_health_write_sample', {
    metric: 'active_energy', value: 250, start: new Date(now - 60000).toISOString()
  }, true);
  assert.equal(writeRes.frame.is_error, false);
  assert.equal(writeRes.json().saved, true);
  assert.equal(writeRes.json().value, 250);
  assert.equal(native.healthSaved.length, 1);
  assert.equal(native.healthSaved[0].fields.calorie, 250000, 'active_energy kcal must convert *1000 to small calories');
  assert.equal(native.healthSaved[0].dataSourceId, 'ds-1', 'must resolve real HealthStore dataSourceId via insertDataSource');

  const sleepWrite = await callTool('h-write-sleep', 'phone_health_write_sample', {
    metric: 'sleep', start: new Date(now - 7 * 3600000).toISOString(), end: new Date(now - 3600000).toISOString()
  }, true);
  assert.equal(sleepWrite.frame.is_error, false);
  assert.equal(native.healthSaved[1].summaries.duration, 21600, 'sleep duration must be stored in seconds');
  assert.ok(native.healthSaved[1].summaries.fallAsleepTime < native.healthSaved[1].summaries.wakeupTime);

  // Unsupported metrics (resting_energy, protein, etc.) are honestly rejected
  const unsupportedMetric = await callTool('h-sum-unsup', 'phone_health_summary', { metrics: ['protein'], days: 7 });
  assert.equal(unsupportedMetric.frame.is_error, true);

  // 31-day chunking across 90-day workout and sleep queries never throws HealthStore span error
  native.healthReadRequests.length = 0;
  const workouts90 = await callTool('w-recent-90', 'phone_workouts_recent', { activity: 'running', days: 90 });
  assert.equal(workouts90.frame.is_error, false);
  assert.ok(native.healthReadRequests.filter((r) => 'exerciseType' in r).length >= 3, '90-day workout read must chunk <=31 days');
  assert.ok(native.healthReadRequests.every((r) => !('exerciseType' in r) || (r.endTime - r.startTime) <= 31 * 86400000));

  // 4. Types, samples, sources, request_access, watch
  const typesRes = await callTool('h-types', 'phone_health_types', { kind: 'quantity' });
  assert.equal(typesRes.frame.is_error, false);
  assert.ok(typesRes.json().types.some((t) => t.type === 'heart_rate' && t.access === 'granted'));

  const watchRes = await callTool('h-watch', 'phone_health_watch', { types: ['heart_rate'] });
  assert.equal(watchRes.frame.is_error, false);
  assert.deepEqual(watchRes.json().watched, ['heart_rate']);

  const samplesRes = await callTool('h-samples', 'phone_health_samples', { type: 'heart_rate', limit: 10 });
  assert.equal(samplesRes.frame.is_error, false);
  assert.equal(samplesRes.json().source, 'live');
  assert.equal(samplesRes.json().samples[0].value, 72);

  // Locked samples + sources serve from watched snapshot
  device.setDeviceLockedForTest(true);
  const lockedSamples = await callTool('h-samples-locked', 'phone_health_samples', { type: 'heart_rate', limit: 10 });
  assert.equal(lockedSamples.json().source, 'snapshot');
  assert.equal(lockedSamples.json().samples.length, 1);
  const lockedSources = await callTool('h-sources-locked', 'phone_health_sources', {});
  assert.equal(lockedSources.json().source, 'snapshot');
  assert.equal(lockedSources.json().sources[0].bundle_id, 'com.huawei.watch');
  device.setDeviceLockedForTest(false);

  const reqAccess = await callTool('h-req', 'phone_health_request_access', { types: ['heart_rate', 'workout'] });
  assert.equal(reqAccess.frame.is_error, false);
  assert.equal(reqAccess.json().asked, true);

  // Stop watching removes snapshot
  const unwatch = await callTool('h-unwatch', 'phone_health_watch', { types: ['heart_rate'], stop: true });
  assert.deepEqual(unwatch.json().watched, []);

  // 5. Workouts recent + detail (verifies calorie /1000, exerciseHeartRate {avg,max}, altitude.totalAscent, and withDetails: true)
  const workoutsRes = await callTool('w-recent', 'phone_workouts_recent', { activity: 'running', days: 30 });
  assert.equal(workoutsRes.frame.is_error, false);
  const workouts = workoutsRes.json().workouts;
  assert.equal(workouts.length, 1);
  assert.equal(workouts[0].activity, 'Running');
  assert.equal(workouts[0].distance, 5000);
  assert.equal(workouts[0].energy, 320);
  assert.equal(workouts[0].elevation_gain, 45);
  assert.equal(workouts[0].heart_rate_avg, 152);
  assert.equal(workouts[0].heart_rate_max, 174);
  assert.equal(workouts[0].pace, 360);

  native.healthReadRequests.length = 0;
  const detailRes = await callTool('w-detail', 'phone_workout_detail', { id: workouts[0].id });
  assert.equal(detailRes.frame.is_error, false);
  const detailReq = native.healthReadRequests.find((r) => 'exerciseType' in r);
  assert.equal(detailReq.readOptions?.withDetails, true, 'workout detail must pass readOptions: { withDetails: true }');
  assert.ok((detailReq.endTime - detailReq.startTime) < 86400000, 'workout detail must decode tight window from workout id');
  const detail = detailRes.json();
  assert.equal(detail.splits.length, 3);
  assert.equal(detail.splits[0].km, 1);
  assert.equal(detail.splits[0].seconds, 360);
  assert.equal(detail.heart_rate.length, 2);
  assert.equal(detail.heart_rate[0].bpm, 140);
  assert.equal(chunkTimeWindows(0, 95 * 86400000, 30).length, 4);

  // 6. Auto Workout Reports toggle persistence
  assert.equal(await nativeHealthSync.isAutoWorkoutReportsEnabled(context, 'hub:personal'), false);
  assert.equal(await nativeHealthSync.setAutoWorkoutReportsEnabled(context, 'hub:personal', true), true);
  assert.equal(await nativeHealthSync.isAutoWorkoutReportsEnabled(context, 'hub:personal'), true);

  // Direct pure helper assertions
  assert.throws(() => validateHealthWriteSample({ metric: 'sleep', start: '2026-12-01T10:00:00Z' }, Date.parse('2026-12-01T12:00:00Z')), /sleep needs an end/);
  assert.equal(computeWorkoutSplits([{ startMs: 0, endMs: 300000, meters: 1000 }], 0, 300000).length, 1);
  assert.equal(computeWorkoutHeartRates([{ timestampMs: 1000, bpm: 150 }, { timestampMs: 20000, bpm: 160 }], 0, 120000)[0].bpm, 155);
});

test('Photos, Maps + RouteCard presenter, Notifications, Media, Calls & Messages handlers execute safely', async () => {
  const { callTool, confirmations } = await bindFullDevice();

  // Photos
  native.photosAssets = [
    { uri: 'file://media/Photo/1/IMG_001.jpg', photoType: 1, displayName: 'IMG_001.jpg', date_added: 1790000000, width: 1600, height: 1200, is_favorite: true },
    { uri: 'file://media/Photo/2/Screenshot_002.png', photoType: 1, displayName: 'Screenshot_002.png', date_added: 1790001000, width: 1080, height: 2400, is_favorite: false }
  ];
  const recentPhotos = await callTool('ph-recent', 'phone_photos_recent', { screenshots_only: true, limit: 10 });
  assert.equal(recentPhotos.frame.is_error, false);
  assert.equal(recentPhotos.json().count, 1);
  assert.equal(recentPhotos.json().assets[0].subtypes[0], 'screenshot');

  const photoGet = await callTool('ph-get', 'phone_photo_get', { id: 'file://media/Photo/1/IMG_001.jpg', max_size: 1024 });
  assert.equal(photoGet.frame.is_error, false);
  assert.equal(photoGet.frame.content.length, 2);
  assert.equal(photoGet.frame.content[1].type, 'image');
  assert.equal(photoGet.frame.content[1].mime_type, 'image/jpeg');
  assert.ok(photoGet.frame.content[1].data.length > 0);

  // Maps
  native.mapsSites = [
    { name: 'Quiet Cafe', formatAddress: '100 Main St', location: { latitude: 31.2305, longitude: 121.4737 }, distance: 220, poi: { poiTypes: ['CAFE'], phone: '555-0100' } }
  ];
  native.mapsRoutes = [
    {
      steps: [{ distance: 1250, duration: 900, endAddress: 'Quiet Cafe' }],
      overviewPolyline: [
        { latitude: 31.2200, longitude: 121.4600 },
        { latitude: 31.2250, longitude: 121.4660 },
        { latitude: 31.2305, longitude: 121.4737 }
      ]
    }
  ];
  const nearby = await callTool('m-nearby', 'phone_maps_search_nearby', { query: 'cafe', latitude: 31.23, longitude: 121.47 });
  assert.equal(nearby.frame.is_error, false);
  assert.equal(nearby.json().places[0].name, 'Quiet Cafe');

  const route = await callTool('m-route', 'phone_maps_route', {
    latitude: 31.2305, longitude: 121.4737, from_latitude: 31.22, from_longitude: 121.46, mode: 'walking', name: 'Quiet Cafe'
  });
  assert.equal(route.frame.is_error, false);
  const routeJson = route.json();
  assert.equal(routeJson.distance_meters, 1250);
  assert.equal(routeJson.expected_seconds, 900);
  assert.equal(routeJson.line.length, 3);

  // MapsRoutePresenter parses route result & projects canvas points cleanly
  const card = parseMapsToolResult('m-route', 'mcp__persona__phone_maps_route', route.frame.content[0].text, false);
  assert.ok(card);
  assert.equal(card.kind, 'route');
  assert.equal(card.mode, 'walking');
  assert.equal(formatRouteDistance(card.distanceMeters), '1.3 km');
  assert.equal(formatRouteDuration(card.expectedSeconds), '15 min');
  const projected = projectRoutePolylineToViewport(card.line, card.places, 300, 112);
  assert.equal(projected.line.length, 3);
  assert.equal(projected.pins.length, 1);

  // Polyline simplification bounds 120 points to <= 48
  const dense = Array.from({ length: 120 }, (_, i) => ({
    latitude: 31.2 + i * 0.001 + Math.sin(i * 0.3) * 0.0004,
    longitude: 121.4 + i * 0.001
  }));
  const simplified = simplifyRoutePolyline(dense, 48);
  assert.ok(simplified.length <= 48 && simplified.length >= 2);

  const nav = await callTool('m-nav', 'phone_maps_navigate', { latitude: 31.2305, longitude: 121.4737, name: 'Quiet Cafe', mode: 'walking' });
  assert.equal(nav.frame.is_error, false);
  assert.equal(nav.json().opened, 'maps');
  assert.equal(native.mapsOpened.length, 1);

  // Notifications
  const notifyNow = await callTool('n-now', 'phone_notify', { title: 'Build done', body: 'All checks passed', url: 'persona://open' });
  assert.equal(notifyNow.frame.is_error, false);
  assert.equal(notifyNow.json().scheduled, true);
  assert.equal(native.notificationsPublished.length, 1);

  const notifyLater = await callTool('n-later', 'phone_notify', { title: 'Stand up', body: 'Stretch break', delay_seconds: 60 });
  assert.equal(notifyLater.frame.is_error, false);
  assert.equal(notifyLater.json().delay_seconds, 60);

  // Media
  const mediaPause = await callTool('med-pause', 'phone_media_control', { action: 'pause' });
  assert.equal(mediaPause.frame.is_error, false);
  assert.equal(mediaPause.json().playback, 'paused');
  assert.equal(native.avCommands[0].command, 'pause');

  const mediaOpen = await callTool('med-open', 'phone_media_open', { service: 'spotify', query: 'ambient focus' });
  assert.equal(mediaOpen.frame.is_error, false);
  assert.match(mediaOpen.json().url, /open\.spotify\.com\/search\/ambient%20focus/);

  const mediaSnap = await callTool('med-snap', 'phone_music_snapshot', {});
  assert.equal(mediaSnap.frame.is_error, false);
  assert.equal(mediaSnap.json().now_playing.title, 'Synthetic Track');

  const mediaPlay = await callTool('med-play', 'phone_media_play', { query: 'Synthetic Track', kind: 'song' });
  assert.equal(mediaPlay.frame.is_error, false);
  assert.equal(mediaPlay.json().playback, 'playing');

  // Calls (MUST require confirmation!)
  const confirmStart = confirmations.length;
  const callStart = await callTool('c-1', 'phone_call_start', { number: '+1 555-0199', name: 'Ada Example' }, true);
  assert.equal(confirmations.length, confirmStart + 1);
  assert.equal(callStart.frame.is_error, false);
  assert.equal(callStart.json().handed_to_system, true);
  assert.deepEqual(native.callsMade, ['+15550199']);

  // Messages (MUST require confirmation & never silent send!)
  const msgStart = confirmations.length;
  const msgRes = await callTool('msg-1', 'phone_messages_compose', { recipients: ['+1 555-0199'], body: 'Running 5 min late' }, true);
  assert.equal(confirmations.length, msgStart + 1);
  assert.equal(msgRes.frame.is_error, false);
  assert.equal(msgRes.json().result, 'opened_composer');
  assert.ok(native.startedAbilities.some((w) => w.bundleName === 'com.ohos.mms'));
});

test('phone_alarm_pause and phone_alarm_resume cleanly pause, list, resume, and cancel Persona timers', async () => {
  const { callTool } = await bindFullDevice();
  const started = await callTool('t-start', 'phone_timer_start', { seconds: 120, label: 'Tea timer' }, true);
  assert.equal(started.frame.is_error, false);
  const timerId = started.json().id;

  const paused = await callTool('t-pause', 'phone_alarm_pause', { id: timerId });
  assert.equal(paused.frame.is_error, false);
  assert.equal(paused.json().state, 'paused');
  assert.ok(paused.json().remaining_seconds >= 1);

  const listedPaused = await callTool('t-list-p', 'phone_alarms_list', {});
  assert.equal(listedPaused.json().count, 1);
  assert.equal(listedPaused.json().alarms[0].state, 'paused');

  const resumed = await callTool('t-resume', 'phone_alarm_resume', { id: timerId });
  assert.equal(resumed.frame.is_error, false);
  assert.equal(resumed.json().state, 'countdown');

  // Pause again and cancel while paused
  await callTool('t-pause-2', 'phone_alarm_pause', { id: timerId });
  const cancelled = await callTool('t-cancel', 'phone_alarm_cancel', { id: timerId }, true);
  assert.equal(cancelled.frame.is_error, false);
  assert.equal(cancelled.json().cancelled, true);

  const listedEmpty = await callTool('t-list-empty', 'phone_alarms_list', {});
  assert.equal(listedEmpty.json().count, 0);
});

test('Calendar recurring occurrence_start + span (this|future) and API 26 openEventEditPage work cleanly', async () => {
  native.reset();
  const seriesStart = Date.parse('2026-12-01T10:00:00Z');
  const occ2Start = Date.parse('2026-12-08T10:00:00Z');
  const baseSeries = () => ({
    id: 42,
    type: 0,
    title: 'Weekly Standup',
    startTime: seriesStart,
    endTime: seriesStart + 3600000,
    isAllDay: false,
    description: 'Sync',
    recurrenceRule: { recurrenceFrequency: 2 } // WEEKLY
  });
  const state = {
    event: baseSeries(),
    updated: [],
    added: [],
    deleted: [],
    editPagesOpened: []
  };
  let nextId = 100;
  const calendar = {
    getAccount: () => ({ name: 'Work', displayName: 'Work' }),
    async getEvents() { return [JSON.parse(JSON.stringify(state.event))]; },
    async queryEventInstances() {
      return [
        { id: 42, instanceStartTime: seriesStart, instanceEndTime: seriesStart + 3600000 },
        { id: 42, instanceStartTime: occ2Start, instanceEndTime: occ2Start + 3600000 }
      ];
    },
    async updateEvent(ev) { state.updated.push(JSON.parse(JSON.stringify(ev))); state.event = JSON.parse(JSON.stringify(ev)); },
    async addEvent(ev) { const id = ++nextId; state.added.push({ id, ...JSON.parse(JSON.stringify(ev)) }); return id; },
    async deleteEvent(id) { state.deleted.push(id); },
    async openEventEditPage(id) { state.editPagesOpened.push(id); }
  };
  native.calendarManager.getCalendarManager = () => ({
    async getAllCalendars() { return [calendar]; },
    async getCalendar() { return calendar; }
  });

  // 1. Recurring without occurrence_start is still refused
  await assert.rejects(prepareCalendarWrite({}, { id: '42', title: 'Oops' }, false), /occurrence_unsupported/);

  // 2. span: 'this' delete excludes only occ2 without deleting whole series
  const delThis = await prepareCalendarWrite({}, { id: '42', occurrence_start: '2026-12-08T10:00:00Z', span: 'this' }, true);
  const delThisRes = await delThis.execute(() => true);
  assert.equal(delThisRes.deleted, true);
  assert.equal(delThisRes.span, 'this');
  assert.equal(state.deleted.length, 0);
  assert.deepEqual(state.event.recurrenceRule.excludedDates, [occ2Start]);

  // 3. span: 'this' update excludes occ2 and adds detached modified event
  state.event = baseSeries();
  state.updated = [];
  state.added = [];
  const updThis = await prepareCalendarWrite({}, {
    id: '42', occurrence_start: '2026-12-08T10:00:00Z', span: 'this', title: 'Moved Standup', start: '2026-12-08T11:00:00Z'
  }, false);
  const updThisRes = await updThis.execute(() => true);
  assert.equal(updThisRes.ok, true);
  assert.equal(updThisRes.span, 'this');
  assert.equal(state.added.length, 1);
  assert.equal(state.added[0].title, 'Moved Standup');
  assert.equal(state.added[0].recurrenceRule, undefined);
  assert.deepEqual(state.event.recurrenceRule.excludedDates, [occ2Start]);

  // 4. span: 'future' update truncates old series with expire and creates new recurring series
  state.event = baseSeries();
  state.updated = [];
  state.added = [];
  const updFuture = await prepareCalendarWrite({}, {
    id: '42', occurrence_start: '2026-12-08T10:00:00Z', span: 'future', title: 'Renamed Series'
  }, false);
  const updFutureRes = await updFuture.execute(() => true);
  assert.equal(updFutureRes.ok, true);
  assert.equal(updFutureRes.span, 'future');
  assert.equal(state.event.recurrenceRule.expire, occ2Start - 1);
  assert.equal(state.added.length, 1);
  assert.equal(state.added[0].recurrenceRule.recurrenceFrequency, 2);

  // 5. span: 'future' delete truncates old series via expire
  state.event = baseSeries();
  const delFuture = await prepareCalendarWrite({}, { id: '42', occurrence_start: '2026-12-08T10:00:00Z', span: 'future' }, true);
  await delFuture.execute(() => true);
  assert.equal(state.event.recurrenceRule.expire, occ2Start - 1);

  // 6. API 26 Calendar.openEventEditPage helper
  const editRes = await openNativeCalendarEventEditPage({}, '42');
  assert.equal(editRes.ok, true);
  assert.equal(editRes.opened, true);
  assert.deepEqual(state.editPagesOpened, [42]);
});

test('On-device Vision MCP tools (phone_vision_ocr & phone_document_scan) extract text zero-upload', async () => {
  const { callTool } = await bindFullDevice();
  const ocr = await callTool('vis-ocr', 'phone_vision_ocr', { uri: 'file://media/Photo/1/receipt.jpg' });
  assert.equal(ocr.frame.is_error, false);
  const ocrJson = ocr.json();
  assert.equal(ocrJson.on_device, true);
  assert.equal(ocrJson.block_count, 1);
  assert.match(ocrJson.text, /Detected line one/);

  // Document scan with provided URIs
  const docDirect = await callTool('vis-doc-1', 'phone_document_scan', {
    uris: ['file://scan/page1.jpg', 'file://scan/page2.jpg'],
    doc_type: 'doc',
    run_ocr: true
  });
  assert.equal(docDirect.frame.is_error, false);
  assert.equal(docDirect.json().page_count, 2);
  assert.equal(docDirect.json().on_device, true);

  // Document scan via interactive DocumentScanner bridge
  const handler = async (req) => {
    assert.equal(req.docType, 'sheet');
    return ['file://scan/sheet1.jpg'];
  };
  documentScanBridge.registerInteractiveScanner(handler);
  try {
    const docInteractive = await callTool('vis-doc-2', 'phone_document_scan', { doc_type: 'sheet', max_pages: 3 });
    assert.equal(docInteractive.frame.is_error, false);
    assert.equal(docInteractive.json().cancelled, false);
    assert.equal(docInteractive.json().pages[0].uri, 'file://scan/sheet1.jpg');
  } finally {
    documentScanBridge.clearInteractiveScanner(handler);
  }
});

test('On-device NLP entity extraction works via NaturalLanguageKit and pure-TS fallback', async () => {
  const refMs = Date.parse('2026-12-04T09:00:00Z');

  // 1. Pure-TS fallback covers English, Chinese, URLs, emails, phones
  const enEntities = extractFallbackEntities('Meet Alex tomorrow at 3pm at Blue Bottle https://example.com/plan alice@example.com', refMs);
  const enPrefill = buildTodoPrefillFromEntities(enEntities, 'fallback');
  assert.equal(enPrefill.dueDate, '2026-12-05');
  assert.ok(enPrefill.dueAt.includes('15:00'));
  assert.equal(enPrefill.location, 'Blue Bottle');
  assert.deepEqual(enPrefill.urls, ['https://example.com/plan']);
  assert.deepEqual(enPrefill.emails, ['alice@example.com']);

  const zhEntities = extractFallbackEntities('明天下午3点在星巴克开会讨论方案', refMs);
  const zhPrefill = buildTodoPrefillFromEntities(zhEntities, 'fallback');
  assert.equal(zhPrefill.dueDate, '2026-12-05');
  assert.ok(zhPrefill.dueAt.includes('15:00'));
  assert.equal(zhPrefill.location, '星巴克');

  // 2. Native NaturalLanguageKit path when supported
  native.reset();
  native.setCapability('SystemCapability.AI.NaturalLanguage.TextProcessing', true);
  native.nlpEntities = [
    { type: 'datetime', text: '2026-12-10 14:30', charOffset: 0, jsonObject: JSON.stringify({ timestamp: Date.parse('2026-12-10T14:30:00Z'), hasTime: true }) },
    { type: 'location', text: 'Room 402', charOffset: 18, jsonObject: '{}' }
  ];
  const nativePrefill = await NativeNlpEntities.extractTodoPrefill('2026-12-10 14:30 in Room 402', refMs);
  assert.equal(nativePrefill.source, 'native_nlp');
  assert.equal(nativePrefill.location, 'Room 402');
  assert.ok(nativePrefill.dueAt.length > 0);

  // 3. Graceful fallback when NLP kit capability is unavailable
  native.setCapability('SystemCapability.AI.NaturalLanguage.TextProcessing', false);
  const fallbackPrefill = await NativeNlpEntities.extractTodoPrefill('Review PR on 2026-12-12 10:00', refMs);
  assert.equal(fallbackPrefill.source, 'fallback');
  assert.equal(fallbackPrefill.dueDate, '2026-12-12');
});

test('Smart ClipboardOffer enforces changeCount + detectPatterns privacy gate before ever reading clipboard', async () => {
  native.reset();
  clipboardOfferWatcher.resetForTests();
  const context = makeContext();
  const fixture = makeClient();
  fixture.model.machines = [
    {
      id: 'mac-studio',
      title: 'Work Mac',
      state: 'online',
      data: () => ({ id: 'mac-studio', name: 'Work Mac', path: 'mac-studio', online: true, clipboard: { usable: true } })
    }
  ];

  // Pure policy checks
  assert.equal(shouldOfferClipboard({ enabled: false, away: true, seenChangeCount: 1, currentChangeCount: 2, detectedPatterns: ['url'] }), false);
  assert.equal(shouldOfferClipboard({ enabled: true, away: true, seenChangeCount: 2, currentChangeCount: 2, detectedPatterns: ['url'] }), false);
  assert.equal(shouldOfferClipboard({ enabled: true, away: true, seenChangeCount: 1, currentChangeCount: 2, detectedPatterns: [] }), false);
  assert.equal(shouldOfferClipboard({ enabled: true, away: true, seenChangeCount: 1, currentChangeCount: 2, detectedPatterns: ['url'] }), true);
  assert.equal(clipboardPatternSummaryKey(['url']), 'clipboard_offer_pattern_link');
  assert.equal(selectClipboardTarget([{ id: 'm1', name: 'Box', path: 'm1', online: true, pending: false, clipboardUsable: true }], 'm1')?.id, 'm1');

  // Enable opt-in & leave foreground
  native.clipboard.changeCount = 5;
  await clipboardOfferWatcher.initialize(context);
  await clipboardOfferWatcher.setEnabled(context, true);
  clipboardOfferWatcher.onBackground();

  // Case 1: Unrelated clipboard text (changeCount advances, detectPatterns empty) -> NO banner, ZERO getData() reads!
  native.clipboard.changeCount = 6;
  native.clipboard.text = 'private unrelated note';
  native.clipboard.patterns = [];
  await clipboardOfferWatcher.onForeground(context, fixture.model);
  assert.equal(clipboardOfferWatcher.activeOffer, undefined);
  assert.equal(native.clipboard.readCount, 0, 'must never trigger pasteboard read when detectPatterns does not match');

  // Case 2: User copies a URL outside app -> banner offered STILL with ZERO getData() reads!
  clipboardOfferWatcher.onBackground();
  native.clipboard.changeCount = 7;
  native.clipboard.text = 'https://example.com/pull/22206';
  native.clipboard.patterns = [native.pasteboard.Pattern.URL];
  await clipboardOfferWatcher.onForeground(context, fixture.model);
  assert.ok(clipboardOfferWatcher.activeOffer);
  assert.equal(clipboardOfferWatcher.activeOffer.machineName, 'Work Mac');
  assert.equal(native.clipboard.readCount, 0, 'banner presentation must not read clipboard text before user tap');

  // Case 3: User taps Send -> reads clipboard once and PUTs to /api/v1/machines/mac-studio/clipboard
  const sent = await clipboardOfferWatcher.sendOfferToMachine(fixture.model);
  assert.equal(sent, true);
  assert.equal(native.clipboard.readCount, 1);
  assert.equal(clipboardOfferWatcher.activeOffer, undefined);
  const putCall = native.repositoryCalls.find((c) => c.method === 'PUT' && c.path === '/api/v1/machines/mac-studio/clipboard');
  assert.ok(putCall);
  assert.equal(putCall.body.text, 'https://example.com/pull/22206');

  // Case 4: User taps Insert into chat
  clipboardOfferWatcher.onBackground();
  native.clipboard.changeCount = 8;
  native.clipboard.text = 'https://example.com/docs';
  native.clipboard.patterns = [native.pasteboard.Pattern.HTTP_URL];
  await clipboardOfferWatcher.onForeground(context, fixture.model);
  const inserted = await clipboardOfferWatcher.insertOfferIntoChat();
  assert.equal(inserted, 'https://example.com/docs');
  assert.equal(clipboardOfferWatcher.activeOffer, undefined);
});

test('4-locale parity & zero collisions for phonetools_vision_nlp.json and ArkUI static guardrails', () => {
  const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const baseDoc = JSON.parse(readFileSync(new URL('base/element/phonetools_vision_nlp.json', resRoot), 'utf8'));
  const baseKeys = baseDoc.string.map((s) => s.name).sort();
  assert.ok(baseKeys.length >= 30, 'expected full string coverage in phonetools_vision_nlp.json');
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'no duplicate keys in base');

  for (const locale of locales) {
    const locDoc = JSON.parse(readFileSync(new URL(`${locale}/element/phonetools_vision_nlp.json`, resRoot), 'utf8'));
    const locKeys = locDoc.string.map((s) => s.name).sort();
    assert.deepEqual(locKeys, baseKeys, `${locale} phonetools_vision_nlp.json key mismatch`);
    for (const entry of locDoc.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `empty value for ${entry.name} in ${locale}`);
    }
    // Zero collisions against all other element JSON files in the same locale
    const dirUrl = new URL(`${locale}/element/`, resRoot);
    const otherKeys = new Set();
    for (const file of readdirSync(dirUrl)) {
      if (!file.endsWith('.json') || file === 'phonetools_vision_nlp.json') continue;
      const otherDoc = JSON.parse(readFileSync(new URL(file, dirUrl), 'utf8'));
      for (const entry of (otherDoc.string || [])) otherKeys.add(entry.name);
    }
    const collisions = locKeys.filter((k) => otherKeys.has(k));
    assert.deepEqual(collisions, [], `key collision in ${locale}: ${collisions.join(', ')}`);
  }

  // Static ArkUI wiring & guardrail checks
  const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
  const settingsDev = readEts('components/PhoneSettingsDevicePages.ets');
  assert.ok(!settingsDev.includes("this.info(tr('phone_auto_workout_reports'),tr('ks_off'))"), 'Auto Workout Reports must not be hardcoded OFF');
  assert.match(settingsDev, /settings\.health\.auto_workout_reports\.toggle/);

  const convWork = readEts('components/ConversationWork.ets');
  assert.match(convWork, /MapsRouteCard/);

  const conv = readEts('components/Conversation.ets') + '\n' + readEts('components/ConversationControllers.ets');
  assert.match(conv, /NativeNlpEntities\.extractTodoPrefill/);

  const todoPage = readEts('components/TodoWorkspacePage.ets');
  assert.match(todoPage, /NativeNlpEntities\.extractTodoPrefill/);
  assert.match(todoPage, /todos\.nlp\.apply/);

  const indexEts = readEts('pages/Index.ets');
  const overlayHostEts = readEts('components/ShellOverlayHost.ets');
  assert.match(indexEts, /ShellOverlayHost\(/);
  assert.match(overlayHostEts, /ClipboardOfferBanner/);
  const sheets = readEts('components/ShellTransientSheets.ets');
  assert.match(indexEts, /this\.sheets\.registerDocumentScanner\(\)/);
  assert.match(indexEts, /this\.sheets\.unregisterDocumentScanner\(\)/);
  assert.match(sheets, /documentScanBridge\.registerInteractiveScanner\(this\.docScanHandler,/);
  assert.match(sheets, /documentScanBridge\.clearInteractiveScanner\(this\.docScanHandler\)/);
  assert.match(indexEts, /ForEach\(\[this\.sheets\.docScanGeneration\], \(generation: number\) => \{\s*Column\(\)\.width\(0\)\.height\(0\)\.bindSheet\(this\.sheets\.docScanSheetOpen, this\.docScannerSheet\(generation\)/);
  assert.match(indexEts, /IndexDocScannerModal\(\{\s*docScanType: this\.sheets\.docScanType,\s*docScanMaxPages: this\.sheets\.docScanMaxPages,\s*scanGeneration: generation,\s*onFinish:[^\n]*this\.sheets\.finishDocScan\(uris, expectedGen\)/);
  assert.match(readEts('pages/IndexSheetHosts.ets'), /DocumentScanner\(\{\s*scannerConfig: buildIndexDocScannerConfig\(this\.docScanType, this\.docScanMaxPages\)/);
  const hasChainedBindSheet = (src) => {
    let idx = 0;
    while ((idx = src.indexOf('.bindSheet(', idx)) !== -1) {
      let depth = 0;
      let pos = idx + '.bindSheet('.length - 1;
      for (; pos < src.length; pos++) {
        if (src[pos] === '(') depth++;
        else if (src[pos] === ')') {
          depth--;
          if (depth === 0) { pos++; break; }
        }
      }
      if (/^\s*\.bindSheet\(/.test(src.slice(pos, pos + 32))) return true;
      idx = pos;
    }
    return false;
  };
  assert.equal(hasChainedBindSheet(indexEts), false, 'no chained .bindSheet() calls in Index.ets');
  assert.equal(hasChainedBindSheet(sheets), false, 'no chained .bindSheet() calls in ShellTransientSheets.ets');

  const mapsCard = readEts('components/MapsRouteCard.ets');
  assert.ok(!/\.bindSheet\([\s\S]{0,400}\)\s*\.bindSheet\(/.test(mapsCard));
  assert.ok(!/Flex\(\{\s*wrap:\s*FlexWrap\.Wrap[\s\S]*?\.layoutWeight\(/.test(mapsCard));

  const clipBanner = readEts('components/ClipboardOfferBanner.ets');
  assert.ok(!/Flex\(\{\s*wrap:\s*FlexWrap\.Wrap[\s\S]*?\.layoutWeight\(/.test(clipBanner));
});

test('Review regressions #1-#5: stale clipboard abort, photo URI/cursor bounds, calendar rollback & snap, DocumentScanner cancel', async () => {
  // #1 Stale ClipboardOffer rejection on changeCount mismatch before getData()
  native.reset();
  clipboardOfferWatcher.resetForTests();
  const ctx = makeContext();
  const clientFix = makeClient();
  clientFix.model.machines = [
    {
      id: 'mac-studio',
      title: 'Work Mac',
      state: 'online',
      data: () => ({ id: 'mac-studio', name: 'Work Mac', path: 'mac-studio', online: true, clipboard: { usable: true } })
    }
  ];
  native.clipboard.changeCount = 10;
  await clipboardOfferWatcher.initialize(ctx);
  await clipboardOfferWatcher.setEnabled(ctx, true);
  clipboardOfferWatcher.onBackground();
  native.clipboard.changeCount = 11;
  native.clipboard.text = 'https://example.com/safe';
  native.clipboard.patterns = [native.pasteboard.Pattern.URL];
  await clipboardOfferWatcher.onForeground(ctx, clientFix.model);
  assert.ok(clipboardOfferWatcher.activeOffer);
  // User copies a sensitive password while banner is still visible -> changeCount increments to 12!
  native.clipboard.changeCount = 12;
  native.clipboard.text = 'super-secret-password-never-send';
  const sentStale = await clipboardOfferWatcher.sendOfferToMachine(clientFix.model);
  assert.equal(sentStale, false, 'stale clipboard offer must abort when changeCount changed');
  assert.equal(native.clipboard.readCount, 0, 'must NEVER call board.getData() when changeCount changed');
  assert.equal(clipboardOfferWatcher.activeOffer, undefined, 'stale offer must be cleared');

  // Re-offer then backgrounding clears activeOffer immediately
  clipboardOfferWatcher.onBackground();
  native.clipboard.changeCount = 13;
  native.clipboard.patterns = [native.pasteboard.Pattern.URL];
  await clipboardOfferWatcher.onForeground(ctx, clientFix.model);
  assert.ok(clipboardOfferWatcher.activeOffer);
  clipboardOfferWatcher.onBackground();
  assert.equal(clipboardOfferWatcher.activeOffer, undefined, 'onBackground must clear activeOffer');

  // #3 Recurring calendar: empty queryEventInstances rejects, hitStart snaps excludedDates, and addEvent failure rolls back!
  native.reset();
  const s0 = Date.parse('2026-12-01T10:00:00Z');
  const s1Exact = Date.parse('2026-12-08T10:00:15Z'); // 15s offset from requested occurrence_start
  const seriesObj = () => ({
    id: 77, type: 0, title: 'Sync', startTime: s0, endTime: s0 + 1800000, isAllDay: false, description: '',
    recurrenceRule: { recurrenceFrequency: 2, count: 5 }
  });
  let currentEv = seriesObj();
  let instancesList = [];
  let failAdd = false;
  const addedEvents = [];
  const calMock = {
    getAccount: () => ({ name: 'Cal', displayName: 'Cal' }),
    async getEvents() { return [JSON.parse(JSON.stringify(currentEv))]; },
    async queryEventInstances() { return instancesList.slice(); },
    async updateEvent(ev) { currentEv = JSON.parse(JSON.stringify(ev)); },
    async addEvent(ev) {
      if (failAdd) throw new Error('disk_full');
      addedEvents.push(JSON.parse(JSON.stringify(ev)));
      return 901;
    },
    async deleteEvent() {}
  };
  native.calendarManager.getCalendarManager = () => ({ async getAllCalendars() { return [calMock]; } });

  // Empty instances MUST throw calendar_occurrence_not_found (no bypass!)
  instancesList = [];
  await assert.rejects(
    prepareCalendarWrite({}, { id: '77', occurrence_start: '2026-12-08T10:00:00Z', span: 'this' }, true),
    /calendar_occurrence_not_found/
  );

  // Snapped hitStart (s1Exact) is written to excludedDates, and addEvent failure rolls back parent series!
  instancesList = [{ id: 77, instanceStartTime: s1Exact, instanceEndTime: s1Exact + 1800000 }];
  failAdd = true;
  const planRollback = await prepareCalendarWrite({}, { id: '77', occurrence_start: '2026-12-08T10:00:00Z', span: 'this', title: 'Moved' }, false);
  await assert.rejects(planRollback.execute(() => true), /disk_full/);
  assert.equal(currentEv.recurrenceRule.excludedDates, undefined, 'failed addEvent must rollback parent series excludedDates');

  // Successful snap writes exact hitStart to excludedDates
  failAdd = false;
  const planSnap = await prepareCalendarWrite({}, { id: '77', occurrence_start: '2026-12-08T10:00:00Z', span: 'this' }, true);
  await planSnap.execute(() => true);
  assert.deepEqual(currentEv.recurrenceRule.excludedDates, [s1Exact], 'excludedDates must snap to exact instanceStartTime');

  // span: 'future' decrements recurrenceRule.count by elapsed occurrences
  currentEv = seriesObj();
  instancesList = [
    { id: 77, instanceStartTime: s0, instanceEndTime: s0 + 1800000 },
    { id: 77, instanceStartTime: s1Exact, instanceEndTime: s1Exact + 1800000 }
  ];
  const planFuture = await prepareCalendarWrite({}, { id: '77', occurrence_start: '2026-12-08T10:00:15Z', span: 'future', title: 'Updated Future' }, false);
  await planFuture.execute(() => true);
  assert.equal(addedEvents[0].recurrenceRule.count, 4, 'future series count must subtract elapsed occurrences before occStart');

  // #5 Photo URI restriction, video rejection, bounded cursor (zero getAllObjects!), OCR traversal block, and Maps partial coords & transit length
  const { callTool, device } = await bindFullDevice();
  native.photosAssets = [
    { uri: 'file://media/Photo/1/IMG_001.jpg', photoType: 1, displayName: 'IMG_001.jpg', date_added: 1790000000, width: 1600, height: 1200, is_favorite: false },
    { uri: 'file://media/Photo/2/VID_002.mp4', photoType: 2, displayName: 'VID_002.mp4', date_added: 1790000100, width: 1920, height: 1080, is_favorite: false }
  ];
  const recentBounded = await callTool('ph-bounded', 'phone_photos_recent', { limit: 1 });
  assert.equal(recentBounded.frame.is_error, false);
  assert.equal(native.photoGetAllCalls, 0, 'phone_photos_recent must use bounded cursor, never getAllObjects()');
  assert.equal(native.photoCursorReads, 1);

  const sandboxLeak = await callTool('ph-leak', 'phone_photo_get', { id: '/data/storage/el2/database/persona.db' });
  assert.equal(sandboxLeak.frame.is_error, true, 'phone_photo_get must reject arbitrary sandbox paths');
  const videoGet = await callTool('ph-vid', 'phone_photo_get', { id: 'file://media/Photo/2/VID_002.mp4' });
  assert.equal(videoGet.frame.is_error, true, 'phone_photo_get must reject videos');

  const ocrTraversal = await callTool('ocr-trav', 'phone_vision_ocr', { uri: 'file://media/Photo/../../etc/passwd' });
  assert.equal(ocrTraversal.frame.is_error, true, 'phone_vision_ocr must block path traversal');
  assert.equal(isAllowedPhotoOrVisionUri('file://media/Photo/1/a.jpg', false), true);
  assert.equal(isAllowedPhotoOrVisionUri('/data/storage/el2/persona.db', true), false);

  // Maps partial latitude without longitude rejected; transit route sums section lengths
  const mapsPartial = await callTool('m-partial', 'phone_maps_search_nearby', { query: 'cafe', latitude: 31.23 });
  assert.equal(mapsPartial.frame.is_error, true);
  native.mapsTransitRoutes = [
    {
      id: 'tr-1',
      busSortInfo: { totalCost: 1800, walkLength: 400 },
      sections: [
        { type: 'pedestrian', pedestrianSection: { travelSummary: { length: 400, duration: 300 } } },
        { type: 'transit', transitSection: { travelSummary: { length: 8600, duration: 1500 } } }
      ]
    }
  ];
  const transitRoute = await callTool('m-transit', 'phone_maps_route', {
    latitude: 31.30, longitude: 121.50, from_latitude: 31.23, from_longitude: 121.47, mode: 'transit'
  });
  assert.equal(transitRoute.frame.is_error, false);
  assert.equal(transitRoute.json().distance_meters, 9000, 'transit distance must sum pedestrian + transit section lengths');

  // #5 DocumentScanner bridge cancellation hook invoked on background
  let cancelledCount = 0;
  documentScanBridge.registerInteractiveScanner(async () => [], () => { cancelledCount++; });
  await device.background();
  assert.equal(cancelledCount, 1, 'backgrounding must cancel active DocumentScanner');
  documentScanBridge.clearInteractiveScanner();

  // #13 Alarm pause rejects already-expired timer instead of clamping to 1s
  await device.foreground();
  native.alarmRows.push({
    reminderId: 505,
    reminderReq: {
      reminderType: 0,
      title: 'Expired timer',
      triggerTimeInSeconds: 10,
      groupId: 'persona.phone.alarm.expired-id',
      wantAgent: { parameters: { ends_at: new Date(Date.now() - 5000).toISOString() } }
    }
  });
  const expiredPause = await callTool('t-exp', 'phone_alarm_pause', { id: 'expired-id' });
  assert.equal(expiredPause.frame.is_error, true);
  assert.match(expiredPause.frame.content[0].text, /phone_alarm_expired/);
});
