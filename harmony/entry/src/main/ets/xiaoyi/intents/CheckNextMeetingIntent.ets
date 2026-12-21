import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';
import { PersonaActionResultEntity, errorIntentResult, okIntentResult } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'CheckNextMeeting',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Check Next Meeting',
  displayDescription: 'Check the next upcoming or live meeting with lock-screen privacy redaction',
  llmDescription: 'Report the next upcoming or live meeting from the connected Persona Hub. Automatically redacts meeting title and provider when the device is locked or the event is private.',
  keywords: ['Next meeting', 'Upcoming meeting', '下一场会议', '即将开始的会议', '次の会議'],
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
      summary: { type: 'string' },
      status: { type: 'string' },
      deepLinkUri: { type: 'string' }
    }
  }
})
export default class CheckNextMeetingIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    const hub = XiaoYiRuntimeContext.openHub();
    try {
      const result = await hub.checkNextMeeting();
      const entityId = result.summary.redacted
        ? 'meeting:redacted'
        : (result.summary.nextMeeting?.id ? 'meeting:' + result.summary.nextMeeting.id : 'meeting:none');
      return okIntentResult(
        entityId,
        result.summary.spokenText,
        result.summary.redacted ? 'redacted' : 'ok',
        result.deepLinkUri
      );
    } catch (error) {
      const errUri = await hub.scopedErrorDeepLink('recording');
      return errorIntentResult('meeting:error', error as Error, errUri);
    } finally {
      await hub.close();
    }
  }
}
