import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { tr } from '../../design/Strings';
import { HeadlessHubFailure, HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'TogglePersonaWatch',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Toggle Persona Watch',
  displayDescription: 'Pause or resume a Watching for You monitor when the device is unlocked',
  llmDescription: 'Pause or resume a specific non-destructive Watching for You rule by ID or title. Requires the device to be unlocked.',
  keywords: ['Pause watch', 'Resume watch', '暂停监控', '恢复监控', 'ウォッチ切替'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND],
  parameters: {
    type: 'object',
    properties: {
      watchId: { type: 'string', description: 'Exact watch rule identifier; use watchName for a title' },
      watchName: { type: 'string', description: 'Optional watch rule title when watchId is omitted' },
      action: { type: 'string', description: 'Action to perform: pause, resume, or toggle' }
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
export default class TogglePersonaWatchIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  watchId: string = '';
  watchName: string = '';
  action: string = 'toggle';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('TogglePersonaWatch', 'persona://open?dest=watches', async (hub: HeadlessHubService) => {
      if (typeof this.watchId !== 'string' || typeof this.watchName !== 'string' || (this.watchId && this.watchName)) {
        throw new HeadlessHubFailure('xiaoyi_needs_screen');
      }
      const result = this.watchId
        ? await hub.toggleWatch(this.watchId, this.action, undefined, '', undefined, true)
        : await hub.toggleWatch(this.watchName, this.action);
      const key = result.status === 'paused' ? 'xy2_watch_paused_receipt' : 'xy2_watch_resumed_receipt';
      const localized = tr(key).replace('{name}', result.title);
      const summary = localized === key
        ? (result.status === 'paused' ? 'Paused watch: ' + result.title : 'Resumed watch: ' + result.title)
        : localized;
      return okIntentResult(
        'watch:' + result.watchId,
        summary,
        'ok',
        result.deepLinkUri
      );
    });
  }
}
