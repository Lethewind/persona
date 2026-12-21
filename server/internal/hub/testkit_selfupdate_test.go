package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// updatingHub is a hub of build 202611021500 that updates from p, running target (its "binary"), with one machine.
// execs returns a copy of the paths the hub exec'd so far: the update runs exec on its own goroutine.
func updatingHub(t *testing.T, p *fakePublisher, channel string) (*Hub, *Machine, string, func() []string) {
	t.Helper()
	h := newTestHub(t)
	h.build = update.Make("v1-202611021500", channel, "202611021500", p.srv.URL+"/dl")
	h.version = h.build.Version
	u := h.upd
	u.client = p.srv.Client()
	u.idleEvery, u.confirmIn, u.manualIdle = 20*time.Millisecond, 300*time.Millisecond, 2*time.Second
	target := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	u.target = func() (string, error) { return target, nil }
	u.services = serviceFinder{} // not this computer's
	var mu sync.Mutex
	var execd []string
	u.exec = func(path string) error { mu.Lock(); execd = append(execd, path); mu.Unlock(); return nil }
	execs := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(execd) }
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "ssh"})
	m.online, m.listedOnce, m.info.MachineUID = true, true, "box"
	m.info.Capabilities = []string{nodeproto.NativeIdle}
	m.peer, _ = testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req map[string]string
		if method != nodeproto.MethodUpdateCheckIdle || json.Unmarshal(raw, &req) != nil || req["machine_uid"] != "box" {
			return nil, errors.New("not an idle check")
		}
		if req["confirm"] == "" {
			return map[string]string{"proof": "quiet"}, nil
		}
		return map[string]bool{"held": req["confirm"] == "quiet"}, nil
	}, nil)
	h.machines, h.byID["box"] = append(h.machines, m), m
	return h, m, target, execs
}

func setSessions(m *Machine, ss ...proto.Session) {
	m.mu.Lock()
	m.sessions = ss
	m.mu.Unlock()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-poll.C {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// waitForUpdate is waitFor for an update in progress: when it runs out it says where the update stood and where its
// goroutines were, so a run that stalls on a loaded machine shows what it waited on.
func waitForUpdate(t *testing.T, u *updater, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-time.After(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	v := u.view()
	t.Fatalf("timed out waiting for %s: update %q %q %q\n%s", what, v.State, v.Progress, v.Error, updateStacks())
}

// updateStacks are the stacks of the goroutines in an update (the hub's updater, internal/update).
func updateStacks() string {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "hub.(*updater)") || strings.Contains(g, "/internal/update.") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}
