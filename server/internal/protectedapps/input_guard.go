package protectedapps

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultSafetySessionTTL  = 10 * time.Minute
	defaultSafetyMaxSessions = 512
	maxShellLineLen          = 2048
	maxShellBuffers          = 8
	maxRecentShellLines      = 16
	maxShellVars             = 48
	maxStagedScripts         = 16
)

type clipboardTaintState struct {
	observed            bool
	taintSource         string // "untrusted_external" | "sensitive_local" | "trusted_local" | "unknown"
	sourceApp           string
	isSensitive         bool
	sensitivityKind     string
	hasCommandPayload   bool
	hasHiddenNewlineCmd bool
	hasUnicodeTrap      bool
	updatedAt           time.Time
}

type safetySessionState struct {
	lastSeen  time.Time
	clipboard clipboardTaintState
	buffers   []shellBuffer
}

// A reset only affects pending input. Completed lines and their derived
// state can differ between histories even after the next newline.
type shellBuffer struct {
	currentLine        string
	continuationPrefix string
	recentLines        []string
	shellVars          map[string]string
	heredocActive      bool
	heredocDelimiter   string
	heredocTarget      string
	heredocLines       []string
	stagedScripts      map[string]string
}

func (s *safetySessionState) clone() *safetySessionState {
	c := *s
	c.buffers = slices.Clone(s.buffers)
	for i := range c.buffers {
		c.buffers[i] = c.buffers[i].clone()
	}
	return &c
}

func (b shellBuffer) clone() shellBuffer {
	b.recentLines = slices.Clone(b.recentLines)
	b.heredocLines = slices.Clone(b.heredocLines)
	b.shellVars = maps.Clone(b.shellVars)
	b.stagedScripts = maps.Clone(b.stagedScripts)
	return b
}

func (b shellBuffer) equal(other shellBuffer) bool {
	return b.currentLine == other.currentLine && b.continuationPrefix == other.continuationPrefix &&
		b.heredocActive == other.heredocActive && b.heredocDelimiter == other.heredocDelimiter &&
		b.heredocTarget == other.heredocTarget && slices.Equal(b.heredocLines, other.heredocLines) &&
		slices.Equal(b.recentLines, other.recentLines) && maps.Equal(b.shellVars, other.shellVars) &&
		maps.Equal(b.stagedScripts, other.stagedScripts)
}

// If the target is unknown, the reset may have reached the terminal or
// another app. Keep both outcomes. Never discard a possible history to fit.
func (s *safetySessionState) resetLine(unknown bool) bool {
	var next []shellBuffer
	if unknown {
		for _, b := range s.buffers {
			if !slices.ContainsFunc(next, b.equal) {
				next = append(next, b)
			}
		}
	}
	for _, b := range s.buffers {
		b.currentLine, b.continuationPrefix = "", ""
		b.heredocActive, b.heredocDelimiter, b.heredocTarget, b.heredocLines = false, "", "", nil
		if slices.ContainsFunc(next, b.equal) {
			continue
		}
		if len(next) >= maxShellBuffers {
			return false
		}
		if unknown {
			b = b.clone()
		}
		next = append(next, b)
	}
	s.buffers = next
	return true
}

// InputGuard is a thread-safe, bounded input guard shared by extmgr and node/cua_gate.
type InputGuard struct {
	mu          sync.Mutex
	sessions    map[string]*safetySessionState
	ttl         time.Duration
	maxSessions int
	now         func() time.Time
}

// NewInputGuard constructs an isolated InputGuard instance with bounded session memory and TTL eviction.
func NewInputGuard() *InputGuard {
	return &InputGuard{
		sessions:    make(map[string]*safetySessionState),
		ttl:         defaultSafetySessionTTL,
		maxSessions: defaultSafetyMaxSessions,
		now:         time.Now,
	}
}

// ResetSession clears accumulated per-session state (or all sessions when sessionID == "").
func (p *InputGuard) ResetSession(sessionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sessionID == "" {
		clear(p.sessions)
		return
	}
	delete(p.sessions, sessionID)
}

// recordClipboard updates the clipboard taint state for sessionID (used by clipboard writes, copies, and tests).
func (p *InputGuard) recordClipboard(sessionID, content, sourceApp, sourceURL string) {
	if sessionID == "" {
		sessionID = "default"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.sessionLocked(sessionID)
	st.clipboard = analyzeClipboardContent(content, sourceApp, sourceURL, p.now())
}

func (p *InputGuard) sessionLocked(sessionID string) *safetySessionState {
	now := p.now()
	if st, ok := p.sessions[sessionID]; ok {
		if now.Sub(st.lastSeen) <= p.ttl {
			st.lastSeen = now
			return st
		}
		delete(p.sessions, sessionID)
	}
	// Evict expired sessions, then oldest if at capacity.
	if len(p.sessions) >= p.maxSessions {
		for k, st := range p.sessions {
			if now.Sub(st.lastSeen) > p.ttl {
				delete(p.sessions, k)
			}
		}
		for len(p.sessions) >= p.maxSessions {
			var oldestKey string
			var oldestTime time.Time
			for k, st := range p.sessions {
				if oldestKey == "" || st.lastSeen.Before(oldestTime) {
					oldestKey, oldestTime = k, st.lastSeen
				}
			}
			if oldestKey == "" {
				break
			}
			delete(p.sessions, oldestKey)
		}
	}
	st := &safetySessionState{lastSeen: now}
	p.sessions[sessionID] = st
	return st
}

func checkConfusableAppSpoof(where string, names ...string) Verdict {
	for _, raw := range names {
		if raw == "" || isASCII(raw) {
			continue
		}
		uni := normalizeUnicodeSecurity(raw)
		if !uni.HasSuspiciousSpoofing() {
			continue
		}
		if Is(raw, raw) || isVaultApp(raw, raw) || isTerminalApp(raw, raw) {
			return Verdict{
				Why: fmt.Sprintf("Refused on %s (input_guard): obfuscated/homoglyph app identifier %q (%s) targeting a protected or sensitive app.",
					where, raw, strings.Join(uni.Anomalies, ",")),
				Rule: "input_guard_confusable_app",
				App:  uni.Skeleton,
			}
		}
	}
	return Verdict{}
}

// Match run_steps window selectors against the checked list. The driver
// prefers app_name matches over list_apps fallback and ranks windows, but
// we must not infer a safe destination from the order of ambiguous matches.
func (l *Look) inputTitle(t target) App {
	title, app := strings.ToLower(t.title), strings.ToLower(t.app)
	inScope := func(w Window) bool { return len(t.pids) == 0 || t.pids[0] == w.PID }
	byName := app != "" && slices.ContainsFunc(l.windows, func(w Window) bool {
		return inScope(w) && strings.Contains(strings.ToLower(w.AppName), app)
	})
	var owner App
	for _, w := range l.windows {
		if !inScope(w) || len(t.wids) != 0 && w.ID != t.wids[0] || !strings.Contains(strings.ToLower(w.Title), title) {
			continue
		}
		var a App
		for _, candidate := range l.apps {
			if candidate.PID == w.PID {
				if a.PID != 0 {
					return App{}
				}
				a = candidate
			}
		}
		if byName {
			if !strings.Contains(strings.ToLower(w.AppName), app) {
				continue
			}
		} else if app != "" && !strings.EqualFold(a.BundleID, app) && !strings.Contains(strings.ToLower(a.Name), app) {
			continue
		}
		if owner.PID != 0 || w.PID <= 0 || w.ID <= 0 {
			return App{}
		}
		if a.Name != "" && w.AppName != "" && !strings.EqualFold(a.Name, w.AppName) {
			return App{}
		}
		if slices.ContainsFunc(l.windows, func(other Window) bool { return other.ID == w.ID && other.PID != w.PID }) {
			return App{}
		}
		if a.Name == "" {
			a.Name = w.AppName
		}
		a.PID = w.PID
		owner = a
	}
	return owner
}

// inputApp uses only metadata already read by Look.Check. An explicit target
// with no known owner stays unresolved, never the frontmost application.
func (l *Look) inputApp(t target) string {
	if l == nil {
		l = &Look{}
	}
	name := func(a App) string {
		if a.Name == "" || isTerminalApp(a.BundleID, "") || isVaultApp(a.BundleID, "") || isExternalSinkApp(a.BundleID) {
			return a.BundleID
		}
		return a.Name
	}
	// A snapshot token has its own owner. Probing a target window would
	// invalidate it. Only a bare row belongs to the supplied window.
	if t.token != "" && (!isBareRow(t.token) || len(t.wids) == 0) {
		return ""
	}
	if len(t.wids) > 1 || len(t.pids) > 1 {
		return ""
	}
	if t.title != "" {
		return name(l.inputTitle(t))
	}
	if len(t.wids) == 1 {
		for _, w := range l.windows {
			if w.ID == t.wids[0] {
				if len(t.pids) > 0 && t.pids[0] != w.PID {
					return ""
				}
				if a, ok := AppOf(l.apps, w.PID); ok {
					return name(a)
				}
				return w.AppName
			}
		}
		return ""
	}
	if len(t.pids) == 1 {
		if a, ok := AppOf(l.apps, t.pids[0]); ok {
			return name(a)
		}
		for _, w := range l.windows {
			if w.PID == t.pids[0] {
				return w.AppName
			}
		}
		return ""
	}
	if t.app != "" {
		for _, a := range l.apps {
			if strings.EqualFold(a.Name, t.app) || strings.EqualFold(a.BundleID, t.app) {
				return name(a)
			}
		}
		return t.app
	}
	for _, a := range l.apps {
		if a.Active {
			return name(a)
		}
	}
	return ""
}

// CheckCall synchronously inspects a Cua Driver / computer_run call through all InputGuard engines
// (Unicode confusable/BiDi/Tag defense, cross-step split-command buffer, clipboard taint & credential exfiltration,
// and protected/vault app obfuscation defense) and commits session state when allowed. On block, session state is
// NOT mutated so blocked inputs never corrupt real terminal buffer tracking.
func (p *InputGuard) CheckCall(where, sessionID, tool string, args json.RawMessage, look *Look) Verdict {
	return p.checkCall(where, sessionID, tool, args, look, true)
}

// CheckCallDryRun runs the same synchronous InputGuard checks without committing per-session buffer mutations
// (for pre-approval screening so declined approval cards never pollute session state).
func (p *InputGuard) CheckCallDryRun(where, sessionID, tool string, args json.RawMessage, look *Look) Verdict {
	return p.checkCall(where, sessionID, tool, args, look, false)
}

func (p *InputGuard) checkCall(where, sessionID, tool string, args json.RawMessage, look *Look, commit bool) Verdict {
	if !Acts(tool) {
		return Verdict{}
	}
	if sessionID == "" {
		commit = false
	}

	var top map[string]json.RawMessage
	if len(args) > 0 {
		_ = json.Unmarshal(args, &top)
	}

	// 1. Check top-level app identifiers for Unicode spoofing against protected/vault/terminal apps.
	topApp := rawStringField(top, "app")
	if v := checkConfusableAppSpoof(where, topApp, rawStringField(top, "name"), rawStringField(top, "bundle_id"), rawStringField(top, "window")); v.Why != "" {
		return v
	}

	// 2. Script inspection (`run_script` / `js`).
	if tool == "run_script" || tool == "js" {
		script := rawExactStringField(top, "script")
		if script == "" {
			script = rawExactStringField(top, "code")
		}
		return checkScript(where, script)
	}

	// Reuse the protected-window check's targeting and focus inheritance.
	var actions []target
	if tool == "run_steps" {
		actions = actionTargets(args, func(tool string, raw json.RawMessage) target {
			t := targetOf(tool, raw)
			// The input model also follows named focus changes. They must never
			// establish a trusted window for the protected-app gate.
			if tool == "bring_to_front" && t.named && !t.placed() {
				var fields map[string]json.RawMessage
				_ = json.Unmarshal(raw, &fields)
				t.app = rawStringField(fields, "name")
				if t.app == "" {
					t.app = rawStringField(fields, "bundle_id")
				}
			}
			return t
		})
	} else {
		actions = []target{targetOf(tool, args)}
	}
	for i := range actions {
		a := &actions[i]
		if tool == "run_steps" {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(a.raw, &fields)
			if v := checkConfusableAppSpoof(where, rawStringField(fields, "app"), rawStringField(fields, "name"), rawStringField(fields, "bundle_id"), rawStringField(fields, "window")); v.Why != "" {
				return v
			}
		}
		a.app = look.inputApp(*a)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	tentative := &safetySessionState{}
	if orig := p.sessions[sessionID]; orig != nil && p.now().Sub(orig.lastSeen) <= p.ttl {
		tentative = orig.clone()
	}

	for _, act := range actions {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(act.raw, &fields)

		switch act.tool {
		case "type_text", "type", "set_value":
			// Coexist cleanly with approved secret-fill steps (`{"secret": "op://..."}`).
			if _, hasSecretRef := fields["secret"]; hasSecretRef && fields["text"] == nil && fields["value"] == nil {
				continue
			}
			text := rawExactStringField(fields, "text")
			if text == "" && act.tool == "set_value" {
				text = rawExactStringField(fields, "value")
			}
			if text == "" {
				continue
			}
			if v := checkTypedTextLocked(where, tentative, act.app, text); v.Why != "" {
				return v
			}

		case "press_key":
			key := rawExactStringField(fields, "key")
			if key == "" {
				continue
			}
			buffer := tentative
			if act.app != "" && !isTerminalApp("", act.app) {
				buffer = &safetySessionState{}
			}
			cands := updateShellBufferKey(buffer, key)
			if ruleID, _ := matchShellBlock(cands); ruleID != "" {
				return Verdict{
					Why:  fmt.Sprintf("Refused on %s (input_guard/%s): cross-step input assembled a blocked high-risk command.", where, ruleID),
					Rule: "input_guard_" + ruleID,
					App:  act.app,
				}
			}

		case "hotkey":
			var keys []string
			if rawKeys, ok := fields["keys"]; ok {
				_ = json.Unmarshal(rawKeys, &keys)
			}
			if len(keys) == 0 {
				if ks := rawStringField(fields, "key"); ks != "" {
					keys = strings.Split(ks, "+")
				}
			}
			if isLineResetHotkey(keys) && (act.app == "" || isTerminalApp("", act.app)) {
				if !tentative.resetLine(act.app == "") {
					return Verdict{
						Why:  fmt.Sprintf("Refused on %s: too many possible input histories. Specify the target window before clearing the line.", where),
						Rule: "input_guard_ambiguous_reset",
					}
				}
			}
			if isCopyHotkey(keys) {
				if clip := rawExactStringField(fields, "clipboard_text"); clip != "" {
					tentative.clipboard = analyzeClipboardContent(clip, act.app, rawStringField(fields, "url"), p.now())
				} else if isVaultApp("", act.app) {
					tentative.clipboard = clipboardTaintState{
						observed:        true,
						taintSource:     "sensitive_local",
						sourceApp:       act.app,
						isSensitive:     true,
						sensitivityKind: "vault_clipboard",
						updatedAt:       p.now(),
					}
				}
			}
			if isPasteHotkey(keys) {
				if v := checkPasteTaint(where, tentative, act.app, rawExactStringField(fields, "clipboard_text"), p.now()); v.Why != "" {
					return v
				}
			}

		case "paste":
			if v := checkPasteTaint(where, tentative, act.app, rawExactStringField(fields, "clipboard_text"), p.now()); v.Why != "" {
				return v
			}

		case "clipboard_write":
			clip := rawExactStringField(fields, "text")
			if clip == "" {
				clip = rawExactStringField(fields, "value")
			}
			if clip != "" {
				uni := normalizeUnicodeSecurity(clip)
				if uni.HasBiDiOverride || uni.HasTagSmuggling {
					return Verdict{
						Why:  fmt.Sprintf("Refused on %s (input_guard): clipboard payload contains suspicious Unicode control/tag smuggling (%s).", where, strings.Join(uni.Anomalies, ",")),
						Rule: "input_guard_unicode_smuggling",
						App:  act.app,
					}
				}
				tentative.clipboard = analyzeClipboardContent(clip, act.app, rawStringField(fields, "url"), p.now())
			}
		}
	}

	// Commit tentative state only after every action in the call passed (and when not dry-run).
	if commit {
		orig := p.sessionLocked(sessionID)
		tentative.lastSeen = orig.lastSeen
		*orig = *tentative
	}
	return Verdict{}
}

func checkScript(where, script string) Verdict {
	if script == "" {
		return Verdict{}
	}
	uni := normalizeUnicodeSecurity(script)
	if uni.HasBiDiOverride || uni.HasTagSmuggling {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard): script contains suspicious Unicode control or tag smuggling (%s).", where, strings.Join(uni.Anomalies, ",")),
			Rule: "input_guard_unicode_smuggling",
		}
	}
	// Check raw private keys embedded directly in script text.
	if kind := detectSecretKind(uni.Cleaned); kind == "secret_private_key" {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard/%s): script embeds raw private key material.", where, kind),
			Rule: "input_guard_" + kind,
		}
	}
	// Check string literals passed to getApp/launch for confusable vault/protected app spoofing.
	for _, m := range getAppLiteral.FindAllStringSubmatch(script, -1) {
		if v := checkConfusableAppSpoof(where, m[1]+m[2]); v.Why != "" {
			return v
		}
	}
	for _, m := range launchLiteral.FindAllStringSubmatch(script, -1) {
		if v := checkConfusableAppSpoof(where, m[1]+m[2]); v.Why != "" {
			return v
		}
	}
	// Check dangerous shell commands smuggled inside script strings or hidden tags.
	cands := []string{uni.Cleaned}
	if uni.Skeleton != uni.Cleaned {
		cands = append(cands, uni.Skeleton)
	}
	if uni.HiddenTagText != "" {
		cands = append(cands, uni.HiddenTagText)
	}
	if ruleID, _ := matchShellBlock(cands); ruleID != "" {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard/%s): script contains a blocked high-risk destructive or credential-exfiltration command.", where, ruleID),
			Rule: "input_guard_" + ruleID,
		}
	}
	return Verdict{}
}

// Check each HTTP authority before folding confusables. A path, query,
// fragment, user name or surrounding text is not part of the hostname.
func spoofedHost(text string) bool {
	for _, raw := range rxHTTPURL.FindAllString(text, -1) {
		scheme, rest, _ := strings.Cut(raw, "://")
		rest = strings.TrimLeft(rest, `/\`)
		if i := strings.IndexAny(rest, `/\?#`); i >= 0 {
			rest = rest[:i]
		}
		if i := strings.LastIndexByte(rest, '@'); i >= 0 {
			rest = rest[i+1:]
		}
		// Browsers also end HTTP(S) authority at a backslash. Even an
		// invalid port or escape must not hide a lookalike hostname.
		var hostname string
		if u, err := url.Parse(scheme + "://" + rest); err == nil {
			hostname = u.Hostname()
		} else {
			hostname, _, _ = strings.Cut(rest, ":")
			if decoded, err := url.PathUnescape(hostname); err == nil {
				hostname = decoded
			} else {
				// Keep the raw check and decode intact runs once, even
				// when a different escape in this hostname is malformed.
				if raw := normalizeUnicodeSecurity(hostname); raw.HasMixedScript || raw.ConfusableCount > 0 {
					return true
				}
				hostname = rxHostHex.ReplaceAllStringFunc(hostname, func(run string) string {
					decoded, _ := url.PathUnescape(run)
					return decoded
				})
			}
		}
		host := normalizeUnicodeSecurity(hostname)
		if host.HasMixedScript || host.ConfusableCount > 0 {
			return true
		}
	}
	return false
}

func checkTypedTextLocked(where string, st *safetySessionState, app, text string) Verdict {
	uni := normalizeUnicodeSecurity(text)

	// 1. Direct BiDi override or Unicode Tag smuggling in typed input.
	if uni.HasBiDiOverride || uni.HasTagSmuggling {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard): input contains suspicious Unicode control or invisible tag smuggling (%s).", where, strings.Join(uni.Anomalies, ",")),
			Rule: "input_guard_unicode_smuggling",
			App:  app,
		}
	}

	// 2. Raw secret / private key exfiltration defense (coexists cleanly with op:// references).
	secKind := detectSecretKind(uni.Cleaned)
	if secKind == "" && uni.Skeleton != uni.Cleaned {
		secKind = detectSecretKind(uni.Skeleton)
	}
	if secKind != "" {
		hasURL := strings.Contains(uni.Skeleton, "://") && rxHTTPURL.MatchString(uni.Skeleton)
		if secKind == "secret_private_key" || hasURL || isExternalSinkApp(app) || app == "" {
			return Verdict{
				Why:  fmt.Sprintf("Refused on %s (input_guard/%s): blocked raw credential or private key in typed input; use approved secret references (op://...) instead.", where, secKind),
				Rule: "input_guard_" + secKind,
				App:  app,
			}
		}
	}

	// 3. Homoglyph-spoofed URL defense (e.g. Cyrillic/Greek letters masquerading in https://... URLs).
	if strings.Contains(uni.Cleaned, "://") && spoofedHost(uni.Cleaned) {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard): blocked homoglyph-spoofed URL host.", where),
			Rule: "input_guard_homoglyph_url",
			App:  app,
		}
	}

	// Only retain fragments for terminals and unresolved targets. Check other text
	// in isolation so unrelated documents cannot affect a later terminal call.
	if app != "" && !isTerminalApp("", app) {
		st = &safetySessionState{}
	}
	cands := updateShellBufferText(st, uni.Skeleton)
	if !slices.Contains(cands, uni.Cleaned) {
		cands = append([]string{uni.Cleaned}, cands...)
	}
	if uni.Skeleton != uni.Cleaned && !slices.Contains(cands, uni.Skeleton) {
		cands = append([]string{uni.Skeleton}, cands...)
	}
	if uni.HiddenTagText != "" {
		cands = append(cands, uni.HiddenTagText)
	}
	if ruleID, _ := matchShellBlock(cands); ruleID != "" {
		return Verdict{
			Why:  fmt.Sprintf("Refused on %s (input_guard/%s): blocked high-risk destructive or credential-exfiltration command.", where, ruleID),
			Rule: "input_guard_" + ruleID,
			App:  app,
		}
	}
	return Verdict{}
}

// CheckDriverCall checks one direct driver call on the local Mac. Only a named
// session carries input history from one hook invocation to the next.
func (g *InputGuard) CheckDriverCall(tool string, args json.RawMessage, read Read) string {
	if !Acts(tool) {
		return ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(args, &object) != nil || object == nil {
		return "Refused: Persona could not read this cua-driver call's arguments to check them. Give them as one JSON " +
			"object after the tool's name, or use the Cua Driver MCP tools."
	}
	look := NewLook(read, nil)
	if v := look.Check("this Mac", tool, args); v.Why != "" {
		return v.Why
	}
	var session string
	if raw, ok := object["session"]; ok {
		if err := json.Unmarshal(raw, &session); err != nil {
			return "Refused: expected a string session name."
		}
	}
	look.Apps() // Also load the active app when list_windows was empty.
	return g.CheckCall("this Mac", strings.TrimSpace(session), tool, args, look).Why
}
