package upgradetest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/update"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func startTestHubProcess(t *testing.T, home, addr, hubDSN string) (baseURL string, stop func()) {
	t.Helper()
	cfgRaw, err := json.Marshal(map[string]any{
		"listen":       addr,
		"database_url": hubDSN,
		"token":        "owner-test-token",
		"assistant":    map[string]any{"external": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), cfgRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- hub.Run(ctx, update.Build{Version: "v0.0.0-test"})
	}()
	baseURL = "http://" + addr
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		resp, err := http.Get(baseURL + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("hub.Run exited before health became ready: %v", err)
		case <-deadline:
			cancel()
			<-done
			t.Fatal("hub health did not become ready in time")
		case <-tick.C:
		}
	}
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("hub.Run did not stop in time")
		}
	}
	t.Cleanup(stop)
	return baseURL, stop
}

func TestHubBusEpochMonotonicFencingAndRestart(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)

	// Seed one manager identity and one component identity directly in Hub PG.
	store, err := db.Open(t.Context(), hubDSN, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	const (
		mgrTok  = "jb_epoch_test_manager_token_0001"
		compTok = "jb_epoch_test_component_token_01"
	)
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "助手"}, sha256Hex(mgrTok)); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: "comp-epoch", Role: bus.RoleComponent, Name: "Epoch Comp"}, sha256Hex(compTok)); err != nil {
		store.Close()
		t.Fatal(err)
	}
	store.Close()

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, stopHub1 := startTestHubProcess(t, home, addr, hubDSN)

	// Client A connects first in enforce mode and receives bus_epoch=1.
	ctxA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	supersededA := make(chan bus.ReplacedInfo, 1)
	clientA := &bus.Client{
		Hub: baseURL, Token: mgrTok, HelloMethod: assistantwire.MethodHello,
		HelloParams:        func() any { return map[string]any{"id": assistantwire.AssistantID, "host": "host-a"} },
		Backoff:            20 * time.Millisecond,
		StopWhenSuperseded: true,
		EpochMode:          func() bus.EpochMode { return bus.EpochModeEnforce },
		OnSuperseded:       func(info bus.ReplacedInfo) { supersededA <- info },
	}
	doneA := make(chan error, 1)
	go func() { doneA <- clientA.Run(ctxA) }()
	if err := clientA.Wait(t.Context()); err != nil {
		t.Fatalf("clientA Wait: %v", err)
	}
	if ep := clientA.EpochStats().CurrentEpoch(); ep != 1 {
		t.Fatalf("clientA initial bus_epoch = %d, want 1", ep)
	}

	// Client B connects with the same token: receives bus_epoch=2 and cleanly supersedes Client A with zero kick-loop.
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()
	clientB := &bus.Client{
		Hub: baseURL, Token: mgrTok, HelloMethod: assistantwire.MethodHello,
		HelloParams:        func() any { return map[string]any{"id": assistantwire.AssistantID, "host": "host-b"} },
		Backoff:            20 * time.Millisecond,
		StopWhenSuperseded: true,
		EpochMode:          func() bus.EpochMode { return bus.EpochModeEnforce },
	}
	doneB := make(chan error, 1)
	go func() { doneB <- clientB.Run(ctxB) }()
	if err := clientB.Wait(t.Context()); err != nil {
		t.Fatalf("clientB Wait: %v", err)
	}
	if ep := clientB.EpochStats().CurrentEpoch(); ep != 2 {
		t.Fatalf("clientB bus_epoch = %d, want 2", ep)
	}

	select {
	case err := <-doneA:
		if !errors.Is(err, bus.ErrSuperseded) {
			t.Fatalf("clientA returned %v, want bus.ErrSuperseded", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("clientA did not yield on CloseReplaced 4001")
	}
	select {
	case info := <-supersededA:
		if !info.HasEpoch() || info.Epoch() != 2 || info.Prev() != 1 || info.By() != clientB.InstanceTag() {
			t.Fatalf("clientA ReplacedInfo = epoch:%d prev:%d by:%q (want 2, 1, %q)",
				info.Epoch(), info.Prev(), info.By(), clientB.InstanceTag())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("clientA OnSuperseded not called")
	}
	// Client B must stay stably connected (not kicked back).
	select {
	case err := <-doneB:
		t.Fatalf("clientB exited unexpectedly: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if clientB.Peer() == nil {
		t.Fatal("clientB lost its bus peer")
	}

	// Component hello also receives a monotonic bus_epoch.
	ctxComp, cancelComp := context.WithCancel(t.Context())
	defer cancelComp()
	compClient := &bus.Client{
		Hub: baseURL, Token: compTok, HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any {
			return extwire.ComponentDeclaration{ID: "comp-epoch"}
		},
		Backoff: 20 * time.Millisecond,
	}
	doneComp := make(chan error, 1)
	go func() { doneComp <- compClient.Run(ctxComp) }()
	if err := compClient.Wait(t.Context()); err != nil {
		t.Fatalf("compClient Wait: %v", err)
	}
	if ep := compClient.EpochStats().CurrentEpoch(); ep != 1 {
		t.Fatalf("component bus_epoch = %d, want 1", ep)
	}
	cancelComp()
	<-doneComp
	cancelB()
	<-doneB
	stopHub1()

	// Restart Hub against the same Postgres DB: bus_epoch must continue monotonically (>= 3).
	baseURL2, stopHub2 := startTestHubProcess(t, home, upgradetest.Address(t), hubDSN)
	defer stopHub2()
	ctxC, cancelC := context.WithCancel(t.Context())
	defer cancelC()
	clientC := &bus.Client{
		Hub: baseURL2, Token: mgrTok, HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any { return map[string]any{"id": assistantwire.AssistantID, "host": "host-c"} },
		Backoff:     20 * time.Millisecond,
	}
	doneC := make(chan error, 1)
	go func() { doneC <- clientC.Run(ctxC) }()
	if err := clientC.Wait(t.Context()); err != nil {
		t.Fatalf("clientC Wait after Hub restart: %v", err)
	}
	if ep := clientC.EpochStats().CurrentEpoch(); ep != 3 {
		t.Fatalf("clientC bus_epoch after Hub restart = %d, want 3", ep)
	}
	cancelC()
	<-doneC
}
