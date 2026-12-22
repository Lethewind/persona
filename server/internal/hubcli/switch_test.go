package hubcli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "upgrade" && os.Args[2] == "check" {
		if err := Upgrade(context.Background(), os.Args[2:], os.Stdout); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeEdge answers on the hub's control socket as an edge whose active slot runs slot ("": nothing serves), and sends
// the binary each switch asks for.
func fakeEdge(t *testing.T, slot string, result ...hubedge.Msg) <-chan string {
	t.Helper()
	root, err := os.MkdirTemp("", "psw") // short: a unix socket's path has a length limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("PERSONA_HOME", root)
	if err := os.MkdirAll(filepath.Dir(hub.ControlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", hub.ControlPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	asked := make(chan string, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var m hubedge.Msg
			if json.NewDecoder(c).Decode(&m) == nil {
				r := hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto, Version: "v1", Build: 1, Slot: "a", Binary: slot}
				if m.T == hubedge.MsgSwitch {
					asked <- m.Binary
					r = hubedge.Msg{T: hubedge.MsgDone, OK: true, Version: "v2", Build: 2}
				}
				if len(result) > 0 && result[0].T == r.T {
					r = result[0]
				}
				_ = json.NewEncoder(c).Encode(r)
			}
			_ = c.Close()
		}
	}()
	return asked
}

func TestDoctorReportsOnlyAReplacedEdge(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		fakeEdge(t, "/bin/personad", hubedge.Msg{T: hubedge.MsgStatus, EdgeReplaced: replaced})
		var out strings.Builder
		if err := doctor(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		message := i18n.T(i18n.Terminal(), "hub-cli.edge_replaced")
		if strings.Contains(out.String(), message) != replaced {
			t.Fatalf("edge replaced=%t, report:\n%s", replaced, out.String())
		}
	}
}

func TestSwitchSyncsLocalNodeOnlyAfterSuccessfulTakeover(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'direct_start\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		ok   bool
		sync bool
	}{
		{name: "default", ok: true, sync: true},
		{name: "operator opt-out", ok: true, args: []string{"--hub-only"}},
		{name: "status", ok: true, args: []string{"--status"}},
		{name: "failed takeover"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeEdge(t, binary, hubedge.Msg{T: hubedge.MsgDone, OK: tc.ok, Version: "v2", Build: 2, Reason: "failed"})
			calls := 0
			err := runHubSwitchWith(tc.args, func(_ context.Context, version string, build int64) error {
				calls++
				if version != "v2" || build != 2 {
					t.Fatalf("reloaded for %s build %d", version, build)
				}
				return nil
			})
			if (err == nil) != tc.ok || (calls == 1) != tc.sync {
				t.Fatalf("switch error %v, local reload requests %d", err, calls)
			}
		})
	}
}

// Without --binary, a switch goes on with the program the edge's active slot runs, whichever program asks for it
// (`persona-hub switch` or `personad hub switch`; here the test binary, neither): a hub on personad stays on personad,
// one on persona-hub stays on persona-hub (docs/operations/hub-restart.md "Blue-green switching: the hub's edge").
func TestSwitchKeepsTheProgramTheHubRuns(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"personad", "personad.prev", "persona-hub", "persona-hub.prev"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nprintf 'direct_start\\n'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	personad, split := filepath.Join(bin, "personad"), filepath.Join(bin, "persona-hub")
	for _, c := range []struct {
		name, slot, want string
		args             []string
	}{
		{name: "the slot runs personad", slot: personad, want: personad},
		{name: "the slot runs persona-hub", slot: split, want: split},
		// a deploy's switch that failed went back to the old build of the program
		{name: "the slot went back to personad.prev", slot: personad + ".prev", want: personad},
		{name: "the slot went back to persona-hub.prev", slot: split + ".prev", want: split},
		{name: "--binary says which", slot: personad, want: split, args: []string{"--binary", split}},
	} {
		t.Run(c.name, func(t *testing.T) {
			asked := fakeEdge(t, c.slot)
			if err := runHubSwitch(c.args); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-asked:
				if got != c.want {
					t.Fatalf("switched to %s, want %s", got, c.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no switch asked for")
			}
		})
	}
}

// With nothing serving there is no program to go on with: the switch names the server binary, this one when it is not
// persona-hub. A real edge only takes such a switch once a slot is up again; while it backs off it refuses any.
func TestSwitchWithNothingServing(t *testing.T) {
	t.Setenv("PERSONA_DATABASE_URL", "")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	asked := fakeEdge(t, "")
	if err := runHubSwitch(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-asked:
		if got != want {
			t.Fatalf("switched to %s, want %s", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no switch asked for")
	}
}

func TestSwitchRefusesCutoverBeforeAnOlderEdgeCanStartIt(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'requires_controlled_update: use controlled update\\n'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	asked := fakeEdge(t, binary)
	if err := runHubSwitch(nil); err == nil || !strings.Contains(err.Error(), "requires_controlled_update") {
		t.Fatalf("cutover candidate was not refused: %v", err)
	}
	select {
	case b := <-asked:
		t.Fatalf("the older Edge was asked to start %s", b)
	default:
	}
}

// --status only says what serves now: with --binary, --prev or --timeout it refuses (exit 1 through main, as the other
// mistakes of hub switch; hub-systemd.sh reads any other code as "no edge") instead of printing the status and
// dropping them, before it asks the edge anything.
func TestSwitchStatusTakesNoOtherFlags(t *testing.T) {
	asked := fakeEdge(t, "/bin/personad")
	for _, args := range [][]string{{"--status", "--binary", "x"}, {"--prev", "x", "--status"}, {"--status", "--timeout", "1m"}} {
		if err := runHubSwitch(args); err == nil || !strings.Contains(err.Error(), "--status") {
			t.Errorf("%q: %v, want it refused", args, err)
		}
	}
	if err := runHubSwitch([]string{"--status"}); err != nil {
		t.Fatalf("--status: %v", err)
	}
	select {
	case b := <-asked:
		t.Fatalf("a status asked the edge to switch to %s", b)
	default:
	}
}

func TestSwitchExternalSlotsHoldUnholdAndTarget(t *testing.T) {
	root, err := os.MkdirTemp("", "pswe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("PERSONA_HOME", root)
	if err := os.MkdirAll(filepath.Dir(hub.ControlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", hub.ControlPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	gotMsgs := make(chan hubedge.Msg, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var m hubedge.Msg
			if json.NewDecoder(c).Decode(&m) == nil {
				if m.T != hubedge.MsgStatus {
					gotMsgs <- m
				}
				var r hubedge.Msg
				switch m.T {
				case hubedge.MsgStatus:
					r = hubedge.Msg{
						T: hubedge.MsgStatus, Proto: hubedge.Proto, Version: "v1", Build: 1, Slot: "blue",
						ExternalSlots: true, StandbySlots: map[string]string{"green": "standby"},
					}
				case hubedge.MsgHold, hubedge.MsgUnhold:
					r = hubedge.Msg{T: hubedge.MsgDone, OK: true, Slot: "blue", Version: "v1", Build: 1}
				case hubedge.MsgSwitch:
					r = hubedge.Msg{T: hubedge.MsgDone, OK: true, Slot: m.TargetSlot, Version: "v2", Build: 2}
				}
				_ = json.NewEncoder(c).Encode(r)
			}
			_ = c.Close()
		}
	}()

	for _, bad := range [][]string{
		{"--hold", "--unhold"},
		{"--hold", "--to", "green"},
		{"--to", "green", "--binary", "/bin/personad"},
	} {
		if err := runHubSwitch(bad); err == nil {
			t.Errorf("args %q: expected error", bad)
		}
	}
	if err := runHubSwitch([]string{"--hold"}); err != nil {
		t.Fatalf("--hold: %v", err)
	}
	if m := <-gotMsgs; m.T != hubedge.MsgHold || m.Kind != hubedge.KindDeploy {
		t.Fatalf("got %+v, want MsgHold with KindDeploy", m)
	}
	if err := runHubSwitch([]string{"--unhold"}); err != nil {
		t.Fatalf("--unhold: %v", err)
	}
	if m := <-gotMsgs; m.T != hubedge.MsgUnhold {
		t.Fatalf("got %+v, want MsgUnhold", m)
	}
	if err := runHubSwitchWith([]string{"--to", "green", "--hub-only"}, func(context.Context, string, int64) error {
		t.Error("unexpected syncNode with --hub-only")
		return nil
	}); err != nil {
		t.Fatalf("--to green: %v", err)
	}
	if m := <-gotMsgs; m.T != hubedge.MsgSwitch || m.TargetSlot != "green" {
		t.Fatalf("got %+v, want MsgSwitch TargetSlot=green", m)
	}
}

func TestSwitchAllowClientIncompatFlag(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "personad")
	script := `#!/bin/sh
case "$*" in
  "upgrade check")
    printf 'client_compat_warning\n1 registered device runs an app too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 1
    ;;
  "upgrade check --allow-client-incompat")
    printf 'direct_start\n1 registered device runs an app too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 0
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "pswa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("PERSONA_HOME", root)
	if err := os.MkdirAll(filepath.Dir(hub.ControlPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", hub.ControlPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	gotMsgs := make(chan hubedge.Msg, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var m hubedge.Msg
			if json.NewDecoder(c).Decode(&m) == nil {
				r := hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto, Version: "v1", Build: 1, Slot: "a", Binary: binary}
				if m.T == hubedge.MsgSwitch {
					gotMsgs <- m
					r = hubedge.Msg{T: hubedge.MsgDone, OK: true, Version: "v2", Build: 2}
				}
				_ = json.NewEncoder(c).Encode(r)
			}
			_ = c.Close()
		}
	}()

	for _, bad := range [][]string{
		{"--status", "--allow-client-incompat"},
		{"--hold", "--allow-client-incompat"},
		{"--unhold", "--allow-client-incompat"},
		{"--to", "green", "--allow-client-incompat"},
	} {
		if err := runHubSwitch(bad); err == nil {
			t.Errorf("args %q: expected error", bad)
		}
	}

	if err := runHubSwitch(nil); err == nil || !strings.Contains(err.Error(), "client_compat_warning") {
		t.Fatalf("default switch without override = %v, want client_compat_warning", err)
	}
	select {
	case m := <-gotMsgs:
		t.Fatalf("blocked switch contacted Edge: %+v", m)
	default:
	}

	if err := runHubSwitchWith([]string{"--allow-client-incompat", "--hub-only"}, func(context.Context, string, int64) error {
		t.Error("unexpected syncNode with --hub-only")
		return nil
	}); err != nil {
		t.Fatalf("switch --allow-client-incompat: %v", err)
	}
	select {
	case m := <-gotMsgs:
		if m.T != hubedge.MsgSwitch || m.Kind != hubedge.KindDeploy || m.Binary != binary || !m.AllowClientIncompat {
			t.Fatalf("edge switch message = %+v, want KindDeploy AllowClientIncompat=true", m)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no switch message received by Edge")
	}
}

func TestSwitchAllowClientIncompatMixedVersionEdges(t *testing.T) {
	warnBinary := filepath.Join(t.TempDir(), "personad-warn")
	warnScript := `#!/bin/sh
case "$*" in
  "upgrade check")
    printf 'client_compat_warning\n1 registered device runs an app too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 1
    ;;
  "upgrade check --allow-client-incompat")
    printf 'direct_start\n1 registered device runs an app too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 0
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(warnBinary, []byte(warnScript), 0o755); err != nil {
		t.Fatal(err)
	}
	blockedBinary := filepath.Join(t.TempDir(), "personad-cutover")
	if err := os.WriteFile(blockedBinary, []byte("#!/bin/sh\nprintf 'requires_controlled_update: use controlled update\\n'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	okBinary := filepath.Join(t.TempDir(), "personad-ok")
	if err := os.WriteFile(okBinary, []byte("#!/bin/sh\nprintf 'direct_start\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	serveEdge := func(t *testing.T, status hubedge.Msg) <-chan hubedge.Msg {
		t.Helper()
		root, err := os.MkdirTemp("", "pswm")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		t.Setenv("PERSONA_HOME", root)
		if err := os.MkdirAll(filepath.Dir(hub.ControlPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", hub.ControlPath())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		got := make(chan hubedge.Msg, 4)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				var m hubedge.Msg
				if json.NewDecoder(c).Decode(&m) == nil {
					r := status
					if m.T == hubedge.MsgSwitch {
						got <- m
						r = hubedge.Msg{T: hubedge.MsgDone, OK: true, Version: "v2", Build: 2}
					}
					_ = json.NewEncoder(c).Encode(r)
				}
				_ = c.Close()
			}
		}()
		return got
	}

	// Older gated Edge (RecoveryGate=true, ClientCompatOverride=false):
	//  - valid override falls back to exitNoEdge (exit 3) so hub-systemd.sh restarts once to upgrade the Edge;
	//  - hard-blocked candidate STILL fails with exit 1 (not exitNoEdge) before reaching the Edge;
	//  - ordinary switch without --allow-client-incompat still hot-switches cleanly.
	t.Run("older_gated_edge_requires_restart_only_for_admitted_override", func(t *testing.T) {
		got := serveEdge(t, hubedge.Msg{
			T: hubedge.MsgStatus, Proto: hubedge.Proto, Version: "v1", Build: 1, Slot: "a",
			Binary: warnBinary, RecoveryGate: true, ClientCompatOverride: false,
		})
		err := runHubSwitchWith([]string{"--allow-client-incompat", "--hub-only"}, func(context.Context, string, int64) error { return nil })
		var ne exitNoEdgeError
		if !errors.As(err, &ne) || !strings.Contains(err.Error(), "predates --allow-client-incompat") {
			t.Fatalf("err = %v, want exitNoEdgeError for older gated edge", err)
		}
		select {
		case m := <-got:
			t.Fatalf("older gated edge should not receive MsgSwitch for override: %+v", m)
		default:
		}

		// Hard gate (requires_controlled_update) must return ordinary error (exit 1), NEVER exitNoEdge (exit 3).
		err = runHubSwitchWith([]string{"--binary", blockedBinary, "--allow-client-incompat", "--hub-only"}, func(context.Context, string, int64) error { return nil })
		if err == nil || errors.As(err, &ne) || !strings.Contains(err.Error(), "requires_controlled_update") {
			t.Fatalf("blocked candidate err = %v, want non-exitNoEdge requires_controlled_update", err)
		}

		// Ordinary switch without --allow-client-incompat against the same older gated edge still hot-switches.
		if err := runHubSwitchWith([]string{"--binary", okBinary, "--hub-only"}, func(context.Context, string, int64) error { return nil }); err != nil {
			t.Fatalf("ordinary switch against older gated edge failed: %v", err)
		}
		select {
		case m := <-got:
			if m.T != hubedge.MsgSwitch || m.Binary != okBinary || m.AllowClientIncompat {
				t.Fatalf("ordinary switch msg = %+v", m)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("ordinary switch never reached older gated edge")
		}
	})

	// New gated Edge (RecoveryGate=true, ClientCompatOverride=true): hot-switches with AllowClientIncompat=true.
	t.Run("new_gated_edge_hot_switches_with_override", func(t *testing.T) {
		got := serveEdge(t, hubedge.Msg{
			T: hubedge.MsgStatus, Proto: hubedge.Proto, Version: "v1", Build: 1, Slot: "a",
			Binary: warnBinary, RecoveryGate: true, ClientCompatOverride: true,
		})
		if err := runHubSwitchWith([]string{"--allow-client-incompat", "--hub-only"}, func(context.Context, string, int64) error { return nil }); err != nil {
			t.Fatalf("new gated edge override failed: %v", err)
		}
		select {
		case m := <-got:
			if m.T != hubedge.MsgSwitch || m.Binary != warnBinary || !m.AllowClientIncompat {
				t.Fatalf("new gated edge msg = %+v, want AllowClientIncompat=true", m)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("override switch never reached new gated edge")
		}
	})
}
