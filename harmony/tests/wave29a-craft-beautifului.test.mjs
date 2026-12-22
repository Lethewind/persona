import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, resolve } from 'node:path';

import {
  APPROVAL_AUTO_ADVANCE_DELAY_MS,
  DELIBERATE_TAP_COOLDOWN_MS,
  DELIBERATE_TAP_DRAG_THRESHOLD_VP,
  canSubmitAllApprovalSteps,
  computeHorizontalEdgeFade,
  computePixelGridOpacities,
  computeShimmerPhase,
  computeSurfaceCraft,
  formatLiveElapsedTenths,
  formatOdometerStep,
  hasApprovalStepAnswer,
  isDeliberateTap,
  resolveCollectionVisualState,
  setApprovalCustomText,
  shouldAutoAdvanceApprovalStep,
  smoothstep,
  smoothstepScrimStops,
  toggleApprovalChoice
} from '../entry/src/main/ets/core/VisualCraft.ts';

import {
  computeOnboardingReadiness,
  defaultOnboardingPersistence,
  ONBOARDING_VIEW_STORAGE_KEY,
  parseOnboardingPersistence,
  resolveHubReadinessMachineName,
  selectShellNeedsYouItems,
  serializeOnboardingPersistence,
  shouldDockChecklistSideBySide
} from '../entry/src/main/ets/core/OnboardingReadiness.ts';

const MAIN_DIR = resolve(new URL('../entry/src/main', import.meta.url).pathname);
const ETS_DIR = resolve(MAIN_DIR, 'ets');
const RES_DIR = resolve(MAIN_DIR, 'resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

const readEts = (rel) => readFileSync(resolve(ETS_DIR, rel), 'utf8');

function collectTsEtsFiles(dir) {
  const out = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) out.push(...collectTsEtsFiles(full));
    else if (full.endsWith('.ets') || full.endsWith('.ts')) out.push(full);
  }
  return out;
}

function extractPlaceholders(value) {
  const found = value.match(/\{[a-zA-Z0-9_]+\}/g) || [];
  return Array.from(new Set(found)).sort();
}

test('smoothstep & 8-stop smoothstepScrimStops follow cubic Hermite easing with zero visual kink', () => {
  assert.equal(smoothstep(-0.5), 0);
  assert.equal(smoothstep(0), 0);
  assert.equal(smoothstep(0.5), 0.5);
  assert.equal(smoothstep(1), 1);
  assert.equal(smoothstep(1.5), 1);
  assert.equal(Number(smoothstep(0.25).toFixed(4)), 0.1563);
  assert.equal(Number(smoothstep(0.75).toFixed(4)), 0.8438);

  const stops = smoothstepScrimStops(0, 8, true);
  assert.equal(stops.length, 9, '8 smoothstep intervals produce 9 stops');
  assert.deepEqual(stops[0], { location: 0, alpha: 1 });
  assert.deepEqual(stops[4], { location: 0.5, alpha: 0.5 });
  assert.deepEqual(stops[8], { location: 1, alpha: 0 });
  for (let i = 1; i < stops.length; i++) {
    assert.ok(stops[i].location > stops[i - 1].location, 'locations strictly increase');
    assert.ok(stops[i].alpha < stops[i - 1].alpha, 'alphas strictly decrease');
  }

  const withSolid = smoothstepScrimStops(0.2, 8, true);
  assert.equal(withSolid.length, 10, 'solidFraction prepends opaque 0 anchor');
  assert.deepEqual(withSolid[0], { location: 0, alpha: 1 });
  assert.deepEqual(withSolid[1], { location: 0.2, alpha: 1 });
  assert.deepEqual(withSolid[withSolid.length - 1], { location: 1, alpha: 0 });

  const reversed = smoothstepScrimStops(0, 8, false);
  assert.deepEqual(reversed[0], { location: 0, alpha: 0 });
  assert.deepEqual(reversed[8], { location: 1, alpha: 1 });
});

test('computeHorizontalEdgeFade activates only on scrollable edges and caps fade width to 25%', () => {
  const fits = computeHorizontalEdgeFade(0, 200, 320);
  assert.equal(fits.active, false);
  assert.equal(fits.showLeading, false);
  assert.equal(fits.showTrailing, false);
  assert.equal(fits.fadeWidthVp, 0);

  const atStart = computeHorizontalEdgeFade(0, 560, 320, 24);
  assert.equal(atStart.active, true);
  assert.equal(atStart.showLeading, false);
  assert.equal(atStart.showTrailing, true);
  assert.equal(atStart.leadingOpacity, 0);
  assert.equal(atStart.trailingOpacity, 1);
  assert.equal(atStart.fadeWidthVp, 24);

  const inMiddle = computeHorizontalEdgeFade(120, 560, 320, 24);
  assert.equal(inMiddle.showLeading, true);
  assert.equal(inMiddle.showTrailing, true);
  assert.equal(inMiddle.leadingOpacity, 1);
  assert.equal(inMiddle.trailingOpacity, 1);

  const atEnd = computeHorizontalEdgeFade(240, 560, 320, 24);
  assert.equal(atEnd.showLeading, true);
  assert.equal(atEnd.showTrailing, false);
  assert.equal(atEnd.trailingOpacity, 0);

  const narrow = computeHorizontalEdgeFade(20, 240, 80, 36);
  assert.equal(narrow.fadeFraction, 0.25, 'fade edge must never exceed 25% of narrow viewport');
  assert.equal(narrow.fadeWidthVp, 20);
});

test('computeSurfaceCraft produces layered dual shadows for clay and beautiful with specular top rims and blur', () => {
  const clayCard = computeSurfaceCraft('clay', false, 'card');
  assert.equal(clayCard.hasDualShadow, true);
  assert.deepEqual(clayCard.primaryShadow, { radius: 12, offsetX: 5, offsetY: 8, kind: 'clay_depth' });
  assert.deepEqual(clayCard.secondaryShadow, { radius: 6, offsetX: -4, offsetY: -4, kind: 'highlight' });
  assert.equal(clayCard.rimWidthVp, 1);
  assert.equal(clayCard.hasSpecularTopRim, true);
  assert.equal(clayCard.usesBlurMaterial, false);

  const buiCard = computeSurfaceCraft('beautiful', false, 'card');
  assert.equal(buiCard.hasDualShadow, true);
  assert.deepEqual(buiCard.primaryShadow, { radius: 10, offsetX: 0, offsetY: 5, kind: 'ambient' });
  assert.deepEqual(buiCard.secondaryShadow, { radius: 1.5, offsetX: 0, offsetY: 1, kind: 'key' });
  assert.equal(buiCard.rimWidthVp, 1);
  assert.equal(buiCard.hasSpecularTopRim, true);

  const buiFloating = computeSurfaceCraft('beautiful', true, 'floating');
  assert.equal(buiFloating.hasDualShadow, true);
  assert.equal(buiFloating.usesBlurMaterial, true, 'beautiful floating surfaces must preserve blur material');
  assert.equal(buiFloating.hasSpecularTopRim, true);

  const buiButton = computeSurfaceCraft('beautiful', false, 'button');
  assert.equal(buiButton.hasDualShadow, true);
  assert.equal(buiButton.hasSpecularTopRim, true);

  const glassFloating = computeSurfaceCraft('glass', true, 'floating');
  assert.equal(glassFloating.hasDualShadow, false);
  assert.equal(glassFloating.usesBlurMaterial, true);
  assert.equal(glassFloating.primaryShadow.radius, 14);

  const larkCard = computeSurfaceCraft('lark', false, 'card');
  assert.equal(larkCard.primaryShadow.radius, 0);
  assert.equal(larkCard.hasDualShadow, false);
});

test('shimmer phase, PixelLoader 3x3 opacities, live 0.1s timer, and rolling odometer format accurately', () => {
  const reducedShimmer = computeShimmerPhase(700, 1400, true);
  assert.equal(reducedShimmer.animated, false);
  assert.equal(reducedShimmer.pulseOpacity, 0.55);

  const activeShimmer = computeShimmerPhase(700, 1400, false);
  assert.equal(activeShimmer.animated, true);
  assert.equal(activeShimmer.progress, 0.5);
  assert.equal(activeShimmer.translateFraction, 0);
  assert.ok(activeShimmer.pulseOpacity > 0.7);

  const driveReduced = computePixelGridOpacities('drive', 0.4, true);
  assert.equal(driveReduced.length, 9);
  assert.ok(driveReduced.every((v) => v === 0.15));

  const orbitReduced = computePixelGridOpacities('orbit', 0.4, true);
  assert.equal(orbitReduced[4], 0.07, 'orbit center cell stays permanently dim at 0.07');
  assert.equal(orbitReduced[0], 0.15);

  const driveLive = computePixelGridOpacities('drive', 0.25, false);
  assert.ok(driveLive.some((v) => v > 0.5), 'active chevron wavefront lights cells above resting opacity');

  assert.equal(formatLiveElapsedTenths(0), '0.0s');
  assert.equal(formatLiveElapsedTenths(-50), '0.0s');
  assert.equal(formatLiveElapsedTenths(12340), '12.3s');
  assert.equal(formatLiveElapsedTenths(59990), '59.9s');
  assert.equal(formatLiveElapsedTenths(60000), '1m 0.0s');
  assert.equal(formatLiveElapsedTenths(125050), '2m 5.0s');

  assert.deepEqual(formatOdometerStep(0, 3, 0), { label: '1 / 3', current: 1, total: 3, direction: 'none' });
  assert.deepEqual(formatOdometerStep(1, 3, 0), { label: '2 / 3', current: 2, total: 3, direction: 'up' });
  assert.deepEqual(formatOdometerStep(0, 3, 1), { label: '1 / 3', current: 1, total: 3, direction: 'down' });
  assert.deepEqual(formatOdometerStep(99, 2, 0), { label: '2 / 2', current: 2, total: 2, direction: 'up' });
});

test('OnboardingReadiness computes real setup steps, persistence round-trip, side-by-side docking, and ShellNeedsYou triage', () => {
  const baseSnapshot = {
    connected: false,
    demo: false,
    profileId: 'hub-1',
    onlineMachineCount: 0,
    totalMachineCount: 1,
    firstMachineName: 'Studio-Mac',
    alertsEnabled: false,
    pushRegistered: false,
    conversationCount: 1,
    sessionCount: 0,
    hasSentMessage: false
  };
  const initial = computeOnboardingReadiness(baseSnapshot, defaultOnboardingPersistence());
  assert.equal(initial.completedCount, 0);
  assert.equal(initial.remainingCount, 4);
  assert.equal(initial.blockingRemainingCount, 2);
  assert.equal(initial.allDone, false);
  assert.equal(initial.showHomeCard, true);
  assert.equal(initial.showSettingsRow, true);
  assert.equal(initial.primaryNextStep?.id, 'hub_connected');
  assert.equal(initial.steps[0].status, 'problem');
  assert.equal(initial.steps[1].status, 'problem');
  assert.equal(initial.steps[1].detailArg, 'Studio-Mac');

  const partial = computeOnboardingReadiness({
    ...baseSnapshot,
    connected: true,
    onlineMachineCount: 1,
    alertsEnabled: true
  }, defaultOnboardingPersistence());
  assert.equal(partial.completedCount, 3);
  assert.equal(partial.remainingCount, 1);
  assert.equal(partial.blockingRemainingCount, 0);
  assert.equal(partial.primaryNextStep?.id, 'first_chat');

  const allGreen = computeOnboardingReadiness({
    ...baseSnapshot,
    connected: true,
    onlineMachineCount: 1,
    pushRegistered: true,
    hasSentMessage: true
  }, defaultOnboardingPersistence());
  assert.equal(allGreen.allDone, true);
  assert.equal(allGreen.remainingCount, 0);
  assert.equal(allGreen.showHomeCard, false);
  assert.equal(allGreen.showSettingsRow, false);

  // Demo mode never shows onboarding prompts
  const demoState = computeOnboardingReadiness({ ...baseSnapshot, demo: true }, defaultOnboardingPersistence());
  assert.equal(demoState.showHomeCard, false);
  assert.equal(demoState.showSettingsRow, false);

  // Dismiss hides HomeCard but keeps Settings row until green
  const persistedRaw = serializeOnboardingPersistence({
    dismissed: true,
    completedAt: 0,
    acknowledgedNotificationStep: true
  });
  const parsed = parseOnboardingPersistence(persistedRaw);
  assert.equal(parsed.dismissed, true);
  assert.equal(parsed.acknowledgedNotificationStep, true);
  assert.deepEqual(parseOnboardingPersistence('not-json'), defaultOnboardingPersistence());
  assert.equal(ONBOARDING_VIEW_STORAGE_KEY, 'onboarding.readiness');

  const afterDismiss = computeOnboardingReadiness(baseSnapshot, parsed);
  assert.equal(afterDismiss.showHomeCard, false);
  assert.equal(afterDismiss.showSettingsRow, true);
  assert.equal(afterDismiss.steps[2].status, 'done', 'acknowledgedNotificationStep persists notifications done');

  // Side-by-side docking on wide foldable/tablet postures until setup is green
  assert.equal(shouldDockChecklistSideBySide(360, 'straight', true), false);
  assert.equal(shouldDockChecklistSideBySide(640, 'straight', true), true);
  assert.equal(shouldDockChecklistSideBySide(520, 'dual_unfolded', true), true);
  assert.equal(shouldDockChecklistSideBySide(700, 'trifold_unfolded', false), false);

  // ShellNeedsYou prioritizes unmuted agents first, then Inbox action items newest-first
  const triage = selectShellNeedsYouItems(
    [
      { id: 'a1', kind: 'agent', title: 'Build Agent', summary: 'Approve push', updatedAtMs: 100 },
      { id: 'a2', kind: 'agent', title: 'Muted Agent', summary: 'Quiet', updatedAtMs: 300, muted: true },
      { id: 'a3', kind: 'agent', title: 'Review Agent', summary: 'Question', updatedAtMs: 250 }
    ],
    [
      { id: 'i1', kind: 'inbox', title: 'Mail', summary: 'Action needed', updatedAtMs: 500, triage: 'action' },
      { id: 'i2', kind: 'inbox', title: 'FYI', summary: 'Ignore', updatedAtMs: 600, triage: 'fyi' },
      { id: 'i3', kind: 'inbox', title: 'Done', summary: 'Finished', updatedAtMs: 700, done: true, triage: 'action' },
      { id: 'i4', kind: 'inbox', title: 'Feishu', summary: 'Reply please', updatedAtMs: 400, triage: 'action' }
    ],
    3
  );
  assert.equal(triage.totalCount, 4);
  assert.deepEqual(triage.visible.map((x) => x.id), ['a3', 'a1', 'i1']);
  assert.equal(triage.hiddenCount, 1);
  assert.equal(triage.overflowTarget, 'inbox');
  assert.equal(triage.overflowUsesNeedsYouCopy, false);
});

test('Shell Needs You sends hidden Assistant questions to All Chats', () => {
  const questions = ['one', 'two'].map((id, index) => ({
    id, kind: 'assistant', title: 'Release planning', summary: 'Proceed?', updatedAtMs: index
  }));
  const waitingAgent = { id: 'agent', kind: 'agent', title: 'Review', summary: 'Check needed', updatedAtMs: 10 };
  assert.equal(selectShellNeedsYouItems([waitingAgent], [], 2, true, questions).overflowTarget, 'agents');
  const triage = selectShellNeedsYouItems([waitingAgent], [], 1, true, questions);
  assert.deepEqual(triage.visible.map(item => item.id), ['two']);
  assert.equal(triage.overflowTarget, 'chats');
  assert.equal(triage.overflowUsesNeedsYouCopy, true);
});

test('BeautifulApprovalCard stepper state machine and deliberate-tap guard preserve accuracy', () => {
  const q1 = {
    key: 'env',
    prompt: 'Target environment?',
    multiSelect: false,
    allowsCustom: true,
    choices: [{ key: '0', label: 'Staging' }, { key: '1', label: 'Production' }]
  };
  const q2 = {
    key: 'checks',
    prompt: 'Select checks',
    multiSelect: true,
    allowsCustom: true,
    choices: [{ key: '0', label: 'Unit' }, { key: '1', label: 'Lint' }, { key: '2', label: 'E2E' }]
  };
  let answers = { picks: {}, custom: {} };
  assert.equal(hasApprovalStepAnswer(answers, 'env'), false);
  assert.equal(canSubmitAllApprovalSteps([q1, q2], answers), false);

  // Single choice replaces pick and clears custom text
  answers = setApprovalCustomText(answers, q1, 'Custom env');
  assert.equal(hasApprovalStepAnswer(answers, 'env'), true);
  answers = toggleApprovalChoice(answers, q1, 'Staging');
  assert.deepEqual(answers.picks['env'], ['Staging']);
  assert.equal(answers.custom['env'], '');
  assert.equal(shouldAutoAdvanceApprovalStep(q1, true), true);
  assert.equal(shouldAutoAdvanceApprovalStep(q1, false), false);
  assert.equal(shouldAutoAdvanceApprovalStep(q2, true), false, 'multi-select never auto-advances');

  // Multi-choice toggles cleanly in choice order
  answers = toggleApprovalChoice(answers, q2, 'E2E');
  answers = toggleApprovalChoice(answers, q2, 'Unit');
  assert.deepEqual(answers.picks['checks'], ['Unit', 'E2E']);
  assert.equal(canSubmitAllApprovalSteps([q1, q2], answers), true);
  answers = toggleApprovalChoice(answers, q2, 'Unit');
  assert.deepEqual(answers.picks['checks'], ['E2E']);

  // Deliberate-tap guard rejects drags >= 10vp or taps within 250ms of drag end
  assert.equal(DELIBERATE_TAP_DRAG_THRESHOLD_VP, 10);
  assert.equal(DELIBERATE_TAP_COOLDOWN_MS, 250);
  assert.equal(APPROVAL_AUTO_ADVANCE_DELAY_MS, 480);
  assert.equal(isDeliberateTap(2, false, 500), true);
  assert.equal(isDeliberateTap(0, true, 500), false);
  assert.equal(isDeliberateTap(10, false, 500), false);
  assert.equal(isDeliberateTap(0, false, 120), false);
  assert.equal(isDeliberateTap(0, false, 250), true);
});

test('resolveCollectionVisualState selects skeleton, empty, search-empty, error, and content accurately', () => {
  assert.equal(resolveCollectionVisualState(true, 0, false, false), 'skeleton');
  assert.equal(resolveCollectionVisualState(true, 3, false, false), 'content');
  assert.equal(resolveCollectionVisualState(false, 0, false, true), 'error');
  assert.equal(resolveCollectionVisualState(false, 0, true, false), 'empty_search');
  assert.equal(resolveCollectionVisualState(false, 0, false, false), 'empty_default');
  assert.equal(resolveCollectionVisualState(false, 5, true, false), 'content');
});

test('Wave 29A UI components wire dual shadows, smoothstep EdgeFade, skeletons, empty states, onboarding, LookSample, and BeautifulUI', () => {
  const phoneStyle = readEts('design/PhoneStyle.ets');
  assert.match(phoneStyle, /secondaryShadow\(/);
  assert.match(phoneStyle, /usesBlurMaterial\(/);
  assert.match(phoneStyle, /export struct CraftDualShadowUnderlay/);
  assert.match(phoneStyle, /export struct CraftSpecularTopRim/);
  assert.match(phoneStyle, /Haptics\.tick\(\)/);

  const controls = readEts('design/Controls.ets');
  assert.match(controls, /applyPressedAttribute\(/);
  assert.match(controls, /MotionTokens\.pressScale/);
  assert.match(controls, /Haptics\.tick\(\)/);
  assert.match(controls, /static handlePressTouch\(/);

  const conv = readEts('components/Conversation.ets');
  assert.match(conv, /PhoneStyle\.usesBlurMaterial\(/);
  assert.doesNotMatch(conv, /this\.model\.style !== 'beautiful' \? BlurStyle\.COMPONENT_THICK/);
  const transcript = readEts('components/ConversationTranscriptList.ets');
  assert.match(transcript, /BeautifulSendStatusAccessory\(/);
  const row = readEts('components/ConversationMessageRow.ets');
  assert.match(row, /PixelLoader\(/);
  assert.match(row, /beautifulStyle:\s*this\.messages\.model\.style === 'beautiful'/);

  const work = readEts('components/ConversationWork.ets');
  assert.match(work, /BeautifulThinkingRail\(/);
  assert.match(work, /BeautifulToolChipGroup\(/);

  const decision = readEts('components/InteractionDecisionForm.ets');
  assert.match(decision, /BeautifulApprovalCard\(/);
  assert.match(decision, /PhoneStyle\.usesBlurMaterial\(\)/);

  const index = readEts('pages/Index.ets');
  assert.match(index, /ShellTopScrim\(\{ canvas: topScrimUsesCanvas\(surface, this\.compactHeaderUsesCanvas\(\)\), dark: this\.environment\.dark/);
  assert.match(readEts('components/ShellNavigationHost.ets'), /smoothstepLinearColors\(/);

  for (const rel of ['components/InboxWorkspacePage.ets', 'components/TodoWorkspacePage.ets']) {
    const src = readEts(rel);
    assert.match(src, /EdgeFadeScroller\(/, `${rel} uses EdgeFadeScroller`);
    assert.match(src, /PersonaSkeleton\(/, `${rel} uses PersonaSkeleton`);
    assert.match(src, /PersonaEmptyState\(/, `${rel} uses PersonaEmptyState`);
  }

  for (const rel of ['components/AgentListPage.ets', 'components/PhoneAllChats.ets', 'components/FoldInspectorPanel.ets']) {
    const src = readEts(rel);
    assert.match(src, /PersonaSkeleton\(/, `${rel} uses PersonaSkeleton`);
    assert.match(src, /PersonaEmptyState\(/, `${rel} uses PersonaEmptyState`);
  }

  for (const rel of ['components/AssistantSearchSheet.ets', 'components/SessionTools.ets', 'components/SettingsPage.ets']) {
    assert.match(readEts(rel), /PersonaEmptyState\(/, `${rel} uses PersonaEmptyState`);
  }

  const welcome = readEts('components/AssistantWelcome.ets');
  assert.match(welcome, /ReadinessHomeCard\(/);
  assert.match(welcome, /OnboardingChecklist\(/);
  assert.match(welcome, /ShellNeedsYou\(/);

  const settingsDir = readEts('components/SettingsDirectory.ets');
  assert.match(settingsDir, /ChecklistSettingsRow\(/);
  assert.match(settingsDir, /OnboardingChecklist\(/);

  const appearance = readEts('components/PhoneAppearanceSettings.ets');
  assert.match(appearance, /this\.sample\('settings\.appearance\.style\.preview'\)/);

  // Zero hardcoded hex literals in all new Wave 29A .ets files
  for (const rel of [
    'components/EdgeFade.ets',
    'components/PersonaSkeleton.ets',
    'components/PersonaEmptyState.ets',
    'components/OnboardingChecklist.ets',
    'components/ReadinessHomeCard.ets',
    'components/ShellNeedsYou.ets',
    'components/BeautifulUI.ets'
  ]) {
    const src = readEts(rel);
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} must contain zero hardcoded hex colors`);
  }
});

test('craft_beautifului.json has exact 4-locale parity, placeholder parity, zero collisions, and covers all craft_* tr() calls', () => {
  const maps = new Map();
  for (const loc of LOCALES) {
    const parsed = JSON.parse(readFileSync(resolve(RES_DIR, loc, 'element/craft_beautifului.json'), 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length > 0, `${loc}: craft_beautifului.json must contain strings`);
    const map = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${loc}: empty value for ${entry.name}`);
      assert.equal(map.has(entry.name), false, `${loc}: duplicate key ${entry.name} in craft_beautifului.json`);
      map.set(entry.name, entry.value);
    }
    maps.set(loc, map);
  }

  const baseMap = maps.get('base');
  for (const loc of LOCALES) {
    const locMap = maps.get(loc);
    assert.deepEqual(Array.from(locMap.keys()).sort(), Array.from(baseMap.keys()).sort(), `${loc}: key set mismatch vs base`);
    for (const [key, baseVal] of baseMap.entries()) {
      assert.deepEqual(
        extractPlaceholders(locMap.get(key)),
        extractPlaceholders(baseVal),
        `${loc}: placeholder mismatch for ${key}`
      );
    }
  }

  // Zero key collisions with any other element JSON in base/element/
  const baseElementDir = resolve(RES_DIR, 'base/element');
  for (const file of readdirSync(baseElementDir)) {
    if (!file.endsWith('.json') || file === 'color.json' || file === 'craft_beautifului.json') continue;
    const parsed = JSON.parse(readFileSync(join(baseElementDir, file), 'utf8'));
    if (!Array.isArray(parsed.string)) continue;
    for (const entry of parsed.string) {
      assert.equal(baseMap.has(entry.name), false, `key collision with ${file}: ${entry.name}`);
    }
  }

  // Every tr('craft_*') call or craft_* key literal in ets/ exists in all 4 locales, and zero unused craft_* keys exist
  const referenced = new Set();
  for (const file of collectTsEtsFiles(ETS_DIR)) {
    const src = readFileSync(file, 'utf8');
    for (const match of src.matchAll(/['"](craft_[a-z0-9_]+)['"]/g)) {
      referenced.add(match[1]);
    }
  }
  assert.ok(referenced.size >= 40, `expected >= 40 referenced craft_* keys, found ${referenced.size}`);
  for (const key of referenced) {
    for (const loc of LOCALES) {
      assert.equal(maps.get(loc).has(key), true, `${loc}: missing referenced key ${key}`);
    }
  }
  const unusedKeys = Array.from(baseMap.keys()).filter((k) => !referenced.has(k));
  assert.deepEqual(unusedKeys, [], `unused keys in craft_beautifului.json: ${unusedKeys.join(', ')}`);
});

test('PR #22380 review regressions (#1–#8) and polish invariants stay enforced', () => {
  // #1 Deferred BeautifulUI question cards restore responseFooter with interaction.reopen
  const decision = readEts('components/InteractionDecisionForm.ets');
  assert.match(decision, /private usesBeautifulQuestionStepper\(\):\s*boolean\s*\{\s*return this\.model\.style === 'beautiful' && !this\.readOnly && !this\.deferred &&/);
  assert.match(decision, /if \(this\.supervisorHeld\)[\s\S]{0,400}PhoneStyle\.usesBlurMaterial\(\)/);

  // #2 Memoized stepper questions + identity-only reset + monotonic auto-advance guard
  assert.match(decision, /private cachedStepperKey:\s*string/);
  assert.match(decision, /if \(this\.cachedStepperKey === cacheKey && this\.cachedStepperQuestions\.length > 0\)/);
  assert.match(decision, /identity:\s*'interaction\.bui\.approval\.' \+ this\.request\.id \+ '\.' \+ String\(this\.request\.revision\)/);

  const bui = readEts('components/BeautifulUI.ets');
  assert.match(bui, /@Monitor\('identity'\)\s+requestIdentityChanged\(\)/);
  assert.doesNotMatch(bui, /@Monitor\('questions'\)/);
  assert.match(bui, /if \(!this\.mounted \|\| gen !== this\.autoAdvanceGen \|\| this\.identity !== targetIdentity\) return;/);

  // #3 Zero auto-height Stack wrappers around CraftDualShadowUnderlay or HorizontalEdgeFadeOverlay
  const edgeFade = readEts('components/EdgeFade.ets');
  assert.match(edgeFade, /\.overlay\(this\.edgeOverlay\(\),\s*\{\s*align:\s*Alignment\.Center\s*\}\)/);
  assert.match(edgeFade, /overlayHeight:\s*this\.viewportHeight/);
  assert.doesNotMatch(edgeFade, /Stack\(\{\s*alignContent:\s*Alignment\.Center\s*\}\)\s*\{\s*Scroll\(/);

  const inbox = readEts('components/InboxWorkspacePage.ets');
  assert.match(inbox, /\.overlay\(this\.choiceEdgeOverlay\(\),\s*\{\s*align:\s*Alignment\.Center\s*\}\)/);
  assert.match(inbox, /overlayHeight:\s*this\.choiceViewportH/);

  for (const rel of [
    'components/AssistantWelcome.ets',
    'components/OnboardingChecklist.ets',
    'components/ReadinessHomeCard.ets',
    'components/ShellNeedsYou.ets',
    'components/PhoneAppearanceSettings.ets',
    'components/BeautifulUI.ets',
    'components/PersonaEmptyState.ets'
  ]) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /Stack\([^)]*\)\s*\{\s*CraftDualShadowUnderlay\(/, `${rel} must use .background() instead of Stack around CraftDualShadowUnderlay`);
  }

  // #4 Light <-> Dark theme reactivity in smoothstepLinearColors, EdgeFade, and Index top scrim
  assert.match(edgeFade, /dark:\s*boolean\s*=\s*nativeEnvironment\.dark/);
  assert.match(edgeFade, /@Local private env:\s*NativeEnvironment\s*=\s*nativeEnvironment;/);
  assert.match(edgeFade, /smoothstepLinearColors\(this\.color,\s*true,\s*this\.solidFraction,\s*8,\s*this\.env\.dark\)/);
  assert.match(edgeFade, /smoothstepLinearColors\(this\.fadeColor,\s*true,\s*0,\s*8,\s*this\.env\.dark\)/);

  const index = readEts('pages/Index.ets');
  assert.match(index, /ShellTopScrim\(\{ canvas: topScrimUsesCanvas\(surface, this\.compactHeaderUsesCanvas\(\)\), dark: this\.environment\.dark/);
  assert.match(readEts('components/ShellNavigationHost.ets'), /smoothstepLinearColors\(this\.canvas[\s\S]{0,80}this\.dark\)/);

  // #5 ConversationWork keeps disclosure header for fold / non-thinking narration / providerRetry in BeautifulUI
  const work = readEts('components/ConversationWork.ets');
  assert.match(work, /@Computed get hasBeautifulSupplementalSteps\(\):\s*boolean/);
  assert.match(work, /if \(this\.providerRetry\) return true;/);
  assert.match(work, /if \(step\.kind === 'fold'\) return true;/);
  assert.match(work, /else if \(this\.hasBeautifulSupplementalSteps\)/);

  // #6 Hub readiness resolves human-readable machine name and never exposes raw machine IDs or numeric counts
  assert.equal(
    resolveHubReadinessMachineName('node_abc123', 'node_abc123', 'Studio Mac', undefined, 'Fallback'),
    'Studio Mac'
  );
  assert.equal(
    resolveHubReadinessMachineName('node_xyz', 'node_other', '', (id) => (id === 'node_xyz' ? 'Workstation' : id), ''),
    'Workstation'
  );
  assert.equal(
    resolveHubReadinessMachineName('node_raw', '', '', (id) => id, ''),
    '',
    'raw machine ID must never be returned as display name'
  );
  const unnamedOnline = computeOnboardingReadiness({
    connected: true,
    demo: false,
    profileId: 'hub-1',
    onlineMachineCount: 1,
    totalMachineCount: 1,
    firstMachineName: '',
    alertsEnabled: true,
    pushRegistered: true,
    conversationCount: 2,
    sessionCount: 1,
    hasSentMessage: true,
    hubSteps: [{ id: 'computer', state: 'ok', machine: 'node_raw_123' }]
  }, defaultOnboardingPersistence());
  assert.equal(unnamedOnline.steps[1].detailKey, 'craft_onboarding_step_computer_done_generic');
  assert.equal(unnamedOnline.steps[1].detailArg, '');

  const namedOnline = computeOnboardingReadiness({
    connected: true,
    demo: false,
    profileId: 'hub-1',
    onlineMachineCount: 1,
    totalMachineCount: 1,
    firstMachineName: 'Studio Mac',
    alertsEnabled: true,
    pushRegistered: true,
    conversationCount: 2,
    sessionCount: 1,
    hasSentMessage: true,
    hubSteps: [{ id: 'computer', state: 'ok', machine: 'node_abc', machineName: 'Mac Mini' }]
  }, defaultOnboardingPersistence());
  assert.equal(namedOnline.steps[1].detailKey, 'craft_onboarding_step_computer_done');
  assert.equal(namedOnline.steps[1].detailArg, 'Mac Mini');

  // #7 SettingsDirectory first_chat routing + ShellNeedsYou archived/deleted/assistant/muted/waiting_for_user & keys
  const settingsDir = readEts('components/SettingsDirectory.ets');
  assert.match(settingsDir, /@Event onStartFirstChat:\s*\(\)\s*=>\s*void/);
  assert.match(settingsDir, /else if \(action === 'first_chat'\) this\.onStartFirstChat\(\);/);
  assert.match(settingsDir, /refreshRevision:\s*this\.checklistRefreshRev/);
  assert.match(index, /onStartFirstChat:\s*\(\)\s*=>\s*\{\s*this\.phoneSettingsShown = false;\s*this\.openSpace\('persona'\);\s*\}/);
  assert.match(readEts('models/ShellRoutes.ets'), /else if \(kind === 'notification_settings'\) \{\s*this\.openSettings\('notifications'\);\s*\}/);

  const needsYou = readEts('components/ShellNeedsYou.ets');
  assert.match(needsYou, /Wire\.bool\(data,\s*'archived'\)\s*\|\|\s*Wire\.bool\(data,\s*'deleted'\)\s*\|\|\s*Wire\.bool\(data,\s*'assistant'\)/);
  assert.match(needsYou, /status === 'waiting_for_user'/);
  assert.match(needsYou, /muted:\s*Wire\.bool\(data,\s*'muted'\)/);
  assert.match(needsYou, /\(item\.requestKind \|\| ''\)[\s\S]*\(item\.source \|\| ''\)[\s\S]*String\(item\.updatedAtMs\)/);

  // #8 PixelLoader <= 0 dimension guard, @Local mounted across animated loops, & trackCardTouch dragMaxDistance reset
  assert.match(bui, /if \(!this\.canvasReady \|\| !Number\.isFinite\(side\) \|\| side <= 0 \|\| !Number\.isFinite\(cell\) \|\| cell <= 0\) return;/);
  assert.match(bui, /@Local private mounted:\s*boolean\s*=\s*false;/);
  assert.match(bui, /this\.isDragging = false;\s+this\.dragMaxDistance = 0;/);
  assert.match(bui, /struct BeautifulApprovalChoiceRow/);
  assert.match(bui, /@Local private originMs:\s*number/);
  assert.match(bui, /id\(this\.identity \+ '\.overflow'\)/);

  const skeleton = readEts('components/PersonaSkeleton.ets');
  assert.match(skeleton, /@Local private mounted:\s*boolean\s*=\s*false;/);
  assert.match(skeleton, /'rail_avatar'/);

  // Polish checks: no duplicate timer/loader in Conversation, PhoneStyle padding rim, AssistantWelcome notification_settings & focus fallback
  const conv = readEts('components/Conversation.ets');
  assert.match(conv, /onFocusComposer:\s*\(\): void\s*=>\s*this\.dock\.requestFocusSafely\('chat\.input'\)/);
  const transcript = readEts('components/ConversationTranscriptList.ets');
  assert.match(transcript, /startedAt:\s*this\.model\.sendFeedbackStartedAt\(\)/);
  for (const source of [conv, transcript, readEts('components/ConversationMessageRow.ets')]) assert.doesNotMatch(source, /PixelLoader\([\s\S]{0,160}RunningTurnLabel/);

  const phoneStyle = readEts('design/PhoneStyle.ets');
  assert.match(phoneStyle, /\.padding\(\{\s*left:\s*Math\.min\(this\.radius \* 0\.4,\s*10\),\s*right:\s*Math\.min\(this\.radius \* 0\.4,\s*10\)\s*\}\)/);

  const welcome = readEts('components/AssistantWelcome.ets');
  assert.match(welcome, /this\.onPlace\('notification_settings'\)/);
  assert.match(welcome, /this\.onFocusComposer\(\)/);
});
