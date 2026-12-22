import { describe, expect, it } from '@ohos/hypium';
import { hidebug, jsLeakWatcher } from '@kit.PerformanceAnalysisKit';
import native from 'libpersona_core_ohos.so';
import {
  clearNativeCoreCaches,
  nativeCoreExportNames,
  registerNativeCoreProjections,
  resetNativeCoreProjections
} from '../../../main/ets/platform/NativeCore';
import {
  CoreAgentListAdapter,
  activeAgentListAdapterCount,
  clearAgentListSortCaches
} from '../../../main/ets/core/AgentListAdapter';
import type { AgentListInput, AgentListPreferences, AgentListRow } from '../../../main/ets/core/AgentListProjection';
import {
  IncrementalMarkdownCache,
  plainOpenFenceMarkdown,
  repairStreamingMarkdown,
  splitStreamChunks,
  splitStreamChunksRaw
} from '../../../main/ets/core/StreamMarkdown';
import {
  displayAnswerOption,
  projectQuestionAnswer,
  recommendedOptionTitle
} from '../../../main/ets/models/InteractionDecision';
import type { QuestionAnswerInput } from '../../../main/ets/models/InteractionDecision';
import {
  lookupRecentSetupModelCore,
  recordRecentConversation,
  recordRecentSetupCore,
  selectRecentSetupCardsCore,
  selectShownRecentConversations
} from '../../../main/ets/models/AssistantRecentChats';
import type { CoreRecentMachineRecord, CoreRecentSetupRecord } from '../../../main/ets/models/AssistantRecentChats';
import { projectViewedImagesLine } from '../../../main/ets/core/MessageImageGallery';
import { TranscriptReducer, projectCoreTaskIndex, projectCoreTurns } from '../../../main/ets/core/Domain';
import type { TranscriptItem } from '../../../main/ets/core/Domain';
import { ResourceRow } from '../../../main/ets/models/Wire';
import { TranscriptModel } from '../../../main/ets/models/TranscriptModel';
import { HubRepository } from '../../../main/ets/models/HubRepository';
import { EndpointConfig } from '../../../main/ets/platform/HubTransport';
import { LocalStore } from '../../../main/ets/platform/LocalStore';
import { NativeMemoryOptimizer } from '../../../main/ets/platform/NativeMemoryOptimizer';
import { HarmonyPerfMonitor } from '../../../main/ets/platform/HarmonyPerfMonitor';
import type { PerfMonitorBackend } from '../../../main/ets/platform/HarmonyPerfMonitor';
import type { MemorySample } from '../../../main/ets/core/PerfTelemetry';
import {
  CHAT_TRACE_CAPACITY,
  CHAT_TRACE_MAX_CHATS,
  ChatTraceRecorder,
  SnapshotIndexCache,
  SnapshotStringSetCache
} from '../../../main/ets/core/ChatDiagnostics';

import { TimelinePositionIndex } from '../../../main/ets/core/ConversationTimeline';
import { BoundedLruMap, planMemoryTrim, resolveListCachedCount } from '../../../main/ets/core/RuntimeMemoryBudget';
import { MarkdownRenderMemoryCache } from '../../../main/ets/core/MarkdownRenderCache';
import { ConversationMarkdownCache } from '../../../main/ets/core/Markdown';

interface BenchSnapshotRow {
  id: string;
  readingId: string;
}

const EMPTY_PREFS: AgentListPreferences = {
  pinsSpaces: [],
  pinsSessions: [],
  mutesSpaces: [],
  mutesSessions: [],
  mutesAllowed: []
};

// Generous hang-guard ceilings (safe across slow emulators) paired with deterministic behavioral invariants.
const PROJECTION_HANG_GUARD_MS: number = 10000;
const SORT_500_HANG_GUARD_MS: number = 15000;
const REDUCER_500_HANG_GUARD_MS: number = 15000;
const MARKDOWN_500_HANG_GUARD_MS: number = 20000;
const ROW_CACHE_HANG_GUARD_MS: number = 10000;

function logBench(label: string, detail: string): void {
  console.info('[PerformanceAndLeaks] ' + label + ': ' + detail);
}

function canonicalJson(value: Object | null | undefined): string {
  if (value === null) return 'null';
  if (value === undefined) return 'undefined';
  const kind = typeof value;
  if (kind === 'string' || kind === 'number' || kind === 'boolean') {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    const arr = value as Object[];
    const parts: string[] = [];
    for (let i = 0; i < arr.length; i++) {
      parts.push(canonicalJson(arr[i]));
    }
    return '[' + parts.join(',') + ']';
  }
  const rec = value as Record<string, Object | null | undefined>;
  const keys = Object.keys(rec).sort();
  const pairs: string[] = [];
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    if (rec[k] !== undefined) {
      pairs.push(JSON.stringify(k) + ':' + canonicalJson(rec[k]));
    }
  }
  return '{' + pairs.join(',') + '}';
}

function syntheticAgentInput(count: number, quick: string): AgentListInput {
  const rows: AgentListRow[] = [];
  const machines: Record<string, Object>[] = [
    { 'id': 'machine-a', 'name': 'Workstation A', 'online': true },
    { 'id': 'machine-b', 'name': 'Workstation B', 'online': true }
  ];
  for (let i = 0; i < count; i++) {
    const id = 'sess-' + String(i);
    const machineId = i % 2 === 0 ? 'machine-a' : 'machine-b';
    const state = i % 10 === 0 ? 'needs_you' : i % 3 === 0 ? 'working' : i % 5 === 0 ? 'unread' : 'idle';
    const pane = i % 4 === 0 ? 'botmux:p' + String(i) : 'herdr:p' + String(i);
    const minute = String(i % 60).padStart(2, '0');
    const hour = String(Math.floor(i / 60) % 24).padStart(2, '0');
    const raw: Record<string, Object> = {
      'session_id': id,
      'machine_id': machineId,
      'title': 'Synthetic Agent Task #' + String(i),
      'cwd': '/workspace/project-' + String(i % 8),
      'state': state,
      'pane_id': pane,
      'updated_at': '2026-06-01T' + hour + ':' + minute + ':00Z'
    };
    rows.push({
      id: machineId + '/' + id,
      raw: raw,
      source: ResourceRow.from(raw, 'session')
    });
  }
  return {
    rows: rows,
    includeSourceFilters: true,
    history: false,
    grouping: 'state',
    quick: quick,
    machineFilter: '',
    query: '',
    reading: false,
    kept: [],
    machines: machines,
    coreSettings: { 'include_filter_counts': true },
    preferencesFor: (_row: AgentListRow): AgentListPreferences => EMPTY_PREFS,
    machineIdentity: (row: AgentListRow): string => String(row.raw['machine_id'] || ''),
    machineName: (row: AgentListRow): string => row.raw['machine_id'] === 'machine-a' ? 'Workstation A' : 'Workstation B'
  };
}

function syntheticRichMarkdown(index: number): string {
  return [
    '## Benchmark Turn ' + String(index),
    '',
    'This turn validates **incremental** chunking, `inline_code`, and [reference](https://example.test/item/' + String(index) + ').',
    '',
    '| Metric | Value | Status |',
    '| --- | --- | --- |',
    '| Throughput | ' + String(index * 12) + ' ops/s | OK |',
    '',
    '```ts',
    'export function compute_' + String(index) + '(x: number): number {',
    '  return x * 2 + ' + String(index) + ';',
    '}',
    '```',
    '',
    'Trailing active paragraph for turn ' + String(index) + '.'
  ].join('\n');
}

function buildSyntheticTranscript(count: number): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  for (let i = 0; i < count; i++) {
    const isUser = i % 2 === 0;
    const item: TranscriptItem = {
      id: String(i + 1) + '#0',
      seq: i + 1,
      role: isUser ? 'user' : 'assistant',
      kind: 'text',
      text: isUser ? 'Synthetic prompt #' + String(i) : syntheticRichMarkdown(i),
      ts: '2026-06-01T00:00:00Z'
    };
    items.push(item);
  }
  return items;
}

function readVmHeapUsedKb(): number {
  try {
    const info = hidebug.getAppVMMemoryInfo();
    return Number(info.heapUsed);
  } catch (_) {
    return -1;
  }
}

export default function performanceAndLeaksTests(): void {
  describe('PerformanceAndLeaks', (): void => {
    it('verifies_native_rustcore_projection_parity_and_500_item_sort_latency', 0, (): void => {
      const exportsFound = registerNativeCoreProjections();
      expect(exportsFound.length >= 10).assertTrue();
      expect(nativeCoreExportNames().includes('coreProjectSort')).assertTrue();

      const sampleStream = '## Title\n\nParagraph one.\n\n```ts\nconst a = 1;\n\nconst b = 2;\n```\n\nTail';
      const sampleRepair = '```ts\nconst pending = 1';
      const samplePlainFence = 'Intro\n```mermaid\ngraph TD';
      const answerInput: QuestionAnswerInput = {
        interaction: {
          kind: 'question',
          questions: [
            {
              question: 'Choose format?',
              multi_select: false,
              options: [{ label: 'Compact (Recommended)' }, { label: 'Full' }]
            }
          ]
        },
        operation: {
          action: 'pick_option',
          page: 0,
          picks: {},
          other: {},
          sending: false,
          option_index: 0
        }
      };
      const setupA: CoreRecentSetupRecord = {
        machine: 'mac-a',
        cwd: '/work/app',
        launcher: 'claude',
        model: 'opus',
        agent_type: 'claude',
        mode: 'plan',
        effort: 'high',
        at: '2026-06-01T01:00:00Z'
      };
      const machines: CoreRecentMachineRecord[] = [{ id: 'mac-a', online: true }];
      const turnItems: TranscriptItem[] = [
        { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Inspect screenshot', ts: '2026-06-01T00:00:00Z' },
        {
          id: '2#0',
          seq: 2,
          role: 'assistant',
          kind: 'tool_use',
          tool_use_id: 'call-img',
          tool_name: 'Read',
          tool_input: { file_path: '/work/shot.png' },
          ts: '2026-06-01T00:00:01Z'
        },
        {
          id: '3#0',
          seq: 3,
          role: 'user',
          kind: 'tool_result',
          tool_use_id: 'call-img',
          text: 'ok',
          ts: '2026-06-01T00:00:02Z'
        },
        { id: '4#0', seq: 4, role: 'assistant', kind: 'text', text: 'Looks good.', ts: '2026-06-01T00:00:03Z' }
      ];

      // Measure native Rust projections
      const nativeStart = Date.now();
      const nativeChunks = splitStreamChunksRaw(sampleStream);
      const nativeRepair = repairStreamingMarkdown(sampleRepair);
      const nativePlain = plainOpenFenceMarkdown(samplePlainFence, ['mermaid', 'math']);
      const nativeDisplay = displayAnswerOption('Compact (Recommended)');
      const nativeTitle = recommendedOptionTitle('Compact (Recommended)');
      const nativeAnswer = projectQuestionAnswer(answerInput);
      const nativeRecentOpen = recordRecentConversation(['s:m1/a'], 's:m2/b');
      const nativeRecentShown = selectShownRecentConversations(['s:m2/b', 's:m1/a'], 's:m2/b', ['s:m2/b', 's:m1/a'], 5);
      const nativeSetupAfter = recordRecentSetupCore([], setupA);
      const nativeSetupCards = selectRecentSetupCardsCore(nativeSetupAfter, machines);
      const nativeSetupModel = lookupRecentSetupModelCore(nativeSetupAfter, 'mac-a', 'claude');
      const nativeTurns = projectCoreTurns(turnItems);
      const nativeViewed = projectViewedImagesLine(turnItems);
      const nativeTaskIndex = projectCoreTaskIndex(turnItems);
      const nativeProjectionElapsedMs = Date.now() - nativeStart;
      logBench('native_projections', 'elapsedMs=' + String(nativeProjectionElapsedMs));

      // Measure pure-TS fallback parity
      resetNativeCoreProjections();
      const tsStart = Date.now();
      const tsChunks = splitStreamChunksRaw(sampleStream);
      const tsRepair = repairStreamingMarkdown(sampleRepair);
      const tsPlain = plainOpenFenceMarkdown(samplePlainFence, ['mermaid', 'math']);
      const tsDisplay = displayAnswerOption('Compact (Recommended)');
      const tsAnswer = projectQuestionAnswer(answerInput);
      const tsRecentOpen = recordRecentConversation(['s:m1/a'], 's:m2/b');
      const tsRecentShown = selectShownRecentConversations(['s:m2/b', 's:m1/a'], 's:m2/b', ['s:m2/b', 's:m1/a'], 5);
      const tsSetupAfter = recordRecentSetupCore([], setupA);
      const tsSetupCards = selectRecentSetupCardsCore(tsSetupAfter, machines);
      const tsSetupModel = lookupRecentSetupModelCore(tsSetupAfter, 'mac-a', 'claude');
      const tsTurns = projectCoreTurns(turnItems);
      const tsViewed = projectViewedImagesLine(turnItems);
      const tsTaskIndex = projectCoreTaskIndex(turnItems);
      const tsProjectionElapsedMs = Date.now() - tsStart;
      logBench('ts_fallback_projections', 'elapsedMs=' + String(tsProjectionElapsedMs));

      // Re-enable native hooks after parity capture
      registerNativeCoreProjections();

      expect(canonicalJson(nativeChunks)).assertEqual(canonicalJson(tsChunks));
      expect(canonicalJson(nativeRepair)).assertEqual(canonicalJson(tsRepair));
      expect(nativePlain).assertEqual(tsPlain);
      expect(canonicalJson(nativeDisplay)).assertEqual(canonicalJson(tsDisplay));
      expect(nativeTitle).assertEqual('Compact');
      expect(canonicalJson(nativeAnswer)).assertEqual(canonicalJson(tsAnswer));
      expect(canonicalJson(nativeRecentOpen)).assertEqual(canonicalJson(tsRecentOpen));
      expect(canonicalJson(nativeRecentShown)).assertEqual(canonicalJson(tsRecentShown));
      expect(canonicalJson(nativeSetupAfter)).assertEqual(canonicalJson(tsSetupAfter));
      expect(canonicalJson(nativeSetupCards)).assertEqual(canonicalJson(tsSetupCards));
      expect(nativeSetupModel).assertEqual(tsSetupModel);
      expect(canonicalJson(nativeTurns)).assertEqual(canonicalJson(tsTurns));
      expect(canonicalJson(nativeViewed)).assertEqual(canonicalJson(tsViewed));
      expect(canonicalJson(nativeTaskIndex)).assertEqual(canonicalJson(tsTaskIndex));
      expect(nativeProjectionElapsedMs < PROJECTION_HANG_GUARD_MS).assertTrue();

      // 500-item synthetic workload benchmark for coreProjectSort & CoreAgentListAdapter caching
      const adapter = new CoreAgentListAdapter();
      try {
        const inputAll = syntheticAgentInput(500, 'all');
        const coldStart = Date.now();
        const firstProj = adapter.project(inputAll);
        const coldSortMs = Date.now() - coldStart;
        const statsAfterCold = adapter.cacheStats();
        logBench('sort_500_cold', 'elapsedMs=' + String(coldSortMs) + ' misses=' + String(statsAfterCold.misses));
        expect(firstProj.filtered !== undefined && firstProj.filtered.length === 500).assertTrue();
        expect(statsAfterCold.misses).assertEqual(1);
        expect(statsAfterCold.hits).assertEqual(0);
        expect(coldSortMs < SORT_500_HANG_GUARD_MS).assertTrue();

        // Separate warm cache-hit benchmark: must hit content-digest LRU with zero new misses
        const warmStart = Date.now();
        const secondProj = adapter.project(inputAll);
        const warmHitMs = Date.now() - warmStart;
        const statsAfterWarm = adapter.cacheStats();
        logBench('sort_500_warm_hit', 'elapsedMs=' + String(warmHitMs) + ' hits=' + String(statsAfterWarm.hits) + ' misses=' + String(statsAfterWarm.misses));
        expect(secondProj.groups.length).assertEqual(firstProj.groups.length);
        expect(statsAfterWarm.hits).assertEqual(statsAfterCold.hits + 1);
        expect(statsAfterWarm.misses).assertEqual(statsAfterCold.misses);
        expect(warmHitMs < SORT_500_HANG_GUARD_MS).assertTrue();

        // Separate secondary filter benchmark: reuses cached base inventory (hit) + internal serialized fragments
        const inputTerm: AgentListInput = {
          rows: inputAll.rows,
          includeSourceFilters: inputAll.includeSourceFilters,
          history: inputAll.history,
          grouping: inputAll.grouping,
          quick: 'terminal',
          machineFilter: inputAll.machineFilter,
          query: inputAll.query,
          reading: inputAll.reading,
          kept: inputAll.kept,
          machines: inputAll.machines,
          coreSettings: inputAll.coreSettings,
          preferencesFor: inputAll.preferencesFor,
          machineIdentity: inputAll.machineIdentity,
          machineName: inputAll.machineName
        };
        const filterStart = Date.now();
        const termProj = adapter.project(inputTerm);
        const filterSortMs = Date.now() - filterStart;
        const statsAfterFilter = adapter.cacheStats();
        logBench(
          'sort_500_secondary_filter',
          'elapsedMs=' + String(filterSortMs) +
            ' hits=' + String(statsAfterFilter.hits) +
            ' misses=' + String(statsAfterFilter.misses) +
            ' internalReuses=' + String(statsAfterFilter.internalPassReuses)
        );
        expect(termProj.filtered !== undefined && termProj.filtered.length > 0).assertTrue();
        expect(statsAfterFilter.hits).assertEqual(statsAfterWarm.hits + 1);
        expect(statsAfterFilter.misses).assertEqual(statsAfterWarm.misses + 1);
        expect(statsAfterFilter.internalPassReuses >= 1).assertTrue();
        expect(filterSortMs < SORT_500_HANG_GUARD_MS).assertTrue();
        expect(typeof native.coreProjectSort).assertEqual('function');
      } finally {
        adapter.dispose();
        clearAgentListSortCaches();
        clearNativeCoreCaches();
      }
    });

    it('meets_latency_budget_for_500_message_markdown_reducer_chunking_and_row_cache', 0, (): void => {
      registerNativeCoreProjections();
      const items = buildSyntheticTranscript(500);
      const reducer = new TranscriptReducer();

      const reduceStart = Date.now();
      reducer.apply({ items: items, history: 'bench-h1', toSeq: 500, backlog: true, hasMore: false });
      const firstItems = reducer.items;
      const secondItems = reducer.items;
      const reduceElapsedMs = Date.now() - reduceStart;
      logBench('reducer_500', 'elapsedMs=' + String(reduceElapsedMs) + ' items=' + String(firstItems.length));

      expect(firstItems.length).assertEqual(500);
      expect(firstItems === secondItems).assertTrue();
      expect(reduceElapsedMs < REDUCER_500_HANG_GUARD_MS).assertTrue();

      // Stream chunking + incremental cache over 500 messages + streaming tail delta check
      const mdStart = Date.now();
      const cache = new IncrementalMarkdownCache();
      let totalBlocks = 0;
      for (let i = 0; i < firstItems.length; i++) {
        const body = firstItems[i].text || '';
        const split = splitStreamChunks(body);
        if (i === firstItems.length - 1) {
          const blocks = cache.update(body, true);
          const parsesBeforeDelta = cache.parseCount;
          const updatedBlocks = cache.update(body + ' extra', true);
          expect(cache.parseCount).assertEqual(parsesBeforeDelta + 1);
          totalBlocks += updatedBlocks.length;
          expect(blocks.length > 0).assertTrue();
        } else {
          totalBlocks += split.done.length + (split.tail ? 1 : 0);
        }
      }
      const mdElapsedMs = Date.now() - mdStart;
      logBench('markdown_500', 'elapsedMs=' + String(mdElapsedMs) + ' blocks=' + String(totalBlocks));
      expect(totalBlocks >= 500).assertTrue();
      expect(mdElapsedMs < MARKDOWN_500_HANG_GUARD_MS).assertTrue();

      // ResourceRow.readData() cached parse benchmark (500 rows x 10 reads)
      const rows: ResourceRow[] = [];
      for (let i = 0; i < 500; i++) {
        rows.push(ResourceRow.from({
          'id': 'row-' + String(i),
          'title': 'Row ' + String(i),
          'state': i % 2 === 0 ? 'working' : 'idle',
          'updated_at': '2026-06-01T00:00:00Z'
        }, 'session'));
      }
      const rowStart = Date.now();
      let workingCount = 0;
      for (let pass = 0; pass < 10; pass++) {
        for (let i = 0; i < rows.length; i++) {
          if (rows[i].readData()['state'] === 'working') workingCount++;
        }
      }
      const rowElapsedMs = Date.now() - rowStart;
      logBench('resource_row_cache_5000_reads', 'elapsedMs=' + String(rowElapsedMs) + ' working=' + String(workingCount));
      expect(workingCount).assertEqual(2500);
      expect(rowElapsedMs < ROW_CACHE_HANG_GUARD_MS).assertTrue();
    });

    it('verifies_bounded_heap_and_zero_retained_listeners_across_dispose_cycles', 0, async (): Promise<void> => {
      let watcherEnabled = false;
      try {
        jsLeakWatcher.enable(true);
        watcherEnabled = true;
      } catch (_) {}

      const baselineAdapters = activeAgentListAdapterCount();
      const heapBeforeKb = readVmHeapUsedKb();
      const endpoint = new EndpointConfig('https://127.0.0.1:8443', 'bench-hub', 'synthetic-token', '');
      const local = new LocalStore('perf_bench_ephemeral.db');

      try {
        const cycles = 20;
        const cycleStart = Date.now();
        for (let cycle = 0; cycle < cycles; cycle++) {
          const adapter = new CoreAgentListAdapter();
          const optimizer = new NativeMemoryOptimizer({
            canUseCapability: (): boolean => true,
            evictFilePages: async (): Promise<void> => {},
            evictModuleFilePages: async (): Promise<void> => {}
          });
          const unsub = optimizer.addTrimListener((_level: number): void => {
            adapter.clearCache();
          });
          const repo = new HubRepository(endpoint);
          const row = ResourceRow.from({ 'id': 'cycle-' + String(cycle), 'machine_id': 'm1', 'session_id': 's' + String(cycle) }, 'session');
          const transcript = new TranscriptModel(
            row,
            repo,
            local,
            'bench:' + String(cycle),
            (): void => {},
            (): void => {},
            (): void => {},
            (): void => {},
            false
          );
          if (watcherEnabled) {
            try {
              jsLeakWatcher.watch(adapter, 'CoreAgentListAdapter#' + String(cycle));
              jsLeakWatcher.watch(optimizer, 'NativeMemoryOptimizer#' + String(cycle));
              jsLeakWatcher.watch(transcript, 'TranscriptModel#' + String(cycle));
            } catch (_) {}
          }
          optimizer.handleMemoryLevel(2);
          expect(optimizer.listenerCount).assertEqual(1);
          unsub();
          expect(optimizer.listenerCount).assertEqual(0);
          optimizer.dispose();
          adapter.dispose();
          await transcript.close();
        }

        const cycleElapsedMs = Date.now() - cycleStart;
        expect(activeAgentListAdapterCount()).assertEqual(baselineAdapters);
        if (watcherEnabled) {
          try {
            const report = jsLeakWatcher.check();
            expect(typeof report).assertEqual('string');
          } catch (_) {}
        }
        const heapAfterKb = readVmHeapUsedKb();
        logBench(
          'dispose_cycles_20',
          'elapsedMs=' + String(cycleElapsedMs) +
            ' heapBeforeKb=' + String(heapBeforeKb) +
            ' heapAfterKb=' + String(heapAfterKb)
        );
        if (heapBeforeKb > 0 && heapAfterKb > 0) {
          // Allow generous runtime jitter while catching unbounded linear heap growth (> 64 MiB).
          expect(heapAfterKb - heapBeforeKb < 65536).assertTrue();
        }
      } finally {
        if (watcherEnabled) {
          try { jsLeakWatcher.enable(false); } catch (_) {}
        }
        clearAgentListSortCaches();
        clearNativeCoreCaches();
      }
    });

    it('verifies_linear_snapshot_index_caches_and_bounded_chat_trace_recorder', 0, (): void => {
      const count = 2000;
      const rows: BenchSnapshotRow[] = [];
      const blocked: string[] = [];
      for (let i = 0; i < count; i++) {
        const key = 'row-' + String(i);
        rows.push({ id: key, readingId: key });
        if (i % 4 === 0) blocked.push(key);
      }

      const indexCache = new SnapshotIndexCache<BenchSnapshotRow>();
      const positionCache = new TimelinePositionIndex();
      const setCache = new SnapshotStringSetCache();
      const keyOf = (row: BenchSnapshotRow): string => row.id;

      const startMs = Date.now();
      let hits = 0;
      let blockedHits = 0;
      for (let pass = 0; pass < 3; pass++) {
        const blockedSet = setCache.forArray(blocked);
        for (let i = 0; i < count; i++) {
          const probe = 'row-' + String((i * 37) % count);
          const item = indexCache.get(rows, probe, keyOf);
          const idx = positionCache.get(rows, 0, 'reading', probe);
          if (item && idx === (i * 37) % count) hits++;
          if (blockedSet.has(probe)) blockedHits++;
        }
      }
      const elapsedMs = Date.now() - startMs;
      logBench('snapshot_index_caches_6000_lookups', 'elapsedMs=' + String(elapsedMs) + ' hits=' + String(hits));
      expect(hits).assertEqual(count * 3);
      expect(blockedHits).assertEqual((count / 4) * 3);
      expect(elapsedMs < ROW_CACHE_HANG_GUARD_MS).assertTrue();

      const replacement: BenchSnapshotRow[] = rows.slice(1);
      expect(indexCache.has(replacement, 'row-0', keyOf)).assertFalse();
      expect(positionCache.get(replacement, 0, 'reading', 'row-1')).assertEqual(0);

      const recorder = new ChatTraceRecorder();
      recorder.setEnabled('chat-ring', true);
      recorder.noteLines('chat-noop', 7, false);
      expect(recorder.count('chat-noop')).assertEqual(0);
      for (let i = 0; i < CHAT_TRACE_CAPACITY + 25; i++) {
        recorder.noteLines('chat-ring', i, false, 1780000000000 + i * 10);
      }
      const traceLines = recorder.text('chat-ring', '{count} entries').split('\n');
      expect(recorder.count('chat-ring')).assertEqual(CHAT_TRACE_CAPACITY);
      expect(traceLines[1].endsWith('lines=25 running=0')).assertTrue();
      expect(traceLines[traceLines.length - 1].endsWith('lines=' + String(CHAT_TRACE_CAPACITY + 24) + ' running=0')).assertTrue();

      for (let c = 0; c < CHAT_TRACE_MAX_CHATS; c++) recorder.setEnabled('lru-' + String(c), true);
      expect(recorder.isEnabled('chat-ring')).assertFalse();
      recorder.noteHubErrorFrame('lru-0', 2, true);
      expect(recorder.count('lru-0')).assertEqual(1);
      recorder.setEnabled('lru-0', false);
      expect(recorder.text('lru-0', '{count} entries')).assertEqual('');
    });

    it('wave102_samples_the_main_vm_and_process_across_ability_lifecycle', 0, async (): Promise<void> => {
      const monitor = new HarmonyPerfMonitor();
      try {
        monitor.markAbilityCreate();
        monitor.markWindowStageCreate();
        monitor.onForeground();
        monitor.markFirstPaint();
        monitor.markInteractive();
        expect(monitor.snapshot().startup.cold?.kind).assertEqual('cold');
        expect(monitor.snapshot().startup.warmCount).assertEqual(0);
        monitor.onBackground();
        monitor.onForeground();
        const sample = await monitor.sampleMemoryNow();
        expect(sample !== undefined).assertTrue();
        if (sample) {
          expect(sample.vmHeapUsedKb > 0).assertTrue();
          expect(sample.vmHeapTotalKb >= sample.vmHeapUsedKb).assertTrue();
          expect(sample.nativeHeapKb > 0).assertTrue();
          expect(sample.rssKb > 0).assertTrue();
          expect((sample.pssKb ?? 0) > 0).assertTrue();
          expect(monitor.snapshot().memory.peakVmHeapUsedKb >= sample.vmHeapUsedKb).assertTrue();
        }
      } finally {
        monitor.dispose();
      }
      expect(monitor.activeHandleCount).assertEqual(0);
    });

    it('wave102_releases_frame_watcher_timer_and_trim_subscriptions_on_every_cycle', 0, (): void => {
      let frameHandles = 0;
      let watchers = 0;
      let used = 500;
      const optimizer = new NativeMemoryOptimizer({ canUseCapability: (): boolean => false });
      const backend: PerfMonitorBackend = {
        nowMs: (): number => Date.now(),
        readMemory: (atMs: number): MemorySample => {
          return { atMs, rssKb: 0, vmHeapUsedKb: used, vmHeapTotalKb: 1000, nativeHeapKb: 0 };
        },
        startFrames: (frame: (timestampNs: number, targetTimestampNs?: number) => void): () => void => {
          frameHandles++;
          frame(1e9);
          return (): void => { frameHandles--; };
        },
        watchEvents: (_listener: (freezes: number, janks: number, overlimits: number) => void): () => void => {
          watchers++;
          return (): void => { watchers--; };
        }
      };
      const monitor = new HarmonyPerfMonitor(backend, optimizer);
      try {
        for (let i = 0; i < 20; i++) {
          monitor.markAbilityCreate();
          monitor.markAbilityCreate();
          monitor.markWindowStageCreate();
          monitor.markFirstPaint();
          monitor.markInteractive();
          monitor.onForeground();
          monitor.onForeground();
          expect(frameHandles).assertEqual(1);
          expect(watchers).assertEqual(1);
          expect(optimizer.reportListenerCount).assertEqual(1);
          expect(monitor.activeHandleCount).assertEqual(4);
          monitor.onBackground();
          expect(frameHandles).assertEqual(0);
          expect(monitor.activeHandleCount).assertEqual(2);
          monitor.onForeground();
          expect(monitor.snapshot().startup.warmCount).assertEqual(0);
          used = 500;
          monitor.onMemoryLevel(1);
          used = 400;
          optimizer.handleMemoryLevel(1);
          expect(monitor.snapshot().memory.lastTrim?.reclaimedVmKb).assertEqual(100);
          monitor.dispose();
          monitor.dispose();
          expect(frameHandles).assertEqual(0);
          expect(watchers).assertEqual(0);
          expect(optimizer.reportListenerCount).assertEqual(0);
          expect(monitor.activeHandleCount).assertEqual(0);
        }
      } finally {
        monitor.dispose();
        optimizer.dispose();
      }
    });

    it('wave78_runtime_memory_budget_and_caches', 0, () => {
      const modPlan = planMemoryTrim(0, 2, true);
      const critPlan = planMemoryTrim(2, 3, false);
      expect(modPlan.tier).assertEqual('moderate');
      expect(critPlan.tier).assertEqual('critical');
      expect(critPlan.renderCacheTargetBytes).assertEqual(0);
      expect(resolveListCachedCount('transcript', 1, 'normal')).assertLargerOrEqual(resolveListCachedCount('transcript', 3, 'normal'));
      expect(resolveListCachedCount('transcript', 3, 'critical')).assertEqual(1);

      const evicted: string[] = [];
      const lru = new BoundedLruMap<string, number>(2, (key: string, _val: number): void => {
        evicted.push(key);
        if (key === 'a') {
          lru.set(key, 100);
        }
      });
      lru.set('a', 1);
      lru.set('b', 2);
      lru.set('c', 3);
      expect(lru.size <= 2).assertTrue();
      expect(evicted.indexOf('a') >= 0).assertTrue();

      const replaceMap = new BoundedLruMap<string, number>(4);
      replaceMap.set('k1', 1);
      replaceMap.set('k2', 2);
      const pruned = replaceMap.pruneWhere((value: number, key: string): boolean => {
        if (key === 'k2') {
          replaceMap.set('k1', 999);
        }
        return value < 10;
      });
      expect(pruned).assertEqual(1);
      expect(replaceMap.get('k1')).assertEqual(999);
      expect(replaceMap.has('k2')).assertFalse();

      const renderCache = new MarkdownRenderMemoryCache(300, 4);
      const okRes = renderCache.storeSuccessChecked({ key: '', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 120 });
      expect(okRes.admitted).assertTrue();
      const nanRes = renderCache.storeSuccessChecked({ key: 'bad', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: Number.NaN });
      expect(nanRes.admitted).assertFalse();
      const bigRes = renderCache.storeSuccessChecked({ key: 'big', kind: 'mermaid', widthVp: 1, heightVp: 1, byteCost: 301 });
      expect(bigRes.admitted).assertFalse();
      expect(renderCache.trimToBytes(0).indexOf('') >= 0).assertTrue();
      expect(renderCache.byteSize()).assertEqual(0);

      const mdCache = new ConversationMarkdownCache();
      mdCache.parse('keep', false);
      let atLimit = '';
      for (let i = 0; i < 128 * 1024; i++) atLimit += 'x';
      const blocks = mdCache.parse(atLimit, true);
      expect(blocks.length >= 1).assertTrue();
      expect(mdCache.entryCount()).assertEqual(1);
    });
  });
}
