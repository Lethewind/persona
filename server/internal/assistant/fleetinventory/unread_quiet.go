package fleetinventory

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxUnreadQuietPrefixes bounds user-configured title prefixes.
	MaxUnreadQuietPrefixes = 20
	// MaxUnreadQuietPrefixRunes bounds each configured title prefix in runes.
	MaxUnreadQuietPrefixRunes = 64
	// MaxUnreadSettleHours caps auto-settle age at 30 days.
	MaxUnreadSettleHours = 720
)

// QuietOriginAllowlist enumerates the session origins users may opt to fold when cleanly completed.
var QuietOriginAllowlist = []string{"lark_agent", "extension", "channel"}

// UnreadQuietPolicy aliases the wire policy contract.
type UnreadQuietPolicy = assistantwire.UnreadQuietPolicy

// ValidateUnreadQuietOrigins normalizes, deduplicates, and checks allowed quiet origins.
func ValidateUnreadQuietOrigins(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if !slices.Contains(QuietOriginAllowlist, v) {
			return nil, fmt.Errorf("unsupported unread_quiet_origins value %q (allowed: %s)", raw, strings.Join(QuietOriginAllowlist, ", "))
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

// ValidateUnreadQuietPrefixes trims, deduplicates, and bounds user-configured quiet title prefixes.
func ValidateUnreadQuietPrefixes(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			return nil, errors.New("unread_quiet_prefixes entries must not be empty")
		}
		if utf8.RuneCountInString(v) > MaxUnreadQuietPrefixRunes {
			return nil, fmt.Errorf("unread_quiet_prefixes entry exceeds %d characters", MaxUnreadQuietPrefixRunes)
		}
		for _, r := range v {
			if unicode.IsControl(r) {
				return nil, errors.New("unread_quiet_prefixes entries must not contain control characters")
			}
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
		if len(out) > MaxUnreadQuietPrefixes {
			return nil, fmt.Errorf("unread_quiet_prefixes allows at most %d entries", MaxUnreadQuietPrefixes)
		}
	}
	return out, nil
}

// ValidateUnreadSettleHours bounds auto-settle age to 0 (off) or 1..720 hours.
func ValidateUnreadSettleHours(hours int) (int, error) {
	if hours < 0 || hours > MaxUnreadSettleHours {
		return 0, fmt.Errorf("unread_settle_hours must be between 0 and %d", MaxUnreadSettleHours)
	}
	return hours, nil
}

// UnreadQuietContext supplies manager-owned signals needed to evaluate quiet and auto-settle rules
// without touching stores, transcripts, or remote peers on the publication path.
type UnreadQuietContext struct {
	now                time.Time
	policy             UnreadQuietPolicy
	ownerMsgAt         func(sessionID string) (at time.Time, known bool)
	promoted           func(sessionID string, seenAt, updatedAt time.Time) bool
	delivered          func(sessionID string, rev int64, updatedAt time.Time) bool
	pinned             func(sessionID string) bool
	protectedAssistant func(sessionID string) (protected bool, known bool)
}

// NewUnreadQuietContext constructs an UnreadQuietContext for list projection.
func NewUnreadQuietContext(
	now time.Time,
	policy UnreadQuietPolicy,
	ownerMsgAt func(sessionID string) (at time.Time, known bool),
	promoted func(sessionID string, seenAt, updatedAt time.Time) bool,
	pinned func(sessionID string) bool,
	protectedAssistant func(sessionID string) (protected bool, known bool),
) UnreadQuietContext {
	return UnreadQuietContext{
		now:                now.Round(0),
		policy:             policy,
		ownerMsgAt:         ownerMsgAt,
		promoted:           promoted,
		pinned:             pinned,
		protectedAssistant: protectedAssistant,
	}
}

// WithDelivery binds a machine's immutable delivery snapshot to this publication.
func (c UnreadQuietContext) WithDelivery(match func(sessionID string, rev int64, updatedAt time.Time) bool) UnreadQuietContext {
	c.delivered = match
	return c
}

func (c UnreadQuietContext) isPromoted(s *proto.Session) bool {
	return c.promoted != nil && c.promoted(s.SessionID, s.SeenAt, s.UpdatedAt)
}

func (c UnreadQuietContext) unattended(id string) bool {
	if c.ownerMsgAt == nil {
		return false
	}
	at, known := c.ownerMsgAt(id)
	return known && at.IsZero()
}

func (c UnreadQuietContext) recentOwnerMsg(id string, cutoff time.Time) bool {
	if c.ownerMsgAt == nil {
		return true
	}
	at, known := c.ownerMsgAt(id)
	if !known {
		return true
	}
	return !at.IsZero() && at.Round(0).After(cutoff)
}

func (c UnreadQuietContext) isPinned(id string) bool {
	return c.pinned != nil && c.pinned(id)
}

func (c UnreadQuietContext) isProtectedAssistant(s *proto.Session) bool {
	if !s.Assistant {
		// Interactive guest DM/group channel conversations run in a guest directory (Assistant=false)
		// with Origin="channel" and no external extension opener: protect them from all quiet/settle rules.
		return s.Origin == "channel" && s.OpenedBy == ""
	}
	if strings.TrimSpace(s.Title) == "Persona" {
		return true
	}
	switch s.Origin {
	case "task", "lark_agent", "extension", "spawned":
	default:
		// Direct, user, app, inbox, interactive channel (DM/group), weekly_review, aside, or untagged assistant chats stay protected.
		return true
	}
	if c.protectedAssistant == nil {
		return true
	}
	protected, known := c.protectedAssistant(s.SessionID)
	return !known || protected
}

// ProjectUnreadQuiet classifies each unread session in list under ctx, writes its list-only
// BackgroundUnread projection (clearing runtime hints), and returns the IDs currently folded.
func ProjectUnreadQuiet(list []proto.Session, ctx UnreadQuietContext) []string {
	var folded []string
	anyRule := ctx.policy.Any()
	for i := range list {
		row := &list[i]
		// A promotion changes only an unread row a rule could fold or an Agent-introduced one it keeps visible.
		promoted := row.State == proto.StateUnread && (anyRule || row.IsAgentIntroduced()) && ctx.isPromoted(row)
		quiet := false
		if anyRule && !promoted && row.State == proto.StateUnread {
			quiet, _ = ClassifyUnreadQuiet(row, ctx)
		}
		row.ProjectUnreadQuiet(anyRule, quiet, promoted)
		if row.BackgroundUnread() {
			folded = append(folded, row.SessionID)
		}
	}
	return folded
}

// ShouldQuietUnread reports whether s should fold under ctx's enabled quiet or settle rules.
func ShouldQuietUnread(s *proto.Session, ctx UnreadQuietContext) bool {
	quiet, _ := ClassifyUnreadQuiet(s, ctx)
	return quiet
}

// ClassifyUnreadQuiet evaluates enabled opt-in quiet and auto-settle rules with strict fail-open
// vetoes. It returns whether s folds and the first matching rule name ("background",
// "delivered", "routine_task", "origin", "prefix", or "settled").
func ClassifyUnreadQuiet(s *proto.Session, ctx UnreadQuietContext) (bool, string) {
	if s == nil || !ctx.policy.Any() || ctx.isPromoted(s) || ctx.isPinned(s.SessionID) || ctx.isProtectedAssistant(s) {
		return false, ""
	}
	if !cleanQuietCandidate(s, ctx.policy.QuietPrefixes) {
		return false, ""
	}
	if ctx.policy.HideBackgroundUnread && BackgroundUnread(s) && ctx.unattended(s.SessionID) {
		return true, "background"
	}
	// RuntimeFollowup can describe earlier inputs within the delivered result.
	// A new version, outside turn or owner engagement invalidates this evidence.
	if ctx.policy.HideBackgroundUnread && ctx.delivered != nil && !s.ExternalTurn() &&
		ctx.delivered(s.SessionID, s.Rev, s.UpdatedAt) && ctx.unattended(s.SessionID) {
		return true, "delivered"
	}
	noOwnerReply := !s.ExternalTurn() && (s.Hierarchy == nil || !s.Hierarchy.RuntimeFollowup) && ctx.unattended(s.SessionID)
	if ctx.policy.HideRoutineTaskUnread && s.Origin == "task" && noOwnerReply {
		return true, "routine_task"
	}
	if len(ctx.policy.QuietOrigins) > 0 && s.Origin != "" && slices.Contains(ctx.policy.QuietOrigins, s.Origin) && noOwnerReply {
		return true, "origin"
	}
	if len(ctx.policy.QuietPrefixes) > 0 && matchesQuietPrefix(strings.TrimSpace(s.Title), ctx.policy.QuietPrefixes) && noOwnerReply {
		return true, "prefix"
	}
	if ctx.policy.SettleHours > 0 && !ctx.now.IsZero() && !s.UpdatedAt.IsZero() && !s.ExternalTurn() {
		cutoff := ctx.now.Add(-time.Duration(ctx.policy.SettleHours) * time.Hour)
		if !s.UpdatedAt.Round(0).After(cutoff) && !ctx.recentOwnerMsg(s.SessionID, cutoff) {
			return true, "settled"
		}
	}
	return false, ""
}

// UnreadSettleDue returns the earliest future wall-clock time when a currently visible unread row
// in list will age past ctx.policy.SettleHours and become eligible to settle. Zero means none is pending.
func UnreadSettleDue(list []proto.Session, ctx UnreadQuietContext) time.Time {
	if ctx.policy.SettleHours <= 0 || ctx.now.IsZero() {
		return time.Time{}
	}
	window := time.Duration(ctx.policy.SettleHours) * time.Hour
	var earliest time.Time
	for i := range list {
		row := &list[i]
		if row.BackgroundUnread() || row.UpdatedAt.IsZero() || row.ExternalTurn() ||
			ctx.isPromoted(row) || ctx.isPinned(row.SessionID) || ctx.isProtectedAssistant(row) ||
			!cleanQuietCandidate(row, ctx.policy.QuietPrefixes) {
			continue
		}
		anchor := row.UpdatedAt.Round(0)
		if ctx.ownerMsgAt != nil {
			at, known := ctx.ownerMsgAt(row.SessionID)
			if !known {
				continue
			}
			if at = at.Round(0); at.After(anchor) {
				anchor = at
			}
		}
		due := anchor.Add(window)
		if due.After(ctx.now) && (earliest.IsZero() || due.Before(earliest)) {
			earliest = due
		}
	}
	return earliest
}

// FilterVisibleSessions removes hidden session keys and sessions running in active review worktrees.
func FilterVisibleSessions(machine string, list []proto.Session, hide map[[2]string]bool, reviewWorktrees map[string]bool) []proto.Session {
	if len(hide) == 0 && len(reviewWorktrees) == 0 {
		return list
	}
	kept := make([]proto.Session, 0, len(list))
	for _, sess := range list {
		if !hide[[2]string{machine, sess.SessionID}] && !reviewWorktrees[cmp.Or(sess.WorkspaceCwd, sess.Cwd)] {
			kept = append(kept, sess)
		}
	}
	return kept
}

// AssistantProtected classifies an assistant book entry as protected (main chat, background
// supervisor, pinned assistant conversation, inbox, direction, active origin work, interactive
// channel conversation, or direct/user/unclassified assistant chat). Unloaded/partial snapshots,
// unknown local/profile supervisor identity, and missing book entries fail open with known=false.
func AssistantProtected(id, mainID, supervisorID, mainTitle string, cfgPinned []assistantwire.ConversationPin, profile *assistantwire.Profile, repReady, cfgKnown, inBook, inbox, originWork bool, v assistantwire.SessionView) (protected, known bool) {
	if !repReady || (profile != nil && profile.BackgroundSupervisor == nil) || (!cfgKnown && profile == nil) {
		return true, false
	}
	if mainID != "" && id == mainID || profile != nil && profile.Main != "" && id == profile.Main ||
		supervisorID != "" && id == supervisorID ||
		profile != nil && profile.BackgroundSupervisor != nil && *profile.BackgroundSupervisor != "" && id == *profile.BackgroundSupervisor ||
		inbox || originWork {
		return true, true
	}
	for _, p := range cfgPinned {
		if string(p.ConversationID) == id {
			return true, true
		}
	}
	if profile != nil && slices.Contains(profile.PinnedConversations, id) {
		return true, true
	}
	if !inBook {
		return true, false
	}
	if v.Title == mainTitle || v.Direction != nil || v.Supervising {
		return true, true
	}
	switch v.Origin {
	case "task", "lark_agent", "extension", "spawned":
		return false, true
	default:
		return true, true
	}
}

// EarliestDue returns the earlier non-zero wall-clock deadline of a and b.
func EarliestDue(a, b time.Time) time.Time {
	a, b = a.Round(0), b.Round(0)
	if a.IsZero() {
		return b
	}
	if b.IsZero() || a.Before(b) {
		return a
	}
	return b
}

// cleanQuietCandidate enforces universal fail-open vetoes shared by background, routine task,
// quiet origin, quiet prefix, and auto-settle rules. Any sign of error, refusal, pending
// interaction, open work, active todo, handoff, or trailing question keeps the session visible.
func cleanQuietCandidate(s *proto.Session, quietPrefixes []string) bool {
	if s.State != proto.StateUnread || s.Status != proto.StatusDone || s.SessionID == "" ||
		s.Archived || s.IsDeleted() || s.Starting || s.AwaitingFirstMessage ||
		s.PendingInteractions != 0 || s.AwaitsReply || s.Asks != "" || s.AskingParentSessionID() != "" ||
		s.AttentionReason != "" || s.TurnError != "" || s.TurnErrorCode != "" || s.TurnErrorKind != "" ||
		s.StartError != "" || s.StartErrorCode != "" || s.FailureReason != "" || s.Undelivered != nil ||
		len(s.Queued) != 0 || s.BackgroundWorking || s.BackgroundWaiting || s.BypassPending {
		return false
	}
	if v := s.View(); v == nil || v.Phase != agentviewwire.AgentPhaseDone || v.Counted {
		return false
	}
	if w := s.Work; w != nil && (w.Phase != "" && w.Phase != proto.WorkDone || w.NeedsYou != 0 ||
		w.Failed != 0 || w.Running != 0 || w.On != "" || w.InteractionID != "" || len(w.Questions) != 0 || w.Deferred) {
		return false
	}
	if s.Work != nil && s.Work.Closeout != nil {
		c := s.Work.Closeout
		if c.Status != proto.CloseoutDone || c.Missing != "" || c.Waiting != "" || c.Unblock == proto.WaitUser {
			return false
		}
	}
	if s.Todo != nil && !s.Todo.Cancelled {
		return false
	}
	if ts := s.TopicSummary(); ts != nil && ts.NeedsAction > 0 {
		return false
	}
	if c := s.Children(); c.NeedsYou != 0 || c.Working != 0 || c.SidesUnread != 0 {
		return false
	}
	title := strings.TrimSpace(s.Title)
	last := strings.TrimSpace(s.LastText)
	if handoff(title) || handoff(last) || (s.Work != nil && handoff(s.Work.Line)) || endsWithQuestion(last) {
		return false
	}
	return !hasRefusalOrError(s, quietPrefixes)
}

func endsWithQuestion(text string) bool {
	trimmed := strings.TrimRightFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || r == '*' || r == '_' || r == '`' || r == '"' || r == '\'' ||
			r == '”' || r == '’' || r == ')' || r == '）' || r == ']' || r == '】' || r == '」' || r == '』' // i18n-ignore: closing wrappers around sentence-ending punctuation
	})
	return strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") // i18n-ignore: sentence-ending punctuation check on session text
}

func matchesQuietPrefix(title string, prefixes []string) bool {
	if title == "" {
		return false
	}
	for _, raw := range prefixes {
		p := strings.TrimSpace(raw)
		if p != "" && strings.HasPrefix(title, p) {
			return true
		}
	}
	return false
}

func hasRefusalOrError(s *proto.Session, quietPrefixes []string) bool {
	if refusalOrErrorText(s.Title) || refusalOrErrorText(s.LastText) {
		return true
	}
	title := strings.TrimSpace(s.Title)
	if len(quietPrefixes) > 0 {
		for _, raw := range quietPrefixes {
			p := strings.TrimSpace(raw)
			if p != "" {
				if rest, ok := strings.CutPrefix(title, p); ok && refusalOrErrorText(rest) {
					return true
				}
			}
		}
	}
	// Check decorated title segments after middle-dot separators (e.g., "/cmd · failed") independently of configured prefixes.
	for rem := title; ; {
		_, after, ok := strings.Cut(rem, "·") // i18n-ignore: decorated title segment separator
		if !ok {
			break
		}
		if refusalOrErrorText(after) {
			return true
		}
		rem = after
	}
	return s.Work != nil && refusalOrErrorText(s.Work.Line)
}

// refusalOrErrorText checks bounded lead-in text for explicit permission refusals or failure
// openings so sessions that ended with status=done and empty turn_error still fail open.
func refusalOrErrorText(text string) bool {
	lead := strings.TrimLeftFunc(text, separator)
	if lead == "" {
		return false
	}
	// Bounded head: at most 240 bytes and at most 2 non-empty lines to keep checks O(1) and zero-alloc.
	head := boundedHead(lead, 240)

	// Inspect each non-empty line in head (after stripping leading separators and polite/first-person lead-ins).
	for rem := head; rem != ""; {
		line := rem
		if nl := strings.IndexByte(rem, '\n'); nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			rem = ""
		}
		if refusalOrErrorLine(line) {
			return true
		}
	}
	// Explicit permission/auth/Japanese SOV refusal markers anywhere within the bounded head.
	for _, marker := range [...]string{
		"permission denied", "access denied", "403 forbidden", "http 403", "status 403",
		"401 unauthorized", "http 401", "status 401", "insufficient permissions", "missing permission",
	} {
		if containsFoldASCII(head, marker) {
			return true
		}
	}
	for _, marker := range [...]string{
		"被权限拦截", "权限拦截", "权限不足", "权限被拒", "无权限", "没有权限", "拒绝访问", // i18n-ignore: incoming permission refusal markers
		"権限がありません", "アクセス拒否", "権限エラー", "実行できません", "処理できません", "完了できません", "エラーが発生", "できませんでした", "できません", // i18n-ignore: incoming permission and SOV refusal markers
	} {
		if strings.Contains(head, marker) {
			return true
		}
	}
	return false
}

func refusalOrErrorLine(line string) bool {
	s := strings.TrimLeftFunc(line, separator)
	if s == "" {
		return false
	}
	if checkLeadingAndZeroStatusChain(s) {
		return true
	}
	for range 4 {
		stripped, ok := stripPoliteLeadIn(s)
		if !ok {
			break
		}
		s = strings.TrimLeftFunc(stripped, separator)
		if s == "" {
			return false
		}
		if checkLeadingAndZeroStatusChain(s) {
			return true
		}
	}
	return false
}

// checkLeadingAndZeroStatusChain checks refusalOrErrorLeadingClause and continues scanning
// subsequent status tokens on the same line after an explicit zero-count token (e.g., "failed=0 errors=3").
func checkLeadingAndZeroStatusChain(s string) bool {
	for range 6 {
		fail, next := classifyLeadingClause(s)
		if fail {
			return true
		}
		if next == "" {
			return false
		}
		s = strings.TrimLeftFunc(next, separator)
		if s == "" {
			return false
		}
	}
	return false
}

func stripPoliteLeadIn(s string) (string, bool) {
	for _, phrase := range [...]string{
		"i am", "i was", "i'm", "i’m", "we are", "we're", "we’re", // i18n-ignore: incoming polite/first-person lead-ins with straight and curly apostrophes
		"sorry", "apologies", "unfortunately", "i", "we",
	} {
		if hasFoldPrefixWord(s, phrase) {
			return s[len(phrase):], true
		}
	}
	for _, prefix := range [...]string{"很抱歉", "抱歉", "对不起", "不好意思", "我", "申し訳ありませんが", "すみませんが", "恐れ入りますが"} { // i18n-ignore: incoming polite/first-person lead-ins
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			return rest, true
		}
	}
	return "", false
}

// classifyLeadingClause reports whether lead begins with an error/refusal clause; when lead starts
// with an explicit zero-count status summary (e.g., "failed=0 ..."), it returns (false, remainder)
// so callers keep checking any subsequent status fields on the same line.
func classifyLeadingClause(lead string) (bool, string) {
	// Unambiguous English leading refusal/error phrases.
	for _, phrase := range [...]string{
		"cannot", "can't", "can’t", "couldn't", "couldn’t", "could not", "unable to", "failed to", // i18n-ignore: incoming English refusal lead-ins with straight and curly apostrophes
		"permission denied", "access denied", "request failed",
		"http 401", "http 403", "http 500", "http 502", "http 503",
		"401 unauthorized", "403 forbidden",
	} {
		if hasFoldPrefixWord(lead, phrase) {
			return true, ""
		}
	}
	// Single-word English error/status prefixes that must not match compound tokens like "error-free" or zero counts like "failed=0".
	for _, word := range [...]string{"error", "errors", "failed", "forbidden", "unauthorized", "blocked"} {
		matched, fail, rem := matchFoldPrefixStatusWord(lead, word)
		if matched {
			return fail, rem
		}
	}
	// Unambiguous CJK refusal/error openings.
	for _, prefix := range [...]string{
		"无法", "未能", "不能", "报错", "出错", "权限不足", "权限被拒", "无权限", "没有权限", // i18n-ignore: incoming refusal or error lead-ins
		"被权限拦截", "权限拦截", "已阻塞", "请求失败", "执行失败", "调用失败", "操作失败", // i18n-ignore: incoming refusal or error lead-ins
		"エラー", "権限がありません", "権限エラー", "アクセス拒否", "実行できません", "処理できません", "完了できません", // i18n-ignore: incoming refusal or error lead-ins
	} {
		if strings.HasPrefix(lead, prefix) {
			return true, ""
		}
	}
	// CJK status words that could appear in zero-count summaries ("失败: 0", "错误: 0").
	for _, prefix := range [...]string{"错误", "失败", "阻塞", "失敗"} { // i18n-ignore: incoming error lead-ins guarded against zero-count summaries
		if rest, ok := strings.CutPrefix(lead, prefix); ok {
			isZero, rem := zeroCountFollows(rest)
			return !isZero, rem
		}
	}
	return false, ""
}

func boundedHead(s string, maxBytes int) string {
	if len(s) > maxBytes {
		// Trim safely at a UTF-8 rune boundary.
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	nonEmpty := 0
	lineStart := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '\n' {
			continue
		}
		if strings.TrimSpace(s[lineStart:i]) != "" {
			nonEmpty++
			if nonEmpty >= 2 {
				return s[:i]
			}
		}
		lineStart = i + 1
	}
	return s
}

func hasFoldPrefixWord(s, prefix string) bool {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return false
	}
	rest := s[len(prefix):]
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return separator(r)
}

func matchFoldPrefixStatusWord(s, word string) (matched, fail bool, rem string) {
	if len(s) < len(word) || !strings.EqualFold(s[:len(word)], word) {
		return false, false, ""
	}
	rest := s[len(word):]
	if rest == "" {
		return true, true, ""
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if r == '-' {
		return true, false, ""
	}
	if !separator(r) {
		return false, false, ""
	}
	isZero, after := zeroCountFollows(rest)
	return true, !isZero, after
}

// zeroCountFollows reports whether rest begins with a standalone zero count (e.g., "=0", ": 0,")
// and returns the remaining tail after '0'. Hex codes ("0x80070005"), decimals ("0.5"), and
// alphanumeric tokens ("0a") are NOT treated as zero counts.
func zeroCountFollows(rest string) (bool, string) {
	trimmed := strings.TrimLeftFunc(rest, func(r rune) bool {
		return unicode.IsSpace(r) || r == ':' || r == '：' || r == '=' || r == '为' // i18n-ignore: punctuation before zero count
	})
	if len(trimmed) == 0 || trimmed[0] != '0' {
		return false, ""
	}
	tail := trimmed[1:]
	if len(tail) == 0 {
		return true, ""
	}
	next, _ := utf8.DecodeRuneInString(tail)
	if unicode.IsLetter(next) || unicode.IsDigit(next) || next == '_' {
		return false, ""
	}
	if next == '.' && len(tail) > 1 {
		if afterDot, _ := utf8.DecodeRuneInString(tail[1:]); unicode.IsDigit(afterDot) {
			return false, ""
		}
	}
	return true, tail
}

func containsFoldASCII(haystack, needle string) bool {
	n := len(needle)
	if n == 0 || len(haystack) < n {
		return false
	}
	limit := len(haystack) - n
	for i := 0; i <= limit; i++ {
		if equalFoldASCII(haystack[i:i+n], needle) {
			return true
		}
	}
	return false
}

func equalFoldASCII(a, b string) bool {
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
