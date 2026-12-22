import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { tr } from '../../design/Strings';
import { validXiaoYiText } from '../../core/XiaoYiActions';
import { HeadlessHubFailure, HeadlessHubService } from '../HeadlessHubService';
import { PersonaActionResultEntity, okIntentResult, runPersonaIntent } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'QuickVoiceCapture',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Quick Voice Capture',
  displayDescription: 'Save a voice memo as a personal to-do or non-auto-sending draft',
  llmDescription: 'Capture dictated text as either a personal to-do or a review-first draft inside Persona. Drafts are never sent automatically, and all captures require unlocking the device.',
  keywords: ['Voice note', 'Quick capture', '语音速记', '速记待办', '速记草稿', '音声メモ'],
  abilityName: 'EntryAbility',
  executeMode: [
    insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND,
    insightIntent.ExecuteMode.UI_ABILITY_FOREGROUND
  ],
  parameters: {
    type: 'object',
    properties: {
      content: { type: 'string', description: 'Captured voice text to save' },
      target: { type: 'string', description: 'Destination type: todo (default) or draft' },
      notes: { type: 'string', description: 'Optional notes when target is todo' }
    },
    required: ['content']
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
export default class QuickVoiceCaptureIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  content: string = '';
  target: string = 'todo';
  notes: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    return runPersonaIntent('QuickVoiceCapture', 'persona://open?dest=todos', async (hub: HeadlessHubService) => {
      if (!['todo', 'draft'].includes(this.target) || !validXiaoYiText(this.content, this.target === 'todo' ? 240 : 2000) ||
        !validXiaoYiText(this.notes, 2000, true) || (this.target === 'draft' && this.notes)) {
        throw new HeadlessHubFailure('xiaoyi_needs_screen');
      }
      const result = await hub.quickVoiceCapture(this.content, this.target, this.notes);
      const isRedacted = result.redacted === true || !result.text;
      const key = result.target === 'draft'
        ? (isRedacted ? 'xy2_capture_draft_redacted' : 'xy2_capture_draft_receipt')
        : (isRedacted ? 'xy2_capture_todo_redacted' : 'xy2_capture_todo_receipt');
      const localized = isRedacted ? tr(key) : tr(key).replace('{text}', result.text);
      const summary = localized === key
        ? (result.target === 'draft'
            ? 'Draft prepared for review inside Persona.'
            : (isRedacted ? 'To-do saved. Unlock Persona to view details.' : 'Saved to-do: ' + result.text))
        : localized;
      return okIntentResult(
        isRedacted ? 'capture:redacted' : (result.id ? 'capture:' + result.id : 'capture:' + result.target),
        summary,
        isRedacted ? 'redacted' : 'ok',
        result.deepLinkUri
      );
    });
  }
}
