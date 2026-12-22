/**
 * Pure state, status, action, audio-level, timbre, and ASR-locale logic for
 * Wave 28 Track 28B (`#22204`): In-Chat VoiceBar, CallReturnPill, and Multi-Locale Dictation.
 * Aligned with Apple `VoiceBarLine.swift`, `VoiceBar.swift`, and `CallScreen.swift`.
 */

export type VoiceOrbPhase =
  | 'idle'
  | 'connecting'
  | 'listening'
  | 'hearing'
  | 'speaking'
  | 'working'
  | 'paused'
  | 'muted'
  | 'ended';

export type VoiceBarLineKind =
  | 'ready'
  | 'muted'
  | 'handing'
  | 'working'
  | 'waiting'
  | 'paused'
  | 'needs_tap'
  | 'asking'
  | 'not_sent'
  | 'offline'
  | 'held';

export type VoiceBarActionKind =
  | 'stop_agent'
  | 'resend'
  | 'clear_and_send'
  | 'send_anyway'
  | 'return_plan'
  | 'dismiss';

export interface VoiceBarAction {
  readonly id: string;
  readonly kind: VoiceBarActionKind;
  readonly labelKey: string;
  readonly runId: string;
  readonly cardId: string;
  readonly feedback: string;
}

export interface VoiceBarStatusView {
  readonly textKey: string;
  readonly orbPhase: VoiceOrbPhase;
  readonly toolLabel: string;
}

export interface VoiceBarLineView {
  readonly kind: VoiceBarLineKind;
  readonly textKey: string;
  readonly quote: string;
  readonly label: string;
  readonly actions: VoiceBarAction[];
}

export interface VoiceRunSnapshot {
  readonly id: string;
  readonly task: string;
  readonly state: string;
  readonly code: string;
  readonly message: string;
  readonly draft: string;
  readonly clearable: string;
  readonly resendable: boolean;
  readonly canResendNow: boolean;
}

export interface VoiceCardSnapshot {
  readonly id: string;
  readonly kind: string;
  readonly answerableHere: boolean;
}

export interface VoiceBarLineInput {
  readonly voiceStatus: string;
  readonly voiceActive: boolean;
  readonly muted: boolean;
  readonly held: boolean;
  readonly speaking: boolean;
  readonly hearing: boolean;
  readonly askingId: string;
  readonly notice: string;
  readonly agentWorking: boolean;
  readonly agentCanInterrupt: boolean;
  readonly agentActivity: string;
  readonly label: string;
  readonly runs: readonly VoiceRunSnapshot[];
  readonly dismissedRunIds: readonly string[];
  readonly cards: readonly VoiceCardSnapshot[];
}

export interface VoiceTimbreOption {
  readonly id: string;
  readonly name: string;
}

export interface VoiceVoicesList {
  readonly voices: VoiceTimbreOption[];
  readonly defaultId: string;
  readonly stale: boolean;
}

const OPEN_RUN_STATES: readonly string[] = ['sending', 'sent', 'working', 'needs_you', 'blocked', 'held'];

export function isVoiceRunOpenState(state: string): boolean {
  return OPEN_RUN_STATES.includes(state);
}

export function computeVoiceBarStatus(
  voiceStatus: string,
  voiceActive: boolean,
  muted: boolean,
  held: boolean,
  speaking: boolean,
  hearing: boolean,
  working: boolean,
  toolLabel: string
): VoiceBarStatusView {
  if (!voiceActive) {
    return { textKey: 'voicebar_status_ended', orbPhase: 'ended', toolLabel: '' };
  }
  if (held) {
    return { textKey: 'voicebar_status_on_hold', orbPhase: 'paused', toolLabel: '' };
  }
  if (voiceStatus === 'voice_connecting' || voiceStatus === 'voice_starting_audio') {
    return { textKey: 'voicebar_status_connecting', orbPhase: 'connecting', toolLabel: '' };
  }
  if (voiceStatus === 'voice_reconnecting') {
    return { textKey: 'voicebar_status_reconnecting', orbPhase: 'connecting', toolLabel: '' };
  }
  if (voiceStatus === 'voice_waking') {
    return { textKey: 'voicebar_status_resuming', orbPhase: 'connecting', toolLabel: '' };
  }
  if (voiceStatus === 'voice_paused') {
    return { textKey: 'voicebar_status_paused', orbPhase: 'paused', toolLabel: '' };
  }
  if (speaking) {
    return { textKey: 'voicebar_status_speaking', orbPhase: 'speaking', toolLabel: '' };
  }
  if (muted) {
    return { textKey: 'voicebar_status_muted', orbPhase: 'muted', toolLabel: '' };
  }
  const cleanTool = toolLabel.trim();
  if (cleanTool) {
    return {
      textKey: 'voicebar_status_tool',
      orbPhase: working ? 'working' : 'listening',
      toolLabel: cleanTool
    };
  }
  if (hearing) {
    return { textKey: 'voicebar_status_hearing', orbPhase: 'hearing', toolLabel: '' };
  }
  return {
    textKey: 'voicebar_status_listening',
    orbPhase: working ? 'working' : 'listening',
    toolLabel: ''
  };
}

function dismissAction(runId: string): VoiceBarAction {
  return {
    id: 'dismiss-' + runId,
    kind: 'dismiss',
    labelKey: 'voicebar_action_dismiss',
    runId: runId,
    cardId: '',
    feedback: ''
  };
}

function stopAgentAction(): VoiceBarAction {
  return {
    id: 'stop-agent',
    kind: 'stop_agent',
    labelKey: 'voicebar_action_stop_agent',
    runId: '',
    cardId: '',
    feedback: ''
  };
}

function notSentLine(run: VoiceRunSnapshot, cards: readonly VoiceCardSnapshot[], label: string): VoiceBarLineView {
  const dismiss = dismissAction(run.id);
  if (run.state === 'unknown') {
    return {
      kind: 'not_sent',
      textKey: 'voicebar_line_unknown',
      quote: '',
      label: label,
      actions: [dismiss]
    };
  }
  if (run.state === 'failed') {
    return {
      kind: 'not_sent',
      textKey: 'voicebar_line_failed',
      quote: '',
      label: label,
      actions: [dismiss]
    };
  }

  if (run.code === 'input_draft') {
    const draft = (run.draft || run.clearable || '').trim();
    const actions: VoiceBarAction[] = [];
    if (run.clearable.length > 0 && run.canResendNow) {
      actions.push({
        id: 'clear-' + run.id,
        kind: 'clear_and_send',
        labelKey: 'voicebar_action_clear_and_send',
        runId: run.id,
        cardId: '',
        feedback: ''
      });
    }
    actions.push(dismiss);
    return {
      kind: 'not_sent',
      textKey: draft ? 'voicebar_line_input_draft_quoted' : 'voicebar_line_input_draft',
      quote: draft,
      label: label,
      actions: actions
    };
  }

  if (run.code === 'dialog_open') {
    let planCard: VoiceCardSnapshot | undefined = undefined;
    for (let i = cards.length - 1; i >= 0; i--) {
      if (cards[i].kind === 'plan' && cards[i].answerableHere) {
        planCard = cards[i];
        break;
      }
    }
    if (planCard) {
      return {
        kind: 'not_sent',
        textKey: 'voicebar_line_dialog_open_plan',
        quote: '',
        label: label,
        actions: [
          {
            id: 'plan-' + planCard.id + '-' + run.id,
            kind: 'return_plan',
            labelKey: 'voicebar_action_return_plan',
            runId: run.id,
            cardId: planCard.id,
            feedback: run.task.trim()
          },
          dismiss
        ]
      };
    }
    return {
      kind: 'not_sent',
      textKey: 'voicebar_line_dialog_open',
      quote: '',
      label: label,
      actions: [dismiss]
    };
  }

  if (run.code === 'unprompted') {
    const task = run.task.trim();
    const actions: VoiceBarAction[] = [];
    if (run.canResendNow && task.length > 0) {
      actions.push({
        id: 'anyway-' + run.id,
        kind: 'send_anyway',
        labelKey: 'voicebar_action_send_anyway',
        runId: run.id,
        cardId: '',
        feedback: ''
      });
    }
    actions.push(dismiss);
    return {
      kind: 'not_sent',
      textKey: task ? 'voicebar_line_unprompted_quoted' : 'voicebar_line_unprompted',
      quote: task,
      label: label,
      actions: actions
    };
  }

  if (run.code === 'on_screen') {
    return { kind: 'not_sent', textKey: 'voicebar_line_on_screen', quote: '', label: label, actions: [dismiss] };
  }
  if (run.code === 'empty') {
    return { kind: 'not_sent', textKey: 'voicebar_line_empty', quote: '', label: label, actions: [dismiss] };
  }
  if (run.code === 'open_elsewhere') {
    return { kind: 'not_sent', textKey: 'voicebar_line_open_elsewhere', quote: '', label: label, actions: [dismiss] };
  }
  if (run.code === 'engine_missing') {
    return { kind: 'not_sent', textKey: 'voicebar_line_engine_missing', quote: '', label: label, actions: [dismiss] };
  }
  if (run.code === 'runtime_away') {
    return { kind: 'not_sent', textKey: 'voicebar_line_runtime_away', quote: '', label: label, actions: [dismiss] };
  }

  const actions: VoiceBarAction[] = [];
  if (run.canResendNow) {
    actions.push({
      id: 'resend-' + run.id,
      kind: 'resend',
      labelKey: 'voicebar_action_resend',
      runId: run.id,
      cardId: '',
      feedback: ''
    });
  }
  actions.push(dismiss);
  return {
    kind: 'not_sent',
    textKey: 'voicebar_line_not_sent',
    quote: '',
    label: label,
    actions: actions
  };
}

export function computeVoiceBarLine(input: VoiceBarLineInput): VoiceBarLineView {
  const answerableCards = input.cards.filter((c: VoiceCardSnapshot) => c.answerableHere);
  const dismissed = new Set<string>(input.dismissedRunIds);
  const liveRuns = input.runs.filter((r: VoiceRunSnapshot) => !dismissed.has(r.id) && r.state !== 'folded');
  const lastRun = liveRuns.length > 0 ? liveRuns[liveRuns.length - 1] : undefined;
  if (lastRun && (lastRun.state === 'refused' || lastRun.state === 'failed' || lastRun.state === 'unknown')) {
    return notSentLine(lastRun, answerableCards, input.label);
  }
  if (input.notice === 'machine_offline') {
    return { kind: 'offline', textKey: 'voicebar_line_offline', quote: '', label: input.label, actions: [] };
  }
  if (input.notice === 'text_not_sent') {
    return { kind: 'not_sent', textKey: 'voicebar_line_text_not_sent', quote: '', label: input.label, actions: [] };
  }
  const stopActions: VoiceBarAction[] = input.agentWorking && input.agentCanInterrupt ? [stopAgentAction()] : [];
  if (input.held) {
    return { kind: 'held', textKey: 'voicebar_line_held', quote: '', label: input.label, actions: stopActions };
  }
  if (input.askingId && answerableCards.some((c: VoiceCardSnapshot) => c.id === input.askingId)) {
    return { kind: 'asking', textKey: 'voicebar_line_asking', quote: '', label: input.label, actions: [] };
  }
  if (answerableCards.length > 0) {
    return { kind: 'needs_tap', textKey: 'voicebar_line_needs_tap', quote: '', label: input.label, actions: [] };
  }
  const openRuns = liveRuns.filter((r: VoiceRunSnapshot) => isVoiceRunOpenState(r.state));
  if (input.voiceStatus === 'voice_paused') {
    return { kind: 'paused', textKey: 'voicebar_line_paused', quote: '', label: input.label, actions: stopActions };
  }
  if (!input.agentWorking && openRuns.some((r: VoiceRunSnapshot) => r.state === 'sending')) {
    return { kind: 'handing', textKey: 'voicebar_line_handing', quote: '', label: input.label, actions: [] };
  }
  if (!input.agentWorking && openRuns.some((r: VoiceRunSnapshot) => r.state === 'blocked')) {
    return { kind: 'waiting', textKey: 'voicebar_line_waiting', quote: '', label: input.label, actions: [] };
  }
  if (input.agentWorking || openRuns.some((r: VoiceRunSnapshot) => r.state === 'sent' || r.state === 'working' || r.state === 'needs_you')) {
    const cleanActivity = input.agentActivity.trim();
    return {
      kind: 'working',
      textKey: cleanActivity ? 'voicebar_line_working_activity' : 'voicebar_line_working',
      quote: cleanActivity,
      label: input.label,
      actions: stopActions
    };
  }
  if (openRuns.some((r: VoiceRunSnapshot) => r.state === 'held')) {
    return { kind: 'working', textKey: 'voicebar_line_background_work', quote: '', label: input.label, actions: [] };
  }
  if (input.muted) {
    return { kind: 'muted', textKey: 'voicebar_line_muted', quote: '', label: input.label, actions: [] };
  }
  return { kind: 'ready', textKey: 'voicebar_line_ready', quote: '', label: input.label, actions: [] };
}

export function parseVoiceVoicesList(raw: Record<string, Object>): VoiceVoicesList {
  const voices: VoiceTimbreOption[] = [];
  const rawVoices = raw['voices'];
  if (Array.isArray(rawVoices)) {
    const seen = new Set<string>();
    for (const item of rawVoices as Object[]) {
      if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
      const rec = item as Record<string, Object>;
      const idVal = typeof rec['id'] === 'string' ? (rec['id'] as string).trim() : '';
      if (!idVal || seen.has(idVal)) continue;
      seen.add(idVal);
      const nameVal = typeof rec['name'] === 'string' && (rec['name'] as string).trim().length > 0
        ? (rec['name'] as string).trim()
        : idVal;
      voices.push({ id: idVal, name: nameVal });
    }
  }
  const defaultId = typeof raw['default'] === 'string' ? (raw['default'] as string).trim() : '';
  const stale = raw['stale'] === true;
  return { voices: voices, defaultId: defaultId, stale: stale };
}

export function formatCallElapsed(seconds: number): string {
  const safe = Number.isFinite(seconds) && seconds > 0 ? Math.floor(seconds) : 0;
  const hrs = Math.floor(safe / 3600);
  const mins = Math.floor((safe % 3600) / 60);
  const secs = safe % 60;
  const mm = String(mins).padStart(2, '0');
  const ss = String(secs).padStart(2, '0');
  if (hrs > 0) {
    return String(hrs) + ':' + mm + ':' + ss;
  }
  return mm + ':' + ss;
}

/** Keep the detector armed while the last queued PCM drains after reply.end. */
export function voicePlaybackActive(ready: boolean, held: boolean, replying: boolean,
  speaking: boolean, buffered: boolean): boolean {
  return ready && !held && (replying || speaking || buffered);
}

/** Normalized RMS audio level (0..1) from signed PCM16 little-endian bytes. */
export function computeVoiceAudioLevel(pcm: Uint8Array): number {
  const sampleCount = Math.floor(pcm.length / 2);
  if (sampleCount <= 0) return 0;
  let sumSq = 0;
  const step = Math.max(1, Math.floor(sampleCount / 160));
  let sampled = 0;
  for (let i = 0; i < sampleCount; i += step) {
    const lo = pcm[i * 2];
    const hi = pcm[i * 2 + 1];
    let val = (hi << 8) | lo;
    if (val >= 0x8000) val -= 0x10000;
    const norm = val / 32768;
    sumSq += norm * norm;
    sampled++;
  }
  if (sampled <= 0) return 0;
  const rms = Math.sqrt(sumSq / sampled);
  return Math.max(0, Math.min(1, rms * 3.2));
}

/**
 * Normalizes a requested dictation language tag to a HarmonyOS CoreSpeechKit ASR locale.
 * Supports `zh-CN`, `en-US`, `ja-JP`, and general BCP-47 tags without locking out non-Chinese locales.
 */
export function mapDictationAsrLocale(rawLocale: string, fallback: string = 'zh-CN'): string {
  const clean = (rawLocale || '').trim().replace(/_/g, '-');
  if (!clean || clean === 'default' || clean === 'auto' || clean === 'keyboard') {
    return fallback;
  }
  const lower = clean.toLowerCase();
  if (lower === 'zh' || lower.startsWith('zh-hans') || lower.startsWith('zh-cn') || lower.startsWith('zh-sg')) {
    return 'zh-CN';
  }
  if (lower.startsWith('zh-hant') || lower.startsWith('zh-tw') || lower.startsWith('zh-hk')) {
    return 'zh-CN';
  }
  if (lower === 'en' || lower.startsWith('en-')) {
    return 'en-US';
  }
  if (lower === 'ja' || lower.startsWith('ja-')) {
    return 'ja-JP';
  }
  if (/^[a-z]{2,3}-[a-z]{2}$/i.test(clean)) {
    const parts = clean.split('-');
    return parts[0].toLowerCase() + '-' + parts[1].toUpperCase();
  }
  return fallback;
}
