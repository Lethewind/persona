//go:build !hub_shard || hub_update

package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update/updatetest"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestControlledTopologyRecognizesLegacyAndMissingDumpInInstallation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled topology fixture needs a Unix Hub")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("disposable PostgreSQL is required")
	}
	hubURL, dropHub, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropHub)
	managerURL, dropManager, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropManager)
	d, err := db.Open(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	h := newTestHub(t)
	h.cfg.DatabaseURL = hubURL
	h.upd.services = serviceFinder{}
	h.upd.target = func() (string, error) { return filepath.Join(h.cfg.dir, "personad"), nil }
	policy, err := installupgrade.ParseHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`))
	if err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	inspect := func() (installupgrade.CutoverPlan, string) {
		databases, err := inspectHubDatabases(t.Context(), h.cfg, active, policy)
		if err != nil {
			t.Fatal(err)
		}
		return databases.Plan(), h.upd.breakingTopology(t.Context(), databases.Plan(), databases.Split())
	}
	if plan, why := inspect(); plan.Empty() || why != "upgrade_split_database" {
		t.Fatalf("legacy installation: matched=%t reason=%q", !plan.Empty(), why)
	}
	parsed, err := url.Parse(managerURL)
	if err != nil {
		t.Fatal(err)
	}
	manager := managerconf.OwnDatabase{URL: managerURL, Name: parsed.Path[1:], Moved: time.Now()}
	if err := managerconf.WriteOwnDatabase(h.cfg.dir, manager); err != nil {
		t.Fatal(err)
	}
	d, err = db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.MarkMovedIn(t.Context(), "fresh install"); err != nil {
		d.Close()
		t.Fatal(err)
	}
	d.Close()
	t.Setenv("PATH", t.TempDir())
	if plan, why := inspect(); plan.Empty() || why != "upgrade_install_pg_dump" {
		t.Fatalf("missing dump tool: matched=%t reason=%q", !plan.Empty(), why)
	}
	h.slot = &hubedge.Slot{}
	t.Setenv("PERSONA_HOME", shortTempDir(t))
	if err := os.MkdirAll(filepath.Dir(ControlPath()), 0700); err != nil {
		t.Fatal(err)
	}
	edge, err := net.Listen("unix", ControlPath())
	if err != nil {
		t.Fatal(err)
	}
	defer edge.Close()
	for _, tc := range []struct {
		version int
		reason  string
	}{
		{0, "upgrade_restart_edge"},
		{1, "upgrade_restart_edge"},
		{2, "upgrade_install_pg_dump"},
		{3, "upgrade_install_pg_dump"},
	} {
		done := make(chan error, 1)
		go func() {
			conn, err := edge.Accept()
			if err == nil {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				_, err = bufio.NewReader(conn).ReadString('\n')
				if err == nil {
					err = json.NewEncoder(conn).Encode(hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto,
						RecoveryGate: true, Controlled: true, CutoverProto: tc.version})
				}
			}
			done <- err
		}()
		if plan, why := inspect(); plan.Empty() || why != tc.reason {
			t.Fatalf("Edge cutover version %d: matched=%t reason=%q, want %q", tc.version, !plan.Empty(), why, tc.reason)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestControlledTopologyRefusesServiceSharingHubProgram(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Edge-supported hosts")
	}
	root := t.TempDir()
	target := filepath.Join(root, "shared program", "personad")
	find := updateprogram.NewFinder(root, []updateprogram.UnitScope{updateprogram.NewUnitScope(false, root)}, nil)
	unit := filepath.Join(root, "node.service")
	for _, test := range []struct {
		program, command string
		exclusive        bool
	}{
		{target, "node --attach", false},
		{target, "node --stdio", false},
		{target, "hub run", true},
		{filepath.Join(root, "persona-node"), "node --attach", true},
	} {
		if err := os.WriteFile(unit, fmt.Appendf(nil, "[Service]\nExecStart=%q %s\n", test.program, test.command), 0600); err != nil {
			t.Fatal(err)
		}
		if got := exclusiveHubProgram(t.Context(), find, target); got != test.exclusive {
			t.Fatalf("%s %s, exclusive = %t", test.program, test.command, got)
		}
	}
	writeService(t, root, "node.plist", fmt.Sprintf(`<plist><dict><key>ProgramArguments</key><array>
		<string>%s</string><string>node</string><string>--attach</string></array></dict></plist>`, target))
	if exclusiveHubProgram(t.Context(), updateprogram.NewFinder(root, nil, []string{root}), target) {
		t.Fatal("launchd node shares the Hub program")
	}
}

func TestControlledTopologyRunningNode(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Edge-supported hosts")
	}
	target := resolvedPath(updatetest.ProgramSource(t, "personad", "", "", `package main
import ("fmt"; "io"; "os"; "os/exec")
func main() {
	if os.Args[1] == "assistant" {
		cmd := exec.Command(os.Getenv("TEST_NODE"), "node", os.Getenv("TEST_MODE"))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil { panic(err) }
		return
	}
	fmt.Println("ready")
	io.Copy(io.Discard, os.Stdin)
}`))
	manager := filepath.Join(filepath.Dir(target), "persona-manager")
	if err := os.Link(target, manager); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, parent, mode string
		exclusive          bool
	}{
		{"assistant", target, "--stdio", true},
		{"split manager", manager, "--stdio", true},
		{"external stdio", "", "--stdio", false},
		{"resident", "", "--attach", false},
		{"resident under assistant", target, "--attach", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, target, "node", test.mode)
			if test.parent != "" {
				cmd = exec.CommandContext(ctx, test.parent, "assistant")
				cmd.Env = append(os.Environ(), "TEST_NODE="+target, "TEST_MODE="+test.mode)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("node readiness: %q, %v", line, err)
			}
			if got := exclusiveHubProgram(ctx, serviceFinder{}, target); got != test.exclusive {
				t.Fatalf("exclusive = %t, want %t", got, test.exclusive)
			}
		})
	}
}
