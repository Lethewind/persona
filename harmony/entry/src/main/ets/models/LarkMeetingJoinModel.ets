import type { ClientModel } from './ClientModel';
import { Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import {
  buildLarkMeetingJoinRequest,
  decodeLarkMeetingJoinErrorCode,
  isLarkMeetingJoinSupported,
  LARK_MEETING_CALENDAR_GRANT_PATH,
  LARK_MEETING_CONFIGURE_PERMISSIONS_PATH,
  LARK_MEETING_JOIN_PATH,
  larkMeetingJoinPollPath,
  larkMeetingJoinStopPath,
  LARK_MEETING_UPCOMING_PATH,
  type LarkCalendarAccess,
  type LarkMeetingJoinResult,
  type LarkUpcomingMeeting,
  parseLarkMeetingJoin,
  parseLarkUpcomingMeetings,
  shouldHideLarkMeetingJoinForError
} from '../core/LarkMeetingJoin';

/**
 * State coordinator for sending the Feishu / Lark meeting bot into an owner-picked
 * online meeting (`#32149`, `#32152`). Passwords are passed directly per request and never stored.
 */
@ObservedV2
export class LarkMeetingJoinModel {
  @Trace visible: boolean = false;
  @Trace loadingUpcoming: boolean = false;
  @Trace joining: boolean = false;
  @Trace cancelling: boolean = false;
  @Trace enablingPermissions: boolean = false;
  @Trace calendar: LarkCalendarAccess = 'unavailable';
  @Trace upcoming: LarkUpcomingMeeting[] = [];
  @Trace grantPending: boolean = false;
  @Trace grantLink: string = '';
  @Trace activeJoin: LarkMeetingJoinResult | null = null;
  @Trace errorText: string = '';
  @Trace permissionApplyUrl: string = '';

  private ownerKey: string = '';
  private scopeEpoch: number = 0;
  private upcomingSeq: number = 0;
  private grantSeq: number = 0;
  private joinSeq: number = 0;
  private pollSeq: number = 0;
  private cancelSeq: number = 0;
  private permSeq: number = 0;

  reset(): void {
    this.scopeEpoch += 1;
    this.upcomingSeq += 1;
    this.grantSeq += 1;
    this.joinSeq += 1;
    this.pollSeq += 1;
    this.cancelSeq += 1;
    this.permSeq += 1;
    this.ownerKey = '';
    this.visible = false;
    this.loadingUpcoming = false;
    this.joining = false;
    this.cancelling = false;
    this.enablingPermissions = false;
    this.calendar = 'unavailable';
    this.upcoming = [];
    this.grantPending = false;
    this.grantLink = '';
    this.activeJoin = null;
    this.errorText = '';
    this.permissionApplyUrl = '';
  }

  private ensureOwner(model: ClientModel): number {
    const nextKey = String(model.connectionGeneration()) + '|' + model.scope();
    if (this.ownerKey && this.ownerKey !== nextKey) {
      this.reset();
    }
    this.ownerKey = nextKey;
    return this.scopeEpoch;
  }

  private captureGuard(model: ClientModel, epoch: number, isLatest: () => boolean): () => boolean {
    const gen = model.connectionGeneration();
    const scope = model.scope();
    return (): boolean => this.scopeEpoch === epoch && isLatest() && model.owns(gen, scope);
  }

  private handleHttpError(error: Object): void {
    if (error instanceof HttpFailure) {
      const code = decodeLarkMeetingJoinErrorCode(error.code || '');
      if (shouldHideLarkMeetingJoinForError(code)) {
        this.visible = false;
      }
      this.errorText = error.userMessage || error.code || 'failed';
    } else if (error instanceof Error) {
      this.errorText = error.message || 'failed';
    } else {
      this.errorText = 'failed';
    }
  }

  async refreshUpcoming(model: ClientModel): Promise<void> {
    const epoch = this.ensureOwner(model);
    if (!model.connected || !isLarkMeetingJoinSupported(model.features)) {
      this.visible = false;
      return;
    }
    const seq = ++this.upcomingSeq;
    const current = this.captureGuard(model, epoch, (): boolean => this.upcomingSeq === seq);
    this.visible = true;
    this.loadingUpcoming = true;
    this.errorText = '';
    try {
      const res = await model.repo().call(LARK_MEETING_UPCOMING_PATH, 'GET', undefined, '', current);
      if (!current()) return;
      const parsed = parseLarkUpcomingMeetings(res);
      this.calendar = parsed.calendar;
      this.upcoming = parsed.events.slice();
      this.grantPending = parsed.grantPending;
      this.grantLink = parsed.grantLink;
    } catch (error) {
      if (!current()) return;
      this.handleHttpError(error as Object);
    } finally {
      if (this.scopeEpoch === epoch && this.upcomingSeq === seq) this.loadingUpcoming = false;
    }
  }

  async requestCalendarGrant(model: ClientModel): Promise<string> {
    const epoch = this.ensureOwner(model);
    if (!model.connected || !isLarkMeetingJoinSupported(model.features)) return '';
    // Per schema contract: never POST calendar-grant again while grantPending already has grantLink.
    if (this.grantPending && this.grantLink) return this.grantLink;
    const seq = ++this.grantSeq;
    const current = this.captureGuard(model, epoch, (): boolean => this.grantSeq === seq);
    this.errorText = '';
    try {
      const res = await model.repo().call(LARK_MEETING_CALENDAR_GRANT_PATH, 'POST', {}, '', current);
      if (!current()) return '';
      const link = Wire.text(res, 'link');
      if (link) {
        this.grantPending = true;
        this.grantLink = link;
      }
      return link;
    } catch (error) {
      if (!current()) return '';
      this.handleHttpError(error as Object);
      return '';
    }
  }

  async join(
    model: ClientModel,
    rawMeetingNo: string,
    password: string = '',
    eventId: string = ''
  ): Promise<LarkMeetingJoinResult | null> {
    const epoch = this.ensureOwner(model);
    if (!model.connected || !isLarkMeetingJoinSupported(model.features)) return null;
    const body = buildLarkMeetingJoinRequest(rawMeetingNo, password, eventId);
    if (!body) {
      this.errorText = 'invalid_meeting_no';
      return null;
    }
    const seq = ++this.joinSeq;
    this.pollSeq += 1;
    const current = this.captureGuard(model, epoch, (): boolean => this.joinSeq === seq);
    this.joining = true;
    this.errorText = '';
    try {
      const res = await model.repo().call(LARK_MEETING_JOIN_PATH, 'POST', body, '', current);
      if (!current()) return null;
      const result = parseLarkMeetingJoin(res);
      this.pollSeq += 1;
      this.activeJoin = result;
      return result;
    } catch (error) {
      if (!current()) return null;
      this.handleHttpError(error as Object);
      return null;
    } finally {
      if (this.scopeEpoch === epoch && this.joinSeq === seq) this.joining = false;
    }
  }

  async pollOnce(model: ClientModel): Promise<LarkMeetingJoinResult | null> {
    const epoch = this.ensureOwner(model);
    const id = this.activeJoin?.recordingId || '';
    const path = larkMeetingJoinPollPath(id);
    if (!path || !model.connected) return null;
    const seq = ++this.pollSeq;
    const current = this.captureGuard(model, epoch, (): boolean => this.pollSeq === seq);
    try {
      const res = await model.repo().call(path, 'GET', undefined, '', current);
      if (!current()) return null;
      const result = parseLarkMeetingJoin(res);
      this.activeJoin = result;
      return result;
    } catch (error) {
      if (!current()) return null;
      if (error instanceof HttpFailure && error.status === 404 &&
        decodeLarkMeetingJoinErrorCode(error.code || '') === 'join_not_found') {
        this.activeJoin = null;
        return null;
      }
      this.handleHttpError(error as Object);
      return this.activeJoin;
    }
  }

  async cancelWait(model: ClientModel): Promise<boolean> {
    const epoch = this.ensureOwner(model);
    const id = this.activeJoin?.recordingId || '';
    const path = larkMeetingJoinStopPath(id);
    if (!path || !model.connected) return false;
    const seq = ++this.cancelSeq;
    this.pollSeq += 1;
    const current = this.captureGuard(model, epoch, (): boolean => this.cancelSeq === seq);
    this.cancelling = true;
    this.errorText = '';
    try {
      await model.repo().call(path, 'POST', {}, '', current);
      if (!current()) return false;
      this.pollSeq += 1;
      this.activeJoin = {
        recordingId: id,
        state: 'cancelled',
        reason: '',
        message: '',
        giveUpAt: '',
        retryable: false,
        action: 'none'
      };
      return true;
    } catch (error) {
      if (!current()) return false;
      this.handleHttpError(error as Object);
      return false;
    } finally {
      if (this.scopeEpoch === epoch && this.cancelSeq === seq) this.cancelling = false;
    }
  }

  async enableMeetingPermissions(model: ClientModel): Promise<boolean> {
    const epoch = this.ensureOwner(model);
    if (!model.connected) return false;
    const seq = ++this.permSeq;
    const current = this.captureGuard(model, epoch, (): boolean => this.permSeq === seq);
    this.enablingPermissions = true;
    this.errorText = '';
    try {
      const res = await model.repo().call(LARK_MEETING_CONFIGURE_PERMISSIONS_PATH, 'POST', {}, '', current);
      if (!current()) return false;
      const ok = Wire.bool(res, 'ok');
      const reason = Wire.text(res, 'reason');
      this.permissionApplyUrl = Wire.text(res, 'apply_url');
      if (!ok && reason) {
        this.errorText = reason;
      }
      return ok;
    } catch (error) {
      if (!current()) return false;
      this.handleHttpError(error as Object);
      return false;
    } finally {
      if (this.scopeEpoch === epoch && this.permSeq === seq) this.enablingPermissions = false;
    }
  }
}
