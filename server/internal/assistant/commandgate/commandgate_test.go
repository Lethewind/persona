package commandgate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// readTestPolicy reads assistant.command_gate from a manager.json the way the assistant's ReadPolicy does for these
// files: the zero policy when the section is absent, an error when the JSON is broken.
func readTestPolicy(file string) (proto.CommandGatePolicy, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return proto.CommandGatePolicy{}, err
	}
	var c struct {
		Assistant *struct {
			CommandGate *proto.CommandGatePolicy `json:"command_gate"`
		} `json:"assistant"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return proto.CommandGatePolicy{}, err
	}
	if c.Assistant == nil || c.Assistant.CommandGate == nil {
		return proto.CommandGatePolicy{}, nil
	}
	if err := c.Assistant.CommandGate.Validate(); err != nil {
		return proto.CommandGatePolicy{}, err
	}
	return c.Assistant.CommandGate.Clone(), nil
}

func TestCommandGatePolicyWireOmitZero(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero AssistantLark marshaled as %s, want {}", raw)
	}

	withPolicy := proto.AssistantLark{
		Policy: proto.CommandGatePolicy{AllowLocalDownloadPaths: true},
	}
	raw, err = json.Marshal(withPolicy)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"policy":{"allow_local_download_paths":true}}`
	if string(raw) != want {
		t.Fatalf("AssistantLark with policy marshaled as %s, want %s", raw, want)
	}

	var decoded proto.AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, withPolicy) {
		t.Fatalf("round-trip = %+v, want %+v", decoded, withPolicy)
	}

	// Older manager payload without "policy" decodes to zero (strict defaults).
	var legacy proto.AssistantLark
	if err := json.Unmarshal([]byte(`{"prefer":"cli"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if !legacy.Policy.IsZero() {
		t.Fatalf("legacy decode policy = %+v, want zero", legacy.Policy)
	}
}

func TestReadCommandGatePolicyAndStatCache(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")

	// Malformed JSON on initial read -> fails closed to zero policy.
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":`), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache policyCache[proto.CommandGatePolicy]
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("initial invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("initial invalid json log count = %d, want 1", len(logs))
	}
	// Unchanged broken file does not re-log.
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("repeated invalid json: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("unchanged invalid json should not spam logs: count = %d", len(logs))
	}

	// Valid policy -> loads true, establishes baseline on first valid read.
	t1 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("first valid read: policy=%+v dirty=%v", p, dirty)
	}

	// Subsequent invalid JSON -> preserves last valid policy (true) without triggering invalidation.
	t2 := t1.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || dirty {
		t.Fatalf("parse failure should preserve last valid policy: policy=%+v dirty=%v", p, dirty)
	}

	// Fixed back to false -> marks dirty and transitions cleanly.
	t3 := t2.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t3, t3)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch back to false: policy=%+v dirty=%v", p, dirty)
	}
	if !cache.takePendingBroadcast() {
		t.Fatal("expected pending broadcast after policy transition")
	}
	if cache.takePendingBroadcast() {
		t.Fatal("pending broadcast should be cleared after take")
	}

	// Switching to true then deleting the file resets to zero policy and marks dirty.
	t4 := t3.Add(2 * time.Second)
	if err := os.WriteFile(cfgFile, []byte(`{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t4, t4)
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); !p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("switch to true: policy=%+v dirty=%v", p, dirty)
	}
	cache.takePendingBroadcast()

	if err := os.Remove(cfgFile); err != nil {
		t.Fatal(err)
	}
	if p, dirty := cache.read(cfgFile, false, readTestPolicy, logf); p.AllowLocalDownloadPaths || !dirty {
		t.Fatalf("deleted file should reset to zero and mark dirty: policy=%+v dirty=%v", p, dirty)
	}
}

func TestReadCommandGateCustomRulesFailClosedAndReload(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")
	t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)

	validRules := `{"assistant":{"command_gate":{"rules":[{"name":"deny-force","prefix":["git","push","--force"],"action":"deny","reason":"Blocked force push"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(validRules), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t0, t0)

	var cache policyCache[proto.CommandGatePolicy]
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }

	p, dirty := cache.read(cfgFile, false, readTestPolicy, logf)
	if dirty || len(p.Rules) != 1 || p.Rules[0].Action != proto.CommandGateActionDeny {
		t.Fatalf("initial valid rules: policy=%+v dirty=%v", p, dirty)
	}

	// Mutating returned slice must not affect cached policy.
	p.Rules[0].Action = proto.CommandGateActionAllow
	p2, _ := cache.read(cfgFile, false, readTestPolicy, logf)
	if p2.Rules[0].Action != proto.CommandGateActionDeny {
		t.Fatalf("cached policy mutated through caller slice: %+v", p2)
	}

	// Invalid regex -> fail closed, keep previous valid rules, no broadcast.
	t1 := t0.Add(2 * time.Second)
	badRegex := `{"assistant":{"command_gate":{"rules":[{"regex":"[invalid(","action":"allow"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(badRegex), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	p, dirty = cache.read(cfgFile, false, readTestPolicy, logf)
	if dirty || len(p.Rules) != 1 || p.Rules[0].Name != "deny-force" {
		t.Fatalf("invalid regex should keep previous valid rules: policy=%+v dirty=%v", p, dirty)
	}
	if len(logs) != 1 {
		t.Fatalf("invalid regex log count = %d, want 1", len(logs))
	}

	// Update to valid confirm rule -> marks dirty and transitions.
	t2 := t1.Add(2 * time.Second)
	updatedRules := `{"assistant":{"command_gate":{"rules":[{"name":"confirm-kube","executable":"kubectl","action":"confirm"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(updatedRules), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	p, dirty = cache.read(cfgFile, false, readTestPolicy, logf)
	if !dirty || len(p.Rules) != 1 || p.Rules[0].Name != "confirm-kube" {
		t.Fatalf("valid rule update: policy=%+v dirty=%v", p, dirty)
	}
	if !cache.takePendingBroadcast() {
		t.Fatal("expected pending broadcast on rule change")
	}
}

type fakeGateHost struct {
	file         string
	invalidated  int
	invalidateFn func(context.Context) error
	logs         []string
}

func (h *fakeGateHost) ConfigFile() string { return h.file }
func (h *fakeGateHost) ReadPolicy(file string) (proto.CommandGatePolicy, error) {
	return readTestPolicy(file)
}
func (h *fakeGateHost) InvalidateLark(ctx context.Context) error {
	h.invalidated++
	if h.invalidateFn != nil {
		return h.invalidateFn(ctx)
	}
	return nil
}
func (h *fakeGateHost) Logf(format string, args ...any) { h.logs = append(h.logs, format) }

func TestRejectedPolicyNotice(t *testing.T) {
	host := &fakeGateHost{file: filepath.Join(t.TempDir(), "manager.json")}
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(host.file+".new", []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(host.file+".new", host.file); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"assistant":{"command_gate":{"rules":[{"action":"deny","executable":"demo"}]}}}`)
	c := New(host)
	want := c.Policy()
	var ids []string
	c.WithRejectionNotice(func(ctx context.Context, id string) bool {
		if !c.syncMu.TryLock() {
			t.Fatal("notice under sync lock")
		}
		c.syncMu.Unlock()
		if !c.cache.mu.TryLock() {
			t.Fatal("notice under policy lock")
		}
		c.cache.mu.Unlock()
		if id == "" || !c.Policy().Equal(want) {
			t.Fatal("missing notice ID or changed policy")
		}
		ids = append(ids, id)
		return true
	})
	const invalid = `{"assistant":{"command_gate":{"rules":[{"action":"confirm","regex":"["}]}}}`
	for i, raw := range []string{invalid, `{"assistant":`, `{"assistant":`} {
		write(raw)
		if i == 0 {
			c.Policy() // A node can see the edit before the poll.
		}
		for _, force := range []bool{false, false, true, true} {
			if c.Sync(t.Context(), force) || host.invalidated != 0 || !c.Policy().Equal(want) {
				t.Fatal("a rejected version changed enforcement")
			}
		}
		if len(ids) != i+1 || i > 0 && ids[i] == ids[i-1] {
			t.Fatalf("after edit %d, want one new notice, got %v", i, ids)
		}
	}
	write(`{}`)
	if !c.Sync(t.Context(), false) || host.invalidated != 1 || len(ids) != 3 {
		t.Fatal("valid edit did not recover normally")
	}
	want = proto.CommandGatePolicy{}
	write(invalid)
	if c.Sync(t.Context(), true) || len(ids) != 4 || host.invalidated != 1 {
		t.Fatal("a new rejection after recovery should notify again")
	}
}

func TestRejectedPolicyNoticeRetry(t *testing.T) {
	host := &fakeGateHost{file: filepath.Join(t.TempDir(), "manager.json")}
	c := New(host)
	var attempts []string
	c.WithRejectionNotice(func(ctx context.Context, id string) bool {
		attempts = append(attempts, id)
		if len(attempts) == 1 {
			c.Sync(ctx, true) // A reentrant refresh must not duplicate the write.
		}
		return false
	})
	if err := os.WriteFile(host.file, []byte(`{"assistant":`), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Sync(t.Context(), false)
	c.Sync(t.Context(), true)
	if len(attempts) != 2 || attempts[0] != attempts[1] {
		t.Fatalf("expected one retry with the original ID, got %v", attempts)
	}
	if err := os.WriteFile(host.file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Sync(t.Context(), false)
	if len(attempts) != 2 {
		t.Fatal("retried a stale notice after recovery")
	}
}

func TestComponentSyncCustomRulesAndExecutablesFailClosed(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "manager.json")
	t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)

	initial := `{"assistant":{"command_gate":{"rules":[{"name":"deny-destructive","executables":["rm","dd","mkfs"],"action":"deny","reason":"Destructive tool blocked"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t0, t0)

	host := &fakeGateHost{file: cfgFile}
	comp := New(host)
	ctx := context.Background()

	got := comp.Policy()
	if len(got.Rules) != 1 || got.Rules[0].Name != "deny-destructive" || len(got.Rules[0].Executables) != 3 {
		t.Fatalf("initial policy = %+v", got)
	}

	// Broken config with empty-matcher allow rule must fail closed, preserve prior valid rule, and not broadcast.
	t1 := t0.Add(2 * time.Second)
	invalid := `{"assistant":{"command_gate":{"rules":[{"action":"allow"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t1, t1)
	if comp.Sync(ctx, true) || host.invalidated != 0 {
		t.Fatalf("invalid rules must not broadcast: invalidated=%d", host.invalidated)
	}
	got = comp.Policy()
	if len(got.Rules) != 1 || got.Rules[0].Name != "deny-destructive" {
		t.Fatalf("after invalid update: got=%+v, want preserved deny-destructive", got)
	}

	// Valid update with tool allowlist triggers InvalidateLark broadcast and serves updated rules.
	t2 := t1.Add(2 * time.Second)
	updated := `{"assistant":{"command_gate":{"relax_non_gated_bypass_scripts":true,"rules":[{"name":"allow-dev","executables":["git","go","rg"],"action":"allow"},{"name":"confirm-kube","executable":"kubectl","action":"confirm"}]}}}`
	if err := os.WriteFile(cfgFile, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cfgFile, t2, t2)
	if !comp.Sync(ctx, true) || host.invalidated != 1 {
		t.Fatalf("valid update must trigger 1 invalidation broadcast: invalidated=%d", host.invalidated)
	}
	got = comp.Policy()
	if !got.RelaxNonGatedBypassScripts || len(got.Rules) != 2 || len(got.Rules[0].Executables) != 3 || got.Rules[1].Name != "confirm-kube" {
		t.Fatalf("after valid update: got=%+v", got)
	}
}

func TestComponentSyncReadOnlyCLIPrefixes(t *testing.T) {
	host := &fakeGateHost{file: filepath.Join(t.TempDir(), "manager.json")}
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(host.file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"assistant":{"command_gate":{"readonly_cli_prefixes":[["demo-cli","list"]]}}}`)
	component := New(host)
	for _, tc := range []struct {
		raw         string
		want        [][]string
		sync        bool
		invalidated int
	}{
		{`{"assistant":{"command_gate":{"readonly_cli_prefixes":[["opsctl","show"],["env"]]}}}`, [][]string{{"demo-cli", "list"}}, false, 0},
		{`{"assistant":{"command_gate":{"readonly_cli_prefixes":[["demo-cli","show"]]}}}`, [][]string{{"demo-cli", "show"}}, true, 1},
		{`{"assistant":{"command_gate":{"readonly_cli_prefixes":[]}}}`, nil, true, 2},
	} {
		write(tc.raw)
		ok := component.Sync(t.Context(), true)
		if ok != tc.sync || host.invalidated != tc.invalidated || !component.Policy().Equal(proto.CommandGatePolicy{ReadOnlyCLIPrefixes: tc.want}) {
			t.Fatalf("syncing %s: synced=%v invalidations=%d policy=%+v", tc.raw, ok, host.invalidated, component.Policy())
		}
	}
}

func TestComponentSyncRetriesInvalidateLarkAfterTransientFailure(t *testing.T) {
	writeAt := func(t *testing.T, file, raw string, mt time.Time) {
		t.Helper()
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	drainWake := func(c *Component) bool {
		select {
		case <-c.wake:
			return true
		default:
			return false
		}
	}

	t.Run("command_gate policy retries on next Sync without wake spin", func(t *testing.T) {
		cfgFile := filepath.Join(t.TempDir(), "manager.json")
		t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
		writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`, t0)

		failNext := true
		host := &fakeGateHost{
			file: cfgFile,
			invalidateFn: func(context.Context) error {
				if failNext {
					return errors.New("temporary node rpc failure")
				}
				return nil
			},
		}
		comp := New(host)
		ctx := context.Background()

		// Edit policy -> first Sync fails InvalidateLark.
		writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`, t0.Add(2*time.Second))
		if comp.Sync(ctx, false) {
			t.Fatal("Sync reported broadcast success despite InvalidateLark error")
		}
		if host.invalidated != 1 {
			t.Fatalf("invalidated = %d, want 1", host.invalidated)
		}

		// Repeated Policy() reads on the unchanged file must not spin the wake channel while awaiting retry.
		drainWake(comp)
		if !comp.Policy().AllowLocalDownloadPaths {
			t.Fatal("Policy did not return updated local policy")
		}
		if drainWake(comp) {
			t.Fatal("Policy() spuriously woke reload loop for already-deferred failed broadcast")
		}

		// A fresh config edit while deferred must still wake the reload loop immediately.
		writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":true,"relax_non_gated_bypass_scripts":true}}}`, t0.Add(4*time.Second))
		if !comp.Policy().RelaxNonGatedBypassScripts {
			t.Fatal("Policy did not reload second edit")
		}
		if !drainWake(comp) {
			t.Fatal("fresh policy edit did not wake reload loop while prior failure was deferred")
		}

		// Second Sync still fails -> remains pending.
		if comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("second failing Sync: invalidated=%d", host.invalidated)
		}

		// Third Sync succeeds -> broadcasts once and settles.
		failNext = false
		if !comp.Sync(ctx, false) || host.invalidated != 3 {
			t.Fatalf("recovery Sync did not retry InvalidateLark: invalidated=%d", host.invalidated)
		}
		if comp.Sync(ctx, false) || host.invalidated != 3 {
			t.Fatalf("settled Sync triggered extra invalidation: invalidated=%d", host.invalidated)
		}
	})

	t.Run("write_boundary retries without duplicating sota_tool_surface notification", func(t *testing.T) {
		cfgFile := filepath.Join(t.TempDir(), "manager.json")
		t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
		writeAt(t, cfgFile, `{"assistant":{"sota_tool_surface":false,"write_boundary":{"mode":"off"}}}`, t0)

		failNext := true
		host := &fakeGateHost{
			file: cfgFile,
			invalidateFn: func(context.Context) error {
				if failNext {
					return errors.New("temporary rpc error")
				}
				return nil
			},
		}
		notifications := 0
		comp := New(host, func() { notifications++ })
		ctx := context.Background()

		// Change both sota_tool_surface and write_boundary together.
		writeAt(t, cfgFile, `{"assistant":{"sota_tool_surface":true,"write_boundary":{"mode":"enforce"}}}`, t0.Add(2*time.Second))
		if !comp.Sync(ctx, false) {
			t.Fatal("Sync did not report in-process sota_tool_surface notification")
		}
		if notifications != 1 || host.invalidated != 1 {
			t.Fatalf("after first attempt: notifications=%d invalidated=%d, want 1, 1", notifications, host.invalidated)
		}
		drainWake(comp)
		_ = comp.Features()
		if drainWake(comp) {
			t.Fatal("Features() spuriously woke reload loop while boundary invalidation retry is deferred")
		}

		// Retry succeeds: InvalidateLark runs again, but featureChanged is not duplicated.
		failNext = false
		if !comp.Sync(ctx, false) {
			t.Fatal("retry Sync did not report boundary invalidation success")
		}
		if notifications != 1 || host.invalidated != 2 {
			t.Fatalf("after retry: notifications=%d invalidated=%d, want 1, 2", notifications, host.invalidated)
		}
		if comp.Sync(ctx, false) || notifications != 1 || host.invalidated != 2 {
			t.Fatalf("settled Sync: notifications=%d invalidated=%d", notifications, host.invalidated)
		}
	})

	t.Run("reverting sota_tool_surface and write_boundary after failed InvalidateLark notifies rollback cleanly", func(t *testing.T) {
		cfgFile := filepath.Join(t.TempDir(), "manager.json")
		t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
		writeAt(t, cfgFile, `{"assistant":{"sota_tool_surface":false,"write_boundary":{"mode":"off"}}}`, t0)

		host := &fakeGateHost{
			file: cfgFile,
			invalidateFn: func(context.Context) error {
				return errors.New("temporary rpc error")
			},
		}
		notifications := 0
		comp := New(host, func() { notifications++ })
		ctx := context.Background()

		// Enable both; featureChanged runs once, InvalidateLark fails.
		writeAt(t, cfgFile, `{"assistant":{"sota_tool_surface":true,"write_boundary":{"mode":"enforce"}}}`, t0.Add(2*time.Second))
		if !comp.Sync(ctx, false) || notifications != 1 || host.invalidated != 1 {
			t.Fatalf("first Sync: notifications=%d invalidated=%d", notifications, host.invalidated)
		}

		// Revert both back to initial values before InvalidateLark succeeds.
		writeAt(t, cfgFile, `{"assistant":{"sota_tool_surface":false,"write_boundary":{"mode":"off"}}}`, t0.Add(4*time.Second))
		drainWake(comp)
		_ = comp.Features()
		if !drainWake(comp) {
			t.Fatal("reverting sota_tool_surface while boundary retry was pending did not wake reload loop")
		}
		// Sync delivers the tool-surface rollback without needing another InvalidateLark (boundary matches broadcasted off).
		if !comp.Sync(ctx, false) || notifications != 2 || host.invalidated != 1 {
			t.Fatalf("rollback Sync: notifications=%d invalidated=%d, want 2, 1", notifications, host.invalidated)
		}
		if comp.Sync(ctx, false) || notifications != 2 || host.invalidated != 1 {
			t.Fatalf("settled Sync after rollback: notifications=%d invalidated=%d", notifications, host.invalidated)
		}
	})

	t.Run("concurrent policy reload during in-flight InvalidateLark is not lost", func(t *testing.T) {
		cfgFile := filepath.Join(t.TempDir(), "manager.json")
		t0 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
		writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":false}}}`, t0)

		var comp *Component
		first := true
		host := &fakeGateHost{
			file: cfgFile,
			invalidateFn: func(context.Context) error {
				if first {
					first = false
					// A newer config arrives and is read while InvalidateLark for v1 is still in flight.
					writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":true,"relax_non_gated_bypass_scripts":true}}}`, t0.Add(4*time.Second))
					_ = comp.Policy()
				}
				return nil
			},
		}
		comp = New(host)
		ctx := context.Background()

		writeAt(t, cfgFile, `{"assistant":{"command_gate":{"allow_local_download_paths":true}}}`, t0.Add(2*time.Second))
		if !comp.Sync(ctx, false) || host.invalidated != 1 {
			t.Fatalf("v1 Sync: invalidated=%d", host.invalidated)
		}
		// v2 was loaded while v1's InvalidateLark was running and must still trigger its own invalidation.
		if !comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("v2 Sync after concurrent reload: invalidated=%d, want 2", host.invalidated)
		}
		if comp.Sync(ctx, false) || host.invalidated != 2 {
			t.Fatalf("settled Sync after v2: invalidated=%d, want 2", host.invalidated)
		}
	})
}

func TestRapidReadOnlySelectorReload(t *testing.T) {
	host := &fakeGateHost{file: filepath.Join(t.TempDir(), "manager.json")}
	component := New(host)
	rapid.Check(t, func(t *rapid.T) {
		name := "DEPLOY_" + rapid.StringMatching(`[A-Z]{3,10}`).Draw(t, "name") + "_ENV"
		rule := proto.ReadOnlyCLIRule{Prefix: []string{"deployctl", "status"}, AllowedEnv: []string{name}}
		want := proto.CommandGatePolicy{ReadOnlyCLIRules: []proto.ReadOnlyCLIRule{rule}}
		changed := !component.Policy().Equal(want)
		for _, key := range []string{name, "LD_" + name} {
			raw := `{"assistant":{"command_gate":{"readonly_cli_rules":[{"prefix":["deployctl","status"],"allowed_env":["` + key + `"]}]}}}`
			if err := os.WriteFile(host.file, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			synced := component.Sync(context.Background(), true)
			if synced != (key == name && changed) || !component.Policy().Equal(want) {
				t.Fatalf("selector %q synced=%v policy=%+v", key, synced, component.Policy())
			}
		}
	})
}
