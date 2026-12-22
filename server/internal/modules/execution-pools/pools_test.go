package executionpools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModuleManifest(t *testing.T) {
	var m Module
	info := m.Info()
	if info.ID != "execution-pools" || info.Feature != "module.execution-pools" {
		t.Fatalf("manifest = %+v", info)
	}
	if err := m.Register(nil); err != nil {
		t.Fatalf("Register = %v", err)
	}
}

func TestPoolsCRUDRollbackAndLegacyRef(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{{proto.ExecutionPoolConfig{
		ID: "dev", Launcher: "codex", LegacyRef: "tier:dev", Source: proto.PoolSourceExplicit,
	}}}); err != nil {
		t.Fatal(err)
	}
	svc := New(h)

	// Reserved IDs are rejected.
	for _, bad := range []string{"slots", "rollback", "resolve"} {
		if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/"+bad, `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != 400 {
			t.Errorf("PUT reserved %q = %d %s, want 400", bad, code, body)
		}
	}

	// Read role is forbidden from mutating.
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "read"); code != http.StatusForbidden {
		t.Fatalf("read role PUT = %d %s, want 403", code, body)
	}

	// LegacyRef is server-owned: existing kept, client-supplied dropped on new pool.
	savedCustom, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "custom", Launcher: "codex", LegacyRef: "tier:x", Source: "other"}, nil)
	if err != nil || savedCustom.LegacyRef != "" || savedCustom.Source != proto.PoolSourceExplicit {
		t.Fatalf("savedCustom = %+v, err=%v", savedCustom, err)
	}
	savedDev, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "dev", Launcher: "codex", LegacyRef: "tier:other"}, nil)
	if err != nil || savedDev.LegacyRef != "tier:dev" {
		t.Fatalf("savedDev = %+v, err=%v", savedDev, err)
	}

	// Optimistic revision conflict, delete, rollback, undo rollback.
	rev := int64(99)
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "custom", Launcher: "codex"}, &rev); err != errPoolRevision {
		t.Fatalf("stale save err = %v, want errPoolRevision", err)
	}
	if err := svc.deleteExecutionPool(ctx, "custom", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); ok {
		t.Fatal("deleted pool still found")
	}
	if err := svc.rollbackExecutionPools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); !ok {
		t.Fatal("rollback did not restore custom pool")
	}
	if err := svc.rollbackExecutionPools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); ok {
		t.Fatal("second rollback did not undo restore")
	}
}

func TestTopologyAndProjectPlacement(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)

	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [{"id":"empty","name":"Empty","machines":[]}, {"id":"office","name":"Office","machines":["m2"]}],
		"project_routes": [{"id":"secret","name":"Secret","zone":"empty"}, {"id":"site","name":"Site","zone":"office"}]
	}`, "full"); code != 200 {
		t.Fatalf("PUT topology = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/topology", `{"revision":0}`, "full"); code != 409 {
		t.Fatalf("stale topology PUT = %d %s, want 409", code, body)
	}
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != 200 {
		t.Fatalf("PUT pool = %d %s", code, body)
	}

	resEmpty, err := svc.resolveExecutionPool(context.Background(), proto.ExecutionPoolResolveRequest{Pool: "coding", Project: "secret"}, i18n.En)
	if err != nil || resEmpty.Machine != "" || resEmpty.Reason != poolReasonNoReadyMachine {
		t.Fatalf("empty zone resolve = %+v, err=%v", resEmpty, err)
	}
	resOffice, err := svc.resolveExecutionPool(context.Background(), proto.ExecutionPoolResolveRequest{Pool: "coding", Project: "site"}, i18n.En)
	if err != nil || resOffice.Machine != "m2" {
		t.Fatalf("office zone resolve = %+v, err=%v", resOffice, err)
	}
}

func TestReserveConcurrentAtomicCapAndTTLExpiry(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "capped",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 2,
	}, nil); err != nil {
		t.Fatal(err)
	}

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var granted []assistantwire.ExecutionPoolReservationID
	var saturated int
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, id, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "capped"}, i18n.En)
			if err != nil {
				t.Errorf("reserve: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if res.Saturated {
				if id != "" {
					t.Errorf("saturated result minted id %q", id)
				}
				saturated++
				return
			}
			granted = append(granted, id)
		}()
	}
	close(start)
	wg.Wait()
	if len(granted) != 2 || saturated != workers-2 {
		t.Fatalf("granted=%d saturated=%d", len(granted), saturated)
	}
	if !svc.releaseExecutionPoolSlot(granted[0]) || svc.releaseExecutionPoolSlot(granted[0]) {
		t.Fatal("release idempotency failed")
	}
	svc.releaseExecutionPoolSlot(granted[1])

	// TTL automatic reclamation and late-release safety.
	svc.reservationTTL = 40 * time.Millisecond
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "one",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	res1, id1, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || res1.Saturated || id1 == "" {
		t.Fatalf("initial reserve = %+v id=%q err=%v", res1, id1, err)
	}
	resBusy, idBusy, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || !resBusy.Saturated || idBusy != "" {
		t.Fatalf("expected saturated before TTL: %+v id=%q err=%v", resBusy, idBusy, err)
	}
	timeout := time.After(2 * time.Second)
	for h.GroupClaims("pool:one") > 0 {
		select {
		case <-h.claimFreed:
		case <-timeout:
			t.Fatal("timed out waiting for reservation TTL expiry")
		}
	}
	if got := h.GroupClaims("pool:one"); got != 0 {
		t.Fatalf("groupClaims did not expire to 0, got %d", got)
	}
	res2, id2, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || res2.Saturated || id2 == "" {
		t.Fatalf("reclaimed reserve = %+v id=%q err=%v", res2, id2, err)
	}
	if svc.releaseExecutionPoolSlot(id1) {
		t.Fatalf("late release of expired id %q returned true", id1)
	}
	if got := h.GroupClaims("pool:one"); got != 1 {
		t.Fatalf("groupClaims after late expired release = %d, want 1", got)
	}
	svc.releaseExecutionPoolSlot(id2)
	if got := h.GroupClaims("pool:one"); got != 0 {
		t.Fatalf("groupClaims after release = %d, want 0", got)
	}
}

func TestAdmissionLimitAndHandleBus(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "coding",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1", "m2"},
		Spec:               proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m1"},
		MaxConcurrentTasks: 3,
	}, nil); err != nil {
		t.Fatal(err)
	}
	name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "coding", "gw-codex")
	if !ok || name != "pool:coding" || capVal != 3 || !scoped || !slices.Equal(machines, []string{"m1", "m2"}) || !slices.Equal(launchers, []string{"gw-codex"}) {
		t.Fatalf("AdmissionLimit = (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}

	raw, _ := json.Marshal(assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "coding", StickyMachine: "box-2"},
		Lang:    "en",
	})
	out, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolReserve, func(v any) error { return json.Unmarshal(raw, v) })
	if err != nil {
		t.Fatalf("HandleBus reserve: %v", err)
	}
	rr := out.(assistantwire.ExecutionPoolReserveResult)
	if rr.Result.Machine != "m2" || !rr.Result.StickyHit || rr.ReservationID == "" {
		t.Fatalf("HandleBus reserve = %+v", rr)
	}
	relRaw, _ := json.Marshal(assistantwire.ExecutionPoolReleaseParams{ReservationID: rr.ReservationID})
	relOut, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolRelease, func(v any) error { return json.Unmarshal(relRaw, v) })
	if err != nil || !relOut.(assistantwire.ExecutionPoolReleaseResult).Released {
		t.Fatalf("HandleBus release = %+v, err=%v", relOut, err)
	}
}

type declOverrideHost struct {
	*fakeHost
	mu        sync.Mutex
	declCalls int
	lastCtx   context.Context
	override  func(ctx context.Context) execDecl
}

func (dh *declOverrideHost) ExecDecl(ctx context.Context) execDecl {
	dh.mu.Lock()
	dh.declCalls++
	dh.lastCtx = ctx
	dh.mu.Unlock()
	if dh.override != nil {
		return dh.override(ctx)
	}
	return dh.fakeHost.ExecDecl(ctx)
}

func (dh *declOverrideHost) calls() (int, context.Context) {
	dh.mu.Lock()
	defer dh.mu.Unlock()
	return dh.declCalls, dh.lastCtx
}

func TestAdmissionLimitChannelLaunchersAndCountParity(t *testing.T) {
	h := newFakeHost(t)
	h.decl.channels["gw2"] = map[string]bool{"m1": true}
	h.decl.aliases["gw-codex-fast"] = proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}
	h.decl.aliases["gw2-claude"] = proto.ExecutionSpec{Runtime: "claude", Channel: "gw2"}
	h.decl.aliases["gw2-codex"] = proto.ExecutionSpec{Runtime: "codex", Channel: "gw2"}

	ctx := context.Background()
	// Seed pools directly in storage as well as through saveExecutionPool to exercise both saved and unprojected candidates.
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{
		{proto.ExecutionPoolConfig{
			ID:                 "gw-any",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{"m1"},
			Spec:               proto.ExecutionSpec{Channel: "gw", Model: "m1"},
			MaxConcurrentTasks: 2,
		}},
		{proto.ExecutionPoolConfig{
			ID:         "multi-gw",
			Kind:       proto.ExecutionPoolNode,
			MemberMode: proto.PoolMembersExplicit,
			Machines:   []string{"m1"},
			Candidates: []proto.ExecutionPoolCandidate{
				{Spec: proto.ExecutionSpec{Channel: "gw", Model: "m1"}},
				{Spec: proto.ExecutionSpec{Channel: "gw2", Model: "m1"}},
			},
			MaxConcurrentTasks: 3,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "gw-codex-unprojected",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{"m1"},
			Spec:               proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m1"},
			MaxConcurrentTasks: 1,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "native-claude",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{"m1"},
			Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
			MaxConcurrentTasks: 2,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "runtime-only-claude",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{"m1"},
			Spec:               proto.ExecutionSpec{Runtime: "claude"},
			MaxConcurrentTasks: 2,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	svc := New(h)

	// 1. Single-channel multi-launcher pool expands all sibling launchers regardless of caller launcher.
	wantGwAny := []string{"gw-claude", "gw-codex", "gw-codex-fast"}
	for _, caller := range []string{"gw-claude", "gw-codex", "gw-codex-fast", ""} {
		name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "gw-any", caller)
		if !ok || name != "pool:gw-any" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, wantGwAny) {
			t.Fatalf("gw-any caller=%q: got (%q, %v, %v, %v, %d, %v), want (%q, %v, [m1], true, 2, true)", caller, name, launchers, machines, scoped, capVal, ok, "pool:gw-any", wantGwAny)
		}
		if slices.Contains(launchers, "claude") || slices.Contains(launchers, "codex") {
			t.Fatalf("gw-any polluted with native runtime: %v", launchers)
		}
	}

	// 2. Multi-channel candidate pool expands and deduplicates every channel's launchers across candidates.
	wantMulti := []string{"gw-claude", "gw-codex", "gw-codex-fast", "gw2-claude", "gw2-codex"}
	for _, caller := range []string{"gw-claude", "gw2-codex", ""} {
		name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "multi-gw", caller)
		if !ok || name != "pool:multi-gw" || capVal != 3 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, wantMulti) {
			t.Fatalf("multi-gw caller=%q: got (%q, %v, %v, %v, %d, %v), want (%q, %v, [m1], true, 3, true)", caller, name, launchers, machines, scoped, capVal, ok, "pool:multi-gw", wantMulti)
		}
		if slices.Contains(launchers, "claude") || slices.Contains(launchers, "codex") {
			t.Fatalf("multi-gw polluted with native runtime: %v", launchers)
		}
	}

	// 3. Gateway channel with explicit runtime includes only matching gateway launchers and never native runtime.
	wantGwCodex := []string{"gw-codex", "gw-codex-fast"}
	for _, caller := range []string{"gw-codex", "gw-codex-fast", ""} {
		name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "gw-codex-unprojected", caller)
		if !ok || name != "pool:gw-codex-unprojected" || capVal != 1 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, wantGwCodex) {
			t.Fatalf("gw-codex-unprojected caller=%q: got (%q, %v, %v, %v, %d, %v), want (%q, %v, [m1], true, 1, true)", caller, name, launchers, machines, scoped, capVal, ok, "pool:gw-codex-unprojected", wantGwCodex)
		}
		if slices.Contains(launchers, "codex") || slices.Contains(launchers, "gw-claude") {
			t.Fatalf("gw-codex-unprojected leaked unrelated launcher: %v", launchers)
		}
	}

	// 4. Native channel resolves to the native launcher and does not pull in gateway launchers.
	name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "native-claude", "claude")
	if !ok || name != "pool:native-claude" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"claude"}) {
		t.Fatalf("native-claude: got (%q, %v, %v, %v, %d, %v), want (pool:native-claude, [claude], [m1], true, 2, true)", name, launchers, machines, scoped, capVal, ok)
	}

	// 5. Empty-channel runtime-only candidate keeps the original runtime fallback plus caller launcher.
	name, launchers, machines, scoped, capVal, ok = svc.AdmissionLimit(ctx, "runtime-only-claude", "")
	if !ok || name != "pool:runtime-only-claude" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"claude"}) {
		t.Fatalf("runtime-only-claude caller=\"\": got (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}
	name, launchers, machines, scoped, capVal, ok = svc.AdmissionLimit(ctx, "runtime-only-claude", "gw-claude")
	if !ok || name != "pool:runtime-only-claude" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"claude", "gw-claude"}) {
		t.Fatalf("runtime-only-claude caller=gw-claude: got (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}

	// 5b. Saved runtime-optional + mixed candidates through saveExecutionPool keep deduplicated channel expansion.
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:         "saved-mixed",
		Kind:       proto.ExecutionPoolNode,
		MemberMode: proto.PoolMembersExplicit,
		Machines:   []string{"m1"},
		Candidates: []proto.ExecutionPoolCandidate{
			{Launcher: "gw-codex"},
			{Spec: proto.ExecutionSpec{Channel: "gw", Model: "m1"}},
			{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"}},
		},
		MaxConcurrentTasks: 2,
	}, nil); err != nil {
		t.Fatalf("saveExecutionPool saved-mixed: %v", err)
	}
	wantMixed := []string{"gw-codex", "gw-claude", "gw-codex-fast", "claude"}
	if name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "saved-mixed", "gw-claude"); !ok || name != "pool:saved-mixed" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, wantMixed) {
		t.Fatalf("saved-mixed: got (%q, %v, %v, %v, %d, %v), want (%q, %v, [m1], true, 2, true)", name, launchers, machines, scoped, capVal, ok, "pool:saved-mixed", wantMixed)
	}

	// 6. Cross-check parity with countPoolActiveTasks across the same pools and working sessions.
	allProbeSessions := []proto.Session{
		{State: proto.StateWorking, Launcher: "claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "codex", Agent: "codex"},
		{State: proto.StateWorking, Launcher: "gw-claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "gw-codex", Agent: "codex"},
		{State: proto.StateWorking, Launcher: "gw-codex-fast", Agent: "codex"},
		{State: proto.StateWorking, Launcher: "gw2-claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "gw2-codex", Agent: "codex"},
	}
	for _, poolID := range []string{"gw-any", "multi-gw", "gw-codex-unprojected", "native-claude"} {
		ep, found := svc.lookupEffectivePool(ctx, poolID)
		if !found {
			t.Fatalf("lookupEffectivePool(%q) not found", poolID)
		}
		_, admLaunchers, _, _, _, ok := svc.AdmissionLimit(ctx, poolID, "")
		if !ok {
			t.Fatalf("AdmissionLimit(%q) unexpectedly false", poolID)
		}
		for _, sess := range allProbeSessions {
			h.sessions["m1"] = []proto.Session{sess}
			gotCount := svc.countPoolActiveTasks(ctx, ep.config)
			wantCount := 0
			if slices.Contains(admLaunchers, sess.Launcher) {
				wantCount = 1
			}
			if gotCount != wantCount {
				t.Fatalf("pool=%s session.Launcher=%s: countPoolActiveTasks=%d, want %d (AdmissionLimit=%v)",
					poolID, sess.Launcher, gotCount, wantCount, admLaunchers)
			}
		}
	}

	// 7. Concurrent AdmissionLimit calls under -race stay deterministic and race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, got, machines, scoped, _, ok := svc.AdmissionLimit(ctx, "multi-gw", "gw2-codex")
				if !ok || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(got, wantMulti) {
					t.Errorf("concurrent AdmissionLimit = (%v, %v, %v, %v), want (%v, [m1], true, true)", got, machines, scoped, ok, wantMulti)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestAdmissionLimitNilAndEmptyExecDeclSafety(t *testing.T) {
	type ctxKey struct{}
	baseCtx := context.WithValue(context.Background(), ctxKey{}, "trace-admission")

	seedPools := func(t *testing.T, h *fakeHost) {
		t.Helper()
		if err := h.settings.PutSetting(baseCtx, execPoolsKey, []storedExecutionPool{
			{proto.ExecutionPoolConfig{
				ID:         "gw-codex-pool",
				Kind:       proto.ExecutionPoolNode,
				MemberMode: proto.PoolMembersExplicit,
				Machines:   []string{"m1"},
				Candidates: []proto.ExecutionPoolCandidate{
					{Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}},
					{Spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw2"}},
				},
				MaxConcurrentTasks: 2,
			}},
			{proto.ExecutionPoolConfig{
				ID:                 "native-codex",
				Kind:               proto.ExecutionPoolNode,
				MemberMode:         proto.PoolMembersExplicit,
				Machines:           []string{"m1"},
				Spec:               proto.ExecutionSpec{Runtime: "codex", Channel: "native:codex"},
				MaxConcurrentTasks: 2,
			}},
			{proto.ExecutionPoolConfig{
				ID:                 "shell-pool",
				Kind:               proto.ExecutionPoolNode,
				MemberMode:         proto.PoolMembersExplicit,
				Machines:           []string{"m1"},
				Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("custom-claude")},
				MaxConcurrentTasks: 2,
			}},
			{proto.ExecutionPoolConfig{
				ID:                 "explicit-pool",
				Kind:               proto.ExecutionPoolNode,
				MemberMode:         proto.PoolMembersExplicit,
				Machines:           []string{"m1"},
				Launcher:           "gw-codex",
				MaxConcurrentTasks: 2,
			}},
			{proto.ExecutionPoolConfig{
				ID:                 "runtime-only",
				Kind:               proto.ExecutionPoolNode,
				MemberMode:         proto.PoolMembersExplicit,
				Machines:           []string{"m1"},
				Spec:               proto.ExecutionSpec{Runtime: "codex"},
				MaxConcurrentTasks: 2,
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name     string
		override func(context.Context) execDecl
	}{
		{name: "nil_decl", override: func(context.Context) execDecl { return nil }},
		{name: "empty_decl", override: func(context.Context) execDecl { return &fakeDecl{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newFakeHost(t)
			seedPools(t, base)
			dh := &declOverrideHost{fakeHost: base, override: tc.override}
			svc := New(dh)

			// Explicit-launcher and empty-channel runtime pools do not invoke ExecDecl.
			if _, launchers, machines, scoped, _, ok := svc.AdmissionLimit(baseCtx, "explicit-pool", ""); !ok || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"gw-codex"}) {
				t.Fatalf("explicit-pool = (%v, %v, %v, %v)", launchers, machines, scoped, ok)
			}
			if _, launchers, machines, scoped, _, ok := svc.AdmissionLimit(baseCtx, "runtime-only", ""); !ok || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"codex"}) {
				t.Fatalf("runtime-only = (%v, %v, %v, %v)", launchers, machines, scoped, ok)
			}
			if calls, _ := dh.calls(); calls != 0 {
				t.Fatalf("ExecDecl called %d times for non-channel pools, want 0", calls)
			}

			// Multi-candidate gateway pool loads ExecDecl once with the caller ctx and never falls back to native "codex".
			name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(baseCtx, "gw-codex-pool", "gw-codex")
			if !ok || name != "pool:gw-codex-pool" || capVal != 2 || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"gw-codex"}) {
				t.Fatalf("gw-codex-pool with caller launcher = (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
			}
			if calls, gotCtx := dh.calls(); calls != 1 || gotCtx != baseCtx {
				t.Fatalf("ExecDecl calls=%d ctx=%v, want 1 and caller ctx", calls, gotCtx)
			}
			if name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(baseCtx, "gw-codex-pool", ""); ok || name != "" || len(launchers) != 0 || len(machines) != 0 || scoped || capVal != 0 {
				t.Fatalf("gw-codex-pool without caller launcher = (%q, %v, %v, %v, %d, %v), want empty/false", name, launchers, machines, scoped, capVal, ok)
			}

			// Native channel and shell channel degrade cleanly to their implied launcher names.
			if _, launchers, machines, scoped, _, ok := svc.AdmissionLimit(baseCtx, "native-codex", ""); !ok || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"codex"}) {
				t.Fatalf("native-codex = (%v, %v, %v, %v), want ([codex], [m1], true, true)", launchers, machines, scoped, ok)
			}
			if _, launchers, machines, scoped, _, ok := svc.AdmissionLimit(baseCtx, "shell-pool", ""); !ok || !scoped || !slices.Equal(machines, []string{"m1"}) || !slices.Equal(launchers, []string{"custom-claude"}) {
				t.Fatalf("shell-pool = (%v, %v, %v, %v), want ([custom-claude], [m1], true, true)", launchers, machines, scoped, ok)
			}

			// countPoolActiveTasks also stays panic-free and never counts native codex sessions against gw-codex-pool.
			base.sessions["m1"] = []proto.Session{
				{State: proto.StateWorking, Launcher: "codex", Agent: "codex"},
				{State: proto.StateWorking, Launcher: "", Agent: "codex"},
			}
			epGw, _ := svc.lookupEffectivePool(baseCtx, "gw-codex-pool")
			if got := svc.countPoolActiveTasks(baseCtx, epGw.config); got != 0 {
				t.Fatalf("gw-codex-pool countPoolActiveTasks with native sessions = %d, want 0", got)
			}
			epNative, _ := svc.lookupEffectivePool(baseCtx, "native-codex")
			if got := svc.countPoolActiveTasks(baseCtx, epNative.config); got != 2 {
				t.Fatalf("native-codex countPoolActiveTasks with native sessions = %d, want 2", got)
			}
		})
	}
}

func TestDefaultPoolFallbackAllowedMachinesAndHTTPGuards(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	// 1a. Invalid or reserved ProjectRoute.DefaultPool is rejected on topology save.
	for _, badPool := range []string{"../bad", "rollback"} {
		body := `{"zones":[{"id":"office","machines":["m2"]}],"project_routes":[{"id":"site","zone":"office","default_pool":"` + badPool + `"}]}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", body, "full"); code != http.StatusBadRequest {
			t.Fatalf("PUT topology with default_pool=%q = %d %s, want 400", badPool, code, resp)
		}
	}

	// 1b. Valid ProjectRoute.DefaultPool resolves when Pool is omitted, and blank AllowedMachines fails closed.
	if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, resp)
	}
	if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"zones": [{"id":"office","machines":["m2"]}],
		"project_routes": [{"id":"site","zone":"office","default_pool":"coding"}]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, resp)
	}
	resProj, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Project: "site"}, i18n.En)
	if err != nil || resProj.PoolID != "coding" || resProj.Machine != "m2" || resProj.MatchedProject != "site" {
		t.Fatalf("resolveExecutionPool via DefaultPool = %+v, err=%v", resProj, err)
	}
	resBlankAllow, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:            "coding",
		AllowedMachines: []string{"   "},
	}, i18n.En)
	if err != nil || resBlankAllow.Machine != "" || resBlankAllow.Reason != poolReasonNoReadyMachine {
		t.Fatalf("blank AllowedMachines fell open: %+v, err=%v", resBlankAllow, err)
	}

	// 2. Multi-value RoleHeader cannot bypass fullRole; blank/duplicate ?revision= fails with 400.
	mux := http.NewServeMux()
	svc.Routes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) })
	for _, roles := range [][]string{{"", "read"}, {"full", "read"}} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/execution/pools/coding", strings.NewReader(`{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`))
		req.Header[assistantwire.RoleHeader] = roles
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("roles=%v: status=%d, want 403", roles, rec.Code)
		}
	}
	for _, badQuery := range []string{"?revision=", "?revision=1&revision=1"} {
		if code, resp := callRoute(t, svc, http.MethodDelete, "/api/v1/execution/pools/coding"+badQuery, "", "full"); code != http.StatusBadRequest {
			t.Fatalf("DELETE %s = %d %s, want 400", badQuery, code, resp)
		}
	}

	// 3. Trailing JSON tokens fail with 400; chunked empty body (ContentLength == -1) on rollback succeeds.
	if code, resp := callRoute(t, svc, http.MethodPost, "/api/v1/execution/pools/rollback", `{"revision":1}{}`, "full"); code != http.StatusBadRequest {
		t.Fatalf("trailing JSON rollback = %d %s, want 400", code, resp)
	}
	chunkedReq := httptest.NewRequest(http.MethodPost, "/api/v1/execution/pools/rollback", io.NopCloser(strings.NewReader("")))
	chunkedReq.ContentLength = -1
	chunkedReq.Header.Set(assistantwire.RoleHeader, "full")
	chunkedRec := httptest.NewRecorder()
	mux.ServeHTTP(chunkedRec, chunkedReq)
	if chunkedRec.Code != http.StatusOK {
		t.Fatalf("chunked empty rollback = %d %s, want 200", chunkedRec.Code, chunkedRec.Body.String())
	}
}

func TestCountPoolActiveTasksRespectsLauncherScope(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "gw-pool",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Launcher:           "gw-claude",
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "native-pool",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "any-claude",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude"},
		MaxConcurrentTasks: 2,
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Native claude sessions (explicit or empty launcher) must not saturate a gw-claude pool.
	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "", Agent: "claude"},
	}
	res, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "gw-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if res.ActiveTasks != 0 || res.Saturated {
		t.Fatalf("gw-pool counted sessions from other launchers: active=%d saturated=%v", res.ActiveTasks, res.Saturated)
	}
	reserved, resID, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "gw-pool"}, i18n.En)
	if err != nil || reserved.Saturated || resID == "" {
		t.Fatalf("gw-pool reserve blocked by other launcher: %+v id=%q err=%v", reserved, resID, err)
	}
	svc.releaseExecutionPoolSlot(resID)

	// A gw-claude session must not saturate native-pool, while a blank-launcher native session still counts.
	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-claude", Agent: "claude"},
	}
	resNative, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "native-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resNative.ActiveTasks != 0 || resNative.Saturated {
		t.Fatalf("native-pool counted gw-claude session: active=%d saturated=%v", resNative.ActiveTasks, resNative.Saturated)
	}

	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "", Agent: "claude"},
	}
	resNative, err = svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "native-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resNative.ActiveTasks != 1 || !resNative.Saturated {
		t.Fatalf("native-pool missed blank-launcher native session: active=%d saturated=%v", resNative.ActiveTasks, resNative.Saturated)
	}

	// A runtime-only pool (no launcher) still counts working sessions across all launchers of that runtime.
	resAny, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "any-claude"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resAny.ActiveTasks != 2 || !resAny.Saturated {
		t.Fatalf("runtime-only pool count = %d saturated=%v, want 2 true", resAny.ActiveTasks, resAny.Saturated)
	}
}

type hookSettings struct {
	base *fakeSettings
	on   func(key string)
}

func (hs *hookSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	ok, err := hs.base.Setting(ctx, key, out)
	if hs.on != nil {
		hs.on(key)
	}
	return ok, err
}

func (hs *hookSettings) PutSetting(ctx context.Context, key string, v any) error {
	return hs.base.PutSetting(ctx, key, v)
}

type hookHost struct {
	*fakeHost
	store settingsStore
}

func (hh *hookHost) Settings() settingsStore { return hh.store }

func TestPoolCatalogStaleReadDoesNotOverwriteNewerWrite(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{{proto.ExecutionPoolConfig{
		ID: "stale-pool", Launcher: "codex", Source: proto.PoolSourceExplicit,
	}}}); err != nil {
		t.Fatal(err)
	}

	readCaptured := make(chan struct{})
	releaseRead := make(chan struct{})
	var (
		hookMu  sync.Mutex
		blocked bool
	)
	hs := &hookSettings{
		base: h.settings,
		on: func(key string) {
			if key != execPoolsKey {
				return
			}
			hookMu.Lock()
			if blocked {
				hookMu.Unlock()
				return
			}
			blocked = true
			hookMu.Unlock()
			close(readCaptured)
			<-releaseRead
		},
	}
	svc := New(&hookHost{fakeHost: h, store: hs})

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_, _ = svc.lookupEffectivePool(ctx, "stale-pool")
	}()

	<-readCaptured
	if err := svc.deleteExecutionPool(ctx, "stale-pool", nil); err != nil {
		t.Fatalf("deleteExecutionPool: %v", err)
	}
	close(releaseRead)
	<-readerDone

	if p, ok := svc.lookupEffectivePool(ctx, "stale-pool"); ok {
		t.Fatalf("stale catalog read overwrote newer delete in cache: got %+v", p.config)
	}
}

func TestExecutionPoolCatalogViewConsistentWithConcurrentMutations(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	hs := &hookSettings{
		base: h.settings,
		on: func(key string) {
			if key == execPoolStateKey {
				runtime.Gosched()
			}
		},
	}
	svc := New(&hookHost{fakeHost: h, store: hs})

	const rounds = 80
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			view, err := svc.executionPoolCatalogView(ctx)
			if err != nil {
				t.Errorf("executionPoolCatalogView: %v", err)
				return
			}
			wantPools := int(view.Revision % 2)
			if len(view.Pools) != wantPools {
				t.Errorf("torn catalog view: revision=%d has %d pools, want %d", view.Revision, len(view.Pools), wantPools)
				return
			}
		}
	}()

	for range rounds {
		if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
			ID: "toggle", Launcher: "codex",
		}, nil); err != nil {
			t.Fatalf("saveExecutionPool: %v", err)
		}
		if err := svc.deleteExecutionPool(ctx, "toggle", nil); err != nil {
			t.Fatalf("deleteExecutionPool: %v", err)
		}
	}
	close(done)
	wg.Wait()
}

func TestSaveExecutionPoolNormalizesChannelModelAndRejectsUnknownChannelDefault(t *testing.T) {
	h := newFakeHost(t)
	h.decl.channels["gw"] = map[string]bool{"m-base": true}
	h.decl.normalized = map[string]map[string]fakeModelMatch{
		"gw": {
			"m-base-high": {canonical: "m-base", suffixEffort: "high"},
		},
	}
	svc := New(h)
	ctx := context.Background()

	// 1. Runtime-optional channel candidate with an effort-suffixed model normalizes to canonical + effort.
	saved, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:         "gw-norm",
		Kind:       proto.ExecutionPoolNode,
		MemberMode: proto.PoolMembersExplicit,
		Machines:   []string{"m1"},
		Candidates: []proto.ExecutionPoolCandidate{
			{Spec: proto.ExecutionSpec{Channel: "gw", Model: "m-base-high"}},
			{Spec: proto.ExecutionSpec{Channel: "gw", Model: "m-base-high", Effort: "low"}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("saveExecutionPool gw-norm: %v", err)
	}
	if got := saved.Candidates[0].Spec; got.Model != "m-base" || got.Effort != "high" {
		t.Fatalf("candidate 0 spec = %+v, want model=m-base effort=high", got)
	}
	if got := saved.Candidates[1].Spec; got.Model != "m-base" || got.Effort != "low" {
		t.Fatalf("candidate 1 spec = %+v, want explicit effort preserved (low)", got)
	}

	// 2. model="default" on an unknown channel is rejected instead of silently clearing model.
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:         "gw-unknown",
		Kind:       proto.ExecutionPoolNode,
		MemberMode: proto.PoolMembersExplicit,
		Machines:   []string{"m1"},
		Candidates: []proto.ExecutionPoolCandidate{
			{Spec: proto.ExecutionSpec{Channel: "does-not-exist", Model: "default"}},
		},
	}, nil); err == nil {
		t.Fatal("expected unknown channel with model=default to be rejected")
	}
}

func TestResolveProjectPlacementPrefersMostSpecificMatch(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [
			{"id": "general", "name": "General", "machines": ["m1"]},
			{"id": "secure", "name": "Secure", "machines": ["m2"]}
		],
		"project_routes": [
			{"id": "work-secret", "name": "Work Secret", "match": "/repo/work/secret", "zone": "secure"},
			{"id": "work", "name": "Work", "match": "/repo/work", "zone": "general"}
		]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, body)
	}

	// Child path must match the more specific /repo/work/secret route instead of being shadowed by "work".
	resSecret, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "/repo/work/secret/service",
	}, i18n.En)
	if err != nil || resSecret.MatchedProject != "work-secret" || resSecret.Machine != "m2" {
		t.Fatalf("child path resolve = %+v, err=%v; want MatchedProject=work-secret Machine=m2", resSecret, err)
	}

	// Sibling path under parent still resolves to the broader parent route.
	resGeneral, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "/repo/work/public",
	}, i18n.En)
	if err != nil || resGeneral.MatchedProject != "work" || resGeneral.Machine != "m1" {
		t.Fatalf("parent path resolve = %+v, err=%v; want MatchedProject=work Machine=m1", resGeneral, err)
	}

	// Exact route ID match continues to take precedence.
	resExact, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "work",
	}, i18n.En)
	if err != nil || resExact.MatchedProject != "work" || resExact.Machine != "m1" {
		t.Fatalf("exact id resolve = %+v, err=%v; want MatchedProject=work Machine=m1", resExact, err)
	}
}

func TestAdmissionLimitMachineScopeAndAliasDeduplication(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()

	// Seed explicit, auto_matching, empty-explicit, and alias-bearing pools directly in storage.
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{
		{proto.ExecutionPoolConfig{
			ID:                 "pool-explicit",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{" box-2 ", "m2", "box-2", "offline-host", ""},
			Launcher:           "gw-codex",
			MaxConcurrentTasks: 2,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "pool-auto",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersAutoMatching,
			Machines:           []string{"m1"},
			Launcher:           "gw-codex",
			MaxConcurrentTasks: 4,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "pool-empty-explicit",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           nil,
			Launcher:           "gw-codex",
			MaxConcurrentTasks: 2,
		}},
		{proto.ExecutionPoolConfig{
			ID:                 "pool-inferred-explicit",
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         "",
			Machines:           []string{"box-1"},
			Launcher:           "gw-codex",
			MaxConcurrentTasks: 3,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	svc := New(h)

	// 1. Explicit pool resolves display names, deduplicates aliases, preserves unknown/offline trimmed names.
	name, launchers, machines, scoped, capVal, ok := svc.AdmissionLimit(ctx, "pool-explicit", "gw-codex")
	if !ok || name != "pool:pool-explicit" || capVal != 2 || !scoped || !slices.Equal(launchers, []string{"gw-codex"}) || !slices.Equal(machines, []string{"m2", "offline-host"}) {
		t.Fatalf("pool-explicit = (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}

	// 2. auto_matching pool stays unscoped (machineScoped=false, machines=nil).
	name, launchers, machines, scoped, capVal, ok = svc.AdmissionLimit(ctx, "pool-auto", "gw-codex")
	if !ok || name != "pool:pool-auto" || capVal != 4 || scoped || len(machines) != 0 || !slices.Equal(launchers, []string{"gw-codex"}) {
		t.Fatalf("pool-auto = (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}

	// 3. Explicit pool with 0 machines still reports machineScoped=true and machines=nil (never degrades to unscoped).
	name, launchers, machines, scoped, capVal, ok = svc.AdmissionLimit(ctx, "pool-empty-explicit", "gw-codex")
	if !ok || name != "pool:pool-empty-explicit" || capVal != 2 || !scoped || len(machines) != 0 || !slices.Equal(launchers, []string{"gw-codex"}) {
		t.Fatalf("pool-empty-explicit = (%q, %v, %v, %v, %d, %v)", name, launchers, machines, scoped, capVal, ok)
	}

	// 4. Empty member_mode with non-empty machines normalizes to explicit and resolves aliases.
	name, _, machines, scoped, capVal, ok = svc.AdmissionLimit(ctx, "pool-inferred-explicit", "gw-codex")
	if !ok || name != "pool:pool-inferred-explicit" || capVal != 3 || !scoped || !slices.Equal(machines, []string{"m1"}) {
		t.Fatalf("pool-inferred-explicit = (%q, %v, %v, %d, %v)", name, machines, scoped, capVal, ok)
	}

	// 5. countPoolActiveTasks uses the exact same display-name resolution & deduplication (no miss on display name, no double count on alias+ID).
	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-codex", Agent: "codex"},
		{State: proto.StateWorking, Launcher: "gw-codex", Agent: "codex"},
	}
	h.sessions["m2"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-codex", Agent: "codex"},
	}
	epExplicit, _ := svc.lookupEffectivePool(ctx, "pool-explicit")
	if got := svc.countPoolActiveTasks(ctx, epExplicit.config); got != 1 {
		t.Fatalf("pool-explicit countPoolActiveTasks = %d, want 1 (resolved & deduped m2, ignoring m1)", got)
	}
	epInferred, _ := svc.lookupEffectivePool(ctx, "pool-inferred-explicit")
	if got := svc.countPoolActiveTasks(ctx, epInferred.config); got != 2 {
		t.Fatalf("pool-inferred-explicit countPoolActiveTasks = %d, want 2 (resolved box-1 -> m1)", got)
	}
	epAuto, _ := svc.lookupEffectivePool(ctx, "pool-auto")
	if got := svc.countPoolActiveTasks(ctx, epAuto.config); got != 3 {
		t.Fatalf("pool-auto countPoolActiveTasks = %d, want 3 (all machines)", got)
	}
	epEmpty, _ := svc.lookupEffectivePool(ctx, "pool-empty-explicit")
	if got := svc.countPoolActiveTasks(ctx, epEmpty.config); got != 0 {
		t.Fatalf("pool-empty-explicit countPoolActiveTasks = %d, want 0", got)
	}

	// 6. Nil host in countPoolActiveTasks stays panic-free even for explicit pools with non-empty machines.
	if got := New(nil).countPoolActiveTasks(ctx, proto.ExecutionPoolConfig{
		Kind:       proto.ExecutionPoolNode,
		MemberMode: proto.PoolMembersExplicit,
		Machines:   []string{"m1"},
		Launcher:   "gw-codex",
	}); got != 0 {
		t.Fatalf("nil-host countPoolActiveTasks = %d, want 0", got)
	}

	// 7. normalizePoolConfig trims/drops whitespace-only machines before inferring member_mode.
	normWS := normalizePoolConfig(proto.ExecutionPoolConfig{
		ID:         "ws-machines",
		Kind:       proto.ExecutionPoolNode,
		MemberMode: "",
		Machines:   []string{"", "   "},
		Launcher:   "gw-codex",
	})
	if normWS.MemberMode != proto.PoolMembersAutoMatching || len(normWS.Machines) != 0 {
		t.Fatalf("normalizePoolConfig whitespace machines = mode=%q machines=%v, want auto_matching/empty", normWS.MemberMode, normWS.Machines)
	}

	// 8. Alias/ID namespace parity across pool.Machines, req.AllowedMachines, and topology project_routes.
	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"zones": [{"id": "zone-b", "name": "Zone B", "machines": ["box-2"]}],
		"project_routes": [{"id": "proj-b", "name": "Project B", "zone": "zone-b"}]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, body)
	}
	for _, tc := range []struct {
		name    string
		req     proto.ExecutionPoolResolveRequest
		wantID  string
		wantWhy string
	}{
		{
			name:   "display_name_in_pool_and_allowed",
			req:    proto.ExecutionPoolResolveRequest{Pool: "pool-explicit", AllowedMachines: []string{"box-2"}},
			wantID: "m2",
		},
		{
			name:   "display_name_in_pool_canonical_in_allowed",
			req:    proto.ExecutionPoolResolveRequest{Pool: "pool-explicit", AllowedMachines: []string{"m2"}},
			wantID: "m2",
		},
		{
			name:   "canonical_in_pool_display_name_in_allowed",
			req:    proto.ExecutionPoolResolveRequest{Pool: "pool-inferred-explicit", AllowedMachines: []string{"box-1"}},
			wantID: "m1",
		},
		{
			name:   "display_name_in_pool_and_topology_zone",
			req:    proto.ExecutionPoolResolveRequest{Pool: "pool-explicit", Project: "proj-b"},
			wantID: "m2",
		},
		{
			name:    "whitespace_allowed_still_fails_closed",
			req:     proto.ExecutionPoolResolveRequest{Pool: "pool-explicit", AllowedMachines: []string{"   "}},
			wantID:  "",
			wantWhy: poolReasonNoReadyMachine,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := svc.resolveExecutionPool(ctx, tc.req, i18n.En)
			if err != nil {
				t.Fatalf("resolveExecutionPool: %v", err)
			}
			if res.Machine != tc.wantID {
				t.Fatalf("Machine = %q (reason=%q), want %q", res.Machine, res.Reason, tc.wantID)
			}
			if tc.wantWhy != "" && res.Reason != tc.wantWhy {
				t.Fatalf("Reason = %q, want %q", res.Reason, tc.wantWhy)
			}
		})
	}
}

// Two pools on the same launcher count only their own sessions: one another pool started never fills this pool's cap,
// one no pool started still counts, and a release that names its session makes it the reserving pool's.
func TestCountPoolActiveTasksLeavesOutAnotherPoolsSessions(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()
	for id, capVal := range map[string]int{"deploy": 1, "general": 2} {
		if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
			ID:                 proto.ExecutionPoolID(id),
			Kind:               proto.ExecutionPoolNode,
			MemberMode:         proto.PoolMembersExplicit,
			Machines:           []string{"m1"},
			Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
			MaxConcurrentTasks: capVal,
			Aliases:            []string{id + "-alias"},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := svc.PoolID(ctx, "deploy-alias"); !ok || got != "deploy" {
		t.Fatalf("PoolID(deploy-alias) = %q, %v", got, ok)
	}
	if _, ok := svc.PoolID(ctx, "missing"); ok {
		t.Fatal("PoolID found a pool that does not exist")
	}

	// An HTTP start through general names its session when it releases the reservation.
	raw, _ := json.Marshal(assistantwire.ExecutionPoolResolveParams{Request: proto.ExecutionPoolResolveRequest{Pool: "general"}, Lang: "en"})
	out, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolReserve, func(v any) error { return json.Unmarshal(raw, v) })
	if err != nil {
		t.Fatal(err)
	}
	rr := out.(assistantwire.ExecutionPoolReserveResult)
	relRaw, _ := json.Marshal(assistantwire.ExecutionPoolReleaseParams{ReservationID: rr.ReservationID, MachineID: "m1", SessionID: "s-general"})
	if _, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolRelease, func(v any) error { return json.Unmarshal(relRaw, v) }); err != nil {
		t.Fatal(err)
	}
	if got := h.PoolOwner(ctx)("m1", "s-general"); got != "general" {
		t.Fatalf("released session owner = %q, want general", got)
	}

	h.sessions["m1"] = []proto.Session{{SessionID: "s-general", State: proto.StateWorking, Launcher: "claude", Agent: "claude"}}
	deploy, _ := svc.lookupEffectivePool(ctx, "deploy")
	general, _ := svc.lookupEffectivePool(ctx, "general")
	if got := svc.countPoolActiveTasks(ctx, deploy.config); got != 0 {
		t.Fatalf("deploy counted general's session: %d, want 0", got)
	}
	if got := svc.countPoolActiveTasks(ctx, general.config); got != 1 {
		t.Fatalf("general active = %d, want 1", got)
	}
	reserved, id, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "deploy"}, i18n.En)
	if err != nil || reserved.Saturated || id == "" {
		t.Fatalf("deploy reserve refused while only general runs: %+v id=%q err=%v", reserved, id, err)
	}
	svc.releaseExecutionPoolSlot(id)

	// A session no pool started still counts against both, as before.
	h.sessions["m1"] = append(h.sessions["m1"], proto.Session{SessionID: "s-plain", State: proto.StateWorking, Launcher: "claude", Agent: "claude"})
	if got := svc.countPoolActiveTasks(ctx, deploy.config); got != 1 {
		t.Fatalf("deploy active with an unowned session = %d, want 1", got)
	}
	if got := svc.countPoolActiveTasks(ctx, general.config); got != 2 {
		t.Fatalf("general active = %d, want 2", got)
	}
}

func TestResolveProjectPlacementSegmentBoundariesAndWindowsPaths(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [
			{"id": "general", "name": "General", "machines": ["m1"]},
			{"id": "secure", "name": "Secure", "machines": ["m2"]}
		],
		"project_routes": [
			{"id": "work-secret", "name": "Work Secret", "match": "/repo/work/secret/", "zone": "secure"},
			{"id": "work", "name": "Work", "match": "/repo/work", "zone": "general"},
			{"id": "api", "name": "API", "zone": "secure"}
		]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, body)
	}

	for _, tc := range []struct {
		name        string
		project     string
		wantMatched proto.ProjectRouteID
		wantMachine string
	}{
		{
			name:        "sibling_directory_does_not_match_prefix_route",
			project:     "/repo/work-personal/app",
			wantMatched: "",
		},
		{
			name:        "numeric_suffix_directory_does_not_match_prefix_route",
			project:     "/repo/work2/app",
			wantMatched: "",
		},
		{
			name:        "route_id_does_not_match_mid_word_substring",
			project:     "/Users/dev/rapid-prototype",
			wantMatched: "",
		},
		{
			name:        "route_id_matches_whole_segment_after_mid_word_occurrence",
			project:     "/Users/dev/rapid/api/service",
			wantMatched: "api",
			wantMachine: "m2",
		},
		{
			name:        "windows_backslash_path_matches_posix_route",
			project:     `C:\repo\work\secret\service`,
			wantMatched: "work-secret",
			wantMachine: "m2",
		},
		{
			name:        "windows_sibling_path_does_not_match_prefix_route",
			project:     `C:\repo\work-personal\app`,
			wantMatched: "",
		},
		{
			name:        "trailing_slash_on_route_still_matches_exact_dir",
			project:     "/repo/work/secret",
			wantMatched: "work-secret",
			wantMachine: "m2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool:    "coding",
				Project: tc.project,
			}, i18n.En)
			if err != nil {
				t.Fatalf("resolveExecutionPool(%q): %v", tc.project, err)
			}
			if res.MatchedProject != tc.wantMatched {
				t.Fatalf("Project=%q MatchedProject=%q (Machine=%q), want MatchedProject=%q", tc.project, res.MatchedProject, res.Machine, tc.wantMatched)
			}
			if tc.wantMachine != "" && res.Machine != tc.wantMachine {
				t.Fatalf("Project=%q Machine=%q, want %q", tc.project, res.Machine, tc.wantMachine)
			}
		})
	}
}

func TestResolveProjectPlacementDisplayNamesColonAndDriveRoot(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [
			{"id": "general", "name": "General", "machines": ["m1"]},
			{"id": "secure", "name": "Secure", "machines": ["m2"]}
		],
		"project_routes": [
			{"id": "root", "name": "All Paths", "match": "/", "zone": "general"},
			{"id": "secret", "name": "Secret", "zone": "secure"},
			{"id": "sec-zone", "name": "Confidential", "zone": "secure"},
			{"id": "api", "name": "API", "zone": "secure"}
		]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, body)
	}

	for _, tc := range []struct {
		name        string
		project     string
		wantMatched proto.ProjectRouteID
		wantMachine string
	}{
		{
			name:        "non_path_display_name_matches_route_id_and_name",
			project:     "Secret Project",
			wantMatched: "secret",
			wantMachine: "m2",
		},
		{
			name:        "non_path_display_name_matches_route_name_when_id_differs",
			project:     "Confidential Ops",
			wantMatched: "sec-zone",
			wantMachine: "m2",
		},
		{
			name:        "non_path_display_name_does_not_match_mid_word_or_root",
			project:     "Rapid Prototype",
			wantMatched: "",
		},
		{
			name:        "posix_path_with_colon_does_not_match_api_segment",
			project:     "/home/dev/rapid:api",
			wantMatched: "root",
			wantMachine: "m1",
		},
		{
			name:        "posix_path_with_drive_like_colon_inside_segment_does_not_match_api",
			project:     "/home/dev/c:api",
			wantMatched: "root",
			wantMachine: "m1",
		},
		{
			name:        "windows_drive_root_backslash_matches_root_route",
			project:     `C:\`,
			wantMatched: "root",
			wantMachine: "m1",
		},
		{
			name:        "windows_drive_root_slash_matches_root_route",
			project:     "C:/",
			wantMatched: "root",
			wantMachine: "m1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool:    "coding",
				Project: tc.project,
			}, i18n.En)
			if err != nil {
				t.Fatalf("resolveExecutionPool(%q): %v", tc.project, err)
			}
			if res.MatchedProject != tc.wantMatched {
				t.Fatalf("Project=%q MatchedProject=%q (Machine=%q), want MatchedProject=%q", tc.project, res.MatchedProject, res.Machine, tc.wantMatched)
			}
			if tc.wantMachine != "" && res.Machine != tc.wantMachine {
				t.Fatalf("Project=%q Machine=%q, want %q", tc.project, res.Machine, tc.wantMachine)
			}
		})
	}
}
