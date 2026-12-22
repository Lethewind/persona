package agy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ParseModelList reads the same tab-separated catalog as the Antigravity companion, retaining the first row per ID.
// Effort suffixes identify variants of the same model and advertise the levels present in the catalog.
func ParseModelList(r io.Reader) ([]proto.AgentModel, error) {
	models, _, err := ParseModelListWithWindows(r, nil)
	return models, err
}

// ParseModelListWithWindows parses `agy models` rows and also extracts any explicit context window token counts
// declared in extra tab-separated columns without guessing when omitted.
func ParseModelListWithWindows(r io.Reader, parseWindow func(string) int) ([]proto.AgentModel, map[string]int, error) {
	models, windows, _, err := parseModelListWithWindows(r, parseWindow, false)
	return models, windows, err
}

func parseModelListWithWindows(r io.Reader, parseWindow func(string) int, requireFrame bool) ([]proto.AgentModel, map[string]int, bool, error) {
	var models []proto.AgentModel
	seen := map[string]bool{}
	var windows map[string]int
	sawFrame := !requireFrame
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if idx := strings.LastIndexByte(line, 0x1e); idx >= 0 {
			models, seen, windows = nil, map[string]bool{}, nil
			sawFrame = true
			line = line[idx+1:]
		} else if !sawFrame {
			continue
		}
		id, rest, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || id == "" || strings.IndexFunc(id, unicode.IsSpace) >= 0 || seen[id] {
			continue
		}
		name, extra, hasExtra := strings.Cut(strings.TrimLeft(rest, "\t"), "\t")
		if name == "" {
			name = id
		}
		seen[id] = true
		models = append(models, proto.AgentModel{ID: id, Name: name})
		if hasExtra && parseWindow != nil {
			for col := range strings.SplitSeq(extra, "\t") {
				if w := parseWindow(col); w > 0 {
					if windows == nil {
						windows = map[string]int{}
					}
					windows[strings.ToLower(id)] = w
					models[len(models)-1].ContextWindow = w
					break
				}
			}
		}
	}
	groups := proto.CatalogVariantGroups(models)
	for i := range models {
		model := &models[i]
		if proto.IsOrchestratorModelID(model.ID) {
			model.Orchestrator = inferOrchestratorSpec(model.ID, seen)
			continue
		}
		base := proto.TrimModelWindow(model.ID)
		if prefix, level, ok := proto.SplitModelEffortSuffix(base); ok && len(groups[strings.ToLower(prefix)]) > 1 {
			model.DefaultEffort, base = level, prefix
		}
		// A lone suffix is part of the name. It cannot establish a fixed
		// effort for the row merely by appearing in its own catalog.
		variants := groups[strings.ToLower(base)]
		for _, level := range proto.EffortLevels {
			if variants[level] != "" {
				model.Efforts = append(model.Efforts, level)
			}
		}
	}
	return models, windows, sawFrame, scanner.Err()
}

func inferOrchestratorSpec(id string, seen map[string]bool) *proto.OrchestratorSpec {
	trimmed := strings.TrimSpace(id)
	if !proto.IsOrchestratorModelID(trimmed) {
		return nil
	}
	seenLower := make(map[string]string, len(seen))
	for k := range seen {
		seenLower[strings.ToLower(k)] = k
	}
	variant := "carbon"
	if rest, ok := strings.CutPrefix(strings.ToLower(trimmed), "gemini-pro-orchestrator-"); ok && rest != "" {
		variant = rest
	} else if rest, ok := strings.CutPrefix(strings.ToLower(trimmed), "gemini-orchestrator-"); ok && rest != "" {
		variant = rest
	}
	planner := pickOrchestratorVariant("gemini-4-"+variant, seenLower)
	executor := pickOrchestratorVariant("gemini-4-hydrogen", seenLower)
	if planner == "" && executor == "" {
		return nil
	}
	return &proto.OrchestratorSpec{
		DefaultPlanner:  planner,
		DefaultExecutor: executor,
	}
}

func pickOrchestratorVariant(prefix string, seenLower map[string]string) string {
	if prefix == "" {
		return ""
	}
	if exact, ok := seenLower[strings.ToLower(prefix+"-high")]; ok {
		return exact
	}
	for _, level := range []string{"max", "xhigh", "high", "medium", "low"} {
		if exact, ok := seenLower[strings.ToLower(prefix+"-"+level)]; ok {
			return exact
		}
	}
	return seenLower[strings.ToLower(prefix)]
}

// NormalizePaneModels aligns companion-returned model rows with Go pane variant semantics:
// when the JS mapper synthesized single-effort pinning solely from a lone effort suffix (e.g.
// solo-max -> Efforts:["max"], DefaultEffort:"max") without sibling variants, strip that synthetic
// pinning while preserving genuinely advertised multi-effort metadata (TestAgyPaneModelEffortParity).
func NormalizePaneModels(models []proto.AgentModel) []proto.AgentModel {
	if len(models) == 0 {
		return models
	}
	out := slices.Clone(models)
	groups := proto.CatalogVariantGroups(out)
	for i := range out {
		m := &out[i]
		if proto.IsOrchestratorModelID(m.ID) {
			continue
		}
		base := proto.TrimModelWindow(m.ID)
		if prefix, level, ok := proto.SplitModelEffortSuffix(base); ok && len(groups[strings.ToLower(prefix)]) <= 1 {
			syntheticSingle := len(m.Efforts) == 1 && m.Efforts[0] == level && (m.DefaultEffort == "" || m.DefaultEffort == level)
			syntheticDefaultOnly := len(m.Efforts) == 0 && m.DefaultEffort == level
			if syntheticSingle || syntheticDefaultOnly {
				m.Efforts = nil
				m.DefaultEffort = ""
			}
		}
	}
	return out
}

// ModelWindowsOf extracts positive context window sizes keyed by lower-cased model ID.
func ModelWindowsOf(models []proto.AgentModel) map[string]int {
	var windows map[string]int
	for _, m := range models {
		if m.ContextWindow > 0 {
			if windows == nil {
				windows = map[string]int{}
			}
			windows[strings.ToLower(m.ID)] = m.ContextWindow
		}
	}
	return windows
}

// modelsSignOutRe matches genuine sign-out, auth-required, and invalid-credential errors from
// `agy models` so companion fallback never masks a real sign-out while allowing non-auth
// transient/eligibility failures (and model rows containing "401") to pass cleanly.
var modelsSignOutRe = lazyre.New(
	`(?i)(?:\b(?:signed[ -]?out|logged[ -]?out|not (?:signed|logged)[ -]?in|` +
		`(?:log|sign)[ -]?in[ -]?required|please (?:sign|log)[ -]?in|must (?:sign|log)[ -]?in|` +
		`run\s+agy\b[^;\n]{0,60}\b(?:sign|log)[ -]?in|` +
		`(?:log|sign)[ -]?in\s+(?:expired|revoked|failed|again|first|before|needed|to\s+(?:continue|authenticate|access|use))|` +
		`auth(?:entication)?[ _-](?:required|failed|expired|revoked|invalid|error)|` +
		`unauthenticated|invalid_grant|re-?authenticat\w*|agy_not_logged_in|` +
		`(?:http|status|code|error)\s*["']?\s*[:=]?\s*401\b|\b401\s*:?\s+(?:unauthorized|unauthenticated)|` +
		`(?:refresh[ _-]?token|access[ _-]?token|oauth[ _-]?token|id[ _-]?token|token|credentials?|session|oauth|auth(?:entication)?|account|sign[ -]?in|log[ -]?in)\b[^;\n]{0,80}\b(?:expired|revoked|invalid)|` +
		`(?:expired|revoked|invalid)\b[^;\n]{0,80}\b(?:refresh[ _-]?token|access[ _-]?token|oauth[ _-]?token|id[ _-]?token|token|credentials?|session|oauth|auth(?:entication)?|account|sign[ -]?in|log[ -]?in))\b|` +
		`^\s*401\s*$|flowName=GlifWebSignIn|/auth_success_gemini\b)`,
)

var modelsSignInTimeoutRe = lazyre.New(`(?i)\b(?:agy_)?signin_timeout\b`)

// pathAccountOverrideRe detects shell/PowerShell/batch scripts named `agy` that override account,
// profile, credential, storage, home, data-dir, or provider configuration instead of transparently
// forwarding to native `agy`.
var pathAccountOverrideRe = lazyre.New(
	`(?i)(?:(?:^|[\s;|&(])(?:export\s+|set\s+|env\s+(?:\S+\s+)*)?["']?(?:\$env:)?` +
		`(?:AGY_ACCOUNT|AGY_CLI_FORCE_FILE_TOKEN_STORAGE|ANTIGRAVITY_CLI_CONFIG_DIR|ANTIGRAVITY_GEMINI_DIR|ANTIGRAVITY_APP_DATA_DIR|GEMINI_API_KEY|GOOGLE_API_KEY|GOOGLE_APPLICATION_CREDENTIALS|GOOGLE_GEMINI_BASE_URL|PERSONA_AGY_MODEL_PROVIDER|PERSONA_AGY_PROFILE|HOME|USERPROFILE|XDG_CONFIG_HOME|XDG_DATA_HOME)\s*=|` +
		`(?:^|[\s"'=])--(?:remote-agent|profile|settings|gemini[_-]dir|app[_-]data[_-]dir|cli[_-]dir[_-]name)(?:=|\s|["']|$))`,
)

// shellRCAccountOverrideRe detects interactive shell or PowerShell startup files exporting AGY-specific
// account, config-directory, home, provider, or token-storage overrides that diverge from the built-in companion.
var shellRCAccountOverrideRe = lazyre.New(
	`(?i)(?:^|[\s;|&(])(?:export\s+|set\s+|env\s+(?:\S+\s+)*)?["']?(?:\$env:)?` +
		`(?:AGY_ACCOUNT|AGY_CLI_FORCE_FILE_TOKEN_STORAGE|ANTIGRAVITY_CLI_CONFIG_DIR|ANTIGRAVITY_GEMINI_DIR|ANTIGRAVITY_APP_DATA_DIR|GEMINI_API_KEY|GOOGLE_API_KEY|GOOGLE_APPLICATION_CREDENTIALS|GOOGLE_GEMINI_BASE_URL|PERSONA_AGY_MODEL_PROVIDER|PERSONA_AGY_PROFILE|HOME|USERPROFILE)\s*=`,
)

var shellRCSourceRe = lazyre.New(`(?:^|[;&|]\s*)(?:source|\.)\s+(?:"([^"]+)"|'([^']+)'|([^\s;&|#]+))`)

type modelsSignOutError struct{ err error }

func (e modelsSignOutError) Error() string { return e.err.Error() }
func (e modelsSignOutError) Unwrap() error { return e.err }

type modelsTimeoutError struct{ err error }

func (e modelsTimeoutError) Error() string { return e.err.Error() }
func (e modelsTimeoutError) Unwrap() error { return e.err }

type modelsPreFrameError struct{ err error }

func (e modelsPreFrameError) Error() string { return e.err.Error() }
func (e modelsPreFrameError) Unwrap() error { return e.err }

type modelsNonNativeError struct{ err error }

func (e modelsNonNativeError) Error() string { return e.err.Error() }
func (e modelsNonNativeError) Unwrap() error { return e.err }

// WrapModelsNonNativeError marks an error from a CLI run that started outside native AGY scope
// so companion fallback cannot trigger even if the wrapper disappears while the CLI was executing.
func WrapModelsNonNativeError(err error) error {
	if err == nil {
		return nil
	}
	return modelsNonNativeError{err: err}
}

// WrapModelsSignOutError tags err as a genuine sign-out/auth failure while keeping Error() and Unwrap() intact.
func WrapModelsSignOutError(err error) error {
	if err == nil {
		return nil
	}
	var existing modelsSignOutError
	if errors.As(err, &existing) {
		return err
	}
	return modelsSignOutError{err: err}
}

// WrapModelsTimeoutError tags err as a sign-in timeout failure (blocks fallback without latching sign-out).
func WrapModelsTimeoutError(err error) error {
	if err == nil {
		return nil
	}
	var existing modelsTimeoutError
	if errors.As(err, &existing) {
		return err
	}
	return modelsTimeoutError{err: err}
}

func normalizeModelsDiag(s string) string {
	return strings.Join(strings.Fields(textfmt.StripTerminalEscapes(s)), " ")
}

// TextIndicatesModelsSignOut reports whether a sanitized or raw CLI diagnostic indicates genuine sign-out or auth failure.
func TextIndicatesModelsSignOut(text string) bool {
	norm := normalizeModelsDiag(text)
	if norm == "" {
		return false
	}
	if modelsSignOutRe.MatchString(norm) {
		return true
	}
	kind, _ := proto.CLIErrorKind(norm)
	return kind == proto.CLIErrorSignedOut
}

// TextIndicatesModelsSignInTimeout reports whether text indicates an agy sign-in timeout diagnostic.
func TextIndicatesModelsSignInTimeout(text string) bool {
	norm := normalizeModelsDiag(text)
	return norm != "" && modelsSignInTimeoutRe.MatchString(norm)
}

// IsModelsSignOutError reports whether err represents a genuine sign-out/auth error (excluding pure timeouts and pre-frame shell errors).
func IsModelsSignOutError(err error) bool {
	if err == nil {
		return false
	}
	var signOut modelsSignOutError
	if errors.As(err, &signOut) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var preFrame modelsPreFrameError
	if errors.As(err, &preFrame) {
		return false
	}
	var timeout modelsTimeoutError
	if errors.As(err, &timeout) {
		return false
	}
	return TextIndicatesModelsSignOut(err.Error())
}

// IsModelsNoFallbackError reports whether err must block companion fallback (genuine sign-out, auth failure, pre-frame shell abort, or timeout/cancel).
func IsModelsNoFallbackError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var signOut modelsSignOutError
	if errors.As(err, &signOut) {
		return true
	}
	var preFrame modelsPreFrameError
	if errors.As(err, &preFrame) {
		return true
	}
	var nonNative modelsNonNativeError
	if errors.As(err, &nonNative) {
		return true
	}
	var timeout modelsTimeoutError
	if errors.As(err, &timeout) {
		return true
	}
	return TextIndicatesModelsSignOut(err.Error()) || TextIndicatesModelsSignInTimeout(err.Error())
}

// ModelsAuthScanner inspects streaming CLI output independently of tail-buffer truncation so early
// auth/sign-out lines cannot be lost past an 8 KiB tail cap or 200-rune error summary. When framed
// with ASCII 0x1e (Record Separator), all bytes prior to 0x1e are ignored so unrelated login-shell
// startup output cannot trigger false AGY sign-out classification. Overlong lines split across read
// boundaries substitute a fixed safe diagnostic rather than copying incomplete JSON/token fragments.
type ModelsAuthScanner struct {
	mu           sync.Mutex
	filter       func(string) string
	sanitize     func(...string) string
	requireFrame bool
	sawFrame     bool
	lineOverflow bool
	overflow     bool
	curLineBytes int
	pending      []byte
	signOut      bool
	timeout      bool
	summary      string
}

// NewModelsAuthScanner builds a streaming scanner with optional startup-noise filter and secret-redacting sanitizer.
func NewModelsAuthScanner(filter func(string) string, sanitize func(...string) string) *ModelsAuthScanner {
	return &ModelsAuthScanner{filter: filter, sanitize: sanitize, sawFrame: true}
}

// NewFramedModelsAuthScanner builds a streaming scanner that ignores all bytes until an ASCII 0x1e frame marker arrives.
func NewFramedModelsAuthScanner(filter func(string) string, sanitize func(...string) string) *ModelsAuthScanner {
	return &ModelsAuthScanner{filter: filter, sanitize: sanitize, requireFrame: true}
}

const (
	maxScannerLineBytes    = 4096
	scannerOverlapBytes    = 512
	maxScannerSummaryRunes = 200
)

func (s *ModelsAuthScanner) Write(p []byte) (int, error) {
	total := len(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	if total == 0 {
		return 0, nil
	}
	if idx := bytes.LastIndexByte(p, 0x1e); idx >= 0 {
		// Frame marker emitted right before `agy models`: drop any shell-startup state seen before it.
		s.sawFrame = true
		s.lineOverflow = false
		s.overflow = false
		s.curLineBytes = 0
		s.pending = s.pending[:0]
		s.signOut = false
		s.timeout = false
		s.summary = ""
		p = p[idx+1:]
	} else if s.requireFrame && !s.sawFrame {
		return total, nil
	}
	if len(p) == 0 {
		return total, nil
	}
	for len(p) > 0 {
		if s.signOut {
			idx := bytes.IndexAny(p, "\r\n")
			if idx < 0 {
				s.curLineBytes += len(p)
				if s.curLineBytes >= maxScannerLineBytes {
					s.overflow = true
				}
				break
			}
			if s.curLineBytes+idx >= maxScannerLineBytes {
				s.overflow = true
			}
			s.curLineBytes = 0
			p = p[idx+1:]
			continue
		}
		idx := bytes.IndexAny(p, "\r\n")
		if idx < 0 {
			s.pending = append(s.pending, p...)
			s.curLineBytes += len(p)
			if len(s.pending) >= maxScannerLineBytes {
				s.lineOverflow = true
				s.overflow = true
				s.scanLineLocked(string(s.pending), true)
				if len(s.pending) > scannerOverlapBytes {
					s.pending = append(s.pending[:0], s.pending[len(s.pending)-scannerOverlapBytes:]...)
				}
			}
			break
		}
		s.pending = append(s.pending, p[:idx]...)
		partial := s.lineOverflow || len(s.pending) >= maxScannerLineBytes
		if partial {
			s.overflow = true
		}
		s.scanLineLocked(string(s.pending), partial)
		s.pending = s.pending[:0]
		s.lineOverflow = false
		s.curLineBytes = 0
		p = p[idx+1:]
	}
	return total, nil
}

// Flush scans any trailing partial line without a newline terminator.
func (s *ModelsAuthScanner) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requireFrame && !s.sawFrame {
		s.pending = s.pending[:0]
		return
	}
	if !s.signOut && len(s.pending) > 0 {
		s.scanLineLocked(string(s.pending), s.lineOverflow || len(s.pending) >= maxScannerLineBytes)
		s.pending = s.pending[:0]
		s.lineOverflow = false
	}
}

// SawFrame reports whether a 0x1e frame marker was observed (always true for unframed scanners).
func (s *ModelsAuthScanner) SawFrame() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sawFrame
}

// HasOverflow reports whether any scanned line hit or exceeded maxScannerLineBytes after the frame marker.
func (s *ModelsAuthScanner) HasOverflow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overflow
}

func (s *ModelsAuthScanner) formatSummaryLocked(norm string) string {
	if s.sanitize != nil {
		return s.sanitize(norm)
	}
	return clipRunes(norm, maxScannerSummaryRunes)
}

func (s *ModelsAuthScanner) scanLineLocked(line string, partial bool) {
	if s.signOut {
		return
	}
	if s.filter != nil {
		line = s.filter(line)
	}
	norm := normalizeModelsDiag(line)
	if norm == "" {
		return
	}
	if TextIndicatesModelsSignOut(norm) {
		s.signOut = true
		if partial {
			s.summary = "authentication required"
		} else {
			s.summary = s.formatSummaryLocked(norm)
		}
		return
	}
	if !s.timeout && TextIndicatesModelsSignInTimeout(norm) {
		s.timeout = true
		if s.summary == "" {
			if partial {
				s.summary = "sign-in timed out"
			} else {
				s.summary = s.formatSummaryLocked(norm)
			}
		}
	}
}

// DetectedSignOut reports whether any scanned line matched genuine sign-out/auth failure evidence.
func (s *ModelsAuthScanner) DetectedSignOut() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signOut
}

// DetectedTimeout reports whether any scanned line matched a sign-in timeout diagnostic.
func (s *ModelsAuthScanner) DetectedTimeout() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timeout
}

// Summary returns the first matched normalized diagnostic line (bounded to 200 runes).
func (s *ModelsAuthScanner) Summary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summary
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// NativeSignOutLatch tracks genuine sign-out observations per native Antigravity data root and
// credential stamp so a subsequent non-auth CLI failure (e.g. EOF) cannot unmask companion fallback
// until authoritative CLI discovery succeeds or the account credentials change.
type NativeSignOutLatch struct {
	mu     sync.Mutex
	byRoot map[string]string
}

func latchKey(dataRoot string) string {
	return filepath.Clean(strings.TrimSpace(dataRoot))
}

// MarkSignedOut latches sign-out for dataRoot at the observed credential stamp.
// An unauthenticated observation (e.g. "none" or malformed token) never overwrites a previously latched
// account stamp, and latches as "<unknown>" if unlatched so restoring the prior account cannot clear it.
func (l *NativeSignOutLatch) MarkSignedOut(dataRoot, stamp string, authenticated bool) {
	key := latchKey(dataRoot)
	if key == "" || key == "." {
		return
	}
	l.mu.Lock()
	if l.byRoot == nil {
		l.byRoot = map[string]string{}
	}
	if !authenticated || stamp == "" || stamp == "none" {
		if _, exists := l.byRoot[key]; !exists {
			l.byRoot[key] = "<unknown>"
		}
		l.mu.Unlock()
		return
	}
	l.byRoot[key] = stamp
	l.mu.Unlock()
}

// Clear clears any latched sign-out for dataRoot after authoritative CLI discovery succeeds.
func (l *NativeSignOutLatch) Clear(dataRoot string) {
	key := latchKey(dataRoot)
	if key == "" || key == "." {
		return
	}
	l.mu.Lock()
	delete(l.byRoot, key)
	l.mu.Unlock()
}

// NativeSignInState returns the canonical sign-in stamp for dataRoot aligned with the CLI's effective
// token-storage mode (WithFileSignIn), along with whether that stamp represents a valid authenticated
// account (excluding missing, empty, malformed, unreadable file, and unreadable Keychain date stamps).
func NativeSignInState(dataRoot string, env []string) (stamp string, authenticated bool) {
	root := strings.TrimSpace(dataRoot)
	if root == "" {
		return "", false
	}
	if env == nil {
		env = os.Environ()
	}
	effEnv := WithFileSignIn(env, root)
	tokenPath := filepath.Join(root, LegacyTokenFile)
	mode := FileStorageMode(effEnv)
	fileID, fileValid, fileExists := ReadTokenFileState(tokenPath)
	if mode == "force" {
		if !fileExists {
			return "none", false
		}
		return fileID, fileValid && strings.HasPrefix(fileID, "account:")
	}
	if mode == "auto" && fileExists && !fileValid {
		return fileID, false
	}
	stamp = EffectiveSignInStamp(tokenPath, effEnv)
	return stamp, strings.HasPrefix(stamp, "account:")
}

// IsSignedOut reports whether sign-out is still latched for dataRoot at currentStamp.
// Only a transition to a genuinely authenticated different credential stamp clears the latch;
// credential disappearance ("none"), malformed/empty files, or unreadable files keep sign-out latched.
func (l *NativeSignOutLatch) IsSignedOut(dataRoot, currentStamp string, authenticated bool) bool {
	key := latchKey(dataRoot)
	if key == "" || key == "." {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	latchedStamp, ok := l.byRoot[key]
	if !ok {
		return false
	}
	if latchedStamp != "<unknown>" && authenticated && currentStamp != "" && currentStamp != "none" && latchedStamp != currentStamp {
		delete(l.byRoot, key)
		return false
	}
	return true
}

func isCompiledExecutableHeader(f *os.File, info os.FileInfo, head []byte) bool {
	if len(head) < 4 {
		return false
	}
	if head[0] == 'M' && head[1] == 'Z' {
		if len(head) < 64 {
			return false
		}
		peOff := int64(binary.LittleEndian.Uint32(head[60:64]))
		if peOff < 64 || peOff+4 > info.Size() {
			return false
		}
		var sig [4]byte
		n, err := f.ReadAt(sig[:], peOff)
		return err == nil && n == 4 && sig == [4]byte{'P', 'E', 0, 0}
	}
	if bytes.Equal(head[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return true
	}
	switch binary.BigEndian.Uint32(head[:4]) {
	case 0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca, 0xcafebabf, 0xbfbafeca:
		return true
	}
	return false
}

// PathScriptOverridesAccount inspects an executable at path and reports true when it is unreadable
// or is any non-compiled script (including shebang-free shell scripts) that overrides account,
// profile, credential, storage, home, data-dir, or provider settings. Compiled native binaries and
// transparent transport-only shims return false.
func PathScriptOverridesAccount(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	buf := make([]byte, 64*1024)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	head := buf[:n]
	if isCompiledExecutableHeader(f, info, head) {
		return false
	}
	// Fail closed on non-compiled scripts larger than our full inspection window.
	if info.Size() > int64(len(buf)) {
		return true
	}
	ext := strings.ToLower(filepath.Ext(path))
	for line := range strings.SplitSeq(string(head), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || (ext == ".cmd" || ext == ".bat") && (strings.HasPrefix(trimmed, "::") || strings.HasPrefix(strings.ToLower(trimmed), "rem ")) {
			continue
		}
		if pathAccountOverrideRe.MatchString(line) {
			return true
		}
	}
	return false
}

// ShellRCOverridesAgyAccount reports whether standard interactive shell or PowerShell startup files
// under home (and ZDOTDIR when set) assign AGY-specific account, config-dir, provider, or token-storage overrides.
func ShellRCOverridesAgyAccount(home string) bool {
	zdot := strings.TrimSpace(os.Getenv("ZDOTDIR"))
	h := strings.TrimSpace(home)
	if zdot == "" {
		zdot = h
	}
	var paths []string
	if zdot != "" {
		for _, name := range []string{".zshenv", ".zprofile", ".zshrc", ".zlogin"} {
			paths = append(paths, filepath.Join(zdot, name))
		}
	}
	if h != "" {
		for _, name := range []string{".zshenv", ".zprofile", ".zshrc", ".zlogin", ".bash_profile", ".bash_login", ".profile", ".bashrc"} {
			p := filepath.Join(h, name)
			if !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
		psDir := filepath.Join(h, "Documents", "PowerShell")
		paths = append(paths, filepath.Join(psDir, "Microsoft.PowerShell_profile.ps1"), filepath.Join(psDir, "profile.ps1"))
	}
	bestDepth := map[string]int{}
	var scanFile func(path string, depth int) bool
	scanFile = func(path string, depth int) bool {
		clean := filepath.Clean(path)
		if prev, seen := bestDepth[clean]; seen && prev <= depth {
			return false
		}
		bestDepth[clean] = depth
		f, err := os.Open(clean)
		if err != nil {
			return false
		}
		data, err := io.ReadAll(io.LimitReader(f, 64*1024))
		_ = f.Close()
		if err != nil {
			return false
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if shellRCAccountOverrideRe.MatchString(line) {
				return true
			}
			if depth < 2 {
				for _, m := range shellRCSourceRe.FindAllStringSubmatch(trimmed, -1) {
					target := cmp.Or(m[1], m[2], m[3])
					if resolved := resolveShellRCPath(target, h, zdot, filepath.Dir(clean)); resolved != "" && scanFile(resolved, depth+1) {
						return true
					}
				}
			}
		}
		return false
	}
	for _, p := range paths {
		if scanFile(p, 0) {
			return true
		}
	}
	return false
}

func resolveShellRCPath(raw, home, zdot, baseDir string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(raw, "~/"):
		if home == "" {
			return ""
		}
		raw = filepath.Join(home, raw[2:])
	case strings.Contains(raw, "$HOME") || strings.Contains(raw, "${HOME}"):
		if home == "" {
			return ""
		}
		raw = strings.ReplaceAll(strings.ReplaceAll(raw, "${HOME}", home), "$HOME", home)
	case strings.Contains(raw, "$ZDOTDIR") || strings.Contains(raw, "${ZDOTDIR}"):
		if zdot == "" {
			return ""
		}
		raw = strings.ReplaceAll(strings.ReplaceAll(raw, "${ZDOTDIR}", zdot), "$ZDOTDIR", zdot)
	}
	if strings.ContainsAny(raw, "$`") {
		return ""
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(baseDir, raw)
	}
	return raw
}

func afterFrameMarker(s string) string {
	if idx := strings.LastIndexByte(s, 0x1e); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// DiscoverModels runs an `agy models` command to completion, streaming both stdout and stderr through
// auth/sign-out scanners independently of tail-buffer truncation so early sign-out markers survive
// large outputs, secret redaction applies before clipping, startup output before 0x1e framing is
// isolated (and required when framed is true), and exit-zero auth/timeout banners cannot record partial rows.
func DiscoverModels(
	ctx context.Context,
	cmd *exec.Cmd,
	name string,
	framed bool,
	dropNoise func(string) string,
	errorDetail func(...string) string,
	parseWindow func(string) int,
) ([]proto.AgentModel, map[string]int, error) {
	var stderr, stdoutTail osproc.TailBuffer
	var stderrAuth, stdoutAuth *ModelsAuthScanner
	if framed {
		stderrAuth, stdoutAuth = NewFramedModelsAuthScanner(dropNoise, errorDetail), NewFramedModelsAuthScanner(dropNoise, errorDetail)
	} else {
		stderrAuth, stdoutAuth = NewModelsAuthScanner(dropNoise, errorDetail), NewModelsAuthScanner(dropNoise, errorDetail)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = io.MultiWriter(&stderr, stderrAuth)
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start %s models: %w", name, err)
	}
	stopReading := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stopReading()
	models, windows, sawStdoutFrame, parseErr := parseModelListWithWindows(io.TeeReader(stdout, io.MultiWriter(&stdoutTail, stdoutAuth)), parseWindow, framed)
	if parseErr != nil && ctx.Err() == nil {
		_ = cmd.Cancel()
	}
	waitErr := cmd.Wait()
	stderrAuth.Flush()
	stdoutAuth.Flush()
	signOut := stderrAuth.DetectedSignOut() || stdoutAuth.DetectedSignOut()
	signInTimeout := !signOut && (stderrAuth.DetectedTimeout() || stdoutAuth.DetectedTimeout())
	safeAuthSummary := cmp.Or(stderrAuth.Summary(), stdoutAuth.Summary())
	if ctx.Err() != nil {
		if signOut {
			outErr := fmt.Errorf("%s models: %w", name, ctx.Err())
			if safeAuthSummary != "" {
				outErr = fmt.Errorf("%s models: %w (%s)", name, ctx.Err(), safeAuthSummary)
			}
			return nil, nil, WrapModelsSignOutError(outErr)
		}
		return nil, nil, fmt.Errorf("%s models: %w", name, ctx.Err())
	}
	if err := errors.Join(parseErr, waitErr); err != nil {
		if framed && !stderrAuth.SawFrame() && !stdoutAuth.SawFrame() {
			return nil, nil, modelsPreFrameError{err: fmt.Errorf("%s models failed before command start: %w", name, err)}
		}
		stderrPost := ""
		if (!framed || stderrAuth.SawFrame()) && !stderrAuth.HasOverflow() {
			stderrPost = dropNoise(afterFrameMarker(stderr.String()))
		}
		stdoutPost := ""
		if (!framed || stdoutAuth.SawFrame()) && !stdoutAuth.HasOverflow() {
			stdoutPost = afterFrameMarker(stdoutTail.String())
		}
		detail := errorDetail(stderrPost, stdoutPost)
		if signOut && (stderrAuth.HasOverflow() || stdoutAuth.HasOverflow() || !TextIndicatesModelsSignOut(detail)) {
			detail = cmp.Or(safeAuthSummary, "authentication required")
		} else if signInTimeout && (stderrAuth.HasOverflow() || stdoutAuth.HasOverflow() || !TextIndicatesModelsSignInTimeout(detail)) {
			detail = cmp.Or(safeAuthSummary, "sign-in timed out")
		}
		var outErr error
		if detail != "" {
			outErr = fmt.Errorf("%s models failed: %w (%s)", name, err, detail)
		} else {
			outErr = fmt.Errorf("%s models failed: %w", name, err)
		}
		if signOut {
			return nil, nil, WrapModelsSignOutError(outErr)
		}
		if signInTimeout {
			return nil, nil, WrapModelsTimeoutError(outErr)
		}
		return nil, nil, outErr
	}
	if framed && !sawStdoutFrame {
		return nil, nil, modelsPreFrameError{err: fmt.Errorf("%s model catalog: missing catalog marker", name)}
	}
	if signOut {
		if safeAuthSummary != "" {
			return nil, nil, WrapModelsSignOutError(fmt.Errorf("%s models failed: sign-in required (%s)", name, safeAuthSummary))
		}
		return nil, nil, WrapModelsSignOutError(fmt.Errorf("%s models failed: sign-in required", name))
	}
	if signInTimeout {
		if safeAuthSummary != "" {
			return nil, nil, WrapModelsTimeoutError(fmt.Errorf("%s models failed: sign-in timed out (%s)", name, safeAuthSummary))
		}
		return nil, nil, WrapModelsTimeoutError(fmt.Errorf("%s models failed: sign-in timed out", name))
	}
	if len(models) == 0 {
		return nil, nil, fmt.Errorf("%s models returned no models", name)
	}
	return models, windows, nil
}

// NativeLauncherSnapshotVerified reports whether the in-memory shell launcher discovery snapshot positively
// identifies an unmodified native `agy` row without shell aliases/functions, wrapper scripts, or env overrides.
func NativeLauncherSnapshotVerified(list []proto.Launcher, scripts map[string]string, agyEnvs map[string]map[string]string) bool {
	hasNativeRow, hasOverride := false, false
	for _, l := range list {
		if strings.EqualFold(l.Name, "agy") {
			if l.Name == "agy" && l.Agent == "agy" && l.RuntimeFallback {
				hasNativeRow = true
			} else {
				hasOverride = true
			}
		}
	}
	for k := range scripts {
		if strings.EqualFold(k, "agy") {
			hasOverride = true
		}
	}
	for k, env := range agyEnvs {
		if strings.EqualFold(k, "agy") && len(env) > 0 {
			hasOverride = true
		}
	}
	return hasNativeRow && !hasOverride
}

// NativeLauncherBinaryVerified reports whether the resolved `agy` PATH executables do not override
// account, profile, credential, home, or provider configuration.
func NativeLauncherBinaryVerified(agyBin, lookPathBin string) bool {
	if PathScriptOverridesAccount(agyBin) {
		return false
	}
	if lookPathBin != "" && lookPathBin != agyBin && PathScriptOverridesAccount(lookPathBin) {
		return false
	}
	return true
}

// NativeFallbackCoordinator coalesces concurrent native companion model fallback requests,
// tracks native-account-scoped sign-out state, and sequences fallback publication atomically
// against newer authoritative CLI discoveries. All fields are unexported to respect domain-layer rules.
type NativeFallbackCoordinator struct {
	flight   singleflight.Group
	signOut  NativeSignOutLatch
	commitMu sync.Mutex
	cliGen   map[string]uint64
}

// MarkSignedOut latches sign-out for dataRoot at the observed credential stamp, serialized under commitMu
// so a concurrent sign-out cannot race with fallback validation and publication.
func (c *NativeFallbackCoordinator) MarkSignedOut(dataRoot, stamp string, authenticated bool) {
	c.commitMu.Lock()
	c.signOut.MarkSignedOut(dataRoot, stamp, authenticated)
	c.commitMu.Unlock()
}

// IsSignedOut reports whether sign-out is latched for dataRoot at currentStamp.
func (c *NativeFallbackCoordinator) IsSignedOut(dataRoot, currentStamp string, authenticated bool) bool {
	return c.signOut.IsSignedOut(dataRoot, currentStamp, authenticated)
}

type modelsCLIGenError struct {
	err error
	gen uint64
}

func (e modelsCLIGenError) Error() string { return e.err.Error() }
func (e modelsCLIGenError) Unwrap() error { return e.err }

// WrapModelsCLIGen attaches the CLI success generation observed when a CLI discovery flight began.
func WrapModelsCLIGen(err error, gen uint64) error {
	if err == nil {
		return nil
	}
	return modelsCLIGenError{err: err, gen: gen}
}

// ModelsCLIGen extracts the CLI success generation attached to err, if any.
func ModelsCLIGen(err error) (uint64, bool) {
	var g modelsCLIGenError
	if errors.As(err, &g) {
		return g.gen, true
	}
	return 0, false
}

// NoteCLISuccess atomically advances the CLI generation for dataRoot (and optionally clears the native
// sign-out latch and runs onCommit) under commitMu so an older in-flight fallback cannot overwrite a newer CLI discovery.
func (c *NativeFallbackCoordinator) NoteCLISuccess(dataRoot string, clearSignOut bool, onCommit func()) uint64 {
	key := latchKey(dataRoot)
	c.commitMu.Lock()
	if clearSignOut {
		c.signOut.Clear(dataRoot)
	}
	if key == "" || key == "." {
		if onCommit != nil {
			onCommit()
		}
		c.commitMu.Unlock()
		return 0
	}
	if c.cliGen == nil {
		c.cliGen = map[string]uint64{}
	}
	c.cliGen[key]++
	gen := c.cliGen[key]
	if onCommit != nil {
		onCommit()
	}
	c.commitMu.Unlock()
	return gen
}

// CLISuccessGen returns the current authoritative CLI discovery generation for dataRoot.
func (c *NativeFallbackCoordinator) CLISuccessGen(dataRoot string) uint64 {
	key := latchKey(dataRoot)
	if key == "" || key == "." {
		return 0
	}
	c.commitMu.Lock()
	defer c.commitMu.Unlock()
	return c.cliGen[key]
}

// Fetch coalesces an RPC fallback by key, unblocks promptly on caller cancellation, cleans/normalizes
// returned models, atomically validates expectedCLIGen + postValidate and commits via onCommit under
// commitMu, then invokes onNotify (outside commitMu) once in the singleflight leader.
func (c *NativeFallbackCoordinator) Fetch(
	ctx context.Context,
	key, dataRoot string,
	expectedCLIGen uint64,
	call func(context.Context) (proto.LauncherModels, error),
	clean func([]proto.AgentModel) []proto.AgentModel,
	postValidate func() bool,
	onCommit func(proto.LauncherModels) bool,
	onNotify func(),
) (proto.LauncherModels, bool) {
	errRejected := errors.New("fallback rejected")
	rootKey := latchKey(dataRoot)
	ch := c.flight.DoChan(key, func() (any, error) {
		out, err := call(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		out.Agent = "agy"
		if clean != nil {
			out.Models = clean(out.Models)
		}
		out.Models = NormalizePaneModels(out.Models)
		out.SupportsStartModel = false
		if len(out.Models) == 0 {
			return nil, errRejected
		}
		notify := false
		c.commitMu.Lock()
		if c.cliGen[rootKey] != expectedCLIGen || (postValidate != nil && !postValidate()) {
			c.commitMu.Unlock()
			return nil, errRejected
		}
		if onCommit != nil {
			notify = onCommit(out)
		}
		c.commitMu.Unlock()
		if notify && onNotify != nil {
			onNotify()
		}
		return out, nil
	})
	var res singleflight.Result
	select {
	case res = <-ch:
	case <-ctx.Done():
		return proto.LauncherModels{}, false
	}
	if res.Err != nil {
		return proto.LauncherModels{}, false
	}
	return res.Val.(proto.LauncherModels), true
}
