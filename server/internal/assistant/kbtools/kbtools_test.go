package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// fakeHost is the kb tools' Host for these tests: a real knowledge base in a directory of the test's own, platformtest's
// fake base for the language and the time zone, and a record of everything else the tools asked of it, in order.
type fakeHost struct {
	*platformtest.FakeBase
	e           *kb.Engine
	kbErr       error
	outward     bool
	checkErr    error
	retireFacts CallerFacts
	retireErr   error

	mu    sync.Mutex
	asked []string
}

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := platformtest.NewBase(t)
	b.SetLocation(time.FixedZone("UTC+8", 8*3600))
	return &fakeHost{FakeBase: b, e: &kb.Engine{Store: st, EarlierMeetingsInAnswers: true},
		retireFacts: CallerFacts{conversation: "main", isMain: true}}
}

func (h *fakeHost) note(s string) {
	h.mu.Lock()
	h.asked = append(h.asked, s)
	h.mu.Unlock()
}

func (h *fakeHost) Asked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

func (h *fakeHost) Knowledge(context.Context) (*kb.Engine, error) {
	if h.kbErr != nil {
		return nil, h.kbErr
	}
	return h.e, nil
}

func (h *fakeHost) OutwardReader(context.Context) bool { return h.outward }

func (h *fakeHost) CheckWrite(_ context.Context, args json.RawMessage) error {
	h.note("check " + string(args))
	return h.checkErr
}

func (h *fakeHost) RetireCallerFacts(context.Context) (CallerFacts, error) {
	if h.retireErr != nil {
		return CallerFacts{}, h.retireErr
	}
	return h.retireFacts, nil
}

func (h *fakeHost) MinutesActionLines(_ context.Context, id string, m *kb.Minutes) string {
	h.note("minutes " + id + " " + m.Markdown)
	return "\n(what the minutes of " + id + " led to)\n"
}

func (h *fakeHost) RecapActionLines(_ context.Context, id string, rc *kb.DayRecap) string {
	h.note("recap " + id + " " + rc.Markdown)
	return "\n(what the recap of " + id + " led to)\n"
}

func (h *fakeHost) ListRank(importance string, relevance int) string {
	h.note(fmt.Sprintf("rank %s %d", importance, relevance))
	return fmt.Sprintf("<%s|%d>", importance, relevance)
}

func (h *fakeHost) tool(t *testing.T, ctx context.Context, name, args string) string {
	t.Helper()
	out, err := New(h).Tool(ctx, name, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s %s: %v", name, args, err)
	}
	return out
}

// putRecording writes r's meta.json, and its meeting.json when meeting is not "", as the recording module does.
func putRecording(t *testing.T, st *kb.Store, r kb.Recording, meeting string) {
	t.Helper()
	id := string(r.ID)
	if err := os.MkdirAll(st.Path(kb.KindRecording, id), 0o700); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(&r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(kb.KindRecording, id, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	if meeting != "" {
		if err := os.WriteFile(st.Path(kb.KindRecording, id, "meeting.json"), []byte(meeting), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// kb_list of the recordings: the newest first, as many as the limit, each saying when it started (in the user's zone),
// for how long, on what, and what became of its minutes or its recap, and whether its transcript is gone.
func TestKBListRecordingsNewestFirst(t *testing.T) {
	h := newHost(t)
	at := time.Date(2026, 12, 1, 1, 30, 0, 0, time.UTC)
	trimmed := at.Add(48 * time.Hour)
	for _, r := range []kb.Recording{
		{ID: "rec-old", Name: "Old one", StartedAt: at, Duration: 125, Device: "watch", MinutesState: kb.MinutesFailed},
		{ID: "rec-ready", Name: "Weekly", StartedAt: at.Add(2 * time.Hour), Duration: 3600, Device: "iphone", MinutesState: kb.MinutesReady, TrimmedAt: &trimmed},
		{ID: "rec-day", Name: "The day", StartedAt: at.Add(4 * time.Hour), Duration: 59, Device: "iphone", Kind: kb.RecordingDay, RecapState: kb.MinutesReady},
		{ID: "rec-new", Name: "Just now", StartedAt: at.Add(6 * time.Hour), Duration: 600, Device: "mac", MinutesState: kb.MinutesPending},
	} {
		putRecording(t, h.e.Store, r, "")
	}
	got := h.tool(t, context.Background(), "kb_list", `{"kind":"recordings","limit":3}`)
	want := "- rec-new · Just now <|0>  2026-12-01 15:30 10min mac minutes-pending\n" +
		"- rec-day · The day <|0>  2026-12-01 13:30 0min iphone all-day recap-ready\n" +
		"- rec-ready · Weekly <|0>  2026-12-01 11:30 60min iphone minutes transcript-expired\n"
	if stripRecordingInfo(t, got) != want || !strings.Contains(got, `"body_state":"not_found"`) || !strings.Contains(got, `"minutes":{"body_state":"pending_sync"}`) {
		t.Fatalf("kb_list recordings:\n%s\nwant:\n%s", got, want)
	}
	if got := h.tool(t, context.Background(), "kb_list", `{"kind":"recordings"}`); stripRecordingInfo(t, got) != want+"- rec-old · Old one <|0>  2026-12-01 09:30 2min watch minutes-failed\n" {
		t.Fatalf("kb_list recordings, all of them:\n%s", got)
	}
	if asked := h.Asked(); !slices.Equal(asked, slices.Repeat([]string{"rank  0"}, 7)) {
		t.Fatalf("asked %q", asked)
	}
}

// kb_list's other lines: an entry with an importance or a relevance carries the Host's rank, a person or a topic with
// neither does not; a calendar item says when it is (in the user's zone); a kind with nothing in it says so in the
// user's language.
func TestKBListRanksAndStamps(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	if err := h.e.Store.PutPerson(&kb.Person{ID: "lark-u-plain", Name: "Plain Person", Note: "met once"}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutPerson(&kb.Person{ID: "lark-u-ranked", Name: "Ranked Person", Tagging: kb.Tagging{Importance: "P1", Relevance: 80, Tags: []string{"team"}}}); err != nil {
		t.Fatal(err)
	}
	got := h.tool(t, ctx, "kb_list", `{"kind":"people"}`)
	want := "- lark-u-ranked · Ranked Person <P1|80> team \n" +
		"- lark-u-plain · Plain Person   — met once\n"
	if got != want {
		t.Fatalf("kb_list people:\n%q\nwant:\n%q", got, want)
	}
	if asked := h.Asked(); !slices.Equal(asked, []string{"rank P1 80"}) {
		t.Fatalf("asked %q", asked)
	}

	when := time.Date(2026, 12, 3, 20, 0, 0, 0, time.UTC) // the next day in the user's zone
	for _, it := range []*kb.Item{
		{Kind: kb.KindEvent, ID: "ev-launch", Title: "Launch review", At: when, URL: "https://example.org/launch"},
		{Kind: kb.KindEvent, ID: "ev-undated", Title: "Someday"},
	} {
		if err := h.e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	got = h.tool(t, ctx, "kb_list", `{"kind":"events"}`)
	eventInfo := ` {"body_state":"","body_bytes":0,"stale":false,"metadata_only":false}`
	want = "- ev-launch · Launch review <|0>  2026-12-04 04:00 https://example.org/launch" + eventInfo + "\n" +
		"- ev-undated · Someday <|0>  " + eventInfo + "\n"
	if got != want {
		t.Fatalf("kb_list events:\n%q\nwant:\n%q", got, want)
	}

	if got := h.tool(t, ctx, "kb_list", `{"kind":"meetings"}`); got != i18n.T(i18n.Default, "assistant-kb_tools.list_empty") {
		t.Fatalf("kb_list of an empty kind: %q", got)
	}
	h.SetHello(assistantwire.Hello{Locale: "en"})
	if got := h.tool(t, ctx, "kb_list", `{"kind":"meetings"}`); got != i18n.T("en", "assistant-kb_tools.list_empty") {
		t.Fatalf("kb_list of an empty kind in English: %q", got)
	}
	if err := h.e.Store.PutItem(&kb.Item{Kind: kb.KindMeeting, ID: "mt-retro", Title: "Retro", At: when}); err != nil {
		t.Fatal(err)
	}
	if got := h.tool(t, ctx, "kb_list", `{"kind":"meetings"}`); got != "- mt-retro · Retro <|0>  2026-12-04 04:00"+strings.Replace(eventInfo, "false}", "true}", 1)+"\n" {
		t.Fatalf("kb_list meetings: %q", got)
	}
}

// A conversation that writes to other people lists and reads no sensitive document (a sensitive one, or one of a
// sensitive category); the owner's own conversations list and read them all.
func TestKBDocsForAnOutwardReader(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, it := range []*kb.Item{
		{Kind: kb.KindDoc, ID: "doc-health", Title: "Wearable weekly", Category: "health"},
		{Kind: kb.KindDoc, ID: "doc-private", Title: "Private note", Sensitive: true},
		{Kind: kb.KindDoc, ID: "doc-notes", Title: "Team notes", Category: "notes"},
	} {
		if err := h.e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(out string) []string {
		var got []string
		for line := range strings.Lines(out) {
			id, _, _ := strings.Cut(strings.TrimPrefix(line, "- "), " · ")
			got = append(got, id)
		}
		slices.Sort(got)
		return got
	}
	if got := ids(h.tool(t, ctx, "kb_list", `{"kind":"docs"}`)); !slices.Equal(got, []string{"doc-health", "doc-notes", "doc-private"}) {
		t.Fatalf("the owner's docs: %q", got)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"docs","id":"doc-private"}`); !strings.Contains(got, "Private note") {
		t.Fatalf("the owner's kb_get of a sensitive document: %q", got)
	}
	h.outward = true
	if got := ids(h.tool(t, ctx, "kb_list", `{"kind":"docs"}`)); !slices.Equal(got, []string{"doc-notes"}) {
		t.Fatalf("an outward reader's docs: %q", got)
	}
	if _, err := New(h).Tool(ctx, "kb_get", json.RawMessage(`{"kind":"docs","id":"doc-private"}`)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("an outward reader's kb_get of a sensitive document: %v", err)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"docs","id":"doc-notes"}`); !strings.Contains(got, "Team notes") {
		t.Fatalf("an outward reader's kb_get of a document it may read: %q", got)
	}
}

// kb_search: a search of one kind finds only that kind, a search that finds nothing says so in the user's language
// without naming the store's directory, an unknown kind is refused, and a conversation that writes to other people
// finds no sensitive document.
func TestKBSearch(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, d := range []kb.DocWrite{
		{ID: "wearable-weekly", Title: "Wearable Weekly", Body: "HealthTokenSecret HRV 50ms", Category: "health"},
		{ID: "team-notes", Title: "Team Notes", Body: "PublicTokenOpen sprint retro", Category: "notes"},
	} {
		if _, err := h.e.PutUserDoc(d, time.Now()); err != nil {
			t.Fatalf("put %s: %v", d.ID, err)
		}
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "Retro", kb.UserUpdate{Update: kb.Update{Log: "PublicTokenOpen planning"}}); err != nil {
		t.Fatal(err)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"PublicTokenOpen","messages":false}`); !strings.Contains(got, "team-notes") || !strings.Contains(got, "projects/retro") {
		t.Fatalf("a search of every kind: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"PublicTokenOpen","kind":"docs","messages":false}`); !strings.Contains(got, "team-notes") || strings.Contains(got, "projects/retro") {
		t.Fatalf("a search of the documents: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"HealthTokenSecret","messages":false}`); !strings.Contains(got, "wearable-weekly") {
		t.Fatalf("the owner's search: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"nothing-matches-this","messages":false}`); searchBody(got) != i18n.T(i18n.Default, "assistant-kb_tools.search_empty", i18n.Args{"query": "nothing-matches-this"}) {
		t.Fatalf("an empty search: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"  "}`); searchBody(got) != i18n.T(i18n.Default, "assistant-kb_tools.search_empty_no_query") {
		t.Fatalf("a search for nothing: %q", got)
	}
	if _, err := New(h).Tool(ctx, "kb_search", json.RawMessage(`{"query":"x","kind":"files"}`)); err == nil ||
		err.Error() != `kind "files": one of projects, chats, people, docs, meetings, events, recordings, topics` {
		t.Fatalf("an unknown kind: %v", err)
	}
	h.outward = true
	if got := h.tool(t, ctx, "kb_search", `{"query":"HealthTokenSecret","messages":false}`); strings.Contains(got, "wearable-weekly") || strings.Contains(got, h.e.Store.Dir) {
		t.Fatalf("an outward reader's search: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"PublicTokenOpen","kind":"docs","messages":false}`); !strings.Contains(got, "team-notes") {
		t.Fatalf("an outward reader's search of a document it may read: %q", got)
	}
	h.SetHello(assistantwire.Hello{Locale: "en"})
	if got := h.tool(t, ctx, "kb_search", `{"query":"nothing-matches-this","messages":false}`); searchBody(got) != i18n.T("en", "assistant-kb_tools.search_empty", i18n.Args{"query": "nothing-matches-this"}) {
		t.Fatalf("an empty search in English: %q", got)
	}
	if asked := h.Asked(); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

// kb_get of a calendar item names the recordings made at it, newest first; under a meeting room's scope only the
// recordings marked not private.
func TestKBGetNamesTheRecordingsAtAnItem(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	if err := h.e.Store.PutItem(&kb.Item{Kind: kb.KindEvent, ID: "ev-sync", Title: "Weekly sync", At: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	ref := &recordingwire.MeetingRef{Kind: kb.KindEvent, ID: "ev-sync"}
	at := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-public", Name: "Sync, public", StartedAt: at, Duration: 1800, Device: "iphone", Kind: kb.RecordingMeeting, MinutesState: kb.MinutesReady, Meeting: ref}, `{"private":false}`)
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-private", Name: "Sync, private", StartedAt: at.Add(time.Hour), Duration: 60, Device: "mac", Kind: kb.RecordingMeeting, Meeting: ref}, `{"private":true}`)
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-elsewhere", Name: "Other", StartedAt: at, Duration: 60, Device: "mac"}, "")

	c := New(h)
	want := "\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n" +
		"- rec-private · Sync, private 2026-12-02 11:00 1min mac\n" +
		"- rec-public · Sync, public 2026-12-02 10:00 30min iphone minutes\n"
	if got := c.recordingsAt(ctx, h.e, kb.KindEvent, "ev-sync"); stripRecordingInfo(t, got) != want {
		t.Fatalf("recordings at the item:\n%q\nwant:\n%q", got, want)
	}
	room := "\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n" +
		"- rec-public · Sync, public 2026-12-02 10:00 30min iphone minutes\n"
	if got := c.recordingsAt(meetingtools.WithRoomScope(ctx), h.e, kb.KindEvent, "ev-sync"); stripRecordingInfo(t, got) != room {
		t.Fatalf("recordings at the item under a room's scope:\n%q\nwant:\n%q", got, room)
	}
	if got := c.recordingsAt(ctx, h.e, kb.KindEvent, "ev-none"); got != "" {
		t.Fatalf("recordings at an item with none: %q", got)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"events","id":"ev-sync"}`); !strings.Contains(got, "Weekly sync") || !strings.Contains(stripRecordingInfo(t, got), want) {
		t.Fatalf("kb_get of the item:\n%s", got)
	}
	if asked := h.Asked(); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

// kb_get of a meeting's recording hands its minutes to the Host for what they led to, and of an all-day recording its
// recap, and writes what the Host answers after them; it says when an expired transcript went, in the user's zone.
func TestKBGetHandsOnMinutesAndRecaps(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	expired := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC) // the next day in the user's zone
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-meet", Name: "Planning", StartedAt: at, Duration: 600, Device: "mac", Kind: kb.RecordingMeeting, MinutesState: kb.MinutesReady, TrimmedAt: &expired}, "")
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-day", Name: "The day", StartedAt: at, Duration: 600, Device: "iphone", Kind: kb.RecordingDay, RecapState: kb.MinutesReady}, "")
	for _, f := range []struct{ id, file, markdown string }{
		{"rec-meet", "minutes.json", "Decided the launch"},
		{"rec-day", recordingwire.RecapFile, "A long day"},
	} {
		if err := os.WriteFile(h.e.Store.Path(kb.KindRecording, f.id, f.file), []byte(`{"markdown":"`+f.markdown+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"recordings","id":"rec-meet"}`); !strings.Contains(got, "\nminutes.md:\nDecided the launch\n\n(what the minutes of rec-meet led to)\n") ||
		!strings.Contains(got, "\ntranscript.md: expired 2026-12-03 ") {
		t.Fatalf("kb_get of the meeting:\n%s", got)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"recordings","id":"rec-day"}`); !strings.Contains(got, "\nrecap.md:\nA long day\n\n(what the recap of rec-day led to)\n") {
		t.Fatalf("kb_get of the day:\n%s", got)
	}
	if asked := h.Asked(); !slices.Equal(asked, []string{"minutes rec-meet Decided the launch", "recap rec-day A long day"}) {
		t.Fatalf("asked %q", asked)
	}
}

// A meeting room's kb calls read only what the room may: kb_list of the recordings lists those marked not private, a
// kind the room does not read lists nothing, and kb_search passes over it; kb_list keeps to its limit.
func TestKBUnderARoomScope(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-public", Name: "Public", StartedAt: at, Duration: 60, Device: "mac", Kind: kb.RecordingMeeting}, `{"private":false}`)
	putRecording(t, h.e.Store, kb.Recording{ID: "rec-private", Name: "Private", StartedAt: at.Add(time.Hour), Duration: 60, Device: "mac", Kind: kb.RecordingMeeting}, `{"private":true}`)
	for _, name := range []string{"Orchard", "Seeds"} {
		h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"`+name+`","log":"OrchardToken planting"}`)
	}
	if got := h.tool(t, ctx, "kb_list", `{"kind":"projects","limit":1}`); strings.Count(got, "\n") != 1 {
		t.Fatalf("kb_list of one project: %q", got)
	}
	if got := h.tool(t, ctx, "kb_search", `{"query":"OrchardToken","messages":false}`); !strings.Contains(got, "projects/orchard") {
		t.Fatalf("the owner's search: %q", got)
	}
	room := meetingtools.WithRoomScope(ctx)
	if got := h.tool(t, room, "kb_list", `{"kind":"recordings"}`); stripRecordingInfo(t, got) != "- rec-public · Public <|0>  2026-12-02 10:00 1min mac\n" {
		t.Fatalf("a room's recordings: %q", got)
	}
	if got := h.tool(t, room, "kb_list", `{"kind":"projects"}`); got != i18n.T(i18n.Default, "assistant-kb_tools.list_empty") {
		t.Fatalf("a room's projects: %q", got)
	}
	if got := h.tool(t, room, "kb_search", `{"query":"OrchardToken","messages":false}`); strings.Contains(got, "orchard") {
		t.Fatalf("a room's search: %q", got)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"recordings","id":"rec-private"}`); !strings.Contains(got, "Private") {
		t.Fatalf("the owner's kb_get of a private recording: %q", got)
	}
	if got := h.tool(t, room, "kb_get", `{"kind":"recordings","id":"rec-public"}`); !strings.Contains(got, "Public") {
		t.Fatalf("a room's kb_get of a recording marked not private: %q", got)
	}
	for _, args := range []string{`{"kind":"recordings","id":"rec-private"}`, `{"kind":"projects","id":"orchard"}`} {
		if out, err := New(h).Tool(room, "kb_get", json.RawMessage(args)); !errors.Is(err, kb.ErrNotFound) {
			t.Fatalf("a room's kb_get %s: %q %v", args, out, err)
		}
	}
}

// kb_update: what it writes is checked first (the Host's check, with the update's arguments as they came), a refused
// write saves nothing, a read-only knowledge base, an update that does not parse and an acknowledgement of a project's
// timeline with other fields are refused before the check, and a field the kind does not use is said not to be saved.
func TestKBUpdate(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	args := `{"kind":"projects","id":"Garden","goal":"Seeds in March","allow_projects":["orchard"]}`
	if got := h.tool(t, ctx, "kb_update", args); got != "Saved projects/garden.\nNot saved: allow_projects (projects entries do not use allow_projects)." {
		t.Fatalf("kb_update said %q", got)
	}
	refused := errors.New("this carries sensitive information")
	h.checkErr = refused
	blocked := `{"kind":"projects","id":"Health","goal":"HRV 50ms"}`
	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(blocked)); !errors.Is(err, refused) {
		t.Fatalf("a refused write: %v", err)
	}
	if out := h.tool(t, ctx, "kb_list", `{"kind":"projects"}`); strings.Contains(out, "Health") || !strings.Contains(out, "Garden") {
		t.Fatalf("projects after a refused write: %q", out)
	}
	h.checkErr = nil
	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"Garden","writer":"fake"}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("an update that does not parse: %v", err)
	}
	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"Garden","ack_timeline_through":1,"goal":"x"}`)); err == nil ||
		!strings.Contains(err.Error(), "standalone project update") {
		t.Fatalf("an acknowledgement with another field: %v", err)
	}
	missing := `{"kind":"topics","id":"Nowhere","note":"x"}`
	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(missing)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("an update of a topic that is not there: %v", err)
	}
	if asked := h.Asked(); !slices.Equal(asked, []string{"check " + args, "check " + blocked, "rank  0", "check " + missing}) { // the list after the refused write
		t.Fatalf("asked %q", asked)
	}

	ro, err := kb.OpenReadOnly(h.e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeHost{FakeBase: h.FakeBase, e: &kb.Engine{Store: ro}}
	if _, err := New(r).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"Garden","goal":"x"}`)); !errors.Is(err, kb.ErrReadOnly) {
		t.Fatalf("an update of a read-only knowledge base: %v", err)
	}
	if asked := r.Asked(); len(asked) != 0 {
		t.Fatalf("a read-only knowledge base asked %q", asked)
	}
}

// TestKBUpdateProjectNoteRoundTrip was sunk from the assistant root package to keep the root test-line ratchet
// shrinking: it exercises the kb_update/kb_get tool contract, which lives here.
func TestKBUpdateProjectNoteRoundTrip(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	args := `{"kind":"projects","id":"Project note","note":"  First line\n second line  ","project_kind":"invalid","status":"invalid","projects":["other"],"importance":"invalid","relevance":101,"chats":["missing"]}`
	if got := h.tool(t, ctx, "kb_update", args); got != "Saved projects/project-note.\nNot saved: projects (projects entries do not use projects)." {
		t.Fatalf("update: %q", got)
	}
	out := h.tool(t, ctx, "kb_get", `{"kind":"projects","id":"Project note"}`)
	if !strings.Contains(out, `"note": "First line second line"`) {
		t.Fatalf("get note: %q", out)
	}
	if !strings.Contains(out, "\"locked_fields\": [\n    \"note\"\n  ]") || strings.Contains(out, `"locked": true`) {
		t.Fatalf("get locks: %q", out)
	}
}

// TestKBUpdateRemovesOneLink was sunk from the assistant root package to keep the root test-line ratchet shrinking:
// kb_update takes a wrong person/chat off a project for good and keeps the lists open to the pipeline (#10333).
func TestKBUpdateRemovesOneLink(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	if err := h.e.Store.PutPerson(&kb.Person{ID: "alice", Name: "alice", Projects: []string{"billing-migration"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutChat(&kb.Chat{ID: "team-chat", Name: "team-chat", Kind: "group", Projects: []string{"billing-migration"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutProject(&kb.Project{Slug: "billing-migration", Name: "billing-migration", Status: "active",
		People: []string{"alice"}, Chats: []string{"team-chat"}}); err != nil {
		t.Fatal(err)
	}
	if got := h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"billing-migration","remove_people":["alice"],"remove_chats":["team-chat"]}`); got != "Saved projects/billing-migration." {
		t.Fatalf("update: %q", got)
	}
	p, _ := h.e.Store.Project("billing-migration")
	if len(p.People)+len(p.Chats)+len(p.LockedFields) != 0 || len(p.Excluded["people"]) != 1 || len(p.Excluded["chats"]) != 1 {
		t.Fatalf("after removal people=%v chats=%v locked=%v excluded=%v", p.People, p.Chats, p.LockedFields, p.Excluded)
	}
	p.People, p.Chats = []string{"alice", "bob"}, []string{"team-chat", "new-chat"}
	if err := h.e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.e.Store.Project("billing-migration"); strings.Join(p.People, ",") != "bob" || strings.Join(p.Chats, ",") != "new-chat" {
		t.Fatalf("pipeline after removal people=%v chats=%v", p.People, p.Chats)
	}
}

// kb_update says where a project now sits in the tree and how to undo the change, and kb_get lists its children: the
// tools hand on what ProjectTreeSaved and ProjectTreeText say (the tree is the knowledge component's,
// TestKBProjectTreeHTTPAndTools there).
func TestKBProjectTreeTools(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, name := range []string{"Garden app", "Seeds"} {
		h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"`+name+`","goal":"x"}`)
	}
	out := h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"Seeds","parent":"Garden app"}`)
	if !strings.Contains(out, "Saved projects/seeds.") || !strings.Contains(out, "Now under Garden app (garden-app), level 2.") ||
		!strings.Contains(out, `To undo, if the user asks: kb_update {"id":"seeds","kind":"projects","parent":""}`) {
		t.Fatalf("kb_update said: %s", out)
	}
	if out := h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"seeds","milestone":{"title":"Beta out","target":"2026-12-15"}}`); !strings.Contains(out, "Beta out [open]") || !strings.Contains(out, `"milestones":[]`) {
		t.Fatalf("milestone said: %s", out)
	}
	if got := h.tool(t, ctx, "kb_get", `{"kind":"projects","id":"garden-app"}`); !strings.Contains(got, "- child: seeds · Seeds [active]") {
		t.Fatalf("kb_get: %s", got)
	}
}

func TestKBUpdateWriteInspectSensitivityAndCredentials(t *testing.T) {
	h := newHost(t)
	tables := sceneuse.NewTables(
		map[string]sceneuse.Scene{"kb_write": sceneuse.SceneKBWrite},
		map[string]sceneuse.UsageRule{"allow": sceneuse.UsageAllow, "deny": sceneuse.UsageDeny},
		"*",
	)

	if _, err := h.e.PutUserDoc(kb.DocWrite{
		ID:    "annual-note",
		Title: "Annual Note",
		Body:  "Initial general summary",
		Tags:  []string{"ops"},
	}, time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("seed doc: %v", err)
	}

	// 1. Known sensitive topic category (finance) is allowed on write and marked on the doc so outward readers hide it.
	financeCtx := WithWriteInspect(context.Background(), func(text string) ([]string, error) {
		return sceneuse.EvaluateKBWrite(tables, sceneuse.InfoUse{Categories: []string{"finance"}, Known: true}, outboundscan.CredentialKinds(text), nil)
	})
	out, err := New(h).Tool(financeCtx, "kb_update", json.RawMessage(`{"kind":"docs","id":"annual-note","note":"Personal tax reserve note"}`))
	if err != nil {
		t.Fatalf("sensitive topic kb_update refused unexpectedly: %v", err)
	}
	if !strings.Contains(out, "Saved docs/annual-note.") || !strings.Contains(out, "Marked sensitive categories: finance.") {
		t.Fatalf("sensitive topic receipt = %q", out)
	}
	doc, ok := h.e.Store.Item(kb.KindDoc, "annual-note")
	if !ok || !doc.Sensitive || doc.Category != "finance" || !slices.Contains(doc.Tags, "ops") || slices.Contains(doc.Tags, "finance") || !slices.Equal(doc.SensitiveCategories, []string{"finance"}) {
		t.Fatalf("stored doc metadata = %+v", doc)
	}
	h.outward = true
	if _, err := New(h).Tool(context.Background(), "kb_get", json.RawMessage(`{"kind":"docs","id":"annual-note"}`)); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("outward kb_get on newly marked sensitive doc = %v, want ErrNotFound", err)
	}
	h.outward = false

	// 1b. Non-doc entities (projects, people, meetings, events) marked sensitive are also hidden from outward readers
	// across kb_get, kb_list, and kb_search, and survive subsequent user tag replacement.
	now := time.Date(2026, 12, 19, 9, 30, 0, 0, time.UTC)
	_ = h.e.Store.PutPerson(&kb.Person{ID: "p-rel", Name: "Jordan", Note: "Initial note"})
	_ = h.e.Store.PutItem(&kb.Item{Kind: kb.KindMeeting, ID: "m-med", Title: "Medical Sync", At: now, Seen: now})
	_ = h.e.Store.PutItem(&kb.Item{Kind: kb.KindEvent, ID: "e-tax", Title: "Tax Appointment", At: now, Seen: now})
	if _, err := New(h).Tool(financeCtx, "kb_update", json.RawMessage(`{"kind":"projects","id":"proj-fin","log":"OutwardHideTokenProj personal mortgage"}`)); err != nil {
		t.Fatalf("sensitive project kb_update: %v", err)
	}
	if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(`{"kind":"projects","id":"proj-fin","tags":["work"]}`)); err != nil {
		t.Fatalf("replace project tags: %v", err)
	}
	if _, err := New(h).Tool(financeCtx, "kb_update", json.RawMessage(`{"kind":"people","id":"p-rel","note":"OutwardHideTokenPerson private family budget"}`)); err != nil {
		t.Fatalf("sensitive person kb_update: %v", err)
	}
	if _, err := New(h).Tool(financeCtx, "kb_update", json.RawMessage(`{"kind":"meetings","id":"m-med","note":"OutwardHideTokenMeeting lab review"}`)); err != nil {
		t.Fatalf("sensitive meeting kb_update: %v", err)
	}
	if _, err := New(h).Tool(financeCtx, "kb_update", json.RawMessage(`{"kind":"events","id":"e-tax","note":"OutwardHideTokenEvent tax filing"}`)); err != nil {
		t.Fatalf("sensitive event kb_update: %v", err)
	}
	h.outward = true
	for _, tc := range []struct{ kind, id, token string }{
		{kb.KindProject, "proj-fin", "OutwardHideTokenProj"},
		{kb.KindPerson, "p-rel", "OutwardHideTokenPerson"},
		{kb.KindMeeting, "m-med", "OutwardHideTokenMeeting"},
		{kb.KindEvent, "e-tax", "OutwardHideTokenEvent"},
	} {
		if _, err := New(h).Tool(context.Background(), "kb_get", json.RawMessage(`{"kind":"`+tc.kind+`","id":"`+tc.id+`"}`)); !errors.Is(err, kb.ErrNotFound) {
			t.Fatalf("outward kb_get %s/%s = %v, want ErrNotFound", tc.kind, tc.id, err)
		}
		if out, err := New(h).Tool(context.Background(), "kb_list", json.RawMessage(`{"kind":"`+tc.kind+`"}`)); err != nil || strings.Contains(out, tc.id) {
			t.Fatalf("outward kb_list %s leaked %s: err=%v out=%q", tc.kind, tc.id, err, out)
		}
		if out, err := New(h).Tool(context.Background(), "kb_search", json.RawMessage(`{"query":"`+tc.token+`"}`)); err != nil || !strings.Contains(out, `"total_candidates":0`) || strings.Contains(out, tc.id) {
			t.Fatalf("outward kb_search %s leaked %s: err=%v out=%q", tc.kind, tc.token, err, out)
		}
	}
	h.outward = false

	// 2. Plaintext credentials are hard-blocked with observable credential kind and nothing saved.
	credCtx := WithWriteInspect(context.Background(), func(text string) ([]string, error) {
		return sceneuse.EvaluateKBWrite(tables, sceneuse.InfoUse{Known: true}, outboundscan.CredentialKinds(text), nil)
	})
	_, err = New(h).Tool(credCtx, "kb_update", json.RawMessage(`{"kind":"projects","id":"secret-leak","log":"api_key=`+"sk-"+`proj-synthetic0123456789abcdef"}`))
	if err == nil || !strings.Contains(err.Error(), "plaintext credentials") || !strings.Contains(err.Error(), "api_token") || !strings.Contains(err.Error(), "credential_assignment") {
		t.Fatalf("credential kb_update err = %v, want observable credential refusal", err)
	}
	if strings.Contains(err.Error(), "synthetic0123456789abcdef") {
		t.Fatalf("credential refusal echoed raw secret: %v", err)
	}
	if _, exists := h.e.Store.Project("secret-leak"); exists {
		t.Fatal("credential kb_update unexpectedly saved project")
	}

	// 3. Track with explicit kb_write deny rule (such as Health) refuses with observable scene, rule, and categories.
	healthCtx := WithWriteInspect(context.Background(), func(text string) ([]string, error) {
		info := sceneuse.InfoUse{
			Categories:  []string{"health"},
			Known:       true,
			SourceTrack: "health",
			Rules:       []assistantwire.TrackUsageRule{{Scene: "kb_write", Category: "*", Rule: "deny"}},
		}
		return sceneuse.EvaluateKBWrite(tables, info, outboundscan.CredentialKinds(text), nil)
	})
	_, err = New(h).Tool(healthCtx, "kb_update", json.RawMessage(`{"kind":"projects","id":"health-leak","log":"Checkup follow-up"}`))
	if err == nil || !strings.Contains(err.Error(), "scene: kb_write") || !strings.Contains(err.Error(), "rule: deny") || !strings.Contains(err.Error(), "categories: health") {
		t.Fatalf("health-denied kb_update err = %v, want observable scene/rule/categories", err)
	}
	if _, exists := h.e.Store.Project("health-leak"); exists {
		t.Fatal("health-denied kb_update unexpectedly saved project")
	}
}

// A knowledge base that cannot be opened answers every tool with its error, and a tool the package does not have is
// refused by name.
func TestKBToolErrors(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	if _, err := New(h).Tool(ctx, "kb_nope", json.RawMessage(`{}`)); err == nil || err.Error() != "unknown tool kb_nope" {
		t.Fatalf("an unknown tool: %v", err)
	}
	h.kbErr = errors.New("the knowledge base is off")
	for _, name := range []string{"kb_search", "kb_list", "kb_get", "kb_update", "kb_nope"} {
		if _, err := New(h).Tool(ctx, name, json.RawMessage(`{}`)); !errors.Is(err, h.kbErr) {
			t.Fatalf("%s with no knowledge base: %v", name, err)
		}
	}
	if asked := h.Asked(); len(asked) != 0 {
		t.Fatalf("asked %q", asked)
	}
}

// A conversation that writes to other people finds only the facts and commitments of a person's profile: kb_search
// passes over the private lines, so they do not take up its limit. (What kb_get shows such a conversation of a
// profile is the root's to cut, outward_reader.go.) The owner's own conversations find them all.
func TestKBSearchPrivateProfileForAnOutwardReader(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	if err := h.e.Store.PutPerson(&kb.Person{ID: "p1", Name: "Example Person"}); err != nil {
		t.Fatal(err)
	}
	profile := &kb.PersonProfile{
		Facts:       []kb.ProfileItem{{Text: "leads the sample project", Sources: []string{"chats/dm-a"}}},
		Views:       []kb.ProfileItem{{Text: "too slow to answer", Sources: []string{"user"}}},
		Inferences:  []kb.ProfileItem{{Text: "may be leaving soon", Basis: "asked about other teams", Sources: []string{"chats/dm-a"}}},
		Commitments: []kb.ProfileCommitment{{Text: "send the sample notes", Owes: "user", Sources: []string{"chats/dm-a"}}},
	}
	if _, err := h.e.ApplyExtension(kb.KindPerson, "p1", kb.Update{Profile: profile}, kb.ExtensionWrite{Extension: "people"}); err != nil {
		t.Fatal(err)
	}
	if out := h.tool(t, ctx, "kb_search", `{"query":"chats/dm-a","kind":"people","messages":false}`); !strings.Contains(out, "may be leaving soon") {
		t.Fatalf("the owner's kb_search:\n%s", out)
	}
	if out := h.tool(t, ctx, "kb_search", `{"query":"chats/dm-a","messages":false}`); !strings.Contains(out, "may be leaving soon") {
		t.Fatalf("the owner's kb_search of every kind:\n%s", out)
	}
	h.outward = true
	for _, args := range []string{
		`{"query":"chats/dm-a","kind":"people","messages":false,"limit":2}`,
		`{"query":"chats/dm-a","messages":false,"limit":2}`, // every kind
	} {
		out := h.tool(t, ctx, "kb_search", args)
		for _, p := range []string{"too slow to answer", "may be leaving soon", "asked about other teams"} {
			if strings.Contains(out, p) {
				t.Errorf("an outward reader's kb_search %s found %q:\n%s", args, p, out)
			}
		}
		for _, w := range []string{"leads the sample project", "send the sample notes"} {
			if !strings.Contains(out, w) {
				t.Errorf("an outward reader's kb_search %s lost %q:\n%s", args, w, out)
			}
		}
		if strings.Count(out, "\n")-1 != 2 {
			t.Errorf("the private lines took up kb_search %s's limit:\n%s", args, out)
		}
	}
}

// The per-chat cap uses the effective page size, including the default
// and maximum. Messages stay enabled by default in mixed and scoped searches.
func TestKBSearchMessagesAndLimits(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	c := &kb.Chat{ID: kb.ChatID("lark", "f1"), Source: "lark", SourceID: "f1", Kind: "group", Name: "Launch group", Created: at}
	if err := h.e.Store.PutChat(c); err != nil {
		t.Fatal(err)
	}
	lines := make([]kb.Line, 0, 210)
	for i := range 210 {
		lines = append(lines, kb.Line{At: at.Add(time.Duration(i) * time.Minute), Sender: "Example Sender", Text: fmt.Sprintf("RolloutToken step %d", i)})
	}
	if err := h.e.Store.AppendMessages(c, lines); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		want int
	}{
		{`{"query":"RolloutToken"}`, 5},
		{`{"query":"RolloutToken","messages":true,"limit":3}`, 3},
		{`{"query":"RolloutToken","limit":500}`, 25},
		{`{"query":"RolloutToken","kind":"chats"}`, 5},
		{`{"query":"RolloutToken","kind":"chats","limit":500}`, 25},
	} {
		out := h.tool(t, ctx, "kb_search", tc.args)
		if n, m := strings.Count(out, "\n")-1, strings.Count(out, "chats/lark-f1/messages/"); n != tc.want || m != tc.want {
			t.Errorf("kb_search %s: %d lines, %d of them messages, want %d:\n%s", tc.args, n, m, tc.want, out)
		}
	}
	for _, args := range []string{`{"query":"RolloutToken","messages":false}`, `{"query":"RolloutToken","kind":"chats","messages":false}`} {
		if got := h.tool(t, ctx, "kb_search", args); searchBody(got) != i18n.T(i18n.Default, "assistant-kb_tools.search_empty", i18n.Args{"query": "RolloutToken"}) {
			t.Errorf("kb_search %s: %q", args, got)
		}
	}
}

// reviewModel summarizes every project the same way, so a project the owner then edits needs review.
type reviewModel struct{}

func (reviewModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	return json.Unmarshal([]byte(`{"summary":"First summary","one_line":"First line"}`), out)
}

// kb_list and kb_get say a project needs review, in the user's language, and why.
func TestKBProjectReview(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	h.e.Model = reviewModel{}
	h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"garden","log":"First evidence"}`)
	if n := h.e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refreshed %d projects", n)
	}
	h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"garden","summary":"Owner summary","log":"Newer evidence"}`)
	h.SetHello(assistantwire.Hello{Locale: "ja"})
	lite := h.tool(t, ctx, "kb_list", `{"kind":"projects"}`)
	if !strings.Contains(lite, `"needs_review":true`) || !strings.Contains(lite, i18n.T("ja", "assistant-kb_tools.needs_review")) || strings.Contains(lite, "review_reason") {
		t.Fatal(lite)
	}
	for name, args := range map[string]string{"kb_list": `{"kind":"projects","include_provenance":true}`, "kb_get": `{"kind":"projects","id":"garden"}`} {
		out := h.tool(t, ctx, name, args)
		for _, want := range []string{i18n.T("ja", "assistant-kb_tools.needs_review"), `"needs_review":true`, `"review_reason":"summary_edited"`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s is missing %s:\n%s", name, want, out)
			}
		}
	}
}

// kb_update's removal of a link keeps out just that link unless it asks to lock the whole list, and a project merged
// into another comes back out with unmerge.
func TestKBUpdateLinksAndMerges(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, id := range []string{"chat-a", "chat-b"} {
		if err := h.e.Store.PutChat(&kb.Chat{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Chats: []string{"chat-a", "chat-b"}}); err != nil {
		t.Fatal(err)
	}
	locked := func(slug string) []string {
		t.Helper()
		p, ok := h.e.Store.Project(slug)
		if !ok {
			t.Fatalf("no project %s", slug)
		}
		return p.LockedFields
	}
	h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"garden","remove_chats":["chat-a"]}`)
	if got := locked("garden"); slices.Contains(got, "chats") {
		t.Fatalf("a removal locked the list: %q", got)
	}
	h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"garden","remove_chats":["chat-b"],"lock_lists":true}`)
	if got := locked("garden"); !slices.Contains(got, "chats") {
		t.Fatalf("a removal that locks the list: %q", got)
	}

	h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"Seeds","goal":"x"}`)
	if got := h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"seeds","merge_into":"garden"}`); got != "Saved projects/garden." {
		t.Fatalf("merge said %q", got)
	}
	if got := h.tool(t, ctx, "kb_update", `{"kind":"projects","id":"seeds","unmerge":true}`); got != "Unmerged projects/seeds." {
		t.Fatalf("unmerge said %q", got)
	}
}

func searchBody(out string) string { _, body, _ := strings.Cut(out, "\n"); return body }

func stripRecordingInfo(t *testing.T, s string) string {
	t.Helper()
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "- rec-") {
			continue
		}
		prefix, info, ok := strings.Cut(line, " {")
		if !ok || !json.Valid([]byte("{"+info)) || !strings.Contains(info, `"minutes":{"body_state":`) || !strings.Contains(info, `"paused":`) || !strings.Contains(info, `"partial":`) || !strings.Contains(info, `"materials_truncated":`) || !strings.Contains(info, `"gaps":`) {
			t.Fatalf("missing recording info: %q", line)
		}
		lines[i] = prefix
	}
	return strings.Join(lines, "\n")
}

func TestRecordingScopeHidesMeetingLinks(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, id := range []string{"restricted-one", "restricted-two"} {
		if err := h.e.Store.PutItem(&kb.Item{Kind: kb.KindMeeting, ID: id, Title: "Calendar", BodyState: "denied_permission"}); err != nil {
			t.Fatal(err)
		}
	}
	r := kb.Recording{ID: "99999999-9999-4999-8999-999999999999", Name: "Public", Kind: kb.RecordingMeeting, StartedAt: time.Now(), Complete: true, MinutesState: kb.MinutesReady,
		Meeting:         &recordingwire.MeetingRef{Kind: kb.KindMeeting, ID: "restricted-one"},
		ImportedMeeting: &recordingwire.MeetingRef{Kind: kb.KindMeeting, ID: "restricted-two"},
		Items:           []string{"meetings/restricted-one", "meetings/restricted-two"}}
	putRecording(t, h.e.Store, r, `{"private":false}`)
	if err := os.WriteFile(h.e.Store.Path(kb.KindRecording, string(r.ID), "minutes.json"), []byte(`{"markdown":"Summary","partial":true,"materials_truncated":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	list := h.tool(t, ctx, "kb_list", `{"kind":"recordings"}`)
	if !strings.Contains(list, `"partial":true`) || !strings.Contains(list, `"materials_truncated":true`) {
		t.Fatal(list)
	}
	const args = `{"kind":"recordings","id":"99999999-9999-4999-8999-999999999999"}`
	owner := h.tool(t, ctx, "kb_get", args)
	head, _, _ := strings.Cut(owner, "\n")
	if !strings.HasPrefix(head, "{") || !strings.Contains(head, `"meeting":`) || !strings.Contains(head, `"imported_meeting":`) || !strings.Contains(head, "restricted-one") || !strings.Contains(head, "restricted-two") {
		t.Fatal(head)
	}
	for _, reader := range []context.Context{meetingtools.WithRoomScope(ctx), ctx} {
		h.outward = reader == ctx
		for _, section := range []string{"all", "compact", "meta", "messages", "summary"} {
			in := fmt.Sprintf(`{"kind":"recordings","id":"99999999-9999-4999-8999-999999999999","section":%q}`, section)
			out := h.tool(t, reader, "kb_get", in)
			if !strings.HasPrefix(out, "{") || strings.Contains(out, "restricted-") || strings.Contains(out, "denied_permission") || strings.Contains(out, `"imported_meeting":`) || strings.Contains(out, `"meeting":`) {
				t.Fatalf("section %s: %s", section, out)
			}
		}
	}
}

func TestKBListNavigationBudget(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	long := strings.Repeat("é\n🚀\r\n", 100)
	var links []string
	for i := range 60 {
		links = append(links, fmt.Sprintf("https://example.org/source/%d", i))
	}
	for i := range 80 {
		p := &kb.Project{Slug: fmt.Sprintf("entry-%02d", i), Name: "Title " + long, OneLine: "Brief " + long, SourceURLs: links, Tagging: kb.Tagging{Relevance: 80}}
		if err := h.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		h.SetHello(assistantwire.Hello{Locale: locale})
		got := h.tool(t, ctx, "kb_list", `{"kind":"projects","limit":80}`)
		rows := strings.SplitAfter(got, "\n")
		if len(rows) != 81 || rows[80] != "" || len(got) > 24000 || !utf8.ValidString(got) {
			t.Fatalf("rows=%d bytes=%d", len(rows)-1, len(got))
		}
		maxBytes := 0
		for i, row := range rows[:80] {
			maxBytes = max(maxBytes, len(row))
			if len(row) > 300 || !strings.Contains(row, "Title") || !strings.Contains(row, "<|80>") || !strings.Contains(row, "Brief") || !strings.Contains(row, `"needs_review":`) || strings.Contains(row, "freshness") || strings.Contains(row, "sources") || strings.Contains(row, "example.org") {
				t.Fatalf("row %d: %d bytes %q", i, len(row), row)
			}
			if !strings.Contains(got, fmt.Sprintf("- entry-%02d · ", i)) {
				t.Fatalf("missing entry %d", i)
			}
		}
		t.Logf("%s: 80 rows, %d bytes, longest %d", locale, len(got), maxBytes)
	}
	out := h.tool(t, ctx, "kb_list", `{"kind":"projects","limit":1,"include_provenance":true}`)
	if !strings.Contains(out, `"freshness":`) || !strings.Contains(out, `"sources":`) || !strings.Contains(out, links[59]) {
		t.Fatal(out)
	}
}

func TestKBListLongFieldsKeepStatus(t *testing.T) {
	long := strings.Repeat("🚀\r\n", 300)
	for _, kind := range []string{kb.KindProject, kb.KindDoc, kb.KindRecording, kb.KindMeeting, kb.KindChat, kb.KindPerson, kb.KindTopic, kb.KindEvent} {
		var b strings.Builder
		entry := kb.Entry{Kind: kind, ID: long, Name: long, OneLine: long, Extra: long, Tags: []string{long}, BodyState: "pending_sync"}
		writeListRow(&b, "en", entry, long, "", false)
		row := b.String()
		if len(row) > 300 || !utf8.ValidString(row) || strings.Count(row, "\n") != 1 || strings.Contains(row, "\r") {
			t.Fatal(kind, len(row), row)
		}
		if kind == kb.KindDoc && !strings.Contains(row, `"body_state":"pending_sync"`) {
			t.Fatal(row)
		}
	}
}

func TestKBGetArgumentErrors(t *testing.T) {
	c := New(newHost(t))
	for input, want := range map[string]string{
		`{"identifier":"doc"}`: `unknown field "identifier"`,
		`{"kind":"docs"}`:      "requires id",
		`{"id":"doc"}`:         "kind is required",
	} {
		if _, err := c.Tool(t.Context(), "kb_get", json.RawMessage(input)); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "kind*, id*") {
			t.Fatalf("%s: %v", input, err)
		}
	}
}
