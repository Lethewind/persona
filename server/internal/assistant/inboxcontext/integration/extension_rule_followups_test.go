package integration_test

// Follow-ups to the extension Inbox rule isolation (#35052): the rule snapshot after a restart, who sees a rule's
// creator, the done-history truncation flag on an exact last page and the extension name's length. Real Postgres via
// PERSONA_TEST_DATABASE_URL; no fixed waits.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

// gateProbeStore is the Postgres store with the external Inbox worker's first decision about an event reported on
// first: "noise" when the gate completes it unrouted, "routed" when it goes on to read the routing configuration.
type gateProbeStore struct {
	*repositorystore.Store
	once  sync.Once
	first chan string
}

func (s *gateProbeStore) tell(v string) { s.once.Do(func() { s.first <- v }) }

func (s *gateProbeStore) ExternalRoutingConfiguration(ctx context.Context, path []w.ExternalRef) (w.ExternalRoutingConfiguration, error) {
	s.tell("routed")
	return s.Store.ExternalRoutingConfiguration(ctx, path)
}

func (s *gateProbeStore) SaveExternalInboxProgress(ctx context.Context, key string, when time.Time, plan *w.ExternalInboxPlan, complete bool) error {
	if complete && plan == nil {
		s.tell("noise")
	} else {
		s.tell("progress")
	}
	return s.Store.SaveExternalInboxProgress(ctx, key, when, plan, complete)
}

// testDeadline is the test's own deadline less a margin, so a wait that never ends fails the test with a message.
func testDeadline(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	if d, ok := t.Deadline(); ok {
		return context.WithDeadline(t.Context(), d.Add(-30*time.Second))
	}
	return context.WithCancel(t.Context())
}

var followupExt = map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-a"}

// TestRestartedExternalGateJudgesExtensionMuteOnVisibleRowPostgres: after a restart (a fresh Inbox book on the same
// database, no rule written since) an extension's mute on a visible chat still makes the external Inbox gate judge
// the chat's open row noise. Before, the extension rule snapshot was empty until the first rule write or collection
// round, so the gate skipped the extension's mute and routed the event. The second case loads the restarted Inbox
// while the configuration cannot be read, so the snapshot taken then fails closed: the gate judges by the
// configuration its sweep reads itself, not by that snapshot.
func TestRestartedExternalGateJudgesExtensionMuteOnVisibleRowPostgres(t *testing.T) {
	for _, tc := range []struct {
		name         string
		loadInOutage bool
	}{{"restart", false}, {"restart during a configuration outage", true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := w.InboxConfig{Visibility: &w.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"chat-hidden"}}}
			svc, st, hub, seedPG := newPGWorkContextHarness(t, cfg)
			now := time.Now().UTC().Truncate(time.Second)
			path := []w.ExternalRef{{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "chat-n1"}}}
			vis := &assistant.InboxItem{
				ID: "lark:n1:vis", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
				Title: "N1 visible", Where: "N1 chat", Preview: "N1 visible preview", Tier: assistant.TierAction,
				StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "om_n1",
				Lark:         &assistant.InboxLark{FeedID: "chat-n1", IsGroup: true, SenderID: "ou_n1"},
				ExternalPath: path,
			}
			seedPG(vis)
			code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"`+vis.ID+`","tag":"chat"}`, followupExt)
			if code != http.StatusOK || out["settled"] != float64(1) {
				t.Fatalf("ext mute chat-n1 = %d %s, want settled=1", code, raw)
			}
			if code, _, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+vis.ID+"/done", `{"done":false}`, nil); code != http.StatusOK {
				t.Fatalf("owner reopen = %d %s", code, raw)
			}
			if code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+vis.ID, "", nil); code != http.StatusOK || out["done_at"] != nil {
				t.Fatalf("owner reopen left %s done: %d %s", vis.ID, code, raw)
			}
			ev := w.ExternalInboxEvent{Key: "n1-restart", Ref: path[0], EventID: "om_n1", Path: path,
				InboxID: w.ExternalInboxItemID(vis.ID), Cursor: "om_n1", Title: "N1 visible"}
			if err := st.SaveExternalInboxItems(t.Context(), nil, []w.ExternalInboxEvent{ev}, now.Add(-time.Minute)); err != nil {
				t.Fatalf("SaveExternalInboxItems: %v", err)
			}

			// The restart: a new service on the same database and hub, whose external worker sweeps at once. It keeps
			// no knowledge base: Run's loops would still be writing one in the test's temporary directory as it goes.
			probe := &gateProbeStore{Store: st, first: make(chan string, 1)}
			restarted := assistant.New(assistant.Options{
				Hub: hub, Store: func() assistant.Store { return probe }, Modules: []modapi.Module{}, Logf: func(string, ...any) {},
			})
			if tc.loadInOutage {
				hub.mu.Lock()
				hub.cfgErr = errors.New("configuration unavailable")
				hub.mu.Unlock()
				if _, err := restarted.InboxSourceMutes(t.Context(), ""); err != nil { // loads the Inbox
					t.Fatalf("load the restarted Inbox: %v", err)
				}
				hub.mu.Lock()
				hub.cfgErr = nil
				hub.mu.Unlock()
			}
			runCtx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() { defer close(stopped); restarted.Run(runCtx) }()
			defer func() { cancel(); <-stopped }()
			wait, stop := testDeadline(t)
			defer stop()
			select {
			case got := <-probe.first:
				if got != "noise" {
					t.Fatalf("restarted external gate decided %q for a row the extension muted, want noise", got)
				}
			case <-wait.Done():
				t.Fatal("the restarted external worker never decided the event")
			}
		})
	}
}

// TestRestartedInboxHonoursExtensionTwinPolicyOnVisibleRowPostgres: the snapshot extension-created rules are judged by
// is taken when the Inbox loads, not left empty until the first rule write or collection round. After a restart, an
// extension's twin "never" policy on a visible chat still keeps the owner's retry of a failed row from handing it to
// the AI twin (the retry route judges the policy without refreshing the snapshot itself).
func TestRestartedInboxHonoursExtensionTwinPolicyOnVisibleRowPostgres(t *testing.T) {
	cfg := w.InboxConfig{Agent: w.InboxAgentConfig{Enabled: true},
		Visibility: &w.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"chat-hidden"}}}
	svc, st, hub, seedPG := newPGWorkContextHarness(t, cfg)
	now := time.Now().UTC().Truncate(time.Second)
	failed := &assistant.InboxItem{
		ID: "lark:n1:failed", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "N1 failed", Where: "N1 twin chat", Preview: "N1 failed preview", Tier: assistant.TierAction,
		StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "om_n1_failed",
		Lark:     &assistant.InboxLark{FeedID: "chat-n1-twin", IsGroup: true, SenderID: "ou_n1"},
		Handling: &assistant.InboxHandling{State: assistant.HandlingFailed, Error: "timed out"},
	}
	seedPG(failed)
	if code, _, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/policies",
		`{"item_id":"`+failed.ID+`","tag":"chat","twin":"never"}`, followupExt); code != http.StatusOK {
		t.Fatalf("ext twin-never policy = %d %s", code, raw)
	}
	retry := func(svc *assistant.Service, when string) {
		t.Helper()
		code, out, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+failed.ID+"/retry", `{}`, nil)
		if code != http.StatusConflict || out["code"] != "inbox_retry_disabled" {
			t.Fatalf("owner retry %s = %d %s, want 409 inbox_retry_disabled (the extension's twin policy)", when, code, raw)
		}
	}
	retry(svc, "before the restart")
	kbDir := t.TempDir()
	if _, err := kb.NewStore(kbDir); err != nil {
		t.Fatal(err)
	}
	restarted := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return st }, KB: &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{}, Logf: func(string, ...any) {},
	})
	stopAssistant(t, restarted)
	retry(restarted, "after the restart")
}

// ruleCreators maps each rule's value to its created_by_extension ("" when absent) in a GET /mutes or /policies.
func ruleCreators(t *testing.T, svc *assistant.Service, kind string, h map[string]string) map[string]string {
	t.Helper()
	code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+kind, "", h)
	if code != http.StatusOK {
		t.Fatalf("GET %s (ext=%v) = %d %s", kind, h != nil, code, raw)
	}
	got := map[string]string{}
	list, _ := out[kind].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		value, _ := m["value"].(string)
		by, _ := m["created_by_extension"].(string)
		got[value] = by
	}
	return got
}

// TestExtensionSeesOnlyItsOwnRuleCreatorPostgres: GET /mutes and GET /policies show the owner every rule's
// created_by_extension and an extension only its own; a write's response does not name another extension either.
// It also pins the ownership docs/extensions/extensions.md states: an extension's edit makes a policy its own and
// the owner's next edit takes it back, while an extension re-muting an owner's mute leaves it the owner's.
func TestExtensionSeesOnlyItsOwnRuleCreatorPostgres(t *testing.T) {
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{})
	now := time.Now().UTC().Truncate(time.Second)
	extA, extB := followupExt, map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "ext-b"}
	item := func(chat string) *assistant.InboxItem {
		it := &assistant.InboxItem{
			ID: "lark:n4:" + chat, Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
			Title: chat, Where: chat, Preview: chat + " preview", Tier: assistant.TierAction,
			StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
			Lark: &assistant.InboxLark{FeedID: chat, IsGroup: true, SenderID: "ou_" + chat},
		}
		seedPG(it)
		return it
	}
	a, b, o, shared := item("chat-a"), item("chat-b"), item("chat-o"), item("chat-shared")
	mustOK := func(method, path, body string, h map[string]string) map[string]any {
		t.Helper()
		code, out, raw := callWorkContext(t, svc, method, path, body, h)
		if code != http.StatusOK {
			t.Fatalf("%s %s (ext=%v) = %d %s", method, path, h != nil, code, raw)
		}
		return out
	}
	for _, kind := range []string{"mutes", "policies"} {
		body := func(it *assistant.InboxItem) string {
			if kind == "policies" {
				return `{"item_id":"` + it.ID + `","tag":"chat","tier":"fyi"}`
			}
			return `{"item_id":"` + it.ID + `","tag":"chat"}`
		}
		mustOK(http.MethodPost, "/api/v1/inbox/"+kind, body(a), extA)
		mustOK(http.MethodPost, "/api/v1/inbox/"+kind, body(b), extB)
		mustOK(http.MethodPost, "/api/v1/inbox/"+kind, body(o), nil)
		want := map[string]map[string]string{
			"owner": {"chat-a": "ext-a", "chat-b": "ext-b", "chat-o": ""},
			"ext-a": {"chat-a": "ext-a", "chat-b": "", "chat-o": ""},
			"ext-b": {"chat-a": "", "chat-b": "ext-b", "chat-o": ""},
		}
		for who, h := range map[string]map[string]string{"owner": nil, "ext-a": extA, "ext-b": extB} {
			got := ruleCreators(t, svc, kind, h)
			for value, by := range want[who] {
				if got[value] != by {
					t.Fatalf("%s GET %s: %s created_by_extension = %q, want %q (all: %v)", who, kind, value, got[value], by, got)
				}
			}
		}
	}
	// ext-b muting a chat ext-a muted gets ext-a's mute back unchanged: its response must not name ext-a.
	out := mustOK(http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"`+a.ID+`","tag":"chat"}`, extB)
	if m, _ := out["mute"].(map[string]any); m["created_by_extension"] != nil {
		t.Fatalf("ext-b POST /mutes on ext-a's mute answered created_by_extension = %v, want none", m["created_by_extension"])
	}
	if got := ruleCreators(t, svc, "mutes", nil); got["chat-a"] != "ext-a" {
		t.Fatalf("ext-b's POST changed the mute's creator to %q, want ext-a", got["chat-a"])
	}

	// Ownership as documented. A mute: the owner's stays the owner's when an extension mutes the same chat.
	mustOK(http.MethodPost, "/api/v1/inbox/mutes", `{"item_id":"`+o.ID+`","tag":"chat"}`, extA)
	if got := ruleCreators(t, svc, "mutes", nil); got["chat-o"] != "" {
		t.Fatalf("ext-a re-muting the owner's mute made it %q's, want the owner's", got["chat-o"])
	}
	// A policy: an extension's PATCH makes it the extension's, the owner's next PATCH makes it the owner's again.
	pol := mustOK(http.MethodPost, "/api/v1/inbox/policies", `{"item_id":"`+shared.ID+`","tag":"chat","tier":"noise"}`, nil)
	p, _ := pol["policy"].(map[string]any)
	id, _ := p["id"].(string)
	if out := mustOK(http.MethodPatch, "/api/v1/inbox/policies/"+id, `{"tier":"fyi"}`, extA); out["policy"].(map[string]any)["created_by_extension"] != "ext-a" {
		t.Fatalf("ext-a PATCH answered %v, want created_by_extension ext-a", out["policy"])
	}
	if got := ruleCreators(t, svc, "policies", nil); got["chat-shared"] != "ext-a" {
		t.Fatalf("after ext-a's PATCH the owner sees creator %q, want ext-a", got["chat-shared"])
	}
	mustOK(http.MethodPatch, "/api/v1/inbox/policies/"+id, `{"tier":"noise"}`, nil)
	if got := ruleCreators(t, svc, "policies", nil); got["chat-shared"] != "" {
		t.Fatalf("after the owner's PATCH the policy is still %q's, want the owner's", got["chat-shared"])
	}
}

// TestExtensionDoneHistoryExactLastPageNotTruncatedPostgres: an extension's done-history scan that uses its whole
// page budget on pages that end exactly with the history is not truncated; one more row past them is.
func TestExtensionDoneHistoryExactLastPageNotTruncatedPostgres(t *testing.T) {
	origMax := inboxcontext.VisibleDoneMaxPages
	inboxcontext.VisibleDoneMaxPages = 1
	t.Cleanup(func() { inboxcontext.VisibleDoneMaxPages = origMax })
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{
		Visibility: &w.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"chat-hidden"}},
	})
	base := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	seeded := 0
	seed := func(n int, feed string) {
		for range n {
			at := base.Add(-time.Duration(seeded) * time.Second)
			id := fmt.Sprintf("lark:n7:%03d", seeded)
			seedPG(&assistant.InboxItem{
				ID: id, Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
				Title: "N7 " + feed, Preview: "done", Tier: assistant.TierFYI,
				StartedAt: at.Add(-time.Minute), UpdatedAt: at, DoneAt: &at, DoneBy: "user",
				Lark: &assistant.InboxLark{FeedID: feed, IsGroup: true},
			})
			seeded++
		}
	}
	get := func(path string) map[string]any {
		t.Helper()
		code, out, raw := callWorkContext(t, svc, http.MethodGet, path, "", followupExt)
		if code != http.StatusOK || strings.Contains(raw, "N7 chat-hidden") {
			t.Fatalf("ext GET %s = %d %s, want 200 without hidden rows", path, code, raw)
		}
		return out
	}
	// /done reads pages of 50 (the floor for limit=5): exactly one full page is the whole history.
	seed(1, "chat-public")
	seed(49, "chat-hidden")
	if out := get("/api/v1/inbox/done?limit=5"); out["truncated"] != nil || out["next"] != nil || len(out["items"].([]any)) != 1 {
		t.Fatalf("ext /done over exactly one full page = %v, want the visible row, no next and no truncated", out)
	}
	// /done/days reads pages of 200: exactly one full page again, while /done now has rows past its one page.
	seed(150, "chat-hidden")
	if out := get("/api/v1/inbox/done/days?tz=UTC"); out["truncated"] != nil {
		t.Fatalf("ext /done/days over exactly one full page = %v, want no truncated", out)
	}
	if out := get("/api/v1/inbox/done?limit=5"); out["truncated"] != true || out["next"] != nil {
		t.Fatalf("ext /done with rows past its page budget = %v, want truncated and no next", out)
	}
	seed(1, "chat-hidden")
	if out := get("/api/v1/inbox/done/days?tz=UTC"); out["truncated"] != true {
		t.Fatalf("ext /done/days with a row past its page budget = %v, want truncated", out)
	}
}

// TestExtensionPublishedDraftCapsLongExtensionNamePostgres: an extension's display name of any length reaches the
// reply card and the handling chain on one line and cut, at a rune boundary, to 64 runes plus an ellipsis.
func TestExtensionPublishedDraftCapsLongExtensionNamePostgres(t *testing.T) {
	svc, _, _, seedPG := newPGWorkContextHarness(t, w.InboxConfig{})
	long := strings.Repeat("长名", 60) + "\nsecond line"
	svc.SetExtensions(fakeNamedExtTools{names: map[string]string{"ext-a": long}})
	now := time.Now().UTC().Truncate(time.Second)
	item := &assistant.InboxItem{
		ID: "lark:n8:pub", Source: "lark", Kind: assistant.KindGroup, Account: "feishu",
		Title: "Design Sync", Preview: "Can you review today?", Context: "Alex: Can you review today?",
		Tier: assistant.TierAction, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute),
		Lark: &assistant.InboxLark{FeedID: "chat-public", IsGroup: true, SenderID: "ou_alex"},
	}
	seedPG(item)
	if code, _, raw := callWorkContext(t, svc, http.MethodPost, "/api/v1/inbox/"+item.ID+"/draft",
		`{"text":"I will review this afternoon.","publish_suggestion":true}`, followupExt); code != http.StatusOK {
		t.Fatalf("ext publish draft = %d %s", code, raw)
	}
	code, out, raw := callWorkContext(t, svc, http.MethodGet, "/api/v1/inbox/"+item.ID, "", nil)
	if code != http.StatusOK {
		t.Fatalf("owner GET item = %d %s", code, raw)
	}
	want := strings.Repeat("长名", 32) + "…"
	sug, _ := out["suggestion"].(map[string]any)
	if got, _ := sug["published_by_extension_name"].(string); got != want || !utf8.ValidString(got) {
		t.Fatalf("published_by_extension_name = %q (%d runes), want %q", got, utf8.RuneCountInString(got), want)
	}
	label := i18n.T(i18n.En, "assistant-inbox_chain.suggested_reply_extension", i18n.Args{"extension": want})
	found := false
	for _, e := range out["chain"].([]any) {
		txt, _ := e.(map[string]any)["text"].(string)
		if strings.Contains(txt, "second line") || strings.Contains(txt, strings.Repeat("长名", 33)) {
			t.Fatalf("chain text carries the uncut name: %q", txt)
		}
		found = found || txt == label
	}
	if !found {
		t.Fatalf("chain has no %q: %s", label, raw)
	}
}
