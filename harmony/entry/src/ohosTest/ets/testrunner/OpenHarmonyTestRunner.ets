import { abilityDelegatorRegistry, TestRunner } from '@kit.TestKit';
import { TEST_MODULE } from '../test/NativeContext';
import { fixtureArgument } from '../test/NativeTransport.test';
import { mockHubSmokeTests } from '../test/MockHubHarness';

// TestAbility supplies the UI suite inside Hypium, after binding the native test context.
export function registerMockHubSuite(classArg: string, planOwnerConfirm: () => void, chatQueueSteer: () => void,
  approvalsDecisions: () => void, modelCatalogSwitchAll: () => void, coreTasksBoardReview: () => void,
  shareHubAddressStarterCall: () => void, meetingsAutoJoinBot: () => void, foldableSwarmMatrix: () => void): boolean {
  const suite = fixtureArgument('mockHubSuite');
  if (suite === 'chatQueueSteer' || (!suite && (classArg === 'ChatQueueSteerE2E' ||
    classArg.startsWith('ChatQueueSteerE2E#')))) {
    chatQueueSteer();
  } else if (suite === 'coreTasksBoardReview' || (!suite && (classArg === 'CoreTasksBoardReviewE2E' ||
    classArg.startsWith('CoreTasksBoardReviewE2E#')))) {
    coreTasksBoardReview();
  } else if (suite === 'planOwnerConfirm' || (!suite && (classArg === 'PlanOwnerConfirmE2E' ||
    classArg.startsWith('PlanOwnerConfirmE2E#')))) {
    planOwnerConfirm();
  } else if (suite === 'approvalsDecisions' || (!suite && (classArg === 'ApprovalsDecisionsE2E' ||
    classArg.startsWith('ApprovalsDecisionsE2E#')))) {
    approvalsDecisions();
  } else if (suite === 'modelCatalogSwitchAll' || (!suite && (classArg === 'ModelCatalogSwitchAllE2E' ||
    classArg.startsWith('ModelCatalogSwitchAllE2E#')))) {
    modelCatalogSwitchAll();
  } else if (suite === 'shareHubAddressStarterCall') {
    shareHubAddressStarterCall();
  } else if (suite === 'meetingsAutoJoinBot') {
    meetingsAutoJoinBot();
  } else if (suite === 'foldableSwarmMatrix' || (!suite && (classArg === 'FoldableSwarmMatrixE2E' ||
    classArg.startsWith('FoldableSwarmMatrixE2E#')))) {
    foldableSwarmMatrix();
  } else if (suite === 'smoke') {
    mockHubSmokeTests();
  } else if (suite) {
    throw new Error('Unsupported mockHubSuite');
  } else {
    return false;
  }
  return true;
}

export function registerMockHubSmoke(classArg: string): boolean {
  const selected: boolean = fixtureArgument('mockHubSmoke') === '1' || classArg === 'MockHubHarnessSmoke' ||
    classArg.startsWith('MockHubHarnessSmoke#');
  if (selected) mockHubSmokeTests();
  return selected;
}

export default class OpenHarmonyTestRunner implements TestRunner {
  onPrepare(): void {}
  onRun(): void {
    const delegator = abilityDelegatorRegistry.getAbilityDelegator();
    delegator.startAbility({ bundleName: abilityDelegatorRegistry.getArguments().bundleName, moduleName: TEST_MODULE, abilityName: 'TestAbility' })
      .catch(() => delegator.finishTest('Unable to start native test context', -1, () => {}));
  }
}
