package activityread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type testStore struct {
	*platformtest.MemStore
	events  []db.WorkEvent
	words   []db.SearchHitRow
	failure error
}

func (store *testStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return store.events, store.failure
}

func (store *testStore) SearchUserItemsBetween(_ context.Context, _, _ time.Time, limit int) ([]db.SearchHitRow, error) {
	return slices.Clone(store.words[:min(limit, len(store.words))]), store.failure
}

type testHost struct {
	*platformtest.FakeBase
	store  *testStore
	engine *kb.Engine
	kbErr  error
}

func newHost(t *testing.T) *testHost {
	t.Helper()
	base := platformtest.NewBase(t)
	store := &testStore{MemStore: base.MemStore()}
	base.SetStore(store)
	archive, err := kb.NewStore(t.TempDir())
	requireNoError(t, err)
	_, err = archive.Rezone(time.UTC)
	requireNoError(t, err)
	return &testHost{FakeBase: base, store: store, engine: &kb.Engine{Store: archive}}
}

func (host *testHost) ActivityConversations(context.Context) (map[[2]string]string, error) {
	return map[[2]string]string{{"hub", "main"}: "General"}, nil
}

func (host *testHost) ActivityAgent(_ context.Context, machine, session string) (string, string, bool) {
	return "App", "private-directory", machine == "node" && session == "agent"
}

func (host *testHost) ActivityVisible(_ context.Context, session proto.Session) bool {
	return session.SessionID != "sensitive"
}

func (host *testHost) ActivityKnowledge(context.Context) (*kb.Engine, error) {
	return host.engine, host.kbErr
}

func (host *testHost) AgentSessions(machine string, _ time.Time) []proto.Session {
	rows, _ := host.Sessions(context.Background(), machine)
	return rows
}

func read(t *testing.T, host *testHost, selector wire.ActivityReadParamsSelector, from, to time.Time) wire.ActivityReadResult {
	t.Helper()
	result, err := Read(t.Context(), host, wire.ActivityReadParams{Selector: selector, From: from, To: to})
	if err != nil || string(result.Selector) != string(selector) {
		t.Fatalf("%s: %+v, %v", selector, result, err)
	}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > maxBytes || (selector == wire.ActivityReadParamsChatDays || selector == wire.ActivityReadParamsAgentConclusions) && len(raw) > dayBytes {
		t.Fatalf("%s: encoded %d bytes, %v", selector, len(raw), err)
	}
	if err := wire.ValidateJSON("ActivityReadResult", raw); err != nil {
		t.Fatalf("%s: %v", selector, err)
	}
	return result
}

func requireError(t *testing.T, host *testHost, selector wire.ActivityReadParamsSelector, from, to time.Time, code string) {
	t.Helper()
	result, err := Read(t.Context(), host, wire.ActivityReadParams{Selector: selector, From: from, To: to})
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != code || result.Selector != "" || strings.Contains(err.Error(), "private") {
		t.Fatalf("%s: got %+v, %v; want %s without data", selector, result, err, code)
	}
}

func TestEmptyAndInvalidWindows(t *testing.T) {
	host := newHost(t)
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, selector := range wire.ActivityReadParamsSelectors {
		if read(t, host, selector, from, from.Add(time.Hour)).Truncated {
			t.Errorf("empty %s truncated", selector)
		}
		days := 1
		if selector == wire.ActivityReadParamsOwnerActivity {
			days = 28
		}
		for _, end := range []time.Time{from, from.Add(-time.Second), from.AddDate(0, 0, days).Add(time.Nanosecond)} {
			requireError(t, host, selector, from, end, bus.CodeInvalidParams)
		}
	}
	requireError(t, host, "raw", from, from.Add(time.Hour), bus.CodeInvalidParams)
	host.store.failure = errors.New("private store error")
	for _, selector := range []wire.ActivityReadParamsSelector{wire.ActivityReadParamsOwnerWords, wire.ActivityReadParamsOwnerAgentWords, wire.ActivityReadParamsOwnerActivity} {
		requireError(t, host, selector, from, from.Add(time.Hour), "activity_unavailable")
	}
}

func TestCivilHourCountsAndDST(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	requireNoError(t, err)
	host := newHost(t)
	host.SetLocation(zone)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, zone)
	to := from.AddDate(0, 0, 1)
	reply := func(at time.Time) db.WorkEvent {
		return db.WorkEvent{MachineID: "hub", SessionID: "main", Kind: availability.ReplyWaitEvent, At: at}
	}
	host.store.events = []db.WorkEvent{reply(from.Add(-time.Second)), reply(from), reply(from.Add(time.Hour)), reply(from.Add(2 * time.Hour)), reply(to.Add(-time.Second)), reply(to),
		{MachineID: "hub", SessionID: "health", Kind: availability.ReplyWaitEvent, At: from}, {MachineID: "other", SessionID: "main", Kind: availability.ReplyWaitEvent, At: from},
		{MachineID: "hub", SessionID: "main", Kind: source.OwnerInputEvent, At: from}}
	result := read(t, host, wire.ActivityReadParamsOwnerActivity, from.UTC(), to.UTC())
	want := []wire.ActivityHour{{Date: "2026-11-01", Hour: 0, Count: 1}, {Date: "2026-11-01", Hour: 1, Count: 2}, {Date: "2026-11-01", Hour: 23, Count: 1}}
	if !slices.Equal(result.Hours, want) {
		t.Fatalf("repeated hour: %+v", result.Hours)
	}
	read(t, host, wire.ActivityReadParamsOwnerWords, from.UTC(), to.UTC())
	read(t, host, wire.ActivityReadParamsOwnerActivity, from.UTC(), from.AddDate(0, 0, 28).UTC())
	spring := time.Date(2026, 3, 8, 0, 0, 0, 0, zone)
	read(t, host, wire.ActivityReadParamsOwnerWords, spring, spring.AddDate(0, 0, 1))
	requireError(t, host, wire.ActivityReadParamsOwnerWords, spring, spring.Add(24*time.Hour), bus.CodeInvalidParams)
	if minuteInWindow("2026-11-01 01:15", zone, from, from.Add(2*time.Hour)) || !minuteInWindow("2026-11-01 01:15", zone, from, to) {
		t.Fatal("a repeated minute must be entirely inside the window")
	}
	if dates := Dates(from, to, zone); !slices.Equal(dates, []string{"2026-11-01"}) {
		t.Fatalf("day: %v", dates)
	}
	if dates := Dates(from, from.AddDate(0, 0, 6).Add(time.Hour), zone); len(dates) != 7 || dates[6] != "2026-11-07" {
		t.Fatalf("week: %v", dates)
	}
}

func TestVerifiedWordsAndBounds(t *testing.T) {
	host := newHost(t)
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	detail, ok := source.OwnerInput("User request", assistantwire.OwnerInputApp)
	if !ok {
		t.Fatal("app input not recorded")
	}
	for _, origin := range []string{"", assistantwire.OwnerInputTerminal, assistantwire.InputAgentMessage} {
		if _, ok := source.OwnerInput("Not verified", origin); ok {
			t.Fatalf("trusted %q", origin)
		}
	}
	event := db.WorkEvent{Kind: source.OwnerInputEvent, MachineID: "node", SessionID: "agent", At: from, Detail: detail}
	other, hidden, late, command := event, event, event, event
	other.Kind, hidden.SessionID, late.At = "turn", "health", to
	command.Detail = nil
	requireNoError(t, json.Unmarshal([]byte(`{"text":"/compact"}`), &command.Detail))
	host.store.events = []db.WorkEvent{event, other, hidden, late, command}
	agent := read(t, host, wire.ActivityReadParamsOwnerAgentWords, from, to)
	if len(agent.AgentWords) != 1 || agent.AgentWords[0].Text != "User request" {
		t.Fatalf("agent provenance: %+v", agent)
	}
	word := db.SearchHitRow{MachineID: "hub", SessionID: "main", Role: "user", TS: from, Body: "Plan the trip"}
	answer, private, notice, future := word, word, word, word
	answer.Role, private.SessionID, future.TS = "assistant", "health", to
	notice.Body = prompts.MessageSourceText("Task done", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
	host.store.words = []db.SearchHitRow{word, answer, private, notice, future}
	if got := read(t, host, wire.ActivityReadParamsOwnerWords, from, to); len(got.Words) != 1 || got.Words[0].Text != word.Body {
		t.Fatalf("owner provenance: %+v", got)
	}
	host.store.events, host.store.words = nil, nil
	for index := range maxWords + 1 {
		event.At = from.Add(time.Duration(index) * time.Second)
		host.store.events = append(host.store.events, event)
		host.store.words = append(host.store.words, word)
	}
	if got := read(t, host, wire.ActivityReadParamsOwnerAgentWords, from, to); !got.Truncated || len(got.AgentWords) != maxWords || got.AgentWords[0].At.Equal(from) {
		t.Fatalf("latest agent inputs: %d", len(got.AgentWords))
	}
	if got := read(t, host, wire.ActivityReadParamsOwnerWords, from, to); !got.Truncated || len(got.Words) != maxWords {
		t.Fatalf("word cap: %d", len(got.Words))
	}
	for index := range host.store.words {
		host.store.words[index].Body = strings.Repeat("<", source.WordsMax)
	}
	if got := read(t, host, wire.ActivityReadParamsOwnerWords, from, to); !got.Truncated || len(got.Words) == 0 || len(got.Words) >= maxWords {
		t.Fatalf("encoded cap: %d", len(got.Words))
	}
}

func TestCompletedConclusions(t *testing.T) {
	host := newHost(t)
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	host.SetDevices(assistantwire.Device{ID: "node", Reachable: true})
	host.SetSessions("node", proto.Session{SessionID: "agent", Title: "Agent", Status: proto.StatusWorking}, proto.Session{SessionID: "health", Space: "health"}, proto.Session{SessionID: "sensitive"})
	var items []proto.Item
	for index := range 6 {
		at := from.Add(time.Duration(index) * time.Minute)
		items = append(items, proto.Item{Seq: 2*index + 1, Kind: proto.KindText, Role: "assistant", TS: at, Text: fmt.Sprint("Conclusion ", index)}, proto.Item{Seq: 2*index + 2, Kind: "turn_duration", TS: at})
	}
	items = append(items, proto.Item{Seq: 13, Kind: proto.KindText, Role: "assistant", TS: to.Add(-time.Second), Text: "Still working"})
	host.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		raw, _ := json.Marshal(params)
		if method != assistantwire.DeviceSessionItems || !strings.Contains(string(raw), `"session_id":"agent"`) {
			return nil, errors.New("read excluded session")
		}
		return struct {
			Items []proto.Item `json:"items"`
		}{items}, nil
	})
	got := read(t, host, wire.ActivityReadParamsAgentConclusions, from, to)
	if !got.Truncated || len(got.Conclusions) != 4 || got.Conclusions[0].Line != "Conclusion 2" || got.Conclusions[3].Line != "Conclusion 5" {
		t.Fatalf("conclusions: %+v", got)
	}
	host.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return nil, errors.New("private transport failure")
	})
	requireError(t, host, wire.ActivityReadParamsAgentConclusions, from, to, "activity_unavailable")
	host.SetDevices(assistantwire.Device{ID: "node"})
	requireError(t, host, wire.ActivityReadParamsAgentConclusions, from, to, "activity_unavailable")
}
