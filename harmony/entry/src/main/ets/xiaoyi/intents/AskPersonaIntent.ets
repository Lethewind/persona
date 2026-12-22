import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { tr } from '../../design/Strings';
import { HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'AskPersona',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Ask Persona',
  displayDescription: 'Ask your personal Persona assistant a question',
  llmDescription: 'Send a natural-language question to the user\'s personal Persona assistant and return the answer.',
  keywords: ['Ask Persona', 'Persona', '问Persona', '问一下Persona', 'Personaに聞く'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND, insightIntent.ExecuteMode.UI_ABILITY_FOREGROUND],
  parameters: {
    type: 'object',
    properties: {
      question: { type: 'string', description: 'The question to ask Persona' }
    },
    required: ['question']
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
export default class AskPersonaIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  question: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('AskPersona', 'persona://open?dest=assistant', async (hub: HeadlessHubService) => {
      const result = await hub.askPersona(this.question);
      const summary = result.answer ||
        (result.askUserPrompt ? result.askUserPrompt : tr('xiaoyi_sent_still_thinking'));
      const status = result.askUserPrompt ? 'needs_screen' : result.pending ? 'pending' : 'ok';
      return okIntentResult(
        'ask:' + result.sessionId,
        summary,
        status,
        result.deepLinkUri,
        result.machineId,
        result.sessionId
      );
    });
  }
}
