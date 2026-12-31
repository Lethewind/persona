package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"slices"
	"strings"
	"testing"
)

func TestSegmentStarredItemIDs(t *testing.T) {
	stars := []string{"legacy", "segment:two:row:1", "segment:one:reply", "segment:other:reply"}
	for _, ordinal := range []int{0, 1} {
		first := logwire.Segment{ID: "one", Ordinal: ordinal}
		if got := segmentStarredItemIDs(first, stars); !slices.Equal(got, []string{"legacy", "reply"}) {
			t.Errorf("ordinal %d got %q, want the bare and first-segment stars", ordinal, got)
		}
	}
	next := logwire.Segment{ID: "two", Ordinal: 2}
	got := segmentStarredItemIDs(next, append(stars, "segment:two:", "segment:two-more:row:1"))
	if len(got) != 1 || next.ItemID(got[0]) != "segment:two:row:1" {
		t.Fatalf("later segment got %q, want only row:1 with its full ID preserved", got)
	}
}

type inputStore struct {
	ports.LogicalConversationStore
	conv *db.LogicalConversation
}

func (s inputStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.conv, nil
}

type conversationReadHost struct{ fakeHost }

func (conversationReadHost) LogicalConversation(ctx context.Context, st ports.LogicalConversationStore, machine, session string) (*db.LogicalConversation, error) {
	if machine != "origin" || session != "logical" {
		return nil, errors.New("unexpected logical conversation")
	}
	return st.LogicalConversation(ctx, machine, session)
}

func TestReadConversationSegments(t *testing.T) {
	base := platformtest.NewBase(t)
	s := New(conversationReadHost{fakeHost{base}})
	c := proto.Session{MachineID: "origin", SessionID: "logical", Agent: "codex"}
	base.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		p := params.(map[string]any)
		if machine != c.MachineID || method != assistantwire.DeviceSessionItems || p["session_id"] != c.SessionID || p["turns"] != 2 || p["lazy_images"] != true {
			t.Fatalf("transcript request: %s %s %v", machine, method, p)
		}
		return json.RawMessage(`{"items":[{"text":"answer"}]}`), nil
	})
	store := &struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), unreadStore{}}
	base.SetStore(store)
	read := func(include bool, want string) {
		t.Helper()
		items, notice, got, err := s.ReadConversation(t.Context(), c, 0, include, "", "")
		if err != nil || len(items) != 1 || items[0].Text != "answer" || got != want || notice != "" {
			t.Fatalf("items=%v notice=%q segments=%q err=%v, want %q", items, notice, got, err, want)
		}
	}
	read(false, "")
	if _, _, got, err := s.ReadConversation(t.Context(), c, 0, true, "", ""); !errors.Is(err, errStoreRead) || got != "" {
		t.Fatalf("store error replaced with a synthetic segment: %q, %v", got, err)
	}
	store.LogicalConversationStore = inputStore{}
	read(true, "\n\n"+`{"segments":[{"ordinal":1,"state":"active","machine_id":"origin","session_id":"logical","engine":"codex"}]}`)

	conv := &db.LogicalConversation{Epoch: 7, Segments: []logwire.Segment{
		{Ordinal: 2, State: "active", MachineID: "other", SessionID: "next", Engine: "codex", Launcher: "work", Model: "large"},
		{Ordinal: 1, State: "retired", MachineID: "origin", SessionID: "first", Engine: "claude", SourceHistory: "private"},
	}}
	store.LogicalConversationStore = inputStore{conv: conv}
	const segments = `"segments":[{"ordinal":1,"state":"retired","machine_id":"origin","session_id":"first","engine":"claude"},` +
		`{"ordinal":2,"state":"active","machine_id":"other","session_id":"next","engine":"codex","launcher":"work","model":"large"}]}`
	read(true, "\n\n"+`{"epoch":7,`+segments)
	conv.ClearFloorOrdinal = 2
	read(true, "\n\n"+`{"epoch":7,"clear_floor_ordinal":2,`+segments)
	if conv.Segments[0].Ordinal != 2 {
		t.Fatal("read reordered the store's segments")
	}
}

type frozenInputHost struct {
	fakeHost
	t *testing.T
}

func (h frozenInputHost) HistoryAnswer(ctx context.Context, _, _ string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		h.t.Fatal(err)
	}
	if p.SessionID != "old" || histguard.LiveRead(ctx) || intValue(p.Before) != 3 {
		h.t.Fatalf("expected a bounded read of the frozen segment, got %s (live %v)", raw, histguard.LiveRead(ctx))
	}
	if !p.Highlights || !slices.Equal(p.StarredItemIDs, []string{"reply"}) {
		h.t.Fatalf("wrong stars sent to the physical source: %s", raw)
	}
	// An older source can ignore before_seq and return a position in its private tail.
	return json.RawMessage(`{"total":2,"inputs":[{"id":"reply","seq":2},{"id":"late","seq":3}]}`), true, nil
}

// goneTranscriptHost answers a retired segment only from its truncated stored rows; the transcript itself is gone.
type goneTranscriptHost struct{ fakeHost }

func (goneTranscriptHost) MissingTranscript(err error) bool { return IsMissingTranscriptErr(err) }

func (goneTranscriptHost) HistoryAnswer(ctx context.Context, _, _ string, _ json.RawMessage) (json.RawMessage, bool, error) {
	if !db.TruncatedNavigation(ctx) {
		return nil, true, &rpc.Error{Code: codeSessionNotFound, Message: "transcript not found"}
	}
	return json.RawMessage(`{"total":1,"inputs":[{"id":"ask","seq":1}]}`), true, nil
}

func TestUserInputsOfARetiredSegmentWithoutItsTranscript(t *testing.T) {
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "one", Ordinal: 1, State: "retired", SessionID: "old", FrozenEnd: new(2)},
	}}
	c := New(goneTranscriptHost{fakeHost{platformtest.NewBase(t)}})
	raw, err := c.logicalUserInputs(t.Context(), inputStore{conv: conv}, conv, durablehistory.Params{MetaOnly: true})
	var got proto.UserInputIndex
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Total != 1 || got.Inputs[0].Seq != 1 {
		t.Fatalf("index %s, err %v; want the stored position", raw, err)
	}
	conv.Segments[0].FrozenEnd, conv.Segments[0].State = nil, "active"
	if _, err := c.logicalUserInputs(t.Context(), inputStore{conv: conv}, conv, durablehistory.Params{MetaOnly: true}); err == nil {
		t.Fatal("a live segment without its transcript must stay an error")
	}
}

func TestStarredInputsStopAtFrozenEnd(t *testing.T) {
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "one", Ordinal: 1, State: "retired", FrozenEnd: new(0)},
		{ID: "two", Ordinal: 2, State: "retired", SessionID: "old", FrozenEnd: new(2)},
	}}
	c := New(frozenInputHost{fakeHost{platformtest.NewBase(t)}, t})
	p := durablehistory.Params{Highlights: true, StarredItemIDs: []string{"legacy", "segment:two:reply"}}
	raw, err := c.logicalUserInputs(histguard.WithLiveRead(t.Context()), inputStore{conv: conv}, conv, p)
	if err != nil {
		t.Fatal(err)
	}
	var got proto.UserInputIndex
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []proto.UserInputPosition{{ID: "segment:two:reply", Seq: 2}}
	if got.Total != 1 || !slices.EqualFunc(got.Inputs, want, proto.UserInputPosition.Equal) {
		t.Fatalf("frozen index %s, want only the position at the boundary", raw)
	}
}

type narrowPageHost struct {
	fakeHost
	pages map[string]string
}

func (h narrowPageHost) HistoryAnswer(_ context.Context, _ string, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	if method != assistantwire.DeviceSessionItems {
		return nil, false, nil
	}
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, false, err
	}
	page, ok := h.pages[p.SessionID]
	if !ok {
		return nil, false, nil
	}
	return json.RawMessage(page), true, nil
}

type narrowLogicalStore struct {
	ports.LogicalConversationStore
	conv       *db.LogicalConversation
	observed   []string
	rotations  int
	equivalent int
}

func (s *narrowLogicalStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	clone := *s.conv
	clone.Segments = append([]logwire.Segment(nil), s.conv.Segments...)
	return &clone, nil
}

func (s *narrowLogicalStore) ObserveConversationSource(_ context.Context, machine, session, history string) error {
	s.observed = append(s.observed, machine+"/"+session+"="+history)
	for i := range s.conv.Segments {
		seg := &s.conv.Segments[i]
		if seg.MachineID != machine || seg.SessionID != session {
			continue
		}
		if seg.SourceHistory == history {
			return nil
		}
		if db.EquivalentSourceHistory(seg.SourceHistory, history) {
			seg.SourceHistory = history
			return nil
		}
		s.rotations++
		s.conv.History = "logical:rotated-" + history
		s.conv.ProjectionVersion++
		s.conv.Revision++
		seg.SourceHistory = history
		return nil
	}
	return nil
}

func (s *narrowLogicalStore) ObserveConversationSourceEquivalent(_ context.Context, machine, session, history string) error {
	s.equivalent++
	s.observed = append(s.observed, "equivalent:"+machine+"/"+session+"="+history)
	for i := range s.conv.Segments {
		seg := &s.conv.Segments[i]
		if seg.MachineID == machine && seg.SessionID == session {
			seg.SourceHistory = history
		}
	}
	return nil
}

func logicalPageJSON(history string, from, to int, items []proto.Item) string {
	raw, err := json.Marshal(durablehistory.Page{
		History: history,
		FromSeq: &from,
		ToSeq:   &to,
		Items:   items,
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (narrowPageHost) Handoff(_ string, recent []prompts.HandoffTurn, _ bool) (json.RawMessage, error) {
	return json.Marshal(recent)
}

func TestHandoffSkipsWholeBackgroundRoundsBeforeClipping(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "main-chat", History: "logical:h1",
		Segments: []logwire.Segment{{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "live", Engine: "codex", SourceHistory: "h1", State: "active"}},
	}
	const pair = "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"
	noise := strings.Repeat("noise ", segmentrotate.RecentTotalMaxBytes)
	items := []proto.Item{
		{ID: "u1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "Check @[report.pdf]" + pair},
		{ID: "a1", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Ready"},
		{ID: "u2", Seq: 3, Kind: proto.KindText, Role: "user", Text: noise, Source: &proto.MessageSource{Kind: proto.SourcePatrol}},
		{ID: "a2", Seq: 4, Kind: proto.KindText, Role: "assistant", Text: noise},
		{ID: "u3", Seq: 5, Kind: proto.KindText, Role: "user", Text: "<persona-supervision level=\"triage\" />\n" + noise},
		{ID: "a3", Seq: 6, Kind: proto.KindText, Role: "assistant", Text: noise},
		{ID: "u4", Seq: 7, Kind: proto.KindText, Role: "user", Text: "Keep @[/.persona-snapshot] here. Continue@[/.persona-snapshot]"},
	}
	host := narrowPageHost{fakeHost{platformtest.NewBase(t)}, map[string]string{}}
	component, st := New(host), &narrowLogicalStore{conv: conv}
	read := func(items []proto.Item) []prompts.HandoffTurn {
		t.Helper()
		host.pages["live"] = logicalPageJSON("h1", 0, items[len(items)-1].Seq, items)
		raw, err := component.Call(t.Context(), st, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{"skip_background":true,"reference_only":true}`))
		var turns []prompts.HandoffTurn
		if err != nil || json.Unmarshal(raw, &turns) != nil {
			t.Fatalf("handoff: %s (%v)", raw, err)
		}
		return turns
	}
	want := []prompts.HandoffTurn{{Role: "user", Text: "Check @[report.pdf]"}, {Role: "assistant", Text: "Ready"}, {Role: "user", Text: "Keep @[/.persona-snapshot] here. Continue"}}
	if got := read(items); !slices.Equal(got, want) {
		t.Fatalf("recent turns: %+v", got)
	}
	if got := read(items[2:6]); len(got) != 0 {
		t.Fatalf("background-only handoff: %+v", got)
	}
}

type referenceHost struct {
	fakeHost
	t *testing.T
}

func (h referenceHost) HistoryAnswer(_ context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p struct {
		Session       string `json:"session_id"`
		ReferenceOnly bool   `json:"reference_only"`
	}
	if json.Unmarshal(raw, &p) != nil || !p.ReferenceOnly || method != assistantwire.DeviceAssistantHandoff || machine != "local" || p.Session != "alias" {
		h.t.Fatalf("unexpected lookup on %s: %s %s", machine, method, raw)
	}
	return json.RawMessage(`{"native_session_id":"native","transcript_path":"/example/older.jsonl","summary":"stale"}`), true, nil
}

func TestHandoffHistoryFloorAndMachine(t *testing.T) {
	active := logwire.Segment{Ordinal: 8, State: "active", MachineID: "local", SessionID: "current", Engine: "codex"}
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{Ordinal: 1, State: "retired", MachineID: "local", SessionID: "too-old"},
		{Ordinal: 2, State: "retired", MachineID: "remote", SessionID: "two", Engine: "codex"},
		{Ordinal: 3, State: "retired", MachineID: "remote", SessionID: "three", Engine: "codex"},
		{Ordinal: 4, State: "prepared", MachineID: "local", SessionID: "uncommitted"},
		{Ordinal: 5, State: "retired", MachineID: "remote", SessionID: "agy-five", Engine: "agy"},
		{Ordinal: 6, State: "retired", MachineID: "local", SessionID: "alias", Engine: "claude"},
		active,
	}}
	component := New(referenceHost{fakeHost{platformtest.NewBase(t)}, t})
	want := []prompts.EngineHandoffTranscript{
		{Engine: "claude", Session: "native", Path: "/example/older.jsonl"},
		{Engine: "agy", Session: "five"},
		{Engine: "codex", Session: "three"},
		{Engine: "codex", Session: "two"},
	}
	if got := component.OlderReferences(t.Context(), conv, active, "local"); !slices.Equal(got, want) {
		t.Fatalf("older sessions: %+v", got)
	}
	conv.ClearFloorOrdinal = 5
	if got := component.OlderReferences(t.Context(), conv, active, "local"); !slices.Equal(got, want[:2]) {
		t.Fatalf("post-clear sessions: %+v", got)
	}
	want[0] = prompts.EngineHandoffTranscript{Engine: "claude", Session: "alias"}
	if got := component.OlderReferences(t.Context(), conv, active, "remote"); !slices.Equal(got, want[:2]) {
		t.Fatalf("cross-machine sessions: %+v", got)
	}
}

func TestAgyHandoffUserText(t *testing.T) {
	for _, engine := range []string{"agy", "antigravity", "agy|runtime:agy", "agy|external:" + proto.ExternalLauncherName("agy", "test")} {
		t.Run(engine, func(t *testing.T) { checkAgyHandoffUserText(t, engine) })
	}
}

func checkAgyHandoffUserText(t *testing.T, engine string) {
	t.Helper()
	const refs = "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"
	const raw = `<USER_REQUEST><persona-context kind="context" title="Conversation continuity">Previous` + refs + "</persona-context>Review @[report.pdf]" + refs + "</USER_REQUEST>"
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "main-chat", History: "logical:h1",
		Segments: []logwire.Segment{{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "live", Engine: engine, SourceHistory: "h1", State: "active"}},
	}
	host := narrowPageHost{fakeHost{platformtest.NewBase(t)}, map[string]string{
		"live": logicalPageJSON("h1", 0, 3, []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: raw},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Example " + refs},
			{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Continue" + refs},
		}),
	}}
	component, st := New(host), &narrowLogicalStore{conv: conv}
	got, err := component.Call(t.Context(), st, conv, assistantwire.DeviceAssistantHandoff, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var turns []prompts.HandoffTurn
	if err := json.Unmarshal(got, &turns); err != nil || len(turns) != 3 || turns[0].Text != "Review @[report.pdf]" || turns[1].Text != "Example "+refs || turns[2].Text != "Continue" {
		t.Fatalf("unexpected handoff: %s (%v)", got, err)
	}
	page, err := component.HandoffPage(t.Context(), st, conv, durablehistory.Params{Limit: 500, LazyImages: true})
	if err != nil {
		t.Fatal(err)
	}
	if summary, truncated, incomplete := segmentrotate.SummaryTurns(page.Items, 120000); truncated || incomplete || !slices.Equal(summary, turns) {
		t.Fatalf("summary input differs from recent turns: %+v", summary)
	}
}

func TestLogicalPageEquivalentSourceUpdateKeepsFrozenPrefixAndExposesRewindBoundary(t *testing.T) {
	base := "agy:raw:full:api-errors:content-v4:branch:abc"
	frozen := 2
	frozenHistory := base + ":cut:0:revision:old"
	activeHistory := base + ":revision:new:cut:2"
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "main-chat",
		History:   "logical:h1",
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "old", Engine: "antigravity", SourceHistory: frozenHistory, Offset: 0, FrozenEnd: &frozen, State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "server", SessionID: "live", Engine: "antigravity", SourceHistory: activeHistory, Offset: 2, State: "active"},
		},
	}
	host := narrowPageHost{
		fakeHost: fakeHost{platformtest.NewBase(t)},
		pages: map[string]string{
			"old": logicalPageJSON(frozenHistory+":native-errors:1", 0, 2, []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "frozen q"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "frozen a"},
			}),
			"live": logicalPageJSON(base+":revision:new:cut:2:native-read-failed", 0, 2, []proto.Item{
				{ID: "u2", Seq: 1, Role: "user", Kind: proto.KindText, Text: "live q"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live a"},
			}),
		},
	}
	stored := *conv
	stored.Segments = append([]logwire.Segment(nil), conv.Segments...)
	st := &narrowLogicalStore{conv: &stored}
	component := New(host)

	page, err := component.Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", Turns: 2})
	if err != nil {
		t.Fatalf("equivalent source update failed logical read: %v", err)
	}
	if page.History != conv.History {
		t.Fatalf("equivalent source update changed logical history: got %q want %q", page.History, conv.History)
	}
	if got := []string{page.Items[0].Text, page.Items[1].Text, page.Items[2].Text, page.Items[3].Text}; !slices.Equal(got, []string{"frozen q", "frozen a", "live q", "live a"}) {
		t.Fatalf("unexpected page items: %v", got)
	}
	for _, obs := range st.observed {
		if strings.HasPrefix(obs, "equivalent:") && strings.Contains(obs, "/old=") {
			t.Fatalf("retired frozen segment generation was rewritten by a read: %q", obs)
		}
		if strings.Contains(obs, "/old=") {
			t.Fatalf("retired frozen segment was observed as a mutable source: %q", obs)
		}
	}
	if st.equivalent != 1 || st.rotations != 0 {
		t.Fatalf("expected one narrow equivalent update and zero rotations, got narrow=%d rotations=%d observed=%v", st.equivalent, st.rotations, st.observed)
	}
	if active, ok := st.conv.Active(); !ok || active.SourceHistory != base+":revision:new:cut:2:native-read-failed" {
		t.Fatalf("active literal token was not recorded: %+v", st.conv.Segments)
	}

	// A real rewind changes the cut structurally: the read refuses the stale snapshot and the
	// refreshed conversation serves only the retained prefix, never the retracted tail.
	host.pages["live"] = logicalPageJSON(base+":revision:new:cut:1", 0, 1, []proto.Item{
		{ID: "u2", Seq: 1, Role: "user", Kind: proto.KindText, Text: "live q"},
	})
	if _, err := component.Page(t.Context(), st, conv, durablehistory.Params{SessionID: "main-chat", Turns: 2}); !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("real rewind read error = %v, want %v", err, db.ErrConversationHistoryChanged)
	}
	latest, err := st.LogicalConversation(t.Context(), "server", "main-chat")
	if err != nil {
		t.Fatal(err)
	}
	if latest.History == conv.History || st.rotations != 1 {
		t.Fatalf("real rewind did not rotate logical history: %+v rotations=%d", latest, st.rotations)
	}
	rewoundPage, err := component.Page(t.Context(), st, latest, durablehistory.Params{SessionID: "main-chat", Turns: 2})
	if err != nil {
		t.Fatalf("rewound read failed: %v", err)
	}
	if rewoundPage.History != latest.History {
		t.Fatalf("rewound page history = %q, want %q", rewoundPage.History, latest.History)
	}
	got := make([]string, 0, len(rewoundPage.Items))
	for _, item := range rewoundPage.Items {
		got = append(got, item.Text)
	}
	if !slices.Equal(got, []string{"frozen q", "frozen a", "live q"}) {
		t.Fatalf("rewound page exposed retracted tail or dropped prefix: %v", got)
	}
}

func TestObserveReadSourceRotatesOnOldRevisionRewriteAndWake(t *testing.T) {
	base := "agy:raw:full:api-errors:content-v4:branch:abc:cut:2"
	for _, tc := range []struct {
		name             string
		stored, reported string
		rotated          bool
	}{
		{"same old revision with transport probe", base + ":revision:aaa", base + ":revision:aaa:native-errors:1", false},
		{"old node revision rewrite", base + ":revision:aaa", base + ":revision:bbb", true},
		{"wake notice added", base + ":revision:aaa", base + ":revision:aaa:wake:feed", true},
		{"wake witness changed", base + ":revision:aaa:wake:feed", base + ":revision:aaa:wake:beef", true},
		{"wake with transport probe", base + ":revision:aaa:wake:feed", base + ":revision:aaa:wake:feed:native-read-failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := &db.LogicalConversation{
				MachineID: "server",
				SessionID: "main-chat",
				History:   "logical:h1",
				Segments: []logwire.Segment{{
					ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live",
					Engine: "antigravity", SourceHistory: tc.stored, State: "active",
				}},
			}
			st := &narrowLogicalStore{conv: stored}
			component := New(narrowPageHost{fakeHost: fakeHost{platformtest.NewBase(t)}})
			if err := component.ObserveReadSource(t.Context(), st, stored.Segments[0], tc.reported); err != nil {
				t.Fatalf("ObserveReadSource: %v", err)
			}
			if tc.rotated {
				if st.rotations != 1 || st.equivalent != 0 {
					t.Fatalf("rotations=%d equivalent=%d, want a structural rotation", st.rotations, st.equivalent)
				}
				if active, ok := st.conv.Active(); !ok || active.SourceHistory != tc.reported {
					t.Fatalf("reported history not recorded: %+v", st.conv.Segments)
				}
				return
			}
			if st.equivalent != 1 || st.rotations != 0 {
				t.Fatalf("equivalent=%d rotations=%d, want the narrow equivalent update", st.equivalent, st.rotations)
			}
		})
	}
}

type fakeSnapshotDevices struct {
	generations map[string]*byte
	ports.Devices
	canonical map[string]string
	has       map[string]bool
	listed    map[string]bool
	complete  map[string]bool
	rows      map[string][]proto.Session
}

func (f fakeSnapshotDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Generation: f.generations[id]}, f.has[id]
}
func (f fakeSnapshotDevices) Canonical(id string) string {
	if c, ok := f.canonical[id]; ok {
		return c
	}
	return id
}
func (f fakeSnapshotDevices) Has(id string) bool { return f.has[id] }
func (f fakeSnapshotDevices) Session(machine, sid string) (proto.Session, bool) {
	for _, r := range f.rows[machine] {
		if r.SessionID == sid {
			return r, true
		}
	}
	return proto.Session{}, false
}
func (f fakeSnapshotDevices) AtomicSessionsSnapshot(dst []proto.Session, machine string) ([]proto.Session, bool, bool) {
	r, ok := f.rows[machine]
	return append(dst, r...), ok, f.complete[machine]
}
func (f fakeSnapshotDevices) AtomicSessionsSnapshotState(dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	r, ok := f.rows[machine]
	return append(dst, r...), ok, f.listed[machine] || f.complete[machine], f.complete[machine]
}

type fakeProjectServices struct {
	DeviceServices
	aliases map[string][]string
}

func (f fakeProjectServices) PhysicalAliases(machine string) []string {
	if a := f.aliases[machine]; len(a) > 0 {
		return a
	}
	return []string{machine}
}
func (fakeProjectServices) PhysicalSameMachine(a, b string) bool { return a == b }

func TestProjectSessionsCompletenessCrossMachineAndAlias(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)}, WithDeviceServices(fakeProjectServices{aliases: map[string][]string{"mac-canon": {"mac-canon", "mac-alias"}}}))
	devs := fakeSnapshotDevices{
		canonical: map[string]string{"mac-alias": "mac-canon", "mac-canon": "mac-canon", "box-remote": "box-remote"},
		has:       map[string]bool{"mac-alias": true, "mac-canon": true, "box-remote": true},
		listed:    map[string]bool{},
		complete:  map[string]bool{"mac-canon": true, "box-remote": false},
		rows: map[string][]proto.Session{
			"mac-canon":  {{MachineID: "mac-canon", SessionID: "s1", Status: proto.StatusIdle}},
			"box-remote": {{MachineID: "box-remote", SessionID: "seg-remote", Status: proto.StatusIdle}},
		},
	}
	devs.generations = map[string]*byte{"mac-canon": new(byte), "box-remote": new(byte)}
	ld := &logicalDevices{Devices: devs, s: c}
	rows := []db.LogicalConversation{{
		MachineID: "mac-canon",
		SessionID: "logical-1",
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "box-remote", SessionID: "seg-remote", State: "active",
		}},
	}}
	// Cross-machine active segment on an incomplete physical machine marks logical projection incomplete.
	segments := make(SegmentGenerations)
	if _, known, complete, source := ld.projectSessions(nil, "mac-canon", rows, nil, segments); !known || complete || !source || len(segments) != 0 {
		t.Fatalf("cross-machine incomplete segment: known=%v complete=%v, want true, false", known, complete)
	}
	devs.rows["mac-canon"][0].Status = proto.StatusWorking
	if list, known, complete, source := ld.projectSessions(nil, "mac-canon", rows, nil, nil); !known || complete || !source || len(list) == 0 || list[0].Status != proto.StatusWorking {
		t.Fatal("a remote segment suppressed a local change or allowed pruning")
	}
	// Alias machine inherits completeness from its canonical machine.
	devs.complete["box-remote"] = true
	devs.complete["mac-canon"] = false
	if _, known, complete, source := ld.projectSessions(nil, "mac-alias", nil, nil, nil); !known || complete || source {
		t.Fatalf("alias of incomplete canonical machine: known=%v complete=%v, want true, false", known, complete)
	}
	// Losing the root while a different segment remains online does not
	// replace the root connection or suppress changes to that segment.
	root := devs.generations["mac-canon"]
	devs.generations["box-remote"] = new(byte)
	if PublicationGeneration(ld, "mac-canon") != root || PublicationGeneration(ld, "mac-alias") != root {
		t.Fatal("a live segment replaced the physical source of the root list")
	}
	if _, known, complete, source := ld.projectSessions(nil, "mac-canon", rows, nil, segments); !known || complete || source {
		t.Fatal("offline root adopted the active segment's list completeness")
	}
	if len(segments) != 1 || segments["box-remote"] != devs.generations["box-remote"] || !segments.Current(ld) {
		t.Fatal("lost a live segment when the root was unavailable")
	}
	devs.generations["box-remote"] = new(byte)
	if segments.Current(ld) {
		t.Fatal("a reconnect spanning decoration kept the old evidence")
	}
	// When all contributing machines are complete, projection reports complete=true.
	devs.complete["mac-canon"] = true
	if _, known, complete, source := ld.projectSessions(nil, "mac-canon", rows, nil, nil); !known || !complete || !source {
		t.Fatalf("all complete machines: known=%v complete=%v, want true, true", known, complete)
	}

	// When the physical source is live and listed but incomplete, sourceListed stays true while
	// complete and sourceComplete stay false so Hub sync continues without pruning marks.
	devs.listed["mac-canon"] = true
	devs.complete["mac-canon"] = false
	if _, known, complete, sourceListed, sourceComplete := ld.projectSessionsState(nil, "mac-canon", rows, nil, nil); !known || complete || !sourceListed || sourceComplete {
		t.Fatalf("partial live physical source: known=%v complete=%v sourceListed=%v sourceComplete=%v, want true false true false",
			known, complete, sourceListed, sourceComplete)
	}
	devs.listed["mac-canon"] = false
	if _, known, complete, sourceListed, sourceComplete := ld.projectSessionsState(nil, "mac-canon", rows, nil, nil); !known || complete || sourceListed || sourceComplete {
		t.Fatalf("unready physical source: known=%v complete=%v sourceListed=%v sourceComplete=%v, want true false false false",
			known, complete, sourceListed, sourceComplete)
	}
}
