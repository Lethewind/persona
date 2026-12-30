package desktop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// Starting a session in Claude's desktop app takes four steps: the CLI seeds a
// transcript, the transcript is stamped with its mode, the app imports it, and
// the first message goes to the claude the app starts. The node runs them; this
// file holds what is the app's: which starts it can take, where they run, and
// the import with its wait.

// DesktopLauncherName is the launcher a computer whose desktop app keeps Claude
// Code sessions offers. desktopLauncherSource is its Source.
const (
	DesktopLauncherName   = "claude-desktop"
	desktopLauncherSource = "claude_desktop"
)

// DesktopScratchName is the folder, beside the folders of the app's sessions,
// that a start with no folder runs in.
const DesktopScratchName = "临时会话"

// DesktopCheckMsg explains why Settings › Models' Test has no standalone
// command for this launcher.
const DesktopCheckMsg = "这个启动器在 Claude 桌面版里新开会话，用的是桌面版自己的设置，没有可以单独测试的命令。"

// DesktopOpenFailedCode is the refusal code for an app that did not open a
// session in time. DesktopOpenTimeoutMessage is its user-facing text.
const (
	DesktopOpenFailedCode     = "desktop_open_failed"
	DesktopOpenTimeoutMessage = "电脑上的 Claude 桌面版没有及时打开这个会话（它可能还在启动，或电脑在锁屏）：在电脑上打开它再发。这次没有发送。"
)

// Poll intervals for the import/open deadline loops. They are the production
// cadence; tests inject a clock/sleeper and never wait on them.
const (
	desktopImportPoll = 250 * time.Millisecond
	desktopOpenPoll   = 500 * time.Millisecond
)

// CheckProjectSelection refuses a project id the desktop import cannot honor.
// The classification is the verified resume protocol: the transcript is
// imported by id and no native environment selector exists.
func CheckProjectSelection(projectID string) error {
	if projectID == "" || strings.HasPrefix(projectID, "claude-project:") {
		return nil
	}
	if root, ok := strings.CutPrefix(projectID, projectSpace); ok && filepath.IsAbs(root) {
		return nil
	}
	if strings.HasPrefix(projectID, "claude-environment:") {
		return refusal("claude_desktop_project_unsupported", "Claude Desktop cannot guarantee that this import uses the selected named environment. Clear the project selection to continue with a directory-based desktop session.")
	}
	return refusal("claude_desktop_project_unsupported", "The selected project is not a supported Claude Desktop directory project.")
}

// CheckProject refuses a session directory outside the selected directory
// project, and a selection the import cannot honor.
func CheckProject(projectID, cwd, home string) error {
	if err := CheckProjectSelection(projectID); err != nil || projectID == "" {
		return err
	}
	root, legacy := strings.CutPrefix(projectID, "claude-project:")
	if !legacy {
		root = strings.TrimPrefix(projectID, projectSpace)
	}
	real := func(p string) string {
		return folderKey(localpath.ResolveExisting(filepath.Clean(p), filepath.EvalSymlinks))
	}
	cwd = proto.ExpandHome(cwd, home)
	if !filepath.IsAbs(root) || !filepath.IsAbs(cwd) || !pathWithin(real(cwd), real(root)) {
		return refusal("claude_desktop_project_mismatch", "The session directory is outside the selected Claude Desktop directory project.")
	}
	return nil
}

// PlanTransition is the pure resume plan-state transition. The asked-then is
// already resolved through the node's permission table. It returns the new
// plan flag, the merged PlanThen and whether the persisted row changed. The
// node record operation applies it under the record lock.
func DesktopNewPlanTransition(currentPlan bool, currentThen, askedThen string) (plan bool, then string, changed bool) {
	then = cmp.Or(askedThen, currentThen)
	changed = !currentPlan || currentThen != then
	return true, then, changed
}

// KeepsSessions reports whether the desktop app keeps Claude Code sessions on
// this computer (its index directory is present) and background opening is
// enabled. dirs are the platform data directories.
func DesktopNewKeepsSessions(opens bool, dirs []string) bool {
	if !opens {
		return false
	}
	for _, dir := range dirs {
		if st, err := os.Stat(filepath.Join(dir, "claude-code-sessions")); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

// WithLauncher returns the launcher list with the desktop app's launcher after
// it when the app keeps sessions and the CLI that writes them is found. A
// launcher of the login shell's with the same name is left as it is.
func DesktopNewWithLauncher(list []proto.Launcher, keeps bool, executableFound bool, alreadyPresent bool) (out []proto.Launcher, added bool) {
	if !keeps || alreadyPresent {
		return list, false
	}
	if !executableFound {
		return list, false
	}
	return append(slices.Clone(list), proto.Launcher{
		Name: DesktopLauncherName, Source: desktopLauncherSource, Agent: "claude", DisplayName: "Claude Desktop",
	}), true
}

// StartDir resolves the directory a new desktop session runs in: dir (~
// expanded), made when absent but its parent exists; with none, the scratch
// folder. It mirrors the node original's filesystem errors verbatim.
func DesktopNewStartDir(dir, home, scratch string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			return "", fmt.Errorf("建不了临时会话的文件夹 %s：%v", scratch, err)
		}
		return scratch, nil
	}
	dir = filepath.Clean(proto.ExpandHome(dir, home))
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("directory %s does not exist: an absolute path is required", dir)
	}
	if st, err := os.Stat(dir); err == nil {
		if !st.IsDir() {
			return "", fmt.Errorf("%s is not a directory", dir)
		}
		return dir, nil
	}
	switch err := os.Mkdir(dir, 0o755); {
	case errors.Is(err, fs.ErrNotExist): // the folder it goes in is not there either
		return "", fmt.Errorf("directory %s does not exist", dir)
	case err != nil && !errors.Is(err, fs.ErrExist):
		return "", fmt.Errorf("建不了文件夹 %s：%v", dir, err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return dir, nil
}

// ScratchDir chooses the scratch folder beside the folder that holds most of
// the app's sessions' folders, falling back to ~/Documents then home.
func DesktopNewScratchDir(home string, about map[string]ClaudeDesktopAbout) string {
	count := map[string]int{}
	for _, a := range about {
		if a.Cwd == "" {
			continue
		}
		count[filepath.Dir(a.Cwd)]++ // the scratch folder's own sessions count for the folder it is in
	}
	best := ""
	for dir, c := range count {
		if filepath.Dir(dir) == dir {
			continue
		}
		if best == "" || c > count[best] || c == count[best] && dir < best {
			best = dir
		}
	}
	if best == "" {
		best = home
		if st, err := os.Stat(filepath.Join(home, "Documents")); err == nil && st.IsDir() {
			best = filepath.Join(home, "Documents")
		}
	}
	return filepath.Join(best, DesktopScratchName)
}

// SeedCLI is the CLI that writes a new session (DesktopModelsExecutable), or why
// none can be started.
func SeedCLI(home string, deps DesktopExecDeps) (string, error) {
	exe, err := DesktopModelsExecutable(home, deps)
	if err != nil {
		return "", fmt.Errorf("没找到 Claude Code（claude 命令），不能在桌面版里新开会话：%v", err)
	}
	return exe, nil
}

// NewSession is the row of session id in the app, running in cwd. It is titled
// after its folder until the app or the first message names it.
func NewSession(id, cwd, title, model, effort string, now time.Time) *proto.Session {
	return &proto.Session{SessionID: id, Cwd: cwd, Title: title, Agent: "claude", Status: proto.StatusIdle,
		Model: model, Effort: effort, SourceKind: proto.SourceClaudeDesktop, UpdatedAt: now.UTC()}
}

// Importable reports whether the app may be asked to import session id. done
// means that it lists the session already; a session it deleted, archived or
// went on from is refused, so that no second copy comes up.
func Importable(index ClaudeDesktopIndex, id string) (done bool, err error) {
	const code = "desktop_session_unavailable"
	if !index.Named[id] && (index.Deleted[id] || index.DeletedFromEntry[id]) {
		return false, refusal(code, "The desktop session was deleted; create a new session in the desktop app.")
	}
	if visible, known := index.Visible[id]; known && !visible {
		return false, refusal(code, "The desktop session was archived or replaced; open its current session in the desktop app.")
	}
	if len(index.Earlier[id]) > 0 {
		return false, refusal(code, "The desktop session was replaced; open its current session in the desktop app.")
	}
	return index.About[id].Local != "", nil
}

// Import asks the app to import this exact transcript and waits until its index
// lists the session. It never creates a transcript or a turn.
func Import(ctx context.Context, home, id string, wait time.Duration) error {
	if err := OpenLink(ctx, resumePrefix+id); err != nil {
		return OpenTimedOut()
	}
	if !awaitIndex(ctx, wait, desktopImportPoll, func() bool { return ReadIndex(home).About[id].Local != "" }) {
		log.Printf("desktop session %s: the app did not import it within %s", id, wait)
		return OpenTimedOut()
	}
	return nil
}

// awaitIndex polls has until it reports true or the timeout or ctx ends: check
// once, check the deadline, then wait one poll interval.
func awaitIndex(ctx context.Context, timeout, interval time.Duration, has func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if has() {
			return true
		}
		if time.Now().After(deadline) || pause(ctx, interval) != nil {
			return false
		}
	}
}

// pause waits d or returns the context error when ctx ends.
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// IsApp reports whether a claude of this entrypoint is the desktop app's.
func IsApp(entrypoint string) bool { return strings.HasPrefix(entrypoint, DesktopLauncherName) }
