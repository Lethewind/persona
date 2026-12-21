package activityread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestKnowledgeStates(t *testing.T) {
	host := newHost(t)
	from := time.Now().UTC().Truncate(time.Hour)
	to := from.Add(time.Hour)
	for _, selector := range []wire.ActivityReadParamsSelector{wire.ActivityReadParamsChatDays, wire.ActivityReadParamsProjectActivity, wire.ActivityReadParamsMeetingMinutes} {
		host.kbErr = fmt.Errorf("wrapped: %w", knowledge.ErrKBOff)
		requireError(t, host, selector, from, to, assistantwire.CodeKBDisabled)
		for _, failure := range []error{knowledge.ErrKBNotOpen, errors.New("private archive error")} {
			host.kbErr = failure
			requireError(t, host, selector, from, to, assistantwire.CodeKBUnavailable)
		}
		host.kbErr = nil
		if read(t, host, selector, from, to).Truncated {
			t.Fatal("empty archive indicated truncation")
		}
	}
}

type chatSource string

func (source chatSource) Name() string                                 { return string(source) }
func (chatSource) Chats(context.Context, int) ([]kb.SourceChat, error) { return nil, nil }
func (chatSource) Messages(context.Context, kb.SourceChat, string, int) ([]kb.SourceMessage, string, bool, error) {
	return nil, "", false, nil
}
func (chatSource) Download(context.Context, string, string) error { return nil }

func TestWeeklyReviewSkipsHealthInTheKnowledgeBase(test *testing.T) {
	host := newHost(test)
	store := host.engine.Store
	from := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	to := from.Add(time.Hour)
	for _, name := range []string{"team", "clinic", "gym"} {
		if _, err := host.engine.Ingest(test.Context(), chatSource("example"), kb.SourceChat{ID: name, Name: name, Kind: "group"},
			[]kb.SourceMessage{{ID: name, At: from, Text: name, Mine: true}}); err != nil {
			test.Fatal(err)
		}
	}
	for name, tags := range map[string][]string{"clinic": {"Health"}, "gym": {"fitness", "健康"}} {
		chat, ok := store.Chat("example-" + name)
		if !ok {
			test.Fatal(name)
		}
		chat.Tags = tags
		requireNoError(test, store.PutChat(chat))
	}
	for _, project := range []*kb.Project{
		{Slug: "billing", Name: "Billing", Status: "active"},
		{Slug: "checkup", Name: "Checkup", Status: "active", Tagging: kb.Tagging{Tags: []string{"health"}}},
		{Slug: "records", Name: "Records", Status: "active", Chats: []string{"example-clinic"}},
	} {
		requireNoError(test, store.PutProject(project))
		requireNoError(test, store.AppendLog(project.Slug, from, "doc", project.Name))
	}
	chats := read(test, host, wire.ActivityReadParamsChatDays, from, to).Days
	projects := read(test, host, wire.ActivityReadParamsProjectActivity, from, to).Projects
	if len(chats) != 1 || chats[0].Chat != "team" || len(projects) != 1 || projects[0].Project != "Billing" {
		test.Fatalf("unexpected weekly evidence: chats=%+v projects=%+v", chats, projects)
	}
}

func TestChatDaysWindowTagsAndJSONBudget(t *testing.T) {
	host := newHost(t)
	from := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	to := from.Add(time.Hour)
	for _, name := range []string{"chat", "mail", "clinic"} {
		messages := []kb.SourceMessage{
			{ID: "before", At: from.Add(-time.Minute), Text: "excluded before"},
			{ID: "first", At: from, Text: "included " + name},
			{ID: "end", At: to, Text: "excluded after"},
		}
		if _, err := host.engine.Ingest(t.Context(), chatSource(name), kb.SourceChat{ID: "room", Name: name, Kind: "group"}, messages); err != nil {
			t.Fatal(err)
		}
	}
	store := host.engine.Store
	clinic, ok := store.Chat("clinic-room")
	if !ok {
		t.Fatal("missing test chat")
	}
	clinic.Tags = []string{" HEALTH "}
	requireNoError(t, store.PutChat(clinic))
	got := read(t, host, wire.ActivityReadParamsChatDays, from, to)
	if len(got.Days) != 2 || got.Days[0].Kind != wire.ActivityChatKindChat || got.Days[1].Kind != wire.ActivityChatKindMail {
		t.Fatalf("chat/mail: %+v", got)
	}
	for _, day := range got.Days {
		if len(day.Lines) != 1 || !strings.Contains(day.Lines[0], "included "+day.Chat) {
			t.Fatalf("partial day: %+v", day)
		}
	}
	var large []kb.SourceMessage
	for index := range 40 {
		large = append(large, kb.SourceMessage{ID: fmt.Sprint(index), At: from.Add(time.Duration(index+1) * time.Minute), Text: strings.Repeat("&", 250)})
	}
	if _, err := host.engine.Ingest(t.Context(), chatSource("chat"), kb.SourceChat{ID: "room", Name: "chat", Kind: "group"}, large); err != nil {
		t.Fatal(err)
	}
	got = read(t, host, wire.ActivityReadParamsChatDays, from, to)
	if !got.Truncated || len(got.Days) != 1 || len(got.Days[0].Lines) < 2 {
		t.Fatalf("day budget did not keep full lines: %d days, truncated %v", len(got.Days), got.Truncated)
	}
}

func TestLiveProjectsExcludeLinkedSensitiveItems(t *testing.T) {
	host := newHost(t)
	from := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	to := from.Add(4 * time.Hour)
	store := host.engine.Store
	for _, item := range []*kb.Item{{Kind: kb.KindDoc, ID: "medical", Category: "health"}, {Kind: kb.KindDoc, ID: "account", Category: "finance"}, {Kind: kb.KindDoc, ID: "marked", Sensitive: true}} {
		requireNoError(t, store.PutItem(item))
	}
	for _, project := range []*kb.Project{
		{Slug: "visible", Name: "Visible", Status: "active"},
		{Slug: "hidden", Name: "Hidden", Status: "ignored"},
		{Slug: "health", Name: "Hidden", Status: "active", Items: []string{"docs/medical"}},
		{Slug: "finance", Name: "Hidden", Status: "active", Items: []string{"docs/account"}},
		{Slug: "marked", Name: "Hidden", Status: "active", Items: []string{"docs/marked"}},
	} {
		requireNoError(t, store.PutProject(project))
		for _, at := range []time.Time{from.Add(-time.Minute), from, to} {
			requireNoError(t, store.AppendLog(project.Slug, at, "doc", project.Name))
		}
	}
	got := read(t, host, wire.ActivityReadParamsProjectActivity, from, to)
	if len(got.Projects) != 1 || got.Projects[0].Project != "Visible" {
		t.Fatalf("visible projects: %+v", got)
	}
	for index := range maxProjects {
		requireNoError(t, store.AppendLog("visible", from.Add(time.Duration(index+1)*time.Minute), "doc", fmt.Sprint(index)))
	}
	got = read(t, host, wire.ActivityReadParamsProjectActivity, from, to)
	if len(got.Projects) != maxProjects || !got.Truncated {
		t.Fatalf("projects %d, truncated %v", len(got.Projects), got.Truncated)
	}
	for index := range 200 {
		requireNoError(t, store.AppendLog("visible", to.Add(time.Duration(index)*time.Minute), "doc", "later"))
	}
	got = read(t, host, wire.ActivityReadParamsProjectActivity, from, to)
	if len(got.Projects) != 0 || !got.Truncated {
		t.Fatal("a window beyond the timeline scan limit must not look empty")
	}
}

func TestStructuredMinutesOnly(t *testing.T) {
	host := newHost(t)
	from := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	to := from.Add(time.Hour)
	requireNoError(t, host.engine.Store.PutItem(&kb.Item{Kind: kb.KindEvent, ID: "clinic", Category: "health", Title: "Excluded", At: from}))
	put := func(index int, at time.Time, private bool) {
		t.Helper()
		write := kb.RecordingWrite{ID: recordingwire.ID(fmt.Sprintf("%08d-1234-4123-8123-123456789abc", index)), StartedAt: at, EndedAt: at.Add(time.Minute),
			Transcript: []kbwire.RecordingSegment{{End: 30, Text: "excluded transcript"}},
			Minutes: &recordingwire.RecordingWriteMinutes{Title: fmt.Sprint("Review ", index), Markdown: "excluded notes", Attendees: []string{"excluded attendee"},
				Points: []recordingwire.MinutesPoint{{Text: "Point"}}, Decisions: []recordingwire.MinutesPoint{{Text: "Decision"}}, Actions: []recordingwire.MinutesAction{{ID: "a", What: "Action"}}}}
		if private {
			write.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: "clinic"}
		}
		_, err := host.engine.PutExtensionRecording(write, "example", time.Now())
		requireNoError(t, err)
	}
	put(1, from, false)
	put(2, from.Add(time.Minute), true)
	put(3, to, false)
	put(4, from.Add(-time.Second), false)
	got := read(t, host, wire.ActivityReadParamsMeetingMinutes, from, to)
	raw, _ := json.Marshal(got)
	if len(got.Meetings) != 1 || got.Meetings[0].Title != "Review 1" || strings.Contains(string(raw), "excluded") || !strings.Contains(string(raw), `"points":["Point"],"decisions":["Decision"],"actions":["Action"]`) {
		t.Fatalf("minutes: %s", raw)
	}
	for index := range maxMeetings {
		put(index+5, from.Add(time.Duration(index+2)*time.Minute), false)
	}
	got = read(t, host, wire.ActivityReadParamsMeetingMinutes, from, to)
	if !got.Truncated || len(got.Meetings) != maxMeetings || got.Meetings[0].Title != "Review 5" {
		t.Fatalf("meeting cap: %+v", got)
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestMeetingsRequireClock(t *testing.T) {
	e := newHost(t).engine
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for i, title := range []string{"Date only", "Timed"} {
		write := kb.RecordingWrite{
			ID:        recordingwire.ID(fmt.Sprintf("%08d-1234-4123-8123-123456789abc", i)),
			StartedAt: at,
			Minutes:   &recordingwire.RecordingWriteMinutes{Title: title, Markdown: title},
		}
		if title == "Timed" {
			write.EndedAt = at.Add(27 * time.Minute)
		}
		_, err := e.PutExtensionRecording(write, "example", at)
		requireNoError(t, err)
	}
	got, more, err := Meetings(e.Store, at, at.Add(27*time.Minute), 10)
	if err != nil || more || len(got) != 1 || got[0].Title != "Timed" || !got[0].At.Equal(at) {
		t.Fatalf("midnight window: %+v, more=%v, err=%v", got, more, err)
	}
}
