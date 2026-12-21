package usageledger

import (
	"bufio"
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// Project-directory resolution and the background DirBook (#16530). The pure
// remote/config rules live here; filesystem and git effects run through the
// Host ports. The node root keeps the *Node-facing key/session wrappers.

const (
	DirConfigMost = 256 << 10
	DirHeadMost   = 256 << 10
	DirGitWait    = 10 * time.Second
	ProjectTemp   = "temp"
)

var ForgeHosts = []string{"github.com", "gitlab.com", "bitbucket.org", "codeberg.org", "gitee.com", "dev.azure.com"}

var HostAliases = map[string]string{"ssh.github.com": "github.com", "www.github.com": "github.com",
	"altssh.gitlab.com": "gitlab.com", "altssh.bitbucket.org": "bitbucket.org", "ssh.dev.azure.com": "dev.azure.com"}

// DirKey names a bucket directory relative to home.
func DirKey(cwd, home string, temps bool) string {
	if cwd == "~" || strings.HasPrefix(cwd, "~/") {
		cwd = home + strings.TrimPrefix(cwd, "~")
	}
	if cwd == "" || !filepath.IsAbs(cwd) {
		return proto.UsageDirUnknown
	}
	cwd = filepath.Clean(cwd)
	switch {
	case identity.IsAssistantDir(cwd):
		return proto.UsageDirAssistant
	case !temps && TempDir(cwd):
		return proto.UsageDirTemp
	}
	return HomeRelative(cwd, home)
}

// TempKey reports whether a bucket directory is a temporary folder or token.
func TempKey(dir, home string) bool {
	if dir == proto.UsageDirTemp {
		return true
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = home + strings.TrimPrefix(dir, "~")
	}
	return filepath.IsAbs(dir) && TempDir(filepath.Clean(dir))
}

// HomeRelative writes path relative to home as "~", resolving symlinks.
func HomeRelative(path, home string) string {
	if home == "" {
		return path
	}
	for _, h := range []string{filepath.Clean(home), realPath(filepath.Clean(home))} {
		if path == h {
			return "~"
		}
		if rest, ok := strings.CutPrefix(path, h+string(filepath.Separator)); ok {
			return "~/" + filepath.ToSlash(rest)
		}
	}
	return path
}

// TempRoots are the system temp roots, physical and written spellings.
var TempRoots = func() []string {
	tmp := filepath.Clean(os.TempDir())
	return []string{tmp, realPath(tmp), "/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp", "/var/folders", "/private/var/folders"}
}

// TempRoot returns the longest temp root holding path, or "".
func TempRoot(path string) string {
	best := ""
	for _, root := range TempRoots() {
		if (path == root || strings.HasPrefix(path, root+string(filepath.Separator))) && len(root) > len(best) {
			best = root
		}
	}
	return best
}

// TempDir reports whether path is inside a temporary folder.
func TempDir(path string) bool { return TempRoot(path) != "" }

// FirstCwd is the first "cwd":"…" value in b.
func FirstCwd(b []byte) string { return Host.Zst.FirstCwd(b) }

// Remote normalizes a git remote URL into host/path/key.
func Remote(remote string) (host, path, key string, ok bool) {
	remote = strings.TrimSpace(remote)
	if remote == "" || strings.ContainsAny(remote, " \t\r\n\x00") {
		return "", "", "", false
	}
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
			return "", "", "", false
		}
		switch u.Scheme {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return "", "", "", false
		}
		host, path = u.Hostname(), u.Path
	} else {
		at := strings.IndexByte(remote, ':')
		if at <= 0 || strings.ContainsAny(remote[:at], "/\\") || strings.HasPrefix(remote, ".") || strings.HasPrefix(remote, "~") {
			return "", "", "", false
		}
		host, path = remote[:at], remote[at+1:]
		if i := strings.LastIndexByte(host, '@'); i >= 0 {
			host = host[i+1:]
		}
		if len(host) == 1 {
			return "", "", "", false
		}
		if strings.HasPrefix(path, "//") {
			return "", "", "", false
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if alias, ok := HostAliases[host]; ok {
		host = alias
	}
	var segs []string
	for _, s := range strings.Split(strings.ReplaceAll(path, "\\", "/"), "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if n := len(segs); n > 0 {
		segs[n-1] = strings.TrimSuffix(segs[n-1], ".git")
	}
	if host == "dev.azure.com" && len(segs) == 4 && segs[0] == "v3" {
		segs = []string{segs[1], segs[2], "_git", segs[3]}
	}
	if !HostName(host) || len(segs) == 0 {
		return "", "", "", false
	}
	for _, s := range segs {
		if !Segment(s) {
			return "", "", "", false
		}
	}
	path = strings.Join(segs, "/")
	key = "git:" + host + "/" + path
	if slices.Contains(ForgeHosts, host) {
		key = "git:" + host + "/" + strings.ToLower(path)
	}
	return host, path, key, true
}

// HostName validates a forge host name.
func HostName(h string) bool {
	if h == "" || h[0] == '.' || h[0] == '-' || h[len(h)-1] == '-' {
		return false
	}
	for _, c := range h {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// Segment validates a repository path segment.
func Segment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._~+-", c)) {
			return false
		}
	}
	return true
}

// GitConfigOf returns the config file of the repository worktree points at.
func GitConfigOf(worktree string) string {
	dotGit := filepath.Join(worktree, ".git")
	st, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		return filepath.Join(dotGit, "config")
	}
	gitDir := PointedGitDir(dotGit, worktree)
	if gitDir == "" {
		return ""
	}
	if common := CommonDir(gitDir); common != "" {
		gitDir = common
	}
	return filepath.Join(gitDir, "config")
}

// ConfigRemote parses the first named remote URL from a git config.
func ConfigRemote(config string) (name, rawURL string, read bool) {
	f, err := os.Open(config)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	urls, order := map[string]string{}, []string{}
	section := ""
	sc := bufio.NewScanner(io.LimitReader(f, DirConfigMost))
	sc.Buffer(make([]byte, 0, 4096), DirConfigMost)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			section = ""
			head := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			if kind, sub, ok := strings.Cut(head, " "); ok && strings.EqualFold(kind, "remote") {
				section = strings.Trim(strings.TrimSpace(sub), `"`)
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if section == "" || !ok || !strings.EqualFold(strings.TrimSpace(key), "url") {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			value, _, _ = strings.Cut(value[1:], `"`)
		} else if fields := strings.Fields(value); len(fields) > 0 {
			value = fields[0]
		}
		if _, seen := urls[section]; !seen && value != "" {
			urls[section] = value
			order = append(order, section)
		}
	}
	for _, want := range []string{"origin", "upstream"} {
		if u, ok := urls[want]; ok {
			return want, u, true
		}
	}
	if len(order) > 0 {
		return order[0], urls[order[0]], true
	}
	return "", "", true
}

// RootCommit returns the first commit of a worktree's history.
func RootCommit(ctx context.Context, worktree string) string {
	out, err := Host.GitTimed(ctx, worktree, DirGitWait, "rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return ""
	}
	var best string
	for _, line := range strings.Fields(out) {
		if (len(line) == 40 || len(line) == 64) && strings.Trim(line, "0123456789abcdef") == "" && (best == "" || line < best) {
			best = line
		}
	}
	return best
}

// GitPlace is the .git location a directory sits in.
type gitPlace struct {
	Root     string
	Worktree string
	Branch   string
}

// ReadGitPlace finds the nearest .git above cwd without running git.
func ReadGitPlace(cwd string) GitPlace {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return GitPlace{}
	}
	for dir := filepath.Clean(cwd); ; {
		dotGit := filepath.Join(dir, ".git")
		if st, err := os.Stat(dotGit); err == nil {
			switch {
			case st.IsDir():
				return GitPlace{Root: dir, Worktree: dir, Branch: HeadBranch(dotGit)}
			case st.Mode().IsRegular():
				gitDir := PointedGitDir(dotGit, dir)
				if gitDir == "" {
					return GitPlace{}
				}
				root := dir
				if common := CommonDir(gitDir); common != "" {
					root = MainCheckout(common)
				}
				return GitPlace{Root: root, Worktree: dir, Branch: HeadBranch(gitDir)}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return GitPlace{}
		}
		dir = parent
	}
}

// PointedGitDir reads a .git file's gitdir target.
func PointedGitDir(file, dir string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	path, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if path = strings.TrimSpace(path); !ok || path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

// CommonDir reads a linked worktree's commondir.
func CommonDir(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	path := strings.TrimSpace(string(b))
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(gitDir, path)
	}
	return filepath.Clean(path)
}

// MainCheckout resolves a shared git dir to its main checkout.
func MainCheckout(common string) string {
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	if tree := CoreWorktree(common); tree != "" {
		return tree
	}
	return common
}

// CoreWorktree reads core.worktree from a git dir config.
func CoreWorktree(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		return ""
	}
	core := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			core = strings.EqualFold(strings.TrimSpace(strings.Trim(line, "[]")), "core")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !core || !ok || !strings.EqualFold(strings.TrimSpace(key), "worktree") {
			continue
		}
		path := strings.Trim(strings.TrimSpace(value), `"`)
		if path == "" {
			return ""
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(gitDir, path)
		}
		return filepath.Clean(path)
	}
	return ""
}

// HeadBranch reads the branch ref HEAD names.
func HeadBranch(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref:")
	if !ok {
		return ""
	}
	branch, _ := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
	return branch
}

// ResolveDir resolves the project a bucket directory belongs to.
func ResolveDir(ctx context.Context, home, dir string) (proto.UsageDir, bool) {
	abs := dir
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		abs = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if !filepath.IsAbs(abs) {
		return proto.UsageDir{}, false
	}
	temp := TempDir(filepath.Clean(abs))
	tempDir := proto.UsageDir{Dir: dir, Project: ProjectTemp}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		if temp {
			return tempDir, true
		}
		return proto.UsageDir{}, false
	}
	physical, physHome := realPath(filepath.Clean(abs)), realPath(filepath.Clean(home))
	out := proto.UsageDir{Dir: dir}
	p := ReadGitPlace(physical)
	if temp {
		if root := TempRoot(physical); root != "" && !strings.HasPrefix(p.Worktree, root+string(filepath.Separator)) {
			return tempDir, true
		}
	}
	aboveHome := p.Worktree != "" && (p.Worktree == physHome || strings.HasPrefix(physHome, p.Worktree+string(filepath.Separator)))
	var name, raw string
	read := false
	if p.Worktree != "" && (!aboveHome || physical == p.Worktree) {
		name, raw, read = ConfigRemote(GitConfigOf(realPath(p.Worktree)))
	}
	if read {
		worktree, root := realPath(p.Worktree), realPath(p.Root)
		out.Place, out.Worktree = HomeRelative(worktree, home), worktree != root
		host, path, key, ok := Remote(raw)
		if (!ok || !strings.Contains(host, ".")) && raw != "" && strings.ContainsRune(raw, ':') && !filepath.IsAbs(raw) &&
			!strings.HasPrefix(raw, "file:") {
			if got, err := Host.GitTimed(ctx, worktree, DirGitWait, "remote", "get-url", name); err == nil {
				if h, p, k, good := Remote(strings.TrimSpace(got)); good && strings.Contains(h, ".") {
					host, path, key, ok = h, p, k, true
				}
			}
		}
		if ok {
			out.Project, out.Name, out.Host = key, path, host
			return out, true
		}
		out.Name = strings.TrimSuffix(filepath.Base(root), ".git")
		if commit := RootCommit(ctx, worktree); commit != "" {
			out.Project = "local:" + commit
		} else if temp {
			return tempDir, true
		} else {
			out.Project = "local:dir:" + strings.ToLower(out.Name)
		}
		if out.Name == "" || out.Name == "." || out.Name == string(filepath.Separator) {
			return proto.UsageDir{}, false
		}
		return out, true
	}
	if temp {
		return tempDir, true
	}
	if physical == physHome {
		out.Project, out.Place = "home", "~"
		return out, true
	}
	folder := filepath.Base(filepath.Clean(abs))
	if folder == "" || folder == string(filepath.Separator) || folder == "." {
		return proto.UsageDir{}, false
	}
	out.Project, out.Name, out.Place = "folder:"+strings.ToLower(folder), folder, dir
	return out, true
}

// DirBook resolves requested directories once in the background and keeps the
// resolved set for reports.
type dirBook struct {
	Home     string
	Temps    bool
	Sessions bool
	Resolve  func(ctx context.Context, home, dir string) (proto.UsageDir, bool)
	Mu       sync.Mutex
	Asked    map[string]bool
	Waiting  []string
	Done     []proto.UsageDir
	Sent     int
	Wake     chan struct{}
}

// NewDirBook creates an empty resolver with the production ResolveDir.
func NewDirBook(home string) *DirBook {
	return &DirBook{Home: home, Resolve: ResolveDir, Asked: map[string]bool{}, Wake: make(chan struct{}, 1)}
}

// Want asks for dir to be resolved once.
func (u *DirBook) Want(dir string) {
	if u == nil || dir == "" || strings.HasPrefix(dir, ":") {
		return
	}
	u.Mu.Lock()
	if !u.Asked[dir] {
		u.Asked[dir] = true
		u.Waiting = append(u.Waiting, dir)
		select {
		case u.Wake <- struct{}{}:
		default:
		}
	}
	u.Mu.Unlock()
}

// Run resolves queued directories until ctx ends.
func (u *DirBook) Run(ctx context.Context) {
	for {
		u.Mu.Lock()
		var dir string
		if len(u.Waiting) > 0 {
			dir, u.Waiting = u.Waiting[0], u.Waiting[1:]
		}
		u.Mu.Unlock()
		if dir == "" {
			select {
			case <-ctx.Done():
				return
			case <-u.Wake:
			}
			continue
		}
		if r, ok := u.Resolve(ctx, u.Home, dir); ok {
			u.Mu.Lock()
			u.Done = append(u.Done, r)
			u.Mu.Unlock()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// Take returns resolved directories since the last take; all returns every
// resolved so far.
func (u *DirBook) Take(all bool) []proto.UsageDir {
	if u == nil {
		return nil
	}
	u.Mu.Lock()
	defer u.Mu.Unlock()
	from := u.Sent
	if all {
		from = 0
	}
	u.Sent = len(u.Done)
	return slices.Clone(u.Done[from:])
}
