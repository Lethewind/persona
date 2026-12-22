package execpolicy

import (
	"bytes"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const grantLimit = 256
const GrantLifetime = 10 * time.Minute

// Target binds a permission to the actual proxy route, including the
// credential account. The adapter normalizes the path before checking it.
type Target struct {
	command, session, method, path, query, account string
}

func NewTarget(command, session, method, path, query, account string) Target {
	return Target{command, session, strings.ToUpper(method), path, queryKey(query), account}
}

func queryKey(raw string) string {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "raw\x00" + raw
	}
	return "parsed\x00" + q.Encode()
}

func (t Target) matches(actual Target, requireSession bool) bool {
	// Legacy local processes can lack a session. A remote or space lease
	// always requires the exact conversation on both sides.
	if requireSession && (actual.session == "" || actual.session != t.session) {
		return false
	}
	if t.session == "" || actual.session == "" {
		t.session, actual.session = "", ""
	}
	return t == actual
}

// GrantStore consumes matching grants once, in issue order. Its zero value
// holds no permissions. The proxy can outlive any individual policy store.
type GrantStore struct {
	mu      sync.Mutex
	pending []grant
}

type grant struct {
	generation  uint64
	target      Target
	matchesBody func([]byte) bool
	rewrite     []byte
	through     proto.LarkLetThrough
	until       time.Time
}

// Issue binds the generation observed before asking for confirmation.
// A body matcher, when supplied, accepts only inspectable JSON.
func (g *GrantStore) Issue(p Snapshot, t Target, match func([]byte) bool, rewrite []byte, through proto.LarkLetThrough, now time.Time) bool {
	if !p.Verified() {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prune(now)
	if len(g.pending) == grantLimit {
		g.pending = slices.Delete(g.pending, 0, 1)
	}
	g.pending = append(g.pending, grant{p.generation, t, match, bytes.Clone(rewrite), through, now.Add(GrantLifetime)})
	return true
}

// Consume validates the policy used to resolve the destination again at
// deletion. A different target cannot spend the intended recipient's grant.
func (g *GrantStore) Consume(store *PolicyStore, checked Snapshot, actual Target, requireSession bool, body []byte, now time.Time) (string, proto.LarkLetThrough, []byte, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prune(now)
	for i, item := range g.pending {
		if item.generation != checked.generation || !item.target.matches(actual, requireSession) {
			continue
		}
		if item.matchesBody != nil && (body == nil || !item.matchesBody(body)) {
			continue
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		if !store.current.Verified() || store.current.generation != item.generation {
			break
		}
		g.pending = slices.Delete(g.pending, i, i+1)
		return item.target.session, item.through, item.rewrite, true
	}
	return "", proto.LarkLetThrough{}, nil, false
}

func (g *GrantStore) prune(now time.Time) {
	g.pending = slices.DeleteFunc(g.pending, func(v grant) bool { return !now.Before(v.until) })
}

func (g *GrantStore) Clear() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending = nil
}

func (g *GrantStore) Pending() []proto.LarkLetThrough {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]proto.LarkLetThrough, len(g.pending))
	for i, v := range g.pending {
		out[i] = v.through
	}
	return out
}
