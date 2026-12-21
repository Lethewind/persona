package runtimereg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// TokenTTL and cap bounds for single-use pending attestation tokens.
const (
	// DefaultOriginStartTTL is the node start budget: an origin token stays valid
	// through a cold start, the agy cold-start gate and the in-flight call.
	DefaultOriginStartTTL  = nodeproto.SessionStartSeconds * time.Second
	DefaultOriginQueuedTTL = 20 * time.Minute
	MaxPendingStarts       = 256
	MaxOriginEpochs        = 4096
)

// PendingToken is the exported alias of the unexported token record. An alias
// declares no app-exported-record; the node kernel aliases its root
// pendingOriginStart/pendingGuestStart types onto the matching instantiation.
type PendingToken[H comparable] = Token[H]

// Token is one single-use pending origin/guest attestation. H is the concrete
// connection identity the node kernel owns (its *runtimeConn); the book treats
// it opaquely and requires comparability so host identity is pointer equality.
// Every field is unexported: the package starts at zero app-exported-record
// counts, and the node kernel reaches the few white-box fields through accessors.
type Token[H comparable] struct {
	host              H
	token             string
	origin            string
	launcher          string
	cwd               string
	kind              string
	tools             []string
	roomSessionID     string
	expectedSessionID string
	allowTransition   bool
	epoch             uint64
	expiresAt         time.Time
	consumed          bool
	aborted           bool
	attestedSessionID string
}

// NewToken builds a pending token record.
func NewToken[H comparable](host H, token, origin, launcher, cwd, kind string, tools []string, roomSessionID, expectedSessionID string, allowTransition bool, epoch uint64, now time.Time, ttl time.Duration) *Token[H] {
	return &Token[H]{
		host:              host,
		token:             token,
		origin:            origin,
		launcher:          launcher,
		cwd:               cwd,
		kind:              kind,
		tools:             tools,
		roomSessionID:     roomSessionID,
		expectedSessionID: expectedSessionID,
		allowTransition:   allowTransition,
		epoch:             epoch,
		expiresAt:         now.Add(ttl),
	}
}

// TokenID returns the one-time token key.
func (t *Token[H]) TokenID() string { return t.token }

// Epoch returns the revocation epoch captured at begin.
func (t *Token[H]) Epoch() uint64 { return t.epoch }

// Aborted reports whether the token was aborted.
func (t *Token[H]) Aborted() bool { return t.aborted }

// SetAborted marks the token aborted (the node's white-box persist hook).
func (t *Token[H]) SetAborted(v bool) { t.aborted = v }

// AbortedPtr exposes the abort flag as a *bool for the bind fence.
func (t *Token[H]) AbortedPtr() *bool { return &t.aborted }

// Consumed reports whether the token was consumed.
func (t *Token[H]) Consumed() bool { return t.consumed }

// AttestedSession returns the session id recorded after attestation.
func (t *Token[H]) AttestedSession() string { return t.attestedSessionID }

// ExpectedSession returns the bound session id.
func (t *Token[H]) ExpectedSession() string { return t.expectedSessionID }

// Host returns the owning connection identity.
func (t *Token[H]) Host() H { return t.host }

// Origin returns the attestation origin.
func (t *Token[H]) Origin() string { return t.origin }

// Launcher returns the launcher captured at begin.
func (t *Token[H]) Launcher() string { return t.launcher }

// Cwd returns the working directory captured at begin.
func (t *Token[H]) Cwd() string { return t.cwd }

// Kind returns the guest kind.
func (t *Token[H]) Kind() string { return t.kind }

// Tools returns the canonical guest tool allowlist.
func (t *Token[H]) Tools() []string { return t.tools }

// RoomSession returns the provisional guest room session id.
func (t *Token[H]) RoomSession() string { return t.roomSessionID }

// AllowTransition reports whether the token permits an origin transition.
func (t *Token[H]) AllowTransition() bool { return t.allowTransition }

// AbortFlag returns a pointer to the abort flag for the bind fence.
func (t *Token[H]) AbortFlag() *bool { return &t.aborted }

// CanonicalTools trims, drops empty entries, sorts and deduplicates guest tool
// allowlists so attestation matches the companion's normalized policy.
func CanonicalTools(tools []string) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if s := strings.TrimSpace(tool); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// PruneExpired drops expired records. Callers hold the registry lock.
func PruneExpired[H comparable](tokens map[string]*Token[H], now time.Time) {
	for tok, rec := range tokens {
		if rec == nil || (!rec.expiresAt.IsZero() && !now.Before(rec.expiresAt)) {
			delete(tokens, tok)
		}
	}
}

// PruneEpochs keeps at most MaxOriginEpochs revocation epochs, retaining those
// referenced by live tokens. Callers hold the registry lock.
func PruneEpochs[H comparable](epochs map[string]uint64, tokenSets ...map[string]*Token[H]) {
	if len(epochs) <= MaxOriginEpochs {
		return
	}
	active := map[string]struct{}{}
	for _, set := range tokenSets {
		for _, rec := range set {
			if rec != nil && rec.expectedSessionID != "" {
				active[rec.expectedSessionID] = struct{}{}
			}
		}
	}
	for len(epochs) > MaxOriginEpochs {
		var oldestID string
		var oldestEpoch uint64
		for sid, ep := range epochs {
			if _, keep := active[sid]; keep {
				continue
			}
			if oldestID == "" || ep < oldestEpoch {
				oldestID, oldestEpoch = sid, ep
			}
		}
		if oldestID == "" {
			break
		}
		delete(epochs, oldestID)
	}
}

// Begin inserts rec after pruning expiry and enforcing the cap by evicting the
// oldest expiry. The caller supplies rec with its expiry already set via
// NewToken; Begin only manages the map and cap.
func Begin[H comparable](tokens map[string]*Token[H], rec *Token[H], now time.Time) {
	if tokens == nil || rec == nil {
		return
	}
	PruneExpired(tokens, now)
	if _, exists := tokens[rec.token]; !exists {
		for len(tokens) >= MaxPendingStarts {
			var oldestTok string
			var oldestAt time.Time
			for k, v := range tokens {
				if v == nil || oldestTok == "" || v.expiresAt.Before(oldestAt) {
					oldestTok = k
					if v != nil {
						oldestAt = v.expiresAt
					} else {
						oldestAt = time.Time{}
					}
				}
			}
			if oldestTok == "" {
				break
			}
			delete(tokens, oldestTok)
		}
	}
	tokens[rec.token] = rec
}

// End deletes a token, marking it aborted when it never attested.
func End[H comparable](tokens map[string]*Token[H], token string) {
	if token == "" {
		return
	}
	if rec := tokens[token]; rec != nil && rec.attestedSessionID == "" {
		rec.aborted = true
	}
	delete(tokens, token)
}

// Abort removes a token and marks it aborted unless it attested.
func Abort[H comparable](tokens map[string]*Token[H], rec *Token[H]) {
	if rec == nil {
		return
	}
	delete(tokens, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

// AbortIfUnattested removes a token and returns its attested session when the
// consumed record already attested; otherwise it aborts and returns false.
func AbortIfUnattested[H comparable](tokens map[string]*Token[H], rec *Token[H]) (string, bool) {
	if rec == nil {
		return "", false
	}
	delete(tokens, rec.token)
	if rec.consumed && rec.attestedSessionID != "" {
		return rec.attestedSessionID, true
	}
	rec.aborted = true
	return "", false
}

// ReleaseForCall applies the post-call TTL retention rule: a session-bound,
// non-transition token for a queued success or a deadline timeout keeps a
// bounded TTL so the in-flight attestation can still settle; every other case
// deletes it.
func ReleaseForCall[H comparable](tokens map[string]*Token[H], rec *Token[H], queued bool, callErr error, now time.Time, queueTTL, ttl time.Duration) {
	if rec == nil {
		return
	}
	if rec.expectedSessionID != "" && !rec.allowTransition {
		var keepTTL time.Duration
		switch {
		case callErr == nil && queued:
			keepTTL = queueTTL
		case errors.Is(callErr, context.DeadlineExceeded):
			keepTTL = ttl
		}
		if keepTTL > 0 {
			if !rec.consumed && tokens[rec.token] == rec {
				rec.expiresAt = now.Add(keepTTL)
			}
			return
		}
	}
	delete(tokens, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

// ConsumeOrigin validates and consumes an origin token.
func ConsumeOrigin[H comparable](tokens map[string]*Token[H], host H, token, origin, sessionID string, now time.Time) (*Token[H], error) {
	if token == "" {
		return nil, fmt.Errorf("invalid origin_token")
	}
	rec := tokens[token]
	if rec == nil || rec.host != host || rec.consumed {
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(tokens, token)
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if rec.origin != origin {
		return nil, fmt.Errorf("origin mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(tokens, token)
	return rec, nil
}

// ConsumeGuest validates and consumes a guest token, including normalized tool
// equality.
func ConsumeGuest[H comparable](tokens map[string]*Token[H], host H, token, kind string, tools []string, sessionID string, now time.Time) (*Token[H], error) {
	if token == "" {
		return nil, fmt.Errorf("invalid guest_token")
	}
	rec := tokens[token]
	if rec == nil || rec.host != host || rec.consumed {
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(tokens, token)
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if rec.kind != kind {
		return nil, fmt.Errorf("guest kind mismatch")
	}
	for _, t := range tools {
		if strings.TrimSpace(t) != t {
			return nil, fmt.Errorf("guest tools mismatch")
		}
	}
	canonTools := CanonicalTools(tools)
	if len(rec.tools) == 0 || len(canonTools) == 0 || len(canonTools) != len(tools) || !slices.Equal(rec.tools, canonTools) {
		return nil, fmt.Errorf("guest tools mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(tokens, token)
	return rec, nil
}

// RecordAttested marks a live token attested; false when aborted.
func RecordAttested[H comparable](rec *Token[H], sessionID string) bool {
	if rec == nil || rec.aborted {
		return false
	}
	rec.attestedSessionID = sessionID
	return true
}

// AttestedSession returns the attested session for a consumed token.
func AttestedSession[H comparable](rec *Token[H]) (string, bool) {
	if rec == nil {
		return "", false
	}
	return rec.attestedSessionID, rec.consumed && rec.attestedSessionID != ""
}

// RevokeForSession deletes tokens bound to session whose host matches.
// hostMatch receives the record and returns whether its connection is the
// revoked one.
func RevokeForSession[H comparable](tokens map[string]*Token[H], sessionID string, hostMatch func(*Token[H]) bool) {
	if sessionID == "" {
		return
	}
	for tok, rec := range tokens {
		if rec != nil && rec.expectedSessionID == sessionID && hostMatch(rec) {
			delete(tokens, tok)
		}
	}
}

// BumpEpoch increments the revocation sequence and records the session epoch.
func BumpEpoch(epochs map[string]uint64, seq uint64, sessionID string) (map[string]uint64, uint64) {
	if epochs == nil {
		epochs = map[string]uint64{}
	}
	seq++
	epochs[sessionID] = seq
	return epochs, seq
}

// EpochMatches reports whether the stored epoch equals expected.
func EpochMatches(epochs map[string]uint64, sessionID string, expected uint64) bool {
	return epochs[sessionID] == expected
}
