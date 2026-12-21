package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func init() {
	nodeRPC(nodeproto.MethodWorkspaceSpacePrepare, (*Node).prepareSpaceWorkspaceRPC)
}

const spaceWorkDirName = "space-work"

type spaceWorkspaceReceipt struct {
	SchemaVersion   int       `json:"schema_version"`
	TodoID          string    `json:"todo_id"`
	Slug            string    `json:"slug"`
	Path            string    `json:"path"`
	SpaceDir        string    `json:"space_dir"`
	TargetSubpath   string    `json:"target_subpath,omitempty"`
	Categories      string    `json:"categories,omitempty"`
	CategoriesKnown bool      `json:"categories_known,omitempty"`
	FileID          string    `json:"file_id"`
	CreatedAt       time.Time `json:"created_at"`
}

func (n *Node) prepareSpaceWorkspaceRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var req nodeproto.SpaceWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusal("invalid_space_request", fmt.Sprintf("invalid space workspace request: %v", err), nil)
		}
	}
	return n.prepareSpaceWorkspace(ctx, req)
}

// prepareSpaceWorkspace creates or reuses the isolated cwd <state>/space-work/<slug>/<todo_id>. Unlike a directory
// below the Space, this sibling cannot make a runtime load the Space's CLAUDE.md, AGENTS.md, rules or project
// history. The Space itself is only an explicitly authorized data directory.
func (n *Node) prepareSpaceWorkspace(ctx context.Context, req nodeproto.SpaceWorkspaceRequest) (nodeproto.SpaceWorkspaceResult, error) {
	todoID := string(req.TodoID)
	if !nodeproto.ValidScratchID(todoID) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_id", "space workspace todo_id must be 1-96 ASCII letters, digits, hyphens, or underscores starting with a letter or digit", nil)
	}
	if !nodeproto.ValidScratchID(req.Slug) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_slug", "space workspace slug is not a safe single path segment", nil)
	}
	if err := validSpaceTargetSubpath(req.TargetSubpath); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	baseDir := strings.TrimSpace(n.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(n.home)
	}
	if baseDir == "" || !filepath.IsAbs(baseDir) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_unavailable", "node data directory is unavailable for managed Space workspaces", nil)
	}
	state, err := n.realPath(filepath.Clean(baseDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("managed Space base directory is unsafe: %v", err), nil)
	}
	spaceDir, err := n.verifySpaceDataDir(state, req.Slug, req.SpaceDir)
	if err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	targetDir := ""
	if req.TargetSubpath != "" {
		targetDir = filepath.Join(spaceDir, filepath.FromSlash(req.TargetSubpath))
		if !spacePathWithin(spaceDir, targetDir) {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target subpath escapes the Space directory", nil)
		}
		if err := managedworkspace.NoLinks(targetDir); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target subpath contains a symbolic link", nil)
		}
		if !req.Readonly && !req.DryRun {
			if err := os.MkdirAll(targetDir, 0o700); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space target directory: %w", err)
			}
			if err := managedworkspace.NoLinks(targetDir); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target directory contains a symbolic link", nil)
			}
		}
	}
	root := filepath.Join(state, spaceWorkDirName)
	scope := filepath.Join(root, req.Slug)
	metaDir := filepath.Join(scope, scratchMetaDirName)
	target := filepath.Join(scope, todoID)
	receiptPath := filepath.Join(metaDir, todoID+".json")
	if filepath.Dir(target) != scope || filepath.Base(target) != todoID {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_id", "Space workspace path escapes managed root", nil)
	}

	n.scratchMu.Lock()
	defer n.scratchMu.Unlock()

	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := checkManagedSpaceContainer(container.path, container.label); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
	}
	if !n.sessionScopeAllows(target) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_out_of_scope", "Space workspace is outside this node's scope", nil)
	}
	if err := n.offLimitsResolved(target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", err.Error(), nil)
	}
	if err := n.guardAgentDirectory(ctx, target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}

	st, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		if st.Mode()&os.ModeSymlink != 0 {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space workspace path is a symbolic link", nil)
		}
		if !st.IsDir() {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_conflict", "Space workspace path already exists and is not a directory", nil)
		}
		fileID, err := localws.FileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("cannot verify Space directory identity: %v", err), nil)
		}
		owned, hasReceipt, err := verifyScratchReceipt(receiptPath, todoID, fileID)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if hasReceipt && !owned {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_identity_mismatch", "existing Space directory does not match managed ownership record", nil)
		}
		if !owned {
			entries, err := os.ReadDir(target)
			if err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect existing Space directory: %w", err)
			}
			if len(entries) > 0 {
				return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_conflict", "existing Space directory is non-empty and unmanaged; refusing to reuse", nil)
			}
		}
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir)}, nil
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir), Reused: true}, nil

	case errors.Is(statErr, os.ErrNotExist):
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: spaceVisiblePath(n, state, root, target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir)}, nil
		}
		if err := os.MkdirAll(scope, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space scope: %w", err)
		}
		if err := checkManagedSpaceContainer(root, "managed Space-work root"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := checkManagedSpaceContainer(scope, "managed Space scope directory"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space directory: %w", err)
		}
		fileID, err := localws.FileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("cannot verify created Space directory identity: %v", err), nil)
		}
		if err := n.guardAgentDirectory(ctx, target); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir), Created: true}, nil

	default:
		return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect Space workspace path: %w", statErr)
	}
}

func (n *Node) verifySpaceDataDir(state, slug, raw string) (string, error) {
	dir := filepath.Clean(proto.ExpandHome(strings.TrimSpace(raw), n.home))
	if dir == "" || !filepath.IsAbs(dir) {
		return "", refusal("space_dir_invalid", "Space directory must be an absolute path on this computer", nil)
	}
	realDir, err := n.realPath(dir) // resolve and check the path before stat or any containment decision
	if err != nil {
		return "", refusal("space_path_unsafe", fmt.Sprintf("cannot resolve Space directory: %v", err), nil)
	}
	info, err := os.Stat(realDir)
	if err != nil || !info.IsDir() {
		return "", refusal("space_dir_missing", "Space directory does not exist on the space host", nil)
	}
	rel, err := filepath.Rel(state, realDir)
	if err != nil || rel == "." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", refusal("space_out_of_scope", "Space directory is outside this node's data directory", nil)
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if slug == identity.SpaceHealth {
		if len(parts) != 1 || !identity.IsManagerDirName(parts[0], identity.SpaceHealth) {
			return "", refusal("space_out_of_scope", "the health Space root is the only accepted health directory", nil)
		}
	} else {
		if len(parts) != 2 || !identity.IsManagerDirName(parts[0], "tracks") ||
			!identity.ValidTrackSlug(strings.ToLower(parts[1])) || !strings.EqualFold(parts[1], slug) {
			return "", refusal("space_out_of_scope", "Space directory is not the registered tracks/<slug> root", nil)
		}
	}
	if identity.IsMainAssistantDir(realDir) {
		return "", refusal("space_out_of_scope", "the main assistant directory is not a Space data directory", nil)
	}
	if told := identity.SpaceAt(realDir); told != "" && !strings.EqualFold(told, slug) {
		return "", refusal("cross_space", "the directory belongs to another Space", nil)
	}
	return realDir, nil
}

func validSpaceTargetSubpath(raw string) error {
	if raw == "" {
		return nil
	}
	clean := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(clean, "/") || spacePathClean(clean) != clean || clean == "." {
		return refusal("space_target_unsafe", "Space target subpath must be a clean relative path", nil)
	}
	for _, segment := range strings.Split(clean, "/") {
		switch strings.ToLower(segment) {
		case "..", ".space", ".claude", ".agents", "claude.md", "agents.md", "space.md":
			return refusal("space_target_forbidden", "Space target subpath names protected assistant metadata or escapes the Space", nil)
		}
	}
	return nil
}

func spacePathClean(p string) string {
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
}

func spacePathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func checkManagedSpaceContainer(path, label string) error {
	return checkManagedContainer(path, label, "space_path_unsafe")
}

func writeSpaceReceipt(path string, req nodeproto.SpaceWorkspaceRequest, target, spaceDir, fileID string) error {
	return localws.WriteReceipt(path, spaceWorkspaceReceipt{
		SchemaVersion: 1, TodoID: string(req.TodoID), Slug: req.Slug, Path: target, SpaceDir: spaceDir,
		TargetSubpath: req.TargetSubpath, Categories: strings.Join(req.Categories, ","),
		CategoriesKnown: req.CategoriesKnown, FileID: fileID, CreatedAt: time.Now().UTC(),
	})
}

func visibleOptionalSpacePath(n *Node, path string) string {
	if path == "" {
		return ""
	}
	return n.visiblePath(path)
}

func spaceVisiblePath(n *Node, state, root, target string) string {
	if _, err := os.Stat(target); err == nil {
		return n.visiblePath(target)
	}
	if _, err := os.Stat(root); err == nil {
		return filepath.Join(n.visiblePath(root), filepath.Base(filepath.Dir(target)), filepath.Base(target))
	}
	return target
}

// spaceLaunchContext reads a receipt only for a cwd strictly below <state>/space-work/<slug>/<todo>. A malformed or
// tampered receipt under that tree fails the launch; an ordinary Agent cwd has no Space context and stays unchanged.
func (n *Node) spaceLaunchContext(cwd string) (spaceWorkspaceReceipt, bool, error) {
	target := filepath.Clean(cwd)
	baseDir := strings.TrimSpace(n.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(n.home)
	}
	if target == "" || !filepath.IsAbs(target) || baseDir == "" {
		return spaceWorkspaceReceipt{}, false, nil
	}
	cleanBase := filepath.Clean(baseDir)
	lexRel, lexErr := filepath.Rel(cleanBase, target)
	underLex := lexErr == nil && firstPathSegment(lexRel) == spaceWorkDirName
	realTarget, err := n.realPath(target)
	if err != nil {
		if underLex {
			return spaceWorkspaceReceipt{}, false, fmt.Errorf("resolve Space cwd: %w", err)
		}
		return spaceWorkspaceReceipt{}, false, nil
	}
	state, err := n.realPath(cleanBase)
	if err != nil {
		if !underLex && errors.Is(err, fs.ErrNotExist) {
			return spaceWorkspaceReceipt{}, false, nil
		}
		return spaceWorkspaceReceipt{}, false, err
	}
	stateLexRel, stateLexErr := filepath.Rel(state, target)
	underStateLex := stateLexErr == nil && firstPathSegment(stateLexRel) == spaceWorkDirName
	rel, err := filepath.Rel(state, realTarget)
	underReal := err == nil && firstPathSegment(rel) == spaceWorkDirName
	if !underLex && !underStateLex && !underReal {
		return spaceWorkspaceReceipt{}, false, nil
	}
	if !underLex && !underStateLex {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd resolves into managed space-work through an external symbolic link")
	}
	checkBase, checkRel := cleanBase, lexRel
	if !underLex {
		checkBase, checkRel = state, stateLexRel
	}
	if err := noLinksBelow(checkBase, checkRel); err != nil {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd contains a symbolic link: %w", err)
	}
	if !underReal {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd resolves outside managed space-work")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[0] != spaceWorkDirName || !nodeproto.ValidScratchID(parts[1]) || !nodeproto.ValidScratchID(parts[2]) {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd is not <state>/space-work/<slug>/<todo_id>")
	}
	slug, todoID := parts[1], parts[2]
	root := filepath.Join(state, spaceWorkDirName)
	scope := filepath.Join(root, slug)
	metaDir := filepath.Join(scope, scratchMetaDirName)
	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := checkManagedSpaceContainer(container.path, container.label); err != nil {
			return spaceWorkspaceReceipt{}, false, err
		}
	}
	expectedTarget := filepath.Join(scope, todoID)
	if realTarget != expectedTarget {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd does not match managed target path")
	}
	if targetStat, err := os.Lstat(realTarget); err != nil {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("inspect Space cwd: %w", err)
	} else if targetStat.Mode()&os.ModeSymlink != 0 || !targetStat.IsDir() {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd is not a real directory")
	}
	receiptPath := filepath.Join(metaDir, todoID+".json")
	st, err := os.Lstat(receiptPath)
	if err != nil {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("read Space ownership receipt: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space ownership receipt is not a regular file")
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return spaceWorkspaceReceipt{}, false, err
	}
	var receipt spaceWorkspaceReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.TodoID != todoID || receipt.Slug != slug {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space ownership receipt does not match this directory")
	}
	fileID, err := localws.FileID(realTarget)
	if err != nil || fileID != receipt.FileID {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("Space cwd identity does not match its receipt")
	}
	verifiedSpace, err := n.verifySpaceDataDir(state, slug, receipt.SpaceDir)
	if err != nil {
		return spaceWorkspaceReceipt{}, false, fmt.Errorf("verify receipt Space directory: %w", err)
	}
	receipt.SpaceDir = verifiedSpace
	return receipt, true, nil
}

func firstPathSegment(rel string) string {
	if rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return strings.Split(filepath.ToSlash(rel), "/")[0]
}

// noLinksBelow verifies every relative path component under base is not a symbolic link, without rejecting symbolic
// links in OS ancestors above base (such as macOS /var -> /private/var or a symlinked $HOME).
func noLinksBelow(base, rel string) error {
	cur := base
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return errors.New("path escapes managed root")
		}
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return managedworkspace.ErrSymlink
		}
	}
	return nil
}

// applySpaceClaudeLaunch gives a Claude Code worker access to its Space data directory while excluding the Space's
// assistant instructions and control tree. The receipt, not the model, supplies the Space path and categories.
func (n *Node) applySpaceClaudeLaunch(ctx context.Context, launcher, cwd, settingsPath string, dirs []string) (string, []string, error) {
	receipt, ok, err := n.spaceLaunchContext(cwd)
	if err != nil {
		return settingsPath, dirs, err
	}
	if !ok {
		return settingsPath, dirs, nil
	}
	dirs = appendUniqueStrings(dirs, receipt.SpaceDir)
	settings := map[string]any{}
	mergedOwn := false
	if settingsPath != "" {
		current, err := readSettingsFile(settingsPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read Claude settings for Space workspace: %w", err)
		}
		if current != nil {
			settings = current
		}
	} else if own := n.launcherOwnSettings(ctx, launcher); own != "" {
		current, err := readLauncherSettings(own, cwd, n.home)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read the launcher's own settings for Space workspace: %w", err)
		}
		settings = current
		mergedOwn = true
	}
	excludes := []string{
		filepath.Join(receipt.SpaceDir, "CLAUDE.md"),
		filepath.Join(receipt.SpaceDir, "AGENTS.md"),
		filepath.Join(receipt.SpaceDir, "SPACE.md"),
		filepath.Join(receipt.SpaceDir, ".claude", "**"),
		filepath.Join(receipt.SpaceDir, ".agents", "**"),
	}
	settings["claudeMdExcludes"] = runtimeextras.MergeUniqueStrings(stringSlice(settings["claudeMdExcludes"]), excludes)
	permissions, _ := settings["permissions"].(map[string]any)
	if permissions == nil {
		permissions = map[string]any{}
	}
	permissions["additionalDirectories"] = runtimeextras.MergeUniqueStrings(stringSlice(permissions["additionalDirectories"]), []string{receipt.SpaceDir})
	deny := stringSlice(permissions["deny"])
	for _, file := range []string{"CLAUDE.md", "AGENTS.md", "SPACE.md"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.SpaceDir, file)+")")
		}
	}
	for _, tree := range []string{".space", ".claude", ".agents"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.SpaceDir, tree, "**")+")")
		}
	}
	permissions["deny"] = deny
	settings["permissions"] = permissions
	if receipt.CategoriesKnown {
		env, _ := settings["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		env[categoriesEnv] = receipt.Categories
		settings["env"] = env
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("encode Claude settings for Space workspace: %w", err)
	}
	settingsName := "space-" + receipt.TodoID + "-settings.json"
	if mergedOwn {
		settingsName = launcher + "-" + settingsName
	}
	oursPath, err := writeSettings(n.dir, settingsName, rawSettings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("write Claude settings for Space workspace: %w", err)
	}
	if settingsPath != "" || mergedOwn {
		return oursPath, dirs, nil
	}
	if managed, ok := n.managedLauncher(launcher); ok {
		merged, err := n.mergeManagedSettings(launcher, managed, oursPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("merge managed launcher settings for Space workspace: %w", err)
		}
		return merged, dirs, nil
	}
	if launcher != "" && launcher != "claude" {
		probe, err := n.launcherProbe(ctx, launcher)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("inspect launcher settings for Space workspace: %w", err)
		}
		if settingsArg(probe.Args) != "" {
			return settingsPath, dirs, fmt.Errorf("launcher %q has --settings that cannot be merged for a Space workspace", launcher)
		}
	}
	return oursPath, dirs, nil
}

func stringSlice(v any) []string {
	switch list := v.(type) {
	case []string:
		return slices.Clone(list)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func appendUniqueStrings(list []string, values ...string) []string {
	for _, value := range values {
		if value != "" && !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}
