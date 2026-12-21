import { abilityDelegatorRegistry, Component, Driver, ON, On } from '@kit.TestKit';
import { fileIo } from '@kit.CoreFileKit';
import { describe, expect, it } from '@ohos/hypium';
import { nativeTestContext } from './NativeContext';
import { fixtureArgument } from './NativeTransport.test';
import { meetsWcagAA, resolveMorphVisualMetricsFromBand } from '../../../main/ets/core/VisualMorphMatrix';
import { solveThreePaneBudget } from '../../../main/ets/core/WorkstationLayout';
import { resolveFoldTargetKey, resolveHoverFlexLayout } from '../../../main/ets/core/HoverFlexContinuity';
import {
  ARKUI_SOURCE_TOOL_MOUSE,
  ARKUI_SOURCE_TOOL_TOUCHPAD,
  ARKUI_SOURCE_TYPE_MOUSE,
  classifyPointerSource,
  isPrecisionPointer
} from '../../../main/ets/core/PeripheralInput';
import { containsSensitiveShareData, isSafeHarmonyShareFileUri } from '../../../main/ets/core/HarmonySharePayload';
import { decodeContinuationState, encodeContinuationState } from '../../../main/ets/core/ContinuationState';
import { extractSafeWidgetProvider, sanitizeWidgetId } from '../../../main/ets/core/WidgetCards';
import { normalizeTimestampToIso, compareIsoNano } from '../../../main/ets/core/MainChatBackgroundDetach';
import { BoundedLruMap, planMemoryTrim, resolveListCachedCount } from '../../../main/ets/core/RuntimeMemoryBudget';
import { MarkdownRenderMemoryCache } from '../../../main/ets/core/MarkdownRenderCache';
import { ConversationMarkdownCache } from '../../../main/ets/core/Markdown';
import {
  PlanPermissionReview,
  computePlanStartReadiness,
  isOwnerConfirmablePreview,
  normalizeConfirmUnverifiedIndices,
  ownerConfirmedRowIndices,
  parseTaskPermissionPreview,
  permissionBlockedReasonKey,
  previewToWireObject
} from '../../../main/ets/core/ExecutionPermission';
import { ShellBannerMetrics } from '../../../main/ets/models/ShellBannerMetrics';

function logW79(message: string): void {
  console.error('[Wave79Acceptance] ' + message);
}

function colorModeLabel(): string {
  return fixtureArgument('cardDark') === '1' ? 'dark' : 'light';
}

async function captureW79Shot(driver: Driver, tag: string): Promise<void> {
  const mode = colorModeLabel();
  const path = nativeTestContext().filesDir + '/w79_' + mode + '_' + tag + '.png';
  try {
    await driver.delayMs(400);
    const ok = await driver.screenCap(path);
    expect(ok).assertTrue();
    const stat = fileIo.statSync(path);
    expect(stat.size > 0).assertTrue();
    logW79('SHOT:' + path + ' ok=true bytes=' + String(stat.size));
  } catch (err) {
    throw new Error('Screenshot capture failed for ' + tag + ': ' + String(err));
  }
}

async function tryFindId(driver: Driver, id: string, timeoutMs: number): Promise<Component | undefined> {
  try {
    const found = await driver.waitForComponent(ON.id(id), timeoutMs);
    return found ?? undefined;
  } catch (_) {
    return undefined;
  }
}

async function tryWaitForGone(driver: Driver, id: string, timeoutMs: number): Promise<boolean> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const found = await driver.findComponent(ON.id(id));
    if (!found) return true;
    await driver.delayMs(150);
  }
  return false;
}

async function waitForGone(driver: Driver, id: string, timeoutMs: number): Promise<void> {
  const gone = await tryWaitForGone(driver, id, timeoutMs);
  if (!gone) {
    throw new Error('Timed out waiting for component to disappear: ' + id);
  }
}

async function scrollSearchContainers(
  driver: Driver,
  containerType: string,
  target: On,
  step: string,
  down: boolean = true,
  deadline: number = Number.POSITIVE_INFINITY
): Promise<Component | undefined> {
  if (Date.now() >= deadline) return undefined;
  try {
    const scrollers = await driver.findComponents(ON.type(containerType));
    if (Date.now() >= deadline || !Array.isArray(scrollers)) return undefined;
    for (let i = scrollers.length - 1; i >= 0; i--) {
      if (Date.now() >= deadline) return undefined;
      const scroller = scrollers[i];
      try {
        const bounds = await scroller.getBounds();
        if (Date.now() >= deadline) return undefined;
        const width = bounds.right - bounds.left;
        const height = bounds.bottom - bounds.top;
        if (height < 200 || width < 100) continue;
        const offset = Math.min(320, Math.max(80, Math.floor(height * 0.25)));
        const hit = await scroller.scrollSearch(target, down, offset);
        // Cooperative deadline: do not start further searches or accept late hits after deadline exhaustion.
        if (Date.now() >= deadline) return undefined;
        if (hit) return hit;
      } catch (err) {
        logW79(step + ' ' + containerType + '[' + i + '] scrollSearch(' + String(down) + ') err=' + String(err));
      }
    }
  } catch (_) {}
  return undefined;
}

async function waitOrScrollForId(
  driver: Driver,
  id: string,
  timeoutMs: number = 6000,
  step: string = 'waitOrScrollForId'
): Promise<Component | undefined> {
  const deadline = Date.now() + Math.max(0, timeoutMs);
  const matcher = ON.id(id);
  const directWait = Math.min(Math.max(0, deadline - Date.now()), 2000);
  const direct = await tryFindId(driver, id, directWait);
  if (Date.now() >= deadline) return undefined;
  if (direct) return direct;

  const listDown = await scrollSearchContainers(driver, 'List', matcher, step, true, deadline);
  if (listDown) return listDown;
  if (Date.now() >= deadline) return undefined;

  const scrollDown = await scrollSearchContainers(driver, 'Scroll', matcher, step, true, deadline);
  if (scrollDown) return scrollDown;
  if (Date.now() >= deadline) return undefined;

  try {
    const displaySize = await driver.getDisplaySize();
    const x = Math.floor(displaySize.x / 2);
    const yHigh = Math.floor(displaySize.y * 0.35);
    const yLow = Math.floor(displaySize.y * 0.72);
    for (let swipeIdx = 0; swipeIdx < 3 && Date.now() < deadline; swipeIdx++) {
      await driver.swipe(x, yLow, x, yHigh, 1400);
      if (Date.now() >= deadline) break;
      await driver.delayMs(250);
      if (Date.now() >= deadline) break;
      const hit = await driver.findComponent(matcher);
      if (Date.now() >= deadline) return undefined;
      if (hit) return hit;
    }
  } catch (err) {
    logW79(step + ' swipe failed for ' + id + ': ' + String(err));
  }
  const remaining = deadline - Date.now();
  if (remaining <= 0) return undefined;
  const finalHit = await tryFindId(driver, id, Math.min(remaining, 1500));
  if (Date.now() >= deadline) return undefined;
  return finalHit;
}

async function dismissPermissionDialogs(driver: Driver): Promise<void> {
  const ids: readonly string[] = ['permission_dialog_allow_button', 'Paf.Permission.button_confirm'];
  for (let round = 0; round < 3; round++) {
    let clicked = false;
    for (const id of ids) {
      const btn = await tryFindId(driver, id, 400);
      if (btn) {
        try {
          await btn.click();
          await driver.delayMs(350);
          clicked = true;
        } catch (_) {}
      }
    }
    if (!clicked) break;
  }
}

async function launchDemo(driver: Driver, bundleName: string): Promise<void> {
  const delegator = abilityDelegatorRegistry.getAbilityDelegator();
  await delegator.startAbility({
    bundleName,
    moduleName: 'entry',
    abilityName: 'EntryAbility'
  });
  await driver.delayMs(1200);
  let demoBtn: Component | undefined = undefined;
  let alreadyDemo = false;
  const startDeadline = Date.now() + 30000;
  while (Date.now() < startDeadline) {
    demoBtn = await tryFindId(driver, 'welcome.demo', 400);
    if (demoBtn) break;
    const strip = await tryFindId(driver, 'demo.banner.strip', 400);
    if (strip) {
      alreadyDemo = true;
      break;
    }
    try {
      await driver.delayMs(250);
    } catch (err) {
      throw new Error('Launch poll delay failed: ' + String(err));
    }
  }
  if (!alreadyDemo && demoBtn) {
    await dismissPermissionDialogs(driver);
    await demoBtn.click();
    await driver.delayMs(900);
    await dismissPermissionDialogs(driver);
    let tourBtn = await tryFindId(driver, 'tour.demo', 2500);
    if (!tourBtn) {
      try {
        const size = await driver.getDisplaySize();
        const x = Math.floor(size.x / 2);
        await driver.swipe(x, Math.floor(size.y * 0.7), x, Math.floor(size.y * 0.35), 1200);
        await driver.delayMs(300);
      } catch (_) {}
      tourBtn = await tryFindId(driver, 'tour.demo', 2500);
    }
    if (tourBtn) {
      await tourBtn.click();
      await driver.delayMs(1200);
      await dismissPermissionDialogs(driver);
    }
  }
  // Fail closed if the active profile is not Demo mode BEFORE any navigation, theme switch, or screenshot.
  logW79('launchDemo state alreadyDemo=' + String(alreadyDemo) + ' demoBtn=' + String(demoBtn !== undefined));
  const demoStrip = await tryFindId(driver, 'demo.banner.strip', 15000);
  expect(demoStrip !== undefined).assertTrue();
  const paletteTrigger = await tryFindId(driver, 'shell.quick.palette', 10000);
  expect(paletteTrigger !== undefined).assertTrue();
}

async function ensureThemeMode(driver: Driver, wantDark: boolean): Promise<void> {
  const targetId = wantDark ? 'demo.theme.dark' : 'demo.theme.light';
  const currentDark = await tryFindId(driver, 'demo.theme.dark', 1500);
  const currentLight = await tryFindId(driver, 'demo.theme.light', 1500);
  expect(currentDark !== undefined || currentLight !== undefined).assertTrue();
  const isCurrentlyDark = currentDark !== undefined;
  if (isCurrentlyDark !== wantDark) {
    const opened = await openPalette(driver, 'Dark');
    expect(opened).assertTrue();
    const themeItem = await tryFindId(driver, 'quick.palette.item.action:toggle_theme', 5000);
    expect(themeItem !== undefined).assertTrue();
    try {
      await themeItem!.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000);
      await driver.delayMs(600);
    } catch (err) {
      throw new Error('Theme toggle failed: ' + String(err));
    }
  }
  const verified = await tryFindId(driver, targetId, 4000);
  expect(verified !== undefined).assertTrue();
  logW79('theme verified target=' + (wantDark ? 'dark' : 'light') + ' toggled=' + String(isCurrentlyDark !== wantDark));
}

async function openPalette(driver: Driver, query: string): Promise<boolean> {
  await tryWaitForGone(driver, 'quick.palette.sheet', 3000);
  for (let i = 0; i < 4; i++) {
    const closeTask = await tryFindId(driver, 'core_tasks.detail.close', 300);
    if (closeTask) {
      await closeTask.click();
      await waitForGone(driver, 'core_tasks.detail.close', 2500);
    }
    const closeAct = await tryFindId(driver, 'activity.close', 300);
    if (closeAct) {
      await closeAct.click();
      await waitForGone(driver, 'activity.close', 2500);
    }
    const trigger = await tryFindId(driver, 'shell.quick.palette', 1000);
    if (trigger) {
      await trigger.click();
      break;
    }
    const back = await tryFindId(driver, 'shell.back', 700);
    if (back) {
      await back.click();
      await driver.delayMs(350);
    }
  }
  const sheet = await tryFindId(driver, 'quick.palette.sheet', 5000);
  if (!sheet) return false;
  const search = await tryFindId(driver, 'quick.palette.search', 4000);
  if (!search) return false;
  if (query.length > 0) {
    try {
      await search.inputText(query, { paste: true, addition: false });
    } catch (_) {
      await search.inputText(query);
    }
    await driver.delayMs(400);
  }
  return true;
}

export function wave79CoreTests(): void {
  describe('Wave79CoreE2E', (): void => {
    it('verifies_waves_66_to_78_core_contracts_on_api26', 0, (): void => {
      // Wave 71: VisualMorphMatrix + WCAG AA contrast
      const slab = resolveMorphVisualMetricsFromBand('slab', 'standard', true, false);
      const tri = resolveMorphVisualMetricsFromBand('tri_fold', 'standard', false, true);
      expect(tri.readingMaxWidthVp >= slab.readingMaxWidthVp).assertTrue();
      expect(meetsWcagAA('#FF000000', '#FFFFFFFF', false)).assertTrue();

      // Wave 67: Three-pane budget
      const budget3 = solveThreePaneBudget({
        windowWidthVp: 1080,
        railWidthVp: 64,
        preferredMasterWidthVp: 260,
        masterMinVp: 220,
        masterMaxVp: 340,
        detailMinVp: 360,
        preferredInspectorWidthVp: 320,
        inspectorMinVp: 260,
        inspectorMaxVp: 420,
        wantsInspector: true,
        supportsInspector: true,
        userCollapsed: false
      });
      expect(budget3.masterWidth + budget3.detailWidth + budget3.inspectorWidth <= 1080).assertTrue();
      expect(budget3.detailWidth >= 360).assertTrue();

      // Wave 68: HoverFlexContinuity
      const hover = resolveHoverFlexLayout({
        hoverMode: true,
        windowHeightVp: 760,
        creaseTopVp: 370,
        creaseHeightVp: 20,
        keyboardHeightVp: 0,
        safeTopVp: 24,
        safeBottomVp: 16
      });
      expect(hover.active).assertTrue();
      expect(resolveFoldTargetKey(['s1', 's2'], 's2', 's1')).assertEqual('s1');
      expect(resolveFoldTargetKey(['s1', 's2'], 's2', '')).assertEqual('s2');

      // Wave 70/71: PeripheralInput SourceTool enum alignment (API 26)
      expect(ARKUI_SOURCE_TOOL_MOUSE).assertEqual(3);
      expect(ARKUI_SOURCE_TOOL_TOUCHPAD).assertEqual(4);
      expect(isPrecisionPointer(classifyPointerSource(ARKUI_SOURCE_TOOL_MOUSE, ARKUI_SOURCE_TYPE_MOUSE))).assertTrue();

      // Wave 73/75: WidgetCards + ContinuationState + HarmonyShare redaction
      expect(sanitizeWidgetId('ok_id-1')).assertEqual('ok_id-1');
      expect(extractSafeWidgetProvider('https://evil.example/x')).assertEqual('');
      expect(containsSensitiveShareData('Bearer sk-1234567890abcdef1234567890')).assertTrue();
      expect(isSafeHarmonyShareFileUri('file://com.other.app/data/storage/el2/base/secret.txt', 'com.example.persona.harmony')).assertFalse();
      expect(isSafeHarmonyShareFileUri('file://com.example.persona.harmony/data/storage/el2/base/ok.txt', 'com.example.persona.harmony')).assertTrue();
      const encoded = encodeContinuationState({
        section: 1,
        routeKind: 'session',
        machineId: 'm1',
        sessionId: 's1',
        draftPreview: 'hello',
        workbenchTab: 0,
        inspectorOpen: true,
        demoMode: false,
        profileScope: 'scope-a',
        managerId: 'mgr-1'
      });
      const decoded = decodeContinuationState(encoded);
      expect(decoded !== undefined).assertTrue();
      expect(decoded?.version).assertEqual(2);
      expect(decoded?.inspectorOpen).assertTrue();

      // Wave 77: MainChatBackgroundDetach timestamp ordering
      const t1 = normalizeTimestampToIso('2026-12-20T10:00:00.000000001Z');
      const t2 = normalizeTimestampToIso('2026-12-20T10:00:00.000000002Z');
      expect(compareIsoNano(t2, t1) > 0).assertTrue();

      // Wave 78: RuntimeMemoryBudget + caches
      const crit = planMemoryTrim(2, 3, false);
      expect(crit.tier).assertEqual('critical');
      expect(crit.renderCacheTargetBytes).assertEqual(0);
      expect(resolveListCachedCount('transcript', 3, 'critical')).assertEqual(1);

      const lru = new BoundedLruMap<string, number>(2);
      lru.set('a', 1);
      lru.set('b', 2);
      expect(lru.get('a')).assertEqual(1);
      lru.set('c', 3);
      expect(lru.has('b')).assertFalse();

      const rc = new MarkdownRenderMemoryCache(300, 4);
      expect(rc.storeSuccessChecked({ key: 'bad', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: Number.NaN }).admitted).assertFalse();
      expect(rc.storeSuccessChecked({ key: 'big', kind: 'mermaid', widthVp: 1, heightVp: 1, byteCost: 301 }).admitted).assertFalse();
      expect(rc.byteSize()).assertEqual(0);

      const mc = new ConversationMarkdownCache();
      mc.parse('keep', false);
      let limitStr = '';
      for (let i = 0; i < 128 * 1024; i++) limitStr += 'x';
      expect(mc.parse(limitStr, true).length >= 1).assertTrue();
      expect(mc.entryCount()).assertEqual(1);

      // Wave 80: plan-owner-confirm-unverified (#36342/#36358/#36370)
      const unverifiedRaw: Record<string, Object> = {
        'requested': 'bypassPermissions',
        'effective': '',
        'source': 'role',
        'reason': 'unverified',
        'owner_confirmable': true,
        'revision': 'rev-w80-1',
        'allowed_modes': ['bypassPermissions'],
        'machine': 'm1',
        'workspace': '/repo',
        'launcher': 'claude-wrap',
        'agent': 'claude'
      };
      const parsedPreview = parseTaskPermissionPreview(unverifiedRaw);
      expect(parsedPreview.owner_confirmable).assertEqual(true);
      expect(isOwnerConfirmablePreview(parsedPreview)).assertTrue();
      expect(permissionBlockedReasonKey('unverified')).assertEqual('perm_reason_unverified');
      const serialized = previewToWireObject(parsedPreview);
      expect(serialized['owner_confirmable']).assertEqual(true);

      const nonConfirmableRaw: Record<string, Object> = {
        'requested': 'plan',
        'effective': '',
        'source': 'role',
        'reason': 'unverified',
        'owner_confirmable': true,
        'revision': 'rev-plan',
        'allowed_modes': ['plan'],
        'machine': 'm1',
        'workspace': '/repo',
        'launcher': 'claude-wrap',
        'agent': 'claude'
      };
      const nonConfirmable = parseTaskPermissionPreview(nonConfirmableRaw);
      expect(isOwnerConfirmablePreview(nonConfirmable)).assertFalse();

      const review: PlanPermissionReview = {
        permissions: [parsedPreview, nonConfirmable],
        ready_count: 0,
        blocked_count: 2
      };
      const staleReadiness = computePlanStartReadiness(review, 2, { '0': 'rev-stale' });
      expect(staleReadiness.readyCount).assertEqual(0);
      expect(staleReadiness.blockedCount).assertEqual(2);
      expect(staleReadiness.allBlocked).assertTrue();
      expect(ownerConfirmedRowIndices(review, { '0': 'rev-stale' }).length).assertEqual(0);

      const confirmedReadiness = computePlanStartReadiness(review, 2, { '0': 'rev-w80-1', '1': 'rev-plan' });
      expect(confirmedReadiness.readyCount).assertEqual(1);
      expect(confirmedReadiness.blockedCount).assertEqual(1);
      expect(confirmedReadiness.allBlocked).assertFalse();
      expect(confirmedReadiness.confirmedIndices.length).assertEqual(1);
      expect(confirmedReadiness.confirmedIndices[0]).assertEqual(0);
      const norm = normalizeConfirmUnverifiedIndices([2, -1, 0, 2, Number.NaN]);
      expect(norm.length).assertEqual(2);
      expect(norm[0]).assertEqual(0);
      expect(norm[1]).assertEqual(2);

      // Wave 80 (R2-F04): ShellBannerMetrics full multi-row lifecycle contract on API 26 runtime
      const bm = new ShellBannerMetrics();
      expect(bm.activeRecordingBannerTopPadding(4)).assertEqual(4);
      bm.setDemoStripHeight(44);
      bm.syncCallOverlay(true, false, true, 0);
      bm.setCallPillHeight(40);
      const oneRowPad = bm.activeRecordingBannerTopPadding(4);
      bm.setCallPillHeight(88);
      const twoRowPad = bm.activeRecordingBannerTopPadding(4);
      expect(twoRowPad >= oneRowPad + 48).assertTrue();
      bm.setCallPillHeight(148);
      const threeRowPad = bm.activeRecordingBannerTopPadding(4);
      expect(threeRowPad >= twoRowPad + 60).assertTrue();
      // Contraction check under identical demoStripHeight (44): 3 rows -> 2 rows
      bm.setCallPillHeight(88);
      const reducedPad = bm.activeRecordingBannerTopPadding(4);
      expect(reducedPad < threeRowPad).assertTrue();
      expect(reducedPad).assertEqual(twoRowPad);
      bm.setDemoStripHeight(76);
      bm.setCallPillHeight(84);
      const callTop32 = bm.callReturnPillTopPadding();
      const recPad32 = bm.activeRecordingBannerTopPadding(4);
      expect(callTop32 >= 82).assertTrue();
      expect(76 + recPad32 >= callTop32 + 84 + 6).assertTrue();
      bm.syncCallOverlay(false, false, true, 0);
      expect(bm.callPillHeightVp).assertEqual(0);
      expect(bm.activeRecordingBannerTopPadding(4)).assertEqual(4);
      bm.syncCallOverlay(true, false, true, 56);
      expect(bm.callReturnPillTopPadding() >= 56).assertTrue();
      bm.reset();
      expect(bm.activeRecordingBannerTopPadding(4)).assertEqual(4);
    });
  });
}

export function wave79VisualTests(): void {
  describe('Wave79VisualAcceptance', (): void => {
    it('verifies_live_ui_surfaces_repeat_rebinding_and_captures_screenshots', 0, async (): Promise<void> => {
      if (fixtureArgument('wave79Visual') !== '1') {
        throw new Error('Wave79VisualAcceptance requires -s wave79Visual 1');
      }
      const driver = Driver.create();
      const args = abilityDelegatorRegistry.getArguments();
      const bundleName = args.bundleName || 'com.example.persona.harmony';
      await launchDemo(driver, bundleName);
      logW79('launchDemo done mode=' + colorModeLabel());

      await ensureThemeMode(driver, fixtureArgument('cardDark') === '1');

      // Ensure Main Chat / Assistant is shown before measuring banners or capturing 01_main_chat
      const openedAssistant = await openPalette(driver, 'Assistant');
      expect(openedAssistant).assertTrue();
      const personaItem = await tryFindId(driver, 'quick.palette.item.workspace:persona', 4000);
      expect(personaItem !== undefined).assertTrue();
      await personaItem!.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000);
      const mainChatSurface = (await tryFindId(driver, 'chat.decisions.position', 6000)) ??
        (await tryFindId(driver, 'chat.transcript', 1500)) ??
        (await tryFindId(driver, 'chat.composer', 1500));
      expect(mainChatSurface !== undefined).assertTrue();
      const strayTasksSearch = await tryFindId(driver, 'core_tasks.search', 200);
      const strayAgentsRepo = await tryFindId(driver, 'agents.repo.session', 200);
      expect(!strayTasksSearch).assertTrue();
      expect(!strayAgentsRepo).assertTrue();
      logW79('main chat verified');

      // Verify full 3-banner surface stack has zero vertical overlap (zero negative tolerance)
      const demoStrip = await tryFindId(driver, 'demo.banner.strip', 4000);
      const callContainer = await tryFindId(driver, 'call.return.container', 4000);
      const recBanner = await tryFindId(driver, 'shell.active_recording.banner', 4000);
      expect(demoStrip !== undefined).assertTrue();
      expect(callContainer !== undefined).assertTrue();
      expect(recBanner !== undefined).assertTrue();
      const demoBounds = await demoStrip!.getBounds();
      const callBounds = await callContainer!.getBounds();
      const recBounds = await recBanner!.getBounds();
      logW79('banner bounds demo.bottom=' + String(demoBounds.bottom) +
        ' call.top=' + String(callBounds.top) +
        ' call.bottom=' + String(callBounds.bottom) +
        ' rec.top=' + String(recBounds.top));
      expect(callBounds.top >= demoBounds.bottom).assertTrue();
      expect(recBounds.top >= callBounds.bottom).assertTrue();

      // 01: Main chat
      await captureW79Shot(driver, '01_main_chat');

      // Wide/unfolded inspector check (fail-closed when expected or when toggle is present)
      const expectInspector = fixtureArgument('wave79ExpectInspector') === '1';
      const inspToggle = (await tryFindId(driver, 'shell.fold.inspector', expectInspector ? 4000 : 1500)) ??
        (await tryFindId(driver, 'fold.inspector.toggle', expectInspector ? 1500 : 800));
      if (expectInspector) {
        expect(inspToggle !== undefined).assertTrue();
      }
      if (inspToggle) {
        const alreadyOpen = await tryFindId(driver, 'fold.inspector.panel', 500);
        if (!alreadyOpen) {
          await inspToggle.click();
        }
        const panel = await tryFindId(driver, 'fold.inspector.panel', 4000);
        expect(panel !== undefined).assertTrue();
        logW79('fold.inspector.panel present=true');
        await captureW79Shot(driver, '06_wide_workspace');
        if (!alreadyOpen) {
          const closeInsp = (await tryFindId(driver, 'fold.inspector.close', 1000)) ?? inspToggle;
          try {
            await closeInsp.click();
          } catch (err) {
            throw new Error('Closing inspector failed: ' + String(err));
          }
          await waitForGone(driver, 'fold.inspector.panel', 4000);
        }
      }

      // 02: CoreTasks list + live RepeatItem rebinding + @Computed displayedTasks search invalidation
      const openedTodosPalette = await openPalette(driver, 'Todos');
      expect(openedTodosPalette).assertTrue();
      const todosItem = await tryFindId(driver, 'quick.palette.item.workspace:todos', 5000);
      expect(todosItem !== undefined).assertTrue();
      await todosItem!.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000);
      const releaseRow = await tryFindId(driver, 'core_tasks.row.demo-todo-release', 6000);
      expect(releaseRow !== undefined).assertTrue();
      await captureW79Shot(driver, '02_core_tasks_list');
      logW79('todos opened');

      // Open task A -> verify workflow -> close -> open task B -> verify PR auth notice
      await releaseRow!.click();
      await driver.delayMs(600);
      const wf = await waitOrScrollForId(driver, 'core_tasks.detail.workflow', 30000, 'release_workflow');
      expect(wf !== undefined).assertTrue();
      await captureW79Shot(driver, '02b_core_tasks_release_detail');
      logW79('release ok');
      const closeRelease = await tryFindId(driver, 'core_tasks.detail.close', 1500);
      if (closeRelease) {
        await closeRelease.click();
        await waitForGone(driver, 'core_tasks.detail.close', 4000);
        await driver.delayMs(800);
      }

      const docsRow = await tryFindId(driver, 'core_tasks.row.demo-todo-docs', 6000);
      expect(docsRow !== undefined).assertTrue();
      await docsRow!.click();
      await driver.delayMs(600);
      const notice = await waitOrScrollForId(driver, 'core_tasks.detail.delivery_pr_auth_notice', 20000, 'docs_pr_auth_notice');
      expect(notice !== undefined).assertTrue();
      await captureW79Shot(driver, '02c_core_tasks_docs_detail');
      logW79('docs ok');
      const closeDocs = await tryFindId(driver, 'core_tasks.detail.close', 1500);
      if (closeDocs) {
        await closeDocs.click();
        await waitForGone(driver, 'core_tasks.detail.close', 4000);
        await driver.delayMs(800);
      }

      // Live search invalidation check ('notes' matches demo-todo-docs only)
      const searchBox = await tryFindId(driver, 'core_tasks.search', 3000);
      expect(searchBox !== undefined).assertTrue();
      try {
        await searchBox!.inputText('notes', { paste: true, addition: false });
      } catch (_) {
        await searchBox!.inputText('notes');
      }
      await driver.delayMs(500);
      // Dismiss soft keyboard so filtered task cards are clearly visible in the screenshot.
      try {
        await driver.pressBack();
        await driver.delayMs(500);
      } catch (_) {}
      const stillInTasks = await tryFindId(driver, 'core_tasks.search', 2000);
      expect(stillInTasks !== undefined).assertTrue();
      const filteredDocs = await tryFindId(driver, 'core_tasks.row.demo-todo-docs', 4000);
      const filteredRelease = await driver.findComponent(ON.id('core_tasks.row.demo-todo-release'));
      expect(filteredDocs !== undefined).assertTrue();
      expect(!filteredRelease).assertTrue();
      logW79('search notes ok docs=' + String(filteredDocs !== undefined) + ' releaseGone=' + String(!filteredRelease));
      await captureW79Shot(driver, '03_core_tasks_search');
      const clearBox = await tryFindId(driver, 'core_tasks.search', 2000);
      expect(clearBox !== undefined).assertTrue();
      await clearBox!.clearText();
      await driver.delayMs(400);

      // 04: Agents list — mandatory; wait for positive content first, then assert zero late error/empty states
      const openedAgents = await openPalette(driver, 'Agents');
      expect(openedAgents).assertTrue();
      const agentsItem = await tryFindId(driver, 'quick.palette.item.workspace:agents', 4000);
      expect(agentsItem !== undefined).assertTrue();
      await agentsItem!.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000);
      const releaseRepo = await driver.waitForComponent(ON.text('ReleaseDesk'), 6000);
      const reviewAgent = (await tryFindId(driver, 'agents.repo.session', 2500)) ??
        (await driver.findComponent(ON.text('Review release checks'))) ??
        (await driver.findComponent(ON.text('Prepare the changelog')));
      expect(releaseRepo !== undefined).assertTrue();
      expect(reviewAgent !== undefined && reviewAgent !== null).assertTrue();
      await driver.delayMs(400);
      const projectErr = await driver.findComponent(ON.text('The project list could not be loaded.'));
      const opErr = await driver.findComponent(ON.text('Could not complete the operation'));
      const emptyProjects = await driver.findComponent(ON.text('No projects on the connected computers yet.'));
      expect(!projectErr).assertTrue();
      expect(!opErr).assertTrue();
      expect(!emptyProjects).assertTrue();
      logW79('agents ok errGone=' + String(!projectErr && !opErr && !emptyProjects) +
        ' releaseRepo=' + String(releaseRepo !== undefined) +
        ' reviewAgent=' + String(reviewAgent !== undefined && reviewAgent !== null));
      await captureW79Shot(driver, '04_agents_list');

      // 05: Background Activity sheet (trigger optional per posture; once clicked, destination is mandatory)
      const bgTrigger = (await tryFindId(driver, 'inbox-background-activity', 1000)) ??
        (await tryFindId(driver, 'background-activity-menu', 800));
      if (bgTrigger) {
        await bgTrigger.click();
        const scroll = await tryFindId(driver, 'activity.scroll', 4000);
        expect(scroll !== undefined).assertTrue();
        logW79('activity.scroll present=true');
        await captureW79Shot(driver, '05_background_activity');
        const closeAct = await tryFindId(driver, 'activity.close', 1200);
        if (closeAct) {
          await closeAct.click();
          await waitForGone(driver, 'activity.close', 2500);
        }
      } else {
        logW79('optional background-activity trigger not visible in current posture');
      }
    });
  });
}

export default function wave79AcceptanceTests(): void {
  wave79CoreTests();
  if (fixtureArgument('wave79Visual') === '1') {
    wave79VisualTests();
  }
}
