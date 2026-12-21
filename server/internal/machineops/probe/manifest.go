package probe

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	envNodeEgressClass  = "PERSONA_NODE_EGRESS_CLASS"
	envNodeEgressRegion = "PERSONA_NODE_EGRESS_REGION"
	envNodeRepoRoots    = "PERSONA_NODE_REPO_ROOTS"
	envSkillsDir        = "PERSONA_SKILLS_DIR"

	manifestMaxSkillFiles  = 512
	manifestMaxSkillBytes  = 8 << 20 // 8 MiB
	manifestMaxSkillDepth  = 16
	manifestMaxSkillNames  = 128
	manifestMaxRepoRoots   = 16
	manifestMaxRepos       = 64
	manifestMaxScanDirs    = 256
	manifestMaxGitCfgBytes = 64 << 10
	manifestMaxLabelLen    = 64
)

// CapabilityManifest collects a strictly read-only, redacted declarative snapshot of this node's
// CLIs, shared skills fingerprint, allowlisted egress declaration, and canonical git repo origins.
// It never installs tools, mutates disk state, follows symlinks, or exposes secrets, URLs, or private IPs.
func (n *Local) CapabilityManifest(ctx context.Context, p proto.MachineCapabilityManifestParams) (proto.MachineCapabilityManifest, error) {
	deps := n.toolchainDeps()
	tc, err := n.Toolchain(ctx, proto.MachineToolchainParams{Refresh: p.Refresh})
	if err != nil {
		return proto.MachineCapabilityManifest{}, err
	}

	clis := make([]proto.CapabilityCLI, 0, len(tc.Tools)+len(tc.AgentCLIs))
	for _, entry := range tc.Tools {
		clis = append(clis, toCapabilityCLI(entry))
	}
	for _, entry := range tc.AgentCLIs {
		clis = append(clis, toCapabilityCLI(entry))
	}
	slices.SortFunc(clis, func(a, b proto.CapabilityCLI) int {
		return cmp.Compare(a.Name, b.Name)
	})

	skillsDir := strings.TrimSpace(deps.getenv(envSkillsDir))
	if skillsDir == "" && n.dir != "" {
		skillsDir = filepath.Join(n.dir, "skills")
	}
	skills, err := collectSkillFingerprint(ctx, skillsDir)
	if err != nil {
		return proto.MachineCapabilityManifest{}, err
	}

	egress := proto.CapabilityEgress{
		Class:           sanitizeEgressLabel(deps.getenv(envNodeEgressClass)),
		Region:          sanitizeEgressLabel(deps.getenv(envNodeEgressRegion)),
		ProxyConfigured: tc.Environment.ProxyConfigured,
	}

	repos, err := collectCanonicalRepos(ctx, n.home, n.dir, deps.getenv(envNodeRepoRoots))
	if err != nil {
		return proto.MachineCapabilityManifest{}, err
	}

	checkedAt := tc.CollectedAt
	if checkedAt.IsZero() {
		checkedAt = deps.now().UTC()
	}
	return proto.MachineCapabilityManifest{
		SchemaVersion: proto.CapabilityManifestSchemaV1,
		CheckedAt:     checkedAt.UTC(),
		OS:            tc.OS,
		Arch:          tc.Arch,
		CLIs:          clis,
		Skills:        skills,
		Egress:        egress,
		Repos:         repos,
	}, nil
}

func toCapabilityCLI(entry proto.ToolchainEntry) proto.CapabilityCLI {
	state := proto.CapabilityCLIError
	switch entry.Status {
	case "ready":
		state = proto.CapabilityCLIReady
	case "missing":
		state = proto.CapabilityCLIMissing
	case "unauthenticated":
		state = proto.CapabilityCLIUnauthenticated
	case "daemon_unreachable":
		state = proto.CapabilityCLIDaemonDown
	case "permission_denied":
		state = proto.CapabilityCLIPermission
	}
	version := strings.TrimSpace(entry.Version)
	if version != "" && toolchainSecretRe.MatchString(version) {
		version = ""
	}
	return proto.CapabilityCLI{
		Name:    entry.ID,
		Found:   entry.Found,
		Version: version,
		State:   state,
	}
}

func sanitizeEgressLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > manifestMaxLabelLen {
		return ""
	}
	if strings.ContainsAny(trimmed, "://@?#\\ \t\r\n") || toolchainSecretRe.MatchString(trimmed) {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "..") || isIPOrNumericHost(lower) {
		return ""
	}
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return ""
		}
		if !alnum && c != '-' && c != '_' && c != '.' {
			return ""
		}
	}
	return lower
}

// isIPOrNumericHost reports whether host is any IP literal (including IPv4-mapped IPv6)
// or a shorthand numeric IPv4 representation such as "127.1", "012.0.0.1", "2130706433", or "0x7f.1".
func isIPOrNumericHost(host string) bool {
	h := strings.Trim(strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), "."), "[]")
	if h == "" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	parts := strings.Split(h, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if !isNumericIPv4Part(p) {
			return false
		}
	}
	return true
}

func isNumericIPv4Part(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		if len(s) <= 2 {
			return false
		}
		for i := 2; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func collectSkillFingerprint(ctx context.Context, rootPath string) (proto.CapabilitySkills, error) {
	if err := ctx.Err(); err != nil {
		return proto.CapabilitySkills{}, err
	}
	rootPath = strings.TrimSpace(rootPath)
	if rootPath == "" {
		return proto.CapabilitySkills{}, nil
	}
	info, err := os.Lstat(rootPath)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return proto.CapabilitySkills{}, nil
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return proto.CapabilitySkills{}, nil
	}
	defer func() { _ = root.Close() }()

	h := sha256.New()
	var (
		fileCount  int
		totalBytes int64
		truncated  bool
		names      []string
		walkErr    error
	)

	var walk func(relDir string, depth int)
	walk = func(relDir string, depth int) {
		if truncated || walkErr != nil {
			return
		}
		if err := ctx.Err(); err != nil {
			walkErr = err
			return
		}
		if depth > manifestMaxSkillDepth {
			truncated = true
			return
		}
		dirFile, err := root.Open(relDir)
		if err != nil {
			if !os.IsNotExist(err) {
				truncated = true
			}
			return
		}
		entries, readErr := dirFile.ReadDir(-1)
		_ = dirFile.Close()
		if readErr != nil {
			truncated = true
			return
		}
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return cmp.Compare(a.Name(), b.Name())
		})
		for _, entry := range entries {
			if truncated || walkErr != nil {
				return
			}
			if err := ctx.Err(); err != nil {
				walkErr = err
				return
			}
			name := entry.Name()
			// Skip hidden files and OS/VCS metadata (e.g. .DS_Store, .git) to prevent cross-OS drift noise.
			if strings.HasPrefix(name, ".") {
				continue
			}
			rel := name
			if relDir != "." {
				rel = relDir + "/" + name
			}
			st, err := root.Lstat(rel)
			if err != nil {
				if !os.IsNotExist(err) {
					truncated = true
				}
				continue
			}
			if st.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if st.IsDir() {
				if depth == 0 && len(names) < manifestMaxSkillNames {
					names = append(names, name)
				}
				walk(rel, depth+1)
				continue
			}
			if !st.Mode().IsRegular() {
				continue
			}
			if fileCount >= manifestMaxSkillFiles {
				truncated = true
				return
			}
			remaining := int64(manifestMaxSkillBytes) - totalBytes
			if remaining <= 0 {
				truncated = true
				return
			}
			f, err := root.Open(rel)
			if err != nil {
				if !os.IsNotExist(err) {
					truncated = true
				}
				continue
			}
			fst, statErr := f.Stat()
			if statErr != nil || !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
				_ = f.Close()
				if statErr != nil && !os.IsNotExist(statErr) {
					truncated = true
				}
				continue
			}
			data, dataErr := io.ReadAll(io.LimitReader(f, remaining+1))
			_ = f.Close()
			if dataErr != nil {
				truncated = true
				continue
			}
			if int64(len(data)) > remaining {
				data = data[:remaining]
				truncated = true
			}
			_, _ = h.Write([]byte(rel))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(strconv.Itoa(len(data))))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(data)
			_, _ = h.Write([]byte{0})
			fileCount++
			totalBytes += int64(len(data))
			if truncated {
				return
			}
		}
	}

	walk(".", 0)
	if walkErr != nil {
		return proto.CapabilitySkills{}, walkErr
	}
	if fileCount == 0 && len(names) == 0 && !truncated {
		return proto.CapabilitySkills{}, nil
	}
	fp := ""
	if fileCount > 0 {
		fp = "s1-" + hex.EncodeToString(h.Sum(nil))
	}
	return proto.CapabilitySkills{
		Fingerprint: fp,
		FileCount:   fileCount,
		TotalBytes:  totalBytes,
		Truncated:   truncated,
		Names:       names,
	}, nil
}

func collectCanonicalRepos(ctx context.Context, home, dataDir, extraRootsRaw string) ([]proto.CapabilityRepo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	repoDirs := map[string]bool{}
	wtRepos, _ := WorktreeRepositories(home, dataDir)
	for _, r := range wtRepos {
		if len(repoDirs) >= manifestMaxRepos {
			break
		}
		repoDirs[filepath.Clean(r)] = true
	}

	if strings.TrimSpace(extraRootsRaw) != "" {
		roots := filepath.SplitList(extraRootsRaw)
		if len(roots) > manifestMaxRepoRoots {
			roots = roots[:manifestMaxRepoRoots]
		}
		dirBudget := manifestMaxScanDirs
		for _, rawRoot := range roots {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if len(repoDirs) >= manifestMaxRepos || dirBudget <= 0 {
				break
			}
			scanRepoRoot(ctx, strings.TrimSpace(rawRoot), repoDirs, manifestMaxRepos, &dirBudget)
		}
	}

	originSet := map[string]bool{}
	for repoDir := range repoDirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rawURL := readGitOriginURL(ctx, repoDir)
		if rawURL == "" {
			continue
		}
		if origin := sanitizeRepoOrigin(rawURL, repoDir); origin != "" {
			originSet[origin] = true
		}
	}
	if len(originSet) == 0 {
		return nil, nil
	}
	origins := make([]string, 0, len(originSet))
	for o := range originSet {
		origins = append(origins, o)
	}
	slices.Sort(origins)
	out := make([]proto.CapabilityRepo, len(origins))
	for i, o := range origins {
		out[i] = proto.CapabilityRepo{Origin: o}
	}
	return out, nil
}

func scanRepoRoot(ctx context.Context, root string, dst map[string]bool, limit int, dirBudget *int) {
	if root == "" || len(dst) >= limit || *dirBudget <= 0 || ctx.Err() != nil {
		return
	}
	*dirBudget--
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if hasGitMarker(root) {
		dst[filepath.Clean(root)] = true
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})
	for _, e := range entries {
		if len(dst) >= limit || *dirBudget <= 0 || ctx.Err() != nil {
			return
		}
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		*dirBudget--
		child := filepath.Join(root, e.Name())
		st, err := os.Lstat(child)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if hasGitMarker(child) {
			dst[filepath.Clean(child)] = true
			continue
		}
		subEntries, err := os.ReadDir(child)
		if err != nil {
			continue
		}
		slices.SortFunc(subEntries, func(a, b os.DirEntry) int {
			return cmp.Compare(a.Name(), b.Name())
		})
		for _, se := range subEntries {
			if len(dst) >= limit || *dirBudget <= 0 || ctx.Err() != nil {
				return
			}
			if strings.HasPrefix(se.Name(), ".") {
				continue
			}
			*dirBudget--
			grand := filepath.Join(child, se.Name())
			gst, err := os.Lstat(grand)
			if err != nil || !gst.IsDir() || gst.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if hasGitMarker(grand) {
				dst[filepath.Clean(grand)] = true
			}
		}
	}
}

func hasGitMarker(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return st.IsDir() || st.Mode().IsRegular()
}

// readRegularFileBounded verifies via Lstat + post-Open fstat/SameFile that path is a regular
// non-symlink file (never a FIFO/device/swapped symlink) before reading at most maxBytes bytes.
func readRegularFileBounded(path string, maxBytes int64) ([]byte, bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	fst, err := f.Stat()
	if err != nil || !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}

func readGitOriginURL(ctx context.Context, repoDir string) string {
	if ctx.Err() != nil {
		return ""
	}
	gitPath := filepath.Join(repoDir, ".git")
	st, err := os.Lstat(gitPath)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	cfgPath := ""
	if st.IsDir() {
		cfgPath = filepath.Join(gitPath, "config")
	} else if st.Mode().IsRegular() {
		raw, ok := readRegularFileBounded(gitPath, 4096)
		if !ok {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		if rest, ok := strings.CutPrefix(line, "gitdir:"); ok {
			gitDir := strings.TrimSpace(rest)
			if gitDir == "" {
				return ""
			}
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(repoDir, gitDir)
			}
			gitDir = filepath.Clean(gitDir)
			if gst, gerr := os.Lstat(gitDir); gerr != nil || !gst.IsDir() || gst.Mode()&os.ModeSymlink != 0 {
				return ""
			}
			commonPath := filepath.Join(gitDir, "commondir")
			if cb, ok := readRegularFileBounded(commonPath, 4096); ok {
				relCommon := strings.TrimSpace(string(cb))
				if relCommon != "" {
					if !filepath.IsAbs(relCommon) {
						relCommon = filepath.Join(gitDir, relCommon)
					}
					commonDir := filepath.Clean(relCommon)
					if dst, derr := os.Lstat(commonDir); derr == nil && dst.IsDir() && dst.Mode()&os.ModeSymlink == 0 {
						cfgPath = filepath.Join(commonDir, "config")
					}
				}
			}
			if cfgPath == "" {
				cfgPath = filepath.Join(gitDir, "config")
			}
		}
	}
	if cfgPath == "" {
		return ""
	}
	cfgBytes, ok := readRegularFileBounded(cfgPath, manifestMaxGitCfgBytes)
	if !ok {
		return ""
	}
	scanner := bufio.NewScanner(bytes.NewReader(cfgBytes))
	inOrigin := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section := strings.TrimSpace(line[1 : len(line)-1])
			inOrigin = strings.EqualFold(section, `remote "origin"`)
			continue
		}
		if !inOrigin {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "url") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func sanitizeRepoOrigin(rawURL, _ string) string {
	origin := canonicalNetworkGitOrigin(strings.TrimSpace(rawURL))
	if origin == "" || toolchainSecretRe.MatchString(origin) {
		return ""
	}
	hostPart := origin
	if _, after, ok := strings.Cut(hostPart, "@"); ok {
		hostPart = after
	}
	host, _, ok := strings.Cut(hostPart, "/")
	if !ok || host == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimRight(strings.Trim(strings.ToLower(host), "[]"), ".")
	if !isSafePublicGitHost(host) {
		return ""
	}
	return origin
}

func isSafePublicGitHost(host string) bool {
	if host == "" || strings.ContainsAny(host, "@\\ \t\r\n?#/") {
		return false
	}
	if host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".arpa") {
		return false
	}
	if isIPOrNumericHost(host) {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && c != '.' && c != '-' {
			return false
		}
	}
	return strings.Contains(host, ".") && !strings.Contains(host, "..")
}

// canonicalNetworkGitOrigin canonicalizes HTTPS/HTTP/SSH/git and SCP-style network remotes,
// discarding URL credentials, hashing custom SSH accounts, and rejecting local/ambiguous forms.
func canonicalNetworkGitOrigin(remote string) string {
	if remote == "" || strings.ContainsAny(remote, "\r\n\x00\\ \t") {
		return ""
	}
	if !strings.Contains(remote, "://") {
		if strings.Contains(remote, "::") {
			return ""
		}
		at := strings.Index(remote, ":")
		if at <= 0 || filepath.IsAbs(remote) {
			return ""
		}
		prefix, repo := remote[:at], remote[at+1:]
		// Reject Windows drive letters (e.g. C:...) and SCP remotes whose path contains @ or :
		// (which catches cleartext password SCP forms like user:pass@host:repo.git).
		if (len(prefix) == 1 && isASCIIAlpha(prefix[0])) ||
			strings.ContainsAny(prefix, "/\\") ||
			repo == "" || strings.ContainsAny(repo, "@:\\?#") {
			return ""
		}
		user, host := "", prefix
		if before, after, ok := strings.Cut(prefix, "@"); ok {
			// Reject double-@ or empty host/user ambiguity (e.g. a@b@host.example.com:repo.git).
			if before == "" || after == "" || strings.Contains(after, "@") {
				return ""
			}
			user, host = before, after
		}
		return formatCanonicalGitNetworkOrigin(host, repo, user)
	}
	u, err := url.Parse(remote)
	if err != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "ssh" && u.Scheme != "git" {
		return ""
	}
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port != "" && !(u.Scheme == "ssh" && port == "22") && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") && !(u.Scheme == "git" && port == "9418") {
		host = net.JoinHostPort(host, port)
	}
	user := ""
	if u.Scheme == "ssh" && u.User != nil {
		user = u.User.Username()
	}
	return formatCanonicalGitNetworkOrigin(host, u.Path, user)
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func formatCanonicalGitNetworkOrigin(host, repository, user string) string {
	host = strings.TrimRight(strings.ToLower(host), ".")
	repository = strings.TrimSuffix(strings.TrimSuffix(strings.Trim(repository, "/"), "/"), ".git")
	repository = strings.TrimSuffix(repository, "/")
	if host == "" || repository == "" || strings.ContainsAny(host, "@\\ \t\r\n?#/[]") ||
		strings.ContainsAny(repository, "\\@:\r\n\x00?#") ||
		path.Clean(repository) != repository || strings.HasPrefix(repository, "..") {
		return ""
	}
	principal := ""
	if user != "" && user != "git" {
		digest := sha256.Sum256([]byte(user))
		principal = fmt.Sprintf("account-%x@", digest[:16])
	}
	return principal + host + "/" + repository
}
