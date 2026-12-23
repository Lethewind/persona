package sidebar

import (
	"cmp"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPreserveOfflineDirectionsAndPinsLifecycle(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(30 * time.Minute)
	t2 := t0.Add(time.Hour)
	staleSentinel := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)

	sameMachine := func(a, b string) bool {
		norm := func(m string) string {
			if m == "host-alias" {
				return "host"
			}
			return m
		}
		return norm(a) != "" && norm(a) == norm(b)
	}
	canonical := func(m string) string {
		if m == "host-alias" {
			return "host"
		}
		return m
	}

	dirs := []PreservedDirection{
		{id: "main-chat", machineID: "host", name: "Main"},
		{id: "agy-dir-1", machineID: "host-alias", name: "Kernel Direction", createdAt: t0},
		{id: "agy-dir-2", machineID: "", fallbackName: "Project Fallback", createdAt: staleSentinel},
		{id: "agy-dir-pinned", machineID: "", name: "Pinned Direction", createdAt: t0},
		{id: "online-dir", machineID: "host", name: "Online Direction", createdAt: t0},
	}
	pins := []assistantwire.ConversationPin{
		{ConversationID: wireids.ConversationID("bg-chat"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-dir-pinned"), MachineID: wireids.MachineID("host-alias")},
		{ConversationID: wireids.ConversationID("agy-pin-1"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-archived"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-deleted"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-private"), MachineID: wireids.MachineID("host")},
	}

	p := NewOfflinePreserver("", "host", "main-chat", "bg-chat", dirs, pins, sameMachine, canonical)
	p.excludedOverride = func(machine, sid string) bool {
		return sid == "agy-pin-deleted" && sameMachine(machine, "host")
	}
	p.lookupOverride = func(machine, sid string) (preservedMeta, bool) {
		switch sid {
		case "agy-dir-1":
			return preservedMeta{
				title:       "1216 | design | kernel",
				updatedAt:   t1,
				seenAt:      t2,
				rev:         42,
				tags:        []string{"core"},
				modelPick:   &proto.ModelPick{Launcher: "agy", Model: "gemini-pro"},
				queued:      []string{"queued note"},
				undelivered: []proto.UndeliveredMessage{{ID: "u1", Text: "pending"}},
			}, true
		case "agy-dir-2":
			return preservedMeta{
				machineID: "host",
				updatedAt: staleSentinel,
			}, true
		case "agy-dir-pinned":
			return preservedMeta{
				updatedAt: t1,
				rev:       9,
			}, true
		case "agy-pin-1":
			return preservedMeta{
				title:     "1216 | fix | pinned thread",
				updatedAt: t2,
				rev:       17,
				origin:    "user",
			}, true
		case "agy-pin-archived":
			return preservedMeta{title: "Archived pin", archived: true}, true
		case "agy-pin-private":
			return preservedMeta{title: "Health chat", privateSpace: true}, true
		default:
			return preservedMeta{}, false
		}
	}

	existing := []proto.Session{
		{MachineID: "host", SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "host", SessionID: "online-dir", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking, Title: "Live Online Direction"},
	}

	missing := p.Missing(existing)
	wantMissing := []string{"agy-dir-1", "agy-dir-2", "agy-dir-pinned", "agy-pin-1", "agy-pin-archived", "agy-pin-deleted", "agy-pin-private"}
	if len(missing) != len(wantMissing) {
		t.Fatalf("Missing = %v, want %v", missing, wantMissing)
	}
	for i := range wantMissing {
		if missing[i] != wantMissing[i] {
			t.Fatalf("Missing[%d] = %q, want %q", i, missing[i], wantMissing[i])
		}
	}

	got, added := p.Preserve(t.Context(), existing)
	if added != 4 {
		t.Fatalf("added = %d, want 4; rows=%+v", added, got)
	}
	byID := make(map[string]proto.Session, len(got))
	for _, r := range got {
		if _, dup := byID[r.SessionID]; dup {
			t.Fatalf("duplicate session row for %q", r.SessionID)
		}
		byID[r.SessionID] = r
	}

	for _, forbidden := range []string{"agy-pin-archived", "agy-pin-deleted", "agy-pin-private", "bg-chat"} {
		if _, ok := byID[forbidden]; ok {
			t.Fatalf("forbidden session %q must not be preserved", forbidden)
		}
	}

	d1 := byID["agy-dir-1"]
	if d1.MachineID != "host" || !d1.Assistant || !d1.LogicalPlaceholder ||
		d1.Status != proto.StatusOffline || d1.State != proto.StateOffline ||
		d1.Title != "Kernel Direction" || !d1.UpdatedAt.Equal(t2) || d1.Rev != 42 ||
		d1.ModelPick == nil || d1.ModelPick.Launcher != "agy" ||
		d1.Tags == nil || len(*d1.Tags) != 1 || (*d1.Tags)[0] != "core" ||
		len(d1.Queued) != 1 || d1.Undelivered == nil || len(*d1.Undelivered) != 1 {
		t.Fatalf("unexpected agy-dir-1 row: %+v", d1)
	}

	d2 := byID["agy-dir-2"]
	if d2.MachineID != "host" || d2.Title != "Project Fallback" || !d2.UpdatedAt.IsZero() {
		t.Fatalf("unexpected agy-dir-2 row (pre-2000 timestamp must be ignored): %+v", d2)
	}

	dp := byID["agy-dir-pinned"]
	if dp.MachineID != "host" || dp.Title != "Pinned Direction" || dp.Rev != 9 {
		t.Fatalf("unexpected orthogonal pinned direction row: %+v", dp)
	}

	p1 := byID["agy-pin-1"]
	if p1.MachineID != "host" || p1.Title != "1216 | fix | pinned thread" || !p1.UpdatedAt.Equal(t2) || p1.Rev != 17 {
		t.Fatalf("unexpected agy-pin-1 row: %+v", p1)
	}

	// Live recovery: when the runtime reports the 4 sessions again (including raw node rows without
	// Assistant/MachineID pre-set when machineFilter is active), zero placeholders are emitted.
	recovered := []proto.Session{
		{MachineID: "host", SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle},
		{MachineID: "host", SessionID: "online-dir", Assistant: true, Status: proto.StatusIdle},
		{SessionID: "agy-dir-1", Status: proto.StatusIdle, Agent: "agy"},
		{SessionID: "agy-dir-2", Status: proto.StatusIdle, Agent: "agy"},
		{SessionID: "agy-dir-pinned", Status: proto.StatusIdle, Agent: "agy"},
		{SessionID: "agy-pin-1", Status: proto.StatusWorking, Agent: "agy"},
	}
	p.machineFilter = "host"
	merged, addedAfter := p.Preserve(t.Context(), recovered)
	if addedAfter != 0 || len(merged) != len(recovered) {
		t.Fatalf("recovery produced duplicates: added=%d len=%d want=%d", addedAfter, len(merged), len(recovered))
	}
}

type stubDurablePreserveStore struct {
	regs    map[string][]db.SpaceConversation
	history map[[2]string]*db.ConversationHistory
}

func (s stubDurablePreserveStore) ConversationRegistrations(_ context.Context, id string) ([]db.SpaceConversation, error) {
	return s.regs[id], nil
}

func (s stubDurablePreserveStore) ConversationHistory(_ context.Context, machine, id string) (*db.ConversationHistory, error) {
	return s.history[[2]string{machine, id}], nil
}

func TestPreserveWithBooksDurableMetadataAndExclusions(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 15, 0, 0, time.UTC)
	feedTime := at.Add(10 * time.Minute)

	store := stubDurablePreserveStore{
		regs: map[string][]db.SpaceConversation{
			"agy-pin-hist": {{
				MachineID: "host", SessionID: "agy-pin-hist", Space: "",
				Title: "Durable History Title", Activity: at, Revision: 31,
			}},
			"agy-pin-space": {{
				MachineID: "host", SessionID: "agy-pin-space", Space: "health",
				Title: "Private Health Chat", Activity: at, Revision: 5,
			}},
		},
		history: map[[2]string]*db.ConversationHistory{
			{"host", "agy-dir-hist"}: {MachineID: "host", SessionID: "agy-dir-hist", Revision: 55},
		},
	}

	dirs := []PreservedDirection{
		MergePreservedDirection("agy-dir-hist", "host", "Direction With History", &at, "", "", "", time.Time{}),
		{id: "agy-dir-retired-seg", machineID: "host", name: "Retired Segment"},
		{id: "agy-dir-deleted-logical", machineID: "host", name: "Deleted Logical"},
		{id: "agy-dir-guest", machineID: "host", name: "Guest Chat"},
		{id: "agy-dir-tombstone", machineID: "host", name: "Deleted Tombstone"},
	}
	pins := []assistantwire.ConversationPin{
		{ConversationID: wireids.ConversationID("agy-pin-hist"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-space"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-inbox"), MachineID: wireids.MachineID("host")},
		{ConversationID: wireids.ConversationID("agy-pin-aside"), MachineID: wireids.MachineID("host")},
	}

	finalized := map[string]bool{}
	p := NewOfflinePreserver("", "host", "", "", dirs, pins, nil, nil).
		WithLedgers(
			store,
			[]PreservedDeletion{NewPreservedDeletion("host", "agy-dir-tombstone")},
			nil,
			map[string]string{
				"agy-dir-hist": "", "agy-pin-hist": "",
				"agy-dir-retired-seg": "", "agy-dir-deleted-logical": "",
				"agy-dir-guest": "", "agy-dir-tombstone": "",
			},
			[]db.LogicalConversation{
				{
					MachineID: "host", SessionID: "root-conv",
					Segments: []logwire.Segment{
						{ID: "s1", MachineID: "host", SessionID: "agy-dir-retired-seg", State: "retired"},
					},
				},
				{MachineID: "host", SessionID: "agy-dir-deleted-logical", Deleted: true},
			},
			func(_ context.Context, _, id string) bool { return id == "agy-dir-guest" },
		).
		WithViews(
			map[string]*assistantwire.SessionView{
				"agy-pin-inbox": {MachineID: "host", SessionID: "agy-pin-inbox", Origin: "inbox", Archived: true},
				"agy-pin-aside": {MachineID: "host", SessionID: "agy-pin-aside", Origin: "aside"},
			},
			nil,
			nil,
			map[string]time.Time{"agy-dir-hist": feedTime},
			nil,
		).
		WithMetaHelpers(nil, nil, nil, func(row *proto.Session) { finalized[row.SessionID] = true })

	rows, added := p.Preserve(t.Context(), nil)
	if added != 2 || len(rows) != 2 {
		t.Fatalf("added=%d rows=%+v, want 2 rows", added, rows)
	}
	if rows[0].SessionID != "agy-dir-hist" || rows[0].Rev != 55 || !rows[0].UpdatedAt.Equal(feedTime) || !finalized["agy-dir-hist"] {
		t.Fatalf("unexpected agy-dir-hist row: %+v", rows[0])
	}
	if rows[1].SessionID != "agy-pin-hist" || rows[1].Title != "Durable History Title" || rows[1].Rev != 31 || !rows[1].UpdatedAt.Equal(at) || !finalized["agy-pin-hist"] {
		t.Fatalf("unexpected agy-pin-hist row: %+v", rows[1])
	}
}

func TestPreserveOfflineRespectsMachineFilter(t *testing.T) {
	p := NewOfflinePreserver(
		"host-a", "host-a", "", "",
		[]PreservedDirection{
			{id: "dir-a", machineID: "host-a", name: "On Host A"},
			{id: "dir-b", machineID: "host-b", name: "On Host B"},
		},
		[]assistantwire.ConversationPin{
			{ConversationID: wireids.ConversationID("pin-a"), MachineID: wireids.MachineID("host-a")},
			{ConversationID: wireids.ConversationID("pin-b"), MachineID: wireids.MachineID("host-b")},
		},
		nil, nil,
	)

	rows, added := p.Preserve(t.Context(), nil)
	if added != 2 || len(rows) != 2 {
		t.Fatalf("added=%d rows=%+v, want 2 rows for host-a", added, rows)
	}
	for _, row := range rows {
		if row.MachineID != "host-a" {
			t.Fatalf("row leaked another machine: %+v", row)
		}
		if row.SessionID != "dir-a" && row.SessionID != "pin-a" {
			t.Fatalf("unexpected session for host-a: %+v", row)
		}
	}
}

func TestPreserveChecksSpaceAcrossLogicalSegments(t *testing.T) {
	var logical []db.LogicalConversation
	var pins []assistantwire.ConversationPin
	for _, id := range []string{"private-root", "default-root", "unknown-root"} {
		logical = append(logical, db.LogicalConversation{MachineID: "host", SessionID: id,
			Segments: []logwire.Segment{{MachineID: "host", SessionID: id + "-segment"}}})
		pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(id), MachineID: wireids.MachineID("host")})
	}
	pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID("plain-root"), MachineID: wireids.MachineID("host")})
	p := NewOfflinePreserver("", "host", "", "", nil, pins, nil, nil).WithLedgers(
		nil, nil, nil,
		map[string]string{
			"private-root": "", "private-root-segment": "health",
			"default-root": "", "default-root-segment": "",
		},
		logical, nil,
	)
	rows, added := p.Preserve(t.Context(), nil)
	if added != 2 || len(rows) != 2 || rows[0].SessionID != "default-root" || rows[1].SessionID != "plain-root" {
		t.Fatalf("added=%d rows=%+v; want the known default logical root and the unrecorded ordinary pin", added, rows)
	}
}

// A computer lists conversations under each of its ids; preservation must not copy one id's conversation into the
// other's list, where it would open, and take messages, as a different conversation.
func TestOfflinePreserverKeepsTheRegisteredMachine(t *testing.T) {
	same := func(a, b string) bool {
		alias := map[string]string{"former": "current"}
		return cmp.Or(alias[a], a) == cmp.Or(alias[b], b)
	}
	dirs := []PreservedDirection{{id: "old-chat", machineID: "former", name: "Old"}, {id: "new-chat", machineID: "current", name: "New"}}
	for _, canonical := range []func(string) string{
		func(m string) string { return m },       // a former id with registrations stays itself
		func(string) string { return "current" }, // physical resolution
	} {
		for filter, want := range map[string][]string{
			"current": {"current/new-chat"}, "former": {"former/old-chat"}, "": {"former/old-chat", "current/new-chat"},
		} {
			p := NewOfflinePreserver(filter, "current", "", "", dirs, nil, same, canonical)
			p.logical = []db.LogicalConversation{{MachineID: "former", SessionID: "old-chat"}, {MachineID: "current", SessionID: "new-chat"}}
			p.notedSpaces = map[string]string{"old-chat": "", "new-chat": ""}
			var got []string
			rows, _ := p.Preserve(t.Context(), nil)
			for _, row := range rows {
				got = append(got, row.MachineID+"/"+row.SessionID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("list of %q: %v, want %v", filter, got, want)
			}
		}
	}
}
