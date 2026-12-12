package inboxcontext

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestSanitizeContextTextScrubsInternalIDsToolsSecretsAndPaths(t *testing.T) {
	raw := strings.Join([]string{
		"# Status Summary",
		"",
		"Completed todo_e899f5a0014b9f86 and plan_abc123 for ix_9981 (tc_0123456789abcdef) session_id=sess_42 sess_99",
		"Called mcp__persona__todo_list, kb_search, agent_start, and inbox_suggest",
		"Docs at https://example.com/home/docs/release and https://example.com/users/guide",
		"Bad creds: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig token=secretval123 api_key=sk_test_12345 password=hunter2 ghp_1234567890abcdefghij sk-proj-1234567890abcdefghij",
		"Local paths: /Users/alice/.persona/hub.json /home/bob/work/repo ~/.persona/config.json /var/lib/app/file.go C:\\Users\\alice\\secrets.txt",
		"token=only_secret_line",
	}, "\n")

	got := SanitizeContextText(raw)
	for _, forbidden := range []string{
		"todo_e899f5a0014b9f86",
		"plan_abc123",
		"ix_9981",
		"tc_0123456789abcdef",
		"session_id=sess_42",
		"sess_99",
		"mcp__persona__todo_list",
		"kb_search",
		"agent_start",
		"inbox_suggest",
		"eyJhbGciOiJIUzI1NiJ9",
		"secretval123",
		"sk_test_12345",
		"hunter2",
		"ghp_1234567890abcdefghij",
		"sk-proj-1234567890abcdefghij",
		"/Users/alice",
		"/home/bob",
		"~/.persona",
		"/var/lib/app",
		`C:\Users\alice`,
		"only_secret_line",
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("SanitizeContextText leaked %q in:\n%s", forbidden, got)
		}
	}
	for _, kept := range []string{
		"# Status Summary",
		"https://example.com/home/docs/release",
		"https://example.com/users/guide",
	} {
		if !strings.Contains(got, kept) {
			t.Errorf("SanitizeContextText stripped legitimate text %q:\n%s", kept, got)
		}
	}
	if !strings.Contains(got, "# Status Summary\n\nCompleted") {
		t.Errorf("SanitizeContextText lost paragraph break:\n%q", got)
	}
}

func TestBuildDraftContextPrivacyIsolationAndUnreadLedgerFailClosed(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 11, 25, 3, 21, 6, 0, time.UTC)
	loc := time.FixedZone("UTC+8", 8*3600)

	chatID := kb.ChatID("chatconn", "chat_1001")
	personID := kb.PersonID("chatconn", "user_1001")
	otherChatID := kb.ChatID("chatconn", "chat_private")

	_ = store.PutProject(&kb.Project{
		Slug: "search-index", Name: "search-index", Status: "active",
		Tagging: kb.Tagging{Importance: "P0", Relevance: 90}, OneLine: "Full export rollout", Updated: now.Add(-time.Hour),
	})
	_ = store.PutProject(&kb.Project{
		Slug: "merged-old", Name: "search-index old", Status: "active", MergedInto: "search-index",
		Tagging: kb.Tagging{Importance: "P0", Relevance: 95}, Updated: now,
	})
	_ = store.PutSummary(kb.KindProject, "search-index", "# search-index\nExport completed. plan_secret1 /home/dev/repo")
	_ = store.AppendLog("search-index", now.Add(-2*time.Hour), "Agent", "Verified export todo_e899f5a0014b9f86 ix_55")
	_ = store.PutSummary(kb.KindProject, "merged-old", "MERGED_PROJECT_SHOULD_NOT_APPEAR")

	_ = store.PutPerson(&kb.Person{
		ID: personID, Source: "chatconn", SourceID: "user_1001", Name: "Jordan",
		Note: "Manager for search-index token=leak_me_1234", Projects: []string{"search-index"},
		Tagging: kb.Tagging{Importance: "P0", Tags: []string{"manager", "weekly"}},
	})
	// Private DM summary must NEVER be read.
	_ = store.PutSummary(kb.KindPerson, personID, "# Jordan\n\n## Private DM\nPRIVATE_DM_SECRET_NEVER_LEAK")

	chat := &kb.Chat{
		ID: chatID, Source: "chatconn", SourceID: "chat_1001", Kind: "dm", Name: "Jordan",
		People: []string{personID}, Projects: []string{"search-index", "merged-old"}, LastAt: now,
	}
	_ = store.PutChat(chat)
	_ = store.PutSummary(kb.KindChat, chatID, "# Jordan\nWeekly project sync ~/.persona/hub.json")
	_ = store.AppendMessages(chat, []kb.Line{
		{At: now.Add(-48 * time.Hour), Sender: "我", Text: "Jordan, sent the search-index PR"},
		{At: now.Add(-47 * time.Hour), Sender: "我", Text: "Agent sent line with spaces"},
		{At: now.Add(-46 * time.Hour), Sender: "我", Text: "I am an AI assistant, wait until I see it myself"},
		{At: now.Add(-45 * time.Hour), Sender: "我", Text: "[image] [attachment]"},
		{At: now.Add(-24 * time.Hour), Sender: "我", Text: "Mostly focused on search-index rollout"},
	})

	otherChat := &kb.Chat{ID: otherChatID, Source: "chatconn", SourceID: "chat_private", Kind: "dm", Name: "Casey", LastAt: now}
	_ = store.PutChat(otherChat)
	_ = store.PutSummary(kb.KindChat, otherChatID, "OTHER_CHAT_SUMMARY_SECRET")
	_ = store.AppendMessages(otherChat, []kb.Line{
		{At: now.Add(-2 * time.Hour), Sender: "Casey", Text: "OTHER_CHAT_MSG_SECRET search-index"},
	})

	snap := NewItemSnapshot(
		"chatconn:item_1", "chatconn", "dm", "Jordan", "Jordan",
		"What are you working on for search-index?",
		"[11-25 11:21] Jordan: What are you working on for search-index?",
		chatID, personID, "Reply to Jordan", "todo_linked", now,
	)
	tasks := []TaskInput{
		NewTaskInput("todo_linked", "Verify search-index export plan_x1", "", "Run checks via kb_search", "search-index", true, false, false, time.Time{}, now.Add(-time.Hour)),
		NewTaskInput("todo_personal", "Personal search-index reminder", "", "Buy gift", "search-index", true, true, false, time.Time{}, now),
		NewTaskInput("todo_concern", "Concern about search-index peer", "", "Private worry", "search-index", true, false, true, time.Time{}, now),
		NewTaskInput("todo_done", "Benchmark search-index", "", "Passed", "search-index", false, false, false, now.Add(-2*time.Hour), now.Add(-2*time.Hour)),
		NewTaskInput("todo_old_done", "Old search-index task", "", "Stale", "search-index", false, false, false, now.Add(-96*time.Hour), now.Add(-96*time.Hour)),
	}

	// 1. Visibility excluded must return nil.
	if got := BuildDraftContext(eng, snap, tasks, nil, "Alex", "English", "", loc, now, true, true, AgentSends{}); got != nil {
		t.Fatalf("visibilityExcluded=true returned non-nil: %+v", got)
	}

	// 2. Unread sent_as_user ledger must fail closed for BOTH ExtraHistory and OwnerStyle.
	unread := BuildDraftContext(eng, snap, tasks, nil, "Alex", "English", "", loc, now, false, true, NewAgentSends(nil, false))
	if unread == nil {
		t.Fatal("expected non-nil context for unread ledger (other sections still apply)")
	}
	if unread.ExtraHistory != "" || len(unread.OwnerStyle) != 0 {
		t.Fatalf("unread ledger must omit ExtraHistory and OwnerStyle, got history=%q style=%v", unread.ExtraHistory, unread.OwnerStyle)
	}

	// 3. Normal path with live task enrichment and AgentSends whitespace-tolerant filtering.
	enrichCalls := 0
	enrich := func(todoID string) (string, string) {
		enrichCalls++
		if todoID == "todo_linked" {
			return "working", "Final check running on todo_hidden99"
		}
		return "", ""
	}
	sent := NewAgentSends([]string{"Agent  sent   line with spaces"}, true)
	got := BuildDraftContext(eng, snap, tasks, enrich, "Alex", "English", "", loc, now, false, true, sent)
	if got == nil {
		t.Fatal("expected non-nil draft context")
	}
	if enrichCalls != 1 {
		t.Errorf("enrichOpenTask called %d times, want 1 (only selected open task)", enrichCalls)
	}
	if got.Now != "2026-11-25 11:21 (Wed)" {
		t.Errorf("Now = %q, want %q", got.Now, "2026-11-25 11:21 (Wed)")
	}
	if got.ReplyTarget != "Jordan: What are you working on for search-index?" {
		t.Errorf("ReplyTarget = %q", got.ReplyTarget)
	}
	if !strings.Contains(got.PersonInfo, "Manager for search-index") || !strings.Contains(got.PersonInfo, "(P0 · manager / weekly)") {
		t.Errorf("PersonInfo = %q", got.PersonInfo)
	}
	if len(got.Projects) != 1 || got.Projects[0].Name != "search-index" {
		t.Fatalf("Projects = %+v, want only active non-merged search-index", got.Projects)
	}
	if len(got.Tasks) != 2 || got.Tasks[0].State != "working" || !strings.Contains(got.Tasks[0].Detail, "Final check running") {
		t.Fatalf("Tasks = %+v, want linked working task + recent done task", got.Tasks)
	}
	if len(got.OwnerStyle) != 2 {
		t.Fatalf("OwnerStyle = %v, want 2 pure owner samples", got.OwnerStyle)
	}
	if !strings.Contains(got.ExtraHistory, "Jordan, sent the search-index PR") {
		t.Errorf("ExtraHistory missing earlier same-chat message: %q", got.ExtraHistory)
	}

	// Verify zero leakage across all fields.
	rendered := prompts.RenderInboxDraftInput(prompts.InboxDraftInput{
		Language:   "English",
		Item:       prompts.InboxItem{Language: "English", Kind: "dm", Context: snap.contextText},
		Background: got,
	})
	for _, forbidden := range []string{
		"PRIVATE_DM_SECRET_NEVER_LEAK",
		"OTHER_CHAT_SUMMARY_SECRET",
		"OTHER_CHAT_MSG_SECRET",
		"MERGED_PROJECT_SHOULD_NOT_APPEAR",
		"Personal search-index reminder",
		"Concern about search-index peer",
		"Old search-index task",
		"Agent sent line with spaces",
		"I am an AI assistant",
		"[image]",
		"plan_secret1",
		"todo_e899f5a0014b9f86",
		"todo_hidden99",
		"ix_55",
		"leak_me_1234",
		"/home/dev/repo",
		"~/.persona/hub.json",
		"kb_search",
	} {
		if strings.Contains(rendered, forbidden) {
			t.Errorf("rendered draft context leaked %q:\n%s", forbidden, rendered)
		}
	}

	// 4. includeOwnerStyle=false omits OwnerStyle cleanly.
	noStyle := BuildDraftContext(eng, snap, tasks, nil, "Alex", "English", "", loc, now, false, false, sent)
	if noStyle == nil || len(noStyle.OwnerStyle) != 0 {
		t.Fatalf("includeOwnerStyle=false should omit OwnerStyle, got %+v", noStyle)
	}
}

func TestBuildDraftContextExplicitUnknownChatIDDoesNotFallbackToSameNameChat(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	oldChat := &kb.Chat{ID: kb.ChatID("chatconn", "chat_old"), Source: "chatconn", SourceID: "chat_old", Kind: "group", Name: "Design", LastAt: now}
	_ = store.PutChat(oldChat)
	_ = store.PutSummary(kb.KindChat, oldChat.ID, "SECRET_OLD_DESIGN_GROUP")
	_ = store.AppendMessages(oldChat, []kb.Line{{At: now.Add(-time.Hour), Sender: "我", Text: "OLD_DESIGN_STYLE"}})

	// New group has explicit chatID not in KB yet; must NOT fall back to oldChat by name.
	snap := NewItemSnapshot(
		"chatconn:item_new", "chatconn", "group", "Design", "Sam", "Hello",
		"[10:00] Sam: Hello", kb.ChatID("chatconn", "chat_brand_new"), "", "", "", now,
	)
	got := BuildDraftContext(eng, snap, nil, nil, "Alex", "English", "", time.UTC, now, false, true, AgentSends{})
	if got == nil {
		t.Fatal("expected ReplyTarget to remain populated")
	}
	if got.ChatSummary != "" || got.ExtraHistory != "" || len(got.OwnerStyle) != 0 {
		t.Fatalf("unknown explicit chatID pulled in unrelated same-name chat: %+v", got)
	}
}

func TestBuildDraftContextAmbiguousSenderAndIgnoredPerson(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	p1 := kb.PersonID("chatconn", "u1")
	p2 := kb.PersonID("chatconn", "u2")
	pIgn := kb.PersonID("chatconn", "u_ign")
	_ = store.PutPerson(&kb.Person{ID: p1, Source: "chatconn", SourceID: "u1", Name: "Alex", Note: "Team A"})
	_ = store.PutPerson(&kb.Person{ID: p2, Source: "chatconn", SourceID: "u2", Name: "Alex", Note: "Team B"})
	_ = store.PutPerson(&kb.Person{ID: pIgn, Source: "chatconn", SourceID: "u_ign", Name: "Bot", Status: "ignored", Note: "Ignored", Projects: []string{"secret-proj"}})
	_ = store.PutProject(&kb.Project{Slug: "secret-proj", Name: "Secret", Status: "active", OneLine: "Should not load", Updated: now})

	chatID := kb.ChatID("chatconn", "grp1")
	_ = store.PutChat(&kb.Chat{ID: chatID, Source: "chatconn", SourceID: "grp1", Kind: "group", Name: "Sync", People: []string{p1, p2}})

	// Ambiguous display name without PersonID -> PersonInfo must be empty.
	snapAmb := NewItemSnapshot("chatconn:1", "chatconn", "group", "Sync", "Alex", "Ping", "Alex: Ping", chatID, "", "", "", now)
	if got := BuildDraftContext(eng, snapAmb, nil, nil, "Owner", "English", "", time.UTC, now, false, false, AgentSends{}); got == nil || got.PersonInfo != "" {
		t.Fatalf("ambiguous sender name resolved unexpectedly: %+v", got)
	}

	// Ignored person via explicit PersonID -> neither PersonInfo nor person.Projects may load.
	snapIgn := NewItemSnapshot("chatconn:2", "chatconn", "dm", "Bot", "Bot", "Alert", "Bot: Alert", "", pIgn, "", "", now)
	gotIgn := BuildDraftContext(eng, snapIgn, nil, nil, "Owner", "English", "", time.UTC, now, false, false, AgentSends{})
	if gotIgn == nil || gotIgn.PersonInfo != "" || len(gotIgn.Projects) != 0 {
		t.Fatalf("ignored person leaked info or projects: %+v", gotIgn)
	}
}

func TestBuildDraftContextMixedScriptWordBoundariesAndMultilingualEdgeCases(t *testing.T) {
	// Verify script-transition tokenization and ASCII word-boundary matching.
	tokens := extractQueryTokens("hi ray有推荐的skill吗")
	hasRay, hasSkill := false, false
	for _, tok := range tokens {
		if tok == "ray" {
			hasRay = true
		}
		if tok == "skill" {
			hasSkill = true
		}
	}
	if !hasRay || !hasSkill {
		t.Fatalf("extractQueryTokens failed on mixed CJK+ASCII: %v", tokens)
	}
	if containsTerm("array tray email accepted", "ray") || containsTerm("email", "ai") || containsTerm("accepted", "cp") {
		t.Fatal("containsTerm violated ASCII word boundary")
	}
	if !containsTerm("剩余长尾仓库计划使用ray", "ray") || !containsTerm("rollout-v2", "rollout") {
		t.Fatal("containsTerm missed valid boundary match")
	}

	// Nil KB, nil location, empty messages, missing sender, zero time -> returns nil cleanly.
	minimal := NewItemSnapshot("mail:1", "mail", "mail", "", "", "", "", "", "", "", "", time.Time{})
	if got := BuildDraftContext(nil, minimal, nil, nil, "", "", "", nil, time.Time{}, false, true, AgentSends{}); got != nil {
		t.Fatalf("expected nil for empty minimal item, got %+v", got)
	}

	// Strict rune budget truncation in clipLines (including multibyte runes).
	longText := strings.Repeat("第一行很长的测试内容\n", 40)
	for _, limit := range []int{0, 1, 2, 10, 25, 100} {
		clipped := clipLines(longText, limit)
		if rc := utf8.RuneCountInString(clipped); rc > limit {
			t.Errorf("clipLines(limit=%d) returned %d runes: %q", limit, rc, clipped)
		}
	}

	// Non-ASCII malformed day heading must not panic or produce invalid UTF-8 in ExtraHistory.
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	chatID := kb.ChatID("chatconn", "ja_chat")
	chat := &kb.Chat{ID: chatID, Source: "chatconn", SourceID: "ja_chat", Kind: "dm", Name: "Kenji", LastAt: now}
	_ = store.PutChat(chat)
	_ = store.AppendMessages(chat, []kb.Line{
		{At: now.Add(-24 * time.Hour), Sender: "Kenji", Text: "環境構築の手順を更新しました"},
		{At: now.Add(-23 * time.Hour), Sender: "Alex", Text: "AIアシスタントです。本人が確認してから返信します"},
	})
	snapJA := NewItemSnapshot("chatconn:ja1", "chatconn", "dm", "Kenji", "Kenji", "環境構築 の確認です", "[10:00] Kenji: 環境構築 の確認です", chatID, "", "", "", now)
	gotJA := BuildDraftContext(eng, snapJA, nil, nil, "Alex", "日本語", "", time.FixedZone("JST", 9*3600), now, false, true, AgentSends{})
	if gotJA == nil {
		t.Fatal("expected Japanese draft context")
	}
	if gotJA.Now != "2026-11-25 19:00 (水)" {
		t.Errorf("Japanese Now = %q, want %q", gotJA.Now, "2026-11-25 19:00 (水)")
	}
	if !strings.Contains(gotJA.ExtraHistory, "環境構築の手順を更新しました") {
		t.Errorf("Japanese ExtraHistory missing matched earlier message: %q", gotJA.ExtraHistory)
	}
	if strings.Contains(gotJA.ExtraHistory, "AIアシスタント") {
		t.Errorf("Japanese AI self-intro leaked into ExtraHistory: %q", gotJA.ExtraHistory)
	}
	if !utf8.ValidString(gotJA.ExtraHistory) {
		t.Errorf("ExtraHistory is not valid UTF-8: %q", gotJA.ExtraHistory)
	}
}

func TestBuildDraftContextConcurrentRaceSafety(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: store}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	chatID := kb.ChatID("chatconn", "race_chat")
	chat := &kb.Chat{ID: chatID, Source: "chatconn", SourceID: "race_chat", Kind: "dm", Name: "Sam", Projects: []string{"proj-race"}, LastAt: now}
	_ = store.PutChat(chat)
	_ = store.PutProject(&kb.Project{Slug: "proj-race", Name: "proj-race", Status: "active", OneLine: "Concurrency test", Updated: now})
	_ = store.AppendMessages(chat, []kb.Line{
		{At: now.Add(-2 * time.Hour), Sender: "me", Text: "On it, checking proj-race"},
	})
	snap := NewItemSnapshot("chatconn:r1", "chatconn", "dm", "Sam", "Sam", "proj-race status?", "Sam: proj-race status?", chatID, "", "", "", now)
	tasks := []TaskInput{NewTaskInput("todo_r1", "Run proj-race checks", "", "ok", "proj-race", true, false, false, time.Time{}, now)}
	sent := NewAgentSends([]string{"Automated reply"}, true)

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, lang := range []string{"", "English", "日本語"} {
				bg := BuildDraftContext(eng, snap, tasks, nil, "Alex", lang, "", time.UTC, now, false, true, sent)
				if bg == nil || len(bg.Projects) != 1 || len(bg.Tasks) != 1 {
					t.Errorf("unexpected concurrent result for lang=%q: %+v", lang, bg)
				}
			}
		}()
	}
	wg.Wait()
}
