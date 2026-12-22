package codexhome

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWriterScanPendingPartialAndRecovery(t *testing.T) {
	first := NewWriterScan(1)
	first.Observe("home", false, true, "stdio://")
	first.Observe("home", false, false, "")
	first.Hold("old", "home", "", true)
	first.Endpoints["old"] = "stale"
	before, ok := first.Finish(1, true, nil, nil, nil, nil)
	if !ok || before.Incomplete(1, nil) || !before.Incomplete(2, &before) {
		t.Fatal("pending discovery did not fence the previous snapshot")
	}
	partial := NewWriterScan(2)
	partial.Hold("new", "home", "", true)
	during, ok := partial.Finish(2, false, first.Holders, first.Stdio, first.Desktop, first.Procs)
	if !ok || !during.Incomplete(2, nil) || len(partial.Holders) != 2 || len(partial.Endpoints) != 0 || len(partial.CanQuit) != 2 || partial.CanQuit["old"] || partial.CanQuit["new"] {
		t.Fatal("incomplete scan lost a hold or authorized control")
	}
	if !partial.Desktop["home"] || !partial.Stdio["home"] || partial.Procs["home"] != 2 {
		t.Fatal("conflicting home disappeared")
	}
	fresh := NewWriterScan(3)
	after, ok := fresh.Finish(3, true, partial.Holders, partial.Stdio, partial.Desktop, partial.Procs)
	if !ok || after.Incomplete(3, &after) || len(fresh.Holders) != 0 || len(fresh.Procs) != 0 || len(fresh.Stdio) != 0 || len(fresh.Desktop) != 0 {
		t.Fatal("recovery retained a stale hold")
	}
	if !after.Incomplete(3, &before) || !after.Incomplete(3, &during) {
		t.Fatal("accepted a list from a superseded discovery")
	}
}

func TestWriterScanOutOfOrder(t *testing.T) {
	started := make(chan struct{})
	finish := make(chan struct{})
	published := make(chan bool, 1)
	older := NewWriterScan(1)
	var latest uint64
	go func() {
		close(started)
		<-finish
		_, ok := older.Finish(latest, false, nil, nil, nil, nil)
		published <- ok
	}()
	<-started
	latest = 2
	current := NewWriterScan(latest)
	current.Observe("visible", false, true, "stdio://")
	current.Observe("hidden", true, true, "stdio://")
	current.Hold("x", "visible", "stdio://", false)
	current.Hold("x", "visible", "", true)
	if _, ok := current.Finish(latest, true, nil, nil, nil, nil); !ok {
		t.Error("latest result rejected")
	}
	close(finish)
	if <-published || !current.Desktop["visible"] || !current.Stdio["visible"] || current.CanQuit["x"] {
		t.Fatal("old discovery could replace a newer result")
	}
	if current.Desktop["hidden"] || current.Stdio["hidden"] || current.Procs["hidden"] != 1 || len(current.Homes) != 2 {
		t.Fatal("excluded process used for a control decision or pruned")
	}
}

func TestWriterScanDiscoveryTransitions(t *testing.T) {
	var cfg proto.CodexConfig
	latest := uint64(1)
	failed := NewWriterScan(latest)
	state, ok := failed.Finish(latest, false, nil, nil, nil, nil)
	if !ok || !state.Incomplete(latest, nil) {
		t.Fatal("missing initial fence")
	}
	before := state
	off, on := false, true
	endpoints := map[string]string{"held": "old"}
	quit := map[string]bool{"held": true}
	pane := "discovered"
	configure := func(v *bool) {
		if state.ConfigureDiscovery(&latest, &cfg, v, endpoints, quit) {
			pane = ""
		}
	}
	configure(nil)
	configure(&on)
	if pane == "" || latest != 1 || !state.Incomplete(latest, nil) || !quit["held"] {
		t.Fatal("same-mode configure cleared a failed scan")
	}
	latest++
	pending := NewWriterScan(latest)
	configure(&off)
	if pane != "" || state.Incomplete(latest, nil) || !state.Incomplete(latest, &before) || *cfg.Discovery || len(endpoints) != 0 || len(quit) != 1 || quit["held"] {
		t.Fatal("disabled mode retained uncertainty, a stale list or control rights")
	}
	disabled := state
	pane = "new observation"
	configure(&off)
	configure(nil)
	if pane == "" || state.Incomplete(latest, &disabled) {
		t.Fatal("unchanged disabled mode invalidated new list")
	}
	configure(&on)
	on = false
	if pane != "" || !*cfg.Discovery || !state.Incomplete(latest, nil) {
		t.Fatal("re-enable did not require fresh evidence or retained input pointer")
	}
	if _, ok := pending.Finish(latest, true, nil, nil, nil, nil); ok {
		t.Fatal("accepted late pre-disable scan")
	}
	latest++
	state, ok = NewWriterScan(latest).Finish(latest, true, nil, nil, nil, nil)
	if !ok || state.Incomplete(latest, nil) || !state.Incomplete(latest, &disabled) {
		t.Fatal("fresh evidence did not replace the disabled snapshot")
	}
}
