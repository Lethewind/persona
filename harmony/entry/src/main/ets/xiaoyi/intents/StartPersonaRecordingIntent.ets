import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { buildXiaoYiRouteUri, createXiaoYiRoute } from '../../core/XiaoYiRoutes';
import { Strings, tr } from '../../design/Strings';
import { HeadlessHubFailure, HeadlessHubService } from '../HeadlessHubService';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';
import { PersonaActionResultEntity, errorIntentResult, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'StartPersonaRecording',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Start Meeting Recording',
  displayDescription: 'Open Persona directly to Meeting Recording',
  llmDescription: 'Open Persona in the foreground on the Meeting Recording screen so the user can start recording a meeting. Refuses cleanly when the Hub recording module is off.',
  keywords: ['Record meeting', 'Start meeting', '开始会议录音', '用Persona录音', '会議を録音'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_FOREGROUND],
  parameters: {
    type: 'object',
    properties: {}
  },
  result: {
    type: 'object',
    properties: {
      entityId: { type: 'string' },
      choices: { type: 'array', items: { type: 'string' } },
      summary: { type: 'string' },
      status: { type: 'string' },
      deepLinkUri: { type: 'string' }
    }
  }
})
export default class StartPersonaRecordingIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('StartPersonaRecording', 'persona://open?dest=recording', async (hub: HeadlessHubService) => {
      const appCtx = XiaoYiRuntimeContext.get();
      if (!appCtx?.applicationInfo?.name) throw new HeadlessHubFailure('xiaoyi_not_paired');
      try { Strings.bind(appCtx.resourceManager); } catch (_) {}
      const route = createXiaoYiRoute('recording');
      await hub.scopeDestination(route);
      try {
        await hub.assertRecordingModuleAllowed(route.profile);
      } catch (error) {
        if (error instanceof HeadlessHubFailure && error.code === 'xiaoyi_recording_module_off') {
          return errorIntentResult('recording:module_off', error, buildXiaoYiRouteUri(route));
        }
        throw error as Error;
      }
      route.autoStart = true;
      const uri = buildXiaoYiRouteUri(route);
      await hub.requireUnlocked();
      await this.context.startAbility({
        bundleName: appCtx.applicationInfo.name,
        abilityName: 'EntryAbility',
        action: 'ohos.want.action.viewData',
        uri: uri
      });
      const msg = tr('xiaoyi_opening_recording');
      return okIntentResult(
        'recording:open',
        msg === 'xiaoyi_opening_recording' ? 'Opening Persona Meeting Recording.' : msg,
        'ok',
        uri
      );
    });
  }
}
