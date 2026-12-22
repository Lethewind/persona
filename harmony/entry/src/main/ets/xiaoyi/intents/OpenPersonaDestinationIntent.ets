import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { buildXiaoYiRouteUri, parseXiaoYiWant } from '../../core/XiaoYiRoutes';
import { validXiaoYiId } from '../../core/XiaoYiActions';
import { Strings, tr } from '../../design/Strings';
import { HeadlessHubFailure, HeadlessHubService } from '../HeadlessHubService';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'OpenPersonaDestination',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Open Persona',
  displayDescription: 'Open Assistant, Agents, To-dos, Knowledge, Health, Inbox, Dictation, or a specific session',
  llmDescription: 'Open Persona in the foreground to a requested workspace destination or a specific machine/session conversation.',
  keywords: ['Open Persona', 'Open Agents', '打开Persona', '打开待办', 'Personaを開く'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_FOREGROUND],
  parameters: {
    type: 'object',
    properties: {
      destination: {
        type: 'string',
        description: 'Destination: assistant, agents, session, todos, knowledge, health, inbox, recording, dictate, or settings_xiaoyi'
      },
      machine: { type: 'string', description: 'Optional computer ID when destination is session' },
      session: { type: 'string', description: 'Optional session ID when destination is session' }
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
export default class OpenPersonaDestinationIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  destination: string = 'assistant';
  machine: string = '';
  session: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('OpenPersonaDestination', 'persona://open?dest=assistant', async (hub: HeadlessHubService) => {
      const appCtx = XiaoYiRuntimeContext.get();
      if (!appCtx?.applicationInfo?.name) throw new HeadlessHubFailure('xiaoyi_not_paired');
      try { Strings.bind(appCtx.resourceManager); } catch (_) {}
      if (typeof this.destination !== 'string' || this.destination.length > 64 ||
        (this.machine !== '' && !validXiaoYiId(this.machine)) || (this.session !== '' && !validXiaoYiId(this.session))) {
        throw new HeadlessHubFailure('xiaoyi_failed');
      }
      const params: Record<string, Object> = {};
      params['personaDest'] = this.destination;
      params['machine'] = this.machine;
      params['session'] = this.session;
      const parsed = parseXiaoYiWant('', params);
      if (!parsed || (parsed.dest !== 'session' && (this.machine || this.session))) {
        throw new HeadlessHubFailure('xiaoyi_needs_screen');
      }
      await hub.scopeDestination(parsed);
      const uri = buildXiaoYiRouteUri(parsed);
      await hub.requireUnlocked();
      await this.context.startAbility({
        bundleName: appCtx.applicationInfo.name,
        abilityName: 'EntryAbility',
        action: 'ohos.want.action.viewData',
        uri: uri
      });
      const msg = tr('xiaoyi_opening_persona');
      return okIntentResult(
        'open:' + parsed.dest,
        msg === 'xiaoyi_opening_persona' ? 'Opening Persona.' : msg,
        'ok',
        uri,
        parsed.machine,
        parsed.session
      );
    });
  }
}
