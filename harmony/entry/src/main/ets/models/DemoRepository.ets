import { EndpointConfig, HttpFailure } from '../platform/HubTransport';
import type { BytesResponse } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';
import { Wire, ChatMessage, ResourceRow } from './Wire';
import type { BotmuxAttachmentMeta, BotmuxMessage } from '../core/BotmuxPresentation';
import { isValidMeetingLimitMinutes, isValidMeetingQuietMinutes } from '../core/SupervisionFleet';
import { TODO_LIST_SECTIONS } from './TodoViewWire';
import { HubRepository } from './HubRepository';
import type { HttpCallHeadersResponse } from './HubRepository';
import { DemoTransport } from './DemoTransport';
import { clientLocale } from '../core/ClientLocale';
import {
  DEMO_ACTION_BATCH_SUMMARY,
  DEMO_ASIDE_ORIGIN,
  DEMO_BENCHMARKS_TSV,
  DEMO_DIAGRAM_SVG,
  DEMO_ENGINE_SWITCH_KIND,
  DEMO_HTML_VIEW_BLOCK,
  DEMO_INFO_CATEGORIES,
  DEMO_METRICS_CSV,
  DEMO_NOTEBOOK_IPYNB,
  DEMO_PERSONAL_TODO_FIELDS,
  DEMO_PNG_BASE64,
  DEMO_QUIET_RE,
  DEMO_REPORT_CSS,
  DEMO_REPORT_HTML,
  DEMO_SIDE_TEXT_MAX,
  DEMO_TODOS_V2_AUTO_SEEN,
  DEMO_TODOS_V2_CAN_WAIT_SLA,
  DEMO_TODOS_V2_DIGEST_WINDOW,
  DEMO_TODOS_V2_REVIEW_SLA,
  DEMO_V17_HEALTH_CHART_BLOCK,
  DEMO_WAV_BASE64,
  demoAsideSupportedEngine,
  demoManagedBlocks,
  demoNormalizeInboxFolder,
  demoSameManagedBlocks,
  demoSha256Hex,
  demoTranslateSegmentText,
  demoValidApprovalPhrases,
  demoValidSpaceSlug,
  demoWatchWordsMap,
  mergeDemoLabsSeen,
  utf8Bytes,
  validDemoQuietHours
} from '../core/DemoRichMediaFixtures';
import type { DemoCronCheck, DemoTodosV2AttentionPrefs } from '../core/DemoRichMediaFixtures';
export type { DemoTodosV2AttentionPrefs };

type DemoRecord = Record<string, Object>;

function demoRecord(keys: string[], values: Object[]): DemoRecord { return Wire.payload(keys, values); }

function omitFields(source: DemoRecord, excluded: string[]): DemoRecord {
  const keys: string[] = [], values: Object[] = [];
  Object.keys(source).forEach((key: string) => {
    if (!excluded.includes(key)) { keys.push(key); values.push(source[key]); }
  });
  return Wire.payload(keys, values);
}

const DEMO_HUB: string = 'demo';
const DEMO_MANAGER: string = 'demo';
const DEMO_MACHINE: string = 'demo-mac';
const DEMO_BASE_URL: string = 'http://127.0.0.1:1/';
const DEMO_LARK_ACCOUNT: string = 'demo-lark-account';
const DEMO_LARK_CONVERSATION: string = 'demo-lark-room';
const DEMO_MAIL_ACCOUNT: string = 'demo-mail-account';
const MAX_TEXT_BYTES: number = 100000;
const MAX_BODY_BYTES: number = 256 * 1024;
const MAX_RESPONSE_BYTES: number = 4 * 1024 * 1024;
const MAX_TRANSCRIPT_ITEMS: number = 80;
const MAX_DATA_ROWS: number = 256;
const MAX_CACHED_OPERATIONS: number = 128;

interface DemoPath {
  parts: string[];
  query: Record<string, string>;
  paths: string[];
}

interface DemoTranslationJob {
  id: string;
  events: Record<string, Object>[];
}

interface DemoTranslationBlocks {
  blocks: DemoRecord[];
  suffix: string;
}

/** A synchronous roster for the demo entry screen; every call returns detached rows. */
export class DemoRoster {
  features: string[] = [];
  mainId: string = '';
  leaders: string[] = [];
  pinnedConversations: DemoRecord[] = [];
  conversationPinsSupported: boolean = true;
  machines: ResourceRow[] = [];
  sessions: ResourceRow[] = [];
  conversations: ResourceRow[] = [];
  todos: ResourceRow[] = [];
  knowledge: ResourceRow[] = [];
  inbox: ResourceRow[] = [];
}

function cloneRecord(value: DemoRecord): DemoRecord {
  const encoded = JSON.stringify(value);
  if (!encoded || utf8Bytes(encoded) > MAX_RESPONSE_BYTES) throw new HttpFailure(413, 'demo_payload_too_large');
  return Wire.record(JSON.parse(encoded) as Object);
}

function cloneRecords(values: DemoRecord[]): DemoRecord[] { return values.map((value: DemoRecord) => cloneRecord(value)); }

function nonEmpty(value: string, limit: number = 500): string {
  const trimmed = value.trim();
  if (!trimmed || utf8Bytes(trimmed) > limit) throw new HttpFailure(400, 'demo_invalid_input');
  return trimmed;
}

function textWithin(value: string, limit: number): string {
  if (utf8Bytes(value) > limit) throw new HttpFailure(413, 'demo_text_too_large');
  return value;
}

function safePath(value: string): boolean {
  if (!value || value.length > 512 || !value.startsWith('/demo/')) return false;
  if (/[\\\r\n\u0000-\u001f]/.test(value)) return false;
  return value.split('/').slice(1).every((part: string) => !!part && part !== '.' && part !== '..');
}

function queryDecode(value: string): string {
  try { return decodeURIComponent(value.replace(/\+/g, ' ')); }
  catch (_) { throw new HttpFailure(400, 'demo_invalid_path'); }
}

function parsePath(path: string): DemoPath {
  if (!path || path.length > 8192 || !path.startsWith('/api/v1/') || path.startsWith('//') || path.includes('#') ||
    /[\\\r\n\u0000-\u001f]/.test(path)) throw new HttpFailure(400, 'demo_invalid_path');
  const queryAt = path.indexOf('?'), rawPathname = queryAt < 0 ? path : path.slice(0, queryAt);
  const pathname = rawPathname.startsWith('/api/v1/extensions/') && rawPathname.endsWith('/-/')
    ? rawPathname.slice(0, -1)
    : rawPathname;
  const parts = pathname.split('/').slice(3);
  if (!parts.length || parts.some((part: string) => !part)) throw new HttpFailure(400, 'demo_invalid_path');
  const decoded = parts.map((part: string, index: number): string => {
    let value = '';
    try { value = decodeURIComponent(part); } catch (_) { throw new HttpFailure(400, 'demo_invalid_path'); }
    const allowViewSlash = index === 4 && parts[0] === 'assistant' && parts[1] === 'conversations' && parts[3] === 'views' &&
      value.split('/').every((sub: string) => !!sub && sub !== '.' && sub !== '..');
    if (!value || value === '.' || value === '..' || (!allowViewSlash && value.includes('/')) || value.includes('\\') || /[\u0000-\u001f]/.test(value))
      throw new HttpFailure(400, 'demo_invalid_path');
    return value;
  });
  const query: Record<string, string> = {};
  const repeatedPaths: string[] = [];
  const allowMultiPath = decoded[0] === 'machines' && decoded[2] === 'git' && decoded[3] === 'review';
  const allowMultiPreview = decoded[0] === 'sessions' && decoded[3] === 'items';
  if (queryAt >= 0 && queryAt < path.length - 1) {
    for (const component of path.slice(queryAt + 1).split('&')) {
      if (!component) continue;
      const equals = component.indexOf('='), key = queryDecode(equals < 0 ? component : component.slice(0, equals));
      const value = queryDecode(equals < 0 ? '' : component.slice(equals + 1));
      if (!key || (!(allowMultiPath && key === 'path') && !(allowMultiPreview && key === 'preview') && Object.keys(query).includes(key))) {
        throw new HttpFailure(400, 'demo_invalid_path');
      }
      query[key] = value;
      if (((allowMultiPath && key === 'path') || (allowMultiPreview && key === 'preview')) && value) {
        repeatedPaths.push(value);
      }
    }
  }
  return { parts: decoded, query: query, paths: repeatedPaths };
}

function rowFrom(data: DemoRecord, kind: string): ResourceRow {
  const row = ResourceRow.from(cloneRecord(data), kind);
  row.manager = Wire.text(data, 'manager', DEMO_MANAGER);
  return row;
}

function copyRows(data: DemoRecord[], kind: string): ResourceRow[] { return data.map((item: DemoRecord) => rowFrom(item, kind)); }

function lower(value: string): string { return value.toLowerCase(); }

export interface DemoTranscriptMeta {
  history: string;
  tailBranches: DemoRecord[];
}

/** A synchronous roster for the demo entry screen; every call returns detached rows. */
export class DemoRepository extends HubRepository {
  readonly features: string[] = [
    'managers',
    'messaging',
    'starred_messages',
    'assistant_search',
    'conversation_origin',
    'agent_autoname',
    'conversation_topics',
    'assistant_views',
    'assistant_html_bridge',
    'file_download',
    'upload_dir',
    'file_edit',
    'file_write',
    'file_mkdir',
    'file_copy',
    'file_zip',
    'terminal_panes',
    'pane_new_space',
    'agent_worktree',
    'git_review',
    'closeout.markdown.v1',
    'builtin_presets',
    'launcher_scope',
    'extension_secret_references',
    'todo_view',
    'todo_places',
    'todo_timeline',
    'todo_asks',
    'todo_seen',
    'assistant_aside',
    'session_side',
    'sessions_side_fold',
    'assistant_model_pick',
    'assistant_segments',
    'assistant_new_segment',
    'launcher_switch',
    'engine_switch',
    'code_intelligence',
    'tasks_contracts_v1',
    'tasks_write_routes_v1',
    'tasks_summary_v2',
    'tasks_write_ack_v2',
    'tasks_rounds_v1'
  ];
  private sessionsData: DemoRecord[] = [];
  private conversationsData: DemoRecord[] = [];
  private todosData: DemoRecord[] = [];
  private knowledgeData: DemoRecord[] = [];
  private inboxData: DemoRecord[] = [];
  private mailData: DemoRecord[] = [];
  private larkMessages: DemoRecord[] = [];
  private connectorThreads: Map<string, DemoRecord> = new Map();
  private fileModes: Map<string, number> = new Map();
  private starredData: DemoRecord[] = [];
  private standingRevision: number = 0;
  private standingData: DemoRecord[] = [];
  private demoWatchesState: Map<string, string> = new Map();
  private demoWatchesTimestamps: Map<string, DemoRecord> = new Map();
  private alwaysGrantsByConversation: Map<string, DemoRecord[]> = new Map();
  private leaderIds: string[] = [];
  private pinnedConversationsData: DemoRecord[] = [];
  private transcripts: Map<string, DemoRecord[]> = new Map();
  private pinsData: DemoRecord = {};
  private mutesData: DemoRecord = {};
  private defaultChatPermission:string='default';
  private inboxModelBinding:DemoRecord={};
  private inboxModelRevision:number=0;
  private interactionsData: DemoRecord[] = [];
  private todoDecisionsData: Map<string, DemoRecord[]> = new Map();
  private nextSuggestionsEnabled: boolean = true;
  private timelineHighlightsFlag: boolean = false;
  private intelligentUIV1Flag: boolean = false;
  private visualAnswersDensityMode: string = 'auto';
  private demoChannelsData: Map<string, DemoRecord> = new Map();
  private demoInboxFoldersEnabled: boolean = true;
  private demoInboxFolderRules: string = '';
  private demoClaudeTakeoverPlans: Map<string, DemoRecord> = new Map();
  private demoConversationSwitchBatches: Map<string, DemoRecord> = new Map();
  private todosV2AutoSeenMode: string = 'all_autonomous';
  private todosV2PendingReviewSLAHours: number = 24;
  private todosV2CanWaitSLAHours: number = 48;
  private todosV2FoldChildrenFlag: boolean = true;
  private todosV2QuietHoursStr: string = '';
  private todosV2DigestWindowMinutesVal: number = 0;
  private labsSeenData: string[] = [];
  private assistantSettingsRev: number = 1;
  private settledRuleSuggestions: Set<string> = new Set();
  private tracksData: DemoRecord[] = [];
  private trackKindsData: DemoRecord[] = [];
  private spaceMds: Map<string, DemoRecord> = new Map();
  private directionsData: DemoRecord[] = [];
  private lnModeEnabled: boolean = true;
  private pushInterceptsData: DemoRecord[] = [];
  private assistantNotificationsData: DemoRecord[] = [];
  private registeredDevices: Set<string> = new Set();
  private devicePrefsMap: Map<string, DemoRecord> = new Map();
  private ownerReplyApproval: boolean = false;
  private persistentOwnerActionCards: boolean = false;
  private ownerReplyApprovalPhrases: string[] = ['发', '同意'];
  private memoryDreamingEnabled: boolean = false;
  private memoryFilesData: DemoRecord[] = [];
  private memoryCardSeq: number = 0;
  private urgentCallSettingsData: DemoRecord = {};
  private urgentCallsData: Map<string, DemoRecord> = new Map();
  private urgentCallAutoTightens: DemoRecord[] = [];
  private urgentCallCandidates: DemoRecord[] = [];
  private urgentCallFeedbacks: Map<string, string> = new Map();
  private urgentCallFeedbackStreaks: Map<string, number> = new Map();
  private liveCallsData: DemoRecord[] = [];
  private weeklyReviewsData: Map<string, DemoRecord> = new Map();
  private weeklyReviewOrder: string[] = [];
  private weeklyReviewSettingsData: DemoRecord = {};
  private triageSwitchesData: DemoRecord = {};
  private conversationTopicsData: Map<string, DemoRecord> = new Map();
  private meetingQuietMinutesVal: number = 20;
  private meetingLimitMinutesVal: number = 180;
  private meetingQuietAutoEndVal: boolean = false;
  private activeRecordingsNowData: DemoRecord[] = [];
  private keepSeenUnreadEnabled: boolean = false;
  private turnChangesShownEnabled: boolean = false;
  private turnChangesConfigured: boolean = false;
  private demoConversationOrder: string[] = [];
  private spaceCloseUndoArchive: Map<string, string[]> = new Map();
  private demoDeliveryGate: string = 'merged';
  private demoCollabEnabled: boolean = true;
  private demoCollabLarkEnabled: boolean = true;
  private demoCollabTemplateId: string = 'demo-collab-release';
  private demoCollabGroups: DemoRecord[] = [];
  private demoCollabLarkRequests: DemoRecord[] = [];
  private demoCollabLarkBindings: DemoRecord[] = [];
  private demoMemoryDreamsData: DemoRecord = {};
  private todoLinksData: Map<string, DemoRecord[]> = new Map();
  private transcriptHistory: Map<string, string> = new Map();
  private demoTailBranches: Map<string, DemoRecord[]> = new Map();
  private demoBranches: Map<string, DemoRecord> = new Map();
  private demoGroupVersions: Map<string, DemoRecord[]> = new Map();
  private pendingEditGroups: Map<string, DemoRecord> = new Map();
  private modelProfilesRevision: number = 1;
  private activeModelProfileId: string = 'performance';
  private modelProfilesData: DemoRecord[] = [];
  private modelProfileRollbacks: DemoRecord[] = [];
  private modelProfileEvents: DemoRecord[] = [];
  private livePurposeBindings: Map<string, DemoRecord> = new Map();
  private liveLauncherModels: Map<string, DemoRecord> = new Map();
  private launchersData: DemoRecord[] = [];
  private launcherPresetsData: DemoRecord[] = [];
  private launcherSyncData: DemoRecord[] = [];
  private launcherSecretFlags: Map<string, DemoRecord> = new Map();
  private demoSegmentsEnabled: boolean = true;
  private demoConversationEpochs: Map<string, number> = new Map();
  private demoSwitchOperations: Map<string, DemoRecord> = new Map();
  private operationResults: Map<string, DemoRecord> = new Map();
  private operationOrder: string[] = [];
  private demoViewActions: Map<string, DemoRecord> = new Map();
  private demoMainHtmlItemId: string = '';
  private demoMainHtmlBlockKey: string = '';
  private demoTranslatePrefs: DemoRecord = demoRecord(['enabled', 'target', 'mail'], [false, 'zh-Hans', true]);
  private demoTranslationJobs: Map<string, DemoTranslationJob> = new Map();
  private demoEditedFiles: Map<string, DemoRecord> = new Map();
  private demoCreatedDirs: string[] = [];
  private demoZipArchives: Map<string, DemoRecord> = new Map();
  private demoFileOps: Map<string, DemoRecord> = new Map();
  private demoAgentWorktrees: Map<string, DemoRecord> = new Map();
  private demoTerminalHosts: DemoRecord[] = [];
  private demoKbTrashData: DemoRecord[] = [];
  private demoInboxPoliciesData: DemoRecord[] = [];
  private demoInboxMutesData: DemoRecord[] = [];
  private demoInboxMergesData: Map<string, DemoRecord> = new Map();
  private demoModuleEnabled: Map<string, boolean> = new Map();
  private demoModuleLoaded: Map<string, boolean> = new Map();
  private demoModulesReady: boolean = false;
  private demoInboxTodoUndosData: Map<string, DemoRecord> = new Map();
  private demoConversationCategoriesData: Map<string, string[]> = new Map();
  private demoExtensionTrustData: Map<string, DemoRecord> = new Map();
  private demoMailAccountsData: DemoRecord[] = [];
  private demoMailOAuthConfigs: Map<string, DemoRecord> = new Map();
  private demoFeishuGroupAccessData: DemoRecord = {};
  private demoFeishuSyncData: DemoRecord = {};
  private demoExtensionDetails: Map<string, DemoRecord> = new Map();
  private demoComputerData: DemoRecord = {};
  private demoComputerClipboardText: string = 'Copied from My Mac';
  private demoComputerAppsData: DemoRecord[] = [];
  private demoPhoneScreenActive: boolean = false;
  private demoPhoneScreenPlacedKey: string = '';
  private demoClipboardShareEnabled: boolean = true;
  private demoClipboardShareText: string = 'Shared clipboard snippet from My Mac';
  private demoDoctorFixed: boolean = false;
  private demoMachineEngine: string = 'herdr';
  private demoMachineEngineHosts: string[] = ['herdr'];
  private demoMachineEngineDefault: string = 'herdr';
  private demoMachineBotmux: boolean = true;
  private demoTrashedPaths: Map<string, DemoRecord> = new Map();
  private demoCleanedCaches: Set<string> = new Set();
  private demoOffloadToolInstalled: boolean = true;
  private demoOffloadItemsData: DemoRecord[] = [];
  private demoOffloadJobs: Map<string, DemoRecord> = new Map();
  private demoScheduledTasksData: DemoRecord[] = [];
  private demoScheduleRunsData: DemoRecord[] = [];
  private demoHandoffReceipts: Map<string, DemoRecord> = new Map();
  private demoRolePipelines: Map<string, DemoRecord> = new Map();
  private counter: number = 0;
  private messageSequence: number = 0;
  readonly mainId: string = 'demo-main';

  constructor(_local?: LocalStore) {
    // Do not give HubRepository the app database: local demo mutations have no remote receipt/journal.
    const transport = new DemoTransport(new EndpointConfig(DEMO_BASE_URL, DEMO_HUB, '', '', DEMO_MANAGER));
    super(new EndpointConfig(DEMO_BASE_URL, DEMO_HUB, '', '', DEMO_MANAGER), undefined, () => {}, DEMO_MANAGER, transport);
    transport.setBytesHandler(async (path: string, method: string): Promise<BytesResponse> => this.demoBytesRoute(path, method));
    this.reset();
  }

  /** Reset only the synthetic in-memory world; no user or real-Hub storage is touched. */
  reset(): void {
    this.defaultChatPermission='default';this.inboxModelBinding={};this.inboxModelRevision=0;
    this.nextSuggestionsEnabled = true; this.settledRuleSuggestions = new Set(); this.todoDecisionsData = new Map();
    this.demoHandoffReceipts = new Map();
    this.demoRolePipelines = new Map();
    this.timelineHighlightsFlag = false;
    this.intelligentUIV1Flag = false;
    this.visualAnswersDensityMode = 'auto';
    this.demoInboxFoldersEnabled = true;
    this.demoInboxFolderRules = 'File release alerts under work/alerts and design notes under work/design.';
    this.demoClaudeTakeoverPlans = new Map();
    this.demoConversationSwitchBatches = new Map();
    this.demoChannelsData = new Map();
    this.demoChannelsData.set('feishu', demoRecord(
      ['id', 'name', 'enabled', 'read_only', 'state', 'revision', 'target', 'features'],
      [
        'feishu', 'Feishu', true, false, 'connected', 'chan-rev-0',
        demoRecord(['kind'], ['main']),
        [
          demoRecord(['id', 'title', 'on'], ['mentions', 'Group mentions', true]),
          demoRecord(['id', 'title', 'on'], ['push_cards', 'Push summary cards', true])
        ]
      ]
    ));
    this.todosV2AutoSeenMode = 'all_autonomous';
    this.todosV2PendingReviewSLAHours = 24;
    this.todosV2CanWaitSLAHours = 48;
    this.todosV2FoldChildrenFlag = true;
    this.todosV2QuietHoursStr = '';
    this.todosV2DigestWindowMinutesVal = 0;
    this.labsSeenData = [];
    this.assistantSettingsRev = 1;
    this.demoComputerData = demoRecord(
      ['enabled', 'installed', 'version', 'daemon', 'accessibility', 'screen_recording', 'desktop', 'screen_sharing', 'no_auto_lock', 'screen_x264', 'backend', 'chatgpt', 'ready', 'displays', 'screen_video', 'phone_screen'],
      [
        true, true, '0.4.2', true, 'granted', 'granted', 'active', true, false, false, 'cua', false, true,
        [demoRecord(['id', 'x', 'y', 'width', 'height', 'main', 'scale'], [1, 0, 0, 1512, 982, true, 2])],
        demoRecord(['version', 'codecs', 'permission', 'asked', 'x264'], [1, ['hevc', 'h264'], 'granted', true, 'ffmpeg 7.1']),
        demoRecord(['version', 'permission'], [1, 'granted'])
      ]
    );
    this.demoComputerClipboardText = 'Copied from My Mac';
    this.demoComputerAppsData = [
      demoRecord(['bundle_id', 'name', 'at'], ['com.apple.Safari', 'Safari', '2026-11-27T08:00:00Z']),
      demoRecord(['bundle_id', 'name', 'at'], ['com.microsoft.VSCode', 'Visual Studio Code', '2026-11-26T16:30:00Z'])
    ];
    this.demoPhoneScreenActive = false;
    this.demoPhoneScreenPlacedKey = '';
    this.demoClipboardShareEnabled = true;
    this.demoClipboardShareText = 'Shared clipboard snippet from My Mac';
    this.demoDoctorFixed = false;
    this.demoMachineEngine = 'herdr';
    this.demoMachineEngineHosts = ['herdr'];
    this.demoMachineEngineDefault = 'herdr';
    this.demoMachineBotmux = true;
    this.demoTrashedPaths = new Map();
    this.demoCleanedCaches = new Set();
    this.demoOffloadToolInstalled = true;
    this.demoOffloadItemsData = [
      demoRecord(['id', 'name', 'kind', 'bytes', 'stored_bytes', 'origin_path', 'local_bytes', 'offloaded_at', 'restorable'],
        ['offload-item-1', 'old-dataset.tar.gz', 'file', 8 * 1024 * 1024 * 1024, 6 * 1024 * 1024 * 1024, '/demo/home/Downloads/old-dataset.tar.gz', 0, 1764000000, true])
    ];
    this.demoOffloadJobs = new Map();
    this.demoScheduledTasksData = [
      demoRecord(
        ['id', 'title', 'prompt', 'repeat', 'time', 'weekdays', 'every_minutes', 'cron', 'cron_text', 'next_run', 'enabled', 'push', 'session_id', 'permission_mode', 'last_status'],
        ['demo-task-weekday-brief', 'Morning release check', 'Summarize open release blockers and CI health.', 'cron', '', [], 0, '0 9 * * 1-5', 'At 09:00, Monday through Friday', '2026-11-30T09:00:00Z', true, 'asked', '', '', 'ok']
      ),
      demoRecord(
        ['id', 'title', 'prompt', 'repeat', 'time', 'weekdays', 'every_minutes', 'cron', 'cron_text', 'next_run', 'enabled', 'push', 'session_id', 'permission_mode', 'last_status'],
        ['demo-task-digest', 'End-of-day wrap-up', 'Draft an end-of-day status update from completed tasks.', 'daily', '18:30', [1, 2, 3, 4, 5], 0, '', '', '2026-11-27T18:30:00Z', true, 'asked', '', '', 'ok']
      )
    ];
    this.demoScheduleRunsData = [
      demoRecord(['id', 'title', 'kind', 'status', 'at', 'session_id', 'machine_id'], ['demo-run-1', 'Morning release check', 'task', 'done', '2026-11-27T09:00:00Z', 'demo-auto-summary', DEMO_MACHINE])
    ];
    this.memoryDreamingEnabled = false; this.memoryCardSeq = 1;
    this.memoryFilesData = [
      demoRecord(['name', 'content', 'updated_at'], [
        'MEMORY.md',
        '# Memory\n\n- [User preferences and corrections](dreaming.md) — Auto-consolidated preferences from recent main chats\n- [Release communication style](release-style.md) — Keep release notes concise and verification-first\n- [HarmonyOS client architecture](project-harmony.md) — Pure TS core modules and ArkTS V2 views\n',
        '2026-11-27T08:30:00Z'
      ]),
      demoRecord(['name', 'content', 'updated_at', 'card'], [
        'dreaming.md',
        '---\ntitle: Consolidated Preferences\ntype: user\ndescription: Auto-consolidated preferences from recent main chats\n---\n\n- Prefer direct diffs and exact test counts over high-level summaries.\n- Keep HarmonyOS UI compatible with compact 360vp slabs and wide foldables.\n',
        '2026-11-27T08:30:00Z',
        demoRecord(['title', 'category', 'description', 'body', 'revision', 'edit_metadata'], [
          'Consolidated Preferences',
          'user',
          'Auto-consolidated preferences from recent main chats',
          '- Prefer direct diffs and exact test counts over high-level summaries.\n- Keep HarmonyOS UI compatible with compact 360vp slabs and wide foldables.',
          'demo-mem-rev-dreaming-1',
          false
        ])
      ]),
      demoRecord(['name', 'content', 'updated_at', 'card'], [
        'release-style.md',
        '---\ntitle: Release Communication Style\ntype: feedback\ndescription: Keep release notes concise and verification-first\n---\n\nReport exact command counts, commit SHA, and PR number without extrapolation.\n',
        '2026-11-26T18:10:00Z',
        demoRecord(['title', 'category', 'description', 'body', 'revision', 'edit_metadata'], [
          'Release Communication Style',
          'feedback',
          'Keep release notes concise and verification-first',
          'Report exact command counts, commit SHA, and PR number without extrapolation.',
          'demo-mem-rev-release-1',
          true
        ])
      ]),
      demoRecord(['name', 'content', 'updated_at', 'card'], [
        'project-harmony.md',
        '---\ntitle: HarmonyOS Client Architecture\ntype: project\ndescription: Pure TS core modules and ArkTS V2 views\n---\n\nKeep domain parsers in pure TypeScript under core/ so Node host tests run without ArkUI stubs.\n',
        '2026-11-25T15:00:00Z',
        demoRecord(['title', 'category', 'description', 'body', 'revision', 'edit_metadata'], [
          'HarmonyOS Client Architecture',
          'project',
          'Pure TS core modules and ArkTS V2 views',
          'Keep domain parsers in pure TypeScript under core/ so Node host tests run without ArkUI stubs.',
          'demo-mem-rev-harmony-1',
          true
        ])
      ])
    ];
    this.urgentCallAutoTightens = [];
    this.urgentCallFeedbacks = new Map();
    this.urgentCallFeedbackStreaks = new Map();
    this.urgentCallCandidates = [
      demoRecord(
        ['app_id', 'name', 'chat_id', 'chat_name', 'last_seen'],
        ['cli_oncall_bot_1', 'ReleaseOncallBot', 'oc_prod_oncall', '#prod-oncall', new Date().toISOString()]
      )
    ];
    this.urgentCallSettingsData = demoRecord(
      ['enabled', 'rules', 'daily_cap', 'quiet', 'retry_minutes', 'ring_computers',
        'triggers', 'oncall_p0_break_quiet', 'auto_tightenings'],
      [
        false,
        [
          demoRecord(['id', 'builtin'], ['money_loss', true]),
          demoRecord(['id', 'builtin'], ['harm', true]),
          demoRecord(['id', 'builtin'], ['agent_disaster', true])
        ],
        3,
        Wire.parse('{"v":null}')['v'],
        3,
        true,
        demoRecord(
          ['oncall'],
          [
            demoRecord(
              ['enabled', 'push_window_minutes', 'min_severity', 'trusted_senders', 'trusted_chats'],
              [false, 3, 'P1', [], []]
            )
          ]
        ),
        false,
        []
      ]
    );
    this.seedDemoCallsAndWeeklyReviews();
    this.triageSwitchesData = demoRecord(
      ['enabled', 'decide', 'auto_continue', 'wake', 'reply_reminder', 'reply_reminder_minutes', 'closeout', 'closeout_ask'],
      [false, false, false, false, true, 30, false, false]
    );
    this.conversationTopicsData = new Map(); this.keepSeenUnreadEnabled = false; this.turnChangesShownEnabled = false; this.turnChangesConfigured = false; this.demoConversationOrder = []; this.spaceCloseUndoArchive = new Map();
    this.transcriptHistory = new Map(); this.demoTailBranches = new Map(); this.demoBranches = new Map();
    this.demoGroupVersions = new Map(); this.pendingEditGroups = new Map();
    this.resetModelProfilesAndLaunchers();
    this.counter = 0; this.messageSequence = 0; this.transcripts = new Map(); this.operationResults = new Map(); this.operationOrder = [];
    this.demoViewActions = new Map(); this.demoMainHtmlItemId = ''; this.demoMainHtmlBlockKey = '';
    this.demoTranslatePrefs = demoRecord(['enabled', 'target', 'mail'], [false, 'zh-Hans', true]);
    this.demoTranslationJobs = new Map();
    this.demoEditedFiles = new Map();
    this.demoCreatedDirs = [];
    this.demoZipArchives = new Map();
    this.demoFileOps = new Map();
    this.demoAgentWorktrees = new Map();
    this.demoTerminalHosts = [
      demoRecord(
        ['kind', 'stream', 'control', 'new_tab', 'worktree', 'abilities', 'workspaces', 'tabs', 'panes'],
        [
          'herdr', true, true, true, true,
          demoRecord(['rename', 'close_pane', 'split', 'close_tab', 'git', 'run_here'], [true, true, true, true, true, true]),
          [demoRecord(['id', 'label', 'number', 'cwd', 'branch'], ['ws-1', 'ReleaseDesk', 1, '/demo/ReleaseDesk', 'main'])],
          [demoRecord(['id', 'workspace_id', 'label', 'number'], ['tab-1', 'ws-1', 'Main Shell', 1])],
          [
            demoRecord(['pane', 'terminal', 'tab_id', 'workspace_id', 'agent', 'status', 'title', 'cwd', 'session_id', 'foreground', 'agent_session'],
              ['pane-release-1', 'pane:pane-release-1', 'tab-1', 'ws-1', 'claude', 'idle', 'Release checks runner', '/demo/ReleaseDesk', 'demo-release', 'zsh', 'demo-release']),
            demoRecord(['pane', 'terminal', 'tab_id', 'workspace_id', 'agent', 'status', 'title', 'cwd', 'session_id', 'foreground', 'agent_session'],
              ['pane-finished-1', 'pane:pane-finished-1', 'tab-1', 'ws-1', 'claude', 'done', 'Build finished cleanly', '/demo/ReleaseDesk', '', 'exit 0', 'demo-agent-finished'])
          ]
        ]
      )
    ];
    this.demoKbTrashData = [];
    this.demoInboxPoliciesData = [
      demoRecord(['id', 'source', 'source_name', 'tag', 'value', 'name', 'tier', 'twin', 'created_at', 'updated_at'],
        ['demo-pol-1', 'github', 'GitHub', 'repo', 'example-org/releasedesk', 'releasedesk', 'action', 'first', '2026-11-26T09:00:00Z', '2026-11-26T09:00:00Z'])
    ];
    this.demoInboxMutesData = [];
    this.demoInboxMergesData = new Map();
    this.demoInboxTodoUndosData = new Map();
    this.demoConversationCategoriesData = new Map();
    this.demoExtensionTrustData = new Map();
    this.demoExtensionTrustData.set('demo-ext-notes', demoRecord(['extension', 'trust', 'categories', 'revision'],
      ['demo-ext-notes', 'owner', ['health', 'finance'], 'trust-rev-0']));
    this.demoMailAccountsData = [
      demoRecord(['id', 'name', 'email', 'auth', 'inbox'], [DEMO_MAIL_ACCOUNT, 'Demo Mailbox', 'inbox@example.test', 'password', true])
    ];
    this.demoMailOAuthConfigs = new Map();
    this.demoMailOAuthConfigs.set('google', demoRecord(['configured', 'client_id'], [true, 'demo-google-client']));
    this.demoMailOAuthConfigs.set('microsoft', demoRecord(['configured', 'client_id'], [true, 'demo-ms-client']));
    this.demoFeishuGroupAccessData = demoRecord(
      ['revision', 'paired', 'policy', 'available_tools', 'recent_requests'],
      [
        1,
        true,
        demoRecord(
          ['mode', 'allowed_users', 'allowed_chats', 'blocked_users', 'blocked_chats', 'guest_tools', 'per_chat_hourly'],
          [
            'allowlist',
            [demoRecord(['open_id', 'name'], ['ou_demo_1', 'Mina Example'])],
            [demoRecord(['chat_id', 'name'], ['oc_demo_release', 'Release room'])],
            [],
            [],
            [],
            20
          ]
        ),
        [demoRecord(['name', 'connector'], ['search', 'kb'])],
        []
      ]
    );
    this.demoFeishuSyncData = demoRecord(
      ['available', 'schedule_hour', 'im_poll', 'accounts', 'bots', 'bindings'],
      [
        true,
        9,
        true,
        [demoRecord(['id', 'label', 'brand', 'name'], ['demo-acc-1', 'Demo Feishu', 'feishu', 'Mina Example'])],
        [demoRecord(['bot_id', 'label', 'app_id', 'domain', 'role', 'tier', 'approval', 'primary', 'has_secret', 'registering'],
          ['primary', 'Primary Bot', 'cli_demo_app', 'feishu', 'chat_and_sync', 'docs', '', true, true, false])],
        [demoRecord(
          ['key', 'bot_id', 'account_id', 'label', 'tier', 'enabled', 'health', 'error', 'last_run_at', 'next_run_at', 'last_messages', 'last_docs', 'running'],
          ['primary:demo-acc-1', 'primary', 'demo-acc-1', 'Demo Feishu', 'docs', true, 'ok', '', '2026-11-27T08:40:00Z', '2026-11-28T09:00:00Z', 18, 5, false]
        )]
      ]
    );
    this.connectorThreads = new Map(); this.fileModes = new Map();
    this.fileModes.set('/demo/ReleaseDesk', 0o755);
    this.fileModes.set('/demo/ReleaseDesk/src', 0o755);
    this.fileModes.set('/demo/ReleaseDesk/tests', 0o755);
    this.fileModes.set('/demo/ReleaseDesk/CHANGELOG.md', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/README.md', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/package.json', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/metrics.csv', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/benchmarks.tsv', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/release-analysis.ipynb', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/release-report.html', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/report.css', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/diagram.svg', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/release-chime.wav', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/preview-card.png', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/src/release.ts', 0o750);
    this.fileModes.set('/demo/ReleaseDesk/src/index.ts', 0o644);
    this.fileModes.set('/demo/ReleaseDesk/tests/release.test.ts', 0o644);
    this.fileModes.set('/demo/Notes', 0o755);
    this.fileModes.set('/demo/Notes/architecture.md', 0o644);
    this.fileModes.set('/demo/Notes/release-checklist.md', 0o644);
    this.starredData = [];
    this.leaderIds = [];
    this.pinnedConversationsData = [];
    this.standingRevision = 1;
    this.initDemoWatches();
    this.standingData = [
      demoRecord(
        ['id', 'machine_id', 'directory', 'actions', 'conditions', 'quote', 'source', 'granted_at', 'reversible'],
        ['sa_demo_release', DEMO_MACHINE, '/demo/ReleaseDesk', ['merge', 'push'], ['ci_green', 'no_conflicts'],
          'Always merge and push ReleaseDesk when all checks are green.', 'Main conversation', '2026-11-26T10:15:00Z', true]
      ),
      demoRecord(
        ['id', 'machine_id', 'directory', 'actions', 'conditions', 'quote', 'source', 'granted_at', 'reversible'],
        ['sa_demo_deploy', DEMO_MACHINE, '/demo/Notes', ['deploy-test', 'send'], [],
          'Deploy Notes to test and send summary updates.',
          'Suggested rule: the same answer 3 times in 14 days, confirmed with Always.', '2026-11-25T14:20:00Z', false]
      )
    ];
    this.alwaysGrantsByConversation = new Map();
    this.alwaysGrantsByConversation.set(this.mainId, [
      demoRecord(['key_hash', 'tool_name', 'created_at'], ['a'.repeat(64), 'Bash', '2026-11-27T08:50:00Z'])
    ]);
    this.pinsData = demoRecord(['spaces', 'sessions'], [[], [DEMO_MACHINE + '/demo-agent-changelog', DEMO_MACHINE + '/demo-agent-notes']]);
    this.mutesData = demoRecord(['spaces', 'sessions', 'allowed'], [[], [], []]);
    this.activeRecordingsNowData = [
      demoRecord(['id', 'name', 'device', 'started_at'], ['demo-rec-live-1', 'Release Standup', 'computer', '2026-12-04T19:00:00Z'])
    ];
    const capabilities: DemoRecord = demoRecord(
      ['read', 'send', 'approve', 'interrupt', 'terminal', 'close', 'rename', 'rewind', 'edit_in_place', 'rewind_code'],
      [true, true, true, true, true, true, true, true, true, true]
    );
    const session = (id: string, title: string, state: string, status: string, cwd: string, branch: string,
      launcher: string, model: string, lastText: string): DemoRecord => demoRecord(
      ['id', 'session_id', 'machine_id', 'manager', 'title', 'state', 'status', 'cwd', 'repo_root', 'worktree', 'branch', 'git_branch', 'space_name',
        'source_kind', 'capabilities', 'pane_id', 'slot_name', 'launcher', 'model', 'last_text', 'assistant', 'archived', 'read_only', 'can_fork', 'updated_at'],
      [id, id, DEMO_MACHINE, DEMO_MANAGER, title, state, status, cwd, (cwd === '/demo/Notes' ? '/demo/Notes' : '/demo/ReleaseDesk'), cwd, branch, branch, (cwd === '/demo/Notes' ? 'Notes' : 'ReleaseDesk'), 'live',
        cloneRecord(capabilities), 'demo:pane-' + id, title, launcher, model, lastText, false, false, false, true, '2026-11-27T09:00:00Z']);
    const changelog = session('demo-agent-changelog', 'Prepare the changelog', 'working', 'working', '/demo/ReleaseDesk', 'docs', 'codex', 'gpt-5.3-codex', 'Drafting v2.4 changelog & verifying diffs...');
    const coverageId = 'demo-agent-changelog@coverage';
    const wfAgentOneId = 'demo-agent-changelog@wf-a1';
    const wfAgentTwoId = 'demo-agent-changelog@wf-a2';
    changelog['subagents'] = [demoRecord(['id', 'session_id', 'type', 'description', 'tool_use_id', 'running', 'status', 'steps', 'model', 'tokens', 'last_text', 'last_tool'],
      ['coverage', coverageId, 'audit', 'Check release-note coverage', 'demo-changelog-coverage', false, 'done', 4, 'claude-sonnet-4-6', 12400, 'Each change has a release note.', demoRecord(['id', 'name', 'summary'], ['demo-cov-tool', 'Read', 'CHANGELOG.md'])])];
    changelog['workflows'] = [
      demoRecord(
        ['task_id', 'run_id', 'name', 'summary', 'status', 'running', 'phases', 'phase', 'phase_index', 'phase_count', 'tool_use_id', 'phase_stats', 'agents_started', 'agents_done', 'agents_failed', 'agents_running', 'tokens', 'calls', 'started_at', 'updated_at', 'agents'],
        [
          'demo-wf-parity', 'demo-wf-run-1', 'Release verification', 'Auditing changes and building host suite', 'running', true,
          ['Audit', 'Build', 'Review'], 'Build', 2, 3, 'demo-changelog-wf',
          [
            demoRecord(['title', 'started', 'done', 'running', 'failed'], ['Audit', 1, 1, 0, 0]),
            demoRecord(['title', 'started', 'done', 'running', 'failed'], ['Build', 1, 0, 1, 0]),
            demoRecord(['title', 'started', 'done', 'running', 'failed'], ['Review', 0, 0, 0, 0])
          ],
          2, 1, 0, 1, 24800, 12, '2026-11-27T08:52:00Z', '2026-11-27T09:00:00Z',
          [
            demoRecord(['id', 'session_id', 'label', 'phase', 'running', 'status', 'model', 'tokens', 'calls', 'last_text', 'latest_tool'], [
              'wf-a1', wfAgentOneId, 'Diff Auditor', 'Audit', false, 'done', 'gpt-5.3-codex', 11200, 6, 'Verified ReleaseDesk diffs.', demoRecord(['name', 'summary'], ['Read', 'src/release.ts'])
            ]),
            demoRecord(['id', 'session_id', 'label', 'phase', 'running', 'status', 'model', 'tokens', 'calls', 'last_text', 'latest_tool'], [
              'wf-a2', wfAgentTwoId, 'Host Test Runner', 'Build', true, 'running', 'gpt-5.3-codex', 13600, 6, 'Running release-gate verification...', demoRecord(['name', 'summary'], ['Bash', 'npm test -- release-gate'])
            ])
          ]
        ]
      )
    ];
    const changelogCaps = Wire.object(changelog, 'capabilities');
    changelogCaps['queue_send_now'] = true;
    changelogCaps['modes'] = true;
    changelog['capabilities'] = changelogCaps;
    changelog['effort'] = 'medium';
    changelog['efforts'] = ['low', 'medium', 'high', 'xhigh'];
    changelog['service_tiers'] = [
      demoRecord(['id', 'name'], ['default', 'Standard']),
      demoRecord(['id', 'name', 'description'], ['priority', 'Fast', 'Uses more quota'])
    ];
    changelog['service_tier'] = 'default';
    changelog['queued'] = ['Include Mate XT 2 tri-fold notes', 'Double-check zh_CN strings'];
    changelog['queued_relayed'] = 0;
    changelog['context_tokens'] = 168000;
    changelog['context_window'] = 200000;
    changelog['swarm'] = demoRecord(
      ['present', 'swarm_id', 'title', 'active', 'worker_count', 'working_count', 'waiting_count', 'stopped_count', 'member_count'],
      [true, 'demo-swarm-1', 'Harmony Fold Polish', true, 2, 2, 0, 0, 3]
    );
    const archivedAgent = session('demo-agent-archived', 'Audit Q4 release tags', 'idle', 'offline', '/demo/ReleaseDesk', 'release/q4', 'claude', 'claude-sonnet-4-6', 'Archived release audit session from last week.');
    archivedAgent['archived'] = true;
    archivedAgent['updated_at'] = '2026-11-24T17:15:00Z';
    const botmuxAgent = session('demo-agent-botmux', 'Release room Lark bridge', 'idle', 'done', '/demo/ReleaseDesk', 'main', 'claude', 'claude-sonnet-4-6', 'Replied in Release room thread.');
    botmuxAgent['archived'] = true;
    botmuxAgent['host'] = 'botmux';
    botmuxAgent['host_kind'] = 'botmux';
    botmuxAgent['botmux_external_trigger'] = true;
    botmuxAgent['botmux_external_trigger_reason'] = 'Lark webhook relay handles external triggers';
    botmuxAgent['updated_at'] = '2026-11-26T14:20:00Z';
    const notesAgent = session('demo-agent-notes', 'Organize project notes', 'unread', 'done', '/demo/Notes', 'main', 'claude', 'claude-opus-4-6', 'Grouped 14 architecture notes by milestone.');
    notesAgent['agent'] = 'claude';
    notesAgent['engine_history'] = [
      demoRecord(['session_id', 'agent', 'until'], ['demo-agent-notes-prior', 'codex', '2026-11-27T08:40:00Z'])
    ];
    notesAgent['work'] = demoRecord(
      ['phase', 'kind', 'closeout', 'artifacts'],
      [
        'done',
        'work',
        demoRecord(
          ['status', 'delivery', 'unblock', 'did', 'merged', 'deployed', 'verified', 'next', 'missing', 'checked'],
          [
            'done',
            'notes-v2.4-summary',
            'Release owner approves staging deploy window',
            ['Grouped 14 architecture notes by milestone.', 'Verified offline KaTeX formulas and Mermaid workflow diagrams.'],
            'yes',
            'no',
            '42/42 host suites green; offline bundle assets verified.',
            'Tag release branch after design sign-off.',
            'Staging deployment awaiting owner window.',
            demoRecord(['merged', 'deployed', 'local_deployment'], ['yes', 'no', true])
          ]
        ),
        [
          demoRecord(['kind', 'ref'], ['pr', 'https://github.com/nwverse/persona/pull/22043']),
          demoRecord(['kind', 'ref'], ['commit', '9faede56d']),
          demoRecord(['kind', 'ref'], ['branch', 'feat/harmony-wave27c-code-diagrams-closeout'])
        ]
      ]
    );
    const reviewAgent = session('demo-agent-review', 'Review release checks', 'needs_you', 'idle', '/demo/ReleaseDesk', 'main', 'claude', 'claude-sonnet-4-6', 'Release audit ready · Awaiting plan approval');
    reviewAgent['context_tokens'] = 64000;
    reviewAgent['context_window'] = 200000;
    reviewAgent['state_since'] = new Date(Date.now() - 12 * 60000).toISOString();
    reviewAgent['deadline'] = new Date(Date.now() + 42 * 60000).toISOString();
    reviewAgent['prompt_cache'] = demoRecord(['cache_read', 'cache_write', 'in', 'hit_rate', 'expires_at'], [54000, 3200, 6800, 0.89, new Date(Date.now() + 240000).toISOString()]);
    this.demoSegmentsEnabled = true;
    this.demoConversationEpochs = new Map();
    this.demoSwitchOperations = new Map();
    this.sessionsData = [
      reviewAgent,
      changelog,
      notesAgent,
      archivedAgent,
      botmuxAgent
    ];
    const mainSuggestions: DemoRecord[] = [
      demoRecord(['text', 'risky'], ['Summarize open release blockers', false]),
      demoRecord(['text', 'risky'], ['Show recent token usage', false]),
      demoRecord(['text', 'risky'], ['Run git push origin main', true])
    ];
    const mainServiceTiers: DemoRecord[] = [
      demoRecord(['id', 'name'], ['default', 'Standard']),
      demoRecord(['id', 'name', 'description'], ['priority', 'Fast', 'Uses more quota'])
    ];
    const mainCaps = demoRecord(['read', 'send', 'modes', 'rewind', 'edit_in_place', 'rewind_code'], [true, true, true, true, true, false]);
    const assistantCaps = demoRecord(['read', 'send', 'rewind', 'edit_in_place', 'rewind_code'], [true, true, true, true, false]);
    this.conversationsData = [
      demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'archived', 'can_fork', 'assistant', 'launcher', 'model', 'effort', 'efforts', 'service_tiers', 'service_tier', 'capabilities', 'suggestions', 'updated_at', 'last_text'],
        [this.mainId, this.mainId, DEMO_MACHINE, DEMO_MANAGER, 'Main conversation', true, 'main', 'user', false, false, true, 'codex', 'gpt-5.3-codex', 'medium', ['low', 'medium', 'high', 'xhigh'], mainServiceTiers, 'default', mainCaps, mainSuggestions, '2026-11-27T09:00:00Z', 'Ready to explore the local Persona demo.']),
      demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'archived', 'can_fork', 'assistant', 'capabilities', 'updated_at', 'last_text'],
        ['demo-recent-review', 'demo-recent-review', DEMO_MACHINE, DEMO_MANAGER, 'Release checklist', false, 'recent', 'user', false, true, true, cloneRecord(assistantCaps), '2026-11-27T08:40:00Z', 'Start with the release checks, then confirm the changelog and open issues.']),
      demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'automatic', 'archived', 'can_fork', 'assistant', 'capabilities', 'updated_at', 'last_text'],
        ['demo-auto-summary', 'demo-auto-summary', DEMO_MACHINE, DEMO_MANAGER, 'Daily summary', false, 'automatic', 'task', true, false, true, true, cloneRecord(assistantCaps), '2026-11-27T07:30:00Z', 'Three sample tasks are ready to inspect in this local demo.']),
      demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'archived', 'can_fork', 'assistant', 'updated_at', 'last_text'],
        ['demo-archived-notes', 'demo-archived-notes', DEMO_MACHINE, DEMO_MANAGER, 'Q4 design review notes', false, 'recent', 'user', true, true, true, '2026-11-25T16:30:00Z', 'Summarized the Q4 Liquid Glass token alignment across iOS and HarmonyOS.']),
      demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'space', 'archived', 'can_fork', 'assistant', 'capabilities', 'updated_at', 'last_text'],
        ['demo-space-release-ops', 'demo-space-release-ops', DEMO_MACHINE, DEMO_MANAGER, 'Release Operations kickoff', false, 'recent', 'user', 'release-ops', false, true, true, cloneRecord(assistantCaps), '2026-11-27T09:05:00Z', 'Tracking release readiness checklists, build sign-off, and rollout tasks.'])
    ];
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-space-release-ops'), [
      this.item('user', 'What is open in Release Operations right now?'),
      this.item('assistant', 'Release candidate v2.4 has 42/42 host suites passing. Two checklist items remain before final sign-off.')
    ]);
    this.tracksData = [
      demoRecord(
        ['slug', 'kind', 'title', 'icon', 'description', 'default_categories', 'template', 'config', 'builtin', 'archived', 'revision'],
        [
          'health', 'health', 'Health', 'leaf', 'Personal health and wellness.', ['health'], '',
          demoRecord(['schema', 'default_categories', 'sidebar'], [1, ['health'], demoRecord(['group', 'order', 'icon'], ['spaces', 0, 'leaf'])]),
          true, false, 1
        ]
      ),
      demoRecord(
        ['slug', 'kind', 'title', 'icon', 'description', 'default_categories', 'template', 'config', 'builtin', 'archived', 'revision'],
        [
          'release-ops', 'space', 'Release Operations', 'layers',
          'Coordinates release checklists, build readiness, and rollout sign-off.',
          ['finance'], '',
          demoRecord(['schema', 'default_categories', 'sidebar'], [1, ['finance'], demoRecord(['group', 'order', 'icon'], ['spaces', 1, 'layers'])]),
          false, false, 1
        ]
      )
    ];
    this.trackKindsData = [
      demoRecord(
        ['slug', 'title', 'config', 'builtin', 'revision', 'disabled', 'warnings'],
        [
          'space', 'Space',
          demoRecord(['schema', 'default_categories', 'sidebar'], [1, [], demoRecord(['group', 'order', 'icon'], ['spaces', 1, 'layers'])]),
          true, 1, '', []
        ]
      )
    ];
    this.spaceMds = new Map();
    this.spaceMds.set('release-ops', demoRecord(
      ['content', 'digest', 'state'],
      [
        '# Release Operations\n\nKeep release checklists, HarmonyOS build gates, and rollout sign-off notes together.\n\n<!-- persona:managed:state:begin -->\nRelease candidate v2.4 is in verification with 42/42 host suites green.\n<!-- persona:managed:state:end -->\n',
        'demo-space-md-digest-1',
        'Release candidate v2.4 is in verification with 42/42 host suites green.'
      ]
    ));
    this.directionsData = [
      demoRecord(
        ['id', 'name', 'secretary', 'counts', 'running', 'tasks', 'external', 'sessions'],
        [
          'demo-dir-release',
          'Release Readiness',
          false,
          demoRecord(['working', 'needs_you', 'stuck', 'review', 'planned', 'done'], [1, 1, 0, 1, 0, 1]),
          true,
          [
            demoRecord(['id', 'title', 'state', 'agents'], [
              'demo-todo-release',
              'Review the release checklist',
              'needs_you',
              [demoRecord(['machine_id', 'session_id', 'title', 'agent', 'state', 'children'], [
                DEMO_MACHINE, 'demo-agent-review', 'Review release checks', 'claude', 'needs_you', []
              ])]
            ]),
            demoRecord(['id', 'title', 'state', 'agents'], [
              'demo-todo-docs',
              'Prepare release notes',
              'working',
              [demoRecord(['machine_id', 'session_id', 'title', 'agent', 'state', 'children'], [
                DEMO_MACHINE, 'demo-agent-changelog', 'Prepare the changelog', 'codex', 'working', []
              ])]
            ])
          ],
          false,
          [
            demoRecord(['machine_id', 'session_id', 'title', 'source', 'at', 'state'], [
              DEMO_MACHINE, 'demo-agent-review', 'Review release checks', 'owner', '2026-11-27T08:50:00Z', 'needs_you'
            ]),
            demoRecord(['machine_id', 'session_id', 'title', 'source', 'at', 'state'], [
              DEMO_MACHINE, 'demo-recent-review', 'Release checklist', 'leader', '2026-11-27T08:40:00Z', 'working'
            ])
          ]
        ]
      )
    ];
    this.lnModeEnabled = true;
    const now = new Date();
    const todayAt = (hours: number, mins: number): string => {
      const d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), hours, mins, 0, 0);
      return d.toISOString();
    };
    this.pushInterceptsData = [
      demoRecord(
        ['at', 'level', 'reason', 'summary', 'manager', 'machine_id', 'session_id', 'todo_id'],
        [todayAt(0, 15), 'P1', 'ln_dedup_12h', 'Release audit plan is waiting for sign-off', DEMO_MANAGER, DEMO_MACHINE, 'demo-agent-review', 'demo-todo-release']
      ),
      demoRecord(
        ['at', 'level', 'reason', 'summary', 'manager', 'also'],
        [todayAt(0, 5), 'P2', 'ln_p2_silent', 'Background build cache scan completed cleanly', DEMO_MANAGER, ['Nightly artifact retention check passed']]
      )
    ];
    this.assistantNotificationsData = [
      demoRecord(
        ['id', 'kind', 'source', 'title', 'body', 'at', 'machine_id', 'session_id', 'todo_id', 'held', 'held_reason', 'push_level', 'ack'],
        [
          'demo-notif-1',
          'notify_user',
          'agent',
          'Release audit plan is waiting for sign-off',
          'Review the pre-release checklist and approve to proceed.',
          todayAt(0, 16),
          DEMO_MACHINE,
          'demo-agent-review',
          'demo-todo-release',
          true,
          'ln_dedup_12h',
          'P1',
          demoRecord(['state'], ['unhandled'])
        ]
      ),
      demoRecord(
        ['id', 'kind', 'source', 'title', 'body', 'at', 'machine_id', 'session_id', 'conversation_title', 'held', 'held_reason', 'ack'],
        [
          'demo-notif-2',
          'notify_user',
          'assistant',
          'Release checklist notes',
          'Summarized pending verification checks in Release checklist.',
          todayAt(0, 12),
          DEMO_MACHINE,
          'demo-recent-review',
          'Release checklist',
          true,
          'decision_gate_not_owner_action',
          demoRecord(['state'], ['unhandled'])
        ]
      ),
      demoRecord(
        ['id', 'kind', 'source', 'title', 'body', 'at', 'task_id', 'task_title', 'run_id', 'run_status', 'delivery_failed', 'delivery_outcome', 'delivery_reason', 'fallback_channel', 'fallback_status', 'fallback_reason', 'ack'],
        [
          'demo-notif-3',
          'routine_push',
          'schedule',
          'Daily release digest',
          'All 42 host suites passed; Push registration token expired, delivered via Feishu.',
          todayAt(0, 9),
          'demo-task-daily',
          'Daily release digest',
          'demo-run-1',
          'done',
          true,
          'refused',
          'push_registration_expired',
          'feishu',
          'sent',
          'Delivered via Feishu DM',
          demoRecord(['state'], ['unhandled'])
        ]
      ),
      demoRecord(
        ['id', 'kind', 'source', 'title', 'body', 'at', 'machine_id', 'session_id', 'conversation_title', 'ack'],
        [
          'demo-notif-4',
          'notify_user',
          'assistant',
          'Yesterday release build finished',
          'Archive bundle completed for v2.3.',
          new Date(now.getTime() - 24 * 3600 * 1000).toISOString(),
          DEMO_MACHINE,
          this.mainId,
          'Main conversation',
          demoRecord(['state', 'at'], ['handled', todayAt(0, 1)])
        ]
      )
    ];
    this.registeredDevices = new Set(['demo-device']);
    this.devicePrefsMap = new Map();
    this.devicePrefsMap.set('demo-device', demoRecord(
      ['input', 'done', 'live_activity', 'lock_details', 'mute_while_desktop', 'muted_managers', 'quiet', 'long_turn_seconds', 'done_delay_seconds'],
      [
        true,
        'long',
        true,
        false,
        false,
        [],
        demoRecord(['enabled', 'start', 'end', 'tz'], [false, '23:00', '07:00', 'UTC']),
        60,
        60
      ]
    ));
    this.ownerReplyApproval = false;
    this.persistentOwnerActionCards = false;
    this.ownerReplyApprovalPhrases = ['发', '同意'];
    const htmlCardMessage = 'Interactive release scorecard and rich file previews (`metrics.csv`, `benchmarks.tsv`, `release-analysis.ipynb`, `release-report.html`, `release-chime.wav`, `preview-card.png`) are ready in `/demo/ReleaseDesk`.\n\n```persona-view\n' +
      JSON.stringify(DEMO_HTML_VIEW_BLOCK) + '\n```';
    const htmlCardItem = this.item('assistant', htmlCardMessage);
    this.demoMainHtmlItemId = Wire.text(htmlCardItem, 'id');
    this.demoMainHtmlBlockKey = this.demoMainHtmlItemId + '/0';
    const v17ChartMessage = 'Weekly HarmonyOS Health summary with UI v16 thumbnail and UI v17 dual-axis chart.\n\n```persona-view\n' +
      JSON.stringify(DEMO_V17_HEALTH_CHART_BLOCK) + '\n```';
    const v17ChartItem = this.item('assistant', v17ChartMessage);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, this.mainId), [
      this.item('assistant', 'Ready to explore the local Persona demo. Messages stay on this device and do not reach an agent or service.'),
      this.item('assistant', '### What you can preview offline\n- **Agents & Live Workbench** — inspect rich Markdown reports, code blocks, diffs, files, and terminal output\n- **Needs You Queue** — approve or decline the open release plan in *Review release checks*\n- **Machines & Quota** — browse live-shaped CPU, memory, per-core load, and subscription windows\n- **Inbox & To-Dos** — reply to sample threads, hand off items, or complete tasks'),
      htmlCardItem,
      v17ChartItem
    ]);
    const mainItems = this.transcripts.get(this.transcriptKey(DEMO_MACHINE, this.mainId)) || [];
    if (mainItems.length >= 2) {
      mainItems[0]['text_lang'] = 'en';
      mainItems[1]['text_lang'] = 'en';
      mainItems[1]['usage'] = [demoRecord(['in', 'out', 'cache_read', 'cache_write'], [820, 460, 14800, 1200])];
    }
    const mainSourceId = mainItems.length > 0 ? Wire.text(mainItems[0], 'id') : '';
    this.conversationTopicsData.set(this.mainId, demoRecord(
      ['logical_conversation_id', 'goal', 'version', 'covered_through_item_id', 'freshness', 'persistent', 'updated_at', 'counts', 'topics'],
      [
        this.mainId,
        'Coordinate v2.4 release sign-off and parity checks',
        1,
        mainSourceId,
        'fresh',
        true,
        '2026-11-27T09:05:00Z',
        demoRecord(['needs_action', 'handed_off', 'resolved', 'total'], [1, 1, 1, 3]),
        [
          demoRecord(
            ['id', 'title', 'status', 'resolution', 'todo_id', 'source_item_id', 'source_state', 'updated_at'],
            ['demo-topic-1', 'Confirm final release checklist sign-off', 'needs_action', '', 'demo-todo-release', mainSourceId, mainSourceId ? 'available' : 'missing', '2026-11-27T09:00:00Z']
          ),
          demoRecord(
            ['id', 'title', 'status', 'resolution', 'todo_id', 'source_item_id', 'source_state', 'todo', 'updated_at'],
            [
              'demo-topic-2',
              'Prepare v2.4 HarmonyOS release notes',
              'handed_off',
              'Handed off to Prepare release notes to-do',
              'demo-todo-docs',
              '',
              'unknown',
              demoRecord(['state', 'summary'], ['available', demoRecord(['phase', 'reason'], ['working', ''])]),
              '2026-11-27T08:55:00Z'
            ]
          ),
          demoRecord(
            ['id', 'title', 'status', 'resolution', 'todo_id', 'source_item_id', 'source_state', 'updated_at'],
            ['demo-topic-3', 'Verify host replay and privacy checks', 'resolved', 'All 42 host suites passed cleanly', '', mainSourceId, mainSourceId ? 'available' : 'missing', '2026-11-27T08:40:00Z']
          )
        ]
      ]
    ));
    const recentReviewItems = [
      this.item('user', 'What should I review before the release?'),
      this.item('assistant', 'Start with the release checks, then confirm the changelog and open issues.\n\n| Area | Status | Notes |\n| --- | --- | --- |\n| Host tests | Pass | 42/42 suites green |\n| Diff review | Needs You | Awaiting plan sign-off |\n| Docs | Working | Changelog draft in progress |')
    ];
    recentReviewItems[1]['text_lang'] = 'en';
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-recent-review'), recentReviewItems);
    const tailAnchorId = Wire.text(recentReviewItems[1], 'id');
    const tailItems = [
      this.item('user', 'Check mobile keyboard avoidance before tagging'),
      this.item('assistant', 'Verified compact keyboard avoidance and SafeArea bottom lift across slab and foldable.')
    ];
    this.demoBranches.set('demo-tail-recent-1', demoRecord(
      ['branch_id', 'group_id', 'anchor_item_id', 'replaced_item_id', 'version_index', 'kind', 'read_only', 'partial', 'item_count', 'created_at', 'items', 'feed'],
      ['demo-tail-recent-1', 'demo-bg-recent-tail', tailAnchorId, Wire.text(tailItems[0], 'id'), 1, 'rewind', true, false, tailItems.length, '2026-11-27T08:41:00Z', tailItems, []]
    ));
    this.demoTailBranches.set(this.transcriptKey(DEMO_MACHINE, 'demo-recent-review'), [
      demoRecord(
        ['branch_id', 'group_id', 'anchor_item_id', 'kind', 'preview', 'item_count', 'created_at'],
        ['demo-tail-recent-1', 'demo-bg-recent-tail', tailAnchorId, 'rewind', 'Check mobile keyboard avoidance before tagging', 2, '2026-11-27T08:41:00Z']
      )
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-auto-summary'), [
      this.item('assistant', 'Three sample tasks are ready to inspect in this local demo:\n1. **Review release checks** (`needs_you`) — pre-release verification & open plan\n2. **Prepare the changelog** (`working`) — drafting highlights & bug fixes\n3. **Organize project notes** (`unread`) — finished architecture summary')
    ]);
    const reviewAgentItems = [
      this.item('user', 'Run the pre-release audit across ReleaseDesk and summarize what changed.'),
      this.item('assistant', 'The release checklist is ready for review.'),
      this.item('user', 'Show the detailed audit report and verification gate.'),
      this.item('assistant', '### Release Audit Summary\n\nAll host test suites passed and two files in `ReleaseDesk` are ready for sign-off.\n\n| Check | Result | Duration |\n| --- | --- | --- |\n| Unit & Domain Suite | Passed (42/42) | 1.8s |\n| Schema & Privacy Guard | Clean | 0.4s |\n| Bundle Packaging | Verified | 0.9s |\n\n```ts\nexport function verifyReleaseGate(checks: CheckResult[]): boolean {\n  return checks.every((item) => item.passed && !item.skipped);\n}\n```\n\n> A sample plan is waiting for your decision below.')
    ];
    const reviewAnchorId = Wire.text(reviewAgentItems[1], 'id');
    const reviewV2Id = Wire.text(reviewAgentItems[2], 'id');
    const reviewPrevItems = [
      this.item('user', 'Show the quick pre-release status.'),
      this.item('assistant', 'Quick status: 42/42 host suites green; awaiting final sign-off.')
    ];
    this.demoBranches.set('demo-br-review-1', demoRecord(
      ['branch_id', 'group_id', 'anchor_item_id', 'replaced_item_id', 'superseded_by_item_id', 'version_index', 'kind', 'read_only', 'partial', 'item_count', 'created_at', 'items', 'feed'],
      ['demo-br-review-1', 'demo-bg-review', reviewAnchorId, Wire.text(reviewPrevItems[0], 'id'), reviewV2Id, 1, 'edit', true, false, reviewPrevItems.length, '2026-11-27T08:42:00Z', reviewPrevItems, []]
    ));
    const reviewVersions: DemoRecord[] = [
      demoRecord(['branch_id', 'version_index', 'kind', 'preview', 'item_count', 'created_at'], ['demo-br-review-1', 1, 'edit', 'Show the quick pre-release status.', 2, '2026-11-27T08:42:00Z']),
      demoRecord(['version_index', 'current', 'item_id', 'preview'], [2, true, reviewV2Id, 'Show the detailed audit report and verification gate.'])
    ];
    this.demoGroupVersions.set('demo-bg-review', cloneRecords(reviewVersions));
    reviewAgentItems[2]['branch_group'] = demoRecord(
      ['group_id', 'anchor_item_id', 'current_index', 'total', 'versions'],
      ['demo-bg-review', reviewAnchorId, 2, 2, reviewVersions]
    );
    reviewAgentItems[3]['usage'] = [demoRecord(['in', 'out', 'cache_read', 'cache_write'], [1400, 920, 48600, 2400])];
    reviewAgentItems[3]['unread'] = true;
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-review'), reviewAgentItems);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-changelog'), [
      this.item('user', 'Prepare a concise changelog draft.'),
      this.thinkingItem('Reviewing recent HarmonyOS UI commits and ReleaseDesk diff summary before drafting the v2.4 changelog.'),
      this.toolUseItem('Read', 'demo-changelog-read', demoRecord(['file_path'], ['/demo/ReleaseDesk/CHANGELOG.md'])),
      this.toolResultItem('demo-changelog-read', '# v2.4.0\n- Foldable 3-column Live Workbench\n- Liquid Glass card hierarchy'),
      this.toolUseItem('Edit', 'demo-changelog-edit', demoRecord(['file_path', 'old_string', 'new_string'], [
        '/demo/ReleaseDesk/src/release.ts',
        'export function verifyReleaseGate(checks: CheckResult[]): boolean {\n  return checks.every((item) => item.passed);\n}',
        'export function verifyReleaseGate(checks: CheckResult[]): boolean {\n  return checks.every((item) => item.passed && !item.skipped);\n}'
      ])),
      this.toolResultItem('demo-changelog-edit', 'Updated /demo/ReleaseDesk/src/release.ts (+1/-1)'),
      this.toolUseItem('Edit', 'demo-changelog-edit-md', demoRecord(['file_path', 'old_string', 'new_string'], [
        '/demo/ReleaseDesk/CHANGELOG.md',
        '# Changelog\n',
        '# Changelog\n\n## v2.4.0\n- Foldable 3-column Live Workbench & Next Unread relay\n'
      ])),
      this.toolResultItem('demo-changelog-edit-md', 'Updated /demo/ReleaseDesk/CHANGELOG.md (+3/-0)'),
      this.toolUseItem('Write', 'demo-changelog-write-notes', demoRecord(['file_path', 'content'], [
        '/demo/ReleaseDesk/src/review-notes.ts',
        'export const releaseReviewChecklist: string[] = [\n  \'Verify ReleaseGate\',\n  \'Inspect multi-file diffs\'\n];\n'
      ])),
      this.toolResultItem('demo-changelog-write-notes', 'Created /demo/ReleaseDesk/src/review-notes.ts (+4/-0)'),
      this.toolUseItem('Workflow', 'demo-changelog-wf', demoRecord(['name', 'phases'], ['Release verification', ['Audit', 'Build', 'Review']])),
      this.toolResultItem('demo-changelog-wf', 'Workflow Release verification running in Build phase'),
      this.toolUseItem('Agent', 'demo-changelog-coverage', demoRecord(['description', 'subagent_type'], ['Check release-note coverage', 'audit'])),
      this.toolResultItem('demo-changelog-coverage', 'Each change has a release note.'),
      this.toolUseItem('Bash', 'demo-changelog-test', demoRecord(['command', 'description'], ['npm test -- release-gate', 'Run release-gate checks'])),
      this.toolResultItem('demo-changelog-test', '42 passed, 0 failed (1.4s)'),
      this.item('assistant', 'The local draft groups the sample changes by feature and fix.\n\n### Highlights\n- **Foldable Workbench**: side-by-side Pulse, Code, and Machines panes\n- **Liquid Glass**: borderless inset-grouped cards across light & dark schemes\n\n### Fixes\n- Normalized per-core load labels (`Load 2.4 · 0.2/core`)\n- Prevented duplicate row subtitles on narrow screens\n\n```typescript\nexport interface ReleaseGateCheck {\n  readonly suite: string;\n  readonly passed: number;\n  readonly skipped: number;\n}\n\nexport function verifyReleaseGate(checks: readonly ReleaseGateCheck[]): boolean {\n  return checks.length > 0 && checks.every((item) => item.passed > 0 && item.skipped === 0);\n}\n```')
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, coverageId), [
      this.item('user', 'Compare /demo/ReleaseDesk/CHANGELOG.md with the release checklist and list any missing entries.'),
      this.item('assistant', 'Checked the changelog against the release checklist. Each change has a release note.')
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-notes-prior'), [
      demoRecord(['id', 'seq', 'role', 'kind', 'text', 'ts'], [
        'demo-notes-prior-1', 1, 'user', 'text', 'Scan /demo/Notes and list key architecture themes.', '2026-11-27T08:30:00Z'
      ]),
      demoRecord(['id', 'seq', 'role', 'kind', 'text', 'model', 'ts'], [
        'demo-notes-prior-2', 2, 'assistant', 'text', 'Found 14 note files covering foldables, Workspaces, and host replay.', 'gpt-5.3-codex', '2026-11-27T08:35:00Z'
      ])
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, wfAgentOneId), [
      this.item('user', 'Audit the ReleaseDesk diff hunks in phase 1.'),
      this.item('assistant', 'Diff Auditor inspected `src/release.ts`, `CHANGELOG.md`, and `src/review-notes.ts`. No regressions found.')
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, wfAgentTwoId), [
      this.item('user', 'Run the host verification suite in phase 2.'),
      this.item('assistant', 'Running `npm test -- release-gate` across all modules...')
    ]);
    const notesSwitchUser = this.item('user', '<persona-context kind="engine-switch" from="codex" to="claude" model="claude-opus-4-6" resumed="0">\nHandoff summary: Scanned 14 Markdown notes across ReleaseDesk and Notes.\n</persona-context>\n\nSummarize the architectural notes in `/demo/Notes` with math and architecture diagrams.');
    const notesFirstReply = this.item('assistant', 'The sample notes are organized. Energy invariant $E = mc^2$ and normalized weights:\n\n$$\n\\sum_{i=1}^{n} w_i = 1, \\quad \\Delta_{\\text{latency}} \\le 16\\text{ms}\n$$\n\n```mermaid\nflowchart TD\n  Notes["Architecture Notes"] --> Closeout["Closeout Card"]\n  Closeout --> Verify["42/42 Suites Green"]\n```\n\n```python\ndef weighted_score(weights: list[float], scores: list[float]) -> float:\n    return sum(w * s for w, s in zip(weights, scores))\n```\n\n### Persona work report\n- Status: done\n- Merged: yes\n- Deployed: no\n- Delivery: notes-v2.4-summary\n- Did: Grouped 14 architecture notes by milestone.\n- Verified: 42/42 host suites green\n---');
    notesFirstReply['model'] = 'claude-opus-4-6';
    const notesSecondUser = this.item('user', 'Summarize the release-gate milestones concisely.');
    const notesSecondReply = this.item('assistant', 'Milestone checklist verified cleanly across host suites and foldable breakpoints.');
    notesSecondReply['model'] = 'claude-sonnet-4-6';
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-notes'), [
      notesSwitchUser,
      this.toolUseItem('secret_run', 'demo-secret-run-step', demoRecord(
        ['machine_name', 'purpose', 'delivery', 'commands'],
        ['My Mac', 'Sign local release tag', 'stdin', ['git tag -s v2.4.0 -m "v2.4.0"']]
      )),
      this.toolResultItem('demo-secret-run-step', JSON.stringify(demoRecord(
        ['status', 'machine', 'message', 'results'],
        [
          'ran',
          'My Mac',
          '',
          [
            demoRecord(
              ['command', 'exit_code', 'timed_out', 'output', 'truncated', 'output_withheld'],
              ['git tag -s v2.4.0 -m "v2.4.0"', 0, false, 'Created signed tag v2.4.0', false, false]
            )
          ]
        ]
      ))),
      notesFirstReply,
      notesSecondUser,
      notesSecondReply
    ]);
    const botmuxInbound = this.item('user', '[Lark] Mina Example in Release room: Please verify the wave 27 closeout card.');
    botmuxInbound['botmux'] = demoRecord(
      ['kind', 'text', 'sender', 'sender_type', 'quoted', 'topic_context', 'thread', 'attachments', 'mentions', 'source'],
      ['message', 'Please verify the wave 27 **closeout card** before tagging.', 'Mina Example', 'user', true, false, true, 1, ['ReleaseBot'], 'Lark']
    );
    const botmuxSentinel = this.item('assistant', 'BOTMUX_NOTHING_TO_SEND');
    const botmuxTrigger = this.item('user', '[Trigger] Webhook follow-up on release card.');
    botmuxTrigger['botmux'] = demoRecord(
      ['kind', 'text', 'sender', 'sender_type', 'thread', 'source', 'voice'],
      ['trigger', 'Can we deploy after staging checks finish?', 'Alex Example', 'user', true, 'Lark', true]
    );
    const botmuxReply = this.item('assistant', 'Closeout card verified: all 42 host suites pass; staging deployment awaits owner confirmation.');
    botmuxReply['botmux'] = demoRecord(
      ['kind', 'text', 'sender', 'sender_type', 'final', 'thread', 'source'],
      ['reply', 'Closeout card verified: all **42** host suites pass; staging deployment awaits owner confirmation.', 'ReleaseBot', 'bot', true, true, 'Lark']
    );
    const botmuxCardOnly = this.item('assistant', '');
    botmuxCardOnly['botmux'] = demoRecord(
      ['kind', 'text', 'sender', 'sender_type', 'final', 'attachments', 'source'],
      ['reply', '', 'ReleaseBot', 'bot', true, 0, 'Lark']
    );
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-botmux'), [
      botmuxInbound,
      botmuxSentinel,
      botmuxTrigger,
      botmuxReply,
      botmuxCardOnly
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-archived-notes'), [
      this.item('user', 'Capture the Q4 design system alignment decisions.'),
      this.item('assistant', 'Summarized the Q4 Liquid Glass token alignment across iOS and HarmonyOS, including 44vp touch targets and semantic status washes.')
    ]);
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, 'demo-agent-archived'), [
      this.item('user', 'Audit the Q4 release tags and archive when done.'),
      this.item('assistant', 'Tagged and verified Q4 release artifacts. Ready for archive.')
    ]);
    const recentItems = this.transcripts.get(this.transcriptKey(DEMO_MACHINE, 'demo-recent-review')) || [];
    const reviewItems = this.transcripts.get(this.transcriptKey(DEMO_MACHINE, 'demo-agent-review')) || [];
    if (recentItems.length >= 2) {
      this.starredData.push(demoRecord(
        ['id', 'machine_id', 'session_id', 'item_id', 'conversation', 'role', 'title', 'speaker', 'written_at', 'starred_at', 'text'],
        ['demo-star-1', DEMO_MACHINE, 'demo-recent-review', Wire.text(recentItems[1], 'id'), 'assistant', 'assistant',
          'Release checklist', 'Persona', '2026-11-27T08:40:00Z', '2026-11-27T08:45:00Z', Wire.text(recentItems[1], 'text')]
      ));
    }
    if (reviewItems.length >= 4) {
      this.starredData.push(demoRecord(
        ['id', 'machine_id', 'session_id', 'item_id', 'conversation', 'role', 'title', 'speaker', 'written_at', 'starred_at', 'text'],
        ['demo-star-2', DEMO_MACHINE, 'demo-agent-review', Wire.text(reviewItems[3], 'id'), 'agent', 'assistant',
          'Review release checks', 'Claude', '2026-11-27T08:50:00Z', '2026-11-27T08:52:00Z', Wire.text(reviewItems[3], 'text')]
      ));
    }
    const demoRuleSuggestion = demoRecord(
      ['id', 'kind', 'text', 'creates', 'count', 'scope'],
      [
        'demo-rule-suggest-1',
        'task_trust',
        'Always start ReleaseDesk review tasks directly?',
        'tasks.trust',
        3,
        demoRecord(['machine_id', 'machine', 'directory'], [DEMO_MACHINE, 'My Mac', '/demo/ReleaseDesk'])
      ]
    );
    const askedAtDemo = new Date(Date.now() - 12 * 60000).toISOString();
    const deadlineDemo = new Date(Date.now() + 42 * 60000).toISOString();
    this.interactionsData = [
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'deadline', 'suggestion', 'interaction'], [
        'demo-plan-review', DEMO_MACHINE, 'demo-agent-review', DEMO_MANAGER, 'open', 'demo-rev-1', askedAtDemo, deadlineDemo, cloneRecord(demoRuleSuggestion),
        demoRecord(['id', 'kind', 'plan', 'status', 'created_at', 'deadline', 'suggestion'], ['demo-plan-review', 'plan', 'Run the sample release checklist in this local demo?', 'open', askedAtDemo, deadlineDemo, cloneRecord(demoRuleSuggestion)])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-secret-handoff-1', DEMO_MACHINE, 'demo-agent-secrets', DEMO_MANAGER, 'open', 'demo-rev-sh-1', askedAtDemo,
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'tool_input', 'always_label'], [
          'demo-secret-handoff-1', 'permission', 'secret_handoff', 'open', askedAtDemo,
          demoRecord(['variables', 'launcher', 'launcher_kind', 'machine_name', 'cwd'], [
            [demoRecord(['name', 'provider', 'provider_name', 'title'], ['GITHUB_TOKEN', 'onepassword', '1Password', 'GitHub Token'])],
            'claude', 'claude', 'My Mac', '/demo/ReleaseDesk'
          ]),
          'claude in My Mac'
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-secret-run-env-1', DEMO_MACHINE, 'demo-agent-secrets', DEMO_MANAGER, 'open', 'demo-rev-sr-1', askedAtDemo,
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'tool_input', 'fields'], [
          'demo-secret-run-env-1', 'permission', 'secret_run', 'open', askedAtDemo,
          demoRecord(['machine_name', 'purpose', 'commands', 'delivery'], ['My Mac', 'Unlock signing keychain', ['security unlock-keychain'], 'env']),
          [demoRecord(['key', 'label', 'placeholder', 'secret'], ['password', 'Keychain Password', 'Enter password', true])]
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-perm-diff-edit-1', DEMO_MACHINE, 'demo-agent-diff', DEMO_MANAGER, 'open', 'demo-rev-diff-1', askedAtDemo,
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'owner_proposal', 'owner_approval_phrases', 'tool_input'], [
          'demo-perm-diff-edit-1', 'permission', 'Edit', 'open', askedAtDemo, true, ['go ahead'],
          demoRecord(['file_path', 'old_string', 'new_string'], ['src/config.ts', 'const timeout = 1000;\nconst retries = 1;', 'const timeout = 3000;\nconst retries = 3;'])
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-perm-diff-multiedit-1', DEMO_MACHINE, 'demo-agent-diff', DEMO_MANAGER, 'open', 'demo-rev-diff-2', askedAtDemo,
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'tool_input'], [
          'demo-perm-diff-multiedit-1', 'permission', 'MultiEdit', 'open', askedAtDemo,
          demoRecord(['file_path', 'edits'], ['src/routes.ts', [
            demoRecord(['old_string', 'new_string'], ['v1', 'v2']),
            demoRecord(['old_string', 'new_string'], ['http://', 'https://'])
          ]])
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-perm-diff-write-1', DEMO_MACHINE, 'demo-agent-diff', DEMO_MANAGER, 'open', 'demo-rev-diff-3', askedAtDemo,
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'tool_input'], [
          'demo-perm-diff-write-1', 'permission', 'Write', 'open', askedAtDemo,
          demoRecord(['file_path', 'content'], ['src/new.ts', 'export const ok = true;\n'])
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'interaction'], [
        'demo-screen-raw-1', DEMO_MACHINE, 'demo-agent-screen', DEMO_MANAGER, 'open', 'demo-rev-scr-1', askedAtDemo,
        demoRecord(['id', 'kind', 'status', 'created_at', 'prompt', 'screen', 'secret'], [
          'demo-screen-raw-1', 'screen', 'open', askedAtDemo, 'Terminal awaits passphrase',
          'Enter GPG passphrase for v2.4.0 tag:\n[Enter] Submit   [Ctrl-C] Abort', true
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'answered_by', 'reason', 'reanswerable', 'resolution', 'interaction'], [
        'demo-delegated-q-1', DEMO_MACHINE, 'demo-agent-delegated', DEMO_MANAGER, 'resolved', 'demo-rev-del-1', askedAtDemo, 'assistant',
        'Picked PostgreSQL because existing cluster config uses pgx.', true,
        demoRecord(['answers', 'answered_by', 'reason'], [
          demoRecord(['Which database driver should we keep?'], ['PostgreSQL']),
          'assistant',
          'Picked PostgreSQL because existing cluster config uses pgx.'
        ]),
        demoRecord(['id', 'kind', 'status', 'created_at', 'answered_by', 'reason', 'reanswerable', 'delegate', 'questions', 'resolution'], [
          'demo-delegated-q-1', 'question', 'resolved', askedAtDemo, 'assistant',
          'Picked PostgreSQL because existing cluster config uses pgx.', true,
          demoRecord(['what', 'why_now', 'recommend', 'cost', 'reason', 'deadline'], [
            'Select database driver', 'Blocking migration script', 'PostgreSQL', 'Rewriting 4 queries', 'Cluster uses PostgreSQL 16', 'Today'
          ]),
          [demoRecord(['header', 'question', 'options'], [
            'Database', 'Which database driver should we keep?', [
              demoRecord(['label', 'description'], ['PostgreSQL', 'Matches existing staging cluster']),
              demoRecord(['label', 'description'], ['SQLite', 'Local embedded file'])
            ]
          ])],
          demoRecord(['answers', 'answered_by', 'reason'], [
            demoRecord(['Which database driver should we keep?'], ['PostgreSQL']),
            'assistant',
            'Picked PostgreSQL because existing cluster config uses pgx.'
          ])
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'resolved_at', 'answered_via', 'resolution', 'interaction'], [
        'demo-perm-answered-via-1', DEMO_MACHINE, 'demo-agent-changelog', DEMO_MANAGER, 'resolved', 'demo-rev-via-1', askedAtDemo, '2026-11-27T09:02:00Z',
        demoRecord(['kind', 'device_id', 'device', 'platform', 'role', 'owner'], ['device', 'dev_demo_web', 'Work browser', 'web', 'full', true]),
        demoRecord(['allow'], [true]),
        demoRecord(['id', 'kind', 'tool_name', 'status', 'created_at', 'summary'], [
          'demo-perm-answered-via-1', 'permission', 'Bash', 'resolved', askedAtDemo, 'Run release verification script'
        ])
      ]),
      demoRecord(['id', 'machine_id', 'session_id', 'manager', 'status', 'revision', 'created_at', 'expires_at', 'interaction'], [
        'demo-action-batch-lark-1', DEMO_MACHINE, 'demo-agent-changelog', DEMO_MANAGER, 'open', 'demo-rev-batch-1', askedAtDemo,
        new Date(Date.now() + 10 * 60000).toISOString(),
        demoRecord(
          ['id', 'kind', 'tool_name', 'status', 'created_at', 'expires_at', 'owner_proposal', 'private', 'write_operation', 'outward_write', 'decision_class', 'always_honored', 'no_hand_back', 'summary'],
          [
            'demo-action-batch-lark-1', 'permission', 'propose_external_actions', 'open', askedAtDemo,
            new Date(Date.now() + 10 * 60000).toISOString(), true, true, true, true, 'outward', false, true, DEMO_ACTION_BATCH_SUMMARY
          ]
        )
      ])
    ];
    this.demoExtensionDetails = new Map();
    this.demoExtensionDetails.set('github', demoRecord(
      ['id', 'name', 'enabled', 'status', 'read_only', 'revision', 'features', 'form', 'config', 'secrets'],
      [
        'github', 'GitHub', true, 'running', false, 'ext-rev-github-0', ['secret_references'],
        demoRecord(['fields'], [[
          demoRecord(['name', 'title', 'type'], ['org', 'Organization', 'string']),
          demoRecord(['name', 'title', 'type'], ['poll_minutes', 'Poll interval (minutes)', 'integer'])
        ]]),
        demoRecord(['org', 'poll_minutes'], ['example-org', 5]),
        [
          demoRecord(['name', 'title', 'description', 'set', 'required', 'reference'], [
            'token', 'Personal Access Token', 'Used for PR checks and release status.', true, true,
            demoRecord(['provider', 'provider_name', 'reference', 'title'], ['onepassword', '1Password', 'op://Engineering/GitHub/token', 'GitHub PAT'])
          ]),
          demoRecord(['name', 'title', 'description', 'set', 'required'], [
            'webhook_secret', 'Webhook Secret', 'Optional HMAC secret.', false, false
          ])
        ]
      ]
    ));
    this.demoExtensionDetails.set('onepassword', demoRecord(
      ['id', 'name', 'enabled', 'status', 'read_only', 'revision', 'features', 'secrets', 'secret_users', 'handoff_rules'],
      [
        'onepassword', '1Password', true, 'running', false, 'ext-rev-1p-0', ['secret_references'],
        [],
        [
          demoRecord(['kind', 'extension', 'extension_name', 'secret', 'secret_title', 'reference'], [
            'extension', 'github', 'GitHub', 'token', 'Personal Access Token', 'op://Engineering/GitHub/token'
          ]),
          demoRecord(['kind', 'launcher', 'launcher_name', 'machine', 'reference'], [
            'launcher', 'claude', 'Claude Code', 'My Mac', 'op://Engineering/Anthropic/api_key'
          ])
        ],
        [
          demoRecord(['id', 'reference', 'launcher', 'machine', 'by', 'at', 'kind'], [
            'rule-demo-1', 'op://Engineering/GitHub/token', 'claude', 'My Mac', 'owner', askedAtDemo, 'session'
          ])
        ]
      ]
    ));
    this.demoExtensionDetails.set('lsp-kit', demoRecord(
      ['id', 'name', 'enabled', 'status', 'read_only', 'revision', 'features', 'contributes', 'contributions', 'secrets'],
      [
        'lsp-kit', 'Language Server Kit', true, 'running', false, 'ext-rev-lsp-0', [],
        demoRecord(['code_intelligence'], [['lsp']]),
        [demoRecord(['point', 'id', 'name', 'enabled'], ['code_intelligence', 'lsp', 'LSP Provider', true])],
        []
      ]
    ));
    this.todosData = [
      demoRecord(['id', 'manager', 'title', 'notes', 'state', 'status', 'stage', 'origin', 'created_at', 'updated_at', 'supervision', 'agents', 'spaces'], [
        'demo-todo-release', DEMO_MANAGER, 'Review the release checklist', 'Check the sample release notes and confirm the open plan.',
        'needs_you', 'needs_you', 'review', this.mainId, '2026-11-10T08:00:00Z', '2026-11-27T08:50:00Z',
        demoRecord(['state', 'pending_since'], ['user_check', '2026-11-27T08:50:00Z']),
        [demoRecord(
          ['machine_id', 'session_id', 'title', 'cwd', 'agent', 'source', 'linked_at'],
          [DEMO_MACHINE, 'demo-agent-review', 'Review release checks', '/demo/ReleaseDesk', '', 'manual', '2026-11-11T09:00:00Z'])], []]),
      demoRecord(['id', 'manager', 'title', 'notes', 'state', 'status', 'stage', 'origin', 'created_at', 'updated_at', 'supervision', 'agents', 'spaces', 'pr_url', 'wait', 'delivery_gate'], [
        'demo-todo-docs', DEMO_MANAGER, 'Prepare release notes', 'Collect the sample changes in one concise note.',
        'working', 'working', 'develop', this.mainId, '2026-11-10T09:00:00Z', '2026-11-27T08:55:00Z',
        demoRecord(['check'], [
          demoRecord(['verdict', 'at', 'delivery_verification'], [
            'unverified',
            '2026-11-27T08:56:00Z',
            demoRecord(['schema_version', 'checked_at', 'checks'], [
              1,
              '2026-11-27T08:56:00Z',
              [demoRecord(
                ['kind', 'status', 'source', 'reason', 'url', 'summary'],
                ['pr', 'unverified', 'github', 'github_auth_missing', 'https://github.com/example/releasedesk/pull/142', 'GitHub authentication is not configured on this Hub']
              )]
            ])
          ])
        ]),
        [demoRecord(
          ['machine_id', 'session_id', 'title', 'cwd', 'agent', 'source', 'linked_at'],
          [DEMO_MACHINE, 'demo-agent-changelog', 'Prepare the changelog', '/demo/ReleaseDesk', 'codex', 'manual', '2026-11-27T08:55:00Z'])], [],
        'https://github.com/example/releasedesk/pull/142',
        demoRecord(['kind', 'waiting_on', 'reason', 'url', 'pr_blockers', 'since'], [
          'pr_merge', 'PR #142', 'Update HarmonyOS release notes', 'https://github.com/example/releasedesk/pull/142',
          ['review_required', 'checks_pending'], '2026-11-27T08:00:00Z'
        ]),
        'merged']),
      demoRecord(['id', 'manager', 'title', 'notes', 'state', 'status', 'origin', 'done_at', 'created_at', 'updated_at', 'agents', 'spaces'], [
        'demo-todo-done', DEMO_MANAGER, 'Check the example project', 'This sample task is complete.', 'done', 'done',
        this.mainId, '2026-11-10T10:00:00Z', '2026-11-09T10:00:00Z', '2026-11-10T10:00:00Z', [], []])
    ];
    this.todoDecisionsData.set('demo-todo-release', [
      demoRecord(
        ['id', 'todo_id', 'question', 'choice', 'reason', 'source', 'source_machine', 'source_session', 'source_message', 'supersedes_id', 'superseded_by', 'created_at'],
        ['demo-dec-release-1', 'demo-todo-release', 'Rollout cadence for Wave 7?', 'Split across two builds', 'Keep initial diff smaller', 'manual', '', '', '', '', 'demo-dec-release-2', '2026-11-26T10:00:00Z']
      ),
      demoRecord(
        ['id', 'todo_id', 'question', 'choice', 'reason', 'source', 'source_machine', 'source_session', 'source_message', 'supersedes_id', 'superseded_by', 'created_at'],
        ['demo-dec-release-2', 'demo-todo-release', 'Rollout cadence for Wave 7?', 'Ship full parity pack together', 'All 5 features verified end-to-end', 'manual', '', '', '', 'demo-dec-release-1', '', '2026-11-27T08:20:00Z']
      ),
      demoRecord(
        ['id', 'todo_id', 'question', 'choice', 'reason', 'source', 'source_machine', 'source_session', 'source_message', 'supersedes_id', 'superseded_by', 'created_at'],
        ['demo-dec-release-3', 'demo-todo-release', 'Require zero hardcoded hex literals?', 'Enforce Colors.* and Tokens.*', 'Match Design System Wave 5 rules', 'card', DEMO_MACHINE, 'demo-agent-review', 'demo-item-card', '', '', '2026-11-27T08:45:00Z']
      )
    ]);
    this.todoDecisionsData.set('demo-todo-docs', [
      demoRecord(
        ['id', 'todo_id', 'question', 'choice', 'reason', 'source', 'source_machine', 'source_session', 'source_message', 'supersedes_id', 'superseded_by', 'created_at'],
        ['demo-dec-docs-1', 'demo-todo-docs', 'Target devices for changelog notes?', 'Phone, Foldable, and Mate XT 2', 'Cover all adaptive breakpoints', 'outcome', '', '', '', '', '', '2026-11-27T08:50:00Z']
      )
    ]);
    this.todoLinksData = new Map();
    this.todoLinksData.set('demo-todo-release', [
      demoRecord(['id', 'kind', 'role', 'label', 'url', 'delivery_state'], [
        'demo-link-rel-1', 'preview', 'deliverable', 'Release Desk Preview', 'https://preview.example.com/releasedesk/v2-4', 'ready'
      ]),
      demoRecord(['id', 'kind', 'role', 'label', 'url', 'delivery_state'], [
        'demo-link-rel-2', 'report', 'deliverable', 'Wave 54 Verification Report', 'https://reports.example.com/harmony/wave54', 'ready'
      ]),
      demoRecord(['id', 'kind', 'role', 'label', 'url', 'delivery_state'], [
        'demo-link-rel-3', 'diff', 'deliverable', 'HarmonyOS Parity Diff', 'https://github.com/example/releasedesk/pull/142/files', 'ready'
      ])
    ]);
    this.todoLinksData.set('demo-todo-docs', [
      demoRecord(['id', 'kind', 'role', 'label', 'url', 'delivery_state'], [
        'demo-link-doc-1', 'report', 'deliverable', 'Release Notes Draft', 'https://reports.example.com/harmony/release-notes', 'ready'
      ])
    ]);
    const dreamRun2 = demoRecord(
      ['id', 'kind', 'state', 'started_at', 'finished_at', 'change'],
      [
        'dream-run-2',
        'preferences',
        'changed',
        '2026-11-27T02:00:00Z',
        '2026-11-27T02:00:18Z',
        demoRecord(
          ['summary', 'before', 'after', 'sources', 'undo'],
          [
            'Consolidated release verification preferences from main conversation',
            '- Report build status.',
            '- Report build status.\n- Prefer direct diffs and exact test counts over high-level summaries.',
            [demoRecord(
              ['href', 'kind', 'label'],
              ['/persona/' + encodeURIComponent(this.mainId) + '?machine=' + encodeURIComponent(DEMO_MACHINE) + '&manager=' + encodeURIComponent(DEMO_MANAGER), 'conversation', 'Main conversation']
            )],
            'available'
          ]
        )
      ]
    );
    const dreamRun1 = demoRecord(
      ['id', 'kind', 'state', 'reason', 'started_at', 'finished_at'],
      ['dream-run-1', 'communication_style', 'no_change', 'no_input', '2026-11-26T02:00:00Z', '2026-11-26T02:00:04Z']
    );
    this.demoMemoryDreamsData = demoRecord(
      ['current', 'last', 'history'],
      [
        demoRecord(['state', 'next_at'], ['waiting', '2026-11-28T02:00:00Z']),
        cloneRecord(dreamRun2),
        [dreamRun2, dreamRun1]
      ]
    );
    this.demoRolePipelines.set('demo-todo-release', demoRecord(
      ['todo_id', 'title', 'max_rework_rounds', 'state', 'current', 'rework_rounds', 'stages', 'attempts', 'reworks', 'stage_heads', 'stage_sessions', 'created_at', 'updated_at', 'revision'],
      [
        'demo-todo-release',
        'Review the release checklist',
        2,
        'rework',
        2,
        1,
        [
          demoRecord(['id', 'kind', 'role', 'readonly', 'worktree'], ['st-1', 'investigate', '@architect', true, false]),
          demoRecord(['id', 'kind', 'role', 'readonly', 'worktree'], ['st-2', 'implement', '@developer', false, true]),
          demoRecord(['id', 'kind', 'role', 'readonly', 'worktree', 'parallel_roles', 'verify_seats'], [
            'st-3', 'review', '@security-reviewer', true, false,
            ['@security-reviewer', '@quality-reviewer'],
            [
              demoRecord(['role', 'state', 'head', 'summary', 'findings'], [
                '@security-reviewer', 'passed', 'abc123def456',
                'Verified auth guards and token redaction across all changed routes.', []
              ]),
              demoRecord(['role', 'state', 'head', 'summary', 'findings'], [
                '@quality-reviewer', 'changes', 'abc123def456',
                'Needs an explicit restore-choice guard when local hand-off memory is missing.',
                ['Missing test case for unreadable remembered conversation fallback']
              ])
            ]
          ])
        ],
        [
          demoRecord(['stage_index', 'role', 'kind', 'round', 'head', 'summary', 'accepted', 'at'], [
            0, '@architect', 'investigate', 1, 'abc123def456', 'Mapped release checklist invariants.', true, '2026-11-27T08:15:00Z'
          ]),
          demoRecord(['stage_index', 'role', 'kind', 'round', 'head', 'artifact_ref', 'verdict', 'summary', 'accepted', 'at'], [
            1, '@developer', 'implement', 1, 'abc123def456', 'docs/release/wave53-notes.md', 'pass', 'Implemented fix and added unit coverage.', true, '2026-11-27T08:35:00Z'
          ])
        ],
        [
          demoRecord(['from_stage', 'to_stage', 'round', 'head', 'summary', 'findings', 'at'], [
            2, 1, 1, 'abc123def456', 'Review requested additional test coverage.', ['Add explicit restore choice coverage'], '2026-11-27T08:48:00Z'
          ])
        ],
        ['abc123def456', 'abc123def456'],
        [demoRecord(['stage_index', 'machine_id', 'session_id'], [2, DEMO_MACHINE, 'demo-agent-review'])],
        '2026-11-27T08:00:00Z',
        '2026-11-27T08:50:00Z',
        3
      ]
    ));
    this.demoDeliveryGate = 'merged';
    this.demoCollabEnabled = true;
    this.demoCollabLarkEnabled = true;
    this.demoCollabTemplateId = 'demo-collab-release';
    this.demoCollabGroups = [
      demoRecord(
        ['id', 'name', 'topic', 'visibility', 'default_policy', 'active_run_id', 'epoch', 'created_at', 'updated_at'],
        [
          'demo-collab-release',
          'Release Desk Roundtable',
          'Sign off on Release Desk deliverables and security audit',
          'owner',
          demoRecord(['mode', 'chair_id'], ['roundtable', 'architect']),
          'demo-collab-run-1',
          1,
          '2026-11-27T08:00:00Z',
          '2026-11-27T08:55:00Z'
        ]
      ),
      demoRecord(
        ['id', 'name', 'topic', 'visibility', 'default_policy', 'epoch', 'created_at', 'updated_at'],
        [
          'demo-collab-qa',
          'QA Verification',
          'Multi-device smoke verification',
          'owner',
          demoRecord(['mode', 'chair_id'], ['review_panel', 'reviewer']),
          1,
          '2026-11-26T10:00:00Z',
          '2026-11-27T08:10:00Z'
        ]
      )
    ];
    this.demoCollabLarkRequests = [
      demoRecord(
        ['id', 'chat_id', 'chat_name', 'root_id', 'mode', 'topic', 'members'],
        ['req-demo-1', 'oc_demo_release', 'Release room', 'om_demo_1', 'topic', 'Confirm Wave 54 sign-off', ['architect', 'reviewer']]
      )
    ];
    this.demoCollabLarkBindings = [
      demoRecord(
        ['id', 'chat_id', 'chat_name', 'root_id', 'mode', 'group_id', 'summary'],
        [
          'bind-demo-1',
          'oc_demo_ops',
          'Release ops',
          'om_demo_2',
          'topic',
          'demo-collab-release',
          demoRecord(['id', 'text'], ['sum-demo-1', 'Release checklist passes build verification; waiting on GitHub auth check.'])
        ]
      )
    ];
    const demoChatNotes = this.knowledgeEntry('chats', 'demo-chat-notes', 'Planning discussion', 'A synthetic discussion about the sample release.', 'The team agreed to review the plan before preparing the release notes.', ['demo', 'planning']);
    demoChatNotes['recent'] = '## 2026-11-11\n- 08:15 Mina Example: Can someone review the sample release checklist?\n- 08:20 Demo user: Checking now.';
    const demoRecordingNotes = this.knowledgeEntry('recordings', 'demo-recording-notes', 'Planning notes', 'A synthetic recording entry.', 'No audio file or personal recording is stored in the local demo.', ['demo', 'planning']);
    const recMeta = Wire.object(demoRecordingNotes, 'meta');
    recMeta['started_at'] = '2026-11-27T08:00:00Z';
    recMeta['duration'] = 420;
    recMeta['complete'] = true;
    recMeta['bookmarks'] = [
      demoRecord(['at', 'label'], [140, 'Ship parity pack together']),
      demoRecord(['at', 'label'], [320, 'Heatmap window decision'])
    ];
    demoRecordingNotes['meta'] = recMeta;
    demoRecordingNotes['segments'] = [
      demoRecord(['start', 'speaker', 'text'], [18, 'Mina', 'Let us review the release checklist and confirm all verification gates before tagging.']),
      demoRecord(['start', 'speaker', 'text'], [140, 'Alex', 'Should we ship Token Usage and Workspace parity together in one parity pack?']),
      demoRecord(['start', 'speaker', 'text'], [235, 'Mina', 'Yes, ship together in one parity pack after full verification passes on HarmonyOS.']),
      demoRecord(['start', 'speaker', 'text'], [320, 'Alex', 'On compact phones, keep the 12-week heatmap compact so Usage by Project stays visible.']),
      demoRecord(['start', 'speaker', 'text'], [390, 'Mina', 'Agreed. Let us record the decision on the release checklist to-do.'])
    ];
    demoRecordingNotes['minutes'] = demoRecord(['version', 'markdown', 'actions', 'debates'], [
      1,
      '### Summary\nReviewed the release checklist and agreed on staged rollout timing.',
      [demoRecord(['id', 'what'], ['demo-action-1', 'Confirm release checklist sign-off'])],
      [
        demoRecord(['question', 'topic', 'status', 'at', 'positions', 'outcome'], [
          'Ship Token Usage and Workspace parity together?',
          'Release scope',
          'settled',
          140,
          [
            demoRecord(['stance', 'at', 'who'], ['Ship together in one parity pack', 142, 'Mina']),
            demoRecord(['stance', 'at', 'who'], ['Split across two minor builds', 188, 'Alex'])
          ],
          demoRecord(['text', 'at', 'decision'], ['Ship together in one parity pack after full verification', 240, 0])
        ]),
        demoRecord(['question', 'topic', 'status', 'at', 'positions'], [
          'Default heatmap window on compact phones',
          'Usage UI',
          'open',
          320,
          [
            demoRecord(['stance', 'at', 'who'], ['Show 12 weeks for full trend context', 325, 'Alex']),
            demoRecord(['stance', 'at', 'who'], ['Show 8 weeks on narrow screens', 360, 'Mina'])
          ]
        ])
      ]
    ]);
    this.knowledgeData = [
      this.knowledgeEntry('projects', 'demo-project-release', 'Release Desk', 'A sample project for trying the local workspace.', 'The Release Desk example keeps the checklist, release notes, and follow-up tasks together.', ['demo', 'release'], demoRecord(['kind', 'status', 'dirs'], ['short', 'active', [DEMO_MACHINE + ':/demo/ReleaseDesk']])),
      this.knowledgeEntry('docs', 'demo-doc-release', 'Release checklist', 'A short checklist for the example release.', '1. Review the plan.\n2. Check the changelog.\n3. Close or reopen the follow-up task.', ['demo', 'checklist']),
      demoChatNotes,
      this.knowledgeEntry('people', 'demo-person-reviewer', 'Alex Example', 'A sample reviewer in the demo workspace.', 'This contact is synthetic and is not connected to a real account.', ['demo', 'review']),
      this.knowledgeEntry('meetings', 'demo-meeting-kickoff', 'Release kickoff', 'A sample meeting record.', 'Review scope, identify risks, and agree on the next step.', ['demo', 'release']),
      this.knowledgeEntry('events', 'demo-event-check', 'Checklist review', 'A sample project event.', 'The example checklist was added to the Release Desk project.', ['demo', 'checklist']),
      demoRecordingNotes
    ];
    this.mailData = [demoRecord(['account_id', 'mailbox', 'uid', 'message_id', 'subject', 'from', 'to', 'date', 'text', 'seen', 'attachments'], [
      DEMO_MAIL_ACCOUNT, 'INBOX', 42, '<demo-mail-42@example.test>', 'Release notes review',
      demoRecord(['name', 'email'], ['Alex Example', 'alex@example.test']),
      [demoRecord(['name', 'email'], ['Demo Inbox', 'inbox@example.test'])], '2026-11-11T08:30:00Z',
      'Could you review the sample release notes and share any missing items?', false, []
    ])];
    this.inboxData = [
      demoRecord(['id', 'manager', 'kind', 'source', 'account', 'account_name', 'title', 'sender', 'summary', 'state', 'unread', 'version', 'received_at', 'folder', 'folder_by', 'conversation', 'handoffs'], [
        'demo-inbox-lark', DEMO_MANAGER, 'inbox', 'lark', DEMO_LARK_ACCOUNT, 'Demo Team', 'Release room', 'Mina Example',
        'Can someone review the sample release checklist?', 'unread', true, 'demo-lark-v1', '2026-11-11T08:15:00Z',
        'work/releases', 'model',
        demoRecord(['source', 'id', 'account', 'name', 'start_position', 'topic'],
          ['lark', DEMO_LARK_CONVERSATION, DEMO_LARK_ACCOUNT, 'Release room', '1001', false]), []]),
      demoRecord(['id', 'manager', 'kind', 'source', 'account', 'account_name', 'title', 'sender', 'summary', 'state', 'unread', 'version', 'received_at', 'folder', 'folder_by', 'mail', 'reply_target', 'handoffs'], [
        'demo-inbox-mail', DEMO_MANAGER, 'inbox', 'mail', DEMO_MAIL_ACCOUNT, 'Demo Mailbox', 'Release notes review', 'Alex Example',
        'Could you review the sample release notes?', 'unread', true, 'demo-mail-v1', '2026-11-11T08:30:00Z',
        '', '',
        demoRecord(['account_id', 'mailbox', 'uids', 'account_name', 'from'], [DEMO_MAIL_ACCOUNT, 'INBOX', [42], 'Demo Mailbox',
          demoRecord(['name', 'email'], ['Alex Example', 'alex@example.test'])]),
        demoRecord(['uid', 'version'], [42, 'demo-mail-target-v1']), []]),
      demoRecord(['id', 'manager', 'kind', 'source', 'account', 'account_name', 'title', 'sender', 'summary', 'state', 'tier', 'unread', 'version', 'received_at', 'folder', 'folder_by', 'connector', 'handoffs'], [
        'demo-inbox-github', DEMO_MANAGER, 'inbox', 'github', 'github', 'GitHub', 'ReleaseDesk #142: Developer parity pack', 'Alex Example',
        'Review requested on PR #142 (feat/harmony-dev-rich-parity -> main)', 'unread', 'action', true, 'demo-gh-v1', '2026-11-27T08:45:00Z',
        'work/alerts/pr', 'user',
        demoRecord(['thread', 'reference', 'label', 'url', 'reply_to', 'can_reply'], [
          'example-org/releasedesk#142', '#142', 'Review requested',
          'https://github.com/example-org/releasedesk/pull/142', 'example-org/releasedesk#142', true
        ]), []])
    ];
    this.connectorThreads.set('github:example-org/releasedesk#142', demoRecord(['chat', 'messages'], [
      demoRecord(['id', 'name', 'kind', 'url', 'reply', 'state', 'author', 'branch', 'labels', 'body', 'body_format'], [
        'example-org/releasedesk#142', 'Developer & Rich Interaction Parity', 'pr',
        'https://github.com/example-org/releasedesk/pull/142', 'github_comment', 'open',
        demoRecord(['id', 'name'], ['alex-example', 'Alex Example']),
        demoRecord(['head', 'base'], ['feat/harmony-dev-rich-parity', 'main']),
        [
          demoRecord(['name', 'color'], ['harmony', '0055FF']),
          demoRecord(['name', 'color'], ['parity', '1D7A4C'])
        ],
        'Adds inbox connector threads, model speed control, file info & POSIX permissions, and chat share card PNG export.',
        'markdown'
      ]),
      [
        demoRecord(['id', 'at', 'sender', 'mine', 'event', 'text'], [
          'gh-1', '2026-11-27T08:00:00Z', demoRecord(['id', 'name'], ['alex-example', 'Alex Example']), false, true, 'Alex Example requested review from Release Team'
        ]),
        demoRecord(['id', 'at', 'sender', 'mine', 'event', 'kind', 'review', 'text'], [
          'gh-2', '2026-11-27T08:12:00Z', demoRecord(['id', 'name'], ['mina-example', 'Mina Example']), false, false, 'review', 'approved',
          'Verified 44vp touch targets and zero hardcoded hex literals across the new sheets.'
        ]),
        demoRecord(['id', 'at', 'sender', 'mine', 'event', 'kind', 'code', 'text'], [
          'gh-3', '2026-11-27T08:25:00Z', demoRecord(['id', 'name'], ['sam-example', 'Sam Example']), false, false, 'code',
          demoRecord(['path', 'line', 'hunk'], ['Core/ModelSpeed.ts', 42, '@@ -40,2 +40,3 @@\n+  return { service_tier: tier };']),
          'Confirmed `service_tier` is always dispatched alone.'
        ]),
        demoRecord(['id', 'at', 'sender', 'mine', 'event', 'kind', 'check'], [
          'gh-4', '2026-11-27T08:32:00Z', demoRecord(['id', 'name'], ['ci-bot', 'CI Runner']), false, false, 'check',
          demoRecord(['name', 'state', 'url'], ['HarmonyOS Host & HAP Build', 'success', 'https://github.com/example-org/releasedesk/actions/runs/142'])
        ]),
        demoRecord(['id', 'at', 'sender', 'mine', 'event', 'text'], [
          'gh-5', '2026-11-27T08:45:00Z', demoRecord(['id', 'name'], ['demo-you', 'Demo user']), true, false,
          'Thanks! Preparing the final PNG share card verification now.'
        ])
      ]
    ]));
    this.larkMessages = [
      demoRecord(['id', 'position', 'sender', 'sender_name', 'text', 'mine', 'state', 'can_reply', 'thread_kind', 'reactions'], [
        'demo-lark-message-1', '1001', demoRecord(['id', 'name'], ['demo-mina', 'Mina Example']), 'Mina Example',
        'Can someone review the sample release checklist?', false, 'unread', true, 'message', []]),
      demoRecord(['id', 'position', 'sender', 'sender_name', 'text', 'mine', 'state', 'can_reply', 'thread_kind', 'reactions'], [
        'demo-lark-message-2', '1002', demoRecord(['id', 'name'], ['demo-you', 'Demo user']), 'Demo user',
        'I will check the sample plan first.', true, 'read', true, 'message', []]),
      demoRecord(['id', 'position', 'sender', 'sender_name', 'text', 'mine', 'state', 'can_reply', 'thread_kind', 'thread_root', 'reactions'], [
        'demo-lark-message-3', '1003', demoRecord(['id', 'name'], ['demo-mina', 'Mina Example']), 'Mina Example',
        'Thanks. Leave a note here when you are done.', false, 'read', true, 'message', 'demo-lark-message-1', []])
    ];
  }

  /** `seed` is an explicit reset for callers that want the original sample data again. */
  seed(): DemoRoster { this.reset(); return this.roster(); }

  roster(): DemoRoster {
    const roster = new DemoRoster(); roster.features = this.features.slice(); roster.mainId = this.mainId; roster.leaders = this.leaderIds.slice();
    roster.pinnedConversations = cloneRecords(this.pinnedConversationsData);
    roster.conversationPinsSupported = true;
    roster.machines = copyRows([this.machineData()], 'machine'); roster.sessions = copyRows(this.activeSessions(), 'session');
    roster.conversations = copyRows(this.conversationsData.filter((c: DemoRecord) => !Wire.text(c, 'space')), 'conversation'); roster.todos = copyRows(this.todosData, 'todo');
    roster.knowledge = copyRows(this.knowledgeData.filter((item: DemoRecord) => Wire.text(item, 'kind') === 'projects'), 'knowledge');
    roster.inbox = copyRows(this.inboxData, 'inbox');
    roster.sessions.forEach((row: ResourceRow) => row.group = DEMO_HUB);
    roster.machines.forEach((row: ResourceRow) => row.group = DEMO_HUB);
    roster.conversations.forEach((row: ResourceRow) => { row.group = DEMO_HUB; row.machine = DEMO_MACHINE; row.session = row.id; });
    roster.todos.forEach((row: ResourceRow) => row.group = DEMO_HUB);
    roster.knowledge.forEach((row: ResourceRow) => { row.group = DEMO_HUB; row.path = Wire.text(row.data(), 'kind'); });
    roster.inbox.forEach((row: ResourceRow) => row.group = DEMO_HUB);
    return roster;
  }

  /** Chat rows for the demo-specific ClientModel.loadChat path. */
  history(row: ResourceRow): ChatMessage[] {
    return this.historyItems(row).map((item: DemoRecord): ChatMessage => {
      const message = new ChatMessage(Wire.text(item, 'id'), Wire.text(item, 'role', 'assistant'), Wire.text(item, 'text'));
      message.at = Date.parse(Wire.text(item, 'ts')) || 0; message.itemId = message.id;
      message.textLang = Wire.text(item, 'text_lang');
      if (item['botmux'] && typeof item['botmux'] === 'object') {
        const bm = Wire.record(item['botmux']);
        const bKind = Wire.text(bm, 'kind').trim();
        if (bKind) {
          const meta: BotmuxAttachmentMeta[] = [];
          for (const m of Wire.rows(bm, 'attachment_meta')) {
            const mk = Wire.text(m, 'kind').trim();
            if (mk) {
              meta.push({
                kind: mk,
                name: Wire.text(m, 'name').trim() || undefined,
                mime_type: Wire.text(m, 'mime_type').trim() || undefined
              });
            }
          }
          const botmuxMsg: BotmuxMessage = {
            kind: bKind,
            text: Wire.text(bm, 'text'),
            sender: Wire.text(bm, 'sender').trim() || undefined,
            sender_type: Wire.text(bm, 'sender_type').trim() || undefined,
            quoted: Wire.bool(bm, 'quoted'),
            topic_context: Wire.bool(bm, 'topic_context'),
            thread: Wire.bool(bm, 'thread'),
            attachments: Math.max(0, Math.trunc(Wire.number(bm, 'attachments', 0))),
            attachment_meta: meta,
            mentions: Wire.strings(bm, 'mentions'),
            source: Wire.text(bm, 'source').trim() || undefined,
            final: Wire.bool(bm, 'final'),
            voice: Wire.bool(bm, 'voice'),
            truncated: Wire.bool(bm, 'truncated')
          };
          message.botmux = botmuxMsg;
        }
      }
      return message;
    });
  }

  historyItems(row: ResourceRow): DemoRecord[] {
    const key = this.transcriptKey(row.machine || Wire.text(row.data(), 'machine_id'), row.session || row.id);
    return cloneRecords(this.transcripts.get(key) || []);
  }

  /** Returns branch history token and rewound tail branch summaries for a demo chat. */
  transcriptMeta(row: ResourceRow): DemoTranscriptMeta {
    const machine = row.machine || Wire.text(row.data(), 'machine_id');
    const session = row.session || row.id || Wire.text(row.data(), 'session_id');
    const key = this.transcriptKey(machine, session);
    return {
      history: this.transcriptHistory.get(key) || ('demo-hist-' + session),
      tailBranches: cloneRecords(this.demoTailBranches.get(key) || []),
    };
  }

  /** Add a user message and a clearly synthetic reply to this demo chat only. */
  sendLocal(row: ResourceRow, text: string, applySwitch: boolean = false): ChatMessage[] {
    if ((row.session || row.id).includes('@') || Wire.bool(row.data(), 'is_subagent')) {
      throw new HttpFailure(409, 'subagent_read_only');
    }
    const value = nonEmpty(text, MAX_TEXT_BYTES);
    const session = this.chatTarget(row);
    this.appendChat(Wire.text(session, 'machine_id'), Wire.text(session, 'session_id'), value, 'local-send-' + (++this.counter), '', applySwitch);
    return this.history(row);
  }

  timelineHighlightsEnabled(): boolean { return this.timelineHighlightsFlag; }
  intelligentUIV1Enabled(): boolean { return this.intelligentUIV1Flag; }
  visualAnswersDensity(): string { return this.visualAnswersDensityMode; }
  todosV2PrefsSnapshot(): DemoTodosV2AttentionPrefs {
    return {
      todos_v2_auto_seen: this.todosV2AutoSeenMode,
      todos_v2_pending_review_sla_hours: this.todosV2PendingReviewSLAHours,
      todos_v2_can_wait_sla_hours: this.todosV2CanWaitSLAHours,
      todos_v2_fold_children: this.todosV2FoldChildrenFlag,
      todos_v2_quiet_hours: this.todosV2QuietHoursStr,
      todos_v2_digest_window_minutes: this.todosV2DigestWindowMinutesVal
    };
  }
  labsSeenIds(): string[] { return this.labsSeenData.slice(); }

  async call(path: string, method: string = 'GET', body: DemoRecord = {}, operationId: string = '', admit?: () => boolean,
    _completedAsAck: boolean = false, _acknowledged?: (result: Record<string, Object>) => boolean, _emptyRequest: boolean = false,
    _messageRequestBytes?: number, extraHeaders?: Record<string, string>): Promise<DemoRecord> {
    const request = parsePath(path), parts = request.parts, query = request.query;
    const verb = method.toUpperCase();
    if (!['GET', 'POST', 'PUT', 'PATCH', 'DELETE'].includes(verb)) throw new HttpFailure(405, 'demo_unsupported');
    if (query['manager'] && query['manager'] !== DEMO_MANAGER) throw new HttpFailure(404, 'demo_owner_not_found');
    const managerHdr = extraHeaders ? extraHeaders['X-Persona-Manager'] : undefined;
    if (managerHdr && managerHdr !== DEMO_MANAGER) throw new HttpFailure(403, 'manager_mismatch');
    if (body !== undefined && body !== null && (typeof body !== 'object' || Array.isArray(body))) throw new HttpFailure(400, 'demo_invalid_input');
    const encodedBody = JSON.stringify(body || {});
    if (!encodedBody || utf8Bytes(encodedBody) > MAX_BODY_BYTES) throw new HttpFailure(413, 'demo_payload_too_large');
    const input = Wire.record(JSON.parse(encodedBody) as Object);
    if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);

    const resource = parts[0];
    if (resource==='model-config') return this.modelConfig(parts,verb,input);
    if (resource === 'model-profiles') return this.modelProfilesRoute(parts, query, verb, input);
    if (resource === 'launchers') return this.launchersRoute(parts, query, verb, input);
    if (resource === 'assistant') return this.assistant(parts, query, verb, input, operationId, extraHeaders);
    if (resource === 'weekly-reviews') return this.demoWeeklyReviewsRoute(parts, verb, input);
    if (resource === 'weekly-review') return this.demoWeeklyReviewSettingsRoute(parts, verb, input);
    if (resource === 'translate') return this.translateRoute(parts, verb, input);
    if (resource === 'devices') return this.devicesRoute(parts, verb, input);
    if (resource === 'push') return this.pushRoute(parts, verb, input);
    if (resource === 'managers') return this.managers(parts, verb);
    if (resource === 'workspaces') return this.workspacesRoute(parts, verb);
    if (resource === 'machines') return this.machinesRoute(parts, query, verb, input, request.paths);
    if (resource === 'connectors') return this.connectorsRoute(parts, query, verb, input);
    if (resource === 'metrics') return this.allMetricsRoute(verb);
    if (resource === 'usage') return this.usageRoute(parts, query, verb);
    if (resource === 'agents') return this.agentsRoute(parts, verb, input);
    if (resource === 'sessions') return this.sessionsRoute(parts, query, verb, input, operationId, request.paths);
    if (resource === 'extensions') return this.extensionsRoute(parts, query, verb, input);
    if (resource === 'channels') return this.channelsRoute(parts, verb, input);
    if (resource === 'interactions') return this.interactions(parts, query, verb, input, extraHeaders);
    if (resource === 'pins' || resource === 'mutes') return this.preferences(resource, parts, verb, input);
    if (resource === 'todos') return this.todosRoute(parts, query, verb, input);
    if (resource === 'tasks') return this.tasksRoute(parts, query, verb, input);
    if (resource === 'modules') return this.modulesRoute(parts, query, verb, input);
    if (resource === 'auth') return this.authRoute(parts, verb, input);
    if (resource === 'kb-search') return this.searchKnowledge(query, verb);
    if (resource === 'kb-trash') return this.kbTrashRoute(parts, verb);
    if (resource === 'kb') return this.knowledgeRoute(parts, query, verb, input);
    if (resource === 'recordings') return this.recordingsRoute(parts, query, verb, input);
    if (resource === 'inbox') return this.inboxRoute(parts, query, verb, input, operationId);
    if (resource === 'messaging') return this.messaging(parts, query, verb, input, operationId);
    if (resource === 'lark') return this.legacyLark(parts, query, verb, input);
    if (resource === 'bots') return this.botsRoute(parts, verb, input);
    if (resource === 'mail') return this.mail(parts, query, verb, input);
    if (resource === 'settings') return this.demoSettingsRoute(parts, verb, input);
    if (resource === 'collab') return this.demoCollabRoute(parts, verb, input);
    throw new HttpFailure(404, 'demo_unsupported');
  }

  async callWithHeaders(
    path: string,
    method: string = 'GET',
    body: DemoRecord = {},
    op: string = '',
    extraHeaders?: Record<string, string>,
    allowNotModified: boolean = true
  ): Promise<HttpCallHeadersResponse> {
    const req = parsePath(path);
    if (req.parts[0] === 'tasks' && method.toUpperCase() === 'GET') {
      const rev = 'demo-tasks-rev-' + String(this.todosData.length) + '-' + String(this.counter);
      const etag = '"' + rev + '"';
      const inm = extraHeaders ? (extraHeaders['If-None-Match'] || '') : '';
      if (allowNotModified && inm && inm === etag) {
        return {
          status: 304,
          data: {},
          headers: { 'etag': etag, 'x-persona-tasks-revision': rev }
        };
      }
      const data = await this.call(path, method, body, op, undefined, false, undefined, false, undefined, extraHeaders);
      return {
        status: 200,
        data,
        headers: { 'etag': etag, 'x-persona-tasks-revision': rev }
      };
    }
    const data = await this.call(path, method, body, op, undefined, false, undefined, false, undefined, extraHeaders);
    return { status: 200, data, headers: {} };
  }

  /** Direct HTTP requests (streaming reply translation, device prefs) route into the synthetic demo handler cleanly. */
  async requestDirect(
    path: string,
    method: string = 'POST',
    body: DemoRecord = {},
    _timeout?: number
  ): Promise<DemoRecord> {
    return this.call(path, method, body);
  }

  /** Binary uploads are intentionally unavailable in the local demo. */
  async upload(_path: string, _bytes: ArrayBuffer, _admit?: () => boolean): Promise<DemoRecord> {
    throw new HttpFailure(501, 'demo_unsupported');
  }

  close(): void { /* The demo never connects its inert transport. */ }

  private machineData(): DemoRecord {
    const repositories: DemoRecord[] = [demoRecord(['path', 'name'], ['/demo/ReleaseDesk', 'ReleaseDesk'])];
    const system: DemoRecord = demoRecord(['os', 'distro', 'name', 'version', 'cores', 'memory'],
      ['darwin', 'macos', 'macOS Sequoia', '15.6', 12, 38654705664]);
    const engines: DemoRecord[] = [
      demoRecord(['id', 'name', 'available', 'version'], ['herdr', 'herdr', true, '0.9.4']),
      demoRecord(['id', 'name', 'available', 'version'], ['herdr-core', 'Herdr App', true, '0.9.4']),
      demoRecord(['id', 'name', 'available', 'version'], ['orca', 'Orca', true, '1.2.0'])
    ];
    const clipboard: DemoRecord = demoRecord(['supported', 'enabled'], [true, this.demoClipboardShareEnabled]);
    return demoRecord(
      ['id', 'manager', 'name', 'machine_id', 'platform', 'os', 'home', 'online', 'trust', 'pending', 'pending_confirm', 'directories', 'repos', 'system', 'engine', 'engines', 'engine_hosts', 'engine_default', 'clipboard', 'computer'],
      [DEMO_MACHINE, DEMO_MANAGER, 'My Mac', DEMO_MACHINE, 'darwin', 'macOS', '/demo/home', true, 'personal', false, false,
        ['/demo/ReleaseDesk', '/demo/Notes'], repositories, system,
        this.demoMachineEngine, engines, this.demoMachineEngineHosts.slice(), this.demoMachineEngineDefault,
        clipboard, cloneRecord(this.demoComputerData)]
    );
  }

  private activeSessions(): DemoRecord[] { return this.sessionsData.filter((item: DemoRecord) => !Wire.bool(item, 'archived')); }

  private knowledgeEntry(kind: string, id: string, title: string, summary: string, content: string, tags: string[], extra: DemoRecord = {}): DemoRecord {
    const meta = cloneRecord(extra);
    meta['importance'] = 'P2'; meta['relevance'] = 75; meta['tags'] = tags.slice();
    return demoRecord(['id', 'kind', 'manager', 'title', 'name', 'summary', 'content', 'meta', 'tags', 'updated_at', 'related'],
      [id, kind, DEMO_MANAGER, title, title, summary, content, meta, tags.slice(), '2026-11-11T09:00:00Z', []]);
  }

  private item(role: string, text: string, clientId: string = ''): DemoRecord {
    this.messageSequence++;
    const item = demoRecord(['id', 'seq', 'role', 'kind', 'text', 'ts'],
      ['demo-item-' + this.messageSequence + '#0', this.messageSequence, role, 'text', textWithin(text, MAX_TEXT_BYTES), '2026-11-11T09:00:00Z']);
    if (clientId) item['client_msg_id'] = clientId;
    return item;
  }

  private thinkingItem(text: string): DemoRecord {
    this.messageSequence++;
    return demoRecord(['id', 'seq', 'role', 'kind', 'text', 'ts'],
      ['demo-item-' + this.messageSequence + '#0', this.messageSequence, 'assistant', 'thinking', textWithin(text, MAX_TEXT_BYTES), '2026-11-27T08:56:00Z']);
  }

  private toolUseItem(tool: string, useId: string, input: DemoRecord): DemoRecord {
    this.messageSequence++;
    return demoRecord(['id', 'seq', 'role', 'kind', 'tool', 'tool_name', 'tool_use_id', 'input', 'ts'],
      ['demo-item-' + this.messageSequence + '#0', this.messageSequence, 'assistant', 'tool_use', tool, tool, useId, cloneRecord(input), '2026-11-27T08:56:05Z']);
  }

  private toolResultItem(useId: string, text: string): DemoRecord {
    this.messageSequence++;
    return demoRecord(['id', 'seq', 'role', 'kind', 'tool_use_id', 'text', 'ts'],
      ['demo-item-' + this.messageSequence + '#0', this.messageSequence, 'user', 'tool_result', useId, textWithin(text, MAX_TEXT_BYTES), '2026-11-27T08:56:10Z']);
  }

  private dequeueSessionQueue(record: DemoRecord, machine: string, session: string, appendReply: boolean): number {
    const raw = record['queued'];
    if (!Array.isArray(raw) || raw.length === 0) {
      record['queued'] = [];
      record['queued_relayed'] = 0;
      return 0;
    }
    const items: DemoRecord[] = [];
    for (const entry of raw as Object[]) {
      const text = typeof entry === 'string'
        ? entry.trim()
        : (entry && typeof entry === 'object' ? Wire.text(entry as DemoRecord, 'text', Wire.text(entry as DemoRecord, 'body')).trim() : '');
      if (text) items.push(this.item('user', text));
    }
    if (items.length > 0) {
      if (appendReply) {
        const reply = 'Processed queued follow-ups in the local demo.';
        items.push(this.item('assistant', reply));
        record['last_text'] = reply;
      }
      this.appendTranscript(machine, session, items);
    }
    record['queued'] = [];
    record['queued_relayed'] = 0;
    return items.length;
  }

  private transcriptKey(machine: string, session: string): string { return JSON.stringify([machine, session]); }

  private appendTranscript(machine: string, session: string, items: DemoRecord[]): void {
    const key = this.transcriptKey(machine, session), current = this.transcripts.get(key) || [];
    const next = current.concat(items);
    let kept = next.slice(-MAX_TRANSCRIPT_ITEMS);
    while (kept.length > 2 && utf8Bytes(JSON.stringify(kept)) > 1024 * 1024) kept = kept.slice(2);
    this.transcripts.set(key, kept);
  }

  private appendChat(machine: string, session: string, text: string, clientId: string, editGroupId: string = '', applySwitch: boolean = false): void {
    const target = this.findChat(machine, session);
    if (!target) throw new HttpFailure(404, 'demo_chat_not_found');
    const key = this.transcriptKey(machine, session);
    const current = this.transcripts.get(key) || [];
    if (current.some((item: DemoRecord) => Wire.text(item, 'client_msg_id') === clientId)) return;
    this.dequeueSessionQueue(target, machine, session, false);
    let finalUserText = text;
    if ((applySwitch || Wire.has(target, 'pending_switch')) && Wire.has(target, 'pending_switch')) {
      const pending = Wire.object(target, 'pending_switch');
      const toLauncher = Wire.text(pending, 'launcher');
      const toAgent = Wire.text(pending, 'agent') || toLauncher;
      const toModel = Wire.text(pending, 'model') || Wire.text(target, 'model');
      const fromAgent = Wire.text(target, 'agent') || Wire.text(target, 'launcher') || 'claude';
      if (toLauncher) {
        const legId = session + '-leg-' + (++this.counter);
        this.transcripts.set(this.transcriptKey(machine, legId), cloneRecords(current));
        const legs = Wire.rows(target, 'engine_history');
        legs.push(demoRecord(['session_id', 'agent', 'until'], [legId, fromAgent, new Date().toISOString()]));
        target['engine_history'] = legs;
        target['launcher'] = toLauncher;
        target['agent'] = toAgent;
        if (toModel) target['model'] = toModel;
        if (Wire.text(pending, 'effort')) target['effort'] = Wire.text(pending, 'effort');
        target['pending_switch'] = Wire.parse('{"v":null}')['v'];
        const handoffBlock = '<persona-context kind="' + DEMO_ENGINE_SWITCH_KIND + '" from="' + fromAgent + '" to="' + toAgent + '" model="' + toModel + '" resumed="0">\nHandoff summary generated cleanly in local demo.\n</persona-context>\n\n';
        finalUserText = handoffBlock + text;
        this.transcripts.set(key, []);
      }
    }
    const userItem = this.item('user', finalUserText, clientId);
    const pendingEdit = this.pendingEditGroups.get(key);
    const resolvedGroupId = editGroupId || (pendingEdit ? Wire.text(pendingEdit, 'group_id') : '');
    if (resolvedGroupId) {
      const priorVersions = cloneRecords(this.demoGroupVersions.get(resolvedGroupId) || []).filter(
        (v: DemoRecord) => !Wire.bool(v, 'current'),
      );
      const nextIndex = priorVersions.length + 1;
      const currentVersion = demoRecord(
        ['version_index', 'current', 'item_id', 'preview'],
        [nextIndex, true, Wire.text(userItem, 'id'), text.slice(0, 120)],
      );
      const versions = priorVersions.concat([currentVersion]);
      this.demoGroupVersions.set(resolvedGroupId, cloneRecords(versions));
      const anchorId = pendingEdit ? Wire.text(pendingEdit, 'anchor_item_id') : (current.length > 0 ? Wire.text(current[current.length - 1], 'id') : '');
      userItem['branch_group'] = demoRecord(
        ['group_id', 'anchor_item_id', 'current_index', 'total', 'versions'],
        [resolvedGroupId, anchorId, nextIndex, versions.length, versions],
      );
      const replacedBranchId = pendingEdit ? Wire.text(pendingEdit, 'branch_id') : '';
      if (replacedBranchId && this.demoBranches.has(replacedBranchId)) {
        const storedBranch = this.demoBranches.get(replacedBranchId)!;
        storedBranch['superseded_by_item_id'] = Wire.text(userItem, 'id');
      }
      this.pendingEditGroups.delete(key);
      const tails = this.demoTailBranches.get(key) || [];
      if (tails.length > 0) {
        this.demoTailBranches.set(key, tails.filter((entry: DemoRecord) => Wire.text(entry, 'group_id') !== resolvedGroupId));
      }
    }
    this.transcriptHistory.set(key, 'demo-hist-' + session + '-' + (++this.counter));
    const replyItem = this.item('assistant', 'Received in the local demo. No message was sent to a real agent or service.');
    const activeModel = Wire.text(target, 'model');
    if (activeModel) replyItem['model'] = activeModel;
    this.appendTranscript(machine, session, [userItem, replyItem]);
  }

  private chatTarget(row: ResourceRow): DemoRecord {
    if (!row || !['session', 'conversation'].includes(row.kind)) throw new HttpFailure(400, 'demo_chat_not_found');
    const machine = row.machine || Wire.text(row.data(), 'machine_id');
    const session = row.session || row.id || Wire.text(row.data(), 'session_id');
    if (!this.findChat(machine, session)) throw new HttpFailure(404, 'demo_chat_not_found');
    return demoRecord(['machine_id', 'session_id'], [machine, session]);
  }

  private findChat(machine: string, session: string): DemoRecord | undefined {
    if (machine !== DEMO_MACHINE || !session) return undefined;
    return this.sessionsData.concat(this.conversationsData).find((item: DemoRecord) =>
      Wire.text(item, 'machine_id') === machine && (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === session);
  }

  private replaceChatRecord(previous: DemoRecord, next: DemoRecord): void {
    if (this.sessionsData.includes(previous)) this.sessionsData = this.sessionsData.map((item: DemoRecord) => item === previous ? next : item);
    else this.conversationsData = this.conversationsData.map((item: DemoRecord) => item === previous ? next : item);
  }

  private ensureRoom(rows: DemoRecord[]): void { if (rows.length >= MAX_DATA_ROWS) throw new HttpFailure(413, 'demo_limit_reached'); }

  private rememberOperation(id: string, result: DemoRecord): void {
    this.operationResults.set(id, cloneRecord(result)); this.operationOrder.push(id);
    while (this.operationOrder.length > MAX_CACHED_OPERATIONS) {
      const expired = this.operationOrder.shift() || '';
      if (expired && !this.operationOrder.includes(expired)) this.operationResults.delete(expired);
    }
  }

  private assistant(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, _operationId: string, extraHeaders?: Record<string, string>): DemoRecord {
    if (parts.length === 2 && parts[1] === 'readiness' && method === 'GET') {
      const steps: DemoRecord[] = [
        demoRecord(['id', 'state', 'title'], ['machine', 'ok', 'My Mac is online']),
        demoRecord(['id', 'state', 'title'], ['claude', 'ok', 'Claude Code is ready'])
      ];
      const out = demoRecord(
        ['claude_works', 'machine', 'steps'],
        [true, demoRecord(['id', 'name'], [DEMO_MACHINE, 'My Mac']), steps]
      );
      if (query['probe'] === '1') {
        out['probe'] = demoRecord(['ok', 'model', 'answer', 'millis'], [true, 'claude-sonnet-4-5', 'OK', 310]);
      }
      return out;
    }
    if (parts.length === 2 && parts[1] === 'starred') {
      if (method === 'GET') {
        if (query['index'] === '1') {
          const refs = this.starredData.map((item: DemoRecord): DemoRecord => demoRecord(
            ['id', 'machine_id', 'session_id', 'item_id', 'conversation'],
            [Wire.text(item, 'id'), Wire.text(item, 'machine_id'), Wire.text(item, 'session_id'), Wire.text(item, 'item_id'), Wire.text(item, 'conversation')]
          ));
          return demoRecord(['refs', 'can_write'], [refs, true]);
        }
        return demoRecord(['stars', 'can_write'], [cloneRecords(this.starredData), true]);
      }
      if (method === 'POST') {
        const machine = nonEmpty(Wire.text(body, 'machine_id'), 200);
        const session = nonEmpty(Wire.text(body, 'session_id'), 200);
        const itemId = nonEmpty(Wire.text(body, 'item_id'), 512);
        const conversation = Wire.text(body, 'conversation');
        const role = Wire.text(body, 'role');
        if (!['assistant', 'agent'].includes(conversation) || !['user', 'assistant'].includes(role)) {
          throw new HttpFailure(400, 'demo_invalid_input');
        }
        const rawText = Wire.text(body, 'text').replace(/\u0000/g, '');
        if (!rawText.trim()) throw new HttpFailure(400, 'demo_invalid_input');
        const fp = Wire.text(body, 'source_fingerprint').toLowerCase();
        const existing = this.starredData.find((s: DemoRecord) =>
          Wire.text(s, 'machine_id') === machine &&
          Wire.text(s, 'session_id') === session &&
          Wire.text(s, 'item_id') === itemId &&
          Wire.text(s, 'conversation') === conversation &&
          Wire.text(s, 'source_fingerprint').toLowerCase() === fp
        );
        if (existing) return demoRecord(['star'], [cloneRecord(existing)]);
        this.ensureRoom(this.starredData);
        const scalars = Array.from(rawText);
        const clipped = scalars.length > 4000 ? scalars.slice(0, 4000).join('') : rawText;
        const omitted = Math.max(0, Wire.number(body, 'omitted_chars', 0)) + Math.max(0, scalars.length - 4000);
        const star = demoRecord(
          ['id', 'machine_id', 'session_id', 'item_id', 'conversation', 'role', 'title', 'speaker', 'written_at', 'starred_at', 'text'],
          ['demo-star-' + (++this.counter), machine, session, itemId, conversation, role,
            Wire.text(body, 'title').trim().slice(0, 200), Wire.text(body, 'speaker').trim().slice(0, 200),
            Wire.text(body, 'written_at') || '2026-11-27T09:05:00Z', '2026-11-27T09:10:00Z', clipped]
        );
        if (fp) star['source_fingerprint'] = fp;
        if (omitted > 0) star['omitted_chars'] = omitted;
        if (Wire.text(body, 'source_manager')) star['source_manager'] = Wire.text(body, 'source_manager');
        this.starredData.unshift(star);
        return demoRecord(['star'], [cloneRecord(star)]);
      }
    }
    if (parts.length === 3 && parts[1] === 'starred' && method === 'DELETE') {
      const targetId = parts[2];
      const idx = this.starredData.findIndex((item: DemoRecord) => Wire.text(item, 'id') === targetId);
      if (idx < 0) return demoRecord([], []);
      const removed = cloneRecord(this.starredData[idx]);
      this.starredData = this.starredData.filter((_: DemoRecord, i: number) => i !== idx);
      return demoRecord(['removed'], [removed]);
    }
    if (parts.length === 4 && parts[1] === 'rule-suggestions' && ['always', 'not-now'].includes(parts[3]) && method === 'POST') {
      const suggestionId = parts[2];
      if (!suggestionId || this.settledRuleSuggestions.has(suggestionId)) {
        throw new HttpFailure(404, 'rule_suggestion_gone');
      }
      this.settledRuleSuggestions.add(suggestionId);
      for (const req of this.interactionsData) {
        const inner = Wire.object(req, 'interaction');
        if (Wire.text(Wire.object(req, 'suggestion'), 'id') === suggestionId) {
          req['suggestion'] = demoRecord([], []);
        }
        if (Wire.text(Wire.object(inner, 'suggestion'), 'id') === suggestionId) {
          inner['suggestion'] = demoRecord([], []);
          req['interaction'] = inner;
        }
      }
      if (parts[3] === 'always') {
        return demoRecord(['kind', 'creates'], ['task_trust', 'tasks.trust']);
      }
      return demoRecord(['ok'], [true]);
    }
    if (parts.length===1 && method==='PUT') {
      const allowed = [
        'default_permission_mode',
        'next_suggestions',
        'memory_dreaming',
        'owner_reply_approval',
        'persistent_owner_action_cards',
        'owner_reply_approval_phrases',
        'delivery_gate',
        'timeline_highlights',
        'expected_timeline_highlights',
        'intelligent_ui_v1',
        'expected_intelligent_ui_v1',
        'visual_answers_density',
        'expected_visual_answers_density',
        'todos_v2_auto_seen',
        'todos_v2_pending_review_sla_hours',
        'todos_v2_can_wait_sla_hours',
        'todos_v2_fold_children',
        'todos_v2_quiet_hours',
        'todos_v2_digest_window_minutes',
        'meeting_quiet_minutes',
        'meeting_limit_minutes',
        'meeting_quiet_auto_end',
        'labs_seen',
        'conversation_order'
      ];
      const keys = Object.keys(body);
      if (!keys.length || keys.some((k: string) => !allowed.includes(k))) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      if (Wire.has(body, 'expected_timeline_highlights')) {
        if (typeof body['expected_timeline_highlights'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        if (body['expected_timeline_highlights'] !== this.timelineHighlightsFlag) throw new HttpFailure(409, 'configuration_conflict');
      }
      if (Wire.has(body, 'timeline_highlights')) {
        if (typeof body['timeline_highlights'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.timelineHighlightsFlag = body['timeline_highlights'] === true;
      }
      if (Wire.has(body, 'expected_intelligent_ui_v1')) {
        if (typeof body['expected_intelligent_ui_v1'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        if (body['expected_intelligent_ui_v1'] !== this.intelligentUIV1Flag) throw new HttpFailure(409, 'configuration_conflict');
      }
      if (Wire.has(body, 'intelligent_ui_v1')) {
        if (typeof body['intelligent_ui_v1'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.intelligentUIV1Flag = body['intelligent_ui_v1'] === true;
      }
      if (Wire.has(body, 'expected_visual_answers_density')) {
        const expDensity = Wire.text(body, 'expected_visual_answers_density');
        if (!['auto', 'compact', 'text_only'].includes(expDensity)) throw new HttpFailure(400, 'demo_invalid_input');
        if (expDensity !== this.visualAnswersDensityMode) throw new HttpFailure(409, 'configuration_conflict');
      }
      if (Wire.has(body, 'visual_answers_density')) {
        const nextDensity = Wire.text(body, 'visual_answers_density');
        if (!['auto', 'compact', 'text_only'].includes(nextDensity)) throw new HttpFailure(400, 'demo_invalid_input');
        this.visualAnswersDensityMode = nextDensity;
      }
      if (Wire.has(body, 'todos_v2_auto_seen')) {
        const mode = Wire.text(body, 'todos_v2_auto_seen');
        if (!DEMO_TODOS_V2_AUTO_SEEN.includes(mode)) throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2AutoSeenMode = mode;
      }
      if (Wire.has(body, 'todos_v2_pending_review_sla_hours')) {
        const h = body['todos_v2_pending_review_sla_hours'];
        if (typeof h !== 'number' || !DEMO_TODOS_V2_REVIEW_SLA.includes(h)) throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2PendingReviewSLAHours = h;
      }
      if (Wire.has(body, 'todos_v2_can_wait_sla_hours')) {
        const h = body['todos_v2_can_wait_sla_hours'];
        if (typeof h !== 'number' || !DEMO_TODOS_V2_CAN_WAIT_SLA.includes(h)) throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2CanWaitSLAHours = h;
      }
      if (Wire.has(body, 'todos_v2_fold_children')) {
        if (typeof body['todos_v2_fold_children'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2FoldChildrenFlag = body['todos_v2_fold_children'] === true;
      }
      if (Wire.has(body, 'todos_v2_quiet_hours')) {
        if (typeof body['todos_v2_quiet_hours'] !== 'string') throw new HttpFailure(400, 'demo_invalid_input');
        const qh = Wire.text(body, 'todos_v2_quiet_hours').trim();
        if (!validDemoQuietHours(qh)) throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2QuietHoursStr = qh;
      }
      if (Wire.has(body, 'todos_v2_digest_window_minutes')) {
        const m = body['todos_v2_digest_window_minutes'];
        if (typeof m !== 'number' || !DEMO_TODOS_V2_DIGEST_WINDOW.includes(m)) throw new HttpFailure(400, 'demo_invalid_input');
        this.todosV2DigestWindowMinutesVal = m;
      }
      if (Wire.has(body, 'meeting_quiet_minutes')) {
        const qm = body['meeting_quiet_minutes'];
        if (typeof qm !== 'number' || !isValidMeetingQuietMinutes(qm)) throw new HttpFailure(400, 'bad_meeting_guard');
        this.meetingQuietMinutesVal = qm;
      }
      if (Wire.has(body, 'meeting_limit_minutes')) {
        const lm = body['meeting_limit_minutes'];
        if (typeof lm !== 'number' || !isValidMeetingLimitMinutes(lm)) throw new HttpFailure(400, 'bad_meeting_guard');
        this.meetingLimitMinutesVal = lm;
      }
      if (Wire.has(body, 'meeting_quiet_auto_end')) {
        if (typeof body['meeting_quiet_auto_end'] !== 'boolean') throw new HttpFailure(400, 'bad_meeting_guard');
        this.meetingQuietAutoEndVal = body['meeting_quiet_auto_end'] === true;
      }
      if (Wire.has(body, 'labs_seen')) {
        const list = this.safeStringList(body, 'labs_seen');
        this.labsSeenData = mergeDemoLabsSeen(this.labsSeenData, list);
      }
      if (Wire.has(body, 'conversation_order')) {
        const rawOrder = body['conversation_order'];
        if (!Array.isArray(rawOrder)) throw new HttpFailure(400, 'demo_invalid_input');
        const nextOrder: string[] = [];
        const seen = new Set<string>();
        for (const entry of rawOrder as Object[]) {
          if (typeof entry !== 'string') throw new HttpFailure(400, 'demo_invalid_input');
          const id = (entry as string).trim();
          if (id && !seen.has(id)) { seen.add(id); nextOrder.push(id); }
        }
        this.demoConversationOrder = nextOrder;
      }
      if (Wire.has(body, 'memory_dreaming')) {
        if (typeof body['memory_dreaming'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.memoryDreamingEnabled = body['memory_dreaming'] === true;
      }
      if (Wire.has(body, 'default_permission_mode')) {
        const mode=Wire.text(body,'default_permission_mode');
        if (!['default','acceptEdits','plan','auto','bypassPermissions'].includes(mode)) throw new HttpFailure(400,'demo_invalid_input');
        this.defaultChatPermission=mode;
      }
      if (Wire.has(body, 'next_suggestions')) {
        if (typeof body['next_suggestions'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.nextSuggestionsEnabled = body['next_suggestions'] === true;
        const mainConv = this.conversationsData.find((c: DemoRecord) => Wire.text(c, 'id') === this.mainId);
        if (mainConv) {
          mainConv['suggestions'] = this.nextSuggestionsEnabled
            ? [
              demoRecord(['text', 'risky'], ['Summarize open release blockers', false]),
              demoRecord(['text', 'risky'], ['Show recent token usage', false]),
              demoRecord(['text', 'risky'], ['Run git push origin main', true])
            ]
            : [];
        }
      }
      if (Wire.has(body, 'owner_reply_approval')) {
        if (typeof body['owner_reply_approval'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.ownerReplyApproval = body['owner_reply_approval'] === true;
      }
      if (Wire.has(body, 'persistent_owner_action_cards')) {
        if (typeof body['persistent_owner_action_cards'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.persistentOwnerActionCards = body['persistent_owner_action_cards'] === true;
      }
      if (Wire.has(body, 'owner_reply_approval_phrases')) {
        const rawPhrases = body['owner_reply_approval_phrases'];
        if (!Array.isArray(rawPhrases)) throw new HttpFailure(400, 'demo_invalid_input');
        const list: string[] = [];
        for (const item of rawPhrases as Object[]) {
          if (typeof item !== 'string') throw new HttpFailure(400, 'demo_invalid_input');
          list.push(item);
        }
        if (!demoValidApprovalPhrases(list)) throw new HttpFailure(400, 'demo_invalid_input');
        this.ownerReplyApprovalPhrases = list.slice();
      }
      if (Wire.has(body, 'delivery_gate')) {
        const gate = Wire.text(body, 'delivery_gate').trim().toLowerCase();
        if (!['off', 'merged', 'live'].includes(gate)) throw new HttpFailure(400, 'demo_invalid_input');
        this.demoDeliveryGate = gate;
      }
      this.assistantSettingsRev++;
    }
    if (parts.length === 1 && (method === 'GET' || method==='PUT')) {
      const spaceSlug = (query['space'] || '').trim();
      const convs = spaceSlug
        ? this.conversationsData.filter((c: DemoRecord) => Wire.text(c, 'space') === spaceSlug)
        : this.conversationsData.filter((c: DemoRecord) => !Wire.text(c, 'space'));
      return demoRecord(
        [
          'main',
          'machine_id',
          'manager',
          'default_permission_mode',
          'next_suggestions',
          'memory_dreaming',
          'owner_reply_approval',
          'persistent_owner_action_cards',
          'owner_reply_approval_phrases',
          'delivery_gate',
          'github_auth_status',
          'timeline_highlights',
          'tasks_kernel',
          'intelligent_ui_v1',
          'visual_answers_density',
          'todos_v2_auto_seen',
          'todos_v2_pending_review_sla_hours',
          'todos_v2_can_wait_sla_hours',
          'todos_v2_fold_children',
          'todos_v2_quiet_hours',
          'todos_v2_digest_window_minutes',
          'meeting_quiet_minutes',
          'meeting_limit_minutes',
          'meeting_quiet_auto_end',
          'labs_seen',
          'settings_revision',
          'leaders',
          'pinned_conversations',
          'conversation_pins_supported',
          'conversation_order',
          'conversations'
        ],
        [
          this.mainId,
          DEMO_MACHINE,
          DEMO_MANAGER,
          this.defaultChatPermission,
          this.nextSuggestionsEnabled,
          this.memoryDreamingEnabled,
          this.ownerReplyApproval,
          this.persistentOwnerActionCards,
          this.ownerReplyApprovalPhrases.slice(),
          this.demoDeliveryGate,
          demoRecord(['state', 'reason'], ['missing', 'GitHub connector not signed in']),
          this.timelineHighlightsFlag,
          true,
          this.intelligentUIV1Flag,
          this.visualAnswersDensityMode,
          this.todosV2AutoSeenMode,
          this.todosV2PendingReviewSLAHours,
          this.todosV2CanWaitSLAHours,
          this.todosV2FoldChildrenFlag,
          this.todosV2QuietHoursStr,
          this.todosV2DigestWindowMinutesVal,
          this.meetingQuietMinutesVal,
          this.meetingLimitMinutesVal,
          this.meetingQuietAutoEndVal,
          this.labsSeenData.slice(),
          'demo-settings-' + String(this.assistantSettingsRev),
          this.leaderIds.slice(),
          cloneRecords(this.pinnedConversationsData),
          true,
          this.demoConversationOrder.slice(),
          cloneRecords(convs)
        ]
      );
    }
    if (parts.length === 2 && parts[1] === 'integrations' && method === 'GET') {
      return this.demoIntegrationsCatalog();
    }
    if (parts.length === 4 && parts[1] === 'integrations' && method === 'GET') {
      return this.demoIntegrationsDetail(parts[2], parts[3]);
    }
    if (parts.length === 2 && parts[1] === 'capabilities' && method === 'GET') {
      return this.demoCapabilitiesCatalog();
    }
    if (parts.length === 4 && parts[1] === 'capabilities' && method === 'GET') {
      return this.demoCapabilitiesDetail(parts[2], parts[3]);
    }
    if (parts.length === 2 && parts[1] === 'modules' && (method === 'GET' || method === 'PUT')) {
      return this.demoAssistantModulesRoute(method, body);
    }
    if (parts.length === 2 && parts[1] === 'leaders' && method === 'GET') {
      const leaders = this.leaderIds.map((lid: string): DemoRecord => {
        const conv = this.conversationsData.find((c: DemoRecord) => Wire.text(c, 'id') === lid);
        return demoRecord(
          ['id', 'title', 'name', 'project', 'ended', 'external', 'machine_id', 'session_id', 'by', 'at'],
          [lid, Wire.text(conv || {}, 'title', lid), Wire.text(conv || {}, 'title', lid), 'ReleaseDesk', false, false, Wire.text(conv || {}, 'machine_id', DEMO_MACHINE), lid, 'user', '2026-11-27T08:00:00Z']
        );
      });
      return demoRecord(['leaders'], [leaders]);
    }
    if (parts.length === 2 && parts[1] === 'conversation-switches' && method === 'POST') {
      const restoreId = Wire.text(body, 'restore_batch_id').trim();
      if (restoreId) {
        const prior = this.demoConversationSwitchBatches.get(restoreId);
        if (!prior) throw new HttpFailure(404, 'batch_not_found');
        return demoRecord(['batch_id', 'restore_of', 'settled', 'items'], ['batch-restore-' + (++this.counter), restoreId, true, cloneRecords(Wire.rows(prior, 'items'))]);
      }
      const ids = this.bodyStringArray(body, 'conversation_ids');
      if (!ids.length) throw new HttpFailure(400, 'demo_invalid_input');
      const sourceMachine = Wire.text(body, 'machine_id', DEMO_MACHINE).trim() || DEMO_MACHINE;
      const targetMachine = Wire.text(body, 'target_machine_id', sourceMachine).trim() || sourceMachine;
      const preview = Wire.bool(body, 'preview', false);
      const launcher = Wire.text(body, 'launcher').trim();
      const items: DemoRecord[] = [];
      for (const cid of ids) {
        const conv = this.conversationsData.find((c: DemoRecord) => (Wire.text(c, 'session_id') || Wire.text(c, 'id')) === cid);
        if (!conv) {
          items.push(demoRecord(
            ['machine', 'conversation_id', 'expected_epoch', 'before', 'target', 'outcome', 'phase', 'reason', 'code'],
            [
              sourceMachine, cid, 1,
              demoRecord(['machine', 'launcher'], [sourceMachine, '']),
              demoRecord(['machine', 'launcher'], [targetMachine, launcher]),
              'refused', 'rejected', 'conversation not found', 'not_found'
            ]
          ));
          continue;
        }
        const beforeLauncher = Wire.text(conv, 'launcher', 'claude');
        const beforeMachine = Wire.text(conv, 'machine_id', sourceMachine);
        if (!preview) {
          conv['machine_id'] = targetMachine;
          if (launcher) conv['launcher'] = launcher;
        }
        items.push(demoRecord(
          ['machine', 'conversation_id', 'expected_epoch', 'before', 'target', 'outcome', 'phase'],
          [
            beforeMachine, cid, this.demoConversationEpochs.get(cid) || 1,
            demoRecord(['machine', 'launcher'], [beforeMachine, beforeLauncher]),
            demoRecord(['machine', 'launcher'], [targetMachine, launcher || beforeLauncher]),
            preview ? 'ready' : 'switched',
            preview ? '' : 'active'
          ]
        ));
      }
      const batchId = 'demo-switch-batch-' + (++this.counter);
      const report = demoRecord(['batch_id', 'preview', 'settled', 'items'], [batchId, preview, !preview, items]);
      if (!preview) this.demoConversationSwitchBatches.set(batchId, cloneRecord(report));
      return report;
    }
    if (parts.length === 2 && parts[1] === 'notifications' && method === 'GET') {
      const limitRaw = Number(query['limit'] || '150');
      const limit = Number.isFinite(limitRaw) && limitRaw > 0 ? Math.min(500, Math.floor(limitRaw)) : 150;
      return demoRecord(['notifications'], [cloneRecords(this.assistantNotificationsData.slice(0, limit))]);
    }
    if (parts.length === 4 && parts[1] === 'notifications' && parts[3] === 'ack' && method === 'POST') {
      const targetId = parts[2];
      const existing = this.assistantNotificationsData.find((n: DemoRecord) => Wire.text(n, 'id') === targetId);
      if (!existing) throw new HttpFailure(404, 'notification_not_found');
      const nextState = Wire.text(body, 'state');
      if (nextState !== 'handled' && nextState !== 'unhandled') throw new HttpFailure(400, 'demo_invalid_input');
      const updated = cloneRecord(existing);
      updated['ack'] = nextState === 'handled'
        ? demoRecord(['state', 'at'], ['handled', new Date().toISOString()])
        : demoRecord(['state'], ['unhandled']);
      this.assistantNotificationsData = this.assistantNotificationsData.map((n: DemoRecord) =>
        Wire.text(n, 'id') === targetId ? updated : n
      );
      return demoRecord(['notification'], [cloneRecord(updated)]);
    }
    if (parts.length >= 2 && parts[1] === 'memory') {
      return this.demoMemoryRoute(parts, query, method, body);
    }
    if (parts.length >= 2 && parts[1] === 'urgent-call') {
      return this.demoUrgentCallRoute(parts, method, body);
    }
    if (parts.length >= 2 && parts[1] === 'calls') {
      return this.demoUrgentCallsDataRoute(parts, query, method, body);
    }
    if (parts.length >= 2 && parts[1] === 'live-calls') {
      return this.demoLiveCallsRoute(parts, method);
    }
    if (parts.length >= 2 && parts[1] === 'tasks') {
      return this.demoScheduledTasksRoute(parts, query, method, body);
    }
    if (parts.length === 2 && parts[1] === 'runs' && method === 'GET') {
      return demoRecord(['runs'], [cloneRecords(this.demoScheduleRunsData)]);
    }
    if (parts.length === 2 && parts[1] === 'tracks') {
      if (method === 'GET') {
        return demoRecord(['tracks'], [cloneRecords(this.tracksData)]);
      }
      if (method === 'POST') {
        const slug = Wire.text(body, 'slug').trim();
        const title = nonEmpty(Wire.text(body, 'title'), 80);
        const kind = Wire.text(body, 'kind', 'space').trim() || 'space';
        const icon = Wire.text(body, 'icon', 'layers').trim() || 'layers';
        const description = Wire.text(body, 'description').trim();
        if (!demoValidSpaceSlug(slug)) throw new HttpFailure(400, 'demo_invalid_input');
        if (this.tracksData.some((t: DemoRecord) => Wire.text(t, 'slug') === slug)) throw new HttpFailure(409, 'track_exists');
        const cats = this.bodyStringArray(body, 'default_categories');
        const created = demoRecord(
          ['slug', 'kind', 'title', 'icon', 'description', 'default_categories', 'template', 'config', 'builtin', 'archived', 'revision'],
          [slug, kind, title, icon, description, cats, '', demoRecord(['schema', 'default_categories', 'sidebar'], [1, cats, demoRecord(['group', 'order', 'icon'], ['spaces', this.tracksData.length + 1, icon])]), false, false, 1]
        );
        this.tracksData.push(created);
        this.spaceMds.set(slug, demoRecord(
          ['content', 'digest', 'state'],
          ['# ' + title + '\n\n' + (description || '') + '\n\n<!-- persona:managed:state:begin -->\nNew space created.\n<!-- persona:managed:state:end -->\n', 'demo-space-md-' + slug + '-1', 'New space created.']
        ));
        return cloneRecord(created);
      }
    }
    if (parts.length === 3 && parts[1] === 'tracks' && method === 'PUT') {
      const slug = parts[2];
      const existing = this.tracksData.find((t: DemoRecord) => Wire.text(t, 'slug') === slug);
      if (!existing) throw new HttpFailure(404, 'track_not_found');
      if (Wire.bool(existing, 'builtin')) throw new HttpFailure(400, 'builtin_track');
      if (Wire.number(body, 'revision', -1) !== Wire.number(existing, 'revision', 0)) throw new HttpFailure(409, 'track_revision');
      if (Wire.has(body, 'archived')) existing['archived'] = Wire.bool(body, 'archived');
      if (Wire.has(body, 'title')) existing['title'] = nonEmpty(Wire.text(body, 'title'), 80);
      if (Wire.has(body, 'description')) existing['description'] = Wire.text(body, 'description').trim();
      if (Wire.has(body, 'icon')) existing['icon'] = Wire.text(body, 'icon').trim() || 'layers';
      existing['revision'] = Wire.number(existing, 'revision', 0) + 1;
      return cloneRecord(existing);
    }
    if (parts.length === 2 && parts[1] === 'track-kinds' && method === 'GET') {
      return demoRecord(['kinds'], [cloneRecords(this.trackKindsData)]);
    }
    if (parts.length === 4 && parts[1] === 'tracks' && parts[3] === 'space-md') {
      const slug = parts[2];
      const md = this.spaceMds.get(slug);
      if (!md) throw new HttpFailure(404, 'space_md_missing');
      if (method === 'GET') return cloneRecord(md);
      if (method === 'PUT') {
        const baseDigest = Wire.text(body, 'base_digest');
        const nextContent = Wire.text(body, 'content');
        if (baseDigest !== Wire.text(md, 'digest')) throw new HttpFailure(409, 'space_md_stale');
        if (!demoSameManagedBlocks(Wire.text(md, 'content'), nextContent)) throw new HttpFailure(400, 'space_md_managed');
        const nextMd = demoRecord(
          ['content', 'digest', 'state'],
          [nextContent, 'demo-space-md-' + slug + '-' + (++this.counter), Wire.text(md, 'state')]
        );
        this.spaceMds.set(slug, nextMd);
        return cloneRecord(nextMd);
      }
    }
    if (parts.length === 3 && parts[1] === 'directions' && parts[2] === 'tree' && method === 'GET') {
      return demoRecord(['directions'], [cloneRecords(this.directionsData)]);
    }
    if (parts.length === 3 && parts[1] === 'directions' && method === 'GET') {
      const dir = this.directionsData.find((d: DemoRecord) => Wire.text(d, 'id') === parts[2]);
      if (!dir) throw new HttpFailure(404, 'direction_not_found');
      return demoRecord(
        ['id', 'name', 'ended_at', 'sessions', 'sessions_unavailable'],
        [Wire.text(dir, 'id'), Wire.text(dir, 'name'), '', cloneRecords(Wire.rows(dir, 'sessions')), false]
      );
    }
    if (parts.length === 2 && parts[1] === 'standing-authorizations' && method === 'GET') {
      return demoRecord(['revision', 'authorizations'], [this.standingRevision, cloneRecords(this.standingData)]);
    }
    if (parts.length === 3 && parts[1] === 'standing-authorizations' && method === 'DELETE') {
      const targetId = parts[2];
      const exists = this.standingData.some((item: DemoRecord) => Wire.text(item, 'id') === targetId);
      if (exists) {
        this.standingData = this.standingData.filter((item: DemoRecord) => Wire.text(item, 'id') !== targetId);
        this.standingRevision++;
      }
      return demoRecord(['ok', 'revision'], [true, this.standingRevision]);
    }
    if (parts.length >= 2 && parts[1] === 'watches') {
      return this.demoWatchesRoute(parts, query, method, extraHeaders);
    }
    if (parts.length === 2 && parts[1] === 'search' && method === 'GET') {
      return this.searchAssistantConversations(query);
    }
    if (parts.length === 4 && parts[1] === 'directions' && (parts[3] === 'make' || parts[3] === 'end') && method === 'POST') {
      const id = parts[2];
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === id);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      if (Wire.bool(conv, 'main')) throw new HttpFailure(400, 'cannot_pin_main');
      const next = this.leaderIds.filter((entry: string) => entry !== id);
      if (parts[3] === 'make') {
        next.push(id);
        this.pinnedConversationsData = this.pinnedConversationsData.filter((entry: DemoRecord) => Wire.text(entry, 'conversation_id') !== id);
      }
      this.leaderIds = next;
      return demoRecord(['ok', 'leaders'], [true, this.leaderIds.slice()]);
    }
    if (parts.length === 4 && parts[1] === 'directions' && parts[3] === 'end-and-pin' && method === 'POST') {
      const id = parts[2];
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === id);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      if (Wire.bool(conv, 'main')) throw new HttpFailure(409, 'conversation_role_conflict');
      if (Wire.bool(conv, 'archived')) throw new HttpFailure(409, 'conversation_archived');
      const alreadyPinned = this.pinnedConversationsData.some((entry: DemoRecord) => Wire.text(entry, 'conversation_id') === id);
      const isLead = this.leaderIds.includes(id);
      if (!isLead && alreadyPinned) {
        return demoRecord(['conversation_id', 'ended', 'pinned', 'changed'], [id, false, true, false]);
      }
      if (!isLead) throw new HttpFailure(409, 'not_a_direction');
      if (!alreadyPinned && this.pinnedConversationsData.length >= 50) throw new HttpFailure(409, 'conversation_pin_limit');
      this.leaderIds = this.leaderIds.filter((entry: string) => entry !== id);
      if (!alreadyPinned) {
        this.pinnedConversationsData = [
          demoRecord(['conversation_id', 'machine_id'], [id, Wire.text(conv, 'machine_id', DEMO_MACHINE)]),
          ...this.pinnedConversationsData
        ];
      }
      return demoRecord(['conversation_id', 'ended', 'pinned', 'changed'], [id, true, true, true]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'pin' && (method === 'POST' || method === 'DELETE')) {
      const id = parts[2];
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === id);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      if (method === 'DELETE') {
        const before = this.pinnedConversationsData.length;
        this.pinnedConversationsData = this.pinnedConversationsData.filter((entry: DemoRecord) => Wire.text(entry, 'conversation_id') !== id);
        return demoRecord(['conversation_id', 'pinned', 'changed'], [id, false, this.pinnedConversationsData.length !== before]);
      }
      if (Wire.bool(conv, 'main') || this.leaderIds.includes(id) || Wire.text(conv, 'origin').trim() === 'aside') {
        throw new HttpFailure(409, 'conversation_role_conflict');
      }
      if (Wire.bool(conv, 'archived')) throw new HttpFailure(409, 'conversation_archived');
      if (this.pinnedConversationsData.some((entry: DemoRecord) => Wire.text(entry, 'conversation_id') === id)) {
        return demoRecord(['conversation_id', 'pinned', 'changed'], [id, true, false]);
      }
      if (this.pinnedConversationsData.length >= 50) throw new HttpFailure(409, 'conversation_pin_limit');
      this.pinnedConversationsData = [
        demoRecord(['conversation_id', 'machine_id'], [id, Wire.text(conv, 'machine_id', DEMO_MACHINE)]),
        ...this.pinnedConversationsData
      ];
      return demoRecord(['conversation_id', 'pinned', 'changed'], [id, true, true]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'always' && method === 'GET') {
      const id = parts[2];
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === id);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      return demoRecord(['grants'], [cloneRecords(this.alwaysGrantsByConversation.get(id) || [])]);
    }
    if (parts.length === 5 && parts[1] === 'conversations' && parts[3] === 'always' && method === 'DELETE') {
      const id = parts[2], keyHash = parts[4];
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === id);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      const current = this.alwaysGrantsByConversation.get(id) || [];
      this.alwaysGrantsByConversation.set(id, current.filter((item: DemoRecord) => Wire.text(item, 'key_hash') !== keyHash));
      return demoRecord(['ok', 'restart_required'], [true, false]);
    }
    if (parts.length === 2 && parts[1] === 'conversations' && method === 'POST') {
      if (Wire.bool(body, 'main')) {
        const main = this.conversationsData.find((item: DemoRecord) => Wire.bool(item, 'main'));
        if (!main) throw new HttpFailure(404, 'demo_chat_not_found');
        return demoRecord(['session'], [cloneRecord(main)]);
      }
      this.ensureRoom(this.conversationsData);
      const id = 'demo-conversation-' + (++this.counter);
      const mode=Wire.text(body,'permission_mode',this.defaultChatPermission);
      if (!['default','acceptEdits','plan','auto','bypassPermissions'].includes(mode)) throw new HttpFailure(400,'demo_invalid_input');
      const spaceSlug = Wire.text(body, 'space').trim();
      const promptText = Wire.text(body, 'prompt').trim();
      const targetMachine = Wire.text(body, 'machine_id').trim() || DEMO_MACHINE;
      const convCaps = demoRecord(['read', 'send', 'rewind', 'edit_in_place', 'rewind_code'], [true, true, true, true, false]);
      const title = promptText ? promptText.slice(0, 60) : 'New conversation';
      const conversation = demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'space', 'archived', 'can_fork', 'assistant', 'capabilities', 'permission_mode', 'updated_at', 'last_text'],
        [id, id, targetMachine, DEMO_MANAGER, title, false, 'recent', spaceSlug, false, true, true, convCaps, mode, new Date().toISOString(), promptText]);
      this.conversationsData.push(conversation);
      if (promptText) {
        this.transcripts.set(this.transcriptKey(targetMachine, id), [
          this.item('user', promptText),
          this.item('assistant', spaceSlug
            ? 'Started a local demo conversation inside space `' + spaceSlug + '`.'
            : 'Received in the local demo. No message was sent to a real agent or service.')
        ]);
      } else {
        this.transcripts.set(this.transcriptKey(targetMachine, id), []);
      }
      return demoRecord(['session'], [cloneRecord(conversation)]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && (parts[3] === 'archive' || parts[3] === 'unarchive') && method === 'POST') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      if (Wire.bool(conv, 'main')) throw new HttpFailure(400, 'cannot_archive_main');
      const archived = parts[3] === 'archive';
      conv['archived'] = archived;
      if (archived) {
        this.leaderIds = this.leaderIds.filter((entry: string) => entry !== parts[2]);
        this.pinnedConversationsData = this.pinnedConversationsData.filter((entry: DemoRecord) => Wire.text(entry, 'conversation_id') !== parts[2]);
      }
      conv['updated_at'] = '2026-11-27T09:10:00Z';
      return demoRecord(['ok', 'archived'], [true, archived]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'topics') {
      const convId = parts[2];
      if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'conversation_topics_not_found');
      return this.demoTopicsRead(convId, method);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'categories') {
      const convId = parts[2];
      if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'demo_chat_not_found');
      const defaults = ['health', 'finance', 'emotion'];
      const floor = ['health'];
      const current = this.demoConversationCategoriesData.get(convId) || defaults.slice();
      const formatReply = (active: string[]): DemoRecord => demoRecord(
        ['categories', 'floor', 'removed'],
        [active.slice(), floor.slice(), defaults.filter((c: string) => !active.includes(c))]
      );
      if (method === 'GET') {
        return formatReply(current);
      }
      if (method === 'PUT') {
        const add = this.bodyStringArray(body, 'add').map((c: string) => c.toLowerCase());
        const remove = this.bodyStringArray(body, 'remove').map((c: string) => c.toLowerCase());
        if (add.some((c: string) => !DEMO_INFO_CATEGORIES.includes(c)) ||
          remove.some((c: string) => !DEMO_INFO_CATEGORIES.includes(c))) {
          throw new HttpFailure(400, 'unknown_category');
        }
        if (remove.some((c: string) => floor.includes(c))) {
          throw new HttpFailure(409, 'category_floor_locked');
        }
        let next = current.slice();
        for (const c of add) {
          if (!next.includes(c)) next.push(c);
        }
        next = next.filter((c: string) => floor.includes(c) || !remove.includes(c));
        this.demoConversationCategoriesData.set(convId, next);
        return formatReply(next);
      }
      throw new HttpFailure(405, 'method_not_allowed');
    }
    if (parts.length === 2 && parts[1] === 'extension-trust' && method === 'GET') {
      const items: DemoRecord[] = [];
      this.demoExtensionTrustData.forEach((v: DemoRecord) => items.push(cloneRecord(v)));
      return demoRecord(['items', 'default_revision', 'supports_grant_patch'], [items, 'trust-rev-default-1', true]);
    }
    if (parts.length === 3 && parts[1] === 'extension-trust') {
      const extId = parts[2];
      const existing = this.demoExtensionTrustData.get(extId) || demoRecord(['extension', 'trust', 'categories', 'revision'],
        [extId, 'third_party', [], 'trust-rev-0']);
      if (method === 'GET') return cloneRecord(existing);
      if (method === 'PUT') {
        const expected = Wire.text(body, 'expected_revision');
        const currentRev = Wire.text(existing, 'revision');
        if (expected && expected !== currentRev) {
          const payload = demoRecord(['code', 'error', 'current'], ['extension_trust_moved', 'Trust changed remotely', cloneRecord(existing)]);
          throw new HttpFailure(409, 'extension_trust_moved', false, false, '', '', '', '', '', JSON.stringify(payload));
        }
        const trustVal = Wire.text(body, 'trust', 'third_party');
        if (!['owner', 'third_party'].includes(trustVal)) throw new HttpFailure(400, 'demo_invalid_input');
        const cats = this.bodyStringArray(body, 'categories').map((c: string) => c.toLowerCase());
        if (cats.some((c: string) => !DEMO_INFO_CATEGORIES.includes(c))) throw new HttpFailure(400, 'unknown_category');
        const next = demoRecord(['extension', 'trust', 'categories', 'revision'],
          [extId, trustVal, cats, 'trust-rev-' + (++this.counter)]);
        this.demoExtensionTrustData.set(extId, next);
        return cloneRecord(next);
      }
      if (method === 'PATCH') {
        const category = Wire.text(body, 'category').trim().toLowerCase();
        const action = Wire.text(body, 'action');
        if (!category || !DEMO_INFO_CATEGORIES.includes(category) || !['grant', 'revoke'].includes(action)) {
          throw new HttpFailure(400, 'demo_invalid_input');
        }
        const currentCats = Wire.strings(existing, 'categories').slice();
        const nextCats = action === 'grant'
          ? (currentCats.includes(category) ? currentCats : currentCats.concat([category]))
          : currentCats.filter((c: string) => c !== category);
        const next = demoRecord(['extension', 'trust', 'categories', 'revision'],
          [extId, Wire.text(existing, 'trust', 'third_party'), nextCats, 'trust-rev-' + (++this.counter)]);
        this.demoExtensionTrustData.set(extId, next);
        return cloneRecord(next);
      }
    }
    if (parts.length === 5 && parts[1] === 'conversations' && parts[3] === 'topics' && parts[4] === 'refresh' && method === 'POST') {
      const convId = parts[2];
      if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'conversation_topics_not_found');
      const board = this.conversationTopicsData.get(convId);
      if (board) {
        board['freshness'] = 'fresh';
        board['updated_at'] = new Date().toISOString();
      }
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 5 && parts[1] === 'conversations' && parts[3] === 'topics' && parts[4] === 'items' && method === 'POST') {
      return this.demoAddTopic(parts[2], body);
    }
    if (parts.length === 6 && parts[1] === 'conversations' && parts[3] === 'topics' && parts[4] === 'items' && method === 'PATCH') {
      return this.demoPatchTopic(parts[2], parts[5], body);
    }
    if (parts.length === 6 && parts[1] === 'conversations' && parts[4] === 'branches' && method === 'GET') {
      const machine = parts[2], convId = parts[3], branchId = parts[5];
      if (!this.findChat(machine, convId)) throw new HttpFailure(404, 'branch_unavailable');
      const branch = this.demoBranches.get(branchId);
      if (!branch) throw new HttpFailure(404, 'branch_unavailable');
      return cloneRecord(branch);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'feed' && method === 'GET') {
      if (!this.findChat(DEMO_MACHINE, parts[2])) throw new HttpFailure(404, 'demo_chat_not_found');
      if (parts[2] === this.mainId) {
        const emptyItems: DemoRecord[] = [];
        const emptyPlans: DemoRecord = {};
        const taskCards: DemoRecord[] = [
          demoRecord(['id', 'todo_id', 'state', 'at'], ['demo-card-release', 'demo-todo-release', 'needs_you', '2026-11-27T08:50:00Z']),
          demoRecord(['id', 'todo_id', 'state', 'at'], ['demo-card-docs', 'demo-todo-docs', 'working', '2026-11-27T08:55:00Z'])
        ];
        const viewActionsKeys: string[] = [];
        const viewActionsValues: Object[] = [];
        this.demoViewActions.forEach((record: DemoRecord, key: string) => {
          viewActionsKeys.push(key);
          viewActionsValues.push(cloneRecord(record));
        });
        const viewActionsObj = Wire.payload(viewActionsKeys, viewActionsValues);
        const emptyViews: DemoRecord = {};
        const viewBlocks: string[] = this.demoMainHtmlBlockKey ? [this.demoMainHtmlBlockKey] : [];
        const feedValues: Object[] = [emptyItems, emptyPlans, taskCards, emptyViews, viewActionsObj, viewBlocks];
        return demoRecord(
          ['items', 'plans', 'task_cards', 'views', 'view_actions', 'view_blocks'],
          feedValues
        );
      }
      return demoRecord(['items'], [[]]);
    }
    if (parts.length === 3 && parts[1] === 'turns' && method === 'GET') {
      const receipt = this.demoHandoffReceipts.get(parts[2]);
      if (!receipt) throw new HttpFailure(404, 'demo_turn_not_found');
      return cloneRecord(receipt);
    }
    if (parts.length === 2 && parts[1] === 'segments') {
      if (method === 'GET') {
        return demoRecord(['enabled', 'feature', 'routing'], [this.demoSegmentsEnabled, 'assistant_segments', true]);
      }
      if (method === 'PUT') {
        if (typeof body['enabled'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.demoSegmentsEnabled = body['enabled'] === true;
        return demoRecord(['enabled'], [this.demoSegmentsEnabled]);
      }
      throw new HttpFailure(405, 'demo_unsupported');
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'aside' && method === 'POST') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      const origin = Wire.text(conv, 'origin');
      if (Wire.bool(conv, 'archived') || Wire.bool(conv, 'deleted') || Wire.bool(conv, 'guest') ||
          Wire.text(conv, 'space') || Wire.bool(conv, 'supervisor') || Wire.bool(conv, 'meeting') ||
          ['inbox', DEMO_ASIDE_ORIGIN, 'task', 'meeting'].includes(origin) ||
          !demoAsideSupportedEngine(Wire.text(conv, 'agent'), Wire.text(conv, 'launcher'), Wire.text(conv, 'source_kind'))) {
        throw new HttpFailure(409, 'aside_unsupported');
      }
      const prompt = Wire.text(body, 'text').trim();
      if (!prompt) throw new HttpFailure(400, 'aside_text_required');
      if (Array.from(prompt).length > DEMO_SIDE_TEXT_MAX) throw new HttpFailure(400, 'aside_text_too_long');
      const newId = 'demo-aside-' + (++this.counter);
      const asideConv = demoRecord(
        ['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'origin', 'origin_ref', 'folded_under', 'folded_as', 'read_only', 'archived', 'assistant', 'capabilities', 'state', 'updated_at', 'last_text'],
        [newId, newId, DEMO_MACHINE, DEMO_MANAGER, prompt.slice(0, 60), false, 'aside', DEMO_ASIDE_ORIGIN, parts[2], parts[2], 'side', false, false, true, demoRecord(['read', 'send'], [true, true]), 'unread', new Date().toISOString(), 'Read-only side answer prepared locally.']
      );
      this.conversationsData.push(asideConv);
      const qItem = this.item('user', prompt, Wire.text(body, 'client_msg_id'));
      const aItem = this.item('assistant', 'Read-only side answer grounded in `' + Wire.text(conv, 'title', parts[2]) + '`:\n\n' + prompt);
      this.transcripts.set(this.transcriptKey(DEMO_MACHINE, newId), [qItem, aItem]);
      return demoRecord(['session_id'], [newId]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'model') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      if (method === 'PUT') {
        const lName = Wire.text(body, 'launcher').trim();
        if (!lName) throw new HttpFailure(400, 'demo_invalid_input');
        if (lName === 'unknown-launcher') throw new HttpFailure(409, 'launcher_missing');
        if (lName === 'other-kind') throw new HttpFailure(409, 'launcher_other_kind');
        if (lName === 'out-of-scope') throw new HttpFailure(409, 'launcher_out_of_scope');
        if (lName === 'own-service') throw new HttpFailure(409, 'launcher_own_service');
        const pick = demoRecord(['launcher'], [lName]);
        if (Wire.text(body, 'model')) pick['model'] = Wire.text(body, 'model');
        if (Wire.text(body, 'effort')) pick['effort'] = Wire.text(body, 'effort');
        if (Wire.text(body, 'runtime')) pick['runtime'] = Wire.text(body, 'runtime');
        if (Wire.text(body, 'channel')) pick['channel'] = Wire.text(body, 'channel');
        conv['model_pick'] = pick;
        conv['launcher'] = lName;
        if (Wire.text(body, 'model')) conv['model'] = Wire.text(body, 'model');
        if (Wire.text(body, 'effort')) conv['effort'] = Wire.text(body, 'effort');
        return demoRecord(['ok', 'model_pick'], [true, cloneRecord(pick)]);
      }
      if (method === 'DELETE') {
        conv['model_pick'] = Wire.parse('{"v":null}')['v'];
        return demoRecord(['ok'], [true]);
      }
      throw new HttpFailure(405, 'demo_unsupported');
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'segments' && method === 'GET') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      const epoch = this.demoConversationEpochs.get(parts[2]) || 1;
      return demoRecord(['enabled', 'epoch', 'supervision_required', 'blocked_input', 'direction_clear'], [this.demoSegmentsEnabled, epoch, false, Wire.parse('{"v":null}')['v'], true]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'switch' && method === 'POST') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      const allowedKeys = new Set(['operation_id', 'expected_epoch', 'source_machine_id', 'machine_id', 'launcher', 'runtime', 'channel', 'model', 'effort', 'permission_mode', 'config_dir', 'allow_offline_source']);
      for (const k of Object.keys(body)) {
        if (!allowedKeys.has(k)) throw new HttpFailure(400, 'unknown_field_' + k);
      }
      const opId = nonEmpty(Wire.text(body, 'operation_id'), 128);
      if (this.demoSwitchOperations.has(opId)) {
        const prior = this.demoSwitchOperations.get(opId)!;
        return demoRecord(['operation_id', 'phase'], [opId, Wire.text(prior, 'phase')]);
      }
      const currentEpoch = this.demoConversationEpochs.get(parts[2]) || 1;
      const expectedEpoch = Wire.number(body, 'expected_epoch', 0);
      if (expectedEpoch !== currentEpoch) throw new HttpFailure(409, 'epoch_mismatch');
      const targetLauncher = nonEmpty(Wire.text(body, 'launcher'), 128);
      if (!this.demoSegmentsEnabled) throw new HttpFailure(409, 'segments_disabled');
      const nextEpoch = currentEpoch + 1;
      this.demoConversationEpochs.set(parts[2], nextEpoch);
      const fromEngine = Wire.text(conv, 'agent', Wire.text(conv, 'launcher', 'codex'));
      const toEngine = targetLauncher === 'claude-team' ? 'claude' : targetLauncher;
      const targetMachine = Wire.text(body, 'machine_id').trim();
      if (targetMachine) conv['machine_id'] = targetMachine;
      conv['launcher'] = targetLauncher;
      conv['agent'] = toEngine;
      if (Wire.text(body, 'model')) conv['model'] = Wire.text(body, 'model');
      if (Wire.text(body, 'effort')) conv['effort'] = Wire.text(body, 'effort');
      conv['model_pick'] = demoRecord(['launcher', 'model'], [targetLauncher, Wire.text(body, 'model')]);
      const opRec = demoRecord(['operation_id', 'phase', 'expected_epoch', 'error', 'blocked_input'], [opId, 'active', expectedEpoch, '', Wire.parse('{"v":null}')['v']]);
      this.demoSwitchOperations.set(opId, opRec);
      const handoff = this.item('user', '<persona-context kind="engine-switch" from="' + fromEngine + '" to="' + toEngine + '" model="' + Wire.text(body, 'model') + '" resumed="0">\nSwitched assistant conversation runtime in local demo.\n</persona-context>\n\nContinuing in ' + targetLauncher + '.');
      const reply = this.item('assistant', 'Switched connection to `' + targetLauncher + '`.');
      if (Wire.text(body, 'model')) reply['model'] = Wire.text(body, 'model');
      this.appendTranscript(DEMO_MACHINE, parts[2], [handoff, reply]);
      return demoRecord(['operation_id', 'phase', 'epoch'], [opId, 'preparing', nextEpoch]);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'new-segment' && method === 'POST') {
      const conv = this.conversationsData.find((item: DemoRecord) => (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === parts[2]);
      if (!conv) throw new HttpFailure(404, 'demo_chat_not_found');
      const allowedKeys = new Set(['machine_id', 'operation_id', 'expected_epoch', 'carry']);
      for (const k of Object.keys(body)) {
        if (!allowedKeys.has(k)) throw new HttpFailure(400, 'unknown_field_' + k);
      }
      const opId = nonEmpty(Wire.text(body, 'operation_id'), 128);
      const machineId = Wire.text(body, 'machine_id').trim();
      const expectedMachine = (Wire.text(conv, 'machine_id') || DEMO_MACHINE).trim();
      if (!machineId || machineId !== expectedMachine) throw new HttpFailure(400, 'invalid_machine_id');
      const expectedEpoch = Wire.number(body, 'expected_epoch', 0);
      const carry = Wire.text(body, 'carry').trim();
      if (carry !== 'summary' && carry !== 'none') throw new HttpFailure(400, 'invalid_carry');
      if (!Number.isSafeInteger(expectedEpoch) || expectedEpoch < 1) throw new HttpFailure(400, 'invalid_epoch');
      if (this.demoSwitchOperations.has(opId)) {
        const prior = this.demoSwitchOperations.get(opId)!;
        if (Wire.text(prior, 'op_kind') !== 'new_segment' ||
          Wire.text(prior, 'conversation_id') !== parts[2] ||
          Wire.text(prior, 'machine_id') !== machineId ||
          Wire.number(prior, 'expected_epoch', 0) !== expectedEpoch ||
          Wire.text(prior, 'carry') !== carry) {
          throw new HttpFailure(409, 'operation_conflict');
        }
        return demoRecord(
          ['operation_id', 'phase', 'epoch'],
          [opId, Wire.text(prior, 'phase'), Wire.number(prior, 'next_epoch', expectedEpoch + 1)]
        );
      }
      const currentEpoch = this.demoConversationEpochs.get(parts[2]) || 1;
      if (expectedEpoch !== currentEpoch) throw new HttpFailure(409, 'epoch_mismatch');
      if (!this.demoSegmentsEnabled) throw new HttpFailure(409, 'segments_disabled');
      const nextEpoch = currentEpoch + 1;
      this.demoConversationEpochs.set(parts[2], nextEpoch);
      const opRec = demoRecord(
        ['operation_id', 'op_kind', 'conversation_id', 'machine_id', 'phase', 'expected_epoch', 'next_epoch', 'carry', 'error', 'blocked_input'],
        [opId, 'new_segment', parts[2], machineId, 'active', expectedEpoch, nextEpoch, carry, '', Wire.parse('{"v":null}')['v']]
      );
      this.demoSwitchOperations.set(opId, opRec);
      return demoRecord(['operation_id', 'phase', 'epoch'], [opId, 'active', nextEpoch]);
    }
    if (parts.length === 5 && parts[1] === 'conversations' && parts[3] === 'switch' && method === 'GET') {
      const opId = parts[4];
      const opRec = this.demoSwitchOperations.get(opId);
      if (!opRec) throw new HttpFailure(404, 'operation_not_found');
      return cloneRecord(opRec);
    }
    if (parts.length === 6 && parts[1] === 'conversations' && parts[3] === 'views' && parts[5] === 'html-actions' && method === 'POST') {
      return this.demoHandleHTMLAction(parts[2], parts[4], query, body);
    }
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'swarm' && method === 'GET') {
      return this.demoSwarmBoard(DEMO_MACHINE, parts[2], query, true);
    }
    if (parts.length === 6 && parts[1] === 'conversations' && parts[3] === 'views' && parts[5] === 'actions' && method === 'POST') {
      return this.demoHandleViewAction(parts[2], parts[4], query, body);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoHandleHTMLAction(convId: string, viewKey: string, query: Record<string, string>, body: DemoRecord): DemoRecord {
    const manager = query['manager'] || '';
    if (manager && manager !== DEMO_MANAGER) throw new HttpFailure(404, 'demo_chat_not_found');
    if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'demo_chat_not_found');
    if (!this.demoMainHtmlBlockKey || viewKey !== this.demoMainHtmlBlockKey) {
      throw new HttpFailure(404, 'assistant_view_unavailable');
    }
    if (!Wire.bool(body, 'confirmed')) throw new HttpFailure(400, 'bad_request');
    const expectedVersion = Wire.number(body, 'expected_version', 0);
    if (expectedVersion !== 1) throw new HttpFailure(409, 'view_changed');
    const componentKey = Wire.text(body, 'component_key');
    if (componentKey !== 'release_scorecard') throw new HttpFailure(400, 'bad_request');
    const kind = Wire.text(body, 'kind');
    if (kind === 'open') {
      const targetUrl = Wire.text(body, 'url');
      if (!targetUrl || (!targetUrl.startsWith('https://') && !targetUrl.startsWith('persona://'))) {
        throw new HttpFailure(400, 'bad_request');
      }
      return demoRecord(['open', 'version'], [targetUrl, 1]);
    }
    if (kind === 'reply') {
      const replyText = Wire.text(body, 'text').trim();
      const clientMsgId = Wire.text(body, 'client_msg_id');
      if (!replyText || !clientMsgId) throw new HttpFailure(400, 'bad_request');
      const existing = this.demoViewActions.get(viewKey);
      if (existing) {
        if (
          Wire.text(existing, 'kind') === 'html' &&
          Wire.text(existing, 'client_msg_id') === clientMsgId &&
          Wire.text(existing, 'text') === replyText &&
          Wire.text(existing, 'action') === componentKey
        ) {
          return demoRecord(['action'], [cloneRecord(existing)]);
        }
        throw new HttpFailure(409, 'already_answered');
      }
      const emptyValues: DemoRecord = {};
      const actionValues: Object[] = [
        viewKey, componentKey, Wire.text(body, 'page'), clientMsgId, emptyValues, 1, 'sent', 1, 'html', replyText
      ];
      const actionRecord = demoRecord(
        ['key', 'action', 'page', 'client_msg_id', 'values', 'revision', 'status', 'version', 'kind', 'text'],
        actionValues
      );
      this.demoViewActions.set(viewKey, actionRecord);
      this.appendTranscript(DEMO_MACHINE, convId, [
        this.item('user', replyText),
        this.item('assistant', 'Recorded card selection locally in the demo: "' + replyText + '".')
      ]);
      return demoRecord(['action'], [cloneRecord(actionRecord)]);
    }
    throw new HttpFailure(400, 'bad_request');
  }

  private demoHandleViewAction(convId: string, viewKey: string, query: Record<string, string>, body: DemoRecord): DemoRecord {
    const manager = query['manager'] || '';
    if (manager && manager !== DEMO_MANAGER) throw new HttpFailure(404, 'demo_chat_not_found');
    if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'demo_chat_not_found');
    if (!this.demoMainHtmlBlockKey || viewKey !== this.demoMainHtmlBlockKey) {
      throw new HttpFailure(404, 'assistant_view_unavailable');
    }
    const expectedVersion = Wire.number(body, 'expected_version', 1);
    if (expectedVersion !== 1) throw new HttpFailure(409, 'view_changed');
    const actionId = Wire.text(body, 'action');
    const clientMsgId = Wire.text(body, 'client_msg_id');
    if (!actionId || !clientMsgId) throw new HttpFailure(400, 'bad_request');
    const existing = this.demoViewActions.get(viewKey);
    if (existing) {
      if (Wire.text(existing, 'client_msg_id') === clientMsgId && Wire.text(existing, 'action') === actionId) {
        return demoRecord(['action'], [cloneRecord(existing)]);
      }
      throw new HttpFailure(409, 'already_answered');
    }
    const values = Wire.object(body, 'values');
    const actionRecord = demoRecord(
      ['key', 'action', 'page', 'client_msg_id', 'values', 'revision', 'status', 'version', 'kind'],
      [viewKey, actionId, Wire.text(body, 'page'), clientMsgId, cloneRecord(values), 1, 'sent', 1, 'action']
    );
    this.demoViewActions.set(viewKey, actionRecord);
    return demoRecord(['action'], [cloneRecord(actionRecord)]);
  }

  private demoMemoryRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 3 && parts[2] === 'dreams' && method === 'GET') {
      return cloneRecord(this.demoMemoryDreamsData);
    }
    if (parts.length === 5 && parts[2] === 'dreams' && parts[4] === 'undo' && method === 'POST') {
      const targetId = parts[3];
      const historyRows = Wire.rows(this.demoMemoryDreamsData, 'history');
      const match = historyRows.find((r: DemoRecord) => Wire.text(r, 'id') === targetId);
      if (!match) throw new HttpFailure(404, 'memory_dream_not_found');
      const change = Wire.object(match, 'change');
      if (Wire.text(change, 'undo') !== 'available') {
        throw new HttpFailure(409, 'memory_dream_undo_conflict');
      }
      change['undo'] = 'undone';
      const lastObj = Wire.object(this.demoMemoryDreamsData, 'last');
      if (Wire.text(lastObj, 'id') === targetId) {
        const lastChange = Wire.object(lastObj, 'change');
        lastChange['undo'] = 'undone';
      }
      return cloneRecord(this.demoMemoryDreamsData);
    }
    if (parts.length === 2 && method === 'GET') {
      const cards = query['view'] === 'cards';
      const files = this.memoryFilesData.map((item: DemoRecord): DemoRecord =>
        cards ? cloneRecord(item) : omitFields(item, ['card'])
      );
      return demoRecord(['files'], [files]);
    }
    if (parts.length !== 3) throw new HttpFailure(404, 'demo_unsupported');
    const name = parts[2];
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\.md$/.test(name)) {
      throw new HttpFailure(400, 'demo_invalid_input');
    }
    const nowIso = new Date().toISOString();
    if (method === 'PUT') {
      if (typeof body['content'] !== 'string') throw new HttpFailure(400, 'demo_invalid_input');
      const content = textWithin(Wire.text(body, 'content'), MAX_TEXT_BYTES);
      const existing = this.memoryFilesData.find((f: DemoRecord) => Wire.text(f, 'name') === name);
      if (existing) {
        existing['content'] = content;
        existing['updated_at'] = nowIso;
        if (name !== 'MEMORY.md') {
          const prevCard = Wire.object(existing, 'card');
          existing['card'] = demoRecord(
            ['title', 'category', 'description', 'body', 'revision', 'edit_metadata'],
            [
              Wire.text(prevCard, 'title', name.replace(/\.md$/, '').replace(/[-_]+/g, ' ')),
              Wire.text(prevCard, 'category'),
              Wire.text(prevCard, 'description'),
              content.trim(),
              'demo-mem-rev-' + String(++this.memoryCardSeq),
              name !== 'dreaming.md'
            ]
          );
        }
      } else {
        const stem = name.replace(/\.md$/, '').replace(/[-_]+/g, ' ');
        const created = demoRecord(['name', 'content', 'updated_at'], [name, content, nowIso]);
        if (name !== 'MEMORY.md') {
          created['card'] = demoRecord(
            ['title', 'category', 'description', 'body', 'revision', 'edit_metadata'],
            [stem, '', '', content.trim(), 'demo-mem-rev-' + String(++this.memoryCardSeq), true]
          );
        }
        this.memoryFilesData.push(created);
      }
      return demoRecord(['ok'], [true]);
    }
    if (method === 'PATCH') {
      if (name === 'MEMORY.md') throw new HttpFailure(400, 'memory_edit_invalid');
      const existing = this.memoryFilesData.find((f: DemoRecord) => Wire.text(f, 'name') === name);
      if (!existing) throw new HttpFailure(404, 'not_found');
      const card = Wire.object(existing, 'card');
      const revision = Wire.text(body, 'revision').trim();
      if (!revision) throw new HttpFailure(400, 'memory_edit_invalid');
      if (revision !== Wire.text(card, 'revision')) throw new HttpFailure(409, 'memory_edit_conflict');
      const editMeta = Wire.bool(card, 'edit_metadata');
      let title = Wire.text(card, 'title');
      let category = Wire.text(card, 'category');
      let nextBody = Wire.text(card, 'body');
      if (Wire.has(body, 'title')) {
        if (!editMeta || typeof body['title'] !== 'string' || !Wire.text(body, 'title').trim()) {
          throw new HttpFailure(400, 'memory_edit_invalid');
        }
        title = Wire.text(body, 'title').trim();
      }
      if (Wire.has(body, 'category')) {
        if (!editMeta || typeof body['category'] !== 'string') throw new HttpFailure(400, 'memory_edit_invalid');
        category = Wire.text(body, 'category').trim();
      }
      if (Wire.has(body, 'body')) {
        if (typeof body['body'] !== 'string') throw new HttpFailure(400, 'memory_edit_invalid');
        nextBody = textWithin(Wire.text(body, 'body'), MAX_TEXT_BYTES);
      }
      const nextRev = 'demo-mem-rev-' + String(++this.memoryCardSeq);
      existing['card'] = demoRecord(
        ['title', 'category', 'description', 'body', 'revision', 'edit_metadata'],
        [title, category, Wire.text(card, 'description'), nextBody, nextRev, editMeta]
      );
      existing['content'] = '---\ntitle: ' + title + (category ? '\ntype: ' + category : '') + '\n---\n\n' + nextBody + '\n';
      existing['updated_at'] = nowIso;
      return cloneRecord(existing);
    }
    if (method === 'DELETE') {
      if (name === 'MEMORY.md') throw new HttpFailure(400, 'demo_invalid_input');
      const idx = this.memoryFilesData.findIndex((f: DemoRecord) => Wire.text(f, 'name') === name);
      if (idx < 0) throw new HttpFailure(404, 'not_found');
      this.memoryFilesData = this.memoryFilesData.filter((_: DemoRecord, i: number) => i !== idx);
      return demoRecord(['ok'], [true]);
    }
    throw new HttpFailure(405, 'demo_unsupported');
  }

  private demoUrgentCallRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    const builtins = ['money_loss', 'harm', 'agent_disaster'];
    if (parts.length === 3 && parts[2] === 'test' && method === 'POST') {
      const id = 'demo-urgent-test-' + (++this.counter);
      const nowIso = new Date().toISOString();
      const call = demoRecord(
        ['id', 'title', 'body', 'why', 'happening', 'machine_id', 'conversation_id', 'interaction_id',
          'state', 'attempt', 'created_at', 'seconds', 'outcome', 'transcript', 'rang_at'],
        [id, 'Test Urgent Call', 'This is a test call from Persona to verify urgent call alerts and confirm read-back.',
          'test', 'Checking urgent call ringing and interactive voice/tap confirmation.',
          DEMO_MACHINE, this.mainId, '', 'ringing', 1, nowIso, 0, '', '', nowIso]
      );
      this.urgentCallsData.set(id, cloneRecord(call));
      return demoRecord(['call', 'devices', 'reason'], [call, 1, '']);
    }
    if (parts.length === 3 && parts[2] === 'undo-tighten' && method === 'POST') {
      const entryId = Wire.text(body, 'id').trim();
      const ruleId = Wire.text(body, 'rule_id').trim();
      let idx = -1;
      if (entryId) {
        idx = this.urgentCallAutoTightens.findIndex((t: DemoRecord) => Wire.text(t, 'id') === entryId);
      } else {
        for (let i = this.urgentCallAutoTightens.length - 1; i >= 0; i--) {
          if (!ruleId || Wire.text(this.urgentCallAutoTightens[i], 'rule_id') === ruleId) {
            idx = i;
            break;
          }
        }
      }
      if (idx < 0) throw new HttpFailure(404, 'urgent_call_not_found');
      const rec = this.urgentCallAutoTightens[idx];
      this.urgentCallAutoTightens.splice(idx, 1);
      const change = Wire.text(rec, 'change');
      const recRule = Wire.text(rec, 'rule_id');
      const triggersObj = Wire.object(this.urgentCallSettingsData, 'triggers');
      const oncallObj = Wire.object(triggersObj, 'oncall');
      if (change === 'severity_p0_only') {
        oncallObj['min_severity'] = Wire.text(rec, 'previous_min_severity') || 'P1';
      } else if (change === 'push_window_extended') {
        const prevWin = Wire.number(rec, 'previous_push_window_minutes', 3);
        oncallObj['push_window_minutes'] = prevWin >= 2 && prevWin <= 5 ? prevWin : 3;
      } else if (change === 'quiet_override_off') {
        this.urgentCallSettingsData['oncall_p0_break_quiet'] = true;
      } else if (change === 'trigger_disabled') {
        oncallObj['enabled'] = true;
      } else if (change === 'rule_disabled') {
        const curRules = Wire.rows(this.urgentCallSettingsData, 'rules');
        const foundRule = curRules.find((r: DemoRecord) => Wire.text(r, 'id') === recRule);
        if (foundRule) foundRule['disabled'] = false;
      }
      if (Object.keys(oncallObj).length > 0) triggersObj['oncall'] = oncallObj;
      this.urgentCallSettingsData['triggers'] = triggersObj;
      this.urgentCallSettingsData['auto_tightenings'] = this.urgentCallAutoTightens.map((t: DemoRecord) => cloneRecord(t));
      this.urgentCallFeedbackStreaks.delete(recRule);
      return demoRecord(
        ['settings', 'builtin', 'today', 'can_write', 'oncall_candidates'],
        [cloneRecord(this.urgentCallSettingsData), builtins, 0, true, this.urgentCallCandidates.map((c: DemoRecord) => cloneRecord(c))]
      );
    }
    if (parts.length !== 2) throw new HttpFailure(404, 'demo_unsupported');
    if (method === 'GET') {
      return demoRecord(
        ['settings', 'builtin', 'today', 'can_write', 'oncall_candidates'],
        [cloneRecord(this.urgentCallSettingsData), builtins, 0, true, this.urgentCallCandidates.map((c: DemoRecord) => cloneRecord(c))]
      );
    }
    if (method === 'PUT') {
      const cap = Wire.has(body, 'daily_cap') ? Number(body['daily_cap']) : 3;
      const retry = Wire.has(body, 'retry_minutes') ? Number(body['retry_minutes']) : 3;
      if (!Number.isInteger(cap) || cap < 1 || cap > 10 || !Number.isInteger(retry) || retry < 1 || retry > 30) {
        throw new HttpFailure(400, 'urgent_call_invalid');
      }
      const rawQuiet = body['quiet'];
      let quietVal: Object = Wire.parse('{"v":null}')['v'];
      if (rawQuiet !== undefined && rawQuiet !== null) {
        if (typeof rawQuiet !== 'object' || Array.isArray(rawQuiet)) throw new HttpFailure(400, 'urgent_call_invalid');
        const qRec = Wire.record(rawQuiet);
        const start = Wire.text(qRec, 'start').trim();
        const end = Wire.text(qRec, 'end').trim();
        const hhmm = /^([01]\d|2[0-3]):[0-5]\d$/;
        if (!hhmm.test(start) || !hhmm.test(end) || start === end) throw new HttpFailure(400, 'urgent_call_invalid');
        quietVal = demoRecord(['start', 'end'], [start, end]);
      }
      const rawRules = body['rules'];
      if (!Array.isArray(rawRules) || rawRules.length > 20) throw new HttpFailure(400, 'urgent_call_invalid');
      const seen = new Set<string>();
      const rules: DemoRecord[] = [];
      for (const item of rawRules as Object[]) {
        if (!item || typeof item !== 'object' || Array.isArray(item)) throw new HttpFailure(400, 'urgent_call_invalid');
        const rRec = Wire.record(item);
        const id = Wire.text(rRec, 'id').trim();
        const text = Wire.text(rRec, 'text').trim().replace(/\s+/g, ' ');
        const isBuiltin = builtins.includes(id);
        if (!id || id.length > 40 || seen.has(id) || Array.from(text).length > 200 || (!isBuiltin && !text)) {
          throw new HttpFailure(400, 'urgent_call_invalid');
        }
        seen.add(id);
        const row: DemoRecord = demoRecord(['id', 'builtin'], [id, isBuiltin]);
        if (text) row['text'] = text;
        if (rRec['disabled'] === true) row['disabled'] = true;
        rules.push(row);
      }
      const ringComputers = typeof body['ring_computers'] === 'boolean'
        ? body['ring_computers'] === true
        : Wire.bool(this.urgentCallSettingsData, 'ring_computers', true);
      const nextP0Break = typeof body['oncall_p0_break_quiet'] === 'boolean'
        ? body['oncall_p0_break_quiet'] === true
        : Wire.bool(this.urgentCallSettingsData, 'oncall_p0_break_quiet', false);
      let nextTriggers: DemoRecord = cloneRecord(Wire.object(this.urgentCallSettingsData, 'triggers'));
      if (body['triggers'] && typeof body['triggers'] === 'object' && !Array.isArray(body['triggers'])) {
        const inTriggers = Wire.record(body['triggers']);
        if (inTriggers['oncall'] && typeof inTriggers['oncall'] === 'object' && !Array.isArray(inTriggers['oncall'])) {
          const oncallIn = Wire.record(inTriggers['oncall']);
          const pushWin = Wire.has(oncallIn, 'push_window_minutes') ? Number(oncallIn['push_window_minutes']) : 3;
          const minSev = Wire.text(oncallIn, 'min_severity').trim().toUpperCase() || 'P1';
          if (!Number.isInteger(pushWin) || pushWin < 2 || pushWin > 5 || (minSev !== 'P0' && minSev !== 'P1')) {
            throw new HttpFailure(400, 'urgent_call_invalid');
          }
          const senders = Wire.strings(oncallIn, 'trusted_senders');
          const chats = Wire.strings(oncallIn, 'trusted_chats');
          if (senders.length > 32 || chats.length > 32 || senders.some((s: string) => s.startsWith('ou_'))) {
            throw new HttpFailure(400, 'urgent_call_invalid');
          }
          inTriggers['oncall'] = demoRecord(
            ['enabled', 'push_window_minutes', 'min_severity', 'trusted_senders', 'trusted_chats'],
            [oncallIn['enabled'] === true, pushWin, minSev, senders, chats]
          );
        }
        nextTriggers = inTriggers;
      }
      this.urgentCallSettingsData = demoRecord(
        ['enabled', 'rules', 'daily_cap', 'quiet', 'retry_minutes', 'ring_computers',
          'triggers', 'oncall_p0_break_quiet', 'auto_tightenings'],
        [body['enabled'] === true, rules, cap, quietVal, retry, ringComputers,
          nextTriggers, nextP0Break, this.urgentCallAutoTightens.map((t: DemoRecord) => cloneRecord(t))]
      );
      return demoRecord(
        ['settings', 'builtin', 'today', 'can_write', 'oncall_candidates'],
        [cloneRecord(this.urgentCallSettingsData), builtins, 0, true, this.urgentCallCandidates.map((c: DemoRecord) => cloneRecord(c))]
      );
    }
    throw new HttpFailure(405, 'demo_unsupported');
  }

  private seedDemoCallsAndWeeklyReviews(): void {
    this.urgentCallsData = new Map();
    const urgent1 = demoRecord(
      ['id', 'title', 'body', 'why', 'happening', 'machine_id', 'conversation_id', 'interaction_id',
        'state', 'attempt', 'created_at', 'seconds', 'outcome', 'transcript', 'rule', 'rang_at', 'context_packet'],
      [
        'call_demo_urgent_1',
        'Release v2.4 production approval',
        'ReleaseDesk finished all checks and needs your confirmation to approve the production plan.',
        'rule',
        'An agent plan is awaiting sign-off before tagging release v2.4.',
        DEMO_MACHINE,
        'demo-agent-review',
        'demo-plan-1',
        'ringing',
        1,
        new Date(Date.now() - 45000).toISOString(),
        0,
        '',
        '',
        demoRecord(['id', 'text'], ['agent_disaster', 'Call before major production deploys']),
        new Date(Date.now() - 40000).toISOString(),
        demoRecord(
          ['call_id', 'kind', 'purpose', 'rule_id', 'title', 'opening_line', 'severity', 'source_ref', 'fallback_after_ms'],
          [
            'call_demo_urgent_1',
            'urgent',
            'urgent',
            'agent_disaster',
            'Release v2.4 production approval',
            'ReleaseDesk finished checks and is waiting for your sign-off on release v2.4.',
            'P1',
            'plan:demo-plan-1',
            2000
          ]
        )
      ]
    );
    const reviewCall1 = demoRecord(
      ['id', 'title', 'body', 'why', 'happening', 'machine_id', 'conversation_id', 'interaction_id',
        'state', 'attempt', 'created_at', 'seconds', 'outcome', 'transcript', 'kind', 'review', 'max_seconds', 'rang_at'],
      [
        'call_demo_review_1',
        'Weekly Review Meeting',
        'Time for your Week 49 weekly review walkthrough.',
        'review',
        'Walking through Week 49 highlights, finished work, stuck items, and next week priorities.',
        DEMO_MACHINE,
        this.mainId,
        '',
        'ringing',
        1,
        '2026-12-04T11:00:00Z',
        0,
        '',
        '',
        'review',
        '2026-W49',
        600,
        '2026-12-04T11:00:01Z'
      ]
    );
    this.urgentCallsData.set('call_demo_urgent_1', urgent1);
    this.urgentCallsData.set('call_demo_review_1', reviewCall1);

    this.liveCallsData = [
      demoRecord(
        ['id', 'kind', 'device', 'machine_id', 'session_id', 'started_at', 'ending', 'here'],
        [
          'live-call-studio-mac',
          'voice',
          demoRecord(['id', 'name', 'kind'], ['dev-studio-mac', 'Studio Mac', 'web']),
          DEMO_MACHINE,
          'demo-agent-changelog',
          '2026-12-04T09:10:00Z',
          false,
          false
        ]
      )
    ];

    const emptyDayHours: number[] = [0, 0, 0, 0, 0, 0, 0, 0, 1, 3, 5, 4, 2, 1, 4, 6, 5, 3, 2, 1, 2, 1, 0, 0];
    const quietDayHours: number[] = [0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 2, 2, 1, 0, 2, 3, 2, 1, 0, 0, 1, 0, 0, 0];
    const w49Pages: DemoRecord[] = [
      demoRecord(
        ['kind', 'title', 'lead', 'measures', 'script'],
        [
          'summary',
          'Week 49 at a glance',
          'Strong delivery momentum across ReleaseDesk and HarmonyOS parity milestones.',
          [
            demoRecord(['label', 'value', 'unit'], ['Completed to-dos', 14, 'todos']),
            demoRecord(['label', 'value', 'unit'], ['Conversations with Persona', 68, 'messages'])
          ],
          'Welcome to your Week 49 review. You closed 14 to-dos and exchanged 68 messages with Persona across two main projects.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'items', 'script'],
        [
          'highlights',
          'Key highlights',
          'Three milestones stood out from your project timelines and digests.',
          [
            demoRecord(['text', 'detail', 'project'], ['Shipped Side Chats & Engine Switch', 'All 42 host suites green and verified on foldable split view.', 'ReleaseDesk']),
            demoRecord(['text', 'detail', 'project'], ['Aligned Liquid Glass touch targets', 'Unified 44vp minimum targets across slab and tablet.', 'Persona Harmony'])
          ],
          'Your top highlights this week were shipping Side Chats and Engine Switch with all 42 suites green, and unifying 44vp touch targets across HarmonyOS.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'items', 'more', 'script'],
        [
          'done',
          'Finished this week',
          'Key tasks wrapped up before Friday.',
          [
            demoRecord(['text', 'detail', 'project'], ['Finalize v2.4 release notes', 'Reviewed and synced to changelog', 'ReleaseDesk']),
            demoRecord(['text', 'detail', 'project'], ['Audit voice bar wire frames', 'Verified resend and timbre endpoints', 'Persona Harmony'])
          ],
          3,
          'You finished the v2.4 release notes and audited the voice bar wire protocol, plus three smaller follow-ups.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'items', 'script'],
        [
          'stuck',
          'Waiting or stuck',
          'Items that did not move over the past four days.',
          [
            demoRecord(['text', 'detail', 'project'], ['Production release sign-off', 'Waiting on final owner confirmation in Review release checks', 'ReleaseDesk'])
          ],
          'One item has been waiting: production release sign-off in Review release checks.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'measures', 'script'],
        [
          'effort',
          'Where the work went',
          'Effort split by project over the last seven days.',
          [
            demoRecord(['label', 'value', 'unit'], ['Persona Harmony', 42, 'messages']),
            demoRecord(['label', 'value', 'unit'], ['ReleaseDesk', 19, 'messages']),
            demoRecord(['label', 'value', 'unit'], ['Architecture Notes', 7, 'messages'])
          ],
          'Most of your effort went into Persona Harmony with 42 messages, followed by ReleaseDesk with 19.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'days', 'script'],
        [
          'rhythm',
          'Your weekly rhythm',
          'Peak focus blocks clustered between 10:00 and 17:00.',
          [
            demoRecord(['date', 'hours'], ['2026-11-30', emptyDayHours]),
            demoRecord(['date', 'hours'], ['2026-12-01', emptyDayHours]),
            demoRecord(['date', 'hours'], ['2026-12-02', quietDayHours]),
            demoRecord(['date', 'hours'], ['2026-12-03', emptyDayHours]),
            demoRecord(['date', 'hours'], ['2026-12-04', quietDayHours])
          ],
          'Your activity peaked between 10 AM and 5 PM, with lighter evenings.'
        ]
      ),
      demoRecord(
        ['kind', 'title', 'lead', 'items', 'script'],
        [
          'next',
          'First up next week',
          'Two clear starting points for Monday morning.',
          [
            demoRecord(['text', 'detail', 'project'], ['Tag and publish v2.4', 'Once sign-off is confirmed', 'ReleaseDesk']),
            demoRecord(['text', 'detail', 'project'], ['Run HarmonyOS emulator walkthrough', 'Verify VoIP fallback and weekly review slides', 'Persona Harmony'])
          ],
          'Next week starts with tagging release v2.4 and running the HarmonyOS emulator walkthrough.'
        ]
      )
    ];

    const w49 = demoRecord(
      ['id', 'state', 'from', 'to', 'version', 'title', 'updated_at', 'pages', 'sources', 'meeting'],
      [
        '2026-W49',
        'ready',
        '2026-11-28T00:00:00Z',
        '2026-12-05T00:00:00Z',
        1,
        'Week 49 Review',
        '2026-12-04T08:00:00Z',
        w49Pages,
        [
          demoRecord(['source', 'used', 'count'], ['todos', true, 14]),
          demoRecord(['source', 'used', 'count'], ['assistant', true, 68]),
          demoRecord(['source', 'used', 'count'], ['conversations', true, 5]),
          demoRecord(['source', 'used', 'count'], ['agents', true, 4]),
          demoRecord(['source', 'used', 'count'], ['chats', true, 12]),
          demoRecord(['source', 'used', 'count'], ['knowledge', true, 6])
        ],
        demoRecord(
          ['state', 'slots', 'minutes'],
          [
            'offered',
            ['2026-12-05T10:00:00Z', '2026-12-05T14:30:00Z', '2026-12-06T11:00:00Z'],
            15
          ]
        )
      ]
    );
    const w48 = demoRecord(
      ['id', 'state', 'from', 'to', 'version', 'title', 'updated_at', 'pages', 'sources', 'meeting'],
      [
        '2026-W48',
        'ready',
        '2026-11-21T00:00:00Z',
        '2026-11-28T00:00:00Z',
        1,
        'Week 48 Review',
        '2026-11-27T20:00:00Z',
        [
          demoRecord(['kind', 'title', 'lead', 'script'], [
            'summary', 'Week 48 Summary', 'Completed 11 to-dos across foundation architecture and sync.',
            'In Week 48 you completed 11 to-dos focused on foundation architecture.'
          ])
        ],
        [demoRecord(['source', 'used', 'count'], ['todos', true, 11])],
        demoRecord(['state', 'at', 'todo_id', 'minutes', 'call'], ['booked', '2026-11-28T10:00:00Z', 'demo-todo-review-w48', 15, 'ended'])
      ]
    );

    this.weeklyReviewsData = new Map();
    this.weeklyReviewsData.set('2026-W49', w49);
    this.weeklyReviewsData.set('2026-W48', w48);
    this.weeklyReviewOrder = ['2026-W49', '2026-W48'];
    this.weeklyReviewSettingsData = demoRecord(
      ['enabled', 'weekday', 'time', 'sources', 'call'],
      [
        true,
        7,
        '20:00',
        demoRecord(['todos', 'assistant', 'conversations', 'agents', 'chats', 'knowledge'], [true, true, true, true, true, true]),
        'ring'
      ]
    );
  }

  private demoUrgentCallsDataRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    // GET /api/v1/assistant/calls?conversation={sid}
    if (parts.length === 2 && method === 'GET') {
      const conv = (query['conversation'] || '').trim();
      if (!conv) throw new HttpFailure(400, 'urgent_call_invalid');
      const matched: DemoRecord[] = [];
      this.urgentCallsData.forEach((call: DemoRecord) => {
        if (Wire.text(call, 'conversation_id') === conv && Wire.text(call, 'why') !== 'test') {
          const item = cloneRecord(call);
          const cid = Wire.text(item, 'id');
          if (this.urgentCallFeedbacks.has(cid)) {
            item['feedback'] = this.urgentCallFeedbacks.get(cid)!;
          }
          if (Wire.text(item, 'state') === 'ended') {
            item['feedback_prompted'] = true;
          }
          matched.push(item);
        }
      });
      return demoRecord(['calls'], [matched]);
    }
    // GET /api/v1/assistant/calls/{id}
    if (parts.length === 3 && method === 'GET') {
      const id = parts[2];
      const found = this.urgentCallsData.get(id);
      if (!found) throw new HttpFailure(404, 'urgent_call_not_found');
      const copy = cloneRecord(found);
      if (this.urgentCallFeedbacks.has(id)) {
        copy['feedback'] = this.urgentCallFeedbacks.get(id)!;
      }
      if (Wire.text(copy, 'state') === 'ended' && Wire.text(copy, 'why') !== 'test') {
        copy['feedback_prompted'] = true;
      }
      return copy;
    }
    // POST /api/v1/assistant/calls/{id}/feedback
    if (parts.length === 4 && parts[3] === 'feedback' && method === 'POST') {
      const id = parts[2];
      const existing = this.urgentCallsData.get(id);
      if (!existing) throw new HttpFailure(404, 'urgent_call_not_found');
      const verdict = Wire.text(body, 'verdict').trim();
      if (verdict !== 'worth_it' && verdict !== 'push_enough') {
        throw new HttpFailure(400, 'urgent_call_invalid');
      }
      if (Wire.text(existing, 'state') !== 'ended') {
        throw new HttpFailure(409, 'urgent_call_state');
      }
      const already = this.urgentCallFeedbacks.get(id);
      if (already) {
        return demoRecord(['call_id', 'feedback'], [id, already]);
      }
      this.urgentCallFeedbacks.set(id, verdict);
      const ruleObj = Wire.object(existing, 'rule');
      const ruleKey = Wire.text(ruleObj, 'id').trim() || Wire.text(existing, 'why').trim();
      let autoTighten: DemoRecord | undefined = undefined;
      if (ruleKey && Wire.text(existing, 'why') !== 'test') {
        if (verdict === 'worth_it') {
          this.urgentCallFeedbackStreaks.set(ruleKey, 0);
        } else {
          const nextStreak = (this.urgentCallFeedbackStreaks.get(ruleKey) || 0) + 1;
          if (nextStreak >= 2) {
            this.urgentCallFeedbackStreaks.set(ruleKey, 0);
            const curRules = Wire.rows(this.urgentCallSettingsData, 'rules');
            const ruleEntry = curRules.find((r: DemoRecord) => Wire.text(r, 'id') === ruleKey && !Wire.bool(r, 'disabled'));
            if (ruleEntry) {
              ruleEntry['disabled'] = true;
              autoTighten = demoRecord(
                ['id', 'rule_id', 'change', 'applied_at'],
                ['t_demo_' + (++this.counter), ruleKey, 'rule_disabled', new Date().toISOString()]
              );
              this.urgentCallAutoTightens.push(autoTighten);
              this.urgentCallSettingsData['auto_tightenings'] = this.urgentCallAutoTightens.map((t: DemoRecord) => cloneRecord(t));
            }
          } else {
            this.urgentCallFeedbackStreaks.set(ruleKey, nextStreak);
          }
        }
      }
      const res = demoRecord(['call_id', 'feedback'], [id, verdict]);
      if (autoTighten) res['auto_tightened'] = cloneRecord(autoTighten);
      return res;
    }
    // POST /api/v1/assistant/calls/{id}/state
    if (parts.length === 4 && parts[3] === 'state' && method === 'POST') {
      const id = parts[2];
      const existing = this.urgentCallsData.get(id);
      if (!existing) throw new HttpFailure(404, 'urgent_call_not_found');
      const nextState = Wire.text(body, 'state').trim();
      if (!['answered', 'declined', 'missed', 'ended', 'seen'].includes(nextState)) {
        throw new HttpFailure(400, 'urgent_call_invalid');
      }
      const curState = Wire.text(existing, 'state');
      const nowIso = new Date().toISOString();
      if (nextState === 'answered') {
        if (curState !== 'ringing' && curState !== 'answered') throw new HttpFailure(409, 'urgent_call_state');
        existing['state'] = 'answered';
        if (!Wire.text(existing, 'answered_at')) existing['answered_at'] = nowIso;
      } else if (nextState === 'declined') {
        if (curState !== 'ringing' && curState !== 'declined') throw new HttpFailure(409, 'urgent_call_state');
        existing['state'] = 'declined';
      } else if (nextState === 'missed') {
        if (curState === 'ringing') existing['state'] = 'missed';
      } else if (nextState === 'ended') {
        if (curState !== 'answered' && curState !== 'ringing' && curState !== 'ended') {
          throw new HttpFailure(409, 'urgent_call_state');
        }
        const rawSeconds = Wire.number(body, 'seconds', 0);
        const clampedSeconds = Math.min(14400, Math.max(0, Math.floor(rawSeconds)));
        const outcomeRunes = Array.from(Wire.text(body, 'outcome').trim()).slice(0, 500).join('');
        const transcriptRunes = Array.from(Wire.text(body, 'transcript').trim()).slice(0, 20000).join('');
        existing['state'] = 'ended';
        if (!Wire.text(existing, 'answered_at')) existing['answered_at'] = nowIso;
        existing['ended_at'] = nowIso;
        existing['seconds'] = clampedSeconds;
        existing['outcome'] = outcomeRunes;
        existing['transcript'] = transcriptRunes;
      }
      // Mirror review call status onto its weekly review meeting record when applicable.
      const reviewId = Wire.text(existing, 'review');
      if (reviewId && this.weeklyReviewsData.has(reviewId)) {
        const rev = this.weeklyReviewsData.get(reviewId)!;
        const mtg = Wire.object(rev, 'meeting');
        if (Object.keys(mtg).length > 0 && ['answered', 'missed', 'ended'].includes(nextState)) {
          mtg['call'] = nextState;
          rev['meeting'] = mtg;
        }
      }
      return cloneRecord(existing);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoLiveCallsRoute(parts: string[], method: string): DemoRecord {
    if (parts.length === 2 && method === 'GET') {
      return demoRecord(['calls'], [cloneRecords(this.liveCallsData)]);
    }
    if (parts.length === 4 && parts[3] === 'end' && method === 'POST') {
      const id = parts[2];
      const found = this.liveCallsData.find((c: DemoRecord) => Wire.text(c, 'id') === id);
      if (!found) throw new HttpFailure(404, 'live_call_not_found');
      found['ending'] = true;
      this.liveCallsData = this.liveCallsData.filter((c: DemoRecord) => Wire.text(c, 'id') !== id);
      return demoRecord(['ok'], [true]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoValidateCron(expr: string): DemoCronCheck {
    const clean = expr.trim().split(/\s+/).filter((s: string) => s.length > 0).join(' ');
    if (!clean) return { valid: false, normalized: '', error: 'cron_empty' };
    const upper = clean.toUpperCase();
    if (upper.startsWith('TZ=') || upper.startsWith('CRON_TZ=')) {
      return { valid: false, normalized: clean, error: 'cron_tz_forbidden' };
    }
    const fields = clean.split(' ');
    const aliases: Record<string, string> = {
      '@yearly': '0 0 1 1 *', '@annually': '0 0 1 1 *', '@monthly': '0 0 1 * *',
      '@weekly': '0 0 * * 0', '@daily': '0 0 * * *', '@midnight': '0 0 * * *', '@hourly': '0 * * * *'
    };
    let effective = fields;
    if (clean.startsWith('@')) {
      const lower = fields[0].toLowerCase();
      if (lower === '@every') return { valid: false, normalized: clean, error: 'cron_every_forbidden' };
      if (!aliases[lower] || fields.length > 1) return { valid: false, normalized: clean, error: 'cron_alias_invalid' };
      effective = aliases[lower].split(' ');
    }
    if (effective.length !== 5) return { valid: false, normalized: clean, error: 'cron_field_count' };
    const minField = effective[0];
    if (minField === '*' || /^\*\/([1-4])$/.test(minField)) {
      return { valid: false, normalized: clean, error: 'cron_too_frequent' };
    }
    return { valid: true, normalized: clean, error: '' };
  }

  private demoScheduledTasksRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 3 && parts[2] === 'cron' && method === 'GET') {
      const check = this.demoValidateCron(query['cron'] || '');
      if (!check.valid) throw new HttpFailure(400, check.error);
      const base = Date.now();
      const nextRuns: string[] = [1, 2, 3, 4, 5].map((n: number) => new Date(base + n * 3600000).toISOString());
      const desc = check.normalized === '0 9 * * 1-5'
        ? 'At 09:00, Monday through Friday'
        : check.normalized === '0 * * * *'
          ? 'Every hour on the hour'
          : 'Cron schedule ' + check.normalized;
      return demoRecord(['cron', 'text', 'timezone', 'next_runs'], [check.normalized, desc, 'UTC', nextRuns]);
    }
    if (parts.length === 2 && method === 'GET') {
      return demoRecord(['tasks'], [cloneRecords(this.demoScheduledTasksData)]);
    }
    if (parts.length === 2 && method === 'POST') {
      if (Wire.has(body, 'schedule_kind') || Wire.has(body, 'tz')) {
        throw new HttpFailure(400, 'forbidden_wire_field');
      }
      const repeat = Wire.text(body, 'repeat', 'once');
      const cron = Wire.text(body, 'cron');
      if (repeat === 'cron') {
        const check = this.demoValidateCron(cron);
        if (!check.valid) throw new HttpFailure(400, check.error);
      }
      const id = 'demo-task-' + (++this.counter);
      const task = demoRecord(
        ['id', 'title', 'prompt', 'repeat', 'at', 'time', 'weekdays', 'every_minutes', 'cron', 'cron_text', 'next_run', 'enabled', 'push', 'session_id', 'permission_mode', 'last_status'],
        [
          id, nonEmpty(Wire.text(body, 'title')), Wire.text(body, 'prompt'), repeat,
          Wire.text(body, 'at'), Wire.text(body, 'time'), Array.isArray(body['weekdays']) ? body['weekdays'] : [],
          Wire.number(body, 'every_minutes', 0), repeat === 'cron' ? cron.trim() : '',
          repeat === 'cron' ? ('Cron ' + cron.trim()) : '', new Date(Date.now() + 3600000).toISOString(),
          Wire.bool(body, 'enabled', true), Wire.text(body, 'push'), Wire.text(body, 'session_id'),
          Wire.text(body, 'permission_mode'), ''
        ]
      );
      task['tags'] = Wire.strings(body, 'tags');
      this.demoScheduledTasksData.push(task);
      return demoRecord(['task'], [cloneRecord(task)]);
    }
    if (parts.length === 3 && (method === 'PUT' || method === 'PATCH')) {
      if (Wire.has(body, 'schedule_kind') || Wire.has(body, 'tz')) {
        throw new HttpFailure(400, 'forbidden_wire_field');
      }
      const id = parts[2];
      const existing = this.demoScheduledTasksData.find((t: DemoRecord) => Wire.text(t, 'id') === id);
      if (!existing) throw new HttpFailure(404, 'not_found');
      const repeat = Wire.text(body, 'repeat', Wire.text(existing, 'repeat', 'once'));
      const cron = Wire.has(body, 'cron') ? Wire.text(body, 'cron') : Wire.text(existing, 'cron');
      if (repeat === 'cron') {
        const check = this.demoValidateCron(cron);
        if (!check.valid) throw new HttpFailure(400, check.error);
      }
      const updated = cloneRecord(existing);
      if (Wire.has(body, 'title')) updated['title'] = Wire.text(body, 'title');
      if (Wire.has(body, 'prompt')) updated['prompt'] = Wire.text(body, 'prompt');
      updated['repeat'] = repeat;
      if (Wire.has(body, 'at')) updated['at'] = Wire.text(body, 'at');
      if (Wire.has(body, 'time')) updated['time'] = Wire.text(body, 'time');
      if (Wire.has(body, 'weekdays')) updated['weekdays'] = Array.isArray(body['weekdays']) ? body['weekdays'] : [];
      if (Wire.has(body, 'every_minutes')) updated['every_minutes'] = Wire.number(body, 'every_minutes', 0);
      updated['cron'] = repeat === 'cron' ? cron.trim() : '';
      updated['cron_text'] = repeat === 'cron' ? ('Cron ' + cron.trim()) : '';
      if (Wire.has(body, 'enabled')) updated['enabled'] = Wire.bool(body, 'enabled', true);
      if (Wire.has(body, 'push')) updated['push'] = Wire.text(body, 'push');
      if (Wire.has(body, 'tags')) updated['tags'] = Wire.strings(body, 'tags');
      this.demoScheduledTasksData = this.demoScheduledTasksData.map((t: DemoRecord) => t === existing ? updated : t);
      return demoRecord(['task'], [cloneRecord(updated)]);
    }
    if (parts.length === 3 && method === 'DELETE') {
      const id = parts[2];
      this.demoScheduledTasksData = this.demoScheduledTasksData.filter((t: DemoRecord) => Wire.text(t, 'id') !== id);
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 4 && parts[3] === 'run' && method === 'POST') {
      return demoRecord(['session_id', 'machine_id'], ['demo-auto-summary', DEMO_MACHINE]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private initDemoWatches(): void {
    this.demoWatchesState = new Map<string, string>();
    this.demoWatchesState.set('watch_mock_mail', 'active');
    this.demoWatchesState.set('watch_mock_chat', 'active');
    this.demoWatchesState.set('watch_mock_pr', 'completed');
    this.demoWatchesState.set('watch_mock_feed', 'paused');
    const now = Date.now();
    const isoAgo = (hours: number): string => new Date(now - hours * 3600 * 1000).toISOString();
    this.demoWatchesTimestamps = new Map<string, DemoRecord>();
    this.demoWatchesTimestamps.set('watch_mock_mail', demoRecord(['last_triggered_at', 'created_at', 'updated_at'], [isoAgo(2), isoAgo(120), isoAgo(1)]));
    this.demoWatchesTimestamps.set('watch_mock_chat', demoRecord(['last_triggered_at', 'created_at', 'updated_at'], [isoAgo(26), isoAgo(120), isoAgo(1)]));
    this.demoWatchesTimestamps.set('watch_mock_pr', demoRecord(['last_triggered_at', 'created_at', 'updated_at'], [isoAgo(3), isoAgo(120), isoAgo(1)]));
    this.demoWatchesTimestamps.set('watch_mock_feed', demoRecord(['last_triggered_at', 'created_at', 'updated_at'], ['', isoAgo(120), isoAgo(1)]));
  }

  private demoWatchLang(extraHeaders?: Record<string, string>): string {
    const raw = extraHeaders ? (extraHeaders['Accept-Language'] || '') : '';
    const first = raw.split(',')[0].trim().toLowerCase();
    if (first.startsWith('zh')) return 'zh-Hans';
    if (first.startsWith('ja')) return 'ja';
    if (first) return 'en';
    return clientLocale('');
  }

  private demoWatchWords(lang: string): Record<string, string> { return demoWatchWordsMap(lang); }

  private demoWatchView(wid: string, lang: string): DemoRecord {
    const w = this.demoWatchWords(lang);
    const status = this.demoWatchesState.get(wid) || 'active';
    const ts = this.demoWatchesTimestamps.get(wid) || demoRecord([], []);
    const createdAt = Wire.text(ts, 'created_at', '2026-11-22T08:00:00Z');
    const updatedAt = Wire.text(ts, 'updated_at', '2026-11-27T08:00:00Z');
    const lastTriggered = Wire.text(ts, 'last_triggered_at');

    let title = '';
    let source = '';
    let sourceLabel = '';
    let sourceDetail = '';
    let kinds: string[] = [];
    let senders: string[] = [];
    let keywords: string[] = [];
    let onMatch = 'notify';
    let instruction = '';
    let oneShot = false;
    let triggerCount = 0;
    let space = '';
    let spaceLabel = '';

    if (wid === 'watch_mock_mail') {
      title = w['t1']; source = 'mail'; sourceLabel = w['mail']; sourceDetail = w['mail'].split(' · ').pop() || '';
      senders = ['Alice']; keywords = ['invoice']; onMatch = 'notify'; oneShot = false; triggerCount = 3;
    } else if (wid === 'watch_mock_chat') {
      title = w['t2']; source = 'lark'; sourceLabel = w['lark']; sourceDetail = w['lark'].split(' · ').pop() || '';
      keywords = ['billing']; onMatch = 'wake'; instruction = w['do']; oneShot = false; triggerCount = 1;
    } else if (wid === 'watch_mock_pr') {
      title = w['t3']; source = 'github'; sourceLabel = w['github']; sourceDetail = 'example/weather-app · PR #42';
      kinds = ['review_comment', 'ci_failed']; onMatch = 'notify'; oneShot = true; triggerCount = 1;
    } else {
      title = w['t4']; source = 'subscription'; sourceLabel = w['sub']; sourceDetail = 'feeds.example.com';
      keywords = ['Tokyo']; onMatch = 'notify'; oneShot = false; triggerCount = 0;
      space = 'travel'; spaceLabel = w['travel'];
    }

    const parts: string[] = [sourceLabel];
    if (kinds.length > 0) parts.push((lang === 'zh-Hans' ? '事件类型：{value}' : lang === 'ja' ? 'イベント種別：{value}' : 'Types: {value}').replace('{value}', kinds.join(', ')));
    if (senders.length > 0) parts.push(w['from'].replace('{value}', senders.join(', ')));
    if (keywords.length > 0) parts.push(w['kw'].replace('{value}', keywords.join(', ')));
    if (parts.length === 1) parts.push(lang === 'zh-Hans' ? '有新动态时' : lang === 'ja' ? '新しい更新があったとき' : 'Any new update');

    const keys: string[] = [
      'id', 'title', 'source', 'source_label', 'source_detail', 'match_summary',
      'on_match', 'on_match_label', 'one_shot', 'lifecycle_label',
      'status', 'status_label', 'trigger_count', 'created_at', 'updated_at'
    ];
    const values: Object[] = [
      wid, title, source, sourceLabel, sourceDetail, parts.join(' · '),
      onMatch, w[onMatch], oneShot, w[oneShot ? 'once' : 'standing'],
      status, w[status] || status, triggerCount, createdAt, updatedAt
    ];
    if (kinds.length > 0) { keys.push('kinds'); values.push(kinds); }
    if (senders.length > 0) { keys.push('senders'); values.push(senders); }
    if (keywords.length > 0) { keys.push('keywords'); values.push(keywords); }
    if (instruction) { keys.push('instruction'); values.push(instruction); }
    if (lastTriggered) { keys.push('last_triggered_at'); values.push(lastTriggered); }
    if (space) { keys.push('space', 'space_label'); values.push(space, spaceLabel); }
    return demoRecord(keys, values);
  }

  private demoWatchesRoute(parts: string[], query: Record<string, string>, method: string, extraHeaders?: Record<string, string>): DemoRecord {
    const lang = this.demoWatchLang(extraHeaders);
    if (parts.length === 2) {
      if (method !== 'GET') throw new HttpFailure(405, 'method_not_allowed');
      const order = (status: string): number => status === 'active' ? 0 : status === 'paused' ? 1 : status === 'completed' ? 2 : 3;
      const allViews: DemoRecord[] = [];
      for (const wid of this.demoWatchesState.keys()) {
        allViews.push(this.demoWatchView(wid, lang));
      }
      allViews.sort((a: DemoRecord, b: DemoRecord): number => order(Wire.text(a, 'status')) - order(Wire.text(b, 'status')));
      let active = 0;
      let paused = 0;
      let completed = 0;
      for (const v of allViews) {
        const st = Wire.text(v, 'status');
        if (st === 'paused') paused++;
        else if (st === 'completed') completed++;
        else active++;
      }
      const statusFilter = (query['status'] || '').trim();
      const hasSpaceFilter = Object.keys(query).includes('space');
      const spaceFilter = (query['space'] || '').trim();
      const filtered = allViews.filter((v: DemoRecord): boolean => {
        if (statusFilter && Wire.text(v, 'status') !== statusFilter) return false;
        if (hasSpaceFilter) {
          const itemSpace = Wire.text(v, 'space');
          if (!spaceFilter) return !itemSpace;
          return itemSpace === spaceFilter;
        }
        return true;
      });
      const counts = demoRecord(['active', 'paused', 'completed', 'total'], [active, paused, completed, allViews.length]);
      return demoRecord(['watches', 'counts'], [filtered, counts]);
    }
    const wid = parts[2];
    const currentStatus = this.demoWatchesState.get(wid);
    if (!currentStatus) throw new HttpFailure(404, 'watch_not_found');
    if (parts.length === 3 && method === 'DELETE') {
      this.demoWatchesState.delete(wid);
      this.demoWatchesTimestamps.delete(wid);
      return demoRecord([], []);
    }
    if (parts.length === 4 && method === 'POST' && (parts[3] === 'pause' || parts[3] === 'resume')) {
      if (parts[3] === 'pause') {
        if (currentStatus === 'completed') throw new HttpFailure(409, 'watch_already_completed');
        this.demoWatchesState.set(wid, 'paused');
      } else {
        this.demoWatchesState.set(wid, 'active');
      }
      const ts = this.demoWatchesTimestamps.get(wid);
      if (ts) ts['updated_at'] = new Date().toISOString();
      return demoRecord(['watch'], [this.demoWatchView(wid, lang)]);
    }
    throw new HttpFailure(405, 'method_not_allowed');
  }

  private buildDemoTodoBoard(projected: DemoRecord[], query: Record<string, string>): DemoRecord {
    const dirFilter = (query['direction'] || '').trim();
    const staleOnly = query['stale'] === 'true';
    const canWaitKey = TODO_LIST_SECTIONS[1];
    const sectionOrder = ['needs_you', canWaitKey, 'in_progress', 'pending_review', 'waiting', 'todo', 'someday', 'done', 'cancelled'];
    const entriesBySection = new Map<string, DemoRecord[]>();
    for (const s of sectionOrder) entriesBySection.set(s, []);
    const todosByDir = new Map<string, DemoRecord[]>();
    const dirLabels = new Map<string, string>();
    for (const d of this.leaderIds) {
      const conv = this.conversationsData.find((c: DemoRecord) => (Wire.text(c, 'session_id') || Wire.text(c, 'id')) === d);
      dirLabels.set(d, conv ? Wire.text(conv, 'title', d) : d);
      todosByDir.set(d, []);
    }
    todosByDir.set('', []);

    for (const row of projected) {
      const tid = Wire.text(row, 'id');
      const dirId = Wire.text(row, 'effective_direction_id') || Wire.text(row, 'direction_id');
      if (dirFilter && dirId !== dirFilter) continue;
      if (staleOnly && Wire.text(row, 'done_at')) continue;
      const rawSec = Wire.text(Wire.object(row, 'view'), 'section', Wire.text(row, 'done_at') ? 'done' : 'todo');
      const sec = rawSec === 'working' ? 'in_progress' : sectionOrder.includes(rawSec) ? rawSec : 'todo';
      const entry = demoRecord(['todo_id', 'part_of'], [tid, Wire.text(row, 'part_of')]);
      const bucket = entriesBySection.get(sec) || [];
      bucket.push(entry);
      entriesBySection.set(sec, bucket);
      const dBucket = todosByDir.get(dirId) || [];
      dBucket.push(row);
      todosByDir.set(dirId, dBucket);
      if (dirId && !dirLabels.has(dirId)) {
        dirLabels.set(dirId, Wire.text(row, 'effective_direction_name', dirId));
      }
    }

    const statusGroups: DemoRecord[] = sectionOrder.map((key: string): DemoRecord => {
      const entries = entriesBySection.get(key) || [];
      return demoRecord(['key', 'total_count', 'visible_count', 'entries'], [key, entries.length, entries.length, entries]);
    });

    const directionGroups: DemoRecord[] = [];
    todosByDir.forEach((rows: DemoRecord[], dirId: string) => {
      let needs = 0, prog = 0, rev = 0, wait = 0, done = 0;
      const ids: string[] = [];
      for (const r of rows) {
        ids.push(Wire.text(r, 'id'));
        const s = Wire.text(Wire.object(r, 'view'), 'section', Wire.text(r, 'done_at') ? 'done' : 'todo');
        if (s === 'needs_you') needs++;
        else if (s === 'in_progress' || s === 'working') prog++;
        else if (s === 'pending_review') rev++;
        else if (s === 'waiting') wait++;
        else if (s === 'done' || Wire.text(r, 'done_at')) done++;
      }
      directionGroups.push(demoRecord(
        ['direction_id', 'label', 'counts', 'todo_ids'],
        [
          dirId,
          dirId ? (dirLabels.get(dirId) || dirId) : '',
          demoRecord(['needs_you', 'in_progress', 'pending_review', 'waiting', 'done', 'total'], [needs, prog, rev, wait, done, rows.length]),
          ids
        ]
      ));
    });

    const countOf = (k: string): number => (entriesBySection.get(k) || []).length;
    const openTotal = countOf('needs_you') + countOf(canWaitKey) + countOf('in_progress') + countOf('pending_review') +
      countOf('waiting') + countOf('todo') + countOf('someday');
    const counts = demoRecord(
      ['needs_you', canWaitKey, 'in_progress', 'pending_review', 'waiting', 'todo', 'someday', 'done', 'cancelled', 'open_total'],
      [countOf('needs_you'), countOf(canWaitKey), countOf('in_progress'), countOf('pending_review'), countOf('waiting'),
        countOf('todo'), countOf('someday'), countOf('done'), countOf('cancelled'), openTotal]
    );

    return demoRecord(['status_groups', 'direction_groups', 'sidebar_tree', 'counts'], [statusGroups, directionGroups, [], counts]);
  }

  private modulesRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts[1] === 'personal-todos') {
      return this.personalTodosRoute(parts.slice(2), query, method, body);
    }
    if (parts.length === 3 && parts[1] === 'task-workspace' && parts[2] === 'board' && method === 'GET') {
      const projected = this.todosData.map((item: DemoRecord, idx: number) => this.projectDemoTodoView(item, idx));
      return this.buildDemoTodoBoard(projected, query);
    }
    if (parts.length === 3 && parts[1] === 'task-workspace' && parts[2] === 'reorganize' && method === 'POST') {
      const rawIds = Array.isArray(body['ids']) ? (body['ids'] as Object[]) : [];
      const ids: string[] = [];
      for (const item of rawIds) {
        if (typeof item === 'string' && item.trim()) ids.push(item.trim());
      }
      if (!ids.length) throw new HttpFailure(400, 'demo_invalid_input');
      const targetDir = Wire.text(body, 'direction_id').trim();
      const targetConv = targetDir
        ? this.conversationsData.find((c: DemoRecord) => (Wire.text(c, 'session_id') || Wire.text(c, 'id')) === targetDir)
        : undefined;
      const targetLabel = targetConv ? Wire.text(targetConv, 'title', targetDir) : targetDir;
      let updatedCount = 0;
      this.todosData = this.todosData.map((todo: DemoRecord): DemoRecord => {
        if (!ids.includes(Wire.text(todo, 'id'))) return todo;
        updatedCount++;
        const copy = cloneRecord(todo);
        copy['direction_id'] = targetDir;
        copy['effective_direction_id'] = targetDir;
        copy['effective_direction_name'] = targetLabel;
        copy['updated_at'] = new Date().toISOString();
        return copy;
      });
      return demoRecord(['updated', 'ids', 'direction_id'], [updatedCount, ids, targetDir]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private authRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 2 && parts[1] === 'pair-codes' && method === 'POST') {
      const token = 'DEMO-' + String(100000 + (++this.counter * 7919) % 899999);
      const expiresAt = new Date(Date.now() + 10 * 60 * 1000).toISOString();
      const webBase = Wire.text(body, 'web').trim() || 'https://demo.hub.local/';
      const pairUrl = 'persona://pair?url=' + encodeURIComponent(DEMO_BASE_URL) +
        '&token=' + encodeURIComponent(token) +
        '&hub=' + encodeURIComponent(DEMO_HUB);
      const webUrl = (webBase.endsWith('/') ? webBase : webBase + '/') + '#token=' + encodeURIComponent(token);
      return demoRecord(['token', 'pair_url', 'web_url', 'expires_at', 'via'], [token, pairUrl, webUrl, expiresAt, [DEMO_BASE_URL]]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoUtf8Bytes(text: string): ArrayBuffer {
    const out: number[] = [];
    for (let i = 0; i < text.length; i++) {
      let cp = text.charCodeAt(i);
      if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
        const next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
          i++;
        }
      }
      if (cp < 0x80) {
        out.push(cp);
      } else if (cp < 0x800) {
        out.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
      } else if (cp < 0x10000) {
        out.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
      } else {
        out.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
      }
    }
    const bytes = new Uint8Array(out.length);
    for (let i = 0; i < out.length; i++) bytes[i] = out[i];
    return bytes.buffer;
  }

  private demoBytesRoute(rawPath: string, method: string): BytesResponse {
    const cleanMethod = (method || 'GET').toUpperCase();
    const qIdx = rawPath.indexOf('?');
    const pathname = qIdx >= 0 ? rawPath.slice(0, qIdx) : rawPath;
    const queryStr = qIdx >= 0 ? rawPath.slice(qIdx + 1) : '';
    const query: Record<string, string> = {};
    if (queryStr) {
      for (const pair of queryStr.split('&')) {
        if (!pair) continue;
        const eq = pair.indexOf('=');
        const k = eq >= 0 ? decodeURIComponent(pair.slice(0, eq)) : decodeURIComponent(pair);
        const v = eq >= 0 ? decodeURIComponent(pair.slice(eq + 1)) : '';
        query[k] = v;
      }
    }
    const parts = pathname.replace(/^\/api\/v1\//, '').split('/').filter((s: string) => s.length > 0);
    if (cleanMethod === 'GET' && parts.length === 5 && parts[0] === 'machines' &&
        parts[1] === DEMO_MACHINE && parts[2] === 'file' && parts[3] === 'download') {
      // Defensive fallback if route has extra segments
      throw new HttpFailure(404, 'not_found');
    }
    if (cleanMethod === 'GET' && parts.length === 4 && parts[0] === 'machines' &&
        parts[1] === DEMO_MACHINE && parts[2] === 'file' && parts[3] === 'download' &&
        (query['path'] || '').includes('meeting-tapes')) {
      const jsonText = this.demoRemoteMeetingTapeJson(query['path'] || '');
      return { data: this.demoUtf8Bytes(jsonText), contentType: 'application/json' };
    }
    throw new HttpFailure(501, 'demo_unsupported');
  }

  private demoRemoteMeetingTapesList(rawPath: string): DemoRecord {
    const clean = (rawPath || '').trim();
    if (clean.endsWith('meeting-tapes') || clean.endsWith('meeting-tapes/')) {
      return demoRecord(['path', 'entries'], [
        '~/.persona/meeting-tapes',
        [
          demoRecord(['name', 'dir', 'size', 'mtime'], ['release-sync-demo', true, 0, '2026-11-27T09:05:00Z'])
        ]
      ]);
    }
    return demoRecord(['path', 'entries'], [
      clean,
      [
        demoRecord(['name', 'dir', 'size', 'mtime'], ['tape.json', false, 1420, '2026-11-27T09:05:00Z'])
      ]
    ]);
  }

  private demoRemoteMeetingTapeJson(_rawPath: string): string {
    const events: DemoRecord[] = [
      demoRecord(['kind', 't', 'topics'], ['topics', 2, [demoRecord(['id', 'title', 'active'], ['t1', 'Wire Schema Safety', true])]]),
      demoRecord(['kind', 't', 'n', 'start', 'end', 'text', 'source'], ['line', 8, 1, 3, 8, 'Remote tape downloaded cleanly from My Mac (~/.persona/meeting-tapes).', 'speaker_1']),
      demoRecord(['kind', 't', 'n', 'start', 'end', 'text', 'source'], ['line', 24, 2, 12, 24, 'All 14 wire schema checks pass with zero drift across platforms.', 'speaker_2']),
      demoRecord(['kind', 't', 'highlights'], ['highlights', 30, [demoRecord(['id', 'text', 'at'], ['h1', 'Zero wire schema drift verified', 24])]]),
      demoRecord(['kind', 't', 'n', 'start', 'end', 'text', 'source'], ['line', 60, 3, 40, 60, 'Replay timeline scrubbing and 1x/1.5x/2x/4x speed controls verified.', 'speaker_1'])
    ];
    const tapeObj = demoRecord(
      ['format', 'version', 'title', 'startedAt', 'endedAfter', 'events'],
      ['persona-meeting-tape', 1, 'Connected Mac Tape — Architecture Review', '2026-11-27T08:15:00Z', 90, events]
    );
    return JSON.stringify(tapeObj);
  }

  private demoWeeklyReviewsRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const list: DemoRecord[] = [];
      for (const id of this.weeklyReviewOrder) {
        const rev = this.weeklyReviewsData.get(id);
        if (!rev) continue;
        list.push(demoRecord(
          ['id', 'state', 'from', 'to', 'version', 'title', 'updated_at'],
          [
            Wire.text(rev, 'id'), Wire.text(rev, 'state'), Wire.text(rev, 'from'), Wire.text(rev, 'to'),
            Wire.number(rev, 'version', 1), Wire.text(rev, 'title'), Wire.text(rev, 'updated_at')
          ]
        ));
      }
      return demoRecord(['reviews'], [list]);
    }
    if (parts.length === 1 && method === 'POST') {
      const latestId = this.weeklyReviewOrder[0] || '2026-W49';
      const existing = this.weeklyReviewsData.get(latestId);
      if (existing) {
        const nextVer = Wire.number(existing, 'version', 1) + 1;
        existing['version'] = nextVer;
        existing['updated_at'] = new Date().toISOString();
        const prep = cloneRecord(existing);
        prep['state'] = 'preparing';
        return prep;
      }
      const created = demoRecord(
        ['id', 'state', 'from', 'to', 'version', 'title', 'updated_at', 'pages', 'sources'],
        ['2026-W49', 'preparing', '2026-11-28T00:00:00Z', '2026-12-05T00:00:00Z', 1, 'Week 49 Review', new Date().toISOString(), [], []]
      );
      this.weeklyReviewsData.set('2026-W49', created);
      this.weeklyReviewOrder.unshift('2026-W49');
      return cloneRecord(created);
    }
    if (parts.length === 2 && method === 'GET') {
      const id = parts[1];
      const found = this.weeklyReviewsData.get(id);
      if (!found) throw new HttpFailure(404, 'not_found');
      return cloneRecord(found);
    }
    if (parts.length === 3 && parts[2] === 'meeting' && method === 'POST') {
      const id = parts[1];
      const found = this.weeklyReviewsData.get(id);
      if (!found) throw new HttpFailure(404, 'not_found');
      // Strict DisallowUnknownFields check matching server/extensions/weekly-review/http.go
      const allowedKeys: string[] = ['choice', 'at'];
      for (const k of Object.keys(body)) {
        if (!allowedKeys.includes(k)) throw new HttpFailure(400, 'weekly-review.pick_invalid');
      }
      const choice = Wire.text(body, 'choice').trim();
      if (!['slot', 'document', 'skip', 'call'].includes(choice)) {
        throw new HttpFailure(400, 'weekly-review.pick_invalid');
      }
      if (Wire.text(found, 'state') !== 'ready') {
        throw new HttpFailure(409, 'weekly-review.meeting_not_ready');
      }
      const mtg = Wire.object(found, 'meeting');
      if (choice === 'slot') {
        const at = Wire.text(body, 'at').trim();
        const slots = Wire.strings(mtg, 'slots');
        if (!at) throw new HttpFailure(400, 'weekly-review.pick_invalid');
        if (!slots.includes(at)) throw new HttpFailure(409, 'weekly-review.meeting_slot_gone');
        mtg['state'] = 'booked';
        mtg['at'] = at;
        mtg['todo_id'] = 'demo-todo-review-' + id;
        found['meeting'] = mtg;
        return cloneRecord(found);
      }
      if (choice === 'document') {
        mtg['state'] = 'document';
        found['meeting'] = mtg;
        return cloneRecord(found);
      }
      if (choice === 'skip') {
        mtg['state'] = 'skipped';
        found['meeting'] = mtg;
        return cloneRecord(found);
      }
      // choice === 'call'
      if (Wire.text(mtg, 'state') !== 'booked') {
        throw new HttpFailure(409, 'weekly-review.meeting_not_booked');
      }
      const curCall = Wire.text(mtg, 'call');
      if (curCall === 'ringing' || curCall === 'answered') {
        throw new HttpFailure(409, 'weekly-review.call_on');
      }
      mtg['call'] = 'ringing';
      found['meeting'] = mtg;
      const callId = 'call_demo_review_' + (++this.counter);
      const nowIso = new Date().toISOString();
      this.urgentCallsData.set(callId, demoRecord(
        ['id', 'title', 'body', 'why', 'happening', 'machine_id', 'conversation_id', 'interaction_id',
          'state', 'attempt', 'created_at', 'seconds', 'outcome', 'transcript', 'kind', 'review', 'max_seconds', 'rang_at'],
        [callId, Wire.text(found, 'title') || 'Weekly Review Meeting', 'Starting your weekly review call walkthrough.',
          'review', 'Walking through ' + (Wire.text(found, 'title') || id), DEMO_MACHINE, this.mainId, '',
          'ringing', 1, nowIso, 0, '', '', 'review', id, 600, nowIso]
      ));
      return cloneRecord(found);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoWeeklyReviewSettingsRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length !== 2 || parts[1] !== 'settings') throw new HttpFailure(404, 'demo_unsupported');
    if (method === 'GET') {
      return cloneRecord(this.weeklyReviewSettingsData);
    }
    if (method === 'PUT') {
      const weekday = Wire.number(body, 'weekday', 7);
      const time = Wire.text(body, 'time').trim();
      const hhmm = /^([01]\d|2[0-3]):[0-5]\d$/;
      if (!Number.isInteger(weekday) || weekday < 1 || weekday > 7 || !hhmm.test(time)) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const callRaw = Wire.text(body, 'call', Wire.text(this.weeklyReviewSettingsData, 'call', 'ring'));
      if (callRaw !== 'ring' && callRaw !== 'notify') throw new HttpFailure(400, 'demo_invalid_input');
      const existingSources = Wire.object(this.weeklyReviewSettingsData, 'sources');
      const nextSourcesObj = Wire.object(body, 'sources');
      const mergedSources = demoRecord(
        ['todos', 'assistant', 'conversations', 'agents', 'chats', 'knowledge'],
        [
          Wire.has(nextSourcesObj, 'todos') ? Wire.bool(nextSourcesObj, 'todos') : Wire.bool(existingSources, 'todos', true),
          Wire.has(nextSourcesObj, 'assistant') ? Wire.bool(nextSourcesObj, 'assistant') : Wire.bool(existingSources, 'assistant', true),
          Wire.has(nextSourcesObj, 'conversations') ? Wire.bool(nextSourcesObj, 'conversations') : Wire.bool(existingSources, 'conversations', true),
          Wire.has(nextSourcesObj, 'agents') ? Wire.bool(nextSourcesObj, 'agents') : Wire.bool(existingSources, 'agents', true),
          Wire.has(nextSourcesObj, 'chats') ? Wire.bool(nextSourcesObj, 'chats') : Wire.bool(existingSources, 'chats', true),
          Wire.has(nextSourcesObj, 'knowledge') ? Wire.bool(nextSourcesObj, 'knowledge') : Wire.bool(existingSources, 'knowledge', true)
        ]
      );
      this.weeklyReviewSettingsData = demoRecord(
        ['enabled', 'weekday', 'time', 'sources', 'call'],
        [Wire.bool(body, 'enabled'), weekday, time, mergedSources, callRaw]
      );
      return cloneRecord(this.weeklyReviewSettingsData);
    }
    throw new HttpFailure(405, 'demo_unsupported');
  }

  private searchAssistantConversations(query: Record<string, string>): DemoRecord {
    const rawQ = (query['q'] || '').trim();
    if (!rawQ) return demoRecord(['results', 'partial'], [[], false]);
    const needle = rawQ.toLowerCase();
    const limitRaw = Number(query['limit'] || '30');
    const limit = Number.isFinite(limitRaw) && limitRaw > 0 ? Math.min(100, Math.floor(limitRaw)) : 30;
    const results: DemoRecord[] = [];
    for (const conv of this.conversationsData) {
      const sid = Wire.text(conv, 'session_id') || Wire.text(conv, 'id');
      const machineId = Wire.text(conv, 'machine_id', DEMO_MACHINE);
      const title = Wire.text(conv, 'title');
      const archived = Wire.bool(conv, 'archived');
      const items = this.transcripts.get(this.transcriptKey(machineId, sid)) || [];
      const hits: DemoRecord[] = [];
      for (let i = items.length - 1; i >= 0; i--) {
        const item = items[i];
        const text = Wire.text(item, 'text').replace(/\r\n?|\n/g, ' ');
        const at = text.toLowerCase().indexOf(needle);
        if (at < 0) continue;
        const winStart = Math.max(0, at - 36);
        const winEnd = Math.min(text.length, at + rawQ.length + 84);
        const prefix = winStart > 0 ? '…' : '';
        const snippet = prefix + text.slice(winStart, winEnd) + (winEnd < text.length ? '…' : '');
        const matchStart = at - winStart + prefix.length;
        hits.push(demoRecord(
          ['item_id', 'seq', 'role', 'snippet', 'ranges'],
          [Wire.text(item, 'id'), Wire.number(item, 'seq', i + 1), Wire.text(item, 'role', 'assistant'), snippet,
            [[matchStart, matchStart + rawQ.length]]]
        ));
        if (hits.length >= 3) break;
      }
      const titleMatch = title.toLowerCase().includes(needle);
      if (hits.length > 0 || titleMatch) {
        results.push(demoRecord(
          ['session_id', 'machine_id', 'title', 'archived', 'title_match', 'hits'],
          [sid, machineId, title, archived, hits.length === 0 && titleMatch, hits]
        ));
      }
      if (results.length >= limit) break;
    }
    return demoRecord(['results', 'partial'], [results, false]);
  }

  private modelConfig(parts:string[],method:string,body:DemoRecord):DemoRecord {
    const fields=['provider','model','effort','permission_mode'];
    const provider=demoRecord(['id','name','kind','agent'],['launcher.demo','Demo Agent','launcher','claude']);
    const effective=demoRecord(['provider','model','permission_mode'],['launcher.demo','demo-model','default']);
    if (parts[1]==='providers' && parts[2]==='launcher.demo' && parts[3]==='models' && method==='GET')
      return demoRecord(['models'],[[demoRecord(['id','name'],['demo-model','Demo Model'])]]);
    if (parts[1]==='purposes' && parts[2]==='inbox.agent' && method==='PATCH') {
      if (Wire.number(body,'revision',-1)!==this.inboxModelRevision) throw new HttpFailure(409,'request_updated');
      for (const key of Object.keys(body)) {
        if (key!=='revision' && (!fields.includes(key) || body[key]!==null && typeof body[key]!=='string')) throw new HttpFailure(400,'demo_invalid_input');
        if (key==='permission_mode' && body[key]!==null && !['default','acceptEdits','auto','bypassPermissions'].includes(Wire.text(body,key))) throw new HttpFailure(400,'demo_invalid_input');
      }
      const next:DemoRecord={};
      for (const key of fields) {
        const value=Wire.has(body,key) ? body[key] : this.inboxModelBinding[key];
        if (typeof value==='string') next[key]=value;
      }
      this.inboxModelBinding=next;this.inboxModelRevision++;
    } else if (method!=='GET') throw new HttpFailure(404,'demo_unsupported');
    const noOverrides:DemoRecord={};
    const uses:DemoRecord[]=[demoRecord(['id','name'],['inbox.agent','Inbox AI twin'])];
    const parent=demoRecord(['id','category_id','name','kind','override','effective','revision','fields','uses'],
      ['agent.new','agent.new','Agents','launcher',noOverrides,effective,0,new Array<string>(),uses]);
    const live=cloneRecord(effective);for (const key of Object.keys(this.inboxModelBinding)) live[key]=this.inboxModelBinding[key];
    const twin=demoRecord(['id','category_id','parent','name','kind','override','effective','revision','fields'],
      ['inbox.agent','agent.new','agent.new','Inbox AI twin','launcher',cloneRecord(this.inboxModelBinding),live,this.inboxModelRevision,fields]);
    const translatePurpose=demoRecord(['id','category_id','name','kind','override','effective','revision','fields'],
      ['translate','','Translation','launcher',noOverrides,effective,0,new Array<string>()]);
    if (parts.length===1) return demoRecord(['purposes','providers'],[[parent,twin,translatePurpose],[provider]]);
    if (parts.length===3 && parts[1]==='purposes' && ['agent.new','inbox.agent','translate'].includes(parts[2])) {
      const picked = parts[2]==='inbox.agent' ? twin : parts[2]==='translate' ? translatePurpose : parent;
      return demoRecord(['purpose','providers'],[picked,[provider]]);
    }
    throw new HttpFailure(404,'demo_unsupported');
  }

  private workspacesRoute(parts: string[], method: string): DemoRecord {
    if (parts.length !== 1 || method !== 'GET') throw new HttpFailure(404, 'demo_unsupported');
    const rows: DemoRecord[] = [
      demoRecord(
        ['id', 'source', 'source_id', 'title', 'machine_id', 'cwd', 'branch', 'project_path', 'project_name', 'is_main', 'online', 'available'],
        ['demo-ws-releasedesk', 'session-directory', 'demo-ws-releasedesk', 'ReleaseDesk', DEMO_MACHINE, '/demo/ReleaseDesk', 'main', '/demo/ReleaseDesk', 'ReleaseDesk', true, true, true]
      ),
      demoRecord(
        ['id', 'source', 'source_id', 'title', 'machine_id', 'cwd', 'branch', 'project_path', 'project_name', 'is_main', 'online', 'available'],
        ['demo-ws-notes', 'session-directory', 'demo-ws-notes', 'Notes', DEMO_MACHINE, '/demo/Notes', 'main', '/demo/Notes', 'Notes', true, true, true]
      )
    ];
    return demoRecord(['workspaces', 'errors', 'stale'], [rows, [], false]);
  }

  managerRecord(name: string): DemoRecord {
    return demoRecord(
      ['id', 'name', 'default', 'online', 'capabilities_catalog_v1', 'tasks_contracts_v1', 'tasks_write_routes_v1', 'tasks_summary_v2', 'tasks_write_ack_v2', 'tasks_rounds_v1', 'module_features'],
      [DEMO_MANAGER, name, true, true, true, true, true, true, true, true, ['modules', 'module.personal-todos']]
    );
  }

  private managers(parts: string[], method: string): DemoRecord {
    if (parts.length === 3 && parts[2] === 'restart' && method === 'POST') {
      const targetId = parts[1];
      if (targetId !== DEMO_MANAGER) throw new HttpFailure(404, 'manager_not_found');
      this.ensureDemoModules();
      this.demoModuleEnabled.forEach((enabled: boolean, id: string) => {
        this.demoModuleLoaded.set(id, enabled);
      });
      return demoRecord(['ok', 'manager', 'mode'], [true, DEMO_MANAGER, 'demo']);
    }
    if (parts.length !== 1 || method !== 'GET') throw new HttpFailure(404, 'demo_unsupported');
    return demoRecord(['default', 'managers'], [DEMO_MANAGER, [this.managerRecord('Local demo')]]);
  }

  private machinesRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, multiPaths: string[] = []): DemoRecord {
    if (parts.length === 1 && method === 'GET') return demoRecord(['machines'], [[this.machineData()]]);
    if (parts.length === 5 && parts[1] === DEMO_MACHINE && parts[2] === 'launchers' && parts[4] === 'models' && method === 'GET') {
      const lname = parts[3];
      let entries: DemoRecord[] = [];
      if (lname === 'claude' || lname === 'claude-team') {
        entries = [
          demoRecord(['id', 'name', 'description', 'resolved', 'efforts'], ['claude-sonnet-4-6', 'Sonnet 4.6', 'Sonnet 4.6 · Balanced', 'claude-sonnet-4-6', ['auto', 'low', 'medium', 'high', 'max']]),
          demoRecord(['id', 'name', 'description', 'resolved', 'default', 'efforts'], ['default', 'Default (recommended)', 'Sonnet 4.6 · Balanced', 'claude-sonnet-4-6', true, ['auto', 'low', 'medium', 'high', 'max']]),
          demoRecord(['id', 'name', 'description', 'resolved', 'efforts'], ['claude-opus-4-6', 'Opus 4.6', 'Opus 4.6 · Deep reasoning', 'claude-opus-4-6', ['auto', 'low', 'medium', 'high', 'max']]),
          demoRecord(['id', 'name', 'resolved'], ['claude-haiku-4-5', 'Haiku 4.5', 'claude-haiku-4-5'])
        ];
      } else if (lname === 'codex') {
        entries = [
          demoRecord(['id', 'name', 'resolved', 'efforts'], ['gpt-5.3-codex', 'GPT-5.3 Codex', 'gpt-5.3-codex', ['low', 'medium', 'high', 'xhigh']]),
          demoRecord(['id', 'name', 'resolved', 'default', 'efforts'], ['default', 'Default (recommended)', 'gpt-5.3-codex', true, ['low', 'medium', 'high', 'xhigh']]),
          demoRecord(['id', 'name', 'resolved', 'efforts'], ['gpt-5.2-codex', 'GPT-5.2 Codex', 'gpt-5.2-codex', ['low', 'medium', 'high']])
        ];
      } else if (lname === 'agy') {
        entries = [
          demoRecord(['id', 'name', 'resolved'], ['claude-opus-4-6', 'Opus 4.6 (AGY)', 'claude-opus-4-6']),
          demoRecord(['id', 'name', 'resolved'], ['gemini-2.5-pro', 'Gemini 2.5 Pro', 'gemini-2.5-pro'])
        ];
      }
      return demoRecord(['agent', 'models'], [lname, entries]);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'launchers' && method === 'GET') {
      const purpose = query['purpose'] || '';
      const claude = demoRecord(['name', 'display_name', 'agent', 'agent_type', 'model', 'prompt_optional', 'assistant', 'supervision_policy', 'source'],
        ['claude', 'Claude Code', 'claude', 'claude', 'claude-sonnet-4-6', true, true, true, 'builtin']);
      const codex = demoRecord(['name', 'display_name', 'agent', 'agent_type', 'model', 'prompt_optional', 'assistant', 'supervision_policy', 'source'],
        ['codex', 'Codex', 'codex', 'codex', 'gpt-5.3-codex', true, true, true, 'builtin']);
      const agy = demoRecord(['name', 'display_name', 'agent', 'agent_type', 'model', 'prompt_optional', 'assistant', 'supervision_policy', 'source'],
        ['agy', 'Antigravity CLI', 'agy', 'agy', 'claude-opus-4-6', true, true, false, 'builtin']);
      const gemini = demoRecord(['name', 'display_name', 'agent', 'agent_type', 'prompt_optional', 'assistant', 'supervision_policy', 'source'],
        ['gemini', 'Gemini CLI', 'gemini', 'gemini', true, false, false, 'builtin']);
      const launchers = purpose === 'assistant.supervise' ? [codex, claude]
        : purpose.startsWith('assistant') ? [codex, claude, agy]
          : [claude, codex, gemini, agy];
      const def = purpose === 'assistant.supervise'
        ? demoRecord(['provider', 'model', 'effort'], ['codex', 'gpt-5.3-codex', 'medium'])
        : demoRecord(['provider', 'model', 'effort'], ['codex', 'gpt-5.3-codex', 'medium']);
      const unavail = purpose === 'assistant.supervise' ? [agy] : [];
      return demoRecord(['launchers', 'default', 'unavailable'], [launchers, def, unavail]);
    }
    if (parts.length >= 2 && parts[1] === DEMO_MACHINE && method === 'GET') {
      if (parts.length === 2) return demoRecord(['machine'], [this.machineData()]);
      if (parts.length === 3 && parts[2] === 'metrics') return demoRecord(['metrics'], [this.demoMachineMetrics(query['range'] || '1h')]);
      if (parts.length === 3 && parts[2] === 'fs') {
        if ((query['path'] || '').includes('meeting-tapes')) {
          return this.demoRemoteMeetingTapesList(query['path'] || '');
        }
        return this.demoDirectory(query['path'] || '/demo/ReleaseDesk');
      }
      if (parts.length === 4 && parts[2] === 'fs' && parts[3] === 'find') {
        return demoRecord(
          ['files', 'truncated'],
          [[
            'README.md',
            'CHANGELOG.md',
            'package.json',
            'metrics.csv',
            'benchmarks.tsv',
            'release-analysis.ipynb',
            'release-report.html',
            'report.css',
            'diagram.svg',
            'release-chime.wav',
            'preview-card.png',
            'src/release.ts',
            'src/review-notes.ts',
            'tests/release.test.ts'
          ], false]
        );
      }
      if (parts.length === 3 && parts[2] === 'file') return this.demoFileRead(query['path'] || '');
      if (parts.length === 4 && parts[2] === 'files' && parts[3] === 'preview') return this.demoFilePreview(query['path'] || '');
      if (parts.length === 3 && parts[2] === 'stat') return this.demoFileStat(query['path'] || '');
      if (parts.length === 4 && parts[2] === 'git' && parts[3] === 'status') return this.demoGitStatus();
      if (parts.length === 4 && parts[2] === 'git' && parts[3] === 'diff') return this.demoGitDiff(query['path'] || '');
      if (parts.length === 4 && parts[2] === 'git' && parts[3] === 'review') return this.demoGitReview(query['cwd'] || '/demo/ReleaseDesk', multiPaths);
      if (parts.length === 4 && parts[2] === 'storage' && parts[3] === 'usage') return this.demoStorageUsage(query['path'] || '', query['rescan'] === '1');
      if (parts.length === 3 && parts[2] === 'computer') return cloneRecord(this.demoComputerData);
      if (parts.length === 4 && parts[2] === 'computer' && parts[3] === 'clipboard') return demoRecord(['text'], [this.demoComputerClipboardText]);
      if (parts.length === 4 && parts[2] === 'computer' && parts[3] === 'apps') return demoRecord(['apps', 'manager'], [cloneRecords(this.demoComputerAppsData), DEMO_MANAGER]);
      if (parts.length === 4 && parts[2] === 'clipboard' && parts[3] === 'settings') return demoRecord(['supported', 'enabled'], [true, this.demoClipboardShareEnabled]);
      if (parts.length === 3 && parts[2] === 'clipboard') {
        if (!this.demoClipboardShareEnabled) throw new HttpFailure(403, 'clipboard_disabled');
        return demoRecord(['kind', 'text'], ['text', this.demoClipboardShareText]);
      }
      if (parts.length === 3 && parts[2] === 'doctor') return this.demoDoctorReport(false);
      if (parts.length === 3 && parts[2] === 'botmux') return demoRecord(['on'], [this.demoMachineBotmux]);
      if (parts.length === 3 && parts[2] === 'desktop') throw new HttpFailure(404, 'hub-desktop.err_off');
    }
    if (parts.length === 3 && parts[1] === 'demo-linux' && parts[2] === 'desktop' && method === 'GET') {
      return demoRecord(['vnc', 'port', 'version', 'security_types', 'checked'],
        [true, 5901, 'RFB 003.008', [2, 1], new Date().toISOString()]);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'computer' && method === 'PUT') {
      if (typeof body['enabled'] === 'boolean') this.demoComputerData['enabled'] = body['enabled'];
      if (typeof body['no_auto_lock'] === 'boolean') this.demoComputerData['no_auto_lock'] = body['no_auto_lock'];
      if (typeof body['screen_x264'] === 'boolean') this.demoComputerData['screen_x264'] = body['screen_x264'];
      return cloneRecord(this.demoComputerData);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'computer' && parts[3] === 'clipboard' && method === 'POST') {
      const text = typeof body['text'] === 'string' ? body['text'] as string : '';
      this.demoComputerClipboardText = text;
      return demoRecord(['text'], [text]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'computer' && parts[3] === 'phone-screen' && method === 'POST') {
      return this.demoPhoneScreenRoute(body);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'computer' &&
      ['install', 'grant', 'cancel', 'lock', 'unlocking'].includes(parts[3]) && method === 'POST') {
      const action = parts[3];
      if (action === 'lock') this.demoComputerData['desktop'] = 'locked';
      else if (action === 'unlocking') this.demoComputerData['desktop'] = 'active';
      else if (action === 'install') {
        this.demoComputerData['installed'] = true;
        this.demoComputerData['daemon'] = true;
        this.demoComputerData['job'] = demoRecord(['kind', 'state', 'step'], ['install', 'done', 'Installed']);
      } else if (action === 'grant') {
        this.demoComputerData['accessibility'] = 'granted';
        this.demoComputerData['screen_recording'] = 'granted';
        this.demoComputerData['ready'] = true;
        this.demoComputerData['job'] = demoRecord(['kind', 'state', 'step'], ['grant', 'done', 'Permissions granted']);
      } else if (action === 'cancel') {
        this.demoComputerData['job'] = demoRecord(['kind', 'state', 'step'], ['install', 'cancelled', 'Cancelled']);
      }
      return cloneRecord(this.demoComputerData);
    }
    if (parts[1] === DEMO_MACHINE && parts[2] === 'computer' && parts[3] === 'apps' && method === 'DELETE') {
      const isRevoke = parts.length === 6 && parts[4] === 'revoke';
      const bundle = isRevoke ? parts[5] : (parts.length === 5 ? parts[4] : '');
      if (isRevoke) {
        const expected = query['expected_manager'] || '';
        if (!expected) throw new HttpFailure(428, 'expected_manager_required');
        if (expected !== DEMO_MANAGER) throw new HttpFailure(409, 'machine_owner_changed');
      }
      if (!bundle) throw new HttpFailure(400, 'demo_invalid_input');
      this.demoComputerAppsData = this.demoComputerAppsData.filter((a: DemoRecord) => Wire.text(a, 'bundle_id') !== bundle);
      return demoRecord(['apps', 'manager'], [cloneRecords(this.demoComputerAppsData), DEMO_MANAGER]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'clipboard' && parts[3] === 'settings' && method === 'PUT') {
      if (typeof body['enabled'] !== 'boolean') throw new HttpFailure(400, 'bad_request');
      this.demoClipboardShareEnabled = body['enabled'] === true;
      return demoRecord(['supported', 'enabled'], [true, this.demoClipboardShareEnabled]);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'clipboard' && method === 'PUT') {
      if (!this.demoClipboardShareEnabled) throw new HttpFailure(403, 'clipboard_disabled');
      const text = typeof body['text'] === 'string' ? body['text'] as string : '';
      if (!text) throw new HttpFailure(400, 'bad_request');
      this.demoClipboardShareText = text;
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'doctor' && parts[3] === 'fix' && method === 'POST') {
      this.demoDoctorFixed = true;
      return this.demoDoctorReport(true);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'engine' && method === 'PUT') {
      if (Array.isArray(body['hosts'])) {
        this.demoMachineEngineHosts = Wire.strings(body, 'hosts');
        this.demoMachineEngineDefault = Wire.text(body, 'default') || (this.demoMachineEngineHosts[0] || '');
        this.demoMachineEngine = this.demoMachineEngineDefault || 'herdr';
      } else {
        const eng = Wire.text(body, 'engine').trim();
        if (!eng) throw new HttpFailure(400, 'bad_request');
        this.demoMachineEngine = eng;
        this.demoMachineEngineHosts = [eng];
        this.demoMachineEngineDefault = eng;
      }
      return this.machineData();
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'botmux' && method === 'PUT') {
      if (typeof body['on'] !== 'boolean') throw new HttpFailure(400, 'bad_request');
      this.demoMachineBotmux = body['on'] === true;
      return demoRecord(['on'], [this.demoMachineBotmux]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'storage' && parts[3] === 'trash' && method === 'POST') {
      return this.demoStorageTrash(body);
    }
    if (parts.length === 5 && parts[1] === DEMO_MACHINE && parts[2] === 'storage' && parts[3] === 'trash' && parts[4] === 'undo' && method === 'POST') {
      return this.demoStorageTrashUndo(body);
    }
    if (parts.length === 5 && parts[1] === DEMO_MACHINE && parts[2] === 'storage' && parts[3] === 'trash' && parts[4] === 'purge' && method === 'POST') {
      return this.demoStorageTrashPurge(body);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'cleanup' && method === 'POST') {
      return this.demoMachineCleanup(body);
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'spaces' && method === 'GET') {
      throw new HttpFailure(404, 'demo_unsupported');
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'spaces' && parts[3] === 'close' && method === 'POST') {
      return this.demoCloseSpace(body);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'chmod' && method === 'POST') {
      const targetPath = Wire.text(body, 'path');
      const nextMode = Wire.number(body, 'mode', -1);
      if (!targetPath || !safePath(targetPath) || !Number.isInteger(nextMode) || nextMode < 0 || nextMode > 0o777) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const cleanMode = nextMode & 0o777;
      this.fileModes.set(targetPath, cleanMode);
      return demoRecord(['path', 'mode'], [targetPath, cleanMode]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'write' && method === 'POST') {
      const targetPath = Wire.text(body, 'path');
      const text = typeof body['text'] === 'string' ? (body['text'] as string) : '';
      if (!targetPath || !safePath(targetPath)) throw new HttpFailure(400, 'demo_invalid_input');
      const existing = this.demoEditedFiles.get(targetPath);
      const curRev = existing ? Wire.text(existing, 'revision') : 'demo-rev-0';
      const curMtime = existing ? Wire.text(existing, 'mtime') : '2026-11-27T08:50:00Z';
      if (Wire.bool(body, 'create') && (existing || ['/demo/ReleaseDesk/README.md', '/demo/ReleaseDesk/CHANGELOG.md'].includes(targetPath))) {
        throw new HttpFailure(409, 'exists');
      }
      if (!Wire.bool(body, 'force') && Wire.text(body, 'revision') && Wire.text(body, 'revision') !== curRev) {
        const conflict = demoRecord(['code', 'error', 'revision', 'mtime'], ['file_changed', 'File changed remotely', curRev, curMtime]);
        throw new HttpFailure(409, 'file_changed', false, false, '', '', '', '', '', JSON.stringify(conflict));
      }
      const nextRev = 'demo-rev-' + (++this.counter);
      const nextMtime = new Date().toISOString();
      const nextSize = utf8Bytes(text);
      this.demoEditedFiles.set(targetPath, demoRecord(['text', 'revision', 'mtime', 'sha256', 'size'], [text, nextRev, nextMtime, demoSha256Hex(text), nextSize]));
      return demoRecord(['path', 'size', 'revision', 'mtime'], [targetPath, nextSize, nextRev, nextMtime]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'content' && method === 'PUT') {
      const targetPath = Wire.text(body, 'path');
      const text = typeof body['text'] === 'string' ? (body['text'] as string) : '';
      const expectedMtime = Wire.text(body, 'expected_mtime').trim();
      const expectedSha = Wire.text(body, 'expected_sha256').trim();
      if (!targetPath || !safePath(targetPath) || typeof body['text'] !== 'string' || !expectedMtime || !expectedSha) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const isSensitive = targetPath.endsWith('.env') || targetPath.includes('.ssh') || targetPath.includes('secret');
      if (isSensitive && !Wire.bool(body, 'confirm_sensitive')) {
        const sensitivePayload = demoRecord(['code', 'error', 'sensitive_reason'],
          ['machine_file_sensitive_confirm', 'explicit confirmation is required to modify or delete a sensitive file', 'sensitive_path']);
        throw new HttpFailure(412, 'machine_file_sensitive_confirm', false, false, '', '', '', '', '', JSON.stringify(sensitivePayload));
      }
      const preview = this.demoFilePreview(targetPath);
      const curRev = Wire.text(preview, 'revision', 'demo-rev-0');
      const curMtime = Wire.text(preview, 'mtime', '2026-11-27T08:50:00Z');
      const curSha = Wire.text(preview, 'sha256');
      const curSize = Wire.number(preview, 'size', 0);
      const expectedRev = Wire.text(body, 'expected_revision');
      if (expectedMtime !== curMtime || expectedSha.toLowerCase() !== curSha.toLowerCase() || (expectedRev && expectedRev !== curRev)) {
        const conflict = demoRecord(['code', 'error', 'mtime', 'sha256', 'revision', 'size'],
          ['file_changed', 'file was modified externally since it was opened', curMtime, curSha, curRev, curSize]);
        throw new HttpFailure(409, 'file_changed', false, false, '', '', '', '', '', JSON.stringify(conflict));
      }
      const nextRev = 'demo-rev-' + (++this.counter);
      const nextMtime = new Date().toISOString();
      const nextSize = utf8Bytes(text);
      const nextSha = demoSha256Hex(text);
      this.demoEditedFiles.set(targetPath, demoRecord(['text', 'revision', 'mtime', 'sha256', 'size'], [text, nextRev, nextMtime, nextSha, nextSize]));
      return demoRecord(['path', 'canonical_path', 'name', 'size', 'mode', 'perm', 'mtime', 'revision', 'sha256', 'sensitive', 'sensitive_reason'],
        [targetPath, targetPath, targetPath.split('/').pop() || 'file', nextSize, '-rw-r--r--', 0o644, nextMtime, nextRev, nextSha, isSensitive, isSensitive ? 'sensitive_path' : '']);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'mkdir' && method === 'POST') {
      const dir = Wire.text(body, 'dir').trim();
      const name = Wire.text(body, 'name').trim();
      if (!dir || !safePath(dir) || !name || name === '.' || name === '..' || /[\/\\\u0000]/.test(name)) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const targetPath = dir.replace(/\/+$/, '') + '/' + name;
      if (!this.demoCreatedDirs.includes(targetPath)) this.demoCreatedDirs.push(targetPath);
      return demoRecord(['path'], [targetPath]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'copy' && method === 'POST') {
      const paths = this.bodyStringArray(body, 'paths');
      const dir = Wire.text(body, 'dir');
      if (!paths.length || !dir || !safePath(dir)) throw new HttpFailure(400, 'demo_invalid_input');
      const explicitName = Wire.text(body, 'name').trim();
      for (const src of paths) {
        const base = explicitName || src.split('/').pop() || 'copy';
        const dst = dir.replace(/\/+$/, '') + '/' + base;
        const srcRead = this.demoFileRead(src);
        const text = Wire.text(srcRead, 'text');
        this.demoEditedFiles.set(dst, demoRecord(['text', 'revision', 'mtime', 'size'],
          [text, 'demo-rev-' + (++this.counter), new Date().toISOString(), utf8Bytes(text)]));
      }
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'zip' && method === 'POST') {
      const paths = this.bodyStringArray(body, 'paths');
      if (!paths.length || paths.length > 1000) throw new HttpFailure(400, 'demo_invalid_input');
      const dir = Wire.text(body, 'dir').trim() || '/tmp';
      const zipName = Wire.text(body, 'name').trim() || 'archive.zip';
      const outPath = dir.replace(/\/+$/, '') + '/' + zipName;
      const oid = Wire.text(body, 'operation_id') || ('demo-zip-' + (++this.counter));
      const zipRec = demoRecord(['path', 'name', 'size', 'files'], [outPath, zipName, Math.max(256, paths.length * 512), paths.length]);
      this.demoZipArchives.set(outPath, zipRec);
      this.demoFileOps.set(oid, demoRecord(
        ['id', 'kind', 'state', 'files_done', 'files_total', 'bytes_done', 'bytes_total', 'path', 'name'],
        [oid, 'zip', 'done', paths.length, paths.length, Wire.number(zipRec, 'size'), Wire.number(zipRec, 'size'), outPath, zipName]
      ));
      if (dir !== '/tmp') {
        this.demoEditedFiles.set(outPath, demoRecord(['text', 'revision', 'mtime', 'size'],
          ['PK\x03\x04demo-zip', 'demo-rev-' + (++this.counter), new Date().toISOString(), Wire.number(zipRec, 'size')]));
      }
      return zipRec;
    }
    if (parts.length === 5 && parts[1] === DEMO_MACHINE && parts[2] === 'files' && parts[3] === 'operations' && method === 'GET') {
      const op = this.demoFileOps.get(parts[4]);
      if (!op) throw new HttpFailure(404, 'no_such_operation');
      return cloneRecord(op);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'worktree' && method === 'POST') {
      const action = parts[3];
      if (action === 'status') {
        const cwd = Wire.text(body, 'cwd');
        const wt = this.demoAgentWorktrees.get(cwd);
        return demoRecord(['worktree', 'ours', 'path', 'branch', 'root', 'main_branch', 'dirty', 'unmerged'],
          [!!wt, !!wt, wt ? Wire.text(wt, 'path') : cwd, wt ? Wire.text(wt, 'branch') : 'main', '/demo/ReleaseDesk', 'main', 0, 0]);
      }
      if (action === 'add') {
        const cwd = Wire.text(body, 'cwd') || '/demo/ReleaseDesk';
        const hint = Wire.text(body, 'name_hint', 'agent').toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32) || 'agent';
        const branch = Wire.text(body, 'branch').trim() || ('persona/' + hint);
        const path = '/demo/ReleaseDesk/.worktrees/' + branch.replace(/\//g, '-');
        const created = demoRecord(['path', 'branch', 'root', 'workspace_id'], [path, branch, cwd, 'demo-ws-wt-' + (++this.counter)]);
        this.demoAgentWorktrees.set(path, created);
        return cloneRecord(created);
      }
      if (action === 'remove') {
        const wtPath = Wire.text(body, 'path');
        const existed = this.demoAgentWorktrees.delete(wtPath);
        return demoRecord(['removed', 'branch_deleted'], [existed, Wire.bool(body, 'delete_branch')]);
      }
    }
    if (parts.length === 3 && parts[1] === DEMO_MACHINE && parts[2] === 'panes') {
      if (method === 'GET') {
        return demoRecord(['hosts'], [cloneRecords(this.demoTerminalHosts)]);
      }
      if (method === 'POST') {
        const newPaneId = 'pane-' + (++this.counter);
        const host = this.demoTerminalHosts[0];
        const panes = Wire.rows(host, 'panes');
        panes.push(demoRecord(['pane', 'terminal', 'tab_id', 'workspace_id', 'agent', 'status', 'title', 'cwd', 'session_id', 'foreground', 'agent_session'],
          [newPaneId, 'pane:' + newPaneId, 'tab-1', 'ws-1', 'shell', 'idle', 'Shell ' + this.counter, Wire.text(body, 'cwd', '/demo/ReleaseDesk'), '', 'zsh', '']));
        host['panes'] = panes;
        return demoRecord(['pane', 'terminal'], [newPaneId, 'pane:' + newPaneId]);
      }
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'panes' && parts[3] === 'close' && method === 'POST') {
      const targetPane = Wire.text(body, 'pane');
      for (const host of this.demoTerminalHosts) {
        host['panes'] = Wire.rows(host, 'panes').filter((p: DemoRecord) => Wire.text(p, 'pane') !== targetPane);
      }
      return demoRecord([], []);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'panes' && parts[3] === 'close_finished' && method === 'POST') {
      const preview = Wire.bool(body, 'preview');
      const requested = Wire.text(body, 'panes') ? Wire.text(body, 'panes').split(',').filter((v: string) => !!v) : [];
      const closed: DemoRecord[] = [];
      for (const host of this.demoTerminalHosts) {
        const kept: DemoRecord[] = [];
        for (const p of Wire.rows(host, 'panes')) {
          const paneId = Wire.text(p, 'pane');
          const agentSid = Wire.text(p, 'agent_session');
          const sid = Wire.text(p, 'session_id');
          const isFinished = !!agentSid && !sid;
          const matches = isFinished && (!requested.length || requested.includes(paneId));
          if (matches) {
            closed.push(demoRecord(['pane', 'session_id'], [paneId, agentSid]));
            if (preview) kept.push(p);
          } else {
            kept.push(p);
          }
        }
        host['panes'] = kept;
      }
      return preview ? demoRecord(['closed', 'preview'], [closed, true]) : demoRecord(['closed'], [closed]);
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'tabs' && parts[3] === 'rename' && method === 'POST') {
      const tabId = Wire.text(body, 'tab_id').trim();
      const label = Wire.text(body, 'label').replace(/\s+/g, ' ').trim();
      if (!tabId || !label || Array.from(label).length > 80) throw new HttpFailure(400, 'demo_invalid_input');
      for (const host of this.demoTerminalHosts) {
        for (const tab of Wire.rows(host, 'tabs')) {
          if (Wire.text(tab, 'id') === tabId) tab['label'] = label;
        }
      }
      return demoRecord([], []);
    }
    if (parts.length === 5 && parts[1] === DEMO_MACHINE && parts[2] === 'claude' && parts[4] === 'takeover') {
      const sid = parts[3];
      const session = this.sessionsData.find((s: DemoRecord) => Wire.text(s, 'session_id', Wire.text(s, 'id')) === sid);
      if (!session) throw new HttpFailure(404, 'claude_takeover_unsupported');
      const caps = Wire.object(session, 'capabilities');
      const ct = Wire.object(caps, 'claude_takeover');
      const canResume = Object.keys(ct).length > 0 ? Wire.bool(ct, 'can_resume', true) : true;
      const running = Object.keys(ct).length > 0 ? Wire.bool(ct, 'running', false) : false;
      const reason = Wire.text(ct, 'reason');
      if (method === 'GET') {
        if (!canResume) {
          return demoRecord(['running', 'can_resume', 'reason'], [running, false, reason || 'unavailable']);
        }
        const token = 'demo-claude-tk-' + (++this.counter);
        this.demoClaudeTakeoverPlans.set(token, demoRecord(['session_id', 'running', 'can_resume'], [sid, running, true]));
        return demoRecord(['running', 'can_resume', 'token'], [running, true, token]);
      }
      if (method === 'POST') {
        const token = Wire.text(body, 'token').trim();
        const confirmStop = Wire.bool(body, 'confirm_stop', false);
        if (!token) throw new HttpFailure(400, 'bad_request');
        if (!confirmStop) throw new HttpFailure(409, 'claude_takeover_confirmation_required');
        const plan = this.demoClaudeTakeoverPlans.get(token);
        if (!plan || Wire.text(plan, 'session_id') !== sid) throw new HttpFailure(409, 'claude_takeover_expired');
        this.demoClaudeTakeoverPlans.delete(token);
        if (reason === 'writer_busy') throw new HttpFailure(409, 'claude_takeover_fork_only');
        const nextCaps = omitFields(caps, ['claude_takeover']);
        nextCaps['send'] = true;
        session['capabilities'] = nextCaps;
        session['read_only'] = false;
        session['state'] = 'idle';
        session['status'] = 'idle';
        return demoRecord(['session'], [cloneRecord(session)]);
      }
    }
    if (parts.length === 4 && parts[1] === DEMO_MACHINE && parts[2] === 'code-intel') {
      const op = parts[3];
      if (op === 'status' && method === 'GET') {
        return demoRecord(
          ['available', 'extension', 'contribution', 'name', 'capabilities', 'languages', 'roots'],
          [
            true,
            'lsp-kit',
            'lsp',
            'Language Server Kit',
            ['definition', 'implementation', 'references', 'hover', 'symbols'],
            [
              demoRecord(['lang', 'status', 'binary'], ['typescript', 'ok', 'typescript-language-server']),
              demoRecord(['lang', 'status', 'binary'], ['go', 'ok', 'gopls']),
              demoRecord(['lang', 'status', 'binary'], ['rust', 'missing', 'rust-analyzer'])
            ],
            ['/demo/ReleaseDesk']
          ]
        );
      }
      if (op === 'symbols' && method === 'POST') {
        const filePath = Wire.text(body, 'path').trim();
        if (!filePath.startsWith('/')) throw new HttpFailure(400, 'invalid');
        return demoRecord(['symbols'], [[
          demoRecord(['name', 'kind', 'detail', 'line', 'col', 'depth'], ['ReleaseChecklist', 'class', 'export class', 1, 1, 0]),
          demoRecord(['name', 'kind', 'container', 'line', 'col', 'depth'], ['verifyReady', 'method', 'ReleaseChecklist', 12, 3, 1])
        ]]);
      }
      if (['definition', 'implementation', 'references'].includes(op) && method === 'POST') {
        const filePath = Wire.text(body, 'path').trim();
        if (!filePath.startsWith('/')) throw new HttpFailure(400, 'invalid');
        return demoRecord(['locations', 'word'], [[
          demoRecord(['path', 'repo', 'rel', 'line', 'col', 'preview'], [filePath, '/demo/ReleaseDesk', 'README.md', 1, 1, 'export class ReleaseChecklist'])
        ], 'ReleaseChecklist']);
      }
      if (op === 'hover' && method === 'POST') {
        const filePath = Wire.text(body, 'path').trim();
        if (!filePath.startsWith('/')) throw new HttpFailure(400, 'invalid');
        return demoRecord(['text', 'markdown', 'word'], ['`class ReleaseChecklist`', true, 'ReleaseChecklist']);
      }
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private pushRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 2 && parts[1] === 'ln-mode') {
      if (method === 'GET') return demoRecord(['enabled'], [this.lnModeEnabled]);
      if (method === 'PUT') {
        if (typeof body['enabled'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.lnModeEnabled = body['enabled'] === true;
        return demoRecord(['enabled'], [this.lnModeEnabled]);
      }
    }
    if (parts.length === 2 && parts[1] === 'intercepts' && method === 'GET') {
      return demoRecord(['intercepts'], [cloneRecords(this.pushInterceptsData)]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private defaultDemoDevicePrefs(): DemoRecord {
    return demoRecord(
      ['input', 'done', 'live_activity', 'lock_details', 'mute_while_desktop', 'muted_managers', 'quiet', 'long_turn_seconds', 'done_delay_seconds'],
      [true, 'long', true, false, false, [], demoRecord(['enabled', 'start', 'end', 'tz'], [false, '23:00', '07:00', 'UTC']), 60, 60]
    );
  }

  private devicesRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'POST') {
      const deviceId = nonEmpty(Wire.text(body, 'device_id'), 256);
      this.registeredDevices.add(deviceId);
      if (!this.devicePrefsMap.has(deviceId)) {
        this.devicePrefsMap.set(deviceId, this.defaultDemoDevicePrefs());
      }
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 3 && parts[2] === 'prefs' && parts[1]) {
      const deviceId = nonEmpty(parts[1], 256);
      if (!this.devicePrefsMap.has(deviceId)) {
        this.devicePrefsMap.set(deviceId, this.defaultDemoDevicePrefs());
      }
      const current = this.devicePrefsMap.get(deviceId)!;
      if (method === 'GET') {
        const out = cloneRecord(current);
        out['translate'] = cloneRecord(this.demoTranslatePrefs);
        return out;
      }
      if (method === 'PUT') {
        const next = cloneRecord(current);
        const allowed = ['input', 'done', 'live_activity', 'lock_details', 'mute_while_desktop', 'muted_managers', 'quiet', 'translate'];
        if (Object.keys(body).some((k: string) => !allowed.includes(k))) {
          throw new HttpFailure(400, 'demo_invalid_input');
        }
        if (Wire.has(body, 'input')) {
          if (typeof body['input'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
          next['input'] = body['input'] === true;
        }
        if (Wire.has(body, 'done')) {
          const doneVal = Wire.text(body, 'done');
          if (!['off', 'long', 'always'].includes(doneVal)) throw new HttpFailure(400, 'demo_invalid_input');
          next['done'] = doneVal;
        }
        if (Wire.has(body, 'live_activity')) {
          if (typeof body['live_activity'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
          next['live_activity'] = body['live_activity'] === true;
        }
        if (Wire.has(body, 'lock_details')) {
          if (typeof body['lock_details'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
          next['lock_details'] = body['lock_details'] === true;
        }
        if (Wire.has(body, 'mute_while_desktop')) {
          if (typeof body['mute_while_desktop'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
          next['mute_while_desktop'] = body['mute_while_desktop'] === true;
        }
        if (Wire.has(body, 'muted_managers')) {
          const rawMuted = body['muted_managers'];
          if (!Array.isArray(rawMuted)) throw new HttpFailure(400, 'demo_invalid_input');
          const filtered: string[] = [];
          for (const item of rawMuted as Object[]) {
            if (typeof item !== 'string') throw new HttpFailure(400, 'demo_invalid_input');
            const trimmed = item.trim();
            if (trimmed === DEMO_MANAGER && !filtered.includes(trimmed)) {
              filtered.push(trimmed);
            }
          }
          next['muted_managers'] = filtered;
        }
        if (Wire.has(body, 'quiet')) {
          const rawQ = body['quiet'];
          if (!rawQ || typeof rawQ !== 'object' || Array.isArray(rawQ)) throw new HttpFailure(400, 'demo_invalid_input');
          const qObj = Wire.record(rawQ);
          const hhmm = /^([01]\d|2[0-3]):[0-5]\d$/;
          const start = Wire.text(qObj, 'start').trim();
          const end = Wire.text(qObj, 'end').trim();
          if (!hhmm.test(start) || !hhmm.test(end)) throw new HttpFailure(400, 'demo_invalid_input');
          const tz = Wire.text(qObj, 'tz').trim() || Wire.text(Wire.object(next, 'quiet'), 'tz', 'UTC');
          next['quiet'] = demoRecord(['enabled', 'start', 'end', 'tz'], [qObj['enabled'] === true, start, end, tz]);
        }
        if (Wire.has(body, 'translate')) {
          const incoming = Wire.object(body, 'translate');
          const nextTranslate = cloneRecord(this.demoTranslatePrefs);
          if (Wire.has(incoming, 'enabled')) nextTranslate['enabled'] = Wire.bool(incoming, 'enabled');
          if (Wire.has(incoming, 'target') && Wire.text(incoming, 'target').trim()) {
            nextTranslate['target'] = Wire.text(incoming, 'target').trim();
          }
          if (Wire.has(incoming, 'mail')) nextTranslate['mail'] = Wire.bool(incoming, 'mail');
          this.demoTranslatePrefs = nextTranslate;
        }
        this.devicePrefsMap.set(deviceId, next);
        const out = cloneRecord(next);
        out['ok'] = true;
        out['translate'] = cloneRecord(this.demoTranslatePrefs);
        return out;
      }
      throw new HttpFailure(405, 'demo_unsupported');
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoPhoneScreenRoute(body: DemoRecord): DemoRecord {
    const pair = Wire.text(body, 'pair').trim();
    const op = Wire.text(body, 'op').trim();
    if (!pair) throw new HttpFailure(400, 'bad_request');
    const portraitDisplay = demoRecord(['id', 'x', 'y', 'width', 'height', 'main', 'scale'],
      [2, 1512, 0, Math.max(320, Math.round(Wire.number(body, 'width', 390))), Math.max(500, Math.round(Wire.number(body, 'height', 844))), false, 2]);
    const mainDisplay = demoRecord(['id', 'x', 'y', 'width', 'height', 'main', 'scale'], [1, 0, 0, 1512, 982, true, 2]);
    const mkWin = (pid: number, win: number, app: string, bundle: string, title: string, minimized: boolean): DemoRecord =>
      demoRecord(['pid', 'window', 'app', 'bundle', 'title', 'minimized', 'placed'],
        [pid, win, app, bundle, title, minimized, this.demoPhoneScreenPlacedKey === String(pid) + '/' + String(win)]);
    const windows: DemoRecord[] = [
      mkWin(410, 1001, 'Visual Studio Code', 'com.microsoft.VSCode', 'persona — ComputerScreenPage.ets', false),
      mkWin(512, 1002, 'Safari', 'com.apple.Safari', 'Release Readiness Checklist', false),
      mkWin(620, 1003, 'Terminal', 'com.apple.Terminal', 'hvigorw assembleHap', true)
    ];
    if (op === 'start') {
      this.demoPhoneScreenActive = true;
      return demoRecord(['display', 'displays'], [portraitDisplay, [mainDisplay, portraitDisplay]]);
    }
    if (op === 'windows') {
      return demoRecord(['windows'], [windows]);
    }
    if (op === 'place') {
      const pid = Math.floor(Wire.number(body, 'pid', 0));
      const winId = Math.floor(Wire.number(body, 'window', 0));
      const found = windows.find((w: DemoRecord) => Wire.number(w, 'pid') === pid && Wire.number(w, 'window') === winId);
      if (!found) throw new HttpFailure(404, 'window_gone');
      this.demoPhoneScreenPlacedKey = String(pid) + '/' + String(winId);
      found['placed'] = true;
      return demoRecord(['display', 'displays', 'placed'], [portraitDisplay, [mainDisplay, portraitDisplay], found]);
    }
    if (op === 'stop') {
      this.demoPhoneScreenActive = false;
      this.demoPhoneScreenPlacedKey = '';
      return demoRecord(['ok'], [true]);
    }
    throw new HttpFailure(400, 'bad_request');
  }

  private demoDoctorReport(justFixed: boolean): DemoRecord {
    const stale = !this.demoDoctorFixed;
    const checks: DemoRecord[] = [
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['node.sock', 'ok', '', 'Node socket listening', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['command-paths', 'ok', '', 'All command paths resolved', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['claude-settings.json', stale ? 'warn' : 'ok', stale ? 'stale' : 'current', stale ? 'Generated hooks file is out of date' : 'Generated hooks file is up to date', stale ? 'Run repair to regenerate' : '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['mcp.json', 'ok', 'current', 'MCP config matches current build', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['herdr', 'ok', '', 'herdr 0.9.4 running', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['agent-plugin', 'ok', 'current', 'Persona skill plugin current', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['claude-version', 'ok', '', 'Claude Code 2.1.x', '', []]),
      demoRecord(['name', 'status', 'state', 'detail', 'hint', 'items'], ['runtime.sock', 'ok', '', 'Runtime socket ready', '', []])
    ];
    return demoRecord(['ok', 'dir', 'checks', 'fixed'], [!stale, '/demo/home/.persona', checks, justFixed ? ['claude-settings.json'] : []]);
  }

  private demoStorageTrash(body: DemoRecord): DemoRecord {
    const paths = Wire.strings(body, 'paths');
    const dryRun = Wire.bool(body, 'dry_run', false);
    const confirm = Wire.bool(body, 'confirm', false);
    if (paths.length === 0) throw new HttpFailure(400, 'bad_request');
    if (!dryRun && !confirm) throw new HttpFailure(400, 'confirmation_required');
    const gb = 1024 * 1024 * 1024;
    const items: DemoRecord[] = [];
    let pendingBytes = 0;
    for (const p of paths) {
      if (p.includes('.ssh') || p.includes('.persona')) {
        items.push(demoRecord(['path', 'display', 'bytes', 'status', 'refusal'], [p, p, 0, 'refused', 'credentials']));
        continue;
      }
      const bytes = p.endsWith('archive.tar.gz') ? 4 * gb : p.endsWith('Downloads') ? 12 * gb : 2 * gb;
      const display = p.startsWith('/demo/home/') ? '~/' + p.slice('/demo/home/'.length) : p;
      if (dryRun) {
        items.push(demoRecord(['path', 'display', 'bytes', 'status'], [p, display, bytes, 'preview']));
        pendingBytes += bytes;
      } else {
        const trashId = 'trash-' + String(++this.counter);
        this.demoTrashedPaths.set(trashId, demoRecord(['path', 'display', 'bytes'], [p, display, bytes]));
        items.push(demoRecord(['path', 'display', 'bytes', 'status', 'trash_id'], [p, display, bytes, 'trashed', trashId]));
        pendingBytes += bytes;
      }
    }
    return demoRecord(
      ['machine_id', 'dry_run', 'freed_bytes', 'pending_bytes', 'available_before', 'available_after', 'items'],
      [DEMO_MACHINE, dryRun, 0, pendingBytes, 588 * gb, 588 * gb, items]
    );
  }

  private demoStorageTrashUndo(body: DemoRecord): DemoRecord {
    const ids = Wire.strings(body, 'trash_ids');
    if (ids.length === 0) throw new HttpFailure(400, 'bad_request');
    const restored: DemoRecord[] = [];
    for (const id of ids) {
      const entry = this.demoTrashedPaths.get(id);
      if (entry) {
        restored.push(demoRecord(['path'], [Wire.text(entry, 'path')]));
        this.demoTrashedPaths.delete(id);
      }
    }
    return demoRecord(['machine_id', 'restored'], [DEMO_MACHINE, restored]);
  }

  private demoStorageTrashPurge(body: DemoRecord): DemoRecord {
    const ids = Wire.strings(body, 'trash_ids');
    if (ids.length === 0) throw new HttpFailure(400, 'bad_request');
    if (!Wire.bool(body, 'confirm', false)) throw new HttpFailure(400, 'confirmation_required');
    const gb = 1024 * 1024 * 1024;
    const items: DemoRecord[] = [];
    let freed = 0;
    for (const id of ids) {
      const entry = this.demoTrashedPaths.get(id);
      if (entry) {
        freed += Wire.number(entry, 'bytes', 0);
        this.demoTrashedPaths.delete(id);
        items.push(demoRecord(['trash_id', 'status'], [id, 'purged']));
      } else {
        items.push(demoRecord(['trash_id', 'status'], [id, 'missing']));
      }
    }
    return demoRecord(
      ['machine_id', 'freed_bytes', 'available_before', 'available_after', 'items'],
      [DEMO_MACHINE, freed, 588 * gb, 588 * gb + freed, items]
    );
  }

  private demoMachineCleanup(body: DemoRecord): DemoRecord {
    const ids = Wire.strings(body, 'ids');
    if (ids.length === 0) throw new HttpFailure(400, 'bad_request');
    const gb = 1024 * 1024 * 1024;
    const mb = 1024 * 1024;
    const sizes: Record<string, number> = {
      'hvigor': 14 * gb,
      'cargo': 9 * gb,
      'swiftpm': 420 * mb
    };
    let freed = 0;
    const items: DemoRecord[] = [];
    for (const id of ids) {
      const bytes = this.demoCleanedCaches.has(id) ? 0 : (sizes[id] || 512 * mb);
      this.demoCleanedCaches.add(id);
      freed += bytes;
      items.push(demoRecord(['id', 'bytes', 'status'], [id, bytes, 'cleaned']));
    }
    return demoRecord(['freed_bytes', 'items'], [freed, items]);
  }

  private demoStorageUsage(requestedPath: string, rescan: boolean): DemoRecord {
    const clean = (requestedPath || '').trim();
    const gb = 1024 * 1024 * 1024;
    const mb = 1024 * 1024;
    const trashedSet = new Set<string>();
    this.demoTrashedPaths.forEach((v: DemoRecord) => { trashedSet.add(Wire.text(v, 'path')); });
    const node = (
      id: string,
      name: string,
      path: string,
      display: string,
      kind: string,
      key: string,
      category: string,
      bytes: number,
      hasChildren: boolean,
      children: DemoRecord[],
      canTrash: boolean = false,
      canOffload: boolean = false,
      cacheId: string = '',
      cacheInUse: boolean = false,
      app?: DemoRecord
    ): DemoRecord => {
      const rec = demoRecord(
        ['id', 'name', 'path', 'display', 'kind', 'key', 'category', 'bytes', 'has_children', 'partial', 'children', 'can_trash', 'can_offload'],
        [id, name, path, display, kind, key, category, bytes, hasChildren, false, children, canTrash, canOffload]
      );
      if (cacheId) rec['cache_id'] = cacheId;
      if (cacheInUse) rec['cache_in_use'] = true;
      if (app) rec['app'] = app;
      return rec;
    };
    const home = '/demo/home';
    const volume = demoRecord(['mount', 'total_bytes', 'used_bytes', 'free_bytes'], ['/', 1000 * gb, 412 * gb, 588 * gb]);
    const projectsChildren: DemoRecord[] = [
      node('/demo/home/Projects/persona', 'persona', '/demo/home/Projects/persona', '~/Projects/persona', 'dir', '', 'personal', 36 * gb, false, [], false, true),
      node('/demo/home/Projects/releasedesk', 'releasedesk', '/demo/home/Projects/releasedesk', '~/Projects/releasedesk', 'dir', '', 'personal', 18 * gb, false, [], false, true)
    ];
    if (!trashedSet.has('/demo/home/Projects/archive.tar.gz')) {
      projectsChildren.push(
        node('/demo/home/Projects/archive.tar.gz', 'archive.tar.gz', '/demo/home/Projects/archive.tar.gz', '~/Projects/archive.tar.gz', 'file', '', 'personal', 4 * gb, false, [], true, true)
      );
    }
    const cacheChildren: DemoRecord[] = [
      node('/demo/home/Library/Caches/hvigor', 'hvigor', '/demo/home/Library/Caches/hvigor', '~/Library/Caches/hvigor', 'dir', '', 'cache', this.demoCleanedCaches.has('hvigor') ? 0 : 14 * gb, false, [], false, false, 'hvigor', false),
      node('/demo/home/Library/Caches/cargo', 'cargo', '/demo/home/Library/Caches/cargo', '~/Library/Caches/cargo', 'dir', '', 'cache', this.demoCleanedCaches.has('cargo') ? 0 : 9 * gb, false, [], false, false, 'cargo', true),
      node('/demo/home/Library/Caches/swiftpm', 'swiftpm', '/demo/home/Library/Caches/swiftpm', '~/Library/Caches/swiftpm', 'dir', '', 'cache', this.demoCleanedCaches.has('swiftpm') ? 0 : 420 * mb, false, [], false, false, 'swiftpm', false)
    ];
    const homeChildren: DemoRecord[] = [
      node('/demo/home/Projects', 'Projects', '/demo/home/Projects', '~/Projects', 'dir', '', 'personal', 58 * gb, true, projectsChildren),
      node('/demo/home/Library/Caches', 'Library/Caches', '/demo/home/Library/Caches', '~/Library/Caches', 'dir', '', 'cache', 24 * gb, true, cacheChildren),
      node('/demo/home/Downloads', 'Downloads', '/demo/home/Downloads', '~/Downloads', 'dir', '', 'personal', 12 * gb, false, [], true, true)
    ];
    const appsChildren: DemoRecord[] = [
      node('/Applications/DevEco-Studio.app', 'DevEco Studio', '/Applications/DevEco-Studio.app', '/Applications/DevEco-Studio.app', 'app', '', 'apps', 19 * gb, false, [], false, false, '', false,
        demoRecord(['bundle_id', 'version'], ['com.huawei.deveco.studio', '6.0.0'])),
      node('/Applications/Xcode.app', 'Xcode', '/Applications/Xcode.app', '/Applications/Xcode.app', 'app', '', 'apps', 34 * gb, false, [], false, false, '', false,
        demoRecord(['bundle_id', 'version'], ['com.apple.dt.Xcode', '16.2']))
    ];
    const rootChildren: DemoRecord[] = [
      node('group:home', 'Personal Files', '/demo/home', '~', 'group', 'home', 'personal', 194 * gb, true, homeChildren),
      node('group:apps', 'Apps', '/Applications', '/Applications', 'group', 'apps', 'apps', 96 * gb, true, appsChildren),
      node('group:appdata', 'App Data', '/demo/home/Library/Application Support', '~/Library/Application Support', 'group', 'appdata', 'appdata', 52 * gb, false, []),
      node('group:system', 'System', '', '', 'group', 'system', 'system', 70 * gb, false, []),
      node('group:free', 'Free Space', '', '', 'free', 'free', 'free', 588 * gb, false, [])
    ];
    let selected = node('root', 'My Mac', '', '', 'root', '', 'other', 1000 * gb, true, rootChildren);
    if (clean === '/demo/home') {
      selected = node('/demo/home', 'Personal Files', '/demo/home', '~', 'dir', 'home', 'personal', 194 * gb, true, homeChildren);
    } else if (clean === '/demo/home/Projects') {
      selected = node('/demo/home/Projects', 'Projects', '/demo/home/Projects', '~/Projects', 'dir', '', 'personal', 58 * gb, true, projectsChildren);
    } else if (clean === '/demo/home/Library/Caches') {
      selected = node('/demo/home/Library/Caches', 'Caches', '/demo/home/Library/Caches', '~/Library/Caches', 'dir', '', 'cache', 24 * gb, true, cacheChildren);
    } else if (clean === '/Applications') {
      selected = node('/Applications', 'Apps', '/Applications', '/Applications', 'dir', 'apps', 'apps', 96 * gb, true, appsChildren);
    }
    const nowSec = Math.floor(Date.now() / 1000);
    return demoRecord(
      ['machine_id', 'at', 'os', 'path', 'state', 'partial', 'cached', 'scanned_at', 'duration_ms', 'home', 'volume', 'node'],
      [DEMO_MACHINE, nowSec, 'darwin', clean, 'ready', false, !rescan, nowSec, rescan ? 180 : 12, home, volume, selected]
    );
  }

  private demoFileStat(requestedPath: string): DemoRecord {
    const clean = safePath(requestedPath) ? requestedPath : '/demo/ReleaseDesk/README.md';
    const isDir = ['/demo/ReleaseDesk', '/demo/ReleaseDesk/src', '/demo/ReleaseDesk/tests', '/demo/Notes'].includes(clean);
    const defaultMode = isDir ? 0o755 : 0o644;
    const mode = this.fileModes.get(clean) ?? defaultMode;
    const size = isDir ? 0 : (clean.endsWith('CHANGELOG.md') ? 1840 : clean.endsWith('release.ts') ? 1420 : 1290);
    const stat = demoRecord(
      ['path', 'kind', 'size', 'mode', 'owner', 'group', 'mtime', 'ctime', 'birthtime', 'symlink', 'mime'],
      [clean, isDir ? 'dir' : 'file', size, mode, 'demo', 'staff',
        '2026-11-27T08:50:00Z', '2026-11-27T08:45:00Z', '2026-11-20T10:00:00Z', false,
        isDir ? '' : clean.endsWith('.ts') ? 'text/typescript' : 'text/markdown']
    );
    if (isDir) {
      stat['items'] = clean === '/demo/ReleaseDesk' ? 5 : 2;
      stat['items_more'] = false;
    }
    return demoRecord(['stats'], [[stat]]);
  }

  private allMetricsRoute(method: string): DemoRecord {
    if (method !== 'GET') throw new HttpFailure(404, 'demo_unsupported');
    return demoRecord(['machines'], [[this.demoMachineMetrics('1h')]]);
  }

  private agentsRoute(parts: string[], method: string, body: DemoRecord = {}): DemoRecord {
    if (parts.length === 1 && method === 'GET') return demoRecord(['sources'], [[]]);
    if (parts.length === 2 && parts[1] === 'triage') {
      if (method === 'GET') return cloneRecord(this.triageSwitchesData);
      if (method === 'PUT') {
        const boolKeys = ['enabled', 'decide', 'auto_continue', 'wake', 'reply_reminder', 'closeout', 'closeout_ask', 'tool_loop', 'transient_retry'];
        for (const key of boolKeys) {
          if (Wire.has(body, key)) {
            if (typeof body[key] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
            this.triageSwitchesData[key] = body[key] === true;
          }
        }
        if (Wire.has(body, 'reply_reminder_minutes')) {
          const mins = Number(body['reply_reminder_minutes']);
          if (!Number.isInteger(mins) || mins < 0) throw new HttpFailure(400, 'demo_invalid_input');
          this.triageSwitchesData['reply_reminder_minutes'] = mins === 0 ? 30 : mins;
        }
        return cloneRecord(this.triageSwitchesData);
      }
    }
    if (parts.length === 3 && parts[1] === 'turn-changes' && parts[2] === 'settings') {
      if (method === 'PUT' && typeof body['shown'] === 'boolean') {
        this.turnChangesShownEnabled = body['shown'] === true;
        this.turnChangesConfigured = true;
      }
      return demoRecord(['shown', 'configured', 'can_write'], [this.turnChangesShownEnabled, this.turnChangesConfigured, true]);
    }
    if (parts.length === 2 && parts[1] === 'display-settings') {
      if (method === 'GET') {
        return demoRecord(['show_botmux', 'configured', 'use_herdr_tab_name', 'keep_seen_unread'], [false, false, false, this.keepSeenUnreadEnabled]);
      }
      if (method === 'PUT') {
        if (typeof body['keep_seen_unread'] === 'boolean') {
          this.keepSeenUnreadEnabled = body['keep_seen_unread'] === true;
        }
        return demoRecord(['show_botmux', 'configured', 'use_herdr_tab_name', 'keep_seen_unread'], [false, false, false, this.keepSeenUnreadEnabled]);
      }
    }
    if (parts.length === 2 && parts[1] === 'sessions' && method === 'GET') return demoRecord(['sessions', 'total', 'hasMore'], [[], 0, false]);
    if (parts.length === 2 && parts[1] === 'hidden' && method === 'GET') return demoRecord(['sessions'], [[]]);
    if (parts.length === 4 && parts[1] === 'sessions' && ['hide', 'unhide'].includes(parts[3]) && method === 'POST') return demoRecord(['ok'], [true]);
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoUsageTokens(input: number, cacheWrite: number, cacheRead: number, output: number, req: number): DemoRecord {
    return demoRecord(['in', 'cache_write', 'cache_read', 'out', 'req'], [input, cacheWrite, cacheRead, output, req]);
  }

  private demoUsageDaysList(count: number): DemoRecord[] {
    const out: DemoRecord[] = [];
    const anchor = Date.UTC(2026, 10, 27);
    for (let i = count - 1; i >= 0; i--) {
      const d = new Date(anchor - i * 86400000);
      const dateStr = String(d.getUTCFullYear()).padStart(4, '0') + '-' + String(d.getUTCMonth() + 1).padStart(2, '0') + '-' + String(d.getUTCDate()).padStart(2, '0');
      const wave = (i * 7 + 3) % 11;
      const active = i % 9 !== 4;
      const input = active ? 42000 + wave * 18000 : 0;
      const cacheWrite = active ? 28000 + wave * 9000 : 0;
      const cacheRead = active ? 480000 + wave * 190000 : 0;
      const output = active ? 16000 + wave * 6500 : 0;
      const req = active ? 18 + wave * 4 : 0;
      out.push(demoRecord(['date', 'in', 'cache_write', 'cache_read', 'out', 'req'], [dateStr, input, cacheWrite, cacheRead, output, req]));
    }
    return out;
  }

  private demoUsageProjectsList(): DemoRecord[] {
    const p1 = demoRecord(['key', 'kind', 'group', 'name', 'host', 'machines', 'share', 'tokens'], [
      'git:example.test/example/releasedesk', 'repo', 'development', 'example/releasedesk', 'example.test', 1, 0.58,
      this.demoUsageTokens(240000, 120000, 2850000, 96000, 84)
    ]);
    const p2 = demoRecord(['key', 'kind', 'group', 'name', 'host', 'machines', 'share', 'tokens'], [
      'local:notes', 'local', 'development', 'notes', '', 1, 0.24,
      this.demoUsageTokens(96000, 48000, 1180000, 42000, 36)
    ]);
    const p3 = demoRecord(['key', 'kind', 'group', 'name', 'host', 'machines', 'share', 'tokens'], [
      'folder:Docs', 'folder', 'other', 'Docs', '', 1, 0.11,
      this.demoUsageTokens(44000, 21000, 520000, 18000, 17)
    ]);
    const p4 = demoRecord(['key', 'kind', 'group', 'name', 'host', 'machines', 'share', 'tokens'], [
      'assistant', 'assistant', 'other', '', '', 1, 0.07,
      this.demoUsageTokens(28000, 12000, 310000, 14000, 14)
    ]);
    return [p1, p2, p3, p4];
  }

  private usageRoute(parts: string[], query: Record<string, string>, method: string): DemoRecord {
    if (parts.length === 2 && parts[1] === 'windows' && method === 'GET') {
      const now = Date.now();
      const iso = (offsetMs: number): string => new Date(now + offsetMs).toISOString();
      const claude = demoRecord(['id', 'provider', 'name', 'plan', 'sampled_at', 'stale_at', 'stale', 'local', 'machines', 'sources', 'windows'], [
        'demo-claude', 'claude', 'Claude', 'Max', iso(-20000), iso(3600000), false, false, ['My Mac'], ['oauth'], [
          demoRecord(['label', 'used_percent', 'resets_at', 'window_minutes'], ['5h', 34, iso(3.2 * 3600000), 300]),
          demoRecord(['label', 'used_percent', 'resets_at', 'window_minutes'], ['7d', 52, iso(92 * 3600000), 10080])
        ]
      ]);
      const codex = demoRecord(['id', 'provider', 'name', 'plan', 'sampled_at', 'stale_at', 'stale', 'local', 'machines', 'sources', 'windows'], [
        'demo-codex', 'codex', 'Codex', 'Pro', iso(-35000), iso(3600000), false, false, ['My Mac'], ['cli'], [
          demoRecord(['label', 'used_percent', 'resets_at', 'window_minutes'], ['5h', 18, iso(4.1 * 3600000), 300]),
          demoRecord(['label', 'used_percent', 'resets_at', 'window_minutes'], ['7d', 41, iso(116 * 3600000), 10080])
        ]
      ]);
      return demoRecord(['accounts'], [[claude, codex]]);
    }
    if (parts.length === 2 && parts[1] === 'days' && method === 'GET') {
      const count = Math.max(1, Math.min(371, Number(query['days'] || '84') || 84));
      return demoRecord(['usage'], [demoRecord(['zone', 'stored', 'days'], ['UTC', true, this.demoUsageDaysList(count)])]);
    }
    if (parts.length === 2 && parts[1] === 'hours' && method === 'GET') {
      const total = this.demoUsageTokens(408000, 201000, 4860000, 170000, 151);
      const machines = [
        demoRecord(['id', 'name', 'in', 'cache_write', 'cache_read', 'out', 'req'], [DEMO_MACHINE, 'My Mac', 298000, 146000, 3540000, 124000, 109]),
        demoRecord(['id', 'name', 'in', 'cache_write', 'cache_read', 'out', 'req'], ['demo-linux-box', 'Build Linux', 110000, 55000, 1320000, 46000, 42])
      ];
      const agents = [
        demoRecord(['agent', 'in', 'cache_write', 'cache_read', 'out', 'req'], ['claude', 280000, 140000, 3400000, 115000, 102]),
        demoRecord(['agent', 'in', 'cache_write', 'cache_read', 'out', 'req'], ['codex', 128000, 61000, 1460000, 55000, 49])
      ];
      const hours: DemoRecord[] = [];
      const baseMs = Date.UTC(2026, 10, 27, 0, 0, 0);
      for (let h = 0; h < 24; h++) {
        const ts = Math.floor((baseMs + h * 3600000) / 1000);
        const wave = h >= 8 && h <= 22 ? 1 + ((h * 5 + 2) % 7) : (h % 3 === 0 ? 1 : 0);
        const input = wave * 8500;
        const cw = wave * 4200;
        const cr = wave * 95000;
        const output = wave * 3400;
        const req = wave * 4;
        hours.push(demoRecord(['t', 'date', 'hour', 'in', 'cache_write', 'cache_read', 'out', 'req'], ['2026-11-27', '2026-11-27', h, input, cw, cr, output, req]));
        hours[hours.length - 1]['t'] = ts;
      }
      const usualHours: number[] = [];
      for (let h = 0; h < 24; h++) usualHours.push(h >= 9 && h <= 21 ? 165000 : 32000);
      const pace = demoRecord(
        ['today', 'usual_by_now', 'usual_day', 'projected', 'days', 'usual_hours'],
        [1267000, 1050000, 2520000, 2737000, 7, usualHours]
      );
      return demoRecord(['usage'], [demoRecord(['zone', 'stored', 'hours', 'machines', 'agents', 'total', 'pace'], ['UTC', true, hours, machines, agents, total, pace])]);
    }
    if (parts.length === 2 && parts[1] === 'projects' && method === 'GET') {
      const projects7 = this.demoUsageProjectsList();
      const projects3 = projects7.slice(0, 3);
      const projects1 = projects7.slice(0, 2);
      const ranges = [
        demoRecord(['days', 'total', 'projects', 'not_split'], [1, this.demoUsageTokens(184000, 41000, 980000, 62000, 24), projects1, this.demoUsageTokens(6000, 2000, 42000, 3000, 2)]),
        demoRecord(['days', 'total', 'projects', 'not_split'], [3, this.demoUsageTokens(290000, 130000, 2800000, 112000, 72), projects3, this.demoUsageTokens(12000, 5000, 88000, 5000, 5)]),
        demoRecord(['days', 'total', 'projects', 'not_split'], [7, this.demoUsageTokens(408000, 201000, 4860000, 170000, 151), projects7, this.demoUsageTokens(18000, 9000, 120000, 7000, 7)])
      ];
      return demoRecord(['usage'], [demoRecord(['zone', 'stored', 'ranges'], ['UTC', true, ranges])]);
    }
    if (parts.length === 3 && parts[1] === 'projects' && parts[2] === 'detail' && method === 'GET') {
      const key = query['key'] || '';
      const projects = this.demoUsageProjectsList();
      const match = projects.find((p: DemoRecord) => Wire.text(p, 'key') === key) || projects[0];
      const tok = Wire.object(match, 'tokens');
      const primaryTok = this.demoUsageTokens(
        Math.round(Wire.number(tok, 'in', 100000) * 0.72),
        Math.round(Wire.number(tok, 'cache_write', 50000) * 0.72),
        Math.round(Wire.number(tok, 'cache_read', 1000000) * 0.72),
        Math.round(Wire.number(tok, 'out', 40000) * 0.72),
        Math.max(1, Math.round(Wire.number(tok, 'req', 30) * 0.72))
      );
      const secondaryTok = this.demoUsageTokens(
        Math.max(0, Wire.number(tok, 'in', 100000) - Wire.number(primaryTok, 'in', 0)),
        Math.max(0, Wire.number(tok, 'cache_write', 50000) - Wire.number(primaryTok, 'cache_write', 0)),
        Math.max(0, Wire.number(tok, 'cache_read', 1000000) - Wire.number(primaryTok, 'cache_read', 0)),
        Math.max(0, Wire.number(tok, 'out', 40000) - Wire.number(primaryTok, 'out', 0)),
        Math.max(1, Wire.number(tok, 'req', 30) - Wire.number(primaryTok, 'req', 0))
      );
      const projectHours: DemoRecord[] = [];
      const baseMs = Date.UTC(2026, 10, 27, 0, 0, 0);
      for (let h = 0; h < 24; h++) {
        const ts = Math.floor((baseMs + h * 3600000) / 1000);
        const weight = h >= 9 && h <= 21 ? ((h * 3 + 1) % 5) + 1 : 0;
        projectHours.push(demoRecord(['t', 'hour', 'tokens'], [
          ts, h, this.demoUsageTokens(weight * 4200, weight * 2100, weight * 52000, weight * 1800, weight * 2)
        ]));
      }
      const breakdown = (days: number): DemoRecord => demoRecord(
        ['days', 'total', 'share', 'cache_hit', 'machines', 'agents', 'models', 'launchers', 'places'],
        [
          days,
          cloneRecord(tok),
          Wire.number(match, 'share', 0.5),
          0.88,
          [
            demoRecord(['key', 'name', 'tokens'], [DEMO_MACHINE, 'My Mac', cloneRecord(primaryTok)]),
            demoRecord(['key', 'name', 'tokens'], ['demo-linux-box', 'Build Linux', cloneRecord(secondaryTok)])
          ],
          [
            demoRecord(['key', 'name', 'tokens'], ['claude', 'Claude', cloneRecord(primaryTok)]),
            demoRecord(['key', 'name', 'tokens'], ['codex', 'Codex', cloneRecord(secondaryTok)])
          ],
          [
            demoRecord(['key', 'name', 'tokens'], ['claude-sonnet-4-6', 'Claude Sonnet 4.6', cloneRecord(primaryTok)]),
            demoRecord(['key', 'name', 'tokens'], ['gpt-5.3-codex', 'GPT-5.3 Codex', cloneRecord(secondaryTok)])
          ],
          [
            demoRecord(['key', 'name', 'tokens'], ['claude', 'Claude Code', cloneRecord(primaryTok)]),
            demoRecord(['key', 'name', 'tokens'], ['', '', cloneRecord(secondaryTok)])
          ],
          [
            demoRecord(['machine', 'machine_name', 'place', 'worktree', 'tokens'], [DEMO_MACHINE, 'My Mac', '/demo/ReleaseDesk', false, cloneRecord(primaryTok)]),
            demoRecord(['machine', 'machine_name', 'place', 'worktree', 'tokens'], ['demo-linux-box', 'Build Linux', '/demo/ReleaseDesk/.worktrees/perf', true, cloneRecord(secondaryTok)])
          ]
        ]
      );
      return demoRecord(['usage'], [demoRecord(['zone', 'stored', 'project', 'ranges', 'days', 'hours'], [
        'UTC', true, cloneRecord(match), [breakdown(1), breakdown(3), breakdown(7)], this.demoUsageDaysList(7), projectHours
      ])]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoMachineMetrics(range: string): DemoRecord {
    const now = Math.floor(Date.now() / 1000);
    const span = range === '24h' ? 86400 : range === '6h' ? 21600 : 3600;
    const step = Math.floor(span / 24);
    const points: DemoRecord[] = [];
    for (let i = 0; i <= 24; i++) {
      const t = now - (24 - i) * step;
      const cpu = Math.round((20 + 11 * Math.sin(i * 0.45) + 4 * Math.cos(i * 0.9)) * 10) / 10;
      const mem = Math.round((18.2 + 0.8 * Math.sin(i * 0.3)) * 1024 * 1024 * 1024);
      const load = Math.round((1.8 + 0.7 * Math.sin(i * 0.4)) * 100) / 100;
      const rx = Math.round(310000 + 180000 * Math.abs(Math.sin(i * 0.55)));
      const tx = Math.round(92000 + 55000 * Math.abs(Math.cos(i * 0.55)));
      points.push(demoRecord(['t', 'cpu', 'mem', 'load', 'rx', 'tx'], [t, cpu, mem, load, rx, tx]));
    }
    const system = demoRecord(['os', 'distro', 'name', 'version', 'cores', 'memory'],
      ['darwin', 'macos', 'macOS Sequoia', '15.6', 12, 38654705664]);
    const latest = demoRecord(['cpu', 'cores', 'load', 'mem_used', 'mem_total', 'disk_used', 'disk_total', 'net_rx', 'net_tx', 'gpus', 'problems'],
      [28.4, [24, 38, 15, 62, 19, 44, 28, 31, 12, 18, 22, 16], 2.4, 19327352832, 38654705664, 412316860416, 1000204886016, 485000, 142000,
        [demoRecord(['index', 'name', 'utilization_percent', 'memory_used_bytes', 'memory_total_bytes', 'temp_c'], [0, 'NVIDIA RTX 4090', 38.5, 8589934592, 25769803776, 54])],
        [
          demoRecord(['kind', 'severity', 'used', 'limit', 'culprit', 'culprit_count'], ['processes', 'warning', 2410, 2666, 'ExampleHelper', 312]),
          demoRecord(['kind', 'severity', 'used', 'limit'], ['open_files', 'warning', 9310, 10240])
        ]]);
    const today = demoRecord(['in', 'out', 'cache_write', 'cache_read'], [184000, 62000, 41000, 980000]);
    const usage = demoRecord(['per_minute', 'today', 'recent'], [12400, today, [8200, 9600, 11200, 10800, 13400, 12900, 11800, 12400]]);
    return demoRecord(['machine_id', 'system', 'latest', 'points', 'usage'], [DEMO_MACHINE, system, latest, points, usage]);
  }

  private demoDirectory(requestedPath: string): DemoRecord {
    const clean = safePath(requestedPath) ? requestedPath : '/demo/ReleaseDesk';
    const entry = (name: string, dir: boolean, size: number): DemoRecord =>
      demoRecord(['name', 'dir', 'symlink', 'link_target', 'link_broken', 'size', 'mtime', 'ignored'],
        [name, dir, false, '', false, size, '2026-11-27T08:50:00Z', false]);
    const rows: DemoRecord[] = clean === '/demo/Notes'
      ? [entry('architecture.md', false, 2480), entry('release-checklist.md', false, 1640)]
      : clean.endsWith('/src')
        ? [entry('release.ts', false, 1420), entry('index.ts', false, 680)]
        : clean.endsWith('/tests')
          ? [entry('release.test.ts', false, 1920)]
          : [
              entry('src', true, 0),
              entry('tests', true, 0),
              entry('CHANGELOG.md', false, 1840),
              entry('README.md', false, 1290),
              entry('package.json', false, 540),
              entry('metrics.csv', false, utf8Bytes(DEMO_METRICS_CSV)),
              entry('benchmarks.tsv', false, utf8Bytes(DEMO_BENCHMARKS_TSV)),
              entry('release-analysis.ipynb', false, utf8Bytes(DEMO_NOTEBOOK_IPYNB)),
              entry('release-report.html', false, utf8Bytes(DEMO_REPORT_HTML)),
              entry('report.css', false, utf8Bytes(DEMO_REPORT_CSS)),
              entry('diagram.svg', false, utf8Bytes(DEMO_DIAGRAM_SVG)),
              entry('release-chime.wav', false, Math.floor((DEMO_WAV_BASE64.length * 3) / 4)),
              entry('preview-card.png', false, Math.floor((DEMO_PNG_BASE64.length * 3) / 4))
            ];
    const folderPrefix = clean.replace(/\/+$/, '') + '/';
    for (const dirPath of this.demoCreatedDirs) {
      if (dirPath.startsWith(folderPrefix)) {
        const rel = dirPath.slice(folderPrefix.length);
        if (rel && !rel.includes('/') && !rows.some((r: DemoRecord) => Wire.text(r, 'name') === rel)) {
          rows.push(entry(rel, true, 0));
        }
      }
    }
    this.demoEditedFiles.forEach((rec: DemoRecord, filePath: string) => {
      if (filePath.startsWith(folderPrefix)) {
        const rel = filePath.slice(folderPrefix.length);
        if (rel && !rel.includes('/')) {
          const idx = rows.findIndex((r: DemoRecord) => Wire.text(r, 'name') === rel);
          const updated = entry(rel, false, Wire.number(rec, 'size'));
          updated['mtime'] = Wire.text(rec, 'mtime', '2026-11-27T08:50:00Z');
          if (idx >= 0) rows[idx] = updated;
          else rows.push(updated);
        }
      }
    });
    return demoRecord(['path', 'truncated', 'entries'], [clean, false, rows]);
  }

  private demoFileRead(path: string): DemoRecord {
    const edited = this.demoEditedFiles.get(path);
    const name = path.split('/').pop() || 'README.md';
    if (edited) {
      const eText = Wire.text(edited, 'text');
      const eRev = Wire.text(edited, 'revision');
      return demoRecord(['name', 'size', 'mime', 'text', 'offset', 'next', 'truncated', 'revision'],
        [name, utf8Bytes(eText), 'text/plain; charset=utf-8', eText, 0, 0, false, eRev]);
    }
    if (name === 'release-chime.wav') {
      return demoRecord(
        ['name', 'size', 'mime', 'data', 'offset', 'next', 'truncated'],
        [name, Math.floor((DEMO_WAV_BASE64.length * 3) / 4), 'audio/wav', DEMO_WAV_BASE64, 0, 0, false]
      );
    }
    if (name === 'preview-card.png') {
      return demoRecord(
        ['name', 'size', 'mime', 'data', 'offset', 'next', 'truncated'],
        [name, Math.floor((DEMO_PNG_BASE64.length * 3) / 4), 'image/png', DEMO_PNG_BASE64, 0, 0, false]
      );
    }
    const bodies: Record<string, string> = {
      'CHANGELOG.md': '# v2.4.0\n\n## Highlights\n- Foldable 3-column Live Workbench for tri-fold & tablet layouts\n- iOS 26 borderless Liquid Glass card hierarchy\n\n## Fixes\n- Per-core machine load formatting (`Load 2.4 · 0.2/core`)\n',
      'release.ts': 'export interface CheckResult {\n  name: string;\n  passed: boolean;\n  skipped?: boolean;\n}\n\nexport function verifyReleaseGate(checks: CheckResult[]): boolean {\n  return checks.every((item) => item.passed && !item.skipped);\n}\n',
      'review-notes.ts': 'export const releaseReviewChecklist: string[] = [\n  \'Verify ReleaseGate\',\n  \'Inspect multi-file diffs\'\n];\n',
      'README.md': '# ReleaseDesk\n\nSynthetic sample workspace for offline Persona preview.\n\n1. Inspect files & diffs safely on-device.\n2. Review release checklist tasks and approval gates.\n',
      'metrics.csv': DEMO_METRICS_CSV,
      'benchmarks.tsv': DEMO_BENCHMARKS_TSV,
      'release-analysis.ipynb': DEMO_NOTEBOOK_IPYNB,
      'release-report.html': DEMO_REPORT_HTML,
      'report.css': DEMO_REPORT_CSS,
      'diagram.svg': DEMO_DIAGRAM_SVG
    };
    const mimes: Record<string, string> = {
      'metrics.csv': 'text/csv; charset=utf-8',
      'benchmarks.tsv': 'text/tab-separated-values; charset=utf-8',
      'release-analysis.ipynb': 'application/x-ipynb+json; charset=utf-8',
      'release-report.html': 'text/html; charset=utf-8',
      'report.css': 'text/css; charset=utf-8',
      'diagram.svg': 'image/svg+xml; charset=utf-8'
    };
    const text = bodies[name] || ('// Sample preview file: ' + (safePath(path) ? path : '/demo/ReleaseDesk/' + name) + '\n');
    const mime = mimes[name] || 'text/plain; charset=utf-8';
    return demoRecord(['name', 'size', 'mime', 'text', 'offset', 'next', 'truncated', 'revision'],
      [name, utf8Bytes(text), mime, text, 0, 0, false, 'demo-rev-0']);
  }

  private demoFilePreview(path: string): DemoRecord {
    const cleanPath = path.trim();
    if (!cleanPath || !safePath(cleanPath)) throw new HttpFailure(400, 'demo_invalid_input');
    const name = cleanPath.split('/').pop() || 'file';
    const isSensitive = cleanPath.endsWith('.env') || cleanPath.includes('.ssh') || cleanPath.includes('secret');
    const edited = this.demoEditedFiles.get(cleanPath);
    if (edited) {
      const eText = Wire.text(edited, 'text');
      const eRev = Wire.text(edited, 'revision', 'demo-rev-0');
      const eMtime = Wire.text(edited, 'mtime', '2026-11-27T08:50:00Z');
      const eSha = Wire.text(edited, 'sha256') || demoSha256Hex(eText);
      const eSize = utf8Bytes(eText);
      return demoRecord(
        ['path', 'canonical_path', 'name', 'size', 'mode', 'perm', 'mtime', 'mime', 'revision', 'sha256', 'editable', 'edit_max_bytes', 'sensitive', 'sensitive_reason', 'binary', 'text', 'bytes_read', 'truncated', 'max_bytes'],
        [cleanPath, cleanPath, name, eSize, '-rw-r--r--', 0o644, eMtime, 'text/plain; charset=utf-8', eRev, eSha, true, 1 << 20, isSensitive, isSensitive ? 'sensitive_path' : '', false, eText, eSize, false, 1 << 20]
      );
    }
    const base = this.demoFileRead(cleanPath);
    const binary = !Wire.has(base, 'text');
    const text = binary ? '' : Wire.text(base, 'text');
    const size = Wire.number(base, 'size', utf8Bytes(text));
    const mime = Wire.text(base, 'mime', 'text/plain; charset=utf-8');
    const rev = Wire.text(base, 'revision', 'demo-rev-0');
    const mtime = '2026-11-27T08:50:00Z';
    const sha = binary ? '' : demoSha256Hex(text);
    return demoRecord(
      ['path', 'canonical_path', 'name', 'size', 'mode', 'perm', 'mtime', 'mime', 'revision', 'sha256', 'editable', 'edit_max_bytes', 'sensitive', 'sensitive_reason', 'binary', 'text', 'bytes_read', 'truncated', 'max_bytes'],
      [cleanPath, cleanPath, name, size, '-rw-r--r--', 0o644, mtime, mime, rev, sha, !binary, 1 << 20, isSensitive, isSensitive ? 'sensitive_path' : '', binary, text, binary ? 0 : size, false, 1 << 20]
    );
  }

  private demoGitStatus(): DemoRecord {
    const file = (path: string, index: string, worktree: string, added: number, deleted: number): DemoRecord =>
      demoRecord(['path', 'orig_path', 'index', 'worktree', 'added', 'deleted', 'binary'], [path, '', index, worktree, added, deleted, false]);
    const commit = (hash: string, subject: string, date: string): DemoRecord =>
      demoRecord(['hash', 'subject', 'author', 'date'], [hash, subject, 'Demo Builder', date]);
    return demoRecord(['is_repo', 'root', 'branch', 'upstream', 'ahead', 'behind', 'gone', 'stashes', 'head', 'commits', 'files'], [
      true, '/demo/ReleaseDesk', 'main', 'origin/main', 1, 0, false, 0,
      commit('a1b2c3d', 'polish(ui): refine Liquid Glass spacing and per-core load', '2026-11-27T08:45:00Z'),
      [
        commit('a1b2c3d', 'polish(ui): refine Liquid Glass spacing and per-core load', '2026-11-27T08:45:00Z'),
        commit('9e8d7c6', 'feat(workbench): add Next Unread relay navigation', '2026-11-27T07:20:00Z')
      ],
      [
        file('src/release.ts', 'M', '.', 12, 3),
        file('CHANGELOG.md', '.', 'M', 8, 1)
      ]
    ]);
  }

  private demoGitDiff(path: string): DemoRecord {
    const target = path || 'src/release.ts';
    const diff = target === 'CHANGELOG.md'
      ? 'diff --git a/CHANGELOG.md b/CHANGELOG.md\n--- a/CHANGELOG.md\n+++ b/CHANGELOG.md\n@@ -1,4 +1,6 @@\n # Changelog\n \n+## v2.4.0\n+- Foldable 3-column Live Workbench & Next Unread relay\n+- iOS 26 borderless Liquid Glass refinement\n'
      : 'diff --git a/src/release.ts b/src/release.ts\n--- a/src/release.ts\n+++ b/src/release.ts\n@@ -1,6 +1,8 @@\n export interface CheckResult {\n   name: string;\n   passed: boolean;\n+  skipped?: boolean;\n }\n \n export function verifyReleaseGate(checks: CheckResult[]): boolean {\n-  return checks.every((item) => item.passed);\n+  return checks.every((item) => item.passed && !item.skipped);\n }\n';
    return demoRecord(['diff', 'truncated'], [diff, false]);
  }

  private demoGitReview(cwd: string, paths: string[]): DemoRecord {
    const cleanRoot = cwd.trim() || '/demo/ReleaseDesk';
    const hunk = (header: string, oldStart: number, newStart: number, lines: string[]): DemoRecord =>
      demoRecord(['header', 'old_start', 'new_start', 'lines'], [header, oldStart, newStart, lines]);
    const file = (path: string, status: string, untracked: boolean, added: number, deleted: number, hunks: DemoRecord[]): DemoRecord =>
      demoRecord(['path', 'status', 'untracked', 'added', 'deleted', 'binary', 'generated', 'refused', 'big', 'hunks'],
        [path, status, untracked, added, deleted, false, false, false, false, hunks]);
    const allFiles: DemoRecord[] = [
      file('src/release.ts', 'modified', false, 2, 1, [
        hunk('function verifyReleaseGate', 1, 1, [
          ' export interface CheckResult {',
          '   name: string;',
          '   passed: boolean;',
          '+  skipped?: boolean;',
          ' }',
          ' ',
          ' export function verifyReleaseGate(checks: CheckResult[]): boolean {',
          '-  return checks.every((item) => item.passed);',
          '+  return checks.every((item) => item.passed && !item.skipped);',
          ' }'
        ])
      ]),
      file('CHANGELOG.md', 'modified', false, 3, 0, [
        hunk('', 1, 1, [
          ' # Changelog',
          '+',
          '+## v2.4.0',
          '+- Foldable 3-column Live Workbench & Next Unread relay'
        ])
      ]),
      file('src/review-notes.ts', 'added', true, 4, 0, [
        hunk('', 0, 1, [
          '+export const releaseReviewChecklist: string[] = [',
          "+  'Verify ReleaseGate',",
          "+  'Inspect multi-file diffs'",
          '+];'
        ])
      ])
    ];
    const requested = paths.filter((p: string) => !!p.trim());
    const filtered = requested.length > 0
      ? allFiles.filter((f: DemoRecord) => requested.includes(Wire.text(f, 'path')))
      : allFiles;
    return demoRecord(['root', 'scope', 'truncated', 'files'], [cleanRoot, 'branch', false, filtered]);
  }

  private resolveDemoSubagentRecord(sessionId: string): DemoRecord | undefined {
    const at = sessionId.indexOf('@');
    if (at <= 0) return undefined;
    const parentId = sessionId.slice(0, at);
    const agentId = sessionId.slice(at + 1);
    const parent = this.sessionsData.find((item: DemoRecord) => Wire.text(item, 'session_id') === parentId);
    if (!parent) return undefined;
    const archived = Wire.bool(parent, 'archived');
    const makeRow = (agent: DemoRecord): DemoRecord => {
      const running = Wire.bool(agent, 'running');
      const title = Wire.text(agent, 'description') || Wire.text(agent, 'label') || Wire.text(agent, 'type') || agentId;
      const caps = demoRecord(['read', 'send', 'interrupt', 'approve', 'terminal', 'attach', 'fork', 'rewind', 'rewind_code', 'edit_in_place', 'modes'],
        [true, false, false, false, false, false, false, false, false, false, false]);
      return demoRecord(
        ['id', 'session_id', 'machine_id', 'manager', 'cwd', 'agent', 'title', 'last_text', 'updated_at', 'model', 'state', 'status', 'archived', 'parent_session_id', 'is_subagent', 'source_kind', 'read_only', 'can_fork', 'capabilities'],
        [sessionId, sessionId, DEMO_MACHINE, DEMO_MANAGER, Wire.text(parent, 'cwd'), Wire.text(parent, 'launcher', 'claude'), title,
          Wire.text(agent, 'last_text'), Wire.text(agent, 'updated_at'), Wire.text(agent, 'model'),
          archived ? 'offline' : running ? 'working' : 'idle', archived ? 'offline' : running ? 'working' : Wire.text(agent, 'status', 'done'),
          archived, parentId, true, 'subagent_transcript', true, false, caps]
      );
    };
    for (const sub of Wire.rows(parent, 'subagents')) {
      if (Wire.text(sub, 'id') === agentId || Wire.text(sub, 'session_id') === sessionId) return makeRow(sub);
    }
    for (const flow of Wire.rows(parent, 'workflows')) {
      for (const agent of Wire.rows(flow, 'agents')) {
        if (Wire.text(agent, 'id') === agentId || Wire.text(agent, 'session_id') === sessionId) return makeRow(agent);
      }
    }
    return undefined;
  }

  private sessionsRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, operationId: string, repeatedPaths: string[] = []): DemoRecord {
    if (parts.length === 1 && method === 'GET') return demoRecord(['sessions'], [cloneRecords(this.activeSessions())]);
    if (parts.length === 2 && parts[1] === 'archived' && method === 'GET')
      return demoRecord(['sessions'], [cloneRecords(this.sessionsData.filter((item: DemoRecord) => Wire.bool(item, 'archived')))]);
    if (parts.length === 1 && method === 'POST') return this.createAgentRecord(body);
    if (parts.length < 3 || parts[1] !== DEMO_MACHINE) throw new HttpFailure(404, 'demo_session_not_found');
    const sessionId = parts[2], action = parts[3] || '';
    if (sessionId.includes('@') && ['POST', 'PUT', 'PATCH', 'DELETE'].includes(method)) {
      throw new HttpFailure(409, 'subagent_read_only');
    }
    const session = this.sessionsData.find((item: DemoRecord) => Wire.text(item, 'machine_id') === parts[1] && Wire.text(item, 'session_id') === sessionId) ||
      this.resolveDemoSubagentRecord(sessionId);
    const record = session || this.conversationsData.find((item: DemoRecord) =>
      Wire.text(item, 'machine_id') === parts[1] && (Wire.text(item, 'session_id') || Wire.text(item, 'id')) === sessionId);
    if (!record) {
      if (action === 'messages' && method === 'POST' && Wire.text(body, 'approval_reply_to')) {
        const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES);
        const match = this.interactionsData.find((item: DemoRecord) => {
          if (Wire.text(item, 'status') !== 'open' || Wire.text(item, 'session_id') !== sessionId) return false;
          const inner = Wire.object(item, 'interaction');
          return Wire.strings(inner, 'owner_approval_phrases').includes(text.trim());
        });
        if (match) {
          match['status'] = 'resolved';
          const inner = Wire.object(match, 'interaction');
          inner['status'] = 'resolved';
          match['interaction'] = inner;
          match['resolution'] = demoRecord(['allow'], [true]);
          return demoRecord(['accepted', 'state', 'approval_reply', 'interaction_id'], [true, 'done', true, Wire.text(match, 'id')]);
        }
      }
      throw new HttpFailure(404, 'demo_session_not_found');
    }
    if (!action && method === 'GET') return demoRecord(['session'], [cloneRecord(record)]);
    if (parts.length === 6 && parts[3] === 'items' && parts[5] === 'full' && method === 'GET') {
      const items = this.transcripts.get(this.transcriptKey(DEMO_MACHINE, sessionId)) || [];
      const found = items.find((item: DemoRecord) => Wire.text(item, 'id') === parts[4]);
      if (!found) throw new HttpFailure(404, 'item_not_found');
      return cloneRecord(found);
    }
    if (action === 'info' && parts.length === 4 && method === 'GET') {
      return this.demoSessionInfo(record, sessionId);
    }
    if (action === 'swarm' && parts.length === 4 && method === 'GET') {
      return this.demoSwarmBoard(parts[1] || DEMO_MACHINE, sessionId, query, false);
    }
    if (action === 'items' && method === 'GET') {
      if (query['user_inputs'] === '1') {
        return this.demoUserInputsIndex(record, sessionId, query['highlights'] === '1', query['meta_only'] === '1');
      }
      if (repeatedPaths.length > 0 || query['preview']) {
        const rawSelectors = repeatedPaths.length > 0 ? repeatedPaths : [query['preview']];
        return this.demoUserInputPreviews(record, sessionId, rawSelectors);
      }
      return this.transcript(record, sessionId);
    }
    if (action === 'messages' && method === 'POST') {
      if (Wire.has(body, 'images') || Wire.has(body, 'files')) throw new HttpFailure(501, 'demo_unsupported');
      const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES), clientId = nonEmpty(Wire.text(body, 'client_msg_id', operationId), 200);
      const editGroupId = Wire.text(body, 'edit_group_id');
      this.appendChat(DEMO_MACHINE, sessionId, text, clientId, editGroupId, Wire.bool(body, 'apply_switch'));
      const replyTo = Wire.text(body, 'approval_reply_to');
      if (replyTo) {
        const match = this.interactionsData.find((item: DemoRecord) => {
          if (Wire.text(item, 'status') !== 'open' || Wire.text(item, 'session_id') !== sessionId) return false;
          const inner = Wire.object(item, 'interaction');
          const phrases = Wire.strings(inner, 'owner_approval_phrases');
          return phrases.includes(text.trim());
        });
        if (match) {
          match['status'] = 'resolved';
          const inner = Wire.object(match, 'interaction');
          inner['status'] = 'resolved';
          match['interaction'] = inner;
          match['resolution'] = demoRecord(['allow'], [true]);
          return demoRecord(['accepted', 'state', 'approval_reply', 'interaction_id'], [true, 'done', true, Wire.text(match, 'id')]);
        }
      }
      return demoRecord(['accepted', 'state'], [true, 'done']);
    }
    if (action === 'rewind' && parts.length === 4 && method === 'POST') {
      return this.demoRewind(record, sessionId, body);
    }
    if (action === 'rename' && method === 'POST') {
      const title = Wire.text(body, 'title'), tab = Wire.text(body, 'tab_name');
      if (!title.trim() && !tab.trim()) throw new HttpFailure(400, 'demo_invalid_input');
      const next = cloneRecord(record);
      if (title.trim()) {
        next['title'] = nonEmpty(title);
        next['title_source'] = 'manual';
        next['title_manual'] = true;
      }
      if (tab.trim()) next['slot_name'] = nonEmpty(tab);
      this.replaceChatRecord(record, next);
      return demoRecord(['session'], [cloneRecord(next)]);
    }
    if (action === 'autoname' && method === 'POST') {
      if (!session || Wire.bool(record, 'assistant')) throw new HttpFailure(400, 'assistant_session');
      const prevTitle = Wire.text(record, 'title');
      const autoMap: Record<string, string> = {
        'Review release checks': 'Release audit & plan sign-off',
        'Prepare the changelog': 'v2.4 changelog & diff check',
        'Organize project notes': 'Notes architecture milestone summary'
      };
      const generated = autoMap[prevTitle] || (prevTitle.startsWith('Summary: ') ? prevTitle : 'Summary: ' + (prevTitle || 'Agent session'));
      const next = cloneRecord(record);
      next['title'] = generated;
      next['title_source'] = 'auto';
      next['title_manual'] = false;
      this.replaceChatRecord(record, next);
      return demoRecord(['ok', 'title', 'title_source', 'changed'], [true, generated, 'auto', generated !== prevTitle]);
    }
    if ((action === 'unarchive' || action === 'archive') && method === 'POST') {
      if (!session || Wire.bool(record, 'assistant')) throw new HttpFailure(400, 'demo_unsupported');
      const archived = action === 'archive';
      record['archived'] = archived;
      record['updated_at'] = '2026-11-27T09:15:00Z';
      return demoRecord(['ok'], [true]);
    }
    if (action === 'seen' && method === 'POST') {
      record['state'] = 'idle'; record['unread'] = false;
      return demoRecord(['session'], [cloneRecord(record)]);
    }
    if (action === 'close' && method === 'POST') {
      if (!session) throw new HttpFailure(404, 'demo_unsupported');
      record['status'] = 'done'; record['state'] = 'done'; record['closed_at'] = '2026-11-11T09:30:00Z';
      return demoRecord(['session'], [cloneRecord(record)]);
    }
    if (!action && method === 'DELETE') {
      if (!session) throw new HttpFailure(404, 'demo_unsupported');
      this.sessionsData = this.sessionsData.filter((item: DemoRecord) => item !== record);
      this.interactionsData = this.interactionsData.filter((item: DemoRecord) => Wire.text(item, 'session_id') !== sessionId);
      this.transcripts.delete(this.transcriptKey(DEMO_MACHINE, sessionId));
      return demoRecord(['deleted'], [true]);
    }
    if (parts.length === 5 && parts[3] === 'queue' && parts[4] === 'send-now' && method === 'POST') {
      const dequeued = this.dequeueSessionQueue(record, DEMO_MACHINE, sessionId, true);
      if (dequeued === 0) throw new HttpFailure(409, 'nothing_queued');
      return demoRecord(['session', 'state'], [cloneRecord(record), 'done']);
    }
    if (action === 'queue' && parts.length === 4 && method === 'POST') {
      const rawKeep = body['keep'];
      if (!Array.isArray(rawKeep)) throw new HttpFailure(400, 'demo_invalid_input');
      const rawQueued = Array.isArray(record['queued']) ? (record['queued'] as Object[]) : [];
      const relayedCount = Math.min(Math.max(Math.floor(Wire.number(record, 'queued_relayed', 0)), 0), rawQueued.length);
      const ownCount = rawQueued.length - relayedCount;
      if (ownCount === 0) throw new HttpFailure(409, 'nothing_queued');
      const ownEntries = rawQueued.slice(0, ownCount);
      const relayedEntries = rawQueued.slice(ownCount);
      const keepIndices: number[] = [];
      const seen = new Set<number>();
      for (const candidate of rawKeep as Object[]) {
        if (typeof candidate !== 'number' || !Number.isInteger(candidate) || candidate < 0 || candidate >= ownCount || seen.has(candidate)) {
          throw new HttpFailure(400, 'demo_invalid_input');
        }
        seen.add(candidate);
        keepIndices.push(candidate);
      }
      const nextOwn = keepIndices.map((idx: number): Object => ownEntries[idx]);
      record['queued'] = nextOwn.concat(relayedEntries);
      record['queued_relayed'] = relayedEntries.length;
      const previousStrings = ownEntries.map((entry: Object): string => {
        if (typeof entry === 'string') return entry;
        if (entry && typeof entry === 'object') return Wire.text(entry as DemoRecord, 'text', Wire.text(entry as DemoRecord, 'body'));
        return '';
      });
      return demoRecord(['queue'], [previousStrings]);
    }
    if (action === 'fork' && parts.length === 4 && method === 'POST') {
      if (Wire.bool(record, 'main')) throw new HttpFailure(400, 'fork_unsupported');
      if (Wire.bool(body, 'side')) {
        if (!session || Wire.bool(record, 'assistant') || sessionId.includes('@') || Wire.bool(record, 'is_subagent')) {
          throw new HttpFailure(409, 'side_unsupported');
        }
        const prompt = Wire.text(body, 'text').trim();
        if (!prompt) throw new HttpFailure(400, 'aside_text_required');
        if (Array.from(prompt).length > DEMO_SIDE_TEXT_MAX) throw new HttpFailure(400, 'aside_text_too_long');
        this.ensureRoom(this.sessionsData);
        const newId = 'demo-side-' + (++this.counter);
        const sideRow = cloneRecord(record);
        sideRow['id'] = newId;
        sideRow['session_id'] = newId;
        sideRow['title'] = prompt.slice(0, 60);
        sideRow['status'] = 'done';
        sideRow['state'] = 'unread';
        sideRow['queued'] = [];
        sideRow['queued_relayed'] = 0;
        sideRow['folded_under'] = sessionId;
        sideRow['folded_under_machine_id'] = DEMO_MACHINE;
        sideRow['folded_as'] = 'side';
        sideRow['parent_agent_id'] = sessionId;
        sideRow['updated_at'] = new Date().toISOString();
        sideRow['last_text'] = 'Side answer for: ' + prompt.slice(0, 48);
        this.sessionsData.push(sideRow);
        const baseItems = cloneRecords(this.transcripts.get(this.transcriptKey(DEMO_MACHINE, sessionId)) || []);
        baseItems.push(this.item('user', prompt, Wire.text(body, 'client_msg_id')));
        baseItems.push(this.item('assistant', 'Side session answer:\n\n' + prompt));
        this.transcripts.set(this.transcriptKey(DEMO_MACHINE, newId), baseItems);
        return demoRecord(['session_id'], [newId]);
      }
      const atItemId = Wire.text(body, 'at_item_id').trim();
      const sourceItems = cloneRecords(this.transcripts.get(this.transcriptKey(DEMO_MACHINE, sessionId)) || []);
      let copiedItems = sourceItems;
      if (atItemId) {
        const idx = sourceItems.findIndex((item: DemoRecord) => Wire.text(item, 'id') === atItemId);
        if (idx < 0) throw new HttpFailure(409, 'fork_item_missing');
        copiedItems = sourceItems.slice(0, idx + 1);
      }
      const newId = 'demo-fork-' + (++this.counter);
      const sourceTitle = Wire.text(record, 'title', 'Chat');
      const forkedTitle = 'Branch: ' + sourceTitle;
      if (session) {
        this.ensureRoom(this.sessionsData);
        const forked = cloneRecord(record);
        forked['id'] = newId;
        forked['session_id'] = newId;
        forked['title'] = forkedTitle;
        forked['status'] = 'idle';
        forked['state'] = 'idle';
        forked['queued'] = [];
        forked['queued_relayed'] = 0;
        forked['can_fork'] = true;
        forked['updated_at'] = '2026-11-27T09:10:00Z';
        this.sessionsData.unshift(forked);
      } else {
        this.ensureRoom(this.conversationsData);
        const forked = cloneRecord(record);
        forked['id'] = newId;
        forked['session_id'] = newId;
        forked['title'] = forkedTitle;
        forked['main'] = false;
        forked['kind'] = 'recent';
        forked['archived'] = false;
        forked['can_fork'] = true;
        forked['updated_at'] = '2026-11-27T09:10:00Z';
        this.conversationsData.push(forked);
      }
      this.transcripts.set(this.transcriptKey(DEMO_MACHINE, newId), copiedItems);
      return demoRecord(['session_id'], [newId]);
    }
    if (action === 'modes' && method === 'POST') {
      const keys = Object.keys(body);
      if (keys.length === 0) throw new HttpFailure(400, 'demo_invalid_input');
      if (Wire.has(body, 'service_tier')) {
        if (keys.length !== 1) throw new HttpFailure(400, 'demo_invalid_input');
        const tier = Wire.text(body, 'service_tier');
        const tiers = Wire.rows(record, 'service_tiers').map((t: DemoRecord) => Wire.text(t, 'id'));
        if (!tier || !tiers.includes(tier)) throw new HttpFailure(409, 'speed_unsupported');
        record['service_tier'] = tier;
        return demoRecord(['ok', 'service_tier'], [true, tier]);
      }
      if (Wire.has(body, 'launcher')) {
        const targetLauncher = nonEmpty(Wire.text(body, 'launcher'), 128);
        const currentLauncher = Wire.text(record, 'launcher') || Wire.text(record, 'agent') || 'claude';
        if (targetLauncher === currentLauncher && Wire.has(record, 'pending_switch')) {
          this.replaceChatRecord(record, omitFields(record, ['pending_switch']));
          return demoRecord(['ok'], [true]);
        }
        const pending = demoRecord(
          ['launcher', 'model', 'effort', 'agent', 'at'],
          [targetLauncher, Wire.text(body, 'model'), Wire.text(body, 'effort'), targetLauncher === 'claude-team' ? 'claude' : targetLauncher, new Date().toISOString()]
        );
        record['pending_switch'] = pending;
        return demoRecord(['ok', 'pending_switch'], [true, cloneRecord(pending)]);
      }
      if (Wire.has(body, 'effort')) record['effort'] = Wire.text(body, 'effort');
      if (Wire.has(body, 'permission_mode')) record['permission_mode'] = Wire.text(body, 'permission_mode');
      if (Wire.has(body, 'model')) record['model'] = Wire.text(body, 'model');
      return demoRecord(['ok'], [true]);
    }
    if (action === 'interrupt' && method === 'POST') {
      record['status'] = 'interrupted';
      record['state'] = 'idle';
      record['last_text'] = 'Interrupted in local demo.';
      return demoRecord(['state'], ['done']);
    }
    if (action === 'screen' && method === 'GET') {
      const text = [
        '$ npm test -- release-gate',
        '  ✓ verifyReleaseGate enforces zero skipped checks (1.4ms)',
        '  ✓ privacy check clean across changed files (0.9ms)',
        '  ✓ bundle assets & localization keys verified (1.1ms)',
        '',
        'Summary: 42 passed, 0 failed (local demo preview)'
      ].join('\n');
      return demoRecord(['text'], [text]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoSessionInfo(record: DemoRecord, session: string): DemoRecord {
    const key = this.transcriptKey(DEMO_MACHINE, session);
    const items = this.transcripts.get(key) || [];
    const turns = items.filter((it: DemoRecord) => Wire.text(it, 'role') === 'user' && Wire.text(it, 'kind') === 'text').length;
    const info = demoRecord(
      ['session_id', 'machine_id', 'model', 'launcher', 'version', 'permission_mode', 'effort', 'cwd', 'git_branch', 'started_at', 'turns', 'output_tokens'],
      [
        session,
        DEMO_MACHINE,
        Wire.text(record, 'model'),
        Wire.text(record, 'launcher'),
        '2.1.0-demo',
        Wire.text(record, 'permission_mode', 'default'),
        Wire.text(record, 'effort', 'medium'),
        Wire.text(record, 'cwd', '/demo/ReleaseDesk'),
        Wire.text(record, 'git_branch', Wire.text(record, 'branch', 'main')),
        '2026-11-27T08:00:00Z',
        turns,
        2400
      ]
    );
    if (Wire.has(record, 'context_tokens')) info['context_tokens'] = record['context_tokens'];
    if (Wire.has(record, 'context_window')) info['context_window'] = record['context_window'];
    if (Wire.has(record, 'prompt_cache')) info['prompt_cache'] = cloneRecord(Wire.object(record, 'prompt_cache'));
    if (Wire.has(record, 'swarm')) info['swarm'] = cloneRecord(Wire.object(record, 'swarm'));
    return info;
  }

  private demoSwarmBoard(machineId: string, sessionId: string, query: Record<string, string>, assistant: boolean): DemoRecord {
    const isDemoSwarm = !assistant && machineId === DEMO_MACHINE && sessionId === 'demo-agent-changelog';
    if (!isDemoSwarm) {
      return demoRecord(
        ['present', 'active', 'machine_id', 'session_id', 'latest_seq', 'has_more', 'truncated', 'members', 'messages'],
        [false, false, machineId, sessionId, 0, false, false, [], []]
      );
    }
    const allMessages: DemoRecord[] = [
      demoRecord(['seq', 'agent', 'text', 'time', 'kind'], [1, 'coordinator', 'Goal: polish dual/tri-fold inspector layout and verify 4-locale strings.', '2026-12-19T08:00:00Z', 'brief']),
      demoRecord(['seq', 'agent', 'text', 'time', 'kind'], [2, 'fold-ui', 'Mounted SwarmBoardPanel cleanly inside Pulse tab with zero new controls.', '2026-12-19T08:01:30Z', 'status']),
      demoRecord(['seq', 'agent', 'text', 'time', 'kind'], [3, 'i18n-check', 'Verified base, en_US, zh_CN, and ja_JP swarm_meetings strings.', '2026-12-19T08:02:45Z', 'status']),
      demoRecord(['seq', 'agent', 'text', 'time', 'kind'], [4, 'fold-ui', 'Testing Mate XT tri-fold line clamps and dark surface contrast.', '2026-12-19T08:03:10Z', 'status'])
    ];
    const summaryOnly = query['summary'] === '1';
    const rawSince = query['since_seq'] ? Number(query['since_seq']) : 0;
    const sinceSeq = Number.isSafeInteger(rawSince) && rawSince > 0 ? rawSince : 0;
    const rawLimit = query['limit'] !== undefined && query['limit'] !== '' ? Number(query['limit']) : 200;
    const limit = Number.isFinite(rawLimit) && rawLimit >= 0 ? Math.min(500, Math.floor(rawLimit)) : 200;
    const filtered = summaryOnly || limit === 0
      ? []
      : allMessages.filter((m: DemoRecord) => Wire.number(m, 'seq', 0) > sinceSeq);
    const sliced = sinceSeq > 0 ? filtered.slice(0, limit) : filtered.slice(Math.max(0, filtered.length - limit));
    const hasMore = sinceSeq > 0 && !summaryOnly && limit > 0 && filtered.length > sliced.length;
    const truncated = sinceSeq === 0 && !summaryOnly && limit > 0 && filtered.length > sliced.length;
    const members: DemoRecord[] = [
      demoRecord(['name', 'role', 'state', 'model', 'machine_id', 'session_id'], ['coordinator', 'coordinator', 'working', 'gemini-4-carbon', machineId, sessionId]),
      demoRecord(['name', 'role', 'state', 'model', 'machine_id', 'session_id'], ['fold-ui', 'worker', 'working', 'claude-sonnet-4-6', machineId, 'demo-swarm-w1']),
      demoRecord(['name', 'role', 'state', 'model', 'machine_id', 'session_id'], ['i18n-check', 'worker', 'working', 'gemini-4-flash', machineId, 'demo-swarm-w2'])
    ];
    const threads: DemoRecord[] = [
      demoRecord(['id', 'title', 'goal', 'tasks'], ['t-fold', 'Fold Inspector', 'Mount read-only Swarm Board in Mate X7/XT', ['fold-ui']]),
      demoRecord(['id', 'title', 'goal', 'tasks'], ['t-i18n', '4-Locale Copy', 'Verify EN/ZH/JA Swarm labels', ['i18n-check']])
    ];
    return demoRecord(
      ['present', 'active', 'machine_id', 'session_id', 'latest_seq', 'has_more', 'truncated', 'swarm', 'plan', 'members', 'messages'],
      [
        true,
        true,
        machineId,
        sessionId,
        4,
        hasMore,
        truncated,
        demoRecord(['swarm_id', 'title', 'backend'], ['demo-swarm-1', 'Harmony Fold Polish', 'antigravity']),
        demoRecord(['goal', 'threads'], [demoRecord(['title', 'line'], ['Polish dual/tri-fold Swarm cockpit', 'Zero-chrome when absent; read-only live sync.']), threads]),
        members,
        sliced
      ]
    );
  }

  private demoRewind(record: DemoRecord, session: string, body: DemoRecord): DemoRecord {
    const caps = Wire.object(record, 'capabilities');
    if (Wire.has(record, 'capabilities') && Wire.bool(caps, 'rewind') === false) {
      throw new HttpFailure(400, 'rewind_unsupported');
    }
    const restore = Wire.text(body, 'restore', 'conversation');
    if (restore !== 'conversation' && restore !== 'code_and_conversation') {
      throw new HttpFailure(400, 'demo_invalid_input');
    }
    if (restore === 'code_and_conversation' && Wire.bool(caps, 'rewind_code') !== true) {
      throw new HttpFailure(400, 'rewind_unsupported');
    }
    const key = this.transcriptKey(DEMO_MACHINE, session);
    const currentHistory = this.transcriptHistory.get(key) || ('demo-hist-' + session);
    const expectedHistory = Wire.text(body, 'expected_history');
    if (expectedHistory && expectedHistory !== currentHistory) {
      throw new HttpFailure(409, 'rewind_mismatch');
    }
    const items = this.transcripts.get(key) || [];
    const targetItemId = Wire.text(body, 'target_item_id');
    const promptText = Wire.text(body, 'prompt');
    const targetIdx = targetItemId
      ? items.findIndex((it: DemoRecord) => Wire.text(it, 'id') === targetItemId)
      : items.findIndex((it: DemoRecord) => Wire.text(it, 'role') === 'user' && Wire.text(it, 'text') === promptText);
    if (targetIdx < 0) throw new HttpFailure(409, 'rewind_nothing');
    const targetItem = items[targetIdx];
    const reason = Wire.text(body, 'reason', 'rewind');
    const existingGroup = Wire.object(targetItem, 'branch_group');
    const existingGroupId = Wire.text(existingGroup, 'group_id');
    const groupId = existingGroupId || ('demo-bg-' + (++this.counter));
    const anchorItemId = targetIdx > 0 ? Wire.text(items[targetIdx - 1], 'id') : '';
    const branchId = 'demo-br-' + (++this.counter);
    const rewoundSlice = cloneRecords(items.slice(targetIdx));
    const existingVersions = cloneRecords(this.demoGroupVersions.get(groupId) || []).filter(
      (v: DemoRecord) => !Wire.bool(v, 'current'),
    );
    const versionIndex = existingVersions.length + 1;
    const preview = (Wire.text(targetItem, 'text') || promptText).slice(0, 120);
    const archivedVersion = demoRecord(
      ['branch_id', 'version_index', 'kind', 'preview', 'item_count', 'created_at'],
      [branchId, versionIndex, reason === 'edit' ? 'edit' : 'rewind', preview, rewoundSlice.length, new Date().toISOString()]
    );
    this.demoGroupVersions.set(groupId, existingVersions.concat([archivedVersion]));
    this.demoBranches.set(branchId, demoRecord(
      ['branch_id', 'group_id', 'anchor_item_id', 'replaced_item_id', 'version_index', 'kind', 'read_only', 'partial', 'item_count', 'created_at', 'items', 'feed'],
      [branchId, groupId, anchorItemId, Wire.text(targetItem, 'id'), versionIndex, reason === 'edit' ? 'edit' : 'rewind', true, false, rewoundSlice.length, new Date().toISOString(), rewoundSlice, []]
    ));
    this.transcripts.set(key, items.slice(0, targetIdx));
    const nextHistory = 'demo-hist-' + session + '-' + (++this.counter);
    this.transcriptHistory.set(key, nextHistory);
    if (reason === 'edit') {
      this.pendingEditGroups.set(key, demoRecord(['group_id', 'anchor_item_id', 'branch_id'], [groupId, anchorItemId, branchId]));
    } else {
      const tails = cloneRecords(this.demoTailBranches.get(key) || []);
      tails.push(demoRecord(
        ['branch_id', 'group_id', 'anchor_item_id', 'kind', 'preview', 'item_count', 'created_at'],
        [branchId, groupId, anchorItemId, 'rewind', preview, rewoundSlice.length, new Date().toISOString()]
      ));
      this.demoTailBranches.set(key, tails);
    }
    const effectivePrompt = promptText || Wire.text(targetItem, 'text');
    return demoRecord(
      ['prompt', 'restore', 'input_cleared', 'code_restored', 'branch_id', 'branch_group_id', 'history'],
      [effectivePrompt, restore, reason !== 'edit', restore === 'code_and_conversation', branchId, groupId, nextHistory]
    );
  }

  private transcript(record: DemoRecord, session: string): DemoRecord {
    const items = cloneRecords(this.transcripts.get(this.transcriptKey(Wire.text(record, 'machine_id'), session)) || []);
    const last = items.length ? Wire.number(items[items.length - 1], 'seq') : 0;
    return demoRecord(['items', 'from_seq', 'to_seq', 'has_more', 'more_after', 'backlog'],
      [items, items.length ? Wire.number(items[0], 'seq') : 0, last, false, false, false]);
  }

  private demoUserInputsIndex(record: DemoRecord, sessionId: string, highlights: boolean, metaOnly: boolean): DemoRecord {
    const machine = Wire.text(record, 'machine_id', DEMO_MACHINE);
    const items = this.transcripts.get(this.transcriptKey(machine, sessionId)) || [];
    const history = this.transcriptHistory.get(this.transcriptKey(machine, sessionId)) || 'demo-history-1';
    const starredIds = new Set<string>();
    for (const s of this.starredData) {
      if (Wire.text(s, 'machine_id') === machine && Wire.text(s, 'session_id') === sessionId) {
        const itemId = Wire.text(s, 'item_id');
        if (itemId) starredIds.add(itemId);
      }
    }
    const openNeedsYou = highlights && this.interactionsData.some((ix: DemoRecord) => {
      if (Wire.text(ix, 'status') !== 'open') return false;
      const inner = Wire.object(ix, 'interaction');
      const m = Wire.text(ix, 'machine_id', Wire.text(inner, 'machine_id'));
      const s = Wire.text(ix, 'session_id', Wire.text(inner, 'session_id'));
      return m === machine && s === sessionId;
    });
    const encodedInputs: DemoRecord[] = [];
    const userIndices: number[] = [];
    for (let i = 0; i < items.length; i++) {
      const it = items[i];
      if (Wire.text(it, 'role') === 'user' && (Wire.text(it, 'kind') === 'text' || Wire.text(it, 'kind') === 'image') && !Wire.text(it, 'from')) {
        const text = Wire.text(it, 'text').trim();
        if (!text.startsWith('/loop') && (text.length > 0 || Wire.text(it, 'kind') === 'image')) {
          userIndices.push(i);
        }
      }
    }
    for (let u = 0; u < userIndices.length; u++) {
      const start = userIndices[u];
      const end = u + 1 < userIndices.length ? userIndices[u + 1] : items.length;
      const it = items[start];
      const id = Wire.text(it, 'id');
      const seq = Wire.number(it, 'seq');
      const keys = ['id', 'seq'];
      const vals: Object[] = [id, seq];
      if (!metaOnly) {
        const text = Wire.text(it, 'text').trim();
        if (text) {
          keys.push('preview');
          vals.push(text.slice(0, 100));
        }
      }
      if (highlights) {
        const marks: string[] = [];
        if (openNeedsYou && u === userIndices.length - 1) marks.push('needs_you');
        let hasStar = false;
        for (let k = start; k < end; k++) {
          if (starredIds.has(Wire.text(items[k], 'id'))) { hasStar = true; break; }
        }
        if (hasStar) marks.push('starred');
        if (marks.length > 0) {
          keys.push('marks');
          vals.push(marks);
        }
      }
      encodedInputs.push(demoRecord(keys, vals));
    }
    return demoRecord(['total', 'inputs', 'history'], [encodedInputs.length, encodedInputs, history]);
  }

  private demoUserInputPreviews(record: DemoRecord, sessionId: string, selectors: string[]): DemoRecord {
    const machine = Wire.text(record, 'machine_id', DEMO_MACHINE);
    const items = this.transcripts.get(this.transcriptKey(machine, sessionId)) || [];
    const history = this.transcriptHistory.get(this.transcriptKey(machine, sessionId)) || 'demo-history-1';
    const wanted = new Map<string, number>();
    for (const sel of selectors) {
      const colon = sel.indexOf(':');
      if (colon <= 0) continue;
      const seq = Number(sel.slice(0, colon));
      const id = sel.slice(colon + 1);
      if (Number.isSafeInteger(seq) && seq > 0 && id) wanted.set(id, seq);
    }
    const inputs: DemoRecord[] = [];
    for (let i = 0; i < items.length; i++) {
      const it = items[i];
      const id = Wire.text(it, 'id');
      const seq = Wire.number(it, 'seq');
      if (!wanted.has(id) || wanted.get(id) !== seq) continue;
      let answer = '';
      for (let j = i + 1; j < items.length; j++) {
        const next = items[j];
        if (Wire.text(next, 'role') === 'user' && Wire.text(next, 'kind') === 'text') break;
        if (Wire.text(next, 'role') === 'assistant' && Wire.text(next, 'kind') === 'text') {
          answer = Wire.text(next, 'text').trim().slice(0, 180);
          break;
        }
      }
      const keys = ['id', 'seq', 'preview'];
      const vals: Object[] = [id, seq, Wire.text(it, 'text').trim().slice(0, 100)];
      if (answer) {
        keys.push('answer');
        vals.push(answer);
      }
      inputs.push(demoRecord(keys, vals));
    }
    return demoRecord(['inputs', 'history'], [inputs, history]);
  }

  private createAgentRecord(body: DemoRecord): DemoRecord {
    const machine = Wire.text(body, 'machine_id'), requestedCwd = Wire.text(body, 'cwd'), cwd = requestedCwd || '/demo/ReleaseDesk';
    const launcher = Wire.text(body, 'launcher');
    const first = Wire.text(body, 'prompt');
    const prompt = first || !launcher ? nonEmpty(first, MAX_TEXT_BYTES) : '';
    if (machine !== DEMO_MACHINE || !safePath(cwd) || !['', 'codex', 'claude', 'gemini'].includes(launcher)) throw new HttpFailure(400, 'demo_invalid_input');
    this.ensureRoom(this.sessionsData);
    const todoId = Wire.text(body, 'todo_id');
    const todo = todoId ? this.todosData.find((item: DemoRecord) => Wire.text(item, 'id') === todoId) : undefined;
    if (todoId && !todo) throw new HttpFailure(404, 'demo_todo_not_found');
    const id = 'demo-agent-' + (++this.counter), title = prompt.split(/\r?\n/)[0].trim().slice(0, 80) || 'New agent';
    const capabilities = demoRecord(
      ['read', 'send', 'approve', 'interrupt', 'terminal', 'close', 'rename', 'rewind', 'edit_in_place', 'rewind_code'],
      [true, true, true, true, true, true, true, true, true, true]
    );
    const session = demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'state', 'status', 'cwd', 'repo_root', 'worktree',
      'branch', 'source_kind', 'assistant', 'archived', 'can_fork', 'capabilities', 'created_at', 'updated_at'],
      [id, id, DEMO_MACHINE, DEMO_MANAGER, title, 'working', 'working', cwd, cwd, cwd, 'demo', 'live', false, false, true,
        capabilities, '2026-11-11T09:30:00Z', '2026-11-11T09:30:00Z']);
    if (launcher) { session['launcher'] = launcher; session['agent'] = launcher; }
    if (Wire.text(body, 'model')) session['model'] = Wire.text(body, 'model');
    if (!prompt) { session['state'] = 'idle'; session['status'] = 'idle'; }
    const tab = Wire.text(body, 'tab_name').trim();
    if (tab) session['slot_name'] = nonEmpty(tab);
    this.sessionsData.unshift(session);
    if (todo) {
      const agents = Wire.rows(todo, 'agents').filter((item: DemoRecord) => Wire.text(item, 'session_id') !== id);
      agents.push(demoRecord(['machine_id', 'session_id', 'title', 'cwd', 'agent', 'source', 'linked_at'],
        [DEMO_MACHINE, id, title, cwd, launcher, 'manual', '2026-11-11T09:30:00Z']));
      todo['agents'] = agents;
    }
    this.transcripts.set(this.transcriptKey(DEMO_MACHINE, id), prompt ? [this.item('user', prompt), this.item('assistant', 'A sample agent was created inside the local demo.')] : []);
    return demoRecord(['session'], [cloneRecord(session)]);
  }

  private demoIntegrationsCatalog(): DemoRecord {
    const items: DemoRecord[] = [];
    let channelsCount = 0;
    let dataCount = 0;
    let toolsCount = 0;
    this.demoChannelsData.forEach((ch: DemoRecord, id: string) => {
      channelsCount++;
      items.push(demoRecord(
        ['ref', 'name', 'origin', 'capabilities', 'availability'],
        [
          demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, 'channel', id]),
          Wire.text(ch, 'name', id),
          'standalone_channel',
          ['channels'],
          demoRecord(['state'], [Wire.bool(ch, 'enabled', true) ? 'available' : 'disabled'])
        ]
      ));
    });
    this.demoExtensionDetails.forEach((ext: DemoRecord, id: string) => {
      const caps: string[] = id === 'github' ? ['data', 'tools'] : ['tools'];
      if (caps.includes('data')) dataCount++;
      if (caps.includes('tools')) toolsCount++;
      items.push(demoRecord(
        ['ref', 'name', 'origin', 'capabilities', 'availability'],
        [
          demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, 'extension', id]),
          Wire.text(ext, 'name', id),
          'installed_extension',
          caps,
          demoRecord(['state'], [Wire.bool(ext, 'enabled', true) ? 'available' : 'disabled'])
        ]
      ));
    });
    const availability: DemoRecord[] = [
      demoRecord(['source', 'availability'], ['extensions', demoRecord(['state'], ['available'])]),
      demoRecord(['source', 'availability'], ['channels', demoRecord(['state'], ['available'])]),
      demoRecord(['source', 'availability'], ['connectors', demoRecord(['state'], ['available'])])
    ];
    return demoRecord(
      ['items', 'counts', 'availability'],
      [
        items,
        demoRecord(['all', 'channels', 'data', 'tools'], [items.length, channelsCount, dataCount, toolsCount]),
        availability
      ]
    );
  }

  private demoIntegrationsDetail(kind: string, id: string): DemoRecord {
    const catalog = this.demoIntegrationsCatalog();
    const items = Wire.rows(catalog, 'items');
    const matched = items.find((item: DemoRecord) => {
      const ref = Wire.object(item, 'ref');
      return Wire.text(ref, 'kind') === kind && Wire.text(ref, 'id') === id;
    });
    if (!matched) throw new HttpFailure(404, 'not_found');
    const ref = demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, kind, id]);
    const avail = demoRecord(['state'], ['available']);
    const sections: DemoRecord[] = kind === 'channel'
      ? [
        demoRecord(['kind', 'ref', 'availability', 'edit', 'configuration_groups'], ['connection', cloneRecord(ref), cloneRecord(avail), 'settings', ['connection']]),
        demoRecord(['kind', 'ref', 'availability', 'edit', 'configuration_groups'], ['conversation_and_push', cloneRecord(ref), cloneRecord(avail), 'settings', ['channel']])
      ]
      : [
        demoRecord(['kind', 'ref', 'availability', 'edit', 'configuration_groups', 'credentials_read_only'], ['extension_configuration', cloneRecord(ref), cloneRecord(avail), 'settings', ['general', 'advanced'], false]),
        demoRecord(['kind', 'ref', 'availability', 'edit'], ['information_access', cloneRecord(ref), cloneRecord(avail), 'settings']),
        demoRecord(['kind', 'ref', 'availability', 'edit'], ['lifecycle', cloneRecord(ref), cloneRecord(avail), 'settings'])
      ];
    return demoRecord(
      ['item', 'sections', 'availability'],
      [cloneRecord(matched), sections, Wire.rows(catalog, 'availability')]
    );
  }

  private ensureDemoModules(): void {
    if (this.demoModulesReady) return;
    this.demoModulesReady = true;
    this.demoModuleEnabled.set('briefing', true);
    this.demoModuleEnabled.set('second-opinion', true);
    this.demoModuleEnabled.set('execution-pools', false);
    this.demoModuleLoaded.set('briefing', true);
    this.demoModuleLoaded.set('second-opinion', true);
    this.demoModuleLoaded.set('execution-pools', false);
  }

  private demoModuleHotReload(moduleId: string): boolean {
    return moduleId === 'briefing' || moduleId === 'second-opinion';
  }

  private demoAssistantModulesView(): DemoRecord {
    this.ensureDemoModules();
    const enabled: string[] = [];
    const disabled: string[] = [];
    const loaded: string[] = [];
    let restartRequired = false;
    this.demoModuleEnabled.forEach((isEnabled: boolean, id: string) => {
      if (isEnabled) enabled.push(id);
      else disabled.push(id);
      const isLoaded = this.demoModuleLoaded.get(id) === true;
      if (isLoaded) loaded.push(id);
      if (isEnabled !== isLoaded) restartRequired = true;
    });
    enabled.sort();
    disabled.sort();
    loaded.sort();
    return demoRecord(
      ['enabled', 'disabled', 'opt_in', 'loaded', 'restart_required'],
      [enabled, disabled, ['execution-pools'], loaded, restartRequired]
    );
  }

  private demoAssistantModulesRoute(method: string, body: DemoRecord): DemoRecord {
    this.ensureDemoModules();
    if (method === 'PUT') {
      const moduleId = Wire.text(body, 'module').trim();
      const state = Wire.text(body, 'state').trim();
      if (!moduleId || (state !== 'enabled' && state !== 'disabled') || !this.demoModuleEnabled.has(moduleId)) {
        throw new HttpFailure(400, 'invalid_module_switch');
      }
      const nextOn = state === 'enabled';
      this.demoModuleEnabled.set(moduleId, nextOn);
      if (this.demoModuleHotReload(moduleId)) {
        this.demoModuleLoaded.set(moduleId, nextOn);
      }
    }
    return this.demoAssistantModulesView();
  }

  private demoCapabilitiesCatalog(): DemoRecord {
    this.ensureDemoModules();
    const items: DemoRecord[] = [];
    const categoryCounts: Map<string, number> = new Map();
    const bumpCategory = (slug: string): void => {
      categoryCounts.set(slug, (categoryCounts.get(slug) || 0) + 1);
    };

    this.demoChannelsData.forEach((ch: DemoRecord, id: string) => {
      bumpCategory('channels');
      items.push(demoRecord(
        ['ref', 'name', 'origin', 'categories', 'tier', 'availability'],
        [
          demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, 'channel', id]),
          Wire.text(ch, 'name', id),
          'standalone_channel',
          ['channels'],
          'featured',
          demoRecord(['state'], [Wire.bool(ch, 'enabled', true) ? 'available' : 'disabled'])
        ]
      ));
    });

    this.demoExtensionDetails.forEach((ext: DemoRecord, id: string) => {
      const cats = id === 'github' ? ['data', 'skills_tools'] : ['skills_tools'];
      for (const c of cats) bumpCategory(c);
      items.push(demoRecord(
        ['ref', 'name', 'description', 'origin', 'categories', 'tier', 'availability', 'contributions'],
        [
          demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, 'extension', id]),
          Wire.text(ext, 'name', id),
          Wire.text(ext, 'description', ''),
          'installed_extension',
          cats,
          'featured',
          demoRecord(['state'], [Wire.bool(ext, 'enabled', true) ? 'available' : 'disabled']),
          [demoRecord(['point', 'count', 'names'], ['connectors', 1, [Wire.text(ext, 'name', id)]])]
        ]
      ));
    });

    const pushBuiltin = (
      modId: string,
      modName: string,
      modCat: string,
      modTier: string,
      modPoint: string,
      modNames: string[]
    ): void => {
      const isEnabled = this.demoModuleEnabled.get(modId) === true;
      const isLoaded = this.demoModuleLoaded.get(modId) === true;
      const hotReload = this.demoModuleHotReload(modId);
      const restartRequired = !hotReload && isEnabled !== isLoaded;
      bumpCategory(modCat);
      items.push(demoRecord(
        ['ref', 'name', 'origin', 'categories', 'tier', 'availability', 'module_lifecycle', 'contributions'],
        [
          demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, 'builtin_module', modId]),
          modName,
          'builtin_module',
          [modCat],
          modTier,
          demoRecord(['state'], [isLoaded ? 'available' : 'module_off']),
          demoRecord(
            ['module_id', 'enabled', 'loaded', 'compiled', 'restart_required', 'hot_reload'],
            [modId, isEnabled, isLoaded, true, restartRequired, hotReload]
          ),
          [demoRecord(['point', 'count', 'names'], [modPoint, modNames.length, modNames])]
        ]
      ));
    };
    pushBuiltin('briefing', 'Daily Briefing', 'apps', 'featured', 'mcp_tools', ['briefing_digest']);
    pushBuiltin('second-opinion', 'Second Opinion', 'skills_tools', 'advanced', 'mcp_tools', ['second_opinion_review']);
    pushBuiltin('execution-pools', 'Execution Pools', 'models_engines', 'advanced', 'hub_routes', ['/api/v1/execution-pools']);

    const categories: DemoRecord[] = [];
    const pushCategory = (catId: string, label: string, order: number, icon: string): void => {
      categories.push(demoRecord(
        ['id', 'label', 'order', 'count', 'icon'],
        [catId, label, order, categoryCounts.get(catId) || 0, icon]
      ));
    };
    pushCategory('channels', 'Channels & Messaging', 0, 'channels');
    pushCategory('data', 'Services & Data', 1, 'archive');
    pushCategory('apps', 'Apps & Workspaces', 2, 'byApp');
    pushCategory('skills_tools', 'Skills & Tools', 3, 'skills');
    pushCategory('voice_media', 'Voice & Media', 4, 'recording');
    pushCategory('models_engines', 'Models & Engines', 5, 'model');
    pushCategory('appearance', 'Themes & Appearance', 6, 'lightMode');
    pushCategory('devices_infra', 'Devices & Infrastructure', 7, 'machine');
    pushCategory('governance_ops', 'Governance & Ops', 8, 'diagnostics');
    return demoRecord(['categories', 'items', 'total'], [categories, items, items.length]);
  }

  private demoCapabilitiesDetail(kind: string, id: string): DemoRecord {
    const catalog = this.demoCapabilitiesCatalog();
    const items = Wire.rows(catalog, 'items');
    const matched = items.find((item: DemoRecord) => {
      const ref = Wire.object(item, 'ref');
      return Wire.text(ref, 'kind') === kind && Wire.text(ref, 'id') === id;
    });
    if (!matched) throw new HttpFailure(404, 'not_found');
    const ref = demoRecord(['manager', 'kind', 'id'], [DEMO_MANAGER, kind, id]);
    const avail = cloneRecord(Wire.object(matched, 'availability'));
    const sections: DemoRecord[] = kind === 'builtin_module'
      ? []
      : kind === 'channel'
        ? [
          demoRecord(['kind', 'ref', 'availability', 'edit'], ['connection', cloneRecord(ref), cloneRecord(avail), 'settings']),
          demoRecord(['kind', 'ref', 'availability', 'edit'], ['routing', cloneRecord(ref), cloneRecord(avail), 'settings'])
        ]
        : [
          demoRecord(['kind', 'ref', 'availability', 'edit', 'credentials_edit'], ['configuration', cloneRecord(ref), cloneRecord(avail), 'settings', 'settings'])
        ];
    return demoRecord(['item', 'sections'], [cloneRecord(matched), sections]);
  }

  private channelsRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const list: DemoRecord[] = [];
      this.demoChannelsData.forEach((v: DemoRecord) => list.push(cloneRecord(v)));
      return demoRecord(['channels'], [list]);
    }
    if (parts.length === 2) {
      const id = parts[1];
      const existing = this.demoChannelsData.get(id);
      if (!existing) throw new HttpFailure(404, 'not_found');
      if (method === 'GET') return demoRecord(['channel'], [cloneRecord(existing)]);
      if (method === 'PUT') {
        const expected = Wire.text(body, 'expected_revision');
        const currentRev = Wire.text(existing, 'revision');
        if (expected && expected !== currentRev) {
          const conflictBody = demoRecord(['code', 'error', 'current'], ['settings_moved', 'Channel settings moved', demoRecord(['revision'], [currentRev])]);
          throw new HttpFailure(409, 'settings_moved', false, false, '', '', '', '', '', JSON.stringify(conflictBody));
        }
        const next = cloneRecord(existing);
        if (Wire.has(body, 'enabled')) next['enabled'] = Wire.bool(body, 'enabled');
        if (Wire.has(body, 'target')) next['target'] = cloneRecord(Wire.object(body, 'target'));
        if (Wire.has(body, 'features')) {
          const patch = Wire.object(body, 'features');
          const feats = Wire.rows(next, 'features').map((f: DemoRecord) => {
            const copy = cloneRecord(f);
            const fid = Wire.text(copy, 'id');
            if (Wire.has(patch, fid)) copy['on'] = Wire.bool(patch, fid);
            return copy;
          });
          next['features'] = feats;
        }
        next['revision'] = 'chan-rev-' + (++this.counter);
        this.demoChannelsData.set(id, next);
        return demoRecord(['channel'], [cloneRecord(next)]);
      }
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private extensionsRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1) throw new HttpFailure(404, 'demo_unsupported');
    if (parts.length === 3 && parts[1] === '-' && parts[2] === 'offload' && method === 'GET') {
      const provider = demoRecord(['extension', 'id', 'name', 'kinds', 'restore'],
        ['cloud-archive', 'archive', 'Cloud Archive', ['file', 'dir'], true]);
      return demoRecord(['providers'], [[provider]]);
    }
    if (parts.length >= 6 && parts[2] === '-' && parts[3] === 'offload') {
      return this.demoOffloadRoute(parts, query, method, body);
    }
    if (parts.length === 3 && parts[1] === 'voice' && method === 'GET') {
      if (parts[2] === 'info') {
        return demoRecord(['protocol', 'features', 'model'], [2, ['resume', 'speech_gate'], 'persona-voice-realtime']);
      }
      if (parts[2] === 'voices') {
        return demoRecord(
          ['voices', 'default', 'stale'],
          [
            [
              demoRecord(['id', 'name'], ['alloy', 'Alloy']),
              demoRecord(['id', 'name'], ['nova', 'Nova']),
              demoRecord(['id', 'name'], ['shimmer', 'Shimmer']),
              demoRecord(['id', 'name'], ['echo', 'Echo'])
            ],
            'alloy',
            false
          ]
        );
      }
    }
    if (parts.length < 3 || parts[2] !== '-') throw new HttpFailure(404, 'demo_unsupported');
    const id = parts[1];
    const ext = this.demoExtensionDetails.get(id);
    if (!ext) throw new HttpFailure(404, 'not_found');
    if (parts.length === 3 && method === 'GET') return cloneRecord(ext);
    if (parts.length === 4 && parts[3] === 'config' && method === 'PUT') {
      const expected = Wire.text(body, 'expected_revision');
      const currentRev = Wire.text(ext, 'revision');
      if (expected && expected !== currentRev) {
        const conflictBody = demoRecord(
          ['code', 'error', 'current'],
          ['settings_moved', 'Extension settings changed elsewhere', demoRecord(['config', 'revision'], [cloneRecord(Wire.object(ext, 'config')), currentRev])]
        );
        throw new HttpFailure(409, 'settings_moved', false, false, '', '', '', '', '', JSON.stringify(conflictBody));
      }
      if (!Wire.has(body, 'config')) throw new HttpFailure(400, 'bad_request');
      ext['config'] = cloneRecord(Wire.object(body, 'config'));
      ext['revision'] = 'ext-rev-' + id + '-' + (++this.counter);
      return cloneRecord(ext);
    }
    if (parts.length === 5 && parts[3] === 'secrets' && method === 'PUT') {
      const secretName = parts[4];
      const hasRef = Wire.has(body, 'reference'), hasVal = Wire.has(body, 'value');
      if (hasRef === hasVal || Object.keys(body).some((key: string) => !['reference', 'value'].includes(key))) {
        throw new HttpFailure(400, 'invalid_secret');
      }
      const rawText = hasRef ? Wire.text(body, 'reference').trim() : (typeof body['value'] === 'string' ? body['value'] as string : '');
      if (!rawText.trim()) throw new HttpFailure(400, 'invalid_secret');
      const secrets = Wire.rows(ext, 'secrets');
      const idx = secrets.findIndex((row: DemoRecord) => Wire.text(row, 'name') === secretName);
      if (idx < 0) throw new HttpFailure(404, 'not_found');
      const nextRow = hasRef ? cloneRecord(secrets[idx]) : omitFields(secrets[idx], ['reference']);
      nextRow['set'] = true;
      if (hasRef) {
        nextRow['reference'] = demoRecord(
          ['provider', 'provider_name', 'reference', 'title'],
          ['onepassword', '1Password', rawText, 'Secret Reference']
        );
      }
      secrets[idx] = nextRow;
      ext['secrets'] = secrets;
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 5 && parts[3] === 'secrets' && method === 'DELETE') {
      const secretName = parts[4];
      const secrets = Wire.rows(ext, 'secrets');
      const idx = secrets.findIndex((row: DemoRecord) => Wire.text(row, 'name') === secretName);
      if (idx < 0) throw new HttpFailure(404, 'not_found');
      const nextRow = omitFields(secrets[idx], ['reference']);
      nextRow['set'] = false;
      secrets[idx] = nextRow;
      ext['secrets'] = secrets;
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 5 && parts[3] === 'handoff-rules' && method === 'DELETE') {
      const ruleId = parts[4];
      const rules = Wire.rows(ext, 'handoff_rules');
      if (!rules.some((row: DemoRecord) => Wire.text(row, 'id') === ruleId)) {
        throw new HttpFailure(404, 'no_rule');
      }
      ext['handoff_rules'] = rules.filter((row: DemoRecord) => Wire.text(row, 'id') !== ruleId);
      return demoRecord(['ok'], [true]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoOffloadRoute(parts: string[], _query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    const extId = parts[1];
    const cid = parts[4];
    if (extId !== 'cloud-archive' || cid !== 'archive') throw new HttpFailure(404, 'not_found');
    const actionPart = parts[5];
    if (parts.length === 6 && actionPart === 'inventory' && method === 'GET') {
      let total = 0;
      for (const item of this.demoOffloadItemsData) total += Wire.number(item, 'bytes', 0);
      return demoRecord(['state', 'at', 'total_bytes', 'partial', 'items'],
        ['ready', Math.floor(Date.now() / 1000), total, false, cloneRecords(this.demoOffloadItemsData)]);
    }
    if (parts.length === 6 && actionPart === 'run' && method === 'POST') {
      const action = Wire.text(body, 'action');
      const dryRun = Wire.bool(body, 'dry_run', false);
      const confirm = Wire.bool(body, 'confirm', false);
      const install = Wire.bool(body, 'install', false);
      if (!dryRun && !confirm) throw new HttpFailure(400, 'confirmation_required');
      if (action === 'offload') {
        const paths = Wire.strings(body, 'paths');
        if (paths.length === 0) throw new HttpFailure(400, 'bad_request');
        const refused: DemoRecord[] = [];
        for (const p of paths) {
          if (p.includes('.ssh') || p.includes('.persona')) {
            refused.push(demoRecord(['path', 'refusal', 'reason'], [p, 'credentials', 'Protected credentials cannot be offloaded']));
          }
        }
        if (refused.length > 0) {
          const payload = demoRecord(['code', 'error', 'items'], ['offload_refused', 'Offload refused by protection rules', refused]);
          throw new HttpFailure(422, 'offload_refused', false, false, '', '', '', '', '', JSON.stringify(payload));
        }
        if (!dryRun && !install && paths.some((p: string) => p.includes('needs-tool'))) {
          const tool = demoRecord(['name', 'title', 'installed', 'source'], ['rclone', 'rclone CLI', false, 'Install rclone to upload offloaded archives.']);
          const payload = demoRecord(['code', 'error', 'tool'], ['tool_install_required', 'rclone is required on this computer', tool]);
          throw new HttpFailure(409, 'tool_install_required', false, false, '', '', '', '', '', JSON.stringify(payload));
        }
        if (dryRun) {
          const checks = paths.map((p: string): DemoRecord => demoRecord(['path', 'ok', 'bytes'], [p, true, 4 * 1024 * 1024 * 1024]));
          return demoRecord(['status', 'items'], ['ok', checks]);
        }
        const jobId = 'offload-job-' + String(++this.counter);
        const totalBytes = paths.length * 4 * 1024 * 1024 * 1024;
        const job = demoRecord(['state', 'phase', 'done_bytes', 'total_bytes', 'freed_bytes', 'items'],
          ['done', 'verify', totalBytes, totalBytes, totalBytes,
            paths.map((p: string): DemoRecord => demoRecord(['path', 'status', 'bytes'], [p, 'done', 4 * 1024 * 1024 * 1024]))]);
        this.demoOffloadJobs.set(jobId, job);
        for (const p of paths) {
          const name = p.split('/').pop() || p;
          this.demoOffloadItemsData.push(demoRecord(['id', 'name', 'kind', 'bytes', 'origin_path', 'restorable'],
            ['offload-item-' + String(++this.counter), name, 'file', 4 * 1024 * 1024 * 1024, p, true]));
        }
        return demoRecord(['job'], [jobId]);
      }
      if (action === 'restore') {
        const ids = Wire.strings(body, 'items');
        if (ids.length === 0) throw new HttpFailure(400, 'bad_request');
        if (dryRun) {
          return demoRecord(['status', 'items'], ['ok', ids.map((id: string): DemoRecord => demoRecord(['id', 'ok'], [id, true]))]);
        }
        const jobId = 'restore-job-' + String(++this.counter);
        this.demoOffloadItemsData = this.demoOffloadItemsData.filter((it: DemoRecord) => !ids.includes(Wire.text(it, 'id')));
        const job = demoRecord(['state', 'phase', 'done_bytes', 'total_bytes', 'freed_bytes', 'items'],
          ['done', 'download', 8 * 1024 * 1024 * 1024, 8 * 1024 * 1024 * 1024, 0,
            ids.map((id: string): DemoRecord => demoRecord(['id', 'status'], [id, 'done']))]);
        this.demoOffloadJobs.set(jobId, job);
        return demoRecord(['job'], [jobId]);
      }
      throw new HttpFailure(400, 'bad_request');
    }
    if (parts.length === 7 && actionPart === 'jobs') {
      const jobId = parts[6];
      const existing = this.demoOffloadJobs.get(jobId);
      if (!existing) throw new HttpFailure(404, 'not_found');
      if (method === 'GET') return cloneRecord(existing);
      if (method === 'DELETE') {
        existing['state'] = 'canceled';
        return demoRecord(['canceled'], [true]);
      }
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private interactions(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, extraHeaders?: Record<string, string>): DemoRecord {
    if (parts.length === 1 && method === 'GET') return demoRecord(['interactions'],
      [cloneRecords(this.interactionsData.filter((item: DemoRecord) => Wire.text(item, 'status') === 'open'))]);
    if (parts.length === 2 && parts[1] === 'history' && method === 'GET') {
      const machineFilter = query['machine_id'] || '';
      const sessionFilter = query['session_id'] || '';
      const filtered = this.interactionsData.filter((item: DemoRecord) => {
        if (machineFilter && Wire.text(item, 'machine_id') !== machineFilter) return false;
        if (sessionFilter && Wire.text(item, 'session_id') !== sessionFilter) return false;
        return true;
      });
      return demoRecord(['interactions'], [cloneRecords(filtered)]);
    }
    if (parts.length === 3 && parts[2] === 'reanswer' && method === 'POST') {
      const request = this.interactionsData.find((item: DemoRecord) => Wire.text(item, 'id') === parts[1]);
      if (!request) throw new HttpFailure(404, 'not_found');
      const answeredBy = Wire.text(request, 'answered_by');
      const reanswerable = Wire.bool(request, 'reanswerable');
      if (answeredBy !== 'assistant' && !reanswerable) throw new HttpFailure(409, 'not_delegated');
      const rawAnswers = body['answers'];
      if (!rawAnswers || typeof rawAnswers !== 'object' || Array.isArray(rawAnswers)) throw new HttpFailure(400, 'no_answer');
      const ansRec = rawAnswers as DemoRecord;
      const keys = Object.keys(ansRec);
      if (!keys.length || keys.some((k: string) => typeof ansRec[k] !== 'string' || !(ansRec[k] as string).trim())) {
        throw new HttpFailure(400, 'no_answer');
      }
      const nextRes = cloneRecord(Wire.object(request, 'resolution'));
      nextRes['answers'] = cloneRecord(ansRec);
      request['resolution'] = nextRes;
      const inner = Wire.object(request, 'interaction');
      inner['resolution'] = cloneRecord(nextRes);
      request['interaction'] = inner;
      return demoRecord(
        ['ok', 'id', 'answers', 'reason', 'answered_by', 'reanswered'],
        [true, parts[1], cloneRecord(ansRec), Wire.text(request, 'reason'), 'assistant', true]
      );
    }
    if (parts.length === 3 && parts[2] === 'resolve' && method === 'POST') {
      const request = this.interactionsData.find((item: DemoRecord) => Wire.text(item, 'id') === parts[1]);
      if (!request || Wire.text(request, 'status') !== 'open') throw new HttpFailure(409, 'request_updated');
      const interaction = Wire.object(request, 'interaction');
      const kind = Wire.text(interaction, 'kind');
      const toolName = Wire.text(interaction, 'tool_name');
      const featuresRaw = extraHeaders ? (extraHeaders['X-Persona-Features'] || '') : '';
      const headerFeatures = featuresRaw.split(',').map((s: string) => s.trim()).filter((s: string) => !!s);
      if (body['dismiss'] === true && Object.keys(body).length === 1) {
        request['status'] = 'resolved';
        interaction['status'] = 'resolved';
        request['interaction'] = interaction;
        return demoRecord(['status'], ['resolved']);
      }
      if (kind === 'plan') {
        if (typeof body['approve'] !== 'boolean' || Object.keys(body).some((key: string) => !['approve', 'feedback', 'mode'].includes(key))) {
          throw new HttpFailure(400, 'demo_invalid_resolution');
        }
        request['status'] = 'resolved'; request['resolution'] = cloneRecord(body);
        interaction['status'] = 'resolved'; request['interaction'] = interaction;
        const session = this.sessionsData.find((item: DemoRecord) => Wire.text(item, 'session_id') === Wire.text(request, 'session_id'));
        if (session) { session['status'] = body['approve'] ? 'working' : 'interrupted'; session['state'] = body['approve'] ? 'working' : 'idle'; }
        if (session) this.appendTranscript(DEMO_MACHINE, Wire.text(session, 'session_id'), [this.item('assistant', body['approve'] ? 'Plan approved in the local demo.' : 'Plan declined in the local demo.')]);
        return demoRecord(['status'], ['resolved']);
      }
      if (kind === 'permission') {
        if (typeof body['allow'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_resolution');
        const allow = body['allow'] === true;
        if (toolName === 'secret_handoff' && allow && !headerFeatures.includes('secret_handoff')) {
          throw new HttpFailure(403, 'secret_handoff_elsewhere');
        }
        if (toolName === 'secret_run' && allow) {
          const toolInput = Wire.object(interaction, 'tool_input');
          if (Wire.text(toolInput, 'delivery') === 'env' && !headerFeatures.includes('secret_run_env')) {
            throw new HttpFailure(403, 'secret_run_env_elsewhere');
          }
          const values = Wire.object(body, 'values');
          if (!Wire.text(values, 'password').trim()) throw new HttpFailure(400, 'demo_invalid_resolution');
        }
        const sanitized = omitFields(body, ['values']);
        request['status'] = 'resolved'; request['resolution'] = sanitized;
        request['answered_via'] = demoRecord(['kind', 'device_id', 'device', 'platform', 'role', 'owner'], ['device', 'dev_demo_phone', 'Demo Phone', 'harmonyos', 'full', true]);
        interaction['status'] = 'resolved'; request['interaction'] = interaction;
        return demoRecord(['status'], ['resolved']);
      }
      if (kind === 'question') {
        if (body['cancel'] !== true && !Object.keys(Wire.object(body, 'answers')).length) {
          throw new HttpFailure(400, 'demo_invalid_resolution');
        }
        request['status'] = 'resolved'; request['resolution'] = cloneRecord(body);
        request['answered_via'] = demoRecord(['kind', 'device_id', 'device', 'platform', 'role', 'owner'], ['device', 'dev_demo_phone', 'Demo Phone', 'harmonyos', 'full', true]);
        interaction['status'] = 'resolved'; request['interaction'] = interaction;
        return demoRecord(['status'], ['resolved']);
      }
      if (kind === 'screen') {
        const hasKeys = Array.isArray(body['keys']) && (body['keys'] as Object[]).length > 0;
        const hasOpt = !!Wire.text(body, 'option') || Wire.strings(body, 'options').length > 0 || !!Wire.text(body, 'text');
        if (!hasKeys && !hasOpt) throw new HttpFailure(400, 'demo_invalid_resolution');
        const sanitized = Wire.bool(interaction, 'secret') ? omitFields(body, ['text']) : cloneRecord(body);
        request['status'] = 'resolved'; request['resolution'] = sanitized;
        request['answered_via'] = demoRecord(['kind', 'device_id', 'device', 'platform', 'role', 'owner'], ['device', 'dev_demo_phone', 'Demo Phone', 'harmonyos', 'full', true]);
        interaction['status'] = 'resolved'; request['interaction'] = interaction;
        return demoRecord(['status'], ['resolved']);
      }
      throw new HttpFailure(400, 'demo_invalid_resolution');
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private recordingsRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET' && query['now'] === '1') {
      return demoRecord(['now'], [cloneRecords(this.activeRecordingsNowData)]);
    }
    if (parts.length === 3 && parts[2] === 'stop' && method === 'POST') {
      const targetId = parts[1].toLowerCase();
      this.activeRecordingsNowData = this.activeRecordingsNowData.filter((rec: DemoRecord) => Wire.text(rec, 'id').toLowerCase() !== targetId);
      return demoRecord(['state'], ['ended']);
    }
    if (parts.length === 3 && parts[2] === 'keep' && method === 'POST') {
      const reason = Wire.text(body, 'reason');
      if (reason !== 'quiet' && reason !== 'long') throw new HttpFailure(400, 'bad_reminder');
      return demoRecord(['kept'], [true]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private preferences(kind: string, parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length !== 1) throw new HttpFailure(404, 'demo_unsupported');
    const current = kind === 'pins' ? this.pinsData : this.mutesData;
    if (method === 'GET') return cloneRecord(current);
    if (method !== 'PUT') throw new HttpFailure(404, 'demo_unsupported');
    const spaces = this.safeStringList(body, 'spaces'), sessions = this.safeStringList(body, 'sessions');
    const next = demoRecord(['spaces', 'sessions'], [spaces, sessions]);
    if (kind === 'mutes') next['allowed'] = this.safeStringList(body, 'allowed');
    if (Object.keys(body).some((key: string) => !['spaces', 'sessions', 'allowed'].includes(key)) || kind === 'pins' && Wire.has(body, 'allowed'))
      throw new HttpFailure(400, 'demo_invalid_input');
    if (kind === 'pins') this.pinsData = next; else this.mutesData = next;
    return cloneRecord(next);
  }

  private safeStringList(body: DemoRecord, key: string): string[] {
    const value = body[key];
    if (!Array.isArray(value) || (value as Object[]).length > 512 || (value as Object[]).some((item: Object) => typeof item !== 'string' || utf8Bytes(item as string) > 512))
      throw new HttpFailure(400, 'demo_invalid_input');
    return (value as Object[]).map((item: Object) => item as string).filter((item: string, index: number, all: string[]) => all.indexOf(item) === index);
  }

  private projectDemoTodoView(todo: DemoRecord, rank: number): DemoRecord {
    const copy = cloneRecord(todo);
    const done = !!Wire.text(copy, 'done_at');
    const st = Wire.text(copy, 'state', Wire.text(copy, 'status'));
    const sup = Wire.object(copy, 'supervision');
    const review = Wire.text(sup, 'state');
    let section = 'todo';
    let phase = 'todo';
    let reason = 'rest';
    if (done) {
      section = 'done'; phase = 'done'; reason = 'completed';
    } else if (review === 'user_check' || review === 'needs_user' || st === 'needs_you') {
      section = 'needs_you'; phase = 'needs_you'; reason = review === 'user_check' ? 'verify' : 'owner_decides';
    } else if (st === 'working') {
      section = 'working'; phase = 'working'; reason = 'agent_running';
    } else if (st === 'waiting' || Object.keys(Wire.object(copy, 'wait')).length > 0) {
      section = 'waiting'; phase = 'waiting'; reason = 'awaits_reply';
    } else if (st === 'unread') {
      section = 'just_finished'; phase = 'ready'; reason = 'finished_unseen';
    }
    copy['view'] = demoRecord(['phase', 'section', 'reason', 'rank'], [phase, section, reason, rank]);
    return copy;
  }

  private acceptOneDemoTodo(item: DemoRecord, askedAt: string): DemoRecord {
    const id = Wire.text(item, 'id');
    if (Wire.text(item, 'done_at')) return demoRecord(['todo_id', 'result'], [id, 'handled']);
    const sup = Wire.object(item, 'supervision');
    if (Wire.text(sup, 'state').trim() !== 'user_check') {
      return demoRecord(['todo_id', 'result', 'code'], [id, 'skipped', 'not_verification']);
    }
    const ask = Wire.object(item, 'ask');
    const itemVerdict = Wire.text(ask, 'verdict').trim();
    const itemAskedAt = Wire.text(ask, 'asked_at').trim();
    const itemOutcome = Wire.text(ask, 'outcome').trim();
    if (itemVerdict && itemAskedAt && itemOutcome !== '' && itemOutcome !== 'done') {
      return demoRecord(['todo_id', 'result', 'code'], [id, 'skipped', 'not_verification']);
    }
    const delivery = Wire.object(item, 'delivery');
    if (Wire.text(delivery, 'unblock') === 'user') {
      return demoRecord(['todo_id', 'result', 'code'], [id, 'skipped', 'owner_approval']);
    }
    if (askedAt !== itemAskedAt) {
      return demoRecord(['todo_id', 'result', 'code'], [id, 'skipped', 'round_changed']);
    }
    const updated = cloneRecord(item);
    const nowIso = new Date().toISOString();
    const nextSup = cloneRecord(sup);
    nextSup['state'] = 'accepted';
    const reviews = Wire.rows(nextSup, 'reviews');
    reviews.push(demoRecord(['verdict', 'at'], ['accepted', nowIso]));
    nextSup['reviews'] = reviews;
    updated['supervision'] = nextSup;
    updated['done_at'] = nowIso;
    updated['done_by'] = 'review';
    updated['state'] = 'done';
    updated['status'] = 'done';
    updated['updated_at'] = nowIso;
    this.todosData = this.todosData.map((row: DemoRecord) => Wire.text(row, 'id') === id ? updated : row);
    return demoRecord(['todo_id', 'result'], [id, 'accepted']);
  }

  private todosRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const projected = this.todosData.map((item: DemoRecord, idx: number) => this.projectDemoTodoView(item, idx));
      const secCounts = new Map<string, number>();
      for (const row of projected) {
        const sec = Wire.text(Wire.object(row, 'view'), 'section', 'todo');
        secCounts.set(sec, (secCounts.get(sec) || 0) + 1);
      }
      const secOf = (key: string): number => secCounts.get(key) || 0;
      const open = secOf(TODO_LIST_SECTIONS[0]) + secOf(TODO_LIST_SECTIONS[1]) +
        secOf(TODO_LIST_SECTIONS[2]) + secOf(TODO_LIST_SECTIONS[3]) +
        secOf(TODO_LIST_SECTIONS[4]) + secOf(TODO_LIST_SECTIONS[5]);
      const secKeys: string[] = TODO_LIST_SECTIONS.map((s: string) => s);
      const secValues: Object[] = secKeys.map((s: string) => secOf(s));
      const counts = demoRecord(
        ['open', 'needs_you', 'in_progress', 'sections'],
        [open, secOf(TODO_LIST_SECTIONS[0]), secOf(TODO_LIST_SECTIONS[2]) + secOf(TODO_LIST_SECTIONS[3]), demoRecord(secKeys, secValues)]
      );
      const board = this.buildDemoTodoBoard(projected, {});
      return demoRecord(['todos', 'counts', 'board'], [projected, counts, board]);
    }
    if (parts.length === 1 && method === 'POST') {
      this.ensureRoom(this.todosData);
      const title = nonEmpty(Wire.text(body, 'title')), notes = textWithin(Wire.text(body, 'notes'), 20000);
      const dueDate = Wire.text(body, 'due_date');
      const dueAt = Wire.text(body, 'due_at');
      if (dueDate && !/^\d{4}-\d{2}-\d{2}$/.test(dueDate)) throw new HttpFailure(400, 'demo_invalid_input');
      if (dueAt && !Number.isFinite(Date.parse(dueAt))) throw new HttpFailure(400, 'demo_invalid_input');
      const todo = demoRecord(['id', 'manager', 'title', 'notes', 'state', 'status', 'origin', 'created_at', 'updated_at', 'agents', 'spaces'],
        ['demo-todo-' + (++this.counter), DEMO_MANAGER, title, notes, 'not_started', 'not_started', 'manual',
          '2026-11-11T09:30:00Z', '2026-11-11T09:30:00Z', [], []]);
      if (dueAt) todo['due_at'] = dueAt;
      else if (dueDate) todo['due_date'] = dueDate;
      if (Wire.text(body, 'part_of')) todo['part_of'] = Wire.text(body, 'part_of');
      if (Wire.text(body, 'direction_id')) todo['direction_id'] = Wire.text(body, 'direction_id');
      this.todosData.unshift(todo); return demoRecord(['todo'], [cloneRecord(todo)]);
    }
    if (parts.length === 2 && parts[1] === 'accept-verifications' && method === 'POST') {
      const conv = Wire.text(body, 'conversation').trim();
      if (!conv || conv !== this.mainId) throw new HttpFailure(403, 'not_main_conversation');
      const rawItems = Array.isArray(body['items']) ? (body['items'] as Object[]) : [];
      if (!rawItems.length || rawItems.length > 50) throw new HttpFailure(400, 'demo_invalid_input');
      const results: DemoRecord[] = [];
      let accepted = 0, handled = 0, skipped = 0, failed = 0;
      const seenIds = new Set<string>();
      for (const entry of rawItems) {
        const rec = Wire.record(entry);
        const todoId = Wire.text(rec, 'todo_id').trim();
        const askedAt = Wire.text(rec, 'asked_at').trim();
        if (!todoId || seenIds.has(todoId)) throw new HttpFailure(400, 'demo_invalid_input');
        seenIds.add(todoId);
        const found = this.todosData.find((t: DemoRecord) => Wire.text(t, 'id') === todoId);
        if (!found) {
          results.push(demoRecord(['todo_id', 'result', 'code'], [todoId, 'failed', 'not_found']));
          failed++;
          continue;
        }
        const res = this.acceptOneDemoTodo(found, askedAt);
        const kind = Wire.text(res, 'result');
        if (kind === 'accepted') accepted++;
        else if (kind === 'handled') handled++;
        else if (kind === 'skipped') skipped++;
        else failed++;
        results.push(res);
      }
      return demoRecord(['results', 'accepted', 'handled', 'skipped', 'failed'], [results, accepted, handled, skipped, failed]);
    }
    if (parts.length < 2) throw new HttpFailure(404, 'demo_todo_not_found');
    const id = parts[1], todo = this.todosData.find((item: DemoRecord) => Wire.text(item, 'id') === id);
    if (!todo) throw new HttpFailure(404, 'demo_todo_not_found');
    if (parts.length === 3 && parts[2] === 'seen' && ['PUT', 'DELETE'].includes(method)) {
      let updated = cloneRecord(todo);
      if (method === 'PUT') updated['seen_at'] = new Date().toISOString();
      else updated = omitFields(updated, ['seen_at']);
      this.todosData = this.todosData.map((item: DemoRecord) => item === todo ? updated : item);
      return demoRecord(['todo'], [cloneRecord(updated)]);
    }
    if (parts.length === 3 && parts[2] === 'accept' && method === 'POST') {
      const res = this.acceptOneDemoTodo(todo, Wire.text(body, 'asked_at').trim());
      const next = this.todosData.find((item: DemoRecord) => Wire.text(item, 'id') === id) || todo;
      return demoRecord(['todo', 'taken'], [cloneRecord(next), Wire.text(res, 'result') === 'accepted']);
    }
    if (parts.length === 2 && method === 'GET') return demoRecord(['todo'], [cloneRecord(todo)]);
    if (parts.length === 2 && method === 'PATCH') {
      const allowed = ['title','notes','done','due_at','due_date','remind_at','priority','project'];
      if (Object.keys(body).some((key: string) => !allowed.includes(key))) throw new HttpFailure(400, 'demo_invalid_input');
      let updated = cloneRecord(todo);
      if (Wire.has(body, 'title')) updated['title'] = nonEmpty(Wire.text(body, 'title'));
      if (Wire.has(body, 'notes')) updated['notes'] = textWithin(Wire.text(body, 'notes'), 20000);
      if (Wire.has(body,'due_at') || Wire.has(body,'due_date')) {
        const at=Wire.text(body,'due_at'), day=Wire.text(body,'due_date');
        if (at && day || at && !Number.isFinite(Date.parse(at)) || day && !/^\d{4}-\d{2}-\d{2}$/.test(day)) throw new HttpFailure(400,'demo_invalid_input');
        updated=omitFields(updated,['due_at','due_date']); if (at) updated['due_at']=at; if (day) updated['due_date']=day;
      }
      if (Wire.has(body,'remind_at')) {
        const at=Wire.text(body,'remind_at'); if (at && !Number.isFinite(Date.parse(at))) throw new HttpFailure(400,'demo_invalid_input');
        updated=omitFields(updated,['remind_at','reminded_at']); if (at) updated['remind_at']=at;
      }
      if (Wire.has(body,'priority')) {
        const priority=Wire.text(body,'priority'); if (!['','normal','low','high'].includes(priority)) throw new HttpFailure(400,'demo_invalid_input');
        updated['priority']=priority==='normal' ? '' : priority;
      }
      if (Wire.has(body,'project')) {
        const slug=Wire.text(body,'project');
        if (slug && !this.knowledgeData.some((row:DemoRecord)=>Wire.text(row,'kind')==='projects' && Wire.text(row,'id')===slug))
          throw new HttpFailure(400,'demo_invalid_input');
        if (slug) updated['project']=slug; else updated=omitFields(updated,['project']);
      }
      if (Wire.has(body, 'done')) {
        if (typeof body['done'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        if (body['done']) { updated['done_at'] = '2026-11-11T09:30:00Z'; updated['done_by'] = 'demo'; updated['state'] = 'done'; updated['status'] = 'done'; }
        else {
          updated = omitFields(updated, ['done_at', 'done_by']);
          updated['reopened_at'] = '2026-11-11T09:30:00Z'; updated['state'] = 'not_started'; updated['status'] = 'not_started';
        }
      }
      updated['updated_at'] = '2026-11-11T09:30:00Z'; this.todosData = this.todosData.map((item: DemoRecord) => item === todo ? updated : item);
      return demoRecord(['todo'], [cloneRecord(updated)]);
    }
    if (parts.length === 2 && method === 'DELETE') {
      this.todosData = this.todosData.filter((item: DemoRecord) => item !== todo); return demoRecord(['deleted'], [true]);
    }
    if (parts.length === 3 && parts[2] === 'decisions') {
      const list = this.todoDecisionsData.get(id) || [];
      if (method === 'GET') {
        const includeAll = query['all'] === '1' || query['all'] === 'true';
        const filtered = includeAll ? list : list.filter((d: DemoRecord) => !Wire.text(d, 'superseded_by'));
        return demoRecord(['decisions'], [cloneRecords(filtered)]);
      }
      if (method === 'POST') {
        const question = nonEmpty(Wire.text(body, 'question'), 1000);
        const choice = nonEmpty(Wire.text(body, 'choice'), 1000);
        const reason = textWithin(Wire.text(body, 'reason').trim(), 4000);
        const supersedesId = Wire.text(body, 'supersedes_id').trim();
        const nextId = 'demo-dec-' + (++this.counter);
        const nextList = list.map((entry: DemoRecord) => cloneRecord(entry));
        if (supersedesId) {
          const target = nextList.find((entry: DemoRecord) => Wire.text(entry, 'id') === supersedesId);
          if (!target) throw new HttpFailure(404, 'decision_not_found');
          target['superseded_by'] = nextId;
        }
        const created = demoRecord(
          ['id', 'todo_id', 'question', 'choice', 'reason', 'source', 'source_machine', 'source_session', 'source_message', 'supersedes_id', 'superseded_by', 'created_at'],
          [nextId, id, question, choice, reason, 'manual', '', '', '', supersedesId, '', '2026-11-27T09:15:00Z']
        );
        nextList.push(created);
        this.todoDecisionsData.set(id, nextList);
        return demoRecord(['decision', 'inserted'], [cloneRecord(created), true]);
      }
    }
    if (parts.length === 4 && parts[2] === 'decisions' && method === 'PATCH') {
      const decisionId = parts[3];
      const list = (this.todoDecisionsData.get(id) || []).map((entry: DemoRecord) => cloneRecord(entry));
      const row = list.find((entry: DemoRecord) => Wire.text(entry, 'id') === decisionId);
      if (!row) throw new HttpFailure(404, 'decision_not_found');
      if (!Wire.has(body, 'supersedes_id') || typeof body['supersedes_id'] !== 'string') {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const nextSup = Wire.text(body, 'supersedes_id').trim();
      const prevSup = Wire.text(row, 'supersedes_id');
      if (prevSup) {
        const oldTarget = list.find((entry: DemoRecord) => Wire.text(entry, 'id') === prevSup);
        if (oldTarget && Wire.text(oldTarget, 'superseded_by') === decisionId) oldTarget['superseded_by'] = '';
      }
      if (nextSup) {
        const newTarget = list.find((entry: DemoRecord) => Wire.text(entry, 'id') === nextSup);
        if (!newTarget || nextSup === decisionId) throw new HttpFailure(400, 'demo_invalid_input');
        newTarget['superseded_by'] = decisionId;
      }
      row['supersedes_id'] = nextSup;
      this.todoDecisionsData.set(id, list);
      return demoRecord(['decision'], [cloneRecord(row)]);
    }
    if (parts.length === 5 && parts[2] === 'agents' && ['PUT', 'DELETE'].includes(method)) {
      const machine = parts[3], sessionId = parts[4];
      const agent = this.sessionsData.find((item: DemoRecord) => Wire.text(item, 'machine_id') === machine && Wire.text(item, 'session_id') === sessionId);
      if (!agent || machine !== DEMO_MACHINE) throw new HttpFailure(404, 'demo_agent_not_found');
      const rows = Wire.rows(todo, 'agents').filter((item: DemoRecord) => !(Wire.text(item, 'machine_id') === machine && Wire.text(item, 'session_id') === sessionId));
      if (method === 'PUT') rows.push(demoRecord(['machine_id', 'session_id', 'title', 'cwd', 'agent', 'source', 'linked_at'],
        [machine, sessionId, Wire.text(agent, 'title'), Wire.text(agent, 'cwd'), Wire.text(agent, 'launcher'), 'manual', '2026-11-11T09:30:00Z']));
      todo['agents'] = rows; return demoRecord(['todo'], [cloneRecord(todo)]);
    }
    if (parts.length === 3 && parts[2] === 'pipeline' && method === 'GET') {
      const pipeline = this.demoRolePipelines.get(id);
      if (!pipeline) throw new HttpFailure(404, 'demo_pipeline_not_found');
      return demoRecord(['pipeline'], [cloneRecord(pipeline)]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoPersonalTodo(row: DemoRecord): DemoRecord {
    const result: DemoRecord = {};
    for (const key of DEMO_PERSONAL_TODO_FIELDS) {
      if (Wire.has(row, key)) result[key] = row[key];
    }
    return cloneRecord(result);
  }

  private personalTodosRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    const personal = this.todosData.filter((row: DemoRecord) => Wire.text(row, 'item_type') === 'personal');
    if (parts.length === 1 && parts[0] === 'calendar' && method === 'GET') {
      return this.personalTodoCalendar(personal, query);
    }
    if (parts[0] !== 'items') throw new HttpFailure(404, 'demo_unsupported');
    if (parts.length === 1 && method === 'GET') {
      return demoRecord(['items'], [personal.map((row: DemoRecord) => this.demoPersonalTodo(row))]);
    }
    const now = new Date().toISOString();
    if (parts.length === 1 && method === 'POST') {
      const created = Wire.object(this.todosRoute(['todos'], {}, method, body), 'todo');
      const live = this.todosData.find((row: DemoRecord) => Wire.text(row, 'id') === Wire.text(created, 'id'))!;
      live['item_type'] = 'personal';
      live['created_at'] = now;
      live['updated_at'] = now;
      for (const field of ['section', 'checklist', 'priority', 'remind_at']) {
        if (Wire.has(body, field)) live[field] = body[field];
      }
      return demoRecord(['item'], [this.demoPersonalTodo(live)]);
    }
    const id = parts[1];
    const todo = personal.find((row: DemoRecord) => Wire.text(row, 'id') === id);
    if (!todo) throw new HttpFailure(404, 'demo_todo_not_found');
    if (parts.length === 2) {
      if (method === 'GET') return demoRecord(['item'], [this.demoPersonalTodo(todo)]);
      if (method === 'DELETE') {
        this.todosRoute(['todos', id], {}, method, {});
        return {};
      }
      if (method === 'PATCH') {
        this.todosRoute(['todos', id], {}, method, omitFields(body, ['section', 'checklist']));
        const index = this.todosData.findIndex((row: DemoRecord) => Wire.text(row, 'id') === id);
        let live = this.todosData[index];
        for (const field of ['section', 'checklist']) {
          if (Wire.has(body, field)) live[field] = body[field];
        }
        if (Wire.has(body, 'done')) {
          if (Wire.bool(body, 'done')) live['done_at'] = now;
          else {
            live = omitFields(live, ['someday_until']);
            this.todosData[index] = live;
          }
        }
        live['updated_at'] = now;
        return demoRecord(['item'], [this.demoPersonalTodo(live)]);
      }
    }
    if (parts.length === 3) {
      const action = parts[2];
      if (action === 'someday' && (method === 'PUT' || method === 'DELETE')) {
        let updated = todo;
        if (method === 'PUT') {
          if (Wire.text(todo, 'done_at')) throw new HttpFailure(409, 'todo_closed');
          todo['someday_until'] = Wire.text(body, 'until', '9999-12-31T23:59:59Z');
        } else {
          updated = omitFields(todo, ['someday_until']);
          this.todosData[this.todosData.indexOf(todo)] = updated;
        }
        return demoRecord(['item'], [this.demoPersonalTodo(updated)]);
      }
      if (action === 'restored' && method === 'PUT') {
        todo['restored_at'] = now;
        return demoRecord(['item'], [this.demoPersonalTodo(todo)]);
      }
      if (action === 'delegate' && method === 'POST') {
        const linked = Wire.rows(todo, 'linked_tasks').find((ref: DemoRecord) =>
          this.todosData.some((row: DemoRecord) => Wire.text(row, 'id') === Wire.text(ref, 'id')));
        if (linked) return demoRecord(['task_id'], [Wire.text(linked, 'id')]);
        const input = demoRecord(['title', 'notes'], [Wire.text(todo, 'title'), Wire.text(todo, 'notes')]);
        const task = Wire.object(this.tasksRoute(['tasks'], {}, 'POST', input), 'task');
        const taskId = Wire.text(task, 'id');
        todo['linked_tasks'] = [demoRecord(['id', 'title', 'phase'], [taskId, Wire.text(task, 'title'), 'idle'])];
        return demoRecord(['task_id'], [taskId]);
      }
      if (action === 'handoff') {
        const main = demoRecord(['machine_id', 'session_id'], [DEMO_MACHINE, this.mainId]);
        if (method === 'GET') return demoRecord(['main', 'targets', 'presets', 'more'], [main, [], [], 0]);
        if (method === 'POST') return this.personalTodoHandoff(todo, body, main, now);
      }
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private personalTodoCalendar(personal: DemoRecord[], query: Record<string, string>): DemoRecord {
    const from = query['from'], to = query['to'];
    if (!/^\d{4}-\d{2}-\d{2}$/.test(from) || !/^\d{4}-\d{2}-\d{2}$/.test(to) || to <= from) {
      throw new HttpFailure(400, 'demo_invalid_input');
    }
    const entries: DemoRecord[] = [];
    for (const row of personal) {
      const done = !!Wire.text(row, 'done_at');
      if (done && query['show_done'] !== 'true') continue;
      const at = Wire.text(row, 'due_at');
      const day = at ? new Date(at).toISOString().slice(0, 10) : Wire.text(row, 'due_date');
      if (day < from || day >= to) continue;
      const entry = demoRecord(['id', 'title', 'day', 'all_day', 'done', 'reminding'],
        [Wire.text(row, 'id'), Wire.text(row, 'title'), day, !at, done, !done && !!Wire.text(row, 'remind_at')]);
      if (at) entry['due_at'] = at;
      entries.push(entry);
    }
    return demoRecord(['time_zone', 'entries'], ['UTC', entries]);
  }

  private personalTodoHandoff(todo: DemoRecord, body: DemoRecord, main: DemoRecord, now: string): DemoRecord {
    const text = Wire.text(body, 'text').trim();
    const session = text ? main : Wire.object(body, 'session');
    const kind = text ? 'main' : Wire.text(body, 'kind');
    if (!Wire.text(session, 'machine_id') || !Wire.text(session, 'session_id') ||
      (!text && !['agent', 'conversation'].includes(kind))) throw new HttpFailure(400, 'demo_invalid_input');
    const key = 'personal-todo-handoff:' + JSON.stringify([Wire.text(todo, 'id'),
      Wire.text(body, 'client_id') || (text || JSON.stringify([session, kind]))]);
    const receipt = this.operationResults.get(key);
    if (!receipt) {
      const history = Wire.rows(todo, 'handoffs');
      history.push(demoRecord(['machine_id', 'session_id', 'kind', 'title', 'at'],
        [Wire.text(session, 'machine_id'), Wire.text(session, 'session_id'), kind, Wire.text(body, 'title'), now]));
      todo['handoffs'] = history.slice(-5);
      this.rememberOperation(key, session);
    }
    return demoRecord(['item', 'session', 'reused'], [this.demoPersonalTodo(todo), cloneRecord(receipt || session), !!receipt]);
  }

  private demoTaskPhase(todo: DemoRecord): string {
    if (Wire.text(todo, 'cancelled_at') || Wire.text(todo, 'done_by') === 'cancelled') return 'cancelled';
    if (Wire.text(todo, 'done_at') && !Wire.text(todo, 'start_error')) return 'done';
    const sup = Wire.object(todo, 'supervision');
    const supState = Wire.text(sup, 'state');
    const ask = Wire.object(todo, 'ask');
    if (Wire.text(todo, 'start_error') || supState === 'needs_user' || supState === 'user_check' ||
      (Wire.text(ask, 'asked_at') && ['decide', 'cannot'].includes(Wire.text(ask, 'outcome')))) {
      return 'needs_you';
    }
    if (supState === 'pending_review') return 'pending_review';
    const rawState = Wire.text(todo, 'state', Wire.text(todo, 'status'));
    if (rawState === 'working') return 'working';
    if (rawState === 'waiting' || Object.keys(Wire.object(todo, 'wait')).length > 0) return 'waiting';
    return 'idle';
  }

  /**
   * Wave 1 (#34278): demo parity for the migrated /tasks action twins. The real Hub serves one
   * shared handler at both prefixes, so the demo delegates the same shapes to its /todos route.
   * Returns undefined when the shape is not part of this migration slice; tasksRoute keeps its
   * existing Core Task behavior for the rest.
   */
  private delegateTaskTwinToTodos(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord | undefined {
    if (parts.length === 2 && parts[1] === 'accept-verifications' && method === 'POST') {
      return this.todosRoute(['todos', 'accept-verifications'], query, method, body);
    }
    if (parts.length < 2) return undefined;
    const id = parts[1];
    const rest = parts.slice(2);
    const mapped: string[] = ['todos', id];
    let supported = false;
    if (rest.length === 1 && ['accept', 'retry', 'seen', 'pipeline'].includes(rest[0])) {
      mapped.push(rest[0]); supported = true;
    } else if (rest[0] === 'decisions' && rest.length <= 2) {
      mapped.push('decisions'); if (rest.length === 2) mapped.push(rest[1]); supported = true;
    } else if (rest[0] === 'asks' && rest.length === 3 && rest[2] === 'answer') {
      mapped.push('asks', rest[1], 'answer'); supported = true;
    } else if (rest[0] === 'start' && rest.length === 2 && rest[1] === 'answer') {
      mapped.push('start', 'answer'); supported = true;
    } else if (rest[0] === 'agents' && rest.length === 3) {
      mapped.push('agents', rest[1], rest[2]); supported = true;
    } else if (rest[0] === 'spaces' && rest.length >= 3) {
      mapped.push('spaces');
      for (const spacePart of rest.slice(1)) { mapped.push(spacePart); }
      supported = true;
    } else if (rest[0] === 'handoffs' && rest.length === 1) {
      // GET stays plural; POST's legacy twin is singular /handoff.
      mapped.push(method === 'POST' ? 'handoff' : 'handoffs'); supported = true;
    }
    if (!supported) return undefined;
    return this.todosRoute(mapped, query, method, body);
  }

  private tasksRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    // Wave 1 (#34278): the migrated action families share the same demo handler as the legacy
    // /todos twins. Delegate the exact sub-resource shapes this PR switches; the plural handoffs
    // GET stays on the plural demo branch while POST maps back to singular /handoff.
    const delegated = this.delegateTaskTwinToTodos(parts, query, method, body);
    if (delegated !== undefined) return delegated;
    if (parts.length === 2 && parts[1] === 'revision' && method === 'GET') {
      return demoRecord(['revision'], ['demo-tasks-rev-' + String(this.todosData.length) + '-' + String(this.counter)]);
    }
    if (parts.length === 1 && method === 'GET') {
      const summaries: DemoRecord[] = this.todosData.filter((row: DemoRecord) => Wire.text(row, 'item_type') !== 'personal').map((row: DemoRecord) => {
        const phase = this.demoTaskPhase(row);
        const rec = demoRecord(
          ['id', 'manager', 'title', 'phase', 'updated_at'],
          [Wire.text(row, 'id'), Wire.text(row, 'manager', DEMO_MANAGER), Wire.text(row, 'title'), phase, Wire.text(row, 'updated_at', Wire.text(row, 'created_at', '2026-11-11T09:00:00Z'))]
        );
        const waitObj = Wire.object(row, 'wait');
        if (Wire.text(waitObj, 'kind')) rec['wait'] = cloneRecord(waitObj);
        const pipelineSummary = this.demoTaskPipelineSummary(Wire.text(row, 'id'));
        if (pipelineSummary) rec['role_pipeline'] = pipelineSummary;
        const createdAt = Wire.text(row, 'created_at');
        if (createdAt) rec['created_at'] = createdAt;
        const doneAt = Wire.text(row, 'done_at');
        if (doneAt) rec['done_at'] = doneAt;
        const cancelledAt = Wire.text(row, 'cancelled_at') || (phase === 'cancelled' ? doneAt : '');
        if (cancelledAt) rec['cancelled_at'] = cancelledAt;
        const dueAt = Wire.text(row, 'due_at');
        if (dueAt) rec['due_at'] = dueAt;
        const project = Wire.text(row, 'project');
        if (project) rec['project'] = project;
        const priority = Wire.text(row, 'priority');
        if (priority) rec['priority'] = priority;
        if (Wire.bool(row, 'quiet')) rec['quiet'] = true;
        return rec;
      });
      let openCount = 0;
      let closedCount = 0;
      let needsYouCount = 0;
      for (const s of summaries) {
        const ph = Wire.text(s, 'phase');
        if (ph === 'done' || ph === 'cancelled') closedCount++;
        else openCount++;
        if (ph === 'needs_you') needsYouCount++;
      }
      const filter = (query['filter'] || '').trim();
      const filtered = summaries.filter((s: DemoRecord) => {
        const ph = Wire.text(s, 'phase');
        if (filter === 'active') return ph !== 'done' && ph !== 'cancelled';
        if (filter === 'needs_you') return ph === 'needs_you';
        if (filter === 'closed') return ph === 'done' || ph === 'cancelled';
        return true;
      });
      return demoRecord(
        ['tasks', 'counts'],
        [filtered, demoRecord(['open', 'closed', 'needs_you'], [openCount, closedCount, needsYouCount])]
      );
    }
    if (parts.length === 1 && method === 'POST') {
      this.ensureRoom(this.todosData);
      const title = nonEmpty(Wire.text(body, 'title'));
      const notes = textWithin(Wire.text(body, 'notes'), 20000);
      const now = new Date().toISOString();
      const created = demoRecord(
        ['id', 'manager', 'title', 'notes', 'state', 'status', 'item_type', 'created_at', 'updated_at', 'quiet', 'agents', 'spaces'],
        ['demo-task-' + (++this.counter), DEMO_MANAGER, title, notes, 'not_started', 'not_started', 'task', now, now, false, [], []]
      );
      this.todosData.unshift(created);
      return demoRecord(['task'], [cloneRecord(created)]);
    }
    const id = parts[1];
    // The Core GET detail/list projection excludes personal rows, but bare PATCH/DELETE
    // /api/v1/tasks/{id} share the legacy edit/delete handler and must operate on personal todos
    // too: the Widget toggle, Tray done and ResourcePage save/remove now use these /tasks writes.
    // Keep the personal filter for reads and every sub-resource branch below.
    const bareTaskWrite = parts.length === 2 && (method === 'PATCH' || method === 'PUT' || method === 'DELETE');
    const todo = this.todosData.find((item: DemoRecord) =>
      Wire.text(item, 'id') === id && (bareTaskWrite || Wire.text(item, 'item_type') !== 'personal'));
    if (!todo) throw new HttpFailure(404, 'task_not_found');
    if (parts.length === 2 && method === 'GET') {
      const detailTask = cloneRecord(todo);
      detailTask['phase'] = this.demoTaskPhase(todo);
      detailTask['manager'] = Wire.text(todo, 'manager', DEMO_MANAGER);
      detailTask['notes'] = Wire.text(todo, 'notes');
      detailTask['quiet'] = Wire.bool(todo, 'quiet');
      detailTask['agents'] = Wire.rows(todo, 'agents');
      if (id === 'demo-todo-docs') {
        detailTask['delivery_gate'] = this.demoDeliveryGate;
      }
      const pipelineSummary = this.demoTaskPipelineSummary(id);
      if (pipelineSummary) detailTask['role_pipeline'] = pipelineSummary;
      return demoRecord(
        ['task', 'criteria', 'rounds', 'decisions', 'links', 'gates', 'handoffs'],
        [detailTask, [], [], cloneRecords(this.todoDecisionsData.get(id) || []), cloneRecords(this.todoLinksData.get(id) || []), [], []]
      );
    }
    if (parts.length === 2 && method === 'PATCH') {
      const updated = cloneRecord(todo);
      if (Wire.has(body, 'title')) updated['title'] = nonEmpty(Wire.text(body, 'title'));
      if (Wire.has(body, 'notes')) updated['notes'] = textWithin(Wire.text(body, 'notes'), 20000);
      if (Wire.has(body, 'done')) {
        const isDone = Wire.bool(body, 'done');
        updated['done_at'] = isDone ? new Date().toISOString() : '';
        updated['state'] = isDone ? 'done' : 'not_started';
        updated['status'] = isDone ? 'done' : 'not_started';
      }
      updated['updated_at'] = new Date().toISOString();
      this.todosData = this.todosData.map((row: DemoRecord) => Wire.text(row, 'id') === id ? updated : row);
      return demoRecord(['task'], [cloneRecord(updated)]);
    }
    if (parts.length === 2 && method === 'DELETE') {
      this.todosData = this.todosData.filter((row: DemoRecord) => Wire.text(row, 'id') !== id);
      return demoRecord(['ok'], [true]);
    }
    if (parts.length === 3 && parts[2] === 'rounds' && method === 'GET') {
      return demoRecord(['rounds', 'more'], [[], false]);
    }
    if (parts.length === 3 && parts[2] === 'quiet' && method === 'PUT') {
      const updated = cloneRecord(todo);
      updated['quiet'] = Wire.bool(body, 'quiet');
      updated['updated_at'] = new Date().toISOString();
      this.todosData = this.todosData.map((row: DemoRecord) => Wire.text(row, 'id') === id ? updated : row);
      return demoRecord(['task'], [cloneRecord(updated)]);
    }
    if (parts.length === 3 && parts[2] === 'seen' && (method === 'PUT' || method === 'DELETE')) {
      const updated = cloneRecord(todo);
      updated['seen_at'] = method === 'PUT' ? new Date().toISOString() : '';
      updated['updated_at'] = new Date().toISOString();
      this.todosData = this.todosData.map((row: DemoRecord) => Wire.text(row, 'id') === id ? updated : row);
      return demoRecord(['task'], [cloneRecord(updated)]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private knowledgeKinds(): string[] { return ['projects', 'chats', 'people', 'docs', 'meetings', 'events', 'recordings']; }

  private searchKnowledge(query: Record<string, string>, method: string): DemoRecord {
    if (method !== 'GET') throw new HttpFailure(404, 'demo_unsupported');
    const needle = lower(nonEmpty(query['q'] || '', 2000));
    const matches = this.knowledgeData.map((entry: DemoRecord) => {
      const body = [Wire.text(entry, 'title'), Wire.text(entry, 'summary'), Wire.text(entry, 'content'), Wire.strings(Wire.object(entry, 'meta'), 'tags').join(' ')].join('\n');
      const lines = body.split('\n').filter((line: string) => line.toLowerCase().includes(needle)).slice(0, 20);
      const lineHits: DemoRecord[] = lines.map((line: string): DemoRecord => demoRecord(['line'], [line]));
      return demoRecord(['entry', 'in_name', 'count', 'hits'],
        [cloneRecord(entry), Wire.text(entry, 'title').toLowerCase().includes(needle), lines.length, lineHits]);
    }).filter((item: DemoRecord) => Wire.bool(item, 'in_name') || Wire.number(item, 'count') > 0);
    if (query['results'] === '1') return demoRecord(['results'], [cloneRecords(matches)]);
    if (query['messages'] === '0') {
      const hits: DemoRecord[] = matches.map((item: DemoRecord): DemoRecord => {
        const entry = Wire.object(item, 'entry');
        return demoRecord(['path', 'line'], [Wire.text(entry, 'kind') + '/' + Wire.text(entry, 'id'),
          Wire.text(Wire.rows(item, 'hits')[0] || {}, 'line', Wire.text(entry, 'title'))]);
      });
      return demoRecord(['hits'], [hits]);
    }
    return demoRecord(['results'], [cloneRecords(matches)]);
  }

  private knowledgeRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length < 2 || !(this.knowledgeKinds().includes(parts[1]) || parts[1] === 'moments')) throw new HttpFailure(404, 'demo_unsupported');
    const kind = parts[1];
    if (kind === 'moments' && parts.length === 3 && method === 'GET' && parts[2] === 'demo-moment-release')
      return demoRecord(['markdown'], ['The sample release checklist was added to Release Desk.']);
    if (parts.length === 2 && method === 'GET') {
      const tag = query['tag'] || '', items = this.knowledgeData.filter((item: DemoRecord) => Wire.text(item, 'kind') === kind &&
        (!tag || Wire.strings(Wire.object(item, 'meta'), 'tags').includes(tag)));
      const tags: string[] = [];
      this.knowledgeData.filter((item: DemoRecord) => Wire.text(item, 'kind') === kind).forEach((item: DemoRecord) => {
        Wire.strings(Wire.object(item, 'meta'), 'tags').forEach((tagValue: string) => { if (!tags.includes(tagValue)) tags.push(tagValue); });
      });
      return demoRecord(['items', 'tags'], [cloneRecords(items), tags]);
    }
    if (parts.length === 2 && method === 'POST') {
      this.ensureRoom(this.knowledgeData);
      const title = nonEmpty(Wire.text(body, 'title')), summary = textWithin(Wire.text(body, 'summary'), 10000);
      const content = textWithin(Wire.text(body, 'content'), MAX_TEXT_BYTES), tags = this.bodyStringArray(body, 'tags');
      const entry = this.knowledgeEntry(kind, 'demo-' + kind + '-' + (++this.counter), title, summary || content.slice(0, 500), content, tags);
      this.knowledgeData.unshift(entry); return demoRecord(['item'], [cloneRecord(entry)]);
    }
    if (parts.length !== 3) throw new HttpFailure(404, 'demo_unsupported');
    const entry = this.knowledgeData.find((item: DemoRecord) => Wire.text(item, 'kind') === kind && Wire.text(item, 'id') === parts[2]);
    if (!entry) throw new HttpFailure(404, 'demo_knowledge_not_found');
    if (method === 'GET') {
      const q = query['q'] || '', lines = q ? Wire.text(entry, 'content').split('\n').filter((line: string) => line.toLowerCase().includes(q.toLowerCase())) : [];
      const matches: DemoRecord[] = lines.map((line: string, index: number): DemoRecord => demoRecord(['line', 'index'], [line, index]));
      const reply = demoRecord(['detail', 'matches', 'agents'], [cloneRecord(entry), matches,
        cloneRecords(this.sessionsData.filter((session: DemoRecord) => Wire.text(session, 'project_id') === Wire.text(entry, 'id')))]);
      if (kind === 'recordings') {
        reply['supports_expected_pinned'] = true;
      }
      if (kind === 'chats' && Wire.text(entry, 'id') === 'demo-chat-notes') {
        reply['inbox'] = [demoRecord(['id', 'title', 'tier', 'status', 'summary', 'updated_at', 'messages'], [
          'demo-inbox-lark', 'Release room', 'action', 'action', 'Can someone review the sample release checklist?', '2026-11-11T08:15:00Z',
          [demoRecord(['day', 'line'], ['2026-11-11', '- 08:15 Mina Example: Can someone review the sample release checklist?'])]
        ])];
      }
      return reply;
    }
    if (method === 'DELETE' && kind === 'projects') {
      const idx = this.knowledgeData.findIndex((item: DemoRecord) => Wire.text(item, 'kind') === 'projects' && Wire.text(item, 'id') === parts[2]);
      if (idx < 0) throw new HttpFailure(404, 'demo_knowledge_not_found');
      const trashed = demoRecord(
        ['id', 'kind', 'slug', 'name', 'deleted_at', 'entry'],
        [parts[2], 'projects', parts[2], Wire.text(entry, 'title', parts[2]), new Date().toISOString(), cloneRecord(entry)]
      );
      this.knowledgeData = this.knowledgeData.filter((item: DemoRecord) => item !== entry);
      this.demoKbTrashData.unshift(omitFields(trashed, ['entry']));
      this.demoKbTrashData[0]['_entry'] = cloneRecord(entry);
      return omitFields(trashed, ['entry']);
    }
    if (method === 'PUT') {
      const allowedKeys = [
        'tags', 'importance', 'relevance', 'status', 'project_kind',
        'pinned', 'expected_pinned', 'remove_people', 'remove_chats',
        'remove_aliases', 'remove_projects', 'lock', 'lock_lists',
        'allow_people', 'allow_chats', 'allow_projects'
      ];
      if (Object.keys(body).some((key: string) => !allowedKeys.includes(key))) throw new HttpFailure(400, 'demo_invalid_input');
      const updated = cloneRecord(entry), meta = cloneRecord(Wire.object(entry, 'meta'));
      if (Wire.has(body, 'expected_pinned')) {
        if (kind !== 'recordings' || !Wire.has(body, 'pinned')) {
          throw new HttpFailure(400, 'demo_invalid_input');
        }
        const expected = Wire.text(body, 'expected_pinned');
        const current = Wire.text(meta, 'pinned');
        if (expected !== current) throw new HttpFailure(409, 'phone_facts_changed');
      }
      if (Wire.has(body, 'pinned')) {
        const pVal = Wire.text(body, 'pinned').trim();
        meta['pinned'] = pVal;
      }
      const removeFromList = (field: string, keys: string[], disallowField: string): void => {
        if (!keys.length) return;
        const currentList = Wire.strings(updated, field);
        updated[field] = currentList.filter((item: string) => !keys.includes(item));
        const curDis = Wire.strings(updated, disallowField);
        const nextDis = curDis.slice();
        keys.forEach((k: string) => { if (!nextDis.includes(k)) nextDis.push(k); });
        updated[disallowField] = nextDis;
        const links = Wire.rows(updated, 'links');
        updated['links'] = links.filter((l: DemoRecord) => !keys.includes(Wire.text(l, 'id')));
      };
      const allowInList = (keys: string[], disallowField: string): void => {
        if (!keys.length) return;
        const curDis = Wire.strings(updated, disallowField);
        updated[disallowField] = curDis.filter((item: string) => !keys.includes(item));
      };
      if (Wire.has(body, 'remove_people')) removeFromList('people', this.bodyStringArray(body, 'remove_people'), 'disallowed_people');
      if (Wire.has(body, 'remove_chats')) removeFromList('chats', this.bodyStringArray(body, 'remove_chats'), 'disallowed_chats');
      if (Wire.has(body, 'remove_projects')) removeFromList('projects', this.bodyStringArray(body, 'remove_projects'), 'disallowed_projects');
      if (Wire.has(body, 'remove_aliases')) {
        const rm = this.bodyStringArray(body, 'remove_aliases');
        updated['aliases'] = Wire.strings(updated, 'aliases').filter((a: string) => !rm.includes(a));
      }
      if (Wire.has(body, 'allow_people')) allowInList(this.bodyStringArray(body, 'allow_people'), 'disallowed_people');
      if (Wire.has(body, 'allow_chats')) allowInList(this.bodyStringArray(body, 'allow_chats'), 'disallowed_chats');
      if (Wire.has(body, 'allow_projects')) allowInList(this.bodyStringArray(body, 'allow_projects'), 'disallowed_projects');
      if (Wire.has(body, 'lock')) updated['locked'] = Wire.bool(body, 'lock');
      if (Wire.has(body, 'lock_lists')) updated['lock_lists'] = Wire.bool(body, 'lock_lists');
      const tags = Wire.has(body, 'tags') ? this.bodyStringArray(body, 'tags') : [];
      let importance = '', relevance = -1, status = '', projectKind = '';
      if (Wire.has(body, 'importance')) { importance = nonEmpty(Wire.text(body, 'importance'), 2); if (!['P0', 'P1', 'P2', 'P3'].includes(importance)) throw new HttpFailure(400, 'demo_invalid_input'); }
      if (Wire.has(body, 'relevance')) { relevance = Wire.number(body, 'relevance', -1); if (!Number.isInteger(relevance) || relevance < 0 || relevance > 100) throw new HttpFailure(400, 'demo_invalid_input'); }
      if (Wire.has(body, 'status')) { status = Wire.text(body, 'status'); if (!['active', 'paused', 'done', 'ignored'].includes(status)) throw new HttpFailure(400, 'demo_invalid_input'); }
      if (Wire.has(body, 'project_kind')) { projectKind = Wire.text(body, 'project_kind'); if (!['short', 'long'].includes(projectKind)) throw new HttpFailure(400, 'demo_invalid_input'); }
      if (Wire.has(body, 'tags')) { meta['tags'] = tags; updated['tags'] = tags.slice(); }
      if (importance) meta['importance'] = importance;
      if (relevance >= 0) meta['relevance'] = relevance;
      if (status) meta['status'] = status;
      if (projectKind) meta['kind'] = projectKind;
      updated['meta'] = meta; updated['updated_at'] = '2026-11-11T09:30:00Z';
      this.knowledgeData = this.knowledgeData.map((item: DemoRecord) => item === entry ? updated : item);
      return demoRecord(['id'], [Wire.text(entry, 'id')]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private kbTrashRoute(parts: string[], method: string): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      return demoRecord(['items'], [this.demoKbTrashData.map((t: DemoRecord) => omitFields(t, ['_entry']))]);
    }
    if (parts.length === 3 && parts[2] === 'restore' && method === 'POST') {
      const targetId = parts[1];
      const idx = this.demoKbTrashData.findIndex((t: DemoRecord) => Wire.text(t, 'id') === targetId);
      if (idx < 0) throw new HttpFailure(404, 'kb_trash_not_found');
      const trashed = this.demoKbTrashData[idx];
      const slug = Wire.text(trashed, 'slug', targetId);
      if (this.knowledgeData.some((k: DemoRecord) => Wire.text(k, 'kind') === 'projects' && Wire.text(k, 'id') === slug)) {
        throw new HttpFailure(409, 'kb_project_exists');
      }
      const restored = cloneRecord(Wire.object(trashed, '_entry'));
      if (Object.keys(restored).length > 0) this.knowledgeData.unshift(restored);
      const reply = omitFields(trashed, ['_entry']);
      this.demoKbTrashData = this.demoKbTrashData.filter((_: DemoRecord, i: number) => i !== idx);
      return reply;
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private bodyStringArray(body: DemoRecord, key: string): string[] {
    const value = body[key];
    if (value === undefined) return [];
    if (!Array.isArray(value) || (value as Object[]).length > 64 || (value as Object[]).some((item: Object) => typeof item !== 'string' || utf8Bytes(item as string) > 120))
      throw new HttpFailure(400, 'demo_invalid_input');
    return (value as Object[]).map((item: Object) => (item as string).trim().replace(/^#/, '')).filter((item: string, index: number, all: string[]) => !!item && all.indexOf(item) === index);
  }

  private demoInboxFoldersSnapshot(): DemoRecord {
    const totalByPath = new Map<string, number>();
    const openByPath = new Map<string, number>();
    for (const item of this.inboxData) {
      const path = demoNormalizeInboxFolder(Wire.text(item, 'folder'));
      if (!path) continue;
      totalByPath.set(path, (totalByPath.get(path) || 0) + 1);
      if (!Wire.text(item, 'done_at') && Wire.text(item, 'state') !== 'done') {
        openByPath.set(path, (openByPath.get(path) || 0) + 1);
      }
    }
    const folders: DemoRecord[] = [];
    const sorted = Array.from(totalByPath.keys()).sort((a: string, b: string) => a.localeCompare(b));
    for (const p of sorted) {
      folders.push(demoRecord(['path', 'count', 'open'], [p, totalByPath.get(p) || 0, openByPath.get(p) || 0]));
    }
    return demoRecord(['enabled', 'rules', 'folders'], [this.demoInboxFoldersEnabled, this.demoInboxFolderRules, folders]);
  }

  private demoTaskPipelineSummary(todoId: string): DemoRecord | undefined {
    const p = this.demoRolePipelines.get(todoId);
    if (!p) return undefined;
    const rawStages = Wire.rows(p, 'stages');
    const cur = Wire.number(p, 'current', 0);
    const stages = rawStages.map((s: DemoRecord, idx: number): DemoRecord => {
      const rec = demoRecord(['id', 'kind', 'role', 'done', 'current', 'sent_back'], [
        Wire.text(s, 'id'), Wire.text(s, 'kind'), Wire.text(s, 'role'), idx < cur, idx === cur, idx === cur && Wire.text(p, 'state') === 'rework'
      ]);
      const seats = Wire.rows(s, 'verify_seats');
      if (seats.length) {
        rec['verify_seats'] = seats.map((seat: DemoRecord): DemoRecord => demoRecord(['role', 'state'], [Wire.text(seat, 'role'), Wire.text(seat, 'state')]));
      }
      return rec;
    });
    return demoRecord(['state', 'current', 'total', 'rework_rounds', 'max_rework_rounds', 'stages', 'updated_at'], [
      Wire.text(p, 'state'), cur, stages.length, Wire.number(p, 'rework_rounds', 0),
      Wire.number(p, 'max_rework_rounds', 0), stages, Wire.text(p, 'updated_at')
    ]);
  }

  private inboxRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, operationId: string): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const triage = demoRecord(['state', 'reason', 'waiting', 'sources'], ['ok', '', 0, []]);
      return demoRecord(['as_of', 'items', 'triage'], [new Date().toISOString(), cloneRecords(this.inboxData), triage]);
    }
    if (parts.length === 2 && parts[1] === 'folders') {
      if (method === 'GET') return this.demoInboxFoldersSnapshot();
      if (method === 'PUT') {
        if (Wire.has(body, 'enabled')) this.demoInboxFoldersEnabled = Wire.bool(body, 'enabled');
        if (Wire.has(body, 'rules')) this.demoInboxFolderRules = Wire.text(body, 'rules').trim();
        return this.demoInboxFoldersSnapshot();
      }
      throw new HttpFailure(405, 'demo_unsupported');
    }
    if (parts.length === 3 && parts[2] === 'folder' && method === 'PUT') {
      const itemId = parts[1];
      const item = this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === itemId);
      if (!item) throw new HttpFailure(404, 'inbox_not_found');
      const rawFolder = body['folder'];
      if (rawFolder === null || rawFolder === undefined) {
        item['folder'] = '';
        item['folder_by'] = '';
      } else if (typeof rawFolder === 'string') {
        const strVal = rawFolder as string;
        if (strVal === '') {
          item['folder'] = '';
          item['folder_by'] = 'user';
        } else {
          const normalized = demoNormalizeInboxFolder(strVal);
          if (!normalized) throw new HttpFailure(400, 'bad_folder');
          item['folder'] = normalized;
          item['folder_by'] = 'user';
        }
      } else {
        throw new HttpFailure(400, 'bad_folder');
      }
      return cloneRecord(item);
    }
    if (parts.length === 2 && parts[1] === 'merge' && method === 'POST') {
      const targets = Wire.rows(body, 'items');
      if (targets.length < 2) throw new HttpFailure(409, 'merge_min_two');
      if (targets.length > 20) throw new HttpFailure(413, 'merge_too_many');
      const targetIds = targets.map((t: DemoRecord) => Wire.text(t, 'id')).filter((id: string) => !!id);
      const found = this.inboxData.filter((d: DemoRecord) => targetIds.includes(Wire.text(d, 'id')));
      if (found.length < 2) throw new HttpFailure(409, 'merge_min_two');
      const merged = cloneRecord(found[0]);
      const undoId = 'demo-merge-undo-' + (++this.counter);
      this.demoInboxMergesData.set(undoId, demoRecord(['snapshots'], [cloneRecords(this.inboxData)]));
      const restIds = new Set<string>(found.slice(1).map((d: DemoRecord) => Wire.text(d, 'id')));
      merged['title'] = found.map((d: DemoRecord) => Wire.text(d, 'title')).join(' + ');
      this.inboxData = [merged].concat(this.inboxData.filter((d: DemoRecord) => d !== found[0] && !restIds.has(Wire.text(d, 'id'))));
      return demoRecord(['item', 'members', 'skipped', 'undo'], [cloneRecord(merged), targetIds, [], demoRecord(['id'], [undoId])]);
    }
    if (parts.length === 3 && parts[1] === 'merge' && parts[2] === 'undo' && method === 'POST') {
      const undoId = Wire.text(body, 'id');
      const snap = this.demoInboxMergesData.get(undoId);
      if (!snap) throw new HttpFailure(404, 'merge_undo_not_found');
      this.inboxData = cloneRecords(Wire.rows(snap, 'snapshots'));
      this.demoInboxMergesData.delete(undoId);
      return demoRecord(['changed'], [cloneRecords(this.inboxData)]);
    }
    if (parts.length === 2 && parts[1] === 'todo' && method === 'POST') {
      const targets = Wire.rows(body, 'items');
      const changed: DemoRecord[] = [];
      const todosOut: DemoRecord[] = [];
      const undoItems: DemoRecord[] = [];
      for (const target of targets) {
        const id = Wire.text(target, 'id');
        const found = this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === id);
        if (!found) continue;
        const todoId = 'demo-todo-inbox-' + (++this.counter);
        const title = Wire.text(target, 'title', Wire.text(found, 'title'));
        const todoRec = demoRecord(['id', 'title', 'done', 'created_at'], [todoId, title, false, new Date().toISOString()]);
        if (Wire.text(body, 'due_at')) todoRec['due_at'] = Wire.text(body, 'due_at');
        if (Wire.text(body, 'due_date')) todoRec['due_date'] = Wire.text(body, 'due_date');
        this.todosData.unshift(todoRec);
        todosOut.push(demoRecord(['item', 'todo'], [demoRecord(['id'], [id]), cloneRecord(todoRec)]));
        undoItems.push(demoRecord(['id', 'todo_id'], [id, todoId]));
        changed.push(cloneRecord(found));
      }
      return demoRecord(['changed', 'unchanged', 'skipped', 'failed', 'todos', 'undo'],
        [changed, [], [], [], todosOut, demoRecord(['items'], [undoItems])]);
    }
    if (parts.length === 3 && parts[1] === 'todo' && parts[2] === 'undo' && method === 'POST') {
      const items = Wire.rows(body, 'items');
      const removeIds = new Set<string>(items.map((it: DemoRecord) => Wire.text(it, 'todo_id')));
      this.todosData = this.todosData.filter((t: DemoRecord) => !removeIds.has(Wire.text(t, 'id')));
      return demoRecord(['changed', 'unchanged', 'skipped', 'failed', 'ids'], [[], [], [], [], []]);
    }
    if (parts.length === 2 && parts[1] === 'bulk' && method === 'POST') {
      const action = Wire.text(body, 'action');
      if (!['done', 'dismiss', 'reopen'].includes(action)) throw new HttpFailure(400, 'demo_invalid_input');
      const explicitIds = Wire.strings(body, 'ids');
      const targetIds = explicitIds.concat(Wire.rows(body, 'items').map((t: DemoRecord) => Wire.text(t, 'id')));
      const hasFilter = Wire.has(body, 'filter');
      const filterObj: DemoRecord = hasFilter ? Wire.object(body, 'filter') : Wire.record(null);
      const asOf = Wire.text(body, 'as_of').trim();
      if (hasFilter) {
        if (targetIds.length > 0 || action === 'reopen' || !asOf) throw new HttpFailure(400, 'demo_invalid_input');
        const filterTier = Wire.text(filterObj, 'tier');
        if (!['', 'action', 'fyi', 'noise', 'untriaged'].includes(filterTier)) throw new HttpFailure(400, 'demo_invalid_input');
      } else if (!Wire.has(body, 'items') && !Wire.has(body, 'ids')) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      const changed: DemoRecord[] = [];
      const outIds: string[] = [];
      for (const item of this.inboxData) {
        const id = Wire.text(item, 'id');
        if (hasFilter) {
          if (Wire.text(item, 'done_at')) continue;
          const fSource = Wire.text(filterObj, 'source');
          const fAccount = Wire.text(filterObj, 'account');
          const fTier = Wire.text(filterObj, 'tier');
          const itemTier = Wire.text(item, 'tier') || 'untriaged';
          if (fSource && Wire.text(item, 'source') !== fSource) continue;
          if (fAccount && Wire.text(item, 'account') !== fAccount) continue;
          if (fTier && itemTier !== fTier) continue;
        } else if (!targetIds.includes(id)) {
          continue;
        }
        if (action === 'done' || action === 'dismiss') {
          item['done'] = true; item['done_at'] = '2026-11-11T09:30:00Z'; item['state'] = 'done'; item['unread'] = false;
        } else if (action === 'reopen') {
          item['done'] = false; item['done_at'] = ''; item['state'] = 'idle';
        }
        outIds.push(id);
        changed.push(cloneRecord(item));
      }
      return demoRecord(['action', 'changed', 'unchanged', 'skipped', 'failed', 'ids', 'undo'],
        [action, changed, [], [], [], outIds, demoRecord(['action', 'ids'], [action === 'reopen' ? 'done' : 'reopen', outIds])]);
    }
    if (parts.length === 2 && parts[1] === 'done' && method === 'POST') {
      const doneFlag = Wire.bool(body, 'done', true);
      const targetIds = Wire.rows(body, 'items').map((t: DemoRecord) => Wire.text(t, 'id'));
      const changed: DemoRecord[] = [];
      for (const item of this.inboxData) {
        if (!targetIds.includes(Wire.text(item, 'id'))) continue;
        if (doneFlag) { item['done'] = true; item['done_at'] = '2026-11-11T09:30:00Z'; item['state'] = 'done'; item['unread'] = false; }
        else { item['done'] = false; item['done_at'] = ''; item['state'] = 'idle'; }
        changed.push(cloneRecord(item));
      }
      return demoRecord(['changed', 'unchanged', 'skipped', 'failed', 'ids'], [changed, [], [], [], changed.map((c: DemoRecord) => Wire.text(c, 'id'))]);
    }
    if (parts.length >= 2 && parts[1] === 'policies') {
      if (parts.length === 2 && method === 'GET') return demoRecord(['policies'], [cloneRecords(this.demoInboxPoliciesData)]);
      if (parts.length === 2 && method === 'POST') {
        const itemId = Wire.text(body, 'item_id');
        const item = this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === itemId);
        const pol = demoRecord(['id', 'source', 'source_name', 'tag', 'value', 'name', 'tier', 'twin', 'created_at', 'updated_at'], [
          'demo-pol-' + (++this.counter), item ? Wire.text(item, 'source', 'inbox') : 'inbox',
          item ? Wire.text(item, 'account_name', 'Demo') : 'Demo',
          Wire.text(body, 'tag', 'sender'), itemId, item ? Wire.text(item, 'sender', itemId) : itemId,
          Wire.text(body, 'tier'), Wire.text(body, 'twin'), new Date().toISOString(), new Date().toISOString()
        ]);
        this.demoInboxPoliciesData.unshift(pol);
        return demoRecord(['policy', 'applied'], [cloneRecord(pol), 1]);
      }
      if (parts.length === 3) {
        const pid = parts[2];
        const existing = this.demoInboxPoliciesData.find((p: DemoRecord) => Wire.text(p, 'id') === pid);
        if (!existing) throw new HttpFailure(404, 'policy_not_found');
        if (method === 'PATCH') {
          const tier = Wire.text(body, 'tier');
          const twin = Wire.text(body, 'twin');
          if (!tier && !twin) {
            this.demoInboxPoliciesData = this.demoInboxPoliciesData.filter((p: DemoRecord) => p !== existing);
            return demoRecord(['ok'], [true]);
          }
          existing['tier'] = tier; existing['twin'] = twin; existing['updated_at'] = new Date().toISOString();
          return demoRecord(['policy', 'applied'], [cloneRecord(existing), 1]);
        }
        if (method === 'DELETE') {
          this.demoInboxPoliciesData = this.demoInboxPoliciesData.filter((p: DemoRecord) => p !== existing);
          return demoRecord(['ok'], [true]);
        }
      }
    }
    if (parts.length >= 2 && parts[1] === 'mutes') {
      if (parts.length === 2 && method === 'GET') return demoRecord(['mutes'], [cloneRecords(this.demoInboxMutesData)]);
      if (parts.length === 2 && method === 'POST') {
        const itemId = Wire.text(body, 'item_id');
        const tag = Wire.text(body, 'tag', 'sender');
        const item = this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === itemId);
        const mute = demoRecord(['id', 'source', 'source_name', 'tag', 'value', 'name', 'created_at'], [
          'demo-mute-' + (++this.counter), item ? Wire.text(item, 'source', 'inbox') : 'inbox',
          item ? Wire.text(item, 'account_name', 'Demo') : 'Demo', tag, itemId, item ? Wire.text(item, 'sender', itemId) : itemId,
          new Date().toISOString()
        ]);
        this.demoInboxMutesData.unshift(mute);
        return demoRecord(['mute', 'settled'], [cloneRecord(mute), 1]);
      }
      if (parts.length === 3 && method === 'DELETE') {
        this.demoInboxMutesData = this.demoInboxMutesData.filter((m: DemoRecord) => Wire.text(m, 'id') !== parts[2]);
        return demoRecord(['ok'], [true]);
      }
    }
    if (parts.length >= 4 && parts[1] === 'tree' && method === 'GET') {
      const kind = parts[2], targetId = parts.slice(3).join('/');
      const found = kind === 'inbox' ? this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === targetId) : undefined;
      const children = this.inboxData.filter((d: DemoRecord) => Wire.text(Wire.object(d, 'parent'), 'id') === targetId);
      const ancestors: DemoRecord[] = [];
      let cur: DemoRecord = found ? Wire.object(found, 'parent') : Wire.record(null);
      let guard = 0;
      while (Wire.text(cur, 'id') && guard++ < 8) {
        const pId = Wire.text(cur, 'id');
        const pKind = Wire.text(cur, 'kind', 'inbox');
        const pItem = pKind === 'inbox' ? this.inboxData.find((d: DemoRecord) => Wire.text(d, 'id') === pId) : undefined;
        ancestors.push(demoRecord(['kind', 'id', 'by', 'item'], [pKind, pId, 'user', pItem ? cloneRecord(pItem) : Wire.parse('{"v":null}')['v']]));
        cur = pItem ? Wire.object(pItem, 'parent') : Wire.record(null);
      }
      return demoRecord(['node', 'item', 'ancestors', 'children'], [
        demoRecord(['kind', 'id'], [kind, targetId]),
        found ? cloneRecord(found) : Wire.parse('{"v":null}')['v'],
        ancestors,
        cloneRecords(children)
      ]);
    }
    if (parts.length < 2) throw new HttpFailure(404, 'demo_inbox_not_found');
    const item = this.inboxData.find((value: DemoRecord) => Wire.text(value, 'id') === parts[1]);
    if (!item) throw new HttpFailure(404, 'demo_inbox_not_found');
    if (parts.length === 2 && method === 'GET') {
      const itemClone = cloneRecord(item);
      if (query['handoff_conversations'] === 'all') {
        const liveChats: DemoRecord[] = [];
        for (const conv of this.conversationsData) {
          if (Wire.bool(conv, 'main') || Wire.bool(conv, 'deleted') || Wire.bool(conv, 'archived')) continue;
          const sid = Wire.text(conv, 'session_id', Wire.text(conv, 'id'));
          const mid = Wire.text(conv, 'machine_id', DEMO_MACHINE);
          if (!sid || !mid) continue;
          liveChats.push(demoRecord(['machine_id', 'session_id', 'title', 'active_at'], [
            mid, sid, Wire.text(conv, 'title', sid), Wire.text(conv, 'updated_at', '2026-11-27T09:00:00Z')
          ]));
        }
        const liveAgents = this.sessionsData
          .filter((s: DemoRecord) => !Wire.bool(s, 'deleted') && !Wire.bool(s, 'archived'))
          .slice(0, 5)
          .map((s: DemoRecord): DemoRecord => demoRecord(['machine_id', 'session_id'], [
            Wire.text(s, 'machine_id', DEMO_MACHINE), Wire.text(s, 'session_id', Wire.text(s, 'id'))
          ]));
        itemClone['handoff'] = demoRecord(['targets', 'more', 'conversations', 'more_conversations'], [
          liveAgents, 0, liveChats, 0
        ]);
        itemClone['handoff_unavailable'] = [
          demoRecord(['machine_id', 'session_id', 'title', 'reason'], [DEMO_MACHINE, 'demo-chat-archived', 'Previous Q3 review', 'archived']),
          demoRecord(['machine_id', 'session_id', 'title', 'reason'], [DEMO_MACHINE, 'demo-chat-stopped', 'Paused migration notes', 'stopped'])
        ];
      }
      const reply = demoRecord(['item'], [itemClone]);
      if (Wire.text(item, 'id') === 'demo-inbox-lark') {
        reply['kb_chat'] = demoRecord(['id', 'path'], ['demo-chat-notes', 'chats']);
      }
      return reply;
    }
    const action = parts[2] || '';
    if (action === 'parent' && method === 'PUT') {
      const pId = Wire.text(body, 'id'), pKind = Wire.text(body, 'kind', 'inbox');
      if (!pId) {
        item['parent'] = Wire.parse('{"v":null}')['v'];
        return cloneRecord(item);
      }
      if (pKind === 'inbox' && pId === parts[1]) throw new HttpFailure(409, 'cycle');
      item['parent'] = demoRecord(['kind', 'id'], [pKind, pId]);
      return cloneRecord(item);
    }
    if (action === 'draft' && method === 'POST') {
      const instruction = Wire.text(body, 'instruction').trim();
      const text = instruction
        ? 'Draft updated for “' + instruction + '”: Thanks — we reviewed this and will follow up shortly.'
        : 'Thanks for sharing! We reviewed the sample notes and everything looks ready for release.';
      const agent = demoRecord(['draft', 'session_key', 'changes'], [
        text, 'demo-main', [demoRecord(['ref', 'field', 'value'], ['demo-doc-release', 'status', 'approved'])]
      ]);
      item['agent'] = agent;
      return demoRecord(['text'], [text]);
    }
    if (action === 'done' && method === 'POST') {
      if (typeof body['done'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
      if (body['done']) { item['done'] = true; item['done_at'] = '2026-11-11T09:30:00Z'; item['state'] = 'done'; item['unread'] = false; }
      else {
        const updated = omitFields(item, ['done_at']); updated['done'] = false; updated['state'] = 'idle';
        this.inboxData = this.inboxData.map((current: DemoRecord) => current === item ? updated : current);
        return cloneRecord(updated);
      }
      return cloneRecord(item);
    }
    if (action === 'reply' && method === 'POST') return this.replyInbox(item, body, operationId);
    if (action === 'handoff' && parts.length === 4 && parts[3] === 'queue' && method === 'POST') {
      return this.queueHandoffInbox(item, body, operationId);
    }
    if (action === 'handoff' && method === 'POST') return this.handoffInbox(item, body, operationId);
    if (action === 'retry' && method === 'POST') {
      item['now'] = 'handling';
      item['handling'] = demoRecord(['state', 'owner', 'error'], ['handling', DEMO_MANAGER, '']);
      return demoRecord(['item'], [cloneRecord(item)]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private replyInbox(item: DemoRecord, body: DemoRecord, operationId: string): DemoRecord {
    const rawText = Wire.text(body, 'text').trim();
    const changes = Wire.rows(body, 'changes');
    if (!rawText && !changes.length) throw new HttpFailure(400, 'demo_invalid_input');
    const text = rawText ? textWithin(rawText, MAX_TEXT_BYTES) : '';
    const clientId = nonEmpty(Wire.text(body, 'client_id', operationId), 200);
    if (operationId && operationId !== clientId) throw new HttpFailure(400, 'demo_invalid_input');
    const cached = this.operationResults.get(clientId); if (cached) return cloneRecord(cached);
    if (Wire.text(item, 'source') === 'mail') {
      const target = Wire.object(item, 'reply_target');
      if (Wire.number(body, 'expected_uid', -1) !== Wire.number(target, 'uid') || Wire.text(body, 'expected_version') !== Wire.text(target, 'version'))
        throw new HttpFailure(409, 'mail_reply_target_changed');
    }
    if (text) this.appendInboxReply(item, text, clientId);
    if (changes.length) item['applied_changes'] = cloneRecords(changes);
    const version = Wire.text(item, 'version'); item['version'] = version + '-reply';
    const target = Wire.object(item, 'reply_target');
    if (Wire.has(target, 'version')) target['version'] = Wire.text(target, 'version') + '-reply';
    item['reply_target'] = target;
    const updated = cloneRecord(item); this.rememberOperation(clientId, updated); return updated;
  }

  private appendInboxReply(item: DemoRecord, text: string, clientId: string, threadRoot: string = '', replyTo: string = ''): void {
    const source = Wire.text(item, 'source');
    if (source === 'lark') {
      const message = demoRecord(['id', 'position', 'sender', 'sender_name', 'text', 'mine', 'state', 'can_reply', 'thread_kind', 'client_id', 'reactions'],
        ['demo-lark-message-' + (++this.messageSequence), String(1000 + this.messageSequence),
          demoRecord(['id', 'name'], ['demo-you', 'Demo user']), 'Demo user', text, true, 'read', true, 'message', clientId, []]);
      if (replyTo) message['reply_to'] = replyTo;
      if (threadRoot) message['thread_root'] = threadRoot;
      this.larkMessages.push(message);
      this.larkMessages = this.larkMessages.slice(-MAX_TRANSCRIPT_ITEMS);
      this.rememberOperation('messaging:' + clientId,
        demoRecord(['text', 'reply_to', 'thread_root'], [text, replyTo, threadRoot]));
    }
    item['summary'] = 'Demo reply: ' + text.slice(0, 160); item['last_reply'] = demoRecord(['client_id', 'text'], [clientId, text]);
    item['unread'] = false; if (Wire.text(item, 'state') === 'unread') item['state'] = 'idle';
  }

  private handoffInbox(item: DemoRecord, body: DemoRecord, operationId: string): DemoRecord {
    const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES), clientId = nonEmpty(Wire.text(body, 'client_id', operationId), 200);
    if (operationId && operationId !== clientId) throw new HttpFailure(400, 'demo_invalid_input');
    const cached = this.operationResults.get(clientId); if (cached) return cloneRecord(cached);
    this.ensureRoom(this.conversationsData);
    const sessionId = 'demo-inbox-followup-' + (++this.counter), title = 'Follow up: ' + Wire.text(item, 'title', 'Inbox item');
    const capabilities = demoRecord(['read', 'send', 'approve', 'interrupt', 'terminal', 'close', 'rename'],
      [true, true, true, true, true, true, true]);
    const session = demoRecord(['id', 'session_id', 'machine_id', 'manager', 'title', 'main', 'kind', 'status', 'state', 'source_kind',
      'cwd', 'repo_root', 'capabilities'],
      [sessionId, sessionId, DEMO_MACHINE, DEMO_MANAGER, title, false, 'recent', 'working', 'working', 'live',
        '/demo/ReleaseDesk', '/demo/ReleaseDesk', capabilities]);
    this.conversationsData.push(session); this.transcripts.set(this.transcriptKey(DEMO_MACHINE, sessionId), [
      this.item('user', 'Follow up on “' + Wire.text(item, 'title') + '”: ' + text, clientId),
      this.item('assistant', 'This follow-up conversation is local to the demo.')
    ]);
    const handoffs = Wire.rows(item, 'handoffs').concat([demoRecord(['machine_id', 'session_id', 'created_at'],
      [DEMO_MACHINE, sessionId, '2026-11-11T09:30:00Z'])]);
    item['handoffs'] = handoffs;
    const result = demoRecord(['item', 'session'], [cloneRecord(item), demoRecord(['machine_id', 'session_id'], [DEMO_MACHINE, sessionId])]);
    this.rememberOperation(clientId, result); return cloneRecord(result);
  }

  private queueHandoffInbox(item: DemoRecord, body: DemoRecord, operationId: string): DemoRecord {
    const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES);
    const clientId = nonEmpty(Wire.text(body, 'client_id', operationId), 200);
    if (operationId && operationId !== clientId) throw new HttpFailure(400, 'demo_invalid_input');
    const cached = this.demoHandoffReceipts.get(clientId);
    if (cached) return cloneRecord(cached);

    const sessionObj = Wire.object(body, 'session');
    const machineId = Wire.text(sessionObj, 'machine_id', DEMO_MACHINE).trim() || DEMO_MACHINE;
    const sessionId = Wire.text(sessionObj, 'session_id').trim() || this.mainId;
    const targetAddr = demoRecord(['machine_id', 'session_id'], [machineId, sessionId]);
    const key = this.transcriptKey(machineId, sessionId);
    const existingTranscript = this.transcripts.get(key) || [];
    const appended = existingTranscript.concat([
      this.item('user', text, clientId),
      this.item('assistant', 'Queued hand-off for “' + Wire.text(item, 'title', 'Inbox item') + '” received.')
    ]);
    this.transcripts.set(key, appended.slice(-MAX_TRANSCRIPT_ITEMS));

    item['handoffs'] = Wire.rows(item, 'handoffs').concat([
      demoRecord(['machine_id', 'session_id', 'created_at'], [machineId, sessionId, '2026-11-27T09:05:00Z'])
    ]);
    if (Wire.bool(body, 'mark_done', false)) {
      item['done'] = true;
      item['done_at'] = '2026-11-27T09:05:00Z';
      item['state'] = 'done';
      item['unread'] = false;
    }
    const receipt = demoRecord(['operation_id', 'state', 'session', 'target'], [
      clientId, 'done', cloneRecord(targetAddr), cloneRecord(targetAddr)
    ]);
    this.demoHandoffReceipts.set(clientId, receipt);
    return cloneRecord(receipt);
  }

  private messaging(parts: string[], query: Record<string, string>, method: string, body: DemoRecord, operationId: string): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const sources: DemoRecord[] = [demoRecord(['id', 'name', 'capabilities'], ['lark', 'Feishu demo', ['accounts', 'threads', 'topics']])];
      return demoRecord(['sources'], [sources]);
    }
    if (parts.length < 2 || parts[1] !== 'lark') throw new HttpFailure(404, 'demo_unsupported');
    const account = query['account'] || '';
    if (account && account !== DEMO_LARK_ACCOUNT) throw new HttpFailure(409, 'account_changed');
    const rest = parts.slice(2);
    if (rest.length === 1 && rest[0] === 'accounts' && method === 'GET') {
      const accounts: DemoRecord[] = [demoRecord(['id', 'name', 'email'], [DEMO_LARK_ACCOUNT, 'Demo Team', 'team@example.test'])];
      return demoRecord(['accounts', 'default'], [accounts, DEMO_LARK_ACCOUNT]);
    }
    if (rest.length === 1 && rest[0] === 'status' && method === 'GET')
      return demoRecord(['account', 'name', 'configured', 'connected', 'signed_in'], [DEMO_LARK_ACCOUNT, 'Demo Team', true, true, true]);
    if (rest.length === 1 && rest[0] === 'me' && method === 'GET')
      return demoRecord(['account', 'user_id', 'name'], [DEMO_LARK_ACCOUNT, 'demo-user', 'Demo user']);
    if (rest.length === 3 && rest[0] === 'conversations' && rest[1] === DEMO_LARK_CONVERSATION && rest[2] === 'messages') {
      if (method === 'GET') return demoRecord(['account', 'messages', 'topic', 'has_older', 'older_cursor'],
        [DEMO_LARK_ACCOUNT, cloneRecords(this.larkMessages.filter((item: DemoRecord) => !Wire.text(item, 'thread_root'))), false, false, '']);
      if (method === 'POST') {
        const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES), clientId = nonEmpty(Wire.text(body, 'client_id', operationId), 200);
        const replyTo = Wire.text(body, 'reply_to');
        if (Wire.text(body, 'expect_user') !== 'demo-user') throw new HttpFailure(403, 'unknown_sender');
        if (operationId && clientId !== operationId) throw new HttpFailure(400, 'demo_invalid_input');
        if (Wire.has(body, 'reply_to') && !replyTo || Wire.has(body, 'thread') && typeof body['thread'] !== 'boolean')
          throw new HttpFailure(400, 'demo_invalid_input');
        const thread = Wire.bool(body, 'thread');
        if (thread && !replyTo) throw new HttpFailure(400, 'demo_invalid_input');
        let threadRoot = '';
        if (replyTo) {
          const parent = this.larkMessages.find((item: DemoRecord) => Wire.text(item, 'id') === replyTo);
          if (!parent) throw new HttpFailure(409, 'reply_target_changed');
          if (!Wire.bool(parent, 'can_reply', true)) throw new HttpFailure(409, 'reply_target_changed');
          if (thread) threadRoot = Wire.text(parent, 'thread_root') || Wire.text(parent, 'id');
        }
        const cached = this.operationResults.get('messaging:' + clientId);
        if (cached) {
          if (Wire.text(cached, 'text') !== text || Wire.text(cached, 'reply_to') !== replyTo || Wire.text(cached, 'thread_root') !== threadRoot)
            throw new HttpFailure(409, 'demo_client_id_conflict');
          return demoRecord(['state'], ['done']);
        }
        const previous = this.larkMessages.find((item: DemoRecord) => Wire.text(item, 'client_id') === clientId);
        if (previous) {
          if (Wire.text(previous, 'text') !== text || Wire.text(previous, 'reply_to') !== replyTo || Wire.text(previous, 'thread_root') !== threadRoot)
            throw new HttpFailure(409, 'demo_client_id_conflict');
          this.rememberOperation('messaging:' + clientId,
            demoRecord(['text', 'reply_to', 'thread_root'], [text, replyTo, threadRoot]));
          return demoRecord(['state'], ['done']);
        }
        this.appendInboxReply(this.inboxData[0], text, clientId, threadRoot, replyTo);
        return demoRecord(['state'], ['done']);
      }
    }
    if (rest.length === 3 && rest[0] === 'conversations' && rest[1] === DEMO_LARK_CONVERSATION && rest[2] === 'read' && method === 'POST') {
      const ids = this.bodyStringArray(body, 'message_ids'), position = Wire.text(body, 'position');
      if (!position || ids.length > 100) throw new HttpFailure(400, 'demo_invalid_input');
      this.larkMessages = this.larkMessages.map((message: DemoRecord): DemoRecord => {
        if (!ids.includes(Wire.text(message, 'id'))) return message;
        const updated = cloneRecord(message); updated['state'] = 'read'; return updated;
      });
      this.inboxData[0]['unread'] = false; if (Wire.text(this.inboxData[0], 'state') === 'unread') this.inboxData[0]['state'] = 'idle';
      return demoRecord(['account', 'read'], [DEMO_LARK_ACCOUNT, true]);
    }
    if (rest.length === 2 && rest[0] === 'messages' && method === 'GET') {
      const message = this.larkMessages.find((item: DemoRecord) => Wire.text(item, 'id') === rest[1]);
      if (!message) throw new HttpFailure(404, 'demo_message_not_found');
      return demoRecord(['account', 'message'], [DEMO_LARK_ACCOUNT, cloneRecord(message)]);
    }
    if (rest.length === 3 && rest[0] === 'messages' && rest[2] === 'thread' && method === 'GET') return this.larkThread(rest[1]);
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private larkThread(rootId: string): DemoRecord {
    const root = this.larkMessages.find((item: DemoRecord) => Wire.text(item, 'id') === rootId && !Wire.text(item, 'thread_root'));
    if (!root) throw new HttpFailure(404, 'demo_message_not_found');
    const messages = [root].concat(this.larkMessages.filter((item: DemoRecord) => Wire.text(item, 'thread_root') === rootId));
    return demoRecord(['account', 'root', 'messages', 'topic', 'has_older', 'older_cursor'],
      [DEMO_LARK_ACCOUNT, demoRecord(['id'], [rootId]), cloneRecords(messages), false, false, '']);
  }

  private legacyLark(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 4 && parts[1] === 'raw' && parts[2] === 'documents' && parts[3] === 'read' && method === 'GET') {
      const docUrl = query['url'] || '';
      if (!docUrl) throw new HttpFailure(400, 'demo_invalid_input');
      if (docUrl.includes('forbidden')) {
        const errPayload = demoRecord(['code', 'error', 'hint'], ['DOCUMENT_EXPORT_FORBIDDEN', 'Document export is restricted by workspace policy.', 'Try opening in Feishu.']);
        throw new HttpFailure(422, 'DOCUMENT_EXPORT_FORBIDDEN', false, false, '', '', '', '', '', JSON.stringify(errPayload));
      }
      const md = '# Demo Feishu Document\n\nLoaded cleanly via `lark/raw/documents/read`.\n\n- Document URL: ' + docUrl;
      return demoRecord(['ok', 'format', 'document_id', 'markdown', 'content'], [true, query['format'] || 'markdown', 'demo_doc_1', md, md]);
    }
    if (query['ol_account'] && query['ol_account'] !== DEMO_LARK_ACCOUNT) throw new HttpFailure(409, 'account_changed');
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'messages' && method === 'GET')
      return demoRecord(['messages', 'topic', 'has_older'],
        [cloneRecords(this.larkMessages.filter((item: DemoRecord) => !Wire.text(item, 'thread_root'))), false, false]);
    if (parts.length === 4 && parts[1] === 'messages' && parts[3] === 'thread' && method === 'GET') return this.larkThread(parts[2]);
    if (parts.length === 4 && parts[1] === 'conversations' && parts[3] === 'read' && method === 'POST') {
      const ids = this.bodyStringArray(body, 'message_ids');
      this.larkMessages = this.larkMessages.map((message: DemoRecord): DemoRecord => {
        if (!ids.includes(Wire.text(message, 'id'))) return message;
        const updated = cloneRecord(message); updated['state'] = 'read'; return updated;
      });
      this.inboxData[0]['unread'] = false; this.inboxData[0]['state'] = 'idle'; return demoRecord(['read'], [true]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private botsRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length < 3 || parts[1] !== 'feishu') throw new HttpFailure(404, 'demo_unsupported');
    if (parts[2] === 'group-access' && parts.length === 3) {
      if (method === 'GET') return cloneRecord(this.demoFeishuGroupAccessData);
      if (method === 'PUT') {
        const rev = Wire.number(this.demoFeishuGroupAccessData, 'revision', 1);
        const expected = Wire.number(body, 'revision', -1);
        if (expected >= 0 && expected !== rev) throw new HttpFailure(409, 'feishu_group_access_conflict');
        const oldPolicy = Wire.object(this.demoFeishuGroupAccessData, 'policy');
        const nextPolicyIn = Wire.object(body, 'policy');
        const nextPolicy = demoRecord(
          ['mode', 'allowed_users', 'allowed_chats', 'blocked_users', 'blocked_chats', 'guest_tools', 'per_chat_hourly'],
          [
            Wire.text(nextPolicyIn, 'mode', Wire.text(oldPolicy, 'mode', 'allowlist')),
            Wire.rows(nextPolicyIn, 'allowed_users').length ? cloneRecords(Wire.rows(nextPolicyIn, 'allowed_users')) : cloneRecords(Wire.rows(oldPolicy, 'allowed_users')),
            Wire.rows(nextPolicyIn, 'allowed_chats').length ? cloneRecords(Wire.rows(nextPolicyIn, 'allowed_chats')) : cloneRecords(Wire.rows(oldPolicy, 'allowed_chats')),
            cloneRecords(Wire.rows(nextPolicyIn, 'blocked_users')),
            cloneRecords(Wire.rows(nextPolicyIn, 'blocked_chats')),
            Wire.strings(nextPolicyIn, 'guest_tools').slice(),
            Wire.number(nextPolicyIn, 'per_chat_hourly', Wire.number(oldPolicy, 'per_chat_hourly', 20))
          ]
        );
        const next = demoRecord(
          ['revision', 'paired', 'policy', 'available_tools', 'recent_requests'],
          [
            rev + 1,
            Wire.bool(this.demoFeishuGroupAccessData, 'paired', true),
            nextPolicy,
            cloneRecords(Wire.rows(this.demoFeishuGroupAccessData, 'available_tools')),
            cloneRecords(Wire.rows(this.demoFeishuGroupAccessData, 'recent_requests'))
          ]
        );
        this.demoFeishuGroupAccessData = next;
        return cloneRecord(next);
      }
    }
    if (parts[2] === 'sync' && parts.length === 3 && method === 'GET') {
      return cloneRecord(this.demoFeishuSyncData);
    }
    if (parts[2] === 'sync' && parts[3] === 'bindings' && parts.length === 6 && parts[5] === 'run' && method === 'POST') {
      const key = parts[4];
      const bindings = Wire.rows(this.demoFeishuSyncData, 'bindings');
      const target = bindings.find((b: DemoRecord) => Wire.text(b, 'key') === key);
      if (!target) throw new HttpFailure(404, 'no_binding');
      target['last_run_at'] = new Date().toISOString();
      target['running'] = false;
      this.demoFeishuSyncData['bindings'] = bindings;
      return cloneRecord(this.demoFeishuSyncData);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private mail(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 2 && parts[1] === 'accounts') {
      if (method === 'GET') return demoRecord(['accounts'], [cloneRecords(this.demoMailAccountsData)]);
      if (method === 'POST') {
        const email = nonEmpty(Wire.text(body, 'email'), 200);
        const name = Wire.text(body, 'name', email);
        const id = 'demo-mail-' + (++this.counter);
        const acc = demoRecord(['id', 'name', 'email', 'auth', 'inbox'], [id, name, email, Wire.text(body, 'auth', 'password'), true]);
        this.demoMailAccountsData.push(acc);
        return demoRecord(['account', 'accounts'], [cloneRecord(acc), cloneRecords(this.demoMailAccountsData)]);
      }
    }
    if (parts.length === 3 && parts[1] === 'accounts' && method === 'DELETE') {
      this.demoMailAccountsData = this.demoMailAccountsData.filter((a: DemoRecord) => Wire.text(a, 'id') !== parts[2]);
      return demoRecord(['ok', 'accounts'], [true, cloneRecords(this.demoMailAccountsData)]);
    }
    if (parts.length === 4 && parts[1] === 'oauth' && ['google', 'microsoft'].includes(parts[2])) {
      const provider = parts[2];
      if (parts[3] === 'config') {
        if (method === 'GET') return cloneRecord(this.demoMailOAuthConfigs.get(provider) || demoRecord(['configured'], [false]));
        if (method === 'PUT') {
          const clientId = Wire.text(body, 'client_id').trim();
          const cfg = demoRecord(['configured', 'client_id'], [!!clientId, clientId]);
          this.demoMailOAuthConfigs.set(provider, cfg);
          return cloneRecord(cfg);
        }
      }
      if (parts[3] === 'start' && method === 'POST') {
        return demoRecord(['auth_url', 'callback_scheme', 'state'], ['https://oauth.example.test/' + provider + '?state=demo', 'persona', 'demo-state-' + (++this.counter)]);
      }
      if (parts[3] === 'finish' && method === 'POST') {
        const email = Wire.text(body, 'email', provider + '.demo@example.test');
        const id = 'demo-mail-oauth-' + (++this.counter);
        const acc = demoRecord(['id', 'name', 'email', 'auth', 'inbox'], [id, provider.toUpperCase() + ' Mail', email, 'oauth:' + provider, true]);
        this.demoMailAccountsData.push(acc);
        return demoRecord(['ok', 'account'], [true, cloneRecord(acc)]);
      }
    }
    if (parts.length < 3 || parts[1] !== 'messages' || parts[2] !== DEMO_MAIL_ACCOUNT) throw new HttpFailure(404, 'demo_unsupported');
    const uid = Number(parts[3]), message = this.mailData.find((item: DemoRecord) => Wire.number(item, 'uid') === uid);
    if (!message || query['mailbox'] && query['mailbox'] !== Wire.text(message, 'mailbox')) throw new HttpFailure(404, 'demo_mail_not_found');
    if (parts.length === 4 && method === 'GET') return demoRecord(['message'], [cloneRecord(message)]);
    if (parts.length === 5 && parts[4] === 'flags' && method === 'POST') {
      if (Wire.text(body, 'mailbox', 'INBOX') !== Wire.text(message, 'mailbox') || typeof body['seen'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
      message['seen'] = body['seen'];
      if (body['seen']) { const item = this.inboxData.find((value: DemoRecord) => Wire.text(value, 'source') === 'mail'); if (item) { item['state'] = 'idle'; item['unread'] = false; } }
      return demoRecord(['message'], [cloneRecord(message)]);
    }
    throw new HttpFailure(501, 'demo_unsupported');
  }

  private demoSettingsRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 2 && parts[1] === 'collab') {
      if (method === 'PUT') {
        if (typeof body['enabled'] !== 'boolean') throw new HttpFailure(400, 'demo_invalid_input');
        this.demoCollabEnabled = body['enabled'] === true;
      } else if (method !== 'GET') {
        throw new HttpFailure(405, 'demo_unsupported');
      }
      return demoRecord(['enabled', 'writable'], [this.demoCollabEnabled, true]);
    }
    if (parts.length === 3 && parts[1] === 'collab' && parts[2] === 'lark') {
      if (method === 'PUT') {
        if (body['enable_requests'] === true) {
          this.demoCollabLarkEnabled = true;
          const tmpl = Wire.text(body, 'template_group_id').trim();
          if (tmpl) this.demoCollabTemplateId = tmpl;
        } else if (body['enabled'] === false) {
          this.demoCollabLarkEnabled = false;
        } else if (Wire.has(body, 'template_group_id')) {
          this.demoCollabTemplateId = Wire.text(body, 'template_group_id').trim();
        } else if (Wire.has(body, 'approve_request')) {
          const reqId = Wire.text(body, 'approve_request').trim();
          const req = this.demoCollabLarkRequests.find((r: DemoRecord) => Wire.text(r, 'id') === reqId);
          this.demoCollabLarkRequests = this.demoCollabLarkRequests.filter((r: DemoRecord) => Wire.text(r, 'id') !== reqId);
          if (req) {
            this.demoCollabLarkBindings.push(demoRecord(
              ['id', 'chat_id', 'chat_name', 'root_id', 'mode', 'group_id'],
              ['bind-' + (++this.counter), Wire.text(req, 'chat_id'), Wire.text(req, 'chat_name'), Wire.text(req, 'root_id'), Wire.text(req, 'mode', 'topic'), this.demoCollabTemplateId || 'demo-collab-release']
            ));
          }
        } else if (Wire.has(body, 'reject_request')) {
          const reqId = Wire.text(body, 'reject_request').trim();
          this.demoCollabLarkRequests = this.demoCollabLarkRequests.filter((r: DemoRecord) => Wire.text(r, 'id') !== reqId);
        } else if (Wire.has(body, 'revoke_binding')) {
          const bindId = Wire.text(body, 'revoke_binding').trim();
          this.demoCollabLarkBindings = this.demoCollabLarkBindings.filter((b: DemoRecord) => Wire.text(b, 'id') !== bindId);
        } else if (Wire.has(body, 'share_summary') || Wire.has(body, 'discard_summary')) {
          const sumId = Wire.text(body, Wire.has(body, 'share_summary') ? 'share_summary' : 'discard_summary').trim();
          this.demoCollabLarkBindings = this.demoCollabLarkBindings.map((b: DemoRecord) => {
            const summary = Wire.object(b, 'summary');
            if (Wire.text(summary, 'id') !== sumId) return b;
            const copy = demoRecord(
              ['id', 'chat_id', 'chat_name', 'root_id', 'mode', 'group_id'],
              [Wire.text(b, 'id'), Wire.text(b, 'chat_id'), Wire.text(b, 'chat_name'), Wire.text(b, 'root_id'), Wire.text(b, 'mode', 'topic'), Wire.text(b, 'group_id')]
            );
            return copy;
          });
        }
      } else if (method !== 'GET') {
        throw new HttpFailure(405, 'demo_unsupported');
      }
      return demoRecord(
        ['enabled', 'template_group_id', 'topics', 'requests', 'bindings'],
        [
          this.demoCollabLarkEnabled,
          this.demoCollabTemplateId,
          this.demoCollabLarkBindings.length,
          cloneRecords(this.demoCollabLarkRequests),
          cloneRecords(this.demoCollabLarkBindings)
        ]
      );
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private demoCollabRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 2 && parts[1] === 'groups') {
      if (method === 'GET') {
        return demoRecord(['groups'], [cloneRecords(this.demoCollabGroups)]);
      }
      if (method === 'POST') {
        const name = nonEmpty(Wire.text(body, 'name'));
        const now = new Date().toISOString();
        const groupId = 'demo-collab-' + (++this.counter);
        const created = demoRecord(
          ['id', 'name', 'topic', 'visibility', 'default_policy', 'epoch', 'created_at', 'updated_at'],
          [groupId, name, Wire.text(body, 'topic'), 'owner', demoRecord(['mode', 'chair_id'], ['roundtable', 'architect']), 1, now, now]
        );
        this.demoCollabGroups.unshift(created);
        return demoRecord(['group', 'members', 'runs', 'messages'], [cloneRecord(created), Wire.rows(body, 'members'), [], []]);
      }
    }
    if (parts.length === 3 && parts[1] === 'groups' && method === 'GET') {
      const group = this.demoCollabGroups.find((g: DemoRecord) => Wire.text(g, 'id') === parts[2]);
      if (!group) throw new HttpFailure(404, 'collab_group_not_found');
      return demoRecord(['group', 'members', 'runs', 'messages'], [cloneRecord(group), [], [], []]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private connectorsRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 3 && parts[1] === 'github' && parts[2] === 'auth' && method === 'GET') {
      return demoRecord(
        ['source', 'machine', 'machines'],
        ['machine', DEMO_MACHINE, [demoRecord(['id', 'state'], [DEMO_MACHINE, 'not_signed_in'])]]
      );
    }
    if (parts.length < 3 || parts[2] !== 'thread') throw new HttpFailure(404, 'demo_unsupported');
    const connector = parts[1];
    if (parts.length === 3 && method === 'GET') {
      const threadId = query['thread'] || '';
      if (!threadId) throw new HttpFailure(400, 'demo_invalid_input');
      const entry = this.connectorThreads.get(connector + ':' + threadId);
      if (!entry) throw new HttpFailure(404, 'demo_thread_not_found');
      const all = Wire.rows(entry, 'messages');
      const limitRaw = Number(query['limit'] || '30');
      const limit = Number.isFinite(limitRaw) && limitRaw > 0 ? Math.min(100, Math.floor(limitRaw)) : 30;
      const before = query['before'] || '';
      let end = all.length;
      if (before) {
        const idx = all.findIndex((m: DemoRecord) => Wire.text(m, 'id') === before);
        end = idx >= 0 ? idx : all.length;
      }
      // Demo slices at most 3 items on initial load so Show Earlier Messages pagination is testable in Demo.
      const pageSize = before ? limit : Math.min(limit, 3);
      const start = Math.max(0, end - pageSize);
      const slice = cloneRecords(all.slice(start, end));
      const nextBefore = start > 0 && slice.length > 0 ? Wire.text(slice[0], 'id') : '';
      const reply = demoRecord(['chat', 'messages'], [cloneRecord(Wire.object(entry, 'chat')), slice]);
      if (nextBefore) reply['before'] = nextBefore;
      return reply;
    }
    if (parts.length === 4 && parts[3] === 'reply' && method === 'POST') {
      const threadId = Wire.text(body, 'thread');
      const action = Wire.text(body, 'action');
      const text = nonEmpty(Wire.text(body, 'text'), MAX_TEXT_BYTES);
      const replyTo = Wire.text(body, 'reply_to');
      const entry = this.connectorThreads.get(connector + ':' + threadId);
      if (!entry) throw new HttpFailure(404, 'demo_thread_not_found');
      const chat = Wire.object(entry, 'chat');
      if (!Wire.text(chat, 'reply') || Wire.text(chat, 'reply') !== action) {
        throw new HttpFailure(403, 'declined');
      }
      const msgs = Wire.rows(entry, 'messages');
      const msg = demoRecord(['id', 'at', 'sender', 'mine', 'event', 'text'], [
        'gh-reply-' + (++this.messageSequence),
        '2026-11-27T09:00:00Z',
        demoRecord(['id', 'name'], ['demo-you', 'Demo user']),
        true,
        false,
        text
      ]);
      if (replyTo) {
        const target = msgs.find((m: DemoRecord) => Wire.text(m, 'id') === replyTo);
        msg['reply_to'] = demoRecord(['id', 'from', 'text'], [
          replyTo,
          target ? Wire.text(Wire.object(target, 'sender'), 'name') : '',
          target ? Wire.text(target, 'text') : ''
        ]);
      }
      msgs.push(msg);
      entry['messages'] = msgs;
      const inboxItem = this.inboxData.find((it: DemoRecord) => Wire.text(Wire.object(it, 'connector'), 'thread') === threadId);
      if (inboxItem) {
        inboxItem['summary'] = 'Demo reply: ' + text.slice(0, 120);
        inboxItem['unread'] = false;
      }
      return demoRecord(['ok'], [true]);
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private recomputeDemoTopicCounts(board: DemoRecord): void {
    const topics = Wire.rows(board, 'topics');
    let needs = 0;
    let handed = 0;
    let resolved = 0;
    for (const t of topics) {
      const s = Wire.text(t, 'status');
      if (s === 'needs_action') needs++;
      else if (s === 'handed_off') handed++;
      else if (s === 'resolved') resolved++;
    }
    board['counts'] = demoRecord(['needs_action', 'handed_off', 'resolved', 'total'], [needs, handed, resolved, topics.length]);
    board['version'] = Wire.number(board, 'version', 1) + 1;
    board['updated_at'] = new Date().toISOString();
  }

  private demoTopicsRead(convId: string, method: string): DemoRecord {
    if (method !== 'GET') throw new HttpFailure(405, 'demo_unsupported');
    let board = this.conversationTopicsData.get(convId);
    if (!board) {
      board = demoRecord(
        ['logical_conversation_id', 'goal', 'version', 'freshness', 'persistent', 'updated_at', 'counts', 'topics'],
        [convId, '', 1, 'fresh', false, '2026-11-27T09:00:00Z', demoRecord(['needs_action', 'handed_off', 'resolved', 'total'], [0, 0, 0, 0]), []]
      );
      this.conversationTopicsData.set(convId, board);
    }
    return demoRecord(['capability', 'board', 'labels'], [
      'available',
      cloneRecord(board),
      demoRecord(['needs_action', 'handed_off', 'resolved'], ['Needs action', 'Handed off', 'Resolved'])
    ]);
  }

  private demoAddTopic(convId: string, body: DemoRecord): DemoRecord {
    if (!this.findChat(DEMO_MACHINE, convId)) throw new HttpFailure(404, 'conversation_topics_not_found');
    let board = this.conversationTopicsData.get(convId);
    if (!board) {
      this.demoTopicsRead(convId, 'GET');
      board = this.conversationTopicsData.get(convId)!;
    }
    const expected = Wire.number(body, 'expected_version', -1);
    if (expected !== Wire.number(board, 'version', 0)) throw new HttpFailure(409, 'conversation_topics_conflict');
    const title = nonEmpty(Wire.text(body, 'title'), 240);
    const status = Wire.text(body, 'status', 'needs_action');
    const resolution = Wire.text(body, 'resolution').trim();
    if (status === 'resolved' && !resolution) throw new HttpFailure(400, 'demo_invalid_input');
    const topics = Wire.rows(board, 'topics');
    topics.push(demoRecord(
      ['id', 'title', 'status', 'resolution', 'source_state', 'user_override', 'updated_at'],
      ['demo-topic-' + (++this.counter), title, status, resolution, 'unknown', true, new Date().toISOString()]
    ));
    board['topics'] = topics;
    this.recomputeDemoTopicCounts(board);
    return this.demoTopicsRead(convId, 'GET');
  }

  private demoPatchTopic(convId: string, itemId: string, body: DemoRecord): DemoRecord {
    const board = this.conversationTopicsData.get(convId);
    if (!board) throw new HttpFailure(404, 'conversation_topics_not_found');
    const expected = Wire.number(body, 'expected_version', -1);
    if (expected !== Wire.number(board, 'version', 0)) throw new HttpFailure(409, 'conversation_topics_conflict');
    const topics = Wire.rows(board, 'topics');
    const idx = topics.findIndex((t: DemoRecord) => Wire.text(t, 'id') === itemId);
    if (idx < 0) throw new HttpFailure(404, 'conversation_topics_not_found');
    if (Wire.bool(body, 'deleted')) {
      topics.splice(idx, 1);
    } else {
      const next = cloneRecord(topics[idx]);
      if (Wire.has(body, 'status')) next['status'] = Wire.text(body, 'status');
      if (Wire.has(body, 'resolution')) next['resolution'] = Wire.text(body, 'resolution');
      if (Wire.has(body, 'title')) next['title'] = Wire.text(body, 'title');
      next['user_override'] = true;
      next['updated_at'] = new Date().toISOString();
      topics[idx] = next;
    }
    board['topics'] = topics;
    this.recomputeDemoTopicCounts(board);
    return this.demoTopicsRead(convId, 'GET');
  }

  private demoCloseSpace(body: DemoRecord): DemoRecord {
    const undoToken = Wire.text(body, 'undo_token');
    if (undoToken) {
      const ids = this.spaceCloseUndoArchive.get(undoToken) || [];
      this.spaceCloseUndoArchive.delete(undoToken);
      const restored: string[] = [];
      for (const s of this.sessionsData) {
        if (ids.includes(Wire.text(s, 'session_id'))) {
          s['archived'] = false;
          restored.push(Wire.text(s, 'session_id'));
        }
      }
      return demoRecord(['restored', 'failed'], [restored, []]);
    }
    const token = Wire.text(body, 'token');
    if (token) {
      const rawIds = this.spaceCloseUndoArchive.get('pending:' + token) || [];
      this.spaceCloseUndoArchive.delete('pending:' + token);
      const nextUndo = 'demo-undo-' + (++this.counter);
      const agents: DemoRecord[] = [];
      const archivedIds: string[] = [];
      for (const s of this.sessionsData) {
        const sid = Wire.text(s, 'session_id');
        if (rawIds.includes(sid)) {
          s['archived'] = true;
          archivedIds.push(sid);
          agents.push(demoRecord(['session_id', 'title', 'outcome', 'archived'], [sid, Wire.text(s, 'title'), 'closed', true]));
        }
      }
      this.spaceCloseUndoArchive.set(nextUndo, archivedIds);
      return demoRecord(['agents', 'undo_token'], [agents, nextUndo]);
    }
    const requested = this.bodyStringArray(body, 'sessions');
    const agents: DemoRecord[] = [];
    const matchedIds: string[] = [];
    for (const s of this.sessionsData) {
      const sid = Wire.text(s, 'session_id');
      if (!requested.length || requested.includes(sid)) {
        const busy = Wire.text(s, 'state') === 'working';
        agents.push(demoRecord(
          ['session_id', 'title', 'outcome', 'archived', 'reason'],
          [sid, Wire.text(s, 'title'), busy ? 'blocked' : 'close', false, busy ? 'Agent is working' : '']
        ));
        if (requested.includes(sid)) matchedIds.push(sid);
      }
    }
    const ready = agents.every((a: DemoRecord) => Wire.text(a, 'outcome') !== 'blocked');
    const previewToken = 'demo-close-' + (++this.counter);
    if (ready) this.spaceCloseUndoArchive.set('pending:' + previewToken, matchedIds);
    const ws = demoRecord(['workspace_id', 'kind', 'action', 'worktree', 'branch', 'dirty'], ['demo-ws-release', 'herdr', 'close', false, 'main', 0]);
    return demoRecord(['ready', 'token', 'agents', 'workspace'], [ready, ready ? previewToken : '', agents, ws]);
  }

  private resetModelProfilesAndLaunchers(): void {
    this.modelProfilesRevision = 1;
    this.activeModelProfileId = 'performance';
    this.modelProfileRollbacks = [];
    this.modelProfileEvents = [];
    this.livePurposeBindings = new Map();
    this.livePurposeBindings.set('assistant', demoRecord(['provider', 'model', 'effort'], ['launcher.claude', 'claude-opus-4-5', 'high']));
    this.livePurposeBindings.set('agent.new', demoRecord(['provider', 'model', 'effort'], ['launcher.claude', 'claude-sonnet-4-5', 'medium']));
    this.livePurposeBindings.set('kb', demoRecord(['provider', 'model'], ['launcher.jv_glm', 'glm-5']));
    this.liveLauncherModels = new Map();
    this.liveLauncherModels.set('jv_glm', demoRecord(['model', 'small_model'], ['glm-5', 'glm-4.5-air']));

    this.modelProfilesData = [
      demoRecord(
        ['id', 'name', 'description', 'purposes', 'launchers', 'tiers', 'purposes_resolved', 'tiers_resolved', 'updated_at'],
        [
          'performance',
          'Performance',
          'Full capability models for architecture and complex reviews',
          demoRecord(
            ['assistant', 'agent.new', 'kb'],
            [
              demoRecord(['provider', 'model', 'effort'], ['launcher.claude', 'claude-opus-4-5', 'high']),
              demoRecord(['provider', 'model', 'effort'], ['launcher.claude', 'claude-sonnet-4-5', 'medium']),
              demoRecord(['provider', 'model'], ['launcher.jv_glm', 'glm-5'])
            ]
          ),
          demoRecord(['jv_glm'], [demoRecord(['model', 'small_model'], ['glm-5', 'glm-4.5-air'])]),
          demoRecord(
            ['core', 'dev'],
            [
              demoRecord(['launcher', 'model', 'effort', 'description'], ['claude', 'claude-opus-4-5', 'high', 'Core design & implementation']),
              demoRecord(['launcher', 'model', 'effort', 'description'], ['claude', 'claude-sonnet-4-5', 'medium', 'Daily development & debugging'])
            ]
          ),
          demoRecord(
            ['assistant', 'agent.new', 'kb'],
            [
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.claude', 'Claude Code', 'claude-opus-4-5', 'high']),
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.claude', 'Claude Code', 'claude-sonnet-4-5', 'medium']),
              demoRecord(['provider', 'provider_name', 'model'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-5'])
            ]
          ),
          demoRecord(
            ['core', 'dev'],
            [
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.claude', 'Claude Code', 'claude-opus-4-5', 'high']),
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.claude', 'Claude Code', 'claude-sonnet-4-5', 'medium'])
            ]
          ),
          '2026-12-03T08:00:00Z'
        ]
      ),
      demoRecord(
        ['id', 'name', 'description', 'purposes', 'launchers', 'tiers', 'purposes_resolved', 'tiers_resolved', 'updated_at'],
        [
          'economy',
          'Economy',
          'Fast, lightweight models for routine tasks',
          demoRecord(
            ['assistant', 'agent.new', 'kb'],
            [
              demoRecord(['provider', 'model', 'effort'], ['launcher.jv_glm', 'glm-5', 'medium']),
              demoRecord(['provider', 'model', 'effort'], ['launcher.jv_glm', 'glm-4.5-air', 'low']),
              demoRecord(['provider', 'model'], ['launcher.jv_glm', 'glm-4.5-air'])
            ]
          ),
          demoRecord(['jv_glm'], [demoRecord(['model', 'small_model'], ['glm-4.5-air', ''])]),
          demoRecord(
            ['core', 'dev'],
            [
              demoRecord(['launcher', 'model', 'effort', 'speed', 'description'], ['jv_glm', 'glm-5', 'medium', 'fast', 'Fast primary coding']),
              demoRecord(['launcher', 'model', 'effort', 'description'], ['jv_glm', 'glm-4.5-air', 'low', 'Lightweight lookups'])
            ]
          ),
          demoRecord(
            ['assistant', 'agent.new', 'kb'],
            [
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-5', 'medium']),
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-4.5-air', 'low']),
              demoRecord(['provider', 'provider_name', 'model'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-4.5-air'])
            ]
          ),
          demoRecord(
            ['core', 'dev'],
            [
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-5', 'medium']),
              demoRecord(['provider', 'provider_name', 'model', 'effort'], ['launcher.jv_glm', 'Zhipu GLM', 'glm-4.5-air', 'low'])
            ]
          ),
          '2026-12-03T08:05:00Z'
        ]
      )
    ];

    this.launcherSecretFlags = new Map();
    this.launcherSecretFlags.set('jv_glm', demoRecord(['has_key', 'has_headers', 'has_env'], [true, false, false]));

    this.launchersData = [
      demoRecord(
        ['name', 'display_name', 'source', 'kind', 'api', 'agent', 'base_url', 'model', 'small_model', 'auth', 'has_key', 'has_headers', 'has_env', 'share', 'delivery', 'own_service', 'machines', 'models'],
        [
          'jv_glm', 'Zhipu GLM', 'persona', 'launcher', 'messages', 'claude',
          'https://open.bigmodel.cn/api/anthropic', 'glm-5', 'glm-4.5-air', 'api_key',
          true, false, false, 'all', 'on_demand', 'skip', [DEMO_MACHINE],
          [
            demoRecord(['id', 'name', 'context_window', 'efforts', 'default_effort'], ['glm-5', 'GLM-5', 200000, ['low', 'medium', 'high'], 'high']),
            demoRecord(['id', 'name', 'context_window'], ['glm-4.5-air', 'GLM-4.5 Air', 128000])
          ]
        ]
      ),
      demoRecord(
        ['name', 'source', 'rc_files', 'base_url', 'model', 'machines', 'hidden', 'definitions', 'details'],
        [
          'cc_work', 'zshrc', ['~/.zshrc'], 'https://relay.example.test', 'claude-sonnet-4-5', [DEMO_MACHINE], false,
          demoRecord([DEMO_MACHINE], ['cc_work() {\n  export ANTHROPIC_API_KEY="•••"\n  claude --model claude-sonnet-4-5 "$@"\n}']),
          demoRecord([DEMO_MACHINE], [demoRecord(
            ['agent', 'base_url', 'auth', 'models'],
            ['claude', 'https://relay.example.test', 'api_key', [demoRecord(['role', 'env', 'model'], ['default', 'ANTHROPIC_MODEL', 'claude-sonnet-4-5'])]]
          )])
        ]
      ),
      demoRecord(
        ['name', 'source', 'rc_files', 'model', 'machines', 'hidden'],
        ['cc_old', 'zshrc', ['~/.bashrc'], 'claude-3-5-haiku', [DEMO_MACHINE], true]
      ),
      demoRecord(
        ['name', 'source', 'model', 'machines', 'hidden', 'definitions'],
        [
          'claude-team', 'path', 'claude-opus-4-5', [DEMO_MACHINE], false,
          demoRecord([DEMO_MACHINE], ['#!/bin/sh\nexport ANTHROPIC_AUTH_TOKEN="•••"\nexec claude "$@"'])
        ]
      ),
      demoRecord(
        ['name', 'source', 'machines', 'versions'],
        ['claude', 'builtin', [DEMO_MACHINE], demoRecord([DEMO_MACHINE], ['2.1.12'])]
      )
    ];

    this.launcherSyncData = [
      demoRecord(['machine', 'name', 'state', 'shell', 'rc_file', 'synced_at'], [DEMO_MACHINE, 'My Mac', 'ok', 'zsh', '~/.zshrc', '2026-12-03T09:00:00Z'])
    ];

    this.launcherPresetsData = [
      demoRecord(
        ['id', 'plugin', 'name', 'display_name', 'description', 'kind', 'api', 'base_url', 'model', 'auth', 'signup_url', 'key_hint', 'models'],
        [
          'builtin/zhipu', 'builtin', 'Zhipu GLM', 'Zhipu GLM', 'GLM Coding Plan and API models', 'launcher', 'messages',
          'https://open.bigmodel.cn/api/anthropic', 'glm-5', 'api_key', 'https://open.bigmodel.cn',
          'Paste API key from open.bigmodel.cn',
          [demoRecord(['id', 'name'], ['glm-5', 'GLM-5']), demoRecord(['id', 'name'], ['glm-4.5-air', 'GLM-4.5 Air'])]
        ]
      ),
      demoRecord(
        ['id', 'plugin', 'name', 'display_name', 'description', 'kind', 'api', 'base_url', 'model', 'auth', 'signup_url', 'key_hint', 'models'],
        [
          'builtin/deepseek', 'builtin', 'DeepSeek', 'DeepSeek', 'DeepSeek Anthropic-compatible endpoint', 'launcher', 'messages',
          'https://api.deepseek.com/anthropic', 'deepseek-chat', 'bearer', 'https://platform.deepseek.com',
          'Paste API key from platform.deepseek.com',
          [demoRecord(['id', 'name'], ['deepseek-chat', 'DeepSeek Chat']), demoRecord(['id', 'name'], ['deepseek-reasoner', 'DeepSeek Reasoner'])]
        ]
      ),
      demoRecord(
        ['id', 'plugin', 'name', 'display_name', 'description', 'kind', 'api', 'base_url', 'model', 'auth', 'signup_url', 'key_hint', 'models'],
        [
          'builtin/anthropic', 'builtin', 'Anthropic', 'Anthropic', 'Official Anthropic Messages API', 'launcher', 'messages',
          'https://api.anthropic.com', 'claude-sonnet-4-5', 'api_key', 'https://console.anthropic.com',
          'Paste API key from console.anthropic.com',
          [demoRecord(['id', 'name'], ['claude-sonnet-4-5', 'Claude Sonnet 4.5']), demoRecord(['id', 'name'], ['claude-opus-4-5', 'Claude Opus 4.5'])]
        ]
      )
    ];
  }

  private hasForbiddenProfileCredentialKey(obj: DemoRecord): boolean {
    const forbidden = ['api_key', 'key', 'key_sealed', 'headers', 'headers_sealed', 'env', 'env_sealed', 'base_url', 'token', 'secret', 'password'];
    for (const k of Object.keys(obj)) {
      if (forbidden.includes(k)) return true;
      const v = obj[k];
      if (v !== null && typeof v === 'object' && !Array.isArray(v)) {
        if (this.hasForbiddenProfileCredentialKey(v as DemoRecord)) return true;
      }
    }
    return false;
  }

  private computeDemoProfileChanges(profile: DemoRecord): string[] {
    const changes: string[] = [];
    const purposes = Wire.object(profile, 'purposes');
    for (const catId of Object.keys(purposes).sort()) {
      const target = Wire.object(purposes, catId);
      const live = this.livePurposeBindings.get(catId) || {};
      const keys = ['provider', 'model', 'effort', 'permission_mode'];
      const differs = keys.some((k: string): boolean => Wire.text(target, k) !== Wire.text(live, k));
      if (differs) changes.push(catId);
    }
    const launchers = Wire.object(profile, 'launchers');
    const fields = ['model', 'small_model', 'subagent_model', 'opus_model', 'sonnet_model', 'haiku_model', 'fable_model', 'effort'];
    for (const lname of Object.keys(launchers).sort()) {
      const target = Wire.object(launchers, lname);
      const live = this.liveLauncherModels.get(lname) || {};
      for (const f of fields) {
        if (Wire.has(target, f) && Wire.text(target, f) !== Wire.text(live, f)) {
          changes.push(lname + '.' + f);
        }
      }
    }
    return changes;
  }

  private demoModelProfilesCatalog(): DemoRecord {
    const views: DemoRecord[] = this.modelProfilesData.map((p: DemoRecord): DemoRecord => {
      const copy = cloneRecord(p);
      const id = Wire.text(copy, 'id');
      copy['active'] = id === this.activeModelProfileId;
      copy['changes'] = this.computeDemoProfileChanges(copy);
      return copy;
    });
    const out = demoRecord(
      ['revision', 'active', 'profiles', 'events'],
      [this.modelProfilesRevision, this.activeModelProfileId, views, cloneRecords(this.modelProfileEvents)]
    );
    if (this.modelProfileRollbacks.length > 0) {
      const top = cloneRecord(this.modelProfileRollbacks[this.modelProfileRollbacks.length - 1]);
      out['rollback'] = top;
      out['rollbacks'] = cloneRecords(this.modelProfileRollbacks.slice().reverse());
    }
    return out;
  }

  private modelProfilesRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      return this.demoModelProfilesCatalog();
    }
    if (parts.length === 2 && parts[1] === 'rollback' && method === 'POST') {
      if (this.modelProfileRollbacks.length === 0) throw new HttpFailure(400, 'no_rollback');
      const undo = this.modelProfileRollbacks.pop()!;
      const prevPurposes = Wire.object(undo, 'purposes_snapshot');
      this.livePurposeBindings = new Map();
      for (const k of Object.keys(prevPurposes)) {
        this.livePurposeBindings.set(k, cloneRecord(Wire.object(prevPurposes, k)));
      }
      const prevLaunchers = Wire.object(undo, 'launchers_snapshot');
      this.liveLauncherModels = new Map();
      for (const k of Object.keys(prevLaunchers)) {
        this.liveLauncherModels.set(k, cloneRecord(Wire.object(prevLaunchers, k)));
      }
      const targetProfile = Wire.text(undo, 'to');
      this.activeModelProfileId = targetProfile;
      this.modelProfilesRevision++;
      this.modelProfileEvents.unshift(demoRecord(
        ['at', 'action', 'to', 'changed'],
        [new Date().toISOString(), 'rollback', targetProfile, Wire.strings(undo, 'changes')]
      ));
      return this.demoModelProfilesCatalog();
    }
    if (parts.length === 2 && parts[1] === 'deactivate' && method === 'POST') {
      const prev = this.activeModelProfileId;
      this.activeModelProfileId = '';
      this.modelProfilesRevision++;
      this.modelProfileEvents.unshift(demoRecord(['at', 'action', 'from'], [new Date().toISOString(), 'deactivate', prev]));
      return this.demoModelProfilesCatalog();
    }
    if (parts.length === 2 && method === 'PUT') {
      const id = parts[1];
      if (!/^[a-z0-9][a-z0-9_-]{0,31}$/.test(id) || id === 'rollback') {
        throw new HttpFailure(400, 'invalid_profile_id');
      }
      if (this.hasForbiddenProfileCredentialKey(body)) {
        throw new HttpFailure(400, 'demo_invalid_input');
      }
      if (Wire.number(body, 'revision', -1) !== this.modelProfilesRevision) {
        throw new HttpFailure(409, 'model_profile_conflict');
      }
      const name = Wire.text(body, 'name').trim();
      if (!name || Array.from(name).length > 40) throw new HttpFailure(400, 'demo_invalid_input');
      const description = Wire.text(body, 'description').trim();
      const idx = this.modelProfilesData.findIndex((p: DemoRecord) => Wire.text(p, 'id') === id);
      if (idx < 0 && this.modelProfilesData.length >= 20) {
        throw new HttpFailure(400, 'too_many_profiles');
      }
      let existing = idx >= 0 ? cloneRecord(this.modelProfilesData[idx]) : demoRecord(
        ['id', 'name', 'purposes', 'launchers', 'tiers'],
        [id, name, demoRecord([], []), demoRecord([], []), demoRecord([], [])]
      );
      existing['name'] = name;
      if (description) existing['description'] = description;
      else existing = omitFields(existing, ['description']);

      if (Wire.bool(body, 'capture')) {
        const capPurposes: DemoRecord = {};
        this.livePurposeBindings.forEach((v: DemoRecord, k: string) => { capPurposes[k] = cloneRecord(v); });
        existing['purposes'] = capPurposes;
        const capLaunchers: DemoRecord = {};
        this.liveLauncherModels.forEach((v: DemoRecord, k: string) => { capLaunchers[k] = cloneRecord(v); });
        existing['launchers'] = capLaunchers;
      } else {
        existing['purposes'] = Wire.has(body, 'purposes') ? cloneRecord(Wire.object(body, 'purposes')) : demoRecord([], []);
        existing['launchers'] = Wire.has(body, 'launchers') ? cloneRecord(Wire.object(body, 'launchers')) : demoRecord([], []);
        existing['tiers'] = Wire.has(body, 'tiers') ? cloneRecord(Wire.object(body, 'tiers')) : demoRecord([], []);
      }
      existing['updated_at'] = new Date().toISOString();
      if (idx >= 0) {
        this.modelProfilesData[idx] = existing;
      } else {
        this.modelProfilesData.push(existing);
      }
      this.modelProfilesRevision++;
      this.modelProfileEvents.unshift(demoRecord(['at', 'action', 'to'], [new Date().toISOString(), 'save', id]));
      return this.demoModelProfilesCatalog();
    }
    if (parts.length === 2 && method === 'DELETE') {
      const id = parts[1];
      if (Wire.has(query as DemoRecord, 'revision')) {
        const rev = Number(query['revision']);
        if (!Number.isFinite(rev) || rev !== this.modelProfilesRevision) {
          throw new HttpFailure(409, 'model_profile_conflict');
        }
      }
      const idx = this.modelProfilesData.findIndex((p: DemoRecord) => Wire.text(p, 'id') === id);
      if (idx < 0) throw new HttpFailure(404, 'model_profile_not_found');
      this.modelProfilesData = this.modelProfilesData.filter((_: DemoRecord, i: number) => i !== idx);
      if (this.activeModelProfileId === id) this.activeModelProfileId = '';
      this.modelProfilesRevision++;
      this.modelProfileEvents.unshift(demoRecord(['at', 'action', 'to'], [new Date().toISOString(), 'delete', id]));
      return this.demoModelProfilesCatalog();
    }
    if (parts.length === 3 && parts[2] === 'apply' && method === 'POST') {
      const id = parts[1];
      const profile = this.modelProfilesData.find((p: DemoRecord) => Wire.text(p, 'id') === id);
      if (!profile) throw new HttpFailure(404, 'model_profile_not_found');
      const changed = this.computeDemoProfileChanges(profile);
      const purposesSnap: DemoRecord = {};
      this.livePurposeBindings.forEach((v: DemoRecord, k: string) => { purposesSnap[k] = cloneRecord(v); });
      const launchersSnap: DemoRecord = {};
      this.liveLauncherModels.forEach((v: DemoRecord, k: string) => { launchersSnap[k] = cloneRecord(v); });

      this.modelProfileRollbacks.push(demoRecord(
        ['id', 'to', 'at', 'changes', 'purposes_snapshot', 'launchers_snapshot'],
        [String(++this.counter), this.activeModelProfileId, new Date().toISOString(), changed, purposesSnap, launchersSnap]
      ));

      const purposes = Wire.object(profile, 'purposes');
      for (const catId of Object.keys(purposes)) {
        this.livePurposeBindings.set(catId, cloneRecord(Wire.object(purposes, catId)));
      }
      const launchers = Wire.object(profile, 'launchers');
      for (const lname of Object.keys(launchers)) {
        const nextFields = cloneRecord(this.liveLauncherModels.get(lname) || {});
        const patch = Wire.object(launchers, lname);
        for (const f of Object.keys(patch)) {
          nextFields[f] = patch[f];
        }
        this.liveLauncherModels.set(lname, nextFields);
      }
      const prev = this.activeModelProfileId;
      this.activeModelProfileId = id;
      this.modelProfilesRevision++;
      this.modelProfileEvents.unshift(demoRecord(
        ['at', 'action', 'from', 'to', 'changed'],
        [new Date().toISOString(), 'switch', prev, id, changed]
      ));
      return this.demoModelProfilesCatalog();
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private sanitizeLauncherView(raw: DemoRecord): DemoRecord {
    return omitFields(cloneRecord(raw), ['api_key', 'api_key_reference', 'headers', 'env', 'machine_keys', 'machine_key_references']);
  }

  private launchersRoute(parts: string[], query: Record<string, string>, method: string, body: DemoRecord): DemoRecord {
    if (parts.length === 1 && method === 'GET') {
      const views = this.launchersData.map((l: DemoRecord) => this.sanitizeLauncherView(l));
      return demoRecord(['launchers', 'sync'], [views, cloneRecords(this.launcherSyncData)]);
    }
    if (parts.length === 2 && parts[1] === 'presets' && method === 'GET') {
      return demoRecord(['presets'], [cloneRecords(this.launcherPresetsData)]);
    }
    if (parts.length === 2 && parts[1] === 'health' && method === 'GET') {
      const records = this.launchersData
        .filter((l: DemoRecord) => Wire.text(l, 'source') === 'persona')
        .map((l: DemoRecord) => demoRecord(
          ['launcher', 'machine', 'state', 'checked_at'],
          [Wire.text(l, 'name'), DEMO_MACHINE, 'healthy', '2026-12-03T09:00:00Z']
        ));
      return demoRecord(['records'], [records]);
    }
    if (parts.length === 3 && parts[1] === 'health' && parts[2] === 'check' && method === 'POST') {
      const records = this.launchersData
        .filter((l: DemoRecord) => Wire.text(l, 'source') === 'persona')
        .map((l: DemoRecord) => demoRecord(
          ['launcher', 'machine', 'state', 'checked_at'],
          [Wire.text(l, 'name'), query['machine'] || DEMO_MACHINE, 'healthy', new Date().toISOString()]
        ));
      return demoRecord(['records'], [records]);
    }
    if (parts.length === 2 && parts[1] === 'test' && method === 'POST') {
      const apiKey = Wire.text(body, 'api_key').toLowerCase();
      const model = Wire.text(body, 'model', 'glm-5');
      if (apiKey.includes('region') || apiKey.includes('blocked')) {
        return demoRecord(['ok', 'ms', 'code', 'error'], [false, 95, 'region_blocked', 'This provider is not available in your region.']);
      }
      if (apiKey.includes('bad')) {
        return demoRecord(['ok', 'ms', 'error'], [false, 120, 'Invalid API key (401)']);
      }
      return demoRecord(['ok', 'ms', 'model'], [true, 280, model]);
    }
    if (parts.length === 2 && parts[1] === 'discover' && method === 'POST') {
      const models: DemoRecord[] = [
        demoRecord(['id', 'name', 'context_window', 'efforts', 'default_effort'], ['glm-5', 'GLM-5', 200000, ['low', 'medium', 'high'], 'high']),
        demoRecord(['id', 'name', 'context_window'], ['glm-4.5-air', 'GLM-4.5 Air', 128000]),
        demoRecord(['id', 'name', 'context_window'], ['claude-sonnet-4-5', 'Claude Sonnet 4.5', 200000])
      ];
      return demoRecord(['models'], [models]);
    }
    if (parts.length === 2 && parts[1] === 'import') {
      if (method === 'GET') {
        const machine = query['machine'] || DEMO_MACHINE;
        const providers: DemoRecord[] = [
          demoRecord(
            ['name', 'base_url', 'auth', 'has_key', 'model', 'aliases', 'models'],
            ['cc_imported', 'https://relay.example.test', 'api_key', true, 'claude-sonnet-4-5', ['cc_imp'], [demoRecord(['id', 'name'], ['claude-sonnet-4-5', 'Claude Sonnet 4.5'])]]
          )
        ];
        return demoRecord(['machine', 'providers'], [machine, providers]);
      }
      if (method === 'POST') {
        const providers = Wire.strings(body, 'providers');
        const created: string[] = [];
        const updated: string[] = [];
        for (const pname of providers) {
          const exists = this.launchersData.some((l: DemoRecord) => Wire.text(l, 'name') === pname);
          if (exists) {
            updated.push(pname);
          } else {
            this.launchersData.push(demoRecord(
              ['name', 'display_name', 'source', 'kind', 'api', 'agent', 'base_url', 'model', 'auth', 'has_key', 'machines', 'origin'],
              [pname, pname, 'persona', 'launcher', 'messages', 'claude', 'https://relay.example.test', 'claude-sonnet-4-5', 'api_key', true, [DEMO_MACHINE], 'zshrc:' + pname + '@' + DEMO_MACHINE]
            ));
            created.push(pname);
          }
        }
        return demoRecord(['created', 'updated'], [created, updated]);
      }
    }
    if (parts.length === 1 && method === 'POST') {
      const presetId = Wire.text(body, 'preset');
      const preset = presetId ? this.launcherPresetsData.find((p: DemoRecord) => Wire.text(p, 'id') === presetId) : undefined;
      let name = Wire.text(body, 'name').trim();
      if (!name && preset) {
        const base = presetId.split('/').pop() || 'provider';
        let candidate = base;
        let n = 2;
        while (this.launchersData.some((l: DemoRecord) => Wire.text(l, 'name') === candidate)) {
          candidate = base + '_' + (n++);
        }
        name = candidate;
      }
      if (!name || !/^[A-Za-z_][A-Za-z0-9_-]*$/.test(name) || ['claude', 'presets', 'test', 'discover', 'import'].includes(name)) {
        throw new HttpFailure(400, 'invalid_launcher_name');
      }
      if (this.launchersData.some((l: DemoRecord) => Wire.text(l, 'name') === name)) {
        throw new HttpFailure(409, 'launcher_exists');
      }
      const displayName = Wire.text(body, 'display_name').trim() || (preset ? Wire.text(preset, 'display_name', Wire.text(preset, 'name')) : name);
      const baseUrl = Wire.text(body, 'base_url').trim() || (preset ? Wire.text(preset, 'base_url') : '');
      const model = Wire.text(body, 'model').trim() || (preset ? Wire.text(preset, 'model') : '');
      const kind = Wire.text(body, 'kind', preset ? Wire.text(preset, 'kind', 'launcher') : 'launcher');
      const auth = Wire.text(body, 'auth', preset ? Wire.text(preset, 'auth', 'api_key') : 'api_key');
      const hasKey = !!Wire.text(body, 'api_key').trim() || !!Wire.text(body, 'api_key_reference').trim();
      const hasHeaders = !!Wire.text(body, 'headers').trim();
      const hasEnv = !!Wire.text(body, 'env').trim();

      const created = demoRecord(
        ['name', 'display_name', 'source', 'kind', 'api', 'agent', 'base_url', 'model', 'auth', 'has_key', 'has_headers', 'has_env', 'share', 'delivery', 'own_service', 'machines'],
        [
          name, displayName, 'persona', kind, Wire.text(body, 'api', 'messages'), Wire.text(body, 'agent', 'claude'),
          baseUrl, model, auth, hasKey, hasHeaders, hasEnv,
          Wire.text(body, 'share', 'all'), Wire.text(body, 'delivery', 'on_demand'), Wire.text(body, 'own_service', 'skip'),
          [DEMO_MACHINE]
        ]
      );
      if (Array.isArray(body['models'])) created['models'] = body['models'];
      if (Wire.text(body, 'proxy')) created['proxy'] = Wire.text(body, 'proxy');
      if (Wire.text(body, 'no_proxy')) created['no_proxy'] = Wire.text(body, 'no_proxy');
      if (presetId) created['origin'] = 'preset:' + presetId;
      this.launchersData.push(created);

      const view = this.sanitizeLauncherView(created);
      const out = demoRecord(['launcher'], [view]);
      if (Array.isArray(body['assign'])) {
        const reqAssign = Wire.strings(body, 'assign');
        const assigned: string[] = [];
        for (const pId of reqAssign) {
          if (['assistant', 'agent.new'].includes(pId)) {
            this.livePurposeBindings.set(pId, demoRecord(['provider', 'model'], ['launcher.' + name, model]));
            assigned.push(pId);
          }
        }
        out['assigned'] = assigned;
        out['kept'] = [];
      }
      return out;
    }
    if (parts.length >= 2) {
      const name = parts[1];
      const idx = this.launchersData.findIndex((l: DemoRecord) => Wire.text(l, 'name') === name);
      if (idx < 0) throw new HttpFailure(404, 'launcher_not_found');
      const target = this.launchersData[idx];

      if (parts.length === 2 && method === 'GET') {
        return demoRecord(['launcher'], [this.sanitizeLauncherView(target)]);
      }
      if (parts.length === 2 && method === 'PUT') {
        if (Wire.text(target, 'source') !== 'persona') throw new HttpFailure(404, 'err_not_managed');
        const updated = cloneRecord(target);
        const copyFields = ['display_name', 'kind', 'api', 'agent', 'base_url', 'model', 'small_model', 'subagent_model',
          'opus_model', 'sonnet_model', 'haiku_model', 'fable_model', 'auth', 'proxy', 'no_proxy', 'effort',
          'share', 'delivery', 'own_service', 'via_machine'];
        for (const f of copyFields) {
          if (Wire.has(body, f)) updated[f] = body[f];
        }
        for (const nf of ['timeout_ms', 'compact_window', 'max_context']) {
          if (Wire.has(body, nf)) updated[nf] = body[nf];
        }
        if (Wire.has(body, 'subagent_force')) updated['subagent_force'] = body['subagent_force'];
        if (Wire.has(body, 'models')) updated['models'] = body['models'];
        if (Wire.has(body, 'scope_machines')) updated['scope_machines'] = body['scope_machines'];
        if (Wire.text(body, 'api_key').trim() || Wire.text(body, 'api_key_reference').trim()) {
          updated['has_key'] = true;
        }
        if (Wire.has(body, 'headers')) updated['has_headers'] = !!Wire.text(body, 'headers').trim();
        if (Wire.has(body, 'env')) updated['has_env'] = !!Wire.text(body, 'env').trim();
        this.launchersData[idx] = updated;
        return demoRecord(['launcher'], [this.sanitizeLauncherView(updated)]);
      }
      if (parts.length === 2 && method === 'DELETE') {
        if (Wire.text(target, 'source') === 'persona') {
          this.launchersData = this.launchersData.filter((_: DemoRecord, i: number) => i !== idx);
          return demoRecord(['ok', 'deleted'], [true, true]);
        }
        const hiddenCopy = cloneRecord(target);
        hiddenCopy['hidden'] = true;
        this.launchersData[idx] = hiddenCopy;
        return demoRecord(['ok', 'hidden'], [true, true]);
      }
      if (parts.length === 3 && parts[2] === 'restore' && method === 'POST') {
        const restored = cloneRecord(target);
        restored['hidden'] = false;
        this.launchersData[idx] = restored;
        return demoRecord(['ok'], [true]);
      }
      if (parts.length === 3 && parts[2] === 'check' && method === 'POST') {
        const model = Wire.text(target, 'model', 'claude-sonnet-4-5');
        return demoRecord(['check'], [demoRecord(['ok', 'agent', 'model', 'answer', 'millis'], [true, Wire.text(target, 'agent', 'claude'), model, 'OK', 340])]);
      }
      if (parts.length === 3 && parts[2] === 'quota' && method === 'GET') {
        const title = Wire.text(target, 'display_name', name);
        const quota = demoRecord(
          ['gateway', 'gateway_name', 'key_name', 'budget', 'pools', 'usage'],
          [
            name,
            title,
            'demo-key',
            [demoRecord(['label', 'used', 'limit', 'unit', 'used_ratio'], ['Monthly Budget', 24.5, 100, 'usd', 0.245])],
            [demoRecord(['name', 'state', 'detail', 'windows'], ['Primary Pool', 'available', 'Healthy', [demoRecord(['label', 'used_ratio'], ['5h Window', 0.18])]])],
            [demoRecord(['label', 'period', 'requests', 'tokens', 'cost_usd'], ['Today', 'day', 42, 128500, 0.85])]
          ]
        );
        return demoRecord(['machine', 'checked_at', 'quota'], [DEMO_MACHINE, new Date().toISOString(), quota]);
      }
    }
    throw new HttpFailure(404, 'demo_unsupported');
  }

  private translateRoute(parts: string[], method: string, body: DemoRecord): DemoRecord {
    if (parts.length !== 2 || parts[1] !== 'message' || method !== 'POST') {
      throw new HttpFailure(404, 'demo_unsupported');
    }
    const id = Wire.text(body, 'id');
    if (Wire.bool(body, 'cancel') && id) {
      this.demoTranslationJobs.delete(id);
      return demoRecord(['ok'], [true]);
    }
    if (id) {
      const job = this.demoTranslationJobs.get(id);
      if (!job) throw new HttpFailure(404, 'translation_gone');
      const after = Math.max(0, Math.floor(Wire.number(body, 'after', 0)));
      const batch = Math.min(job.events.length, after + 2);
      const events = cloneRecords(job.events.slice(after, batch));
      if (batch >= job.events.length) this.demoTranslationJobs.delete(id);
      return demoRecord(['id', 'events', 'next'], [id, events, batch]);
    }
    const text = textWithin(Wire.text(body, 'text'), MAX_TEXT_BYTES);
    if (!text.trim()) throw new HttpFailure(400, 'demo_invalid_input');
    const target = Wire.text(body, 'target', 'zh-Hans').trim() || 'zh-Hans';
    if (!Wire.bool(body, 'stream')) {
      return demoRecord(['text'], [this.demoTranslateWhole(text, target)]);
    }
    const jobId = 'demo-tr-' + (++this.counter);
    const built = this.demoBuildTranslationBlocks(text);
    const events: DemoRecord[] = [];
    events.push(demoRecord(['type', 'blocks', 'suffix', 'target'], ['start', built.blocks, built.suffix, target]));
    for (let i = 0; i < built.blocks.length; i++) {
      const b = built.blocks[i];
      const bid = Wire.text(b, 'id');
      const src = Wire.text(b, 'source');
      const trText = this.demoTranslateSegment(src, target);
      const mid = Math.max(1, Math.floor(trText.length / 2));
      const firstHalf = trText.slice(0, mid);
      const secondHalf = trText.slice(mid);
      events.push(demoRecord(['type', 'id', 'text'], ['delta', bid, firstHalf]));
      if (secondHalf) events.push(demoRecord(['type', 'id', 'text'], ['delta', bid, secondHalf]));
      events.push(demoRecord(['type', 'id', 'text', 'kept'], ['end', bid, trText, false]));
    }
    events.push(demoRecord(['type'], ['done']));
    this.demoTranslationJobs.set(jobId, { id: jobId, events });
    const initialBatch = Math.min(events.length, 2);
    const initialEvents = cloneRecords(events.slice(0, initialBatch));
    if (initialBatch >= events.length) this.demoTranslationJobs.delete(jobId);
    return demoRecord(['id', 'events', 'next'], [jobId, initialEvents, initialBatch]);
  }

  private demoBuildTranslationBlocks(text: string): DemoTranslationBlocks {
    const blocks: DemoRecord[] = [];
    let emitPos = 0;
    let scan = 0;
    let index = 0;
    let inFence = false;
    while (scan < text.length) {
      let lineEnd = text.indexOf('\n', scan);
      if (lineEnd < 0) lineEnd = text.length;
      const line = text.slice(scan, lineEnd);
      const hasNewline = lineEnd < text.length;
      const nextLine = lineEnd + (hasNewline ? 1 : 0);
      const trimmed = line.trim();
      if (trimmed.startsWith('```') || trimmed.startsWith('~~~')) {
        inFence = !inFence;
        scan = nextLine;
        continue;
      }
      if (inFence || !trimmed) {
        scan = nextLine;
        continue;
      }
      if (trimmed.startsWith('|') && trimmed.endsWith('|') && trimmed.includes('|')) {
        if (/^\|[\s:|-]+\|$/.test(trimmed)) {
          scan = nextLine;
          continue;
        }
        let cursor = scan;
        while (cursor < lineEnd) {
          const pipe = text.indexOf('|', cursor);
          if (pipe < 0 || pipe >= lineEnd) break;
          const nextPipe = text.indexOf('|', pipe + 1);
          if (nextPipe < 0 || nextPipe > lineEnd) break;
          const rawCell = text.slice(pipe + 1, nextPipe);
          const leadingSpaces = rawCell.length - rawCell.trimStart().length;
          const cellStart = pipe + 1 + leadingSpaces;
          const trimmedCell = rawCell.trim();
          if (trimmedCell) {
            const prefix = text.slice(emitPos, cellStart);
            blocks.push(demoRecord(['id', 'kind', 'prefix', 'source'], ['b' + (index++), 'cell', prefix, trimmedCell]));
            emitPos = cellStart + trimmedCell.length;
          }
          cursor = nextPipe;
        }
        scan = nextLine;
        continue;
      }
      const leading = line.length - line.trimStart().length;
      let prefixLen = leading;
      let cont = '';
      if (trimmed.startsWith('### ')) { prefixLen += 4; }
      else if (trimmed.startsWith('## ')) { prefixLen += 3; }
      else if (trimmed.startsWith('# ')) { prefixLen += 2; }
      else if (trimmed.startsWith('- ')) { prefixLen += 2; cont = '  '; }
      const srcStart = scan + prefixLen;
      const src = line.slice(prefixLen).trimEnd();
      if (src) {
        const prefix = text.slice(emitPos, srcStart);
        const rec = cont
          ? demoRecord(['id', 'kind', 'prefix', 'source', 'cont'], ['b' + (index++), 'block', prefix, src, cont])
          : demoRecord(['id', 'kind', 'prefix', 'source'], ['b' + (index++), 'block', prefix, src]);
        blocks.push(rec);
        emitPos = srcStart + src.length;
      }
      scan = nextLine;
    }
    const built: DemoTranslationBlocks = { blocks: blocks, suffix: text.slice(emitPos) };
    return built;
  }

  private demoTranslateWhole(text: string, target: string): string {
    const built = this.demoBuildTranslationBlocks(text);
    let out = '';
    for (let i = 0; i < built.blocks.length; i++) {
      const b = built.blocks[i];
      out += Wire.text(b, 'prefix') + this.demoTranslateSegment(Wire.text(b, 'source'), target);
    }
    return out + built.suffix;
  }

  private demoTranslateSegment(source: string, target: string): string { return demoTranslateSegmentText(source, target); }
}
