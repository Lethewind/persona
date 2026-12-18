// Package meetingbook is the assistant root's wiring for the resident meeting-session book: it builds the one
// meetingsessionapp.Service with the root Service's machine, clock, room and save callbacks, parses the raw Agent
// prompt hook event into the book's prompt rule, and adapts the book to the recording module's SessionPort. It lives
// outside the assistant root package so the root ratchet counts only the thin forwarders left there.
//
//persona:layer application
package meetingbook

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionadapt"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrNoRecording is what a turn send answers when the recording module is absent, matching the root's old error.
var ErrNoRecording = errors.New("no recording module")

// LazyService returns the resident book stored in p, building it once from deps. The compare-and-swap lives here so the
// assistant root supplies only its callbacks; a literal Service test gets a working singleton through the zero pointer.
func LazyService(p *atomic.Pointer[meetingsessionapp.Service], deps Deps) *meetingsessionapp.Service {
	if c := p.Load(); c != nil {
		return c
	}
	c := New(deps)
	p.CompareAndSwap(nil, c)
	return p.Load()
}

// PromptSourceUser is a hook event's prompt_source for the user's own words (node/hooks.go promptSource).
const PromptSourceUser = "user"

// Deps are the root Service callbacks the resident book is built with. Fields are unexported: this application wiring
// package adds no exported-field records, and NewDeps is the only way to assemble one.
type Deps struct {
	store            meetingsessionapp.SettingsStore
	now              func() time.Time
	canonicalMachine func(string) string
	sameMachine      func(a, b string) bool
	room             func(session string) bool
	saveError        func(error)
}

// NewDeps assembles the book's root callbacks in construction order.
func NewDeps(store meetingsessionapp.SettingsStore, now func() time.Time, canonicalMachine func(string) string,
	sameMachine func(a, b string) bool, room func(session string) bool, saveError func(error)) Deps {
	return Deps{store: store, now: now, canonicalMachine: canonicalMachine, sameMachine: sameMachine, room: room, saveError: saveError}
}

// New builds the one resident book over the root's settings store and callbacks.
func New(d Deps) *meetingsessionapp.Service {
	return meetingsessionapp.NewService(d.store,
		meetingsessionapp.WithNow(d.now),
		meetingsessionapp.WithCanonicalMachine(d.canonicalMachine),
		meetingsessionapp.WithSameMachine(d.sameMachine),
		meetingsessionapp.WithRoomCheck(d.room),
		meetingsessionapp.WithSaveErrorHandler(d.saveError))
}

// ClockFeed is the recording knobs' clock-override source; its FeedClock is nil-receiver safe.
type ClockFeed interface {
	FeedClock() (func() time.Time, func(time.Duration, func()) func() bool)
}

// NowFunc reads the recording feed's clock override on every call so a test knob set after the book's first use is
// honored, matching the module's dynamic FeedClock read; without an override it returns the wall clock.
func NowFunc(feed ClockFeed) func() time.Time {
	return func() time.Time {
		if feed != nil {
			if now, _ := feed.FeedClock(); now != nil {
				return now()
			}
		}
		return time.Now()
	}
}

// MachineCanonicalizer resolves a machine id through the fleet directory.
type MachineCanonicalizer interface {
	Canonical(id string) string
}

// CanonicalMachine resolves a machine through the fleet directory, keeping the id when no directory is wired.
func CanonicalMachine(devs MachineCanonicalizer) func(string) string {
	if devs == nil {
		return func(machine string) string { return machine }
	}
	return devs.Canonical
}

// SaveError logs a book save failure through the root logger when one is wired.
func SaveError(logf func(string, ...any)) func(error) {
	return func(err error) {
		if logf != nil {
			logf("meeting session: save turn/just-me marks: %v", err)
		}
	}
}

// PromptEvent applies an Agent UserPromptSubmit hook event the node says is the user's own. An absent or non-string
// spooled_at clears the mark without a time bound; an unparsable time leaves the mark (the caller keeps it), matching
// the previous book. Other events and sources leave the mark untouched.
func PromptEvent(svc *meetingsessionapp.Service, machine, session string, p map[string]any) {
	if event, _ := p["event"].(string); event != "UserPromptSubmit" {
		return
	}
	if source, _ := p["prompt_source"].(string); source != PromptSourceUser {
		return
	}
	var at time.Time
	hasSpooledAt := false
	if raw, ok := p["spooled_at"].(string); ok {
		when, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return
		}
		at, hasSpooledAt = when, true
	}
	svc.TurnPrompt(machine, session, at, hasSpooledAt)
}

// Stopped maps a wire session's terminal status to the core stop status for TurnStopped.
func Stopped(status string) meetingsession.StopStatus {
	return meetingsessionadapt.StopStatusFromSessionStatus(status)
}

// Port is the recording module's SessionPort over the one resident book. The accessor is unexported so the package
// adds no exported-field record; NewPort is the only construction path.
type Port struct {
	book func() *meetingsessionapp.Service
}

// NewPort builds the SessionPort over the root's singleton accessor.
func NewPort(book func() *meetingsessionapp.Service) Port { return Port{book: book} }

func (p Port) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	return p.book().TurnSent(ctx, machine, session, domain, persona)
}

func (p Port) SessionTurnUnsent(machine, session string, at time.Time) {
	p.book().TurnUnsent(machine, session, at)
}

func (p Port) SessionTurnStopped(machine, session string, row proto.Session, restarted bool) bool {
	return p.book().TurnStopped(machine, session, Stopped(row.Status), row.UpdatedAt, restarted)
}

func (p Port) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	return p.book().TurnRunning(ctx, machine, session)
}

func (p Port) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	return p.book().TurnAgentRunning(ctx, machine)
}

func (p Port) SessionJustMeMark(machine, session string) func() {
	return p.book().JustMeMark(machine, session)
}

// Hooks is the assistant root's guarded view of the one book. While the recording module is absent (On reports false)
// reads answer their zero values, writes are dropped and TurnSent answers ErrNoRecording, exactly the root's
// pre-resident behavior under persona_core_only or a switched-off module.
type Hooks struct {
	on   func() bool
	book func() *meetingsessionapp.Service
}

// NewHooks builds the guarded root view; on reports whether the recording module is present.
func NewHooks(on func() bool, book func() *meetingsessionapp.Service) Hooks {
	return Hooks{on: on, book: book}
}

func (h Hooks) JustMeNow(machine, session string) bool {
	return h.on() && h.book().JustMeNow(machine, session)
}
func (h Hooks) JustMeSent(machine, session string) {
	if h.on() {
		h.book().JustMeSent(machine, session)
	}
}
func (h Hooks) JustMeStarted(machine, session string, newTurn, woken bool) {
	if h.on() {
		h.book().JustMeStarted(machine, session, newTurn, woken)
	}
}
func (h Hooks) JustMeEnded(machine, session string, held bool) {
	if h.on() {
		h.book().JustMeEnded(machine, session, held)
	}
}
func (h Hooks) TurnNow(machine, session string) bool {
	return h.on() && h.book().TurnNow(machine, session)
}
func (h Hooks) TurnStarted(machine, session string, newTurn bool) bool {
	return h.on() && h.book().TurnStarted(machine, session, newTurn)
}
func (h Hooks) TurnEnded(machine, session string) bool {
	return h.on() && h.book().TurnEnded(machine, session)
}
func (h Hooks) TurnStopped(machine, session string, row proto.Session, restarted bool) bool {
	return h.on() && h.book().TurnStopped(machine, session, Stopped(row.Status), row.UpdatedAt, restarted)
}
func (h Hooks) Prompt(machine, session string, p map[string]any) {
	if h.on() {
		PromptEvent(h.book(), machine, session, p)
	}
}
func (h Hooks) TurnRunning(ctx context.Context, machine, session string) (bool, error) {
	if !h.on() {
		return false, nil
	}
	return h.book().TurnRunning(ctx, machine, session)
}
func (h Hooks) TurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	if !h.on() {
		return false, nil
	}
	return h.book().TurnAgentRunning(ctx, machine)
}
func (h Hooks) TurnUserSpoke(machine, session string) {
	if h.on() {
		h.book().TurnUserSpoke(machine, session)
	}
}
func (h Hooks) TurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	if !h.on() {
		return time.Time{}, ErrNoRecording
	}
	return h.book().TurnSent(ctx, machine, session, domain, persona)
}
