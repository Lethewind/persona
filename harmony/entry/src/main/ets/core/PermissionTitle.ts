import { supportedInterfaceLocale } from './ClientLocale';

export interface PermissionTitleSpec {
  key: string;
  values?: Record<string, string>;
}

const TOOL_KEY_MAP = new Map<string, string>([
  ['personal_todo_complete', 'permission_todo_complete'],
  ['todo_complete', 'permission_todo_complete'],
  ['personal_todo_create', 'permission_todo_create'],
  ['todo_create', 'permission_todo_create'],
  ['personal_todo_update', 'permission_todo_update'],
  ['todo_update', 'permission_todo_update'],
  ['mail_send', 'permission_mail_send'],
  ['message_send', 'permission_message_send'],
  ['conversation_send', 'permission_message_send'],
  ['schedule_followup', 'permission_reminder_set'],
  ['schedule_routine', 'permission_routine_set'],
  ['kb_update', 'permission_knowledge_write']
]);

const SPEC_TO_RESOURCE_KEY = new Map<string, string>([
  ['permission_todo_complete', 'history_perm_todo_complete'],
  ['permission_todo_create', 'history_perm_todo_create'],
  ['permission_todo_update', 'history_perm_todo_update'],
  ['permission_mail_send', 'history_perm_mail_send'],
  ['permission_message_send', 'history_perm_message_send'],
  ['permission_reminder_set', 'history_perm_reminder_set'],
  ['permission_routine_set', 'history_perm_routine_set'],
  ['permission_knowledge_write', 'history_perm_knowledge_write'],
  ['permission_calendar_event_add', 'history_perm_calendar_event_add'],
  ['permission_run_fallback', 'history_perm_run_fallback']
]);

const FALLBACK_COPY_EN = new Map<string, string>([
  ['permission_todo_complete', 'Mark a to-do done'],
  ['permission_todo_create', 'Add a to-do for you'],
  ['permission_todo_update', 'Change one of your to-dos'],
  ['permission_mail_send', 'Send an email for you'],
  ['permission_message_send', 'Send a message for you'],
  ['permission_reminder_set', 'Set a reminder for you'],
  ['permission_routine_set', 'Set up a scheduled task'],
  ['permission_knowledge_write', 'Write to your knowledge base'],
  ['permission_calendar_event_add', 'Add an event to your calendar'],
  ['permission_run_fallback', 'Allow the Agent to run {what}']
]);

const FALLBACK_COPY_ZH = new Map<string, string>([
  ['permission_todo_complete', '把一个待办标记完成'],
  ['permission_todo_create', '给你加一个待办'],
  ['permission_todo_update', '改你的一个待办'],
  ['permission_mail_send', '替你发一封邮件'],
  ['permission_message_send', '替你发一条消息'],
  ['permission_reminder_set', '给你设一个提醒'],
  ['permission_routine_set', '设一个定时任务'],
  ['permission_knowledge_write', '写进你的知识库'],
  ['permission_calendar_event_add', '在你的日历上加一个日程'],
  ['permission_run_fallback', '允许 Agent 运行 {what}']
]);

const FALLBACK_COPY_JA = new Map<string, string>([
  ['permission_todo_complete', 'ToDo を完了にする'],
  ['permission_todo_create', 'ToDo を追加する'],
  ['permission_todo_update', 'ToDo を変更する'],
  ['permission_mail_send', 'メールを代わりに送る'],
  ['permission_message_send', 'メッセージを代わりに送る'],
  ['permission_reminder_set', 'リマインダーを設定する'],
  ['permission_routine_set', '定期タスクを設定する'],
  ['permission_knowledge_write', 'ナレッジベースに書き込む'],
  ['permission_calendar_event_add', 'カレンダーに予定を追加する'],
  ['permission_run_fallback', 'Agent に {what} の実行を許可']
]);

const OL_COMMAND_RE = /^ol\s+(GET|POST|PATCH|PUT|DELETE)\s+(\/\S*)/;

function matchOlCommand(method: string, rawPath: string): string {
  const path = rawPath.replace(/\/+$/, '');
  if (method === 'POST' && path === '/calendar/events') return 'permission_calendar_event_add';
  // Legacy wide to-do routes and the canonical Core Task / personal-module twins share the same
  // owner permission title (#34278/#34745).
  if (method === 'PATCH' && /^\/(?:todos|tasks)\/[^/]+$/.test(path)) return 'permission_todo_update';
  if (method === 'DELETE' && /^\/(?:todos|tasks)\/[^/]+$/.test(path)) return 'permission_todo_update';
  if (method === 'POST' && (path === '/todos' || path === '/tasks' || path === '/modules/personal-todos/items')) {
    return 'permission_todo_create';
  }
  if (method === 'PATCH' && /^\/modules\/personal-todos\/items\/[^/]+$/.test(path)) return 'permission_todo_update';
  if (method === 'DELETE' && /^\/modules\/personal-todos\/items\/[^/]+$/.test(path)) return 'permission_todo_update';
  if (method === 'POST' && /^\/conversations\/[^/]+\/messages$/.test(path)) return 'permission_message_send';
  return '';
}

function readInputString(input: Record<string, Object>, key: string): string {
  const raw = input[key];
  if (typeof raw !== 'string') return '';
  return raw.trim();
}

/** Extract the raw `command` string from a tool_input object or raw string command. */
export function extractPermissionCommand(toolInput?: Record<string, Object> | string | null): string {
  if (typeof toolInput === 'string') return toolInput.trim();
  if (!toolInput) return '';
  return readInputString(toolInput, 'command');
}

/** Resolve the canonical i18n spec for a tool permission request matching spec/fixtures/permission-title. */
export function permissionTitleSpec(toolName?: string, command?: string): PermissionTitleSpec {
  const tool = (toolName ?? '').trim();
  if (tool) {
    const mapped = TOOL_KEY_MAP.get(tool);
    if (mapped) return { key: mapped };
  }

  const cmd = (command ?? '').trim();
  if (cmd) {
    const match = OL_COMMAND_RE.exec(cmd);
    if (match) {
      const olKey = matchOlCommand(match[1], match[2]);
      if (olKey) return { key: olKey };
    }
  }

  const firstLine = cmd ? cmd.split('\n')[0].trim() : '';
  const what = firstLine || tool;
  if (!what) return { key: '' };
  return { key: 'permission_run_fallback', values: { what } };
}

/** Render a PermissionTitleSpec using app translations with locale fallback for isolated callers. */
export function formatPermissionTitleSpec(
  spec: PermissionTitleSpec,
  translate?: (key: string) => string,
  locale: string = 'en'
): string {
  if (!spec.key) return '';
  const resKey = SPEC_TO_RESOURCE_KEY.get(spec.key) ?? '';
  let template = '';
  if (translate && resKey) {
    const translated = translate(resKey);
    if (translated && translated !== resKey) template = translated;
  }
  if (!template) {
    const lang = supportedInterfaceLocale(locale);
    const table = lang === 'zh-Hans'
      ? FALLBACK_COPY_ZH
      : lang === 'ja'
        ? FALLBACK_COPY_JA
        : FALLBACK_COPY_EN;
    template = table.get(spec.key) ?? '';
  }
  if (!template) return spec.values?.what ?? '';
  const what = spec.values?.what;
  return what !== undefined ? template.replace('{what}', what) : template;
}

/** Render a permission card title: Hub-written summary wins unless blank or equal to the raw tool name. */
export function resolvePermissionCardTitle(
  hubSummary?: string,
  toolName?: string,
  commandOrInput?: Record<string, Object> | string | null,
  translate?: (key: string) => string,
  locale: string = 'en'
): string {
  const summary = (hubSummary ?? '').trim();
  const tool = (toolName ?? '').trim();
  if (summary && summary !== tool) {
    return summary;
  }
  const cmd = extractPermissionCommand(commandOrInput);
  const spec = permissionTitleSpec(tool, cmd);
  const rendered = formatPermissionTitleSpec(spec, translate, locale);
  return rendered || tool;
}
