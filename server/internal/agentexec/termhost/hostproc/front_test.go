package hostproc_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
)

func TestFrontBelow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		procs map[int]hostproc.Proc
		want  []string
		ok    bool
	}{
		{"the shell alone", map[int]hostproc.Proc{10: hostproc.NewProc(1, "", "powershell.exe"), 99: hostproc.NewProc(1, "", "explorer.exe")}, nil, true},
		{"Git Bash in Windows PowerShell", map[int]hostproc.Proc{
			10: hostproc.NewProc(1, "", "powershell.exe"), 11: hostproc.NewProc(10, "", "bash.exe"), 12: hostproc.NewProc(11, "", "bash.exe"),
		}, []string{"bash.exe", "bash.exe"}, true},
		{"pwsh in Git Bash", map[int]hostproc.Proc{
			10: hostproc.NewProc(1, "", "bash.exe"), 11: hostproc.NewProc(10, "", "bash.exe"), 12: hostproc.NewProc(11, "", "bash.exe"), 13: hostproc.NewProc(12, "", "pwsh.exe"),
		}, []string{"bash.exe", "bash.exe", "pwsh.exe"}, true},
		{"a program in front", map[int]hostproc.Proc{10: hostproc.NewProc(1, "", "pwsh.exe"), 30: hostproc.NewProc(10, "", "PING.EXE")}, []string{"PING.EXE"}, true},
		{"two children of the shell", map[int]hostproc.Proc{
			10: hostproc.NewProc(1, "", "pwsh.exe"), 31: hostproc.NewProc(10, "", "bash.exe"), 32: hostproc.NewProc(10, "", "node.exe"),
		}, nil, false},
		{"two children further down", map[int]hostproc.Proc{
			10: hostproc.NewProc(1, "", "powershell.exe"), 11: hostproc.NewProc(10, "", "bash.exe"), 12: hostproc.NewProc(11, "", "bash.exe"), 13: hostproc.NewProc(11, "", "sleep.exe"),
		}, nil, false},
		{"a process that names itself its parent", map[int]hostproc.Proc{10: hostproc.NewProc(1, "", "pwsh.exe"), 40: hostproc.NewProc(40, "", "x.exe")}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := hostproc.FrontBelow(tc.procs, 10)
			if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("frontBelow = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}
