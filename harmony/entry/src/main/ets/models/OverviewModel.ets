import { common } from '@kit.AbilityKit';
import { ClientModel } from './ClientModel';
import { Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import { NativeCalendarEvents } from '../platform/NativeCalendarEvents';
import { nativeLiveView } from '../platform/NativeLiveView';
import { projectOverviewMeetingsForLiveView } from '../core/FleetLiveState';
import { parseActiveRecordingsNow } from '../core/SupervisionFleet';
import { parseUsageHoursResponse } from '../core/TokenUsage';
import type { UsageHoursResponse } from '../core/TokenUsage';
import {
  parseMetricsMachines,
  parseResourcesQuotaAccounts
} from '../core/ResourcesCore';
import type {
  ResourcesFleetMachineInput,
  ResourcesQuotaAccountInput
} from '../core/ResourcesCore';
import {
  aggregateFleetCpuTrend,
  buildFallbackKnowledgeSummary,
  buildOverviewComputersSummary,
  buildOverviewNeedsYouItems,
  buildOverviewScheduleAndCalendar,
  buildOverviewTokensSummary,
  countOpenOverviewTodos,
  createDemoOverviewSnapshot,
  greetingPeriodForHour,
  isOverviewEndpointUnsupportedStatus,
  normalizeCpuTrendSamples,
  parseAttentionMetricsResponse,
  parseKBStatsResponse,
  parseOverviewDigestResponse,
  parseOverviewInteractionsList,
  parseOverviewRoutinesList,
  parseOverviewTodosList
} from '../core/OverviewCore';
import type {
  FleetCpuTrendSeries,
  OverviewAttentionMetricsData,
  OverviewCalendarSummary,
  OverviewComputersTileSummary,
  OverviewDigestData,
  OverviewGreetingPeriod,
  OverviewKnowledgeSummary,
  OverviewNeedsYouItem,
  OverviewRawInteraction,
  OverviewRawMeeting,
  OverviewRawRoutine,
  OverviewRawTodo,
  OverviewTokensTileSummary
} from '../core/OverviewCore';

const KB_FALLBACK_KINDS: readonly string[] = ['projects', 'topics', 'docs', 'meetings', 'people', 'events', 'recordings'];

interface OwnedMachineRef {
  readonly machine: ResourcesFleetMachineInput;
  readonly owner: ClientModel;
  readonly scope: string;
  readonly gen: number;
}

@ObservedV2
export class OverviewModel {
  @Trace loading: boolean = false;
  @Trace greetingPeriod: OverviewGreetingPeriod = greetingPeriodForHour(new Date().getHours());
  @Trace openTodosCount: number = 0;
  @Trace recentNotificationsCount: number = 0;
  @Trace computers: OverviewComputersTileSummary = buildOverviewComputersSummary([]);
  @Trace tokens: OverviewTokensTileSummary = buildOverviewTokensSummary(null, this.computers.fleet, []);
  @Trace knowledge: OverviewKnowledgeSummary | null = null;
  @Trace knowledgeLoaded: boolean = false;
  @Trace knowledgeError: boolean = false;
  @Trace calendar: OverviewCalendarSummary = buildOverviewScheduleAndCalendar([], [], []);
  @Trace needsYou: OverviewNeedsYouItem[] = [];
  @Trace digest: OverviewDigestData | null = null;
  @Trace attention: OverviewAttentionMetricsData | null = null;
  @Trace lastLoadedMs: number = 0;

  private loadRevision: number = 0;
  private loadedScope: string = '';

  reset(): void {
    this.loadRevision++;
    this.loadedScope = '';
    this.loading = false;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());
    this.openTodosCount = 0;
    this.recentNotificationsCount = 0;
    this.computers = buildOverviewComputersSummary([]);
    this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
    this.knowledge = null;
    this.knowledgeLoaded = false;
    this.knowledgeError = false;
    this.calendar = buildOverviewScheduleAndCalendar([], [], []);
    this.needsYou = [];
    this.digest = null;
    this.attention = null;
    this.lastLoadedMs = 0;
  }

  private cachedTodosFromClient(client: ClientModel): OverviewRawTodo[] {
    const out: OverviewRawTodo[] = [];
    for (const row of client.todos) {
      if (!row.id || !row.title) continue;
      const d = row.data();
      const status = (row.state || Wire.text(d, 'status', 'open')).trim().toLowerCase();
      const dueStr = Wire.text(d, 'due_at', Wire.text(d, 'due_date'));
      const dueParsed = dueStr ? Date.parse(dueStr) : Number.NaN;
      out.push({
        id: row.id,
        title: row.title,
        subtitle: row.detail || Wire.text(d, 'summary'),
        status,
        needsYou: Wire.bool(d, 'needs_you') || status === 'waiting_user' || status === 'pending_review',
        dueAtMs: Number.isFinite(dueParsed) ? dueParsed : null,
        allDay: Wire.bool(d, 'all_day') || (/^\d{4}-\d{2}-\d{2}$/.test(dueStr.trim()) && !Wire.has(d, 'due_at')),
        updatedAtMs: 0,
        urgent: Wire.bool(d, 'urgent') || Wire.text(d, 'priority') === 'high'
      });
    }
    return out;
  }

  private cachedInteractionsFromClient(client: ClientModel): OverviewRawInteraction[] {
    const out: OverviewRawInteraction[] = [];
    for (const dec of client.pendingDecisions) {
      if (!dec.id) continue;
      const rawObj = Wire.parse(dec.raw);
      out.push({
        id: dec.id,
        title: dec.prompt || Wire.text(rawObj, 'title') || Wire.text(rawObj, 'tool') || dec.kind,
        subtitle: dec.machine || '',
        kind: dec.kind || 'decision',
        status: dec.status || 'open',
        machineId: dec.machine || '',
        sessionId: dec.session || '',
        urgent: dec.kind === 'approval' || dec.kind === 'permission' || Wire.bool(rawObj, 'blocking'),
        displayOnly: false,
        updatedAtMs: 0
      });
    }
    return out;
  }

  private async readSystemMeetings(hostContext: common.Context | undefined): Promise<OverviewRawMeeting[]> {
    if (!hostContext || !NativeCalendarEvents.hasReadPermission()) return [];
    try {
      const start = new Date();
      start.setHours(0, 0, 0, 0);
      const end = new Date(start.getTime());
      end.setHours(23, 59, 59, 999);
      const events = await NativeCalendarEvents.readEvents(hostContext, start.getTime(), end.getTime());
      const out: OverviewRawMeeting[] = [];
      for (const ev of events) {
        if (!ev.title) continue;
        out.push({
          id: ev.id,
          title: ev.title,
          location: ev.calendarName,
          startMs: ev.startMs,
          endMs: ev.endMs,
          allDay: ev.allDay
        });
      }
      return out;
    } catch (_) {
      return [];
    }
  }

  private cachedMachinesFromClient(client: ClientModel): ResourcesFleetMachineInput[] {
    const rows = client.directoryReady && client.directoryMachines.length > 0
      ? client.directoryMachines
      : client.machines;
    const out: ResourcesFleetMachineInput[] = [];
    for (const row of rows) {
      if (!row.id) continue;
      const d = row.data();
      out.push({
        id: row.id,
        name: row.title || row.id,
        online: Wire.has(d, 'online') ? Wire.bool(d, 'online') : row.state !== 'offline',
        cpuPercent: Math.max(0, Math.min(100, Wire.number(d, 'cpu_percent', 0))),
        cores: Math.max(1, Wire.number(d, 'cores', 1)),
        memoryUsedBytes: Math.max(0, Wire.number(d, 'memory_used', 0)),
        memoryTotalBytes: Math.max(0, Wire.number(d, 'memory_total', 0)),
        memoryPercent: Math.max(0, Math.min(100, Wire.number(d, 'memory_percent', 0))),
        todayTokens: Math.max(0, Wire.number(d, 'today_tokens', 0)),
        platform: Wire.text(d, 'platform')
      });
    }
    return out;
  }

  private extractHttpStatus(err: Object): number {
    if (err instanceof HttpFailure) return err.status;
    const rec = err as Record<string, Object>;
    return typeof rec['status'] === 'number' ? (rec['status'] as number) : 0;
  }

  /**
   * Read-only Morning Overview refresh. Strictly issues `GET` calls only.
   */
  async refresh(client: ClientModel, force: boolean = false, hostContext?: common.Context): Promise<void> {
    const scope = client.scope();
    const generation = client.connectionGeneration();
    if (this.loadedScope && this.loadedScope !== scope) {
      this.reset();
    }
    this.loadedScope = scope;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());

    if (client.demo) {
      const demo = createDemoOverviewSnapshot();
      this.openTodosCount = demo.openTodosCount;
      this.computers = demo.computers;
      this.tokens = demo.tokens;
      this.knowledge = demo.knowledge;
      this.knowledgeLoaded = true;
      this.knowledgeError = false;
      this.calendar = demo.calendar;
      this.needsYou = demo.needsYou;
      this.digest = demo.digest;
      this.attention = demo.attention;
      this.recentNotificationsCount = 2;
      this.loading = false;
      this.lastLoadedMs = Date.now();
      return;
    }

    // Populate immediately from client caches so UI feels instantaneous while live GETs run.
    const cachedTodos = this.cachedTodosFromClient(client);
    const cachedMachines = this.cachedMachinesFromClient(client);
    const cachedInteractions = this.cachedInteractionsFromClient(client);
    if (cachedMachines.length > 0 && this.computers.fleet.totalCount === 0) {
      this.computers = buildOverviewComputersSummary(cachedMachines);
      if (this.tokens.today.source === 'none') {
        this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
      }
    }
    if (cachedTodos.length > 0 && this.lastLoadedMs === 0) {
      this.openTodosCount = countOpenOverviewTodos(cachedTodos);
      this.needsYou = buildOverviewNeedsYouItems(cachedInteractions, cachedTodos);
      this.calendar = buildOverviewScheduleAndCalendar([], cachedTodos, []);
    }

    if (!client.connected) {
      this.loading = false;
      return;
    }
    if (!force && this.loading) return;

    const rev = ++this.loadRevision;
    const meetingRevision = nativeLiveView.reserveMeetingRevision();
    this.loading = true;
    const stillCurrent = (): boolean => this.loadRevision === rev && client.owns(generation, scope);
    const requestWidgetScope = typeof client.currentWidgetOwnerScope === 'function'
      ? client.currentWidgetOwnerScope()
      : `${client.profile?.id || ''}\0${client.profile?.manager || ''}\0${client.demo ? '1' : '0'}`;
    const requestWidgetEpoch: number = typeof client.currentWidgetMeetingEpoch === 'function'
      ? client.currentWidgetMeetingEpoch()
      : 0;
    const owners = client.directoryOwners();
    const activeOwners = owners.length > 0 ? owners : [client];

    const ownedMachineRefs: OwnedMachineRef[] = [];
    let liveMachines: ResourcesFleetMachineInput[] = [];
    let metricsAnyOk = false;
    let cpuTrend: number[] = this.computers.cpuTrend.slice();
    let hoursResp: UsageHoursResponse | null = null;
    let hoursOk = false;
    let quotaAccounts: ResourcesQuotaAccountInput[] = [];
    let windowsOk = false;
    let liveTodos: OverviewRawTodo[] = cachedTodos;
    let todosOk = false;
    let liveInteractions: OverviewRawInteraction[] = cachedInteractions;
    let interactionsOk = false;
    let liveRoutines: OverviewRawRoutine[] = [];
    let routinesOk = false;
    let liveMeetings: OverviewRawMeeting[] = [];
    let meetingsLoaded = false;
    let nextKnowledge: OverviewKnowledgeSummary | null = this.knowledge;
    let nextKnowledgeLoaded = this.knowledgeLoaded;
    let nextKnowledgeError = false;
    let nextDigest: OverviewDigestData | null = null;
    let digestSettledOk = false;
    let nextAttention: OverviewAttentionMetricsData | null = null;
    let attentionSettledOk = false;
    let nextNotifCount = this.recentNotificationsCount;

    const fleetTask = (async (): Promise<void> => {
      const seen = new Set<string>();
      await Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
        if (!owner.connected) return;
        const oGen = owner.connectionGeneration();
        const oScope = owner.scope();
        try {
          const raw = await owner.repo().call('/api/v1/metrics', 'GET');
          if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
          metricsAnyOk = true;
          for (const m of parseMetricsMachines(raw)) {
            const key = oScope + ':' + m.id;
            if (!seen.has(key)) {
              seen.add(key);
              liveMachines.push(m);
              ownedMachineRefs.push({ machine: m, owner, scope: oScope, gen: oGen });
            }
          }
        } catch (_) {}
      }));
      if (!stillCurrent()) return;
      const onlineRefs = ownedMachineRefs.filter((ref: OwnedMachineRef) => ref.machine.online).slice(0, 6);
      const targetRefs = onlineRefs.length > 0 ? onlineRefs : ownedMachineRefs.slice(0, 4);
      if (targetRefs.length > 0) {
        const seriesList: FleetCpuTrendSeries[] = [];
        await Promise.allSettled(targetRefs.map(async (ref: OwnedMachineRef): Promise<void> => {
          if (!ref.owner.owns(ref.gen, ref.scope) || !stillCurrent()) return;
          try {
            const rawTrend = await ref.owner.repo().call(
              '/api/v1/machines/' + encodeURIComponent(ref.machine.id) + '/metrics?range=24h',
              'GET'
            );
            if (!ref.owner.owns(ref.gen, ref.scope) || !stillCurrent()) return;
            const samples = normalizeCpuTrendSamples(rawTrend, 24);
            if (samples.length > 0) {
              seriesList.push({ cores: ref.machine.cores, samples });
            }
          } catch (_) {}
        }));
        if (stillCurrent() && seriesList.length > 0) {
          cpuTrend = aggregateFleetCpuTrend(seriesList, 24);
        }
      }
    })();

    const hoursTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/usage/hours?days=1', 'GET');
        if (stillCurrent()) {
          hoursResp = parseUsageHoursResponse(raw);
          hoursOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          hoursOk = true;
        }
      }
    })();

    const windowsTask = Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
      if (!owner.connected) return;
      const oGen = owner.connectionGeneration();
      const oScope = owner.scope();
      try {
        const raw = await owner.repo().call('/api/v1/usage/windows', 'GET');
        if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
        for (const acc of parseResourcesQuotaAccounts(raw)) {
          quotaAccounts.push(acc);
        }
        windowsOk = true;
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          windowsOk = true;
        }
      }
    }));

    const kbTask = (async (): Promise<void> => {
      const featureAdvertised = client.features.length === 0 || client.features.includes('kb_stats');
      let tryFallback = !featureAdvertised;
      if (featureAdvertised) {
        try {
          const rawStats = await client.repo().call('/api/v1/kb/stats', 'GET');
          if (!stillCurrent()) return;
          nextKnowledge = parseKBStatsResponse(rawStats);
          nextKnowledgeLoaded = true;
          nextKnowledgeError = false;
          return;
        } catch (err) {
          const status = this.extractHttpStatus(err as Object);
          if (isOverviewEndpointUnsupportedStatus(status)) {
            tryFallback = true;
          }
        }
      }
      if (tryFallback) {
        const counts: Record<string, number> = {};
        let anySuccess = false;
        await Promise.allSettled(KB_FALLBACK_KINDS.map(async (kind: string): Promise<void> => {
          try {
            const rawList = await client.repo().call('/api/v1/kb/' + kind, 'GET');
            if (!stillCurrent()) return;
            const listObj = rawList as Record<string, Object>;
            const arr = Array.isArray(listObj['items'])
              ? (listObj['items'] as Object[])
              : Array.isArray(listObj[kind])
                ? (listObj[kind] as Object[])
                : [];
            counts[kind] = arr.length;
            anySuccess = true;
          } catch (_) {}
        }));
        if (!stillCurrent()) return;
        if (anySuccess) {
          nextKnowledge = buildFallbackKnowledgeSummary(counts);
          nextKnowledgeLoaded = true;
          nextKnowledgeError = false;
          return;
        }
      }
      if (!stillCurrent()) return;
      // Never remain stuck in permanent loading state if KB endpoints fail.
      nextKnowledgeLoaded = true;
      nextKnowledgeError = nextKnowledge === null;
    })();

    const todosTask = (async (): Promise<void> => {
      try {
        // H1 domain cutover: the Overview reads the canonical Core task list; the repository's
        // strict pre-handler fallback answers the wide /todos ledger once on an N-1 Hub. The
        // parser accepts {tasks}/{todos}/{items} and the Core phase vocabulary.
        const raw = await client.repo().call('/api/v1/tasks', 'GET');
        if (stillCurrent()) {
          liveTodos = parseOverviewTodosList(raw);
          todosOk = true;
        }
      } catch (_) {}
    })();

    const interactionsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/interactions', 'GET');
        if (stillCurrent()) {
          liveInteractions = parseOverviewInteractionsList(raw);
          interactionsOk = true;
        }
      } catch (_) {}
    })();

    const routinesTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/tasks', 'GET');
        if (stillCurrent()) {
          liveRoutines = parseOverviewRoutinesList(raw);
          routinesOk = true;
        }
      } catch (_) {}
    })();

    const calendarAndRecordingsTask = (async (): Promise<void> => {
      const meetings: OverviewRawMeeting[] = await this.readSystemMeetings(hostContext);
      let loaded = true;
      try {
        const rawRec = await client.repo().call('/api/v1/recordings?now=1', 'GET');
        if (stillCurrent()) {
          for (const rec of parseActiveRecordingsNow(rawRec)) {
            if (!rec.name) continue;
            meetings.push({
              id: 'rec-' + rec.id,
              title: rec.name,
              location: rec.device,
              startMs: rec.startedAtMs > 0 ? rec.startedAtMs : null,
              endMs: null,
              allDay: false
            });
          }
        }
      } catch (_) {
        if (meetings.length === 0) loaded = false;
      }
      if (stillCurrent()) {
        liveMeetings = meetings;
        meetingsLoaded = loaded;
      }
    })();

    const notificationsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/notifications', 'GET');
        if (!stillCurrent()) return;
        const items = Array.isArray(raw['notifications'])
          ? (raw['notifications'] as Object[])
          : Array.isArray(raw['items'])
            ? (raw['items'] as Object[])
            : [];
        nextNotifCount = items.length;
      } catch (_) {}
    })();

    const digestTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/overview-digest?axis=category&limit=5', 'GET');
        if (stillCurrent()) {
          nextDigest = parseOverviewDigestResponse(raw);
          digestSettledOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          digestSettledOk = true;
        }
      }
    })();

    const attentionTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/overview/attention-metrics', 'GET');
        if (stillCurrent()) {
          nextAttention = parseAttentionMetricsResponse(raw);
          attentionSettledOk = true;
        }
      } catch (err) {
        if (isOverviewEndpointUnsupportedStatus(this.extractHttpStatus(err as Object))) {
          attentionSettledOk = true;
        }
      }
    })();

    await Promise.allSettled([
      fleetTask,
      hoursTask,
      windowsTask,
      kbTask,
      todosTask,
      interactionsTask,
      routinesTask,
      calendarAndRecordingsTask,
      notificationsTask,
      digestTask,
      attentionTask
    ]);
    if (!stillCurrent()) return;

    const finalMachines = liveMachines.length > 0 ? liveMachines : cachedMachines;
    const computersSummary = (metricsAnyOk || finalMachines.length > 0 || this.lastLoadedMs === 0)
      ? buildOverviewComputersSummary(finalMachines, cpuTrend)
      : this.computers;
    this.computers = computersSummary;

    if (hoursOk) {
      this.tokens = buildOverviewTokensSummary(hoursResp, computersSummary.fleet, quotaAccounts, Date.now());
    } else if (windowsOk) {
      const fallback = buildOverviewTokensSummary(null, computersSummary.fleet, quotaAccounts, Date.now());
      if (this.tokens.today.source === 'pace' || this.tokens.today.source === 'hours') {
        this.tokens = { today: this.tokens.today, tightestQuota: fallback.tightestQuota };
      } else {
        this.tokens = fallback;
      }
    } else if (this.lastLoadedMs === 0 || (this.tokens.today.source !== 'pace' && this.tokens.today.source !== 'hours')) {
      const nextFallback = buildOverviewTokensSummary(null, computersSummary.fleet, [], Date.now());
      this.tokens = { today: nextFallback.today, tightestQuota: this.tokens.tightestQuota };
    }

    this.knowledge = nextKnowledge;
    this.knowledgeLoaded = nextKnowledgeLoaded;
    this.knowledgeError = nextKnowledgeError;
    if (todosOk || this.lastLoadedMs === 0) {
      this.openTodosCount = countOpenOverviewTodos(liveTodos);
    }
    if (todosOk || interactionsOk || this.lastLoadedMs === 0) {
      this.needsYou = buildOverviewNeedsYouItems(liveInteractions, liveTodos, 6);
    }
    if (todosOk || routinesOk || liveMeetings.length > 0 || this.lastLoadedMs === 0) {
      this.calendar = buildOverviewScheduleAndCalendar(liveMeetings, liveTodos, liveRoutines, Date.now());
    }
    if (meetingsLoaded && !client.isDetached() && client.profile.id) {
      const projectedMeetings = projectOverviewMeetingsForLiveView(liveMeetings);
      nativeLiveView.syncMeetingsFromSchedule(
        projectedMeetings,
        Date.now(),
        client.profile.id,
        client.profile.manager,
        meetingRevision
      ).catch(() => {});
      if (typeof client.updateWidgetMeetings === 'function') {
        client.updateWidgetMeetings(projectedMeetings, requestWidgetScope, requestWidgetEpoch);
      }
    }
    this.recentNotificationsCount = nextNotifCount;
    if (digestSettledOk) {
      this.digest = nextDigest;
    }
    if (attentionSettledOk) {
      this.attention = nextAttention;
    }
    this.loading = false;
    this.lastLoadedMs = Date.now();
  }
}
