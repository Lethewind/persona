import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'CheckSwarmStatus',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Check Swarm Status',
  displayDescription: 'Check active multi-agent Swarm collaboration progress',
  llmDescription: 'Report active Swarm team count, worker activity, and thread completion progress from the connected Persona Hub. Redacts titles while locked and fences direct session links to a single active Swarm.',
  keywords: ['Swarm status', 'Team progress', 'Swarm 状态', '协作进度', 'スウォーム状況'],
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
export default class CheckSwarmStatusIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('CheckSwarmStatus', 'persona://open?dest=agents', async (hub: HeadlessHubService, locked: boolean) => {
      const result = await hub.checkSwarmStatus(locked);
      if (!result.profileId) return okIntentResult('redacted', result.summary.headline, 'redacted');
      return okIntentResult(
        result.summary.activeCount > 0 ? 'swarm:active' : 'swarm:idle',
        result.summary.spokenText,
        result.summary.redacted ? 'redacted' : 'ok',
        result.deepLinkUri
      );
    });
  }
}
