package inboxcontext

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestResolvePersonID(t *testing.T) {
	got := ResolvePersonID("larkx", "", "", []connector.Tag{{Key: connector.TagSender, Value: "ou_123"}})
	if got != kb.PersonID("larkx", "ou_123") {
		t.Fatalf("connector tag personID = %q", got)
	}
	if got := ResolvePersonID("lark", "u_9", "", nil); got != kb.PersonID("lark", "u_9") {
		t.Fatalf("lark personID = %q", got)
	}
	if got := ResolvePersonID("mail", "", "Sam@Example.COM", nil); got != kb.PersonID("mail", "sam@example.com") {
		t.Fatalf("mail personID = %q", got)
	}
	if got := ResolvePersonID("", "", "", nil); got != "" {
		t.Fatalf("empty personID = %q", got)
	}
}

func TestBuildRichContextPrivacyAndEnrichment(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("kb.Open: %v", err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 12, 11, 10, 30, 0, 0, time.UTC)
	loc := time.FixedZone("UTC+8", 8*3600)

	chat := &kb.Chat{
		ID:       kb.ChatID("lark", "chat_release"),
		Source:   "lark",
		SourceID: "chat_release",
		Kind:     "group",
		Name:     "Release Room",
		People:   []string{kb.PersonID("lark", "u_sam")},
		Projects: []string{"rollout-v2", "ignored-proj"},
	}
	otherChat := &kb.Chat{
		ID:       kb.ChatID("lark", "chat_private"),
		Source:   "lark",
		SourceID: "chat_private",
		Kind:     "dm",
		Name:     "Private DM",
	}
	if err := store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if err := store.PutChat(otherChat); err != nil {
		t.Fatal(err)
	}

	person := &kb.Person{
		ID:       kb.PersonID("lark", "u_sam"),
		Source:   "lark",
		SourceID: "u_sam",
		Name:     "Sam",
		Note:     "Release PM (Platform team) todo_secret999",
		Status:   "active",
	}
	if err := store.PutPerson(person); err != nil {
		t.Fatal(err)
	}
	// Write a private DM summary for Sam: BuildRichContext must NEVER read people/*/summary.md.
	if err := store.PutSummary(kb.KindPerson, person.ID, "PRIVATE_DM_SECRET: salary discussion with Sam"); err != nil {
		t.Fatal(err)
	}

	proj := &kb.Project{
		Slug:   "rollout-v2",
		Name:   "Rollout v2",
		Status: "active",
	}
	ignoredProj := &kb.Project{
		Slug:   "ignored-proj",
		Name:   "Old Noise",
		Status: "ignored",
	}
	if err := store.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(ignoredProj); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSummary(kb.KindProject, proj.Slug, "Already rendered summary"); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendLog(proj.Slug, now.Add(-2*time.Hour), "chat", "Canary passed for todo_abc123 session_id=sess_9"); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendMessages(chat, []kb.Line{
		{At: now.Add(-24 * time.Hour), Sender: "Sam", Text: "Earlier rollout v2 canary check passed"},
		{At: now.Add(-23 * time.Hour), Sender: "Alex", Text: "我是AI助手，等我本人看到再说"},
		{At: now.Add(-22 * time.Hour), Sender: "Sam", Text: "[图片]"},
		{At: now.Add(-21 * time.Hour), Sender: "Sam", Text: "Bot sent line"},
		{At: now.Add(-1 * time.Hour), Sender: "Sam", Text: "Current incoming line"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendMessages(otherChat, []kb.Line{
		{At: now.Add(-2 * time.Hour), Sender: "Pat", Text: "OTHER_CHAT_SECRET rollout v2 confidential"},
	}); err != nil {
		t.Fatal(err)
	}

	snap := NewItemSnapshot(
		"lark:chat_release:5", "lark", "group",
		"Rollout v2 status", "Sam", "Can you share the rollout v2 update?",
		"10:30 Sam: Current incoming line",
		chat.ID, person.ID, "Release Room", "todo_already_linked", now,
	)
	existingKB := &prompts.KBContext{
		ChatID:   chat.ID,
		ChatName: chat.Name,
		Projects: []prompts.KBProject{{Name: "Rollout v2", Summary: "Already rendered summary"}},
	}
	tasks := []TaskInput{
		NewTaskInput("todo_already_linked", "Already linked task", "in progress", "skip duplicate", "rollout-v2", true, false, false, time.Time{}, now),
		NewTaskInput("todo_rel_1", "Publish rollout v2 metrics todo_leak1", "waiting", "Updated sheet with ix_9981", "rollout-v2", true, false, false, time.Time{}, now.Add(-time.Hour)),
		NewTaskInput("todo_done_recent", "Verify rollout v2 staging", "", "Passed smoke suite", "rollout-v2", false, false, false, now.Add(-12*time.Hour), now.Add(-12*time.Hour)),
		NewTaskInput("todo_done_old", "Old rollout v2 doc", "", "Too old", "rollout-v2", false, false, false, now.Add(-96*time.Hour), now.Add(-96*time.Hour)),
		NewTaskInput("todo_personal", "Rollout v2 personal reminder", "", "Private", "rollout-v2", true, true, false, time.Time{}, now),
		NewTaskInput("todo_unrelated", "Buy office snacks", "", "Unrelated", "other", true, false, false, time.Time{}, now),
	}

	// Visibility excluded must fail closed (nil).
	if got := BuildRichContext(eng, snap, existingKB, tasks, "Alex", "English", loc, now, true, nil); got != nil {
		t.Fatalf("visibilityExcluded=true returned non-nil: %+v", got)
	}

	got := BuildRichContext(eng, snap, existingKB, tasks, "Alex", "English", loc, now, false, map[string]bool{
		normalizeForContains("Bot sent line"): true,
	})
	if got == nil {
		t.Fatal("expected non-nil RichContext")
	}
	if !strings.Contains(got.Now, "2026-12-11 18:30") {
		t.Errorf("Now = %q, expected UTC+8 anchor", got.Now)
	}
	if got.PersonName != "Sam" || !strings.Contains(got.PersonInfo, "Release PM") {
		t.Errorf("PersonInfo = %q (name=%q)", got.PersonInfo, got.PersonName)
	}
	if strings.Contains(got.PersonInfo, "PRIVATE_DM_SECRET") || strings.Contains(got.PersonInfo, "todo_secret999") {
		t.Errorf("PersonInfo leaked private summary or internal ID: %q", got.PersonInfo)
	}
	if len(got.Projects) != 1 || got.Projects[0].Name != "Rollout v2" {
		t.Fatalf("Projects = %+v, want only Rollout v2", got.Projects)
	}
	if got.Projects[0].Summary != "" {
		t.Errorf("expected Summary omitted when already in KBContext.Projects, got %q", got.Projects[0].Summary)
	}
	if len(got.Projects[0].Recent) != 1 || strings.Contains(got.Projects[0].Recent[0], "todo_abc123") || strings.Contains(got.Projects[0].Recent[0], "session_id=") {
		t.Errorf("Project Recent logs not sanitized properly: %+v", got.Projects[0].Recent)
	}
	if len(got.Tasks) != 2 {
		t.Fatalf("Tasks = %+v, want 2 (1 active + 1 recently completed)", got.Tasks)
	}
	for _, tk := range got.Tasks {
		if strings.Contains(tk.Title, "todo_") || strings.Contains(tk.Detail, "ix_") {
			t.Errorf("internal ID leaked in task: %+v", tk)
		}
		if tk.Title == "Already linked task" || tk.Title == "Old rollout v2 doc" || tk.Title == "Rollout v2 personal reminder" || tk.Title == "Buy office snacks" {
			t.Errorf("unexpected task included: %+v", tk)
		}
	}
	if !strings.Contains(got.ExtraHistory, "Earlier rollout v2 canary check passed") {
		t.Errorf("ExtraHistory missing earlier same-chat message: %q", got.ExtraHistory)
	}
	for _, forbidden := range []string{"OTHER_CHAT_SECRET", "AI助手", "[图片]", "Bot sent line", "Current incoming line"} {
		if strings.Contains(got.ExtraHistory, forbidden) {
			t.Errorf("ExtraHistory leaked/duplicated %q: %q", forbidden, got.ExtraHistory)
		}
	}
}

func TestBuildRichContextReturnsNilWhenEmpty(t *testing.T) {
	snap := NewItemSnapshot("mail:1", "mail", "mail", "Hello", "Sam", "Hi there", "Hi there", "", "", "", "", time.Now())
	if got := BuildRichContext(nil, snap, nil, nil, "Alex", "", time.UTC, time.Now(), false, nil); got != nil {
		t.Fatalf("expected nil when no enrichment exists, got %+v", got)
	}
}
