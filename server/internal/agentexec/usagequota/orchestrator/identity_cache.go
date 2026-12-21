package orchestrator

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

// Identity is the non-secret signed-in account identity a local status probe
// reports for one Antigravity wrapper or companion: display name, plan and the
// opaque hashed account key. It carries no credentials. Its fields are
// unexported so the application package does not expose a mutable record; build
// one with NewIdentity and read it through the accessors.
type Identity struct {
	name       string
	plan       string
	accountKey string
}

// NewIdentity builds an Identity from the probe's non-secret fields.
func NewIdentity(name, plan, accountKey string) Identity {
	return Identity{name: name, plan: plan, accountKey: accountKey}
}

// Name is the display name the local status probe reported.
func (id Identity) Name() string { return id.name }

// Plan is the subscription tier the local status probe reported.
func (id Identity) Plan() string { return id.plan }

// AccountKey is the opaque hashed account key.
func (id Identity) AccountKey() string { return id.accountKey }

// usable reports whether a cached identity carries enough to label a reading:
// a display name or an account key. A plan alone is not an identity.
func (id Identity) usable() bool {
	return id.name != "" || id.accountKey != ""
}

// IdentityLoader probes the local signed-in identity. The node binds this to
// its status reader; domain tests supply a fake with a call counter.
type IdentityLoader func() (Identity, bool)

// IdentityCache is the clock-injected single-entry TTL cache for one local
// identity probe. It reproduces the node's status-cache state machine without
// importing node: a fresh entry (including across a backward wall-clock step,
// see usagequota.Fresh) is served without calling the loader; a stale or
// future-stamped entry re-probes and the result, including a failed/empty
// probe, is remembered for the TTL so a broken probe is not retried every round.
//
// The zero value is not ready; use NewIdentityCache.
type IdentityCache struct {
	mu      sync.Mutex
	at      time.Time
	checked bool
	value   Identity
}

// NewIdentityCache returns an empty identity cache.
func NewIdentityCache() *IdentityCache { return &IdentityCache{} }

// Get returns the cached identity when it is fresh, otherwise it calls load,
// stamps the probe at now and remembers the outcome. The returned bool is the
// loader's ok on a refresh and the cached identity's usability on a hit,
// matching the node's historical cachedAgyUserStatus contract.
func (c *IdentityCache) Get(now time.Time, ttl time.Duration, load IdentityLoader) (Identity, bool) {
	c.mu.Lock()
	if c.checked && usagequota.Fresh(c.at, now, ttl) {
		value := c.value
		c.mu.Unlock()
		return value, value.usable()
	}
	c.mu.Unlock()

	value, ok := load()

	c.mu.Lock()
	c.at = now
	c.checked = true
	if ok {
		c.value = value
	} else {
		c.value = Identity{}
	}
	c.mu.Unlock()
	return value, ok
}

// Invalidate drops the cached entry so the next Get re-probes.
func (c *IdentityCache) Invalidate() {
	c.mu.Lock()
	c.checked = false
	c.at = time.Time{}
	c.value = Identity{}
	c.mu.Unlock()
}
