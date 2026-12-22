package store

import (
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// S3SessionReadIssue is the lightweight diagnostic projection retained when SeenSessions is
// unloaded in serve mode so diagnostic tools and UI status panels remain accurate with zero disk I/O.
type S3SessionReadIssue struct {
	ID          string
	Title       string
	ReadErr     string
	Truncated   bool
	EmptyReason string
}

// SeenSessionKeyFromRef extracts the State.SeenSessions map key ("<machine>/<session>")
// from an agent evidence ref ("agents/<machine>/<session>"), returning "" for
// non-agent refs.
func SeenSessionKeyFromRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	id, ok := strings.CutPrefix(ref, "agents/")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(id, "@#"); i >= 0 {
		id = id[:i]
	}
	return strings.TrimSpace(id)
}

// QuoteHint resolves read-only session-level provenance metadata for ref from
// s.SeenSessions (or the lightweight immutable quote-hint projection when SeenSessions
// is unloaded in serve mode). Returns a zero SessionQuoteHint when s is nil, ref does
// not refer to an agent session, or the session is absent.
func (s *State) QuoteHint(ref string) entry.SessionQuoteHint {
	if s == nil {
		return entry.SessionQuoteHint{}
	}
	key := SeenSessionKeyFromRef(ref)
	if key == "" {
		return entry.SessionQuoteHint{}
	}
	if len(s.SeenSessions) > 0 {
		ss := s.SeenSessions[key]
		if ss == nil {
			return entry.SessionQuoteHint{}
		}
		return sessionQuoteHintOf(ss)
	}
	if len(s.quoteHints) > 0 {
		return s.quoteHints[key]
	}
	return entry.SessionQuoteHint{}
}

func sessionQuoteHintOf(ss *SeenSession) entry.SessionQuoteHint {
	if ss == nil {
		return entry.SessionQuoteHint{}
	}
	return entry.SessionQuoteHint{
		SessionClass:   ss.SessionClass,
		ByPersona:      ss.ByPersona,
		StickyBy:       ss.SessionClassReason,
		Cwd:            ss.Cwd,
		FirstMsgOrigin: ss.FirstMsgOrigin,
		FirstMsgRelay:  ss.FirstMsgRelay,
	}
}

func isZeroSessionQuoteHint(h entry.SessionQuoteHint) bool {
	return h.SessionClass == "" && !h.ByPersona && h.StickyBy == "" &&
		h.Cwd == "" && h.FirstMsgOrigin == "" && h.FirstMsgRelay == ""
}

// captureSeenSessionHotSummaries projects only non-zero SessionQuoteHint entries and
// S3 read issues into compact immutable read-only summaries so hot readers keep 100%
// behavioral parity after LedgerDomainSeenSessions is unloaded in serve mode.
func (s *State) captureSeenSessionHotSummaries() {
	if s == nil {
		return
	}
	var hints map[string]entry.SessionQuoteHint
	var issues []S3SessionReadIssue
	for id, ss := range s.SeenSessions {
		if ss == nil {
			continue
		}
		if h := sessionQuoteHintOf(ss); !isZeroSessionQuoteHint(h) {
			if hints == nil {
				hints = make(map[string]entry.SessionQuoteHint)
			}
			hints[id] = h
		}
		if ss.HasReadIssue() {
			issues = append(issues, S3SessionReadIssue{
				ID:          id,
				Title:       ss.Title,
				ReadErr:     ss.ReadErr,
				Truncated:   ss.Truncated,
				EmptyReason: ss.EmptyReason,
			})
		}
	}
	if len(issues) > 1 {
		sort.Slice(issues, func(i, j int) bool { return issues[i].ID < issues[j].ID })
	}
	s.quoteHints = hints
	s.s3ReadIssues = issues
	s.quoteHintsWarmed = true
}

// ShareQuoteHintsFrom shares src's immutable session quote-hint and S3 issue summaries
// with s (used by staging/projection states when SeenSessions is unloaded in serve mode).
func (s *State) ShareQuoteHintsFrom(src *State) {
	if s == nil || src == nil {
		return
	}
	s.quoteHints = src.quoteHints
	s.s3ReadIssues = src.s3ReadIssues
	s.quoteHintsWarmed = src.quoteHintsWarmed
}

// S3ReadIssues returns sorted S3 session read issues from SeenSessions when loaded,
// or from the lightweight cached hot summary when SeenSessions is unloaded in serve mode.
func (s *State) S3ReadIssues() []S3SessionReadIssue {
	if s == nil {
		return nil
	}
	if len(s.SeenSessions) > 0 {
		var out []S3SessionReadIssue
		for id, ss := range s.SeenSessions {
			if ss != nil && ss.HasReadIssue() {
				out = append(out, S3SessionReadIssue{
					ID:          id,
					Title:       ss.Title,
					ReadErr:     ss.ReadErr,
					Truncated:   ss.Truncated,
					EmptyReason: ss.EmptyReason,
				})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out
	}
	return s.s3ReadIssues
}

// QuoteHintLookup returns a nil-safe entry.SessionHintLookup backed by s.
func (s *State) QuoteHintLookup() entry.SessionHintLookup {
	if s == nil {
		return nil
	}
	return s.QuoteHint
}
