package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The assistant.quota_routing setting (docs/assistant/model-profiles.md "Quota routing"): the mode quota routing runs
// in and the scorer's numbers. It is read at each dispatch, so a change applies to the next one with no restart.

// quotaRoutingConfigTTL is how long a read of the setting is reused. A change made through this component replaces the
// copy at once; the term only bounds how late a change written elsewhere is seen.
const quotaRoutingConfigTTL = 15 * time.Second

// quotaRoutingState is what the component keeps for quota routing: the last good read of its setting and the quality
// holds in force.
type quotaRoutingState struct {
	mu sync.Mutex
	// cfg is the last configuration read or written without error (loaded says there is one), at when it was taken
	// and gen a count of the times it was replaced, so a slow read never overwrites a newer write.
	cfg     quotaroute.Config
	loaded  bool
	at      time.Time
	gen     uint64
	quality quotaroute.QualityBook
	// guardrailLevels stores the last observed level by source, pool and guardrail scope.
	guardrailLevels map[string]string
}

// quotaRoutingConfig is the setting resolved over its defaults, reused for quotaRoutingConfigTTL. The store is read
// outside the lock. A read that fails (a database error, a cancelled request) keeps the last good configuration and
// is not remembered, so the next dispatch reads again: an outage never turns a mode the owner set, such as off, back
// into the default. Only with nothing ever read is the answer the default, shadow, in which the earlier chooser
// decides.
func (c *Component) quotaRoutingConfig(ctx context.Context) quotaroute.Config {
	st := &c.quotaRouting
	st.mu.Lock()
	if st.loaded && time.Since(st.at) < quotaRoutingConfigTTL {
		defer st.mu.Unlock()
		return st.cfg
	}
	gen := st.gen
	st.mu.Unlock()
	cfg, err := c.storedQuotaRouting(ctx)
	if err != nil {
		c.host.Logf("quota routing setting: %v", err)
	}
	return st.settle(gen, cfg, err)
}

// settle ends a read of the setting that began at generation gen. Its result becomes the configuration unless the
// read failed or the configuration was replaced meanwhile (a write through PrepareQuotaRouting, or another read): a
// read that began before a write must not bring the older value back.
func (st *quotaRoutingState) settle(gen uint64, cfg quotaroute.Config, err error) quotaroute.Config {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case st.gen != gen && st.loaded: // replaced while this read was out: the newer one stands
	case errors.Is(err, errQuotaRoutingStored):
		// What is stored does not read, and reading it again at once will not help: the last good configuration, or
		// the default, stands for the term.
		if !st.loaded {
			st.cfg = quotaroute.DefaultConfig()
		}
		st.set(st.cfg)
	case err != nil:
		if !st.loaded {
			return quotaroute.DefaultConfig()
		}
	default:
		st.set(cfg)
	}
	return st.cfg
}

// set makes cfg the configuration as of now. The caller holds the lock.
func (st *quotaRoutingState) set(cfg quotaroute.Config) {
	st.cfg, st.loaded, st.at = cfg, true, time.Now()
	st.gen++
}

// errQuotaRoutingStored says the store answered and what it holds is not a quota routing document: a later write
// replaces it. Any other error of storedQuotaRouting is the store's own, and says nothing about what is stored.
var errQuotaRoutingStored = errors.New("the stored quota routing setting does not read")

// storedQuotaRouting is the stored setting laid over the defaults: the defaults alone when nothing is stored, and
// also, next to the error, when the store cannot be read or what is stored does not read (errQuotaRoutingStored).
func (c *Component) storedQuotaRouting(ctx context.Context) (quotaroute.Config, error) {
	cfg := quotaroute.DefaultConfig()
	store := c.host.Store()
	if store == nil {
		return cfg, nil
	}
	if err := ctx.Err(); err != nil {
		return cfg, err // a read under a cancelled request says nothing about what is stored
	}
	var raw json.RawMessage
	found, err := store.Setting(ctx, quotaroute.SettingKey, &raw)
	if err != nil || !found {
		return cfg, err
	}
	saved, err := cfg.Edit(raw)
	if err != nil {
		return cfg, fmt.Errorf("%w: %v", errQuotaRoutingStored, err)
	}
	return saved, nil
}

// QuotaRoutingDocument returns the resolved quota routing setting as JSON for the persona_settings get action: every
// field with its effective value.
func (c *Component) QuotaRoutingDocument(ctx context.Context) (string, error) {
	cfg, err := c.storedQuotaRouting(ctx)
	if err != nil {
		return "", err
	}
	return string(cfg.Document()), nil
}

// QuotaRoutingChange is a validated settings-tool edit of assistant.quota_routing, shaped like TerminalCooldownChange:
// the root package adapts it into its own change type, and validation and persistence stay here.
type QuotaRoutingChange struct {
	before    string
	after     string
	unchanged bool
	cardText  func(l i18n.Lang) string
	apply     func(ctx context.Context) (string, error)
}

func (c *QuotaRoutingChange) Before() string              { return c.before }
func (c *QuotaRoutingChange) After() string               { return c.after }
func (c *QuotaRoutingChange) Unchanged() bool             { return c.unchanged }
func (c *QuotaRoutingChange) CardText(l i18n.Lang) string { return c.cardText(l) }
func (c *QuotaRoutingChange) Apply(ctx context.Context) (string, error) {
	return c.apply(ctx)
}

// PrepareQuotaRouting validates a sparse settings document, lays it over the stored one and prepares the write. The
// fields a document leaves out keep their stored value; an edit that changes nothing is reported unchanged, so it
// raises no approval card.
func (c *Component) PrepareQuotaRouting(ctx context.Context, raw json.RawMessage) (*QuotaRoutingChange, error) {
	store := c.host.Store()
	if store == nil {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	// A stored document that no longer reads is replaced, the defaults standing in for it. A store that cannot be read
	// refuses the edit: laid over the defaults it would drop what is stored.
	saved, err := c.storedQuotaRouting(ctx)
	if err != nil && !errors.Is(err, errQuotaRoutingStored) {
		return nil, err
	}
	unreadable := err != nil
	merged, err := saved.Edit(raw)
	if err != nil {
		return nil, err
	}
	summary := saved.Changes(merged)
	if summary == "" && unreadable {
		// What is stored does not read, so even an edit equal to the defaults is a change: it is written, and says
		// the mode it leaves in force.
		summary = "mode: " + merged.Mode()
	}
	change := &QuotaRoutingChange{before: string(saved.Document()), after: string(merged.Document()), unchanged: summary == ""}
	if change.unchanged {
		return change, nil
	}
	change.cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_quota_routing", i18n.Args{"changes": i18n.Verbatim(summary)})
	}
	change.apply = func(ctx context.Context) (string, error) {
		if err := store.PutSetting(ctx, quotaroute.SettingKey, merged.Document()); err != nil {
			return "", err
		}
		// The written configuration stands at once, and a read still out from before the write is discarded.
		c.quotaRouting.mu.Lock()
		c.quotaRouting.set(merged)
		c.quotaRouting.mu.Unlock()
		return quotaroute.SettingKey + " saved; it applies to the next dispatch", nil
	}
	return change, nil
}
