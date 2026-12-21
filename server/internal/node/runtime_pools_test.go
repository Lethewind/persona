//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"io"
	"log"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime's runtime.pools push is kept per connection and reported with its launchers; a malformed pool, an
// update-only connection, one that has not said hello and a superseded one report nothing.
func TestRuntimePoolsReportedWithLaunchers(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	rh.logger = log.New(io.Discard, "", 0)
	h := rh.reg.add(nil)
	h.hello = runtimeHello{Runtime: "agy", Name: "Antigravity", Launcher: "agy"}
	h.hello.Launchers = []runtimeLauncher{{Name: "agy"}, {Name: "agy-pro"}}
	h.ready = true

	if got := rh.reg.runtimePools(); got != nil {
		t.Fatalf("before any push = %+v, want none", got)
	}
	rh.event(h, "runtime.pools", json.RawMessage(`{"pools":[
		{"name":"shared","limit":4,"busy":4,"waiting":1},
		{"name":"","limit":2,"busy":0},
		{"name":"bad-limit","limit":0,"busy":0},
		{"name":"bad-count","limit":2,"busy":-1}]}`))
	want := []proto.RuntimePool{{Runtime: "agy", Name: "shared", Launchers: []string{"agy", "agy-pro"}, Limit: 4, Busy: 4, Waiting: 1}}
	got := rh.reg.runtimePools()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pools = %+v, want %+v", got, want)
	}
	if !got[0].Full() {
		t.Fatal("a pool with busy+waiting at its limit is full")
	}

	rh.event(h, "runtime.pools", json.RawMessage(`{"pools":[{"name":"shared","limit":4,"busy":1}]}`))
	if got := rh.reg.runtimePools(); len(got) != 1 || got[0].Busy != 1 || got[0].Full() {
		t.Fatalf("after a freed slot = %+v", got)
	}

	h.mu.Lock()
	h.updateOnly = true
	h.mu.Unlock()
	if got := rh.reg.runtimePools(); got != nil {
		t.Fatalf("an update-only connection reports %+v, want none", got)
	}
	h.mu.Lock()
	h.updateOnly = false
	h.mu.Unlock()

	newer := rh.reg.add(nil)
	newer.hello = runtimeHello{Runtime: "agy", Name: "Antigravity", Launcher: "agy"}
	newer.ready = true
	newer.setPools([]runtimePoolReport{{Name: "shared", Limit: 8, Busy: 2}})
	if got := rh.reg.runtimePools(); len(got) != 1 || got[0].Limit != 8 {
		t.Fatalf("the newest connection of a runtime wins: %+v", got)
	}

	daemon := rh.reg.add(nil)
	daemon.hello = runtimeHello{Runtime: "remote", Launcher: "remote"}
	daemon.ready, daemon.daemon = true, "remote"
	rh.event(daemon, "runtime.pools", json.RawMessage(`{"pools":[{"name":"p","limit":1,"busy":1}]}`))
	daemon.setPools([]runtimePoolReport{{Name: "p", Limit: 1, Busy: 1}})
	for _, p := range rh.reg.runtimePools() {
		if p.Runtime == "remote" {
			t.Fatalf("a daemon's pools are another computer's: %+v", p)
		}
	}

	early := rh.reg.add(nil)
	early.hello = runtimeHello{Runtime: "other"}
	early.setPools([]runtimePoolReport{{Name: "p", Limit: 1}})
	rh.event(early, "runtime.pools", json.RawMessage(`{"pools":[{"name":"p","limit":1,"busy":1}]}`))
	for _, p := range rh.reg.runtimePools() {
		if p.Runtime == "other" {
			t.Fatalf("a runtime before hello reports %+v", p)
		}
	}
}

// The validate-and-bound rule moved with cleanRuntimePools to
// agentexec/runtimereg (pools_rules_whitebox_test.go). The nil-registry guard
// stays here because it exercises the root registry receiver.
func TestRuntimePoolsNilRegistryReportsNone(t *testing.T) {
	var nilReg *runtimeRegistry
	if nilReg.runtimePools() != nil {
		t.Fatal("a node without a registry reports no pools")
	}
}
