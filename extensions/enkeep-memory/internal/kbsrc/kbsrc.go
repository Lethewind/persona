// Package kbsrc is the curator's only way to the knowledge base: the six kb.* methods of the extension protocol
// (docs/extensions.md "Knowledge base RPC"). Hub calls them over the extension's connection; Fixture answers them
// from a directory of synthetic data, for tests and dry runs; DryRun wraps either and keeps writes to itself.
package kbsrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Source is what the curator reads and writes.
type Source interface {
	List(ctx context.Context, kind string) ([]wire.KBEntry, error)
	Get(ctx context.Context, kind, id string) (wire.KBDetail, error)
	Day(ctx context.Context, chat, day string) (wire.KBDayResult, error)
	// Recent is what came in from every source in [since, until) (until zero: now), across kinds (kb.recent).
	Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error)
	// Update writes and returns the previous value of each field written (kb.update's before).
	Update(ctx context.Context, p wire.KBUpdateParams) (map[string]json.RawMessage, error)
	Owner(ctx context.Context) (wire.KBOwner, error)
}

// ErrNotFound is an entity or day that is not there.
var ErrNotFound = errors.New("not found")

// ErrReadRefused: the platform explicitly refused reading one entity or conversation (for example,
// bad_request for a private logical segment, forbidden/permission_denied, refused, or conversation_deleted).
// Distinct from transient network, timeout, or offline errors so callers can skip the refused unit, count it
// visibly, and continue processing other units without failing the whole pass.
var ErrReadRefused = errors.New("read refused")

// Conflict: the write touched a field the user or another extension holds; nothing was written. It is a question
// for the user, never retried.
type Conflict struct{ Holders map[string]string }

func (c *Conflict) Error() string {
	var parts []string
	for f, h := range c.Holders {
		who := "你"
		if h != "user" {
			who = "扩展 " + strings.TrimPrefix(h, "ext:")
		}
		parts = append(parts, f+"（"+who+"）")
	}
	sort.Strings(parts)
	return "这些字段被锁着，没有写：" + strings.Join(parts, "、")
}

// Meta is the part of an entity's metadata the curator uses; the rest of meta.json is kept as raw JSON.
type Meta struct {
	ID         string    `json:"id"`
	Slug       string    `json:"slug"`
	Source     string    `json:"source"`
	SourceID   string    `json:"source_id,omitempty"`
	Kind       string    `json:"kind"` // chats: dm | group | bot | mail; projects: short | long
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	People     []string  `json:"people"`
	Chats      []string  `json:"chats"`
	Projects   []string  `json:"projects"`
	Aliases    []string  `json:"aliases"`
	Dirs       []string  `json:"dirs,omitempty"`
	Mine       bool      `json:"mine"`
	Note       string    `json:"note"`
	Importance string    `json:"importance"`
	Relevance  int       `json:"relevance"`
	Tags       []string  `json:"tags"`
	Pinned     string    `json:"pinned"`
	Locked     []string  `json:"locked_fields"`
	LastAt     time.Time `json:"last_at"`
	MergedInto string    `json:"merged_into"`
	// The owner's flags at the source (nwverse/persona#1261 "Chat flags and document signals"): muted (a source's
	// automatic muting of large groups included), collapsed (folded away), done (marked done). Absent on a hub that
	// does not report them.
	Muted     bool `json:"muted"`
	Collapsed bool `json:"collapsed"`
	Done      bool `json:"done"`
	// Code is the design's source code (S1…S11) for the curator's own sources (internal/sources), and Origin how
	// an entry from it starts (entry.Origin: self_report for "about me", handwritten for memory files); empty for
	// the knowledge base's own entities.
	Code string `json:"code,omitempty"`
	// Space is the assistant space the unit was said in ("": the main space): entries from it carry it as their
	// origin space, with the space's default categories (0.2.0-beta.40).
	Space       string `json:"space,omitempty"`
	SpaceDomain string `json:"space_domain,omitempty"`
	Origin      string `json:"origin,omitempty"`
	// Single-file entity fields (docs, meetings, events) and recording provenance/version fields.
	Title          string    `json:"title,omitempty"`
	URL            string    `json:"url,omitempty"`
	Where          string    `json:"where,omitempty"`
	At             time.Time `json:"at,omitempty"`
	Content        string    `json:"content,omitempty"`
	Signals        []string  `json:"signals,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	Updated        time.Time `json:"updated,omitempty"`
	Revision       int64     `json:"revision,omitempty"`
	MinutesVersion int       `json:"minutes_version,omitempty"`
	SourceRev      string    `json:"source_rev,omitempty"`
	Attendees      []string  `json:"attendees,omitempty"`
	// KB completeness envelope fields (Contract 1, all optional for older Hub compatibility).
	BodyState           string `json:"body_state,omitempty"`
	BodyBytes           int    `json:"body_bytes,omitempty"`
	BodyFetchedAt       string `json:"body_fetched_at,omitempty"`
	BodySourceUpdatedAt string `json:"body_source_updated_at,omitempty"`
	ModifiedAt          string `json:"modified_at,omitempty"`
}

// DecodeMeta reads an entity's metadata.
func DecodeMeta(d wire.KBDetail) Meta {
	var m Meta
	_ = json.Unmarshal(d.Meta, &m)
	if m.ID == "" {
		m.ID = d.ID
	}
	if m.Name == "" && m.Title != "" {
		m.Name = m.Title
	}
	return m
}

// AggregateRecentSource marks a Source whose Recent/RecentForKinds bounds each RPC via ReadHooks.
type AggregateRecentSource interface{ PerRPCBoundedRecent() }

// PerPageBoundedList marks a Source whose List bounds each page individually via ReadHooks.
type PerPageBoundedList interface{ PerPageBoundedList() }

// PerPageBoundedDay marks a Source whose Day bounds each page individually via ReadHooks.
type PerPageBoundedDay interface{ PerPageBoundedDay() }

// DayCall invokes src.Day, wrapping it in RunRPC when src does not bound pages itself.
func DayCall(ctx context.Context, src Source, chat, day string) (wire.KBDayResult, error) {
	if _, ok := src.(PerPageBoundedDay); ok {
		return src.Day(ctx, chat, day)
	}
	return RunRPC(ctx, "kb.day", true, func(c context.Context) (wire.KBDayResult, error) {
		return src.Day(c, chat, day)
	})
}

// ReadHooks carries per-RPC/source bounding, pause/yield checks, checkpoints, and timing logs.
type ReadHooks struct {
	RunRPC     func(ctx context.Context, kind string, required bool, fn func(context.Context) error) error
	RunSource  func(ctx context.Context, kind string, required bool, fn func(context.Context) error) error
	CheckYield func(ctx context.Context) error
	Logf       func(format string, args ...any)
	LoadSource func(key string, dst any) bool
	SaveSource func(key string, val any)
}

type readHooksKey struct{}
type pageCountKey struct{}

// WithReadHooks attaches h to ctx for composite Stage-1 reads.
func WithReadHooks(ctx context.Context, h ReadHooks) context.Context {
	return context.WithValue(ctx, readHooksKey{}, h)
}

func hooksOf(ctx context.Context) (h ReadHooks) {
	if ctx != nil {
		h, _ = ctx.Value(readHooksKey{}).(ReadHooks)
	}
	return h
}

// RunRPC executes one bounded platform call via ReadHooks and counts pages for RunSource.
func RunRPC[T any](ctx context.Context, kind string, required bool, fn func(context.Context) (T, error)) (out T, err error) {
	if ctx != nil {
		if n, _ := ctx.Value(pageCountKey{}).(*int); n != nil {
			*n++
		}
	}
	if h := hooksOf(ctx); h.RunRPC != nil {
		err = h.RunRPC(ctx, kind, required, func(c context.Context) error { out, err = fn(c); return err })
		return out, err
	}
	return fn(ctx)
}

// RunSource bounds one multi-page source under its aggregate source ceiling and counts its RunRPC calls.
func RunSource[T any](ctx context.Context, kind string, required bool, fn func(context.Context) (T, error)) (out T, pages int, err error) {
	pctx := context.WithValue(ctx, pageCountKey{}, &pages)
	if h := hooksOf(pctx); h.RunSource != nil {
		err = h.RunSource(pctx, kind, required, func(c context.Context) error {
			out, err = fn(c)
			return err
		})
		return out, pages, err
	}
	out, err = fn(pctx)
	return out, pages, err
}

// LoadSourceCheckpoint restores a saved Stage-1 source payload when available.
func LoadSourceCheckpoint(ctx context.Context, key string, dst any) bool {
	h := hooksOf(ctx)
	return h.LoadSource != nil && h.LoadSource(key, dst)
}

// SaveSourceCheckpoint atomically persists a Stage-1 source payload.
func SaveSourceCheckpoint(ctx context.Context, key string, val any) {
	if h := hooksOf(ctx); h.SaveSource != nil {
		h.SaveSource(key, val)
	}
}

type yieldError struct{ err error }

func (e yieldError) Error() string { return e.err.Error() }
func (e yieldError) Unwrap() error { return e.err }

// IsYieldError reports whether err came from a CheckYield hook (pause, suspend, or cancellation).
func IsYieldError(err error) bool {
	var y yieldError
	return errors.As(err, &y)
}

// CheckYield checks pause, cancellation, and host-pressure yield via ReadHooks.
func CheckYield(ctx context.Context) error {
	if h := hooksOf(ctx); h.CheckYield != nil {
		if err := h.CheckYield(ctx); err != nil {
			return yieldError{err: err}
		}
		return nil
	}
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

// Logf emits a content-free per-source timing line via ReadHooks when installed.
func Logf(ctx context.Context, format string, args ...any) {
	if h := hooksOf(ctx); h.Logf != nil {
		h.Logf(format, args...)
	}
}

// RecentForKinds queries src for kinds (empty means all), bounding non-aggregate sources as one kb.recent RPC.
func RecentForKinds(ctx context.Context, src Source, since, until time.Time, kinds []string) ([]wire.KBEntry, error) {
	if err := CheckYield(ctx); err != nil {
		return nil, err
	}
	call := func(c context.Context) ([]wire.KBEntry, error) {
		if len(kinds) == 0 {
			return src.Recent(c, since, until)
		}
		if kr, ok := src.(interface {
			RecentForKinds(context.Context, time.Time, time.Time, []string) ([]wire.KBEntry, error)
		}); ok {
			return kr.RecentForKinds(c, since, until, kinds)
		}
		raw, err := src.Recent(c, since, until)
		return slices.DeleteFunc(slices.Clone(raw), func(e wire.KBEntry) bool { return !slices.Contains(kinds, e.Kind) }), err
	}
	if _, perRPC := src.(AggregateRecentSource); perRPC {
		return call(ctx)
	}
	t0 := time.Now()
	out, err := RunRPC(ctx, "kb.recent", true, call)
	Logf(ctx, "source=kb.recent count=%d elapsed=%.2fs", len(out), time.Since(t0).Seconds())
	return out, err
}

// Hub is the knowledge base over the extension's connection to the hub. Ext is the extension's id: its person
// profiles are read back under "ext:<id>".
type Hub struct {
	H   *ext.Hub
	Ext string
}

// PerRPCBoundedRecent marks Hub as bounding each KB RPC individually via ReadHooks.
func (Hub) PerRPCBoundedRecent() {}

// PerPageBoundedList marks Hub as bounding each List page individually via ReadHooks.
func (Hub) PerPageBoundedList() {}

// PerPageBoundedDay marks Hub as bounding Day calls via ReadHooks.
func (Hub) PerPageBoundedDay() {}

func (h Hub) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	t0 := time.Now()
	out, pages, err := RunSource(ctx, "kb.list:"+kind, kind != "people", func(c context.Context) (items []wire.KBEntry, err error) {
		for offset := 0; ; {
			if err = CheckYield(c); err != nil {
				return items, err
			}
			r, rerr := RunRPC(c, "kb.list:"+kind, kind != "people", func(rc context.Context) (wire.KBListResult, error) {
				return h.H.KBList(rc, wire.KBListParams{Kind: kind, Limit: 200, Offset: offset})
			})
			if rerr != nil {
				return items, mapErr(rerr)
			}
			items = append(items, r.Items...)
			if r.NextOffset == nil || *r.NextOffset <= offset {
				return dedupe(items), nil
			}
			offset = *r.NextOffset
		}
	})
	Logf(ctx, "source=kb.list:%s count=%d pages=%d elapsed=%.2fs", kind, len(out), pages, time.Since(t0).Seconds())
	return out, err
}

// RecordingRecentChars is the upper bound passed to kb.get(recent_chars) for recordings so retained
// transcript.md remains available as a fallback when minutes, recap, and summary are all absent.
const RecordingRecentChars = 16000

func (h Hub) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	recent := 0
	if kind == "recordings" {
		recent = RecordingRecentChars
	}
	r, err := h.H.KBGet(ctx, wire.KBGetParams{Kind: kind, ID: id, RecentChars: &recent})
	return r.Detail, mapReadErr(err)
}

func (h Hub) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	return h.RecentForKinds(ctx, since, until, nil)
}

// RecentForKinds queries kb.recent restricted to kinds (nil or empty queries all KB kinds). For documents and
// meetings it then asks for what the hub first stored in the window as well (see recentObserved): their own time is
// when they were written, which says nothing of when they reached the knowledge base.
//
// until bounds the plain query, and the by-observed one too unless the caller bounds that alone with
// WithObservedUntil: a daily pass lists chats open-ended (a chat is read by day, whenever it was active since the
// day began) but must list what the hub took in only up to the end of its day.
func (h Hub) RecentForKinds(ctx context.Context, since, until time.Time, kinds []string) ([]wire.KBEntry, error) {
	tBase := time.Now()
	out, basePages, err := RunSource(ctx, "kb.recent", true, func(c context.Context) ([]wire.KBEntry, error) {
		return h.recentPaged(c, recentBase(since, until, kinds), "kb.recent")
	})
	Logf(ctx, "source=kb.recent pages=%d count=%d elapsed=%.2fs", basePages, len(out), time.Since(tBase).Seconds())
	if err != nil {
		return out, err
	}
	obs := observedKindsOf(kinds)
	if len(obs) == 0 {
		return out, nil
	}
	obsUntil := until
	if obsUntil.IsZero() {
		obsUntil, _ = ObservedUntil(ctx)
	}
	tObs := time.Now()
	extra, obsPages, err := RunSource(ctx, "kb.observed", true, func(c context.Context) ([]wire.KBEntry, error) {
		return h.recentObserved(c, since, obsUntil, obs, out)
	})
	Logf(ctx, "source=kb.observed pages=%d count=%d elapsed=%.2fs", obsPages, len(extra), time.Since(tObs).Seconds())
	if err != nil {
		return out, err
	}
	return dedupe(append(out, extra...)), nil
}

type observedUntilKey struct{}

// WithObservedUntil bounds the by-observed part of RecentForKinds to entries the hub took in before until, while the
// plain part keeps the bounds of the call. Without it, a daily pass for a past day (a backfill, a rerun, a pass that
// ran late) would list every document taken in since the day began, and the cap on the newest of them would leave out
// the day's own.
func WithObservedUntil(ctx context.Context, until time.Time) context.Context {
	return context.WithValue(ctx, observedUntilKey{}, until)
}

// ObservedUntil is the bound WithObservedUntil put on ctx.
func ObservedUntil(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(observedUntilKey{}).(time.Time)
	return t, ok
}

func recentBase(since, until time.Time, kinds []string) wire.KBRecentParams {
	p := wire.KBRecentParams{Since: since.UTC().Format(time.RFC3339), Kinds: kinds, Limit: 200}
	if !until.IsZero() {
		p.Until = until.UTC().Format(time.RFC3339)
	}
	return p
}

func (h Hub) recentPaged(ctx context.Context, p wire.KBRecentParams, rpcKind string) (out []wire.KBEntry, err error) {
	for {
		if err = CheckYield(ctx); err != nil {
			return out, err
		}
		var r wire.KBRecentResult
		r, err = RunRPC(ctx, rpcKind, true, func(c context.Context) (wire.KBRecentResult, error) { return h.H.KBRecent(c, p) })
		if err != nil {
			return out, mapErr(err)
		}
		out = append(out, r.Items...)
		if r.NextOffset == nil || *r.NextOffset <= p.Offset {
			return dedupe(out), nil
		}
		p.Offset = *r.NextOffset
	}
}

// ObservedKinds are the kinds listed by when the hub observed them as well as by their own time.
var ObservedKinds = []string{"docs", "meetings"}

func observedKindsOf(kinds []string) []string {
	if len(kinds) == 0 {
		return ObservedKinds
	}
	var out []string
	for _, k := range ObservedKinds {
		if slices.Contains(kinds, k) {
			out = append(out, k)
		}
	}
	return out
}

const (
	// ObservedBackfillCap is the most entries one read adds through the fallback for a hub without by_observed: the
	// newest observed first. It bounds one day's extra reads, so a hub that stored a large import at once cannot
	// flood a day's pass.
	ObservedBackfillCap = 30
	// observedBackfillPages bounds the fallback's kb.list paging (200 entries a page).
	observedBackfillPages = 5
	// observedUnsupportedFor is how long a hub's refusal of by_observed is remembered before it is tried again (the
	// hub may be upgraded meanwhile).
	observedUnsupportedFor = 30 * time.Minute
)

// observedUnsupported remembers the hubs (by connection) that refused by_observed, until when.
var observedUnsupported sync.Map // *ext.Hub to time.Time

func observedRefused(h *ext.Hub) bool {
	v, ok := observedUnsupported.Load(h)
	if !ok {
		return false
	}
	if time.Now().Before(v.(time.Time)) {
		return true
	}
	observedUnsupported.Delete(h)
	return false
}

// recentObserved adds, for documents and meetings, the entries the hub stored in [since, until) although their own
// time is earlier (a document written the day before and synced today). A hub with by_observed lists them by
// kb.recent. A hub before it refuses the parameter (invalid_params); the call is then not repeated for a while and
// kb.list's observed_since stands in for it: bounded (ObservedBackfillCap entries, a few pages) and not repeating
// what base, the plain kb.recent answer, already has. A refusal of that too (a hub even older) adds nothing.
func (h Hub) recentObserved(ctx context.Context, since, until time.Time, kinds []string, base []wire.KBEntry) (extra []wire.KBEntry, err error) {
	if !observedRefused(h.H) {
		p := recentBase(since, until, kinds)
		p.ByObserved = true
		items, rerr := h.recentPaged(ctx, p, "kb.recent(by_observed)")
		if rerr == nil {
			return items, nil
		}
		if !invalidParams(rerr) {
			return nil, rerr
		}
		observedUnsupported.Store(h.H, time.Now().Add(observedUnsupportedFor))
	}
	have := make(map[string]bool, len(base))
	for _, e := range base {
		have[e.Kind+"/"+e.ID] = true
	}
	for _, kind := range kinds {
		offset := 0
		for page := 0; page < observedBackfillPages; page++ {
			if err = CheckYield(ctx); err != nil {
				return nil, err
			}
			var r wire.KBListResult
			r, err = RunRPC(ctx, "kb.list:"+kind+":observed_since", true, func(c context.Context) (wire.KBListResult, error) {
				return h.H.KBList(c, wire.KBListParams{Kind: kind, Limit: 200, Offset: offset, ObservedSince: since.UTC().Format(time.RFC3339)})
			})
			if err != nil {
				if invalidParams(err) {
					return nil, nil
				}
				return nil, mapErr(err)
			}
			for _, e := range r.Items {
				if e.Kind == "" {
					e.Kind = kind
				}
				if have[e.Kind+"/"+e.ID] || (!until.IsZero() && !ObservedAt(e).Before(until)) {
					continue
				}
				have[e.Kind+"/"+e.ID] = true
				extra = append(extra, e)
			}
			if r.NextOffset == nil || *r.NextOffset <= offset {
				break
			}
			offset = *r.NextOffset
		}
	}
	sort.SliceStable(extra, func(i, j int) bool {
		if ti, tj := ObservedAt(extra[i]), ObservedAt(extra[j]); !ti.Equal(tj) {
			return ti.After(tj)
		}
		return extra[i].Kind+"/"+extra[i].ID < extra[j].Kind+"/"+extra[j].ID
	})
	if len(extra) > ObservedBackfillCap {
		extra = extra[:ObservedBackfillCap]
	}
	return extra, nil
}

// ObservedAt is when the hub took an entry in, as kb.list's observed_since reads it: the later of its own time and
// when it was first stored. A body fetched later is not in it: the hub does not list by that time there, so a day that
// put an entry off for it would find no later listing that returns it.
func ObservedAt(e wire.KBEntry) time.Time {
	if e.Seen.After(e.Updated) {
		return e.Seen
	}
	return e.Updated
}

func invalidParams(err error) bool {
	var e *ext.Error
	return errors.As(err, &e) && e.Code == wire.KBErrorCodeInvalidParams
}

func (h Hub) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	r, err := RunRPC(ctx, "kb.day", true, func(c context.Context) (wire.KBDayResult, error) {
		return h.H.KBDay(c, wire.KBDayParams{ID: chat, Day: day})
	})
	return r, mapReadErr(err)
}

func (h Hub) Update(ctx context.Context, p wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	r, err := h.H.KBUpdate(ctx, p)
	return r.Before, mapErr(err)
}

func (h Hub) Owner(ctx context.Context) (wire.KBOwner, error) {
	o, err := h.H.KBOwner(ctx)
	return o, mapErr(err)
}

func mapReadErr(err error) error {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case wire.KBErrorCodeNotFound:
			return ErrNotFound
		case "bad_request", "forbidden", "refused", "conversation_deleted", wire.ErrorCodePermissionDenied:
			return fmt.Errorf("%w (%s): %w", ErrReadRefused, e.Code, err)
		}
	}
	return mapErr(err)
}

func mapErr(err error) error {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case wire.KBErrorCodeNotFound:
			return ErrNotFound
		case wire.KBErrorCodeConflict:
			c := &Conflict{Holders: map[string]string{}}
			var data wire.KBConflict
			if json.Unmarshal(e.Data, &data) == nil && data.Owners != nil {
				c.Holders = data.Owners
			}
			return c
		}
	}
	return err
}

// dedupe drops entries listed twice: paging is not a snapshot, so an entity can move between pages.
func dedupe(in []wire.KBEntry) []wire.KBEntry {
	seen := map[string]bool{}
	out := in[:0]
	for _, e := range in {
		if !seen[e.Kind+"/"+e.ID] {
			seen[e.Kind+"/"+e.ID] = true
			out = append(out, e)
		}
	}
	return out
}

// DryRun reads through to a source and records writes instead of making them.
type DryRun struct {
	Source
	Writes []wire.KBUpdateParams
	// Profiles are the person profiles written, by person id; ProfileWrites every profile write in order.
	Profiles      map[string]*PersonProfile
	ProfileWrites []ProfileWrite
}

func (d *DryRun) Update(_ context.Context, p wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	d.Writes = append(d.Writes, p)
	return map[string]json.RawMessage{}, nil
}
