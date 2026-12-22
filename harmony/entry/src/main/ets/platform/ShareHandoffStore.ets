import { util } from '@kit.ArkTS';
import { common } from '@kit.AbilityKit';
import { scopeKey } from '../core/Domain';
import { decodeSessionSnapshot } from '../core/SessionSnapshot';
import type {
  ConsumedHandoffToken,
  ShareHandoffClaim,
  ShareHandoffEnvelope,
  ShareTargetOption
} from '../core/ShareExtensionFlow';
import {
  SHARE_HANDOFF_CONSUMED_KEY,
  SHARE_HANDOFF_PREFS_NAME,
  SHARE_HANDOFF_WAL_KEY,
  buildDefaultShareTargets,
  consumeShareHandoffFromStoreState,
  parseConsumedHandoffTokens,
  parseShareHandoffEnvelope,
  serializeConsumedHandoffTokens,
  serializeShareHandoffEnvelope,
  shouldPurgeShareHandoffForHub
} from '../core/ShareExtensionFlow';
import { Wire } from '../models/Wire';
import { LocalStore } from './LocalStore';
import { validHandoffFiles } from './ShareFileAccess';
import { WIDGET_SHARED_DB_NAME, widgetSharedStore } from './WidgetSharedStore';
import type { WidgetStoreMutation } from './WidgetSharedStore';

const CLAIM_KEY = SHARE_HANDOFF_WAL_KEY + '.claim';
const CLAIM_MS = 60 * 1000;
const HANDOFF_KEYS = [SHARE_HANDOFF_WAL_KEY, SHARE_HANDOFF_CONSUMED_KEY, CLAIM_KEY];

function leaseDeadline(current: Record<string, string>): number {
  return Number((current[CLAIM_KEY] || '').split(':')[0]);
}

function filesAvailable(context: common.Context, envelope: ShareHandoffEnvelope): boolean {
  return !envelope.mediaUris.length || validHandoffFiles(envelope.mediaUris, context.applicationInfo.name,
    [context.filesDir, context.cacheDir]);
}

interface StageOutcome {
  staged: boolean;
  reconcileToken?: string;
}

interface ClaimOutcome {
  claim?: ShareHandoffClaim;
  reconcileToken?: string;
}

/**
 * Persist a confirmed ShareExtension handoff envelope into the multi-process SQLite WAL store
 * so EntryAbility picks it up cleanly on cold start or foreground transition.
 */
export async function stageShareHandoff(
  context: common.Context,
  envelope: ShareHandoffEnvelope
): Promise<boolean> {
  if (!context || !envelope || !envelope.token) return false;
  try {
    const serialized = serializeShareHandoffEnvelope(envelope);
    for (let attempt = 0; attempt < 2; attempt++) {
      const outcome = await widgetSharedStore.update<StageOutcome>(
        context,
        HANDOFF_KEYS,
        (current: Record<string, string>): WidgetStoreMutation<StageOutcome> => {
          const now = Date.now();
          const writes: Record<string, string> = {};
          const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
          const pending = parseShareHandoffEnvelope(raw, now);
          const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
          const next = parseShareHandoffEnvelope(serialized, now);
          if (leaseDeadline(current) > now) return { writes: writes, result: { staged: false } };
          if (raw && !pending) {
            const expired = parseShareHandoffEnvelope(raw, now, true);
            if (expired && expired.targetProfileId &&
              !consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === expired.token)) {
              return { writes: writes, result: { staged: false, reconcileToken: expired.token } };
            }
            writes[SHARE_HANDOFF_WAL_KEY] = '';
          }
          writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
          // Never replace another live review or revive a consumed token.
          if (!next || pending || consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === next.token) ||
            !filesAvailable(context, next)) return { writes: writes, result: { staged: false } };
          writes[CLAIM_KEY] = '';
          writes[SHARE_HANDOFF_WAL_KEY] = serializeShareHandoffEnvelope(next);
          return { writes: writes, result: { staged: true } };
        },
        SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true
      );
      if (outcome.reconcileToken) {
        if (await cancelShareHandoff(context, outcome.reconcileToken) === 'retry') return false;
        continue;
      }
      return outcome.staged;
    }
    return false;
  } catch (_) {
    return false;
  }
}

type Withdrawal = 'withdrawn' | 'delivered' | 'retry';

interface CancelReservation {
  outcome: Withdrawal | 'reserved';
  raw?: string;
  review?: ShareHandoffEnvelope;
  lease?: string;
}

/** A failed launch must confirm withdrawal before staging a replacement. */
export async function cancelShareHandoff(context: common.Context, token: string): Promise<Withdrawal> {
  if (!token) return 'retry';
  let reservedLease = '';
  let finalized = false;
  try {
    // Phase 1: Atomically claim a cancellation lease BEFORE inspecting persona.db so no reader
    // can claim/commit this envelope while we check the receipt, and terminal absence/expiry
    // never traps withdrawal in an infinite retry loop.
    const reservation = await widgetSharedStore.update<CancelReservation>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<CancelReservation> => {
        const writes: Record<string, string> = {};
        const now = Date.now();
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        if (consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === token)) {
          return { writes: writes, result: { outcome: 'delivered' } };
        }
        const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
        const activeLease = leaseDeadline(current) > now;
        if (!raw) {
          if (activeLease) return { writes: writes, result: { outcome: 'retry' } };
          if (current[CLAIM_KEY]) writes[CLAIM_KEY] = '';
          return { writes: writes, result: { outcome: 'withdrawn' } };
        }
        const review = parseShareHandoffEnvelope(raw, now, true);
        if (!review) {
          if (activeLease) return { writes: writes, result: { outcome: 'retry' } };
          writes[SHARE_HANDOFF_WAL_KEY] = '';
          if (current[CLAIM_KEY]) writes[CLAIM_KEY] = '';
          return { writes: writes, result: { outcome: 'withdrawn' } };
        }
        if (review.token !== token) {
          // A newer envelope owns the WAL; never disturb it.
          return { writes: writes, result: { outcome: 'withdrawn' } };
        }
        if (activeLease) return { writes: writes, result: { outcome: 'retry' } };
        const lease = String(now + CLAIM_MS) + ':cancel:' + util.generateRandomUUID();
        writes[CLAIM_KEY] = lease;
        return { writes: writes, result: { outcome: 'reserved', raw: raw, review: review, lease: lease } };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
    if (reservation.outcome !== 'reserved' || !reservation.lease || !reservation.review || reservation.raw === undefined) {
      return reservation.outcome === 'reserved' ? 'retry' : reservation.outcome;
    }
    reservedLease = reservation.lease;
    // Phase 2: Reconcile the durable receipt in persona.db while holding the cancellation lease.
    let accepted = false;
    if (reservation.review.targetProfileId) {
      const scope = scopeKey({
        groupId: reservation.review.targetProfileId,
        managerId: reservation.review.targetManagerId
      });
      const local = new LocalStore('persona.db');
      try {
        await local.open(context);
        accepted = await local.get('share-receipt:' + scope) === token;
      } finally {
        await local.close();
      }
    }
    // Phase 3: Finalize only if we still hold the exact cancellation lease continuously.
    const outcome = await widgetSharedStore.update<Withdrawal>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<Withdrawal> => {
        const writes: Record<string, string> = {};
        const now = Date.now();
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        if (consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === token)) {
          return { writes: writes, result: 'delivered' };
        }
        if (current[CLAIM_KEY] !== reservedLease || current[SHARE_HANDOFF_WAL_KEY] !== reservation.raw) {
          return { writes: writes, result: 'retry' };
        }
        if (accepted) {
          consumed.push({ token: token, consumedAtMs: now });
          writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
        }
        writes[SHARE_HANDOFF_WAL_KEY] = '';
        writes[CLAIM_KEY] = '';
        return { writes: writes, result: accepted ? 'delivered' : 'withdrawn' };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
    finalized = true;
    return outcome;
  } catch (_) {
    return 'retry';
  } finally {
    if (reservedLease && !finalized) {
      try {
        await widgetSharedStore.update<void>(context, HANDOFF_KEYS,
          (current: Record<string, string>): WidgetStoreMutation<void> => {
            const writes: Record<string, string> = {};
            if (current[CLAIM_KEY] === reservedLease) writes[CLAIM_KEY] = '';
            return { writes: writes, result: undefined };
          }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
      } catch (_) {}
    }
  }
}

// Compare the full lease, not just the token: a delayed callback must not finish a retry's claim.
async function finishClaim(context: common.Context, token: string, lease: string, accepted: boolean): Promise<boolean> {
  try {
    return await widgetSharedStore.update<boolean>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<boolean> => {
        const writes: Record<string, string> = {};
        if (current[CLAIM_KEY] !== lease) return { writes: writes, result: false };
        writes[CLAIM_KEY] = '';
        if (!accepted) return { writes: writes, result: true };
        const decision = consumeShareHandoffFromStoreState(current[SHARE_HANDOFF_WAL_KEY],
          current[SHARE_HANDOFF_CONSUMED_KEY], token, Date.now());
        writes[SHARE_HANDOFF_WAL_KEY] = decision.nextEnvelopeRaw;
        writes[SHARE_HANDOFF_CONSUMED_KEY] = decision.nextConsumedRaw;
        return { writes: writes, result: !!decision.envelope };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
  } catch (_) {
    return false;
  }
}

export interface ShareHandoffReader {
  profileId: string;
  managerId: string;
  retryAt: (deadline: number) => void;
}

/** Reserve a review without consuming it. A crashed reader loses its lease, not its draft. */
export async function claimPendingShareHandoff(
  context: common.Context,
  expectedToken: string = '',
  reader?: ShareHandoffReader
): Promise<ShareHandoffClaim | undefined> {
  if (!context) return undefined;
  try {
    const outcome = await widgetSharedStore.update<ClaimOutcome>(context, HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<ClaimOutcome> => {
        const writes: Record<string, string> = {};
        const now = Date.now();
        const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
        const envelope = parseShareHandoffEnvelope(raw, now);
        if (envelope && expectedToken && expectedToken !== envelope.token) return { writes: writes, result: {} };
        const deadline = leaseDeadline(current);
        if (deadline > now) {
          if (envelope) reader?.retryAt(deadline);
          return { writes: writes, result: {} };
        }
        const consumed = parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], now);
        if (!envelope || consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === envelope.token) ||
          !filesAvailable(context, envelope)) {
          const evicting = envelope || parseShareHandoffEnvelope(raw, now, true);
          if (evicting && evicting.targetProfileId &&
            !consumed.some((entry: ConsumedHandoffToken): boolean => entry.token === evicting.token)) {
            // Reconcile any committed persona.db receipt BEFORE evicting the expired/unreadable WAL.
            return { writes: writes, result: { reconcileToken: evicting.token } };
          }
          if (current[SHARE_HANDOFF_WAL_KEY]) writes[SHARE_HANDOFF_WAL_KEY] = '';
          if (current[CLAIM_KEY]) writes[CLAIM_KEY] = '';
          if (current[SHARE_HANDOFF_CONSUMED_KEY]) writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(consumed);
          return { writes: writes, result: {} };
        }
        // An unpaired or Demo launch must not leave a default review for a later account.
        if (!envelope.targetProfileId) {
          writes[SHARE_HANDOFF_WAL_KEY] = '';
          writes[CLAIM_KEY] = '';
          if (!reader || !reader.profileId || reader.profileId === 'demo') return { writes: writes, result: {} };
          envelope.targetProfileId = reader.profileId;
          envelope.targetManagerId = reader.managerId;
          const bound = serializeShareHandoffEnvelope(envelope);
          if (!parseShareHandoffEnvelope(bound, now)) return { writes: writes, result: {} };
          writes[SHARE_HANDOFF_WAL_KEY] = bound;
        }
        const until = Math.min(now + CLAIM_MS, envelope.expiresAtMs);
        const lease = String(until) + ':' + util.generateRandomUUID();
        writes[CLAIM_KEY] = lease;
        const token = envelope.token;
        const finish = async (accepted: boolean): Promise<boolean> => {
          const finished = await finishClaim(context, token, lease, accepted);
          // A slow chat load can outlive this reader's own lease. Use the same foreground
          // timer as a competing reader, also recovering a failed WAL acknowledgement.
          if (Date.now() < envelope.expiresAtMs && ((accepted && !finished) || (!accepted && Date.now() >= until))) {
            reader?.retryAt(until);
          }
          return finished;
        };
        const claim: ShareHandoffClaim = {
          envelope: envelope, until: until,
          acknowledge: (): Promise<boolean> => finish(true),
          release: (): Promise<boolean> => finish(false)
        };
        return { writes: writes, result: { claim: claim } };
      }, SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true);
    if (outcome.reconcileToken) {
      await cancelShareHandoff(context, outcome.reconcileToken);
      return undefined;
    }
    return outcome.claim;
  } catch (_) {
    return undefined;
  }
}

/**
 * Purge any WAL-staged share handoff envelope belonging to a deleted/forgotten Hub.
 */
export async function purgeShareHandoffsForHub(
  context: common.Context,
  hubId: string,
  clearUnscoped: boolean = false
): Promise<void> {
  if (!context) return;
  try {
    await widgetSharedStore.update<void>(
      context,
      HANDOFF_KEYS,
      (current: Record<string, string>): WidgetStoreMutation<void> => {
        const raw = current[SHARE_HANDOFF_WAL_KEY] || '';
        const writes: Record<string, string> = {};
        if (shouldPurgeShareHandoffForHub(raw, hubId, clearUnscoped, Date.now())) {
          writes[SHARE_HANDOFF_WAL_KEY] = '';
          writes[CLAIM_KEY] = '';
        }
        writes[SHARE_HANDOFF_CONSUMED_KEY] = serializeConsumedHandoffTokens(
          parseConsumedHandoffTokens(current[SHARE_HANDOFF_CONSUMED_KEY], Date.now()));
        return { writes: writes, result: undefined };
      },
      SHARE_HANDOFF_PREFS_NAME, WIDGET_SHARED_DB_NAME, true
    );
  } catch (_) {}
}

/**
 * Load paired Hub profile and cached active session targets from LocalStore without touching the network.
 */
export async function loadShareTargetsFromLocalStore(context: common.Context): Promise<ShareTargetOption[]> {
  if (!context) return buildDefaultShareTargets();
  const local = new LocalStore('persona.db');
  try {
    if (!canIUse('SystemCapability.DistributedDataManager.RelationalStore.Core')) return buildDefaultShareTargets();
    await local.open(context);
    const saved = Wire.parse(await local.get('profiles'));
    const profileRows = Wire.rows(saved, 'profiles');
    const activeId = Wire.text(saved, 'active');
    let activeRow = profileRows.find((item: Record<string, Object>): boolean => Wire.text(item, 'id') === activeId);
    if (!activeRow && profileRows.length > 0) activeRow = profileRows[0];

    const profileId = activeRow ? Wire.text(activeRow, 'id') : '';
    const profileName = activeRow ? Wire.text(activeRow, 'name', profileId) : '';
    const managerId = activeRow ? Wire.text(activeRow, 'manager') : '';

    const sessions: ShareTargetOption[] = [];
    if (profileId) {
      const scope = scopeKey({ groupId: profileId, managerId: managerId });
      const snapRaw = await local.get('snapshot:' + scope);
      const snap = decodeSessionSnapshot(snapRaw);
      if (snap) {
        const rows = Wire.rows(snap, 'sessions');
        for (let i = 0; i < rows.length && sessions.length < 7; i++) {
          const row = rows[i];
          const data = Wire.parse(Wire.text(row, 'raw', '{}'));
          if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant')) continue;
          const machineId = Wire.text(row, 'machine');
          const sessionId = Wire.text(row, 'session', Wire.text(row, 'id'));
          if (!machineId || !sessionId) continue;
          const title = Wire.text(row, 'title', sessionId);
          const subtitle = Wire.text(data, 'machine_name', machineId);
          sessions.push({
            id: 'session:' + machineId + ':' + sessionId,
            kind: 'session',
            label: title,
            subtitle: subtitle,
            profileId: profileId,
            managerId: managerId,
            machineId: machineId,
            sessionId: sessionId
          });
        }
      }
    }
    return buildDefaultShareTargets(profileId, profileName, managerId, sessions);
  } catch (_) {
    return buildDefaultShareTargets();
  } finally {
    try { await local.close(); } catch (_) {}
  }
}
