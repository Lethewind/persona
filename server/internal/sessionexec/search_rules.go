// sessions.search decision core: request validation and clamping, candidate
// filtering and newest-first ordering, the single-flight supersession slot and
// the bounded scan/accumulation loop. The node owns discovery, transcript
// reads and the prefilter; this package holds the provider-neutral rules and
// the budget/byte/limit truncation so every source is scored identically.
//
// The exported names are aliases of package-internal records with exported
// fields so the execution-domain record ratchet (sessionexec starts at zero
// app-exported-record) stays green while node code reads the fields across
// the package boundary.
//
//persona:layer application
package sessionexec

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sessions.search's own bounds. SearchDefaultLimit and SearchMaxLimit bound how
// many sessions a scan returns; SearchDefaultBudget and SearchMaxBudget bound
// how long one scan runs before answering partial; SearchMaxHitsPerSession and
// SearchResultCap bound the answer's size.
const (
	SearchDefaultLimit      = 20
	SearchMaxLimit          = 50
	SearchDefaultBudget     = 2500 * time.Millisecond
	SearchMaxBudget         = 5000 * time.Millisecond
	SearchMaxHitsPerSession = 3
	SearchResultCap         = 64 << 10 // 64 KiB of snippet text, across every session
	SearchMaxQueryRunes     = 200
)

// CodeSearchSuperseded is sessions.search's refusal when a newer search on the
// same node cancelled this one: one scan runs at a time per node.
const CodeSearchSuperseded = "superseded"

// searchHarnesses are the accepted harness filters.
var searchHarnesses = map[string]bool{"": true, "claude": true, "codex": true, "codex_app": true}

type preparedSearch struct {
	Query  string
	Words  []string
	Limit  int
	Budget time.Duration
}

// PreparedSearch is the validated, clamped request one scan runs with.
type PreparedSearch = preparedSearch

// PrepareSearch validates the raw query and harness and clamps the limit and
// budget to the answer's bounds. The error text is the wire-visible one.
func PrepareSearch(query, harness string, limit int, budgetMS int) (PreparedSearch, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return PreparedSearch{}, errors.New("sessions.search: query is required")
	}
	if len([]rune(query)) > SearchMaxQueryRunes {
		return PreparedSearch{}, errors.New("sessions.search: query is too long")
	}
	if !searchHarnesses[harness] {
		return PreparedSearch{}, errors.New("sessions.search: unknown harness")
	}
	words := searchtext.Words(query)
	if len(words) == 0 {
		return PreparedSearch{}, errors.New("sessions.search: query has no searchable words")
	}
	if limit <= 0 {
		limit = SearchDefaultLimit
	} else if limit > SearchMaxLimit {
		limit = SearchMaxLimit
	}
	budget := time.Duration(budgetMS) * time.Millisecond
	if budget <= 0 {
		budget = SearchDefaultBudget
	} else if budget > SearchMaxBudget {
		budget = SearchMaxBudget
	}
	return PreparedSearch{Query: query, Words: words, Limit: limit, Budget: budget}, nil
}

type searchSlot struct {
	cancel     context.CancelFunc
	superseded atomic.Bool
}

// SearchSlot is one in-flight sessions.search call's cancellation. A new call
// stores its own slot and marks the previous one superseded and cancels it; the
// old call notices and answers CodeSearchSuperseded instead of a part-built
// result.
type SearchSlot = searchSlot

// NewSearchSlot builds a slot bound to one scan's context cancel.
func NewSearchSlot(cancel context.CancelFunc) *SearchSlot { return &SearchSlot{cancel: cancel} }

// Supersede marks the slot as replaced and cancels its scan.
func (s *SearchSlot) Supersede() {
	s.superseded.Store(true)
	s.cancel()
}

// Cancel stops the slot's scan without marking it superseded.
func (s *SearchSlot) Cancel() { s.cancel() }

// Superseded reports whether a newer search replaced this one.
func (s *SearchSlot) Superseded() bool { return s.superseded.Load() }

type searchCandidate struct {
	ID                 string
	Harness            string
	Cwd                string
	Title              string
	Mtime              time.Time
	Path               string
	OlderCodexSegments []string
}

// SearchCandidate is one Agent session a scan may read, ordered newest first by
// mtime. Path is what reads through; OlderCodexSegments are earlier physical
// rollouts of the same logical Codex thread, searched only for their own hits.
type SearchCandidate = searchCandidate

// CandidateMatchesFilters reports whether c passes the project, harness and
// since filters. Project matches as a case-folded substring of the cwd.
func CandidateMatchesFilters(c SearchCandidate, project, harness string, since time.Time) bool {
	if harness != "" && c.Harness != harness {
		return false
	}
	if project != "" && !strings.Contains(strings.ToLower(c.Cwd), strings.ToLower(project)) {
		return false
	}
	if !since.IsZero() && c.Mtime.Before(since) {
		return false
	}
	return true
}

// SortCandidatesNewestFirst orders candidates by mtime descending, stable for
// equal mtimes (the original discovery order).
func SortCandidatesNewestFirst(cs []SearchCandidate) {
	slices.SortStableFunc(cs, func(a, b SearchCandidate) int {
		if a.Mtime.Equal(b.Mtime) {
			return 0
		}
		if a.Mtime.After(b.Mtime) {
			return -1
		}
		return 1
	})
}

// AddUncovered records one source that could not be searched and returns the
// map (initialized when nil).
func AddUncovered(m map[string]int, program string) map[string]int {
	if m == nil {
		m = map[string]int{}
	}
	m[program]++
	return m
}

// SearchSource is the node-supplied side of a bounded scan: candidate
// discovery, codex_app file materialization and per-candidate hit reading. All
// filesystem, prefilter and transcript work stays in the node; the leaf owns
// the loop, filters and truncation.
type SearchSource interface {
	// Candidates lists every candidate this node would search.
	Candidates(ctx context.Context) []SearchCandidate
	// CodexAppFile brings a codex_app candidate's projected transcript up to
	// date. skip means the rollout pass owns the chat; ok false means it could
	// not be searched now and the scan reports it uncovered.
	CodexAppFile(ctx context.Context, id string) (path string, skip, ok bool)
	// Hits searches one candidate and its older segments. hitBytes is the
	// snippet length added; partial is true when the context ended early.
	Hits(ctx context.Context, c SearchCandidate, words []string, includeTools bool) (sess devicewire.SearchSession, hitBytes int, partial bool, ok bool)
}

// Scan runs one bounded sessions.search over src and returns the answer. It
// applies the filter, the per-session hit cap (inside Hits), the result byte
// cap and the session limit exactly as the node scan did.
func Scan(ctx context.Context, src SearchSource, words []string, p devicewire.SessionsSearchParams, limit int) devicewire.SessionsSearchReply {
	reply := devicewire.SessionsSearchReply{Backend: "scan"}
	candidates := src.Candidates(ctx)
	SortCandidatesNewestFirst(candidates)
	if ctx.Err() != nil {
		reply.Partial = true // discovery ran out of budget before any candidate was searched
	}
	usedBytes := 0
	for i := range candidates {
		c := candidates[i]
		if err := ctx.Err(); err != nil {
			reply.Partial = true
			break
		}
		if !CandidateMatchesFilters(c, p.Project, p.Harness, p.Since) {
			continue
		}
		if c.Harness == "codex_app" {
			path, skip, ok := src.CodexAppFile(ctx, c.ID)
			if skip {
				continue
			}
			if !ok || ctx.Err() != nil {
				reply.Uncovered = AddUncovered(reply.Uncovered, "codex_app")
				continue
			}
			c.Path = path
		}
		sess, hitBytes, sessionPartial, ok := src.Hits(ctx, c, words, p.IncludeTools)
		reply.Partial = reply.Partial || sessionPartial
		reply.SearchedBackTo = c.Mtime
		if !ok {
			continue
		}
		if usedBytes+hitBytes > SearchResultCap {
			reply.More = true
			break
		}
		usedBytes += hitBytes
		sess.Partial = sess.Partial || sessionPartial
		reply.Sessions = append(reply.Sessions, sess)
		if len(reply.Sessions) >= limit {
			if i+1 < len(candidates) {
				reply.More = true
			}
			break
		}
	}
	return reply
}

// SupersededError is the wire error a replaced search returns.
func SupersededError() error {
	return &rpc.Error{Code: CodeSearchSuperseded, Message: "sessions.search: superseded by a newer search on this node"}
}
