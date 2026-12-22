// Package signals keeps the correction ledger of facet ① and learns from friction: it reads the
// day's words and folded work from the hub, screens them without a model (word lists, folded error counts, cards,
// to-dos, how sessions ended), lets a model decide whether and where to dig, reads only that stretch of tool calls
// and results, and turns what it shows into entries (② mostly, ① and ④ from the user's own words).
//
// It never reads a whole session's tool calls: daily reading asks the hub for folded pages only (fold_work=1), and
// the one unfolded read is the from_seq..through_seq of a dig, at most one folded stretch next to the signal (K17).
// Every dig is kept (State.Digs) with the signal that triggered it, the decision, the bytes read and the entries it
// made; those entries carry the flag "dig:<id>" and evidence inside the stretch, so they point back to it.
//
// Entries are written only through the curator's Observe (Options.Observe), never directly.
package signals

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Options is what a run needs. Hub and Model may be nil: the ledger and the screen then do what they can without
// them (nothing is judged without a model; nothing is read without a hub).
type Options struct {
	Hub   hubapi.Hub
	Model model.Model
	Tier  model.Tier
	Lang  string // the target language of entries
	Loc   *time.Location
	Now   func() time.Time
	Dir   string // the state directory: signals.json is kept there
	// Observe keeps an entry (curate.(*Curator).Observe); it returns the id, or "" when the user deleted the same
	// content before.
	Observe func(e *entry.Entry, run string) string
	Run     string
	Logf    func(format string, args ...any)
	// Workers > 1: up to this many model calls (and segment reads) at once; what they answer is kept in order.
	Workers int
	// Unlocked, when set, runs the reading of the day and every fan-out of calls with the caller's lock released:
	// none of them touches the state (nil: they run as they are).
	Unlocked func(func())
	// Frame, when set, is what the first read of the same day read: the hub is read again and only that is kept
	// (a resumed daily pass). Nil: the day is read as it is, and OnFrame, when set, gets what was read, before any
	// call to the model.
	Frame   *Frame
	OnFrame func(*Frame)
}

// unlocked runs fn through Options.Unlocked.
func (o *Options) unlocked(fn func()) {
	if o.Unlocked != nil {
		o.Unlocked(fn)
		return
	}
	fn()
}

func (o *Options) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

func (o *Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o *Options) loc() *time.Location {
	if o.Loc != nil {
		return o.Loc
	}
	return time.UTC
}

// Result counts what a day's run did.
type Result struct {
	UserMsgs                   int             `json:"user_msgs"`
	Screened                   int             `json:"screened"`    // user messages the correction screen passed to the model
	Corrections                int             `json:"corrections"` // new corrections kept
	Recurrences                int             `json:"recurrences"` // of them, after the entry was effective
	NewEntries                 []string        `json:"new_entries"` // ① entries made from new issues
	Hits                       map[string]int  `json:"hits"`        // signal → screen hits
	Digs                       int             `json:"digs"`        // segments read
	SegmentBytes               int             `json:"segment_bytes"`
	FoldBytes                  int             `json:"fold_bytes"`
	Mined                      []string        `json:"mined"` // entries the digs made or saw again
	Missing                    []string        `json:"missing,omitempty"`
	RefusedBatches             int             `json:"refused_batches,omitempty"`               // correction-judge batches refused by the model (skipped without splitting)
	RefusedSkipped             int             `json:"refused_skipped,omitempty"`               // correction candidates skipped due to model refusal
	SplitCalls                 int             `json:"split_calls,omitempty"`                   // total model calls made inside split trees on unreadable/refusal batches
	Refusals                   []store.Refusal `json:"refusals,omitempty"`                      // content-free refusal/unreadable records for run.Refusals
	DemotedCorrectionsByReason map[string]int  `json:"demoted_corrections_by_reason,omitempty"` // non-owner/relayed/automated corrections downgraded to normal observations, counted by reason
}

// Run does a day: gather, ledger, screen, dig. Call it with the store's lock held.
func Run(ctx context.Context, st *store.State, day string, o Options) (res *Result, retErr error) {
	sd, err := loadSide(o.Dir)
	if err != nil {
		return nil, err
	}
	res = &Result{Hits: map[string]int{}}
	var g *gathered
	o.unlocked(func() { g, err = gather(ctx, o, day, sd) })
	if err != nil {
		return nil, err
	}
	// Once gather succeeds, every later exit must checkpoint the side ledger before the caller can save state.json.
	defer func() {
		saveErr := sd.save(o.Dir)
		if retErr == nil {
			retErr = saveErr
		} else if saveErr != nil {
			retErr = errors.Join(retErr, saveErr)
		}
	}()
	if o.Frame == nil && o.OnFrame != nil {
		o.OnFrame(g.frame())
	}
	res.Missing = g.Missing
	res.FoldBytes = g.FoldBytes
	stats := sd.day(day)
	stats.FoldBytes, stats.Sessions, stats.Cards, stats.FoldsUnknown = g.FoldBytes, len(g.Sessions), len(g.Cards), g.foldsUnknown()
	stats.Asks = g.asks()
	if o.Logf != nil {
		rssKiB, heapAllocKiB, heapInuseKiB := readDiagMemKiB()
		o.logf("signals diag gather: sessions=%d fold_bytes=%d raw_items_bytes=%d max_sess_raw_bytes=%d max_page_raw_bytes=%d nofold_fold_bytes=%d vm_rss_kib=%d heap_alloc_kib=%d heap_inuse_kib=%d",
			len(g.Sessions), g.FoldBytes, g.rawItemsBytes, g.maxSessRawBytes, g.maxPageRawBytes, nofoldFoldBytes(g.Sessions), rssKiB, heapAllocKiB, heapInuseKiB)
	}

	led := &ledger{o: &o, st: st, sd: sd, day: day}
	if err := led.run(ctx, g, res); err != nil {
		return nil, err
	}
	if o.Logf != nil {
		if len(res.DemotedCorrectionsByReason) > 0 {
			o.logf("signals diag ledger: user_msgs=%d user_own_bytes=%d demoted_corrections_by_reason=%v", res.UserMsgs, led.userOwnBytes, res.DemotedCorrectionsByReason)
		} else {
			o.logf("signals diag ledger: user_msgs=%d user_own_bytes=%d", res.UserMsgs, led.userOwnBytes)
		}
	}
	stats.UserMsgs, stats.Screened = res.UserMsgs, res.Screened
	stats.RefusedBatches, stats.RefusedSkipped = res.RefusedBatches, res.RefusedSkipped
	sd.pruneRefused(day)

	hits := screen(g, st, sd.Words, led.found)
	for _, h := range hits {
		res.Hits[h.Signal]++
	}
	stats.AskInfra = res.Hits[entry.SigAskInfra]
	stats.Repeats = res.Hits[entry.SigRepeat]
	if err := dig(ctx, &o, st, g, hits, res); err != nil {
		return nil, err
	}
	stats.Segments, stats.SegmentBytes = res.Digs, res.SegmentBytes
	if o.Logf != nil {
		rssKiB, heapAllocKiB, heapInuseKiB := readDiagMemKiB()
		o.logf("signals diag dig: digs=%d segment_bytes=%d vm_rss_kib=%d heap_alloc_kib=%d heap_inuse_kib=%d",
			res.Digs, res.SegmentBytes, rssKiB, heapAllocKiB, heapInuseKiB)
	}
	return res, nil
}

// readVmRSSKiB reads VmRSS in KiB from /proc/self/status on Linux.
// Returns 0 when unavailable (non-Linux platforms or read/parse error).
func readVmRSSKiB() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		var kb int64
		if _, err := fmt.Sscanf(line, "VmRSS:\t%d kB", &kb); err == nil {
			return kb
		}
	}
	return 0
}

// readDiagMemKiB samples current VmRSS (0 when unavailable) and Go heap
// statistics in KiB. Invoked only at gather end and dig end, never in loops.
func readDiagMemKiB() (vmRSSKiB, heapAllocKiB, heapInuseKiB uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if rss := readVmRSSKiB(); rss > 0 {
		vmRSSKiB = uint64(rss)
	}
	return vmRSSKiB, ms.HeapAlloc / 1024, ms.HeapInuse / 1024
}

// side is what the package keeps beside the state (signals.json in the state directory): the open issues of the
// ledger, when each hand-written memory was first seen, per-day counts for the readings, and the user's own words.
type side struct {
	Issues     map[string]*Issue    `json:"issues"`
	MemorySeen map[string]string    `json:"memory_seen"`
	Days       map[string]*DayStats `json:"days"`
	Words      map[string][]string  `json:"words,omitempty"` // signal → the user's own words for the screen
	// Read: per session, the last seq of a folded page read and the day it was read for; the next day reads on
	// from there (after_seq), keeping some items before it for context.
	Read map[string]Cursor `json:"read,omitempty"`
	// ReadRefusals keeps items failures separately from the successful read cursors.
	ReadRefusals map[string]readRefusal `json:"read_refusals,omitempty"`
	// Refused: correction candidates that were still refused at single-item batch size, keyed by refusedKey
	// (derived solely from session, seq, and timestamp — never from message text) so a later rerun recognizes
	// them as unjudged without storing or hashing any message content.
	Refused map[string]*RefusedCandidate `json:"refused,omitempty"`
}

// RefusedCandidate records a single correction candidate that the model still declined after splitting to one item.
// It carries metadata only (never message text) and marks the candidate as unjudged so a subsequent rerun will
// submit it again (for example after fallback models are configured).
type RefusedCandidate struct {
	ID         string   `json:"id"`
	Day        string   `json:"day"`
	Session    string   `json:"session"`
	Seq        int      `json:"seq"`
	At         string   `json:"at"`
	Models     []string `json:"models,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Cause      string   `json:"cause,omitempty"` // "" = refused; "unreadable" = truncated/unparseable reply
	RecordedAt string   `json:"recorded_at"`
}

// Cursor is where a session's folded page was last read to.
type Cursor struct {
	Seq int    `json:"seq"`
	Day string `json:"day"`
}

// Issue is a kind of new problem the ledger saw: corrections no entry covered, grouped by the model's key. It
// becomes a ① entry once it was seen ≥2 times in ≥2 sessions.
type Issue struct {
	Key         string   `json:"key"`
	Text        string   `json:"text"` // what the user wants of the AI, in the target language
	Corrections []string `json:"corrections"`
	Sessions    []string `json:"sessions"`
	Entry       string   `json:"entry,omitempty"`
	First       string   `json:"first"`
	Sensitive   string   `json:"sensitive,omitempty"`
}

// DayStats are a day's counts, the denominators of the readings and the reading volume.
type DayStats struct {
	UserMsgs       int `json:"user_msgs"`
	Screened       int `json:"screened"`
	Asks           int `json:"asks"` // questions the AI put to the user: cards, and the AI's lines with a question before a user's
	Sessions       int `json:"sessions"`
	Cards          int `json:"cards"`
	AskInfra       int `json:"ask_infra"`
	Repeats        int `json:"repeats"`
	FoldBytes      int `json:"fold_bytes"`
	SegmentBytes   int `json:"segment_bytes"`
	Segments       int `json:"segments"`
	FoldsUnknown   int `json:"folds_unknown"` // folds without error counts (hub without fold metadata): not read as "no errors"
	RefusedBatches int `json:"refused_batches,omitempty"`
	RefusedSkipped int `json:"refused_skipped,omitempty"`
}

const (
	sideFile             = "signals.json"
	refusedRetentionDays = 90  // aligns with default backfill_days; unjudged single-item refusals older than this expire
	refusedMaxEntries    = 500 // hard cap on persisted unjudged refusal records (oldest evicted first)
)

// AsksInRange returns the total non-private ask/decision cards (Cards: main-chat ask_user plus supervisor decision
// cards), total asks (Asks: cards plus conversational questions), and counted days within [from, to] (YYYY-MM-DD,
// inclusive) from signals.json. Missing side files return zeros without error.
func AsksInRange(dir, from, to string) (cards, asks, days int, err error) {
	sd, err := loadSide(dir)
	if err != nil {
		return 0, 0, 0, err
	}
	for d, s := range sd.Days {
		if (from != "" && d < from) || (to != "" && d > to) {
			continue
		}
		cards += s.Cards
		asks += s.Asks
		days++
	}
	return cards, asks, days, nil
}

func loadSide(dir string) (*side, error) {
	sd := &side{}
	if dir != "" {
		b, err := os.ReadFile(filepath.Join(dir, sideFile))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			if err := json.Unmarshal(b, sd); err != nil {
				return nil, fmt.Errorf("%s: %w", sideFile, err)
			}
		}
	}
	if sd.Issues == nil {
		sd.Issues = map[string]*Issue{}
	}
	if sd.MemorySeen == nil {
		sd.MemorySeen = map[string]string{}
	}
	if sd.Days == nil {
		sd.Days = map[string]*DayStats{}
	}
	return sd, nil
}

func (sd *side) save(dir string) error {
	if dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(sd, "", " ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, sideFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, sideFile))
}

func (sd *side) day(day string) *DayStats {
	d := sd.Days[day]
	if d == nil {
		d = &DayStats{}
		sd.Days[day] = d
	}
	return d
}

// AddWord adds the user's own word for a signal's screen (the page calls it).
func AddWord(dir, signal, word string) error {
	sd, err := loadSide(dir)
	if err != nil {
		return err
	}
	if sd.Words == nil {
		sd.Words = map[string][]string{}
	}
	word = strings.TrimSpace(word)
	if word == "" {
		return nil
	}
	for _, w := range sd.Words[signal] {
		if w == word {
			return nil
		}
	}
	sd.Words[signal] = append(sd.Words[signal], word)
	return sd.save(dir)
}

// Stats reads the per-day counts (for the page and the replay).
func Stats(dir string) (map[string]*DayStats, error) {
	sd, err := loadSide(dir)
	if err != nil {
		return nil, err
	}
	return sd.Days, nil
}

// Issues reads the ledger's open and filed issues.
func Issues(dir string) (map[string]*Issue, error) {
	sd, err := loadSide(dir)
	if err != nil {
		return nil, err
	}
	return sd.Issues, nil
}

// Refused returns all pending unjudged correction candidates recorded after single-item model refusal,
// sorted deterministically by day, session, sequence number, and id.
func Refused(dir string) ([]RefusedCandidate, error) {
	sd, err := loadSide(dir)
	if err != nil {
		return nil, err
	}
	out := make([]RefusedCandidate, 0, len(sd.Refused))
	for _, rc := range sd.Refused {
		if rc == nil {
			continue
		}
		cp := *rc
		if len(rc.Models) > 0 {
			cp.Models = append([]string(nil), rc.Models...)
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		if out[i].Session != out[j].Session {
			return out[i].Session < out[j].Session
		}
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// pruneRefused enforces the retention window (refusedRetentionDays relative to the latest curated day) and
// hard entry cap (refusedMaxEntries, evicting oldest entries first) on sd.Refused so unresolvable single-item
// refusals cannot grow signals.json without bound. Entries from currentDay are never expired by age during
// the run that recorded them.
func (sd *side) pruneRefused(currentDay string) {
	if sd == nil || len(sd.Refused) == 0 {
		return
	}
	refDay := currentDay
	for d := range sd.Days {
		if d > refDay {
			refDay = d
		}
	}
	cutoff := ""
	if t, err := time.Parse("2006-01-02", refDay); err == nil {
		cutoff = t.AddDate(0, 0, -refusedRetentionDays).Format("2006-01-02")
	}
	for id, rc := range sd.Refused {
		if rc == nil {
			delete(sd.Refused, id)
			continue
		}
		if cutoff != "" && rc.Day != "" && rc.Day < cutoff && rc.Day != currentDay {
			delete(sd.Refused, id)
		}
	}
	if len(sd.Refused) > refusedMaxEntries {
		ids := make([]string, 0, len(sd.Refused))
		for id := range sd.Refused {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			a, b := sd.Refused[ids[i]], sd.Refused[ids[j]]
			if a.Day != b.Day {
				return a.Day < b.Day
			}
			if a.RecordedAt != b.RecordedAt {
				return a.RecordedAt < b.RecordedAt
			}
			if a.Session != b.Session {
				return a.Session < b.Session
			}
			if a.Seq != b.Seq {
				return a.Seq < b.Seq
			}
			return a.ID < b.ID
		})
		for _, id := range ids[:len(ids)-refusedMaxEntries] {
			delete(sd.Refused, id)
		}
	}
	if len(sd.Refused) == 0 {
		sd.Refused = nil
	}
}

func hash(parts ...string) string {
	h := sha1.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cut(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func uniq(xs []string) []string {
	sort.Strings(xs)
	out := xs[:0]
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}
	return out
}
