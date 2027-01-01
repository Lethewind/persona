package extension

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const readerID = "example-reader"

// readersFixture offers the tools of three extensions beside example-reader, which every one of registryReaders finds.
func readersFixture(t *testing.T) *Registry {
	t.Helper()
	r := offersFixture(t, 3)
	m := &Manifest{ID: readerID, Version: "1.0.0",
		Permissions:   Permissions{Hub: []string{ScopeAgentsRead, ScopeAssistantEntriesRead, ScopeStyleWrite}, ErrorReports: true},
		Configuration: json.RawMessage(`{"type":"object","properties":{"internal_sources":{"type":"array","items":{"type":"string"},"default":["lark"]}}}`),
		Contributes: map[string]json.RawMessage{
			"cloud_hosts":          json.RawMessage(`[{"id":"main","name":"Example Cloud","vendor":"example"}]`),
			"connectors":           json.RawMessage(`[{"id":"chat","name":"Example Chat","sends_as_user":true}]`),
			"error_reports":        json.RawMessage(`[{"id":"main"}]`),
			"events":               json.RawMessage(`[{"id":"main","subscribe":["agent.changed"]}]`),
			"lark_token_providers": json.RawMessage(`[{"id":"tokens","name":"Example Tokens","kinds":["feishu"]}]`),
			"secret_providers":     json.RawMessage(`[{"id":"vault","name":"Example Vault","schemes":["op"]}]`),
		}}
	if err := r.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.extensions[readerID].Record.Aliases = []string{"old-reader"}
	r.mu.Unlock()
	return r
}

// registryReaders are lookups made between two listings; each says whether it found example-reader.
var registryReaders = []struct {
	name string
	read func(t *testing.T, r *Registry) bool
}{
	{"CanonicalID", func(_ *testing.T, r *Registry) bool { return r.CanonicalID("old-reader") == readerID }},
	{"GetExact", func(_ *testing.T, r *Registry) bool { return r.GetExact(readerID) != nil }},
	{"SnapshotExact", func(_ *testing.T, r *Registry) bool { return r.SnapshotExact(readerID) != nil }},
	{"SnapshotExactWithSettingsEpoch", func(_ *testing.T, r *Registry) bool {
		p, epoch := r.SnapshotExactWithSettingsEpoch(readerID)
		return p != nil && epoch != 0
	}},
	{"SettingsMoved", func(_ *testing.T, r *Registry) bool { return r.SettingsMoved(readerID, 1) }},
	{"EntriesReadAccess", func(_ *testing.T, r *Registry) bool {
		allowed, personal := r.EntriesReadAccess(readerID)
		return allowed && personal
	}},
	{"SendsAsUser", func(_ *testing.T, r *Registry) bool { return r.SendsAsUser(readerID, "chat") }},
	{"EventSubscribers", func(_ *testing.T, r *Registry) bool {
		return slices.Equal(r.EventSubscribers("agent.changed", []string{ScopeAgentsRead}), []string{readerID})
	}},
	{"ErrorReportTakers", func(_ *testing.T, r *Registry) bool { return len(r.ErrorReportTakers("")) == 1 }},
	{"GrantedSettingStrings", func(_ *testing.T, r *Registry) bool {
		return slices.Equal(r.GrantedSettingStrings(ScopeStyleWrite, "internal_sources"), []string{"lark"})
	}},
	{"SecretProviderFor", func(_ *testing.T, r *Registry) bool { _, ok := r.SecretProviderFor("op"); return ok }},
	{"LarkTokenProviders", func(_ *testing.T, r *Registry) bool { return len(r.LarkTokenProviders("feishu")) == 1 }},
	{"LarkTokenProviderFor", func(_ *testing.T, r *Registry) bool { _, ok := r.LarkTokenProviderFor("old-reader/tokens"); return ok }},
	{"EachCloudHost", func(_ *testing.T, r *Registry) (found bool) {
		r.EachCloudHost(func(id string, _ CloudHostItem, _ bool) { found = id == readerID })
		return found
	}},
	{"Missing", func(t *testing.T, r *Registry) bool { return len(r.Missing(t.Context(), r.GetExact(readerID))) == 0 }},
}

// A lookup between two listings leaves the cached offers in place.
func TestRegistryReadersKeepTheOffers(t *testing.T) {
	r := readersFixture(t)
	for _, reader := range registryReaders {
		t.Run(reader.name, func(t *testing.T) {
			before := r.mcpToolOffersNow()
			if !reader.read(t, r) {
				t.Fatal("the lookup did not find the extension")
			}
			if r.mcpToolOffersNow() != before {
				t.Fatal("the lookup threw the cached offers away")
			}
		})
	}
}

// Without a lookup to move the generation for them, the registry's own writes still do: the listing after each one is
// a new one, of the extensions as they are now.
func TestRegistryWritesReplaceTheOffers(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	pack := func(version string) string {
		dir := t.TempDir()
		writePackage(t, dir, func(m map[string]any) {
			m["version"] = version
			m["contributes"].(map[string]any)["mcp_tools"] = mcpToolsN(2)
		})
		return dir
	}
	v1, v2 := pack("1.2.0"), pack("1.3.0")
	const id = "example-notes"
	last := r.mcpToolOffersNow()
	for _, write := range []struct {
		name string
		do   func() error
	}{
		{"register", func() error { addOffersBuiltin(t, r, "example-builtin"); return nil }},
		{"hub.json", func() error {
			return r.AddHubJSON(&Manifest{ID: "example-hub", Version: "1.0.0",
				Contributes: map[string]json.RawMessage{"mcp_tools": json.RawMessage(`[{"id":"examplehub_find"}]`)}}, nil, true)
		}},
		{"module off", func() error { r.HoldModule("example-builtin", true); return nil }},
		{"module on", func() error { r.HoldModule("example-builtin", false); return nil }},
		{"keep off", func() error { r.KeepOff("example-builtin", errors.New("held")); return nil }},
		{"install", func() error {
			pv, err := r.Preview(ctx, v1, "")
			if err != nil {
				return err
			}
			_, err = r.Install(ctx, pv.ID, pv.Digest, "test")
			return err
		}},
		{"config", func() error { return r.SetConfig(ctx, id, json.RawMessage(`{"folders":["a"]}`), "test") }},
		{"secret", func() error { return r.SetSecret(ctx, id, "api_key", "s3cret", "test") }},
		{"contribution", func() error { return r.SetContribution(ctx, id, "mcp_tools", "examplenotes_t1", false, "test") }},
		{"upgrade", func() error {
			pv, err := r.Preview(ctx, v2, id)
			if err != nil {
				return err
			}
			_, err = r.Upgrade(ctx, id, pv.ID, pv.Digest, "test")
			return err
		}},
		{"rollback", func() error { _, err := r.Rollback(ctx, id, "test"); return err }},
		{"load", func() error { return r.Load(ctx) }},
		{"disable", func() error { return r.SetEnabled(ctx, id, false, "test") }},
		{"uninstall", func() error { return r.Uninstall(ctx, id, false, "test") }},
		{"add dev", func() error { _, err := r.AddDev(v1, nil, nil); return err }},
		{"restart dev", func() error { return r.RestartDev(id) }},
		{"remove dev", func() error { return r.RemoveDev(id) }},
	} {
		if err := write.do(); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		now := r.mcpToolOffersNow()
		if now == last {
			t.Fatalf("%s: the offers from before the write are still listed", write.name)
		}
		last = now
		var want []mcpToolOffer
		for _, p := range r.Snapshots() {
			if items := p.Manifest.MCPTools(); p.Record.Enabled && p.Problem == "" && len(items) > 0 {
				want = append(want, mcpToolOffer{extension: p, items: items})
			}
		}
		if !reflect.DeepEqual(now.entries, want) {
			t.Fatalf("%s: offered %+v, want %+v", write.name, now.entries, want)
		}
	}
}

// Lookups, listings and writes run together (run with -race): a listing that starts after a write returned shows that
// write or a later one, whichever lookups ran in between.
func TestOffersAfterAWriteAmongReaders(t *testing.T) {
	ctx := t.Context()
	r := readersFixture(t)
	ids := [3]string{"example-notes-00", "example-notes-01", "example-notes-02"}
	var written [len(ids)]atomic.Int64 // the revision of each id's last finished write
	revision := func(i int) int64 { return r.SnapshotExact(ids[i]).Record.UpdatedAt.UnixMicro() }
	for i := range ids {
		written[i].Store(revision(i))
	}
	var writers, others sync.WaitGroup
	done := make(chan struct{})
	untilDone := func(f func()) {
		others.Go(func() {
			for !t.Failed() {
				f()
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	for _, reader := range registryReaders {
		untilDone(func() {
			if !reader.read(t, r) {
				t.Errorf("%s did not find the extension", reader.name)
			}
		})
	}
	for range 4 {
		untilDone(func() {
			var least [len(ids)]int64
			for i := range ids {
				least[i] = written[i].Load()
			}
			i := 0
			for p, items := range r.MCPToolOffers() {
				if at := p.Record.UpdatedAt.UnixMicro(); at < least[i] {
					t.Errorf("%s: listed revision %d after %d was written", p.Record.ID, at, least[i])
				}
				if len(items) != 2-len(p.Record.DisabledContributions) {
					t.Errorf("%s: %d tools with %v switched off", p.Record.ID, len(items), p.Record.DisabledContributions)
				}
				i++
			}
		})
	}
	for i, id := range ids {
		writers.Go(func() {
			for round := range 10 {
				if err := r.SetContribution(ctx, id, "mcp_tools", MCPToolPrefix(id)+"list", round%2 == 1, "test"); err != nil {
					t.Error(err)
					return
				}
				written[i].Store(revision(i))
			}
		})
	}
	writers.Go(func() { // extensions come meanwhile: a lookup without the lock is a race
		for round := range 10 {
			if err := r.AddBuiltin(&Manifest{ID: fmt.Sprintf("example-quiet-%02d", round), Version: "1.0.0"}, t.TempDir(), true); err != nil {
				t.Error(err)
				return
			}
		}
	})
	writers.Wait()
	close(done)
	others.Wait()
}

// Switching built-ins together has no later write to rely on: a listing between its preparation and its commit does
// not outlive the commit.
func TestBuiltinSwitchesReplaceTheOffers(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	raw, err := json.Marshal([]map[string]any{mcpTool(func(it map[string]any) { it["id"] = "examplefirst_find" })})
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{ID: "example-first", Name: "Example", Version: "1.0.0", Contributes: map[string]json.RawMessage{"mcp_tools": raw}}
	if err := errors.Join(r.AddStandardBuiltin(m, true, nil), r.Load(ctx)); err != nil {
		t.Fatal(err)
	}
	rows, _, epochs := r.CatalogSnapshots()
	var approved BuiltinSwitches
	for _, p := range rows {
		approved.Capture(p.Record, epochs[p.Record.ID])
	}
	offered := 0
	r.now = func() time.Time { offered = len(r.mcpToolOffersNow().entries); return time.Now() }
	if err := r.ReplaceBuiltinSwitches(ctx, approved, map[string]bool{m.ID: false}, "test",
		func(Store, []Record, []Record) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if now := len(r.mcpToolOffersNow().entries); offered != 1 || now != 0 {
		t.Fatalf("offered %d before the commit and %d after it, want 1 and 0", offered, now)
	}
}
