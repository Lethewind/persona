package rulebooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Managed rulebook views (docs/assistant/rulebooks.md): a rulebook with materialize.enabled has a read-only copy on
// one computer, written by that computer's node (assistant.view_materialize, node/view_materialize.go) into the files
// its own configuration names for the target slug; the manager never sends a path. A copy follows the rulebook three
// ways, none of which calls a model:
//
//   - a write or a withdrawal schedules a push, rulebookViewDebounce later, so a burst of writes is one push;
//   - every rulebookViewCheckEvery the enabled rulebooks are rendered again, and one whose digest moved (a rule's
//     expires_at passed) is pushed; the first pass, at start, pushes each once, which the node skips when its file
//     already holds that digest;
//   - a push to a computer that is offline is kept as pending, and sent again when its node connects again.

var (
	// rulebookViewDebounce is how long after a rulebook's last change its view is pushed. A var for tests.
	rulebookViewDebounce = 2 * time.Second
	// rulebookViewCheckEvery is how often the views are checked for rules that expired. A var for tests.
	rulebookViewCheckEvery = 15 * time.Minute
)

// rulebookViewTimeout bounds one push.
const rulebookViewTimeout = 30 * time.Second

// Why a view is pushed: the commit message and the node's log say it.
const (
	rulebookViewChange    = "change"
	rulebookViewExpiry    = "expiry"
	rulebookViewReconnect = "reconnect"
)

// rulebookViews is the views' state: the debounce timers, what each computer was last sent, and the pushes waiting
// for a computer to connect again. It lives in memory: a manager that restarts pushes each view once more, which
// costs a node nothing when its file already holds it.
type rulebookViews struct {
	mu      sync.Mutex
	timers  map[string]*time.Timer         // rulebook slug → its pending debounced push
	sent    map[string]string              // rulebook slug → the digest of what its computer last confirmed
	pending map[string]map[string]struct{} // machine → rulebook slugs to push when it connects again
	conn    map[string]time.Time           // machine → when its node's current connection began, as last listed
	pushing sync.Mutex                     // one push at a time: two for one rulebook must not cross
	// push replaces pushRulebookView in tests; nil in production.
	push func(ctx context.Context, slug, reason string, force bool)
}

// pushView pushes rulebook slug's view (pushRulebookView, or the test's push).
func (c *Component) pushView(ctx context.Context, slug, reason string, force bool) {
	c.views.mu.Lock()
	push := c.views.push
	c.views.mu.Unlock()
	if push != nil {
		push(ctx, slug, reason, force)
		return
	}
	c.pushRulebookView(ctx, slug, reason, force)
}

// rulebookViewChanged schedules a push of rulebook slug's view, rulebookViewDebounce from now: called after each
// managed write or withdrawal, and when the rulebooks setting changes.
func (c *Component) rulebookViewChanged(slug string) {
	if slug == "" {
		return
	}
	v := &c.views
	v.mu.Lock()
	defer v.mu.Unlock()
	if !c.host.Running() && v.push == nil {
		return // not running (Run): the first check pushes every view when it starts
	}
	if v.timers == nil {
		v.timers = map[string]*time.Timer{}
	}
	if t := v.timers[slug]; t != nil {
		t.Reset(rulebookViewDebounce)
		return
	}
	v.timers[slug] = time.AfterFunc(rulebookViewDebounce, func() {
		v.mu.Lock()
		delete(v.timers, slug)
		v.mu.Unlock()
		ctx := c.host.RunCtx()
		if ctx.Err() != nil {
			return
		}
		c.pushView(ctx, slug, rulebookViewChange, true)
	})
}

// rulebookViewsChanged schedules a push of every rulebook's view (the rulebooks setting changed: a target, a
// computer or the rules' order may be new).
func (c *Component) rulebookViewsChanged(ctx context.Context) {
	for _, cfg := range c.LoadRulebooks(ctx) {
		if cfg.Materialize.Enabled {
			c.rulebookViewChanged(cfg.Slug)
		}
	}
}

// ViewLoop checks the views every rulebookViewCheckEvery until ctx ends, first at once.
func (c *Component) ViewLoop(ctx context.Context) {
	t := time.NewTicker(rulebookViewCheckEvery)
	defer t.Stop()
	for {
		c.checkRulebookViews(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkRulebookViews renders each enabled rulebook again and pushes the ones whose digest is not what their computer
// last confirmed: a rule that expired since, or a view never sent by this manager.
func (c *Component) checkRulebookViews(ctx context.Context) {
	for _, cfg := range c.LoadRulebooks(ctx) {
		if ctx.Err() != nil {
			return
		}
		if cfg.Materialize.Enabled {
			c.pushView(ctx, cfg.Slug, rulebookViewExpiry, false)
		}
	}
}

// ViewsListed takes a node's session list: when its connection is a new one, the views waiting for that
// computer are pushed.
func (c *Component) ViewsListed(ctx context.Context, d assistantwire.DeviceSessions) {
	if d.MachineID == "" || d.Connected.IsZero() {
		return
	}
	v := &c.views
	v.mu.Lock()
	if v.conn == nil {
		v.conn = map[string]time.Time{}
	}
	fresh := !d.Connected.Equal(v.conn[d.MachineID])
	v.conn[d.MachineID] = d.Connected
	var slugs []string
	if fresh {
		for slug := range v.pending[d.MachineID] {
			slugs = append(slugs, slug)
		}
		delete(v.pending, d.MachineID)
	}
	v.mu.Unlock()
	if len(slugs) == 0 {
		return
	}
	go func() {
		for _, slug := range slugs {
			c.pushView(context.WithoutCancel(ctx), slug, rulebookViewReconnect, true)
		}
	}()
}

// rulebookViewDigest is what identifies a view as sent: its computer, target and both texts.
func rulebookViewDigest(machine, target string, r assistantwire.RulebookRender) string {
	h := sha256.New()
	for _, part := range []string{machine, target, r.ActiveSHA256, r.HistoryMarkdown} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// pushRulebookView renders rulebook slug and has its computer write it, unless (force false) the computer already
// confirmed this very view. A computer that is offline gets it when it connects again (ViewsListed).
func (c *Component) pushRulebookView(ctx context.Context, slug, reason string, force bool) {
	cfg, ok := c.rulebook(ctx, slug)
	if !ok || !cfg.Materialize.Enabled || cfg.Materialize.MachineID == "" || cfg.Materialize.TargetSlug == "" {
		return
	}
	c.views.pushing.Lock()
	defer c.views.pushing.Unlock()
	machine := string(cfg.Materialize.MachineID)
	// The owner's personal rules go only to the owner's own computer (as ownersPersonal decides for conversations).
	personal := machine == c.host.OwnMachine(ctx)
	entries, err := c.Entries(ctx, slug, personal)
	if err != nil {
		c.host.Logf("rulebooks: view of %s not rendered: %v", slug, err)
		return
	}
	c.sendRulebookView(ctx, cfg, entries, time.Now(), reason, force)
}

// sendRulebookView renders cfg from entries at now and has its computer write it, unless (force false) the computer
// already confirmed this very view; one the computer cannot be reached for is kept as pending. The caller holds
// views.pushing.
func (c *Component) sendRulebookView(ctx context.Context, cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time, reason string, force bool) {
	v := &c.views
	slug, machine := cfg.Slug, string(cfg.Materialize.MachineID)
	r := Render(cfg, entries, now)
	digest := rulebookViewDigest(machine, cfg.Materialize.TargetSlug, r)
	v.mu.Lock()
	same := v.sent[slug] == digest
	v.mu.Unlock()
	if same && !force {
		return
	}
	req := assistantwire.ViewMaterializeRequest{
		TargetSlug:      cfg.Materialize.TargetSlug,
		Rev:             int64(len(entries)), // the ledger only grows: each write or withdrawal adds a record
		ActiveMarkdown:  r.ActiveMarkdown,
		ActiveSHA256:    r.ActiveSHA256,
		HistoryMarkdown: r.HistoryMarkdown,
		Reason:          reason,
	}
	cctx, cancel := context.WithTimeout(ctx, rulebookViewTimeout)
	defer cancel()
	var res assistantwire.ViewMaterializeResponse
	err := c.host.NodeCall(cctx, machine, assistantwire.MethodViewMaterialize, req, &res)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		if rulebookViewOffline(err) {
			if v.pending == nil {
				v.pending = map[string]map[string]struct{}{}
			}
			if v.pending[machine] == nil {
				v.pending[machine] = map[string]struct{}{}
			}
			v.pending[machine][slug] = struct{}{}
			return
		}
		c.host.Logf("rulebooks: view of %s not written on its computer: %v", slug, err)
		return
	}
	if v.sent == nil {
		v.sent = map[string]string{}
	}
	v.sent[slug] = digest
	if res.ManualEditOverwritten {
		c.host.Logf("rulebooks: view of %s had been edited by hand; the edit was kept as %s", slug, res.BackupPath)
	}
	if res.GitError != "" {
		c.host.Logf("rulebooks: view of %s written, not committed (%s): %s", slug, res.GitError, res.GitErrorMessage)
	}
}

// materializeRulebookNow synchronously pushes cfg's current rendered view under views.pushing
// and updates views.sent[slug] so subsequent ViewLoop ticks recognize the restored state and never revert it.
func (c *Component) materializeRulebookNow(ctx context.Context, cfg assistantwire.RulebookConfig, reason string) error {
	if !cfg.Materialize.Enabled || cfg.Materialize.MachineID == "" || cfg.Materialize.TargetSlug == "" {
		return nil
	}
	c.views.pushing.Lock()
	defer c.views.pushing.Unlock()
	slug, machine := cfg.Slug, string(cfg.Materialize.MachineID)
	c.views.mu.Lock()
	if t := c.views.timers[slug]; t != nil {
		t.Stop()
		delete(c.views.timers, slug)
	}
	c.views.mu.Unlock()
	personal := machine == c.host.OwnMachine(ctx)
	entries, err := c.Entries(ctx, slug, personal)
	if err != nil {
		c.views.mu.Lock()
		delete(c.views.sent, slug)
		c.views.mu.Unlock()
		return err
	}
	r := Render(cfg, entries, time.Now())
	digest := rulebookViewDigest(machine, cfg.Materialize.TargetSlug, r)
	req := assistantwire.ViewMaterializeRequest{
		TargetSlug:      cfg.Materialize.TargetSlug,
		Rev:             int64(len(entries)),
		ActiveMarkdown:  r.ActiveMarkdown,
		ActiveSHA256:    r.ActiveSHA256,
		HistoryMarkdown: r.HistoryMarkdown,
		Reason:          reason,
	}
	cctx, cancel := context.WithTimeout(ctx, rulebookViewTimeout)
	defer cancel()
	var res assistantwire.ViewMaterializeResponse
	if err := c.host.NodeCall(cctx, machine, assistantwire.MethodViewMaterialize, req, &res); err != nil {
		c.views.mu.Lock()
		delete(c.views.sent, slug)
		if rulebookViewOffline(err) {
			if c.views.pending == nil {
				c.views.pending = map[string]map[string]struct{}{}
			}
			if c.views.pending[machine] == nil {
				c.views.pending[machine] = map[string]struct{}{}
			}
			c.views.pending[machine][slug] = struct{}{}
			c.views.mu.Unlock()
			c.host.Logf("rulebooks: view of %s deferred after %s (target %s offline): %v", slug, reason, machine, err)
			return nil
		}
		c.views.mu.Unlock()
		c.host.Logf("rulebooks: view of %s not materialized after %s on %s (PG committed; ViewLoop will retry): %v", slug, reason, machine, err)
		return nil
	}
	c.views.mu.Lock()
	if c.views.sent == nil {
		c.views.sent = map[string]string{}
	}
	c.views.sent[slug] = digest
	if c.views.pending != nil {
		delete(c.views.pending[machine], slug)
	}
	c.views.mu.Unlock()
	return nil
}

// rulebookViewOffline says whether err is a push that did not reach its computer, to send again when it connects.
func rulebookViewOffline(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) ||
		errors.Is(err, assistantwire.ErrNoDevice) || errors.Is(err, rpc.ErrNotSent) ||
		errors.Is(err, rpc.ErrClosed) || errors.Is(err, rpc.ErrSuspended) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == assistantwire.CodeMachineOffline || re.Code == assistantwire.CodeNoDevice || re.Code == proto.CodeNoMachine) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "offline") || strings.Contains(msg, "no machine") || strings.Contains(msg, "no assistant machine")
}
