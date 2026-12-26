package permconfirm_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/localpath"
)

type aliasTarget struct {
	cwd, runDir, existing, home, real, launcher, machine string
}

// bindAlias binds a continuation and reports the directories the task was left with.
func bindAlias(t *testing.T, granted string, in aliasTarget) (cwd, existing string, err error) {
	t.Helper()
	grant := db.TodoDecisionRow{ID: "decision", SourceMachine: "box", ExecutionMode: "acceptEdits", ExecutionWorkspace: granted, ExecutionAgent: "claude", ExecutionLauncher: "approved"}
	cwd = in.cwd
	original := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeExisting, Existing: in.existing}
	workspace := original
	same := func(a, b string) bool { return a == b }
	err = permconfirm.BindWorkspace(grant, in.home, in.real, in.launcher, "", "", in.runDir, in.machine, "", "", same, &cwd, &workspace)
	if err != nil {
		if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) || cwd != in.cwd || workspace != original || original.Existing != in.existing {
			t.Fatalf("refusal changed the task: cwd=%q workspace=%+v err=%v", cwd, workspace, err)
		}
	}
	return cwd, workspace.Existing, err
}

func all(dir, home, real string) aliasTarget {
	return aliasTarget{cwd: dir, runDir: dir, existing: dir, home: home, real: real}
}

func TestBindWorkspaceLinkedHome(t *testing.T) {
	const home, real = "/home/u", "/data/home/u"
	with := func(change func(*aliasTarget)) aliasTarget {
		in := all(real+"/app", home, real)
		change(&in)
		return in
	}
	for _, test := range []struct {
		name, granted string
		in            aliasTarget
		valid         bool
	}{
		{"granted real, asked link", real + "/app", all(home+"/app", home, real), true},
		{"granted link, asked real", home + "/app", all(real+"/app", home, real), true},
		{"granted real, asked tilde", real + "/app", all("~/app", home, real), true},
		{"the home itself", real, all(home, home, real), true},
		{"each directory spelled differently", home + "/app", aliasTarget{cwd: real + "/app", runDir: home + "/app", existing: "~/app", home: home, real: real}, true},
		{"windows junction", `D:\Users\u\app`, all(`C:\Users\u\app`, `C:\Users\u`, `D:\Users\u`), true},

		{"other directory", real + "/app", all(home+"/other", home, real), false},
		{"subdirectory", real + "/app", all(home+"/app/sub", home, real), false},
		{"name prefix of the home", real + "/app", all(home+"2/app", home, real), false},
		{"outside the home", "/srv/app", all("/opt/app", home, real), false},
		{"dot dot", real + "/app", all(home+"/link/../app", home, real), false},
		{"doubled separator", real + "/app", all(home+"//app", home, real), false},
		{"trailing separator", real + "/app", all(home+"/app/", home, real), false},
		{"unclean grant", real + "/link/../app", all(home+"/app", home, real), false},
		{"relative", real + "/app", all("app", home, real), false},
		{"node reports no link", real + "/app", all(home+"/app", home, ""), false},
		{"unknown home", real + "/app", all(home+"/app", "", real), false},
		{"relative real home", real + "/app", all(home+"/app", home, "data/home/u"), false},
		{"root as the real home", "/etc", all(home+"/etc", home, "/"), false},
		{"real home inside home", home + "/data/app", all(home+"/app", home, home+"/data"), false},
		{"home inside real home", "/data/link/app", all("/data/app", "/data/link", "/data"), false},
		{"link retargeted", real + "/app", all(home+"/app", home, "/data/home/other"), false},
		{"mixed path flavors", real + "/app", all(home+"/app", home, `D:\Users\u`), false},

		{"only cwd differs", real + "/app", with(func(in *aliasTarget) { in.cwd = real + "/other" }), false},
		{"only run directory differs", real + "/app", with(func(in *aliasTarget) { in.runDir = home + "/other" }), false},
		{"only checkout differs", real + "/app", with(func(in *aliasTarget) { in.existing = home + "/other" }), false},
		{"other launcher", real + "/app", with(func(in *aliasTarget) { in.cwd, in.launcher = home+"/app", "another" }), false},
		{"other computer", real + "/app", with(func(in *aliasTarget) { in.cwd, in.machine = home+"/app", "elsewhere" }), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd, existing, err := bindAlias(t, test.granted, test.in)
			if test.valid != (err == nil) {
				t.Fatalf("valid=%v err=%v", test.valid, err)
			}
			// What starts is the granted string, never the spelling that was asked for.
			if test.valid && (cwd != test.granted || existing != test.granted) {
				t.Fatalf("bound cwd=%q existing=%q, want %q", cwd, existing, test.granted)
			}
		})
	}
}

// The pair a node reports comes from its own links: retargeting the home's link stops the old directory matching.
func TestBindWorkspaceFollowsTheReportedLink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first, second, home := filepath.Join(root, "first"), filepath.Join(root, "second"), filepath.Join(root, "home")
	for _, dir := range []string{filepath.Join(first, "app"), filepath.Join(second, "app")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target string) {
		t.Helper()
		if err := os.Symlink(target, home); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	granted, asked := filepath.Join(first, "app"), filepath.Join(home, "app")
	link(first)
	if _, _, err := bindAlias(t, granted, all(asked, home, localpath.RealHome(home))); err != nil {
		t.Fatalf("linked home refused: %v", err)
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	link(second)
	if _, _, err := bindAlias(t, granted, all(asked, home, localpath.RealHome(home))); err == nil {
		t.Fatal("retargeted link accepted")
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join(root, "missing"))
	if _, _, err := bindAlias(t, granted, all(asked, home, localpath.RealHome(home))); err == nil {
		t.Fatal("unresolvable link accepted")
	}
}

// Only the node's report counts: a link on the hub's own disk that the executing machine did not report is no alias,
// so a remote path is never folded through the hub's filesystem.
func TestBindWorkspaceIgnoresLocalLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(root, "real"), filepath.Join(root, "link")
	if err := os.MkdirAll(filepath.Join(real, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := bindAlias(t, filepath.Join(real, "app"), all(filepath.Join(link, "app"), "/home/remote", "")); err == nil {
		t.Fatal("hub-local link folded")
	}
}

func TestLaunchSpelling(t *testing.T) {
	const home, real = "/home/u", "/data/home/u"
	for _, test := range []struct{ name, decision, resolved, bound, home, real, want string }{
		{"node writes the link", "d", home + "/app", real + "/app", home, real, real + "/app"},
		{"node writes the real path", "d", real + "/app", home + "/app", home, real, home + "/app"},
		{"windows junction", "d", `C:\Users\u\app`, `D:\Users\u\app`, `C:\Users\u`, `D:\Users\u`, `D:\Users\u\app`},
		{"no grant", "", home + "/app", real + "/app", home, real, home + "/app"},
		{"moved elsewhere", "d", "/srv/app", real + "/app", home, real, "/srv/app"},
		{"subdirectory", "d", home + "/app/sub", real + "/app", home, real, home + "/app/sub"},
		{"no link reported", "d", home + "/app", real + "/app", home, "", home + "/app"},
		{"link retargeted", "d", home + "/app", real + "/app", home, "/data/home/other", home + "/app"},
		{"unclean bound", "d", home + "/app", real + "/x/../app", home, real, home + "/app"},
		{"nested homes", "d", home + "/app", home + "/data/app", home, home + "/data", home + "/app"},
		{"root as the real home", "d", home + "/etc", "/etc", home, "/", home + "/etc"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := permconfirm.LaunchSpelling(test.decision, test.resolved, test.bound, test.home, test.real); got != test.want {
				t.Fatalf("launch in %q, want %q", got, test.want)
			}
		})
	}
}
