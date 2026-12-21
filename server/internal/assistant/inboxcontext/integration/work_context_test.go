package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workContextHub struct {
	draftServiceHub
	mu        sync.Mutex
	cfgErr    error
	sendCalls int
}

func (h *workContextHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		h.mu.Lock()
		err := h.cfgErr
		cfg := h.cfg
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(cfg)
		return raw, nil
	}
	if strings.Contains(call.Method, "reply") || strings.Contains(call.Method, "send") {
		h.mu.Lock()
		h.sendCalls++
		h.mu.Unlock()
	}
	return h.draftServiceHub.AppCall(ctx, call)
}

func newWorkContextHarness(t *testing.T, reply string, cfg w.InboxConfig) (*assistant.Service, *draftServiceMemStore, *workContextHub, *capturedDraftLLM) {
	t.Helper()
	capLLM := &capturedDraftLLM{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int    `json:"max_tokens"`
			System    string `json:"system"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		capLLM.mu.Lock()
		capLLM.calls++
		capLLM.maxTokens = req.MaxTokens
		capLLM.system = req.System
		if len(req.Messages) > 0 {
			capLLM.user = req.Messages[0].Content
		}
		capLLM.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	st := newDraftServiceMemStore()
	hub := &workContextHub{
		draftServiceHub: draftServiceHub{
			hello: assistant.Hello{
				Owner:  "Owner",
				Locale: "en",
				KB:     &w.KBSettings{},
				Models: w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
			},
			cfg: cfg,
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	stopAssistant(t, svc)
	return svc, st, hub, capLLM
}

func callWorkContext(t *testing.T, svc *assistant.Service, method, path, body string, headers map[string]string) (int, map[string]any, string) {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	raw := rec.Body.String()
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, raw
}

func TestAIVisibleInboxListMatchesModelGate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, _, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"acme"},
			Chats:   []string{"synthetic-private"},
		},
	})

	hidden := &assistant.InboxItem{
		ID:        "acme:unsupported",
		Source:    "acme",
		Kind:      assistant.KindGroup,
		Account:   "acme",
		Title:     "SECRET-UNSUPPORTED-PROVIDER",
		Preview:   "SECRET-UNSUPPORTED-PROVIDER preview",
		Context:   "SECRET-UNSUPPORTED-PROVIDER body",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{
			Thread: "opaque",
			Tags:   []connector.Tag{{Key: connector.TagChat, Value: "synthetic-allowed"}},
		},
	}
	shown := &assistant.InboxItem{
		ID:        "lark:f1:visible",
		Source:    "lark",
		Kind:      assistant.KindDM,
		Account:   "feishu",
		Title:     "Visible DM",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Lark:      &assistant.InboxLark{FeedID: "f1"},
	}
	doneAt := now
	done := &assistant.InboxItem{
		ID:        "lark:f1:done",
		Source:    "lark",
		Kind:      assistant.KindDM,
		Account:   "feishu",
		Title:     "Done DM",
		Tier:      assistant.TierAction,
		StartedAt: now.Add(-time.Hour),
		UpdatedAt: now,
		DoneAt:    &doneAt,
		DoneBy:    "user",
		Lark:      &assistant.InboxLark{FeedID: "f1"},
		Chain: []assistant.InboxChainEntry{
			{Kind: assistant.ChainConcluded, At: now.Add(-time.Minute), Text: "first"},
			{Kind: assistant.ChainConcluded, At: now, Text: "last"},
		},
	}
	seedInboxItem(t, st, hidden)
	seedInboxItem(t, st, shown)
	seedInboxItem(t, st, done)

	fullHeaders := map[string]string{assistant.RoleHeader: "full"}
	code, all, allRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all&folded=omit&chain=last", "", fullHeaders)
	if code != http.StatusOK || !strings.Contains(allRaw, hidden.ID) || all["ai_visible"] != nil {
		t.Fatalf("owner list without ai_visible: code=%d ai_visible=%v raw=%s", code, all["ai_visible"], allRaw)
	}

	code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all&folded=omit&chain=last&ai_visible=1", "", fullHeaders)
	if code != http.StatusOK || out["ai_visible"] != true || !strings.Contains(raw, shown.ID) || !strings.Contains(raw, `"chain_count":2`) {
		t.Fatalf("ai_visible list mismatch: code=%d ai_visible=%v raw=%s", code, out["ai_visible"], raw)
	}
	if strings.Contains(raw, hidden.ID) || strings.Contains(raw, "SECRET-UNSUPPORTED-PROVIDER") {
		t.Fatalf("ai_visible list leaked unsupported-provider item: %s", raw)
	}
}

func TestExtensionInboxAlwaysEnforcesAIVisibleAndFailsClosed(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, hub, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"acme", "lark"},
			Chats:   []string{"synthetic-private"},
		},
	})

	excluded := &assistant.InboxItem{
		ID:                 "lark:priv:excluded",
		Source:             "lark",
		Kind:               assistant.KindGroup,
		Account:            "feishu",
		Title:              "SECRET-PRIVATE-CHAT",
		Tier:               assistant.TierAction,
		StartedAt:          now,
		UpdatedAt:          now,
		VisibilityExcluded: true,
		Lark:               &assistant.InboxLark{FeedID: "synthetic-private", IsGroup: true},
	}
	unsupported := &assistant.InboxItem{
		ID:        "acme:unsupported",
		Source:    "acme",
		Kind:      assistant.KindGroup,
		Account:   "acme",
		Title:     "SECRET-ACME",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: "t1"},
	}
	allowed := &assistant.InboxItem{
		ID:        "lark:pub:ok",
		Source:    "lark",
		Kind:      assistant.KindGroup,
		Account:   "feishu",
		Title:     "Allowed Group",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Lark:      &assistant.InboxLark{FeedID: "public-room", IsGroup: true},
	}
	seedInboxItem(t, st, excluded)
	seedInboxItem(t, st, unsupported)
	seedInboxItem(t, st, allowed)

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Extension tokens get ai_visible filtering unconditionally, even without ai_visible=1, with ai_visible=0, or with ?since=.
	for _, path := range []string{
		"/api/v1/inbox?sources=all",
		"/api/v1/inbox?sources=all&ai_visible=0",
		"/api/v1/inbox?sources=all&since=stale-cursor",
	} {
		code, out, raw := callWorkContext(t, svc, http.MethodGet, path, "", extHeaders)
		if code != http.StatusOK || out["ai_visible"] != true {
			t.Fatalf("%s as extension: code=%d ai_visible=%v raw=%s", path, code, out["ai_visible"], raw)
		}
		if !strings.Contains(raw, allowed.ID) || strings.Contains(raw, "SECRET-") {
			t.Fatalf("%s as extension leaked excluded items: %s", path, raw)
		}
	}

	// GET /api/v1/inbox/{id} also enforces ai_visible for extensions.
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+excluded.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRET-") {
		t.Fatalf("GET excluded item as extension: code=%d raw=%s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+unsupported.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRET-") {
		t.Fatalf("GET unsupported-provider item as extension: code=%d raw=%s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+allowed.ID, "", extHeaders); code != http.StatusOK || !strings.Contains(raw, allowed.ID) {
		t.Fatalf("GET allowed item as extension: code=%d raw=%s, want 200", code, raw)
	}

	// Config read error must fail closed (503) for extensions and explicit ai_visible=1 callers.
	hub.mu.Lock()
	hub.cfgErr = errors.New("inbox config unavailable")
	hub.mu.Unlock()

	for _, tc := range []struct {
		path    string
		headers map[string]string
	}{
		{"/api/v1/inbox?sources=all", extHeaders},
		{"/api/v1/inbox/" + allowed.ID, extHeaders},
		{"/api/v1/inbox?sources=all&ai_visible=1", map[string]string{assistant.RoleHeader: "full"}},
	} {
		code, _, raw := callWorkContext(t, svc, http.MethodGet, tc.path, "", tc.headers)
		if code != http.StatusServiceUnavailable || strings.Contains(raw, allowed.ID) || strings.Contains(raw, "SECRET-") {
			t.Fatalf("%s with unavailable config: code=%d raw=%s, want 503 fail-closed", tc.path, code, raw)
		}
	}
}

func TestInboxMentionedFieldExcludesAtAllOnlyNotices(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, _, _ := newWorkContextHarness(t, "Draft text", w.InboxConfig{})

	items := []*assistant.InboxItem{
		{
			ID: "lark:at-all-only", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Holiday notice", Tier: assistant.TierFYI, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g1", IsGroup: true, AtAll: true, MentionPosition: "12"},
		},
		{
			ID: "lark:at-all-and-me", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Review please", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g2", IsGroup: true, AtAll: true, AtMe: true, MentionPosition: "14"},
		},
		{
			ID: "lark:at-me", Source: "lark", Kind: assistant.KindMention, Account: "feishu",
			Title: "Direct ping", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Lark: &assistant.InboxLark{FeedID: "g3", IsGroup: true, AtMe: true},
		},
		{
			ID: "github:mention", Source: "github", Kind: assistant.KindMention, Account: "gh",
			Title: "PR review requested", Tier: assistant.TierAction, StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{Thread: "org/repo#42"},
		},
		{
			ID: "github:group", Source: "github", Kind: assistant.KindGroup, Account: "gh",
			Title: "Issue activity", Tier: assistant.TierFYI, StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{Thread: "org/repo#43"},
		},
	}
	for _, it := range items {
		seedInboxItem(t, st, it)
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all", "", extHeaders)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox: %d %s", code, raw)
	}
	var resp struct {
		Items []struct {
			ID        string `json:"id"`
			Mentioned bool   `json:"mentioned"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, it := range resp.Items {
		got[it.ID] = it.Mentioned
	}
	want := map[string]bool{
		"lark:at-all-only":   false,
		"lark:at-all-and-me": true,
		"lark:at-me":         true,
		"github:mention":     true,
		"github:group":       false,
	}
	for id, wantMentioned := range want {
		if got[id] != wantMentioned {
			t.Errorf("item %s mentioned = %v, want %v", id, got[id], wantMentioned)
		}
	}
}

func TestDraftPublishSuggestionCreatesConfirmCardWithoutSending(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	svc, st, hub, capLLM := newWorkContextHarness(t, "Thanks, I will review the schema freeze before 3pm.", w.InboxConfig{})

	openItem := &assistant.InboxItem{
		ID:        "example:draft-card",
		Source:    "example",
		Kind:      assistant.KindDM,
		Account:   "example",
		Title:     "Schema freeze",
		Sender:    "Alex Example",
		Preview:   "Can you review before 3pm?",
		Context:   "Alex Example: Can you review before 3pm?",
		Tier:      assistant.TierAction,
		StartedAt: now,
		UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: "example-org/example-repo#7", CanReply: true},
	}
	excludedItem := &assistant.InboxItem{
		ID:                 "example:draft-excluded",
		Source:             "example",
		Kind:               assistant.KindDM,
		Account:            "example",
		Title:              "Private thread",
		Sender:             "Private Sender",
		Tier:               assistant.TierAction,
		StartedAt:          now,
		UpdatedAt:          now,
		VisibilityExcluded: true,
		Connector:          &assistant.InboxConnector{Thread: "example-org/example-repo#8", CanReply: true},
	}
	seedInboxItem(t, st, openItem)
	seedInboxItem(t, st, excludedItem)

	storedOf := func(id string) *assistant.InboxItem {
		raw, ok, err := st.InboxItem(t.Context(), id)
		if err != nil || !ok {
			t.Fatalf("stored %s: ok=%v err=%v", id, ok, err)
		}
		var row assistant.InboxItem
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		return &row
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/draft",
		`{"instruction":"say I will review before 3pm","publish_suggestion":true}`, extHeaders)
	ver, _ := out["suggestion_version"].(float64)
	hub.mu.Lock()
	sentCalls := hub.sendCalls
	hub.mu.Unlock()
	stored := storedOf(openItem.ID)
	if code != http.StatusOK || out["text"] == "" || ver <= 0 || sentCalls != 0 ||
		stored.Suggestion == nil || stored.Suggestion.Kind != assistant.SuggestReply ||
		stored.Suggestion.Version != int(ver) || stored.Suggestion.ReplyPublicationPending ||
		stored.Suggestion.PublishedByExtension != "work-context" || stored.Suggestion.OnDemand ||
		!strings.Contains(stored.Suggestion.Text, "3pm") {
		t.Fatalf("publish draft mismatch: code=%d raw=%s sent=%d stored=%+v", code, raw, sentCalls, stored.Suggestion)
	}

	// Fallback text without instruction publishes directly without calling the model or sending.
	capLLM.mu.Lock()
	callsBefore := capLLM.calls
	capLLM.mu.Unlock()
	code2, out2, raw2 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/draft",
		`{"text":"I will review right after lunch.","publish_suggestion":true}`, extHeaders)
	capLLM.mu.Lock()
	callsAfter := capLLM.calls
	capLLM.mu.Unlock()
	ver2, _ := out2["suggestion_version"].(float64)
	stored2 := storedOf(openItem.ID)
	if code2 != http.StatusOK || callsAfter != callsBefore || ver2 <= ver || out2["text"] != "I will review right after lunch." ||
		stored2.Suggestion == nil || stored2.Suggestion.PublishedByExtension != "work-context" || stored2.Suggestion.OnDemand {
		t.Fatalf("fallback publish draft mismatch: code=%d raw=%s llmCalls=%d->%d stored=%+v", code2, raw2, callsBefore, callsAfter, stored2.Suggestion)
	}

	// An extension token must never confirm a reply suggestion card (403 with its own code/message, nothing sent).
	confirmCode, confirmOut, confirmRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+openItem.ID+"/suggestion",
		fmt.Sprintf(`{"version":%d,"action":"confirm"}`, int(ver2)), extHeaders)
	hub.mu.Lock()
	sentAfterConfirm := hub.sendCalls
	hub.mu.Unlock()
	if confirmCode != http.StatusForbidden || sentAfterConfirm != 0 ||
		confirmOut["code"] != inboxcontext.CodeExtensionConfirmForbidden {
		t.Fatalf("extension confirm suggestion: code=%d sent=%d raw=%s, want 403 %s and 0 sends",
			confirmCode, sentAfterConfirm, confirmRaw, inboxcontext.CodeExtensionConfirmForbidden)
	}

	// Visibility-excluded items must return 404 and never receive a draft or confirmation card.
	code3, _, raw3 := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+excludedItem.ID+"/draft",
		`{"instruction":"say yes","text":"Yes.","publish_suggestion":true}`, extHeaders)
	if code3 != http.StatusNotFound || storedOf(excludedItem.ID).Suggestion != nil {
		t.Fatalf("visibility-excluded item got draft/suggestion: code=%d raw=%s stored=%+v", code3, raw3, storedOf(excludedItem.ID).Suggestion)
	}
}

func TestExtensionSiblingInboxReadAndWriteRoutesEnforceAIVisible(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	doneAt := now.Add(-time.Hour)
	hiddenCfg := w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
			Chats:   []string{"chat-hidden"},
		},
	}
	svc, st, hub, _ := newWorkContextHarness(t, "ok", hiddenCfg)

	visibleOpen := &assistant.InboxItem{
		ID: "lark:vis-open", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Public Thread", Preview: "Public open", Tier: assistant.TierAction,
		StartedAt: now, UpdatedAt: now, Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true},
	}
	hiddenOpen := &assistant.InboxItem{
		ID: "lark:hid-open", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "SECRETOPEN", Preview: "SECRETOPEN preview", Tier: assistant.TierAction,
		StartedAt: now, UpdatedAt: now, Lark: &assistant.InboxLark{FeedID: "chat-hidden", IsGroup: true},
		Parent: &assistant.InboxParent{Kind: assistant.ParentInbox, ID: "lark:vis-open"},
	}
	visibleDone := &assistant.InboxItem{
		ID: "lark:vis-done", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Public Done", Preview: "Public done", Tier: assistant.TierAction,
		StartedAt: doneAt, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: "user",
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true},
	}
	hiddenDone := &assistant.InboxItem{
		ID: "lark:hid-done", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "SECRETDONE", Preview: "SECRETDONE preview", Tier: assistant.TierAction,
		StartedAt: doneAt, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: "user",
		Lark: &assistant.InboxLark{FeedID: "chat-hidden", IsGroup: true},
	}
	for _, it := range []*assistant.InboxItem{visibleOpen, hiddenOpen, visibleDone, hiddenDone} {
		seedInboxItem(t, st, it)
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Read routes filter out hidden items and return 404 on hidden tree targets.
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done?sources=all", "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRETDONE") || !strings.Contains(raw, "lark:vis-done") {
		t.Fatalf("GET /inbox/done leaked or dropped visible: %d %s", code, raw)
	}
	if code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done/days?tz=UTC&sources=all", "", extHeaders); code != http.StatusOK {
		t.Fatalf("GET /inbox/done/days: %d %s", code, raw)
	} else {
		days, _ := out["days"].([]any)
		if len(days) != 1 || days[0].(map[string]any)["count"] != float64(1) {
			t.Fatalf("GET /inbox/done/days counted hidden done item: %s", raw)
		}
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/tree/inbox/"+hiddenOpen.ID, "", extHeaders); code != http.StatusNotFound || strings.Contains(raw, "SECRETOPEN") {
		t.Fatalf("GET /inbox/tree on hidden target: %d %s, want 404", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/tree/inbox/"+visibleOpen.ID, "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRETOPEN") {
		t.Fatalf("GET /inbox/tree on visible parent leaked hidden child: %d %s", code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/groups?sources=all", "", extHeaders); code != http.StatusOK || strings.Contains(raw, "SECRET") {
		t.Fatalf("GET /inbox/groups leaked hidden item: %d %s", code, raw)
	}

	// Item-returning inbox.write routes refuse hidden items with 404 and leave them unmodified.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/done", `{"done":true}`},
		{http.MethodPut, "/api/v1/inbox/" + hiddenOpen.ID + "/folder", `{"folder":"work"}`},
		{http.MethodPut, "/api/v1/inbox/" + hiddenOpen.ID + "/parent", `null`},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/retry", ``},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/suggestion", `{"version":1,"action":"reject"}`},
		{http.MethodPost, "/api/v1/inbox/" + hiddenOpen.ID + "/doc/status", `{"ref":"r","field":"f","value":"v"}`},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusNotFound || strings.Contains(raw, "SECRETOPEN") {
			t.Errorf("%s %s on hidden item: %d %s, want 404", tc.method, tc.path, code, raw)
		}
	}
	rawHidden, ok, err := st.InboxItem(t.Context(), hiddenOpen.ID)
	if err != nil || !ok {
		t.Fatalf("load hidden item: ok=%v err=%v", ok, err)
	}
	var afterHidden assistant.InboxItem
	_ = json.Unmarshal(rawHidden, &afterHidden)
	if afterHidden.DoneAt != nil || afterHidden.Folder != "" || afterHidden.Parent == nil {
		t.Fatalf("hidden item was mutated by refused extension write: %+v", afterHidden)
	}

	// Unreadable visibility config fails closed (503) across all sibling read and write routes.
	hub.mu.Lock()
	hub.cfgErr = errors.New("config unavailable")
	hub.mu.Unlock()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/inbox/done?sources=all", ""},
		{http.MethodGet, "/api/v1/inbox/done/days?tz=UTC&sources=all", ""},
		{http.MethodGet, "/api/v1/inbox/tree/inbox/" + visibleOpen.ID, ""},
		{http.MethodGet, "/api/v1/inbox/groups?sources=all", ""},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/done", `{"done":true}`},
		{http.MethodPut, "/api/v1/inbox/" + visibleOpen.ID + "/folder", `{"folder":"work"}`},
		{http.MethodPut, "/api/v1/inbox/" + visibleOpen.ID + "/parent", `null`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/retry", ""},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/suggestion", `{"version":1,"action":"reject"}`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/doc/status", `{"ref":"r","field":"f","value":"v"}`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/reply", `{"text":"hi"}`},
		{http.MethodPost, "/api/v1/inbox/" + visibleOpen.ID + "/task-link/recheck", `{}`},
		{http.MethodPost, "/api/v1/inbox/done", `{"done":true,"items":[{"id":"` + visibleOpen.ID + `"}]}`},
		{http.MethodPost, "/api/v1/inbox/bulk", `{"action":"done","ids":["` + visibleOpen.ID + `"]}`},
		{http.MethodPost, "/api/v1/inbox/todo", `{"items":[{"id":"` + visibleOpen.ID + `"}]}`},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusServiceUnavailable || strings.Contains(raw, "SECRET") || strings.Contains(raw, "Public") {
			t.Errorf("config outage %s %s: %d %s, want 503", tc.method, tc.path, code, raw)
		}
	}
}

func TestExtensionAllInboxWriteRoutesEnforceAIVisiblePostgres(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL is not set")
	}
	own, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(drop)
	d, err := db.Open(t.Context(), own, db.ManagerSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(d.Close)
	st := repositorystore.New(d)

	now := time.Now().UTC().Truncate(time.Second)
	openCfg := w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
		},
	}
	hiddenCfg := w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark", "extconn"},
			Chats:   []string{"chat-hidden", "chat-later"},
		},
	}
	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	hub := &workContextHub{
		draftServiceHub: draftServiceHub{
			hello: assistant.Hello{Owner: "Owner", Locale: "en", KB: &w.KBSettings{}},
			cfg:   openCfg,
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	stopAssistant(t, svc)

	seedPG := func(it *assistant.InboxItem) {
		t.Helper()
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutInboxItem(t.Context(), it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
			t.Fatal(err)
		}
	}
	mkItem := func(id, feed, title string, doneAt *time.Time) *assistant.InboxItem {
		it := &assistant.InboxItem{
			ID: id, Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
			Title: title, Preview: title + " preview", Where: title + "Where", Tier: assistant.TierAction,
			StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
			Lark: &assistant.InboxLark{FeedID: feed, IsGroup: true, ReplyTo: "om_1"},
		}
		if doneAt != nil {
			cp := *doneAt
			it.DoneAt, it.DoneBy = &cp, "user"
		}
		return it
	}
	mkConn := func(id, title string) *assistant.InboxItem {
		return &assistant.InboxItem{
			ID: id, Source: "extconn", Kind: assistant.KindGroup, Account: "extconn",
			Title: title, Preview: title + " preview", Tier: assistant.TierAction,
			StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
			Connector: &assistant.InboxConnector{
				Thread: "extconn:" + id,
				Tags: []connector.Tag{
					{Key: connector.TagChat, Value: "extchat-" + id, Name: title + "ChatTag"},
					{Key: connector.TagSender, Value: "extsender-" + id, Name: title + "SenderTag"},
				},
			},
		}
	}
	doneAt := now.Add(-10 * time.Minute)
	vis := mkItem("lark:pg:vis", "chat-public", "Public Row", nil)
	vis.Account = "filter-acct"
	visMerge1 := mkItem("lark:pg:vis-merge-1", "chat-public", "Public Merge 1", nil)
	visMerge2 := mkItem("lark:pg:vis-merge-2", "chat-public", "Public Merge 2", nil)
	visMerge3 := mkItem("lark:pg:vis-merge-3", "chat-public", "Public Merge 3", nil)
	visSenderMute := mkItem("lark:pg:vis-sender-mute", "chat-pub-smute", "Public Sender Mute", nil)
	visSenderMute.Lark.SenderID, visSenderMute.Sender = "ou_cross_mute", "CrossMuteSender"
	visSenderPol := mkItem("lark:pg:vis-sender-pol", "chat-pub-spol", "Public Sender Policy", nil)
	visSenderPol.Lark.SenderID, visSenderPol.Sender = "ou_cross_pol", "CrossPolSender"
	visChatControl := mkItem("lark:pg:vis-chat-ctrl", "chat-pub-ctrl", "Public Chat Control", nil)
	isoChatControl := mkItem("lark:pg:iso-chat-ctrl", "chat-pub-ctrl", "PGSECRET_ISO_CHAT_CTRL", nil)
	isoChatControl.VisibilityExcluded = true
	svChatControlBase := mkItem("lark:pg:sv-chat-ctrl-base", "chat-pub-ctrl", "Public Chat Ctrl Merge Base", nil)
	svChatControlBase.UpdatedAt = now.Add(-10 * time.Minute)
	svChatControlHid := mkItem("lark:pg:sv-chat-ctrl-hid", "chat-later", "PGSECRET_SV_CHAT_CTRL", nil)
	visChatPolCtrl := mkItem("lark:pg:vis-chat-pol-ctrl", "chat-pub-pol-ctrl", "Public Chat Policy Control", nil)
	isoChatPolCtrl := mkItem("lark:pg:iso-chat-pol-ctrl", "chat-pub-pol-ctrl", "PGSECRET_ISO_POL_CTRL", nil)
	isoChatPolCtrl.VisibilityExcluded = true
	svChatPolCtrlBase := mkItem("lark:pg:sv-chat-pol-base", "chat-pub-pol-ctrl", "Public Chat Pol Merge Base", nil)
	svChatPolCtrlBase.UpdatedAt = now.Add(-10 * time.Minute)
	svChatPolCtrlHid := mkItem("lark:pg:sv-chat-pol-hid", "chat-later", "PGSECRET_SV_POL_CTRL", nil)
	visFolderItem := mkItem("lark:pg:vis-folder", "chat-public", "Public Folder Item", nil)
	hidDoneTarget := mkItem("lark:pg:hid-done-req", "chat-hidden", "PGSECRET_DONE", nil)
	hidBulkReopen := mkItem("lark:pg:hid-bulk-reopen", "chat-hidden", "PGSECRET_REOPEN", &doneAt)
	hidBulkFilter := mkItem("lark:pg:hid-bulk-filter", "chat-hidden", "PGSECRET_FILTER", nil)
	hidBulkFilter.Account = "filter-acct"
	hidTodo := mkItem("lark:pg:hid-todo", "chat-hidden", "PGSECRET_TODO", nil)
	hidTodoUndo := mkItem("lark:pg:hid-todo-undo", "chat-hidden", "PGSECRET_TODOUNDO", &doneAt)
	hidRecheck := mkItem("lark:pg:hid-recheck", "chat-hidden", "PGSECRET_RECHECK", nil)
	hidReply := mkItem("lark:pg:hid-reply", "chat-hidden", "PGSECRET_REPLY", nil)
	hidParent := mkItem("lark:pg:hid-parent", "chat-hidden", "PGSECRET_PARENT", nil)
	hidMuteLark := mkItem("lark:pg:hid-mute", "chat-hidden", "PGSECRET_MUTE_LARK", nil)
	hidMuteConn := mkConn("extconn:pg:hid-mute", "PGSECRET_MUTE_CONN")
	hidPolicyLark := mkItem("lark:pg:hid-policy", "chat-hidden", "PGSECRET_POLICY_LARK", nil)
	hidPolicyConn := mkConn("extconn:pg:hid-policy", "PGSECRET_POLICY_CONN")
	hidMergeConn := mkConn("extconn:pg:hid-merge", "PGSECRET_MERGE_CONN")
	hidLaterMember := mkItem("lark:pg:hid-later-member", "chat-later", "PGSECRET_LATER_MEMBER", nil)
	hidConnMember := mkConn("extconn:pg:hid-conn-member", "PGSECRET_CONN_MEMBER")
	hidCrossMute1 := mkItem("lark:pg:hid-cross-mute-1", "chat-hidden", "PGSECRET_CROSS_MUTE_1", nil)
	hidCrossMute1.Lark.SenderID, hidCrossMute1.Sender = "ou_cross_mute", "CrossMuteSender"
	hidCrossMute2 := mkItem("lark:pg:hid-cross-mute-2", "chat-hidden", "PGSECRET_CROSS_MUTE_2", nil)
	hidCrossMute2.Lark.SenderID, hidCrossMute2.Sender = "ou_cross_mute", "CrossMuteSender"
	hidCrossPol := mkItem("lark:pg:hid-cross-pol", "chat-hidden", "PGSECRET_CROSS_POL", nil)
	hidCrossPol.Lark.SenderID, hidCrossPol.Sender = "ou_cross_pol", "CrossPolSender"
	hidOwnerMuteChat := mkItem("lark:pg:hid-owner-mute-chat", "chat-hidden-omute", "PGSECRET_OWNER_MUTE_CHAT", nil)
	hidOwnerMuteChat.Where = "PGSECRET_OWNER_MUTE_WHERE"
	hidOwnerPolChat := mkItem("lark:pg:hid-owner-pol-chat", "chat-hidden-opol", "PGSECRET_OWNER_POL_CHAT", nil)
	hidOwnerPolChat.Where = "PGSECRET_OWNER_POL_WHERE"
	hidOwnerPolPeer := mkItem("lark:pg:hid-owner-pol-peer", "chat-hidden-opol", "PGSECRET_OWNER_POL_PEER", nil)
	hidOwnerPolPeer.Where = "PGSECRET_OWNER_POL_WHERE"
	hidOwnerPolReopen := mkItem("lark:pg:hid-owner-pol-reopen", "chat-hidden-opol", "PGSECRET_OWNER_POL_REOPEN", &doneAt)
	hidOwnerPolReopen.Where = "PGSECRET_OWNER_POL_WHERE"
	hidFolderItem := mkItem("lark:pg:hid-folder", "chat-hidden", "PGSECRET_FOLDER_ITEM", nil)
	for _, it := range []*assistant.InboxItem{
		vis, visMerge1, visMerge2, visMerge3, visSenderMute, visSenderPol,
		visChatControl, isoChatControl, svChatControlBase, svChatControlHid,
		visChatPolCtrl, isoChatPolCtrl, svChatPolCtrlBase, svChatPolCtrlHid, visFolderItem,
		hidDoneTarget, hidBulkReopen, hidBulkFilter, hidTodo, hidTodoUndo, hidRecheck, hidReply, hidParent,
		hidMuteLark, hidMuteConn, hidPolicyLark, hidPolicyConn, hidMergeConn, hidLaterMember, hidConnMember,
		hidCrossMute1, hidCrossMute2, hidCrossPol, hidOwnerMuteChat, hidOwnerPolChat, hidOwnerPolPeer, hidOwnerPolReopen, hidFolderItem,
	} {
		seedPG(it)
	}

	// Owner merges (a) visible + later-hidden Lark member, and (b) visible + undeclared-connector member,
	// creates owner mute/policy/folder entries on hidden chats, then enables the full visibility config.
	hiddenCfg.Visibility.Chats = append(hiddenCfg.Visibility.Chats, "chat-hidden-omute", "chat-hidden-opol")
	ownerMerge := func(a, b string) string {
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/merge",
			`{"items":[{"id":"`+a+`"},{"id":"`+b+`"}]}`, nil)
		if code != http.StatusOK {
			t.Fatalf("owner merge setup (%s, %s): %d %s", a, b, code, raw)
		}
		undo, _ := out["undo"].(map[string]any)
		svID, _ := undo["id"].(string)
		if svID == "" {
			t.Fatalf("owner merge setup missing undo id: %s", raw)
		}
		return svID
	}
	laterSurvivor := ownerMerge(visMerge1.ID, hidLaterMember.ID)
	connSurvivor := ownerMerge(visMerge2.ID, hidConnMember.ID)
	chatCtrlSurvivor := ownerMerge(svChatControlBase.ID, svChatControlHid.ID)
	chatPolSurvivor := ownerMerge(svChatPolCtrlBase.ID, svChatPolCtrlHid.ID)
	var hiddenMuteID, hiddenPolicyID string
	{
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
			`{"item_id":"`+hidOwnerMuteChat.ID+`","tag":"chat"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("owner mute setup: %d %s", code, raw)
		}
		mObj, _ := out["mute"].(map[string]any)
		hiddenMuteID, _ = mObj["id"].(string)
		code, out, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/policies",
			`{"item_id":"`+hidOwnerPolChat.ID+`","tag":"chat","tier":"fyi"}`, nil)
		if code != http.StatusOK {
			t.Fatalf("owner policy setup: %d %s", code, raw)
		}
		pObj, _ := out["policy"].(map[string]any)
		hiddenPolicyID, _ = pObj["id"].(string)
		if code, _, raw = callWorkContext(t, svc, http.MethodPut, "/api/v1/inbox/"+hidFolderItem.ID+"/folder", `{"folder":"PGSECRET_FOLDER"}`, nil); code != http.StatusOK {
			t.Fatalf("owner hidden folder setup: %d %s", code, raw)
		}
		if code, _, raw = callWorkContext(t, svc, http.MethodPut, "/api/v1/inbox/"+visFolderItem.ID+"/folder", `{"folder":"public-folder"}`, nil); code != http.StatusOK {
			t.Fatalf("owner visible folder setup: %d %s", code, raw)
		}
		// Open rows of the soon-hidden chats that the owner's own mute and policy cover but have not applied to: the
		// muted row reopened, and a row done when the policy came that is reopened with its old tier. An extension's
		// request must not apply the owner's rules to them: its immediate apply only reaches rows visible to AI.
		for _, id := range []string{hidOwnerMuteChat.ID, hidOwnerPolReopen.ID} {
			if code, _, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+id+"/done", `{"done":false}`, nil); code != http.StatusOK {
				t.Fatalf("owner reopen setup %s: %d %s", id, code, raw)
			}
		}
	}
	hub.mu.Lock()
	hub.cfg = hiddenCfg
	hub.mu.Unlock()

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Bulk routes put hidden IDs in skipped("missing") in request order without mutating or leaking them.
	const ghostID = "lark:pg:nonexistent"
	{
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/done",
			`{"done":true,"items":[{"id":"`+hidDoneTarget.ID+`"},{"id":"`+ghostID+`"}]}`, extHeaders)
		if code != http.StatusOK || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("bulk done order leaked or bad status: %d %s", code, raw)
		}
		skipped, _ := out["skipped"].([]any)
		if len(skipped) != 2 {
			t.Fatalf("bulk done order skipped = %s, want 2 entries", raw)
		}
		s0, _ := skipped[0].(map[string]any)
		s1, _ := skipped[1].(map[string]any)
		if s0["id"] != hidDoneTarget.ID || s0["reason"] != "missing" || s1["id"] != ghostID || s1["reason"] != "missing" {
			t.Fatalf("bulk done order skipped = [%v, %v], want request order [%s, %s]", s0, s1, hidDoneTarget.ID, ghostID)
		}
	}
	for _, tc := range []struct {
		name, path, body, hiddenID string
	}{
		{"bulk reopen", "/api/v1/inbox/bulk", `{"action":"reopen","ids":["` + hidBulkReopen.ID + `"]}`, hidBulkReopen.ID},
		{"bulk todo", "/api/v1/inbox/todo", `{"items":[{"id":"` + hidTodo.ID + `"}]}`, hidTodo.ID},
		{"bulk todo undo", "/api/v1/inbox/todo/undo", `{"items":[{"id":"` + hidTodoUndo.ID + `","todo_id":"todo_x"}]}`, hidTodoUndo.ID},
	} {
		code, out, raw := callWorkContext(t, svc, http.MethodPost, tc.path, tc.body, extHeaders)
		if code != http.StatusOK || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("%s leaked or bad status: %d %s", tc.name, code, raw)
		}
		changed, _ := out["changed"].([]any)
		skipped, _ := out["skipped"].([]any)
		if len(changed) != 0 || len(skipped) != 1 {
			t.Fatalf("%s unexpected changed/skipped: %s", tc.name, raw)
		}
		sk, _ := skipped[0].(map[string]any)
		if sk["id"] != tc.hiddenID || sk["reason"] != "missing" {
			t.Fatalf("%s skipped entry = %v, want id=%s reason=missing", tc.name, sk, tc.hiddenID)
		}
	}

	// Filter-mode bulk dismiss omits hidden items completely while filing visible ones.
	asOf := now.Add(time.Minute).Format(time.RFC3339Nano)
	fCode, _, fRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/bulk",
		`{"action":"dismiss","filter":{"sources":"all","account":"filter-acct"},"as_of":"`+asOf+`"}`, extHeaders)
	if fCode != http.StatusOK || strings.Contains(fRaw, "PGSECRET") || strings.Contains(fRaw, hidBulkFilter.ID) || !strings.Contains(fRaw, vis.ID) {
		t.Fatalf("bulk dismiss by filter leaked hidden or missed visible: %d %s", fCode, fRaw)
	}

	// Single-item routes, hidden parent, POST /mutes, POST /policies, and POST /merge/undo return 404.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/inbox/" + hidRecheck.ID + "/task-link/recheck", `{}`},
		{http.MethodPost, "/api/v1/inbox/" + hidReply.ID + "/reply", `{"text":"should not send"}`},
		{http.MethodPut, "/api/v1/inbox/" + vis.ID + "/parent", `{"kind":"inbox","id":"` + hidParent.ID + `"}`},
		{http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"` + hidMuteLark.ID + `","tag":"chat"}`},
		{http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"` + hidMuteConn.ID + `","tag":"chat"}`},
		{http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"` + hidConnMember.ID + `","tag":"chat"}`},
		{http.MethodPost, "/api/v1/inbox/policies", `{"item_id":"` + hidPolicyLark.ID + `","tag":"chat","tier":"noise"}`},
		{http.MethodPost, "/api/v1/inbox/policies", `{"item_id":"` + hidPolicyConn.ID + `","tag":"chat","tier":"noise"}`},
		{http.MethodPost, "/api/v1/inbox/policies", `{"item_id":"` + hidConnMember.ID + `","tag":"chat","tier":"noise"}`},
		{http.MethodPost, "/api/v1/inbox/merge/undo", `{"id":"` + laterSurvivor + `"}`},
		{http.MethodPost, "/api/v1/inbox/merge/undo", `{"id":"` + connSurvivor + `"}`},
		{http.MethodPatch, "/api/v1/inbox/policies/" + hiddenPolicyID, `{"tier":"noise"}`},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusNotFound || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("%s %s = %d %s, want 404 without secret", tc.method, tc.path, code, raw)
		}
	}

	// Cross-chat rule keys (sender) from a visible item are refused (403 extension_rule_forbidden) while a
	// visibility boundary applies to the source; chat-scoped rules on visible chats succeed and count only visible rows:
	// not the isolated row and merge survivor in the same chat, and not the reopened hidden rows the owner's mute and
	// policy cover (settled/applied would be 2 if the request applied every rule to every row).
	for _, tc := range []struct{ name, path, body string }{
		{"sender mute", "/api/v1/inbox/mutes", `{"item_id":"` + visSenderMute.ID + `","tag":"sender"}`},
		{"sender policy", "/api/v1/inbox/policies", `{"item_id":"` + visSenderPol.ID + `","tag":"sender","tier":"noise"}`},
	} {
		code, out, raw := callWorkContext(t, svc, http.MethodPost, tc.path, tc.body, extHeaders)
		if code != http.StatusForbidden || out["code"] != inboxcontext.CodeExtensionRuleForbidden || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("ext %s = %d %s, want 403 %s", tc.name, code, raw, inboxcontext.CodeExtensionRuleForbidden)
		}
	}
	{
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
			`{"item_id":"`+visChatControl.ID+`","tag":"chat"}`, extHeaders)
		if code != http.StatusOK || out["settled"] != float64(1) {
			t.Fatalf("ext visible chat mute = %d %s, want 200 settled=1", code, raw)
		}
		code, out, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/policies",
			`{"item_id":"`+visChatPolCtrl.ID+`","tag":"chat","tier":"noise"}`, extHeaders)
		if code != http.StatusOK || out["applied"] != float64(1) {
			t.Fatalf("ext visible chat policy = %d %s, want 200 applied=1", code, raw)
		}
	}

	// GET /mutes, GET /policies, GET /folders omit hidden chat rules/folders for extensions while showing visible ones;
	// DELETE on hidden owner rules is a silent no-op (matching nonexistent rule IDs).
	for _, tc := range []struct{ path, wantSub string }{
		{"/api/v1/inbox/mutes", "chat-pub-ctrl"},
		{"/api/v1/inbox/policies", "chat-pub-pol-ctrl"},
		{"/api/v1/inbox/folders?sources=all", "public-folder"},
	} {
		code, _, raw := callWorkContext(t, svc, http.MethodGet, tc.path, "", extHeaders)
		if code != http.StatusOK || strings.Contains(raw, "PGSECRET") || !strings.Contains(raw, tc.wantSub) {
			t.Fatalf("ext GET %s = %d %s, want 200 with %q and no PGSECRET", tc.path, code, raw, tc.wantSub)
		}
	}
	for _, delPath := range []string{"/api/v1/inbox/mutes/" + hiddenMuteID, "/api/v1/inbox/policies/" + hiddenPolicyID} {
		if code, _, raw := callWorkContext(t, svc, http.MethodDelete, delPath, "", extHeaders); code != http.StatusOK || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("ext DELETE %s = %d %s, want 200 ok without secret", delPath, code, raw)
		}
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/mutes", "", nil); code != http.StatusOK || !strings.Contains(raw, hiddenMuteID) {
		t.Fatalf("owner hidden mute %s was deleted by extension: %d %s", hiddenMuteID, code, raw)
	}
	if code, _, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/policies", "", nil); code != http.StatusOK || !strings.Contains(raw, hiddenPolicyID) {
		t.Fatalf("owner hidden policy %s was deleted by extension: %d %s", hiddenPolicyID, code, raw)
	}

	// POST /merge treats hidden Lark and undeclared-connector targets as missing (409 when <2 visible remain).
	ghostMergeCode, _, ghostMergeRaw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/merge",
		`{"items":[{"id":"`+visMerge3.ID+`"},{"id":"`+ghostID+`"}]}`, extHeaders)
	for _, hid := range []string{hidParent.ID, hidMergeConn.ID} {
		code, _, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/merge",
			`{"items":[{"id":"`+visMerge3.ID+`"},{"id":"`+hid+`"}]}`, extHeaders)
		if code != http.StatusConflict || code != ghostMergeCode || raw != ghostMergeRaw || strings.Contains(raw, "PGSECRET") {
			t.Fatalf("POST /merge with hidden %s = %d %s, want parity with nonexistent %d %s",
				hid, code, raw, ghostMergeCode, ghostMergeRaw)
		}
	}

	hub.mu.Lock()
	sends := hub.sendCalls
	hub.mu.Unlock()
	if sends != 0 {
		t.Fatalf("hidden /reply sent %d messages, want 0", sends)
	}

	// Verify none of the hidden items were mutated (read back as owner), and merged survivors stay merged.
	for _, tc := range []struct {
		id       string
		wantDone bool
	}{
		{hidDoneTarget.ID, false},
		{hidBulkReopen.ID, true},
		{hidBulkFilter.ID, false},
		{hidTodo.ID, false},
		{hidTodoUndo.ID, true},
		{hidRecheck.ID, false},
		{hidReply.ID, false},
		{hidMuteLark.ID, false},
		{hidMuteConn.ID, false},
		{hidPolicyLark.ID, false},
		{hidPolicyConn.ID, false},
		{hidMergeConn.ID, false},
		{hidCrossMute1.ID, false},
		{hidCrossMute2.ID, false},
		{hidCrossPol.ID, false},
		{hidOwnerPolPeer.ID, false},
		{hidOwnerMuteChat.ID, false},
		{hidOwnerPolReopen.ID, false},
		{isoChatControl.ID, false},
		{chatCtrlSurvivor, false},
		{isoChatPolCtrl.ID, false},
		{chatPolSurvivor, false},
	} {
		code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+tc.id, "", nil)
		if code != http.StatusOK {
			t.Fatalf("owner load %s: %d %s", tc.id, code, raw)
		}
		gotDone := out["done_at"] != nil && out["done_at"] != ""
		if gotDone != tc.wantDone {
			t.Fatalf("hidden item %s mutated: done_at=%v wantDone=%v raw=%s", tc.id, out["done_at"], tc.wantDone, raw)
		}
		if (tc.id == hidPolicyLark.ID || tc.id == hidPolicyConn.ID || tc.id == hidCrossPol.ID ||
			tc.id == isoChatPolCtrl.ID || tc.id == chatPolSurvivor) && out["tier"] != assistant.TierAction {
			t.Fatalf("hidden policy target %s tier mutated to %v", tc.id, out["tier"])
		}
		if tc.id == hidOwnerPolPeer.ID && out["tier"] != assistant.TierFYI {
			t.Fatalf("hidden owner-policy peer %s tier mutated to %v, want fyi", tc.id, out["tier"])
		}
		if tc.id == hidOwnerPolReopen.ID && out["tier"] != assistant.TierAction {
			t.Fatalf("an extension's request applied the owner's policy to hidden row %s: tier %v, want action", tc.id, out["tier"])
		}
		if tc.id == hidMergeConn.ID && out["merged_into"] != nil && out["merged_into"] != "" {
			t.Fatalf("hidden connector item %s was merged: %s", tc.id, raw)
		}
	}
	for _, svID := range []string{laterSurvivor, connSurvivor} {
		code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+svID, "", nil)
		if code != http.StatusOK {
			t.Fatalf("owner load survivor %s: %d %s", svID, code, raw)
		}
		mf, _ := out["merged_from"].([]any)
		if len(mf) == 0 {
			t.Fatalf("survivor %s was unmerged by extension: %s", svID, raw)
		}
	}

	// Unreadable visibility config fails closed (503) on every batch, rule, merge, and single-item write route.
	hub.mu.Lock()
	hub.cfgErr = errors.New("config unavailable")
	hub.mu.Unlock()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/inbox/done", `{"done":true,"items":[{"id":"` + vis.ID + `"}]}`},
		{http.MethodPost, "/api/v1/inbox/bulk", `{"action":"reopen","ids":["` + vis.ID + `"]}`},
		{http.MethodPost, "/api/v1/inbox/todo", `{"items":[{"id":"` + vis.ID + `"}]}`},
		{http.MethodPost, "/api/v1/inbox/todo/undo", `{"items":[{"id":"` + vis.ID + `","todo_id":"todo_x"}]}`},
		{http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"` + vis.ID + `","tag":"chat"}`},
		{http.MethodPost, "/api/v1/inbox/policies", `{"item_id":"` + vis.ID + `","tag":"chat","tier":"noise"}`},
		{http.MethodPost, "/api/v1/inbox/merge", `{"items":[{"id":"` + vis.ID + `"},{"id":"` + visMerge3.ID + `"}]}`},
		{http.MethodPost, "/api/v1/inbox/merge/undo", `{"id":"` + connSurvivor + `"}`},
		{http.MethodPost, "/api/v1/inbox/" + vis.ID + "/task-link/recheck", `{}`},
		{http.MethodPost, "/api/v1/inbox/" + vis.ID + "/reply", `{"text":"hi"}`},
		{http.MethodPut, "/api/v1/inbox/" + vis.ID + "/parent", `{"kind":"inbox","id":"` + hidParent.ID + `"}`},
		{http.MethodGet, "/api/v1/inbox/mutes", ``},
		{http.MethodGet, "/api/v1/inbox/policies", ``},
		{http.MethodGet, "/api/v1/inbox/folders?sources=all", ``},
		{http.MethodPut, "/api/v1/inbox/folders", `{"enabled":false}`},
		{http.MethodPatch, "/api/v1/inbox/policies/" + hiddenPolicyID, `{"tier":"noise"}`},
		{http.MethodDelete, "/api/v1/inbox/mutes/" + hiddenMuteID, ``},
		{http.MethodDelete, "/api/v1/inbox/policies/" + hiddenPolicyID, ``},
	} {
		code, _, raw := callWorkContext(t, svc, tc.method, tc.path, tc.body, extHeaders)
		if code != http.StatusServiceUnavailable || strings.Contains(raw, "PGSECRET") {
			t.Errorf("config outage %s %s = %d %s, want 503", tc.method, tc.path, code, raw)
		}
	}
}

// TestExtensionInboxRoutesCoverageGuard enumerates every extension-reachable /inbox route from
// server/internal/hub/testdata/route_scopes.txt so adding a new route (or opening an inbox route
// under a non-inbox scope) fails CI until its visibility guard is explicitly accounted for.
func TestExtensionInboxRoutesCoverageGuard(t *testing.T) {
	raw, err := os.ReadFile("../../../hub/testdata/route_scopes.txt")
	if err != nil {
		t.Fatalf("read route_scopes.txt: %v", err)
	}
	accounted := map[string]string{
		// Item-returning inbox.read routes (all enforce live ai_visible, 503 on config error):
		"GET /api/v1/inbox":                     "live ai_visible filter (503 on config error)",
		"GET /api/v1/inbox/done":                "live ai_visible filter (503 on config error)",
		"GET /api/v1/inbox/done/days":           "live ai_visible filter (503 on config error)",
		"GET /api/v1/inbox/groups":              "live ai_visible + provider filter (503 on config error)",
		"GET /api/v1/inbox/tree/{kind}/{id...}": "live ai_visible filter (404 hidden, 503 config error)",
		"GET /api/v1/inbox/{id}":                "live ai_visible filter (404 hidden, 503 config error)",
		// Item-bearing inbox.write routes (all enforce live ai_visible, 503 on config error):
		"POST /api/v1/inbox/refresh":                "live ai_visible filter on response (503 on config error)",
		"POST /api/v1/inbox/done":                   "ServeBulk: hidden -> skipped(missing) in request order",
		"POST /api/v1/inbox/bulk":                   "ServeBulk: hidden -> skipped(missing) / omitted in filter mode",
		"POST /api/v1/inbox/todo":                   "ServeBulk: hidden -> skipped(missing) in request order",
		"POST /api/v1/inbox/todo/undo":              "ServeBulk: hidden -> skipped(missing) in request order",
		"POST /api/v1/inbox/mutes":                  "ServeInboxItemRule: hidden item -> 404; cross-chat key -> 403; visible-only apply",
		"POST /api/v1/inbox/policies":               "ServeInboxItemRule: hidden item -> 404; cross-chat key -> 403; visible-only apply",
		"POST /api/v1/inbox/merge":                  "ServeInboxMerge: hidden item/member -> skipped(missing) / 409",
		"POST /api/v1/inbox/merge/undo":             "ServeInboxUnmerge: hidden survivor/member -> 404",
		"POST /api/v1/inbox/{id}/doc/status":        "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/done":              "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/draft":             "inboxItemUp: hidden -> 404; confirm-only card",
		"POST /api/v1/inbox/{id}/draft-agent":       "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/handoff":           "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/reply":             "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/retry":             "inboxItemUp: hidden -> 404 (503 config error)",
		"POST /api/v1/inbox/{id}/suggestion":        "inboxItemUp + extension confirm 403",
		"POST /api/v1/inbox/{id}/task-link/recheck": "inboxItemUp: hidden -> 404 (503 config error)",
		"PUT /api/v1/inbox/{id}/folder":             "inboxItemUp: hidden -> 404 (503 config error)",
		"PUT /api/v1/inbox/{id}/parent":             "ServeSetInboxParent: hidden target or parent -> 404",
		// Rule and folder routes (all enforce live ai_visible rule/folder filtering, 503 on config error):
		"GET /api/v1/inbox/folders":          "ServeInboxFolders: aggregates only ai_visible items (503 config error)",
		"GET /api/v1/inbox/mutes":            "ServeInboxRuleList: omits hidden/cross-chat/undeclared rules (503 config error)",
		"GET /api/v1/inbox/policies":         "ServeInboxRuleList: omits hidden/cross-chat/undeclared rules (503 config error)",
		"PUT /api/v1/inbox/folders":          "ServeInboxFoldersPut: fails closed on config error; returns filtered folders",
		"PATCH /api/v1/inbox/policies/{id}":  "ServeInboxPolicyPatch: hidden/cross-chat rule -> 404; visible-only apply",
		"DELETE /api/v1/inbox/mutes/{id}":    "ServeInboxRuleDelete: hidden/cross-chat rule -> no-op ok:true (503 config error)",
		"DELETE /api/v1/inbox/policies/{id}": "ServeInboxRuleDelete: hidden/cross-chat rule -> no-op ok:true (503 config error)",
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] == "-" {
			continue
		}
		isInboxScope := f[0] == "inbox.read" || f[0] == "inbox.write"
		isInboxPath := strings.Contains(f[2], "/inbox")
		if !isInboxScope && !isInboxPath {
			continue
		}
		if isInboxPath && !isInboxScope {
			t.Errorf("extension-reachable /inbox route %s %s uses non-inbox scope %q", f[1], f[2], f[0])
		}
		route := f[1] + " " + f[2]
		seen[route] = true
		if _, ok := accounted[route]; !ok {
			t.Errorf("unaccounted extension-reachable inbox route in route_scopes.txt: %s", route)
		}
	}
	for route := range accounted {
		if !seen[route] {
			t.Errorf("stale route in accounted table (not in route_scopes.txt): %s", route)
		}
	}
}

type fakeNamedExtTools struct {
	assistant.ExtensionTools
	names map[string]string
}

func (f fakeNamedExtTools) ExtensionDisplayName(id string, _ i18n.Lang) string {
	return f.names[id]
}

func newPGWorkContextHarness(t *testing.T, cfg w.InboxConfig) (*assistant.Service, *repositorystore.Store, *workContextHub, func(*assistant.InboxItem)) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL is not set")
	}
	own, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(drop)
	d, err := db.Open(t.Context(), own, db.ManagerSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(d.Close)
	st := repositorystore.New(d)

	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	hub := &workContextHub{
		draftServiceHub: draftServiceHub{
			hello: assistant.Hello{Owner: "Owner", Locale: "en", KB: &w.KBSettings{}},
			cfg:   cfg,
		},
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	stopAssistant(t, svc)

	seedPG := func(it *assistant.InboxItem) {
		t.Helper()
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutInboxItem(t.Context(), it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
			t.Fatal(err)
		}
	}
	return svc, st, hub, seedPG
}

// TestExtensionChatRulesNeverApplyToHiddenRowsPostgres verifies N5-1 against real Postgres:
// extension-created chat mutes and policies record their creator and never apply to isolated rows,
// merge survivors with hidden members, or chats later placed behind a visibility boundary when the
// owner edits unrelated rules or new messages arrive, while owner-created rules behave as on main.
func TestExtensionChatRulesNeverApplyToHiddenRowsPostgres(t *testing.T) {
	svc, _, hub, seedPG := newPGWorkContextHarness(t, w.InboxConfig{})

	now := time.Now().UTC().Truncate(time.Second)
	mkLark := func(id, feed, title string) *assistant.InboxItem {
		return &assistant.InboxItem{
			ID: id, Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
			Title: title, Where: feed, Preview: title + " preview", Tier: assistant.TierAction,
			StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
			Lark: &assistant.InboxLark{FeedID: feed, IsGroup: true, SenderID: "ou_sender"},
		}
	}

	visX := mkLark("lark:n51:vis-x", "chat-x", "Chat X Row")
	hidXReopen := mkLark("lark:n51:hidx-reopen", "chat-x", "Chat X Later Reopen")
	doneAt := now.Add(-15 * time.Minute)
	hidXReopen.DoneAt, hidXReopen.DoneBy = &doneAt, "user"

	visY := mkLark("lark:n51:vis-y", "chat-y", "Chat Y Visible")
	isoY := mkLark("lark:n51:iso-y", "chat-y", "Chat Y Isolated")
	isoY.VisibilityExcluded = true
	svYBase := mkLark("lark:n51:sv-y-base", "chat-y", "Chat Y Survivor Base")
	svYBase.UpdatedAt = now.Add(-10 * time.Minute)
	svYHid := mkLark("lark:n51:sv-y-hid", "chat-hidden", "Chat Y Hidden Member")

	visZ := mkLark("lark:n51:vis-z", "chat-z", "Chat Z Visible")
	isoZ := mkLark("lark:n51:iso-z", "chat-z", "Chat Z Isolated")
	isoZ.VisibilityExcluded = true
	svZBase := mkLark("lark:n51:sv-z-base", "chat-z", "Chat Z Survivor Base")
	svZBase.UpdatedAt = now.Add(-10 * time.Minute)
	svZHid := mkLark("lark:n51:sv-z-hid", "chat-hidden", "Chat Z Hidden Member")

	ownerOther1 := mkLark("lark:n51:owner-other-1", "chat-owner-1", "Owner Other 1")
	ownerOther2 := mkLark("lark:n51:owner-other-2", "chat-owner-2", "Owner Other 2")
	for _, it := range []*assistant.InboxItem{
		visX, hidXReopen, visY, isoY, svYBase, svYHid, visZ, isoZ, svZBase, svZHid, ownerOther1, ownerOther2,
	} {
		seedPG(it)
	}

	ownerMerge := func(a, b string) string {
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/merge",
			`{"items":[{"id":"`+a+`"},{"id":"`+b+`"}]}`, nil)
		if code != http.StatusOK {
			t.Fatalf("merge(%s,%s) = %d %s", a, b, code, raw)
		}
		undo, _ := out["undo"].(map[string]any)
		return undo["id"].(string)
	}
	svY := ownerMerge(svYBase.ID, svYHid.ID)
	svZ := ownerMerge(svZBase.ID, svZHid.ID)

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}

	// Step 1: Before any boundary is enabled, extension creates a chat mute on chat-x.
	code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
		`{"item_id":"`+visX.ID+`","tag":"chat"}`, extHeaders)
	if code != http.StatusOK || out["settled"] != float64(1) {
		t.Fatalf("ext mute chat-x before boundary = %d %s", code, raw)
	}
	if mObj, _ := out["mute"].(map[string]any); mObj["created_by_extension"] != "work-context" {
		t.Fatalf("ext mute missing created_by_extension: %s", raw)
	}

	// Step 2: Owner enables visibility boundary hiding chat-hidden and chat-x, and reopens hidXReopen.
	hub.mu.Lock()
	hub.cfg = w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
			Chats:   []string{"chat-hidden", "chat-x"},
		},
	}
	hub.mu.Unlock()
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+hidXReopen.ID+"/done", `{"done":false}`, nil); c != http.StatusOK {
		t.Fatalf("owner reopen hidXReopen = %d %s", c, r)
	}

	// Step 3: Extension creates chat mute on visible chat-y and chat policy on visible chat-z.
	code, out, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
		`{"item_id":"`+visY.ID+`","tag":"chat"}`, extHeaders)
	if code != http.StatusOK || out["settled"] != float64(1) {
		t.Fatalf("ext mute chat-y = %d %s, want settled=1", code, raw)
	}
	code, out, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/policies",
		`{"item_id":"`+visZ.ID+`","tag":"chat","tier":"noise"}`, extHeaders)
	if code != http.StatusOK || out["applied"] != float64(1) {
		t.Fatalf("ext policy chat-z = %d %s, want applied=1", code, raw)
	}
	if pObj, _ := out["policy"].(map[string]any); pObj["created_by_extension"] != "work-context" {
		t.Fatalf("ext policy missing created_by_extension: %s", raw)
	}

	// Step 4: Owner creates an unrelated mute and an unrelated policy (triggers full applyMutes/applyPolicies).
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
		`{"item_id":"`+ownerOther1.ID+`","tag":"chat"}`, nil); c != http.StatusOK {
		t.Fatalf("owner unrelated mute = %d %s", c, r)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/policies",
		`{"item_id":"`+ownerOther2.ID+`","tag":"chat","tier":"fyi"}`, nil); c != http.StatusOK {
		t.Fatalf("owner unrelated policy = %d %s", c, r)
	}

	loadOwner := func(id string) map[string]any {
		c, o, r := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+id, "", nil)
		if c != http.StatusOK {
			t.Fatalf("owner GET %s = %d %s", id, c, r)
		}
		return o
	}
	for _, id := range []string{isoY.ID, svY, hidXReopen.ID} {
		o := loadOwner(id)
		if o["done_at"] != nil && o["done_at"] != "" {
			t.Fatalf("extension mute was applied to hidden row %s during owner rule edit: %+v", id, o)
		}
	}
	for _, id := range []string{isoZ.ID, svZ} {
		o := loadOwner(id)
		if o["tier"] != assistant.TierAction {
			t.Fatalf("extension policy was applied to hidden row %s during owner rule edit: tier=%v", id, o["tier"])
		}
	}

	// Step 5: New messages arrive in hidden chat-x and visible chat-y via collection.
	newAt := now.Add(time.Minute)
	if err := svc.InboxCollected(t.Context(), w.InboxRound{
		Round: "r1",
		Sources: []w.InboxSource{{
			ID: "lark", Name: "Lark",
			Things: []connector.InboxThing{
				{
					Thread: "chat:chat-x", Kind: assistant.KindGroup, Title: "Chat X", Preview: "New hidden msg",
					Sender: "Alice", Last: "pos-x-new", At: newAt, Tier: connector.TierAction,
					Tags: []connector.Tag{{Key: connector.TagChat, Value: "chat-x", Name: "chat-x"}},
				},
				{
					Thread: "chat:chat-y", Kind: assistant.KindGroup, Title: "Chat Y", Preview: "New public msg",
					Sender: "Bob", Last: "pos-y-new", At: newAt, Tier: connector.TierAction,
					Tags: []connector.Tag{{Key: connector.TagChat, Value: "chat-y", Name: "chat-y"}},
				},
			},
		}},
	}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	assistant.WaitInbox(svc)
	// Locate both newly collected items via owner GET /api/v1/inbox?sources=all.
	listCode, listOut, listRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox?sources=all", "", nil)
	if listCode != http.StatusOK {
		t.Fatalf("owner GET /inbox after collect = %d %s", listCode, listRaw)
	}
	listItems, _ := listOut["items"].([]any)
	findByPreview := func(want string) map[string]any {
		for _, rawIt := range listItems {
			m, _ := rawIt.(map[string]any)
			if m["preview"] == want {
				return m
			}
		}
		t.Fatalf("collected item with preview %q not found in %s", want, listRaw)
		return nil
	}
	// New arrival in hidden chat-x must stay open (not muted by extension's pre-boundary mute).
	newHiddenX := findByPreview("New hidden msg")
	if newHiddenX["done_at"] != nil && newHiddenX["done_at"] != "" {
		t.Fatalf("new arrival in hidden chat-x was muted by extension rule: %+v", newHiddenX)
	}
	// New visible arrival in visible chat-y IS muted by extension's chat-y mute.
	newVisibleY := findByPreview("New public msg")
	if newVisibleY["done_at"] == nil || newVisibleY["done_at"] == "" {
		t.Fatalf("new visible arrival in visible chat-y should be muted by extension rule: %+v", newVisibleY)
	}

	// Step 6: Owner explicitly muting chat-y promotes the mute to owner-owned and files isoY and svY as on main.
	code, out, raw = callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes",
		`{"item_id":"`+visY.ID+`","tag":"chat"}`, nil)
	if code != http.StatusOK || out["settled"] != float64(2) {
		t.Fatalf("owner explicit mute on chat-y = %d %s, want settled=2 (isoY + svY)", code, raw)
	}
	for _, id := range []string{isoY.ID, svY} {
		o := loadOwner(id)
		if o["done_at"] == nil || o["done_at"] == "" {
			t.Fatalf("owner mute should have filed %s: %+v", id, o)
		}
	}
}

// TestExtensionRuleListKeepsUnboundedEmptySourceRulesPostgres verifies N5-3 against real Postgres:
// when a visibility boundary applies only to lark, rules on another source with zero items in memory
// (such as a github repo mute) stay visible and deletable by extensions.
func TestExtensionRuleListKeepsUnboundedEmptySourceRulesPostgres(t *testing.T) {
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
			Chats:   []string{"chat-hidden"},
		},
	})

	// Seed only a lark item; github has ZERO items in b.items.
	now := time.Now().UTC().Truncate(time.Second)
	seedPG(&assistant.InboxItem{
		ID: "lark:n53:pub", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Public Lark", Where: "chat-public", Preview: "hi", Tier: assistant.TierAction,
		StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true, SenderID: "ou_1"},
	})
	// Create a github repository mute with zero github items in memory.
	if _, err := svc.InboxRepoMutes(t.Context(), w.InboxRepoMutes{
		Source: "github", Set: true, Repos: []string{"example/empty-source-repo"},
	}); err != nil {
		t.Fatalf("InboxRepoMutes: %v", err)
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/mutes", "", extHeaders)
	if code != http.StatusOK || !strings.Contains(raw, "example/empty-source-repo") {
		t.Fatalf("ext GET /mutes hid unbounded empty-source repo mute: %d %s", code, raw)
	}
	mutes, _ := out["mutes"].([]any)
	var repoMuteID string
	for _, entry := range mutes {
		m, _ := entry.(map[string]any)
		if m["source"] == "github" && m["tag"] == "repo" {
			repoMuteID, _ = m["id"].(string)
		}
	}
	if repoMuteID == "" {
		t.Fatalf("missing github repo mute id in %s", raw)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodDelete, "/api/v1/inbox/mutes/"+repoMuteID, "", extHeaders); c != http.StatusOK {
		t.Fatalf("ext DELETE /mutes/%s = %d %s", repoMuteID, c, r)
	}
	if c, _, r := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/mutes", "", nil); c != http.StatusOK || strings.Contains(r, "example/empty-source-repo") {
		t.Fatalf("owner GET /mutes still has deleted github repo mute: %d %s", c, r)
	}
}

// TestOwnerAndExtensionGroupsProviderAllowlistPostgres verifies N-R6 against real Postgres:
// GET /api/v1/inbox/groups applies the visibility provider allowlist only to extension callers,
// leaving the owner's /groups response matching main even for undeclared connectors.
func TestOwnerAndExtensionGroupsProviderAllowlistPostgres(t *testing.T) {
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"extconn"},
			Chats:   []string{"extchat-other-hidden"},
		},
	})

	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"extconn:nr6:1", "extconn:nr6:2"} {
		seedPG(&assistant.InboxItem{
			ID: id, Source: "extconn", Kind: assistant.KindGroup, Account: "extconn",
			Title: "PR #42 discussion " + id, Preview: "Review https://github.com/example/repo/pull/42",
			Tier: assistant.TierAction, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
			Connector: &assistant.InboxConnector{
				Thread: "extconn:" + id,
				URL:    "https://github.com/example/repo/pull/42",
				Tags:   []connector.Tag{{Key: connector.TagChat, Value: "extchat-public", Name: "Public"}},
			},
		})
	}

	// Owner gets the group containing both undeclared-connector items (parity with main).
	ownerCode, ownerOut, ownerRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/groups?sources=all", "", nil)
	ownerGroups, _ := ownerOut["groups"].([]any)
	if ownerCode != http.StatusOK || len(ownerGroups) != 1 || !strings.Contains(ownerRaw, "extconn:nr6:1") || !strings.Contains(ownerRaw, "extconn:nr6:2") {
		t.Fatalf("owner GET /groups = %d %s, want 1 group with both items", ownerCode, ownerRaw)
	}

	// Extension is subject to the provider allowlist and must not see the undeclared-connector group.
	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	extCode, extOut, extRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/groups?sources=all", "", extHeaders)
	extGroups, _ := extOut["groups"].([]any)
	if extCode != http.StatusOK || len(extGroups) != 0 || strings.Contains(extRaw, "extconn:nr6:") {
		t.Fatalf("ext GET /groups = %d %s, want 0 groups (undeclared connector filtered)", extCode, extRaw)
	}
}

// TestExtensionDoneHistorySignalsTruncationPostgres verifies N-R7 against real Postgres:
// GET /api/v1/inbox/done and GET /api/v1/inbox/done/days return truncated=true (and omit next)
// when an extension's visibility-filtered scan hits VisibleDoneMaxPages before exhausting history,
// while owner requests omit truncated.
func TestExtensionDoneHistorySignalsTruncationPostgres(t *testing.T) {
	origMax := inboxcontext.VisibleDoneMaxPages
	inboxcontext.VisibleDoneMaxPages = 1
	t.Cleanup(func() { inboxcontext.VisibleDoneMaxPages = origMax })

	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{
			Sources: []string{"lark"},
			Chats:   []string{"chat-hidden"},
		},
	})

	base := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	// Seed 1 visible done item + 205 hidden done items (exceeds both the 50-row /done page floor and 200-row /done/days batch size).
	visDoneAt := base.Add(time.Minute)
	visItem := &assistant.InboxItem{
		ID: "lark:nr7:vis", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Visible Done", Preview: "done", Tier: assistant.TierFYI,
		StartedAt: base, UpdatedAt: visDoneAt, DoneAt: &visDoneAt, DoneBy: "user",
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true},
	}
	seedPG(visItem)
	for i := range 205 {
		at := base.Add(-time.Duration(i+1) * time.Second)
		id := fmt.Sprintf("lark:nr7:hid-%03d", i)
		seedPG(&assistant.InboxItem{
			ID: id, Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
			Title: "NR7SECRET", Preview: "NR7SECRET", Tier: assistant.TierFYI,
			StartedAt: at.Add(-time.Minute), UpdatedAt: at, DoneAt: &at, DoneBy: "user",
			Lark: &assistant.InboxLark{FeedID: "chat-hidden", IsGroup: true},
		})
	}

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	// Extension /done hits the 1-page scan cap -> truncated=true, no next cursor, no hidden leak.
	doneCode, doneOut, doneRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done?limit=5", "", extHeaders)
	if doneCode != http.StatusOK || doneOut["truncated"] != true || doneOut["next"] != nil ||
		strings.Contains(doneRaw, "NR7SECRET") || !strings.Contains(doneRaw, visItem.ID) {
		t.Fatalf("ext GET /done = %d %s, want truncated=true without next or secret", doneCode, doneRaw)
	}
	// Extension /done/days hits the 1-page (200-row) scan cap -> truncated=true.
	daysCode, daysOut, daysRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done/days?tz=UTC", "", extHeaders)
	if daysCode != http.StatusOK || daysOut["truncated"] != true {
		t.Fatalf("ext GET /done/days = %d %s, want truncated=true", daysCode, daysRaw)
	}

	// Owner requests omit truncated completely.
	oDoneCode, oDoneOut, oDoneRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done?limit=5", "", nil)
	if oDoneCode != http.StatusOK || oDoneOut["truncated"] != nil || oDoneOut["next"] == nil {
		t.Fatalf("owner GET /done = %d %s, want next present and truncated omitted", oDoneCode, oDoneRaw)
	}
	oDaysCode, oDaysOut, oDaysRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/done/days?tz=UTC", "", nil)
	if oDaysCode != http.StatusOK || oDaysOut["truncated"] != nil {
		t.Fatalf("owner GET /done/days = %d %s, want truncated omitted", oDaysCode, oDaysRaw)
	}
}

// TestExtensionPublishedDraftAttributesExtensionOnOwnerViewPostgres verifies N-R4 against real Postgres:
// a reply suggestion card published by an extension exposes published_by_extension and
// published_by_extension_name on the owner-side payload and labels the handling chain entry with the
// extension instead of the assistant.
func TestExtensionPublishedDraftAttributesExtensionOnOwnerViewPostgres(t *testing.T) {
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{})
	svc.SetExtensions(fakeNamedExtTools{names: map[string]string{"work-context": "Work Context Helper"}})

	now := time.Now().UTC().Truncate(time.Second)
	item := &assistant.InboxItem{
		ID: "lark:nr4:pub", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Design Sync", Preview: "Can you review today?", Context: "Alex: Can you review today?",
		Tier: assistant.TierAction, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute),
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true, SenderID: "ou_alex"},
	}
	seedPG(item)

	extHeaders := map[string]string{
		assistant.RoleHeader:      "extension",
		assistant.ExtensionHeader: "work-context",
	}
	code, _, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+item.ID+"/draft",
		`{"text":"I will review this afternoon.","publish_suggestion":true}`, extHeaders)
	if code != http.StatusOK {
		t.Fatalf("ext publish draft = %d %s", code, raw)
	}

	// Owner reads the item back and sees extension provenance on both the suggestion and handling chain.
	oCode, oOut, oRaw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+item.ID, "", nil)
	if oCode != http.StatusOK {
		t.Fatalf("owner GET item = %d %s", oCode, oRaw)
	}
	sug, _ := oOut["suggestion"].(map[string]any)
	if sug["published_by_extension"] != "work-context" || sug["published_by_extension_name"] != "Work Context Helper" {
		t.Fatalf("owner suggestion provenance = %+v, want id=work-context name=Work Context Helper", sug)
	}
	chain, _ := oOut["chain"].([]any)
	foundExtChain := false
	for _, entry := range chain {
		e, _ := entry.(map[string]any)
		txt, _ := e["text"].(string)
		if txt == i18n.T(i18n.En, "assistant-inbox_chain.suggested_reply") || txt == i18n.T(i18n.ZhHans, "assistant-inbox_chain.suggested_reply") {
			t.Fatalf("extension-published reply card was labelled as assistant in chain: %s", oRaw)
		}
		if strings.Contains(txt, "Work Context Helper") {
			foundExtChain = true
		}
	}
	if !foundExtChain {
		t.Fatalf("owner chain missing extension attribution: %s", oRaw)
	}
}
