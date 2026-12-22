package render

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

const testRenderKey = "rnd_test-render-key-0001"

var (
	ctx          = context.Background()
	testNow      = time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	renderCustom = map[wire.CloudCustomActionID]wire.CloudSafety{"trigger_deploy": wire.CloudSafetyConfirm}
)

type fakeRender struct {
	mu       sync.Mutex
	svcs     map[string]map[string]any
	actions  map[string]int
	override func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeRender(t *testing.T) (*fakeRender, *httptest.Server) {
	t.Helper()
	f := &fakeRender{
		svcs: map[string]map[string]any{
			"srv-web0001": {
				"id":           "srv-web0001",
				"name":         "public-api",
				"type":         "web_service",
				"suspended":    "not_suspended",
				"dashboardUrl": "https://dashboard.render.com/web/srv-web0001",
				"serviceDetails": map[string]any{
					"url":          "https://public-api.onrender.com",
					"region":       "oregon",
					"plan":         "starter",
					"runtime":      "docker",
					"numInstances": 2,
				},
			},
			"srv-wrk0002": {
				"id":           "srv-wrk0002",
				"name":         "queue-worker",
				"type":         "background_worker",
				"suspended":    "suspended",
				"dashboardUrl": "https://dashboard.render.com/worker/srv-wrk0002",
				"serviceDetails": map[string]any{
					"region":       "frankfurt",
					"plan":         "standard",
					"runtime":      "go",
					"numInstances": 1,
				},
			},
		},
		actions: map[string]int{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+testRenderKey {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"message":"unauthorized key %s"}`, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			return
		}
		if f.override != nil && f.override(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"cursor": "c1", "service": f.svcs["srv-web0001"]},
				map[string]any{"cursor": "c2", "service": f.svcs["srv-wrk0002"]},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/services/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/services/")
			s, ok := f.svcs[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"service not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(s)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/services/"):
			rest := strings.TrimPrefix(r.URL.Path, "/v1/services/")
			id, op, ok := strings.Cut(rest, "/")
			s, exists := f.svcs[id]
			if !ok || !exists {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"service not found"}`))
				return
			}
			f.actions[id+"/"+op]++
			switch op {
			case "suspend":
				s["suspended"] = "suspended"
				w.WriteHeader(http.StatusAccepted)
			case "resume":
				s["suspended"] = "not_suspended"
				w.WriteHeader(http.StatusAccepted)
			case "restart":
				w.WriteHeader(http.StatusAccepted)
			case "deploys":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"dep-0001","status":"created"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestRenderNewValidation(t *testing.T) {
	if _, err := New(Config{}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("empty: %v", err)
	}
	if _, err := New(Config{Tokens: "bad token with space"}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("bad token: %v", err)
	}
}

func TestRenderInstancesActionsAndIdempotency(t *testing.T) {
	f, srv := newFakeRender(t)
	ad, err := New(Config{
		Tokens:  testRenderKey,
		BaseURL: srv.URL + "/v1",
		Now:     func() time.Time { return testNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, renderCustom, testRenderKey)

	list, err := p.Instances(ctx, wire.CloudInstancesParams{Contribution: "render", Locale: "en", Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := coretest.Valid(t, "cloud.instances", list)
	coretest.NoLeak(t, string(raw), testRenderKey)
	if len(list.Instances) != 2 {
		t.Fatalf("list = %+v", list)
	}

	web := list.Instances[0]
	if web.ID != "srv-web0001" || web.State != wire.CloudInstanceStateRunning || web.Region != "oregon" ||
		!strings.Contains(web.StateDetail, "https://public-api.onrender.com") ||
		!strings.Contains(web.StateDetail, "Web Service") ||
		web.Spec == nil || web.Spec.Size != "starter" || web.Spec.OS != "docker" ||
		!slices.Equal(web.Actions, []wire.CloudActionKind{"stop", "reboot", "sync_ip", "console"}) ||
		!slices.Equal(web.CustomActions, []wire.CloudCustomActionID{"trigger_deploy"}) ||
		web.ConsoleURL != "https://dashboard.render.com/web/srv-web0001" {
		t.Fatalf("web = %+v spec=%+v", web, web.Spec)
	}

	wrk := list.Instances[1]
	if wrk.ID != "srv-wrk0002" || wrk.State != wire.CloudInstanceStateStopped || wrk.Region != "frankfurt" ||
		!strings.Contains(wrk.StateDetail, "Background Worker") ||
		!strings.Contains(wrk.StateDetail, "Suspended") ||
		!slices.Equal(wrk.Actions, []wire.CloudActionKind{"start", "sync_ip", "console"}) ||
		!slices.Equal(wrk.CustomActions, []wire.CloudCustomActionID{"trigger_deploy"}) {
		t.Fatalf("worker = %+v", wrk)
	}

	webRef := wire.CloudInstanceRef{Account: "default", ID: "srv-web0001"}
	wrkRef := wire.CloudInstanceRef{Account: "default", ID: "srv-wrk0002"}

	// Trigger deploy + idempotency.
	dep := wire.CloudActionParams{Instance: webRef, Action: wire.CloudActionKindCustom, Custom: "trigger_deploy", RequestID: "req-dep-1", Locale: "en"}
	for i := 0; i < 2; i++ {
		res, err := p.Action(ctx, dep)
		if err != nil || res.Status != wire.CloudActionStatusAccepted {
			t.Fatalf("trigger_deploy: %+v %v", res, err)
		}
		coretest.Valid(t, "cloud.action", res)
	}
	if f.actions["srv-web0001/deploys"] != 1 {
		t.Fatalf("deploys called %d times", f.actions["srv-web0001/deploys"])
	}

	// Restart, suspend, resume.
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: webRef, Action: wire.CloudActionKindReboot, RequestID: "req-r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: webRef, Action: wire.CloudActionKindStop, RequestID: "req-s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: wrkRef, Action: wire.CloudActionKindStart, RequestID: "req-res1"}); err != nil {
		t.Fatal(err)
	}
	if f.actions["srv-web0001/restart"] != 1 || f.actions["srv-web0001/suspend"] != 1 || f.actions["srv-wrk0002/resume"] != 1 {
		t.Fatalf("actions = %v", f.actions)
	}

	// Verify state updated on read-back.
	in, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: webRef})
	if err != nil || in.State != wire.CloudInstanceStateStopped {
		t.Fatalf("after suspend: %+v %v", in, err)
	}

	// Unsupported actions and snapshots.
	if _, err := p.Action(ctx, wire.CloudActionParams{Instance: webRef, Action: wire.CloudActionKindForceStop, RequestID: "req-fs"}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("force_stop: %v", err)
	}
	if _, err := p.Snapshots(ctx, wire.CloudSnapshotsParams{Instance: webRef}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
		t.Fatalf("snapshots: %v", err)
	}
}

func TestRenderErrorsAndNoLeak(t *testing.T) {
	f, srv := newFakeRender(t)
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"message":"rate limited for %s"}`, testRenderKey)
			return true
		}
		return false
	}
	ad, err := New(Config{Tokens: testRenderKey, BaseURL: srv.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	p := coretest.Provider(ad, renderCustom, testRenderKey)

	_, err = p.Action(ctx, wire.CloudActionParams{Instance: wire.CloudInstanceRef{Account: "default", ID: "srv-web0001"}, Action: wire.CloudActionKindStop, RequestID: "req-429"})
	if coretest.Code(err) != wire.CloudErrorCodeRateLimited {
		t.Fatalf("expected rate_limited, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), testRenderKey)

	// Invalid ID returns not_found without calling Render.
	if _, err := p.Instance(ctx, wire.CloudInstanceParams{Instance: wire.CloudInstanceRef{Account: "default", ID: "../../etc"}}); coretest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Fatalf("bad id: %v", err)
	}

	// Unauthorized echoes key -> redacted, not_signed_in.
	badAd, err := New(Config{Tokens: "rnd_bad-secret-key-9999", BaseURL: srv.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	bp := coretest.Provider(badAd, renderCustom, "rnd_bad-secret-key-9999")
	_, err = bp.Instances(ctx, wire.CloudInstancesParams{Refresh: true})
	if coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Fatalf("expected not_signed_in, got %v", err)
	}
	coretest.NoLeak(t, err.Error(), "rnd_bad-secret-key-9999")
}
