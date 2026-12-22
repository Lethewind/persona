package hubconn

// status_test.go replays the hub status parity goldens written by T16271-2 from the built-in Remote at the pinned
// persona commit (../../testdata/parity/hub/status.json), then covers the E2-only mappings (no Mac,
// permission_denied, not_running, not_handed), the nodes.call code mapping, the machines-name cache and the loop.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testMacName = "Studio Mac"
const testMacID = "m-studio"

func fixedClock() func() time.Time {
	return func() time.Time { return time.Date(2026, 12, 4, 14, 16, 26, 0, time.UTC) }
}

func testName() func() string { return func() string { return testMacName } }

// statusGoldenCase is one entry of testdata/parity/hub/status.json.
type statusGoldenCase struct {
	Name   string          `json:"name"`
	Answer json.RawMessage `json:"answer"`
	Status Status          `json:"status"`
	Detail Detail          `json:"detail"`
}

func loadStatusGolden(t *testing.T) []statusGoldenCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "status.json"))
	if err != nil {
		t.Fatalf("read status golden: %v", err)
	}
	var cases []statusGoldenCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatalf("decode status golden: %v", err)
	}
	if len(cases) != 7 {
		t.Fatalf("status golden has %d cases, want 7", len(cases))
	}
	return cases
}

// goldenNodeCaller turns a golden case's "answer" into the NodeCaller boundary: list answers decode into out exactly
// as the hub's nodes.call result would; the error descriptors name the sentinel the node-API mapping returns (the
// same four failures the parity writer fed the built-in Remote).
func goldenNodeCaller(t *testing.T, answer json.RawMessage) NodeCaller {
	t.Helper()
	var envelope struct {
		Error *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(answer, &envelope); err != nil {
		t.Fatalf("decode golden answer envelope: %v", err)
	}
	return func(ctx context.Context, machine, method string, params, out any) error {
		if machine != testMacID {
			t.Errorf("nodes.call machine = %q, want %q", machine, testMacID)
		}
		if method != imessagewire.MethodList {
			t.Errorf("nodes.call method = %q, want %q", method, imessagewire.MethodList)
		}
		if envelope.Error != nil {
			switch envelope.Error.Kind {
			case "offline":
				return ErrOffline
			case "node_too_old":
				return ErrNodeTooOld
			case "no_permission":
				return imessagewire.ErrNoPermission
			case "plain":
				return errors.New(envelope.Error.Message)
			default:
				t.Fatalf("unknown golden error kind %q", envelope.Error.Kind)
				return nil
			}
		}
		return json.Unmarshal(answer, out)
	}
}

// TestStatusParityGolden is the slice's core acceptance: for every golden case the ported Conn produces the exact
// golden Status (LastSync zeroed, as the writer zeroed it) and the Detail fields the app route reads.
func TestStatusParityGolden(t *testing.T) {
	for _, tc := range loadStatusGolden(t) {
		t.Run(tc.Name, func(t *testing.T) {
			c := New(Config{
				Machine: testMacID,
				Name:    testName(),
				Nodes:   goldenNodeCaller(t, tc.Answer),
				Now:     func() time.Time { return time.Time{} },
			})
			c.Check(context.Background())

			got := c.Status(context.Background())
			got.LastSync = time.Time{}
			got.LastEvent = time.Time{}
			want := tc.Status
			want.LastSync = time.Time{}
			want.LastEvent = time.Time{}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Status mismatch (-got +want):\n got: %s\nwant: %s",
					mustJSON(got), mustJSON(want))
			}

			d := c.Detail(context.Background())
			if d.Status != tc.Detail.Status || d.Error != tc.Detail.Error ||
				!reflect.DeepEqual(d.Guide, tc.Detail.Guide) || d.Via != tc.Detail.Via {
				t.Errorf("Detail fields mismatch:\n got: %s\nwant: %s",
					mustJSON(d), mustJSON(tc.Detail))
			}
			if d.Machine != tc.Detail.Machine {
				t.Errorf("Detail.Machine = %q, want %q", d.Machine, tc.Detail.Machine)
			}
			if d.AI != tc.Detail.AI {
				t.Errorf("Detail.AI = %v, want %v", d.AI, tc.Detail.AI)
			}
		})
	}
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return string(b)
}

// TestNewNoMacStartsInSetupState holds the startup race fix: when no Mac is picked, New installs the
// not_configured setup state synchronously, so a connector.status arriving immediately after initialize (before
// Run's asynchronous first Check) already answers the required setup state and words. The production name closure
// for an empty machine id returns "" (MachineNamer.Name("") is ""), so the wire status must also omit account/via
// instead of emitting the malformed " 上的「信息」" suffix.
func TestNewNoMacStartsInSetupState(t *testing.T) {
	for i := 0; i < 100; i++ {
		c := New(Config{Machine: ""}) // no Name injection: the default closure returns cfg.Machine ("")
		st := c.Status(context.Background())
		if st.State != StateNotConfigured || st.Error != noMacText {
			t.Fatalf("iteration %d: immediate status = %+v, want not_configured + %q", i, st, noMacText)
		}
		if st.Account != "" || st.Via != "" {
			t.Fatalf("iteration %d: display fields = account=%q via=%q, want empty", i, st.Account, st.Via)
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if _, ok := wire["account"]; ok {
			t.Fatalf("iteration %d: wire status %s must omit account for an empty Mac name", i, raw)
		}
		if _, ok := wire["via"]; ok {
			t.Fatalf("iteration %d: wire status %s must omit via for an empty Mac name", i, raw)
		}
	}
}

// TestNoMacPicked covers the production configuration with config.machines[0] absent: the setup state and words,
// no nodes.call at all, and the empty-name metadata path (account/via absent from the wire JSON). The production
// Name closure is namer.Name(machineID), which is "" for an empty id; injecting a display name here is not
// production-like and previously masked the malformed " 上的「信息」" via.
func TestNoMacPicked(t *testing.T) {
	var calls atomic.Int32
	c := New(Config{
		Machine: "",
		// Name omitted: New's default closure returns cfg.Machine, the production empty-name path.
		Nodes: func(context.Context, string, string, any, any) error {
			calls.Add(1)
			return nil
		},
		Now: fixedClock(),
	})
	c.Check(context.Background())
	st := c.Status(context.Background())
	if st.State != StateNotConfigured {
		t.Errorf("state = %q, want %q", st.State, StateNotConfigured)
	}
	if st.Error != noMacText {
		t.Errorf("error = %q, want %q", st.Error, noMacText)
	}
	if st.Account != "" || st.Via != "" {
		t.Errorf("display fields: account=%q via=%q, want empty", st.Account, st.Via)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["account"]; ok {
		t.Errorf("settled no-Mac wire status %s must omit account", raw)
	}
	if _, ok := wire["via"]; ok {
		t.Errorf("settled no-Mac wire status %s must omit via", raw)
	}
	if calls.Load() != 0 {
		t.Errorf("no-Mac check made %d nodes.call calls, want 0", calls.Load())
	}
	d := c.Detail(context.Background())
	if d.Status != StateNotConfigured || d.Error != noMacText || d.Machine != "" {
		t.Errorf("Detail = %+v, want not_configured + setup text + empty machine", d)
	}
}

// TestNewErrorMappings covers the E2-only node codes the golden tree does not carry.
func TestNewErrorMappings(t *testing.T) {
	ctx := context.Background()

	t.Run("permission_denied is the pick-a-Mac setup state", func(t *testing.T) {
		c := New(Config{Machine: testMacID, Name: testName(), Nodes: func(context.Context, string, string, any, any) error {
			return ErrNotSwitchedOn
		}})
		c.Check(ctx)
		st := c.Status(ctx)
		if st.State != StateNotConfigured || st.Error != noMacText {
			t.Fatalf("status = %+v, want not_configured + %q", st, noMacText)
		}
	})

	t.Run("not_running is a plain error with the reader sentence", func(t *testing.T) {
		c := New(Config{Machine: testMacID, Name: testName(), Nodes: func(context.Context, string, string, any, any) error {
			return ErrReaderNotRunning
		}})
		c.Check(ctx)
		st := c.Status(ctx)
		want := testMacName + " 上读「信息」的程序还没运行"
		if st.State != StateError || st.Error != want {
			t.Fatalf("status = %+v, want error %q", st, want)
		}
	})

	t.Run("not_handed leaves the last status untouched", func(t *testing.T) {
		healthy := `{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`
		c := New(Config{Machine: testMacID, Name: testName(), Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			return json.Unmarshal([]byte(healthy), out)
		}})
		c.Check(ctx)
		if st := c.Status(ctx); st.State != StateOK {
			t.Fatalf("first check state = %q, want ok", st.State)
		}
		if d := c.Detail(ctx); d.Via != "launchd" {
			t.Fatalf("first detail via = %q, want launchd", d.Via)
		}
		// A content-gate refusal on a status read must not overwrite the healthy status or its guide/via.
		c.nodes = func(context.Context, string, string, any, any) error { return ErrNotHanded }
		c.Check(ctx)
		st := c.Status(ctx)
		if st.State != StateOK || st.Error != "" {
			t.Fatalf("after not_handed status = %+v, want the previous ok status", st)
		}
		if d := c.Detail(ctx); d.Via != "launchd" {
			t.Fatalf("after not_handed detail via = %q, want launchd", d.Via)
		}
	})
}

// TestMapNodeError pins the code-to-sentinel table from the E2 spec, including the message-prefix compatibility
// path and the unwrapped-but-preserving fallback.
func TestMapNodeError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"offline code", &ext.Error{Code: "offline", Message: "machine m-studio is offline"}, ErrOffline},
		{"unknown_method code", &ext.Error{Code: "unknown_method", Message: "unknown method connector.list"}, ErrNodeTooOld},
		{"unknown method message prefix", &ext.Error{Message: "unknown method connector.nope"}, ErrNodeTooOld},
		{"no_permission code", &ext.Error{Code: "no_permission", Message: "denied"}, imessagewire.ErrNoPermission},
		{"no_chat code", &ext.Error{Code: "no_chat", Message: "no such conversation"}, imessagewire.ErrNoChat},
		{"not_handed code", &ext.Error{Code: "not_handed", Message: "hand to persona off"}, ErrNotHanded},
		{"not_running code", &ext.Error{Code: "not_running", Message: "imessage is not running"}, ErrReaderNotRunning},
		{"permission_denied code", &ext.Error{Code: "permission_denied", Message: "not switched on"}, ErrNotSwitchedOn},
		{"plain transport error", errors.New("connection reset"), nil},
		{"nil", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MapNodeError(tc.err)
			if tc.want == nil {
				if tc.err == nil {
					if got != nil {
						t.Fatalf("MapNodeError(nil) = %v, want nil", got)
					}
					return
				}
				if got == nil || got.Error() != tc.err.Error() {
					t.Fatalf("fallback wrap changed the message: got %v want %v", got, tc.err)
				}
				return
			}
			if !errors.Is(got, tc.want) {
				t.Fatalf("MapNodeError(%v) = %v, want errors.Is %v", tc.err, got, tc.want)
			}
		})
	}

	// An unknown coded error stays an *ext.Error (callers can still read the code) with the original words.
	wrapped := MapNodeError(&ext.Error{Code: "weird_code", Message: "simulated node call failure"})
	var coded *ext.Error
	if !errors.As(wrapped, &coded) || coded.Code != "weird_code" {
		t.Fatalf("unknown code lost its *ext.Error: %v", wrapped)
	}
	if wrapped.Error() != "simulated node call failure" {
		t.Fatalf("wrapped message = %q", wrapped.Error())
	}
}

// TestMachineNamerCache covers the machines API lookup, the 10-minute cache and the id fallback on every failure.
func TestMachineNamerCache(t *testing.T) {
	ctx := context.Background()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q, want Bearer test-token", got)
		}
		if r.URL.Path != "/api/v1/machines" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"machines":[{"id":"m-studio","name":"Studio Mac"},{"id":"m-other","name":"Other Mac"}]}`)
	}))
	defer srv.Close()

	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	n := NewMachineNamer(srv.URL, "test-token", WithNamerClock(clock))

	if got := n.Resolve(ctx, testMacID); got != testMacName {
		t.Fatalf("Resolve = %q, want %q", got, testMacName)
	}
	if got := n.Name(testMacID); got != testMacName {
		t.Fatalf("Name = %q, want cached %q", got, testMacName)
	}
	// Inside the 10-minute TTL the cache answers without another request.
	now = now.Add(9 * time.Minute)
	if got := n.Resolve(ctx, testMacID); got != testMacName {
		t.Fatalf("cached Resolve = %q", got)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1 (cache)", requests.Load())
	}
	// Past the TTL it refetches.
	now = now.Add(2 * time.Minute)
	if got := n.Resolve(ctx, testMacID); got != testMacName {
		t.Fatalf("refreshed Resolve = %q", got)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests = %d, want 2 (refresh)", requests.Load())
	}
}

func TestMachineNamerFallback(t *testing.T) {
	ctx := context.Background()

	t.Run("http 500 falls back to id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		if got := n.Resolve(ctx, testMacID); got != testMacID {
			t.Fatalf("Resolve = %q, want id %q", got, testMacID)
		}
	})

	t.Run("bad json falls back to id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `not json`)
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		if got := n.Resolve(ctx, testMacID); got != testMacID {
			t.Fatalf("Resolve = %q, want id", got)
		}
	})

	t.Run("id absent from list falls back to id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"machines":[{"id":"m-other","name":"Other"}]}`)
		}))
		defer srv.Close()
		n := NewMachineNamer(srv.URL, "tok")
		if got := n.Resolve(ctx, testMacID); got != testMacID {
			t.Fatalf("Resolve = %q, want id", got)
		}
	})

	t.Run("unreachable hub falls back to id", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()
		n := NewMachineNamer(url, "tok", WithNamerHTTPClient(&http.Client{Timeout: time.Second}))
		if got := n.Resolve(ctx, testMacID); got != testMacID {
			t.Fatalf("Resolve = %q, want id", got)
		}
	})

	t.Run("no url or token never calls and falls back", func(t *testing.T) {
		n := NewMachineNamer("", "")
		if got := n.Resolve(ctx, testMacID); got != testMacID {
			t.Fatalf("Resolve = %q, want id", got)
		}
		if got := n.Name(testMacID); got != testMacID {
			t.Fatalf("Name = %q, want id", got)
		}
	})
}

// TestMachineOnlinePoke pins the machines.online matching and coalescing.
func TestMachineOnlinePoke(t *testing.T) {
	c := New(Config{Machine: testMacID, Name: testName(), Nodes: func(context.Context, string, string, any, any) error {
		return nil
	}})
	c.MachineOnline("m-other")
	if len(c.poke) != 0 {
		t.Fatal("an online event for another machine must not poke the loop")
	}
	c.MachineOnline(testMacID)
	if len(c.poke) != 1 {
		t.Fatal("the picked Mac's online event must poke the loop")
	}
	c.Refresh()
	if len(c.poke) != 1 {
		t.Fatal("a second poke must coalesce into the buffered signal")
	}
}

// TestRunLoopRunsAndStops shortens the intervals and asserts the loop checks immediately and periodically and exits
// when its context ends.
func TestRunLoopRunsAndStops(t *testing.T) {
	oldOK, oldRetry := checkOK, checkRetry
	checkOK, checkRetry = 15*time.Millisecond, 15*time.Millisecond
	t.Cleanup(func() { checkOK, checkRetry = oldOK, oldRetry })

	var checks atomic.Int32
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			checks.Add(1)
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
		Now: time.Now,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()

	waitUntil(t, func() bool { return checks.Load() >= 3 }, 3*time.Second, "the loop should check several times")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after ctx cancel")
	}
}

func waitUntil(t *testing.T, ok func() bool, timeout time.Duration, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

// TestHandleDispatch checks the raw connector handler's routing and error codes outside the protocol harness.
func TestHandleDispatch(t *testing.T) {
	c := New(Config{
		Machine: testMacID,
		Name:    testName(),
		Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
	})
	ctx := context.Background()
	if _, err := c.Handle(ctx, "status", json.RawMessage(`{"contribution":"imessage"}`)); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, err := c.Handle(ctx, "status", json.RawMessage(`{"contribution":"other"}`)); err == nil {
		t.Fatal("status of another contribution must be no_contribution")
	} else {
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "no_contribution" {
			t.Fatalf("wrong contribution error = %v", err)
		}
	}
	// E4: catalog.list and tools.list are served from the embedded declarations without a Mac call.
	catRes, err := c.Handle(ctx, "catalog.list", json.RawMessage(`{"contribution":"imessage"}`))
	if err != nil {
		t.Fatalf("catalog.list: %v", err)
	}
	cat, ok := catRes.(wire.ConnectorCatalog)
	if !ok || len(cat.Sources) != 1 || len(cat.Sources[0].Tools) != 4 {
		t.Fatalf("catalog.list result = %+v ok=%v", catRes, ok)
	}
	toolsRes, err := c.Handle(ctx, "tools.list", json.RawMessage(`{"contribution":"imessage"}`))
	if err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	tools, ok := toolsRes.(wire.ConnectorTools)
	if !ok || len(tools.Tools) != 3 || tools.Tools[0].Name != toolChats {
		t.Fatalf("tools.list result = %+v ok=%v", toolsRes, ok)
	}
	// A method the connector does not implement stays unknown_method with the full connector name.
	if _, err := c.Handle(ctx, "catalog.nope", json.RawMessage(`{"contribution":"imessage"}`)); err == nil {
		t.Fatal("catalog.nope must be unknown_method")
	} else {
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "unknown_method" || coded.Message != "unknown method connector.catalog.nope" {
			t.Fatalf("catalog.nope error = %+v", err)
		}
	}
	if _, err := c.Handle(ctx, "machines.online", json.RawMessage(`{"contribution":"imessage","machine":"m-studio"}`)); err != nil {
		t.Fatalf("machines.online: %v", err)
	}
	if len(c.poke) != 1 {
		t.Fatal("machines.online for the picked Mac must poke")
	}
}
