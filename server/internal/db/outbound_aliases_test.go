package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestSentAsUserIntentIdempotencyAndOutOfOrderSettlementSeq(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// 1. Legacy N-1 row (settled_seq IS NULL): COALESCE(settled_seq, id) provides seamless monotonic ordering.
	var legacyID int64
	if err := d.pool.QueryRow(ctx, `
		INSERT INTO sent_as_user (connector, action, target, text, summary, origin, let_through)
		VALUES ('conn_legacy', 'message_send', '{"chat":"legacy_1","account_scope":"acct_1","target_kind":"group"}'::jsonb,
			'legacy send', 'legacy send', '{}'::jsonb, '{"outcome":"sent"}'::jsonb)
		RETURNING id
	`).Scan(&legacyID); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	legacySeq, err := d.CurrentSentAsUserSeq(ctx)
	if err != nil || legacySeq < legacyID {
		t.Fatalf("CurrentSentAsUserSeq after legacy = %d (legacyID=%d), err=%v", legacySeq, legacyID, err)
	}

	// 2. Concurrent RecordSentAsUserIntent with identical outbound_event_id produces exactly ONE row.
	const eventA = connectorwire.OutboundEventID("obe_00000000000000000000000000000001")
	const workers = 6
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = make([]int64, 0, workers)
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, _, err := d.RecordSentAsUserIntent(ctx, SentAsUser{
				Connector:       "conn_a",
				Action:          "message_send",
				Target:          json.RawMessage(`{"chat":"chat_race","account_scope":"acct_1","target_kind":"group"}`),
				Text:            "Send A",
				Summary:         "Send A",
				Origin:          json.RawMessage(`{}`),
				LetThrough:      json.RawMessage(`{"outcome":"pending","outbound_event_id":"obe_00000000000000000000000000000001","boot_epoch":"boot-1","claim_key":"inbox:a"}`),
				OutboundEventID: eventA,
			})
			if err != nil {
				t.Errorf("RecordSentAsUserIntent concurrent: %v", err)
				return
			}
			mu.Lock()
			ids = append(ids, id)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != workers {
		t.Fatalf("got %d ids, want %d", len(ids), workers)
	}
	idA := ids[0]
	for _, id := range ids[1:] {
		if id != idA {
			t.Fatalf("duplicate rows created for same outbound_event_id: %v", ids)
		}
	}

	// 2b. Oversized (>128 byte) outbound_event_id is truncated BEFORE locking/lookup so replays deduplicate
	// and let_through->>'outbound_event_id' stays synced with the stored column.
	longEv := connectorwire.OutboundEventID("obe_" + strings.Repeat("a", 160))
	idLong1, exLong1, err := d.RecordSentAsUserIntent(ctx, SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"chat_long","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Long ev",
		Summary:         "Long ev",
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: longEv,
	})
	if err != nil || exLong1 {
		t.Fatalf("first long event intent = (%d, %v, %v)", idLong1, exLong1, err)
	}
	idLong2, exLong2, err := d.RecordSentAsUserIntent(ctx, SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"chat_long","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Long ev replay",
		Summary:         "Long ev replay",
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: longEv,
	})
	if err != nil || !exLong2 || idLong2 != idLong1 {
		t.Fatalf("oversized event replay = (%d, %v, %v), want (%d, true, nil)", idLong2, exLong2, err, idLong1)
	}
	gotLong, okLong, err := d.SentAsUserByID(ctx, idLong1)
	if err != nil || !okLong || len(gotLong.OutboundEventID) != 128 {
		t.Fatalf("gotLong = %+v (ok=%v err=%v)", gotLong, okLong, err)
	}
	var ltLong map[string]any
	_ = json.Unmarshal(gotLong.LetThrough, &ltLong)
	if ltLong["outbound_event_id"] != string(gotLong.OutboundEventID) {
		t.Fatalf("let_through outbound_event_id = %v, want %q", ltLong["outbound_event_id"], gotLong.OutboundEventID)
	}

	// 3. Out-of-order settlement race:
	// Send A started FIRST (still pending). Send B starts SECOND and settles FIRST.
	// Draft snapshots CurrentSentAsUserSeq() == B.settled_seq.
	// Send A settles SECOND -> A.settled_seq MUST be strictly greater than draftSeq (B.settled_seq)!
	idB, existingB, err := d.RecordSentAsUserIntent(ctx, SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"chat_race","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Send B",
		Summary:         "Send B",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"pending","outbound_event_id":"obe_00000000000000000000000000000002","boot_epoch":"boot-1","claim_key":"inbox:b"}`),
		OutboundEventID: "obe_00000000000000000000000000000002",
	})
	if err != nil || existingB || idB <= idA {
		t.Fatalf("RecordSentAsUserIntent B = (%d, %v, %v), want idB > %d", idB, existingB, err, idA)
	}

	// Cursor pagination PendingSentAsUsersAfter returns A then B without looping.
	page1, err := d.PendingSentAsUsersAfter(ctx, 0, 1)
	if err != nil || len(page1) != 1 || page1[0].ID != idA {
		t.Fatalf("PendingSentAsUsersAfter page1 = %+v (err=%v), want [%d]", page1, err, idA)
	}
	page2, err := d.PendingSentAsUsersAfter(ctx, idA, 10)
	if err != nil || len(page2) != 1 || page2[0].ID != idB {
		t.Fatalf("PendingSentAsUsersAfter page2 = %+v (err=%v), want [%d]", page2, err, idB)
	}

	// Reject non-terminal or invalid outcomes on SetSentAsUserSettlementSeq.
	for _, badOutcome := range []string{"", "pending", "bogus_status"} {
		if _, _, err := d.SetSentAsUserSettlementSeq(ctx, idB, badOutcome, "", "", nil); err == nil {
			t.Fatalf("SetSentAsUserSettlementSeq accepted invalid/non-terminal outcome %q", badOutcome)
		}
	}

	// Settle B first.
	seqB, transB, err := d.SetSentAsUserSettlementSeq(ctx, idB, "sent", "msg_b", "", nil)
	if err != nil || !transB || seqB <= idB {
		t.Fatalf("settle B = (%d, %v, %v), want seqB > %d", seqB, transB, err, idB)
	}
	draftSeq, err := d.CurrentSentAsUserSeq(ctx)
	if err != nil || draftSeq != seqB {
		t.Fatalf("draftSeq = %d, want %d (err=%v)", draftSeq, seqB, err)
	}

	// Settle A second (even though idA < idB!) and verify reserved target keys cannot be overwritten.
	seqA, transA, err := d.SetSentAsUserSettlementSeq(ctx, idA, "sent", "msg_a", "", map[string]string{
		"conversation":    "canon_race",
		"chat_scope":      "bot_dm",
		"account_scope":   "evil_acct",
		"target_kind":     "bot_p2p",
		"reply_to":        "evil_reply",
		"reply_in_thread": "true",
		"thread_id":       "evil_thread",
	})
	if err != nil || !transA || seqA <= draftSeq {
		t.Fatalf("out-of-order settle A = (%d, %v, %v), MUST satisfy seqA > draftSeq (%d)", seqA, transA, err, draftSeq)
	}

	// Replay settlement on A is strictly idempotent: outcome, message_ref, and settled_seq NEVER mutate!
	seqAReplay, transAReplay, err := d.SetSentAsUserSettlementSeq(ctx, idA, "outcome_unknown", "msg_overwrite", "", nil)
	if err != nil || transAReplay || seqAReplay != seqA {
		t.Fatalf("replay settle A = (%d, %v, %v), want (%d, false, nil)", seqAReplay, transAReplay, err, seqA)
	}
	gotA, found, err := d.SentAsUserByID(ctx, idA)
	if err != nil || !found || gotA.MessageRef != "msg_a" || gotA.SettledSeq != seqA || gotA.OutboundEventID != eventA {
		t.Fatalf("gotA after replay = %+v (found=%v err=%v)", gotA, found, err)
	}
	var tgtA map[string]any
	_ = json.Unmarshal(gotA.Target, &tgtA)
	if tgtA["conversation"] != "canon_race" || tgtA["account_scope"] != "acct_1" || tgtA["target_kind"] != "group" ||
		tgtA["chat_scope"] != nil || tgtA["reply_to"] != nil || tgtA["reply_in_thread"] != nil || tgtA["thread_id"] != nil {
		t.Fatalf("reserved target keys leaked or overwrote on settlement: %s", gotA.Target)
	}

	// AfterSettledSeq finds rows across both legacy NULL settled_seq and new settled_seq > legacyID.
	afterLegacy, err := d.QuerySendFacts(ctx, SendFactQuery{AfterSettledSeq: legacyID, DeliveredOnly: true})
	if err != nil {
		t.Fatalf("QuerySendFacts AfterSettledSeq: %v", err)
	}
	var afterIDs []int64
	for _, r := range afterLegacy {
		afterIDs = append(afterIDs, r.ID)
	}
	if !slices.Contains(afterIDs, idB) || !slices.Contains(afterIDs, idA) || slices.Contains(afterIDs, legacyID) {
		t.Fatalf("AfterSettledSeq(%d) returned %v, want to include (%d, %d) and exclude %d", legacyID, afterIDs, idB, idA, legacyID)
	}
}

func TestSettleSendingToUnknownAndAtomicReconcilePending(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	if _, err := d.ClaimSend(ctx, "inbox:sending-1", "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimSend(ctx, "inbox:delivered-1", "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := d.SettleSend(ctx, "inbox:delivered-1", SendStateDelivered); err != nil {
		t.Fatal(err)
	}

	changed, err := d.SettleSendingToUnknown(ctx, "inbox:sending-1")
	if err != nil || !changed {
		t.Fatalf("SettleSendingToUnknown(sending) = (%v, %v), want (true, nil)", changed, err)
	}
	state, err := d.SendState(ctx, "inbox:sending-1")
	if err != nil || state != SendStateUnknown {
		t.Fatalf("state after transition = %q (err=%v), want unknown", state, err)
	}

	// Delivered claims MUST NEVER be downgraded to unknown.
	changedDeliv, err := d.SettleSendingToUnknown(ctx, "inbox:delivered-1")
	if err != nil || changedDeliv {
		t.Fatalf("SettleSendingToUnknown(delivered) = (%v, %v), want (false, nil)", changedDeliv, err)
	}
	stateDeliv, err := d.SendState(ctx, "inbox:delivered-1")
	if err != nil || stateDeliv != SendStateDelivered {
		t.Fatalf("delivered state mutated = %q (err=%v)", stateDeliv, err)
	}

	// Atomic ReconcilePendingSentAsUser transitions both sent_as_user and sent_messages in one tx.
	if _, err := d.ClaimSend(ctx, "inbox:atomic-1", "m1", "s1"); err != nil {
		t.Fatal(err)
	}
	rowID, _, err := d.RecordSentAsUserIntent(ctx, SentAsUser{
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"c_atomic","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Atomic pending",
		Summary:         "Atomic pending",
		LetThrough:      json.RawMessage(`{"outcome":"pending","boot_epoch":"boot-old","claim_key":"inbox:atomic-1"}`),
		OutboundEventID: "obe_00000000000000000000000000000010",
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, transitioned, err := d.ReconcilePendingSentAsUser(ctx, rowID, "inbox:atomic-1")
	if err != nil || !transitioned || seq <= rowID {
		t.Fatalf("ReconcilePendingSentAsUser = (%d, %v, %v)", seq, transitioned, err)
	}
	stAfter, err := d.SendState(ctx, "inbox:atomic-1")
	if err != nil || stAfter != SendStateUnknown {
		t.Fatalf("atomic claim state = %q (err=%v), want unknown", stAfter, err)
	}
	// Replay returns transitioned=false without mutating settled_seq.
	seq2, trans2, err := d.ReconcilePendingSentAsUser(ctx, rowID, "inbox:atomic-1")
	if err != nil || trans2 || seq2 != seq {
		t.Fatalf("atomic replay = (%d, %v, %v), want (%d, false, nil)", seq2, trans2, err, seq)
	}
}

func TestOutboundTargetAliasesInvariantsCollateCQuarantineAndQuerySendFacts(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// 0. COLLATE "C" check: mixed-case and underscore pairs that disagree under non-C collations
	// MUST insert cleanly using Go UTF-8 byte order (cmp.Compare == COLLATE "C").
	for _, pair := range []struct {
		left, right OutboundTargetAliasEndpoint
	}{
		{
			left:  OutboundTargetAliasEndpoint{Connector: "conn_x", Target: "B_id"},
			right: OutboundTargetAliasEndpoint{Connector: "connb", Target: "a_id"},
		},
		{
			left:  OutboundTargetAliasEndpoint{Connector: "ConnA", Target: "B_id"},
			right: OutboundTargetAliasEndpoint{Connector: "ConnA", Target: "a_id"},
		},
		{
			left:  OutboundTargetAliasEndpoint{Connector: "conn_c", Target: "chat_1", Thread: "T_upper"},
			right: OutboundTargetAliasEndpoint{Connector: "conn_c", Target: "chat_1", Thread: "t_lower"},
		},
	} {
		st, conf, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
			AccountScope:   "acct_collate",
			Kind:           connectorwire.TargetKindGroup,
			Left:           pair.left,
			Right:          pair.right,
			EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
		})
		if err != nil || conf || st != connectorwire.AliasStatusActive {
			t.Fatalf("COLLATE C insert (%+v, %+v) = (%q, %v, %v)", pair.left, pair.right, st, conf, err)
		}
	}

	epA := OutboundTargetAliasEndpoint{Connector: "conn_a", Target: "feed_1"}
	epB := OutboundTargetAliasEndpoint{Connector: "conn_b", Target: "canon_1"}
	epB2 := OutboundTargetAliasEndpoint{Connector: "conn_b", Target: "canon_conflict_2"}
	epAThr := OutboundTargetAliasEndpoint{Connector: "conn_a", Target: "feed_1", Thread: "thr_1"}
	epBThr := OutboundTargetAliasEndpoint{Connector: "conn_b", Target: "canon_1", Thread: "thr_b1"}

	// 1. Canonical ordering: inserting (A, B) then (B, A) shares ONE PK row.
	status, conflicted, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epA,
		Right:          epB,
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	})
	if err != nil || conflicted || status != connectorwire.AliasStatusActive {
		t.Fatalf("upsert (A,B) = (%q, %v, %v)", status, conflicted, err)
	}
	status, conflicted, err = d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epB,
		Right:          epA,
		EvidenceSource: connectorwire.AliasEvidencePrepareResolved,
	})
	if err != nil || conflicted || status != connectorwire.AliasStatusActive {
		t.Fatalf("upsert (B,A) = (%q, %v, %v)", status, conflicted, err)
	}
	all, err := d.ListOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, epA.Connector, epA.Target, "")
	if err != nil || len(all) != 1 || all[0].Status != connectorwire.AliasStatusActive {
		t.Fatalf("expected 1 canonical row, got %+v (err=%v)", all, err)
	}

	// 2. Account isolation: acct_1 alias NEVER appears under acct_2.
	exp1, err := d.ExpandOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, epA.Connector, epA.Target, "")
	if err != nil || len(exp1) != 1 || exp1[0] != epB {
		t.Fatalf("expand acct_1 = %+v (err=%v)", exp1, err)
	}
	exp2, err := d.ExpandOutboundTargetAliases(ctx, "acct_2", connectorwire.TargetKindGroup, epA.Connector, epA.Target, "")
	if err != nil || len(exp2) != 0 {
		t.Fatalf("expand acct_2 leaked acct_1: %+v (err=%v)", exp2, err)
	}

	// 3. Kind isolation: group alias NEVER appears under user_p2p or bot_p2p.
	expDM, err := d.ExpandOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindUserP2P, epA.Connector, epA.Target, "")
	if err != nil || len(expDM) != 0 {
		t.Fatalf("expand user_p2p leaked group alias: %+v (err=%v)", expDM, err)
	}

	// 4. Thread isolation: chat-level alias does NOT expand thread-level query; thread-level edge requires BOTH thread_ids.
	if _, _, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epA,
		Right:          epBThr,
		EvidenceSource: connectorwire.AliasEvidenceConnectorAsserted,
	}); !errors.Is(err, ErrInvalidTargetAlias) {
		t.Fatalf("mixed chat/thread accepted: %v", err)
	}
	if stThr, confThr, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epAThr,
		Right:          epBThr,
		EvidenceSource: connectorwire.AliasEvidenceConnectorAsserted,
	}); err != nil || confThr || stThr != connectorwire.AliasStatusActive {
		t.Fatalf("thread-scoped alias failed: (%q, %v, %v)", stThr, confThr, err)
	}
	expThr, err := d.ExpandOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, epAThr.Connector, epAThr.Target, epAThr.Thread)
	if err != nil || len(expThr) != 1 || expThr[0] != epBThr {
		t.Fatalf("thread expand leaked chat-level peer: %+v (err=%v)", expThr, err)
	}

	// 5. Reject invalid inputs fail-closed (empty account_scope, invalid target_kind, self-loop, empty target filter).
	for _, bad := range []OutboundTargetAlias{
		{AccountScope: "", Kind: connectorwire.TargetKindGroup, Left: epA, Right: epB, EvidenceSource: connectorwire.AliasEvidencePrepareCanonical},
		{AccountScope: "acct_1", Kind: "unknown", Left: epA, Right: epB, EvidenceSource: connectorwire.AliasEvidencePrepareCanonical},
		{AccountScope: "acct_1", Kind: connectorwire.TargetKindGroup, Left: epA, Right: epA, EvidenceSource: connectorwire.AliasEvidencePrepareCanonical},
	} {
		if _, _, err := d.UpsertOutboundTargetAlias(ctx, bad); !errors.Is(err, ErrInvalidTargetAlias) {
			t.Fatalf("invalid edge %+v accepted: err=%v", bad, err)
		}
	}
	if _, err := d.QuerySendFacts(ctx, SendFactQuery{Targets: []SendFactTargetFilter{{}}}); !errors.Is(err, ErrInvalidTargetAlias) {
		t.Fatalf("empty SendFactTargetFilter must fail closed with ErrInvalidTargetAlias, got %v", err)
	}

	// 6. QuerySendFacts + SentAsUserWatermark across aliased multi-account <-> single-account peers,
	// strict account_scope isolation, and strict target_kind isolation!
	idSentA, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"feed_1","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Delivered via A acct_1",
		Summary:         "Delivered via A acct_1",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","outbound_event_id":"obe_00000000000000000000000000000021"}`),
		OutboundEventID: "obe_00000000000000000000000000000021",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Single-account peer conn_b delivered send with account_scope="default" AND one with omitted account_scope.
	idSentBDefault, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_b",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"canon_1","account_scope":"default","target_kind":"group"}`),
		Text:            "Delivered via B default",
		Summary:         "Delivered via B default",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","outbound_event_id":"obe_00000000000000000000000000000022"}`),
		OutboundEventID: "obe_00000000000000000000000000000022",
	})
	if err != nil {
		t.Fatal(err)
	}
	idSentBOmitted, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_b",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"canon_1","target_kind":"group"}`),
		Text:            "Delivered via B omitted account",
		Summary:         "Delivered via B omitted account",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","outbound_event_id":"obe_00000000000000000000000000000026"}`),
		OutboundEventID: "obe_00000000000000000000000000000026",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Peer row explicitly owned by acct_2 MUST NEVER appear in acct_1 query!
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_b",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"canon_1","account_scope":"acct_2","target_kind":"group"}`),
		Text:            "Delivered via B acct_2",
		Summary:         "Delivered via B acct_2",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","outbound_event_id":"obe_00000000000000000000000000000023"}`),
		OutboundEventID: "obe_00000000000000000000000000000023",
	}); err != nil {
		t.Fatal(err)
	}
	// Untagged multi-account row (account_scope="" and target_kind="") MUST NOT be swallowed by default or kind queries!
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_a",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"feed_1","identity":"bot"}`),
		Text:            "Untagged bot group send",
		Summary:         "Untagged bot group send",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","outbound_event_id":"obe_00000000000000000000000000000024"}`),
		OutboundEventID: "obe_00000000000000000000000000000024",
	}); err != nil {
		t.Fatal(err)
	}
	// Outcome unknown send must not advance watermark.
	if _, err := d.RecordSentAsUser(ctx, SentAsUser{
		At:              time.Now(),
		Connector:       "conn_b",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"canon_1","account_scope":"acct_1","target_kind":"group"}`),
		Text:            "Unknown via B",
		Summary:         "Unknown via B",
		Origin:          json.RawMessage(`{}`),
		LetThrough:      json.RawMessage(`{"outcome":"outcome_unknown","outbound_event_id":"obe_00000000000000000000000000000025"}`),
		OutboundEventID: "obe_00000000000000000000000000000025",
	}); err != nil {
		t.Fatal(err)
	}

	// (a) Multi-account acct_1 query with aliased single-account peer (AllowDefaultAccount: true)
	// finds idSentA + idSentBDefault + idSentBOmitted ONLY (never acct_2, never outcome_unknown)!
	q := SendFactQuery{
		AccountScope:  "acct_1",
		TargetKind:    connectorwire.TargetKindGroup,
		DeliveredOnly: true,
		Targets: []SendFactTargetFilter{
			{Connector: epA.Connector, Target: epA.Target, AllowDefaultAccount: false},
			{Connector: epB.Connector, Target: epB.Target, AllowDefaultAccount: true},
		},
	}
	facts, err := d.QuerySendFacts(ctx, q)
	if err != nil || len(facts) != 3 || facts[0].ID != idSentA || facts[1].ID != idSentBDefault || facts[2].ID != idSentBOmitted {
		t.Fatalf("QuerySendFacts(acct_1 + aliased default/omitted peer) = %+v (err=%v), want [%d, %d, %d]", facts, err, idSentA, idSentBDefault, idSentBOmitted)
	}
	wm, err := d.SentAsUserWatermark(ctx, q)
	if err != nil || wm != idSentBOmitted {
		t.Fatalf("SentAsUserWatermark = %d (err=%v), want %d", wm, err, idSentBOmitted)
	}

	// (b) Query for acct_2 sees ONLY acct_2 (never acct_1!).
	qAcct2 := SendFactQuery{
		AccountScope:  "acct_2",
		TargetKind:    connectorwire.TargetKindGroup,
		DeliveredOnly: true,
		Targets:       []SendFactTargetFilter{{Connector: epA.Connector, Target: epA.Target}},
	}
	if facts2, err := d.QuerySendFacts(ctx, qAcct2); err != nil || len(facts2) != 0 {
		t.Fatalf("QuerySendFacts(acct_2 on conn_a) leaked acct_1: %+v (err=%v)", facts2, err)
	}

	// (c) Query for "default" NEVER swallows untagged rows (account_scope="" / omitted).
	qDefault := SendFactQuery{
		AccountScope:  "default",
		DeliveredOnly: true,
		Targets:       []SendFactTargetFilter{{Connector: epA.Connector, Target: epA.Target}},
	}
	if factsDef, err := d.QuerySendFacts(ctx, qDefault); err != nil || len(factsDef) != 0 {
		t.Fatalf("QuerySendFacts(default) swallowed untagged multi-account row: %+v (err=%v)", factsDef, err)
	}
	qDefaultB := SendFactQuery{
		AccountScope:  "default",
		TargetKind:    connectorwire.TargetKindGroup,
		DeliveredOnly: true,
		Targets:       []SendFactTargetFilter{{Connector: epB.Connector, Target: epB.Target}},
	}
	if factsDefB, err := d.QuerySendFacts(ctx, qDefaultB); err != nil || len(factsDefB) != 1 || factsDefB[0].ID != idSentBDefault {
		t.Fatalf("QuerySendFacts(default on epB without AllowDefaultAccount) = %+v (err=%v), want only [%d] (excluding omitted %d)", factsDefB, err, idSentBDefault, idSentBOmitted)
	}

	// (d) Strict target_kind isolation: bot_p2p and user_p2p NEVER match untagged bot/group rows or group rows!
	for _, kind := range []connectorwire.TargetKind{connectorwire.TargetKindUserP2P, connectorwire.TargetKindBotP2P} {
		qKind := SendFactQuery{
			TargetKind:    kind,
			DeliveredOnly: true,
			Targets:       []SendFactTargetFilter{{Connector: epA.Connector, Target: epA.Target}},
		}
		if fk, err := d.QuerySendFacts(ctx, qKind); err != nil || len(fk) != 0 {
			t.Fatalf("QuerySendFacts(kind=%s) leaked group/untagged row: %+v (err=%v)", kind, fk, err)
		}
	}

	// 7. Bidirectional conflict quarantine: adding (epA -> epB2) conflicts with active (epA -> epB);
	// BOTH edges become 'conflicted' and NEITHER is returned by ExpandOutboundTargetAliases!
	stConf, isConf, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epA,
		Right:          epB2,
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	})
	if err != nil || !isConf || stConf != connectorwire.AliasStatusConflicted {
		t.Fatalf("conflicting edge = (%q, %v, %v), want (conflicted, true, nil)", stConf, isConf, err)
	}
	expAfterConflict, err := d.ExpandOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, epA.Connector, epA.Target, "")
	if err != nil || len(expAfterConflict) != 0 {
		t.Fatalf("quarantined alias still expanded: %+v (err=%v)", expAfterConflict, err)
	}
	// Re-inserting quarantined edge (epA, epB) NEVER resurrects it!
	stRes, isConfRes, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epA,
		Right:          epB,
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	})
	if err != nil || !isConfRes || stRes != connectorwire.AliasStatusConflicted {
		t.Fatalf("quarantined edge resurrected: (%q, %v, %v)", stRes, isConfRes, err)
	}
}

func TestOutboundTargetAliasesDefaultAccountSymmetricAndNewestFirstPostgres(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// 1. Symmetric default-account lookup returns active edge when a SINGLE unambiguous non-default account owns it.
	epLark1 := OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_sym_1"}
	epCLI := OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_sym_1"}
	if _, _, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epLark1,
		Right:          epCLI,
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	}); err != nil {
		t.Fatal(err)
	}
	symRows, err := d.ExpandOutboundTargetAliasesForDefaultAccount(ctx, connectorwire.TargetKindGroup, "larkcli", "oc_sym_1", "")
	if err != nil || len(symRows) != 1 || symRows[0].AccountScope != "1" {
		t.Fatalf("unambiguous default-account expansion = %+v (err=%v), want 1 row for acct 1", symRows, err)
	}

	// 2. When a SECOND distinct non-default account also claims (larkcli, oc_sym_1), expansion MUST fail closed!
	epLark2 := OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_sym_2"}
	if _, _, err := d.UpsertOutboundTargetAlias(ctx, OutboundTargetAlias{
		AccountScope:   "2",
		Kind:           connectorwire.TargetKindGroup,
		Left:           epLark2,
		Right:          epCLI,
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	}); err != nil {
		t.Fatal(err)
	}
	ambigRows, err := d.ExpandOutboundTargetAliasesForDefaultAccount(ctx, connectorwire.TargetKindGroup, "larkcli", "oc_sym_1", "")
	if err != nil || len(ambigRows) != 0 {
		t.Fatalf("ambiguous multi-account expansion must fail closed: got %+v (err=%v)", ambigRows, err)
	}

	// 3. NewestFirst returns the true newest N rows (#56..#60) in ascending chronological order,
	// and AllowDefaultAccount with AccountScope="default" matches both "" (omitted) and "default"!
	baseAt := time.Now().UTC().Add(-time.Hour)
	var ids []int64
	for i := 1; i <= 60; i++ {
		tgt := `{"chat":"oc_busy","target_kind":"group","account_scope":"default"}`
		if i == 60 {
			tgt = `{"chat":"oc_busy","target_kind":"group"}` // omitted account_scope
		}
		id, err := d.RecordSentAsUser(ctx, SentAsUser{
			At:         baseAt.Add(time.Duration(i) * time.Second),
			Connector:  "larkcli",
			Action:     "message_send",
			Target:     json.RawMessage(tgt),
			Text:       fmt.Sprintf("msg %d", i),
			LetThrough: json.RawMessage(`{"outcome":"pending"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.SetSentAsUserSettlementSeq(ctx, id, string(connectorwire.SendFactOutcomeSent), fmt.Sprintf("om_busy_%d", i), "", nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	newest5, err := d.QuerySendFacts(ctx, SendFactQuery{
		AccountScope:  "default",
		TargetKind:    connectorwire.TargetKindGroup,
		DeliveredOnly: true,
		NewestFirst:   true,
		Limit:         5,
		Targets:       []SendFactTargetFilter{{Connector: "larkcli", Target: "oc_busy", AllowDefaultAccount: true}},
	})
	if err != nil || len(newest5) != 5 {
		t.Fatalf("NewestFirst(5) = len %d (err=%v), want 5", len(newest5), err)
	}
	for i := range 5 {
		wantID := ids[55+i]
		if newest5[i].ID != wantID {
			t.Fatalf("NewestFirst(5)[%d].ID = %d, want %d (row #%d)", i, newest5[i].ID, wantID, 56+i)
		}
	}
}

func TestQuerySendFactsKeysetPaginationAndTiedSeqPostgres(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// Insert 11 delivered rows, then engineer BOTH tie directions on COALESCE(settled_seq, id):
	//   Tie 1 (NULL before non-NULL): row #3 has (settled_seq=NULL, id=X), row #4 has (settled_seq=X, id=Y>X)
	//   Tie 2 (non-NULL before NULL): row #6 has (settled_seq=Z, id=U<Z), row #7 has (settled_seq=NULL, id=Z)
	//   Tie 3 (non-NULL == non-NULL): row #9 and row #10 share the same settled_seq with distinct IDs
	// Paginating with Limit=3 places page boundaries squarely across the ties so any dropped or duplicated row fails.
	baseAt := time.Now().UTC().Add(-10 * time.Minute)
	var ids []int64
	for i := 1; i <= 11; i++ {
		id, err := d.RecordSentAsUser(ctx, SentAsUser{
			At:         baseAt.Add(time.Duration(i) * time.Second),
			Connector:  "larkcli",
			Action:     "message_send",
			Target:     json.RawMessage(`{"chat":"oc_keyset","target_kind":"group","account_scope":"default"}`),
			Text:       fmt.Sprintf("keyset msg %d", i),
			LetThrough: json.RawMessage(`{"outcome":"pending"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.SetSentAsUserSettlementSeq(ctx, id, string(connectorwire.SendFactOutcomeSent), fmt.Sprintf("om_ks_%d", i), "", nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// Tie 1: (NULL, ids[2]) < (ids[2], ids[3])
	if _, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET settled_seq = NULL WHERE id = $1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET settled_seq = $1 WHERE id = $2`, ids[2], ids[3]); err != nil {
		t.Fatal(err)
	}
	// Tie 2: (ids[6], ids[5]) < (NULL, ids[6])
	if _, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET settled_seq = $1 WHERE id = $2`, ids[6], ids[5]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET settled_seq = NULL WHERE id = $1`, ids[6]); err != nil {
		t.Fatal(err)
	}
	// Tie 3: (ids[8]+100, ids[8]) < (ids[8]+100, ids[9])
	tie3Seq := ids[8] + 100
	if _, err := d.pool.Exec(ctx, `UPDATE sent_as_user SET settled_seq = $1 WHERE id IN ($2, $3)`, tie3Seq, ids[8], ids[9]); err != nil {
		t.Fatal(err)
	}

	// Reference full scan without pagination.
	baseQ := SendFactQuery{
		AccountScope:    "default",
		TargetKind:      connectorwire.TargetKindGroup,
		DeliveredOnly:   true,
		ExcludeRecalled: true,
		Targets:         []SendFactTargetFilter{{Connector: "larkcli", Target: "oc_keyset", AllowDefaultAccount: true}},
		Limit:           100,
	}
	wantAll, err := d.QuerySendFacts(ctx, baseQ)
	if err != nil || len(wantAll) != 11 {
		t.Fatalf("full scan = %d rows (err=%v), want 11", len(wantAll), err)
	}

	// Paginate with pageSize=2 and pageSize=3 (both hit ties right on page boundaries)
	// starting from afterSeq=0 AND starting from afterSeq=firstRowSeq!
	for _, pageSize := range []int{2, 3} {
		var got []SentAsUser
		var afterSeq, afterID int64
		for pages := 0; pages < 20; pages++ {
			q := baseQ
			q.AfterSettledSeq = afterSeq
			q.AfterRowID = afterID
			q.Limit = pageSize
			page, err := d.QuerySendFacts(ctx, q)
			if err != nil {
				t.Fatalf("pageSize=%d page=%d err=%v", pageSize, pages, err)
			}
			if len(page) == 0 {
				break
			}
			got = append(got, page...)
			last := page[len(page)-1]
			nextSeq := last.SettledSeq
			if nextSeq <= 0 {
				nextSeq = last.ID
			}
			if nextSeq < afterSeq || (nextSeq == afterSeq && last.ID <= afterID) {
				t.Fatalf("pageSize=%d cursor failed to advance: prev=(%d,%d) next=(%d,%d)", pageSize, afterSeq, afterID, nextSeq, last.ID)
			}
			afterSeq, afterID = nextSeq, last.ID
			if len(page) < pageSize {
				break
			}
		}
		if len(got) != len(wantAll) {
			t.Fatalf("pageSize=%d got %d rows, want %d", pageSize, len(got), len(wantAll))
		}
		for i := range wantAll {
			if got[i].ID != wantAll[i].ID || got[i].SettledSeq != wantAll[i].SettledSeq {
				t.Fatalf("pageSize=%d row[%d] = (id=%d seq=%d), want (id=%d seq=%d)",
					pageSize, i, got[i].ID, got[i].SettledSeq, wantAll[i].ID, wantAll[i].SettledSeq)
			}
		}
	}
}
