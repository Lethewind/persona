package taskapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestFindingsTakeoverPolicy(t *testing.T) {
	t.Run("eligibility", func(t *testing.T) {
		if !FindingsTakeoverEligible(true, true, "dir1", "conv1", false, false) {
			t.Fatal("eligible main caller for another supervisor was rejected")
		}
		for _, tc := range []struct {
			name         string
			main, origin bool
			sup          string
			bg, ref      bool
		}{
			{"non_main", false, true, "dir1", false, false},
			{"no_origin", true, false, "dir1", false, false},
			{"empty_supervisor", true, true, "", false, false},
			{"same_as_main", true, true, "conv1", false, false},
			{"background", true, true, "bg1", true, false},
			{"leader_ref", true, true, "box/a1", false, true},
		} {
			if FindingsTakeoverEligible(tc.main, tc.origin, tc.sup, "conv1", tc.bg, tc.ref) {
				t.Fatalf("case %s should not be eligible", tc.name)
			}
		}
	})

	t.Run("store_unavailable", func(t *testing.T) {
		if decided, allowed := FindingsTakeoverStoreUnavailable(true, true, true, true, true, true); !decided || allowed {
			t.Fatalf("archive store error must fail closed: decided=%v allowed=%v", decided, allowed)
		}
		if decided, allowed := FindingsTakeoverStoreUnavailable(false, false, false, false, false, false); decided || allowed {
			t.Fatalf("no store fact should remain undecided: decided=%v allowed=%v", decided, allowed)
		}
		for _, tc := range []struct {
			name                                     string
			archived, outside, deleted, inbox, aside bool
		}{
			{"archived", true, false, false, false, false},
			{"outside_direction", false, true, false, false, false},
			{"deleted", false, false, true, false, false},
			{"inbox", false, false, false, true, false},
			{"aside", false, false, false, false, true},
		} {
			if decided, allowed := FindingsTakeoverStoreUnavailable(false, tc.archived, tc.outside, tc.deleted, tc.inbox, tc.aside); !decided || !allowed {
				t.Fatalf("case %s = (%v, %v), want (true, true)", tc.name, decided, allowed)
			}
		}
	})

	t.Run("session_unavailable", func(t *testing.T) {
		cases := []struct {
			name string
			got  bool
			want bool
		}{
			{"listed_live_refused", FindingsTakeoverSessionUnavailable(true, true, false, true, true, false, false, false, true), false},
			{"listed_inactive_allowed", FindingsTakeoverSessionUnavailable(true, false, false, false, false, false, false, false, false), true},
			{"archived_row_allowed", FindingsTakeoverSessionUnavailable(false, false, true, false, false, false, false, false, false), true},
			{"offline_machine_refused", FindingsTakeoverSessionUnavailable(false, false, false, false, true, false, false, false, true), false},
			{"inventory_read_err_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, false, false, false, false, true), false},
			{"inventory_live_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, true, true, false, true), false},
			{"inventory_inactive_allowed", FindingsTakeoverSessionUnavailable(false, false, false, true, true, true, false, false, false), true},
			{"active_leader_absent_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, true, true), false},
			{"non_leader_incomplete_inventory_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, false, false), false},
			{"non_leader_absent_complete_inventory_allowed", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, false, true), true},
		}
		for _, tc := range cases {
			if tc.got != tc.want {
				t.Fatalf("%s = %v, want %v", tc.name, tc.got, tc.want)
			}
		}
	})

	t.Run("listed_side_status", func(t *testing.T) {
		if got := ListedSideStatus(proto.Session{Assistant: true}); got != "" {
			t.Fatalf("live assistant = %q, want empty", got)
		}
		if got := ListedSideStatus(proto.Session{Assistant: true, Archived: true}); got != "archived" {
			t.Fatalf("archived = %q, want archived", got)
		}
		if got := ListedSideStatus(proto.Session{Assistant: false}); got != "gone" {
			t.Fatalf("non-assistant = %q, want gone", got)
		}
		del := proto.Session{Assistant: true}
		del.SetDeleted(true)
		if got := ListedSideStatus(del); got != "gone" {
			t.Fatalf("deleted = %q, want gone", got)
		}
	})

	t.Run("logical_segment_runtime_and_target", func(t *testing.T) {
		if got := LogicalSegmentRuntime("claude", "agy-gw", "agy"); got != "claude" {
			t.Fatalf("explicit route = %q, want claude", got)
		}
		if got := LogicalSegmentRuntime("", "agy-gw", ""); got != "agy" {
			t.Fatalf("agy launcher = %q, want agy", got)
		}
		if got := LogicalSegmentRuntime("", "", "agy"); got != "agy" {
			t.Fatalf("agy engine = %q, want agy", got)
		}
		if got := LogicalSegmentRuntime("", "codex", "codex"); got != "" {
			t.Fatalf("non-agy legacy = %q, want empty", got)
		}
		if decided, allowed, _, _, _, _ := ResolveLogicalTakeoverTarget(nil, db.ErrConversationDeleted, "box", "dir1"); !decided || !allowed {
			t.Fatalf("deleted err = (%v, %v), want (true, true)", decided, allowed)
		}
		if decided, allowed, _, _, _, _ := ResolveLogicalTakeoverTarget(&db.LogicalConversation{Deleted: true}, nil, "box", "dir1"); !decided || !allowed {
			t.Fatalf("deleted row = (%v, %v), want (true, true)", decided, allowed)
		}
		if decided, allowed, _, _, _, _ := ResolveLogicalTakeoverTarget(nil, errors.New("db down"), "box", "dir1"); !decided || allowed {
			t.Fatalf("store err = (%v, %v), want (true, false)", decided, allowed)
		}
		if decided, allowed, check, m, id, rt := ResolveLogicalTakeoverTarget(nil, nil, "box", "dir1"); decided || allowed || check || m != "box" || id != "dir1" || rt != "" {
			t.Fatalf("non-logical = (%v,%v,%v,%q,%q,%q)", decided, allowed, check, m, id, rt)
		}
		switching := &db.LogicalConversation{MachineID: "box", SessionID: "dir1", Switch: &db.ConversationSwitch{Phase: "preparing"}}
		if decided, allowed, _, _, _, _ := ResolveLogicalTakeoverTarget(switching, nil, "box", "dir1"); !decided || allowed {
			t.Fatalf("in-flight switch = (%v, %v), want (true, false)", decided, allowed)
		}
		var activeSeg logwire.Segment
		activeSeg.ID, activeSeg.Ordinal, activeSeg.MachineID, activeSeg.SessionID, activeSeg.State = "s2", 2, "remote", "agy-seg-2", "active"
		switched := &db.LogicalConversation{
			MachineID: "box", SessionID: "dir1",
			Switch:   &db.ConversationSwitch{Phase: "active"},
			Segments: []logwire.Segment{activeSeg},
			Routes:   map[string]db.SegmentRoute{"s2": {Runtime: "agy"}},
		}
		if decided, allowed, check, m, id, rt := ResolveLogicalTakeoverTarget(switched, nil, "box", "dir1"); decided || allowed || !check || m != "remote" || id != "agy-seg-2" || rt != "agy" {
			t.Fatalf("active switched = (%v,%v,%v,%q,%q,%q)", decided, allowed, check, m, id, rt)
		}
	})

	t.Run("inventory_ready_and_placeholder_check", func(t *testing.T) {
		remote := proto.Session{SessionID: "remote-live", Assistant: true, Agent: "agy"}
		remote.SetExecutionMachineID(wireids.MachineID("other-box"))
		placeholderOnly := []proto.Session{
			{SessionID: "dir1", Assistant: true, Status: proto.StatusOffline, LogicalPlaceholder: true},
			{SessionID: "agy-ph", Assistant: true, Agent: "agy", Status: proto.StatusOffline, LogicalPlaceholder: true},
			remote,
		}
		if SideRuntimeInventoryReady("dir1", "", placeholderOnly) || SideRuntimeInventoryReady("agy-1", "agy", placeholderOnly) {
			t.Fatal("placeholders or remote-projected rows must not mark inventory ready")
		}
		listed, rowLive, ready := FindingsTakeoverInventoryCheck("dir1", "seg-1", "", placeholderOnly)
		if listed || rowLive || ready {
			t.Fatalf("placeholder-only inventory = (%v,%v,%v), want (false,false,false)", listed, rowLive, ready)
		}
		withClaude := append(append([]proto.Session(nil), placeholderOnly...), proto.Session{SessionID: "main-chat", Assistant: true, Agent: "claude"})
		if !SideRuntimeInventoryReady("seg-1", "", withClaude) {
			t.Fatal("real Claude assistant should mark non-agy inventory ready")
		}
		if SideRuntimeInventoryReady("agy-seg-2", "", withClaude) || SideRuntimeInventoryReady("uuid-seg", "agy", withClaude) {
			t.Fatal("Claude-only list must not mark agy inventory ready")
		}
		listed, rowLive, ready = FindingsTakeoverInventoryCheck("dir1", "seg-1", "", withClaude)
		if listed || rowLive || !ready {
			t.Fatalf("offline placeholder with real Claude session = (%v,%v,%v), want (false,false,true)", listed, rowLive, ready)
		}
		withAgy := append(append([]proto.Session(nil), withClaude...), proto.Session{SessionID: "live-agy", Assistant: true, Agent: "agy"})
		listed, rowLive, ready = FindingsTakeoverInventoryCheck("dir1", "uuid-seg", "agy", withAgy)
		if listed || rowLive || !ready {
			t.Fatalf("offline agy placeholder with real agy session = (%v,%v,%v), want (false,false,true)", listed, rowLive, ready)
		}
		livePhysical := []proto.Session{{SessionID: "dir1", Assistant: true, Agent: "claude"}}
		listed, rowLive, ready = FindingsTakeoverInventoryCheck("dir1", "dir1", "", livePhysical)
		if !listed || !rowLive || !ready {
			t.Fatalf("real live physical session = (%v,%v,%v), want (true,true,true)", listed, rowLive, ready)
		}
		archivedPlaceholder := []proto.Session{{SessionID: "dir1", Assistant: true, Archived: true, LogicalPlaceholder: true}}
		listed, rowLive, ready = FindingsTakeoverInventoryCheck("dir1", "seg-1", "", archivedPlaceholder)
		if !listed || rowLive || ready {
			t.Fatalf("archived placeholder = (%v,%v,%v), want (true,false,false)", listed, rowLive, ready)
		}
	})
}

func TestFindingHelpers(t *testing.T) {
	if !ValidInvestigationFindingID("log_gap-1") || ValidInvestigationFindingID("bad id") {
		t.Fatal("unexpected finding ID validation")
	}
	if id, ok := FindingDropID("Drop investigation finding log_gap-1?"); !ok || id != "log_gap-1" {
		t.Fatalf("FindingDropID = (%q, %v)", id, ok)
	}
	if _, ok := FindingDropID("Drop something else?"); ok {
		t.Fatal("accepted non-drop question")
	}
	const next = "Diagnose the missing log"
	if FindingTextBinding("Do not "+next, next) {
		t.Fatal("negated title matched as finding binding")
	}
	if !FindingTextBinding(next, next) || !FindingTextBinding("note\nCompletes: "+next, next) || !FindingTextBinding("Finding: "+next, next) {
		t.Fatal("explicit finding reference did not match")
	}
	if !FindingDoneWhenHas([]string{"  Diagnose   the missing log "}, next) {
		t.Fatal("FindingDoneWhenHas did not match normalized spacing")
	}
	met := []db.TodoCriterion{{Criterion: next, State: "met", Evidence: "checked", By: "supervisor:conv1"}}
	if !FindingCriteriaSupervisorMet(met) || !FindingActionMet(met, next) {
		t.Fatal("supervisor-verified met criterion was rejected")
	}
	if FindingCriteriaSupervisorMet(nil) || FindingActionMet([]db.TodoCriterion{{Criterion: next, State: "met", Evidence: "checked", By: "agent"}}, next) {
		t.Fatal("non-supervisor or empty criteria unexpectedly passed")
	}
	if !ReviewChecksHaveEvidence([]assistantwire.ReviewCheck{{Met: true, Evidence: "proof"}}) ||
		ReviewChecksHaveEvidence([]assistantwire.ReviewCheck{{Met: true, Evidence: "  "}}) {
		t.Fatal("unexpected ReviewChecksHaveEvidence result")
	}
	if !OrphanCoversAgent("orphaned:box/a1,box/a2@123", "box", "a2") || OrphanCoversAgent("orphaned:box/a1@123", "box", "a2") || OrphanCoversAgent("other:box/a1@123", "box", "a1") {
		t.Fatal("unexpected OrphanCoversAgent result")
	}
	_, followUps, _, _, _, _, explicit, err := CleanFindingDisposition("f1", "", []string{" todo_1 ", "", "todo_2"}, "", "", "", "")
	if err != nil || !explicit || len(followUps) != 2 || followUps[0] != "todo_1" {
		t.Fatalf("CleanFindingDisposition followUps = (%v, %v, %v)", followUps, explicit, err)
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "", []string{"todo_1", "todo_1"}, "", "", "", ""); err == nil {
		t.Fatal("duplicate follow_up_todo_ids should fail")
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "todo_1", []string{"todo_2"}, "", "", "", ""); err == nil {
		t.Fatal("both follow_up_todo_id and follow_up_todo_ids should fail")
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "", nil, "", "checked", "dec_1", ""); err == nil {
		t.Fatal("multiple dispositions should fail")
	}
	seen := map[string]bool{}
	id, sum, nextAct, src, err := CleanInvestigationFinding(" f1 ", " Summary ", " Do next ", " report#1 ", seen)
	if err != nil || id != "f1" || sum != "Summary" || nextAct != "Do next" || src != "report#1" {
		t.Fatalf("CleanInvestigationFinding = (%q,%q,%q,%q,%v)", id, sum, nextAct, src, err)
	}
	if _, _, _, _, err := CleanInvestigationFinding("f1", "Dup", "Do next", "report#2", seen); err == nil {
		t.Fatal("duplicate finding id should fail")
	}
	if _, _, _, _, err := CleanInvestigationFinding("bad id", "Sum", "Do next", "report#2", seen); err == nil {
		t.Fatal("invalid finding id should fail")
	}
}

func TestFindingDropIDs(t *testing.T) {
	for question, want := range map[string][]string{
		"Drop investigation finding logs?":                 {"logs"},
		" Drop investigation findings logs, rollout, f3? ": {"logs", "rollout", "f3"},
		"Drop investigation findings logs?":                {"logs"},
		"Drop investigation findings logs,rollout?":        {"logs", "rollout"},
	} {
		if ids, ok := FindingDropIDs(question); !ok || !slices.Equal(ids, want) {
			t.Errorf("FindingDropIDs(%q) = (%v, %v), want %v", question, ids, ok, want)
		}
	}
	tooMany := make([]string, maxFindingDropIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("f%d", i)
	}
	if ids, _ := FindingDropIDs("Drop investigation findings all?"); !slices.Equal(ids, []string{"all"}) {
		t.Errorf(`"all" is not a wildcard, only a finding of that ID: %v`, ids)
	}
	for _, question := range []string{
		"Drop investigation findings *?",
		"Drop investigation findings logs, logs?",
		"Drop investigation findings logs, , rollout?",
		"Drop investigation findings logs rollout?",
		"Drop investigation findings logs, rollout",
		"Drop investigation findings ?",
		"Drop investigation finding logs, rollout?",
		"Drop the investigation findings logs, rollout?",
		"Drop investigation findings " + strings.Join(tooMany, ", ") + "?",
	} {
		if ids, ok := FindingDropIDs(question); ok {
			t.Errorf("FindingDropIDs(%q) accepted %v", question, ids)
		}
	}
	if names, ok := FindingDropNames("Drop investigation findings logs, rollout?"); !ok || names != "logs, rollout" {
		t.Fatalf("FindingDropNames = (%q, %v)", names, ok)
	}
}

func TestOwnerFindingDrop(t *testing.T) {
	reported := time.Date(2026, 1, 2, 3, 4, 5, 6789, time.UTC)
	owner := func(question string) db.TodoDecisionRow {
		return db.TodoDecisionRow{ID: "dec_1", Question: question, Choice: "Drop", Reason: "No longer needed.",
			Source: db.DecisionManual, SourceMessage: FindingOwnerDecisionPrefix + "dec_1", CreatedAt: reported.Add(time.Minute)}
	}
	bulk := owner("Drop investigation findings logs, rollout?")
	for _, finding := range []string{"logs", "rollout"} {
		if !OwnerFindingDrop(bulk, "dec_1", finding, reported) {
			t.Errorf("one owner answer on a list did not drop %q", finding)
		}
	}
	if OwnerFindingDrop(bulk, "dec_1", "metrics", reported) {
		t.Error("a list dropped a finding it does not name")
	}
	if !OwnerFindingDrop(owner("Drop investigation finding logs?"), "dec_1", "logs", reported) {
		t.Error("the single-finding question no longer drops its finding")
	}
	for name, edit := range map[string]func(*db.TodoDecisionRow){
		"another decision":      func(d *db.TodoDecisionRow) { d.ID = "dec_2" },
		"agent source":          func(d *db.TodoDecisionRow) { d.Source = db.DecisionAgent },
		"no owner provenance":   func(d *db.TodoDecisionRow) { d.SourceMessage = "" },
		"copied provenance":     func(d *db.TodoDecisionRow) { d.SourceMessage = FindingOwnerDecisionPrefix + "dec_2" },
		"relayed by a session":  func(d *db.TodoDecisionRow) { d.SourceMachine, d.SourceSession = "box", "conv1" },
		"kept":                  func(d *db.TodoDecisionRow) { d.Choice = "Keep" },
		"no reason":             func(d *db.TodoDecisionRow) { d.Reason = "  " },
		"before the report":     func(d *db.TodoDecisionRow) { d.CreatedAt = reported.Add(-time.Second) },
		"superseded":            func(d *db.TodoDecisionRow) { d.SupersededBy = "dec_3" },
		"not a drop question":   func(d *db.TodoDecisionRow) { d.Question = "Drop logs and rollout?" },
		"implicit all findings": func(d *db.TodoDecisionRow) { d.Question = "Drop investigation findings all?" },
	} {
		d := bulk
		edit(&d)
		if OwnerFindingDrop(d, "dec_1", "logs", reported) {
			t.Errorf("%s: decision dropped the finding", name)
		}
	}
	if !OwnerFindingDrop(bulk, "dec_1", "logs", bulk.CreatedAt) {
		t.Error("a decision written in the report's microsecond was refused")
	}
}

func TestReportFindingNextAliases(t *testing.T) {
	for _, name := range []string{"next", "next_step", "next_action"} {
		raw := json.RawMessage(`{"id":"logs","summary":"Missing log","source":"test","` + name + `":"Inspect logs"}`)
		_, _, next, _, err := DecodeReportedFinding(raw, map[string]bool{})
		if err != nil || next != "Inspect logs" {
			t.Fatalf("%s: %q %v", name, next, err)
		}
	}
	if _, _, _, _, err := DecodeReportedFinding(json.RawMessage(`{"next":"Inspect logs","next_step":"Other"}`), map[string]bool{}); err == nil || !strings.Contains(err.Error(), "findings[].next") {
		t.Fatalf("conflict: %v", err)
	}
}
