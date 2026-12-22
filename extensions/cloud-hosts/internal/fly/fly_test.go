package fly

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testToken1 = "fo1_test-fly-token-0001"
	testToken2 = "FlyV1 fm2_test-fly-deploy-token-0002"
)

var (
	ctx       = context.Background()
	testNow   = time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	flyCustom = map[wire.CloudCustomActionID]wire.CloudSafety{"suspend": wire.CloudSafetyConfirm}
)

type fakeFly struct {
	mu       sync.Mutex
	state    string
	actions  map[string]int
	override func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeFly(t *testing.T) (*fakeFly, *httptest.Server) {
	t.Helper()
	f := &fakeFly{state: "started", actions: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+testToken1 && auth != testToken2 {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":"invalid token %s"}`, auth)
			return
		}
		if f.override != nil && f.override(w, r) {
			return
		}
		machineJSON := func(id, name, state string) map[string]any {
			return map[string]any{
				"id":          id,
				"name":        name,
				"state":       state,
				"region":      "nrt",
				"instance_id": "inst-1",
				"private_ip":  "fdaa:0:1::2",
				"config": map[string]any{
					"image": "registry.fly.io/my-api:v4",
					"guest": map[string]any{"cpu_kind": "shared", "cpus": 2, "memory_mb": 512},
				},
			}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/apps":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_apps": 1,
				"apps":       []any{map[string]any{"name": "my-api"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/apps/my-api/machines":
			_ = json.NewEncoder(w).Encode([]any{machineJSON("148ed1234", "web-nrt", f.state)})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/apps/my-api/machines/148ed1234":
			_ = json.NewEncoder(w).Encode(machineJSON("148ed1234", "web-nrt", f.state))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/apps/my-api/machines/148ed1234/"):
			op := strings.TrimPrefix(r.URL.Path, "/v1/apps/my-api/machines/148ed1234/")
			f.actions[op]++
			switch op {
			case "start":
				f.state = "started"
			case "stop":
				f.state = "stopped"
			case "suspend":
				f.state = "suspended"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"machine not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestFlyNewValidation(t *testing.T) {
	if _, err := New(Config{}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("empty: %v", err)
	}
	if _, err := New(Config{Tokens: testToken1, Apps: []string{"Bad_App!"}}); coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("bad app: %v", err)
	}
	if _, err := New(Config{Tokens: testToken1, Orgs: []string{"Bad Org!"}}); coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Fatalf("bad org: %v", err)
	}
	ad, err := New(Config{Tokens: "default=" + testToken1 + "\ndeploy=" + testToken2})
	if err != nil {
		t.Fatal(err)
	}
	sv := ad.(*adapter).SecretValues()
	for _, s := range []string{testToken1, testToken2, "fm2_test-fly-deploy-token-0002"} {
		if !slices.Contains(sv, s) {
			t.Fatalf("SecretValues missing %q: %v", s, sv)
		}
	}
}

func TestFlyInstancesStatesActionsAndIdempotency(t *testing.T) {
	f, srv := newFakeFly(t)
	ad, err := New(Config{
		Tokens:  testToken1,
		BaseURL: srv.URL + "/v1",
		Now:     func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, flyCustom, testToken1)

	list, err := p.Instances(ctx, wire.CloudInstancesParams{Contribution: "fly-machines", Locale: "en", Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := coretest.Valid(t, "cloud.instances", list)
	coretest.NoLeak(t, string(raw), testToken1)
	if len(list.Instances) != 1 {
		t.Fatalf("list = %+v", list)
	}
	in := list.Instances[0]
	if in.ID != "my-api/148ed1234" || in.State != wire.CloudInstanceStateRunning || in.Region != "nrt" ||
		!slices.Equal(in.PrivateIps, []string{"fdaa:0:1::2"}) ||
		!strings.Contains(in.StateDetail, "https://my-api.fly.dev") ||
		!strings.Contains(in.StateDetail, "registry.fly.io/my-api:v4") ||
		in.Spec == nil || in.Spec.Cpu != 2 || in.Spec.MemoryMb != 512 || in.Spec.Size != "shared-2x" ||
		!slices.Equal(in.Actions, []wire.CloudActionKind{"stop", "reboot", "sync_ip", "console"}) ||
		!slices.Equal(in.CustomActions, []wire.CloudCustomActionID{"suspend"}) ||
		in.ConsoleURL != "https://fly.io/apps/my-api/machines" {
		t.Fatalf("instance = %+v spec=%+v", in, in.Spec)
	}

	ref := wire.CloudInstanceRef{Account: "default", ID: "my-api/148ed1234"}

	// Suspend with idempotency.
	susp := wire.CloudActionParams{Instance: ref, Action: wire.CloudActionKindCustom, Custom: "suspend", RequestID: "req-susp-1", Locale: "en"}
	for i := 0; i < 2; i++ {
		res, err := p.Action(ctx, susp)
		if err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("suspend: %+v %v", res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	if f.actions["suspend"] != 1 {
		t.Fatalf("suspend called %d times", f.actions["suspend"])
	}

	// Read back suspended state -> stopped with Suspended detail.
	afterSusp, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: ref, Locale: "en"})
	if err != nil || afterSusp.State != wire.CloudInstanceStateStopped || !strings.Contains(afterSusp.StateDetail, "Suspended") ||
		!slices.Equal(afterSusp.Actions, []wire.CloudActionKind{"start", "sync_ip", "console"}) {
		t.Fatalf("after suspend: %+v %v", afterSusp, err)
	}
	coretest.Valid(t, "cloud.instance", afterSusp)

	// Start, reboot, stop.
	for _, tc := range []struct {
		kind wire.CloudActionKind
		op   string
	}{
		{wire.CloudActionKindStart, "start"},
		{wire.CloudActionKindReboot, "restart"},
		{wire.CloudActionKindStop, "stop"},
	} {
		res, err := p.Action(ctx, wire.CloudActionParams{Instance: ref, Action: tc.kind, RequestID: "req-" + wire.CloudRequestID(tc.op), Locale: "en"})
		if err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("%s: %+v %v", tc.op, res, err)
		}
		coretest.Valid(t, "cloud.action", res)
		if f.actions[tc.op] != 1 {
			t.Fatalf("%s count = %d", tc.op, f.actions[tc.op])
		}
	}

	// Unsupported action and snapshots.
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: ref, Action: wire.CloudActionKindHardReset, RequestID: "req-hr"}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("hard_reset: %v", err)
	}
	if _, err := p.Snapshots(ctx, wire.CloudSnapshotsParams{Instance: ref}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("snapshots: %v", err)
	}
}

func TestFlyErrorsAndNoLeak(t *testing.T) {
	f, srv := newFakeFly(t)
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprintf(w, `{"error":"machine already started; auth %s"}`, testToken2)
			return true
		}
		return false
	}
	ad, err := New(Config{Tokens: testToken2, Apps: []string{"my-api"}, BaseURL: srv.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, flyCustom, testToken2, "fm2_test-fly-deploy-token-0002")

	// Explicit apps config bypasses /v1/apps org discovery and works with FlyV1 deploy tokens.
	list, err := p.Instances(ctx, wire.CloudInstancesParams{Refresh: true})
	if err != nil || len(list.Instances) != 1 {
		t.Fatalf("apps-only list: %+v %v", list, err)
	}
	coretest.Valid(t, "cloud.instances", list)

	// 409 conflict maps to invalid_state and leaks no token.
	_, err = p.Action(ctx, wire.CloudActionParams{Instance: wire.CloudInstanceRef{Account: "default", ID: "my-api/148ed1234"}, Action: wire.CloudActionKindStart, RequestID: "req-err-1"})
	if coretest.Code(err) != wire.CloudErrorCodeInvalidState {
		t.Fatalf("expected invalid_state, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), testToken2, "fm2_test-fly-deploy-token-0002")

	// 401 unauthorized maps to not_signed_in and leaks no token.
	badAd, err := New(Config{Tokens: "fo1_wrong-secret-9999", Apps: []string{"my-api"}, BaseURL: srv.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	bp := coretest.Provider(badAd, flyCustom, "fo1_wrong-secret-9999")
	_, err = bp.Instances(ctx, wire.CloudInstancesParams{Refresh: true})
	if coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("expected not_signed_in, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), "fo1_wrong-secret-9999")
}
