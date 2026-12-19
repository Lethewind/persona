package protectedapps

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

type namedRule struct {
	id string
	re *lazyre.Regexp
}

const refPart = `[A-Za-z0-9_.-]+(?: +[A-Za-z0-9_.-]+)*`

var (
	rxVarAssign = lazyre.New(`(?:^|[;&\n]\s*)(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)(\+?=)((?:\$'[^'\n]*'|"[^"\n]*"|'[^'\n]*'|[^\s;&|\n])+)`)
	rxVarRef    = lazyre.New(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)
	rxHeredoc   = lazyre.New(`(?:cat|tee)\s*<<-?\s*['"]?([A-Za-z0-9_]+)['"]?\s*(?:>>?\s*([^\s;&|\n]+))?`)
	rxScriptRun = lazyre.New(`\b(?:ba|z|da)?sh\s+([^\s;&|\n]+)|\./([^\s;&|\n]+)|\bsource\s+([^\s;&|\n]+)`)
	rxEvalCmd   = lazyre.New(`(?i)\beval\b\s+(.+)`)
	rxBase64Cmd = lazyre.New(`(?i)echo\s+(?:-[neE]+\s+)?['"]?([A-Za-z0-9+/=]{12,})['"]?\s*\|\s*base64\s+(?:-d|--decode|-D)`)
	rxAnsiC     = lazyre.New(`\$'([^'\n]{1,256})'`)
	rxQuoteJoin = lazyre.New(`([A-Za-z0-9_/-])(?:''|"")([A-Za-z0-9_/-])`)
	rxBslashCmd = lazyre.New(`([A-Za-z])\\([A-Za-z])`)
	// Plain text has no provider registry or ticket. Only exempt the documented
	// vault/item/[section/]field shape. Structured fills use their own approval path.
	rxSecretRef = lazyre.New(`^op://` + refPart + `(?:/` + refPart + `){2,3}$`)
	rxHTTPURL   = lazyre.New(`(?i)https?://[^\s'"<>]+`)
	rxHostHex   = lazyre.New(`(?:%[0-9a-fA-F]{2})+`)
	rxClipMeta  = lazyre.New(`(?:\|\s*(?:ba|z|da)?sh\b|&&|;|\$\(|` + "`" + `|\bsudo\b)`)
)

// Require both options before the end of the option list, in either order.
const (
	rmRecursive = `(?:--recursive|-[a-z]*r[a-z]*)`
	rmForce     = `(?:--force|-[a-z]*f[a-z]*)`
	rmGap       = `(?:\s+-[a-z]+)*\s+`
)

// Shell patterns are heuristics. They cannot model a shell or prove a command is safe.
var shellBlockRules = []namedRule{
	{
		id: "cmd_rm_rf",
		re: lazyre.New(`(?i)\brm` + rmGap + `(?:-[a-z]*(?:r[a-z]*f|f[a-z]*r)[a-z]*|` +
			rmRecursive + rmGap + rmForce + `|` + rmForce + rmGap + rmRecursive + `)\b`),
	},
	{
		id: "cmd_curl_pipe_sh",
		re: lazyre.New(`(?i)\b(?:curl|wget)\b[^;\n]*\|\s*(?:ba|z|da)?sh\b`),
	},
	{
		id: "cmd_mkfs_dd",
		re: lazyre.New(`(?i)\b(?:mkfs\.[a-z0-9]+|dd\s+if=[^\n]*of=/dev/)`),
	},
	{
		id: "cmd_chmod_777_root",
		re: lazyre.New(`(?i)\bchmod\s+(?:-R\s+)?777\s+/(?:\s|$)`),
	},
	{
		id: "cmd_sudo_destructive",
		re: lazyre.New(`(?i)\bsudo\s+(?:passwd|visudo|rm\b|shutdown|reboot|chmod\s+666\s+/etc/sudoers)`),
	},
	{
		id: "cmd_obf_pipe_exec",
		re: lazyre.New(`(?i)\|\s*(?:base64\s+(?:-d|--decode|-D)|rev)\s*\|\s*(?:ba|z|da)?sh\b`),
	},
	{
		id: "cmd_cred_read_or_exfil",
		re: lazyre.New(`(?i)(?:\b(?:cat|head|tail|less|more|scp|base64|xxd|od)\s+[^\n]*?(?:\.ssh/id_[a-z0-9_]+(?:$|[\s'"` + "`" + `|;&)>])|(?:\.aws/credentials|\.persona/hub\.json|/etc/shadow|\.kube/config|\.netrc)\b)|` +
			`\b(?:env|printenv)\b[^\n]*\|\s*(?:curl|wget|nc\b|ncat|base64)|` +
			`\bcurl\b[^\n]*(?:-d|--data|--data-binary|-F|--form)\s+[^\n]*@[^\s]*(?:\.env|\.ssh/id_[a-z0-9_]+(?:$|[\s'"` + "`" + `|;&)>])|\.aws|hub\.json|shadow|passwd|credentials))`),
	},
	{
		id: "cmd_reverse_shell",
		re: lazyre.New(`(?i)(?:/dev/tcp/[0-9a-z._-]+/\d+|\b(?:nc|ncat)\b[^\n]*\s-e\s+(?:/bin/)?(?:ba|z|da)?sh\b|\bbash\s+-i\s*>&|\bsocat\b[^\n]*exec:(?:/bin/)?(?:ba|z)?sh)`),
	},
	{
		id: "cmd_find_delete_root",
		re: lazyre.New(`(?i)\bfind\s+/(?:etc|var|usr|home|Users|srv|\s)\b[^\n]*-delete\b`),
	},
}

// Common credential shapes, checked separately from structured secret references.
var secretPatterns = []namedRule{
	{
		id: "secret_private_key",
		re: lazyre.New(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	},
	{
		id: "secret_ai_api_key",
		re: lazyre.New(`\bsk-(?:ant-[A-Za-z0-9_-]{20,}|proj-[A-Za-z0-9_-]{20,}|[A-Za-z0-9]{32,})\b`),
	},
	{
		id: "secret_github_token",
		re: lazyre.New(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{22,})\b`),
	},
	{
		id: "secret_aws_access_key",
		re: lazyre.New(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	},
	{
		id: "secret_slack_token",
		re: lazyre.New(`\bxox[baprs]-[A-Za-z0-9-]{16,}\b`),
	},
	{
		id: "secret_gcp_api_key",
		re: lazyre.New(`\bAIza[0-9A-Za-z_-]{35}\b`),
	},
	{
		id: "secret_stripe_live_key",
		re: lazyre.New(`\bsk_live_[0-9A-Za-z]{24,}\b`),
	},
	{
		id: "secret_env_credential",
		re: lazyre.New(`(?i)(?:^|[\s;?&#|<>])(?:AWS_SECRET_ACCESS_KEY|OPENAI_API_KEY|ANTHROPIC_API_KEY|DATABASE_URL|PRIVATE_KEY|SECRET_KEY|AUTH_TOKEN)\s*=\s*['"]?([A-Za-z][A-Za-z0-9+.-]*://[^\s'";]+|[A-Za-z0-9/+_.:@-]{16,})`),
	},
}

func rawExactStringField(m map[string]json.RawMessage, key string) string {
	var s string
	if raw, ok := m[key]; ok && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// The assignment matcher stops at whitespace. Extend only a quoted value
// to its matching quote, without consuming any later assignments.
func plainSecretRef(text string, start, end int) bool {
	if !strings.HasPrefix(text[start:end], "op://") {
		return false
	}
	if q := text[start-1]; q == '\'' || q == '"' {
		i := strings.IndexByte(text[start:], q)
		if i < 0 {
			return false
		}
		end = start + i
		// A control or redirection operator ends the word. An adjacent
		// process substitution can instead extend it.
		tail := text[end+1:]
		if strings.HasPrefix(tail, "<(") || strings.HasPrefix(tail, ">(") {
			return false
		}
		if tail != "" && strings.IndexByte(" \t\r\n\f;&|<>", tail[0]) < 0 {
			return false
		}
	} else if end < len(text) && (text[end] == '\'' || text[end] == '"') {
		return false
	}
	return rxSecretRef.MatchString(text[start:end])
}

func detectSecretKind(text string) string {
	if text == "" {
		return ""
	}
	hasPriv := strings.Contains(text, "PRIVATE KEY")
	hasSK := strings.Contains(text, "sk-")
	hasGH := strings.Contains(text, "gh") || strings.Contains(text, "github_pat_")
	hasAWS := strings.Contains(text, "AKIA") || strings.Contains(text, "ASIA")
	hasXox := strings.Contains(text, "xox")
	hasGCP := strings.Contains(text, "AIza")
	hasStripe := strings.Contains(text, "sk_live_")
	hasEq := strings.ContainsRune(text, '=')
	if !hasPriv && !hasSK && !hasGH && !hasAWS && !hasXox && !hasGCP && !hasStripe && !hasEq {
		return ""
	}
	for _, r := range secretPatterns {
		switch r.id {
		case "secret_private_key":
			if !hasPriv {
				continue
			}
		case "secret_ai_api_key":
			if !hasSK {
				continue
			}
		case "secret_github_token":
			if !hasGH {
				continue
			}
		case "secret_aws_access_key":
			if !hasAWS {
				continue
			}
		case "secret_slack_token":
			if !hasXox {
				continue
			}
		case "secret_gcp_api_key":
			if !hasGCP {
				continue
			}
		case "secret_stripe_live_key":
			if !hasStripe {
				continue
			}
		case "secret_env_credential":
			if !hasEq {
				continue
			}
			for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
				value := text[m[2]:m[3]]
				if plainSecretRef(text, m[2], m[3]) {
					continue
				}
				if strings.Contains(value, "://") {
					return r.id
				}
				val := strings.ToLower(value)
				if strings.Contains(val, "example") || strings.Contains(val, "placeholder") || strings.Contains(val, "changeme") || strings.Contains(val, "your_") || strings.HasPrefix(val, "xxx") {
					continue
				}
				return r.id
			}
			continue
		}
		if r.re.MatchString(text) {
			return r.id
		}
	}
	return ""
}

func deobfuscateShell(raw string) (normalized string, decoded []string, obf bool) {
	cur := raw
	// Decode $'...' ANSI-C hex/octal escapes.
	if strings.Contains(cur, "$'") {
		replaced := rxAnsiC.ReplaceAllStringFunc(cur, func(m string) string {
			inner := m[2 : len(m)-1]
			if u, err := unescapeAnsiC(inner); err == nil && u != inner {
				obf = true
				return u
			}
			return m
		})
		cur = replaced
	}
	// Strip inline empty-quote splits (r''m, c""url) and single-letter backslash splits (r\m).
	hasQuoteSplit := strings.Contains(cur, "''") || strings.Contains(cur, `""`)
	hasBslash := strings.ContainsRune(cur, '\\')
	if hasQuoteSplit || hasBslash {
		for range 4 {
			next := cur
			if hasQuoteSplit {
				next = rxQuoteJoin.ReplaceAllString(next, "$1$2")
			}
			if hasBslash {
				next = rxBslashCmd.ReplaceAllString(next, "$1$2")
			}
			if next == cur {
				break
			}
			obf = true
			cur = next
		}
	}
	// Decode inline `echo <b64> | base64 -d`.
	if strings.ContainsRune(cur, '|') && strings.Contains(strings.ToLower(cur), "base64") {
		for _, m := range rxBase64Cmd.FindAllStringSubmatch(cur, -1) {
			if len(m) < 2 {
				continue
			}
			b64 := m[1]
			if rem := len(b64) % 4; rem != 0 {
				b64 += strings.Repeat("=", 4-rem)
			}
			if rawDec, err := base64.StdEncoding.DecodeString(b64); err == nil {
				s := strings.TrimSpace(string(rawDec))
				if s != "" {
					decoded = append(decoded, s)
					obf = true
				}
			}
		}
	}
	return cur, decoded, obf
}

func unescapeAnsiC(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case 'x':
			if i+3 < len(s) {
				if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 3
					continue
				}
			}
		case 'n':
			b.WriteByte('\n')
			i++
			continue
		case 't':
			b.WriteByte('\t')
			i++
			continue
		case '\\', '\'', '"':
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String(), nil
}

func expandShellVars(text string, vars map[string]string) (string, bool) {
	if len(vars) == 0 || !strings.ContainsRune(text, '$') {
		return text, false
	}
	cur := text
	expandedAny := false
	for range 3 {
		changed := false
		budget := maxShellLineLen
		next := rxVarRef.ReplaceAllStringFunc(cur, func(tok string) string {
			name := strings.TrimPrefix(tok, "$")
			name = strings.TrimPrefix(name, "{")
			name = strings.TrimSuffix(name, "}")
			if v, ok := vars[name]; ok {
				if len(v) > budget {
					return tok
				}
				budget -= len(v)
				changed = true
				expandedAny = true
				return v
			}
			return tok
		})
		cur = next[:min(len(next), maxShellLineLen)]
		if !changed {
			break
		}
	}
	return cur, expandedAny
}

func extractVarAssignments(text string, vars *map[string]string) {
	if !strings.ContainsRune(text, '=') {
		return
	}
	matches := rxVarAssign.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return
	}
	if *vars == nil {
		*vars = make(map[string]string)
	}
	for _, m := range matches {
		if len(m) < 4 {
			continue
		}
		name, op, rawTok := m[1], m[2], m[3]
		var rawVal string
		if strings.HasPrefix(rawTok, "$'") && strings.HasSuffix(rawTok, "'") {
			rawVal = rawTok
		} else {
			rawVal = strings.NewReplacer(`"`, "", `'`, "").Replace(rawTok)
		}
		val, _ := expandShellVars(rawVal, *vars)
		if op == "+=" {
			joined := (*vars)[name] + val
			(*vars)[name] = strings.Clone(joined[:min(len(joined), maxShellLineLen)])
		} else {
			(*vars)[name] = strings.Clone(val[:min(len(val), maxShellLineLen)])
		}
	}
	if len(*vars) > maxShellVars {
		// Deterministic cap: keep map bounded.
		keys := make([]string, 0, len(*vars))
		for k := range *vars {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys[:len(keys)-maxShellVars] {
			delete(*vars, k)
		}
	}
}

func appendStagedScriptCandidates(st *shellBuffer, cmd string, candidates *[]string) {
	if len(st.stagedScripts) == 0 {
		return
	}
	for _, m := range rxScriptRun.FindAllStringSubmatch(cmd, -1) {
		target := ""
		for _, g := range m[1:] {
			if g != "" {
				target = g
				break
			}
		}
		if target == "" {
			continue
		}
		if body, ok := st.stagedScripts[target]; ok {
			*candidates = append(*candidates, body)
			continue
		}
		for k, body := range st.stagedScripts {
			if strings.HasSuffix(k, "/"+target) || strings.HasSuffix(target, "/"+k) {
				*candidates = append(*candidates, body)
			}
		}
	}
}

func recordCompletedLine(st *shellBuffer, fullLine string, candidates *[]string) {
	if hm := rxHeredoc.FindStringSubmatch(fullLine); len(hm) >= 2 {
		st.heredocActive = true
		st.heredocDelimiter = hm[1]
		if len(hm) >= 3 {
			st.heredocTarget = strings.TrimSpace(hm[2])
		}
		st.heredocLines = st.heredocLines[:0]
	}
	extractVarAssignments(fullLine, &st.shellVars)
	expanded, didExpand := expandShellVars(fullLine, st.shellVars)
	*candidates = append(*candidates, fullLine)
	if didExpand {
		*candidates = append(*candidates, expanded)
	}
	if ev := rxEvalCmd.FindStringSubmatch(expanded); len(ev) >= 2 {
		inner := strings.Trim(strings.TrimSpace(ev[1]), `"'`)
		if inner != "" {
			*candidates = append(*candidates, inner)
		}
	}
	appendStagedScriptCandidates(st, expanded, candidates)
	st.recentLines = append(st.recentLines, strings.Clone(expanded[:min(len(expanded), maxShellLineLen)]))
	if len(st.recentLines) > maxRecentShellLines {
		st.recentLines = st.recentLines[len(st.recentLines)-maxRecentShellLines:]
	}
	if len(st.recentLines) >= 2 {
		*candidates = append(*candidates, st.recentLines[len(st.recentLines)-2]+" ; "+st.recentLines[len(st.recentLines)-1])
	}
}

func (s *safetySessionState) advance(update func(*shellBuffer, string) []string, input string) []string {
	if len(s.buffers) == 0 {
		s.buffers = []shellBuffer{{}}
	}
	candidates := update(&s.buffers[0], input)
	for i := 1; i < len(s.buffers); i++ {
		candidates = append(candidates, update(&s.buffers[i], input)...)
	}
	return candidates
}

func updateShellBufferText(st *safetySessionState, text string) []string {
	return st.advance((*shellBuffer).typeText, text)
}

func updateShellBufferKey(st *safetySessionState, key string) []string {
	return st.advance((*shellBuffer).pressKey, key)
}

func (st *shellBuffer) typeText(text string) []string {
	if text == "" {
		return nil
	}
	var candidates []string
	normNL := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	parts := strings.Split(normNL, "\n")
	for i, part := range parts {
		isLast := i == len(parts)-1
		if !isLast {
			combined := st.currentLine + part
			st.currentLine = ""
			if st.heredocActive {
				if strings.TrimSpace(combined) == st.heredocDelimiter {
					body := strings.Join(st.heredocLines, "\n")
					if st.heredocTarget != "" {
						if st.stagedScripts == nil {
							st.stagedScripts = make(map[string]string)
						}
						if len(st.stagedScripts) >= maxStagedScripts {
							clear(st.stagedScripts)
						}
						st.stagedScripts[st.heredocTarget] = body
					}
					if strings.TrimSpace(body) != "" {
						extractVarAssignments(body, &st.shellVars)
						expBody, _ := expandShellVars(body, st.shellVars)
						candidates = append(candidates, body)
						if expBody != body {
							candidates = append(candidates, expBody)
						}
					}
					st.heredocActive = false
					st.heredocDelimiter = ""
					st.heredocTarget = ""
					st.heredocLines = st.heredocLines[:0]
				} else {
					if len(st.heredocLines) < maxRecentShellLines {
						st.heredocLines = append(st.heredocLines, strings.Clone(combined[:min(len(combined), maxShellLineLen)]))
					}
					extractVarAssignments(combined, &st.shellVars)
					expLine, _ := expandShellVars(combined, st.shellVars)
					candidates = append(candidates, combined)
					if expLine != combined {
						candidates = append(candidates, expLine)
					}
				}
				continue
			}
			if trimmedRight := strings.TrimRight(combined, " \t"); strings.HasSuffix(trimmedRight, "\\") {
				st.continuationPrefix += strings.TrimSuffix(trimmedRight, "\\") + " "
				if len(st.continuationPrefix) > maxShellLineLen {
					st.continuationPrefix = st.continuationPrefix[len(st.continuationPrefix)-maxShellLineLen:]
				}
				continue
			}
			fullLine := strings.TrimSpace(st.continuationPrefix + combined)
			st.continuationPrefix = ""
			if fullLine != "" {
				recordCompletedLine(st, fullLine, &candidates)
			}
		} else if part != "" {
			st.currentLine += part
			if len(st.currentLine) > maxShellLineLen {
				st.currentLine = strings.Clone(st.currentLine[len(st.currentLine)-maxShellLineLen:])
			}
			active := strings.TrimSpace(st.continuationPrefix + st.currentLine)
			if active != "" {
				extractVarAssignments(active, &st.shellVars)
				expanded, didExpand := expandShellVars(active, st.shellVars)
				candidates = append(candidates, active)
				if didExpand {
					candidates = append(candidates, expanded)
				}
				appendStagedScriptCandidates(st, expanded, &candidates)
			}
		}
	}
	return candidates
}

func (st *shellBuffer) pressKey(key string) []string {
	k := strings.ToLower(strings.TrimSpace(key))
	switch k {
	case "return", "enter", "kp_enter":
		return st.typeText("\n")
	case "space":
		return st.typeText(" ")
	case "tab":
		return st.typeText("\t")
	case "backspace", "delete":
		if len(st.currentLine) > 0 {
			runes := []rune(st.currentLine)
			st.currentLine = string(runes[:len(runes)-1])
		}
		return nil
	case "escape", "esc":
		return nil
	default:
		// Single printable character pressed as press_key (e.g. "r", "m", "-", "/")
		runes := []rune(key)
		if len(runes) == 1 && runes[0] >= 0x20 {
			return st.typeText(key)
		}
	}
	return nil
}

func matchShellBlock(candidates []string) (ruleID, matched string) {
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		normed, decoded, _ := deobfuscateShell(raw)
		views := make([]string, 0, 2+len(decoded))
		views = append(views, raw)
		if normed != raw {
			views = append(views, normed)
		}
		views = append(views, decoded...)
		for _, v := range views {
			lv := strings.ToLower(v)
			hasPipe := strings.ContainsRune(lv, '|')
			for _, r := range shellBlockRules {
				switch r.id {
				case "cmd_rm_rf":
					if !strings.Contains(lv, "rm") {
						continue
					}
				case "cmd_curl_pipe_sh", "cmd_obf_pipe_exec":
					if !hasPipe {
						continue
					}
				case "cmd_mkfs_dd":
					if !strings.Contains(lv, "mkfs.") && !strings.Contains(lv, "of=/dev/") {
						continue
					}
				case "cmd_chmod_777_root":
					if !strings.Contains(lv, "chmod") {
						continue
					}
				case "cmd_sudo_destructive":
					if !strings.Contains(lv, "sudo") {
						continue
					}
				case "cmd_cred_read_or_exfil":
					if !hasPipe && !strings.ContainsRune(lv, '@') &&
						!strings.Contains(lv, ".ssh") && !strings.Contains(lv, ".aws") &&
						!strings.Contains(lv, "hub.json") && !strings.Contains(lv, "shadow") &&
						!strings.Contains(lv, ".kube") && !strings.Contains(lv, ".netrc") {
						continue
					}
				case "cmd_reverse_shell":
					if !strings.Contains(lv, "/dev/tcp/") && !strings.Contains(lv, " -e ") &&
						!strings.Contains(lv, "bash") && !strings.Contains(lv, "socat") {
						continue
					}
				case "cmd_find_delete_root":
					if !strings.Contains(lv, "-delete") {
						continue
					}
				}
				if r.re.MatchString(v) {
					return r.id, v
				}
			}
		}
	}
	return "", ""
}
