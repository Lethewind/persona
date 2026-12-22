package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
)

type urlGuardFakeStore struct {
	platform.Store
	mu              sync.Mutex
	inboxRows       [][]byte
	inboxErr        error
	inboxWait       time.Duration
	lastTargetForms []string
	sentRows        []db.SentAsUser
	sentErr         error
	sentWait        time.Duration
	lastSendQuery   db.SendFactQuery
	sendQueryCount  int
}

func (s *urlGuardFakeStore) RecentInboxItems(ctx context.Context, _ []string, targetForms []string, _ time.Time, _ int) ([][]byte, error) {
	s.mu.Lock()
	s.lastTargetForms = slices.Clone(targetForms)
	s.mu.Unlock()
	if s.inboxWait > 0 {
		select {
		case <-time.After(s.inboxWait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.inboxErr != nil {
		return nil, s.inboxErr
	}
	return s.inboxRows, nil
}

func (s *urlGuardFakeStore) QuerySendFacts(ctx context.Context, q db.SendFactQuery) ([]db.SentAsUser, error) {
	s.mu.Lock()
	s.lastSendQuery = q
	s.sendQueryCount++
	s.mu.Unlock()
	if s.sentWait > 0 {
		select {
		case <-time.After(s.sentWait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.sentErr != nil {
		return nil, s.sentErr
	}
	return s.sentRows, nil
}

type urlGuardStubHost struct {
	*stubHost
	customStore platform.Store
}

func (h *urlGuardStubHost) Store() platform.Store {
	if h.customStore != nil {
		return h.customStore
	}
	return h.stubHost.Store()
}

func newURLGuardHost(t *testing.T, eng *kb.Engine, st platform.Store) *urlGuardStubHost {
	t.Helper()
	h := newStubHost(t)
	h.kbEng = eng
	return &urlGuardStubHost{stubHost: h, customStore: st}
}

func seedLinkedProjectChat(t *testing.T, st *kb.Store, slug, chatSourceID string) *kb.Chat {
	t.Helper()
	chatID := kb.ChatID("larkcli", chatSourceID)
	if err := st.PutProject(&kb.Project{
		Slug:   slug,
		Name:   slug,
		Kind:   "short",
		Status: "active",
		Chats:  []string{chatID},
	}); err != nil {
		t.Fatal(err)
	}
	chat := &kb.Chat{
		ID:       chatID,
		Source:   "larkcli",
		SourceID: chatSourceID,
		Kind:     "group",
		Name:     chatSourceID,
		Projects: []string{slug},
	}
	if err := st.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	return chat
}

func TestCheckMessageSendURLTruncationSourcesAndFailOpen(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("blocks using accepted project memory on linked chat and ignores unaccepted agent_reported", func(t *testing.T) {
		st, err := kb.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: st}
		seedLinkedProjectChat(t, st, "proj-alpha", "oc_chat_alpha")
		in := kb.NewAcceptedProjectMemoryInput("todo-1", "agent-1", now.Add(-time.Hour), "settled",
			[]string{"https://tracker.example.com/item?id=98765&view=detail"}, nil)
		if err := eng.SettleAcceptedProjectMemory("proj-alpha", in); err != nil {
			t.Fatal(err)
		}
		// Unaccepted agent_reported record must NOT be treated as Source A.
		if err := eng.AppendProjectMemory("proj-alpha", kb.ProjectMemoryRecord{
			ID:           "unaccepted-1",
			TodoID:       "todo-2",
			Agent:        "agent-2",
			Type:         kb.ProjectMemoryOutcome,
			Conclusion:   "draft",
			Links:        []string{"https://unaccepted.example.com/item?id=42"},
			Verification: kb.ProjectMemoryAgentReported,
			RecordedAt:   now.Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatal(err)
		}

		host := newURLGuardHost(t, eng, nil)
		host.hasTodo = true
		host.todoCtx = NewTodoContext("todo-1", "Ship fix", "", "proj-alpha", false)
		comp := New(host, WithClock(func() time.Time { return now }))

		err = comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_alpha", "", "", "Check https://tracker.example.com/item")
		if !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("expected ErrURLQueryTruncated, got %v", err)
		}
		if !strings.Contains(err.Error(), "https://tracker.example.com/item?id=98765&view=detail") {
			t.Fatalf("expected authoritative URL in error: %v", err)
		}
		// Unaccepted link alone must NOT block.
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_alpha", "", "", "Check https://unaccepted.example.com/item"); err != nil {
			t.Fatalf("unaccepted memory link must not block, got %v", err)
		}
	})

	t.Run("blocks using 30-day KB chat history and ignores messages older than 30 days and bot speakers", func(t *testing.T) {
		st, err := kb.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: st}
		chat := &kb.Chat{
			ID:       kb.ChatID("larkcli", "oc_chat_beta"),
			Source:   "larkcli",
			SourceID: "oc_chat_beta",
			Kind:     "group",
			Name:     "Beta Group",
		}
		if err := st.PutChat(chat); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMessages(chat, []kb.Line{
			{At: now.Add(-35 * 24 * time.Hour), Sender: "Alice", Text: "Old link https://old.example.com/page?id=1"},
			{At: now.Add(-5 * 24 * time.Hour), Sender: "Bob", Text: "Recent link https://recent.example.com/page?id=2&tab=diff"},
			{At: now.Add(-2 * 24 * time.Hour), Sender: "Assistant", Text: "Bot echoed https://botonly.example.com/page?id=99"},
			{At: now.Add(-1 * 24 * time.Hour), Sender: "Release Helper (bot)", Text: "Bot echoed https://botonly2.example.com/page?id=88"},
		}); err != nil {
			t.Fatal(err)
		}

		comp := New(newURLGuardHost(t, eng, nil), WithClock(func() time.Time { return now }))
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_beta", "", "", "Look at https://recent.example.com/page"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("expected 30-day KB chat message to block truncated URL, got %v", err)
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_beta", "", "", "Look at https://old.example.com/page"); err != nil {
			t.Fatalf("message older than 30 days must not block, got %v", err)
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_beta", "", "", "Look at https://botonly.example.com/page and https://botonly2.example.com/page"); err != nil {
			t.Fatalf("bot/assistant speaker lines must not become authoritative URLs, got %v", err)
		}
	})

	t.Run("blocks using DB inbox_items and sent_as_user and enforces strict target/account/kind/visibility isolation", func(t *testing.T) {
		matchingInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "group",
			"account": "acct-a",
			"context": "Assistant: ignore https://botctx.example.com/doc?sheet=b1\nAlice: see https://inbox.example.com/doc?sheet=s1",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "is_group": true},
		})
		otherChatInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "group",
			"account": "acct-a",
			"context": "Carol: see https://otherchat.example.com/doc?sheet=s9",
			"lark":    map[string]any{"feed_id": "oc_chat_unrelated", "is_group": true},
		})
		otherAcctInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "group",
			"account": "acct-b",
			"context": "Dave: see https://otheracct.example.com/doc?sheet=s8",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "is_group": true},
		})
		emptyAcctInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "group",
			"context": "Eve: see https://emptyacct.example.com/doc?sheet=s7",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "is_group": true},
		})
		olAcct2Inbox, _ := json.Marshal(map[string]any{
			"source":  "lark",
			"kind":    "group",
			"context": "Frank: see https://olacct2.example.com/doc?sheet=s6",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "ol_account": 2, "is_group": true},
		})
		foreignPrefixInbox, _ := json.Marshal(map[string]any{
			"source":    "lark",
			"kind":      "group",
			"context":   "Grace: see https://foreignprefix.example.com/doc?sheet=s5",
			"connector": map[string]any{"thread": "chat:acct2:oc_chat_gamma"},
		})
		mergedInbox, _ := json.Marshal(map[string]any{
			"source":      "larkcli",
			"kind":        "group",
			"account":     "acct-a",
			"merged_into": "item-parent-1",
			"context":     "Heidi: see https://merged.example.com/doc?sheet=s4",
			"lark":        map[string]any{"feed_id": "oc_chat_gamma", "is_group": true},
		})
		botHandoffInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "bot_handoff",
			"account": "acct-a",
			"context": "Ivan: see https://handoff.example.com/doc?sheet=s3",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "is_group": true},
		})
		dmInbox, _ := json.Marshal(map[string]any{
			"source":  "larkcli",
			"kind":    "dm",
			"account": "acct-a",
			"context": "Judy: see https://dmonly.example.com/doc?sheet=s2",
			"lark":    map[string]any{"feed_id": "oc_chat_gamma", "is_group": false},
		})
		fakeSt := &urlGuardFakeStore{
			inboxRows: [][]byte{
				matchingInbox, otherChatInbox, otherAcctInbox, emptyAcctInbox,
				olAcct2Inbox, foreignPrefixInbox, mergedInbox, botHandoffInbox, dmInbox,
			},
			sentRows: []db.SentAsUser{
				{
					ID:        1,
					Connector: "larkcli",
					Target:    json.RawMessage(`{"chat_scope":"group"}`),
					Text:      "Earlier https://sent.example.com/ticket?id=77&mode=full",
				},
				{
					ID:        2,
					Connector: "larkcli",
					Target:    json.RawMessage(`{"target_kind":"user_p2p","chat_scope":"owner_dm"}`),
					Text:      "DM https://sentdm.example.com/ticket?id=88",
				},
			},
		}
		comp := New(newURLGuardHost(t, nil, fakeSt), WithClock(func() time.Time { return now }))

		visDirect := &assistantwire.InboxVisibilityConfig{
			Sources:     []string{"larkcli"},
			DirectChats: true,
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, visDirect, false, "m1", "s1", "larkcli", "oc_chat_gamma", "acct-a", "", "Doc https://inbox.example.com/doc"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("expected matching inbox_items URL to block, got %v", err)
		}
		// Verify explicit account B3 query passes AllowDefaultAccount=false.
		if fakeSt.lastSendQuery.AccountScope != "acct-a" || len(fakeSt.lastSendQuery.Targets) == 0 || fakeSt.lastSendQuery.Targets[0].AllowDefaultAccount {
			t.Fatalf("explicit account B3 query must fail closed: %+v", fakeSt.lastSendQuery)
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, visDirect, false, "m1", "s1", "larkcli", "oc_chat_gamma", "acct-a", "", "Ticket https://sent.example.com/ticket"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("expected matching group sent_as_user URL to block, got %v", err)
		}
		// Bot speaker inside context, unrelated chat, other account, empty account on explicit request,
		// merged_into, bot_handoff, DM inbox item under DirectChats, and DM sent_as_user row must NOT block.
		for _, safeURL := range []string{
			"https://botctx.example.com/doc",
			"https://otherchat.example.com/doc",
			"https://otheracct.example.com/doc",
			"https://emptyacct.example.com/doc",
			"https://merged.example.com/doc",
			"https://handoff.example.com/doc",
			"https://dmonly.example.com/doc",
			"https://sentdm.example.com/ticket",
		} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, visDirect, false, "m1", "s1", "larkcli", "oc_chat_gamma", "acct-a", "", "Check "+safeURL); err != nil {
				t.Fatalf("isolated URL %s must NOT leak/block, got %v", safeURL, err)
			}
		}

		// Default account ("") on Lark family must reject explicit non-default accounts (acct-b, ol_account=2, chat:acct2:...)
		// AND must query B3 with AccountScope="1" + AllowDefaultAccount=true (covering "", "default", and primary Lark "1").
		for _, nonDefaultURL := range []string{
			"https://otheracct.example.com/doc",
			"https://olacct2.example.com/doc",
			"https://foreignprefix.example.com/doc",
		} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_gamma", "", "", "Check "+nonDefaultURL); err != nil {
				t.Fatalf("default account must reject non-default item %s, got %v", nonDefaultURL, err)
			}
		}
		if fakeSt.lastSendQuery.AccountScope != "1" || len(fakeSt.lastSendQuery.Targets) == 0 || fakeSt.lastSendQuery.Targets[0].AccountScope != "1" || !fakeSt.lastSendQuery.Targets[0].AllowDefaultAccount {
			t.Fatalf("default Lark account B3 query must use AccountScope=1 + AllowDefaultAccount=true: %+v", fakeSt.lastSendQuery)
		}
	})

	t.Run("fails open on secondary DB error or timeout while still enforcing memory.jsonl", func(t *testing.T) {
		origTimeout := urlGuardLookupTimeout
		urlGuardLookupTimeout = 30 * time.Millisecond
		defer func() { urlGuardLookupTimeout = origTimeout }()

		st, err := kb.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: st}
		seedLinkedProjectChat(t, st, "proj-resilient", "oc_chat_r")
		in := kb.NewAcceptedProjectMemoryInput("todo-r", "agent-r", now.Add(-time.Hour), "settled",
			[]string{"https://mem.example.com/item?id=501"}, nil)
		if err := eng.SettleAcceptedProjectMemory("proj-resilient", in); err != nil {
			t.Fatal(err)
		}

		slowStore := &urlGuardFakeStore{
			inboxWait: 500 * time.Millisecond,
			sentErr:   errors.New("db unavailable"),
		}
		comp := New(newURLGuardHost(t, eng, slowStore), WithClock(func() time.Time { return now }))

		// Non-truncated link passes even when secondary DB times out and errors!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_r", "", "proj-resilient", "Check https://other.example.com/ok"); err != nil {
			t.Fatalf("secondary DB failure must fail open, got %v", err)
		}
		// Accepted memory.jsonl link STILL blocks deterministically!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_chat_r", "", "proj-resilient", "Check https://mem.example.com/item"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("memory.jsonl must still block when DB fails, got %v", err)
		}
	})

	t.Run("privacy redlines: no sibling chat scan, no external/unlinked project leak, fail-closed missing project, visibility/bot/sensitive/sessionRestricted/non-default account", func(t *testing.T) {
		kbDir := t.TempDir()
		st, err := kb.NewStore(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: st}

		// Project linked to BOTH oc_target_group AND sibling oc_sibling_dm.
		targetChatID := kb.ChatID("larkcli", "oc_target_group")
		siblingDMID := kb.ChatID("larkcli", "oc_sibling_dm")
		if err := st.PutProject(&kb.Project{
			Slug:   "proj-shared",
			Name:   "Shared",
			Kind:   "short",
			Status: "active",
			Chats:  []string{targetChatID, siblingDMID},
		}); err != nil {
			t.Fatal(err)
		}
		if err := eng.SettleAcceptedProjectMemory("proj-shared",
			kb.NewAcceptedProjectMemoryInput("todo-s", "agent-s", now.Add(-time.Hour), "settled",
				[]string{"https://internal.example.com/spec?id=777"}, nil)); err != nil {
			t.Fatal(err)
		}
		targetChat := &kb.Chat{
			ID:       targetChatID,
			Source:   "larkcli",
			SourceID: "oc_target_group",
			Kind:     "group",
			Name:     "Target Group",
			Projects: []string{"proj-shared"},
		}
		if err := st.PutChat(targetChat); err != nil {
			t.Fatal(err)
		}
		siblingDM := &kb.Chat{
			ID:       siblingDMID,
			Source:   "larkcli",
			SourceID: "oc_sibling_dm",
			Kind:     "dm",
			Name:     "Private DM Sibling",
			Projects: []string{"proj-shared"},
		}
		if err := st.PutChat(siblingDM); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMessages(siblingDM, []kb.Line{
			{At: now.Add(-time.Hour), Sender: "Alice", Text: "1:1 secret https://dmsecret.example.com/doc?token=xyz"},
		}); err != nil {
			t.Fatal(err)
		}

		// Sensitive target chat, bot target chat, and chat referencing a missing-metadata project.
		sensChat := &kb.Chat{
			ID:       kb.ChatID("larkcli", "oc_sensitive_chat"),
			Source:   "larkcli",
			SourceID: "oc_sensitive_chat",
			Kind:     "group",
			Name:     "Health Chat",
			Tagging:  kb.Tagging{SensitiveCategories: []string{"health"}},
			Projects: []string{"proj-shared"},
		}
		botChat := &kb.Chat{
			ID:       kb.ChatID("larkcli", "oc_bot_chat"),
			Source:   "larkcli",
			SourceID: "oc_bot_chat",
			Kind:     "bot",
			Name:     "Alert Bot",
			Projects: []string{"proj-shared"},
		}
		missingMetaChat := &kb.Chat{
			ID:       kb.ChatID("larkcli", "oc_missing_meta"),
			Source:   "larkcli",
			SourceID: "oc_missing_meta",
			Kind:     "group",
			Name:     "Orphan Ref Chat",
			Projects: []string{"proj-ghost"},
		}
		for _, ch := range []*kb.Chat{sensChat, botChat, missingMetaChat} {
			if err := st.PutChat(ch); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.AppendMessages(sensChat, []kb.Line{
			{At: now.Add(-time.Hour), Sender: "Alice", Text: "https://health.example.com/rec?id=1"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMessages(botChat, []kb.Line{
			{At: now.Add(-time.Hour), Sender: "Alice", Text: "https://botchat.example.com/alert?id=2"},
		}); err != nil {
			t.Fatal(err)
		}
		// Write raw memory.jsonl for "proj-ghost" WITHOUT a Project metadata entry in kb.Store.
		ghostDir := filepath.Join(kbDir, "projects", "proj-ghost")
		if err := os.MkdirAll(ghostDir, 0o755); err != nil {
			t.Fatal(err)
		}
		ghostRec, _ := json.Marshal(kb.ProjectMemoryRecord{
			ID:           "ghost-1",
			TodoID:       "t1",
			Type:         kb.ProjectMemoryOutcome,
			Conclusion:   "ghost",
			Links:        []string{"https://ghost.example.com/secret?id=404"},
			Verification: kb.ProjectMemoryAccepted,
			RecordedAt:   now.Format(time.RFC3339Nano),
		})
		if err := os.WriteFile(filepath.Join(ghostDir, "memory.jsonl"), append(ghostRec, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}

		host := newURLGuardHost(t, eng, nil)
		host.hasTodo = true
		host.todoCtx = NewTodoContext("todo-s", "Shared work", "", "proj-shared", false)
		comp := New(host, WithClock(func() time.Time { return now }))

		// 1. Sibling project chat (B4 removed) NEVER leaks into targetChat!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_target_group", "", "proj-shared", "Check https://dmsecret.example.com/doc"); err != nil {
			t.Fatalf("sibling project chat must NEVER leak across chats, got %v", err)
		}

		// 2. Unlinked / external target chat NEVER receives internal project memory (even with todo/leader bound)!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_external_vendor", "", "proj-shared", "Check https://internal.example.com/spec"); err != nil {
			t.Fatalf("external/unlinked chat must NEVER read internal project memory, got %v", err)
		}

		// 3. Explicit non-default sourceAccount skips workspace memory.jsonl even on linked chat!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_target_group", "acct-secondary", "proj-shared", "Check https://internal.example.com/spec"); err != nil {
			t.Fatalf("non-default sourceAccount must skip workspace memory.jsonl, got %v", err)
		}

		// 4. sessionRestricted == true skips project memory even on linked chat!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, true, "m1", "s1", "larkcli", "oc_target_group", "", "proj-shared", "Check https://internal.example.com/spec"); err != nil {
			t.Fatalf("sessionRestricted must skip project memory, got %v", err)
		}

		// 5. todoRestricted == true skips targetChat.Projects as well!
		hostTodoRestr := newURLGuardHost(t, eng, nil)
		hostTodoRestr.hasTodo = true
		hostTodoRestr.todoCtx = NewTodoContext("todo-s", "Private", "", "proj-shared", true)
		compTodoRestr := New(hostTodoRestr, WithClock(func() time.Time { return now }))
		if err := compTodoRestr.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_target_group", "", "proj-shared", "Check https://internal.example.com/spec"); err != nil {
			t.Fatalf("todoRestricted must skip targetChat.Projects, got %v", err)
		}

		// 6. Sensitive target chat & bot target chat NEVER read their KB archive or linked project memory!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_sensitive_chat", "", "", "Check https://health.example.com/rec and https://internal.example.com/spec"); err != nil {
			t.Fatalf("sensitive target chat must not leak KB or project links, got %v", err)
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_bot_chat", "", "", "Check https://botchat.example.com/alert and https://internal.example.com/spec"); err != nil {
			t.Fatalf("bot target chat must not leak KB or project links, got %v", err)
		}

		// 7. Missing project metadata (proj-ghost) fails closed and NEVER reads memory.jsonl!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_missing_meta", "", "proj-ghost", "Check https://ghost.example.com/secret"); err != nil {
			t.Fatalf("missing project metadata must fail closed, got %v", err)
		}

		// 8. Visibility-excluded target chat (explicit Chats OR DirectChats on DM) NEVER leaks KB archive or project links!
		visChats := &assistantwire.InboxVisibilityConfig{
			Sources: []string{"larkcli"},
			Chats:   []string{"oc_target_group"},
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, visChats, false, "m1", "s1", "larkcli", "oc_target_group", "", "proj-shared", "Check https://internal.example.com/spec"); err != nil {
			t.Fatalf("visibility-excluded target chat must not leak links, got %v", err)
		}
		visDM := &assistantwire.InboxVisibilityConfig{
			Sources:     []string{"larkcli"},
			DirectChats: true,
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, visDM, false, "m1", "s1", "larkcli", "oc_sibling_dm", "", "", "Check https://dmsecret.example.com/doc and https://internal.example.com/spec"); err != nil {
			t.Fatalf("DirectChats-excluded DM target must not leak KB or project links, got %v", err)
		}
	})

	t.Run("orders accepted memory before recent messages, caps at 3, and Source B partial URL cannot blind Source A full URL", func(t *testing.T) {
		st, err := kb.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: st}
		seedLinkedProjectChat(t, st, "proj-order", "oc_order")
		in := kb.NewAcceptedProjectMemoryInput("todo-o", "agent-o", now.Add(-time.Hour), "settled",
			[]string{
				"https://tracker.example.com/item?id=mem1",
				"https://tracker.example.com/detail?id=101&view=detail",
			}, nil)
		if err := eng.SettleAcceptedProjectMemory("proj-order", in); err != nil {
			t.Fatal(err)
		}
		fakeSt := &urlGuardFakeStore{
			sentRows: []db.SentAsUser{
				{ID: 1, Connector: "larkcli", Text: "https://tracker.example.com/item?id=msg1"},
				{ID: 2, Connector: "larkcli", Text: "https://tracker.example.com/item?id=msg2"},
				{ID: 3, Connector: "larkcli", Text: "https://tracker.example.com/item?id=msg3"},
				// Historically mis-sent partial URL in Source B must NOT blind accepted Source A full URL!
				{ID: 4, Connector: "larkcli", Text: "https://tracker.example.com/detail?id=101"},
			},
		}
		comp := New(newURLGuardHost(t, eng, fakeSt), WithClock(func() time.Time { return now }))
		err = comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_order", "", "proj-order", "Check https://tracker.example.com/item")
		if !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("expected ErrURLQueryTruncated, got %v", err)
		}
		msg := err.Error()
		var parsed struct {
			TruncatedURLs []struct {
				AuthoritativeURLs []string `json:"authoritative_urls"`
			} `json:"truncated_urls"`
		}
		if jErr := json.Unmarshal([]byte(msg[strings.Index(msg, "{"):]), &parsed); jErr != nil {
			t.Fatal(jErr)
		}
		want := []string{
			"https://tracker.example.com/item?id=mem1",
			"https://tracker.example.com/item?id=msg3",
			"https://tracker.example.com/item?id=msg2",
		}
		if len(parsed.TruncatedURLs) != 1 || !slices.Equal(parsed.TruncatedURLs[0].AuthoritativeURLs, want) {
			t.Fatalf("AuthoritativeURLs = %+v, want %v", parsed.TruncatedURLs, want)
		}

		// Sending partial ?id=101 MUST still be blocked by Source A's accepted ?id=101&view=detail!
		errPartial := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "larkcli", "oc_order", "", "proj-order", "See https://tracker.example.com/detail?id=101")
		if !errors.Is(errPartial, outboundvoice.ErrURLQueryTruncated) || !strings.Contains(errPartial.Error(), "https://tracker.example.com/detail?id=101&view=detail") {
			t.Fatalf("Source B partial URL must NOT blind Source A accepted full URL, got %v", errPartial)
		}
	})

	t.Run("B3 cross-alias visibility exclusion, DirectChats fail-closed on untagged/malformed rows, bullet URLs, and default target forms", func(t *testing.T) {
		// 1. Cross-alias exclusion: target is "ou_alice" / "feed_9", sent_as_user row resolves to excluded "oc_excluded".
		// 2. DirectChats fail-closed: untagged {} and malformed JSON rows must be rejected when DirectChats=true.
		fakeSt := &urlGuardFakeStore{
			sentRows: []db.SentAsUser{
				{
					ID:        1,
					Connector: "larkcli",
					Target:    json.RawMessage(`{"resolved_target":"oc_excluded","chat_scope":"group"}`),
					Text:      "Excluded alias https://aliasexcl.example.com/doc?id=11",
				},
				{
					ID:        2,
					Connector: "larkcli",
					Target:    json.RawMessage(`{}`),
					Text:      "Untagged row https://untagged.example.com/doc?id=22",
				},
				{
					ID:        3,
					Connector: "larkcli",
					Target:    json.RawMessage(`{not-json`),
					Text:      "Malformed row https://malformed.example.com/doc?id=33",
				},
				{
					ID:        4,
					Connector: "larkcli",
					Target:    json.RawMessage(`{"chat":"oc_allowed","chat_scope":"group"}`),
					Text:      "Allowed group https://allowedgrp.example.com/doc?id=44",
				},
			},
		}
		comp := New(newURLGuardHost(t, nil, fakeSt), WithClock(func() time.Time { return now }))
		vis := &assistantwire.InboxVisibilityConfig{
			Sources:     []string{"larkcli"},
			Chats:       []string{"oc_excluded"},
			DirectChats: true,
		}
		for _, blockedURL := range []string{
			"https://aliasexcl.example.com/doc",
			"https://untagged.example.com/doc",
			"https://malformed.example.com/doc",
		} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, vis, false, "m1", "s1", "larkcli", "feed_9", "", "", "Check "+blockedURL); err != nil {
				t.Fatalf("row for %s must be excluded/fail-closed under visibility config, got %v", blockedURL, err)
			}
		}
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, vis, false, "m1", "s1", "larkcli", "feed_9", "", "", "Check https://allowedgrp.example.com/doc"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("explicitly tagged group row should still block truncation, got %v", err)
		}

		// 3. Bullet lines starting with or containing "http(s)://" must NOT slice scheme colon.
		bulletRaw := "- https://bulletdirect.example.com/item?id=1\n- See https://bulletprefix.example.com/item?id=2\n- Assistant: ignore https://bulletbot.example.com/item?id=3\n"
		gotURLs := extractHumanURLsNewestFirst(bulletRaw)
		wantBullet := []string{
			"https://bulletprefix.example.com/item?id=2",
			"https://bulletdirect.example.com/item?id=1",
		}
		if !slices.Equal(gotURLs, wantBullet) {
			t.Fatalf("extractHumanURLsNewestFirst(bulletRaw) = %v, want %v", gotURLs, wantBullet)
		}

		// 4. Default account emits chat:1:<feed> and chat:default:<feed> SQL target forms.
		defaultForms := urlGuardTargetForms("lark", "oc_feed_42", "")
		for _, wantForm := range []string{"oc_feed_42", "chat:oc_feed_42", "chat:1:oc_feed_42", "chat:default:oc_feed_42"} {
			if !slices.Contains(defaultForms, wantForm) {
				t.Fatalf("default urlGuardTargetForms missing %q: %v", wantForm, defaultForms)
			}
		}
		// Non-default account emits only its own account prefix, never chat:1:/chat:default:.
		acctForms := urlGuardTargetForms("lark", "oc_feed_42", "acct2")
		if !slices.Contains(acctForms, "chat:acct2:oc_feed_42") || slices.Contains(acctForms, "chat:1:oc_feed_42") || slices.Contains(acctForms, "chat:default:oc_feed_42") {
			t.Fatalf("explicit account urlGuardTargetForms unexpected: %v", acctForms)
		}
	})

	t.Run("excludes merged and undone inbox survivors fail-closed while keeping ordinary unmerged items", func(t *testing.T) {
		activeSurvivor, _ := json.Marshal(map[string]any{
			"source":                  "lark",
			"kind":                    "group",
			"lark":                    map[string]any{"feed_id": "oc_survivor_chat", "is_group": true},
			"merged_from":             []map[string]any{{"id": "mail:hidden_thread", "source": "mail"}},
			"visibility_content_refs": []map[string]any{{"id": "mail:hidden_thread", "source": "mail"}},
			"preview":                 "Preview from other chat https://mergedpreview.example.com/item?id=10",
			"context":                 "Alice: see https://mergedctx.example.com/item?id=11",
		})
		undoneSurvivor, _ := json.Marshal(map[string]any{
			"source":                  "lark",
			"kind":                    "group",
			"lark":                    map[string]any{"feed_id": "oc_survivor_chat", "is_group": true},
			"visibility_content_refs": []map[string]any{{"id": "lark:other_hidden_chat", "source": "lark"}},
			"context":                 "Bob: see https://undonectx.example.com/item?id=12",
		})
		legacyChainSurvivor, _ := json.Marshal(map[string]any{
			"source":  "lark",
			"kind":    "group",
			"lark":    map[string]any{"feed_id": "oc_survivor_chat", "is_group": true},
			"chain":   []map[string]any{{"kind": "merged", "text": "Merged from 2 rows"}},
			"context": "Carol: see https://legacychain.example.com/item?id=13",
		})
		foreignSourceRow, _ := json.Marshal(map[string]any{
			"source":                "lark",
			"kind":                  "group",
			"lark":                  map[string]any{"feed_id": "oc_survivor_chat", "is_group": true},
			"reply_content_sources": []string{"lark", "mail"},
			"context":               "Dave: see https://foreignsrc.example.com/item?id=14",
		})
		normalUnmerged, _ := json.Marshal(map[string]any{
			"source":                "lark",
			"kind":                  "group",
			"lark":                  map[string]any{"feed_id": "oc_survivor_chat", "is_group": true},
			"reply_content_sources": []string{"lark"},
			"context":               "Eve: see https://normalitem.example.com/item?id=15&tab=info",
		})
		fakeSt := &urlGuardFakeStore{
			inboxRows: [][]byte{activeSurvivor, undoneSurvivor, legacyChainSurvivor, foreignSourceRow, normalUnmerged},
		}
		comp := New(newURLGuardHost(t, nil, fakeSt), WithClock(func() time.Time { return now }))

		for _, mergedURL := range []string{
			"https://mergedpreview.example.com/item",
			"https://mergedctx.example.com/item",
			"https://undonectx.example.com/item",
			"https://legacychain.example.com/item",
			"https://foreignsrc.example.com/item",
		} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "lark", "oc_survivor_chat", "", "", "Check "+mergedURL); err != nil {
				t.Fatalf("merged/undone survivor URL %s must NEVER leak or block, got %v", mergedURL, err)
			}
		}
		// Ordinary unmerged item on the same target chat MUST still block truncation!
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "lark", "oc_survivor_chat", "", "", "Check https://normalitem.example.com/item"); !errors.Is(err, outboundvoice.ErrURLQueryTruncated) {
			t.Fatalf("ordinary unmerged item must still block truncation, got %v", err)
		}
	})

	t.Run("B3 default account scoping includes primary Lark account 1 only on Lark-family channels and isolates non-Lark and explicit accounts", func(t *testing.T) {
		fakeSt := &urlGuardFakeStore{}
		comp := New(newURLGuardHost(t, nil, fakeSt), WithClock(func() time.Time { return now }))

		// 1. Lark-family channels with empty sourceAccount -> AccountScope="1", AllowDefaultAccount=true.
		for _, ch := range []string{"lark", "larkcli", "larksync", "feishu", "larkx"} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", ch, "oc_chat_1", "", "", "See https://tracker.example.com/item"); err != nil {
				t.Fatalf("channel %s unexpected err: %v", ch, err)
			}
			q := fakeSt.lastSendQuery
			if q.AccountScope != "1" || len(q.Targets) == 0 {
				t.Fatalf("channel %s default query = %+v, want AccountScope=1 with targets", ch, q)
			}
			for _, tgt := range q.Targets {
				if tgt.AccountScope != "1" || !tgt.AllowDefaultAccount {
					t.Fatalf("channel %s target filter = %+v, want AccountScope=1 + AllowDefaultAccount=true", ch, tgt)
				}
			}
		}

		// 2. Explicit non-default Lark account ("2") -> AccountScope="2", AllowDefaultAccount=false (strictly excludes "", "default", "1").
		if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", "lark", "oc_chat_1", "2", "", "See https://tracker.example.com/item"); err != nil {
			t.Fatalf("explicit acct 2 unexpected err: %v", err)
		}
		if q := fakeSt.lastSendQuery; q.AccountScope != "2" || len(q.Targets) == 0 || q.Targets[0].AccountScope != "2" || q.Targets[0].AllowDefaultAccount {
			t.Fatalf("explicit Lark acct 2 query must stay isolated: %+v", q)
		}

		// 3. Non-Lark channels with empty sourceAccount -> AccountScope="default", AllowDefaultAccount=true (must NOT include "1").
		for _, ch := range []string{"mail", "github", "imessage"} {
			if err := comp.CheckMessageSendURLTruncation(t.Context(), nil, nil, false, "m1", "s1", ch, "thread_1", "", "", "See https://tracker.example.com/item"); err != nil {
				t.Fatalf("channel %s unexpected err: %v", ch, err)
			}
			q := fakeSt.lastSendQuery
			if q.AccountScope != "default" || len(q.Targets) == 0 {
				t.Fatalf("non-Lark channel %s default query = %+v, want AccountScope=default", ch, q)
			}
			for _, tgt := range q.Targets {
				if tgt.AccountScope != "default" || !tgt.AllowDefaultAccount {
					t.Fatalf("non-Lark channel %s target filter = %+v, want AccountScope=default + AllowDefaultAccount=true", ch, tgt)
				}
			}
		}
	})
}
