package integration_test

// The owner switches automatic Inbox triage off (inbox_triage_enabled): a plugin connector's new items still come in,
// and only then. A model that is missing, held or failing keeps holding back the ones without a rule tier.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/modapi"
)

const admissionSource = "example"

// admissionHub is draftServiceHub counting what the Inbox tells the apps (inbox.changed) and the phone.
type admissionHub struct {
	draftServiceHub
	changed, notified atomic.Int32
}

func (h *admissionHub) InboxChanged(context.Context, w.InboxChanged) { h.changed.Add(1) }

func (h *admissionHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.notified.Add(1)
	return assistant.NotifyResult{}, nil
}

// admission is an Inbox whose one source is a plugin's connector, over a triage model whose answer the test switches.
type admission struct {
	t     *testing.T
	svc   *assistant.Service
	st    *draftServiceMemStore
	hub   *admissionHub
	mode  atomic.Value // string: ok (action), fail (HTTP 500), quota (429, quota used up)
	calls atomic.Int32 // every request the model got, whatever for
}

func newAdmission(t *testing.T, mode string, cfg w.InboxConfig) *admission {
	t.Helper()
	a := &admission{t: t, st: newDraftServiceMemStore(), hub: &admissionHub{}}
	a.mode.Store(mode)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		a.calls.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		switch a.mode.Load().(string) {
		case "fail":
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"error":{"type":"api_error","message":"example failure"}}`))
		case "quota":
			rw.Header().Set("Retry-After", "60")
			rw.WriteHeader(http.StatusTooManyRequests)
			_, _ = rw.Write([]byte(`{"error":{"type":"rate_limit_error","code":"account_quota_exhausted","message":"Account usage limit reached"}}`))
		default:
			_ = json.NewEncoder(rw).Encode(map[string]any{"content": []map[string]any{{"type": "text",
				"text": `{"tier":"action","summary":"an example","reason":"an example"}`}}})
		}
	}))
	t.Cleanup(srv.Close)
	a.hub.cfg = cfg
	a.hub.hello = assistant.Hello{Owner: "Alex Example", Locale: "en"}
	if mode != "" { // "": no model is set up
		key := filepath.Join(t.TempDir(), "api.key")
		if err := os.WriteFile(key, []byte("synthetic-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		a.hub.hello.Models = w.HubModels{AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "synthetic-model"}}
	}
	a.svc = assistant.New(assistant.Options{Hub: a.hub, Store: func() assistant.Store { return a.st },
		Modules: []modapi.Module{}, Logf: func(string, ...any) {}})
	stopAssistant(t, a.svc)
	return a
}

// call is an app's request to the Inbox.
func (a *admission) call(method, path, body string, out any) {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	a.svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		a.t.Fatalf("%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			a.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

// triage is the owner's switch in Settings.
func (a *admission) triage(on bool) {
	a.t.Helper()
	raw, _ := json.Marshal(map[string]bool{"inbox_triage_enabled": on})
	a.call(http.MethodPut, "/api/v1/assistant", string(raw), nil)
}

// round is one collection round handing in things, and the background passes it starts.
func (a *admission) round(things ...connector.InboxThing) {
	a.t.Helper()
	if err := a.svc.InboxCollected(a.t.Context(), w.InboxRound{Round: "poll", Sources: []w.InboxSource{{ID: admissionSource,
		Name: "Example", Extension: true, Things: things}}}); err != nil {
		a.t.Fatal(err)
	}
	assistant.WaitInbox(a.svc)
}

func (a *admission) status() assist.TriageStatus {
	a.t.Helper()
	var out struct {
		Triage assist.TriageStatus `json:"triage"`
	}
	a.call(http.MethodGet, "/api/v1/inbox?sources=all", "", &out)
	return out.Triage
}

// stored is the row of the item thread made, nil when none was written.
func (a *admission) stored(thread string) *record.InboxItem {
	a.t.Helper()
	var found *record.InboxItem
	if err := a.st.InboxItems(a.t.Context(), time.Time{}, func(raw []byte) error {
		var it record.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.Connector != nil && it.Connector.Thread == thread {
			if found != nil {
				a.t.Fatalf("two items for %s", thread)
			}
			found = &it
		}
		return nil
	}); err != nil {
		a.t.Fatal(err)
	}
	return found
}

// noRuleThing is a new thing its connector's rules leave to the model: no tier and no rule tier.
func noRuleThing(thread, last string) connector.InboxThing {
	return connector.InboxThing{Thread: thread, Kind: "comment", Title: "Thread " + thread, Sender: "Bob", Preview: "a new comment",
		Context: "Bob: a new comment", At: time.Now().Add(-time.Minute), Last: last}
}

// With triage off, a new item without a rule tier comes in as FYI and one with a rule tier in that tier, by rule: no
// model is asked, and nothing waits for one or says that none is set up.
func TestTriageOffAdmitsNewPluginItems(t *testing.T) {
	for _, mode := range []string{"ok", ""} { // with a model set up, and with none
		t.Run("model "+mode, func(t *testing.T) {
			a := newAdmission(t, mode, w.InboxConfig{})
			a.triage(false)
			ruled := noRuleThing("ruled", "a")
			ruled.Extra = &connector.ThingExtra{RuleTier: record.TierAction}
			a.round(noRuleThing("plain", "a"), ruled)
			for thread, tier := range map[string]string{"plain": record.TierFYI, "ruled": record.TierAction} {
				it := a.stored(thread)
				if it == nil {
					t.Fatalf("%s did not come in; triage %+v", thread, a.status())
				}
				if it.Tier != tier || it.Reason != "By rules" || it.Urgent || it.TriagedAt != it.Last || it.RuleOf != "" {
					t.Fatalf("%s: tier %q reason %q urgent %v triaged_at %q rule_of %q, want %s by rule, final", thread, it.Tier,
						it.Reason, it.Urgent, it.TriagedAt, it.RuleOf, tier)
				}
			}
			if st := a.status(); st.State != "ok" || st.Waiting != 0 || st.Reason != "" || len(st.Sources) != 0 {
				t.Fatalf("triage %+v, want nothing waiting and no reason", st)
			}
			if n := a.calls.Load(); n != 0 {
				t.Fatalf("%d model call(s) with triage off", n)
			}
		})
	}
}

// Switched on again, triage leaves the items that came in meanwhile alone: no call, no push, no new history. New
// activity on one is sorted by the model, as on any item.
func TestTriageBackOnLeavesAdmittedItemsAlone(t *testing.T) {
	a := newAdmission(t, "ok", w.InboxConfig{})
	a.triage(false)
	th := noRuleThing("plain", "a")
	a.round(th)
	before := a.stored("plain")
	if before == nil {
		t.Fatal("the item did not come in")
	}
	a.triage(true)
	changed, notified := a.hub.changed.Load(), a.hub.notified.Load()
	for range 2 {
		a.round(th) // the connector hands the same thing in again
	}
	after := a.stored("plain")
	if after.Tier != record.TierFYI || after.Count != before.Count || len(after.Chain) != len(before.Chain) {
		t.Fatalf("after triage is back on: tier %q count %d chain %d, was %q %d %d", after.Tier, after.Count, len(after.Chain),
			before.Tier, before.Count, len(before.Chain))
	}
	if c, n, m := a.hub.changed.Load()-changed, a.hub.notified.Load()-notified, a.calls.Load(); c != 0 || n != 0 || m != 0 {
		t.Fatalf("after triage is back on: %d inbox push(es), %d notification(s), %d model call(s), want none", c, n, m)
	}
	a.round(noRuleThing("plain", "b"))
	if it := a.stored("plain"); it.Tier != record.TierAction || it.TriagedAt != "b" || a.calls.Load() == 0 {
		t.Fatalf("new activity: tier %q triaged_at %q, %d call(s), want the model's", it.Tier, it.TriagedAt, a.calls.Load())
	}
}

// With triage on, a model that is not set up, is out of quota or fails still holds a new item without a rule tier back
// and says why. Switched off then, triage has no answer to wait for: the item comes in the next round, its failed
// asks' backoff notwithstanding.
func TestUnavailableTriageModelStillHoldsNewPluginItems(t *testing.T) {
	for mode, want := range map[string]string{"": inboxcontext.TriageUnconfigured, "quota": inboxcontext.TriagePaused,
		"fail": inboxcontext.TriageFailed} {
		t.Run(want, func(t *testing.T) {
			a := newAdmission(t, mode, w.InboxConfig{})
			th := noRuleThing("plain", "a")
			for range 3 { // the third round finds a failed item in its backoff
				a.round(th)
				if st := a.status(); st.State != want || st.Waiting != 1 || st.Reason == "" || a.stored("plain") != nil {
					t.Fatalf("triage %+v, stored %v, want one item held as %s", st, a.stored("plain") != nil, want)
				}
			}
			calls := a.calls.Load()
			a.triage(false)
			a.round(th)
			if it, st := a.stored("plain"), a.status(); it == nil || it.Tier != record.TierFYI || st.State != "ok" || st.Waiting != 0 {
				t.Fatalf("after triage is switched off: %+v, triage %+v, want it in as FYI", it, st)
			}
			if n := a.calls.Load() - calls; n != 0 {
				t.Fatalf("%d model call(s) with triage off", n)
			}
		})
	}
}

// The owner's own rules hold with triage off: a mute files the item, a policy sets its tier, and an item the privacy
// boundary excludes is left to the owner in "Needs you".
func TestTriageOffKeepsTheOwnersRules(t *testing.T) {
	tagged := noRuleThing("tagged", "a")
	tagged.Tags = []connector.Tag{{Key: connector.TagRepo, Value: "example-org/example-repo", Name: "example-repo"}}
	rule := map[string]any{"id": "r1", "source": admissionSource, "tag": connector.TagRepo, "value": "example-org/example-repo", "name": "example-repo"}
	t.Run("mute", func(t *testing.T) {
		a := newAdmission(t, "ok", w.InboxConfig{})
		if err := a.st.PutSetting(t.Context(), "inbox_mutes", []any{rule}); err != nil {
			t.Fatal(err)
		}
		a.triage(false)
		a.round(tagged)
		if len(a.st.inbox) != 1 || a.stored("tagged") == nil || a.stored("tagged").DoneAt == nil {
			t.Fatalf("a muted item: %+v, want it filed", a.stored("tagged"))
		}
	})
	t.Run("policy", func(t *testing.T) {
		a := newAdmission(t, "ok", w.InboxConfig{})
		rule["tier"] = assistant.TierNoise
		if err := a.st.PutSetting(t.Context(), "inbox_policies", []any{rule}); err != nil {
			t.Fatal(err)
		}
		a.triage(false)
		a.round(tagged)
		if it := a.stored("tagged"); it == nil || it.Tier != assistant.TierNoise {
			t.Fatalf("an item under a policy: %+v, want the policy's tier", it)
		}
	})
	t.Run("privacy", func(t *testing.T) {
		a := newAdmission(t, "ok", w.InboxConfig{Visibility: &w.InboxVisibilityConfig{Sources: []string{admissionSource}, Chats: []string{"tagged"}}})
		a.triage(false)
		a.round(tagged)
		if it := a.stored("tagged"); it == nil || it.Tier != record.TierAction || !it.VisibilityExcluded {
			t.Fatalf("an excluded item: %+v, want it left to the owner", it)
		}
	})
}
