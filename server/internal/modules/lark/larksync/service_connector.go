package larksync

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Connector returns the knowledge-base connector backed by this sync service's outbox.
func (s *Service) Connector() connectorwire.Connector { return syncConnector{s} }

// syncConnector is the knowledge base's way into what the sync's runs handed over (the outbox): its archive is
// the chat batches by sequence (the knowledge base keeps the cursor), its items the documents and minutes of the last
// week, newest revision of each, and its media a message's attachment, fetched as the binding that read it.
type syncConnector struct{ s *Service }

func (syncConnector) ID() string   { return larksyncwire.ConnectorID }
func (syncConnector) Name() string { return "Lark sync" }

func (syncConnector) Manifest() connectorwire.Manifest {
	return connectorwire.Manifest{Capabilities: []connectorwire.Capability{connectorwire.CapArchive, connectorwire.CapItems, connectorwire.CapStatus}}
}

// Changes are the chat batches after cursor (an outbox sequence, "" the first time), at most limit; next is the last
// one's sequence.
func (c syncConnector) Changes(ctx context.Context, cursor string, limit int) ([]connectorwire.ChatBatch, string, bool, error) {
	store := c.s.host.SyncStore()
	if store == nil {
		return nil, cursor, false, nil
	}
	after, _ := strconv.ParseInt(cursor, 10, 64)
	if limit < 1 {
		limit = changesMost
	}
	rows, err := store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxChat, after, limit)
	if err != nil {
		return nil, cursor, false, err
	}
	var out []connectorwire.ChatBatch
	next := cursor
	for _, r := range rows {
		next = strconv.FormatInt(r.Seq, 10)
		var cb connectorwire.ChatBatch
		if err := json.Unmarshal(r.Payload, &cb); err != nil {
			c.s.host.Logf("lark sync: outbox %d: %v", r.Seq, err)
			continue
		}
		out = append(out, cb)
	}
	return out, next, len(rows) == limit, nil
}

// ArchiveMedia fetches an attachment by its ref ("<binding key>|<message id>|<key>|<kind>") as its binding.
func (c syncConnector) ArchiveMedia(ctx context.Context, ref string) (connectorwire.Media, error) {
	key, _, ok := strings.Cut(ref, "|")
	if !ok || key == "" {
		return connectorwire.Media{}, errNoBinding
	}
	st, err := c.s.load(ctx)
	if err != nil {
		return connectorwire.Media{}, err
	}
	b := st.binding(key)
	if b == nil || !b.authorized() {
		return connectorwire.Media{}, errNoBinding
	}
	app, err := c.s.app(ctx, &st, b.BotID)
	if err != nil {
		return connectorwire.Media{}, err
	}
	reader := c.s.readerOf(c.s.runtime(key))
	if reader == nil {
		return connectorwire.Media{}, errUnavailable
	}
	binding := larksyncwire.Binding{Key: key, BotID: b.BotID, AccountID: b.AccountID, Label: b.Label, Tier: b.Tier, App: app}
	token, _ := c.s.tokenFunc(key)
	data, mime, err := reader.Media(ctx, binding, token, ref, connectorwire.ArchiveMediaMost)
	if err != nil {
		return connectorwire.Media{}, err
	}
	return connectorwire.Media{Mime: mime, Data: data}, nil
}

func (c syncConnector) ItemSource() kbwire.ItemSource { return syncItems(c) }

// syncItems are the connector's items.
type syncItems syncConnector

// Items are the newest revision of every document and minutes handed over in the last week.
func (c syncItems) Items(ctx context.Context) ([]kbwire.Item, error) {
	store := c.s.host.SyncStore()
	if store == nil {
		return nil, nil
	}
	rows, err := store.LarkSyncDocsSince(ctx, c.s.clock().Add(-docsWindow))
	if err != nil {
		return nil, err
	}
	out := make([]kbwire.Item, 0, len(rows))
	for _, r := range rows {
		var it kbwire.Item
		if err := json.Unmarshal(r.Payload, &it); err != nil {
			c.s.host.Logf("lark sync: outbox %d: %v", r.Seq, err)
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// DocTitle is not looked up: the documents come with their titles.
func (syncItems) DocTitle(context.Context, string) string { return "" }

// Status keeps the connector available while any binding can read and projects each binding independently.
func (c syncConnector) Status(ctx context.Context) connectorwire.Status {
	c.s.mu.Lock()
	st, have := c.s.last.clone(), c.s.haveLast
	c.s.mu.Unlock()
	if !have {
		var err error
		if st, err = c.s.load(ctx); err != nil {
			return connectorwire.Status{State: connectorwire.StateError}
		}
	}
	at := c.s.clock()
	n, reauth := 0, 0
	var last connectorwire.Status
	for _, b := range st.bindings {
		if b.pending() {
			continue
		}
		last.SyncHealth = append(last.SyncHealth, st.bindingHealth(b, at)...)
		if !b.Enabled {
			continue
		}
		n++
		if b.Health == larksyncwire.HealthNeedsReauth || !b.authorized() {
			reauth++
		}
		if b.LastRunAt.After(last.LastSync) {
			last.LastSync = b.LastRunAt
		}
		if b.LastIMRunAt.After(last.LastSync) {
			last.LastSync = b.LastIMRunAt
		}
	}
	switch {
	case n == 0:
		last.State = connectorwire.StateNotConfigured
	case reauth == n:
		last.State = connectorwire.StateNotSignedIn
	default:
		last.State = connectorwire.StateOK
	}
	return last
}

// SourceSyncIncidents distinguishes an unavailable settings read from a healthy source.
func (c syncConnector) SourceSyncIncidents(ctx context.Context) ([]connectorwire.SyncIncident, error) {
	st, err := c.s.load(ctx)
	if err != nil {
		return nil, err
	}
	var out []connectorwire.SyncIncident
	at := c.s.clock()
	for _, b := range st.bindings {
		if !b.pending() {
			out = append(out, st.bindingIncidents(b, at)...)
		}
	}
	return out, nil
}

func (st syncState) bindingIncidents(b syncBinding, at time.Time) []connectorwire.SyncIncident {
	var out []connectorwire.SyncIncident
	for _, h := range st.bindingHealth(b, at) {
		out = append(out, connectorwire.SyncIncident{Source: larksyncwire.ConnectorID, Category: connectorwire.SyncCategoryLark, Health: h, OutageSince: b.OutageSince})
	}
	return out
}

func (st syncState) bindingHealth(b syncBinding, at time.Time) []connectorwire.SyncHealth {
	out := bindingSyncHealth(b)
	incremental := st.imPollEnabled() && st.effectiveTier(b) == larksyncwire.TierFull
	for i, h := range out {
		if h.Stage != connectorwire.SyncIncremental {
			continue
		}
		// Credential rejection applies to the entire binding, even if the
		// incremental reader was the first to discover it.
		if !incremental && h.State != connectorwire.SyncReconnect {
			out[i] = h.Disabled()
			out[i].LastP1At = h.LastP1At
		} else {
			out[i] = h.WithElapsed(at, imEvery)
		}
	}
	return out
}

// bindingSyncHealth reads the existing binding. Its legacy health remains authoritative for
// reconnection, including a grant that expires outside a scheduled run.
func bindingSyncHealth(b syncBinding) []connectorwire.SyncHealth {
	subject := connectorwire.SyncSubject(b.Key)
	full, incremental := b.FullSync, b.IncrementalSync
	full.Stage, full.Subject = connectorwire.SyncFull, subject
	incremental.Stage, incremental.Subject = connectorwire.SyncIncremental, subject
	switch {
	case !b.Enabled:
		return []connectorwire.SyncHealth{full.Disabled()}
	case (b.Health == larksyncwire.HealthNeedsReauth || !b.authorized()) && full.State != connectorwire.SyncReconnect && incremental.State != connectorwire.SyncReconnect:
		full.State, full.Code, full.Sustained = connectorwire.SyncReconnect, connectorwire.SyncReadLoginRefused, true
		// Older settings can record a reauthorization requirement without an
		// attempt timestamp. Give it a stable incident identity until reauth.
		if full.FailureSince.IsZero() && b.Health == larksyncwire.HealthNeedsReauth {
			if full.FailureSince = b.AuthFailedAt; full.FailureSince.IsZero() {
				if full.FailureSince = b.LastRunAt; full.FailureSince.IsZero() {
					full.FailureSince = b.AuthorizedAt
				}
			}
		}
	case full.State == "" && incremental.State == "":
		// Settings written before stage health existed still report their last outcome.
		code := syncHealthCode(b.Health)
		if !b.LastRunAt.IsZero() {
			full = full.Observe(b.LastRunAt, 0, code)
		} else if code != "" {
			full.State, full.Code = connectorwire.SyncPartial, code
		}
	}
	var out []connectorwire.SyncHealth
	if full.State != "" {
		out = append(out, full)
	}
	if incremental.State != "" {
		out = append(out, incremental)
	}
	return out
}

func syncHealthCode(health string) connectorwire.SyncReadCode {
	switch health {
	case "", larksyncwire.HealthOK:
		return ""
	case larksyncwire.HealthNeedsReauth:
		return connectorwire.SyncReadLoginRefused
	case larksyncwire.HealthRateLimited:
		return connectorwire.SyncReadRateLimited
	default:
		return connectorwire.SyncReadFailed
	}
}

// Steps of syncBinding.FullFailed and IncrementalFailed besides the resources a run's errors name.
const (
	stepRun     = "run" // the run as a whole: its token, its app, the commit
	stepUnknown = "*"   // not recorded (a failure from an earlier build, or too many to list): only a run that read everything ends it
	stepsMost   = 50
)

// runOutcome is what one run says about the steps of a binding's sync.
type runOutcome struct {
	at        time.Time
	code      connectorwire.SyncReadCode // "" when nothing failed
	partial   bool                       // the budget ran out before everything was read
	failed    []string
	completed []string // steps read to their end
}

// observe updates the health of the run's own stage, and after a full run without a failure the chat runs' too: a full
// run reads their steps as well (chats: the binding reads chats at all).
func (b *syncBinding) observe(imOnly, chats bool, o runOutcome) {
	health, steps, every := &b.FullSync, &b.FullFailed, time.Duration(0)
	if imOnly {
		health, steps, every = &b.IncrementalSync, &b.IncrementalFailed, imEvery
	}
	if o.code != "" {
		first := !health.ActiveFailure()
		*steps = failedSteps(*health, *steps, o)
		*health = health.Observe(o.at, every, o.code)
		if !imOnly && o.code != connectorwire.SyncReadLoginRefused && first && b.NextRunAt.After(o.at) {
			health.FailureSince = b.NextRunAt // a manual failure cannot make the daily slot overdue early
		}
		return
	}
	endFailure(health, steps, every, o)
	if !imOnly && chats && b.IncrementalSync.State != "" {
		endFailure(&b.IncrementalSync, &b.IncrementalFailed, imEvery, o)
	}
}

// endFailure takes a run without a failure into a stage's health. One that read everything is a success. A partial one
// proves only the steps it read to their end: it ends an active failure when no failed step is left, and changes
// nothing otherwise.
func endFailure(health *connectorwire.SyncHealth, steps *[]string, every time.Duration, o runOutcome) {
	if o.partial {
		if !health.ActiveFailure() {
			return
		}
		if *steps = failedSteps(*health, *steps, o); len(*steps) > 0 {
			return
		}
	}
	*steps = nil
	*health = health.Observe(o.at, every, "")
}

// failedSteps are the steps behind a stage's failure after a run: those of before (prev, for the active failure h) that
// it did not read to their end, and those that failed in it.
func failedSteps(h connectorwire.SyncHealth, prev []string, o runOutcome) []string {
	switch {
	case !h.ActiveFailure():
		prev = nil
	case len(prev) == 0:
		prev = []string{stepUnknown}
	}
	var out []string
	for _, step := range prev {
		if !slices.Contains(o.completed, step) {
			out = append(out, step)
		}
	}
	for _, step := range o.failed {
		if !slices.Contains(out, step) {
			out = append(out, step)
		}
	}
	if len(out) > stepsMost {
		return []string{stepUnknown}
	}
	return out
}

// QueueSourceSyncNotices shares the binding settings lock with the sync runner.
func (c syncConnector) QueueSourceSyncNotices(ctx context.Context, at time.Time, build func(connectorwire.SyncNotice) assistantwire.Notification) error {
	store, ok := c.s.host.(interface {
		UpdateSettingWithPushes(context.Context, string, time.Time, func(json.RawMessage) (json.RawMessage, []assistantwire.Notification, error)) error
	})
	if !ok {
		return nil
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.s.loadLocked(ctx)
	if err != nil {
		return err
	}
	return store.UpdateSettingWithPushes(ctx, bindingsKey, at, func(raw json.RawMessage) (json.RawMessage, []assistantwire.Notification, error) {
		var bindings []syncBinding
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &bindings); err != nil {
				return nil, nil, err
			}
		}
		var pushes []assistantwire.Notification
		for i := range bindings {
			binding := &bindings[i]
			if binding.pending() || !binding.Enabled {
				continue
			}
			incidents := st.bindingIncidents(*binding, at)
			notices := connectorwire.SyncNotices(incidents, at, true)
			if len(notices) == 0 {
				continue
			}
			for _, incident := range incidents {
				h := incident.Health
				if h.Stage == connectorwire.SyncFull {
					binding.FullSync.LastP1At = h.LastP1At
				} else {
					binding.IncrementalSync.LastP1At = h.LastP1At
				}
			}
			for _, n := range notices {
				pushes = append(pushes, build(n))
			}
		}
		if len(pushes) == 0 {
			return nil, nil, nil
		}
		next, err := json.Marshal(bindings)
		return next, pushes, err
	})
}
