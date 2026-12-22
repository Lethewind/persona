import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'QueryPersonaWatches',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Query Persona Watches',
  displayDescription: 'Check autonomous Watching for You rules and recent match counts',
  llmDescription: 'Query active and paused Watching for You rules in Persona and summarize unread matches.',
  keywords: ['Persona watches', 'Watching for you', '查看监控', '我的监控', 'ウォッチ一覧'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND],
  parameters: {
    type: 'object',
    properties: {
      status: { type: 'string', description: 'Optional watch status filter: active or paused' }
    }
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
export default class QueryPersonaWatchesIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  status: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('QueryPersonaWatches', 'persona://open?dest=watches', async (hub: HeadlessHubService, locked: boolean) => {
      const result = await hub.queryWatches(this.status, '', undefined, locked);
      if (!result.profileId) return okIntentResult('redacted', result.summary.headline, 'redacted');
      return okIntentResult(
        'watches:' + String(result.summary.activeCount) + ':' + String(result.summary.pausedCount),
        result.summary.spokenText,
        'ok',
        result.deepLinkUri
      );
    });
  }
}
