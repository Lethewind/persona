package mcpdiscovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// listingKey numbers the contexts the fake's DiscoveryContext makes; capturedKey marks those CaptureModules pinned.
type (
	listingKey  struct{}
	capturedKey struct{}
)

// fakeHost answers the discovery's Host from fixed lists (each answer in turn, the last one repeating) and records
// every call with its arguments (a visibility decision whole) and the context it got, as where describes it.
type fakeHost struct {
	mu        sync.Mutex
	calls     []string
	listings  int
	decisions []assistantwire.ToolVisibilityDecision
	tools     [][]proto.Tool
	toolsErr  error
	cursorErr error
	cursors   []string
	track     TrackWatch
	changed   chan struct{}
	heartbeat time.Duration
	events    chan string // when set, gets each WatchEvent
}

func newFakeHost(cursors []string, decisions []assistantwire.ToolVisibilityDecision, tools ...[]proto.Tool) *fakeHost {
	return &fakeHost{cursors: cursors, decisions: decisions, tools: tools, changed: make(chan struct{}), heartbeat: time.Hour}
}

// where describes a context the discovery hands the Host: the listing it belongs to, whether its modules are pinned,
// and whether it carries a revision.
func where(ctx context.Context) string {
	var s string
	if n, ok := ctx.Value(listingKey{}).(int); ok {
		s += fmt.Sprintf(" listing%d", n)
	}
	if ctx.Value(capturedKey{}) != nil {
		s += " captured"
	}
	if revision, _ := ctx.Value(RevisionKey{}).(bool); revision {
		s += " revision"
	}
	return s
}

func next[T any](list []T, i int) T { return list[min(i, len(list)-1)] }

func (h *fakeHost) record(call string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, strings.Fields(call)[0]+" ") || c == strings.Fields(call)[0] {
			n++
		}
	}
	h.calls = append(h.calls, call)
	return n
}

func (h *fakeHost) recorded() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *fakeHost) DiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context {
	h.record(fmt.Sprintf("DiscoveryContext %s/%s %v%s", machine, session, assistant, where(ctx)))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listings++
	return context.WithValue(ctx, listingKey{}, h.listings)
}

func (h *fakeHost) ToolVisibilityDecision(ctx context.Context, machine, session string, discovery bool) assistantwire.ToolVisibilityDecision {
	i := h.record(fmt.Sprintf("ToolVisibilityDecision %s/%s %v%s", machine, session, discovery, where(ctx)))
	return next(h.decisions, i)
}

func (h *fakeHost) GuardDeniedForDiscovery(ctx context.Context, machine, session string) map[string]bool {
	h.record(fmt.Sprintf("GuardDeniedForDiscovery %s/%s%s", machine, session, where(ctx)))
	return map[string]bool{"agent_send": true}
}

func (h *fakeHost) ToolsSnapshot() (string, <-chan struct{}) {
	i := h.record("ToolsSnapshot")
	return next(h.cursors, i), h.changed
}

func (h *fakeHost) CaptureModules(ctx context.Context) context.Context {
	h.record("CaptureModules" + where(ctx))
	return context.WithValue(ctx, capturedKey{}, true)
}

func (h *fakeHost) ToolLanguage(ctx context.Context) string {
	h.record("ToolLanguage" + where(ctx))
	return "en"
}

func (h *fakeHost) VisibleTools(ctx context.Context, machine, session string, assistant, guest bool, visibility assistantwire.ToolVisibilityDecision, language string, watch bool) ([]proto.Tool, TrackWatch, error) {
	i := h.record(fmt.Sprintf("VisibleTools %s/%s %v %v %+v %s%s", machine, session, assistant, guest, visibility, language, where(ctx)))
	var identity *sessionauth.PageRoutineAuthorization
	if errors.As(h.toolsErr, &identity) {
		return next(h.tools, i), TrackWatch{}, h.toolsErr // a page routine identity failure keeps the list (assistant guardTools)
	} else if h.toolsErr != nil {
		return nil, TrackWatch{}, h.toolsErr
	}
	if watch {
		h.record("watch track")
		return next(h.tools, i), h.track, nil
	}
	return next(h.tools, i), TrackWatch{}, nil
}

func (h *fakeHost) GuardDiscoveryCursor(ctx context.Context, machine, session string, assistant bool, base string) (string, error) {
	h.record(fmt.Sprintf("GuardDiscoveryCursor %s/%s %v %s%s", machine, session, assistant, base, where(ctx)))
	if h.cursorErr != nil {
		return "", h.cursorErr
	}
	return base + ":guard", nil
}

func (h *fakeHost) Heartbeat() time.Duration {
	h.record("Heartbeat")
	return h.heartbeat
}

func (h *fakeHost) WatchEvent(event string) {
	h.record("WatchEvent " + event)
	if h.events != nil {
		h.events <- event
	}
}

func (h *fakeHost) Lang(ctx context.Context) i18n.Lang {
	h.record("Lang" + where(ctx))
	return i18n.En
}

var (
	open     = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	checked  = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Allowlist: []string{"a"}}
	failed   = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	twoTools = []proto.Tool{
		{Name: "a", Description: "first", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "b", Description: "malformed", InputSchema: json.RawMessage(`{`)},
	}
)

const unavailable = "Tool visibility settings could not be applied. Try again."

func digestOf(t *testing.T, tools []proto.Tool) string {
	t.Helper()
	digest, err := exttools.CatalogDigest(tools)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// visibilityOf is the revision's part for a decision that is not open: the first half of its JSON's SHA-256.
func visibilityOf(t *testing.T, decision assistantwire.ToolVisibilityDecision) string {
	t.Helper()
	encoded, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	return ":visibility=" + hex.EncodeToString(sum[:16])
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

// admissionCalls are a non-assistant discovery's calls for mac's session before it lists: its admission's context and
// visibility.
func admissionCalls(session, marks string) []string {
	return []string{"DiscoveryContext mac/" + session + " false" + marks, "ToolVisibilityDecision mac/" + session + " true listing1" + marks}
}

// listingCalls are one listing's calls (the n-th context) of mac's session by a non-assistant caller, on the change
// cursor, under the listing's visibility decision.
func listingCalls(n int, session, cursor string, visibility assistantwire.ToolVisibilityDecision, marks string) []string {
	return []string{
		"ToolsSnapshot",
		"DiscoveryContext mac/" + session + " false" + marks,
		fmt.Sprintf("CaptureModules listing%d%s", n, marks),
		fmt.Sprintf("ToolVisibilityDecision mac/%s true listing%d captured%s", session, n, marks),
		fmt.Sprintf("ToolLanguage listing%d captured%s", n, marks),
		fmt.Sprintf("VisibleTools mac/%s false false %+v en listing%d captured%s", session, visibility, n, marks),
		fmt.Sprintf("GuardDiscoveryCursor mac/%s false %s listing%d captured%s", session, cursor, n, marks),
	}
}

func join(parts ...[]string) []string { return slices.Concat(parts...) }

// discoverAsync runs Discover on another goroutine and waits at most ten seconds for its answer.
func discoverAsync(t *testing.T, h *fakeHost, ctx context.Context, since string, between func()) map[string]any {
	t.Helper()
	done := make(chan map[string]any, 1)
	go func() { done <- New(h).Discover(ctx, "mac", "s1", false, false, since) }()
	if between != nil {
		between()
	}
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("the discovery did not answer")
		return nil
	}
}

func TestDiscoverListsTheToolsWithTheirRevision(t *testing.T) {
	h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, twoTools)
	out := New(h).Discover(t.Context(), "mac", "", false, true, "")
	digest := digestOf(t, twoTools)
	same(t, "answer", out, map[string]any{
		"revision":       "c1:guard:catalog_digest=" + digest,
		"catalog_digest": digest,
		"tools":          []proto.Tool{twoTools[0]},
		"tool_language":  "en",
	})
	same(t, "calls", h.recorded(), []string{
		"DiscoveryContext mac/ false",
		"ToolVisibilityDecision mac/ true listing1",
		"ToolsSnapshot",
		"DiscoveryContext mac/ false",
		"CaptureModules listing2",
		"ToolVisibilityDecision mac/ true listing2 captured",
		"ToolLanguage listing2 captured",
		fmt.Sprintf("VisibleTools mac/ false true %+v en listing2 captured", open),
		"GuardDiscoveryCursor mac/ false c1 listing2 captured",
	})
}

func TestDiscoverNamesTheVisibilityOfASessionOrAPolicy(t *testing.T) {
	tools := twoTools[:1]
	digest := digestOf(t, tools)
	for _, tc := range []struct {
		name, session string
		decision      assistantwire.ToolVisibilityDecision
		revision      string
	}{
		{"a named session's open tools", "s1", open, "c1:guard:catalog_digest=" + digest},
		{"a policy on an unnamed session", "", checked, "c1:guard:catalog_digest=" + digest + visibilityOf(t, checked)},
		{"a policy on a named session", "s1", checked, "c1:guard:catalog_digest=" + digest + visibilityOf(t, checked)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{tc.decision}, tools)
			same(t, "answer", New(h).Discover(t.Context(), "mac", tc.session, false, false, ""), map[string]any{
				"revision":        tc.revision,
				"catalog_digest":  digest,
				"tools":           tools,
				"tool_language":   "en",
				"tool_visibility": tc.decision,
			})
			same(t, "calls", h.recorded(), join(admissionCalls(tc.session, ""), listingCalls(2, tc.session, "c1", tc.decision, "")))
		})
	}
}

func TestDiscoverRevisionFollowsASchemaOnlyChange(t *testing.T) {
	before := []proto.Tool{{Name: "a", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	after := slices.Clone(before)
	after[0].InputSchema = json.RawMessage(`{"type":"integer"}`)
	h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, before, after)
	first := New(h).Discover(t.Context(), "mac", "s1", false, false, "")
	second := New(h).Discover(t.Context(), "mac", "s1", false, false, first["revision"].(string))
	if first["catalog_digest"] == second["catalog_digest"] || first["revision"] == second["revision"] {
		t.Fatalf("schema-only change did not rotate discovery: first=%+v second=%+v", first, second)
	}
	if second["unchanged"] == true || second["catalog_digest"] != digestOf(t, after) || !strings.Contains(second["revision"].(string), ":catalog_digest="+second["catalog_digest"].(string)) {
		t.Fatalf("schema-only refresh has the wrong response: %+v", second)
	}
}

func TestDiscoverForTheAssistantSamplesTheGuardAtAdmission(t *testing.T) {
	h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, twoTools[:1])
	out := New(h).Discover(t.Context(), "mac", "s1", true, false, "")
	digest := digestOf(t, twoTools[:1])
	same(t, "answer", out, map[string]any{
		"revision":        "c1:guard:catalog_digest=" + digest,
		"catalog_digest":  digest,
		"tools":           twoTools[:1],
		"tool_language":   "en",
		"tool_visibility": open,
	})
	same(t, "calls", h.recorded(), []string{
		"DiscoveryContext mac/s1 true",
		"ToolVisibilityDecision mac/s1 true listing1",
		"GuardDeniedForDiscovery mac/s1 listing1",
		"ToolsSnapshot",
		"DiscoveryContext mac/s1 true",
		"CaptureModules listing2",
		"ToolVisibilityDecision mac/s1 true listing2 captured",
		"ToolLanguage listing2 captured",
		fmt.Sprintf("VisibleTools mac/s1 true false %+v en listing2 captured", open),
		"GuardDiscoveryCursor mac/s1 true c1 listing2 captured",
	})
}

func TestDiscoverWithAnOldRevisionMarksEveryContextAndLists(t *testing.T) {
	h := newFakeHost([]string{"c2"}, []assistantwire.ToolVisibilityDecision{open}, twoTools[:1])
	out := New(h).Discover(t.Context(), "mac", "s1", false, false, "c1:guard:catalog_digest=old")
	digest := digestOf(t, twoTools[:1])
	same(t, "answer", out, map[string]any{
		"revision":        "c2:guard:catalog_digest=" + digest,
		"catalog_digest":  digest,
		"tools":           twoTools[:1],
		"tool_language":   "en",
		"tool_visibility": open,
	})
	same(t, "calls", h.recorded(), join(admissionCalls("s1", " revision"), listingCalls(2, "s1", "c2", open, " revision")))
}

func TestDiscoverFailsClosed(t *testing.T) {
	t.Run("at admission", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{failed}, twoTools)
		same(t, "answer", New(h).Discover(t.Context(), "mac", "s1", true, false, "c1"), map[string]any{
			"error":           unavailable,
			"tool_visibility": failed,
		})
		same(t, "calls", h.recorded(), []string{
			"DiscoveryContext mac/s1 true revision",
			"ToolVisibilityDecision mac/s1 true listing1 revision",
			"Lang listing1 revision",
		})
	})
	t.Run("when listing", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open, failed}, twoTools)
		same(t, "answer", New(h).Discover(t.Context(), "mac", "s1", false, false, ""), map[string]any{
			"error":           unavailable,
			"tool_visibility": failed,
		})
		same(t, "calls", h.recorded(), []string{
			"DiscoveryContext mac/s1 false",
			"ToolVisibilityDecision mac/s1 true listing1",
			"ToolsSnapshot",
			"DiscoveryContext mac/s1 false",
			"CaptureModules listing2",
			"ToolVisibilityDecision mac/s1 true listing2 captured",
			"Lang listing2 captured",
		})
	})
}

func TestVisibilityFailureSpeaksTheUsersLanguage(t *testing.T) {
	h := newFakeHost(nil, nil)
	same(t, "answer", New(h).VisibilityFailure(t.Context(), checked), map[string]any{
		"error":           unavailable,
		"tool_visibility": checked,
	})
	same(t, "calls", h.recorded(), []string{"Lang"})
}

func TestDiscoverAnswersAFailedListingWithItsError(t *testing.T) {
	h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, twoTools)
	h.toolsErr = errors.New("state unavailable")
	same(t, "answer", New(h).Discover(t.Context(), "mac", "s1", false, false, ""), map[string]any{"error": "state unavailable"})
	same(t, "calls", h.recorded(), join(admissionCalls("s1", ""), listingCalls(2, "s1", "c1", open, "")[:6]))
}

func TestDiscoverPageRoutineIdentityFailureIsNotCacheable(t *testing.T) {
	identityErr := sessionauth.PageRoutineUnavailable("identity_read", errors.New("identity unavailable"))
	tools := []proto.Tool{
		{Name: "a", Description: "first", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: sessionauth.PageToolName, Description: "dashboard", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "notify_user", Description: "notify", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	for _, stage := range []string{"listing", "cursor"} {
		for _, attested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/attested=%v", stage, attested), func(t *testing.T) {
				h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
				if stage == "listing" {
					h.toolsErr = identityErr
				} else {
					h.cursorErr = identityErr
				}
				ctx := t.Context()
				if attested {
					ctx = sessionauth.WithPageRoutineAttestation(ctx, true, "routine")
				}
				out := New(h).Discover(ctx, "mac", "s1", true, false, "")
				if attested {
					same(t, "answer", out, map[string]any{"error": "identity unavailable"})
					return
				}
				same(t, "answer", out, map[string]any{"tools": tools[:1], "tool_language": "en"})
				if out["revision"] != nil || out["catalog_digest"] != nil || out["error"] != nil {
					t.Fatalf("identity failure produced cacheable discovery metadata: %+v", out)
				}
			})
		}
	}
}

func TestDiscoverAnswersNoToolsAsAnEmptyList(t *testing.T) {
	h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, nil)
	out := New(h).Discover(t.Context(), "mac", "", false, false, "")
	digest := digestOf(t, []proto.Tool{})
	same(t, "answer", out, map[string]any{
		"revision":       "c1:guard:catalog_digest=" + digest,
		"catalog_digest": digest,
		"tools":          []proto.Tool{},
		"tool_language":  "en",
	})
	same(t, "calls", h.recorded(), join(admissionCalls("", ""), listingCalls(2, "", "c1", open, "")))
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"catalog_digest":"` + digest + `","revision":"c1:guard:catalog_digest=` + digest + `","tool_language":"en","tools":[]}`
	if string(raw) != want {
		t.Fatalf("answer:\n got %s\nwant %s", raw, want)
	}
}

func TestDiscoverListsUnderTheListingsOwnDecision(t *testing.T) {
	// The admission's decision only admits the discovery: the list, its revision and the answer's visibility follow
	// the listing's own fresh decision, whether a policy appeared or went away in between.
	tools := twoTools[:1]
	digest := digestOf(t, tools)
	t.Run("a policy set after admission", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open, checked}, tools)
		same(t, "answer", New(h).Discover(t.Context(), "mac", "", false, false, ""), map[string]any{
			"revision":        "c1:guard:catalog_digest=" + digest + visibilityOf(t, checked),
			"catalog_digest":  digest,
			"tools":           tools,
			"tool_language":   "en",
			"tool_visibility": checked,
		})
		same(t, "calls", h.recorded(), join(admissionCalls("", ""), listingCalls(2, "", "c1", checked, "")))
	})
	t.Run("a policy lifted after admission", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{checked, open}, tools)
		same(t, "answer", New(h).Discover(t.Context(), "mac", "", false, false, ""), map[string]any{
			"revision":       "c1:guard:catalog_digest=" + digest,
			"catalog_digest": digest,
			"tools":          tools,
			"tool_language":  "en",
		})
		same(t, "calls", h.recorded(), join(admissionCalls("", ""), listingCalls(2, "", "c1", open, "")))
	})
}

func TestDiscoverWaitsForAChangeAndListsAgain(t *testing.T) {
	h := newFakeHost([]string{"c1", "c2"}, []assistantwire.ToolVisibilityDecision{open}, twoTools[:1], twoTools)
	h.events = make(chan string, 4)
	first := "c1:guard:catalog_digest=" + digestOf(t, twoTools[:1])
	out := discoverAsync(t, h, t.Context(), first, func() {
		select {
		case event := <-h.events:
			if event != "wait" {
				t.Errorf("event %q, want wait", event)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the discovery did not wait")
		}
		close(h.changed)
	})
	digest := digestOf(t, twoTools)
	same(t, "answer", out, map[string]any{
		"revision":        "c2:guard:catalog_digest=" + digest,
		"catalog_digest":  digest,
		"tools":           twoTools[:1],
		"tool_language":   "en",
		"tool_visibility": open,
	})
	same(t, "calls", h.recorded(), join(admissionCalls("s1", " revision"), listingCalls(2, "s1", "c1", open, " revision"),
		[]string{"WatchEvent wait", "Heartbeat"}, listingCalls(3, "s1", "c2", open, " revision")))
}

func TestDiscoverAnswersUnchangedWhenTheListStaysTheSame(t *testing.T) {
	tools := twoTools[:1]
	digest := digestOf(t, tools)
	revision := "c1:guard:catalog_digest=" + digest
	unchanged := map[string]any{"revision": revision, "catalog_digest": digest, "tool_visibility": open, "unchanged": true}
	t.Run("after a heartbeat", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
		h.heartbeat = time.Millisecond
		same(t, "answer", discoverAsync(t, h, t.Context(), revision, nil), unchanged)
		same(t, "calls", h.recorded(), join(admissionCalls("s1", " revision"), listingCalls(2, "s1", "c1", open, " revision"),
			[]string{"WatchEvent wait", "Heartbeat", "WatchEvent heartbeat"}, listingCalls(3, "s1", "c1", open, " revision")))
	})
	t.Run("after a change that leaves it", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
		close(h.changed)
		same(t, "answer", discoverAsync(t, h, t.Context(), revision, nil), unchanged)
		same(t, "calls", h.recorded(), join(admissionCalls("s1", " revision"), listingCalls(2, "s1", "c1", open, " revision"),
			[]string{"WatchEvent wait", "Heartbeat"}, listingCalls(3, "s1", "c1", open, " revision")))
	})
	t.Run("when the caller leaves", func(t *testing.T) {
		h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open}, tools)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		same(t, "answer", discoverAsync(t, h, ctx, revision, nil), unchanged)
		same(t, "calls", h.recorded(), join(admissionCalls("s1", " revision"), listingCalls(2, "s1", "c1", open, " revision"),
			[]string{"WatchEvent wait", "Heartbeat"}))
	})
}

func TestDiscoverTrackChangeRelistsUnderFreshAuthority(t *testing.T) {
	first := "c1:guard:catalog_digest=" + digestOf(t, twoTools[:1])
	for _, tc := range []struct {
		name             string
		assistant, guest bool
		session          string
		wantWatch        bool
	}{
		{"verified caller loses permission", true, false, "s1", true},
		{"guest", true, true, "s1", false},
		{"non assistant", false, false, "s1", false},
		{"no session", true, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost([]string{"c1"}, []assistantwire.ToolVisibilityDecision{open, open, failed}, twoTools[:1])
			// A commit during the first listing must wake the waiter even before
			// it enters select. Do not rotate the global cursor.
			signal := make(chan struct{})
			h.track = WatchTrack(signal, func() bool { return true })
			close(signal)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if !tc.wantWatch {
				cancel()
			}
			out := New(h).Discover(ctx, "mac", tc.session, tc.assistant, tc.guest, first)
			if slices.Contains(h.recorded(), "watch track") != tc.wantWatch {
				t.Fatalf("watch admission: %v", h.recorded())
			}
			if tc.wantWatch {
				if out["error"] == nil || out["tools"] != nil || out["revision"] != nil {
					t.Fatalf("reused stale policy after wake: %v", out)
				}
			} else if out["unchanged"] != true || out["revision"] != first {
				t.Fatalf("ordinary cancellation changed: %v", out)
			}
		})
	}
}
