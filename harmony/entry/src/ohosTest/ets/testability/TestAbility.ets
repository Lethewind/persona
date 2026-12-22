import { ConfigurationConstant, UIAbility } from '@kit.AbilityKit';
import { abilityDelegatorRegistry } from '@kit.TestKit';
import { Hypium } from '@ohos/hypium';
import nativeTransportTests, { fixtureArgument, nativeIPv6TransportTests } from '../test/NativeTransport.test';
import nativeStorageTests from '../test/NativeStorage.test';
import nativeRFBTests from '../test/NativeRFB.test';
import nativePreviewTests from '../test/NativePreview.test';
import nativeFontTests from '../test/NativeFont.test';
import nativeSshTests from '../test/NativeSsh.test';
import nativeRecordingTests from '../test/NativeRecording.test';
import nativeMeetingAudioTests from '../test/NativeMeetingAudio.test';
import nativeAlarmsTests from '../test/NativeAlarms.test';
import nativeMeetingServicesTests from '../test/NativeMeetingServices.test';
import nativePhoneTests from '../test/NativePhone.test';
import nativeCoreTests from '../test/NativeCore.test';
import nativeXiaoYiTests, { nativeXiaoYiHubE2ETests, nativeXiaoYiPreviewHold } from '../test/NativeXiaoYi.test';
import nativeUiSmokeTests from '../test/NativeUiSmoke.test';
import performanceAndLeaksTests from '../test/PerformanceAndLeaks.test';
import conversationGroupsTests from '../test/ConversationGroups.test';
import wave30FlagshipE2ETests from '../test/Wave30FlagshipE2E.test';
import reviewAndReclaimTests from '../test/ReviewAndReclaim.test';
import wave35MegaE2ETests from '../test/Wave35MegaE2E.test';
import wave55MegaE2ETests from '../test/Wave55MegaE2E.test';
import wave56VisualAcceptanceTests from '../test/Wave56VisualAcceptance.test';
import { wave79CoreTests, wave79VisualTests } from '../test/Wave79Acceptance.test';
import nativeScreenVideoTests from '../test/NativeScreenVideo.test';
import { bindNativeTestContext } from '../test/NativeContext';
import modelCatalogSwitchAllE2ETests from '../test/ModelCatalogSwitchAllE2E.test';
import planOwnerConfirmE2ETests from '../test/PlanOwnerConfirmE2E.test';
import chatQueueSteerE2ETests from '../test/ChatQueueSteerE2E.test';
import approvalsDecisionsE2ETests from '../test/ApprovalsDecisionsE2E.test';
import coreTasksBoardReviewE2ETests from '../test/CoreTasksBoardReviewE2E.test';
import shareHubAddressStarterCallE2ETests from '../test/ShareHubAddressStarterCallE2E.test';
import meetingsAutoJoinBotE2ETests from '../test/MeetingsAutoJoinBotE2E.test';
import foldableSwarmMatrixE2ETests from '../test/FoldableSwarmMatrixE2E.test';
import { registerMockHubSmoke, registerMockHubSuite } from '../testrunner/OpenHarmonyTestRunner';

function rewriteClassFilter(parameters: Record<string, string>, targetSuite: string): void {
  if (parameters['-s class']) parameters['-s class'] = targetSuite;
  if (parameters['class']) parameters['class'] = targetSuite;
}

export default class TestAbility extends UIAbility {
  private originalFontScale: number = 1;
  private appliedPreviewScale: boolean = false;

  onCreate(): void {
    bindNativeTestContext(this.context);
    const testArguments = abilityDelegatorRegistry.getArguments();
    if (fixtureArgument('settingsPreview') === '1') {
      const appCtx = this.context.getApplicationContext();
      const dark = fixtureArgument('cardDark') === '1';
      appCtx.setColorMode(dark ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT);
      const scaleArg = Number(fixtureArgument('cardFontScale') || '1');
      const allowedScales: number[] = [0.85, 1, 1.15, 1.3, 1.45, 1.75, 2, 3.2];
      if (allowedScales.some((allowed: number): boolean => Math.abs(scaleArg - allowed) < 0.001)) {
        this.originalFontScale = this.context.config.fontSizeScale || 1;
        this.appliedPreviewScale = true;
        appCtx.setFontSizeScale(scaleArg);
      }
      const previewDest = fixtureArgument('previewDest') || 'settings_xiaoyi';
      abilityDelegatorRegistry.getAbilityDelegator().startAbility({
        bundleName: testArguments.bundleName,
        moduleName: 'entry',
        abilityName: 'EntryAbility',
        action: 'ohos.want.action.viewData',
        uri: 'persona://open?dest=' + encodeURIComponent(previewDest)
      }).catch(() => {});
      testArguments.parameters['-s timeout'] = '60000';
      Hypium.hypiumTest(abilityDelegatorRegistry.getAbilityDelegator(), testArguments, (): void => {
        nativeXiaoYiPreviewHold();
      });
      return;
    }
    const classArg = fixtureArgument('class');
    if (classArg === 'PerformanceAndLeaksTest') rewriteClassFilter(testArguments.parameters, 'PerformanceAndLeaks');
    else if (classArg === 'NativeCoreTest') rewriteClassFilter(testArguments.parameters, 'NativePersonaCore');
    else if (classArg === 'Wave55MegaE2ETest') rewriteClassFilter(testArguments.parameters, 'Wave55MegaE2E');
    else if (classArg === 'Wave56VisualAcceptanceTest') rewriteClassFilter(testArguments.parameters, 'Wave56VisualAcceptance');
    if (fixtureArgument('fontScale')) testArguments.parameters['-s timeout'] = '150000';
    if (fixtureArgument('sshFixtureFile')) testArguments.parameters['-s timeout'] = '60000';
    if (fixtureArgument('sshRecheck') === '1') testArguments.parameters['-s timeout'] = '175000';
    if (fixtureArgument('recordingFixtureId')) testArguments.parameters['-s timeout'] = '120000';
    if (fixtureArgument('phoneCheck')) testArguments.parameters['-s timeout'] = '90000';
    if (fixtureArgument('xiaoYiHubUrl')) testArguments.parameters['-s timeout'] = '90000';
    if (fixtureArgument('uiSmoke') === '1') testArguments.parameters['-s timeout'] = '160000';
    if (fixtureArgument('perfBench') === '1' || classArg === 'PerformanceAndLeaks' || classArg === 'PerformanceAndLeaksTest' || classArg.startsWith('PerformanceAndLeaks#')) {
      testArguments.parameters['-s timeout'] = '120000';
    }
    const isWave79Core = fixtureArgument('wave79Core') === '1' || classArg === 'Wave79CoreE2E' || classArg.startsWith('Wave79CoreE2E#');
    const isWave79Visual = fixtureArgument('wave79Visual') === '1' || classArg === 'Wave79VisualAcceptance' || classArg.startsWith('Wave79VisualAcceptance#');
    if (fixtureArgument('wave30E2E') === '1' || classArg === 'Wave30FlagshipE2ETest' || fixtureArgument('wave35E2E') === '1' || classArg === 'Wave35MegaE2ETest' || fixtureArgument('wave55E2E') === '1' || classArg === 'Wave55MegaE2E' || classArg === 'Wave55MegaE2ETest' || classArg === 'NativeCoreTest' || classArg === 'NativePersonaCore' || isWave79Core) {
      testArguments.parameters['-s timeout'] = '120000';
    }
    if (fixtureArgument('wave56Visual') === '1' || classArg === 'Wave56VisualAcceptance' || classArg === 'Wave56VisualAcceptanceTest' ||
      isWave79Visual) {
      testArguments.parameters['-s timeout'] = '240000';
      const dark = fixtureArgument('cardDark') === '1';
      this.context.getApplicationContext().setColorMode(
        dark ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT
      );
    }
    Hypium.hypiumTest(abilityDelegatorRegistry.getAbilityDelegator(), testArguments, (): void => {
      if (registerMockHubSuite(classArg, planOwnerConfirmE2ETests, chatQueueSteerE2ETests, approvalsDecisionsE2ETests,
        modelCatalogSwitchAllE2ETests, coreTasksBoardReviewE2ETests, shareHubAddressStarterCallE2ETests,
        meetingsAutoJoinBotE2ETests, foldableSwarmMatrixE2ETests)) return;
      if (registerMockHubSmoke(classArg)) return;
      if (fixtureArgument('coreReplay') || classArg === 'NativePersonaCore' || classArg === 'NativeCoreTest') nativeCoreTests();
      else if (fixtureArgument('ipv6FixturePort')) nativeIPv6TransportTests();
      else if (fixtureArgument('fontScale')) nativeFontTests();
      else if (fixtureArgument('sshFixtureFile')) nativeSshTests();
      else if (fixtureArgument('meetingAudioFixture')==='synthetic') nativeMeetingAudioTests();
      else if (fixtureArgument('alarmFixture')==='synthetic') nativeAlarmsTests();
      else if (fixtureArgument('meetingReminderFixture')==='synthetic') nativeMeetingServicesTests();
      else if (fixtureArgument('recordingFixtureId')) nativeRecordingTests();
      else if (fixtureArgument('phoneCheck')) nativePhoneTests();
      else if (fixtureArgument('xiaoYiHubUrl')) nativeXiaoYiHubE2ETests();
      else if (fixtureArgument('xiaoYiCheck') === '1') nativeXiaoYiTests();
      else if (fixtureArgument('uiSmoke') === '1') nativeUiSmokeTests();
      else if (fixtureArgument('perfBench') === '1' || classArg === 'PerformanceAndLeaks' || classArg === 'PerformanceAndLeaksTest' || classArg.startsWith('PerformanceAndLeaks#')) performanceAndLeaksTests();
      else if (fixtureArgument('screenVideoCheck') === '1' || classArg === 'NativeScreenVideo' || classArg === 'NativeScreenVideoTest') nativeScreenVideoTests();
      else if (classArg === 'ConversationGroups') conversationGroupsTests();
      else if (fixtureArgument('wave30E2E') === '1' || classArg === 'Wave30FlagshipE2ETest') wave30FlagshipE2ETests();
      else if (classArg === 'ReviewAndReclaim') reviewAndReclaimTests();
      else if (fixtureArgument('wave35E2E') === '1' || classArg === 'Wave35MegaE2ETest') wave35MegaE2ETests();
      else if (fixtureArgument('wave55E2E') === '1' || classArg === 'Wave55MegaE2E' || classArg === 'Wave55MegaE2ETest') wave55MegaE2ETests();
      else if (fixtureArgument('wave56Visual') === '1' || classArg === 'Wave56VisualAcceptance' || classArg === 'Wave56VisualAcceptanceTest') wave56VisualAcceptanceTests();
      else if (isWave79Core || isWave79Visual) {
        if (isWave79Core) wave79CoreTests();
        if (isWave79Visual) wave79VisualTests();
      }
      else { nativeStorageTests(); nativeXiaoYiTests(); nativeRFBTests(); nativeScreenVideoTests(); wave30FlagshipE2ETests(); wave35MegaE2ETests(); wave55MegaE2ETests(); if (fixtureArgument('fixtureAddress')) nativeTransportTests(); if (fixtureArgument('previewCheck')) nativePreviewTests(); }
    });
  }

  onDestroy(): void {
    if (this.appliedPreviewScale) {
      try { this.context.getApplicationContext().setFontSizeScale(this.originalFontScale); } catch (_) {}
    }
  }
}
