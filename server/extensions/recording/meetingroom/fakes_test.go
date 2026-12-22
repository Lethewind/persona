package meetingroom

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/sessionport"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// ---- deterministic clock ----

type fakeClock struct{ t time.Time }

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
}
func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// ---- session port fake with lease accounting ----

type fakeSessions struct {
	mu sync.Mutex

	// marks records every mark call: machine/session and lease counters.
	marks       []fakeMark
	rollbacks   int
	releases    int
	rollbackErr func() // optional hook counting inside closure
	leaseMode   bool   // expose SessionJustMeMarkLease

	turnSentAt time.Time
	turnErr    error
	running    bool
	runningErr error

	guests map[string][]string
	rooms  map[string]string
	isRoom map[string]bool

	guestErr error
	roomErr  error

	dropped []string
}

type fakeMark struct {
	Machine  string
	Session  string
	Rolled   bool
	Released bool
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{guests: map[string][]string{}, rooms: map[string]string{}, isRoom: map[string]bool{}}
}

func (f *fakeSessions) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	if f.turnErr != nil {
		return time.Time{}, f.turnErr
	}
	return f.turnSentAt, nil
}
func (f *fakeSessions) SessionTurnUnsent(machine, session string, at time.Time) {}
func (f *fakeSessions) SessionTurnStopped(machine, session string, stoppedAt time.Time, stoppedStatus string, restarted bool) bool {
	return false
}
func (f *fakeSessions) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	return f.running, f.runningErr
}
func (f *fakeSessions) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	return f.running, f.runningErr
}
func (f *fakeSessions) SessionJustMeMark(machine, session string) func() {
	f.mu.Lock()
	m := fakeMark{Machine: machine, Session: session}
	f.marks = append(f.marks, m)
	idx := len(f.marks) - 1
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.marks[idx].Rolled = true
		f.rollbacks++
	}
}

// SessionJustMeMarkLease implements justMeLeasePort and models the shared
// at-most-once gate the real client uses.
func (f *fakeSessions) SessionJustMeMarkLease(machine, session string) (rollback, release func()) {
	f.mu.Lock()
	m := fakeMark{Machine: machine, Session: session}
	f.marks = append(f.marks, m)
	idx := len(f.marks) - 1
	f.mu.Unlock()
	var once sync.Once
	rb := func() {
		once.Do(func() {
			f.mu.Lock()
			f.marks[idx].Rolled = true
			f.rollbacks++
			f.mu.Unlock()
		})
	}
	rel := func() {
		once.Do(func() {
			f.mu.Lock()
			f.marks[idx].Released = true
			f.releases++
			f.mu.Unlock()
		})
	}
	return rb, rel
}

func (f *fakeSessions) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.guestErr != nil {
		return nil, false, f.guestErr
	}
	tools, ok := f.guests[machine+"\x00"+session]
	return tools, ok, nil
}
func (f *fakeSessions) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.roomErr != nil {
		return "", false, f.roomErr
	}
	room, ok := f.rooms[machine+"\x00"+session]
	return room, ok, nil
}
func (f *fakeSessions) GuestSetRoom(ctx context.Context, machine, id, domain string, tools ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Faithfully record the real conversation id and the recording/domain id;
	// the production adapter does not derive either one.
	f.guests[machine+"\x00"+id] = tools
	f.rooms[machine+"\x00"+id] = domain
	f.isRoom[id] = true
	return nil
}
func (f *fakeSessions) GuestDrop(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = append(f.dropped, id)
	return nil
}
func (f *fakeSessions) IsRoom(session string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isRoom[session]
}

func (f *fakeSessions) snapshot() (marks []fakeMark, rollbacks, releases int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]fakeMark, len(f.marks))
	copy(cp, f.marks)
	return cp, f.rollbacks, f.releases
}

var _ sessionport.Port = (*fakeSessions)(nil)

// ---- agent port fake ----

type sentCall struct {
	req sendRequest
}
type startCall struct {
	req startRequest
}

type fakeAgents struct {
	mu sync.Mutex

	startErr   error
	sendErr    error
	startRes   startResult
	sendCalls  []sentCall
	startCalls []startCall
	spoke      []string
	stopFrames []string
	order      []string
	stopAnswer bool
}

func (a *fakeAgents) StartAgent(ctx context.Context, req startRequest) (startResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.startCalls = append(a.startCalls, startCall{req: req})
	if a.startErr != nil {
		return startResult{}, a.startErr
	}
	return a.startRes, nil
}
func (a *fakeAgents) SendTurn(ctx context.Context, req sendRequest) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.order = append(a.order, "send")
	a.sendCalls = append(a.sendCalls, sentCall{req: req})
	return a.sendErr
}
func (a *fakeAgents) UserSpoke(machine, session string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.order = append(a.order, "spoke")
	a.spoke = append(a.spoke, machine+"/"+session)
}
func (a *fakeAgents) SendStopFrame(machine, session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopFrames = append(a.stopFrames, machine+"/"+session)
	return a.stopAnswer
}

func (a *fakeAgents) calls() ([]startCall, []sentCall, []string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]startCall{}, a.startCalls...), append([]sentCall{}, a.sendCalls...), append([]string{}, a.spoke...), append([]string{}, a.stopFrames...)
}

// ---- settings fake ----

type fakeSettings struct {
	mc  mainChat
	err error
	pol guardPolicy
}

func (s *fakeSettings) MainChat(ctx context.Context) (mainChat, error) { return s.mc, s.err }
func (s *fakeSettings) GuardPolicy(ctx context.Context) guardPolicy    { return s.pol }

// ---- notifier fake ----

type fakeNotifier struct {
	mu        sync.Mutex
	reminders []reminder
	events    []meetingEvent
}

func (n *fakeNotifier) Reminder(ctx context.Context, id string, r reminder) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.reminders = append(n.reminders, r)
}
func (n *fakeNotifier) MeetingEvent(ctx context.Context, ev meetingEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, ev)
}

// ---- docs fake ----

type fakeDocs struct {
	mu       sync.Mutex
	stopErr  error
	out      *docwriter.WriteOutcome
	stops    int
	lastReq  docwriter.StopRequest
	speakers int
}

func (d *fakeDocs) Stop(ctx context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error) {
	d.mu.Lock()
	d.stops++
	d.lastReq = req
	err := d.stopErr
	out := d.out
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if out != nil {
		return out, nil
	}
	return &docwriter.WriteOutcome{Changed: true, Stopped: true}, nil
}
func (d *fakeDocs) Speakers(ctx context.Context, req docwriter.SpeakersRequest) (*docwriter.SpeakersOutcome, error) {
	d.mu.Lock()
	d.speakers++
	d.mu.Unlock()
	return &docwriter.SpeakersOutcome{Changed: true}, nil
}
func (d *fakeDocs) stopCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stops
}

// ---- summaries fake ----

type fakeSummaries struct {
	minutesErr error
	calls      int
}

func (f *fakeSummaries) AskMinutesSilent(ctx context.Context, id string, silent bool) (*summarywriter.MinutesResult, error) {
	f.calls++
	if f.minutesErr != nil {
		return nil, f.minutesErr
	}
	return &summarywriter.MinutesResult{}, nil
}

type fakeTitles struct{ calls int }

func (f *fakeTitles) TitleRecordings(ctx context.Context, max int) (int, error) {
	f.calls++
	return 1, nil
}

// errBadRequest is a classified bad-request style error via code.
type fakeRPCError struct{ code string }

func (e *fakeRPCError) Error() string { return e.code }
func (e *fakeRPCError) Code() string  { return e.code }

func sentinelErrors() []error {
	return []error{ErrNoDevice, ErrClosed, errors.New("boom")}
}
