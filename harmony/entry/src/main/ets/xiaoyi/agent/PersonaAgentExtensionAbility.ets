import { AgentExtensionAbility, Want, common } from '@kit.AbilityKit';
import {
  Message,
  Part,
  RequestContext,
  Role,
  Server,
  TaskArtifactParam,
  TaskState,
  TaskStatus,
  createA2AServer
} from '@kit.AgentFrameworkKit';
import { util } from '@kit.ArkTS';
import {
  A2AArtifactUpdate,
  A2AAskResult,
  A2AHubBridge,
  A2AKnowledgeHit,
  A2AManageMeetingResult,
  A2AOperation,
  A2APart,
  A2ARequestSnapshot,
  A2ASelection,
  A2ASendTaskResult,
  A2ATaskSink,
  A2ATaskState,
  A2ATaskStateValue,
  A2ATodoResult,
  A2AVoiceCaptureResult,
  A2AWaterResult,
  MAX_A2A_PARTS,
  validA2AId,
  XiaoYiA2AEngine
} from '../../core/XiaoYiA2AEngine';
import {
  XiaoYiMeetingSummary,
  XiaoYiMeetingTargetQuery,
  XiaoYiStatusSummary,
  XiaoYiSwarmSummary
} from '../../core/XiaoYiActions';
import { Strings } from '../../design/Strings';
import { HeadlessHubService } from '../HeadlessHubService';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';

function toSdkTaskState(state: A2ATaskStateValue): TaskState {
  switch (state) {
    case A2ATaskState.SUBMITTED: return TaskState.SUBMITTED;
    case A2ATaskState.WORKING: return TaskState.WORKING;
    case A2ATaskState.INPUT_REQUIRED: return TaskState.INPUT_REQUIRED;
    case A2ATaskState.COMPLETED: return TaskState.COMPLETED;
    case A2ATaskState.CANCELED: return TaskState.CANCELED;
    case A2ATaskState.FAILED: return TaskState.FAILED;
    case A2ATaskState.REJECTED: return TaskState.REJECTED;
    case A2ATaskState.AUTH_REQUIRED: return TaskState.AUTH_REQUIRED;
    default: return TaskState.UNSPECIFIED;
  }
}

function fromSdkParts(parts: Part[] | undefined): A2APart[] {
  if (!parts || parts.length === 0) return [];
  const result: A2APart[] = [];
  for (let i = 0; i < parts.length; i++) {
    const p = parts[i];
    const item: A2APart = {};
    if (p.text !== undefined) item.text = p.text;
    if (p.url !== undefined) item.url = p.url;
    if (p.filename !== undefined) item.filename = p.filename;
    if (p.mediaType !== undefined) item.mediaType = p.mediaType;
    if (p.data !== undefined) item.data = p.data as Object;
    result.push(item);
  }
  return result;
}

function toSdkParts(parts: A2APart[]): Part[] {
  const result: Part[] = [];
  for (let i = 0; i < parts.length; i++) {
    const p = parts[i];
    const out: Part = {};
    if (p.text !== undefined) out.text = p.text;
    if (p.url !== undefined) out.url = p.url;
    if (p.filename !== undefined) out.filename = p.filename;
    if (p.mediaType !== undefined) out.mediaType = p.mediaType;
    if (p.data !== undefined) out.data = p.data as object;
    result.push(out);
  }
  return result;
}

class HeadlessA2ABridge implements A2AHubBridge {
  private readonly hub: HeadlessHubService;
  readonly replayStore: HeadlessHubService;

  constructor(hub: HeadlessHubService) {
    this.hub = hub;
    this.replayStore = hub;
  }

  commandSelection(contextId: string): Promise<A2ASelection> {
    return this.hub.commandSelection(contextId);
  }

  async askPersona(
    question: string,
    conversationId: string,
    machineId: string,
    onProgress: (text: string, done: boolean) => void,
    isCancelled: () => boolean,
    onTarget?: (machineId: string, sessionId: string) => void,
    contextId?: string,
    operation?: A2AOperation
  ): Promise<A2AAskResult> {
    const res = await this.hub.askPersona(question, {
      contextId: contextId,
      operation: operation,
      conversationId: conversationId,
      machineId: machineId,
      onProgress: onProgress,
      onTarget: onTarget,
      isCancelled: isCancelled
    });
    return {
      answer: res.answer,
      pending: res.pending,
      machineId: res.machineId,
      sessionId: res.sessionId,
      deepLinkUri: res.deepLinkUri,
      askUserPrompt: res.askUserPrompt
    };
  }

  isDeviceLocked(): Promise<boolean> {
    return this.hub.isDeviceLocked();
  }

  checkStatus(operation?: A2AOperation): Promise<XiaoYiStatusSummary> {
    return this.hub.checkStatus(false, operation);
  }

  isRecordingAllowed(operation?: A2AOperation): Promise<boolean> {
    return this.hub.isRecordingModuleAllowed('', operation);
  }

  async prepareRecordingStart(operation?: A2AOperation): Promise<string> {
    return (await this.hub.prepareRecordingStart('', operation)).deepLinkUri;
  }

  async checkNextMeeting(operation?: A2AOperation): Promise<XiaoYiMeetingSummary> {
    const res = await this.hub.checkNextMeeting(undefined, '', undefined, operation);
    return res.summary;
  }

  async manageMeetingJoin(
    action: 'join' | 'skip',
    target: string,
    isCancelled?: () => boolean,
    choiceScope: string = '', operation?: A2AOperation
  ): Promise<A2AManageMeetingResult> {
    const selection: XiaoYiMeetingTargetQuery = choiceScope ? { meetingId: target } : { freeQuery: target, requireUnique: true };
    const res = await this.hub.manageMeetingJoin(action, selection,
      undefined, '', undefined, isCancelled, choiceScope, operation);
    return {
      action: res.action,
      title: res.title,
      redacted: res.redacted,
      deepLinkUri: res.deepLinkUri
    };
  }

  async checkSwarmStatus(operation?: A2AOperation): Promise<XiaoYiSwarmSummary> {
    const res = await this.hub.checkSwarmStatus(undefined, '', undefined, operation);
    return res.summary;
  }

  async quickVoiceCapture(
    content: string,
    target: 'todo' | 'draft',
    isCancelled?: () => boolean,
    operation?: A2AOperation
  ): Promise<A2AVoiceCaptureResult> {
    const res = await this.hub.quickVoiceCapture(content, target, '', undefined, isCancelled, operation);
    return {
      target: res.target,
      id: res.id,
      text: res.text,
      redacted: res.redacted,
      autoSend: false,
      deepLinkUri: res.deepLinkUri
    };
  }

  async addTodo(title: string, notes: string, isCancelled?: () => boolean, operation?: A2AOperation): Promise<A2ATodoResult> {
    const saved = await this.hub.addTodo(title, notes, isCancelled, undefined, operation);
    return { id: saved.id, title: saved.title, deepLinkUri: saved.deepLinkUri };
  }

  async logWater(amountMl?: number, isCancelled?: () => boolean, operation?: A2AOperation): Promise<A2AWaterResult> {
    const logged = await this.hub.logWater(amountMl, isCancelled, operation);
    return {
      recordedMl: logged.recordedMl,
      todayMl: logged.todayMl,
      goalMl: logged.goalMl,
      deepLinkUri: logged.deepLinkUri
    };
  }

  async searchKnowledge(query: string, operation?: A2AOperation): Promise<A2AKnowledgeHit[]> {
    const hits = await this.hub.searchKnowledge(query, operation);
    return hits.map((h): A2AKnowledgeHit => ({ path: h.path, line: h.line }));
  }

  async sendAgentTask(prompt: string, machineName: string, sessionName: string, isCancelled?: () => boolean,
    choiceScope: string = '', operation?: A2AOperation): Promise<A2ASendTaskResult> {
    const sent = await this.hub.sendAgentTask(prompt, machineName, sessionName, false, isCancelled, choiceScope, operation);
    return {
      machineId: sent.machineId,
      machineName: sent.machineName,
      sessionId: sent.sessionId,
      sessionTitle: sent.sessionTitle,
      deepLinkUri: sent.deepLinkUri
    };
  }

  formatError(error: Error): string {
    return XiaoYiRuntimeContext.formatError(error);
  }
}

class ServerTaskSink implements A2ATaskSink {
  readonly sharedTaskStatus: boolean = true;
  private readonly server: Server;
  private readonly contextId: string;

  constructor(server: Server, contextId: string) {
    this.server = server;
    this.contextId = contextId;
  }

  updateStatus(taskId: string, state: A2ATaskStateValue, messageText?: string): void {
    const status: TaskStatus = {
      state: toSdkTaskState(state),
      timestamp: new Date().toISOString()
    };
    try {
      if (messageText) {
        const msg: Message = {
          messageId: util.generateRandomUUID().toLowerCase(),
          role: Role.AGENT,
          contextId: this.contextId,
          parts: [{ text: messageText, mediaType: 'text/plain' }],
          taskId: taskId
        };
        status.message = msg;
      }
      this.server.updateStatus(taskId, status);
    } catch (_) {
      // Ignore post-disconnect status updates.
    }
  }

  addArtifact(taskId: string, artifact: A2AArtifactUpdate): void {
    const param: TaskArtifactParam = {
      parts: toSdkParts(artifact.parts),
      artifactId: artifact.artifactId,
      name: artifact.name,
      append: artifact.append,
      lastChunk: artifact.lastChunk
    };
    if (artifact.metadata) {
      param.metadata = artifact.metadata as object;
    }
    try {
      this.server.addArtifact(taskId, param);
    } catch (_) {
      // Ignore post-disconnect artifact writes.
    }
  }
}

/**
 * HarmonyOS 7 (API 26) On-Device A2A v1.0 Agent Extension Ability for XiaoYi.
 * Handles streaming dialogue, PerceptionSuggest chips, multimodal drag/share parts, and CancelTask.
 */
export default class PersonaAgentExtensionAbility extends AgentExtensionAbility {
  private hub: HeadlessHubService | undefined = undefined;
  private engine: XiaoYiA2AEngine | undefined = undefined;
  private server: Server | undefined = undefined;
  private owner: common.AgentHostProxy | undefined = undefined;

  onCreate(_want: Want): void {
    Strings.bind(this.context.resourceManager);
    XiaoYiRuntimeContext.bind(this.context);
    this.hub = new HeadlessHubService(this.context);
    this.engine = new XiaoYiA2AEngine(new HeadlessA2ABridge(this.hub));
  }

  private retireServer(): void {
    const server = this.server;
    this.server = undefined;
    this.owner = undefined;
    this.engine?.cancelAll();
    try { server?.stop(); } catch (_) {}
  }

  onConnect(want: Want, proxy: common.AgentHostProxy): void {
    if (!this.hub || !this.engine) {
      this.onCreate(want);
    }
    if (this.server) this.retireServer();
    try {
      const server: Server = createA2AServer(
        this.context.agentCard,
        (method: string, reqCtx: RequestContext): void => {
          if (server !== this.server) return;
          try { this.handleA2ARequest(method, reqCtx); } catch (_) { /* Invalid SDK request. */ }
        },
        want
      );
      this.server = server;
      this.owner = proxy;
      server.start();
    } catch (_) {
      this.retireServer();
    }
  }

  private handleA2ARequest(method: string, reqCtx: RequestContext): void {
    if (!this.engine || !this.server || !this.hub) return;
    const current = reqCtx.getCurrentTask();
    const message = method === 'Execute' ? reqCtx.getMessage() : undefined;
    const supplied = reqCtx.getTaskId() ?? current?.id ?? message?.taskId;
    // Never manufacture the only replay identity for a write.
    if (supplied === undefined && method !== 'PerceptionSuggest' && !message?.messageId) return;
    const taskId = supplied ?? util.generateRandomUUID().toLowerCase();
    const contextId = reqCtx.getContextId() ?? current?.contextId ?? message?.contextId ?? '';
    if (!validA2AId(taskId)) return;
    if (current && (current.id !== taskId || current.contextId !== contextId ||
      current.status.state === TaskState.COMPLETED || current.status.state === TaskState.CANCELED ||
      current.status.state === TaskState.REJECTED || current.status.state === TaskState.FAILED)) return;
    if (message && ((message.taskId !== undefined && message.taskId !== taskId) ||
      (message.contextId !== undefined && message.contextId !== contextId) ||
      (method === 'Execute' && (message.role !== Role.USER || !validA2AId(message.messageId))) ||
      (message.parts && (!Array.isArray(message.parts) || message.parts.length > MAX_A2A_PARTS ||
        message.parts.some((part: Part): boolean => !part || part.raw !== undefined))))) return;
    const snapshot: A2ARequestSnapshot = {
      taskId: taskId,
      messageId: message?.messageId,
      continuation: current?.status.state === TaskState.INPUT_REQUIRED,
      contextId: contextId,
      userInput: method === 'Execute' ? reqCtx.getUserInput() : '',
      parts: fromSdkParts(message?.parts),
      locale: this.hub.effectiveLocale()
    };
    const sink = new ServerTaskSink(this.server, contextId || taskId);
    this.engine.handleMethod(method, snapshot, sink).catch(() => {
      sink.updateStatus(taskId, A2ATaskState.FAILED);
    });
  }

  onAuth(proxy: common.AgentHostProxy, handshakeData: string): void {
    if (!this.server || this.owner !== proxy) return;
    try {
      const reply = this.server.onAuth(handshakeData);
      proxy.authorize(reply);
    } catch (_) {
      // Handshake failure will be surfaced by host runtime.
    }
  }

  onData(proxy: common.AgentHostProxy, data: string): void {
    const server = this.server;
    if (!server || this.owner !== proxy || data.length > 262144) return;
    try {
      server.onMessage(data, (resp: string): void => {
        if (this.server !== server || this.owner !== proxy) return;
        try {
          proxy.sendData(resp);
        } catch (_) {
          // Host disconnected mid-response.
        }
      });
    } catch (_) {
      // Ignore malformed IPC payload.
    }
  }

  onDisconnect(_want: Want, proxy: common.AgentHostProxy): void {
    if (this.owner === proxy) this.retireServer();
  }

  onDestroy(): void {
    this.retireServer();
    this.hub?.close().catch(() => {});
    this.hub = undefined;
    this.engine = undefined;
  }
}
