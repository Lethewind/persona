package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	guardItem   = "example:thread-1"
	guardThread = "thread-1"
	guardText   = "Synthetic reply one."
)

var (
	guardOwner     = map[string]string{assistant.RoleHeader: "full"}
	guardExtension = map[string]string{assistant.RoleHeader: "extension", assistant.ExtensionHeader: "work-context"}
)

// guardHub counts the physical replies; hold makes the next one block inside the item's send lock and then fail as
// known not sent, so it leaves the item as it was.
type guardHub struct {
	draftServiceHub
	sendMu  sync.Mutex
	texts   []string
	hold    chan struct{}
	entered chan struct{}
}

func (h *guardHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method != w.InboxReply {
		return h.draftServiceHub.AppCall(ctx, call)
	}
	raw, _ := json.Marshal(call.Params)
	h.sendMu.Lock()
	hold := h.hold
	h.hold = nil
	if hold == nil {
		h.texts = append(h.texts, string(raw))
	}
	h.sendMu.Unlock()
	if hold != nil {
		close(h.entered)
		<-hold
		return nil, errors.New("synthetic: not sent")
	}
	return json.Marshal(w.InboxSent{MessageRef: "msg-1"})
}

func (h *guardHub) sent() int {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	return len(h.texts)
}

func (h *guardHub) setVisibility(v *w.InboxVisibilityConfig) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg.Visibility = v
}

type guardFixture struct {
	t   *testing.T
	svc *assistant.Service
	st  *draftServiceMemStore
	hub *guardHub
}

// newGuardFixture seeds one open item whose twin drafted reply suggestion version 1, then lets edit change the row.
func newGuardFixture(t *testing.T, cfg w.InboxConfig, edit func(*assistant.InboxItem)) *guardFixture {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	it := &assistant.InboxItem{
		ID: guardItem, Source: "example", Kind: assistant.KindDM, Account: "example", Title: "Example thread",
		Sender: "Alex Example", Context: "Alex Example: synthetic question", Last: "m1", Tier: assistant.TierAction,
		StartedAt: now, UpdatedAt: now,
		Connector: &assistant.InboxConnector{Thread: guardThread, CanReply: true},
	}
	it.SuggestSeq = 1
	it.Suggestion = &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestReply, Text: guardText, At: now,
		SourceOf: record.SuggestionReplyTarget(it)}
	if edit != nil {
		edit(it)
	}
	st := newDraftServiceMemStore()
	seedInboxItem(t, st, it)
	hub := &guardHub{draftServiceHub: draftServiceHub{
		hello: assistant.Hello{Owner: "Owner", Locale: "en", KB: &w.KBSettings{}}, cfg: cfg,
	}, entered: make(chan struct{})}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st },
		Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
	stopAssistant(t, svc)
	return &guardFixture{t: t, svc: svc, st: st, hub: hub}
}

func (f *guardFixture) post(path, body string, headers map[string]string) (int, map[string]any) {
	f.t.Helper()
	code, out, _ := callWorkContext(f.t, f.svc, http.MethodPost, "/api/v1/inbox/"+guardItem+path, body, headers)
	return code, out
}

func (f *guardFixture) row() []byte {
	f.t.Helper()
	raw, ok, err := f.st.InboxItem(context.Background(), guardItem)
	if err != nil || !ok {
		f.t.Fatalf("stored row: ok=%v err=%v", ok, err)
	}
	return raw
}

// sendState is what a send or a confirmation writes on the row. Background triage of a new message rewrites other
// fields at any time.
func (f *guardFixture) sendState() []byte {
	f.t.Helper()
	var it assistant.InboxItem
	if err := json.Unmarshal(f.row(), &it); err != nil {
		f.t.Fatal(err)
	}
	raw, err := json.Marshal([]any{it.Suggestion, it.SuggestionAttempts, it.DoneAt, it.DoneBy, it.Agent})
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

// refused asserts a 409 with code that sent nothing and wrote nothing.
func (f *guardFixture) refused(body string, headers map[string]string, code string) {
	f.t.Helper()
	f.refusedKeeping(f.row, body, headers, code)
}

func (f *guardFixture) refusedKeeping(read func() []byte, body string, headers map[string]string, code string) {
	f.t.Helper()
	before, sent := read(), f.hub.sent()
	status, out := f.post("/reply", body, headers)
	if status != http.StatusConflict || out["code"] != code || out["delivered"] != "none" || out["error"] == "" {
		f.t.Fatalf("reply %s = %d %v, want 409 %s delivered none", body, status, out, code)
	}
	if got := f.hub.sent(); got != sent {
		f.t.Fatalf("refused reply sent: %d physical calls, had %d", got, sent)
	}
	if after := read(); !bytes.Equal(before, after) {
		f.t.Fatalf("refused reply changed the row:\n%s\n%s", before, after)
	}
}

func (f *guardFixture) collectNewMessage() {
	f.t.Helper()
	if err := f.svc.InboxCollected(context.Background(), w.InboxRound{Epoch: "e", Seq: 1, Round: "r1",
		Names: map[string]string{"example": "Example"},
		Sources: []w.InboxSource{{ID: "example", Name: "Example", Things: []connector.InboxThing{{
			Thread: guardThread, Kind: "dm", Title: "Example thread", Sender: "Alex Example",
			Preview: "one more thing", Context: "Alex Example: one more thing", Last: "m2", At: time.Now().UTC(),
		}}}},
	}); err != nil {
		f.t.Fatal(err)
	}
	var it assistant.InboxItem
	if err := json.Unmarshal(f.row(), &it); err != nil || it.Last != "m2" {
		f.t.Fatalf("collection did not move the item: last=%q err=%v", it.Last, err)
	}
}

func guardBody(version string, extra ...string) string {
	body := `{"text":"` + guardText + `","client_id":"00000000-0000-4000-8000-000000000001"`
	if version != "" {
		body += `,"expected_suggestion_version":` + version
	}
	return body + strings.Join(extra, "") + `}`
}

func TestReplyGuardRefusesReplacedSuggestion(t *testing.T) {
	f := newGuardFixture(t, w.InboxConfig{}, nil)
	code, out := f.post("/draft", `{"text":"Synthetic reply two.","publish_suggestion":true}`, guardExtension)
	if code != http.StatusOK || out["suggestion_version"] != float64(2) {
		t.Fatalf("publish V2 = %d %v", code, out)
	}
	f.refused(guardBody("1"), guardOwner, "suggestion_stale")
	f.refused(guardBody("1"), guardExtension, "suggestion_stale")
	f.refused(guardBody("3"), guardOwner, "suggestion_stale")
	if code, out := f.post("/reply", guardBody("2"), guardOwner); code != http.StatusOK || f.hub.sent() != 1 {
		t.Fatalf("reply at the current version = %d %v sent=%d", code, out, f.hub.sent())
	}
}

func TestReplyGuardRefusesNonReplySuggestion(t *testing.T) {
	for name, edit := range map[string]func(*assistant.InboxItem){
		"conclusion": func(it *assistant.InboxItem) { it.Suggestion.Kind = assistant.SuggestConclusion },
		"handback":   func(it *assistant.InboxItem) { it.Suggestion.Handback = true },
		"pending":    func(it *assistant.InboxItem) { it.Suggestion.ReplyPublicationPending = true },
		"none":       func(it *assistant.InboxItem) { it.Suggestion = nil },
	} {
		t.Run(name, func(t *testing.T) {
			newGuardFixture(t, w.InboxConfig{}, edit).refused(guardBody("1"), guardOwner, "suggestion_stale")
		})
	}
}

func TestReplyGuardRefusesResendAfterReject(t *testing.T) {
	for name, headers := range map[string]map[string]string{"owner": guardOwner, "extension": guardExtension} {
		t.Run(name, func(t *testing.T) {
			f := newGuardFixture(t, w.InboxConfig{}, nil) // a twin draft: OnDemand false, so no rejected-draft list
			if code, out := f.post("/suggestion", `{"version":1,"action":"reject"}`, guardOwner); code != http.StatusOK {
				t.Fatalf("reject = %d %v", code, out)
			}
			f.refused(guardBody("1"), headers, "suggestion_stale")
		})
	}
}

func TestReplyGuardRefusesDoneItem(t *testing.T) {
	f := newGuardFixture(t, w.InboxConfig{}, nil)
	if code, out := f.post("/done", `{"done":true}`, guardOwner); code != http.StatusOK {
		t.Fatalf("done = %d %v", code, out)
	}
	f.refused(guardBody("1"), guardOwner, "inbox_item_done")
}

func TestReplyGuardRefusesMovedTarget(t *testing.T) {
	t.Run("new message", func(t *testing.T) {
		f := newGuardFixture(t, w.InboxConfig{}, nil)
		f.collectNewMessage()
		var it assistant.InboxItem
		if err := json.Unmarshal(f.row(), &it); err != nil {
			t.Fatal(err)
		}
		// Collection may retire the suggestion or keep it against the old target; either way nothing goes out.
		code := "reply_target_changed"
		if it.Suggestion == nil {
			code = "suggestion_stale"
		}
		f.refusedKeeping(f.sendState, guardBody("1"), guardOwner, code)
	})
	t.Run("suggestion written for an older message", func(t *testing.T) {
		f := newGuardFixture(t, w.InboxConfig{}, func(it *assistant.InboxItem) { it.Last = "m2" })
		f.refused(guardBody("1"), guardOwner, "reply_target_changed")
		f.refused(guardBody("1"), guardExtension, "reply_target_changed")
	})
	t.Run("suggestion without a target", func(t *testing.T) {
		f := newGuardFixture(t, w.InboxConfig{}, func(it *assistant.InboxItem) { it.Suggestion.SourceOf = "" })
		f.refused(guardBody("1"), guardOwner, "reply_target_changed")
	})
}

func TestReplyGuardVisibility(t *testing.T) {
	hidden := &w.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true}
	f := newGuardFixture(t, w.InboxConfig{Visibility: hidden}, nil)
	f.refused(guardBody("1"), guardOwner, "inbox_cannot_reply")
	if code, out := f.post("/reply", guardBody("1"), guardExtension); code != http.StatusNotFound || f.hub.sent() != 0 {
		t.Fatalf("extension reply to a hidden item = %d %v sent=%d, want the entry gate's 404", code, out, f.hub.sent())
	}
}

// waitForSendLock returns once some request is blocked on an item's send lock.
func waitForSendLock(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "inboxsend.(*Lease).Acquire") && strings.Contains(g, "sync.(*Mutex).Lock") {
				return
			}
		}
	}
	t.Fatal("no request waited on the send lock")
}

// Every change below lands after the guarded request passed its first check and while it waits for the send lock, so
// only the check under the lock can stop it. "nothing changes" is the control: the same interleaving sends.
func TestReplyGuardChecksAgainUnderTheSendLock(t *testing.T) {
	post := func(path, body string) func(*guardFixture) {
		return func(f *guardFixture) {
			if code, out := f.post(path, body, guardOwner); code != http.StatusOK {
				f.t.Fatalf("POST %s = %d %v", path, code, out)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		headers map[string]string
		change  func(*guardFixture)
		code    string
	}{
		{name: "nothing changes", headers: guardOwner},
		{name: "nothing changes for the extension", headers: guardExtension},
		{name: "rejected", headers: guardOwner, change: post("/suggestion", `{"version":1,"action":"reject"}`), code: "suggestion_stale"},
		{name: "replaced", headers: guardOwner, change: post("/draft", `{"text":"Synthetic reply two.","publish_suggestion":true}`), code: "suggestion_stale"},
		{name: "filed", headers: guardOwner, change: post("/done", `{"done":true}`), code: "inbox_item_done"},
		{name: "new message", headers: guardOwner, change: (*guardFixture).collectNewMessage, code: "moved"},
		{name: "hidden", headers: guardOwner, change: func(f *guardFixture) {
			f.hub.setVisibility(&w.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true})
		}, code: "inbox_cannot_reply"},
		{name: "hidden from the extension", headers: guardExtension, change: func(f *guardFixture) {
			f.hub.setVisibility(&w.InboxVisibilityConfig{Sources: []string{"example"}, DirectChats: true})
		}, code: "inbox_cannot_reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuardFixture(t, w.InboxConfig{}, nil)
			release := make(chan struct{})
			f.hub.hold = release
			first := make(chan int, 1)
			go func() {
				code, _ := f.post("/reply", `{"text":"blocker","client_id":"00000000-0000-4000-8000-000000000002"}`, guardOwner)
				first <- code
			}()
			<-f.hub.entered
			type answer struct {
				code int
				out  map[string]any
			}
			second := make(chan answer, 1)
			go func() {
				code, out := f.post("/reply", guardBody("1"), tc.headers)
				second <- answer{code, out}
			}()
			waitForSendLock(t)
			if tc.change != nil {
				tc.change(f)
			}
			close(release)
			if code := <-first; code == http.StatusOK {
				t.Fatal("the blocker was meant to fail")
			}
			got := <-second
			if tc.code == "" {
				if got.code != http.StatusOK || f.hub.sent() != 1 {
					t.Fatalf("control = %d %v sent=%d, want one send", got.code, got.out, f.hub.sent())
				}
				return
			}
			want := []any{tc.code}
			if tc.code == "moved" {
				want = []any{"reply_target_changed", "suggestion_stale"}
			}
			if got.code != http.StatusConflict || f.hub.sent() != 0 || got.out["code"] != want[0] && got.out["code"] != want[len(want)-1] {
				t.Fatalf("after %s = %d %v sent=%d, want 409 %v and nothing sent", tc.name, got.code, got.out, f.hub.sent(), want)
			}
		})
	}
}

func TestReplyGuardRetryOfADeliveredReply(t *testing.T) {
	for name, edit := range map[string]func(*assistant.InboxItem){
		"filed": nil,
		"waiting": func(it *assistant.InboxItem) {
			it.Agent = &assistant.InboxAgent{State: assistant.AgentSkipped, MachineID: "m", SessionID: "s"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGuardFixture(t, w.InboxConfig{}, edit)
			for i := range 2 {
				if code, out := f.post("/reply", guardBody("1"), guardOwner); code != http.StatusOK || f.hub.sent() != 1 {
					t.Fatalf("attempt %d = %d %v sent=%d, want success and one send", i, code, out, f.hub.sent())
				}
			}
			// The same client_id with other text or another version is not that send.
			status, out := f.post("/reply", strings.Replace(guardBody("1"), guardText, "Another text.", 1), guardOwner)
			if status != http.StatusConflict || f.hub.sent() != 1 {
				t.Fatalf("changed text = %d %v sent=%d", status, out, f.hub.sent())
			}
			status, out = f.post("/reply", guardBody("2"), guardOwner)
			if status != http.StatusConflict || f.hub.sent() != 1 {
				t.Fatalf("other version = %d %v sent=%d", status, out, f.hub.sent())
			}
		})
	}
}

func TestReplyGuardConcurrentDuplicate(t *testing.T) {
	f := newGuardFixture(t, w.InboxConfig{}, nil)
	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := f.post("/reply", guardBody("1"), guardOwner)
			codes <- code
		}()
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusOK {
			t.Errorf("duplicate = %d, want 200", code)
		}
	}
	if f.hub.sent() != 1 {
		t.Fatalf("physical sends = %d, want 1", f.hub.sent())
	}
}

// A twin draft the reply policy covers is confirmed through the suggestion state machine, not the direct path.
func TestReplyGuardOnAPolicyScopedDraft(t *testing.T) {
	routes := map[string]string{
		"personal_transaction": "owner_only", "security_compliance": "owner_only", "approval_permission": "owner_only",
		"decision_delegation": "owner_only", "technical_qa": "bot", "research": "bot", "alert_triage": "bot",
		"ppe_deploy": "bot", "mr_precheck": "bot", "no_reply": "no_reply", "ordinary_coordination": "owner_draft",
		"logistical_followup": "owner_draft", "acknowledgement": "owner_draft", "other_owner_reply": "owner_draft",
		"unknown": "owner_only",
	}
	cfg := w.InboxConfig{ReplyPolicy: &w.InboxReplyPolicyConfig{Enabled: true, Revision: "v1",
		Sources: []string{"example"}, UnknownMode: "owner_only", Routes: routes}}
	drafted := func(version int) func(*assistant.InboxItem) {
		return func(it *assistant.InboxItem) {
			it.Agent = &assistant.InboxAgent{State: assistant.AgentDrafted, Draft: guardText, MachineID: "m", SessionID: "s"}
			it.ReplyCategory, it.ReplyMode, it.ReplyPolicyRev = "ordinary_coordination", "owner_draft", "v1"
			it.ReplyClassifiedOf = record.ReplyPolicyContentVersion(it)
			g := it.Suggestion
			it.SuggestSeq, g.Version = version, version
			g.ReplyCategory, g.ReplyMode = it.ReplyCategory, it.ReplyMode
			g.ReplyClassifiedOf, g.ReplyPolicyRev = it.ReplyClassifiedOf, it.ReplyPolicyRev
		}
	}
	t.Run("replaced", func(t *testing.T) {
		newGuardFixture(t, cfg, drafted(2)).refused(guardBody("1"), guardOwner, "suggestion_stale")
	})
	t.Run("current, and its retry", func(t *testing.T) {
		f := newGuardFixture(t, cfg, drafted(1))
		for i := range 2 {
			if code, out := f.post("/reply", guardBody("1"), guardOwner); code != http.StatusOK || f.hub.sent() != 1 {
				t.Fatalf("attempt %d = %d %v sent=%d", i, code, out, f.hub.sent())
			}
		}
		var it assistant.InboxItem
		if err := json.Unmarshal(f.row(), &it); err != nil || len(it.SuggestionAttempts) != 1 {
			t.Fatalf("not confirmed through the suggestion path: attempts=%d err=%v", len(it.SuggestionAttempts), err)
		}
	})
}

// Without the field (absent, null or 0) /reply behaves as before, including the sends the guard exists to stop.
func TestReplyWithoutTheGuardIsUnchanged(t *testing.T) {
	for _, version := range []string{"", "0", "null"} {
		t.Run("version="+version, func(t *testing.T) {
			f := newGuardFixture(t, w.InboxConfig{}, func(it *assistant.InboxItem) { it.Last = "m2" })
			if code, out := f.post("/suggestion", `{"version":1,"action":"reject"}`, guardOwner); code != http.StatusOK {
				t.Fatalf("reject = %d %v", code, out)
			}
			if code, out := f.post("/reply", guardBody(version), guardOwner); code != http.StatusOK || f.hub.sent() != 1 {
				t.Fatalf("legacy reply = %d %v sent=%d", code, out, f.hub.sent())
			}
		})
	}
	for _, version := range []string{"-1", "-9000000000"} {
		f := newGuardFixture(t, w.InboxConfig{}, nil)
		before := f.row()
		code, out := f.post("/reply", guardBody(version), guardOwner)
		if code != http.StatusBadRequest || f.hub.sent() != 0 || !bytes.Equal(before, f.row()) {
			t.Fatalf("version %s = %d %v sent=%d, want 400", version, code, out, f.hub.sent())
		}
	}
	for _, version := range []string{`"1"`, "1.5"} {
		f := newGuardFixture(t, w.InboxConfig{}, nil)
		if code, out := f.post("/reply", guardBody(version), guardOwner); code != http.StatusBadRequest || f.hub.sent() != 0 {
			t.Fatalf("version %s = %d %v sent=%d, want 400", version, code, out, f.hub.sent())
		}
	}
}
