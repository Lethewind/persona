package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type sendFactMemStore struct {
	*platformtest.MemStore
	mu             sync.Mutex
	seq            int64
	rows           []db.SentAsUser
	claims         map[string]string
	aliases        []db.OutboundTargetAlias
	queryFactCalls int
	forceStallOnce bool
}

func newSendFactMemStore() *sendFactMemStore {
	return &sendFactMemStore{
		MemStore: &platformtest.MemStore{},
		claims:   map[string]string{},
	}
}

func (s *sendFactMemStore) ClaimSend(_ context.Context, id, _, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.claims[id]; ok {
		return st, nil
	}
	s.claims[id] = db.SendStateSending
	return "", nil
}

func (s *sendFactMemStore) SettleSend(_ context.Context, id, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state == "" {
		delete(s.claims, id)
	} else {
		s.claims[id] = state
	}
	return nil
}

func (s *sendFactMemStore) SettleSendingToUnknown(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claims[id] == db.SendStateSending {
		s.claims[id] = db.SendStateUnknown
		return true, nil
	}
	return false, nil
}

func (s *sendFactMemStore) SentAsUserByID(_ context.Context, id int64) (db.SentAsUser, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return db.SentAsUser{}, false, nil
}

func (s *sendFactMemStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	row.ID = s.seq
	if row.At.IsZero() {
		row.At = time.Now()
	}
	if parseRowOutcome(row.LetThrough) != "pending" {
		row.SettledSeq = row.ID
	}
	s.rows = append(s.rows, row)
	return row.ID, nil
}

func (s *sendFactMemStore) RecordSentAsUserIntent(_ context.Context, row db.SentAsUser) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev := row.OutboundEventID.Normalize(); ev != "" {
		for _, r := range s.rows {
			if r.OutboundEventID.Normalize() == ev {
				return r.ID, true, nil
			}
		}
	}
	s.seq++
	row.ID = s.seq
	if row.At.IsZero() {
		row.At = time.Now()
	}
	if parseRowOutcome(row.LetThrough) != "pending" {
		row.SettledSeq = row.ID
	}
	s.rows = append(s.rows, row)
	return row.ID, false, nil
}

func (s *sendFactMemStore) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	_, _, err := s.SetSentAsUserSettlementSeq(ctx, id, outcome, "", "", nil)
	return err
}

func (s *sendFactMemStore) SetSentAsUserSettlementSeq(_ context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) (int64, bool, error) {
	parsed := connectorwire.SendFactOutcome(strings.TrimSpace(outcome))
	if !parsed.Terminal() {
		return 0, false, fmt.Errorf("non-terminal outcome %q", outcome)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].ID != id {
			continue
		}
		if parseRowOutcome(s.rows[i].LetThrough) != "pending" {
			seq := s.rows[i].SettledSeq
			if seq == 0 {
				seq = s.rows[i].ID
			}
			return seq, false, nil
		}
		s.seq++
		s.rows[i].SettledSeq = s.seq
		s.rows[i].LetThrough = setLetThroughOutcomeJSON(s.rows[i].LetThrough, string(parsed))
		if messageRef != "" && s.rows[i].MessageRef == "" {
			s.rows[i].MessageRef = messageRef
		}
		if action != "" {
			s.rows[i].Action = action
		}
		if len(targetMerge) > 0 {
			s.rows[i].Target = db.MergeSentAsUserTargetAddOnly(s.rows[i].Target, targetMerge)
		}
		return s.rows[i].SettledSeq, true, nil
	}
	return 0, false, nil
}

func (s *sendFactMemStore) ReconcilePendingSentAsUser(ctx context.Context, id int64, claimKey string) (int64, bool, error) {
	seq, transitioned, err := s.SetSentAsUserSettlementSeq(ctx, id, string(connectorwire.SendFactOutcomeOutcomeUnknown), "", "", nil)
	if err != nil || !transitioned {
		return seq, transitioned, err
	}
	if ck := strings.TrimSpace(claimKey); ck != "" {
		_, _ = s.SettleSendingToUnknown(ctx, ck)
	}
	return seq, true, nil
}

func (s *sendFactMemStore) PendingSentAsUsers(ctx context.Context, limit int) ([]db.SentAsUser, error) {
	return s.PendingSentAsUsersAfter(ctx, 0, limit)
}

func (s *sendFactMemStore) PendingSentAsUsersAfter(_ context.Context, afterID int64, limit int) ([]db.SentAsUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.SentAsUser
	for _, r := range s.rows {
		if r.ID > afterID && parseRowOutcome(r.LetThrough) == "pending" {
			out = append(out, r)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (s *sendFactMemStore) CurrentSentAsUserSeq(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxSeq int64
	for _, r := range s.rows {
		if parseRowOutcome(r.LetThrough) == "pending" {
			continue
		}
		seq := r.SettledSeq
		if seq == 0 {
			seq = r.ID
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	return maxSeq, nil
}

// QuerySendFacts mirrors db/sent_as_user.go's exact strict SQL filter semantics.
func (s *sendFactMemStore) QuerySendFacts(_ context.Context, q db.SendFactQuery) ([]db.SentAsUser, error) {
	for _, f := range q.Targets {
		if strings.TrimSpace(f.Connector) == "" || strings.TrimSpace(f.Target) == "" {
			return nil, db.ErrInvalidTargetAlias
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queryFactCalls++
	acct := strings.TrimSpace(q.AccountScope)
	var out []db.SentAsUser
	for _, r := range s.rows {
		fact := SendFactFromRow(r)
		if q.DeliveredOnly && !fact.Delivered() {
			continue
		}
		if !q.IncludePending && fact.Outcome() == connectorwire.SendFactOutcomePending {
			continue
		}
		if q.ExcludeRecalled && r.RecalledAt != nil {
			continue
		}
		if q.AfterSettledSeq > 0 || q.AfterRowID > 0 {
			if fact.Outcome() == connectorwire.SendFactOutcomePending {
				continue
			}
			seq := fact.SettledSeq()
			afterSeq := max(q.AfterSettledSeq, 0)
			if q.AfterRowID > 0 {
				if seq < afterSeq || (seq == afterSeq && r.ID <= q.AfterRowID) {
					continue
				}
			} else if seq <= afterSeq {
				continue
			}
		}
		if q.TargetKind.Valid() && fact.TargetKind() != q.TargetKind {
			continue
		}
		if len(q.Targets) > 0 {
			matched := false
			for _, f := range q.Targets {
				if r.Connector != f.Connector {
					continue
				}
				if fact.Target() != f.Target && fact.ResolvedTarget() != f.Target {
					continue
				}
				if f.Thread != "" && fact.Thread() != f.Thread {
					continue
				}
				targetAcct := strings.TrimSpace(f.AccountScope)
				if targetAcct == "" {
					targetAcct = acct
				}
				if targetAcct != "" {
					rowAcct := fact.AccountScope()
					if f.AllowDefaultAccount {
						if targetAcct == "default" {
							if rowAcct != "" && rowAcct != "default" {
								continue
							}
						} else if rowAcct != targetAcct && rowAcct != "" && rowAcct != "default" {
							continue
						}
					} else if rowAcct != targetAcct {
						continue
					}
				}
				matched = true
				break
			}
			if !matched {
				continue
			}
		} else if acct != "" && fact.AccountScope() != acct {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b db.SentAsUser) int {
		if c := cmp.Compare(SendFactFromRow(a).SettledSeq(), SendFactFromRow(b).SettledSeq()); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if q.NewestFirst {
		slices.Reverse(out)
		if q.Limit > 0 && len(out) > q.Limit {
			out = out[:q.Limit]
		}
		slices.Reverse(out)
	} else if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if s.forceStallOnce && q.Limit > 0 && len(out) > 0 {
		s.forceStallOnce = false
		out[len(out)-1].SettledSeq = max(q.AfterSettledSeq, 0)
		out[len(out)-1].ID = q.AfterRowID
	}
	return out, nil
}

func (s *sendFactMemStore) SentAsUserWatermark(ctx context.Context, q db.SendFactQuery) (int64, error) {
	q.DeliveredOnly = true
	q.IncludePending = false
	rows, err := s.QuerySendFacts(ctx, q)
	if err != nil {
		return 0, err
	}
	var maxSeq int64
	for _, r := range rows {
		if seq := SendFactFromRow(r).SettledSeq(); seq > maxSeq {
			maxSeq = seq
		}
	}
	return maxSeq, nil
}

func (s *sendFactMemStore) UpsertOutboundTargetAlias(_ context.Context, edge db.OutboundTargetAlias) (connectorwire.AliasStatus, bool, error) {
	canon, err := db.CanonicalizeOutboundTargetAlias(edge)
	if err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.aliases {
		e := &s.aliases[i]
		if e.AccountScope == canon.AccountScope && e.Kind == canon.Kind && e.Left == canon.Left && e.Right == canon.Right {
			if e.Status == connectorwire.AliasStatusConflicted {
				return connectorwire.AliasStatusConflicted, true, nil
			}
			e.EvidenceSource = canon.EvidenceSource
			return connectorwire.AliasStatusActive, false, nil
		}
	}
	conflicted := false
	for i := range s.aliases {
		e := &s.aliases[i]
		if e.AccountScope != canon.AccountScope || e.Kind != canon.Kind || e.Status != connectorwire.AliasStatusActive {
			continue
		}
		if (e.Left == canon.Left && e.Right.Connector == canon.Right.Connector && e.Right != canon.Right) ||
			(e.Right == canon.Left && e.Left.Connector == canon.Right.Connector && e.Left != canon.Right) ||
			(e.Left == canon.Right && e.Right.Connector == canon.Left.Connector && e.Right != canon.Left) ||
			(e.Right == canon.Right && e.Left.Connector == canon.Left.Connector && e.Left != canon.Left) {
			e.Status = connectorwire.AliasStatusConflicted
			conflicted = true
		}
	}
	if conflicted {
		canon.Status = connectorwire.AliasStatusConflicted
	} else {
		canon.Status = connectorwire.AliasStatusActive
	}
	s.aliases = append(s.aliases, canon)
	return canon.Status, conflicted, nil
}

func (s *sendFactMemStore) ExpandOutboundTargetAliases(_ context.Context, accountScope string, kind connectorwire.TargetKind, connector, target, thread string) ([]db.OutboundTargetAliasEndpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(accountScope) == "" || !kind.Valid() || strings.TrimSpace(connector) == "" || strings.TrimSpace(target) == "" {
		return nil, db.ErrInvalidTargetAlias
	}
	endpoint := db.OutboundTargetAliasEndpoint{Connector: connector, Target: target, Thread: thread}
	var out []db.OutboundTargetAliasEndpoint
	for _, e := range s.aliases {
		if e.AccountScope != accountScope || e.Kind != kind || e.Status != connectorwire.AliasStatusActive {
			continue
		}
		if e.Left == endpoint && !slices.Contains(out, e.Right) {
			out = append(out, e.Right)
		} else if e.Right == endpoint && !slices.Contains(out, e.Left) {
			out = append(out, e.Left)
		}
	}
	return out, nil
}

func (s *sendFactMemStore) ExpandOutboundTargetAliasesForDefaultAccount(_ context.Context, kind connectorwire.TargetKind, connector, target, thread string) ([]db.OutboundTargetAlias, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !kind.Valid() || strings.TrimSpace(connector) == "" || strings.TrimSpace(target) == "" {
		return nil, db.ErrInvalidTargetAlias
	}
	endpoint := db.OutboundTargetAliasEndpoint{Connector: connector, Target: target, Thread: thread}
	var out []db.OutboundTargetAlias
	distinct := map[string]bool{}
	for _, e := range s.aliases {
		if e.AccountScope == "" || e.AccountScope == "default" || e.Kind != kind || e.Status != connectorwire.AliasStatusActive {
			continue
		}
		if e.Left == endpoint || e.Right == endpoint {
			distinct[e.AccountScope] = true
			out = append(out, e)
		}
	}
	if len(distinct) != 1 {
		return nil, nil
	}
	return out, nil
}

func parseRowOutcome(raw json.RawMessage) string {
	var lt struct {
		Outcome string `json:"outcome"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &lt)
	}
	return strings.TrimSpace(lt.Outcome)
}

func TestExecuteAuditedSendEnrichmentOutcomeUnknownAndAsyncSubscribe(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	comp.SetBootEpoch("boot-test-1")

	// Register a panicking subscriber BEFORE our healthy subscriber to prove panic isolation!
	unsubPanic := comp.SubscribeSendFacts(func(SendFactEvent) {
		panic("subscriber boom")
	})
	defer unsubPanic()

	evCh := make(chan SendFactEvent, 8)
	unsub := comp.SubscribeSendFacts(func(ev SendFactEvent) {
		evCh <- ev
	})
	defer unsub()

	wantEventID := outboundvoice.NewOutboundEventID()
	req := NewAuditedSendRequest("conn_a", "chat_1", "Hello team", "Hello team", "send-1", 4000, nil).
		WithApproval(wantEventID, "appr-1", "user_direct", "inbox_suggestion", "inbox_reply", "user", "mac-1", "sess-1", "chat:chat_1", "", "conn_a:user", "", "", "msg_parent", "", "", true).
		WithScope("acct_1", connectorwire.TargetKindGroup, "resolved_chat_1", "item_42", 3).
		WithVoice(connectorwire.SentOriginInboxAgent, "", nil, "", proto.ToneCardRef{}, "", "", "", 0).
		WithHooks(nil, nil, errors.New("unrecorded"), errors.New("already"), func() error { return errors.New("unknown") })

	already, err := comp.ExecuteAuditedSend(context.Background(), req, func(eventID string) (AuditedSendSettlement, error) {
		if eventID != wantEventID {
			t.Errorf("send closure eventID = %q, want %q", eventID, wantEventID)
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if len(st.rows) != 1 || parseRowOutcome(st.rows[0].LetThrough) != "pending" || st.rows[0].SettledSeq != 0 {
			t.Errorf("pre-send row not pending: %+v", st.rows)
		}
		if !comp.isInFlight(st.rows[0].ID) {
			t.Errorf("row %d not tracked in-flight during transport", st.rows[0].ID)
		}
		// Include reserved keys in plugin receipt to verify add-only + reserved protection in BOTH DB & SendFactEvent!
		return NewAuditedSendSettlement(false, "msg_sent_1", "recall_a", map[string]string{
			"conversation":  "canon_1",
			"account_scope": "spoofed_acct",
			"target_kind":   "bot_p2p",
			"thread_id":     "spoofed_thread",
		}, "", false), nil
	})
	if err != nil || already {
		t.Fatalf("ExecuteAuditedSend = (%v, %v)", already, err)
	}

	select {
	case ev := <-evCh:
		if string(ev.EventID()) != wantEventID || ev.SettledSeq() <= 0 || !ev.Delivered() || ev.Outcome() != connectorwire.SendFactOutcomeSent ||
			ev.AccountScope() != "acct_1" || ev.TargetKind() != connectorwire.TargetKindGroup || ev.ResolvedTarget() != "resolved_chat_1" ||
			ev.InboxItemID() != "item_42" || ev.MessageRef() != "msg_sent_1" || ev.Thread() != "msg_parent" || ev.At().IsZero() {
			t.Fatalf("unexpected SendFactEvent: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async SendFactEvent (panic subscriber must not kill worker)")
	}

	// Verify stored row fields including logical_conversation, suggestion_version, non-zero At, and thread_id.
	st.mu.Lock()
	row := st.rows[0]
	st.mu.Unlock()
	fact := SendFactFromRow(row)
	m, s := fact.LogicalConversation()
	if m != "mac-1" || s != "sess-1" || fact.SuggestionVersion() != 3 || fact.InboxItemID() != "item_42" ||
		fact.SettledSeq() <= 1 || fact.Thread() != "msg_parent" || fact.At().IsZero() {
		t.Fatalf("stored SendFact mismatch: %+v", fact)
	}

	// Duplicate outbound_event_id under a fresh sendID MUST NOT re-send transport!
	transportCalls := 0
	dupReq := NewAuditedSendRequest("conn_a", "chat_1", "Hello team", "Hello team", "send-dup-id", 4000, nil).
		WithApproval(wantEventID, "appr-dup", "user_direct", "inbox_suggestion", "inbox_reply", "user", "mac-1", "sess-1", "", "", "conn_a:user", "", "", "", "", "", false).
		WithScope("acct_1", connectorwire.TargetKindGroup, "", "", 0).
		WithHooks(nil, nil, errors.New("unrecorded"), errors.New("already"), func() error { return errors.New("unknown") })
	dupAlready, dupErr := comp.ExecuteAuditedSend(context.Background(), dupReq, func(string) (AuditedSendSettlement, error) {
		transportCalls++
		return AuditedSendSettlement{}, nil
	})
	if dupErr != nil || !dupAlready || transportCalls != 0 {
		t.Fatalf("duplicate outbound_event_id = (already=%v err=%v calls=%d), want (true, nil, 0)", dupAlready, dupErr, transportCalls)
	}

	// Ambiguous transport error settles as outcome_unknown (NEVER failed_or_unknown) and locks claim in unknown.
	reqErr := NewAuditedSendRequest("conn_a", "chat_1", "Timeout msg", "Timeout msg", "send-err", 4000, nil).
		WithApproval(outboundvoice.NewOutboundEventID(), "appr-2", "card", "message_send", "assistant_message", "user", "mac-1", "sess-1", "chat:chat_1", "", "", "", "", "", "", "", false).
		WithScope("acct_1", connectorwire.TargetKindGroup, "", "", 0).
		WithHooks(nil, nil, errors.New("unrecorded"), errors.New("already"), func() error { return errors.New("unknown") })
	if _, err := comp.ExecuteAuditedSend(context.Background(), reqErr, func(string) (AuditedSendSettlement, error) {
		return AuditedSendSettlement{}, context.DeadlineExceeded
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	select {
	case ev := <-evCh:
		// Plain chat-level send with target.thread="chat:chat_1" MUST have ev.Thread() == ""!
		if ev.Outcome() != connectorwire.SendFactOutcomeOutcomeUnknown || ev.Delivered() || ev.SettledSeq() <= row.SettledSeq || ev.Thread() != "" {
			t.Fatalf("unexpected error SendFactEvent: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for outcome_unknown SendFactEvent")
	}
	if st.claims["outbound-audit:send-err"] != db.SendStateUnknown {
		t.Fatalf("claim state = %q, want unknown", st.claims["outbound-audit:send-err"])
	}

	// Unsubscribe stops further delivery.
	unsub()
	comp.NotifySendFact(SendFactEvent{rowID: 999})
	select {
	case ev := <-evCh:
		t.Fatalf("received event after unsubscribe: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSendFactFromRowThreadParsing(t *testing.T) {
	// Plain chat reply carrying wrapper key target.thread="chat:feed_1" MUST have Thread() == "".
	plainRow := connectorwire.SentAsUser{
		ID:        10,
		Connector: "conn_a",
		Target:    json.RawMessage(`{"chat":"feed_1","thread":"chat:feed_1","reply_to":"msg_quote_1","account_scope":"acct_1","target_kind":"group"}`),
	}
	if f := SendFactFromRow(plainRow); f.Thread() != "" {
		t.Fatalf("plain quote reply Thread() = %q, want empty", f.Thread())
	}

	// Reply with reply_in_thread=true derives Thread() from reply_to.
	inThreadRow := connectorwire.SentAsUser{
		ID:        11,
		Connector: "conn_a",
		Target:    json.RawMessage(`{"chat":"feed_1","thread":"chat:feed_1","reply_to":"msg_root_9","reply_in_thread":true,"account_scope":"acct_1","target_kind":"group"}`),
	}
	if f := SendFactFromRow(inThreadRow); f.Thread() != "msg_root_9" {
		t.Fatalf("reply_in_thread Thread() = %q, want msg_root_9", f.Thread())
	}

	// Explicit thread_id takes precedence.
	explicitRow := connectorwire.SentAsUser{
		ID:        12,
		Connector: "conn_a",
		Target:    json.RawMessage(`{"chat":"feed_1","thread":"chat:feed_1","thread_id":"thr_explicit_3","reply_to":"msg_root_9","reply_in_thread":true}`),
	}
	if f := SendFactFromRow(explicitRow); f.Thread() != "thr_explicit_3" {
		t.Fatalf("explicit thread_id Thread() = %q, want thr_explicit_3", f.Thread())
	}

	// Reply scope helpers populate both RPC params and approval fields cleanly.
	ctx := WithInboxReplyScope(context.Background(), 2, "group", "msg_root_7", true)
	params := map[string]any{}
	var evID, itemID, acct, replyTo string
	var kind connectorwire.TargetKind
	var inThread bool
	ApplyInboxReplyScope(ctx, params, true, "item_9", &evID, &itemID, &acct, &replyTo, &kind, &inThread)
	if params["account_scope"] != "2" || params["target_kind"] != connectorwire.TargetKindGroup ||
		params["reply_to"] != "msg_root_7" || params["reply_in_thread"] != true ||
		params["pre_recorded"] != true || params["inbox_item_id"] != "item_9" ||
		acct != "2" || kind != connectorwire.TargetKindGroup || replyTo != "msg_root_7" || !inThread ||
		outboundvoice.NormalizeOutboundEventID(evID) == "" ||
		ResolveOptionAccountScope("", "work") != "work" || ResolveOptionAccountScope("", "user") != "default" {
		t.Fatalf("ApplyInboxReplyScope mismatch: params=%#v acct=%q kind=%q replyTo=%q inThread=%v evID=%q",
			params, acct, kind, replyTo, inThread, evID)
	}
}

func TestReconcileInterruptedSendsRecoveryStaleSameBootAndIdempotency(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	comp.SetBootEpoch("boot-current")

	// Row 1: prior-boot dangling pending row with 'sending' claim -> MUST transition to outcome_unknown + claim unknown.
	id1, _ := st.RecordSentAsUser(context.Background(), db.SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c1","account_scope":"acct_1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-prior","claim_key":"inbox:s1"}`),
		OutboundEventID: "obe_00000000000000000000000000000101",
	})
	st.claims["inbox:s1"] = db.SendStateSending

	// Row 2: prior-boot pending row whose claim already settled delivered -> row settles outcome_unknown, claim stays delivered.
	id2, _ := st.RecordSentAsUser(context.Background(), db.SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c1","account_scope":"acct_1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-prior","claim_key":"inbox:s2"}`),
		OutboundEventID: "obe_00000000000000000000000000000102",
	})
	st.claims["inbox:s2"] = db.SendStateDelivered

	// Row 3: live in-flight row (even with foreign epoch) -> MUST be skipped!
	id3, _ := st.RecordSentAsUser(context.Background(), db.SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c1"}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-other","claim_key":"inbox:s3"}`),
		OutboundEventID: "obe_00000000000000000000000000000103",
	})
	st.claims["inbox:s3"] = db.SendStateSending
	releaseLive := outboundvoice.TrackInFlightSend(id3)
	defer releaseLive()

	// Row 4: fresh current-boot pending row -> MUST be skipped!
	id4, _ := st.RecordSentAsUser(context.Background(), db.SentAsUser{
		At:              time.Now(),
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c1"}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-current","claim_key":"inbox:s4"}`),
		OutboundEventID: "obe_00000000000000000000000000000104",
	})
	st.claims["inbox:s4"] = db.SendStateSending

	// Row 5: stale (>5m old) same-boot non-in-flight pending row -> MUST be recovered!
	id5, _ := st.RecordSentAsUser(context.Background(), db.SentAsUser{
		At:              time.Now().Add(-10 * time.Minute),
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c1"}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-current","claim_key":"inbox:s5"}`),
		OutboundEventID: "obe_00000000000000000000000000000105",
	})
	st.claims["inbox:s5"] = db.SendStateSending

	evCh := make(chan SendFactEvent, 8)
	unsub := comp.SubscribeSendFacts(func(ev SendFactEvent) { evCh <- ev })
	defer unsub()

	comp.ReconcileInterrupted(context.Background())

	if parseRowOutcome(st.rows[id1-1].LetThrough) != "outcome_unknown" || st.rows[id1-1].SettledSeq <= 0 || st.claims["inbox:s1"] != db.SendStateUnknown {
		t.Fatalf("row1 not reconciled: %+v claim=%q", st.rows[id1-1], st.claims["inbox:s1"])
	}
	if parseRowOutcome(st.rows[id2-1].LetThrough) != "outcome_unknown" || st.rows[id2-1].SettledSeq <= 0 || st.claims["inbox:s2"] != db.SendStateDelivered {
		t.Fatalf("row2 not reconciled or mutated delivered claim: %+v claim=%q", st.rows[id2-1], st.claims["inbox:s2"])
	}
	if parseRowOutcome(st.rows[id3-1].LetThrough) != "pending" || st.claims["inbox:s3"] != db.SendStateSending {
		t.Fatalf("in-flight row3 was prematurely reconciled: %+v claim=%q", st.rows[id3-1], st.claims["inbox:s3"])
	}
	if parseRowOutcome(st.rows[id4-1].LetThrough) != "pending" || st.claims["inbox:s4"] != db.SendStateSending {
		t.Fatalf("fresh current-boot row4 was prematurely reconciled: %+v claim=%q", st.rows[id4-1], st.claims["inbox:s4"])
	}
	if parseRowOutcome(st.rows[id5-1].LetThrough) != "outcome_unknown" || st.rows[id5-1].SettledSeq <= 0 || st.claims["inbox:s5"] != db.SendStateUnknown {
		t.Fatalf("stale same-boot row5 was not recovered: %+v claim=%q", st.rows[id5-1], st.claims["inbox:s5"])
	}

	seq1 := st.rows[id1-1].SettledSeq
	seq2 := st.rows[id2-1].SettledSeq
	seq5 := st.rows[id5-1].SettledSeq
	// Drain initial 3 notifications in FIFO order!
	var gotOrder []int64
	for range 3 {
		select {
		case ev := <-evCh:
			gotOrder = append(gotOrder, ev.RowID())
		case <-time.After(2 * time.Second):
			t.Fatal("missing reconcile notification")
		}
	}
	if !slices.Equal(gotOrder, []int64{id1, id2, id5}) {
		t.Fatalf("ordered async notify sequence = %v, want [%d %d %d]", gotOrder, id1, id2, id5)
	}

	// Re-run is 100% idempotent (settled_seq unchanged, zero duplicate notifications).
	comp.ReconcileInterruptedSends(context.Background())
	if st.rows[id1-1].SettledSeq != seq1 || st.rows[id2-1].SettledSeq != seq2 || st.rows[id5-1].SettledSeq != seq5 {
		t.Fatalf("re-run mutated settled_seq")
	}
	select {
	case ev := <-evCh:
		t.Fatalf("idempotent re-run emitted duplicate event: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestTargetAliasesQuerySendFactsAndWatermarkSeam(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	ctx := context.Background()

	kA := NewTargetKey("acct_1", connectorwire.TargetKindGroup, "conn_a", "feed_1", "")
	kB := NewTargetKey("acct_1", connectorwire.TargetKindGroup, "conn_b", "canon_1", "")
	kBThread := NewTargetKey("acct_1", connectorwire.TargetKindGroup, "conn_b", "canon_1", "thr_9")
	kAcct2 := NewTargetKey("acct_2", connectorwire.TargetKindGroup, "conn_b", "canon_1", "")

	// Record trusted scoped chat alias (acct_1, group): (conn_a, feed_1) <-> (conn_b, canon_1).
	edge, err := NewTargetAliasEdge(kA, kB, connectorwire.AliasEvidencePrepareCanonical)
	if err != nil {
		t.Fatalf("NewTargetAliasEdge: %v", err)
	}
	if status, conflicted, err := comp.RecordTargetAlias(ctx, edge); err != nil || conflicted || status != connectorwire.AliasStatusActive {
		t.Fatalf("RecordTargetAlias = (%q, %v, %v)", status, conflicted, err)
	}

	// Fail closed on mixed kinds (user_p2p vs bot_p2p), empty account_scope, or mixed thread/chat.
	if _, err := NewTargetAliasEdge(
		NewTargetKey("acct_1", connectorwire.TargetKindUserP2P, "conn_a", "u1", ""),
		NewTargetKey("acct_1", connectorwire.TargetKindBotP2P, "conn_b", "b1", ""),
		connectorwire.AliasEvidencePrepareCanonical,
	); !errors.Is(err, ErrInvalidTargetAlias) {
		t.Fatalf("expected ErrInvalidTargetAlias for user_p2p vs bot_p2p, got %v", err)
	}
	if _, err := NewTargetAliasEdge(kA, kBThread, connectorwire.AliasEvidencePrepareCanonical); !errors.Is(err, ErrInvalidTargetAlias) {
		t.Fatalf("expected ErrInvalidTargetAlias for mixed chat/thread, got %v", err)
	}
	if _, err := comp.ExpandTargetAliases(ctx, NewTargetKey("", connectorwire.TargetKindGroup, "conn_a", "feed_1", "")); !errors.Is(err, ErrInvalidTargetAlias) {
		t.Fatalf("expected ErrInvalidTargetAlias for empty account_scope, got %v", err)
	}

	// ExpandTargetAliases & ResolveChatPeers find peer in acct_1 ONLY, never in acct_2!
	peers, err := comp.ResolveChatPeers(ctx, kB)
	if err != nil || len(peers) != 2 || !slices.Contains(peers, kA) || !slices.Contains(peers, kB) {
		t.Fatalf("ResolveChatPeers(kB) = %+v, err=%v", peers, err)
	}
	acct2Peers, err := comp.ResolveChatPeers(ctx, kAcct2)
	if err != nil || len(acct2Peers) != 1 || acct2Peers[0] != kAcct2 {
		t.Fatalf("acct_2 leaked acct_1 alias: %+v, err=%v", acct2Peers, err)
	}

	// Insert delivered send via conn_a (acct_1) and via single-account peer conn_b (account_scope="default", thread-level).
	idChat, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "conn_a",
		Text:            "Chat-level send",
		Target:          json.RawMessage(`{"chat":"feed_1","account_scope":"acct_1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000000201",
	})
	idThread, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "conn_b",
		Text:            "Thread-level send on default single-account peer",
		Target:          json.RawMessage(`{"chat":"canon_1","thread_id":"thr_9","account_scope":"default","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000000202",
	})
	// Non-delivered outcome_unknown send on conn_b must NOT advance delivered watermark.
	_, _ = st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "conn_b",
		Text:            "Uncertain send",
		Target:          json.RawMessage(`{"chat":"canon_1","account_scope":"acct_1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"outcome_unknown"}`),
		OutboundEventID: "obe_00000000000000000000000000000203",
	})

	// Querying kA (acct_1) finds BOTH conn_a's acct_1 send AND aliased single-account peer conn_b's "default" send!
	facts, err := comp.QuerySendFacts(ctx, NewSendFactQuery(kA).WithDeliveredOnly(true))
	if err != nil || len(facts) != 2 {
		t.Fatalf("QuerySendFacts(kA) = %d facts (%+v), err=%v", len(facts), facts, err)
	}
	// Thread-scoped TargetWatermark on kBThread (primary conn_b with acct_1 vs default peer) with acct_1 row:
	idThreadAcct1, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "conn_b",
		Text:            "Thread-level send acct_1",
		Target:          json.RawMessage(`{"chat":"canon_1","thread_id":"thr_9","account_scope":"acct_1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000000204",
	})
	wmThread, err := comp.TargetWatermark(ctx, kBThread, false)
	if err != nil || wmThread != idThreadAcct1 {
		t.Fatalf("TargetWatermark(thread, false) = %d, want %d (err=%v)", wmThread, idThreadAcct1, err)
	}
	// Chat-level TargetWatermark on kA sees idThreadAcct1 via alias expansion, ignoring outcome_unknown.
	wmChat, err := comp.TargetWatermark(ctx, kA, false)
	if err != nil || wmChat != idThreadAcct1 || idThread <= idChat {
		t.Fatalf("TargetWatermark(kA) = %d, want %d (err=%v)", wmChat, idThreadAcct1, err)
	}
	// CurrentGlobalSeq sees all settled rows.
	globalSeq, err := comp.CurrentGlobalSeq(ctx)
	if err != nil || globalSeq != idThreadAcct1 {
		t.Fatalf("CurrentGlobalSeq = %d, want %d", globalSeq, idThreadAcct1)
	}
}

// Force a settlement failure without disturbing the write-ahead intent.
type groupBotClaimStore struct {
	*sendFactMemStore
	failRelease bool
}

func (s *groupBotClaimStore) SettleSend(ctx context.Context, id, state string) error {
	if state == "" && s.failRelease {
		return errors.New("claim release failed")
	}
	return s.sendFactMemStore.SettleSend(ctx, id, state)
}

func TestGroupBotOwnerReviewRequiresReleasedClaim(t *testing.T) {
	for _, tc := range []struct {
		name, wantState           string
		recoverFirst, failRelease bool
	}{
		{name: "refusal recorded and released"},
		{name: "recovery already settled the row", recoverFirst: true, wantState: db.SendStateUnknown},
		{name: "claim release failed", failRelease: true, wantState: db.SendStateSending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			st := &groupBotClaimStore{newSendFactMemStore(), tc.failRelease}
			h.SetStore(st)
			c := New(h)
			const claim = "outbound-audit:send-group"
			const sender = "larkcli:bot:builtin:0123456789abcdef0123456789abcdef"
			req := NewAuditedSendRequest("larkcli", "oc_group", "Update", "Update", "send-group", 4000, nil).
				WithApproval(outboundvoice.NewOutboundEventID(), "grant", "standing_authorization", "", "assistant_message", "bot", "machine", "session", "", "", sender, "", "", "", "", "", false).
				WithHooks(nil, nil, errors.New("unrecorded"), ErrAlreadyAttempted, nil)
			_, err := c.ExecuteAuditedSend(t.Context(), req, func(string) (AuditedSendSettlement, error) {
				if tc.recoverFirst {
					if _, changed, err := st.ReconcilePendingSentAsUser(t.Context(), st.rows[0].ID, claim); err != nil || !changed {
						t.Fatalf("recover pending intent: changed=%t err=%v", changed, err)
					}
				}
				return NewAuditedSendSettlement(false, "", "", nil, string(connectorwire.SendFactOutcomeUnavailable), true), errors.New("unavailable")
			})
			st.mu.Lock()
			defer st.mu.Unlock()
			if err == nil || st.claims[claim] != tc.wantState || errors.Is(err, ErrGroupBotReviewRequired) != (tc.wantState == "") ||
				errors.Is(err, ErrAlreadyAttempted) != tc.recoverFirst {
				t.Fatalf("claim=%q err=%v", st.claims[claim], err)
			}
		})
	}
}
