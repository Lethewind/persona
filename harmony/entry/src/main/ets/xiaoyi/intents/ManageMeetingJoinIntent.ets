import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { tr } from '../../design/Strings';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';
import { PersonaActionResultEntity, errorIntentResult, okIntentResult } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'ManageMeetingJoin',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Manage Meeting Join',
  displayDescription: 'Join or skip a scheduled Persona meeting when unlocked and recording is enabled',
  llmDescription: 'Join or skip a single scheduled meeting occurrence on the connected Persona Hub. Fails closed when the device is locked, when the recording module is disabled, or when the target meeting is ambiguous.',
  keywords: ['Join meeting', 'Skip meeting', '入会', '跳过会议', '会議に参加', '会議をスキップ'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND],
  parameters: {
    type: 'object',
    properties: {
      action: { type: 'string', description: 'Action to perform: join or skip' },
      meetingId: { type: 'string', description: 'Optional calendar occurrence event_id' },
      bookingId: { type: 'string', description: 'Optional scheduled booking_id (required for skip)' },
      titleQuery: { type: 'string', description: 'Optional meeting title query when ID is omitted' }
    }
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
export default class ManageMeetingJoinIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  action: string = 'join';
  meetingId: string = '';
  bookingId: string = '';
  titleQuery: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    const hub = XiaoYiRuntimeContext.openHub();
    try {
      const result = await hub.manageMeetingJoin(this.action || 'join', {
        meetingId: (this.meetingId || '').trim(),
        bookingId: (this.bookingId || '').trim(),
        titleQuery: (this.titleQuery || '').trim()
      });
      const isGeneric = result.redacted || !result.title;
      const key = result.action === 'skip'
        ? (isGeneric ? 'xy2_meeting_skipped_generic' : 'xy2_meeting_skipped_receipt')
        : (isGeneric ? 'xy2_meeting_joined_generic' : 'xy2_meeting_joined_receipt');
      const localized = isGeneric ? tr(key) : tr(key).replace('{name}', result.title);
      const summary = localized === key
        ? (result.action === 'skip' ? (isGeneric ? 'Skipped meeting.' : 'Skipped meeting: ' + result.title) : (isGeneric ? 'Joining meeting.' : 'Joining meeting: ' + result.title))
        : localized;
      return okIntentResult(
        result.redacted || !result.meetingId ? 'meeting:redacted' : 'meeting:' + result.meetingId,
        summary,
        result.redacted ? 'redacted' : 'ok',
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
