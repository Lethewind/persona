import { common } from '@kit.AbilityKit';
import { i18n } from '@kit.LocalizationKit';
import {
  applyWeeklyReviewWalkthroughCommand,
  classifyWeeklyReviewMeetingError,
  parseWeeklyReview,
  parseWeeklyReviewList,
  parseWeeklyReviewSettings,
  serializeWeeklyReviewMeetingPick,
  serializeWeeklyReviewSettings,
  weeklyReviewPageScript
} from '../core/WeeklyReview';
import type {
  ReviewMeetingPickChoice,
  ReviewSettingsState,
  ReviewSlidePage,
  ReviewSummaryEntry,
  WeeklyReviewEntry
} from '../core/WeeklyReview';
import type { UrgentCallTranscriptLine } from '../core/UrgentCallSession';
import { tr } from '../design/Strings';
import { HttpFailure } from '../platform/HubTransport';
import { NativeDictation } from '../platform/NativeDictation';
import type { DictationListener } from '../platform/NativeDictation';
import { nativeReadAloud } from '../platform/NativeReadAloud';
import { ClientModel } from './ClientModel';
import { urgentCallCenter } from './UrgentCallCenter';
import { Wire } from './Wire';

const REVIEWS_PATH: string = '/api/v1/weekly-reviews';
const SETTINGS_PATH: string = '/api/v1/weekly-review/settings';

@ObservedV2
export class WeeklyReviewModel {
  @Trace reviews: ReviewSummaryEntry[] = [];
  @Trace selected: WeeklyReviewEntry | undefined = undefined;
  @Trace settings: ReviewSettingsState | undefined = undefined;
  @Trace loading: boolean = false;
  @Trace preparing: boolean = false;
  @Trace savingSettings: boolean = false;
  @Trace pickingMeeting: boolean = false;
  @Trace unsupported: boolean = false;
  @Trace error: string = '';
  @Trace meetingError: string = '';

  // Walkthrough / Call state
  @Trace walkthroughActive: boolean = false;
  @Trace slideIndex: number = 0;
  @Trace voicePlaying: boolean = false;
  @Trace voiceListening: boolean = false;
  @Trace voicePreview: string = '';
  @Trace detourPending: boolean = false;
  @Trace detourQuestion: string = '';
  @Trace detourAnswer: string = '';
  @Trace captions: UrgentCallTranscriptLine[] = [];
  @Trace boundCallId: string = '';

  private ownerModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundGeneration: number = -1;
  private boundDemo: boolean = false;
  private scopeEpoch: number = 0;
  private readSeq: number = 0;
  private settingsSeq: number = 0;
  private abilityContext: common.UIAbilityContext | undefined = undefined;
  private dictation: NativeDictation | undefined = undefined;
  private nextCaptionId: number = 1;
  private autoAdvanceTimer: number = -1;

  private ensureOwner(model: ClientModel): number {
    const scope = model.scope();
    const generation = model.connectionGeneration();
    const demo = model.demo;
    if (
      this.ownerModel !== model ||
      this.boundScope !== scope ||
      this.boundGeneration !== generation ||
      this.boundDemo !== demo
    ) {
      this.scopeEpoch++;
      this.readSeq++;
      this.settingsSeq++;
      this.clearAutoAdvance();
      this.stopDictation();
      if (this.voicePlaying || this.walkthroughActive) {
        nativeReadAloud.stop().catch(() => {});
      }
      this.voicePlaying = false;
      this.walkthroughActive = false;
      this.detourPending = false;
      this.detourQuestion = '';
      this.detourAnswer = '';
      this.captions = [];
      this.boundCallId = '';
      this.slideIndex = 0;
      this.ownerModel = model;
      this.boundScope = scope;
      this.boundGeneration = generation;
      this.boundDemo = demo;
      this.reviews = [];
      this.selected = undefined;
      this.settings = undefined;
      this.loading = false;
      this.preparing = false;
      this.savingSettings = false;
      this.pickingMeeting = false;
      this.unsupported = false;
      this.error = '';
      this.meetingError = '';
    }
    return this.scopeEpoch;
  }

  private matchesOwner(model: ClientModel, epoch: number, generation: number, scope: string): boolean {
    return (
      epoch === this.scopeEpoch &&
      this.ownerModel === model &&
      this.boundScope === scope &&
      this.boundGeneration === generation &&
      model.owns(generation, scope)
    );
  }

  bind(model: ClientModel, context?: common.UIAbilityContext): void {
    this.ensureOwner(model);
    if (context) this.abilityContext = context;
  }

  pages(): ReviewSlidePage[] {
    return this.selected ? this.selected.pages : [];
  }

  private clearAutoAdvance(): void {
    if (this.autoAdvanceTimer !== -1) {
      clearTimeout(this.autoAdvanceTimer);
      this.autoAdvanceTimer = -1;
    }
  }

  private stopDictation(): void {
    const run = this.dictation;
    this.dictation = undefined;
    this.voiceListening = false;
    this.voicePreview = '';
    run?.cancel();
  }

  private appendCaption(who: 'persona' | 'owner', text: string): void {
    const clean = (text || '').trim();
    if (!clean) return;
    const next: UrgentCallTranscriptLine = { id: this.nextCaptionId++, who: who, text: clean };
    this.captions = this.captions.concat([next]).slice(-40);
  }

  async loadAll(model: ClientModel, preferredReviewId: string = ''): Promise<void> {
    const epoch = this.ensureOwner(model);
    if (!model.connected && !model.demo) return;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const seq = ++this.readSeq;
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    this.loading = true;
    this.error = '';
    this.meetingError = '';
    this.unsupported = false;
    try {
      const listRaw = await model.repo().call(REVIEWS_PATH, 'GET', {}, '', admit);
      if (!admit() || seq !== this.readSeq) return;
      this.reviews = parseWeeklyReviewList(listRaw);
      const targetId = preferredReviewId || (this.reviews.length > 0 ? this.reviews[0].id : '');
      if (targetId) {
        const revRaw = await model.repo().call(REVIEWS_PATH + '/' + encodeURIComponent(targetId), 'GET', {}, '', admit);
        if (!admit() || seq !== this.readSeq) return;
        this.selected = parseWeeklyReview(revRaw);
      } else {
        this.selected = undefined;
      }
      await this.loadSettings(model);
    } catch (err) {
      if (!admit() || seq !== this.readSeq) return;
      if (err instanceof HttpFailure && err.status === 404) {
        this.unsupported = true;
        this.error = '';
      } else {
        this.error = err instanceof Error ? err.message : 'failed';
      }
    } finally {
      if (epoch === this.scopeEpoch && seq === this.readSeq) {
        this.loading = false;
      }
    }
  }

  async loadReview(model: ClientModel, id: string): Promise<WeeklyReviewEntry | undefined> {
    const epoch = this.ensureOwner(model);
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const seq = ++this.readSeq;
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    this.loading = true;
    this.error = '';
    this.meetingError = '';
    try {
      const raw = await model.repo().call(REVIEWS_PATH + '/' + encodeURIComponent(id), 'GET', {}, '', admit);
      if (!admit() || seq !== this.readSeq) return undefined;
      const parsed = parseWeeklyReview(raw);
      this.selected = parsed;
      this.slideIndex = 0;
      return parsed;
    } catch (err) {
      if (!admit() || seq !== this.readSeq) return undefined;
      this.error = err instanceof Error ? err.message : 'failed';
      return undefined;
    } finally {
      if (epoch === this.scopeEpoch && seq === this.readSeq) {
        this.loading = false;
      }
    }
  }

  async prepareNow(model: ClientModel): Promise<WeeklyReviewEntry | undefined> {
    const epoch = this.ensureOwner(model);
    if (this.preparing) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    this.preparing = true;
    this.error = '';
    try {
      const raw = await model.repo().call(REVIEWS_PATH, 'POST', {}, '', admit);
      if (!admit()) return undefined;
      const created = parseWeeklyReview(raw);
      if (created) {
        this.readSeq++;
        this.selected = created;
        const listRaw = await model.repo().call(REVIEWS_PATH, 'GET', {}, '', admit);
        if (!admit()) return created;
        this.reviews = parseWeeklyReviewList(listRaw);
      }
      return created;
    } catch (err) {
      if (admit()) {
        this.error = err instanceof Error ? err.message : 'failed';
      }
      return undefined;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.preparing = false;
      }
    }
  }

  async pickMeeting(
    model: ClientModel,
    reviewId: string,
    choice: ReviewMeetingPickChoice,
    at?: string
  ): Promise<boolean> {
    const epoch = this.ensureOwner(model);
    if (this.pickingMeeting) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    this.pickingMeeting = true;
    this.meetingError = '';
    try {
      const payload = serializeWeeklyReviewMeetingPick(choice, at);
      const raw = await model.repo().call(
        REVIEWS_PATH + '/' + encodeURIComponent(reviewId) + '/meeting',
        'POST',
        payload,
        '',
        admit
      );
      if (!admit()) return false;
      const updated = parseWeeklyReview(raw);
      if (updated) {
        this.readSeq++;
        this.selected = updated;
      }
      // On live hubs, wait for the incoming urgent_call ring to be answered so there is no double audio.
      if (choice === 'call' && model.demo && this.selected && this.selected.pages.length > 0) {
        this.startWalkthrough(model, this.selected, '');
      }
      return true;
    } catch (err) {
      if (!admit()) return false;
      if (err instanceof HttpFailure) {
        const msg = err.userMessage || err.code || err.message || '';
        this.meetingError = classifyWeeklyReviewMeetingError(err.status, msg);
        if (this.meetingError === 'weekly_review_err_slot_gone') {
          void this.loadReview(model, reviewId);
        }
      } else {
        this.meetingError = 'failed';
      }
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.pickingMeeting = false;
      }
    }
  }

  async loadSettings(model: ClientModel): Promise<ReviewSettingsState | undefined> {
    const epoch = this.ensureOwner(model);
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const seq = ++this.settingsSeq;
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    try {
      const raw = await model.repo().call(SETTINGS_PATH, 'GET', {}, '', admit);
      if (!admit() || seq !== this.settingsSeq) return undefined;
      const parsed = parseWeeklyReviewSettings(raw);
      this.settings = parsed;
      return parsed;
    } catch (_) {
      return undefined;
    }
  }

  async saveSettings(model: ClientModel, next: ReviewSettingsState): Promise<boolean> {
    const epoch = this.ensureOwner(model);
    if (this.savingSettings) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const admit = (): boolean => this.matchesOwner(model, epoch, generation, scope);
    this.savingSettings = true;
    this.error = '';
    try {
      const body = serializeWeeklyReviewSettings(next);
      const raw = await model.repo().call(SETTINGS_PATH, 'PUT', body, '', admit);
      if (!admit()) return false;
      this.settingsSeq++;
      this.settings = parseWeeklyReviewSettings(raw);
      return true;
    } catch (err) {
      if (admit()) {
        this.error = err instanceof Error ? err.message : 'failed';
      }
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.savingSettings = false;
      }
    }
  }

  startWalkthrough(model: ClientModel, review: WeeklyReviewEntry, callId: string = ''): void {
    this.ensureOwner(model);
    this.selected = review;
    this.boundCallId = callId;
    this.walkthroughActive = true;
    this.slideIndex = 0;
    this.detourPending = false;
    this.detourQuestion = '';
    this.detourAnswer = '';
    this.captions = [];
    this.readCurrentSlide();
  }

  turnToSlide(index: number): void {
    const list = this.pages();
    if (index < 0 || index >= list.length) return;
    this.clearAutoAdvance();
    this.slideIndex = index;
    this.detourQuestion = '';
    this.detourAnswer = '';
    if (this.walkthroughActive) {
      this.readCurrentSlide();
    }
  }

  readCurrentSlide(): void {
    const list = this.pages();
    if (list.length === 0 || this.slideIndex < 0 || this.slideIndex >= list.length) return;
    const page = list[this.slideIndex];
    const line = weeklyReviewPageScript(page);
    if (!line) return;
    this.voicePlaying = true;
    this.appendCaption('persona', line);
    const locale = this.ownerModel?.language === 'default' ? undefined : this.ownerModel?.language;
    nativeReadAloud.speak(
      this.abilityContext,
      line,
      page.title || tr('weekly_review_title'),
      'weekly-review-slide-' + String(this.slideIndex),
      locale
    ).catch(() => {});
  }

  pauseVoice(): void {
    this.clearAutoAdvance();
    this.voicePlaying = false;
    nativeReadAloud.stop().catch(() => {});
  }

  async handleVoiceCommand(model: ClientModel, spokenText: string): Promise<void> {
    const clean = (spokenText || '').trim();
    if (!clean) return;
    this.ownerModel = model;
    this.appendCaption('owner', clean);
    const list = this.pages();
    const res = applyWeeklyReviewWalkthroughCommand(this.slideIndex, list.length, clean);
    if (res.action === 'stop') {
      this.appendCaption('persona', tr('weekly_review_walk_goodbye'));
      await this.stopWalkthrough();
      return;
    }
    if (res.action === 'repeat') {
      this.readCurrentSlide();
      return;
    }
    if (res.action === 'advance' || res.action === 'rewind') {
      this.turnToSlide(res.nextIndex);
      return;
    }
    if (res.action === 'detour' && res.question) {
      await this.askOpenQuestion(model, res.question);
    }
  }

  async askOpenQuestion(model: ClientModel, question: string): Promise<string> {
    const clean = (question || '').trim();
    if (!clean) return '';
    this.ownerModel = model;
    this.pauseVoice();
    this.detourPending = true;
    this.detourQuestion = clean;
    this.detourAnswer = '';
    this.appendCaption('persona', tr('weekly_review_detour_checking'));

    let answerText = '';
    try {
      const reviewTitle = this.selected ? this.selected.title : tr('weekly_review_title');
      if (model.demo) {
        const page = this.pages()[this.slideIndex];
        answerText = tr('weekly_review_detour_demo_reply')
          .replace('{title}', page ? page.title : reviewTitle)
          .replace('{question}', clean);
      } else {
        const activeCall = urgentCallCenter.activeCall;
        const useCallConv = !!activeCall && !!activeCall.machine_id && !!activeCall.conversation_id;
        const machine = useCallConv ? activeCall!.machine_id : (model.mainMachineId || model.selected.machine);
        const conv = useCallConv ? activeCall!.conversation_id : (model.mainId || model.selected.session || model.selected.id);
        if (machine && conv) {
          const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(conv) + '/messages';
          await model.repo().call(path, 'POST', Wire.payload(['text'], [useCallConv ? clean : ('[' + reviewTitle + '] ' + clean)]));
          answerText = tr('weekly_review_detour_sent_reply');
        } else {
          answerText = tr('weekly_review_detour_sent_reply');
        }
      }
    } catch (_) {
      answerText = tr('weekly_review_detour_failed');
    } finally {
      this.detourPending = false;
      this.detourAnswer = answerText;
    }

    if (answerText) {
      this.appendCaption('persona', answerText);
      const locale = model.language === 'default' ? undefined : model.language;
      nativeReadAloud.speak(this.abilityContext, answerText, tr('weekly_review_title'), 'weekly-review-detour', locale)
        .catch(() => {});
    }
    return answerText;
  }

  startVoiceCommandListen(model: ClientModel): void {
    this.ownerModel = model;
    if (this.voiceListening) return;
    const context = this.abilityContext;
    if (!context) return;
    this.pauseVoice();
    this.stopDictation();
    const locale = model.language === 'default' || !model.language ? i18n.getSystemLanguage() : model.language;
    const listener: DictationListener = {
      listening: (): void => { this.voiceListening = true; },
      preview: (text: string): void => { this.voicePreview = text; },
      completed: (text: string): void => {
        this.voiceListening = false;
        this.voicePreview = '';
        this.dictation = undefined;
        void this.handleVoiceCommand(model, text);
      },
      failed: (_key: string): void => {
        this.voiceListening = false;
        this.voicePreview = '';
        this.dictation = undefined;
      },
      cancelled: (): void => {
        this.voiceListening = false;
        this.voicePreview = '';
        this.dictation = undefined;
      }
    };
    const run = new NativeDictation(listener, 'weekly-review');
    this.dictation = run;
    this.voiceListening = true;
    run.start(context, locale).catch(() => {
      this.voiceListening = false;
    });
  }

  stopVoiceCommandListen(): void {
    if (!this.dictation) {
      this.voiceListening = false;
      return;
    }
    this.dictation.finish();
  }

  async stopWalkthrough(): Promise<void> {
    this.clearAutoAdvance();
    this.stopDictation();
    this.voicePlaying = false;
    this.walkthroughActive = false;
    nativeReadAloud.stop().catch(() => {});
    const callId = this.boundCallId;
    this.boundCallId = '';
    if (callId && urgentCallCenter.activeCall && urgentCallCenter.activeCall.id === callId) {
      await urgentCallCenter.hangUp();
    }
  }
}

export const weeklyReviewModel: WeeklyReviewModel = new WeeklyReviewModel();
