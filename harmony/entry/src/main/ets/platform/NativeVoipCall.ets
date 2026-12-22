import { common } from '@kit.AbilityKit';
import { avSession } from '@kit.AVSessionKit';
import { voipCall } from '@kit.CallServiceKit';
import { image } from '@kit.ImageKit';

export interface NativeVoipCallCallbacks {
  onAnswer: (callId: string) => void;
  onReject: (callId: string) => void;
  onHangUp: (callId: string) => void;
  onMuteChanged: (callId: string, muted: boolean) => void;
  onSpeakerChanged: (callId: string, speakerOn: boolean) => void;
}

export interface NativeVoipRingResult {
  readonly systemCallUiShown: boolean;
  readonly avSessionActive: boolean;
}

export type NativeVoipCallStateKind = 'ringing' | 'answered' | 'active' | 'holding' | 'disconnected';

/**
 * Guarded HarmonyOS native VoIP Call & AVSession (`voice_call`) bridge for Urgent Calls,
 * Weekly Review Calls, and persistent in-app Voice Calls.
 *
 * Uses `@kit.CallServiceKit` (`voipCall`) + `@kit.AVSessionKit` (`avSession`, type `'voice_call'`),
 * with strict `canIUse` + `try/catch` guards so emulators and headless tests cleanly fall back
 * to the in-app `UrgentCallScreen` overlay without throwing.
 */
export class NativeVoipCallBridge {
  private callbacks: NativeVoipCallCallbacks | undefined = undefined;
  private subscribed: boolean = false;
  private activeVoipCallId: string = '';
  private currentCallId: string = '';
  private currentMuted: boolean = false;
  private currentAvState: NativeVoipCallStateKind = 'disconnected';
  private session: avSession.AVSession | undefined = undefined;
  private pendingSessionCreate: Promise<avSession.AVSession | undefined> | undefined = undefined;
  private avatarMap: image.PixelMap | undefined = undefined;
  private callEpoch: number = 0;
  private sessionEpoch: number = 0;
  private avatarEpoch: number = 0;
  private readonly uiEventHandler: (info: voipCall.VoipCallUiEventInfo) => void =
    (info: voipCall.VoipCallUiEventInfo): void => {
      this.handleUiEvent(info);
    };

  private hasVoipCallCapability(): boolean {
    try {
      return typeof canIUse === 'function' && canIUse('SystemCapability.Telephony.VoipCallManager');
    } catch (_) {
      return false;
    }
  }

  private hasAvSessionCapability(): boolean {
    try {
      return typeof canIUse === 'function' && canIUse('SystemCapability.Multimedia.AVSession.Core');
    } catch (_) {
      return false;
    }
  }

  setCallbacks(callbacks: NativeVoipCallCallbacks | undefined): void {
    this.callbacks = callbacks;
  }

  isMuted(): boolean {
    return this.currentMuted;
  }

  activeSessionCallId(): string {
    return this.currentCallId || this.activeVoipCallId;
  }

  /** Flips mute state cleanly from AVSession `toggleCallMute` without stale closure capture. */
  handleAvToggleMute(): boolean {
    const id = this.activeSessionCallId();
    this.currentMuted = !this.currentMuted;
    const state = this.currentAvState === 'disconnected' ? 'active' : this.currentAvState;
    this.updateAvCallState(state, this.currentMuted).catch(() => {});
    if (id) {
      this.callbacks?.onMuteChanged(id, this.currentMuted);
    }
    return this.currentMuted;
  }

  private ensureUiEventListener(): boolean {
    if (!this.hasVoipCallCapability()) return false;
    if (this.subscribed) return true;
    try {
      voipCall.on('voipCallUiEvent', this.uiEventHandler);
      this.subscribed = true;
      return true;
    } catch (_) {
      this.subscribed = false;
      return false;
    }
  }

  private handleUiEvent(info: voipCall.VoipCallUiEventInfo): void {
    const cb = this.callbacks;
    if (!cb || !info || !info.callId) return;
    const id = info.callId;
    switch (info.voipCallUiEvent) {
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_VOICE_ANSWER:
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_VIDEO_ANSWER:
        cb.onAnswer(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_REJECT:
        cb.onReject(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_HANGUP:
        cb.onHangUp(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_MUTED:
        this.currentMuted = true;
        cb.onMuteChanged(id, true);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_UNMUTED:
        this.currentMuted = false;
        cb.onMuteChanged(id, false);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_SPEAKER_ON:
        cb.onSpeakerChanged(id, true);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_SPEAKER_OFF:
        cb.onSpeakerChanged(id, false);
        break;
      default:
        break;
    }
  }

  private async ensureAvatarPixelMap(): Promise<image.PixelMap | undefined> {
    if (this.avatarMap) return this.avatarMap;
    const epoch = this.avatarEpoch;
    try {
      const side = 16;
      const bytes = new Uint8Array(side * side * 4);
      for (let i = 0; i < side * side; i++) {
        bytes[i * 4] = 0x1e;
        bytes[i * 4 + 1] = 0x6b;
        bytes[i * 4 + 2] = 0xf2;
        bytes[i * 4 + 3] = 0xff;
      }
      const pm = await image.createPixelMap(bytes.buffer, {
        size: { width: side, height: side },
        pixelFormat: image.PixelMapFormat.RGBA_8888,
        editable: true
      });
      if (this.avatarEpoch !== epoch) {
        try { await pm.release(); } catch (_) {}
        return undefined;
      }
      if (this.avatarMap) {
        try { await pm.release(); } catch (_) {}
        return this.avatarMap;
      }
      this.avatarMap = pm;
      return pm;
    } catch (_) {
      return undefined;
    }
  }

  async reportIncomingCall(
    context: common.Context | undefined,
    callId: string,
    callerName: string,
    abilityName: string = 'EntryAbility'
  ): Promise<NativeVoipRingResult> {
    const cleanId = (callId || '').trim();
    const cleanName = (callerName || 'Persona').trim().slice(0, 64) || 'Persona';
    const epoch = ++this.callEpoch;
    this.currentCallId = cleanId;
    this.currentMuted = false;
    this.currentAvState = 'ringing';
    let systemCallUiShown = false;
    let avSessionActive = false;

    if (cleanId && this.ensureUiEventListener()) {
      try {
        const avatar = await this.ensureAvatarPixelMap();
        if (epoch !== this.callEpoch) {
          return { systemCallUiShown: false, avSessionActive: false };
        }
        if (avatar) {
          const attr: voipCall.VoipCallAttribute = {
            callId: cleanId,
            voipCallType: voipCall.VoipCallType.VOIP_CALL_VOICE,
            userName: cleanName,
            userProfile: avatar,
            abilityName: abilityName,
            voipCallState: voipCall.VoipCallState.VOIP_CALL_STATE_RINGING,
            showBannerForIncomingCall: true,
            isConferenceCall: false,
            isVoiceAnswerSupported: true
          };
          const reason = await voipCall.reportIncomingCall(attr);
          if (epoch !== this.callEpoch) {
            if (reason === voipCall.ErrorReason.ERROR_NONE) {
              try {
                await voipCall.reportCallStateChange(cleanId, voipCall.VoipCallState.VOIP_CALL_STATE_DISCONNECTED);
              } catch (_) {}
            }
            return { systemCallUiShown: false, avSessionActive: false };
          }
          if (reason === voipCall.ErrorReason.ERROR_NONE) {
            this.activeVoipCallId = cleanId;
            systemCallUiShown = true;
          }
        }
      } catch (_) {
        if (epoch !== this.callEpoch) {
          return { systemCallUiShown: false, avSessionActive: false };
        }
        systemCallUiShown = false;
      }
    }

    if (epoch !== this.callEpoch) {
      return { systemCallUiShown: false, avSessionActive: false };
    }
    avSessionActive = await this.activateVoiceCallSession(context, cleanName, 'incoming', false, cleanId);
    if (epoch !== this.callEpoch) {
      return { systemCallUiShown: false, avSessionActive: false };
    }
    return { systemCallUiShown: systemCallUiShown, avSessionActive: avSessionActive };
  }

  async reportCallStateChange(
    callId: string,
    state: NativeVoipCallStateKind
  ): Promise<boolean> {
    const rawId = (callId || '').trim();
    const activeId = this.activeVoipCallId || this.currentCallId;
    if (rawId && activeId && rawId !== activeId) {
      return false;
    }
    const cleanId = rawId || activeId;

    if (state === 'disconnected') {
      this.callEpoch++;
      const shouldReportVoip = !!(cleanId && this.hasVoipCallCapability() && this.activeVoipCallId === cleanId);
      if (this.activeVoipCallId === cleanId) this.activeVoipCallId = '';
      if (this.currentCallId === cleanId) this.currentCallId = '';
      this.currentMuted = false;
      this.currentAvState = 'disconnected';
      const deactivatePromise = this.deactivateVoiceCallSession();
      let voipOk = false;
      if (shouldReportVoip) {
        try {
          await voipCall.reportCallStateChange(cleanId, voipCall.VoipCallState.VOIP_CALL_STATE_DISCONNECTED);
          voipOk = true;
        } catch (_) {
          voipOk = false;
        }
      }
      await deactivatePromise;
      return voipOk;
    }

    const epoch = this.callEpoch;
    this.currentAvState = state;
    let voipOk = false;
    if (cleanId && this.hasVoipCallCapability() && this.activeVoipCallId === cleanId) {
      try {
        const mapped = state === 'ringing'
          ? voipCall.VoipCallState.VOIP_CALL_STATE_RINGING
          : state === 'answered'
            ? voipCall.VoipCallState.VOIP_CALL_STATE_ANSWERED
            : state === 'active'
              ? voipCall.VoipCallState.VOIP_CALL_STATE_ACTIVE
              : voipCall.VoipCallState.VOIP_CALL_STATE_HOLDING;
        await voipCall.reportCallStateChange(cleanId, mapped);
        voipOk = true;
      } catch (_) {
        voipOk = false;
      }
    }

    if (this.callEpoch !== epoch) return voipOk;
    await this.updateAvCallState(state, this.currentMuted);
    return voipOk;
  }

  async reportAudioEvent(callId: string, muted: boolean, speakerOn?: boolean): Promise<void> {
    const rawId = (callId || '').trim();
    const activeId = this.activeVoipCallId || this.currentCallId;
    if (rawId && activeId && rawId !== activeId) return;
    this.currentMuted = muted;
    const cleanId = rawId || this.activeVoipCallId;
    if (cleanId && this.hasVoipCallCapability() && this.activeVoipCallId === cleanId) {
      try {
        await voipCall.reportCallAudioEventChange(
          cleanId,
          muted ? voipCall.CallAudioEvent.AUDIO_EVENT_MUTED : voipCall.CallAudioEvent.AUDIO_EVENT_UNMUTED
        );
        if (speakerOn !== undefined) {
          await voipCall.reportCallAudioEventChange(
            cleanId,
            speakerOn ? voipCall.CallAudioEvent.AUDIO_EVENT_SPEAKER_ON : voipCall.CallAudioEvent.AUDIO_EVENT_SPEAKER_OFF
          );
        }
      } catch (_) {}
    }
    const state = this.currentAvState === 'disconnected' ? 'active' : this.currentAvState;
    await this.updateAvCallState(state, this.currentMuted);
  }

  private bindSessionHandlers(created: avSession.AVSession): void {
    try {
      created.on('answer', () => {
        const id = this.activeSessionCallId();
        if (id) this.callbacks?.onAnswer(id);
      });
    } catch (_) {}
    try {
      created.on('hangUp', () => {
        const id = this.activeSessionCallId();
        if (id) this.callbacks?.onHangUp(id);
      });
    } catch (_) {}
    try {
      created.on('toggleCallMute', () => {
        this.handleAvToggleMute();
      });
    } catch (_) {}
  }

  private async destroySession(s: avSession.AVSession): Promise<void> {
    try { await s.setAVCallState({ state: avSession.CallState.CALL_STATE_IDLE, muted: false }); } catch (_) {}
    try { await s.deactivate(); } catch (_) {}
    try { await s.destroy(); } catch (_) {}
  }

  private async ensureVoiceCallSession(
    context: common.Context,
    expectedEpoch: number
  ): Promise<avSession.AVSession | undefined> {
    if (this.session) return this.session;
    if (!this.pendingSessionCreate) {
      this.pendingSessionCreate = (async (): Promise<avSession.AVSession | undefined> => {
        try {
          const created = await avSession.createAVSession(context, 'PersonaVoiceCall', 'voice_call');
          if (this.sessionEpoch !== expectedEpoch) {
            await this.destroySession(created);
            return undefined;
          }
          if (this.session) {
            await this.destroySession(created);
            return this.session;
          }
          this.session = created;
          this.bindSessionHandlers(created);
          return created;
        } catch (_) {
          return undefined;
        }
      })();
    }
    const createPromise = this.pendingSessionCreate;
    try {
      const resolved = await createPromise;
      if (this.sessionEpoch !== expectedEpoch || !resolved || this.session !== resolved) {
        return undefined;
      }
      return resolved;
    } finally {
      if (this.pendingSessionCreate === createPromise) {
        this.pendingSessionCreate = undefined;
      }
    }
  }

  async activateVoiceCallSession(
    context: common.Context | undefined,
    callerName: string,
    mode: 'incoming' | 'active' = 'active',
    muted: boolean = false,
    callId: string = ''
  ): Promise<boolean> {
    this.currentMuted = muted;
    this.currentAvState = mode === 'incoming' ? 'ringing' : 'active';
    const trimmedCallId = (callId || '').trim();
    if (trimmedCallId) this.currentCallId = trimmedCallId;
    else if (!this.currentCallId) this.currentCallId = 'voice-call';

    if (!context || !this.hasAvSessionCapability()) return false;
    const sessEpoch = this.sessionEpoch;
    const callEpoch = this.callEpoch;
    try {
      const s = await this.ensureVoiceCallSession(context, sessEpoch);
      if (!s || this.sessionEpoch !== sessEpoch || this.callEpoch !== callEpoch || this.session !== s) return false;
      const meta: avSession.CallMetadata = { name: (callerName || 'Persona').trim() || 'Persona' };
      try { await s.setCallMetadata(meta); } catch (_) {}
      if (this.sessionEpoch !== sessEpoch || this.callEpoch !== callEpoch || this.session !== s) return false;
      const callState: avSession.AVCallState = {
        state: mode === 'incoming' ? avSession.CallState.CALL_STATE_INCOMING : avSession.CallState.CALL_STATE_ACTIVE,
        muted: this.currentMuted
      };
      try { await s.setAVCallState(callState); } catch (_) {}
      if (this.sessionEpoch !== sessEpoch || this.callEpoch !== callEpoch || this.session !== s) return false;
      await s.activate();
      if (this.sessionEpoch !== sessEpoch || this.callEpoch !== callEpoch || this.session !== s) {
        if (this.sessionEpoch !== sessEpoch || this.session !== s) {
          try { await s.deactivate(); } catch (_) {}
        }
        return false;
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  private async updateAvCallState(
    state: NativeVoipCallStateKind,
    muted: boolean
  ): Promise<void> {
    const s = this.session;
    if (!s) return;
    try {
      const avState = state === 'ringing'
        ? avSession.CallState.CALL_STATE_INCOMING
        : state === 'holding'
          ? avSession.CallState.CALL_STATE_HOLDING
          : state === 'disconnected'
            ? avSession.CallState.CALL_STATE_IDLE
            : avSession.CallState.CALL_STATE_ACTIVE;
      await s.setAVCallState({ state: avState, muted: muted });
    } catch (_) {}
  }

  async deactivateVoiceCallSession(): Promise<void> {
    this.sessionEpoch++;
    this.pendingSessionCreate = undefined;
    const s = this.session;
    this.session = undefined;
    this.currentMuted = false;
    this.currentAvState = 'disconnected';
    if (!this.activeVoipCallId) this.currentCallId = '';
    if (!s) return;
    await this.destroySession(s);
  }

  async cleanup(): Promise<void> {
    this.avatarEpoch++;
    if (this.activeVoipCallId || this.currentCallId) {
      await this.reportCallStateChange(this.activeVoipCallId || this.currentCallId, 'disconnected');
    } else {
      this.callEpoch++;
      await this.deactivateVoiceCallSession();
    }
    this.currentCallId = '';
    this.activeVoipCallId = '';
    this.currentMuted = false;
    this.currentAvState = 'disconnected';
    if (this.subscribed && this.hasVoipCallCapability()) {
      try { voipCall.off('voipCallUiEvent', this.uiEventHandler); } catch (_) {}
      this.subscribed = false;
    }
    const pm = this.avatarMap;
    this.avatarMap = undefined;
    if (pm) {
      try { await pm.release(); } catch (_) {}
    }
  }
}

export const nativeVoipCall: NativeVoipCallBridge = new NativeVoipCallBridge();
