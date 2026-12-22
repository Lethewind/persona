package cursor

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/agentjson"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

type cursorCLIConfigPermissions struct {
	ApprovalMode        string
	AutoAcceptWebSearch bool
	Allow               []string
	Deny                []string
}

func loadCursorCLIConfigPermissions(home, cwd string) cursorCLIConfigPermissions {
	var out cursorCLIConfigPermissions
	var paths []string
	if home != "" {
		paths = append(paths, filepath.Join(cursorRoot(home), "cli-config.json"))
	}
	if cwd != "" {
		paths = append(paths, filepath.Join(cwd, ".cursor", "cli.json"))
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		var cfg struct {
			ApprovalMode        string `json:"approvalMode"`
			AutoAcceptWebSearch bool   `json:"autoAcceptWebSearch"`
			Permissions         struct {
				Allow []string `json:"allow"`
				Deny  []string `json:"deny"`
			} `json:"permissions"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		if strings.TrimSpace(cfg.ApprovalMode) != "" {
			out.ApprovalMode = strings.TrimSpace(cfg.ApprovalMode)
		}
		if cfg.AutoAcceptWebSearch {
			out.AutoAcceptWebSearch = true
		}
		out.Allow = append(out.Allow, cfg.Permissions.Allow...)
		out.Deny = append(out.Deny, cfg.Permissions.Deny...)
	}
	return out
}

func cursorACPAutoApprove(mode, toolName string, toolInput json.RawMessage, cwd, home string) bool {
	mode = normalizeCursorACPMode(mode)
	// 1. bypassPermissions (Allow all): approve every request with allow-once.
	if mode == proto.ModeBypass {
		return true
	}

	// 2. Read-only evaluation of user's ~/.cursor/cli-config.json (and workspace .cursor/cli.json).
	cfg := loadCursorCLIConfigPermissions(home, cwd)
	if cursorCLIRulesMatch(cfg.Deny, toolName, toolInput, cwd, home, false) {
		// Explicit deny rules always win over allow rules and built-in read-only defaults.
		return false
	}
	if mode != proto.ModePlan {
		if cursorCLIRulesMatch(cfg.Allow, toolName, toolInput, cwd, home, true) {
			return true
		}
		if cfg.AutoAcceptWebSearch && strings.EqualFold(toolName, "WebSearch") {
			return true
		}
	}

	// 3. acceptEdits mode auto-approves file edits/writes (never Delete).
	if mode == "acceptEdits" {
		switch strings.ToLower(strings.TrimSpace(toolName)) {
		case "edit", "write", "multiedit", "notebookedit":
			return true
		}
	}

	// 4. Safe read-only operations in default / plan / acceptEdits modes:
	//    - Read inside session cwd (non-credential, non-space, non-escaping)
	//    - Search / Grep / Glob inside session cwd (or without an escaping path)
	//    - Strictly read-only local Bash commands verified by the 4-layer AST allowlist
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read":
		return cursorACPReadInWorkspaceSafe(toolInput, cwd, home)
	case "search", "grep", "glob":
		return cursorACPSearchInWorkspaceSafe(toolInput, cwd, home)
	case "bash":
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorACPReadOnlyBash(unwrapShell(cmd), cwd, home)
	}
	return false
}

func cursorACPReadOnlyBash(cmd, cwd, home string) bool {
	if localBashReadOnly(home, cmd, cwd, cwd) {
		return true
	}
	if len(cmd) == 0 || len(cmd) > inboxReadOnlyMaxBytes || truncatedCommandNoteRe.MatchString(cmd) {
		return false
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	astSafe := true
	var calls []*syntax.CallExpr
	pipedCalls := make(map[*syntax.CallExpr]bool)
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !astSafe || node == nil {
			return false
		}
		switch x := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.DblQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated || x.Cmd == nil {
				astSafe = false
				return false
			}
			for _, r := range x.Redirs {
				if !inboxReadOnlyRedirAllowed(r) {
					astSafe = false
					return false
				}
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.Pipe && x.Op != syntax.PipeAll && x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				astSafe = false
				return false
			}
			if (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && x.Y != nil {
				if c, ok := x.Y.Cmd.(*syntax.CallExpr); ok {
					pipedCalls[c] = true
				}
			}
		case *syntax.CallExpr:
			if len(x.Assigns) != 0 || len(x.Args) == 0 {
				astSafe = false
				return false
			}
			calls = append(calls, x)
		case *syntax.Redirect:
		default:
			astSafe = false
			return false
		}
		return astSafe
	})
	if !astSafe || len(calls) == 0 || len(calls) > inboxReadOnlyMaxCmds {
		return false
	}

	effCwd := cwd
	for _, call := range calls {
		words, ok := literalOnlyWords(call.Args)
		if !ok || len(words) == 0 {
			return false
		}
		if words[0] == "timeout" {
			if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
				return false
			}
			words = words[2:]
		}
		switch words[0] {
		case "cd":
			if len(words) != 2 || strings.TrimSpace(cwd) == "" {
				return false
			}
			target := resolveCursorACPPath(words[1], effCwd, home)
			if target == "" || !pathStrictlyWithinDir(target, cwd) || identity.InSpace(target) {
				return false
			}
			if !pathAllowed(home, target, cwd, false) {
				return false
			}
			effCwd = target
		case "echo", "printf":
			// All arguments are already proven literal-only with no expansions or write redirects.
		default:
			if !localCommandAllowed(home, words[0], words[1:], effCwd, pipedCalls[call]) {
				return false
			}
		}
	}
	return true
}

func cursorACPExtractBashCommand(toolInput json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(toolInput, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Command)
}

func cursorACPReadInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return false
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" {
		return false
	}
	if !pathStrictlyWithinDir(absPath, cwd) {
		return false
	}
	if identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, false)
}

func cursorACPSearchInWorkspaceSafe(toolInput json.RawMessage, cwd, home string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return pathAllowed(home, cwd, cwd, true)
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" || !pathStrictlyWithinDir(absPath, cwd) || identity.InSpace(absPath) {
		return false
	}
	return pathAllowed(home, absPath, cwd, true)
}

func resolveCursorACPPath(rawPath, cwd, home string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" || truncatedCommandNoteRe.MatchString(p) || shellcmd.HostMisreads(p) { // Windows: /c/Users is not under cwd
		return ""
	}
	p = proto.ExpandHome(p, home)
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(cwd) == "" {
			return ""
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

func pathStrictlyWithinDir(target, dir string) bool {
	if target == "" || dir == "" {
		return false
	}
	cleanTarget := filepath.Clean(target)
	cleanDir := filepath.Clean(dir)
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	// Also check symlink-resolved targets when both exist on disk.
	realDir, err1 := filepath.EvalSymlinks(cleanDir)
	realTarget, err2 := filepath.EvalSymlinks(cleanTarget)
	if err1 == nil && err2 == nil {
		r, rerr := filepath.Rel(realDir, realTarget)
		if rerr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			return false
		}
	}
	return true
}

func cursorCLIRulesMatch(rules []string, toolName string, toolInput json.RawMessage, cwd, home string, requireAllSegments bool) bool {
	if len(rules) == 0 {
		return false
	}
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	if lowerTool == "bash" {
		cmd := cursorACPExtractBashCommand(toolInput)
		if cmd == "" {
			return false
		}
		return cursorCLIShellRulesMatch(rules, unwrapShell(cmd), requireAllSegments)
	}

	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if !ok {
			continue
		}
		switch kind {
		case "read":
			if lowerTool != "read" && lowerTool != "search" && lowerTool != "grep" && lowerTool != "glob" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "write", "edit":
			if lowerTool != "edit" && lowerTool != "write" && lowerTool != "multiedit" && lowerTool != "notebookedit" && lowerTool != "delete" {
				continue
			}
			p := resolveCursorACPPath(cursorACPInputPath(toolInput), cwd, home)
			if p != "" && cursorCLIPathPatternMatch(arg, p, cwd, home) {
				return true
			}
		case "webfetch":
			if lowerTool != "webfetch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "websearch":
			if lowerTool != "websearch" {
				continue
			}
			if arg == "*" || cursorCLIWebPatternMatch(arg, toolInput) {
				return true
			}
		case "mcp":
			if !strings.HasPrefix(lowerTool, "mcp__") && lowerTool != "mcp" {
				continue
			}
			if arg == "*" || strings.EqualFold(arg, toolName) || strings.EqualFold(arg, strings.TrimPrefix(toolName, "mcp__")) {
				return true
			}
		}
	}
	return false
}

func cursorCLIShellRulesMatch(rules []string, cmd string, requireAllSegments bool) bool {
	var patterns []string
	for _, rawRule := range rules {
		kind, arg, ok := parseCursorCLIRule(rawRule)
		if ok && kind == "shell" && arg != "" {
			patterns = append(patterns, arg)
		}
	}
	if len(patterns) == 0 {
		return false
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) == 0 {
		if !requireAllSegments {
			// For deny rules, fall back to direct text match even on complex syntax.
			for _, pat := range patterns {
				if cursorCLIShellPatternMatch(pat, strings.TrimSpace(cmd)) {
					return true
				}
			}
		}
		return false
	}
	for _, seg := range segs {
		if requireAllSegments {
			if len(seg.Words) == 0 || seg.Subst || seg.ArgSubst || len(seg.Nested) > 0 || strings.TrimSpace(seg.Redirect) != "" {
				return false
			}
			if shellcmd.CommandIndex(seg.Words, map[string]string{}) != 0 {
				return false
			}
		}
		segText := strings.TrimSpace(strings.Join(seg.Words, " "))
		matched := false
		for _, pat := range patterns {
			if cursorCLIShellPatternMatch(pat, segText) {
				matched = true
				break
			}
		}
		if requireAllSegments && !matched {
			return false
		}
		if !requireAllSegments && matched {
			return true
		}
	}
	return requireAllSegments
}

func parseCursorCLIRule(raw string) (kind, arg string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	open := strings.IndexByte(s, '(')
	if open <= 0 || !strings.HasSuffix(s, ")") {
		return "", "", false
	}
	kind = strings.ToLower(strings.TrimSpace(s[:open]))
	arg = strings.TrimSpace(s[open+1 : len(s)-1])
	if kind == "" || arg == "" {
		return "", "", false
	}
	return kind, arg, true
}

func cursorCLIShellPatternMatch(pattern, segText string) bool {
	pat := strings.TrimSpace(pattern)
	seg := strings.TrimSpace(segText)
	if pat == "" || seg == "" {
		return false
	}
	if pat == "*" {
		return true
	}
	// Normalize Claude/Cursor wildcard forms like "git:*" or "git *".
	if prefix, ok := strings.CutSuffix(pat, ":*"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if prefix, ok := strings.CutSuffix(pat, " *"); ok {
		prefix = strings.TrimSpace(prefix)
		return seg == prefix || strings.HasPrefix(seg, prefix+" ")
	}
	if strings.ContainsAny(pat, "*?") {
		matched, err := path.Match(pat, seg)
		return err == nil && matched
	}
	// Exact command or command-prefix token match: "ls" matches "ls" and "ls -la", NOT "lsof".
	return seg == pat || strings.HasPrefix(seg, pat+" ")
}

func cursorCLIPathPatternMatch(pattern, absPath, cwd, home string) bool {
	pat := strings.TrimSpace(pattern)
	if pat == "" || absPath == "" {
		return false
	}
	if pat == "*" || pat == "**" {
		return true
	}
	pat = proto.ExpandHome(pat, home)
	if !filepath.IsAbs(pat) && cwd != "" {
		pat = filepath.Join(cwd, pat)
	}
	slashPath := filepath.ToSlash(filepath.Clean(absPath))
	slashPat := filepath.ToSlash(pat)
	if strings.HasSuffix(slashPat, "/**") {
		base := strings.TrimSuffix(slashPat, "/**")
		return slashPath == base || strings.HasPrefix(slashPath, base+"/")
	}
	if strings.HasSuffix(slashPat, "/*") {
		base := strings.TrimSuffix(slashPat, "/*")
		return path.Dir(slashPath) == base
	}
	if strings.ContainsAny(slashPat, "*?") {
		matched, err := path.Match(slashPat, slashPath)
		return err == nil && matched
	}
	return slashPath == filepath.ToSlash(filepath.Clean(pat))
}

func cursorCLIWebPatternMatch(pattern string, toolInput json.RawMessage) bool {
	var m agentjson.Object
	if json.Unmarshal(toolInput, &m) != nil {
		return false
	}
	targetKey, target := "", ""
	for _, k := range []string{"url", "domain", "query"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			targetKey, target = k, strings.TrimSpace(v)
			break
		}
	}
	if target == "" {
		return false
	}
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(pat), "domain:"); ok {
		if targetKey == "query" {
			return false
		}
		targetURL, ok := parseCursorCLIWebTarget(targetKey, target)
		if !ok {
			return false
		}
		return cursorCLIDomainMatch(strings.TrimSpace(rest), targetURL.Hostname())
	}
	if targetKey == "query" {
		if strings.ContainsAny(pat, "*?") {
			matched, err := path.Match(strings.ToLower(pat), strings.ToLower(target))
			return err == nil && matched
		}
		return strings.EqualFold(pat, target) || strings.Contains(strings.ToLower(target), strings.ToLower(pat))
	}
	targetURL, ok := parseCursorCLIWebTarget(targetKey, target)
	if !ok {
		return false
	}
	return cursorCLIURLPatternMatch(pat, targetURL)
}

func parseCursorCLIWebTarget(key, raw string) (*url.URL, bool) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return nil, false
		}
	}
	// Reject backslashes in the authority component to prevent parser-differential host spoofing.
	authPart := raw
	if idx := strings.Index(raw, "://"); idx >= 0 {
		authPart = raw[idx+3:]
	}
	if sep := strings.IndexAny(authPart, "/?#"); sep >= 0 {
		authPart = authPart[:sep]
	}
	if strings.ContainsRune(authPart, '\\') {
		return nil, false
	}

	if key == "domain" && !strings.Contains(raw, "://") {
		u, err := url.Parse("https://" + raw)
		if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
			return nil, false
		}
		if u.Port() != "" && !validCursorCLIPort(u.Port()) {
			return nil, false
		}
		u.Scheme = ""
		return u, true
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return nil, false
		}
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return nil, false
		}
		if u.Port() != "" && !validCursorCLIPort(u.Port()) {
			return nil, false
		}
		return u, true
	}

	if strings.HasPrefix(raw, "/") {
		return nil, false
	}
	if u0, err := url.Parse(raw); err == nil && u0.Scheme != "" {
		// Reject non-HTTP opaque schemes such as javascript:, data:, file:, mailto:.
		// Only allow host:port[/...] where the opaque prefix is a numeric port.
		portPart := u0.Opaque
		if sep := strings.IndexAny(portPart, "/?#"); sep >= 0 {
			portPart = portPart[:sep]
		}
		if !validCursorCLIPort(portPart) {
			return nil, false
		}
	}
	u, err := url.Parse("https://" + raw)
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	if u.Port() != "" && !validCursorCLIPort(u.Port()) {
		return nil, false
	}
	u.Scheme = ""
	return u, true
}

func validCursorCLIPort(port string) bool {
	if port == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func cursorCLIEffectivePort(scheme, port string) string {
	if port != "" {
		if n, err := strconv.Atoi(port); err == nil && n >= 1 && n <= 65535 {
			return strconv.Itoa(n)
		}
		return ""
	}
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func cursorCLIDomainMatch(patternDomain, targetHost string) bool {
	pat := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(patternDomain), "."))
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(targetHost), "."))
	if strings.HasPrefix(pat, "[") && strings.HasSuffix(pat, "]") {
		pat = pat[1 : len(pat)-1]
	}
	if pat == "" || host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || strings.ContainsAny(pat, "/?#@ \t\r\n") {
		return false
	}
	if strings.ContainsRune(pat, ':') && net.ParseIP(pat) == nil {
		return false
	}
	if strings.HasPrefix(pat, "*.") {
		base := strings.TrimPrefix(pat, "*.")
		if base == "" || strings.ContainsAny(base, "*?") {
			return false
		}
		return strings.HasSuffix(host, "."+base)
	}
	if strings.ContainsAny(pat, "*?") {
		pLabels := strings.Split(pat, ".")
		hLabels := strings.Split(host, ".")
		if len(pLabels) != len(hLabels) {
			return false
		}
		for i := range pLabels {
			if pLabels[i] == "" {
				return false
			}
			matched, err := path.Match(pLabels[i], hLabels[i])
			if err != nil || !matched {
				return false
			}
		}
		return true
	}
	if host == pat {
		return true
	}
	return net.ParseIP(pat) == nil && strings.HasSuffix(host, "."+pat)
}

func cursorCLICleanURLPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

func cursorCLIURLPatternMatch(pat string, targetURL *url.URL) bool {
	if !strings.Contains(pat, "://") && !strings.ContainsAny(pat, "/?#") {
		if host, port, err := net.SplitHostPort(pat); err == nil && host != "" && port != "" {
			if !validCursorCLIPort(port) {
				return false
			}
			gotPort := cursorCLIEffectivePort(targetURL.Scheme, targetURL.Port())
			return cursorCLIDomainMatch(host, targetURL.Hostname()) && gotPort == cursorCLIEffectivePort("", port)
		}
		return cursorCLIDomainMatch(pat, targetURL.Hostname())
	}

	hasScheme := strings.Contains(pat, "://")
	parsePat := pat
	if !hasScheme {
		parsePat = "https://" + pat
	}
	pu, err := url.Parse(parsePat)
	if err != nil || pu.Hostname() == "" {
		return false
	}
	if hasScheme {
		if !strings.EqualFold(pu.Scheme, "http") && !strings.EqualFold(pu.Scheme, "https") {
			return false
		}
		if !strings.EqualFold(pu.Scheme, targetURL.Scheme) {
			return false
		}
	}
	if strings.ContainsAny(pu.Hostname(), "*?") {
		if !cursorCLIDomainMatch(pu.Hostname(), targetURL.Hostname()) {
			return false
		}
	} else {
		pHost := strings.TrimSuffix(pu.Hostname(), ".")
		tHost := strings.TrimSuffix(targetURL.Hostname(), ".")
		if !strings.EqualFold(pHost, tHost) {
			return false
		}
	}
	gotPort := cursorCLIEffectivePort(targetURL.Scheme, targetURL.Port())
	if pu.Port() != "" {
		wantPort := cursorCLIEffectivePort("", pu.Port())
		if wantPort == "" || gotPort != wantPort {
			return false
		}
	} else if hasScheme {
		wantPort := cursorCLIEffectivePort(pu.Scheme, "")
		if gotPort != wantPort {
			return false
		}
	}

	tPath := cursorCLICleanURLPath(targetURL.Path)
	if (pu.Path != "" && pu.Path != "/") || pu.RawQuery != "" {
		switch {
		case (strings.HasSuffix(pu.Path, "/**") || strings.HasSuffix(pu.Path, "/*")) && !strings.ContainsAny(strings.TrimSuffix(strings.TrimSuffix(pu.Path, "/**"), "/*"), "*?"):
			prefix := strings.TrimSuffix(strings.TrimSuffix(pu.Path, "/**"), "/*")
			base := cursorCLICleanURLPath(prefix)
			if base != "/" && tPath != base && !strings.HasPrefix(tPath, base+"/") {
				return false
			}
		case strings.ContainsAny(pu.Path, "*?"):
			pPath := cursorCLICleanURLPath(pu.Path)
			matched, err := path.Match(pPath, tPath)
			if err != nil || !matched {
				return false
			}
		default:
			pPath := cursorCLICleanURLPath(pu.Path)
			if pPath != "/" && tPath != pPath && !strings.HasPrefix(tPath, pPath+"/") {
				return false
			}
		}
	}
	if pu.RawQuery != "" && targetURL.RawQuery != pu.RawQuery {
		return false
	}
	return true
}

func cursorACPFileRuleScope(toolInput json.RawMessage, cwd, home string) string {
	rawPath := cursorACPInputPath(toolInput)
	if rawPath == "" {
		return ""
	}
	absPath := resolveCursorACPPath(rawPath, cwd, home)
	if absPath == "" {
		return ""
	}
	normalized, err := json.Marshal(map[string]string{"file_path": absPath})
	if err != nil {
		return ""
	}
	return runtimeFileRuleScope(normalized, home)
}
