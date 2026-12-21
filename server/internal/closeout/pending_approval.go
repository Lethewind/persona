package closeout

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// closeoutTail is how much of a transcript's end TurnFileWork reads: a turn longer than this is taken by what its
	// last part did.
	closeoutTail = 2 << 20

	maxPendingApprovalFiles     = 20
	maxPendingApprovalFileBytes = 64 << 10
)

// workTools change files or run commands: a turn that called one did work worth a closeout.
var workTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true, "Bash": true}

// fileWriteTools mutate a named workspace file whose path can be read directly from tool_use.input.
var fileWriteTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// AsksOwner identifies a done closeout with an outstanding owner decision (#14899).
// Delivery holds reach the owner through the delivery pipeline.
func AsksOwner(c proto.Closeout) bool {
	return c.Status == proto.CloseoutDone && c.Unblock == "user" && (c.Waiting != "" || c.Missing != "") &&
		(c.Delivery == "" || c.Delivery == "none")
}

// WaitsOnPerson reports whether the closeout says its turn stopped on a person (the owner or someone else) rather
// than on work of its own still running (#14899).
func WaitsOnPerson(c proto.Closeout) bool {
	switch c.Unblock {
	case "user":
		return c.Status != proto.CloseoutDone || AsksOwner(c)
	case "other":
		return c.Status == proto.CloseoutBlocked || c.Status == proto.CloseoutNotDone
	}
	return false
}

// WorkArtifacts filters artifacts to those carrying a non-empty reference.
func WorkArtifacts(in []proto.WorkArtifact) []proto.WorkArtifact {
	var out []proto.WorkArtifact
	for _, a := range in {
		if strings.TrimSpace(a.Ref) != "" {
			out = append(out, a)
		}
	}
	return out
}

// Disproved reports whether the closeout claims merged or deployed while the hub's check found it is not.
func Disproved(c proto.Closeout) bool {
	k := c.Checked
	return k != nil && (c.Merged == proto.CloseoutYes && k.Merged == proto.CloseoutNo ||
		c.Deployed == proto.CloseoutYes && k.Deployed == proto.CloseoutNo)
}

// TurnWorked reports whether the latest turn in a Claude Code transcript called a tool that changes files or runs
// commands. False when the file cannot be read.
func TurnWorked(path string) bool {
	worked, _ := TurnFileWork(path, "")
	return worked
}

// TurnFileWork inspects the latest turn in a Claude Code transcript (up to closeoutTail bytes) and returns whether
// any work tool ran along with the deduplicated file paths touched by file-editing tools in that turn.
func TurnFileWork(path, cwd string) (worked bool, touchedFiles []string) {
	if path == "" {
		return false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > closeoutTail {
		if _, err := f.Seek(-closeoutTail, io.SeekEnd); err != nil {
			return false, nil
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, closeoutTail))
	if err != nil {
		return false, nil
	}
	seen := map[string]bool{}
	addFile := func(raw string) {
		p := resolveCandidatePath(raw, cwd)
		if p == "" || seen[p] || len(touchedFiles) >= maxPendingApprovalFiles {
			return
		}
		seen[p] = true
		touchedFiles = append(touchedFiles, p)
	}
	lines := bytes.Split(data, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		var l struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			Message     struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if len(lines[i]) == 0 || json.Unmarshal(lines[i], &l) != nil || l.IsSidechain || l.IsMeta {
			continue // a cut first line, a subagent's line or the CLI's own note
		}
		var blocks []struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		switch l.Type {
		case "assistant":
			if json.Unmarshal(l.Message.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				if workTools[b.Name] {
					worked = true
				}
				if fileWriteTools[b.Name] && len(b.Input) > 0 {
					var in struct {
						FilePath     string `json:"file_path"`
						Path         string `json:"path"`
						NotebookPath string `json:"notebook_path"`
					}
					if json.Unmarshal(b.Input, &in) == nil {
						for _, raw := range []string{in.FilePath, in.Path, in.NotebookPath} {
							if strings.TrimSpace(raw) != "" {
								addFile(raw)
								break
							}
						}
					}
				}
			}
		case "user":
			// A tool's result is a user line too; the turn starts at the one the user (or a message sent to it) wrote.
			if json.Unmarshal(l.Message.Content, &blocks) != nil {
				slices.Reverse(touchedFiles)
				return worked, touchedFiles
			}
			for _, b := range blocks {
				if b.Type != "tool_result" {
					slices.Reverse(touchedFiles)
					return worked, touchedFiles
				}
			}
		}
	}
	slices.Reverse(touchedFiles)
	return worked, touchedFiles
}

// ReplyFilePaths extracts explicit file paths named in the reply's closeout (`artifact: file <path>`) or standalone
// `file: <path>` handoff lines outside code blocks.
func ReplyFilePaths(reply, cwd string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		p := resolveCandidatePath(raw, cwd)
		if p == "" || seen[p] || len(out) >= maxPendingApprovalFiles {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if _, arts, ok := ParseForWait(reply); ok {
		for _, a := range arts {
			if a.Kind == "file" {
				add(a.Ref)
			}
		}
	}
	spans := codeSpans(reply)
	for pos := 0; pos < len(reply); {
		nl := strings.IndexByte(reply[pos:], '\n')
		end := len(reply)
		rawEnd := len(reply)
		if nl >= 0 {
			end = pos + nl + 1
			rawEnd = pos + nl
		}
		if rawEnd > pos && reply[rawEnd-1] == '\r' {
			rawEnd--
		}
		if !overlapsCode(spans, pos, rawEnd) {
			line := strings.TrimSpace(reply[pos:rawEnd])
			if key, val, ok := cutKey(line); ok && key == "file" {
				add(val)
			}
		}
		pos = end
	}
	return out
}

// PendingApprovalPaths inspects a stopped turn for the node Stop hook: whether the turn did work, whether the reply
// already carries a closeout, and which bounded turn-produced/updated files still have pending-approval markers not
// surfaced in the closeout.
func PendingApprovalPaths(reply, transcriptPath, cwd string) (worked, hasCloseout bool, missingPaths []string) {
	hasCloseout = Has(reply)
	var touched []string
	worked, touched = TurnFileWork(transcriptPath, cwd)
	if !worked || !hasCloseout {
		return worked, hasCloseout, nil
	}
	candidates := mergeCandidatePaths(touched, ReplyFilePaths(reply, cwd))
	if len(candidates) == 0 {
		return true, true, nil
	}
	pending := ScanPendingApprovalFiles(candidates)
	if len(pending) == 0 || CoversPendingFileApprovals(reply, pending) {
		return true, true, nil
	}
	return true, true, pending
}

// ScanPendingApprovalFiles scans a bounded list of explicit document/plan/state files for pending-approval markers
// and returns the paths that contain one. Only regular, non-sensitive text/doc files up to
// maxPendingApprovalFileBytes are read.
func ScanPendingApprovalFiles(paths []string) []string {
	seen := map[string]bool{}
	var out []string
	scanned := 0
	for _, raw := range paths {
		if scanned >= maxPendingApprovalFiles {
			break
		}
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] || !isAllowedPendingApprovalPath(p) {
			continue
		}
		seen[p] = true
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxPendingApprovalFileBytes {
			continue
		}
		scanned++
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		if _, _, ok := DetectPendingApprovalMarker(string(data)); ok {
			out = append(out, p)
		}
	}
	return out
}

// CoversPendingFileApprovals reports whether reply's closeout surfaces every pending-approval file as an explicit
// owner wait (`unblock: user` plus non-empty `waiting` or `missing` referencing each file path/basename).
func CoversPendingFileApprovals(reply string, pendingPaths []string) bool {
	if len(pendingPaths) == 0 {
		return true
	}
	c, arts, ok := ParseForWait(reply)
	if !ok {
		return false
	}
	if c.Unblock != "user" || (c.Waiting == "" && c.Missing == "") {
		return false
	}
	waitText := strings.ToLower(c.Waiting + "\n" + c.Missing)
	fileArtifacts := map[string]bool{}
	for _, a := range arts {
		if a.Kind == "file" {
			clean := filepath.Clean(strings.TrimSpace(a.Ref))
			fileArtifacts[strings.ToLower(clean)] = true
			fileArtifacts[strings.ToLower(filepath.Base(clean))] = true
		}
	}
	for _, p := range pendingPaths {
		clean := filepath.Clean(p)
		lowerPath := strings.ToLower(clean)
		lowerBase := strings.ToLower(filepath.Base(clean))
		if strings.Contains(waitText, lowerPath) || strings.Contains(waitText, lowerBase) {
			continue
		}
		if fileArtifacts[lowerPath] || fileArtifacts[lowerBase] {
			continue
		}
		return false
	}
	return true
}

var (
	// structuredStatusValues are unambiguous front-matter / metadata values for `status:` keys.
	structuredStatusValues = []string{
		"awaiting_approval", "awaiting-approval", "awaiting approval",
		"pending_approval", "pending-approval", "pending approval",
		"awaiting_decision", "awaiting-decision", "awaiting decision",
		"pending_decision", "pending-decision", "pending decision",
		"awaiting_user_decision", "awaiting-user-decision", "awaiting user decision",
		"pending_user_decision", "pending-user-decision", "pending user decision",
		"awaiting_owner_decision", "awaiting-owner-decision", "awaiting owner decision",
		"pending_owner_decision", "pending-owner-decision", "pending owner decision",
		"needs_approval", "needs-approval", "needs approval",
		"needs_user_decision", "needs-user-decision", "needs user decision",
		"not_executed", "not-executed", "not executed", "not yet executed",
		"待批准", "待用户决定", "待用户批准", "待用户确认", "待老板决定", "待拍板", "未执行", // i18n-ignore: multilingual markers in workspace documents
	}

	// approvalKeyValues match when the metadata key itself already names approval/decision (e.g. `approval: pending`).
	approvalKeyValues = []string{
		"pending", "required", "awaiting", "needed", "unapproved",
	}

	// explicitPendingMarkers are matched only inside structured document positions (headings, bracketed tags, bold
	// badges, unchecked checkboxes, or markdown table cells) to avoid false positives in ordinary prose.
	explicitPendingMarkers = []string{
		"待批准", "待用户决定", "待用户批准", "待用户确认", "待老板决定", "待拍板", "未执行", // i18n-ignore: multilingual markers in workspace documents
		"pending approval", "awaiting approval",
		"awaiting user decision", "pending user decision",
		"awaiting owner decision", "pending owner decision",
		"needs approval", "needs user decision",
		"not yet executed", "not executed",
	}

	resolvedPhraseHints = []string{
		"已批准", "已通过", "已确认", "已执行", "已解决", "已过期", "误报", // i18n-ignore: resolved/stale qualifiers in workspace documents
		"already approved", "already executed", "stale marker", "false positive",
	}

	resolvedWordHints = []string{
		"approved", "resolved", "completed", "executed",
	}
)

// DetectPendingApprovalMarker finds the first bounded, high-precision pending-approval marker in document content,
// ignoring CommonMark fenced code blocks, inline backtick spans, and resolved/completed items.
func DetectPendingApprovalMarker(content string) (marker, matchedLine string, ok bool) {
	if strings.TrimSpace(content) == "" {
		return "", "", false
	}
	spans := codeSpans(content)
	for pos := 0; pos < len(content); {
		nl := strings.IndexByte(content[pos:], '\n')
		end := len(content)
		rawEnd := len(content)
		if nl >= 0 {
			end = pos + nl + 1
			rawEnd = pos + nl
		}
		if rawEnd > pos && content[rawEnd-1] == '\r' {
			rawEnd--
		}
		line := stripCodeFromLine(content[pos:rawEnd], spans, pos)
		pos = end

		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isCheckedCheckbox(trimmed) {
			continue
		}
		if m, found := matchStructuredStatusLine(trimmed); found {
			return m, clip(trimmed, 160), true
		}
		if m, found := matchStructuredPositionMarker(trimmed); found {
			return m, clip(trimmed, 160), true
		}
	}
	return "", "", false
}

func stripCodeFromLine(line string, spans []byteSpan, lineOffset int) string {
	lineEnd := lineOffset + len(line)
	var b strings.Builder
	cur := lineOffset
	for _, sp := range spans {
		if sp.end <= lineOffset {
			continue
		}
		if sp.start >= lineEnd {
			break
		}
		if sp.start > cur {
			b.WriteString(line[cur-lineOffset : sp.start-lineOffset])
		}
		if sp.end > cur {
			cur = min(sp.end, lineEnd)
		}
	}
	if cur == lineOffset {
		return line
	}
	if cur < lineEnd {
		b.WriteString(line[cur-lineOffset:])
	}
	return b.String()
}

func isCheckedCheckbox(trimmed string) bool {
	s := strings.ToLower(trimmed)
	return strings.HasPrefix(s, "- [x]") || strings.HasPrefix(s, "* [x]")
}

func isUncheckedCheckbox(trimmed string) bool {
	return strings.HasPrefix(trimmed, "- [ ]") || strings.HasPrefix(trimmed, "* [ ]")
}

func lineMarkedResolved(lowerLine, _ string) bool {
	for _, phrase := range resolvedPhraseHints {
		if strings.Contains(lowerLine, phrase) {
			return true
		}
	}
	for _, word := range resolvedWordHints {
		if hasUnnegatedWord(lowerLine, word) {
			return true
		}
	}
	return false
}

// hasUnnegatedWord reports whether word appears in lower on ASCII letter boundaries (so "unapproved" does not match
// "approved") without an immediate negation token ("not", "not yet", "never", "no") separated by spaces, hyphens,
// or underscores (so "not_executed", "not-executed", and "not executed" do not match "executed").
func hasUnnegatedWord(lower, word string) bool {
	for offset := 0; offset < len(lower); {
		idx := strings.Index(lower[offset:], word)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(word)
		beforeLetter := start > 0 && isASCIILetter(lower[start-1])
		afterLetter := end < len(lower) && isASCIILetter(lower[end])
		if !beforeLetter && !afterLetter && !precededByNegation(lower[:start]) {
			return true
		}
		offset = start + 1
	}
	return false
}

func isASCIILetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func precededByNegation(prefix string) bool {
	trimmed := strings.TrimRight(prefix, " \t-_/")
	if len(trimmed) == len(prefix) {
		return false
	}
	prev := lastASCIIWord(trimmed)
	switch prev {
	case "not", "never", "no":
		return true
	case "yet":
		beforeYet := strings.TrimRight(trimmed[:len(trimmed)-len("yet")], " \t-_/")
		return lastASCIIWord(beforeYet) == "not"
	}
	return false
}

func lastASCIIWord(s string) string {
	end := len(s)
	start := end
	for start > 0 && isASCIILetter(s[start-1]) {
		start--
	}
	return s[start:end]
}

func matchStructuredStatusLine(trimmed string) (string, bool) {
	cleaned := strings.ReplaceAll(trimmed, "**", "")
	key, val, ok := cutKey(cleaned)
	if !ok || val == "" {
		return "", false
	}
	val = strings.Trim(strings.ToLower(strings.TrimSpace(val)), `"'`+"`")
	if val == "" {
		return "", false
	}
	isStatusKey := false
	isApprovalKey := false
	switch key {
	case "status", "state", "状态", "当前状态": // i18n-ignore: metadata keys in workspace documents
		isStatusKey = true
	case "approval", "approval_status", "decision_status", "审批", "审批状态", "决策状态": // i18n-ignore: metadata keys in workspace documents
		isApprovalKey = true
	default:
		return "", false
	}
	for _, want := range structuredStatusValues {
		if val == want || strings.HasPrefix(val, want+" ") || strings.HasPrefix(val, want+"(") || strings.HasPrefix(val, want+"（") || strings.HasPrefix(val, want+"/") {
			if !lineMarkedResolved(val, want) {
				return want, true
			}
		}
	}
	if isApprovalKey {
		for _, want := range approvalKeyValues {
			if val == want || strings.HasPrefix(val, want+" ") {
				if !lineMarkedResolved(val, want) {
					return key + ": " + want, true
				}
			}
		}
	}
	_ = isStatusKey
	return "", false
}

func matchStructuredPositionMarker(trimmed string) (string, bool) {
	lower := strings.ToLower(trimmed)
	// Headings: `# ...`
	if strings.HasPrefix(trimmed, "#") {
		if m, ok := findMarker(lower); ok && !lineMarkedResolved(lower, m) {
			return m, true
		}
	}
	// Unchecked task list item: `- [ ] ...` / `* [ ] ...`
	if isUncheckedCheckbox(trimmed) {
		if m, ok := findMarker(lower); ok && !lineMarkedResolved(lower, m) {
			return m, true
		}
	}
	// Markdown table row: `| col1 | col2 |`
	if strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
		for _, cell := range strings.Split(trimmed, "|") {
			c := strings.TrimSpace(strings.ToLower(strings.ReplaceAll(cell, "**", "")))
			if m, ok := findMarker(c); ok && !lineMarkedResolved(c, m) {
				return m, true
			}
		}
	}
	// Bracketed tags (`[...]`, `【...】`, `（...）`, `(...)`) or bold badges (`**...**`).
	for _, seg := range extractDelimitedSegments(lower) {
		if m, ok := findMarker(seg); ok && !lineMarkedResolved(lower, m) {
			return m, true
		}
	}
	return "", false
}

func findMarker(lower string) (string, bool) {
	for _, m := range explicitPendingMarkers {
		if strings.Contains(lower, m) {
			return m, true
		}
	}
	return "", false
}

func extractDelimitedSegments(s string) []string {
	var out []string
	pairs := [][2]string{
		{"[", "]"},
		{"【", "】"},
		{"（", "）"},
		{"(", ")"},
		{"**", "**"},
	}
	for _, p := range pairs {
		open, closeTok := p[0], p[1]
		for i := 0; i < len(s); {
			a := strings.Index(s[i:], open)
			if a < 0 {
				break
			}
			start := i + a + len(open)
			b := strings.Index(s[start:], closeTok)
			if b < 0 {
				break
			}
			seg := strings.TrimSpace(s[start : start+b])
			if seg != "" {
				out = append(out, seg)
			}
			i = start + b + len(closeTok)
		}
	}
	return out
}

func resolveCandidatePath(raw, cwd string) string {
	p := strings.TrimSpace(strings.Trim(raw, "`\"'"))
	if p == "" || strings.ContainsAny(p, "\n\r") {
		return ""
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return ""
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

func mergeCandidatePaths(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, p := range list {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
			if len(out) >= maxPendingApprovalFiles {
				return out
			}
		}
	}
	return out
}

var allowedDocExtensions = map[string]bool{
	".md":       true,
	".markdown": true,
	".txt":      true,
	".yaml":     true,
	".yml":      true,
	".rst":      true,
	".adoc":     true,
}

var allowedExtensionlessDocs = map[string]bool{
	"STATE":    true,
	"PLAN":     true,
	"PROPOSAL": true,
	"TODO":     true,
	"DECISION": true,
	"RFC":      true,
}

var blockedPathParts = []string{
	"/.git/", "/.ssh/", "/.lark-cli/", "/.aws/", "/.gnupg/",
}

var blockedBaseNames = map[string]bool{
	"hub.json":      true,
	"operator.json": true,
	".env":          true,
}

func isAllowedPendingApprovalPath(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	slash := filepath.ToSlash(strings.ToLower(p))
	for _, part := range blockedPathParts {
		if strings.Contains(slash, part) {
			return false
		}
	}
	base := filepath.Base(p)
	lowerBase := strings.ToLower(base)
	if blockedBaseNames[lowerBase] || strings.HasPrefix(lowerBase, ".env.") ||
		strings.Contains(lowerBase, "secret") || strings.Contains(lowerBase, "credential") ||
		strings.Contains(lowerBase, "token") || strings.Contains(lowerBase, "keychain") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(base))
	if allowedDocExtensions[ext] {
		return true
	}
	return ext == "" && allowedExtensionlessDocs[base]
}
