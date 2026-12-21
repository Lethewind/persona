// Package codexgoal keeps the durable suppression of Codex goal-sync failures that can never succeed until the
// terminal or thread is brought back (#30083): the terminal process ended, the thread is gone, or the goal row is
// missing.
//
// The ordinary generation dedupe in the assistant's goal-sync book is deliberately in memory: a manager restart does
// one machine reconciliation, and the blue/green hub switches many times a day, so the same dead session could be
// reported again from every new process generation. This document is the durable half of the dedupe (settings KV, no
// migration, same pattern as sentinel recovery): a terminal failure is recorded per machine/session and suppresses
// further RPCs and supervisor signals until the session incarnation changes (the terminal was reopened), a new task
// turn starts, or a sync succeeds again.
//
//persona:layer application
package codexgoal

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettingsKey is the manager setting that holds the document.
const SettingsKey = "assistant.codex_goal_terminal_suppression"

// docLimit bounds the document: one small record per dead session, pruned oldest first when it grows past the cap.
const docLimit = 256

// Store is the manager's settings store, as the assistant's Store offers it.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// record is one suppressed session. Its JSON is the document's, field for field (recordJSON).
type record struct {
	code        assistantwire.GoalSyncErrorCode
	detail      string
	generation  string
	incarnation string
	at          time.Time
	alerted     bool
}

// recordJSON is a record as the settings document stores it.
type recordJSON struct {
	Code        assistantwire.GoalSyncErrorCode `json:"code"`
	Detail      string                          `json:"detail,omitempty"`
	Generation  string                          `json:"generation,omitempty"`
	Incarnation string                          `json:"incarnation,omitempty"`
	At          time.Time                       `json:"at"`
	Alerted     bool                            `json:"alerted,omitempty"`
}

func (r record) MarshalJSON() ([]byte, error) {
	return json.Marshal(recordJSON{Code: r.code, Detail: r.detail, Generation: r.generation, Incarnation: r.incarnation,
		At: r.at, Alerted: r.alerted})
}

func (r *record) UnmarshalJSON(b []byte) error {
	var j recordJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*r = record{code: j.Code, detail: j.Detail, generation: j.Generation, incarnation: j.Incarnation, at: j.At,
		alerted: j.Alerted}
	return nil
}

// doc uses Key for each machine and session pair.
type doc map[string]record

// Key is the document's key of one machine's session.
func Key(machine, session string) string {
	// A NUL separator is valid in memory but PostgreSQL rejects it in JSONB keys.
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(machine)) + "." + enc.EncodeToString([]byte(session))
}

func canonicalKey(key string) string {
	if machine, session, legacy := strings.Cut(key, "\x00"); legacy {
		return Key(machine, session)
	}
	return key
}

// Incarnation is the stable identity of one live Codex session generation. A reopened terminal that resumes the same
// thread id starts a new incarnation (StartedAt); older nodes that do not report it leave it empty, in which case
// suppression stays conservative.
func Incarnation(row proto.Session) string {
	if t := row.StartedAt(); !t.IsZero() {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// Book is the document, cached for the process. The settings key is written only by this manager process, so the
// cache stays coherent; a restart starts empty and reloads the durable document. This keeps the per-agent pre-send
// suppression check off the database. The zero Book is ready to use.
type Book struct {
	// mu serializes read-modify-write of the durable terminal-suppression settings doc.
	mu     sync.Mutex
	doc    doc
	loaded bool
}

// loadLocked returns the process-cached document, loading it from the settings store once. Callers must hold b.mu.
func (b *Book) loadLocked(ctx context.Context, st Store, logf func(string, ...any)) doc {
	if b.loaded {
		return b.doc
	}
	d := doc{}
	if st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, SettingsKey, &d); err != nil {
			logf("codex goal terminal suppression: load: %v", err)
			d = nil // never migrate a partially decoded document
		} else {
			changed := false
			for key, rec := range d {
				if next := canonicalKey(key); next != key {
					if cur, ok := d[next]; !ok || rec.at.After(cur.at) {
						d[next] = rec
					}
					delete(d, key)
					changed = true
				}
			}
			if changed {
				prune(d)
				b.saveLocked(ctx, st, logf, d)
			}
		}
	}
	if d == nil {
		d = doc{}
	}
	b.doc = d
	b.loaded = true
	return d
}

func (b *Book) saveLocked(ctx context.Context, st Store, logf func(string, ...any), d doc) {
	b.doc = d
	b.loaded = true
	if st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(cctx, SettingsKey, d); err != nil {
		logf("codex goal terminal suppression: save: %v", err)
	}
}

// mutate serializes a read-modify-write of the shared document.
func (b *Book) mutate(ctx context.Context, st Store, logf func(string, ...any), mutate func(d doc) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.loadLocked(ctx, st, logf)
	if !mutate(d) {
		return
	}
	prune(d)
	b.saveLocked(ctx, st, logf, d)
}

func prune(d doc) {
	if len(d) <= docLimit {
		return
	}
	type entry struct {
		key string
		at  time.Time
	}
	entries := make([]entry, 0, len(d))
	for k, rec := range d {
		entries = append(entries, entry{k, rec.at})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for _, e := range entries[:len(entries)-docLimit] {
		delete(d, e.key)
	}
}

// Suppressed reports whether the session under key, now at incarnation, is durably suppressed. A changed incarnation
// means the terminal/session was reopened: the stale record is dropped and the caller may sync again. A record that
// predates incarnation capture adopts the incarnation the node now reports, instead of blocking a reopened session
// forever.
func (b *Book) Suppressed(ctx context.Context, st Store, logf func(string, ...any), key, incarnation string) bool {
	key = canonicalKey(key)
	b.mu.Lock()
	d := b.loadLocked(ctx, st, logf)
	rec, ok := d[key]
	b.mu.Unlock()
	if !ok {
		return false
	}
	if rec.incarnation != "" && incarnation != "" && rec.incarnation != incarnation {
		b.mutate(ctx, st, logf, func(d doc) bool {
			cur, ok := d[key]
			if !ok || cur.incarnation != rec.incarnation {
				return false
			}
			delete(d, key)
			return true
		})
		return false
	}
	if rec.incarnation == "" && incarnation != "" {
		b.mutate(ctx, st, logf, func(d doc) bool {
			cur, ok := d[key]
			if !ok || cur.incarnation != "" {
				return false
			}
			cur.incarnation = incarnation
			d[key] = cur
			return true
		})
	}
	return true
}

// Remember records a terminal failure and returns whether this is the first alertable episode for the session (new
// record or a changed terminal class).
func (b *Book) Remember(ctx context.Context, st Store, logf func(string, ...any), key string,
	code assistantwire.GoalSyncErrorCode, detail, generation, incarnation string) bool {
	key = canonicalKey(key)
	alert := false
	b.mutate(ctx, st, logf, func(d doc) bool {
		cur, ok := d[key]
		if ok && cur.code == code && cur.alerted {
			cur.detail = detail
			cur.generation = generation
			d[key] = cur
			return true
		}
		d[key] = record{
			code:        code,
			detail:      detail,
			generation:  generation,
			incarnation: incarnation,
			at:          time.Now().UTC(),
			alerted:     true,
		}
		alert = true
		return true
	})
	return alert
}

// Failed classifies a failed sync (FailureCode) and, when the class is terminal, records it (Remember) so restarts and
// reconciliation do not re-run or re-report it. alert is false only for a terminal class already reported.
func (b *Book) Failed(ctx context.Context, st Store, logf func(string, ...any), key string,
	reply assistantwire.GoalSyncReply, callErr error, detail, generation, incarnation string) (code assistantwire.GoalSyncErrorCode, terminal, alert bool) {
	code = FailureCode(reply, callErr)
	terminal = assistantwire.TerminalGoalSyncCode(code)
	alert = true
	if terminal {
		alert = b.Remember(ctx, st, logf, key, code, detail, generation, incarnation)
	}
	return code, terminal, alert
}

// Clear drops the record for a session after evidence it is usable again (a successful sync or a new task turn).
func (b *Book) Clear(ctx context.Context, st Store, logf func(string, ...any), key string) {
	key = canonicalKey(key)
	b.mutate(ctx, st, logf, func(d doc) bool {
		if _, ok := d[key]; !ok {
			return false
		}
		delete(d, key)
		return true
	})
}

// FailureCode derives a terminal code from a wire reply or an error that reached the manager without a node-coded
// reply (older nodes or manager-side call errors). Manager-side transport/timeout errors stay transient.
func FailureCode(reply assistantwire.GoalSyncReply, callErr error) assistantwire.GoalSyncErrorCode {
	if reply.Code != "" {
		return reply.Code
	}
	if callErr != nil {
		return errorTextCode(callErr.Error())
	}
	return errorTextCode(string(reply.Error))
}

func errorTextCode(msg string) assistantwire.GoalSyncErrorCode {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "terminal finished"), strings.Contains(msg, "终端已经结束"), strings.Contains(msg, "终端已结束"): // i18n-ignore: the runtime's own error text, matched as it arrives
		return assistantwire.GoalSyncErrorTerminalFinished
	case strings.Contains(lower, "no goal exists"):
		return assistantwire.GoalSyncErrorNoGoal
	case strings.Contains(lower, "not found") && strings.Contains(lower, "thread"):
		// The thread id may sit between "thread" and "not found".
		return assistantwire.GoalSyncErrorThreadMissing
	default:
		return ""
	}
}
