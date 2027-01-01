//go:build !windows

package devices

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayRig is a computer reached over ssh whose node is a resident persona-node, its relay at remote_bin in home,
// with an ssh that runs the hub's commands there and records them, and the hub's personad build of version v2.
type relayRig struct {
	m           *Machine
	home, relay string
	calls       string
	mu          sync.Mutex
	logs        []string
	v1, v2      string // personad builds that answer `version` with v1 / v2
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	isolateNodeBinaries(t)
	r := &relayRig{home: t.TempDir()}
	r.relay = filepath.Join(r.home, ".persona", "bin", "personad")
	r.v1 = builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "v1")
	r.v2 = builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "v2")
	copyFile(t, r.v2, filepath.Join(nodeBinaryDir(), "personad-"+runtime.GOOS+"-"+runtime.GOARCH))
	r.calls = relaySSH(t, r.home)
	d := newTestDevices(t)
	d.mu.Lock()
	d.cfg.HubVersion = "v2"
	d.mu.Unlock()
	d.logf = func(format string, args ...any) {
		r.mu.Lock()
		r.logs = append(r.logs, fmt.Sprintf(format, args...))
		r.mu.Unlock()
	}
	r.m = newMachine(d, MachineConfig{ID: "box", Kind: "ssh", SSHHost: "box.invalid"})
	r.m.info.Program, r.m.info.OS, r.m.info.Arch, r.m.via = nodeproto.ProgramPersonaNode, runtime.GOOS, runtime.GOARCH, "ssh"
	return r
}

// relaySSH puts an ssh first on PATH that runs the hub's command here, with HOME home, and records each command in the
// file it returns.
func relaySSH(t *testing.T, home string) string {
	t.Helper()
	stubs := t.TempDir()
	calls := filepath.Join(stubs, "calls")
	ssh := "#!/bin/sh\nfor a; do last=$a; done\nprintf '%s\\n' \"$last\" >> " + shellQuote(calls) + "\n" +
		"HOME=" + shellQuote(home) + " exec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(stubs, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

// refresh runs refreshRelay and says what it did: the relay's answer to `version` after it, and the ssh commands run,
// the installs among them.
func (r *relayRig) refresh(t *testing.T) (relay string, calls, installs int) {
	t.Helper()
	_ = os.Remove(r.calls)
	r.m.refreshRelay(context.Background())
	out, _ := exec.Command(r.relay, "version").Output()
	b, _ := os.ReadFile(r.calls)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(b) == 0 {
		lines = nil
	}
	for _, l := range lines {
		if strings.Contains(l, "gzip -dc") {
			installs++
		}
	}
	return strings.TrimSpace(string(out)), len(lines), installs
}

func (r *relayRig) logged(want string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Contains(strings.Join(r.logs, "\n"), want)
}

// An update of a resident persona-node replaced only the resident's executable, so the relay the hub starts over ssh
// stayed at an older build (#24327). After the update the relay is read, and the hub's personad goes in only when it
// differs, the old one kept as .prev; a current relay gets no transfer.
func TestRefreshRelayBringsAnOlderRelayToTheHubsBuild(t *testing.T) {
	r := newRelayRig(t)
	copyFile(t, r.v1, r.relay)
	if got, calls, installs := r.refresh(t); got != "v2" || calls != 2 || installs != 1 {
		t.Fatalf("relay %q after %d ssh calls, %d installs; want v2 after a read and one install", got, calls, installs)
	}
	if out, err := exec.Command(r.relay+".prev", "version").Output(); err != nil || strings.TrimSpace(string(out)) != "v1" {
		t.Fatalf("the replaced relay is not kept as .prev: %q %v", out, err)
	}
	if !r.logged("relay ~/.persona/bin/personad: v2, was v1") {
		t.Fatalf("logs %q", r.logs)
	}
	if got, calls, installs := r.refresh(t); got != "v2" || calls != 1 || installs != 0 {
		t.Fatalf("a current relay: %q after %d ssh calls, %d installs; want a read only", got, calls, installs)
	}
}

// Nothing is sent where the relay is not a separate personad on the way: a resident running personad (remote_bin
// itself, which its update replaced), a connection over tailcat; a relay that is a wrapper script is left alone; and
// an install that fails leaves the relay as it was and only says so (the resident node's update is not undone).
func TestRefreshRelayLeavesWhatIsNotItsToReplace(t *testing.T) {
	r := newRelayRig(t)
	copyFile(t, r.v1, r.relay)
	r.m.info.Program = nodeproto.ProgramPersonad
	if _, calls, _ := r.refresh(t); calls != 0 {
		t.Fatalf("a resident personad: %d ssh calls", calls)
	}
	r.m.info.Program, r.m.via = nodeproto.ProgramPersonaNode, "tailcat"
	if _, calls, _ := r.refresh(t); calls != 0 {
		t.Fatalf("over tailcat: %d ssh calls", calls)
	}
	r.m.via = "ssh"

	bin := filepath.Dir(r.relay)
	if err := os.Chmod(bin, 0o555); err != nil {
		t.Fatal(err)
	}
	got, calls, installs := r.refresh(t)
	_ = os.Chmod(bin, 0o755)
	if got != "v1" || calls != 2 || installs != 1 || !r.logged("relay ~/.persona/bin/personad left at v1") {
		t.Fatalf("a failed install: relay %q, %d calls, %d installs, logs %q", got, calls, installs, r.logs)
	}

	wrapper := "#!/bin/sh\nexec \"$HOME/tools/personad\" \"$@\"\n"
	if err := os.WriteFile(r.relay, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, calls, installs := r.refresh(t); calls != 1 || installs != 0 || !r.logged("it is a script") {
		t.Fatalf("a wrapper: %d calls, %d installs, logs %q", calls, installs, r.logs)
	}
	if b, _ := os.ReadFile(r.relay); string(b) != wrapper {
		t.Fatalf("the wrapper was replaced: %q", b)
	}
}

// The update's own path takes the relay along: a Redeploy of a resident persona-node over the node update RPC, on a
// computer reached over ssh, leaves its relay at the hub's build once the update is confirmed.
func TestRedeployOfAResidentNodeRefreshesItsRelay(t *testing.T) {
	isolateNodeBinaries(t)
	h, m, n, _ := linkedDeployFixture(t, "ssh") // the hub's version: new-build
	home, plat := t.TempDir(), runtime.GOOS+"-"+runtime.GOARCH
	relay := filepath.Join(home, ".persona", "bin", "personad")
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, "old-build"), relay)
	relaySSH(t, home)
	dir := nodeBinaryDir()
	copyFile(t, builtVersionedProgram(t, "personad", runtime.GOOS, runtime.GOARCH, h.hubVersion()), filepath.Join(dir, "personad-"+plat))
	node := filepath.Join(dir, "persona-node-"+plat)
	copyFile(t, builtProgram(t, nodeproto.ProgramPersonaNode, runtime.GOOS, runtime.GOARCH), node)
	_ = os.WriteFile(node+".version", []byte(h.hubVersion()+"\n"), 0o644)
	expected, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.expected = expected
	n.mu.Unlock()
	m.mu.Lock()
	m.info.Program, m.info.OS, m.info.Arch, m.via = nodeproto.ProgramPersonaNode, runtime.GOOS, runtime.GOARCH, "ssh"
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := h.Redeploy(ctx, m.cfg.ID); err != nil {
		t.Fatal(err)
	}
	waitMachine(t, m, 30*time.Second, func(s proto.Machine) bool { return !s.Deploying })
	if e := m.snapshot().DeployError; e != "" {
		t.Fatalf("the update failed: %s", e)
	}
	if out, err := exec.Command(relay, "version").Output(); err != nil || strings.TrimSpace(string(out)) != h.hubVersion() {
		t.Fatalf("relay after the update: %q %v, want %s", out, err, h.hubVersion())
	}
}
