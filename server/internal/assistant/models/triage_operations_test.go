package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// triageUsageStore is usageStoreL3 that hands each counted call to the test as it is added (the count is written on
// its own goroutine).
type triageUsageStore struct {
	*usageStoreL3
	added chan db.ModelCall
}

func (u *triageUsageStore) AddModelCall(ctx context.Context, at time.Time, c db.ModelCall) error {
	err := u.usageStoreL3.AddModelCall(ctx, at, c)
	u.added <- c
	return err
}

type triageRig struct {
	s     *Component
	st    *triageUsageStore
	hits  atomic.Int32
	mu    sync.Mutex
	asked []string // the model of each request, in order
}

// newTriageRig is a component whose Sorting runs on a Messages connection of its own (launcher.triage-conn), saved
// as the owner would: model "m-triage", effort "low". A second connection (launcher.spare-conn) is configured but
// used by nothing.
func newTriageRig(t *testing.T) *triageRig {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	r := &triageRig{st: &triageUsageStore{
		usageStoreL3: &usageStoreL3{memStoreL3: &memStoreL3{MemStore: &platformtest.MemStore{}}},
		added:        make(chan db.ModelCall, 64),
	}}
	r.s = newServiceOn(t, f, r.st)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		r.hits.Add(1)
		r.mu.Lock()
		r.asked = append(r.asked, body.Model)
		r.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"model": body.Model, "stop_reason": "end_turn",
			"usage":   map[string]int{"input_tokens": 11, "output_tokens": 3},
			"content": []map[string]string{{"type": "text", "text": "ok"}}})
	}))
	t.Cleanup(srv.Close)
	var launchers []StoredLauncher
	for _, name := range []string{"triage-conn", "spare-conn"} {
		key, err := r.s.SealKey(name + "-key")
		if err != nil {
			t.Fatal(err)
		}
		launchers = append(launchers, StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
			Name: name, Kind: "api", API: "messages", BaseURL: srv.URL, Model: "m-" + name}})
	}
	putLaunchers(t, r.s, launchers...)
	if err := r.s.SaveModelRecord(t.Context(), "inbox.triage", 0, assistantwire.ModelBinding{
		Provider: "launcher.triage-conn", Model: "m-triage", Effort: "low"}); err != nil {
		t.Fatal(err)
	}
	return r
}

// call makes one call of purpose and returns what was counted for it.
func (r *triageRig) call(t *testing.T, purpose string) db.ModelCall {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := r.s.PurposeModel(purpose).Complete(ctx, "", "hello", 16); err != nil {
		t.Fatalf("%s: %v", purpose, err)
	}
	select {
	case c := <-r.st.added:
		return c
	case <-ctx.Done():
		t.Fatalf("%s: no call was counted", purpose)
		return db.ModelCall{}
	}
}

func (r *triageRig) patch(t *testing.T, id string, body string) (int, ModelPurpose) {
	t.Helper()
	res := modelRequest(r.s, http.MethodPatch, id, body)
	var out struct{ Purpose ModelPurpose }
	if res.Code == http.StatusOK {
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return res.Code, out.Purpose
}

// Each of Sorting's operations is a use of its own: with nothing saved it runs on exactly what Sorting runs on (the
// owner's model and effort), and its calls are counted under its own id, never Sorting's.
func TestTriageOperationsFollowSortingAndAreCountedOnTheirOwn(t *testing.T) {
	r := newTriageRig(t)
	ctx := t.Context()
	triage, err := r.s.ResolveModel(ctx, "inbox.triage")
	if err != nil {
		t.Fatal(err)
	}
	if triage.Provider != "launcher.triage-conn" || triage.Model != "m-triage" || triage.Effort != "low" {
		t.Fatalf("Sorting resolves to %+v", triage)
	}
	if len(assistantwire.TriageOperations) != 7 {
		t.Fatalf("operations: %v", assistantwire.TriageOperations)
	}
	for _, op := range assistantwire.TriageOperations {
		p, ok := builtinModelPurpose(op)
		if !ok || !OwnModelRecord(op) || ModelCategoryID(op) != "inbox.triage" || p.Kind != "api" {
			t.Fatalf("%s is not an API use with its own record under Sorting: %+v", op, p)
		}
		b, err := r.s.ResolveModel(ctx, op)
		if err != nil || b != triage {
			t.Fatalf("%s resolves to %+v, %v; want Sorting's %+v", op, b, err, triage)
		}
		c := r.call(t, op)
		want := db.ModelCall{Purpose: op, Route: "api", Provider: "launcher.triage-conn", Model: "m-triage", InputTokens: 11, OutputTokens: 3}
		if c != want {
			t.Fatalf("%s counted %+v, want %+v", op, c, want)
		}
	}
	for _, c := range r.st.calls {
		if c.Purpose == "inbox.triage" {
			t.Fatalf("an operation was counted as Sorting: %+v", r.st.calls)
		}
	}

	// The legacy catalog keeps one Sorting row with every operation's calls in it, as before.
	res := modelRequest(r.s, http.MethodGet, "", "")
	var legacy struct{ Purposes []ModelPurpose }
	if err := json.Unmarshal(res.Body.Bytes(), &legacy); err != nil {
		t.Fatal(res.Body.String())
	}
	found := false
	for _, p := range legacy.Purposes {
		if p.ID == "inbox.triage" {
			found = true
			if p.Usage == nil || p.Usage.Calls != 7 || p.Usage.InputTokens != 77 {
				t.Fatalf("legacy Sorting usage: %+v", p.Usage)
			}
		}
		if TriageOperation(p.ID) {
			t.Fatalf("the legacy catalog lists %s", p.ID)
		}
	}
	if !found {
		t.Fatal("the legacy catalog has no Sorting row")
	}
}

// The usage the hub serves can be broken down by operation: the inheritance catalog lists each operation with its own
// calls, and Sorting's row keeps only its own.
func TestTriageOperationsUsageBreakdownInCatalog(t *testing.T) {
	r := newTriageRig(t)
	r.call(t, assistantwire.PurposeInboxTriageGroup)
	r.call(t, assistantwire.PurposeInboxTriageGroup)
	r.call(t, assistantwire.PurposeAgentNaming)
	r.call(t, "inbox.triage")
	usage := func(path string) map[string]int64 {
		var out struct{ Purposes []ModelPurpose }
		if err := json.Unmarshal(getJSON(t, r.s, path), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, p := range out.Purposes {
			if p.Usage != nil && (p.ID == "inbox.triage" || TriageOperation(p.ID)) {
				got[p.ID] = p.Usage.Calls
			}
		}
		return got
	}
	// The catalog by inheritance lists each operation with its own calls; the legacy catalog lists Sorting alone,
	// with its operations' calls added to its row.
	for path, want := range map[string]map[string]int64{
		"/api/v1/model-config?view=inheritance": {"inbox.triage": 1, assistantwire.PurposeInboxTriageGroup: 2, assistantwire.PurposeAgentNaming: 1},
		"/api/v1/model-config":                  {"inbox.triage": 4},
	} {
		if got := usage(path); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("GET %s: usage by purpose %v, want %v", path, got, want)
		}
	}
}

// Sorting's fallbacks, saved before the operations existed, apply to every operation that has none of its own.
func TestTriageOperationsUseSortingFallbacks(t *testing.T) {
	r := newTriageRig(t)
	ctx := t.Context()
	if err := r.s.PutSetting(ctx, PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
		"inbox.triage": {{Provider: "launcher.spare-conn"}}}); err != nil {
		t.Fatal(err)
	}
	primary, err := r.s.ResolveModel(ctx, "inbox.triage")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := r.s.ApiConfig(ctx, primary)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range assistantwire.TriageOperations {
		provider, _, _, _, ok := r.s.resolveHealthyPurposeFallback(ctx, op, primary, cfg, false)
		if !ok || provider != "launcher.spare-conn" {
			t.Fatalf("%s falls back to %q (%t), want Sorting's launcher.spare-conn", op, provider, ok)
		}
	}
}

// An operation given its own model runs on it alone; the others and Sorting keep the owner's choice.
func TestTriageOperationOverride(t *testing.T) {
	r := newTriageRig(t)
	ctx := t.Context()
	group := assistantwire.PurposeInboxTriageGroup
	code, p := r.patch(t, group, `{"revision":0,"model":"m-group"}`)
	if code != http.StatusOK || p.Override.Model != "m-group" || p.Effective.Model != "m-group" || p.Effective.Provider != "launcher.triage-conn" {
		t.Fatalf("override: %d %+v", code, p)
	}
	if c := r.call(t, group); c.Purpose != group || c.Model != "m-group" {
		t.Fatalf("overridden operation counted %+v", c)
	}
	for _, id := range []string{"inbox.triage", assistantwire.PurposeInboxTriageItem, assistantwire.PurposeAgentNaming} {
		if c := r.call(t, id); c.Model != "m-triage" {
			t.Fatalf("%s moved with the override: %+v", id, c)
		}
	}
	// A connection of its own with no effort set does not think, as Sorting does not.
	code, p = r.patch(t, group, `{"revision":1,"provider":"launcher.spare-conn"}`)
	if code != http.StatusOK || p.Effective.Provider != "launcher.spare-conn" || p.Effective.Effort != "off" {
		t.Fatalf("provider override: %d %+v", code, p.Effective)
	}
	// Clearing it follows Sorting again.
	code, p = r.patch(t, group, `{"revision":2,"provider":null,"model":null}`)
	if b, _ := r.s.ResolveModel(ctx, group); code != http.StatusOK || b.Model != "m-triage" || b.Effort != "low" {
		t.Fatalf("cleared override: %d %+v", code, b)
	}
}

// The owner can switch an operation off where its callers have a path without a model: its calls then fail at once
// as having no model, nothing is sent or counted, and the others go on. Sorting one item and routing external updates
// cannot be switched off.
func TestTriageOperationDisable(t *testing.T) {
	r := newTriageRig(t)
	ctx := t.Context()
	for _, op := range assistantwire.TriageOperations {
		want := op != assistantwire.PurposeInboxTriageItem && op != assistantwire.PurposeInboxTriageRoute
		if assistantwire.PurposeCanDisable(op) != want {
			t.Fatalf("%s can be switched off: %t, want %t", op, !want, want)
		}
	}
	for id, revision := range map[string]int{assistantwire.PurposeInboxTriageItem: 0, assistantwire.PurposeInboxTriageRoute: 0, "inbox.triage": 1, "kb": 0} {
		if code, _ := r.patch(t, id, fmt.Sprintf(`{"revision":%d,"disabled":true}`, revision)); code != http.StatusBadRequest {
			t.Fatalf("switching %s off answered %d", id, code)
		}
	}
	if code, _ := r.patch(t, assistantwire.PurposeInboxTriageGroup, `{"revision":0,"disabled":"yes"}`); code != http.StatusBadRequest {
		t.Fatalf("a non-boolean switch answered %d", code)
	}

	group := assistantwire.PurposeInboxTriageGroup
	code, p := r.patch(t, group, `{"revision":0,"disabled":true}`)
	if code != http.StatusOK || !p.Disabled || !p.CanDisable || p.Revision != 1 {
		t.Fatalf("switch off: %d %+v", code, p)
	}
	before := r.hits.Load()
	_, err := r.s.PurposeModelFor(group, "inbox_group").Complete(ctx, "", "hello", 16)
	if !IsPurposeDisabled(err) || !ai.IsNotConfigured(err) {
		t.Fatalf("a switched-off operation answered %v", err)
	}
	if r.hits.Load() != before || len(r.st.added) != 0 {
		t.Fatalf("a switched-off operation was sent (%d) or counted (%d)", r.hits.Load()-before, len(r.st.added))
	}
	if h := r.s.purposeHealth.Snapshots(group); len(h) != 0 {
		t.Fatalf("a switched-off call reached the circuit: %+v", h)
	}
	// Sorting and the other operations go on.
	for _, id := range []string{"inbox.triage", assistantwire.PurposeInboxTriageItem, assistantwire.PurposeInboxTriageTitle} {
		if c := r.call(t, id); c.Purpose != id {
			t.Fatalf("%s counted %+v", id, c)
		}
	}
	// A stale revision conflicts and changes nothing.
	if code, _ := r.patch(t, group, `{"revision":0,"disabled":false}`); code != http.StatusConflict || !r.s.PurposeDisabled(ctx, group) {
		t.Fatalf("stale switch: %d, still off %t", code, r.s.PurposeDisabled(ctx, group))
	}
	code, p = r.patch(t, group, `{"revision":1,"disabled":false}`)
	if code != http.StatusOK || p.Disabled || r.s.PurposeDisabled(ctx, group) {
		t.Fatalf("switch on: %d %+v", code, p)
	}
	if c := r.call(t, group); c.Purpose != group {
		t.Fatalf("switched back on, counted %+v", c)
	}

	// Switched off, a use carries no warning about how it would run: here, its open circuit's.
	title := assistantwire.PurposeInboxTriageTitle
	r.s.purposeHealth.MinSamples = 1
	r.s.purposeHealth.Record(PurposeHealthKey{Purpose: title, Provider: "launcher.triage-conn", Model: "m-triage"},
		errors.New("fixture failure"), false, 0, false, nil)
	if res := modelRequest(r.s, http.MethodGet, title, ""); !strings.Contains(res.Body.String(), `"circuit"`) {
		t.Fatalf("no open circuit to hide: %s", res.Body)
	}
	if code, p = r.patch(t, title, `{"revision":0,"disabled":true}`); code != http.StatusOK || p.Circuit != nil || p.Status != ModelUnverified {
		t.Fatalf("switched off: %d, status %q, circuit %+v", code, p.Status, p.Circuit)
	}
	// Nor does it count as usable to the parts that ask (models.usable).
	if u, err := r.s.purposeModelUsability(ctx, assistantwire.ModelsUsableParams{Purpose: title}); err != nil || u.Usable {
		t.Fatalf("a switched-off use is usable: %+v %v", u, err)
	}
}

// The Inbox triage switch off (the profile's inbox_triage_enabled false, which the root's ModelPurposeAllowed reads).
func TestInboxTriageModelAllowed(t *testing.T) {
	ctx := context.Background()
	if !InboxTriageModelAllowed(ctx, false, "inbox.triage") {
		t.Fatal("the shared legacy purpose outside the Inbox must keep working")
	}
	if InboxTriageModelAllowed(WithInboxTriageCall(ctx), false, "inbox.triage") {
		t.Fatal("an Inbox legacy-purpose call was not blocked")
	}
	if InboxTriageModelAllowed(ctx, false, assistantwire.PurposeInboxTriageGroup) {
		t.Fatal("group triage was not blocked")
	}
	if !InboxTriageModelAllowed(ctx, false, PurposeTranslate) || !InboxTriageModelAllowed(ctx, false, "inbox.draft") {
		t.Fatal("translation and drafts must not follow the triage switch")
	}
}

func TestInboxTriagePurposeGate(t *testing.T) {
	for _, purpose := range []string{
		"inbox.triage",
		"inbox.judge",
		assistantwire.PurposeInboxTriageItem,
		assistantwire.PurposeInboxTriageGroup,
		assistantwire.PurposeInboxTriageRecheck,
		assistantwire.PurposeInboxTriagePromise,
		assistantwire.PurposeInboxTriageTitle,
		assistantwire.PurposeInboxTriageRoute,
		"inbox.triage.future-operation",
	} {
		if !inboxTriagePurpose(purpose) {
			t.Errorf("%s is not covered by the triage switch", purpose)
		}
	}
	for _, purpose := range []string{
		PurposeTranslate,
		"inbox.draft",
		assistantwire.PurposeAgentNaming,
		assistantwire.PurposeOwnerWordsTriage,
		"kb",
	} {
		if inboxTriagePurpose(purpose) {
			t.Errorf("%s must not follow the inbox triage switch", purpose)
		}
	}
}
