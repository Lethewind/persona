package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A live scan on this machine: a server this test process runs is found as the pane's, with its title; pushed
// again only when that changes; gone once it stops.
func TestScanPortsFindsTheAgentsServer(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Scanned</title>")
	}))
	port := portOf(t, srv.URL)
	// The pane's agent (its first process) is not there; the test process is the pane's other process, as the
	// shell a server runs under would be.
	h := &procHost{bareHost: bareHost{kind: host.Herdr}, pids: []int{1 << 30, os.Getpid()}}
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(os.Stderr, "", 0)}
	ctx := context.Background()
	if !n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false) {
		t.Fatal("the first scan with a server should be a change")
	}
	ps := n.ports.PanePorts("w1:p1")
	i := slices.IndexFunc(ps, func(p proto.Port) bool { return p.Port == port })
	if i < 0 {
		t.Fatalf("port %d not found in %+v", port, ps)
	}
	if ps[i].Title != "Scanned" || ps[i].PID != os.Getpid() {
		t.Fatalf("port = %+v", ps[i])
	}
	if n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false) {
		t.Fatal("nothing changed: no push")
	}
	srv.Close()
	n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false)
	if slices.ContainsFunc(n.ports.PanePorts("w1:p1"), func(p proto.Port) bool { return p.Port == port }) {
		t.Fatal("a stopped server is still listed")
	}
}

// The same real HTTP listener must stay hidden on the Agent and visible on a child server (#14681, #32001).
func TestScanPortsLeavesOutAgentBehindAWrapper(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	port := portOf(t, srv.URL)
	const wrapper = 1 << 30
	for _, child := range []bool{false, true} {
		agent, server := os.Getpid(), wrapper+1
		if child {
			agent, server = server, agent
		}
		front := []herdr.Process{
			{PID: wrapper, Name: "wrapper", Argv: []string{"/opt/claude-tools/bin/wrapper", "run", "--"}},
			{PID: agent, Name: "2.1.330", Argv: []string{"/home/me/.local/bin/claude"}},
			{PID: server, Name: "node", Argv: []string{"node", "server.js"}},
		}
		n, f, _ := herdrNode(t)
		f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"pane_id": "w1:p1", "foreground_processes": front}})
		seedLiveAgents(n, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}})
		n.ports.Scan(context.Background(), portSources{n}, n.logger.Printf, false)
		if ps := n.ports.PanePorts("w1:p1"); slices.ContainsFunc(ps, func(p proto.Port) bool { return p.Port == port }) != child {
			t.Errorf("foreground child=%t: ports = %v", child, ps)
		}
		// Only the wrapper is reported. Resolve the Agent from the process tree before listing sockets.
		for _, cmd := range []string{"agy", "codex", "traex", "omp", "claude", "2.1.330"} {
			procs := map[int]portscan.Proc{
				wrapper: portscan.NewProc(0, "", "bwrap"),
				agent:   portscan.NewProc(wrapper, "", cmd),
				server:  portscan.NewProc(agent, "", "node"),
			}
			found, err := portscan.ScanListeners(context.Background(), procs, map[string][]int{"pane": {wrapper}}, nil, portscan.DefaultOSListeners)
			if err != nil || slices.ContainsFunc(found["pane"], func(l portscan.Listener) bool { return l.Port() == port }) != child {
				t.Errorf("%s child=%t: listeners = %v, %v", cmd, child, found, err)
			}
		}
	}
}

// A scan that keeps failing logs once, and once more when scans work again (#541: a line every 4 seconds).
func TestScanPortsLogsAFailureOnce(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("on Linux the scan reads /proc and has no command to fail")
	}
	var logs strings.Builder
	h := &procHost{bareHost: bareHost{kind: host.Herdr}, pids: []int{1 << 30, os.Getpid()}}
	n := &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		logger: log.New(&logs, "", 0)}
	ctx := context.Background()
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir()) // no ps, no lsof
	for range 3 {
		n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false)
	}
	if got := strings.Count(logs.String(), "\n"); got != 1 {
		t.Fatalf("3 failed scans logged %d lines:\n%s", got, logs.String())
	}
	t.Setenv("PATH", path)
	n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false)
	n.ports.Scan(ctx, portSources{n}, n.logger.Printf, false)
	if lines := strings.Split(strings.TrimSpace(logs.String()), "\n"); len(lines) != 2 || lines[1] != "ports: scanning again" {
		t.Fatalf("after recovering:\n%s", logs.String())
	}
}

// A forward that finds nothing listening asks for a scan that lists the sockets again.
func TestAForwardToAGonePortAsksForAListing(t *testing.T) {
	_, restore := portscan.SetDialerForTest(func(context.Context, int, string) (net.Conn, error) {
		return nil, errors.New("connection refused")
	})
	t.Cleanup(restore)
	n := &Node{}
	dialer := machineops.NewPortDialer(&n.ports, nil, nil, nil, nil, nil, nil)
	_, err := dialer.Dial(context.Background(), json.RawMessage(`{"id":"st1","port":3000}`))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "port_gone" {
		t.Fatalf("port.dial = %v", err)
	}
	select {
	case <-n.ports.KickChan():
	default:
		t.Fatal("no scan asked for")
	}
}

type procHost struct {
	bareHost
	pids []int
}

func (h *procHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return h.pids, nil }

func rawServer(t *testing.T, serve func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func portOf(t *testing.T, u string) int {
	t.Helper()
	i := strings.LastIndexByte(u, ':')
	p, err := strconv.Atoi(u[i+1:])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// startProc runs name args until the test ends (or it is stopped); its pid.
func startProc(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}
