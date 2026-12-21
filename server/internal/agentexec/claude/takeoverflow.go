package claude

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Takeover handoff decision core. The Node side owns the heavy transcript /
// launcher / start projection and the coded refusals; this file holds the pure,
// order-sensitive decisions the prepare and commit sequences make so the
// availability classification, the commit source identity guard and the
// approved-writer revalidation stay testable without a Node or a process.

// IsDesktopEntrypoint reports whether a writer entrypoint is the desktop app
// (which cannot be forked from a terminal takeover).
func IsDesktopEntrypoint(entrypoint string) bool {
	return strings.HasPrefix(entrypoint, "claude-desktop")
}

// PrepareTakeoverState classifies the prepare response availability from the
// gathered observations. The switch order is the historical one: desktop wins,
// then a busy/unstoppable writer or scan error, then a host that cannot host the
// takeover.
func PrepareTakeoverState(writerPID int, scanErr error, canStop, desktop, hostAvailable bool) proto.ClaudeTakeover {
	state := proto.ClaudeTakeover{Running: writerPID != 0, CanResume: true}
	switch {
	case desktop:
		state.CanResume, state.Reason = false, proto.ClaudeTakeoverDesktop
	case scanErr != nil || writerPID != 0 && !canStop:
		state.CanResume, state.Reason = false, proto.ClaudeTakeoverWriterBusy
	case !hostAvailable:
		state.CanResume, state.Reason = false, proto.ClaudeTakeoverUnavailable
	}
	return state
}

// firstNonEmptyString returns the first non-empty value.
func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// MergeTakeoverResume preserves the confirmed launcher identity even when the
// original exited after preparation and its environment is gone, while filling
// mode/model from the fresh projection only where the stored plan had one. The
// confirmed hooks requirement is an unconditional node assignment.
func MergeTakeoverResume(currentLauncher, currentMode, currentModel, storedLauncher, storedMode, storedModel string) (launcher, mode, model string) {
	return storedLauncher,
		firstNonEmptyString(currentMode, storedMode),
		firstNonEmptyString(currentModel, storedModel)
}

// CommitSourceChanged reports whether the freshly gathered transcript no longer
// matches the source the plan was prepared from. Desktop is re-checked at commit;
// path, inode identity and project cwd must all be unchanged. sameIdentity is the
// node-side os.SameFile result for the two lstat FileInfos.
func CommitSourceChanged(desktop bool, path string, sameIdentity bool, cwd, storedPath, storedCwd string) bool {
	return desktop || path != storedPath || !sameIdentity || cwd != storedCwd
}

// CommitWriterVerdict is the ordered revalidation of the writer at commit time.
// It returns a coded refusal key ("fork_only" or "changed") when the commit must
// stop, or an empty key together with stop=true when the approved current writer
// may be signalled. A disappearing registry entry alone never proves the
// approved writer exited: plannedGone must be true in that case.
func CommitWriterVerdict(currentPID, plannedPID int, scanErr error, canStop, plannedGone, sameWriter bool) (refusal string, stop bool) {
	switch {
	case scanErr != nil || currentPID != 0 && !canStop:
		return "fork_only", false
	case currentPID == 0 && plannedPID != 0 && !plannedGone:
		return "fork_only", false
	case currentPID != 0 && !sameWriter:
		return "changed", false
	case currentPID != 0:
		return "", true
	default:
		return "", false
	}
}

// WriterClearedAfterStop reports whether the post-stop registry re-read is empty.
// Any scan error or a still-present writer means the handoff cannot proceed.
func WriterClearedAfterStop(scanErr error, pid int) bool {
	return scanErr == nil && pid == 0
}

// TranscriptCwd resolves the project working directory Claude uses for --resume.
// Claude looks up --resume in the project directory of the original working
// directory; a later shell cd is not enough. projectName names a directory the
// way the node's launcher matching does.
func TranscriptCwd(path string, dirs []string, projectName func(string) string) string {
	project := filepath.Base(filepath.Dir(path))
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || projectName(dir) != project && projectName(real) != project {
			continue
		}
		if st, err := os.Stat(real); err == nil && st.IsDir() {
			return dir
		}
	}
	return ""
}
