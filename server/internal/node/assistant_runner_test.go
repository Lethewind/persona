//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every Claude conversation runs in a detached runner (the local switch and direct spawn path are gone):
// the hosted stdin/stdout round trip works, runner stderr stays in the runner log and out of the node log, killing
// the runner ends the watched conversation, and a resume starts a replacement runner with --resume.
func TestAssistantRunnerHostingAndResume(t *testing.T) {
	f := cliTestBash(t)
	dir, err := os.MkdirTemp("", "pr4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f.n.dir = dir
	writeNodeClaudeSettings(t, f.n.dir, f.n.bin)
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\necho 'fixture runner stderr error' >&2\n"+fakeCLI, 0700)
	id := newUUID()
	p, err := f.n.spawnClaude(id, t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if p.runner == nil {
		t.Fatal("conversation is not runner-hosted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "hosted stdin round trip", func() bool { return strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) })
	cliWait(t, "hosted stdout reaches the node", func() bool {
		f.fh.mu.Lock()
		defer f.fh.mu.Unlock()
		return strings.Contains(strings.Join(f.fh.deltas, ""), "hello")
	})
	process, _ := os.FindProcess(p.runner.runnerPID)
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-ctx.Done():
		t.Fatal("process did not exit")
	}
	next, err := f.n.spawnClaude(id, p.cwd, "claude", true, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if err := next.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.file("cli-argv"), "--resume "+id) {
		t.Fatal("replacement did not resume")
	}
	next.stop()
	select {
	case <-next.exited:
	case <-ctx.Done():
		t.Fatal("replacement did not stop")
	}
	log, err := os.ReadFile(filepath.Join(dir, "logs", "runner-"+id+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "fixture runner stderr error") {
		t.Fatal("runner stderr missing")
	}
	if strings.Contains(f.log.String(), "fixture runner stderr error") {
		t.Fatal("runner stderr leaked into node log")
	}
}

func TestAssistantRunnerGateEnvOnlyRewritesLocalBase(t *testing.T) {
	env := []string{"BASE=http://127.0.0.1:123/key", "OTHER=https://example.com", "PATH=/usr/bin"}
	got := runnerGateEnv(env, "http://127.0.0.1:456", "127.0.0.1:123")
	if got[0] != "BASE=http://127.0.0.1:456/key" || got[1] != env[1] || got[2] != env[2] || env[0] != "BASE=http://127.0.0.1:123/key" {
		t.Fatal(got)
	}
}

func TestAssistantRunnerGateCredentialsStayInNode(t *testing.T) {
	api := newFakeAPI(t)
	n, cwd := gateNode(t, api.URL)
	dir, err := os.MkdirTemp("", "pr4-gate-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	n.dir = dir
	env, release := n.assistantLarkEnv(cwd, "fixture-session")
	defer release()
	if strings.Contains(strings.Join(env, "\n"), "test-token") {
		t.Fatal("gate credentials in child env")
	}
	socket, cleanup, err := n.runnerGateSocket("fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, dir, filepath.Join(dir, "logs"), "fixture", runnerproto.Resources{GateSocket: socket})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	gp := n.gates()
	gp.mu.Lock()
	local := gp.ln.Addr().String()
	gp.mu.Unlock()
	env = runnerGateEnv(env, prepared.Endpoints().GateBase, local)
	base, _ := envOf(env, "EXAMPLE_BASE")
	if code, _ := send(t, "GET", base+"/api/v1/me", ""); code != 200 {
		t.Fatalf("forwarded gate status %d", code)
	}
	seen := api.requests()
	if len(seen) != 1 || seen[0].Auth != "Bearer test-token" {
		t.Fatal("node did not inject credential")
	}
	release()
	if code, _ := send(t, "GET", base+"/api/v1/me", ""); code != 404 {
		t.Fatal("released lease still forwards")
	}
}

func TestAssistantRunnerPreservesMissingCommandExit(t *testing.T) {
	f := cliTestBash(t)
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\nexit 127\n", 0700)
	p, err := f.n.spawnClaude(newUUID(), t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("missing command did not exit")
	}
	if !p.missingCommand() {
		t.Fatal("runner lost child exit status 127")
	}
}

func TestAssistantRunnerCacheWarmTripPropagatesAndBypasses(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	const launcher = "runner-cache-gateway"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/private-provider-path/v1/messages" {
			panic(http.ErrAbortHandler)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	upstream := up.URL + "/private-provider-path"
	f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", BaseURL: upstream}})
	e := cliExec()
	e.IsMain = true
	e.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cwd := t.TempDir()
	id, err := f.n.assistantSend(ctx, "", cwd, launcher, "initial turn", nil, "", "", e)
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	first := f.proc(id)
	if first == nil || first.runner == nil || first.cacheProxy == nil {
		t.Fatal("hosted conversation did not mount a runner cache proxy")
	}
	path := filepath.Join(cwd, id+".jsonl")
	writeFile(t, path, `{"type":"user","message":{"role":"user","content":"initial turn"}}`+"\n")
	f.n.setPath(id, path)

	for i := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, first.cacheProxy.BaseURL()+"/v1/messages", strings.NewReader(cacheFixtureBody))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("failure %d: status %d", i+1, resp.StatusCode)
		}
	}
	cliWait(t, "runner cache trip propagates to node", func() bool { return first.cacheProxy.Tripped() })

	if _, err := f.n.assistantSend(ctx, id, cwd, launcher, "continue directly", nil, "", "", e); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	next := f.proc(id)
	if next == nil || next == first || next.runner == nil || first.alive() || next.cacheProxy != nil {
		t.Fatal("next message did not replace the tripped hosted CLI with a direct hosted CLI")
	}
	if logs := f.log.String(); strings.Contains(logs, "private-provider-path") {
		t.Fatalf("the provider's private path reached the log: %q", logs)
	}
	next.stop()
	select {
	case <-next.exited:
	case <-ctx.Done():
		t.Fatal("replacement hosted CLI did not exit")
	}
}

// A node that ends without stopping its runners (a crash, SIGKILL, the update recovery process stopping a version
// that never confirmed) leaves them running; a runner that dies too, with no node watching it, leaves its names with no
// owner at all. The next node process owns neither; its launch for the conversation reclaims them and starts, instead
// of failing on the taken names.
func TestAssistantRunnerReclaimsWhatAnEarlierNodeLeft(t *testing.T) {
	for _, left := range []string{"running", "names"} {
		t.Run(left, func(t *testing.T) {
			f := cliTestBash(t)
			f.n.dir = shortTempDir(t) // its runners' unix socket paths stay short (macOS)
			writeNodeClaudeSettings(t, f.n.dir, f.n.bin)
			writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0700)
			id := newUUID()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cwd := t.TempDir()
			var p *assistantProc
			if left == "running" {
				var err error
				if p, err = f.n.spawnClaude(id, cwd, "claude", false, false, cliExec()); err != nil {
					t.Fatal(err)
				}
				if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.n.prepareRunnerProcess(ctx, id, id, runnerproto.Resources{}, false); err == nil {
					t.Fatal("a second launch reclaimed a runner this process owns")
				}
				// The node process that launched it is gone, with its control connection, gate listener and launch slot (its
				// reader closes the listener, then frees the slot). Nothing adopts the runner.
				if _, ok := p.runner.handOff(runnerHandoverWithin); !ok {
					t.Fatal("the runner was not handed off")
				}
				cliWait(t, "the earlier node to let the runner go", func() bool { return runnerSlots.owner(id) == nil })
				liveAssistants.Delete(p)
			} else {
				leaveOwnerlessRunnerNames(t, f.n.dir, id)
			}
			next, err := f.n.spawnClaude(id, cwd, "claude", left == "running", false, cliExec())
			if err != nil {
				t.Fatalf("launch over what the earlier node left: %v", err)
			}
			if err := next.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
				t.Fatal(err)
			}
			if p != nil {
				if !strings.Contains(f.file("cli-argv"), "--resume "+id) {
					t.Fatal("replacement did not resume")
				}
				m := p.runner.meta
				cliWait(t, "the earlier runner and its CLI to end", func() bool {
					return !(osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) && !(osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID)
				})
			}
			next.stop()
			select {
			case <-next.exited:
			case <-ctx.Done():
				t.Fatal("replacement did not stop")
			}
		})
	}
}

// leaveOwnerlessRunnerNames leaves what a runner and its node, both gone, leave behind: metadata naming an ended
// process, a socket and gate socket nobody accepts on, and a spill directory.
func leaveOwnerlessRunnerNames(t *testing.T, dir, id string) {
	t.Helper()
	root := filepath.Join(dir, "run", "runners")
	if err := os.MkdirAll(filepath.Join(root, id+".events"), 0700); err != nil {
		t.Fatal(err)
	}
	gone := exec.Command("sh", "-c", "exec sleep 30")
	if err := gone.Start(); err != nil {
		t.Fatal(err)
	}
	start := osproc.Identify(gone.Process.Pid).Start
	_ = gone.Process.Kill()
	_ = gone.Wait()
	socket := filepath.Join(root, id+".sock")
	meta, _ := json.Marshal(runnerproto.Metadata{Conv: id, PID: gone.Process.Pid, StartTime: start, RunnerProtocol: runnerproto.Protocol, Socket: socket})
	if err := os.WriteFile(filepath.Join(root, id+".json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{socket, filepath.Join(root, id+".gate")} {
		ln, err := net.Listen("unix", name)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
	}
}

// A data folder whose path leaves no directory for a conversation's runner socket names (a long custom data folder,
// with no short runtime directory and a long home) refuses the start in words, data_dir_too_long with the folder and
// nothing delivered, before anything is bound: not the bare "invalid argument" a bind would give.
func TestRunnerStartHandlesADataFolderTooLongForItsSockets(t *testing.T) {
	n, _ := testNode(t)
	long := filepath.Join(shortTempDir(t), strings.Repeat("d", 90))
	n.dir = long
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("HOME", long)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(long, ".cache"))
	t.Setenv("LOCALAPPDATA", long)
	if runtime.GOOS != "windows" {
		if err := runnerPathsFit(long, newUUID()); err != nil {
			t.Fatal(err)
		}
		root, err := os.ReadFile(filepath.Join(long, "run", "runner-root"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(string(root)) })
		if filepath.Dir(string(root)) != "/tmp" {
			t.Fatalf("root=%q", root)
		}
		return
	}
	id := newUUID()
	_, err := n.prepareRunnerProcess(context.Background(), id, id, runnerproto.Resources{}, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "data_dir_too_long" {
		t.Fatalf("error = %v, want data_dir_too_long", err)
	}
	var data map[string]any
	if json.Unmarshal(re.Data, &data) != nil || data["folder"] != long || data["delivered"] != "none" {
		t.Fatalf("refusal data = %s", re.Data)
	}
	if _, err := os.Stat(filepath.Join(long, "run")); !os.IsNotExist(err) {
		t.Fatalf("something was made for the runner before the refusal: %v", err)
	}
}
