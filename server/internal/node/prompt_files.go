package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/promptcontent"
	"github.com/nwverse/persona/server/internal/prompts"
)

type taskInputKey struct{}

func checkFileReferenceAudience(ctx context.Context, text, origin string, guest, public bool) error {
	if guest || public || origin == originInbox {
		if refs, err := promptcontent.Files(text); err != nil || len(refs) > 0 {
			return fileSelectionUnavailable(ctx)
		}
	}
	return nil
}

func fileSelectionUnavailable(ctx context.Context) error {
	return fileSelectionRefusal(ctx, "assistant-schedule.selected_file_unavailable")
}

// These content refusals occur before delivery and require a new selection or a different execution context.
func fileSelectionRefusal(ctx context.Context, messageKey string) error {
	return refusal("file_unavailable", i18n.T(i18n.From(ctx), messageKey), map[string]any{"retryable": false})
}

// selectedFiles uses the same path guard as the file viewer, on the executing node, on every turn.
// Files are references to current content, never stored snapshots or permission exemptions.
func (n *Node) selectedFiles(ctx context.Context, text, cwd, launcher, runtime string) ([]prompts.AssistantSelectedFile, error) {
	refs, err := promptcontent.Files(text)
	if err != nil {
		return nil, fileSelectionUnavailable(ctx)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	if ctx.Value(taskInputKey{}) != true {
		return nil, fileSelectionUnavailable(ctx)
	}
	if rt := n.assistantRuntime(launcher); rt != nil {
		if !n.promptFilesSupported(rt) {
			return nil, fileRuntimeUnsupported(ctx)
		}
	} else if n.runtimeOf(launcher) != nil || launcher == agyRuntimeID || n.isManagedAgyLauncher(launcher) {
		return nil, fileRuntimeUnsupported(ctx)
	}
	n.mu.Lock()
	machine := n.machineID
	n.mu.Unlock()
	base, _, err := n.statSafe(cwd)
	if err != nil {
		return nil, fileSelectionUnavailable(ctx)
	}
	var out []prompts.AssistantSelectedFile
	for _, ref := range refs {
		if ref.Machine != machine || ref.Cwd != cwd || ref.Launcher != launcher || ref.Runtime != runtime {
			return nil, fileSelectionUnavailable(ctx)
		}
		path := n.resolvePath(ref.Path, cwd)
		if path == "" || strings.TrimSpace(ref.Path) != ref.Path {
			return nil, fileSelectionUnavailable(ctx)
		}
		real, st, e := n.statSafe(path)
		if e != nil || !st.Mode().IsRegular() {
			return nil, fileSelectionUnavailable(ctx)
		}
		if !machinefile.WithinTaskDirectory(base, real) || strings.ContainsAny(real, "\r\n") {
			return nil, fileSelectionUnavailable(ctx)
		}
		f, e := os.Open(real)
		if e != nil {
			return nil, fileSelectionUnavailable(ctx)
		}
		_ = f.Close()
		out = append(out, prompts.AssistantSelectedFile{Name: filepath.Base(real), Path: real})
	}
	return out, nil
}

func fileRuntimeUnsupported(ctx context.Context) error {
	return fileSelectionRefusal(ctx, "assistant-schedule.file_runtime_unsupported")
}

// localPromptFiles is the capability a runtime agent offers for task file references: only the verified local
// built-in Antigravity companion sharing this node's filesystem implements it. The connection's hello selected the
// agent once; the public flow asks the capability instead of comparing its name.
type localPromptFiles interface {
	localPromptFiles(n *Node, h *runtimeConn) bool
}

// promptFilesSupported reports whether h's selected agent accepts task file references.
func (n *Node) promptFilesSupported(h *runtimeConn) bool {
	if h == nil {
		return false
	}
	capability, ok := h.runs().(localPromptFiles)
	return ok && capability.localPromptFiles(n, h)
}

// promptFileRuntimeFor resolves the runtime behind a runtime-routed send or validation check and reports
// whether it is a verified local built-in Antigravity runtime eligible for task file references.
func (n *Node) promptFileRuntimeFor(id, launcher string, onRuntime *runtimeConn, runs bool) (*runtimeConn, bool) {
	if id != "" {
		if !runs || n.isRemoteRuntimeSession(id) {
			return nil, false
		}
		if launcher != "" && onRuntime == nil {
			return nil, false
		}
		owner, _, _ := n.runtimes.belongs(id)
		if owner == nil || (onRuntime != nil && owner != onRuntime) {
			return nil, false
		}
		if !n.promptFilesSupported(owner) {
			return nil, false
		}
		return owner, true
	}
	if !n.promptFilesSupported(onRuntime) {
		return nil, false
	}
	return onRuntime, true
}

func (n *Node) isManagedAgyLauncher(launcher string) bool {
	if n == nil || launcher == "" || shellLauncherNames()[launcher] {
		return false
	}
	m, ok := n.managed.Launcher(launcher)
	return ok && m.AgentType() == agyAgent
}

func (n *Node) sessionKnownCwd(id string, st record.View) string {
	if st.Cwd() != "" {
		return st.Cwd()
	}
	if id != "" && n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(id); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return ""
}

// checkSessionFileCwd verifies that a resumed conversation with file references does not drift from its known
// working directory when the caller passes an explicit cwd (including non-strict RPCs).
func (n *Node) checkSessionFileCwd(ctx context.Context, id, cwd, text string, st record.View) error {
	if id == "" || cwd == "" {
		return nil
	}
	refs, err := promptcontent.Files(text)
	if err != nil {
		return fileSelectionUnavailable(ctx)
	}
	if len(refs) == 0 {
		return nil
	}
	known := n.sessionKnownCwd(id, st)
	if known == "" {
		return nil
	}
	if filepath.Clean(cwd) == filepath.Clean(known) {
		return nil
	}
	realCwd, _, err1 := n.statSafe(cwd)
	realKnown, _, err2 := n.statSafe(known)
	if err1 != nil || err2 != nil || realCwd != realKnown {
		return fileSelectionUnavailable(ctx)
	}
	return nil
}

func (n *Node) validatePromptContent(ctx context.Context, id, cwd, launcher, text string, execution modelExecution) error {
	var st record.View
	if n.state != nil && id != "" {
		st, _ = n.state.Get(id)
	}
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, cwd)
	origin, _ := assistantInputOrigin(st, execution, id != "")
	if err := checkFileReferenceAudience(ctx, text, origin, isGuest, execution.Public); err != nil {
		return err
	}
	strictRuntime := n.strictRuntimeSession(id, execution.Strict)
	rl := launcherOr(launcher, st.Launcher())
	fileLauncher := launcher
	fileCwd := cwd
	if onRuntime, runs := n.assistantRuntimeRoute(id, rl, strictRuntime); onRuntime != nil || runs {
		// The picker also checks this with no prompt, before it offers selections.
		rt, ok := n.promptFileRuntimeFor(id, launcher, onRuntime, runs)
		if !ok {
			return fileRuntimeUnsupported(ctx)
		}
		if fileLauncher == "" {
			fileLauncher = cmp.Or(rl, rt.id())
		}
		if fileCwd == "" {
			fileCwd = n.sessionKnownCwd(id, st)
		}
	} else if rl != "" && (n.runtimeOf(rl) != nil || rl == agyRuntimeID || n.isManagedAgyLauncher(rl)) {
		return fileRuntimeUnsupported(ctx)
	}
	if err := n.checkSessionFileCwd(ctx, id, cwd, text, st); err != nil {
		return err
	}
	if _, err := n.selectedFiles(ctx, text, fileCwd, fileLauncher, execution.Runtime); err != nil {
		return err
	}
	_, err := n.selectedSkills(ctx, id, cwd, launcher, text, execution)
	return err
}
