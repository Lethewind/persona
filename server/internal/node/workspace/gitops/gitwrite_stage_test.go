package gitops

import (
	"runtime"
	"strings"
	"testing"
)

// A path in git.stage is a file's name as git.status lists it, never a pattern: "[id]", "*", "?" and a leading ":" are
// ordinary in one, and a click on that file must leave every other file alone.
func TestGitStageTakesPathsLiterally(t *testing.T) {
	for _, tc := range []struct{ name, path, other string }{
		{"brackets", "app/[id]/page.tsx", "app/i/page.tsx"},
		{"star", "*.md", "notes.md"},
		{"question mark", "a?.txt", "ab.txt"},
		{"leading colon", ":odd.txt", "odd.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(tc.path, "*?:") {
				t.Skip("not a file name on Windows")
			}
			r := newTestReviewRepo(t, map[string]string{"base.txt": "base\n"})
			r.write(tc.path, "picked\n")
			r.write(tc.other, "left alone\n")
			staged := func() string { return r.git("diff", "--cached", "--name-only") }

			if _, err := r.svc.GitStage(t.Context(), r.dir, []string{tc.path}, false); err != nil {
				t.Fatalf("stage %q: %v", tc.path, err)
			}
			if got := staged(); got != tc.path {
				t.Fatalf("staging %q left %q in the index", tc.path, got)
			}

			r.git("add", "-A")
			if _, err := r.svc.GitStage(t.Context(), r.dir, []string{tc.path}, true); err != nil {
				t.Fatalf("unstage %q: %v", tc.path, err)
			}
			if got := staged(); got != tc.other {
				t.Fatalf("unstaging %q left %q in the index, want %q", tc.path, got, tc.other)
			}
		})
	}
}

// Before the first commit unstaging takes another git command, which reads its paths the same way.
func TestGitUnstageBeforeTheFirstCommitTakesPathsLiterally(t *testing.T) {
	home := testGitEnv(t)
	runTestGit(t, home, "init", "-q", "--initial-branch=main", "new")
	r := &testReviewRepo{t: t, svc: New(newTestDeps(home)), home: home, dir: home + "/new"}
	r.write("app/[id]/page.tsx", "picked\n")
	r.write("app/i/page.tsx", "left alone\n")
	r.git("add", "-A")
	if _, err := r.svc.GitStage(t.Context(), r.dir, []string{"app/[id]/page.tsx"}, true); err != nil {
		t.Fatal(err)
	}
	if got := r.git("ls-files", "--cached"); got != "app/i/page.tsx" {
		t.Fatalf("unstaging app/[id]/page.tsx left %q in the index", got)
	}
}

// A folder still stages and unstages what is under it.
func TestGitStageTakesAFolder(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"base.txt": "base\n"})
	r.write("app/[id]/page.tsx", "a\n")
	r.write("app/[id]/deep/view.tsx", "b\n")
	r.write("app/i/page.tsx", "c\n")
	if _, err := r.svc.GitStage(t.Context(), r.dir, []string{"app/[id]"}, false); err != nil {
		t.Fatal(err)
	}
	if got, want := r.git("diff", "--cached", "--name-only"), "app/[id]/deep/view.tsx\napp/[id]/page.tsx"; got != want {
		t.Fatalf("staged %q, want %q", got, want)
	}
	if _, err := r.svc.GitStage(t.Context(), r.dir, []string{"app/[id]"}, true); err != nil {
		t.Fatal(err)
	}
	if got := r.git("diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("unstaging the folder left %q", got)
	}
}
