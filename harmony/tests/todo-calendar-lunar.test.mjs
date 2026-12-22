import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { testFixture } from './support/test-resources.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-lunar-todo:client', shortCircuit: true };
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-lunar-todo:repository', shortCircuit: true };
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('/TodoWorkspace.ets'))
      return { url: 'persona-lunar-todo:transport', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-lunar-todo:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-lunar-todo:repository') return { format: 'module', source: `
      export function segment(value) { return encodeURIComponent(value); }
      export class HubRepository {}
    `, shortCircuit: true };
    if (url === 'persona-lunar-todo:transport') return { format: 'module', source: `
      export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false) {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
        }
      }
    `, shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const lunar = await import('../entry/src/main/ets/core/TodoCalendarLunar.ts');
const math = await import('../entry/src/main/ets/core/TodoCalendarMath.ts');
const { TODO_CALENDAR_MODES, todoCalendarDays, todoDayKey, TodoWorkspace } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const createTodoWorkspace = testFixture(TodoWorkspace, (ws) => ws.close());

test('full 73,384-day continuity (1900-01-31 through 2100-12-31) with zero gaps or jumps', () => {
  const startMs = Date.UTC(1900, 0, 31);
  const endMs = Date.UTC(2100, 11, 31);
  const totalDays = Math.round((endMs - startMs) / 86400000) + 1;
  assert.equal(totalDays, 73384);

  let sumYearDays = 0;
  for (let y = 1900; y <= 2100; y++) {
    const yd = lunar.lunarYearDays(y);
    assert.ok(yd >= 353 && yd <= 385, `year ${y} days=${yd}`);
    sumYearDays += yd;
  }
  assert.ok(sumYearDays >= totalDays);

  let prev = lunar.solarToLunar(1900, 1, 31);
  assert.ok(prev);
  assert.equal(prev.lunarYear, 1900);
  assert.equal(prev.lunarMonth, 1);
  assert.equal(prev.lunarDay, 1);
  assert.equal(prev.isLeap, false);
  assert.equal(prev.ganZhiYear, '庚子年');
  assert.equal(prev.zodiac, '鼠');

  for (let i = 1; i < totalDays; i++) {
    const dt = new Date(startMs + i * 86400000);
    const y = dt.getUTCFullYear();
    const m = dt.getUTCMonth() + 1;
    const d = dt.getUTCDate();
    const cur = lunar.solarToLunar(y, m, d);
    assert.ok(cur, `missing lunar date for ${y}-${m}-${d}`);

    if (cur.lunarDay === prev.lunarDay + 1) {
      assert.equal(cur.lunarYear, prev.lunarYear);
      assert.equal(cur.lunarMonth, prev.lunarMonth);
      assert.equal(cur.isLeap, prev.isLeap);
    } else {
      assert.equal(cur.lunarDay, 1, `unexpected reset at ${y}-${m}-${d}`);
      const expectedPrevLen = prev.isLeap
        ? lunar.lunarLeapDays(prev.lunarYear)
        : lunar.lunarMonthDays(prev.lunarYear, prev.lunarMonth);
      assert.equal(prev.lunarDay, expectedPrevLen, `month ended prematurely before ${y}-${m}-${d}`);
    }
    prev = cur;
  }

  assert.equal(lunar.solarToLunar(1900, 1, 30), undefined);
  assert.equal(lunar.solarToLunar(2101, 1, 1), undefined);
  assert.equal(lunar.solarToLunar(2026, 2, 29), undefined);
  assert.equal(lunar.solarToLunar(2026, 4, 31), undefined);
});

test('24 solar terms match Purple Mountain Observatory (2024-2027) within +/-1 minute', () => {
  // Official PMO times in CST (UTC+8)
  const expected = [
    [2024, '小寒', 2024, 1, 6, 4, 49],
    [2024, '立春', 2024, 2, 4, 16, 27],
    [2024, '春分', 2024, 3, 20, 11, 6],
    [2024, '清明', 2024, 4, 4, 15, 2],
    [2024, '夏至', 2024, 6, 21, 4, 51],
    [2024, '秋分', 2024, 9, 22, 20, 44],
    [2024, '冬至', 2024, 12, 21, 17, 20],
    [2025, '小寒', 2025, 1, 5, 10, 33],
    [2025, '立春', 2025, 2, 3, 22, 10],
    [2025, '春分', 2025, 3, 20, 17, 1],
    [2025, '清明', 2025, 4, 4, 20, 49],
    [2025, '夏至', 2025, 6, 21, 10, 42],
    [2025, '秋分', 2025, 9, 23, 2, 19],
    [2025, '冬至', 2025, 12, 21, 23, 3],
    [2026, '小寒', 2026, 1, 5, 16, 23],
    [2026, '立春', 2026, 2, 4, 4, 2],
    [2026, '春分', 2026, 3, 20, 22, 46],
    [2026, '清明', 2026, 4, 5, 2, 40],
    [2026, '夏至', 2026, 6, 21, 16, 24],
    [2026, '秋分', 2026, 9, 23, 8, 5],
    [2026, '冬至', 2026, 12, 22, 4, 50],
    [2027, '小寒', 2027, 1, 5, 22, 10],
    [2027, '立春', 2027, 2, 4, 9, 46],
    [2027, '春分', 2027, 3, 21, 4, 25],
    [2027, '清明', 2027, 4, 5, 8, 17],
    [2027, '夏至', 2027, 6, 21, 22, 11],
    [2027, '秋分', 2027, 9, 23, 14, 2],
    [2027, '冬至', 2027, 12, 22, 10, 42]
  ];

  for (const y of [2024, 2025, 2026, 2027]) {
    const terms = lunar.getYearSolarTerms(y);
    assert.equal(terms.length, 24);
    for (let i = 1; i < terms.length; i++) {
      const prevT = Date.UTC(terms[i - 1].year, terms[i - 1].month - 1, terms[i - 1].day, terms[i - 1].hour, terms[i - 1].minute);
      const curT = Date.UTC(terms[i].year, terms[i].month - 1, terms[i].day, terms[i].hour, terms[i].minute);
      assert.ok(curT > prevT, `${y} term ${terms[i].name} ordered after ${terms[i - 1].name}`);
    }
  }

  for (const [y, name, ey, em, ed, eh, emin] of expected) {
    const terms = lunar.getYearSolarTerms(y);
    const hit = terms.find((t) => t.name === name);
    assert.ok(hit, `missing ${y} ${name}`);
    assert.equal(hit.year, ey);
    assert.equal(hit.month, em);
    assert.equal(hit.day, ed);
    const actualMins = hit.hour * 60 + hit.minute + hit.second / 60;
    const targetMins = eh * 60 + emin;
    assert.ok(Math.abs(actualMins - targetMins) <= 1.0, `${y} ${name} diff=${actualMins - targetMins}m`);
    assert.equal(lunar.getSolarTerm(ey, em, ed), name);
  }
  assert.equal(lunar.getSolarTerm(2026, 11, 30), undefined);
});

test('2027 and 2030 CNY fix ICU off-by-one bugs, dynamic Chuxi, leap months, and label priority collisions', () => {
  // 2027-02-06 CNY (new moon at 23:56 CST) and 2027-02-05 Chuxi (29-day 腊月)
  const cny2027 = lunar.solarToLunar(2027, 2, 6);
  assert.equal(cny2027?.lunarYear, 2027);
  assert.equal(cny2027?.lunarMonth, 1);
  assert.equal(cny2027?.lunarDay, 1);
  assert.equal(cny2027?.festival, '春节');
  assert.equal(cny2027?.isStatutoryHoliday, true);

  const chuxi2026 = lunar.solarToLunar(2027, 2, 5);
  assert.equal(chuxi2026?.lunarYear, 2026);
  assert.equal(chuxi2026?.lunarMonth, 12);
  assert.equal(chuxi2026?.lunarDay, 29);
  assert.equal(chuxi2026?.festival, '除夕');
  assert.equal(chuxi2026?.isStatutoryHoliday, true);

  // 2030-02-03 CNY (new moon at 00:07 CST) and 2030-02-02 Chuxi (30-day 腊月)
  const cny2030 = lunar.solarToLunar(2030, 2, 3);
  assert.equal(cny2030?.lunarYear, 2030);
  assert.equal(cny2030?.lunarMonth, 1);
  assert.equal(cny2030?.lunarDay, 1);
  assert.equal(cny2030?.festival, '春节');

  const chuxi2029 = lunar.solarToLunar(2030, 2, 2);
  assert.equal(chuxi2029?.lunarYear, 2029);
  assert.equal(chuxi2029?.lunarMonth, 12);
  assert.equal(chuxi2029?.lunarDay, 30);
  assert.equal(chuxi2029?.festival, '除夕');

  // 2026-02-16 Chuxi (乙巳年腊月廿九) and 2026-11-30 (丙午年十月廿二)
  assert.equal(lunar.lunarFullDateLine(2026, 2, 16, 'zh-CN'), '乙巳年腊月廿九 · 除夕');
  assert.equal(lunar.lunarFullDateLine(2026, 11, 30, 'zh-CN'), '丙午年十月廿二');
  assert.equal(lunar.lunarYearHeading(2026, 'zh-CN'), '丙午年 · 马年');

  // Leap months: 2025 leap month 6 -> no festival on leap 6-1, shows '闰六月'
  assert.equal(lunar.lunarLeapMonth(2025), 6);
  assert.equal(lunar.lunarLeapDays(2025), 29);
  const leap6_1 = lunar.solarToLunar(2025, 7, 25);
  assert.equal(leap6_1?.isLeap, true);
  assert.equal(leap6_1?.lunarMonth, 6);
  assert.equal(leap6_1?.lunarDay, 1);
  assert.equal(leap6_1?.monthName, '闰六月');
  assert.equal(lunar.lunarDayCellLabel(2025, 7, 25, 'zh-CN')?.text, '闰六月');
  assert.equal(lunar.lunarDayCellLabel(2025, 7, 25, 'zh-CN')?.kind, 'month');

  // 2028 leap month 5: leap 5-5 (2028-06-27) must NOT trigger 端午
  assert.equal(lunar.lunarLeapMonth(2028), 5);
  const leap5_5 = lunar.solarToLunar(2028, 6, 27);
  assert.equal(leap5_5?.isLeap, true);
  assert.equal(leap5_5?.lunarMonth, 5);
  assert.equal(leap5_5?.lunarDay, 5);
  assert.equal(leap5_5?.festival, '');

  // Priority collisions:
  // 2020-10-01: 中秋 (statutory festival) > 国庆节 (statutory holiday)
  assert.deepEqual(lunar.lunarDayCellLabel(2020, 10, 1, 'zh-CN'), { text: '中秋', kind: 'festival', isStatutoryHoliday: true });
  // 2026-03-20: 龙抬头 (2-2 festival) > 春分 (solarTerm)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 3, 20, 'zh-CN'), { text: '龙抬头', kind: 'festival', isStatutoryHoliday: false });
  // 2026-04-05: 清明 (statutory solar term)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 4, 5, 'zh-CN'), { text: '清明', kind: 'solarTerm', isStatutoryHoliday: true });
  // 2026-12-09: 冬月初一 (month-1st)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 12, 9, 'zh-CN'), { text: '冬月', kind: 'month', isStatutoryHoliday: false });
  // 2026-01-01: 元旦 (statutory solar holiday)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 1, 1, 'zh-CN'), { text: '元旦', kind: 'festival', isStatutoryHoliday: true });
  // 2026-05-01: 劳动节 (statutory solar holiday)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 5, 1, 'zh-CN'), { text: '劳动节', kind: 'festival', isStatutoryHoliday: true });
  // 2026-09-10: 教师节 (solar holiday)
  assert.deepEqual(lunar.lunarDayCellLabel(2026, 9, 10, 'zh-CN'), { text: '教师节', kind: 'festival', isStatutoryHoliday: false });
});

test('strict zh* locale gating suppresses lunar labels for en* and ja* locales', () => {
  for (const loc of ['zh', 'zh-CN', 'zh_CN', 'zh-Hans', 'zh-TW', 'ZH_HK']) {
    assert.equal(lunar.isChineseLunarLocale(loc), true, loc);
  }
  for (const loc of ['', 'en', 'en-US', 'en_US', 'ja', 'ja-JP', 'ja_JP', 'zhx']) {
    assert.equal(lunar.isChineseLunarLocale(loc), false, loc);
    assert.equal(lunar.lunarDayCellLabel(2026, 11, 30, loc), undefined, loc);
    assert.equal(lunar.lunarFullDateLine(2026, 11, 30, loc), '', loc);
    assert.equal(lunar.lunarYearHeading(2026, loc), '', loc);
  }
});

test('TodoCalendarMath covers year window, mode stepping, clamped shifting, pinch, and pager guards', () => {
  assert.deepEqual(math.TODO_CALENDAR_MODES, ['day', 'week', 'month', 'year']);
  assert.equal(math.isValidCalendarMode('year'), true);
  assert.equal(math.isValidCalendarMode('quarter'), false);

  assert.equal(math.todoCalendarStepMode('day', 1), 'week');
  assert.equal(math.todoCalendarStepMode('week', 1), 'month');
  assert.equal(math.todoCalendarStepMode('month', 1), 'year');
  assert.equal(math.todoCalendarStepMode('year', 1), 'year');
  assert.equal(math.todoCalendarStepMode('year', -1), 'month');
  assert.equal(math.todoCalendarStepMode('day', -1), 'day');

  assert.equal(math.todoCalendarUpMode('day'), 'month');
  assert.equal(math.todoCalendarUpMode('week'), 'month');
  assert.equal(math.todoCalendarUpMode('month'), 'year');
  assert.equal(math.todoCalendarUpMode('year'), undefined);

  // Clamped month-end and leap-day shifting
  const jan31_2024 = new Date(2024, 0, 31, 9, 30).getTime();
  const feb29_2024 = new Date(math.todoCalendarShiftAnchor('month', jan31_2024, 1));
  assert.equal(todoDayKey(feb29_2024), '2024-02-29');
  assert.equal(feb29_2024.getHours(), 9);
  const feb28_2025 = new Date(math.todoCalendarShiftAnchor('year', feb29_2024.getTime(), 1));
  assert.equal(todoDayKey(feb28_2025), '2025-02-28');
  const jan31_2025 = new Date(2025, 0, 31, 10, 0).getTime();
  assert.equal(todoDayKey(new Date(math.todoCalendarShiftAnchor('month', jan31_2025, 1))), '2025-02-28');

  // Month grid
  const nov2026 = math.todoCalendarMonthGrid(new Date(2026, 10, 15).getTime(), 1);
  assert.equal(nov2026.year, 2026);
  assert.equal(nov2026.month, 10);
  assert.equal(nov2026.lead, 6); // 2026-11-01 is Sunday -> 6 leading slots when weekStart=1 (Mon)
  assert.equal(nov2026.days.length, 30);

  // Year range
  assert.deepEqual(math.todoCalendarYearRange(new Date(2026, 5, 1).getTime()), [2024, 2025, 2026, 2027, 2028]);

  // Pinch zoom
  assert.equal(math.clampCalendarPinchScale(0.5), 0.88);
  assert.equal(math.clampCalendarPinchScale(1.8), 1.14);
  assert.equal(math.evaluateCalendarPinchStep('day', 0.78), 'week');
  assert.equal(math.evaluateCalendarPinchStep('month', 0.7), 'year');
  assert.equal(math.evaluateCalendarPinchStep('year', 0.7), undefined);
  assert.equal(math.evaluateCalendarPinchStep('year', 1.28), 'month');
  assert.equal(math.evaluateCalendarPinchStep('day', 1.5), undefined);
  assert.equal(math.evaluateCalendarPinchStep('month', 1.05), undefined);

  // Pager swipe respects 24vp backEdge, vertical scroll dominance, and disabled flag
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 20, offsetX: -180, offsetY: 0, width: 360 }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 24, offsetX: -180, offsetY: 0, width: 360 }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -80, offsetY: 90, width: 360 }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -180, offsetY: 10, width: 360, disabled: true }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -140, offsetY: 10, width: 360 }), 1);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 140, offsetY: 10, width: 360 }), -1);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -30, offsetY: 0, velocityX: -600, width: 360 }), 1);
});

test('TodoCalendarMath handles reversal swipe flicks symmetrically and guards non-finite grid/year params', () => {
  // Small drag followed by an opposite-direction snap-back flick cancels instead of flipping pages.
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -30, offsetY: 0, velocityX: 600, width: 360 }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 30, offsetY: 0, velocityX: -600, width: 360 }), 0);

  // Drag past distance threshold cancelled by flinging back across origin (projectedX crosses 0).
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -140, offsetY: 0, velocityX: 1000, width: 360 }), 0);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 140, offsetY: 0, velocityX: -1000, width: 360 }), 0);

  // Same-direction fast flicks and distance commits with slight release wobble remain symmetric.
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 30, offsetY: 0, velocityX: 600, width: 360 }), -1);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -140, offsetY: 0, velocityX: 200, width: 360 }), 1);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 140, offsetY: 0, velocityX: -200, width: 360 }), -1);

  // Strong opposite fling that exceeds projectedThreshold (width * 0.5) follows projectedX direction symmetrically.
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: -30, offsetY: 0, velocityX: 1500, width: 360 }), -1);
  assert.equal(math.evaluateCalendarPagerSwipe({ startX: 100, offsetX: 30, offsetY: 0, velocityX: -1500, width: 360 }), 1);

  // Non-finite weekStart and radius fall back to defaults instead of producing NaN or looping forever.
  const grid = math.todoCalendarMonthGrid(new Date(2026, 10, 15).getTime(), Number.NaN);
  assert.equal(grid.lead, 6);
  assert.equal(grid.days.length, 30);

  const anchor = new Date(2026, 5, 1).getTime();
  assert.deepEqual(math.todoCalendarYearRange(anchor, Number.NaN), [2024, 2025, 2026, 2027, 2028]);
  assert.deepEqual(math.todoCalendarYearRange(anchor, Number.POSITIVE_INFINITY), [2024, 2025, 2026, 2027, 2028]);
});

test('TodoWorkspace supports year mode days and view persistence', async () => {
  assert.deepEqual(TODO_CALENDAR_MODES, ['day', 'week', 'month', 'year']);
  const yearMonths = todoCalendarDays('year', new Date(2026, 6, 15, 14).getTime(), 1);
  assert.equal(yearMonths.length, 12);
  assert.equal(todoDayKey(new Date(yearMonths[0])), '2026-01-01');
  assert.equal(todoDayKey(new Date(yearMonths[11])), '2026-12-01');

  const views = new Map();
  const state = { generation: 1, scope: 'hub:work' };
  const client = {
    connected: false,
    demo: false,
    sessions: [],
    machines: [],
    conversations: [],
    knowledge: [],
    managers: [],
    profile: { id: 'p1', manager: 'work' },
    repo() { throw new Error('offline'); },
    scope() { return state.scope; },
    connectionGeneration() { return state.generation; },
    owns(g, s) { return g === state.generation && s === state.scope; },
    operationBlocked() { return false; },
    async loadView(key) { return views.get(key) || ''; },
    viewRevision() { return 1; },
    async saveView(key, value) { views.set(key, value); }
  };

  const ws = createTodoWorkspace();
  await ws.open(client);
  ws.setCalendar(true, 'year', new Date(2027, 1, 6, 12).getTime());
  ws.close();

  await ws.open(client);
  assert.equal(ws.calendarOpen, true);
  assert.equal(ws.calendarMode, 'year');
  assert.equal(todoDayKey(new Date(ws.calendarAnchor)), '2027-02-06');
});

test('todo_calendar.json has identical 5 keys and placeholders across all 4 locales', () => {
  const expectedKeys = [
    'phone_calendar_year',
    'phone_calendar_prev',
    'phone_calendar_next',
    'phone_calendar_up',
    'phone_calendar_year_month_todos'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/todo_calendar.json`, import.meta.url), 'utf8'));
    assert.ok(Array.isArray(raw.string));
    const names = raw.string.map((entry) => entry.name);
    assert.deepEqual(names, expectedKeys, `${locale} keys mismatch`);
    const byName = new Map(raw.string.map((entry) => [entry.name, entry.value]));
    for (const k of expectedKeys) {
      assert.ok(typeof byName.get(k) === 'string' && byName.get(k).length > 0, `${locale} empty ${k}`);
    }
    assert.ok(byName.get('phone_calendar_up').includes('{period}'), `${locale} missing {period}`);
    assert.ok(byName.get('phone_calendar_year_month_todos').includes('{month}'), `${locale} missing {month}`);
    assert.ok(byName.get('phone_calendar_year_month_todos').includes('{count}'), `${locale} missing {count}`);
  }
});

test('TodoCalendarYearView and TodoWorkspacePage preserve invariants and wire Wave 24B selectors', () => {
  const yearView = readFileSync(new URL('../entry/src/main/ets/components/TodoCalendarYearView.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(yearView, /#[0-9A-Fa-f]{6,8}\b/);
  assert.match(yearView, /@ComponentV2/);
  assert.match(yearView, /List\(\{\s*scroller:\s*this\.scroller,\s*space:\s*Tokens\.spaceL/);
  assert.match(yearView, /\.cachedCount\(3\)/);
  assert.match(yearView, /\.id\('todos\.calendar\.year'\)/);
  assert.match(yearView, /this\.compact\s*&&\s*this\.env\.fontScale\s*>=\s*1\.75/);
  assert.match(yearView, /todos\.calendar\.year\.lunar\./);
  assert.match(yearView, /todos\.calendar\.year\.month\./);

  const page = readFileSync(new URL('../entry/src/main/ets/components/TodoWorkspacePage.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(page, /#[0-9A-Fa-f]{6,8}\b/);
  assert.match(page, /TodoCalendarYearView\(/);
  assert.match(page, /todos\.calendar\.up/);
  assert.match(page, /todos\.calendar\.lunar\.header/);
  assert.match(page, /PinchGesture\(\{\s*fingers:\s*2\s*\}\)/);
  assert.match(page, /PanGesture\(\{\s*direction:\s*PanDirection\.Horizontal/);
});
