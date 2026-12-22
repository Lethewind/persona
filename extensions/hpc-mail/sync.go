package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxCatchupPages         = 20
	maxCatchupDetailFetches = 50
)

func (a *app) syncAccountMeta(ctx context.Context) error {
	epoch, metaSeq := a.beginMetaRefresh()
	snap := a.snapshot()
	if !snap.client.configured() {
		return errNotConfigured
	}
	me, err := snap.client.getMe(ctx)
	if err != nil {
		if errors.Is(err, errUnauthorized) || errors.Is(err, errForbidden) {
			a.clearAccountAuthIfCurrent(epoch, metaSeq, err)
			return err
		}
		a.recordStatusErrorForEpoch(epoch, err, false, false)
		return err
	}
	if !me.Key.hasScope("mail.read") {
		scopeErr := fmt.Errorf("%w: API key lacks required mail.read scope", errForbidden)
		a.clearAccountAuthStatusIfCurrent(epoch, metaSeq, scopeErr, true, false)
		return scopeErr
	}

	var owned, shared []mailbox
	hasMailboxRead := me.Key.hasScope("mailbox.read")
	if hasMailboxRead {
		owned, err = snap.client.listOwnedMailboxes(ctx, "", "")
		if err != nil {
			if errors.Is(err, errUnauthorized) || errors.Is(err, errForbidden) {
				a.clearAccountAuthIfCurrent(epoch, metaSeq, err)
				return err
			}
			a.recordStatusErrorForEpoch(epoch, err, false, false)
			return err
		}
		// Always fetch shared mailboxes when mailbox.read is available so include_shared=false can prove non-ownership.
		shared, err = snap.client.listSharedMailboxes(ctx, "", "")
		if err != nil {
			if errors.Is(err, errUnauthorized) || errors.Is(err, errForbidden) {
				a.clearAccountAuthIfCurrent(epoch, metaSeq, err)
				return err
			}
			a.recordStatusErrorForEpoch(epoch, err, false, false)
			return err
		}
	}

	policy := newIsolationPolicy(snap.cfg, &me, hasMailboxRead, owned, shared)
	scopeFP := accountScopeFingerprint(snap.cfg.BaseURL, &me, snap.client.apiKey, policy)
	newEpoch, ok := a.updateAccountState(epoch, metaSeq, &me, hasMailboxRead, owned, shared, policy, scopeFP)
	if !ok {
		return a.currentAuthBarrierError()
	}
	if !policy.canDetermineScope() {
		scopeErr := fmt.Errorf("%w: %w", errForbidden, policy.scopeError())
		a.clearAccountAuthStatusIfCurrent(newEpoch, metaSeq, scopeErr, false, true)
		return scopeErr
	}
	a.publishInboxFromStore(newEpoch, time.Now().UTC())
	return nil
}

func (a *app) syncOnce(ctx context.Context) (added int, err error) {
	added, _, err = a.syncOnceMore(ctx)
	return added, err
}

func (a *app) syncOnceMore(ctx context.Context) (added int, more bool, err error) {
	added, more, _, err = a.syncOnceDetailed(ctx)
	return added, more, err
}

func (a *app) syncOnceDetailed(ctx context.Context) (added int, more bool, stalled bool, err error) {
	if err := a.syncAccountMeta(ctx); err != nil {
		return 0, false, false, err
	}
	snap := a.snapshot()
	if snap.store == nil || snap.scopeFP == "" {
		return 0, false, false, errors.New("state store not initialized")
	}

	now := a.nowUTC()
	if pErr := a.promoteCollectedAndClear(snap, now); pErr != nil {
		a.recordStatusErrorForEpoch(snap.authEpoch, pErr, false, false)
		return 0, false, false, pErr
	}
	if rErr := a.reconcilePending(snap, now); rErr != nil {
		a.recordStatusErrorForEpoch(snap.authEpoch, rErr, false, false)
		return 0, false, false, rErr
	}
	a.publishInboxFromStore(snap.authEpoch, now)

	// Single detail fetch budget shared across dynamic-address backfill and global catchup in this round.
	budget := maxCatchupDetailFetches

	sc := snap.store.snapshot(snap.scopeFP)
	if !sc.Initialized {
		added, err = a.initializeBaseline(ctx, snap, &budget)
		if err != nil {
			a.recordStatusErrorForEpoch(snap.authEpoch, err, false, false)
			return 0, false, false, err
		}
		a.publishInboxFromStore(snap.authEpoch, a.nowUTC())
		a.recordStatusOKForEpoch(snap.authEpoch, a.nowUTC(), false)
		if added > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
			_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
		}
		return added, false, false, nil
	}

	// Backfill newly added or recovery-due addresses using exact ID dedup before advancing global AfterID.
	newAddrs := a.dueSyncAddresses(sc, snap.policy.activeAddresses(), now)
	var extraAdded int
	if len(newAddrs) > 0 {
		n, m, st, addrErr := a.compensateNewAddresses(ctx, snap, newAddrs, &budget)
		extraAdded += n
		a.publishInboxFromStore(snap.authEpoch, a.nowUTC())
		if addrErr != nil {
			a.recordStatusErrorForEpoch(snap.authEpoch, addrErr, false, false)
			if extraAdded > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
				_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
			}
			return extraAdded, m, st, addrErr
		}
		if m {
			a.recordStatusOKForEpoch(snap.authEpoch, a.nowUTC(), false)
			if extraAdded > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
				_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
			}
			return extraAdded, true, st, nil
		}
	}

	compAdded, more, stalled, err := a.compensate(ctx, snap, &budget)
	added = extraAdded + compAdded
	a.publishInboxFromStore(snap.authEpoch, time.Now().UTC())
	if err != nil {
		a.recordStatusErrorForEpoch(snap.authEpoch, err, false, false)
		if added > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
			_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
		}
		return added, more, stalled, err
	}
	a.recordStatusOKForEpoch(snap.authEpoch, time.Now().UTC(), false)
	if added > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
		_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	}
	return added, more, stalled, nil
}

func (a *app) initializeBaseline(ctx context.Context, snap appSnapshot, budget *int) (int, error) {
	reqCtx, cancel := a.epochContext(ctx, snap.authEpoch)
	defer cancel()

	q := listMessagesQuery{
		Direction: "inbound",
		Limit:     1,
	}
	applySingleScopeFilter(&q, snap.policy)
	known := snap.policy.activeAddresses()

	if snap.cfg.InitialSyncStrategy == strategyRecentWin {
		q.Since = time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
		q.Limit = snap.cfg.InitialBackfillLimit
		page, err := snap.client.listMessages(reqCtx, q)
		if err != nil {
			if errors.Is(err, errUnauthorized) {
				a.clearAccountAuthIfEpochCurrent(snap.authEpoch, err)
			}
			return 0, err
		}
		if len(page.Items) > 0 {
			entries, scannedIDs, maxSeen, ingErr := a.ingestPage(reqCtx, snap, page.Items, budget, false)
			// Never mark Initialized=true if detail intake aborted (429/auth/cancel), or retry would degrade into full history.
			if ingErr != nil {
				return 0, ingErr
			}
			added, saveErr := a.commitSync(snap, syncCommit{
				MarkInitialized:   true,
				Entries:           entries,
				ExtraScannedIDs:   scannedIDs,
				NewAfterID:        maxSeen,
				KnownAddresses:    known,
				EnforceQueueBound: true,
				Now:               time.Now().UTC(),
			})
			if saveErr != nil {
				return 0, saveErr
			}
			return added, nil
		}
		q.Since = ""
		q.Limit = 1
	}

	page, err := snap.client.listMessages(reqCtx, q)
	if err != nil {
		if errors.Is(err, errUnauthorized) {
			a.clearAccountAuthIfEpochCurrent(snap.authEpoch, err)
		}
		return 0, err
	}
	var headID int64
	if len(page.Items) > 0 {
		headID = page.Items[0].ID
	}
	if _, err := a.commitSync(snap, syncCommit{
		MarkInitialized: true,
		NewAfterID:      headID,
		KnownAddresses:  known,
		Now:             time.Now().UTC(),
	}); err != nil {
		return 0, err
	}
	return 0, nil
}

func diffNewAddresses(known, current []string) []string {
	if len(current) == 0 {
		return nil
	}
	knownSet := make(map[string]struct{}, len(known))
	for _, a := range known {
		knownSet[a] = struct{}{}
	}
	var added []string
	for _, a := range current {
		if _, ok := knownSet[a]; !ok {
			added = append(added, a)
		}
	}
	return added
}

func (a *app) dueSyncAddresses(sc scopeState, active []string, now time.Time) []string {
	if len(active) == 0 {
		return nil
	}
	var due []string
	for _, addr := range active {
		norm := strings.ToLower(strings.TrimSpace(addr))
		if rec := sc.AddrRecovery[norm]; rec != nil && rec.Active {
			if rec.SweepPending || len(rec.PendingRanges) == 0 || rec.NextRetryAt.IsZero() || !now.Before(rec.NextRetryAt) {
				due = append(due, addr)
			}
			continue
		}
		if !containsStringFold(sc.KnownAddresses, addr) {
			due = append(due, addr)
		}
	}
	return due
}

func earliestRecoveryRetry(sc scopeState, active []string) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, addr := range active {
		norm := strings.ToLower(strings.TrimSpace(addr))
		rec := sc.AddrRecovery[norm]
		if rec == nil || !rec.Active || rec.SweepPending || len(rec.PendingRanges) == 0 || rec.NextRetryAt.IsZero() {
			continue
		}
		if !found || rec.NextRetryAt.Before(earliest) {
			earliest = rec.NextRetryAt
			found = true
		}
	}
	return earliest, found
}

func (a *app) recoveryRetryDelay(retryCount int) time.Duration {
	base := a.baseBackoff
	if base <= 0 {
		base = 2 * time.Second
	}
	maxCap := a.maxBackoff
	if maxCap <= 0 {
		maxCap = 60 * time.Second
	}
	delay := base
	for i := 1; i < retryCount && delay < maxCap; i++ {
		delay = min(delay*2, maxCap)
	}
	return delay
}

func (a *app) compensateNewAddresses(ctx context.Context, snap appSnapshot, newAddrs []string, budget *int) (totalAdded int, hasMore bool, stalled bool, err error) {
	reqCtx, cancel := a.epochContext(ctx, snap.authEpoch)
	defer cancel()

	sc := snap.store.snapshot(snap.scopeFP)
	now := a.nowUTC()
	for _, addr := range newAddrs {
		normAddr := strings.ToLower(strings.TrimSpace(addr))
		rec := sc.AddrRecovery[normAddr]
		isRecovering := rec != nil && rec.Active

		var baseAfter int64
		var cursor, originSince string
		var fullBackfill bool
		if isRecovering {
			baseAfter = rec.BaseAfterID
			cursor = rec.NextCursor
			originSince = rec.OriginSince
			fullBackfill = rec.FullBackfill
		} else {
			var ac *catchupState
			if c := sc.AddrCatchup[addr]; c != nil && c.Active {
				ac = c
			} else if c := sc.AddrCatchup[normAddr]; c != nil && c.Active {
				ac = c
			}
			if ac != nil {
				baseAfter = ac.BaseAfterID
				cursor = ac.NextCursor
				originSince = ac.OriginSince
			} else if snap.cfg.InitialSyncStrategy == strategyRecentWin {
				originSince = now.Add(-24 * time.Hour).Format(time.RFC3339)
			}
		}

		completed := false
		for pageIdx := 0; pageIdx < maxCatchupPages; pageIdx++ {
			if reqCtx.Err() != nil {
				if a.currentAuthEpoch() != snap.authEpoch {
					return totalAdded, false, false, a.currentAuthBarrierError()
				}
				return totalAdded, false, false, reqCtx.Err()
			}
			freeSlots, freeBytes, allowedPending := a.pendingCapacity(snap)
			if freeSlots == 0 || freeBytes <= 0 {
				return totalAdded, true, true, nil
			}

			q := listMessagesQuery{
				Direction: "inbound",
				Address:   addr,
				Cursor:    cursor,
				Since:     originSince,
				Limit:     min(100, freeSlots),
			}
			if isRecovering || baseAfter > 0 {
				q.AfterID = baseAfter
				q.HasAfterID = true
			}
			page, err := snap.client.listMessages(reqCtx, q)
			if err != nil {
				if errors.Is(err, errUnauthorized) {
					a.clearAccountAuthIfEpochCurrent(snap.authEpoch, err)
				}
				return totalAdded, false, false, err
			}

			nextCur := ""
			if page.NextCursor != nil {
				nextCur = *page.NextCursor
			}

			// In missing-ID retry mode (!fullBackfill), filter strictly to PendingRanges so older completed IDs
			// trimmed past maxProcessedIDsKeep are never re-enqueued.
			items := page.Items
			if isRecovering && !fullBackfill && len(items) > 0 {
				filtered := make([]messageSummary, 0, len(items))
				for _, it := range items {
					if hasIDInRanges(rec.PendingRanges, it.ID) {
						filtered = append(filtered, it)
					}
				}
				items = filtered
			}

			var entries []storedInboxEntry
			var scannedIDs []int64
			if len(items) > 0 {
				var ingErr error
				entries, scannedIDs, _, ingErr = a.ingestPage(reqCtx, snap, items, budget, true)
				if ingErr != nil {
					return totalAdded, false, false, ingErr
				}
				entryBytes := estimateEntriesRPCBytes(entries, snap.triageRules)
				if len(entries) > 0 && (len(entries) > freeSlots || (entryBytes > freeBytes && allowedPending > 0)) {
					// Backpressure before processing this page: keep cursor paused cleanly without losing items.
					commit := syncCommit{Now: a.nowUTC()}
					if isRecovering {
						commit.UpdateAddrRecovery = normAddr
						commit.NextAddrRecovery = &addrRecoveryState{
							Active:        true,
							BaseAfterID:   baseAfter,
							NextCursor:    cursor,
							OriginSince:   originSince,
							SweepPending:  true,
							FullBackfill:  fullBackfill,
							PendingRanges: slices.Clone(rec.PendingRanges),
							RetryCount:    rec.RetryCount,
							NextRetryAt:   rec.NextRetryAt,
						}
					} else {
						commit.UpdateAddrCursor = addr
						commit.NextAddrCatchup = &catchupState{
							Active:      true,
							BaseAfterID: baseAfter,
							NextCursor:  cursor,
							OriginSince: originSince,
						}
					}
					if _, saveErr := a.commitSync(snap, commit); saveErr != nil {
						return totalAdded, false, false, saveErr
					}
					return totalAdded, true, true, nil
				}
			}

			// Decide termination strictly by nextCursor regardless of empty vs non-empty items.
			nowCommit := a.nowUTC()
			commit := syncCommit{
				Entries:           entries,
				ExtraScannedIDs:   scannedIDs,
				EnforceQueueBound: true,
				Now:               nowCommit,
			}
			if isRecovering {
				commit.UpdateAddrRecovery = normAddr
				nextRec := &addrRecoveryState{
					Active:        true,
					BaseAfterID:   baseAfter,
					NextCursor:    nextCur,
					OriginSince:   originSince,
					SweepPending:  nextCur != "",
					FullBackfill:  fullBackfill && nextCur != "",
					PendingRanges: slices.Clone(rec.PendingRanges),
					RetryCount:    rec.RetryCount,
					NextRetryAt:   rec.NextRetryAt,
				}
				if nextCur == "" {
					nextRec.RetryCount = rec.RetryCount + 1
					nextRec.NextRetryAt = nowCommit.Add(a.recoveryRetryDelay(nextRec.RetryCount))
					commit.CompleteAddress = addr
					completed = true
				}
				commit.NextAddrRecovery = nextRec
			} else {
				commit.UpdateAddrCursor = addr
				if nextCur != "" {
					commit.NextAddrCatchup = &catchupState{
						Active:      true,
						BaseAfterID: baseAfter,
						NextCursor:  nextCur,
						OriginSince: originSince,
					}
				} else {
					commit.NextAddrCatchup = nil
					commit.CompleteAddress = addr
					completed = true
				}
			}
			added, saveErr := a.commitSync(snap, commit)
			if saveErr != nil {
				return totalAdded, false, false, saveErr
			}
			totalAdded += added
			if nextCur == "" {
				break
			}
			cursor = nextCur
			if isRecovering {
				rec = snap.store.snapshot(snap.scopeFP).AddrRecovery[normAddr]
				if rec == nil {
					isRecovering = false
					completed = true
					break
				}
			}
		}
		if !completed {
			return totalAdded, true, false, nil
		}
	}
	return totalAdded, false, false, nil
}

// compensate resumes persisted cursor state across restarts and commits AfterID only once the entire reverse sweep
// reaches the final page without truncation or bounded queue backpressure so older messages are never skipped.
func (a *app) compensate(ctx context.Context, snap appSnapshot, budget *int) (totalAdded int, hasMore bool, stalled bool, err error) {
	reqCtx, cancel := a.epochContext(ctx, snap.authEpoch)
	defer cancel()

	sc := snap.store.snapshot(snap.scopeFP)
	baseAfter := sc.AfterID
	cursor := ""
	highWater := sc.AfterID
	if sc.Catchup != nil && sc.Catchup.Active {
		baseAfter = sc.Catchup.BaseAfterID
		cursor = sc.Catchup.NextCursor
		if sc.Catchup.HighWaterID > highWater {
			highWater = sc.Catchup.HighWaterID
		}
	}

	for pageIdx := 0; pageIdx < maxCatchupPages; pageIdx++ {
		if reqCtx.Err() != nil {
			if a.currentAuthEpoch() != snap.authEpoch {
				return totalAdded, false, false, a.currentAuthBarrierError()
			}
			return totalAdded, false, false, reqCtx.Err()
		}
		freeSlots, freeBytes, allowedPending := a.pendingCapacity(snap)
		if freeSlots == 0 || freeBytes <= 0 {
			return totalAdded, true, true, nil
		}

		q := listMessagesQuery{
			Direction:  "inbound",
			AfterID:    baseAfter,
			HasAfterID: true,
			Cursor:     cursor,
			Limit:      100,
		}
		applySingleScopeFilter(&q, snap.policy)
		page, err := snap.client.listMessages(reqCtx, q)
		if err != nil {
			if errors.Is(err, errUnauthorized) {
				a.clearAccountAuthIfEpochCurrent(snap.authEpoch, err)
			}
			return totalAdded, false, false, err
		}

		entries, scannedIDs, _, ingErr := a.ingestPage(reqCtx, snap, page.Items, budget, false)
		if ingErr != nil {
			// Pause at current page cursor without advancing highWater past unfinished items.
			pauseCatchup := &catchupState{
				Active:      true,
				BaseAfterID: baseAfter,
				NextCursor:  cursor,
				HighWaterID: highWater,
			}
			added, saveErr := a.commitSync(snap, syncCommit{
				Entries:           entries,
				ExtraScannedIDs:   scannedIDs,
				UpdateCatchup:     true,
				NextCatchup:       pauseCatchup,
				EnforceQueueBound: true,
				Now:               time.Now().UTC(),
			})
			if saveErr != nil {
				return totalAdded, false, false, saveErr
			}
			totalAdded += added
			return totalAdded, false, false, ingErr
		}

		// Apply bounded backpressure before committing a page that would exceed count or encoded RPC byte budget.
		entryBytes := estimateEntriesRPCBytes(entries, snap.triageRules)
		if len(entries) > 0 && (len(entries) > freeSlots || (entryBytes > freeBytes && allowedPending > 0)) {
			pauseCatchup := &catchupState{
				Active:      true,
				BaseAfterID: baseAfter,
				NextCursor:  cursor,
				HighWaterID: highWater,
			}
			if _, saveErr := a.commitSync(snap, syncCommit{
				UpdateCatchup: true,
				NextCatchup:   pauseCatchup,
				Now:           time.Now().UTC(),
			}); saveErr != nil {
				return totalAdded, false, false, saveErr
			}
			return totalAdded, true, true, nil
		}

		for _, item := range page.Items {
			if item.ID > highWater {
				highWater = item.ID
			}
		}

		nextCur := ""
		if page.NextCursor != nil {
			nextCur = *page.NextCursor
		}
		commit := syncCommit{
			Entries:           entries,
			ExtraScannedIDs:   scannedIDs,
			UpdateCatchup:     true,
			EnforceQueueBound: true,
			Now:               time.Now().UTC(),
		}
		if nextCur != "" {
			commit.NextCatchup = &catchupState{
				Active:      true,
				BaseAfterID: baseAfter,
				NextCursor:  nextCur,
				HighWaterID: highWater,
			}
		} else {
			commit.NextCatchup = nil
			commit.NewAfterID = highWater
		}
		added, saveErr := a.commitSync(snap, commit)
		if saveErr != nil {
			return totalAdded, false, false, saveErr
		}
		totalAdded += added

		if nextCur == "" {
			return totalAdded, false, false, nil
		}
		cursor = nextCur
	}
	return totalAdded, true, false, nil
}

// ingestPage prioritizes verification messages within the shared round budget and conservatively marks missing
// risk verdicts when the budget is exhausted or detail retrieval fails.
func (a *app) ingestPage(ctx context.Context, snap appSnapshot, items []messageSummary, detailBudget *int, exactDedupOnly bool) (entries []storedInboxEntry, extraSeen []int64, maxSeen int64, err error) {
	ordered := slices.Clone(items)
	slices.SortFunc(ordered, func(x, y messageSummary) int {
		if x.ID < y.ID {
			return -1
		}
		if x.ID > y.ID {
			return 1
		}
		return 0
	})

	candidates := make([]messageSummary, 0, len(ordered))
	for _, item := range ordered {
		if item.ID > maxSeen {
			maxSeen = item.ID
		}
		if exactDedupOnly {
			if snap.store.hasExactID(snap.scopeFP, item.ID) {
				continue
			}
		} else {
			if snap.store.isProcessed(snap.scopeFP, item.ID) {
				continue
			}
		}
		if !snap.policy.allowsAddress(item.Address) {
			extraSeen = append(extraSeen, item.ID)
			continue
		}
		candidates = append(candidates, item)
	}

	// Prioritize verification emails for detail/risk checks so regular mail cannot crowd out risk inspection.
	fetchOrder := make([]int, 0, len(candidates))
	for i, c := range candidates {
		if strings.TrimSpace(c.VerificationCode) != "" || strings.TrimSpace(c.VerificationLink) != "" {
			fetchOrder = append(fetchOrder, i)
		}
	}
	for i, c := range candidates {
		if strings.TrimSpace(c.VerificationCode) == "" && strings.TrimSpace(c.VerificationLink) == "" {
			fetchOrder = append(fetchOrder, i)
		}
	}

	details := make(map[int64]*messageDetail, len(candidates))
	for _, idx := range fetchOrder {
		if ctx.Err() != nil {
			return nil, nil, maxSeen, ctx.Err()
		}
		if *detailBudget <= 0 {
			break
		}
		*detailBudget--
		item := candidates[idx]
		d, _, gErr := snap.client.getMessage(ctx, item.ID, "")
		if gErr != nil {
			if ctx.Err() != nil {
				return nil, nil, maxSeen, ctx.Err()
			}
			if errors.Is(gErr, errUnauthorized) {
				a.clearAccountAuthIfEpochCurrent(snap.authEpoch, gErr)
				return nil, nil, maxSeen, gErr
			}
			var rl *rateLimitError
			if errors.As(gErr, &rl) {
				return nil, nil, maxSeen, gErr
			}
			// Resource-level 403 or transient detail error leaves detail nil -> buildStoredInboxEntry sets RiskUnknown=true -> FYI.
			continue
		}
		cp := d
		details[item.ID] = &cp
	}

	entries = make([]storedInboxEntry, 0, len(candidates))
	for _, item := range candidates {
		entries = append(entries, buildStoredInboxEntry(item, details[item.ID], snap.cfg.RedactSensitiveFields))
	}
	return entries, extraSeen, maxSeen, nil
}

func (a *app) refreshAndPromoteBeforeWait(ctx context.Context) (appSnapshot, error) {
	if err := a.syncAccountMeta(ctx); err != nil {
		return appSnapshot{}, err
	}
	snap := a.snapshot()
	if snap.store == nil || snap.scopeFP == "" || !snap.client.configured() {
		return snap, errNotConfigured
	}
	now := time.Now().UTC()
	if pErr := a.promoteCollectedAndClear(snap, now); pErr != nil {
		a.recordStatusErrorForEpoch(snap.authEpoch, pErr, false, false)
		return snap, pErr
	}
	if rErr := a.reconcilePending(snap, now); rErr != nil {
		a.recordStatusErrorForEpoch(snap.authEpoch, rErr, false, false)
		return snap, rErr
	}
	a.publishInboxFromStore(snap.authEpoch, now)
	return snap, nil
}

// waitOnce polls /v1/messages/wait for new inbound mail and refreshes metadata first so new mailboxes or shrunk
// scopes take effect before cursor advancement.
func (a *app) waitOnce(ctx context.Context) (added int, err error) {
	snap, err := a.refreshAndPromoteBeforeWait(ctx)
	if err != nil {
		return 0, err
	}
	if freeSlots, freeBytes, _ := a.pendingCapacity(snap); freeSlots == 0 || freeBytes <= 0 {
		return 0, nil
	}
	sc := snap.store.snapshot(snap.scopeFP)
	activeAddrs := snap.policy.activeAddresses()
	now := a.nowUTC()
	if !sc.Initialized || (sc.Catchup != nil && sc.Catchup.Active) || len(a.dueSyncAddresses(sc, activeAddrs, now)) > 0 {
		return a.syncOnce(ctx)
	}

	reqCtx, cancel := a.epochContext(ctx, snap.authEpoch)
	defer cancel()

	waitSec := snap.cfg.WaitTimeoutSeconds
	if nextAt, ok := earliestRecoveryRetry(sc, activeAddrs); ok {
		if d := nextAt.Sub(now); d > 0 && d < time.Duration(waitSec)*time.Second {
			waitSec = max(1, int((d+time.Second-1)/time.Second))
		}
	}
	addresses, domain := snap.policy.waitServerFilter()
	res, err := snap.client.waitMessage(reqCtx, sc.AfterID, waitSec, addresses, domain, true)
	if err != nil {
		if errors.Is(err, errUnauthorized) || errors.Is(err, errForbidden) {
			a.clearAccountAuthIfEpochCurrent(snap.authEpoch, err)
			return 0, err
		}
		if a.currentAuthEpoch() != snap.authEpoch {
			return 0, a.currentAuthBarrierError()
		}
		a.recordStatusErrorForEpoch(snap.authEpoch, err, false, false)
		return 0, err
	}

	if _, epochErr := a.requireEpochSnapshot(snap.authEpoch); epochErr != nil {
		return 0, epochErr
	}

	newAfter := res.ScannedThroughID
	var entries []storedInboxEntry
	if res.Message != nil {
		if res.Message.ID > newAfter {
			newAfter = res.Message.ID
		}
		if !snap.policy.allowsAddress(res.Message.Address) {
			if metaErr := a.syncAccountMeta(ctx); metaErr != nil {
				return 0, metaErr
			}
			afterSnap := a.snapshot()
			if afterSnap.authEpoch != snap.authEpoch {
				return 0, a.currentAuthBarrierError()
			}
			if len(diffNewAddresses(sc.KnownAddresses, afterSnap.policy.activeAddresses())) > 0 {
				return a.syncOnce(ctx)
			}
			snap = afterSnap
		}
		if !snap.store.isProcessed(snap.scopeFP, res.Message.ID) && snap.policy.allowsAddress(res.Message.Address) {
			entries = append(entries, buildStoredInboxEntry(res.Message.messageSummary, res.Message, snap.cfg.RedactSensitiveFields))
		}
	}

	if len(entries) == 0 && newAfter <= sc.AfterID {
		a.recordStatusOKForEpoch(snap.authEpoch, time.Now().UTC(), res.Message != nil)
		return 0, nil
	}

	added, err = a.commitSync(snap, syncCommit{
		Entries:           entries,
		NewAfterID:        newAfter,
		EnforceQueueBound: true,
		Now:               time.Now().UTC(),
	})
	if err != nil {
		if errors.Is(err, errPendingQueueFull) {
			return 0, nil
		}
		if !errors.Is(err, errAuthEpochChanged) {
			a.recordStatusErrorForEpoch(snap.authEpoch, err, false, false)
		}
		return 0, err
	}
	a.publishInboxFromStore(snap.authEpoch, time.Now().UTC())
	a.recordStatusOKForEpoch(snap.authEpoch, time.Now().UTC(), res.Message != nil)
	if added > 0 && snap.hub != nil && a.currentAuthEpoch() == snap.authEpoch {
		_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	}
	return added, nil
}

func (a *app) sleepBackpressureOrWake(ctx context.Context, d time.Duration) (ok bool, woke bool) {
	if a.bpWaitFn != nil {
		return a.bpWaitFn(ctx, d, a.collectWakeCh)
	}
	if a.collectWakeCh == nil {
		return sleepContext(ctx, d), false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-a.collectWakeCh:
		return true, true
	case <-t.C:
		return true, false
	}
}

func (a *app) watchLoop(ctx context.Context) {
	base := a.baseBackoff
	if base <= 0 {
		base = 2 * time.Second
	}
	maxCap := a.maxBackoff
	if maxCap <= 0 {
		maxCap = 60 * time.Second
	}
	minEmpty := a.minEmptyPoll
	if minEmpty <= 0 {
		minEmpty = time.Second
	}
	sleep := a.sleepFn
	if sleep == nil {
		sleep = sleepContext
	}

	syncBackoff := base
	waitBackoff := base
	bpBackoff := minEmpty
	needCatchup := true

	for {
		if ctx.Err() != nil {
			return
		}
		snap := a.snapshot()
		if !snap.client.configured() {
			if !sleep(ctx, min(5*time.Second, maxCap)) {
				return
			}
			continue
		}

		if needCatchup {
			_, more, stalled, err := a.syncOnceDetailed(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				wait := retryDelay(err, syncBackoff)
				syncBackoff = min(syncBackoff*2, maxCap)
				log.Printf("hpc-mail: sync failed (%s); retrying in %s", redactSecrets(err.Error(), snap.client.apiKey), wait)
				if !sleep(ctx, wait) {
					return
				}
				continue
			}
			syncBackoff = base
			if more {
				freeSlots, freeBytes, _ := a.pendingCapacity(snap)
				if stalled || (snap.store != nil && snap.scopeFP != "" && (freeSlots == 0 || freeBytes <= 0)) {
					if snap.hub != nil {
						_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
					}
					ok, woke := a.sleepBackpressureOrWake(ctx, bpBackoff)
					if !ok {
						return
					}
					if woke {
						bpBackoff = minEmpty
					} else {
						bpBackoff = min(bpBackoff*2, maxCap)
					}
				} else {
					bpBackoff = minEmpty
				}
				continue
			}
			bpBackoff = minEmpty
			needCatchup = false
		}

		// Always refresh auth/scopes and promote any collected items BEFORE checking full-queue backpressure.
		if freeSlots, freeBytes, _ := a.pendingCapacity(snap); snap.store != nil && snap.scopeFP != "" && (freeSlots == 0 || freeBytes <= 0) {
			refSnap, refErr := a.refreshAndPromoteBeforeWait(ctx)
			if refErr != nil {
				if ctx.Err() != nil {
					return
				}
				wait := retryDelay(refErr, syncBackoff)
				syncBackoff = min(syncBackoff*2, maxCap)
				if !sleep(ctx, wait) {
					return
				}
				continue
			}
			snap = refSnap
			if freeSlots2, freeBytes2, _ := a.pendingCapacity(snap); freeSlots2 == 0 || freeBytes2 <= 0 {
				if snap.hub != nil {
					_ = snap.hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
				}
				ok, woke := a.sleepBackpressureOrWake(ctx, bpBackoff)
				if !ok {
					return
				}
				if woke {
					bpBackoff = minEmpty
				} else {
					bpBackoff = min(bpBackoff*2, maxCap)
				}
				continue
			}
			bpBackoff = minEmpty
			needCatchup = true
			continue
		}

		started := time.Now()
		added, err := a.waitOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			wait := retryDelay(err, waitBackoff)
			waitBackoff = min(waitBackoff*2, maxCap)
			needCatchup = true
			log.Printf("hpc-mail: wait failed (%s); retrying in %s", redactSecrets(err.Error(), snap.client.apiKey), wait)
			if !sleep(ctx, wait) {
				return
			}
			continue
		}
		waitBackoff = base
		if added == 0 && time.Since(started) < minEmpty {
			if !sleep(ctx, minEmpty) {
				return
			}
		}
	}
}

func applySingleScopeFilter(q *listMessagesQuery, policy isolationPolicy) {
	addrs := policy.AllowedAddresses
	if len(addrs) == 1 {
		q.Address = addrs[0]
		return
	}
	if len(policy.AllowedDomains) == 1 {
		q.Domain = policy.AllowedDomains[0]
		return
	}
	if len(policy.KeyDomains) == 1 && len(policy.KeyMailboxIDs) == 0 {
		q.Domain = policy.KeyDomains[0]
	}
}

func retryDelay(err error, fallback time.Duration) time.Duration {
	var rl *rateLimitError
	if errors.As(err, &rl) && rl.RetryAfter > 0 {
		return rl.RetryAfter
	}
	if errors.Is(err, errUnauthorized) || errors.Is(err, errForbidden) {
		return max(fallback, 30*time.Second)
	}
	return fallback
}

func (a *app) pendingCapacity(snap appSnapshot) (freeSlots int, freeBytes int, allowedPending int) {
	budget := a.collectByteBudget
	if budget <= 0 {
		budget = defaultCollectBytes
	}
	if snap.store == nil || snap.scopeFP == "" {
		return maxPendingDeliveryKeep, budget, 0
	}
	return snap.store.pendingUsageForPolicy(snap.scopeFP, snap.policy.allowsAddress, budget, snap.triageRules)
}

func (a *app) pendingBytesRemaining(snap appSnapshot) int {
	_, freeBytes, _ := a.pendingCapacity(snap)
	return freeBytes
}

func estimateEntriesRPCBytes(entries []storedInboxEntry, rules string) int {
	rulesCost := encodedRulesCost(rules)
	total := 0
	for _, entry := range entries {
		total += estimateEntryRPCBytes(entry, rulesCost)
	}
	return total
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
