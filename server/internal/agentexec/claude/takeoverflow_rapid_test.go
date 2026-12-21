package claude

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestRapidPrepareTakeoverStatePrecedence pins the historical switch order:
// desktop wins, then a busy/unstoppable writer or scan error, then host
// availability. The classifier must always agree with that precedence for every
// generated observation.
func TestRapidPrepareTakeoverStatePrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pid := rapid.IntRange(0, 4096).Draw(rt, "pid")
		scanErr := rapid.Bool().Draw(rt, "scanErr")
		canStop := rapid.Bool().Draw(rt, "canStop")
		desktop := rapid.Bool().Draw(rt, "desktop")
		hostAvailable := rapid.Bool().Draw(rt, "hostAvailable")
		var err error
		if scanErr {
			err = errors.New("scan failed")
		}

		got := PrepareTakeoverState(pid, err, canStop, desktop, hostAvailable)

		wantRunning := pid != 0
		if got.Running != wantRunning {
			rt.Fatalf("Running = %v, want %v", got.Running, wantRunning)
		}
		switch {
		case desktop:
			assertTakeoverState(rt, got, false, proto.ClaudeTakeoverDesktop)
		case scanErr || pid != 0 && !canStop:
			assertTakeoverState(rt, got, false, proto.ClaudeTakeoverWriterBusy)
		case !hostAvailable:
			assertTakeoverState(rt, got, false, proto.ClaudeTakeoverUnavailable)
		default:
			assertTakeoverState(rt, got, true, "")
		}
	})
}

func assertTakeoverState(rt *rapid.T, got proto.ClaudeTakeover, canResume bool, reason proto.ClaudeTakeoverReason) {
	rt.Helper()
	if got.CanResume != canResume || got.Reason != reason {
		rt.Fatalf("state = CanResume=%v Reason=%q, want CanResume=%v Reason=%q",
			got.CanResume, got.Reason, canResume, reason)
	}
}

// TestRapidCommitWriterVerdictOrdering checks the ordered revalidation: the
// earliest guard wins, and a stop is only returned for the exact approved
// writer that is still present and stoppable.
func TestRapidCommitWriterVerdictOrdering(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		currentPID := rapid.IntRange(0, 4096).Draw(rt, "currentPID")
		plannedPID := rapid.IntRange(0, 4096).Draw(rt, "plannedPID")
		scanErr := rapid.Bool().Draw(rt, "scanErr")
		canStop := rapid.Bool().Draw(rt, "canStop")
		plannedGone := rapid.Bool().Draw(rt, "plannedGone")
		sameWriter := rapid.Bool().Draw(rt, "sameWriter")
		var err error
		if scanErr {
			err = errors.New("scan failed")
		}

		refusal, stop := CommitWriterVerdict(currentPID, plannedPID, err, canStop, plannedGone, sameWriter)

		// Independent oracle for the exact guard order in commitClaudeTakeover.
		var wantRefusal string
		wantStop := false
		switch {
		case scanErr || currentPID != 0 && !canStop:
			wantRefusal = "fork_only"
		case currentPID == 0 && plannedPID != 0 && !plannedGone:
			wantRefusal = "fork_only"
		case currentPID != 0 && !sameWriter:
			wantRefusal = "changed"
		case currentPID != 0:
			wantStop = true
		}
		if refusal != wantRefusal || stop != wantStop {
			rt.Fatalf("verdict = (%q,%v), want (%q,%v) for cur=%d planned=%d scanErr=%v canStop=%v gone=%v same=%v",
				refusal, stop, wantRefusal, wantStop, currentPID, plannedPID, scanErr, canStop, plannedGone, sameWriter)
		}
	})
}

// TestRapidCommitSourceChanged is a pure OR of the four identity dimensions.
func TestRapidCommitSourceChanged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		desktop := rapid.Bool().Draw(rt, "desktop")
		sameIdentity := rapid.Bool().Draw(rt, "sameIdentity")
		pathChanged := rapid.Bool().Draw(rt, "pathChanged")
		cwdChanged := rapid.Bool().Draw(rt, "cwdChanged")

		path, storedPath := "a.jsonl", "a.jsonl"
		if pathChanged {
			storedPath = "b.jsonl"
		}
		cwd, storedCwd := "/proj", "/proj"
		if cwdChanged {
			storedCwd = "/other"
		}

		got := CommitSourceChanged(desktop, path, sameIdentity, cwd, storedPath, storedCwd)
		want := desktop || pathChanged || !sameIdentity || cwdChanged
		if got != want {
			rt.Fatalf("CommitSourceChanged = %v, want %v", got, want)
		}
	})
}

// TestRapidMergeTakeoverResume verifies the launcher is always pinned to the
// stored identity while mode/model fall back to the stored value only when the
// fresh projection is empty.
func TestRapidMergeTakeoverResume(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		curLauncher := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "curLauncher")
		curMode := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "curMode")
		curModel := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "curModel")
		storedLauncher := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "storedLauncher")
		storedMode := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "storedMode")
		storedModel := rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "storedModel")

		launcher, mode, model := MergeTakeoverResume(curLauncher, curMode, curModel,
			storedLauncher, storedMode, storedModel)

		if launcher != storedLauncher {
			rt.Fatalf("launcher = %q, want stored %q", launcher, storedLauncher)
		}
		wantMode := curMode
		if wantMode == "" {
			wantMode = storedMode
		}
		wantModel := curModel
		if wantModel == "" {
			wantModel = storedModel
		}
		if mode != wantMode || model != wantModel {
			rt.Fatalf("mode/model = %q/%q, want %q/%q", mode, model, wantMode, wantModel)
		}
	})
}

// TestWriterClearedAfterStop pins the post-stop gate.
func TestWriterClearedAfterStop(t *testing.T) {
	if WriterClearedAfterStop(nil, 0) != true {
		t.Fatal("nil scan error with pid 0 must be clear")
	}
	if WriterClearedAfterStop(errors.New("x"), 0) {
		t.Fatal("scan error must not be clear")
	}
	if WriterClearedAfterStop(nil, 1234) {
		t.Fatal("a surviving pid must not be clear")
	}
}

// TestTranscriptCwdResolution covers the verbatim project-directory lookup used
// by both takeover and fork: exact dir name, a symlinked real path, relative
// and non-matching candidates are skipped.
func TestTranscriptCwdResolution(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "my-project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "abc.jsonl")
	projectName := func(dir string) string { return filepath.Base(dir) }

	if got := TranscriptCwd(path, []string{project}, projectName); got != project {
		t.Fatalf("exact match = %q, want %q", got, project)
	}

	link := filepath.Join(root, "link-to-project")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	if got := TranscriptCwd(path, []string{link}, projectName); got != link {
		t.Fatalf("symlink match = %q, want the original candidate %q", got, link)
	}

	if got := TranscriptCwd(path, []string{"relative-dir"}, projectName); got != "" {
		t.Fatalf("relative dir must be skipped, got %q", got)
	}
	if got := TranscriptCwd(path, []string{filepath.Join(root, "other")}, projectName); got != "" {
		t.Fatalf("non-matching dir = %q, want empty", got)
	}
}
