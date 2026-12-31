// Package commandgate keeps the file-only assistant.command_gate policy (#22620) current: it reads it from the
// manager's config file, keeps the last valid policy when the file is broken, and tells the nodes to drop their cached
// gate when the policy changes, polling the file every few seconds and on SIGHUP (on Unix). The assistant's root
// package implements its Host (docs/server/architecture.md "The assistant root package").
//
//persona:layer application
package commandgate

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Validate checks an optional assistant.command_gate policy against fail-closed invariants.
func Validate(p *proto.CommandGatePolicy) error {
	if p == nil {
		return nil
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("assistant.command_gate: %w", err)
	}
	return nil
}

const defaultReloadInterval = 5 * time.Second

// Host is what the component needs from the rest of the assistant.
type Host interface {
	// ConfigFile is the manager's config file ("": none, and no policy).
	ConfigFile() string
	// ReadPolicy reads the policy from file: the zero policy when the file has none.
	ReadPolicy(file string) (proto.CommandGatePolicy, error)
	// InvalidateLark tells the connected nodes to drop their cached Lark gate.
	InvalidateLark(ctx context.Context) error
	Logf(format string, args ...any)
}

// Component holds the policy cache and runs the reload loop.
type Component struct {
	host           Host
	cache          policyCache[proto.CommandGatePolicy]
	features       policyCache[Features]
	featureChanged func()
	wake           chan struct{}

	syncMu sync.Mutex

	mu       sync.Mutex
	interval time.Duration // 0: defaultReloadInterval
}

// New is the component for host, with the policy read once if there is a config file.
func New(host Host, featureChanged ...func()) *Component {
	c := &Component{host: host, wake: make(chan struct{}, 1), features: policyCache[Features]{keepMissing: true}}
	if len(featureChanged) > 0 {
		c.featureChanged = featureChanged[0]
	}
	if file := host.ConfigFile(); file != "" {
		c.cache.read(file, false, host.ReadPolicy, host.Logf)
		c.features.read(file, false, ReadFeatures, host.Logf)
	}
	return c
}

// WithRejectionNotice installs the owner notice writer before the component is
// shared. Returning false retries the same ID while the rejection is current.
func (c *Component) WithRejectionNotice(write func(context.Context, string) bool) *Component {
	c.cache.writeNotice = write
	return c
}

// UseInterval makes d the reload loop's poll interval (tests); it applies to a loop started after.
func (c *Component) UseInterval(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.interval = d
}

func (c *Component) reloadInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.interval > 0 {
		return c.interval
	}
	return defaultReloadInterval
}

// Policy is the current policy. A change it notices wakes the reload loop, which tells the nodes. A nil component (a
// Service built without New, with no config file) has the zero policy, as the cache's zero value had.
func (c *Component) Policy() proto.CommandGatePolicy {
	if c == nil {
		return proto.CommandGatePolicy{}
	}
	policy, dirty := c.cache.read(c.host.ConfigFile(), false, c.host.ReadPolicy, c.host.Logf)
	if dirty {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	return policy
}

// Sync rereads the settings and notifies the consumers of changed policies. A forced read ignores the file metadata.
func (c *Component) Sync(ctx context.Context, force bool) bool {
	changed := c.syncPolicies(ctx, force)
	c.notifyRejection(ctx)
	return changed
}

// Only the reload loop writes notices, even when a node's Policy read saw the
// edit first. Never hold either lock across the host's feed write.
func (c *Component) notifyRejection(ctx context.Context) {
	cache := &c.cache
	cache.mu.Lock()
	id := cache.noticeID
	if id == "" || cache.notifying {
		cache.mu.Unlock()
		return
	}
	cache.notifying = true
	cache.mu.Unlock()

	sent := cache.writeNotice(ctx, id)

	cache.mu.Lock()
	cache.notifying = false
	if sent && cache.noticeID == id {
		cache.noticeID = ""
	}
	cache.mu.Unlock()
}

func (c *Component) syncPolicies(ctx context.Context, force bool) bool {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()

	c.cache.read(c.host.ConfigFile(), force, c.host.ReadPolicy, c.host.Logf)
	c.features.read(c.host.ConfigFile(), force, ReadFeatures, c.host.Logf)

	_, policyAfter, policyPending := c.cache.pendingBroadcast()
	featBefore, featAfter, featPending := c.features.pendingBroadcast()

	toolSurfaceChanged := featPending && featBefore.ToolSurfaceMode() != featAfter.ToolSurfaceMode()
	if toolSurfaceChanged {
		if c.featureChanged != nil {
			c.featureChanged()
		}
		progressed := featBefore
		progressed.sotaToolSurface = featAfter.sotaToolSurface
		c.features.commitBroadcast(progressed)
		featBefore = progressed
	}
	boundaryChanged := featPending && !featBefore.Boundary().Equal(featAfter.Boundary())
	if !policyPending && !boundaryChanged {
		return toolSurfaceChanged
	}
	if err := c.host.InvalidateLark(ctx); err != nil {
		if policyPending {
			c.cache.deferBroadcast(policyAfter)
		}
		if boundaryChanged {
			c.features.deferBroadcast(featAfter)
		}
		c.host.Logf("assistant: invalidate command gate policy: %v", err)
		return toolSurfaceChanged
	}
	if policyPending {
		c.cache.commitBroadcast(policyAfter)
	}
	if boundaryChanged {
		c.features.commitBroadcast(featAfter)
	}
	return true
}

// Run watches the config file through a lightweight stat poll and SIGHUP (on Unix) until ctx ends.
func (c *Component) Run(ctx context.Context) {
	file := c.host.ConfigFile()
	if file == "" {
		return
	}
	c.cache.read(file, false, c.host.ReadPolicy, c.host.Logf)
	ticker := time.NewTicker(c.reloadInterval())
	defer ticker.Stop()

	sigs := make(chan os.Signal, 1)
	notifyReloadSignals(sigs)
	defer signal.Stop(sigs)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Sync(ctx, false)
		case <-sigs:
			c.Sync(ctx, true)
		case <-c.wake:
			c.Sync(ctx, false)
		}
	}
}

// policyCache caches the policy read from the config file using os.Stat (mtime, size, and inode identity). On read or
// parse failure it fails closed by preserving the last valid policy (or the all-false zero policy before any valid
// read).
type cachedPolicy[T any] interface {
	Clone() T
	Equal(T) bool
	Validate() error
}

type policyCache[T cachedPolicy[T]] struct {
	keepMissing    bool
	writeNotice    func(context.Context, string) bool
	noticeID       string
	notifying      bool
	mu             sync.Mutex
	loaded         bool
	missing        bool
	info           os.FileInfo
	modTime        time.Time
	size           int64
	policy         T
	errSeen        bool
	errInfo        os.FileInfo
	errModTime     time.Time
	errSize        int64
	broadcasted    T
	broadcastedSet bool
	deferred       T
	deferredSet    bool
}

func (c *policyCache[T]) wakeNeededLocked() bool {
	if !c.broadcastedSet || c.policy.Equal(c.broadcasted) {
		return false
	}
	return !c.deferredSet || !c.policy.Equal(c.deferred)
}

func (c *policyCache[T]) read(file string, force bool, readPolicy func(string) (T, error), logf func(string, ...any)) (T, bool) {
	var zero T
	c.mu.Lock()
	defer c.mu.Unlock()
	if file == "" {
		return zero, false
	}
	info, err := os.Stat(file)
	if err != nil {
		if os.IsNotExist(err) {
			if c.keepMissing && c.loaded && !c.missing {
				return c.policy.Clone(), false
			}
			c.loaded, c.missing, c.info, c.modTime, c.size = true, true, nil, time.Time{}, 0
			c.errSeen, c.errInfo = false, nil
			c.noticeID = ""
			c.policy = zero
			if !c.broadcastedSet {
				c.broadcasted, c.broadcastedSet = c.policy.Clone(), true
			}
			return c.policy.Clone(), c.wakeNeededLocked()
		}
		if !c.errSeen {
			c.errSeen = true
			if logf != nil {
				logf("assistant: command_gate stat failed; keeping previous policy")
			}
		}
		return c.policy.Clone(), false
	}
	if !force && c.loaded && !c.missing && c.info != nil &&
		os.SameFile(c.info, info) && c.modTime.Equal(info.ModTime()) && c.size == info.Size() {
		return c.policy.Clone(), c.wakeNeededLocked()
	}
	sameRejection := c.errSeen && c.errInfo != nil &&
		os.SameFile(c.errInfo, info) && c.errModTime.Equal(info.ModTime()) && c.errSize == info.Size()
	if !force && sameRejection {
		return c.policy.Clone(), false
	}
	policy, err := readPolicy(file)
	if err == nil {
		err = policy.Validate()
	}
	if err != nil {
		c.errSeen, c.errInfo, c.errModTime, c.errSize = true, info, info.ModTime(), info.Size()
		if !sameRejection && logf != nil {
			logf("assistant: command_gate reload failed; keeping previous policy")
		}
		wake := c.writeNotice != nil && c.loaded && !sameRejection
		if wake {
			c.noticeID = rand.Text()
		}
		return c.policy.Clone(), wake
	}
	c.loaded, c.missing, c.info, c.modTime, c.size = true, false, info, info.ModTime(), info.Size()
	c.errSeen, c.errInfo = false, nil
	c.noticeID = ""
	c.policy = policy.Clone()
	if !c.broadcastedSet {
		c.broadcasted, c.broadcastedSet = c.policy.Clone(), true
	}
	return c.policy.Clone(), c.wakeNeededLocked()
}

func (c *policyCache[T]) pendingBroadcast() (before, after T, pending bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.broadcastedSet {
		c.broadcasted, c.broadcastedSet = c.policy.Clone(), true
		return before, after, false
	}
	if c.policy.Equal(c.broadcasted) {
		c.deferredSet = false
		return before, after, false
	}
	return c.broadcasted.Clone(), c.policy.Clone(), true
}

func (c *policyCache[T]) commitBroadcast(target T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broadcasted = target.Clone()
	c.broadcastedSet = true
	if c.deferredSet && c.deferred.Equal(target) {
		c.deferredSet = false
	}
}

func (c *policyCache[T]) deferBroadcast(target T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.policy.Equal(target) {
		c.deferred = target.Clone()
		c.deferredSet = true
	}
}

func (c *policyCache[T]) takePendingBroadcast() bool {
	_, _, changed := c.takeBroadcastChange()
	return changed
}

func (c *policyCache[T]) takeBroadcastChange() (before, after T, changed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.broadcastedSet {
		c.broadcasted, c.broadcastedSet = c.policy.Clone(), true
		return before, after, false
	}
	if c.policy.Equal(c.broadcasted) {
		return before, after, false
	}
	before, after = c.broadcasted, c.policy.Clone()
	c.broadcasted = after
	c.deferredSet = false
	return before, after, true
}
