package readonlycmd

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func isReadonlyPersonaTool(name string) bool {
	return assistantwire.IsReadonlyReportTool(name)
}

func safeScratchRel(rel string) bool {
	if rel == "" || rel == "." || !filepath.IsLocal(rel) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if readonlyCredentialSegment(seg) || strings.HasPrefix(strings.ToLower(seg), "manager.json") {
			return false
		}
	}
	return true
}

// safePersonaScratchJSONFile permits a read-only internal tool --json-file operand pointing strictly
// inside a Persona scratch directory, while keeping every other .persona file (such as hub.json or
// admin.cred), symlink escapes, traversal segments, and credential names denied.
func (policy scope) safePersonaScratchJSONFile(pathArg, cwd string) bool {
	if pathArg == "" || strings.ContainsRune(pathArg, '\\') || strings.ContainsRune(pathArg, '\x00') || hasDotDotSegment(pathArg) {
		return false
	}
	if !policy.local() {
		for _, stateDir := range []string{".persona", compat.StateDir} {
			prefix := "~/" + stateDir + "/" + scratchDirName + "/"
			if rel, ok := strings.CutPrefix(pathArg, prefix); ok {
				return safeScratchRel(filepath.FromSlash(rel))
			}
		}
		return false
	}
	target := pathArg
	if strings.HasPrefix(target, "~/") {
		if policy.home == "" {
			return false
		}
		target = filepath.Join(policy.home, target[2:])
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(cwd, target)
	}
	physical, ok := physicalPath(target)
	if !ok {
		return false
	}
	var scratchRoots []string
	for _, dir := range policy.state {
		if dir != "" {
			scratchRoots = append(scratchRoots, filepath.Join(dir, scratchDirName))
		}
	}
	if policy.home != "" {
		scratchRoots = append(scratchRoots,
			filepath.Join(policy.home, ".persona", scratchDirName),
			filepath.Join(policy.home, compat.StateDir, scratchDirName),
		)
	}
	for _, scratchRoot := range scratchRoots {
		realRoot, ok := physicalPath(scratchRoot)
		if !ok || realRoot != scratchRoot {
			continue
		}
		rel, err := filepath.Rel(scratchRoot, physical)
		if err != nil || !safeScratchRel(rel) {
			continue
		}
		if info, err := os.Stat(physical); err != nil {
			return os.IsNotExist(err)
		} else {
			return info.Mode().IsRegular()
		}
	}
	return false
}

// safeReadonlyPersonaTool allows CLI-form invocations of internal Persona reporting tools that
// capabilityadapt classifies as InteractionReport(), keeping CLI and MCP read-only rules aligned (#32217).
func (policy scope) safeReadonlyPersonaTool(args []string, cwd string) bool {
	if len(args) == 1 && args[0] == "version" || len(args) == 2 && args[0] == "node" && args[1] == "doctor" {
		return true
	}
	if len(args) < 2 || args[0] != "tool" {
		return false
	}
	rest := args[1:]
	if len(rest) == 2 && (rest[0] == "--schema" || rest[0] == "--example") {
		return isReadonlyPersonaTool(rest[1])
	}
	if !isReadonlyPersonaTool(rest[0]) {
		return false
	}
	toolArgs := rest[1:]
	// A report retry must pass the same payload and file checks as the initial submission.
	if rest[0] == "report_to_supervisor" && len(toolArgs) >= 3 && toolArgs[0] == "--op-id" {
		if !nodeproto.ValidReportOpID(toolArgs[1]) {
			return false
		}
		toolArgs = toolArgs[2:]
	}
	switch len(toolArgs) {
	case 0:
		return true
	case 1:
		arg := toolArgs[0]
		if arg == "--schema" || arg == "--example" || arg == "-" {
			return true
		}
		if pathArg, ok := strings.CutPrefix(arg, "--json-file="); ok {
			return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd) || policy.safePersonaScratchJSONFile(pathArg, cwd)
		}
		if strings.HasPrefix(arg, "-") {
			return false
		}
		var obj map[string]any
		return json.Unmarshal([]byte(arg), &obj) == nil && obj != nil
	case 2:
		if toolArgs[0] != "--json-file" {
			return false
		}
		pathArg := toolArgs[1]
		return pathArg == "-" || policy.readPath(pathArg, cwd, false) && policy.inWorkspace(pathArg, cwd) || policy.safePersonaScratchJSONFile(pathArg, cwd)
	default:
		return false
	}
}

var (
	findOptLevelRe  = lazyre.New(`^-O[0-3]$`)
	findSignedNumRe = lazyre.New(`^[+-]?[0-9]+$`)
	findSizeRe      = lazyre.New(`^[+-]?[0-9]+[bcwkMGTP]?$`)
	findPermRe      = lazyre.New(`^[-/+]?(?:[0-7]{1,4}|[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+)(?:,[ugoa]*(?:=[rwxXstugo]*|[+-][rwxXstugo]+))*)$`)
)

// Parse a small common BSD/GNU find grammar. Unknown actions, output files,
// follow modes and execution predicates never become path operands.
func (policy scope) safeFind(args []string, cwd string) bool {
	// Reject -L / -H symlink-following flags; allow only -P (no-follow), -E (BSD extended regex), and -O[0-3].
	for len(args) > 0 && (args[0] == "-P" || args[0] == "-E" || findOptLevelRe.MatchString(args[0])) {
		args = args[1:]
	}
	hasPath := false
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "!" || args[0] == "(" || args[0] == "," {
			break
		}
		if args[0] == ")" || !policy.readPath(args[0], cwd, true) {
			return false
		}
		hasPath = true
		args = args[1:]
	}
	if !hasPath {
		if !policy.readPath(".", cwd, true) {
			return false
		}
	}
	depth := 0
	for len(args) > 0 {
		switch args[0] {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return false
			}
		case "-print", "-print0", "-ls", "-empty", "-a", "-and", "-o", "-or", "!", "-not", ",",
			"-prune", "-quit", "-depth", "-mount", "-xdev",
			"-readable", "-writable", "-executable", "-true", "-false",
			"-daystart", "-noleaf", "-nowarn", "-warn",
			"-ignore_readdir_race", "-noignore_readdir_race",
			"-nogroup", "-nouser":
		case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
			"-lname", "-ilname", "-regex", "-iregex", "-regextype",
			"-type", "-xtype", "-mindepth", "-maxdepth",
			"-user", "-group", "-fstype", "-printf":
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return false
			}
			args = args[1:]
		case "-newermt", "-newerat", "-newerct", "-newerBt":
			if len(args) < 2 || args[1] == "" {
				return false
			}
			args = args[1:]
		case "-mtime", "-mmin", "-atime", "-amin", "-ctime", "-cmin",
			"-links", "-inum", "-uid", "-gid", "-used":
			if len(args) < 2 || !findSignedNumRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-size":
			if len(args) < 2 || !findSizeRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-perm":
			if len(args) < 2 || !findPermRe.MatchString(args[1]) {
				return false
			}
			args = args[1:]
		case "-samefile", "-newer", "-anewer", "-cnewer":
			if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "-") || !policy.readPath(args[1], cwd, false) {
				return false
			}
			args = args[1:]
		default:
			return false
		}
		args = args[1:]
	}
	return depth == 0
}

// The zero scope is a permission card. Only the executing node can
// interpret symlinks, home and state directories on its own filesystem.
type scope struct {
	stdinOnly, strictWorkspace, stateChecked bool
	root, home, space, rootHint              string
	// logicalRoot is the caller-supplied cwd before physical resolution. cd -L
	// processes ".." against this logical (PWD) path; root is the physical cwd.
	logicalRoot string
	// scratchState and scratchLexState record the verified physical and lexical
	// Persona state directories owning a managed scratch cwd (<state>/scratch/<id>).
	scratchState, scratchLexState string
	denied                        *bool
	state                         []string
}

const scratchDirName = "scratch"

func (policy scope) local() bool { return policy.root != "" }

// SafeForDispatch checks a read-only invocation against the node's local
// filesystem. Callers can supply additional runtime state directories.
func SafeForDispatch(raw json.RawMessage, cwd string, stateDirs ...string) bool {
	return EvaluateForDispatch(raw, cwd, nil, stateDirs...).Allowed
}

// Only the worktree ancestor of the actual root is exempt. Check every
// other component, including the worktree name and nested credential dirs.
func (policy scope) mask(name string) string {
	root := policy.root
	if root == "" {
		root = policy.rootHint
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(name) {
		return name
	}
	if state := managedState(root); state != "" && within(name, root) {
		// Mask only the owning state component. Nested state and credential
		// directories in the project remain protected.
		rel, _ := filepath.Rel(state, name)
		name = filepath.Join(filepath.Dir(state), "managed", rel)
		rel, _ = filepath.Rel(state, root)
		root = filepath.Join(filepath.Dir(state), "managed", rel)
	} else if state, ok := policy.scratchMaskState(name, root); ok {
		rel, _ := filepath.Rel(state, name)
		name = filepath.Join(filepath.Dir(state), "managed", rel)
		if within(root, state) {
			rel, _ = filepath.Rel(state, root)
			root = filepath.Join(filepath.Dir(state), "managed", rel)
		}
	}
	rootPrefix, tail, ok := strings.Cut(filepath.ToSlash(filepath.Clean(root)), "/.claude/worktrees/")
	if !ok || tail == "" {
		return name
	}
	slash := filepath.ToSlash(name)
	if within(name, root) {
		return strings.Replace(slash, rootPrefix+"/.claude/worktrees/", rootPrefix+"/worktrees/", 1)
	}
	if !policy.local() {
		return name
	}
	// A lexical or aliased path (for example via /var -> /private/var on macOS or a
	// symlinked workspace mount) may reach the same physical worktree root under a
	// different prefix before symlink resolution.
	namePrefix, _, hasWT := strings.Cut(slash, "/.claude/worktrees/")
	if !hasWT {
		return name
	}
	candRoot := filepath.FromSlash(namePrefix + "/.claude/worktrees/" + tail)
	if !within(name, candRoot) {
		return name
	}
	if resolved, ok := physicalPath(candRoot); ok && resolved == policy.root {
		return strings.Replace(slash, namePrefix+"/.claude/worktrees/", namePrefix+"/worktrees/", 1)
	}
	return name
}
func EvaluateForDispatch(raw json.RawMessage, cwd string, external ExternalClassifier, stateDirs ...string) Verdict {
	policy, ok := localScope(cwd, stateDirs...)
	if !ok {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	policy.logicalRoot = cwd
	return policy.evaluate(raw, policy.root, external)
}

// managedState identifies only the work subtree of a built-in space.
// A directory merely named work cannot create an exemption.
func managedState(root string) string {
	for d := filepath.Clean(root); filepath.Dir(d) != d; d = filepath.Dir(d) {
		if filepath.Base(d) != "work" {
			continue
		}
		space := filepath.Dir(d)
		if identity.SpaceOf(space) == "" {
			continue
		}
		parent := filepath.Dir(space)
		if identity.IsManagerDirName(filepath.Base(space), identity.SpaceHealth) {
			return parent
		}
		if identity.IsManagerDirName(filepath.Base(parent), "tracks") && identity.ValidTrackSlug(filepath.Base(space)) {
			return filepath.Dir(parent)
		}
	}
	return ""
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isNamedPersonaState(dir string) bool {
	base := filepath.Base(filepath.Clean(dir))
	return strings.EqualFold(base, ".persona") || strings.EqualFold(base, compat.StateDir)
}

// scratchRootUnder reports whether target is a Persona-managed scratch workspace
// (<state>/scratch/<valid-id>) or a subdirectory inside it, returning the
// scratch workspace root (<state>/scratch/<valid-id>).
func scratchRootUnder(target, state string) (string, bool) {
	if !filepath.IsAbs(target) || !filepath.IsAbs(state) || hasDotDotSegment(target) {
		return "", false
	}
	cleanTarget := filepath.Clean(target)
	cleanState := filepath.Clean(state)
	rel, err := filepath.Rel(cleanState, cleanTarget)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || parts[0] != scratchDirName || !nodeproto.ValidScratchID(parts[1]) {
		return "", false
	}
	return filepath.Join(cleanState, scratchDirName, parts[1]), true
}

// managedScratchState identifies a Persona-managed scratch workspace under a
// named Persona state directory for non-local checks that lack explicit stateDirs.
func managedScratchState(root string) (state, scratchRoot string, ok bool) {
	if !filepath.IsAbs(root) || hasDotDotSegment(root) {
		return "", "", false
	}
	clean := filepath.Clean(root)
	for d := clean; ; {
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		if isNamedPersonaState(parent) {
			if sr, valid := scratchRootUnder(clean, parent); valid {
				state, scratchRoot, ok = parent, sr, true
			}
		}
		d = parent
	}
	return state, scratchRoot, ok
}

// verifyLocalScratch checks that cwd resolves inside a real (non-symlinked)
// Persona-managed scratch workspace under resolvedState, returning the lexical
// state directory prefix of cwd when valid.
func verifyLocalScratch(cwd, root, resolvedState string) (lexState string, ok bool) {
	if hasDotDotSegment(cwd) {
		return "", false
	}
	scratchRoot, ok := scratchRootUnder(root, resolvedState)
	if !ok {
		return "", false
	}
	scratchParent := filepath.Join(resolvedState, scratchDirName)
	if p, ok := physicalPath(scratchParent); !ok || p != scratchParent {
		return "", false
	}
	if p, ok := physicalPath(scratchRoot); !ok || p != scratchRoot {
		return "", false
	}
	relFromScratch, err := filepath.Rel(scratchRoot, root)
	if err != nil || !filepath.IsLocal(relFromScratch) {
		return "", false
	}
	depth := 0
	if relFromScratch != "." {
		depth = len(strings.Split(filepath.ToSlash(relFromScratch), "/"))
	}
	lexScratchRoot := filepath.Clean(cwd)
	for range depth {
		lexScratchRoot = filepath.Dir(lexScratchRoot)
	}
	lexScratchParent := filepath.Dir(lexScratchRoot)
	if filepath.Base(lexScratchParent) != scratchDirName || filepath.Base(lexScratchRoot) != filepath.Base(scratchRoot) {
		return "", false
	}
	lexState = filepath.Dir(lexScratchParent)
	if p, ok := physicalPath(lexState); !ok || p != resolvedState {
		return "", false
	}
	if p, ok := physicalPath(lexScratchParent); !ok || p != scratchParent {
		return "", false
	}
	if p, ok := physicalPath(lexScratchRoot); !ok || p != scratchRoot {
		return "", false
	}
	return lexState, true
}

// traversesStateDir reports whether any lexical ancestor of cwd resolves to
// resolvedState (for example <state>/scratch/sym_outside -> /tmp/outside).
func traversesStateDir(cwd, resolvedState string) bool {
	for d := filepath.Clean(cwd); ; {
		if p, ok := physicalPath(d); ok && p == resolvedState {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

func (policy scope) scratchMaskState(name, root string) (string, bool) {
	if policy.stateChecked {
		if policy.scratchState == "" {
			return "", false
		}
		if within(name, policy.root) {
			return policy.scratchState, true
		}
		if policy.logicalRoot != "" && policy.scratchLexState != "" && within(name, policy.logicalRoot) {
			return policy.scratchLexState, true
		}
		return "", false
	}
	if state, _, ok := managedScratchState(root); ok && within(name, root) {
		return state, true
	}
	return "", false
}

func (policy scope) managedStateFor(root string) string {
	if state := managedState(root); state != "" {
		return state
	}
	if policy.scratchState != "" && root == policy.root {
		return policy.scratchState
	}
	return ""
}

func (policy scope) inRootScope(target string) bool {
	return within(target, policy.root) || policy.logicalRoot != "" && within(target, policy.logicalRoot)
}

func localScope(cwd string, stateDirs ...string) (scope, bool) {
	if !filepath.IsAbs(cwd) {
		return scope{}, false
	}
	root, ok := physicalPath(cwd)
	if !ok {
		return scope{}, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return scope{}, false
	}
	h, ok := physicalPath(home)
	if !ok {
		return scope{}, false
	}
	policy := scope{
		stateChecked: true,
		root:         root,
		home:         h,
		space:        identity.SpaceAt(root),
		logicalRoot:  cwd,
	}
	if len(stateDirs) == 0 {
		stateDirs = []string{identity.DataDir(home)}
	}
	for _, dir := range stateDirs {
		if dir == "" {
			continue
		}
		resolved, ok := physicalPath(dir)
		if !ok {
			return scope{}, false
		}
		policy.state = append(policy.state, resolved)
		if within(root, resolved) {
			if managedState(root) == resolved {
				continue
			}
			lexState, ok := verifyLocalScratch(cwd, root, resolved)
			if !ok {
				return scope{}, false
			}
			policy.scratchState = resolved
			policy.scratchLexState = lexState
		} else if traversesStateDir(cwd, resolved) {
			return scope{}, false
		}
	}
	if policy.scratchState != "" {
		if protected(policy.mask(cwd)) || protected(policy.mask(root)) {
			return scope{}, false
		}
	} else if protected(scope{stateChecked: true, root: cwd}.mask(cwd)) || protected(policy.mask(root)) {
		return scope{}, false
	}
	return policy, true
}

// Resolve before cleaning: link/.. is relative to the link's destination.
// Peel only genuinely missing components, never a dangling link or a
// parent traversal. The suffix cannot escape the resolved ancestor.
func physicalPath(name string) (string, bool) {
	if !filepath.IsAbs(name) {
		return "", false
	}
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(name)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, true
		}
		if !os.IsNotExist(err) || len(missing) >= 128 {
			return "", false
		}
		name = strings.TrimRight(name, string(filepath.Separator))
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			return "", false
		}
		parent, leaf := filepath.Split(name)
		if leaf == ".." || leaf == "" || parent == "" {
			return "", false
		}
		missing = append(missing, leaf)
		name = parent
	}
}

func within(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(rel)
}

func protected(name string) bool {
	if readonlyGuardedDir(name) {
		return true
	}
	p := strings.ToLower(filepath.ToSlash(filepath.Clean(name))) + "/"
	for _, prefix := range []string{"/proc/", "/sys/", "/dev/", "/etc/", "/private/etc/", "/run/", "/var/run/", "/private/var/run/", "/boot/", "/root/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	for _, part := range []string{"/.config/op/", "/library/keychains/", "/.zsh_history/", "/.bash_history/", "/.local/share/fish/fish_history/"} {
		if strings.Contains(p, part) {
			return true
		}
	}
	return false
}

func (policy scope) resolve(arg, cwd string) (string, bool) {
	if strings.ContainsRune(arg, '\\') {
		return "", false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		target = cwd + string(filepath.Separator) + arg
	}
	if protected(policy.mask(target)) {
		return "", false
	}
	physical, ok := physicalPath(target)
	if !ok || protected(policy.mask(physical)) {
		return "", false
	}
	if policy.strictWorkspace && !within(physical, policy.root) {
		return "", false
	}
	if policy.scratchState != "" && policy.inRootScope(target) && !within(physical, policy.root) {
		return "", false
	}
	if sp := identity.SpaceAt(physical); sp != "" && sp != policy.space {
		return "", false
	}
	for _, dir := range policy.state {
		if within(physical, dir) && !(policy.managedStateFor(policy.root) == dir && within(physical, policy.root)) {
			return "", false
		}
	}
	if info, err := os.Stat(physical); err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
	} else if !info.IsDir() && !info.Mode().IsRegular() {
		return "", false
	}
	return physical, true
}

// Git revisions and file operands have different lexical grammars but share
// containment. Cards cannot resolve paths on another machine.
func (policy scope) inWorkspace(arg, cwd string) bool {
	if !policy.local() {
		return !filepath.IsAbs(arg) || filepath.IsAbs(cwd) && within(arg, cwd)
	}
	target, ok := policy.resolve(arg, cwd)
	return ok && within(target, cwd)
}

func (policy scope) protectedAncestor(target string) bool {
	if filepath.Dir(target) == target || within(policy.home, target) {
		return true
	}
	for _, dir := range policy.state {
		if within(dir, target) {
			return true
		}
	}
	return false
}

func (policy scope) readPath(arg, cwd string, recursive bool) (allowed bool) {
	defer func() {
		if !allowed && policy.denied != nil {
			*policy.denied = true
		}
	}()
	if !policy.local() {
		return policy.workspacePath(arg, cwd)
	}
	if strings.ContainsRune(arg, '*') && !strings.ContainsAny(arg, "?[]{}$~\\") {
		return policy.readGlobPath(arg, cwd, recursive)
	}
	if !policy.validPathSyntax(arg, cwd, true) {
		return false
	}
	target, ok := policy.resolve(arg, cwd)
	if !ok || !recursive {
		return ok
	}
	if policy.protectedAncestor(target) || within(filepath.Join(policy.home, ".config", "gh"), target) || within(filepath.Join(policy.home, "Library", "Keychains"), target) {
		return false
	}
	if within(target, policy.root) {
		// A custom space may be nested under an otherwise ordinary workspace.
		for dir, sp := range identity.TrackDirs() {
			if sp != "" && sp != policy.space && within(dir, target) {
				return false
			}
		}
		return true
	}
	info, err := os.Stat(target)
	if err != nil {
		return false
	}
	if !info.IsDir() {
		return true
	}
	remaining := 100000
	return policy.inspectTree(target, target, &remaining, 0)
}

// readGlobPath validates a non-leading `*`-only glob pattern on the local
// filesystem, refusing credential patterns/segments and requiring every
// matched file to satisfy policy.readPath.
func (policy scope) readGlobPath(arg, cwd string, recursive bool) bool {
	if arg == "" || strings.ContainsRune(arg, '\x00') || strings.HasPrefix(arg, "-") ||
		strings.HasPrefix(arg, "*") || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) {
		return false
	}
	norm := normalizeReadonlySlash(arg)
	segs := strings.Split(norm, "/")
	for i, seg := range segs {
		if seg == ".." {
			return false
		}
		if seg == "." && i == 0 {
			continue
		}
		if strings.HasPrefix(seg, ".") || readonlyCredentialSegment(seg) {
			return false
		}
		if strings.ContainsRune(seg, '*') {
			lower := strings.ToLower(seg)
			for _, bad := range []string{".env", ".pem", ".key", ".cred", ".p12", ".pfx", ".keychain", "hub.json", "credentials", "secrets", "id_rsa", "id_ed25519", "id_ecdsa", ".ssh", ".aws", ".persona"} {
				if strings.Contains(lower, bad) {
					return false
				}
			}
		}
	}
	// Resolve the static parent directory prefix before the first wildcard segment.
	var prefixSegs []string
	for _, seg := range segs {
		if strings.ContainsRune(seg, '*') {
			break
		}
		prefixSegs = append(prefixSegs, seg)
	}
	dir := strings.Join(prefixSegs, "/")
	if dir == "" {
		dir = "."
	}
	if !policy.readPath(dir, cwd, false) {
		return false
	}
	absPattern := arg
	if !filepath.IsAbs(absPattern) {
		absPattern = filepath.Join(cwd, arg)
	}
	matches, err := filepath.Glob(absPattern)
	if err != nil {
		return false
	}
	if len(matches) == 0 {
		// Unmatched glob is allowed only when its leaf has a fixed non-credential suffix (e.g. `*.go`).
		leaf := segs[len(segs)-1]
		return leaf != "*" && strings.Contains(leaf, ".")
	}
	for _, m := range matches {
		if !policy.readPath(m, cwd, recursive) {
			return false
		}
	}
	return true
}

// Limit both directory fan-out and depth. Never treat a partial scan,
// a special file inside an external tree as proof of safety.
func (policy scope) inspectTree(dir, treeRoot string, remaining *int, depth int) bool {
	if depth > 64 {
		return false
	}
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(128)
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		*remaining -= len(entries)
		if *remaining < 0 {
			return false
		}
		for _, entry := range entries {
			name := filepath.Join(dir, entry.Name())
			if protected(name) {
				return false
			}
			if sp := identity.SpaceOf(name); sp != "" && sp != policy.space {
				return false
			}
			if entry.Type()&os.ModeSymlink != 0 {
				// A link is safe only if its resolved target is in this same
				// fully inspected tree and passes all normal node path checks.
				target, ok := policy.resolve(name, dir)
				if !ok || !within(target, treeRoot) {
					return false
				}
				continue
			}
			if entry.IsDir() {
				if !policy.inspectTree(name, treeRoot, remaining, depth+1) {
					return false
				}
			} else if !entry.Type().IsRegular() {
				return false
			}
		}
	}
}
