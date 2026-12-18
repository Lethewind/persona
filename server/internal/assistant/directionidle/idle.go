// Package directionidle implements the periodic "nothing will wake this direction" sweep (#33595 B).
//
// It is the orchestration half of the direction-idle feature: the assistant root gathers the
// facts from its stores through Host and owns the time/settings configuration; this package owns
// the pure selection rule (which leaders are due and what their one line says) and the durable
// per-stretch dedup book. It performs no device I/O of its own; persistence goes through
// platform.Base.Store.
//
//persona:layer library
package directionidle

import (
	"context"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// BookKey is the assistant settings key holding the idle dedup book. The PR has not merged, so no
// migration from the root leader-report book is needed.
const BookKey = "assistant.direction_idle"

// bookKeep is how long a told idle stretch key is remembered.
const bookKeep = 30 * 24 * time.Hour

// Config is the root-resolved sweep configuration. Its fields are unexported so the new
// component adds no exported-field record to the domain ratchet; the root builds it via NewConfig.
type Config struct {
	hours      *int
	quiet      bool
	main       string
	background string
}

// NewConfig builds a Config from the root settings. hours is the raw
// assistant.direction_idle_hours pointer (nil resolves to the default 3).
func NewConfig(hours *int, quiet bool, main, background string) Config {
	return Config{hours: hours, quiet: quiet, main: main, background: background}
}

// Host is the root-owned fact source for the sweep. It embeds platform.Base so Store/Location/
// Logf/Session are supplied by the root Service with no extra root adapter code. A false ok /
// error is fail-closed.
type Host interface {
	platform.Base
	// Leads returns the active direction seat ids; ok=false means the registry could not be read.
	Leads(ctx context.Context) (ids []string, ok bool)
	// Closed reports whether the direction is archived or ended/self-reported done; ok=false is
	// an unreadable direction record (fail closed for that lead).
	Closed(ctx context.Context, lead string) (closed bool, ok bool)
	// Wake returns the direction's wake state; ok=false fails closed.
	Wake(ctx context.Context, lead string, now time.Time) (directionwake.State, bool)
	// LastTurnEnd returns the direction conversation's last turn end; ok=false fails closed.
	LastTurnEnd(ctx context.Context, lead string) (time.Time, bool)
	// Seat returns the direction's display name and space slug (name falls back to the id upstream).
	Seat(ctx context.Context, lead string) (name, space string)
	// Raise queues the one main-conversation line for the stretch, without a phone push.
	Raise(lead, space, key, detail string)
}

// book is keyed by idle@<lead>@<lastTurnEnd> to the time it was told.
type book map[string]time.Time

// loadBook reads the dedup book. A missing key is an empty book; a read error aborts the sweep.
// A nil store (standalone/no database) yields an empty in-process book that is not persisted.
func loadBook(ctx context.Context, h Host) (book, error) {
	st := h.Store()
	if st == nil {
		return book{}, nil
	}
	var b book
	found, err := st.Setting(ctx, BookKey, &b)
	if err != nil {
		return nil, err
	}
	if !found || b == nil {
		b = book{}
	}
	return b, nil
}

// saveBook persists the book; a nil store is a no-op.
func saveBook(ctx context.Context, h Host, b book) error {
	st := h.Store()
	if st == nil {
		return nil
	}
	return st.PutSetting(ctx, BookKey, b)
}

// prune drops keys older than bookKeep and reports whether anything was removed.
func prune(b book, now time.Time) bool {
	changed := false
	for k, at := range b {
		if now.Sub(at) > bookKeep {
			delete(b, k)
			changed = true
		}
	}
	return changed
}

// candidate is one due direction awaiting the dedup book.
type candidate struct {
	lead   string
	space  string
	key    string
	detail string
}

// Run performs one idle sweep. The caller serializes sweeps (the leader-reports run lock) so the
// book read-modify-write needs no mutex. All time is injected. Read failures skip the affected
// direction (or the whole sweep when a shared set/book is unreadable), never notify on uncertainty.
func Run(ctx context.Context, now time.Time, cfg Config, h Host) {
	hours := directionwake.IdleHoursOf(cfg.hours)
	if hours <= 0 || cfg.quiet {
		return
	}
	leads, ok := h.Leads(ctx)
	if !ok || len(leads) == 0 {
		return
	}
	b, err := loadBook(ctx, h)
	if err != nil {
		h.Logf("direction idle: load book: %v", err)
		return
	}
	dirty := prune(b, now)
	var candidates []candidate
	for _, lead := range leads {
		if lead == "" || lead == cfg.main || lead == cfg.background {
			continue // main/background are not directions
		}
		closed, loaded := h.Closed(ctx, lead)
		if !loaded {
			continue // archive/direction record unreadable: fail closed for this lead
		}
		if closed {
			continue // archived or ended/self-reported complete
		}
		wake, wakeOK := h.Wake(ctx, lead, now)
		if !wakeOK || !wake.FullyEmpty() {
			continue
		}
		last, lastOK := h.LastTurnEnd(ctx, lead)
		if !lastOK || !directionwake.IdleDue(last, now, hours) {
			continue
		}
		if _, told := b[directionwake.IdleKey(lead, last)]; told {
			continue
		}
		name, space := h.Seat(ctx, lead)
		if name == "" {
			name = lead
		}
		key := directionwake.IdleKey(lead, last)
		b[key] = now
		dirty = true
		candidates = append(candidates, candidate{
			lead: lead, space: space, key: key,
			detail: clipIdle(name + " · idle " + strconv.Itoa(int(now.Sub(last).Hours())) + "h"),
		})
	}
	if dirty {
		if err := saveBook(ctx, h, b); err != nil {
			h.Logf("save direction idle book: %v (not told: they would be told again)", err)
			return // write failed: do not raise, so it is retried next sync
		}
	}
	for _, c := range candidates {
		h.Raise(c.lead, c.space, c.key, c.detail)
	}
}

// clipIdle bounds the one-line detail. It is a local primitive so the package needs no root import.
func clipIdle(s string) string {
	const max = 200
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
