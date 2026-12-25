package meetingtools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestAllowlistAndPrivacyWall(t *testing.T) {
	for _, allowed := range []string{
		"kb_search",
		"kb_list",
		"kb_get",
		"phone_calendar_events",
		"phone_calendar_create_event",
	} {
		if !IsAllowedWorkTool(allowed) {
			t.Errorf("IsAllowedWorkTool(%q) = false, want true", allowed)
		}
	}

	for _, blocked := range []string{
		"phone_health_steps",
		"phone_health_sleep",
		"health_strength",
		"phone_location_current",
		"phone_photos_list",
		"phone_photos_read",
		"phone_contacts_search",
		"mail_list",
		"mail_read",
		"mail_send",
		"mail_move",
		"lark_chats",
		"lark_messages",
		"lark_send",
		"conversation_read",
		"phone_messages_compose",
		"phone_reminders_create",
		"phone_notes_read",
		"phone_notify",
		"kb_update",
		"kb_agent_search",
		"kb_folder_list",
		"home_terminal_read",
		"secret_store",
		"agent_send",
		"schedule_followup",
	} {
		if IsAllowedWorkTool(blocked) {
			t.Errorf("IsAllowedWorkTool(%q) = true, want false (privacy boundary)", blocked)
		}
	}
}

func TestSanitizeKBArgs(t *testing.T) {
	out, err := SanitizeKBArgs("kb_search", json.RawMessage(`{"query":"launch","messages":true}`))
	if err != nil {
		t.Fatalf("kb_search unscoped: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["messages"] != false {
		t.Fatalf("kb_search messages = %v, want false", parsed["messages"])
	}

	// Allowed kinds succeed (docs, recordings only; earlier meetings go through meeting_earlier and schedule through phone_calendar_events).
	for _, kind := range []string{"docs", "recordings"} {
		if _, err := SanitizeKBArgs("kb_search", json.RawMessage(`{"query":"x","kind":"`+kind+`"}`)); err != nil {
			t.Errorf("kb_search kind=%s failed: %v", kind, err)
		}
		if _, err := SanitizeKBArgs("kb_list", json.RawMessage(`{"kind":"`+kind+`"}`)); err != nil {
			t.Errorf("kb_list kind=%s failed: %v", kind, err)
		}
		if _, err := SanitizeKBArgs("kb_get", json.RawMessage(`{"kind":"`+kind+`","id":"a"}`)); err != nil {
			t.Errorf("kb_get kind=%s failed: %v", kind, err)
		}
	}

	// Disallowed kinds (chats, people, projects, topics, meetings, events, empty on list/get, unknown) are refused.
	for _, tc := range []struct {
		tool string
		args string
	}{
		{"kb_search", `{"query":"secret","kind":"chats"}`},
		{"kb_search", `{"query":"alice","kind":"people"}`},
		{"kb_search", `{"query":"roadmap","kind":"projects"}`},
		{"kb_search", `{"query":"distilled","kind":"topics"}`},
		{"kb_search", `{"query":"minutes","kind":"meetings"}`},
		{"kb_search", `{"query":"clinic","kind":"events"}`},
		{"kb_list", `{"kind":"chats"}`},
		{"kb_list", `{"kind":"people"}`},
		{"kb_list", `{"kind":"projects"}`},
		{"kb_list", `{"kind":"topics"}`},
		{"kb_list", `{"kind":"meetings"}`},
		{"kb_list", `{"kind":"events"}`},
		{"kb_list", `{}`},
		{"kb_get", `{"kind":"chats","id":"c1"}`},
		{"kb_get", `{"kind":"people","id":"p1"}`},
		{"kb_get", `{"kind":"projects","id":"p1"}`},
		{"kb_get", `{"kind":"topics","id":"t1"}`},
		{"kb_get", `{"kind":"meetings","id":"m1"}`},
		{"kb_get", `{"kind":"events","id":"e1"}`},
		{"kb_get", `{"kind":"unknown","id":"x"}`},
	} {
		if _, err := SanitizeKBArgs(tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Errorf("SanitizeKBArgs(%s, %s) succeeded, want refusal", tc.tool, tc.args)
		}
	}
}

func TestSkipKBPathAndRecordingEligibility(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, EarlierMeetingsInAnswers: true}

	for _, rec := range []struct {
		id      string
		kind    recordingwire.RecordingKind
		meeting string
	}{
		{"rec-public", kb.RecordingMeeting, `{"private":false}`},
		{"rec-private", kb.RecordingMeeting, `{"private":true}`},
		{"rec-unmarked", kb.RecordingMeeting, ""},
		{"rec-allday", kb.RecordingDay, `{"private":false}`},
	} {
		dir := st.Path(kb.KindRecording, rec.id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		meta, err := json.Marshal(&kb.Recording{ID: recordingwire.ID(rec.id), Kind: rec.kind, StartedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.Path(kb.KindRecording, rec.id, "meta.json"), meta, 0o600); err != nil {
			t.Fatal(err)
		}
		if rec.meeting != "" {
			if err := os.WriteFile(st.Path(kb.KindRecording, rec.id, "meeting.json"), []byte(rec.meeting), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	sensitiveBase := func(rel string) bool { return rel == "docs/private-health.json" }
	skip := SkipKBPath(e, sensitiveBase)

	for _, allow := range []string{
		"docs/roadmap.md",
		"recordings/rec-public/minutes.md",
	} {
		if skip(allow) {
			t.Errorf("SkipKBPath(%q) = true, want false", allow)
		}
	}
	for _, deny := range []string{
		"meetings/2026-12-10.md",
		"events/launch.md",
		"projects/alpha.md",
		"topics/q3.md",
		"chats/dm-1/messages.md",
		"people/alice.md",
		"docs/private-health.json",
		"recordings/rec-private/minutes.md",
		"recordings/rec-unmarked/minutes.md",
		"recordings/rec-allday/recap.md",
		"recordings/unknown/minutes.md",
		"mail/inbox.md",
		"other/secret.md",
	} {
		if !skip(deny) {
			t.Errorf("SkipKBPath(%q) = false, want true", deny)
		}
	}

	// FilterRoomKBItems keeps only explicitly non-private meeting recordings and drops disallowed kinds.
	listed := FilterRoomKBItems(e, kb.KindRecording, []kb.Entry{
		{ID: "rec-public"}, {ID: "rec-private"}, {ID: "rec-unmarked"}, {ID: "rec-allday"},
	})
	if len(listed) != 1 || listed[0].ID != "rec-public" {
		t.Fatalf("FilterRoomKBItems = %+v, want [rec-public]", listed)
	}
	for _, kind := range []string{kb.KindMeeting, kb.KindEvent, kb.KindProject, kb.KindTopic, kb.KindChat, kb.KindPerson} {
		if got := FilterRoomKBItems(e, kind, []kb.Entry{{ID: "x1"}}); len(got) != 0 {
			t.Fatalf("FilterRoomKBItems(%s) = %+v, want empty", kind, got)
		}
	}

	// KBEntityAllow returns a deny-all predicate for disallowed kinds in room scope, while leaving non-room calls nil.
	roomCtx := WithRoomScope(context.Background())
	noSens := func(bool, string) bool { return false }
	for _, kind := range []string{kb.KindMeeting, kb.KindEvent, kb.KindProject, kb.KindTopic, kb.KindChat, kb.KindPerson} {
		allow := KBEntityAllow(roomCtx, e, kind, true, noSens)
		if allow == nil {
			t.Fatalf("KBEntityAllow(room, %s) = nil, want deny-all predicate", kind)
		}
		if allow("any-id") {
			t.Fatalf("KBEntityAllow(room, %s)(\"any-id\") = true, want false", kind)
		}
		if nonRoom := KBEntityAllow(context.Background(), e, kind, false, noSens); nonRoom != nil {
			t.Fatalf("KBEntityAllow(non-room, %s) = non-nil, want nil", kind)
		}
	}
	recAllow := KBEntityAllow(roomCtx, e, kb.KindRecording, true, noSens)
	if recAllow == nil || !recAllow("rec-public") || recAllow("rec-private") || recAllow("rec-unmarked") || recAllow("rec-allday") {
		t.Fatalf("KBEntityAllow(room, recordings) did not enforce non-private meeting filter")
	}

	// When EarlierMeetingsInAnswers is false, even rec-public is refused.
	e.EarlierMeetingsInAnswers = false
	if !SkipKBPath(e, sensitiveBase)("recordings/rec-public/minutes.md") {
		t.Fatal("expected recordings skipped when EarlierMeetingsInAnswers is false")
	}
}

func TestFilterListedRespectsPersistedAllowedList(t *testing.T) {
	meetingTools := []proto.Tool{
		{Name: "meeting_lines"},
		{Name: "meeting_artifacts"},
		{Name: "meeting_read_doc"},
	}
	allAssistant := []proto.Tool{
		{Name: "kb_search"},
		{Name: "kb_list"},
		{Name: "kb_get"},
		{Name: "kb_update"},
		{Name: "phone_calendar_events"},
		{Name: "phone_calendar_create_event"},
		{Name: "phone_health_steps"},
		{Name: "mail_read"},
	}
	// Persist only a subset (simulating an older room or reduced allowlist): tools not in allowed must not appear.
	allowed := []string{"meeting_lines", "meeting_artifacts", "kb_search", "phone_calendar_events", "phone_health_steps", "mail_read"}
	got := FilterListed(meetingTools, allAssistant, allowed)
	var names []string
	for _, tool := range got {
		names = append(names, tool.Name)
	}
	want := "meeting_lines,meeting_artifacts,kb_search,phone_calendar_events"
	if strings.Join(names, ",") != want {
		t.Fatalf("FilterListed = %v, want [%s]", names, want)
	}
}

func TestProjectCalendarEventsResultAndQueryStripping(t *testing.T) {
	// Query argument is stripped so rooms cannot probe hidden locations/notes on the phone.
	cleanArgs := SanitizeCalendarEventsArgs(json.RawMessage(`{"start":"2026-12-14T00:00:00+08:00","end":"2026-12-15T00:00:00+08:00","query":"clinic","limit":10}`))
	if strings.Contains(string(cleanArgs), "query") || strings.Contains(string(cleanArgs), "clinic") {
		t.Fatalf("SanitizeCalendarEventsArgs kept query: %s", cleanArgs)
	}
	if !strings.Contains(string(cleanArgs), "2026-12-14") || !strings.Contains(string(cleanArgs), `"limit":10`) {
		t.Fatalf("SanitizeCalendarEventsArgs dropped window/limit: %s", cleanArgs)
	}

	// Payload using the exact fields the iPhone's phone_calendar_events returns (CalendarTool.swift):
	// id, title, start, end, all_day, calendar, location, notes, attendees (no private/visibility flag).
	raw := `{
		"start": "2026-12-14T00:00:00+08:00",
		"end": "2026-12-15T00:00:00+08:00",
		"count": 2,
		"truncated": false,
		"events": [
			{
				"id": "E1",
				"title": "Psychiatrist - Dr. Example",
				"start": "2026-12-14T09:00:00+08:00",
				"end": "2026-12-14T10:00:00+08:00",
				"all_day": false,
				"calendar": "Home",
				"location": "12 Example Street",
				"notes": "bring prescriptions",
				"attendees": [{"name": "Dr. Example", "email": "doc@example.com"}]
			},
			{
				"id": "E2",
				"title": "Design review",
				"start": "2026-12-14T14:00:00+08:00",
				"end": "2026-12-14T15:00:00+08:00",
				"all_day": true,
				"calendar": "Work",
				"location": "Room 3",
				"notes": "",
				"attendees": []
			}
		]
	}`

	res := ProjectCalendarEventsResult(proto.TextResult(raw, false))
	if res.IsError {
		t.Fatalf("ProjectCalendarEventsResult: %+v", res)
	}
	text := res.Content[0].Text
	for _, leak := range []string{"E1", "E2", "Psychiatrist", "Dr. Example", "Design review", "Home", "Work", "12 Example Street", "prescriptions", "doc@example.com", "Room 3", `"title"`} {
		if strings.Contains(text, leak) {
			t.Errorf("projected calendar leaked %q:\n%s", leak, text)
		}
	}
	var parsed struct {
		Count  int              `json:"count"`
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal projected: %v", err)
	}
	if parsed.Count != 2 || len(parsed.Events) != 2 {
		t.Fatalf("events = %+v, want 2", parsed)
	}
	for i, ev := range parsed.Events {
		if len(ev) != 3 {
			t.Errorf("event[%d] has %d keys (%v), want exactly 3 (start,end,all_day)", i, len(ev), ev)
		}
	}
	if parsed.Events[0]["start"] != "2026-12-14T09:00:00+08:00" || parsed.Events[0]["end"] != "2026-12-14T10:00:00+08:00" || parsed.Events[0]["all_day"] != false {
		t.Errorf("event[0] = %v", parsed.Events[0])
	}
	if parsed.Events[1]["all_day"] != true {
		t.Errorf("event[1] = %v, want all_day=true", parsed.Events[1])
	}

	// Malformed non-JSON result fails closed rather than passing raw text through.
	if bad := ProjectCalendarEventsResult(proto.TextResult("raw private notes", false)); !bad.IsError || strings.Contains(bad.Content[0].Text, "private notes") {
		t.Fatalf("malformed calendar result = %+v, want fail-closed error", bad)
	}
}

func TestDispatchWorkToolAndPhoneConfirmTimeout(t *testing.T) {
	var sawRoomScope, sawOutward bool
	type outwardKey struct{}
	res := DispatchWorkTool(
		context.Background(),
		i18n.En,
		"kb_search",
		json.RawMessage(`{"query":"q3","messages":true}`),
		func(ctx context.Context) context.Context { return context.WithValue(ctx, outwardKey{}, true) },
		func(ctx context.Context, name string, args json.RawMessage) (string, error) {
			sawRoomScope = IsRoomScope(ctx)
			sawOutward, _ = ctx.Value(outwardKey{}).(bool)
			if strings.Contains(string(args), `"messages":true`) {
				t.Fatalf("messages=true was not forced false: %s", args)
			}
			return "public line\nprivate line", nil
		},
		func(context.Context, string, json.RawMessage) proto.ToolResult {
			t.Fatal("phone should not be called for kb_search")
			return proto.ToolResult{}
		},
		func(s string) string { return strings.ReplaceAll(s, "private line", "") },
	)
	if res.IsError || !sawRoomScope || !sawOutward || strings.Contains(res.Content[0].Text, "private line") {
		t.Fatalf("kb_search dispatch = %+v (roomScope=%v outward=%v)", res, sawRoomScope, sawOutward)
	}

	// Calendar read strips query and projects events.
	var sawArgs string
	calRes := DispatchWorkTool(
		context.Background(),
		i18n.En,
		"phone_calendar_events",
		json.RawMessage(`{"start":"2026-12-14","query":"secret"}`),
		nil,
		nil,
		func(_ context.Context, _ string, args json.RawMessage) proto.ToolResult {
			sawArgs = string(args)
			return proto.TextResult(`{"events":[{"id":"1","title":"Sync","start":"2026-12-14T10:00:00Z","end":"2026-12-14T11:00:00Z","all_day":false,"location":"Hidden"}]}`, false)
		},
		nil,
	)
	if calRes.IsError || strings.Contains(sawArgs, "query") || strings.Contains(calRes.Content[0].Text, "Hidden") || strings.Contains(calRes.Content[0].Text, "Sync") {
		t.Fatalf("calendar dispatch = %+v (sawArgs=%s)", calRes, sawArgs)
	}

	// Calendar write stops waiting after RoomPhoneConfirmWait and returns a non-blocking confirmation notice.
	prevWait := RoomPhoneConfirmWait
	RoomPhoneConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { RoomPhoneConfirmWait = prevWait })

	writeRes := DispatchWorkTool(
		context.Background(),
		i18n.ZhHans,
		"phone_calendar_create_event",
		json.RawMessage(`{"title":"Follow up","start":"2026-12-15T10:00:00+08:00","end":"2026-12-15T10:30:00+08:00"}`),
		nil,
		nil,
		func(ctx context.Context, _ string, _ json.RawMessage) proto.ToolResult {
			<-ctx.Done()
			return proto.TextResult("timed out", true)
		},
		nil,
	)
	if writeRes.IsError || !strings.Contains(writeRes.Content[0].Text, "已发到主人手机等确认") {
		t.Fatalf("calendar write timeout = %+v, want non-blocking confirmation notice", writeRes)
	}

	blockedRes := DispatchWorkTool(context.Background(), i18n.En, "phone_health_steps", nil, nil, nil, nil, nil)
	if !blockedRes.IsError || !strings.Contains(blockedRes.Content[0].Text, "unknown tool") {
		t.Fatalf("blocked dispatch = %+v, want error", blockedRes)
	}
}

func TestRoomSearchCoverageWithDocSkipPath(t *testing.T) {
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, EarlierMeetingsInAnswers: true}

	// Non-sensitive doc and explicitly non-private meeting recording should remain searchable.
	if err := st.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "room-public", Title: "Public Brief", Content: "harbor-room-token"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "room-sensitive", Title: "Sensitive Brief", Content: "harbor-room-token", Tagging: kb.Tagging{SensitiveCategories: []string{"health"}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Dir+"/docs/orphan.md", []byte("harbor-room-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&kb.Project{Slug: "proj-a", Name: "Project A", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(kb.KindProject, "proj-a", "harbor-room-token\n"); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []struct {
		id      string
		kind    recordingwire.RecordingKind
		meeting string
	}{
		{"rec-public", kb.RecordingMeeting, `{"private":false}`},
		{"rec-private", kb.RecordingMeeting, `{"private":true}`},
		{"rec-unmarked", kb.RecordingMeeting, ""},
		{"rec-allday", kb.RecordingDay, `{"private":false}`},
	} {
		dir := st.Path(kb.KindRecording, rec.id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		meta, err := json.Marshal(&kb.Recording{ID: recordingwire.ID(rec.id), Kind: rec.kind, StartedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.Path(kb.KindRecording, rec.id, "meta.json"), meta, 0o600); err != nil {
			t.Fatal(err)
		}
		if rec.meeting != "" {
			if err := os.WriteFile(st.Path(kb.KindRecording, rec.id, "meeting.json"), []byte(rec.meeting), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(st.Path(kb.KindRecording, rec.id, "minutes.md"), []byte("harbor-room-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	skip := SkipKBPath(e, kb.DocSkipPath(e, kb.DocSensitive))
	out, total, _, _, _, _, _, _, _, err := e.SearchCoverageContextOutcome(context.Background(), "harbor-room-token", "", false, 20, skip)
	if err != nil {
		t.Fatalf("SearchCoverageContextOutcome: %v", err)
	}
	if total != 2 || !strings.Contains(out, "docs/room-public.json") || !strings.Contains(out, "recordings/rec-public/minutes.md") {
		t.Fatalf("room search missed expected public hits (total=%d):\n%s", total, out)
	}
	for _, forbidden := range []string{"room-sensitive", "orphan.md", "proj-a", "rec-private", "rec-unmarked", "rec-allday"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("room search leaked %q:\n%s", forbidden, out)
		}
	}
}
