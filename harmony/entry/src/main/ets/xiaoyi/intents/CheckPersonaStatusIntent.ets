import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { buildXiaoYiScopedDeepLink } from '../../core/XiaoYiActions';
import { HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'CheckPersonaStatus',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Check Persona Status',
  displayDescription: 'Check running tasks, pending approvals, and unread assistant updates',
  llmDescription: 'Check how many tasks are running in Persona, how many requests need confirmation, and summarize the oldest pending item.',
  keywords: ['Persona status', 'check Persona', 'Persona状态', '查看待确认', 'Personaの状況'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND],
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
export default class CheckPersonaStatusIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('CheckPersonaStatus', 'persona://open?dest=agents', async (hub: HeadlessHubService, locked: boolean) => {
      const status = await hub.checkStatus(locked);
      if (!status.profileId) return okIntentResult('redacted', status.headline, 'redacted');
      const top = status.topPending;
      const uri = buildXiaoYiScopedDeepLink(top ? 'session' : 'agents', status.profileId, status.managerId,
        top?.machineId, top?.sessionId);
      return okIntentResult(
        'status:' + String(status.workingCount) + ':' + String(status.pendingCount),
        status.spokenText,
        status.pendingCount > 0 ? 'needs_screen' : 'ok',
        uri,
        top ? top.machineId : '',
        top ? top.sessionId : ''
      );
    });
  }
}
