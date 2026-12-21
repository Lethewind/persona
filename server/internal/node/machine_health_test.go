package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sysmon"
)

var (
	outOfProcesses = proto.MachineProblem{Kind: proto.ProblemProcesses, Severity: proto.ProblemCritical, Used: 2666, Limit: 2666,
		Culprit: "Helper", CulpritCount: 900}
	lowDisk = proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemWarning, Used: 99 << 30, Limit: 100 << 30,
		Mount: "/", Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome}}
	fullTemp = proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 8 << 30, Limit: 8 << 30,
		Mount: "/tmp", Holds: []string{proto.DiskHoldsTemp}}
)

// fakeHealth makes n read problems (and the start directory's disk problem, when disk is not empty) instead of the
// system, and counts the reads.
func fakeHealth(n *Node, problems []proto.MachineProblem, disk map[string]proto.MachineProblem) *int {
	reads := 0
	n.health.Read = func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace) { reads++; return problems, nil }
	n.health.ReadDisk = func(dir, _ string) (proto.MachineProblem, bool) { p, ok := disk[dir]; return p, ok }
	return &reads
}

// The sample loop reads the health at most every 30 seconds and sends the same problems in between.
func TestMachineProblemsReadAtMostEveryHealthEvery(t *testing.T) {
	n, _ := testNode(t)
	reads := fakeHealth(n, []proto.MachineProblem{lowDisk}, nil)
	t0 := time.Unix(1_800_000_000, 0)
	for _, at := range []time.Duration{0, 10 * time.Second, 29 * time.Second} {
		if got := n.machineProblems(t0.Add(at)); !reflect.DeepEqual(got, []proto.MachineProblem{lowDisk}) {
			t.Fatalf("at %v: %+v", at, got)
		}
	}
	if *reads != 1 {
		t.Fatalf("%d reads within 30 seconds, want 1", *reads)
	}
	n.machineProblems(t0.Add(30 * time.Second))
	if *reads != 2 {
		t.Fatalf("%d reads after 30 seconds, want 2", *reads)
	}
}

// The sample's disks come from the health read the problems came from: no read of their own, and they change only
// when that read is taken again.
func TestMachineDisksComeFromTheHealthRead(t *testing.T) {
	n, _ := testNode(t)
	if got := n.machineDisks(); got != nil {
		t.Fatalf("disks before any read: %+v", got)
	}
	root := proto.DiskSpace{Mount: "/", Holds: []string{proto.DiskHoldsPersona, proto.DiskHoldsHome}, Free: 40 << 30, Total: 100 << 30}
	reads := 0
	n.health.Read = func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace) {
		reads++
		d := root
		d.Free -= int64(reads-1) << 30
		return []proto.MachineProblem{lowDisk}, []proto.DiskSpace{d}
	}
	t0 := time.Unix(1_800_000_000, 0)
	n.machineProblems(t0)
	if got := n.machineDisks(); !reflect.DeepEqual(got, []proto.DiskSpace{root}) || reads != 1 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
	n.machineProblems(t0.Add(10 * time.Second))
	n.machineDisks()
	if reads != 1 {
		t.Fatalf("%d reads within 30 seconds, want 1", reads)
	}
	n.machineProblems(t0.Add(healthEvery))
	if got := n.machineDisks(); reads != 2 || len(got) != 1 || got[0].Free != 39<<30 {
		t.Fatalf("disks = %+v after %d reads", got, reads)
	}
}

// The disks checked: Persona's directory first, the latest start directories (newest first, at most 8, each once),
// the home and temporary directories and, on Linux, the root filesystem.
func TestHealthPaths(t *testing.T) {
	n, _ := testNode(t)
	n.home, n.dir = "/home/me", "/home/me/.persona"
	for i := range 10 {
		n.noteWorkspace("/work/" + string(rune('a'+i)))
	}
	n.noteWorkspace("/work/c/")
	got := n.healthPaths()
	var dirs []string
	for _, p := range got {
		dirs = append(dirs, p.String())
	}
	want := []string{"persona /home/me/.persona", "workspace /work/c", "workspace /work/j", "workspace /work/i",
		"workspace /work/h", "workspace /work/g", "workspace /work/f", "workspace /work/e", "workspace /work/d",
		"home /home/me", "temp " + os.TempDir()}
	if runtime.GOOS == "linux" {
		want = append(want, "system /")
	}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("paths =\n%q\nwant\n%q", dirs, want)
	}
}

// A start is refused, with the problem's numbers for the hub to word, when processes are at their limit; the node
// remembers the start's directory for the next samples.
func TestSessionStartRefusedOutOfProcesses(t *testing.T) {
	n, _ := testNode(t)
	fakeHealth(n, []proto.MachineProblem{lowDisk, outOfProcesses}, nil)
	cwd := t.TempDir()
	_, err := nodeCall(t, n, "session.start", map[string]any{"cwd": cwd, "prompt": "hello"})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.MachineUnhealthy {
		t.Fatalf("want a %s refusal, got %v", proto.MachineUnhealthy, err)
	}
	var data map[string]any
	if json.Unmarshal(re.Data, &data) != nil || data["reason"] != string(proto.ProblemProcesses) || data["used"] != float64(2666) ||
		data["limit"] != float64(2666) || data["culprit"] != "Helper" || data["delivered"] != "none" {
		t.Fatalf("refusal data = %s", re.Data)
	}
	if !strings.Contains(re.Message, "2666") || !strings.Contains(re.Message, "Helper") {
		t.Fatalf("refusal words = %q", re.Message)
	}
	ws := n.health.WorkspaceDirs()
	if len(ws) != 1 || ws[0] != filepath.Clean(cwd) {
		t.Fatalf("workspaces = %q", ws)
	}
}

// Which problems refuse a start: critical ones that break any start, or a full disk under the start's own directory;
// warnings, a full disk elsewhere and a relative directory's disk do not.
func TestStartHealthRefusal(t *testing.T) {
	ctx := context.Background()
	fullWork := proto.MachineProblem{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 4 << 30, Limit: 4 << 30,
		Mount: "/data", Holds: []string{proto.DiskHoldsWorkspace}}
	for _, c := range []struct {
		name     string
		problems []proto.MachineProblem
		disk     map[string]proto.MachineProblem
		cwd      string
		refused  proto.MachineProblemKind // the reason, "" for none
	}{
		{"nothing wrong", nil, nil, "/data/app", ""},
		{"warnings only", []proto.MachineProblem{lowDisk, {Kind: proto.ProblemOpenFiles, Severity: proto.ProblemWarning, Used: 930, Limit: 1024}}, nil, "/data/app", ""},
		{"a full temporary disk", []proto.MachineProblem{fullTemp}, nil, "/data/app", ""},
		{"another Agent's disk full", []proto.MachineProblem{fullWork}, nil, "/srv/other", ""},
		{"this start's disk full", nil, map[string]proto.MachineProblem{"/data/app": fullWork}, "/data/app", proto.ProblemDisk},
		{"this start's disk low", nil, map[string]proto.MachineProblem{"/data/app": {Kind: proto.ProblemDisk, Severity: proto.ProblemWarning}}, "/data/app", ""},
		{"a relative directory is not read", nil, map[string]proto.MachineProblem{"app": fullWork}, "app", ""},
		{"Persona's disk full", []proto.MachineProblem{{Kind: proto.ProblemDisk, Severity: proto.ProblemCritical, Used: 1, Limit: 1,
			Mount: "/", Holds: []string{proto.DiskHoldsPersona}}}, nil, "", proto.ProblemDisk},
		{"open files at the limit", []proto.MachineProblem{{Kind: proto.ProblemOpenFiles, Severity: proto.ProblemCritical, Used: 1010, Limit: 1024}}, nil, "", proto.ProblemOpenFiles},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _ := testNode(t)
			fakeHealth(n, c.problems, c.disk)
			err := n.startHealthRefusal(ctx, c.cwd)
			var got proto.MachineProblemKind
			var re *rpc.Error
			if errors.As(err, &re) {
				var data map[string]any
				_ = json.Unmarshal(re.Data, &data)
				reason, _ := data["reason"].(string)
				got = proto.MachineProblemKind(reason)
			} else if err != nil {
				t.Fatalf("not a coded refusal: %v", err)
			}
			if got != c.refused {
				t.Fatalf("refused for %q, want %q (%v)", got, c.refused, err)
			}
		})
	}
}

// The log says when a problem appears, changes severity or goes away, once each.
func TestHealthChanges(t *testing.T) {
	worse := lowDisk
	worse.Severity = proto.ProblemCritical
	for _, c := range []struct {
		name          string
		before, after []proto.MachineProblem
		want          []string
	}{
		{"nothing", nil, nil, nil},
		{"appears", nil, []proto.MachineProblem{lowDisk, outOfProcesses}, []string{
			"machine health: disk / (persona, home) has 1024 MiB free of 102400 MiB, warning",
			"machine health: processes 2666 of their limit 2666, critical; Helper holds 900 ended processes it never reaped"}},
		{"unchanged", []proto.MachineProblem{lowDisk}, []proto.MachineProblem{lowDisk}, nil},
		{"worse", []proto.MachineProblem{lowDisk}, []proto.MachineProblem{worse}, []string{
			"machine health: disk / (persona, home) has 1024 MiB free of 102400 MiB, critical"}},
		{"gone", []proto.MachineProblem{lowDisk, outOfProcesses}, []proto.MachineProblem{outOfProcesses}, []string{
			"machine health: disk / is fine again"}},
	} {
		if got := healthChanges(c.before, c.after); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
