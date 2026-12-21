import performanceAndLeaksTests from './PerformanceAndLeaks.test';
import conversationGroupsTests from './ConversationGroups.test';
import wave30FlagshipE2ETests from './Wave30FlagshipE2E.test';
import nativeScreenVideoTests from './NativeScreenVideo.test';
import reviewAndReclaimTests from './ReviewAndReclaim.test';
import wave35MegaE2ETests from './Wave35MegaE2E.test';
import wave55MegaE2ETests from './Wave55MegaE2E.test';
import wave56VisualAcceptanceTests from './Wave56VisualAcceptance.test';
import { wave79CoreTests } from './Wave79Acceptance.test';

export default function testsuite(): void {
  performanceAndLeaksTests();
  conversationGroupsTests();
  wave30FlagshipE2ETests();
  nativeScreenVideoTests();
  reviewAndReclaimTests();
  wave35MegaE2ETests();
  wave55MegaE2ETests();
  wave56VisualAcceptanceTests();
  wave79CoreTests();
}
