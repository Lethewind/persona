// Package checkpointrewind lists and restores a session's turn checkpoints (Labs: workspace_checkpoint_rewind).
// It owns the list/restore half of internal/node/checkpoint.go while the node keeps capture and pruning.
//
//persona:layer library
package checkpointrewind

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// turn is one captured turn, as the apps list it in the rewind menu.
type turn struct {
	Turn      int64     `json:"turn"`
	Ref       string    `json:"ref"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
	Changed   int       `json:"changed"`
}

// restore is what a restore did: the files put back and the safety snapshot written first.
type restore struct {
	Turn       int64     `json:"turn"`
	Ref        string    `json:"ref"`
	Hash       string    `json:"hash"`
	BackupRef  string    `json:"backup_ref"`
	BackupHash string    `json:"backup_hash"`
	Restored   int       `json:"restored"`
	Removed    int       `json:"removed"`
	Files      []string  `json:"files"`
	At         time.Time `json:"at"`
}

// Port is the node's primitives. Git runs with an optional environment; GitDir resolves a worktree's git directory;
// SessionCwd is the node's last known folder for a session; Lock serialises one repository; Backup writes a named
// safety ref and returns its ref and commit.
type Port interface {
	Git(ctx context.Context, dir string, env []string, args ...string) (string, error)
	GitDir(cwd string) (string, error)
	SessionCwd(session string) string
	Lock(commonDir string) func()
	Backup(ctx context.Context, cwd, session, ref string) (string, string, error)
	// WorktreeBase is the managed directory holding the checkpoint fork worktrees for the repository's main
	// worktree root (the stable common-root identity across main and linked source worktrees).
	WorktreeBase(root string) string
}

func fail(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// notGit is the refusal for a folder outside a Git repository: typed (proto.CodeNotGit), so the caller can tell "this
// session has no checkpoints" from a failure (#35821).
func notGit() error { return &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"} }

// noFolder is the refusal for a session whose folder is not there (a removed worktree) or not known: like notGit, it
// tells the caller the session has no checkpoint (proto.CodeNoFolder, #36558).
func noFolder(message string) error { return &rpc.Error{Code: proto.CodeNoFolder, Message: message} }

// unreadable is the refusal for a Git command that could not read the checkpoints, with its reason
// (proto.CodeCheckpointsUnreadable, #36558): a failure the apps can name, not an empty list.
func unreadable(err error) error {
	return &rpc.Error{Code: proto.CodeCheckpointsUnreadable, Message: "could not read the checkpoints: " + err.Error()}
}

// List reads the turn refs of a session, oldest first. A ref whose object is missing is left out rather than listed
// as restorable.
func List(ctx context.Context, p Port, session, cwd string) ([]map[string]any, error) {
	if strings.TrimSpace(session) == "" {
		return nil, errors.New("session is required")
	}
	if cwd == "" {
		cwd = p.SessionCwd(session)
	}
	if cwd == "" {
		return nil, noFolder("the session has no known folder")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	root, _, commonDir, err := repository(ctx, p, cwd)
	if err != nil {
		return nil, err
	}
	unlock := p.Lock(commonDir)
	defer unlock()
	refs, err := refsOf(ctx, p.Git, root, session)
	if err != nil {
		return nil, unreadable(err)
	}
	out := make([]map[string]any, 0, len(refs))
	for _, r := range refs {
		hashOut, err := p.Git(ctx, root, nil, "rev-parse", "--verify", "-q", r.Ref+"^{commit}")
		if err != nil {
			continue
		}
		hash := strings.TrimSpace(hashOut)
		if hash == "" {
			continue
		}
		info := map[string]any{"turn": r.Turn, "ref": r.Ref, "hash": hash, "changed": 0, "created_at": time.Time{}}
		if stamp, err := p.Git(ctx, root, nil, "show", "-s", "--format=%ct", hash); err == nil {
			if sec, err := strconv.ParseInt(strings.TrimSpace(stamp), 10, 64); err == nil {
				info["created_at"] = time.Unix(sec, 0).UTC()
			}
		}
		if changed, err := p.Git(ctx, root, nil, "diff-tree", "--no-commit-id", "--name-only", "--root", "-r", hash); err == nil {
			for _, line := range strings.Split(changed, "\n") {
				if strings.TrimSpace(line) != "" {
					info["changed"] = info["changed"].(int) + 1
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// RestoreTurn puts the working tree back to one turn's snapshot without touching HEAD, branches, the index or history.
// A pre-restore ref keeps what was there first; only files that differ are written or removed.
func RestoreTurn(ctx context.Context, p Port, session string, turn int64, cwd string) (map[string]any, error) {
	if strings.TrimSpace(session) == "" || turn <= 0 {
		return nil, errors.New("session and a positive turn are required")
	}
	if cwd == "" {
		cwd = p.SessionCwd(session)
	}
	if cwd == "" {
		return nil, noFolder("the session has no known folder")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	root, gitDir, commonDir, err := repository(ctx, p, cwd)
	if err != nil {
		return nil, err
	}
	unlock := p.Lock(commonDir)
	defer unlock()
	refs, err := refsOf(ctx, p.Git, root, session)
	if err != nil {
		return nil, unreadable(err)
	}
	var target *ref
	for i := range refs {
		if refs[i].Turn == turn {
			target = &refs[i]
			break
		}
	}
	if target == nil {
		return nil, fail("checkpoint_not_found", "no checkpoint for that turn")
	}
	hashOut, err := p.Git(ctx, root, nil, "rev-parse", "--verify", "-q", target.Ref+"^{commit}")
	if err != nil {
		return nil, fail("checkpoint_not_found", "the checkpoint's commit is not there")
	}
	hash := strings.TrimSpace(hashOut)
	if hash == "" || hash != target.Hash {
		return nil, fail("checkpoint_not_found", "the checkpoint moved; reload and try again")
	}
	backupRef := fmt.Sprintf("refs/persona/checkpoints/%s/pre-restore-%d", sessionComponent(session), time.Now().UTC().UnixNano())
	backupRefOut, backupHash, err := p.Backup(ctx, cwd, session, backupRef)
	if err != nil {
		return nil, fmt.Errorf("could not write the pre-restore backup: %w", err)
	}
	restored, removed, files, err := applyTree(ctx, p.Git, root, gitDir, hash)
	if err != nil {
		return map[string]any{"turn": turn, "ref": target.Ref, "hash": hash, "backup_ref": backupRefOut, "backup_hash": backupHash},
			fmt.Errorf("restore stopped: %w (the pre-restore snapshot is %s)", err, backupRefOut)
	}
	sort.Strings(files)
	return map[string]any{"turn": turn, "ref": target.Ref, "hash": hash, "backup_ref": backupRefOut, "backup_hash": backupHash,
		"restored": restored, "removed": removed, "files": files, "at": time.Now().UTC()}, nil
}

// repository finds the Git repository of cwd. Its refusals are typed: a folder that is not there is noFolder, one
// outside Git notGit, and a Git command that failed or ran out of time unreadable.
func repository(ctx context.Context, p Port, cwd string) (root, gitDir, commonDir string, err error) {
	dir, err := p.GitDir(cwd)
	if err != nil {
		return "", "", "", unreadable(err)
	}
	if _, err := os.Stat(dir); err != nil {
		return "", "", "", noFolder("folder is not there")
	}
	out, err := p.Git(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return "", "", "", unreadable(errors.New("timed out"))
		}
		return "", "", "", notGit()
	}
	root = strings.TrimSpace(out)
	if root == "" {
		return "", "", "", notGit()
	}
	if gitDir, err = p.Git(ctx, root, nil, "rev-parse", "--absolute-git-dir"); err != nil {
		return "", "", "", unreadable(err)
	}
	gitDir = strings.TrimSpace(gitDir)
	if commonDir, err = p.Git(ctx, root, nil, "rev-parse", "--git-common-dir"); err != nil {
		return "", "", "", unreadable(err)
	}
	commonDir = strings.TrimSpace(commonDir)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(root, commonDir)
	}
	return root, gitDir, filepath.Clean(commonDir), nil
}

func refsOf(ctx context.Context, git func(context.Context, string, []string, ...string) (string, error), root, session string) ([]ref, error) {
	prefix := "refs/persona/checkpoints/" + sessionComponent(session) + "/"
	out, err := git(ctx, root, nil, "for-each-ref", "--format=%(refname) %(objectname)", prefix)
	if err != nil {
		return nil, err
	}
	var refs []ref
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		turn, err := strconv.ParseInt(filepath.Base(f[0]), 10, 64)
		if err != nil || turn <= 0 {
			continue
		}
		refs = append(refs, ref{Ref: f[0], Hash: f[1], Turn: turn})
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Turn == refs[j].Turn {
			return refs[i].Ref < refs[j].Ref
		}
		return refs[i].Turn < refs[j].Turn
	})
	return refs, nil
}

func applyTree(ctx context.Context, git func(context.Context, string, []string, ...string) (string, error), root, gitDir, hash string) (restored, removed int, files []string, err error) {
	indexPath, err := os.CreateTemp(gitDir, "persona-checkpoint-restore-index-")
	if err != nil {
		return 0, 0, nil, err
	}
	_ = indexPath.Close()
	_ = os.Remove(indexPath.Name())
	env := []string{"GIT_INDEX_FILE=" + indexPath.Name()}
	defer func() { _ = os.Remove(indexPath.Name()); _ = os.Remove(indexPath.Name() + ".lock") }()
	if _, err := git(ctx, root, env, "read-tree", hash); err != nil {
		return 0, 0, nil, err
	}
	treeOut, err := git(ctx, root, env, "ls-tree", "-r", "-z", "--name-only", hash)
	if err != nil {
		return 0, 0, nil, err
	}
	inTree := map[string]bool{}
	for _, p := range splitNul(treeOut) {
		inTree[p] = true
	}
	diffOut, err := git(ctx, root, env, "diff", "--no-renames", "--name-only", "-z", hash, "--")
	if err != nil {
		return 0, 0, nil, err
	}
	changed := splitNul(diffOut)
	othersOut, err := git(ctx, root, env, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return 0, 0, nil, err
	}
	changed = append(changed, splitNul(othersOut)...)
	cachedOut, err := git(ctx, root, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return 0, 0, nil, err
	}
	for _, p := range splitNul(cachedOut) {
		if !inTree[p] {
			changed = append(changed, p)
		}
	}
	changed = unique(changed)
	var write []string
	for _, p := range changed {
		if inTree[p] {
			write = append(write, p)
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(p))
		st, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || !parentsAreDirs(root, p) {
				continue
			}
			return restored, removed, files, fmt.Errorf("remove %s: %w", p, err)
		}
		if st.IsDir() {
			continue
		}
		if err := os.Remove(full); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return restored, removed, files, fmt.Errorf("remove %s: %w", p, err)
		}
		removeEmptyParents(root, filepath.Dir(full))
		removed++
		files = append(files, "-"+p)
	}
	for start := 0; start < len(write); start += 64 {
		end := min(start+64, len(write))
		args := append([]string{"checkout-index", "-f", "-q", "--"}, write[start:end]...)
		if _, err := git(ctx, root, env, args...); err != nil {
			return restored, removed, files, err
		}
	}
	for _, p := range write {
		restored++
		files = append(files, "+"+p)
	}
	return restored, removed, files, nil
}

func parentsAreDirs(root, rel string) bool {
	parts := strings.Split(rel, "/")
	cur := root
	for _, seg := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if err != nil {
			return !errors.Is(err, os.ErrNotExist)
		}
		if !st.IsDir() {
			return false
		}
	}
	return true
}

func removeEmptyParents(root, dir string) {
	root = filepath.Clean(root)
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func splitNul(s string) []string {
	parts := strings.Split(s, "\x00")
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func unique(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func sessionComponent(session string) string {
	if refPart(session) {
		return session
	}
	sum := sha256.Sum256([]byte(session))
	return "s-" + hex.EncodeToString(sum[:8])
}

func refPart(s string) bool {
	if s == "" || len(s) > 120 || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.HasSuffix(s, ".lock") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}
