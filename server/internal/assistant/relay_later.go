package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// relayLaterSend is the quiet context reserved before the first node write under a delivery ID (an assistant.send
// once_id or a scoped owner client_msg_id). For assistant.send once_ids, an empty reservation is also stored so a
// retry of a send that originally carried nothing does not consume newly arrived quiet messages; owner sends only
// store a reservation when quiet messages are actually carried and delete it once delivery is confirmed.
type relayLaterSend struct {
	At    time.Time  `json:"at"`
	Text  string     `json:"text,omitempty"`
	Items []relayMsg `json:"items,omitempty"`
}

// conversation_send with wake: false (#11614, #12867). Every turn of a supervising conversation re-reads its whole
// context, so a message that only acknowledges or informs should not start one. Such a message is kept for its
// receiver (assistant_relay_later / relayState.Later) and goes in, as a context block in front of it, with the next
// message delivered there for any other reason: a supervision message, another conversation's message, a scheduled
// follow-up, a notice, or an owner message sent with a client_msg_id from an app/web client (via assistant.send_params
// and settled on session.assistant_sent, or retried from undelivered). It never starts a turn of its own, costs no hop
// and no place in the relay rate, and is never guessed from its words. While kept, it shows above the composer
// (queuedRelays) and clears once consumed.

const (
	externalQuietTool     = "external_quiet_note"
	relayLaterMax         = 20
	relayLaterExternalMax = 10
	relayLaterKeep        = 7 * 24 * time.Hour
	ownerLaterKeep        = 24 * time.Hour
)

func (s *Service) relayLaterStore() keptwatch.LaterStore {
	ls, _ := s.store().(keptwatch.LaterStore)
	return ls
}

func (s *Service) relayLaterWriteCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(s.runCtx()), relayWriteTimeout)
}

func encodeRelayLaterRow(to string, msg relayMsg, legacyKey string) (db.RelayLaterRow, error) {
	return keptwatch.EncodeLaterRow(msg.LaterID, to, msg.Tool, msg.OnceID, msg.DeferredWake,
		msg.QueuedAt, msg.LookBy, msg.LookByTold, legacyKey, msg)
}

func decodeRelayLaterRow(r db.RelayLaterRow) (relayMsg, error) {
	var m relayMsg
	if err := json.Unmarshal(r.Payload, &m); err != nil {
		return relayMsg{}, err
	}
	m.LaterID, m.DeferredWake, m.LookBy, m.LookByTold = r.ID, r.DeferredWake, r.LookBy, r.LookByTold
	return m, nil
}

func relayMsgQueuedAt(m relayMsg) time.Time       { return m.QueuedAt }
func relayMsgLaterID(m relayMsg) int64            { return m.LaterID }
func relayMsgOnceID(m relayMsg) string            { return m.OnceID }
func relayMsgTool(m relayMsg) string              { return m.Tool }
func relayLaterSendAt(c relayLaterSend) time.Time { return c.At }
func isExternalQuietMsg(m relayMsg) bool          { return m.Tool == externalQuietTool }
func relayMsgWakeSender(m relayMsg) string {
	if m.DeferredWake {
		return m.From
	}
	return ""
}

func importLegacyRelayLater(ctx context.Context, s *Service, ls keptwatch.LaterStore, legacyLater map[string][]relayMsg, legacySends map[string]relayLaterSend, curLater map[string][]relayMsg, curSends map[string]relayLaterSend) (map[string][]relayMsg, map[string]relayLaterSend, error) {
	return keptwatch.ImportLegacy(ctx, ls, legacyLater, legacySends, curLater, curSends,
		relayMsgLaterID, decodeRelayLaterRow, encodeRelayLaterRow, relayLaterSendAt, ownerLaterKeep, relayLaterKeep, s.observeStoreWriteErr, s.logf)
}

// loadRelayLaterLocked hydrates Later and LaterSends from the dedicated tables when supported, and performs a lossless,
// idempotent online migration of any legacy Later/LaterSends still stored inside settings['assistant.relay'].
func (s *Service) loadRelayLaterLocked(ctx context.Context, rs *relayState, rev *int64) bool {
	ls := s.relayLaterStore()
	if ls == nil {
		return true
	}
	casLater, casSends := map[string][]relayMsg(nil), map[string]relayLaterSend(nil)
	later, sends, ok := keptwatch.LoadAndMigrate(ctx, ls, rs.Later, rs.LaterSends,
		decodeRelayLaterRow, encodeRelayLaterRow, relayLaterSendAt, ownerLaterKeep, relayLaterKeep,
		func(cctx context.Context) (map[string][]relayMsg, map[string]relayLaterSend, error) {
			s.relays.rev = *rev
			s.relays.persisted = cloneRelayState(*rs)
			clean := *rs
			clean.Later, clean.LaterSends = nil, nil
			committed, err := s.commitRelayLocked(cctx, clean)
			if err != nil {
				return nil, nil, err
			}
			casLater, casSends = keptwatch.MergeLoadedLater(casLater, casSends, committed.Later, committed.LaterSends, relayMsgLaterID)
			committed.Later, committed.LaterSends = nil, nil
			*rs = committed
			*rev = s.relays.rev
			return nil, nil, nil
		}, s.observeStoreWriteErr, s.logf)
	if !ok {
		return false
	}
	rs.Later, rs.LaterSends = keptwatch.MergeLoadedLater(later, sends, casLater, casSends, relayMsgLaterID)
	return true
}

func (s *Service) deleteRelayLaterBestEffortLocked(ls keptwatch.LaterStore, ids []int64, keys []string, saveKeptNotes bool) {
	if ls != nil && (len(ids) > 0 || len(keys) > 0) {
		wctx, cancel := s.relayLaterWriteCtx()
		err := ls.DeleteRelayLaterItems(wctx, ids, keys)
		cancel()
		if err != nil {
			s.observeStoreWriteErr(err)
			s.logf("prune relay later rows: %v", err)
		}
	}
	if saveKeptNotes {
		s.saveRelayBestEffortLocked()
	}
}

func (s *Service) saveRelayLaterSendLocked(ls keptwatch.LaterStore, key string, carry relayLaterSend) error {
	if ls != nil {
		row, err := keptwatch.EncodeSendWithTTL(key, carry, carry.At, ownerLaterKeep, relayLaterKeep)
		if err != nil {
			s.relays.loaded = false
			return err
		}
		wctx, cancel := s.relayLaterWriteCtx()
		err = ls.PutRelayLaterSend(wctx, row)
		cancel()
		if err != nil {
			s.observeStoreWriteErr(err)
			s.relays.loaded = false
			return err
		}
		if s.relays.st.LaterSends == nil {
			s.relays.st.LaterSends = map[string]relayLaterSend{}
		}
		s.relays.st.LaterSends[key] = carry
		return nil
	}
	if s.relays.st.LaterSends == nil {
		s.relays.st.LaterSends = map[string]relayLaterSend{}
	}
	s.relays.st.LaterSends[key] = carry
	if err := s.saveRelayLocked(); err != nil {
		s.relays.loaded = false
		return err
	}
	return nil
}

func buildRelayLaterSend(queued []relayMsg, loc *time.Location, language string) relayLaterSend {
	carry := relayLaterSend{At: time.Now().UTC(), Items: slices.Clone(queued)}
	if items := relayLaterItems(carry.Items, loc); len(items) > 0 {
		carry.Text = prompts.RenderRelayLater(prompts.RelayLater{Language: language, Items: items})
	}
	return carry
}

func relayLaterItems(queued []relayMsg, loc *time.Location) []prompts.RelayLaterItem {
	items := make([]prompts.RelayLaterItem, 0, len(queued))
	for _, m := range queued {
		items = append(items, prompts.RelayLaterItem{
			FromID: m.From, FromTitle: m.FromTitle, At: m.At.In(loc).Format("01-02 15:04"),
			Text: m.Text, External: m.Tool == externalQuietTool,
		})
	}
	return items
}

// keepRelayLater keeps msg for conversation to, answering how many wait there now; false when the relay state could not
// be read (nothing was kept).
func (s *Service) keepRelayLater(to string, msg relayMsg) (int, bool) {
	n, _, _, err := s.keepRelayLaterWithStatus(to, msg, time.Now().UTC())
	return n, err == nil
}

var (
	errRelayLaterUnavailable = errors.New("quiet-message relay state unavailable")
	errRelayLaterQueueFull   = errors.New("quiet-message queue is full with internal relays")
)

// keepRelayLaterWithStatus appends msg into Later[to] while enforcing external sub-quota isolation, idempotency
// deduplication, and total capacity.
func (s *Service) keepRelayLaterWithStatus(to string, msg relayMsg, now time.Time) (int, time.Time, bool, error) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0, time.Time{}, false, errRelayLaterUnavailable
	}
	now = now.UTC()
	ls := s.relayLaterStore()
	var expiredIDs []int64
	noted := false
	if ls != nil {
		expiredIDs, noted = s.pruneRelayLaterConvLocked(to, now)
	} else {
		s.pruneRelayLaterLocked(now)
	}
	b.laterTrack.PruneConsumed(now)
	if b.st.Later == nil {
		b.st.Later = map[string][]relayMsg{}
	}
	q := b.st.Later[to]
	if msg.Tool != externalQuietTool && (msg.Tool != cardRelayRefusal || !keptwatch.IsSupervisionUnconfirmedOnceID(msg.OnceID)) && msg.OnceID != "" && slices.ContainsFunc(q, func(old relayMsg) bool {
		return old.Tool == msg.Tool && old.OnceID == msg.OnceID && (msg.Tool == prFollowupTool || old.Text == msg.Text && old.Signals == msg.Signals)
	}) {
		s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
		return len(q), now.Add(relayLaterKeep), true, nil
	}
	if (msg.Tool == externalQuietTool || msg.Tool == scheduledrun.CardRoutineDone || msg.Tool == cardScheduleFailed) && msg.OnceID != "" {
		if scheduledrun.IsConclusionTool(msg.Tool) && scheduledrun.IsConsumedConclusion(b.st.ConsumedConclusions, msg.OnceID, now.Add(-relayLaterKeep)) {
			s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
			return len(q), now.Add(relayLaterKeep), true, nil
		}
		isSameTool := func(old relayMsg) bool { return old.Tool == msg.Tool }
		if exp, dup := keptwatch.FindExternalDup(q, to, msg.OnceID, now, relayLaterKeep,
			isSameTool, relayMsgOnceID, relayMsgQueuedAt, &b.laterTrack); dup {
			s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
			return len(q), exp, true, nil
		}
	}
	var foldEvictIDs []int64
	if msg.Tool == cardRelayRefusal && keptwatch.IsSupervisionUnconfirmedOnceID(msg.OnceID) {
		q, foldEvictIDs, msg.FoldCount = keptwatch.FoldQueueByOnceID(q, msg.Tool, msg.OnceID, msg.From,
			func(m relayMsg) string { return m.Tool }, relayMsgOnceID, func(m relayMsg) string { return m.From },
			func(m relayMsg) int { return m.FoldCount }, relayMsgLaterID)
		if msg.FoldCount > 1 {
			msg.FromTitle, msg.Text = keptwatch.SupervisionUnconfirmedNoticeText(s.lang(context.Background()), msg.FoldCount)
		}
	}
	msg.QueuedAt = now
	if msg.watchedKeptSend() && msg.LookBy.IsZero() {
		msg.LookBy = keptwatch.LookByFor(msg.QueuedAt, msg.WakeAt)
	}
	next, evictIDs, full := keptwatch.ApplyQuota(q, msg, relayLaterMax, relayLaterExternalMax, isExternalQuietMsg, relayMsgLaterID, func(dropped relayMsg) {
		if dropped.watchedKeptSend() && dropped.From != to {
			noted = true
		}
		s.noteKeptLocked(keptwatch.Overflow, to, dropped, "")
	})
	if full {
		s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
		return len(next), time.Time{}, false, errRelayLaterQueueFull
	}
	if ls != nil {
		row, err := encodeRelayLaterRow(to, msg, "")
		if err != nil {
			b.loaded = false
			return 0, time.Time{}, false, errRelayLaterUnavailable
		}
		wctx, cancel := s.relayLaterWriteCtx()
		id, err := ls.AppendRelayLater(wctx, row, append(append(expiredIDs, foldEvictIDs...), evictIDs...))
		cancel()
		if err != nil {
			s.observeStoreWriteErr(err)
			b.loaded = false
			return 0, time.Time{}, false, errRelayLaterUnavailable
		}
		next[len(next)-1].LaterID = id
		b.st.Later[to] = next
		if noted {
			s.saveRelayBestEffortLocked()
		}
		return len(next), msg.QueuedAt.Add(relayLaterKeep), false, nil
	}
	b.st.Later[to] = next
	if err := s.saveRelayLocked(); err != nil {
		b.loaded = false
		return 0, time.Time{}, false, errRelayLaterUnavailable
	}
	return len(next), msg.QueuedAt.Add(relayLaterKeep), false, nil
}

// isExternalQuietDuplicate reports whether an external quiet note with onceID for conversation to is already queued
// in Later or was consumed within keptwatch.ConsumedKeep.
func (s *Service) isExternalQuietDuplicate(to, onceID string, now time.Time) (int, time.Time, bool, bool) {
	if onceID == "" {
		return 0, time.Time{}, false, true
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0, time.Time{}, false, false
	}
	now = now.UTC()
	if ls := s.relayLaterStore(); ls != nil {
		if expiredIDs, noted := s.pruneRelayLaterConvLocked(to, now); len(expiredIDs) > 0 {
			s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	q := b.st.Later[to]
	exp, dup := keptwatch.FindExternalDup(q, to, onceID, now, relayLaterKeep,
		isExternalQuietMsg, relayMsgOnceID, relayMsgQueuedAt, &b.laterTrack)
	return len(q), exp, dup, true
}

// relayLaterFor renders what is kept for conversation to ("" when nothing), and a done that drops exactly those once
// the message carrying them went in (taken).
func (s *Service) relayLaterFor(ctx context.Context, to string) (string, func(taken bool)) {
	carry, done, _ := s.relayLaterSendFor(ctx, to, "")
	return carry.Text, done
}

func (s *Service) relayLaterSendFor(ctx context.Context, to, once string) (relayLaterSend, func(bool), error) {
	loc, language := s.location(ctx), answerLanguage(s.hello(ctx).Locale)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return relayLaterSend{}, func(bool) {}, errors.New("cannot read quiet-message delivery state")
	}
	now, ls, key := time.Now().UTC(), s.relayLaterStore(), keptwatch.CarryKey(to, once)
	var expiredIDs []int64
	noted := false
	if ls != nil {
		expiredIDs, noted = s.pruneRelayLaterConvLocked(to, now)
		if once != "" && keptwatch.PruneSendKey(b.st.LaterSends, key, now, relayLaterSendAt, ownerLaterKeep, relayLaterKeep) {
			s.deleteRelayLaterBestEffortLocked(ls, nil, []string{key}, false)
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	carry, reserved := b.st.LaterSends[key]
	if once == "" || !reserved {
		carry = buildRelayLaterSend(b.st.Later[to], loc, language)
		if once != "" {
			if err := s.saveRelayLaterSendLocked(ls, key, carry); err != nil {
				b.mu.Unlock()
				return relayLaterSend{}, func(bool) {}, err // never send a payload whose carry reservation was not saved
			}
		}
	}
	if ls != nil && len(expiredIDs) > 0 {
		s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
	}
	b.mu.Unlock()
	return carry, func(taken bool) {
		if taken {
			s.dropRelayLater(context.WithoutCancel(ctx), to, carry.Items)
		}
	}, nil
}

// ownerRelayLaterFor prepares quiet messages kept in Later for an owner send (#12867).
func (s *Service) ownerRelayLaterFor(ctx context.Context, to, clientMsgID string, allowNewCarry bool) (relayLaterSend, func(bool), error) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if once == "" {
		return relayLaterSend{}, func(bool) {}, nil
	}
	loc, language, key := s.location(ctx), answerLanguage(s.hello(ctx).Locale), keptwatch.CarryKey(to, once)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.laterTrack.MarkOwnerDegraded(to, clientMsgID, time.Now())
		b.mu.Unlock()
		s.logf("owner send %s: quiet-message state unavailable; sending without quiet relays", short(to))
		return relayLaterSend{}, func(bool) {}, nil
	}
	b.laterTrack.ClearOwnerDegraded(to, clientMsgID)
	now, ls := time.Now().UTC(), s.relayLaterStore()
	var expiredIDs []int64
	var expiredKeys []string
	noted := false
	if ls != nil {
		expiredIDs, noted = s.pruneRelayLaterConvLocked(to, now)
		if keptwatch.PruneSendKey(b.st.LaterSends, key, now, relayLaterSendAt, ownerLaterKeep, relayLaterKeep) {
			expiredKeys = []string{key}
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	carry, reserved := b.st.LaterSends[key]
	if !reserved {
		if !allowNewCarry || len(b.st.Later[to]) == 0 {
			if ls != nil && (len(expiredIDs) > 0 || len(expiredKeys) > 0) {
				s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, expiredKeys, noted)
			}
			b.mu.Unlock()
			return relayLaterSend{}, func(bool) {}, nil
		}
		carry = buildRelayLaterSend(b.st.Later[to], loc, language)
		if err := s.saveRelayLaterSendLocked(ls, key, carry); err != nil {
			b.mu.Unlock()
			return relayLaterSend{}, func(bool) {}, err // never carry quiet messages whose reservation was not saved
		}
	}
	if ls != nil && len(expiredIDs) > 0 {
		s.deleteRelayLaterBestEffortLocked(ls, expiredIDs, nil, noted)
	}
	if carry.Text != "" {
		b.laterTrack.MarkOwnerInFlight(to, clientMsgID, now)
	}
	b.mu.Unlock()
	return carry, func(taken bool) {
		b.mu.Lock()
		b.laterTrack.ClearOwnerInFlight(to, clientMsgID)
		b.mu.Unlock()
		if taken {
			s.settleRelayLater(context.WithoutCancel(ctx), to, key, carry.Items)
		}
	}, nil
}

// settleRelayLaterLocked removes items from Later[to] and, when dropKey is non-empty, deletes that settled
// reservation from LaterSends in one save/transaction; b.mu is held and relayLocked succeeded.
func (s *Service) settleRelayLaterLocked(to, dropKey string, items []relayMsg) (bool, []string) {
	b := &s.relays
	rest, taken, deleteIDs, dropWakeSenders, laterChanged := keptwatch.SettleQueue(
		b.st.Later[to], items, sameKept, relayMsgLaterID, relayMsgWakeSender)
	keyDeleted := dropKey != ""
	if keyDeleted {
		_, keyDeleted = b.st.LaterSends[dropKey]
	}
	if !laterChanged && !keyDeleted {
		return false, nil
	}
	if ls := s.relayLaterStore(); ls != nil {
		dropArg := ""
		if keyDeleted {
			dropArg = dropKey
		}
		wctx, cancel := s.relayLaterWriteCtx()
		err := ls.SettleRelayLater(wctx, to, deleteIDs, dropArg)
		cancel()
		if err != nil {
			s.observeStoreWriteErr(err)
			b.loaded = false
			return laterChanged, nil
		}
	}
	if laterChanged {
		if len(rest) == 0 {
			delete(b.st.Later, to)
		} else {
			b.st.Later[to] = rest
		}
		now := time.Now().UTC()
		for _, m := range taken {
			if (m.Tool == externalQuietTool || m.Tool == scheduledrun.CardRoutineDone || m.Tool == cardScheduleFailed) && m.OnceID != "" {
				b.laterTrack.MarkConsumed(to, m.OnceID, now)
			}
		}
	}
	if keyDeleted {
		delete(b.st.LaterSends, dropKey)
	}
	if s.relayLaterStore() == nil && s.saveRelayLocked() != nil {
		b.loaded = false
		return laterChanged, nil
	}
	for _, m := range taken {
		if m.watchedKeptSend() {
			s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.Kept, m.At)
		}
	}
	return laterChanged, dropWakeSenders
}

func (s *Service) markConsumedConclusions(ctx context.Context, items []relayMsg) []string {
	sched := s.backgroundComponents.schedule.Load()
	var mark func(string) bool
	if sched != nil {
		bg := context.WithoutCancel(ctx)
		mark = func(runID string) bool { return sched.MarkConclusionRelayed(bg, runID) }
	}
	return scheduledrun.MarkConsumedConclusionRuns(items, relayMsgTool, relayMsgOnceID, mark)
}

func (s *Service) settleWithConclusionEvidenceLocked(to, dropKey string, items []relayMsg, failedOnce []string) (bool, []string) {
	if allOnce := scheduledrun.CollectConclusionOnceIDs(items, relayMsgTool, relayMsgOnceID); len(allOnce) > 0 {
		now := time.Now().UTC()
		prev := s.relays.st.ConsumedConclusions
		s.relays.st.ConsumedConclusions = scheduledrun.RecordConsumedConclusions(prev, allOnce, now, now.Add(-relayLaterKeep))
		if err := s.saveRelayLocked(); err != nil {
			s.relays.st.ConsumedConclusions = prev
			if keep, dropped := scheduledrun.ExcludeFailedConclusions(items, failedOnce, relayMsgTool, relayMsgOnceID); dropped {
				dropKey, items = "", keep
			}
		}
	}
	return s.settleRelayLaterLocked(to, dropKey, items)
}

func (s *Service) settleRelayLater(ctx context.Context, to, dropKey string, items []relayMsg) bool {
	if len(items) == 0 && dropKey == "" {
		return false
	}
	// Persist durable ConclusionRelayed evidence before removing delivered conclusions from Later[main]
	// so a crash between queue settlement and marker persistence cannot duplicate recovery delivery.
	failedOnce := s.markConsumedConclusions(ctx, items)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return false
	}
	laterChanged, dropWakeSenders := s.settleWithConclusionEvidenceLocked(to, dropKey, items, failedOnce)
	b.mu.Unlock()
	if len(dropWakeSenders) > 0 {
		s.cancelFanoutWakes(context.WithoutCancel(ctx), to, dropWakeSenders)
	}
	if laterChanged && s.hub != nil {
		s.publish(context.WithoutCancel(ctx))
	}
	return laterChanged
}

func (s *Service) dropRelayLater(ctx context.Context, to string, items []relayMsg) bool {
	return s.settleRelayLater(ctx, to, "", items)
}

func (s *Service) forgetOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return
	}
	s.relays.mu.Lock()
	s.relays.laterTrack.ClearOwnerInFlight(sid, clientMsgID)
	s.relays.mu.Unlock()
	s.settleRelayLater(ctx, sid, keptwatch.CarryKey(sid, once), nil)
}

func (s *Service) forgetUnusedOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return
	}
	key := keptwatch.CarryKey(sid, once)
	b := &s.relays
	b.mu.Lock()
	_, has := b.st.LaterSends[key]
	if !b.loaded && s.relayLocked(ctx) {
		_, has = b.st.LaterSends[key]
	}
	b.mu.Unlock()
	if !has || s.keptMessages().HasKept(ctx, sid, clientMsgID) {
		return
	}
	b.mu.Lock()
	b.laterTrack.ClearOwnerInFlight(sid, clientMsgID)
	b.mu.Unlock()
	s.settleRelayLater(ctx, sid, key, nil)
}

func (s *Service) managedAssistantConversation(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.isGuest(ctx, machine, sid) {
		return false
	}
	cfg := s.settings(ctx)
	if cfg.Main != "" && cfg.Main == sid && (machine == cfg.mainRouteMachine() || s.sameMachine(machine, cfg.mainRouteMachine())) {
		return true
	}
	c, known := s.session(ctx, machine, sid)
	return known && c.Assistant && c.PaneID == ""
}

func (s *Service) withOwnerRelayLater(ctx context.Context, machine, sid, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	if clientMsgID == "" || !s.managedAssistantConversation(ctx, machine, sid) {
		return func(bool) {}, nil
	}
	if !keptwatch.CanCarryOwner(p, meetingSource(p)) {
		s.forgetUnusedOwnerRelayLater(ctx, sid, clientMsgID)
		return func(bool) {}, nil
	}
	carry, done, err := s.ownerRelayLaterFor(ctx, sid, clientMsgID, allowNewCarry)
	if err != nil || carry.Text == "" {
		return done, err
	}
	later, err := s.budgetQuietRelays(ctx, machine, sid, keptwatch.OwnerOnce(clientMsgID), carry)
	if err != nil {
		done(false)
		return func(bool) {}, nil
	}
	if text, _ := p["text"].(string); text != "" {
		p["text"] = later + "\n" + text
	} else {
		p["text"] = later
	}
	for _, it := range carry.Items {
		s.autonomyEngine().AttachRelayCarryTaint(s.canonical(machine), sid, p, it.ContentTaint, time.Now())
	}
	s.humanSent.markReplyOnly(sid, clientMsgID)
	return done, nil
}

func (s *Service) relayLaterOwnerOutcome(ctx context.Context, sid, clientMsgID string, delivered bool) {
	if sid == "" || clientMsgID == "" {
		return
	}
	b := &s.relays
	b.mu.Lock()
	b.laterTrack.ClearOwnerInFlight(sid, clientMsgID)
	if !delivered {
		b.laterTrack.PruneOwnerDegraded(time.Now())
		b.mu.Unlock()
		return
	}
	degraded := b.laterTrack.TakeOwnerDegraded(sid, clientMsgID, time.Now())
	key := keptwatch.CarryKey(sid, keptwatch.OwnerOnce(clientMsgID))
	var carryItems []relayMsg
	if !degraded && s.relayLocked(context.WithoutCancel(ctx)) {
		if carry, ok := b.st.LaterSends[key]; ok {
			carryItems = slices.Clone(carry.Items)
		}
	}
	b.mu.Unlock()
	var failedOnce []string
	if len(carryItems) > 0 {
		failedOnce = s.markConsumedConclusions(ctx, carryItems)
	}
	b.mu.Lock()
	laterChanged := false
	var dropWakeSenders []string
	if s.relayLocked(context.WithoutCancel(ctx)) {
		if carry, ok := b.st.LaterSends[key]; ok {
			if degraded {
				_, _ = s.settleRelayLaterLocked(sid, key, nil)
			} else {
				laterChanged, dropWakeSenders = s.settleWithConclusionEvidenceLocked(sid, key, carry.Items, failedOnce)
			}
		}
	}
	b.mu.Unlock()
	if len(dropWakeSenders) > 0 {
		s.cancelFanoutWakes(context.WithoutCancel(ctx), sid, dropWakeSenders)
	}
	if laterChanged && s.hub != nil {
		s.publish(context.WithoutCancel(ctx))
	}
}

func (s *Service) withRelayLater(ctx context.Context, machine string, p map[string]any) (func(taken bool), error) {
	id, _ := p["session_id"].(string)
	text, ok := p["text"].(string)
	if id == "" || !ok || meetingSource(p) || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return func(bool) {}, nil
	}
	once, _ := p["once_id"].(string)
	carry, done, err := s.relayLaterSendFor(ctx, id, once)
	if err != nil || carry.Text == "" {
		return done, err
	}
	later, err := s.budgetQuietRelays(ctx, machine, id, once, carry)
	if err != nil {
		return done, err
	}
	p["text"] = later + "\n" + text
	for _, it := range carry.Items {
		s.autonomyEngine().AttachRelayCarryTaint(s.canonical(machine), id, p, it.ContentTaint, time.Now())
	}
	return done, nil
}

// budgetQuietRelays folds carried quiet relays over the FYI budget into one expandable event. Its excerpt lists every
// relay (sender, time, start of the text) rather than a cut of the joined text, which showed only the first relay and
// left the rest unseen unless the receiver expanded the event (#34743). The folded block stays within the budget.
func (s *Service) budgetQuietRelays(ctx context.Context, machine, session, once string, carry relayLaterSend) (string, error) {
	text := carry.Text
	if len(text) <= eventFYIBytes {
		return text, nil
	}
	// A relay the sender's wake cap held back was meant to start a turn, and riding this delivery drops its wake: it goes
	// in whole, as it would have had it woken the receiver, and only the others are folded (#34760).
	if held, others := splitWakeCapHeld(carry.Items); len(held) > 0 {
		loc, language := s.location(ctx), answerLanguage(s.hello(ctx).Locale)
		whole := prompts.RenderRelayLater(prompts.RelayLater{Language: language, Items: relayLaterItems(held, loc)})
		if len(whole) <= eventRelayBytes {
			if len(others) == 0 {
				return whole, nil
			}
			folded, err := s.budgetQuietRelays(ctx, machine, session, once, buildRelayLaterSend(others, loc, language))
			if err != nil {
				return "", err
			}
			return whole + "\n" + folded, nil
		}
	}
	const closing = "\n</persona-context>"
	head, rest, _ := strings.Cut(text, "\n")
	instruction, _, _ := strings.Cut(rest, "\n")
	event := systemEvent{budget: eventFYIBytes, key: once, title: "Quiet conversation relays", source: "conversations",
		status: "fyi", payload: text}
	frame := len(head) + len(instruction) + len(closing) + 2 + len(textfmt.SystemEventJSON(strings.Repeat("0", eventIDLen), textfmt.NewSystemEvent(event.key, event.title, event.source, event.status, event.link, event.payload, event.excerpt, event.excerptBytes), ""))
	event.excerptBytes = max(eventFYIBytes-frame, eventExcerptBytes)
	event.excerpt = relayfold.Index(relayLaterItems(carry.Items, s.location(ctx)), answerLanguage(s.hello(ctx).Locale), event.excerptBytes)
	body, err := s.budgetSystemEvent(ctx, machine, session, event)
	if err != nil {
		return "", err
	}
	return head + "\n" + instruction + "\n" + body + closing, nil
}

// splitWakeCapHeld separates relays held back by the sender's wake cap (a deferred wake with no wake_by deadline) from
// the rest, keeping their order.
func splitWakeCapHeld(items []relayMsg) (held, others []relayMsg) {
	for _, m := range items {
		if m.DeferredWake && m.WakeAt.IsZero() {
			held = append(held, m)
		} else {
			others = append(others, m)
		}
	}
	return held, others
}

func (s *Service) pruneRelayLaterConvLocked(to string, now time.Time) ([]int64, bool) {
	ids, noted := keptwatch.PruneConv(s.relays.st.Later, to, now, relayLaterKeep, relayMsgQueuedAt, relayMsgLaterID, func(m relayMsg) bool {
		s.noteKeptLocked(keptwatch.Expired, to, m, "")
		return m.watchedKeptSend() && m.From != to
	})
	return append(ids, scheduledrun.PruneConsumedConclusions(s.relays.st.Later, to, s.relays.st.ConsumedConclusions, now.Add(-relayLaterKeep), relayMsgTool, relayMsgOnceID, relayMsgLaterID)...), noted
}

func (s *Service) pruneRelayLaterAllLocked(now time.Time) ([]int64, []string, bool) {
	ids, keys, noted := keptwatch.PruneAll(s.relays.st.Later, s.relays.st.LaterSends, now, relayLaterKeep, ownerLaterKeep, relayLaterKeep,
		relayMsgQueuedAt, relayMsgLaterID, relayLaterSendAt, func(conv string, m relayMsg) bool {
			s.noteKeptLocked(keptwatch.Expired, conv, m, "")
			return m.watchedKeptSend() && m.From != conv
		})
	return append(ids, scheduledrun.PruneConsumedConclusions(s.relays.st.Later, "", s.relays.st.ConsumedConclusions, now.Add(-relayLaterKeep), relayMsgTool, relayMsgOnceID, relayMsgLaterID)...), keys, noted
}

func (s *Service) pruneRelayLaterLocked(now time.Time) {
	_, _, _ = s.pruneRelayLaterAllLocked(now)
}

func (m relayMsg) conversationSend() bool { return m.Tool == "conversation_send" && m.From != "" }
func (m relayMsg) watchedKeptSend() bool  { return keptwatch.WatchedSend(m.Tool, m.From, m.NoWake) }

func sameKept(a, b relayMsg) bool {
	a.LookByTold = b.LookByTold
	return sameRelayValue(a, b)
}

func (s *Service) noteKeptLocked(why, to string, m relayMsg, reason string) {
	if !m.watchedKeptSend() || m.From == to {
		return
	}
	n := keptwatch.NewNote(why, to, m.From, m.FromTitle, m.At, m.LookBy, reason, m.Text)
	s.relays.st.KeptNotes = keptwatch.Add(s.relays.st.KeptNotes, n)
	if n.Left() {
		s.handoffEvent(to, handoffstats.DroppedEvent, handoffstats.Kept, m.At)
	}
}

func (s *Service) sweepKeptRelays(ctx context.Context, now time.Time) {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return
	}
	ls := s.relayLaterStore()
	expiredIDs, expiredKeys, _ := s.pruneRelayLaterAllLocked(now)
	notes, due := b.st.KeptNotes, []keptwatch.Note(nil)
	var updatedRows []db.RelayLaterRow
	for to, q := range b.st.Later {
		for i := range q {
			if m := &q[i]; keptwatch.ShouldNotifyUnread(m.Tool, m.From, m.NoWake, m.LookBy, m.LookByTold, now) {
				m.LookByTold = true
				due = append(due, keptwatch.NewNote(keptwatch.Unread, to, m.From, m.FromTitle, m.At, m.LookBy, "", m.Text))
				if ls != nil && m.LaterID > 0 {
					if row, err := encodeRelayLaterRow(to, *m, ""); err == nil {
						updatedRows = append(updatedRows, row)
					}
				}
			}
		}
	}
	b.st.KeptNotes = nil
	if ls != nil {
		if !keptwatch.PersistSweep(s.runCtx(), ls, expiredIDs, expiredKeys, updatedRows, s.observeStoreWriteErr) {
			b.loaded = false
		}
		if b.loaded && len(notes) > 0 && s.saveRelayLocked() != nil {
			b.loaded = false
		}
	} else if len(notes)+len(due) > 0 && s.saveRelayLocked() != nil {
		b.loaded = false
	}
	saved := b.loaded
	b.mu.Unlock()
	if !saved || len(notes)+len(due) == 0 {
		return
	}
	for _, n := range due {
		to, detail := n.UnreadEvent()
		s.workEvent("", to, "kept_unread", detail)
	}
	st := s.settings(ctx)
	custodian := func(to string) string {
		var facts custodyadapt.Facts
		s.custodyPlaces(ctx, map[string]bool{to: true}, &facts)
		chain, f := kitoutcome.Unpack(facts.ResolveConversation(st.Main, to))
		for _, r := range custodyadapt.Levels(chain) {
			if f == nil && r.Session != "" && r.Session != to {
				return r.Session
			}
		}
		return st.Main
	}
	title := func(to string) string {
		if c, ok := s.session(ctx, s.directionMachine(ctx, st, to), to); ok {
			return conversationName(c, st.Main)
		}
		return ""
	}
	keptwatch.Tell(notes, due, s.location(ctx), answerLanguage(s.hello(ctx).Locale), custodian, title, func(to, about, text string) {
		s.relayOrQueueOn(ctx, s.directionMachine(ctx, st, to), to, relayMsg{From: about, FromTitle: "Persona", Tool: keptwatch.Tool,
			Text: text, At: now.UTC()})
	})
}

func (s *Service) handoffEvent(to, event, kind string, handed time.Time) {
	if !handed.IsZero() {
		s.workEvent("", to, event, handoffstats.Detail(kind, handed))
	}
}

func (s *Service) handoffDelivered(to string, msg relayMsg) {
	if msg.conversationSend() {
		s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.Send, msg.At)
	} else if msg.Tool == superviseTool {
		signals, _ := decodeDigestSignals(msg.Signals)
		for _, g := range signals {
			if g.immediate() {
				s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.KindOf(g.custodyClass()), g.At)
			}
		}
	}
}

func (s *Service) handoffsPending(ctx context.Context) []handoffstats.Pending {
	var out []handoffstats.Pending
	s.supervise.mu.Lock()
	for _, g := range s.supervise.pending {
		if g.Kind != "" && g.immediate() {
			out = append(out, handoffstats.NewPending(handoffstats.KindOf(g.custodyClass()), g.At))
		}
	}
	s.supervise.mu.Unlock()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	if !s.relayLocked(ctx) {
		return out
	}
	for kind, queues := range map[string]map[string][]relayMsg{handoffstats.Send: s.relays.st.Queue, handoffstats.Kept: s.relays.st.Later} {
		for _, q := range queues {
			for _, m := range q {
				if m.conversationSend() && (kind != handoffstats.Kept || !m.NoWake) {
					out = append(out, handoffstats.NewPending(kind, m.At))
				}
			}
		}
	}
	return out
}
