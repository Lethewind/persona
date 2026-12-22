package meetings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// fakeProvider is a meeting provider whose binding, calendar, series and joins the tests set. Every call that names an
// account refuses another (ErrAccountChanged), as a provider must.
type fakeProvider struct {
	mu          sync.Mutex
	id          meetingwire.MeetingProviderID
	owner       string
	state       meetingwire.BindingState
	calendar    []meetingwire.Occurrence // what the calendar view gives
	series      []meetingwire.Occurrence // what a series' own occurrences, and a lookup by id, add (beyond the view)
	calendarErr error
	seriesErr   error
	viewErr     error // only a calendar view read fails (a lookup by id still answers)
	eventErr    error // only a lookup by id fails (a calendar view read still answers)
	calendarAsk int
	seriesAsk   int
	eventAsk    int
	onCalendar  func(p *fakeProvider) // runs inside a calendar read (p.mu held)
	blockCal    chan struct{}         // a calendar read waits for it when set
	inCal       chan struct{}         // closed when a blocked calendar read has begun
	joinState   meetingwire.MeetingJoinState
	joinErr     error // what a join answers instead (after it was taken, when joinTaken)
	joinTaken   bool
	joins       []meetingwire.JoinOrder
	status      map[meetingwire.MeetingJoinID]meetingwire.MeetingJoin
	holds       map[meetingwire.MeetingJoinID]meetingwire.HoldState
	restoring   bool // Holds cannot tell yet
	stopped     []meetingwire.MeetingJoinID
	told        []string
	// overlapped is set when a join was asked while another still waited or was in its meeting (two at once).
	overlapped bool
	// slowStops is how many asks to stop a wait take before the wait lets go (0: at once).
	slowStops int
	// gen is the joining generation; set moves it, as a provider must, whenever joining is turned on or off or is for
	// another account (known is that, as last known).
	gen   uint64
	known string
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{id: "fake", owner: "acct-1", state: meetingwire.BindingReady, known: "on:acct-1",
		status: map[meetingwire.MeetingJoinID]meetingwire.MeetingJoin{}, holds: map[meetingwire.MeetingJoinID]meetingwire.HoldState{}}
}

// joining is whom the provider joins for ("off" while off; "" while it cannot tell).
func (p *fakeProvider) joining() string {
	switch p.state {
	case meetingwire.BindingReady:
		return "on:" + p.owner
	case meetingwire.BindingOff:
		return "off"
	}
	return ""
}

var _ meetingwire.Provider = (*fakeProvider)(nil)

func (p *fakeProvider) ID() meetingwire.MeetingProviderID { return p.id }

func (p *fakeProvider) Binding() meetingwire.Binding {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.state {
	case meetingwire.BindingReady:
		return meetingwire.Binding{State: p.state, Account: p.owner, Gen: p.gen}
	case meetingwire.BindingOff:
		return meetingwire.Binding{State: p.state, Gen: p.gen}
	}
	return meetingwire.Binding{State: p.state}
}

func (p *fakeProvider) check(account string) error {
	if p.state == meetingwire.BindingOff {
		return meetingwire.ErrOff
	}
	if account != p.owner {
		return meetingwire.ErrAccountChanged
	}
	return nil
}

func (p *fakeProvider) Calendar(_ context.Context, account string, from, to time.Time) (meetingwire.CalendarRead, error) {
	p.mu.Lock()
	block, inside := p.blockCal, p.inCal
	p.inCal = nil
	p.mu.Unlock()
	if block != nil {
		if inside != nil {
			close(inside)
		}
		<-block
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calendarAsk++
	if p.onCalendar != nil {
		p.onCalendar(p)
	}
	if err := p.check(account); err != nil {
		return meetingwire.CalendarRead{}, err
	}
	if p.calendarErr != nil {
		return meetingwire.CalendarRead{}, p.calendarErr
	}
	if p.viewErr != nil {
		return meetingwire.CalendarRead{}, p.viewErr
	}
	out := meetingwire.CalendarRead{Access: meetingwire.MeetingCalendarAccessReady}
	for _, o := range p.calendar {
		if o.End.After(from) && o.Start.Before(to) {
			out.Occurrences = append(out.Occurrences, o)
		}
	}
	return out, nil
}

func (p *fakeProvider) Event(_ context.Context, account string, id meetingwire.MeetingEventID) (meetingwire.Occurrence, meetingwire.EventState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.eventAsk++
	if err := p.check(account); err != nil {
		return meetingwire.Occurrence{}, "", err
	}
	if p.calendarErr != nil {
		return meetingwire.Occurrence{}, "", p.calendarErr
	}
	if p.eventErr != nil {
		return meetingwire.Occurrence{}, "", p.eventErr
	}
	for _, o := range append(slices.Clone(p.calendar), p.series...) {
		if o.Event == id {
			return o, meetingwire.EventFound, nil
		}
	}
	return meetingwire.Occurrence{}, meetingwire.EventGone, nil
}

func (p *fakeProvider) Series(_ context.Context, account string, series meetingwire.MeetingSeriesID, from, to time.Time) ([]meetingwire.Occurrence, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seriesAsk++
	if err := p.check(account); err != nil {
		return nil, err
	}
	if p.seriesErr != nil {
		return nil, p.seriesErr
	}
	var out []meetingwire.Occurrence
	for _, o := range append(slices.Clone(p.calendar), p.series...) {
		if o.Series == series && o.End.After(from) && o.Start.Before(to) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (p *fakeProvider) AskCalendarGrant(context.Context) (string, error) {
	return "https://example.com/grant", nil
}

func (p *fakeProvider) ParseMeeting(input string) (string, string, bool) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		if r == ' ' || r == '-' {
			return -1
		}
		return 'x'
	}, input)
	if len(digits) != 9 || strings.Contains(digits, "x") {
		return "", "", false
	}
	return digits, digits[:3] + " " + digits[3:6] + " " + digits[6:], true
}

func (p *fakeProvider) CheckPasscode(passcode string) error {
	if len(passcode) > 64 {
		return meetingwire.ErrBadInput
	}
	return nil
}

func (p *fakeProvider) Join(_ context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.check(order.Account); err != nil {
		return meetingwire.MeetingJoin{}, err
	}
	if order.Gen != p.gen {
		return meetingwire.MeetingJoin{}, meetingwire.ErrAccountChanged // asked under another generation
	}
	if j, ok := p.status[order.JoinID]; ok && order.JoinID != "" {
		return j, nil // asked again: the same join
	}
	if p.joinErr != nil && !p.joinTaken {
		return meetingwire.MeetingJoin{}, p.joinErr
	}
	for id, h := range p.holds {
		if id != order.JoinID && (h == meetingwire.HoldWaiting || h == meetingwire.HoldInMeeting) {
			p.overlapped = true
		}
	}
	p.joins = append(p.joins, order)
	id := order.JoinID
	if id == "" {
		id = meetingwire.MeetingJoinID(fmt.Sprintf("join-%d", len(p.joins)))
	}
	state := p.joinState
	if state == "" {
		state = meetingwire.MeetingJoinStateJoined
	}
	j := meetingwire.MeetingJoin{Provider: p.id, JoinID: id, State: state}
	p.status[id] = j
	switch state {
	case meetingwire.MeetingJoinStateJoined:
		p.holds[id] = meetingwire.HoldInMeeting
	case meetingwire.MeetingJoinStateWaiting:
		p.holds[id] = meetingwire.HoldWaiting
	}
	if p.joinErr != nil {
		return meetingwire.MeetingJoin{}, p.joinErr // taken, but the answer was cut off
	}
	return j, nil
}

func (p *fakeProvider) JoinStatus(_ context.Context, id meetingwire.MeetingJoinID) (meetingwire.MeetingJoin, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	j, ok := p.status[id]
	return j, ok
}

func (p *fakeProvider) StopJoin(_ context.Context, id meetingwire.MeetingJoinID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = append(p.stopped, id)
	if p.holds[id] == meetingwire.HoldWaiting && p.slowStops > 0 {
		p.slowStops--
		return false
	}
	if p.holds[id] == meetingwire.HoldWaiting {
		j := p.status[id]
		j.State = meetingwire.MeetingJoinStateCancelled
		p.status[id] = j
		p.holds[id] = meetingwire.HoldNone
		return true
	}
	return false
}

func (p *fakeProvider) Holds(_ context.Context, id meetingwire.MeetingJoinID) meetingwire.HoldState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.restoring {
		return meetingwire.HoldUnknown
	}
	if h, ok := p.holds[id]; ok {
		return h
	}
	return meetingwire.HoldNone
}

func (p *fakeProvider) TellOwner(_ context.Context, account, text, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.check(account); err != nil {
		return err
	}
	p.told = append(p.told, text)
	return nil
}

func (p *fakeProvider) set(fn func(p *fakeProvider)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
	if now := p.joining(); now != "" {
		if now != p.known {
			p.gen++ // joining turned on or off, or for another account: a new generation, kept with that change
		}
		p.known = now
	}
}

func (p *fakeProvider) joined() []meetingwire.JoinOrder {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.joins)
}

func (p *fakeProvider) notices() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.told)
}

func (p *fakeProvider) stops() []meetingwire.MeetingJoinID {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.stopped)
}

// fakeHost keeps settings in memory and seals with a visible prefix; its writes, seals and reads fail on demand.
type fakeHost struct {
	mu        sync.Mutex
	providers []meetingwire.Provider
	settings  map[string][]byte
	logs      []string
	failPut   bool
	failPuts  int // the next writes that fail, one each
	failSeal  bool
	failReads int
	readGate  chan struct{} // a read waits for it when set
	puts      int           // the writes kept
}

func (h *fakeHost) Providers() []meetingwire.Provider {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.providers)
}

func (h *fakeHost) Setting(_ context.Context, key string, out any) (bool, error) {
	h.mu.Lock()
	gate := h.readGate
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
	h.mu.Lock()
	if h.failReads > 0 {
		h.failReads--
		h.mu.Unlock()
		return false, errors.New("the settings cannot be read")
	}
	raw, ok := h.settings[key]
	h.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (h *fakeHost) PutSetting(_ context.Context, key string, v any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failPut || h.failPuts > 0 {
		h.failPuts = max(h.failPuts-1, 0)
		return errors.New("the settings cannot be written")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	h.settings[key] = raw
	h.puts++
	return nil
}

func (h *fakeHost) writes() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.puts
}

func (h *fakeHost) SealSecret(plain string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failSeal {
		return "", errors.New("the key cannot seal")
	}
	return "sealed:" + plain, nil
}

func (h *fakeHost) OpenSecret(sealed string) (string, error) {
	if !strings.HasPrefix(sealed, "sealed:") {
		return "", errors.New("cannot open")
	}
	return strings.TrimPrefix(sealed, "sealed:"), nil
}
func (h *fakeHost) UserLang() i18n.Lang { return i18n.En }
func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func (h *fakeHost) stored() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.settings[bookingsKey])
}

func (h *fakeHost) fail(put, seal bool) {
	h.mu.Lock()
	h.failPut, h.failSeal = put, seal
	h.mu.Unlock()
}

func (h *fakeHost) logText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.logs, "\n")
}

// testClock is the service's clock, moved by the tests.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

// base is a Tuesday morning; meetings are set from it.
var base = time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)

func occ(id, series, title string, start time.Time, length time.Duration, meeting string) meetingwire.Occurrence {
	return meetingwire.Occurrence{Event: meetingwire.MeetingEventID(id), Series: meetingwire.MeetingSeriesID(series), Title: title,
		Start: start, End: start.Add(length), Meeting: meeting, Display: meeting}
}

type rig struct {
	host  *fakeHost
	p     *fakeProvider
	clock *testClock
	svc   *Service
}

func newRig(t *testing.T) *rig {
	t.Helper()
	p := newFakeProvider()
	host := &fakeHost{providers: []meetingwire.Provider{p}, settings: map[string][]byte{}}
	r := &rig{host: host, p: p, clock: &testClock{now: base}}
	r.svc = r.restart()
	return r
}

// restart is a new service over the same host and clock, as after a restart of the manager.
func (r *rig) restart() *Service {
	svc := New(r.host)
	svc.noLoop = true
	svc.SetClock(r.clock.Now)
	svc.Start(context.Background())
	return svc
}

// at moves the clock and sweeps.
func (r *rig) at(t time.Time) time.Time {
	r.clock.set(t)
	return r.svc.Sweep(context.Background())
}

func (r *rig) bookings(t *testing.T) []meetingwire.MeetingBooking {
	t.Helper()
	out, err := r.svc.Bookings(context.Background())
	if err != nil {
		t.Fatalf("Bookings: %v", err)
	}
	return out.Bookings
}

func (r *rig) book(t *testing.T, req meetingwire.MeetingBookingRequest) meetingwire.MeetingBooking {
	t.Helper()
	b, err := r.svc.Book(context.Background(), OwnerBooking(req))
	if err != nil {
		t.Fatalf("Book(%+v): %v", req, err)
	}
	return b
}

func (r *rig) setCalendar(occ ...meetingwire.Occurrence) {
	r.p.set(func(p *fakeProvider) { p.calendar = occ })
}

func series(b meetingwire.MeetingBookingRequest) meetingwire.MeetingBookingRequest {
	b.Repeat = meetingwire.MeetingBookingRepeatSeries
	return b
}

// ==== the scenarios ====

func TestBookAFutureMeetingJoinsShortlyBeforeItStarts(t *testing.T) {
	r := newRig(t)
	start := base.Add(26 * time.Hour) // tomorrow, beyond today's 12 hours
	r.setCalendar(occ("ev-1_0", "", "Budget review", start, time.Hour, "123456789"))

	up, err := r.svc.Upcoming(context.Background(), time.Time{}, 14)
	if err != nil || len(up.Events) != 1 || up.Events[0].EventID != "ev-1_0" || up.Events[0].Repeating {
		t.Fatalf("Upcoming = %+v, %v; want tomorrow's meeting", up, err)
	}
	if !up.Until.Equal(base.Add(14 * 24 * time.Hour)) {
		t.Fatalf("until = %v", up.Until)
	}
	b := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "ev-1_0", Passcode: "2468"})
	if b.Repeat != meetingwire.MeetingBookingRepeatOnce || b.Source != meetingwire.MeetingBookingSourceOwner || b.Next == nil ||
		!b.Next.Start.Equal(start) || b.Next.JoinID != "" || b.Title != "Budget review" {
		t.Fatalf("booking = %+v", b)
	}
	if stored := r.host.stored(); !strings.Contains(stored, "sealed:2468") || strings.Contains(stored, `"2468"`) {
		t.Fatalf("the passcode is not kept sealed: %s", stored)
	}
	if up, _ := r.svc.Upcoming(context.Background(), time.Time{}, 14); up.Events[0].BookingID != b.ID || up.Events[0].BookingRepeat != meetingwire.MeetingBookingRepeatOnce {
		t.Fatalf("the listed meeting is not marked booked: %+v", up.Events[0])
	}

	// Nothing happens until shortly before it starts.
	wake := r.at(base.Add(time.Hour))
	if n := len(r.p.joined()); n != 0 {
		t.Fatalf("joined %d times a day ahead", n)
	}
	if wake.After(base.Add(time.Hour + maxLoopWait)) {
		t.Fatalf("next run %v: the loop looks at the clock every minute", wake)
	}
	r.at(start.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Meeting != "123456789" || joins[0].Passcode != "2468" || !joins[0].Background ||
		!joins[0].GiveUp.Equal(start.Add(time.Hour)) || joins[0].Event != "ev-1_0" || joins[0].Account != "acct-1" || joins[0].JoinID == "" {
		t.Fatalf("joins = %+v", joins)
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.JoinID != joins[0].JoinID ||
		list[0].Next.JoinState != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("the booking does not show its join: %+v", list)
	}
	r.at(start.Add(-3 * time.Minute))
	if n := len(r.p.joined()); n != 1 {
		t.Fatalf("handed over %d times", n)
	}
	// Once the join holds nothing any more (the meeting ended), the booking is gone.
	r.p.set(func(p *fakeProvider) { p.holds[joins[0].JoinID] = meetingwire.HoldNone })
	r.at(start.Add(61 * time.Minute))
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("bookings after the meeting = %+v", list)
	}
	if logs := r.host.logText(); strings.Contains(logs, "Budget review") || strings.Contains(logs, "123456789") || strings.Contains(logs, "2468") {
		t.Fatalf("the logs carry a title, a meeting number or a passcode:\n%s", logs)
	}
}

func TestBookingsSurviveARestart(t *testing.T) {
	r := newRig(t)
	start := base.Add(3 * 24 * time.Hour)
	r.setCalendar(occ("w_1", "w_0", "Weekly", start, time.Hour, "111111111"),
		occ("w_2", "w_0", "Weekly", start.Add(7*24*time.Hour), time.Hour, "111111111"))
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "w_1"}))

	r.svc = r.restart()
	if list := r.bookings(t); len(list) != 1 || list[0].ID != b.ID || list[0].Repeat != meetingwire.MeetingBookingRepeatSeries {
		t.Fatalf("bookings after a restart = %+v", list)
	}
	r.at(start.Add(-2 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 {
		t.Fatalf("joins = %d, want 1", len(joins))
	}
	// Handed over before another restart: not handed over twice.
	r.svc = r.restart()
	r.at(start.Add(-time.Minute))
	if again := r.p.joined(); len(again) != 1 {
		t.Fatalf("handed over again after a restart: %+v", again)
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.JoinID != joins[0].JoinID {
		t.Fatalf("the series does not hold its join across a restart: %+v", list)
	}
}

func TestSeriesFollowsMovedCancelledAndRenumberedOccurrences(t *testing.T) {
	r := newRig(t)
	day := 24 * time.Hour
	d1 := base.Add(day + 2*time.Hour)
	moved := d1.Add(day + 2*time.Hour) // the second occurrence, moved two hours later (same id)
	d4 := d1.Add(3 * day)              // the third (d1+2 days) is cancelled
	r.setCalendar(occ("s_1", "s_0", "Standup", d1, 30*time.Minute, "222222222"),
		occ("s_2", "s_0", "Standup", d1.Add(day), 30*time.Minute, "222222222"),
		occ("s_3", "s_0", "Standup", d1.Add(2*day), 30*time.Minute, "222222222"),
		occ("s_4", "s_0", "Standup", d4, 30*time.Minute, "222222222"))
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_1"}))
	if b.Next == nil || b.Next.EventID != "s_1" {
		t.Fatalf("booking = %+v", b)
	}
	r.p.set(func(p *fakeProvider) {
		p.calendar[1].Start, p.calendar[1].End = moved, moved.Add(30*time.Minute)
		p.calendar = slices.Delete(p.calendar, 2, 3)
		p.calendar[2].Meeting = "333333333"
	})
	release := func() { // each meeting ends when its join holds nothing any more
		r.p.set(func(p *fakeProvider) {
			for id := range p.holds {
				p.holds[id] = meetingwire.HoldNone
			}
		})
	}
	r.at(d1.Add(-4 * time.Minute))
	release()
	r.at(d1.Add(40 * time.Minute))
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.EventID != "s_2" || !list[0].Next.Start.Equal(moved) {
		t.Fatalf("next after the first = %+v, want the moved second at %v", list, moved)
	}
	r.at(d1.Add(day - 4*time.Minute)) // the second's old time: nothing
	if n := len(r.p.joined()); n != 1 {
		t.Fatalf("joins at the moved occurrence's old time = %d, want 1", n)
	}
	r.at(moved.Add(-4 * time.Minute))
	release()
	r.at(moved.Add(40 * time.Minute))
	r.at(d1.Add(2*day - 4*time.Minute)) // the cancelled one: nothing
	r.at(d4.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 3 {
		t.Fatalf("joins = %+v, want the first, the moved second and the fourth", joins)
	}
	if joins[1].Event != "s_2" || !joins[1].GiveUp.Equal(moved.Add(30*time.Minute)) || joins[2].Event != "s_4" || joins[2].Meeting != "333333333" {
		t.Fatalf("joins = %+v: the moved one at its new time, the fourth with the number the calendar gives now", joins)
	}
	if len(r.p.notices()) != 0 {
		t.Fatalf("the owner was told something: %v", r.p.notices())
	}
}

func TestSeriesEndsWhenNoOccurrenceIsLeftOrItIsGone(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprint("gone=", gone), func(t *testing.T) {
			r := newRig(t)
			start := base.Add(2 * time.Hour)
			r.setCalendar(occ("e_9", "e_0", "Retro", start, time.Hour, "444444444"))
			r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "e_9"}))
			r.at(start.Add(-time.Minute))
			if n := len(r.p.joined()); n != 1 {
				t.Fatalf("joins = %d", n)
			}
			if gone {
				r.p.set(func(p *fakeProvider) { p.calendar, p.seriesErr = nil, meetingwire.ErrSeriesGone })
			}
			r.at(start.Add(2 * time.Hour))
			r.at(start.Add(2*time.Hour + refresh))
			if list := r.bookings(t); len(list) != 0 {
				t.Fatalf("the series booking outlived its series: %+v", list)
			}
			notices := r.p.notices()
			want := i18n.T(i18n.En, "hub-meetings.booking_series_ended", i18n.Args{"meeting": "“Retro”"})
			if len(notices) != 1 || notices[0] != want {
				t.Fatalf("notices = %q, want %q", notices, want)
			}
		})
	}
}

func TestSeriesKeepsANextOccurrenceBeyondTheCalendarView(t *testing.T) {
	r := newRig(t)
	far := base.Add(60 * 24 * time.Hour)
	r.setCalendar(occ("q_1", "q_0", "Quarterly", base.Add(time.Hour), time.Hour, "555555555"))
	r.p.set(func(p *fakeProvider) {
		p.series = []meetingwire.Occurrence{occ("q_2", "q_0", "Quarterly", far, time.Hour, "555555555")}
	})
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "q_1"}))
	r.at(base.Add(57 * time.Minute))
	r.p.set(func(p *fakeProvider) { p.holds[p.joins[0].JoinID] = meetingwire.HoldNone }) // the meeting ended
	r.at(base.Add(3 * time.Hour))
	list := r.bookings(t)
	if len(list) != 1 || list[0].Next == nil || !list[0].Next.Start.Equal(far) {
		t.Fatalf("bookings = %+v, want the next occurrence two months ahead", list)
	}
	asked := r.p.seriesAsk
	r.at(base.Add(3*time.Hour + 20*time.Minute))
	if r.p.seriesAsk != asked {
		t.Fatalf("the series was asked again %d times within %v", r.p.seriesAsk-asked, seriesCheckEvery)
	}
	if list := r.bookings(t); list[0].Next == nil || !list[0].Next.Start.Equal(far) {
		t.Fatalf("the next occurrence beyond the view was dropped: %+v", list)
	}
}

func TestADeclinedOccurrenceIsPassed(t *testing.T) {
	r := newRig(t)
	d1 := base.Add(26 * time.Hour)
	r.setCalendar(occ("d_1", "d_0", "1:1", d1, time.Hour, "666666666"), occ("d_2", "d_0", "1:1", d1.Add(7*24*time.Hour), time.Hour, "666666666"))
	r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "d_1"}))
	r.p.set(func(p *fakeProvider) { p.calendar[0].Declined = true })
	r.at(d1.Add(-4 * time.Minute))
	if n := len(r.p.joined()); n != 0 {
		t.Fatalf("joined an occurrence the owner declined")
	}
	if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.EventID != "d_2" {
		t.Fatalf("bookings = %+v, want the next occurrence", list)
	}
}

func TestACancelledOnceMeetingEndsItsBookingAndTellsTheOwner(t *testing.T) {
	r := newRig(t)
	start := base.Add(30 * time.Hour)
	r.setCalendar(occ("c_0", "", "Offsite", start, time.Hour, "777777777"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "c_0"})
	r.setCalendar()
	r.at(base.Add(refresh))
	if list := r.bookings(t); len(list) != 0 {
		t.Fatalf("bookings = %+v", list)
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_event_gone", i18n.Args{"meeting": "“Offsite”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q", n)
	}
	r.at(base.Add(2 * refresh))
	if n := r.p.notices(); len(n) != 1 {
		t.Fatalf("told again: %q", n)
	}
	if n := len(r.p.joined()); n != 0 {
		t.Fatalf("joined a cancelled meeting")
	}
}

func TestOverlappingBookingsTheOneThatStartsFirstWins(t *testing.T) {
	r := newRig(t)
	a := base.Add(2 * time.Hour)   // 10:00 – 11:00, booked second
	b := a.Add(30 * time.Minute)   // 10:30 – 11:30, booked first
	tie := base.Add(6 * time.Hour) // 14:00, two meetings at the same start
	r.setCalendar(occ("a_0", "", "Design", a, time.Hour, "100000001"), occ("b_0", "", "Hiring", b, time.Hour, "100000002"),
		occ("t1_0", "", "Sales", tie, time.Hour, "100000003"), occ("t2_0", "", "Support", tie, time.Hour, "100000004"))
	bb := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b_0"})
	ab := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a_0"})
	if !slices.Contains(ab.Overlaps, bb.ID) || !ab.OverlapFirst {
		t.Fatalf("booking shows no overlap or not that it is first: %+v", ab)
	}
	up, _ := r.svc.Upcoming(context.Background(), time.Time{}, 14)
	for _, ev := range up.Events {
		if ev.EventID == "b_0" && (ev.BookingID != bb.ID || !slices.Contains(ev.Overlaps, ab.ID) || ev.OverlapFirst) {
			t.Fatalf("the listed meeting does not show the overlap: %+v", ev)
		}
	}
	r.at(a.Add(-4 * time.Minute))
	r.at(b.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Event != "a_0" {
		t.Fatalf("joins = %+v, want only the one that starts first", joins)
	}
	want := i18n.T(i18n.En, "hub-meetings.booking_skipped_overlap", i18n.Args{"meeting": "“Hiring”", "other": "“Design”"})
	if n := r.p.notices(); len(n) != 1 || n[0] != want {
		t.Fatalf("notices = %q, want %q", n, want)
	}
	r.p.set(func(p *fakeProvider) { p.holds[joins[0].JoinID] = meetingwire.HoldNone })

	// The same start: the one booked first wins.
	r.clock.set(base.Add(5 * time.Hour))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "t2_0"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "t1_0"})
	r.at(tie.Add(-4 * time.Minute))
	if joins = r.p.joined(); len(joins) != 2 || joins[1].Event != "t2_0" {
		t.Fatalf("joins = %+v, want the one booked first", joins)
	}
}

func TestAnOverlapIsJoinedWhenTheFirstMeetingNoLongerHoldsTheAssistant(t *testing.T) {
	r := newRig(t)
	a := base.Add(2 * time.Hour)
	b := a.Add(30 * time.Minute)
	r.setCalendar(occ("a_0", "", "Design", a, time.Hour, "100000001"), occ("b_0", "", "Hiring", b, time.Hour, "100000002"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "a_0"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "b_0"})
	r.at(a.Add(-4 * time.Minute))
	j := r.p.joined()[0]
	r.p.set(func(p *fakeProvider) { p.holds[j.JoinID] = meetingwire.HoldNone }) // the first meeting ended early
	r.at(b.Add(-4 * time.Minute))
	if joins := r.p.joined(); len(joins) != 2 {
		t.Fatalf("joins = %+v, want both", joins)
	}
}

func TestSkipAndCancel(t *testing.T) {
	r := newRig(t)
	d1 := base.Add(2 * time.Hour)
	week := 7 * 24 * time.Hour
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setCalendar(occ("k_1", "k_0", "Sync", d1, time.Hour, "888888888"), occ("k_2", "k_0", "Sync", d1.Add(week), time.Hour, "888888888"),
		occ("k_3", "k_0", "Sync", d1.Add(2*week), time.Hour, "888888888"))
	b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))

	got, err := r.svc.Skip(context.Background(), b.ID, "")
	if err != nil || got.Next == nil || got.Next.EventID != "k_2" {
		t.Fatalf("Skip = %+v, %v; want k_2 next", got, err)
	}
	r.at(d1.Add(-4 * time.Minute))
	if n := len(r.p.joined()); n != 0 {
		t.Fatalf("joined a skipped occurrence")
	}
	// Handed over and waiting: skipping it stops the wait.
	r.at(d1.Add(week - 4*time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 {
		t.Fatalf("joins = %d", len(joins))
	}
	got, err = r.svc.Skip(context.Background(), b.ID, "k_2")
	if err != nil || !slices.Contains(r.p.stops(), joins[0].JoinID) {
		t.Fatalf("Skip of the waiting one = %+v, %v; stopped %v", got, err, r.p.stops())
	}
	r.at(d1.Add(week - 3*time.Minute))
	if list := r.bookings(t); list[0].Next == nil || list[0].Next.EventID != "k_3" {
		t.Fatalf("after skipping the waiting one: %+v", list)
	}
	// Cancelling the series stops a wait it holds and leaves no booking.
	r.at(d1.Add(2*week - 4*time.Minute))
	joins = r.p.joined()
	left, err := r.svc.Cancel(context.Background(), b.ID, meetingwire.MeetingBookingRepeatSeries)
	if err != nil || len(left.Bookings) != 0 || !slices.Contains(r.p.stops(), joins[len(joins)-1].JoinID) {
		t.Fatalf("Cancel = %+v, %v; stopped %v", left, err, r.p.stops())
	}
	if _, err := r.svc.Cancel(context.Background(), b.ID, meetingwire.MeetingBookingRepeatSeries); !errors.Is(err, meetingwire.ErrNotFound) {
		t.Fatalf("cancelling again: %v", err)
	}
	once := r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", Input: "123 456 789", Start: r.clock.Now().Add(48 * time.Hour)})
	if _, err := r.svc.Skip(context.Background(), once.ID, ""); !errors.Is(err, meetingwire.ErrBadInput) {
		t.Fatalf("skipping a once booking: %v", err)
	}
}

type blockingJoinProvider struct {
	*fakeProvider
	inJoin      chan struct{}
	releaseJoin chan struct{}
	once        sync.Once
}

func (p *blockingJoinProvider) Join(ctx context.Context, order meetingwire.JoinOrder) (meetingwire.MeetingJoin, error) {
	p.once.Do(func() {
		close(p.inJoin)
		<-p.releaseJoin
	})
	return p.fakeProvider.Join(ctx, order)
}

func TestSkipSeriesOccurrenceWhileHoldPending(t *testing.T) {
	d1 := base.Add(2 * time.Hour)
	week := 7 * 24 * time.Hour

	t.Run("transient error then skip releases pending hold without retrying join", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) {
			p.joinState = meetingwire.MeetingJoinStateWaiting
			p.joinErr = errors.New("temporary provider outage")
		})
		r.setCalendar(
			occ("k_1", "k_0", "Sync", d1, time.Hour, "888888888"),
			occ("k_2", "k_0", "Sync", d1.Add(week), time.Hour, "888888888"),
		)
		b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))

		// Hand-over starts and fails transiently, leaving a pending hold with RetryAt.
		r.at(d1.Add(-4 * time.Minute))
		if h := r.svc.kept().holder; h == nil || h.State != holdPending || h.Inst.Event != "k_1" {
			t.Fatalf("holder after transient join error = %+v, want holdPending for k_1", h)
		}
		if len(r.p.joined()) != 0 {
			t.Fatalf("joins before skip = %d, want 0", len(r.p.joined()))
		}

		// Owner skips the occurrence shown while its hand-over is pending.
		if _, err := r.svc.Skip(t.Context(), b.ID, ""); err != nil {
			t.Fatalf("Skip: %v", err)
		}
		r.p.set(func(p *fakeProvider) { p.joinErr = nil })

		// Even before RetryAt elapses, the next sweep releases the skipped hold instead of blocking.
		r.at(d1.Add(-3*time.Minute - 30*time.Second))
		if h := r.svc.kept().holder; h != nil {
			t.Errorf("holder after skip before RetryAt = %+v, want nil", h)
		}
		if joins := r.p.joined(); len(joins) != 0 {
			t.Errorf("retried join for skipped occurrence before RetryAt: %+v", joins)
		}

		// After RetryAt passes, the skipped occurrence must still never be joined.
		r.at(d1.Add(-2 * time.Minute))
		if joins := r.p.joined(); len(joins) != 0 {
			t.Fatalf("joined skipped occurrence k_1 after RetryAt: %+v", joins)
		}
		if list := r.bookings(t); len(list) != 1 || list[0].Next == nil || list[0].Next.EventID != "k_2" {
			t.Fatalf("bookings after skip = %+v, want next k_2", list)
		}

		// The following week's occurrence still joins normally.
		r.at(d1.Add(week - 4*time.Minute))
		if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "k_2" {
			t.Fatalf("joins at k_2 = %+v, want single join for k_2", joins)
		}
	})

	t.Run("skip while provider already accepted wait stops wait and releases hold", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) {
			p.joinState = meetingwire.MeetingJoinStateWaiting
			p.joinErr = errors.New("reply cut off")
			p.joinTaken = true
			p.slowStops = 1
		})
		r.setCalendar(
			occ("k_1", "k_0", "Sync", d1, time.Hour, "888888888"),
			occ("k_2", "k_0", "Sync", d1.Add(week), time.Hour, "888888888"),
		)
		b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))

		r.at(d1.Add(-4 * time.Minute))
		h := r.svc.kept().holder
		if h == nil || h.State != holdPending {
			t.Fatalf("holder = %+v, want holdPending", h)
		}
		joinID := h.Join

		if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
			t.Fatalf("Skip: %v", err)
		}
		r.p.set(func(p *fakeProvider) { p.joinErr = nil })

		// Next sweep stops the lingering wait and releases the pending hold without re-asking Join.
		r.at(d1.Add(-2 * time.Minute))
		if got := r.p.Holds(t.Context(), joinID); got != meetingwire.HoldNone {
			t.Fatalf("provider hold after sweep = %v, want HoldNone", got)
		}
		if got := r.svc.kept().holder; got != nil {
			t.Fatalf("holder after sweep = %+v, want nil", got)
		}
		if joins := r.p.joined(); len(joins) != 1 {
			t.Fatalf("joins = %d, want 1 (must not re-ask Join)", len(joins))
		}
	})

	t.Run("skip racing in-flight askJoin stops waiting join when settle runs", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		bp := &blockingJoinProvider{
			fakeProvider: r.p,
			inJoin:       make(chan struct{}),
			releaseJoin:  make(chan struct{}),
		}
		r.host.mu.Lock()
		r.host.providers = []meetingwire.Provider{bp}
		r.host.mu.Unlock()
		r.setCalendar(
			occ("k_1", "k_0", "Sync", d1, time.Hour, "888888888"),
			occ("k_2", "k_0", "Sync", d1.Add(week), time.Hour, "888888888"),
		)
		b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))

		r.clock.set(d1.Add(-4 * time.Minute))
		sweepDone := make(chan struct{})
		go func() {
			defer close(sweepDone)
			r.svc.Sweep(t.Context())
		}()

		<-bp.inJoin
		// Skip runs while askJoin is in flight and before the provider registers the join:
		// Skip's immediate stopNow sees HoldNone and drops the stop entry.
		if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
			t.Fatalf("Skip during in-flight askJoin: %v", err)
		}
		close(bp.releaseJoin)
		<-sweepDone

		joins := r.p.joined()
		if len(joins) != 1 {
			t.Fatalf("joins = %d, want 1", len(joins))
		}
		if got := r.p.Holds(t.Context(), joins[0].JoinID); got != meetingwire.HoldNone {
			t.Fatalf("provider hold after racing skip+settle = %v, want HoldNone (skipped wait must be stopped)", got)
		}
		r.at(d1.Add(-3 * time.Minute))
		if got := r.svc.kept().holder; got != nil {
			t.Fatalf("holder after follow-up sweep = %+v, want nil", got)
		}
	})

	t.Run("skip while pending when provider already joined keeps active meeting", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) {
			p.joinState = meetingwire.MeetingJoinStateJoined
			p.joinErr = errors.New("reply cut off")
			p.joinTaken = true
		})
		r.setCalendar(
			occ("k_1", "k_0", "Sync", d1, time.Hour, "888888888"),
			occ("k_2", "k_0", "Sync", d1.Add(week), time.Hour, "888888888"),
		)
		b := r.book(t, series(meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "k_1"}))

		r.at(d1.Add(-4 * time.Minute))
		if _, err := r.svc.Skip(t.Context(), b.ID, "k_1"); err != nil {
			t.Fatalf("Skip: %v", err)
		}
		r.p.set(func(p *fakeProvider) { p.joinErr = nil })

		r.at(d1.Add(-2 * time.Minute))
		if h := r.svc.kept().holder; h == nil || h.State != holdJoined {
			t.Fatalf("holder = %+v, want holdJoined (meeting already in progress stays)", h)
		}
		if joins := r.p.joined(); len(joins) != 1 {
			t.Fatalf("joins = %d, want 1", len(joins))
		}
	})
}

func TestATypedMeetingIsBookedAtItsStart(t *testing.T) {
	r := newRig(t)
	start := base.Add(3 * time.Hour)
	b := r.book(t, meetingwire.MeetingBookingRequest{Input: "123-456-789", Start: start})
	if b.Provider != "fake" || b.MeetingDisplay != "123 456 789" || b.Next == nil || !b.Next.Start.Equal(start) || b.Title != "" {
		t.Fatalf("booking = %+v", b)
	}
	if again := r.book(t, meetingwire.MeetingBookingRequest{Input: "123456789", Start: start}); again.ID != b.ID {
		t.Fatalf("booking the same meeting again made another: %+v", again)
	}
	for _, bad := range []meetingwire.MeetingBookingRequest{
		{Input: "123456789"},                                        // no start
		{Input: "not a meeting", Start: start},                      // not a meeting
		{Input: "123456789", Start: base.Add(400 * 24 * time.Hour)}, // too far ahead
		{Input: "123456789", Start: start, Repeat: meetingwire.MeetingBookingRepeatSeries},
	} {
		if _, err := r.svc.Book(context.Background(), OwnerBooking(bad)); !errors.Is(err, meetingwire.ErrBadInput) {
			t.Errorf("Book(%+v) = %v, want ErrBadInput", bad, err)
		}
	}
	r.at(start.Add(-10 * time.Minute))
	if n := len(r.p.joined()); n != 0 {
		t.Fatalf("joined early")
	}
	r.at(start.Add(-4 * time.Minute))
	if joins := r.p.joined(); len(joins) != 1 || joins[0].Meeting != "123456789" || joins[0].Event != "" {
		t.Fatalf("joins = %+v", joins)
	}
}

func TestBookingsGoWithTheProvidersAccountOrSwitch(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("x_0", "", "Board", base.Add(30*time.Hour), time.Hour, "999999999"))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x_0"})

	// Left out of the build: kept untouched.
	r.host.mu.Lock()
	r.host.providers = nil
	r.host.mu.Unlock()
	r.at(base.Add(time.Hour))
	if !strings.Contains(r.host.stored(), "x_0") {
		t.Fatalf("a provider that is not here dropped its bookings: %s", r.host.stored())
	}
	r.host.mu.Lock()
	r.host.providers = []meetingwire.Provider{r.p}
	r.host.mu.Unlock()

	// Another account: dropped, quietly.
	r.p.set(func(p *fakeProvider) { p.owner = "acct-2" })
	r.at(base.Add(2 * time.Hour))
	if list := r.bookings(t); len(list) != 0 || strings.Contains(r.host.stored(), "x_0") {
		t.Fatalf("another account kept the bookings: %+v %s", list, r.host.stored())
	}
	if len(r.p.notices()) != 0 {
		t.Fatalf("someone was told: %v", r.p.notices())
	}

	// Joining turned off: revoked.
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "x_0"})
	r.p.set(func(p *fakeProvider) { p.state = meetingwire.BindingOff })
	r.at(base.Add(3 * time.Hour))
	if strings.Contains(r.host.stored(), "x_0") {
		t.Fatalf("joining off kept the bookings: %s", r.host.stored())
	}
	if _, err := r.svc.Bookings(context.Background()); !errors.Is(err, meetingwire.ErrOff) {
		t.Fatalf("Bookings with no provider on: %v", err)
	}
}

func TestJoinNowByEventOrInput(t *testing.T) {
	r := newRig(t)
	r.setCalendar(occ("n_0", "", "Now", base.Add(-10*time.Minute), time.Hour, "121212121"))
	j, err := r.svc.Join(context.Background(), meetingwire.MeetingJoinRequest{Provider: "fake", EventID: "n_0"})
	if err != nil || j.State != meetingwire.MeetingJoinStateJoined || j.JoinID == "" {
		t.Fatalf("Join = %+v, %v", j, err)
	}
	if joins := r.p.joined(); joins[0].Meeting != "121212121" || joins[0].Background || !joins[0].GiveUp.Equal(base.Add(50*time.Minute)) || joins[0].Account != "acct-1" {
		t.Fatalf("joins = %+v", joins)
	}
	// One meeting at a time: another join now is told so while the first holds the assistant.
	busy, err := r.svc.Join(context.Background(), meetingwire.MeetingJoinRequest{Input: "343434343"})
	if err != nil || busy.State != meetingwire.MeetingJoinStateFailed || busy.Reason != "busy" || len(r.p.joined()) != 1 {
		t.Fatalf("a second join now = %+v, %v", busy, err)
	}
	r.p.set(func(p *fakeProvider) { p.holds[j.JoinID] = meetingwire.HoldNone })
	if j2, err := r.svc.Join(context.Background(), meetingwire.MeetingJoinRequest{Input: "343 434 343"}); err != nil || j2.State != meetingwire.MeetingJoinStateJoined {
		t.Fatalf("a join after the first let go = %+v, %v", j2, err)
	}
	if _, err := r.svc.Join(context.Background(), meetingwire.MeetingJoinRequest{Input: "https://example.com/nothing"}); !errors.Is(err, meetingwire.ErrBadInput) {
		t.Fatalf("a link no provider reads: %v", err)
	}
	if _, err := r.svc.Join(context.Background(), meetingwire.MeetingJoinRequest{Input: "343434343", Passcode: strings.Repeat("9", 65)}); !errors.Is(err, meetingwire.ErrBadInput) {
		t.Fatalf("a passcode the provider refuses: %v", err)
	}
	st, err := r.svc.JoinStatus(context.Background(), j.JoinID)
	if err != nil || st.JoinID != j.JoinID {
		t.Fatalf("JoinStatus = %+v, %v", st, err)
	}
	if _, err := r.svc.JoinStatus(context.Background(), "nope"); !errors.Is(err, meetingwire.ErrNotFound) {
		t.Fatalf("JoinStatus of an unknown join: %v", err)
	}
}

func TestNoProviderMeansOff(t *testing.T) {
	svc := New(&fakeHost{settings: map[string][]byte{}})
	svc.noLoop = true
	if svc.On() {
		t.Fatal("on without a provider")
	}
	if _, err := svc.Upcoming(context.Background(), time.Time{}, 14); !errors.Is(err, meetingwire.ErrOff) {
		t.Fatalf("Upcoming: %v", err)
	}
	if _, err := svc.Book(context.Background(), OwnerBooking(meetingwire.MeetingBookingRequest{Input: "123456789", Start: base})); !errors.Is(err, meetingwire.ErrOff) {
		t.Fatalf("Book: %v", err)
	}
}

func TestUpcomingDetailedIncludesLocationAttendeesAndRedactsPrivateEvents(t *testing.T) {
	r := newRig(t)
	inPerson := meetingwire.Occurrence{
		Event:       "ev_room",
		Title:       "Coffee 1:1",
		Start:       base.Add(30 * time.Minute),
		End:         base.Add(time.Hour),
		IsOrganizer: true,
		Location:    "Building 4 Room 202",
		Attendees:   []string{"Jordan Chen", "Marcus Lin"},
	}
	privateEv := meetingwire.Occurrence{
		Event:         "ev_private",
		Title:         "SECRETEVENT therapy",
		Start:         base.Add(2 * time.Hour),
		End:           base.Add(3 * time.Hour),
		Meeting:       "111222333",
		Display:       "111 222 333",
		OrganizerName: "SECRETORG Example",
		Location:      "SECRETROOM clinic",
		Attendees:     []string{"SECRETPERSON Example"},
		Private:       true,
	}
	farFuture := meetingwire.Occurrence{
		Event:    "ev_far",
		Title:    "Quarterly Review",
		Start:    base.Add(20 * 24 * time.Hour),
		End:      base.Add(20*24*time.Hour + time.Hour),
		Location: "Main Hall",
	}
	r.setCalendar(inPerson, privateEv, farFuture)

	ownerView, err := r.svc.UpcomingDetailed(context.Background(), time.Time{}, 30, false)
	if err != nil || len(ownerView.Events) != 3 {
		t.Fatalf("owner UpcomingDetailed = %+v, %v", ownerView, err)
	}
	if ownerView.Events[0].Location != "Building 4 Room 202" || !slices.Equal(ownerView.Events[0].Attendees, []string{"Jordan Chen", "Marcus Lin"}) {
		t.Fatalf("owner event location/attendees = %+v", ownerView.Events[0])
	}
	if ownerView.Events[1].Title != "SECRETEVENT therapy" || !ownerView.Events[1].Private {
		t.Fatalf("owner private event should stay visible to owner: %+v", ownerView.Events[1])
	}

	// Extension callers holding appointments.read get 7-day busy blocks only (no details, no >7d events).
	extView, err := r.svc.UpcomingDetailed(context.Background(), time.Time{}, 38, true)
	if err != nil || len(extView.Events) != 2 {
		t.Fatalf("extension UpcomingDetailed = %+v, %v", extView, err)
	}
	if !extView.Until.Equal(base.Add(7 * 24 * time.Hour)) {
		t.Fatalf("extension until = %v, want +7d", extView.Until)
	}
	for i, ev := range extView.Events {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Provider != "fake" || ev.Start.IsZero() || ev.End.IsZero() {
			t.Fatalf("busy block %d missing time/provider: %+v", i, ev)
		}
		if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "Coffee") ||
			strings.Contains(string(raw), "Building 4") || strings.Contains(string(raw), "Jordan") ||
			ev.EventID != "" || ev.Title != "" || ev.Location != "" || ev.OrganizerName != "" ||
			ev.MeetingDisplay != "" || len(ev.Attendees) != 0 || ev.Private {
			t.Fatalf("busy block %d leaked details: %s", i, raw)
		}
	}
	// Passing from beyond +7d also returns no events for busyOnly callers.
	farExt, err := r.svc.UpcomingDetailed(context.Background(), base.Add(15*24*time.Hour), 7, true)
	if err != nil || len(farExt.Events) != 0 {
		t.Fatalf("extension future from = %+v, %v, want 0 events", farExt, err)
	}
}

func TestExtensionBusyOnlyReadDoesNotShrinkOwnerCalendarCache(t *testing.T) {
	r := newRig(t)
	nearEv := meetingwire.Occurrence{
		Event:   "ev_near",
		Title:   "Standup",
		Start:   base.Add(2 * 24 * time.Hour),
		End:     base.Add(2*24*time.Hour + 30*time.Minute),
		Meeting: "111222333",
		Display: "111 222 333",
	}
	midEv := meetingwire.Occurrence{
		Event:   "ev_mid",
		Title:   "Mid-Month Sync",
		Start:   base.Add(12 * 24 * time.Hour),
		End:     base.Add(12*24*time.Hour + time.Hour),
		Meeting: "444555666",
		Display: "444 555 666",
	}
	farEv := meetingwire.Occurrence{
		Event:   "ev_far",
		Title:   "Monthly Review",
		Start:   base.Add(25 * 24 * time.Hour),
		End:     base.Add(25*24*time.Hour + time.Hour),
		Meeting: "777888999",
		Display: "777 888 999",
	}
	r.setCalendar(nearEv, midEv, farEv)

	ownerBefore, err := r.svc.UpcomingDetailed(context.Background(), time.Time{}, 30, false)
	if err != nil || len(ownerBefore.Events) != 3 || !ownerBefore.Until.Equal(base.Add(30*24*time.Hour)) {
		t.Fatalf("owner UpcomingDetailed before = %+v, %v", ownerBefore, err)
	}
	// Extension busy-only read (capped at 7 days) must not replace the owner's 30-day cache.
	extView, err := r.svc.UpcomingDetailed(context.Background(), time.Time{}, 38, true)
	if err != nil || len(extView.Events) != 1 || !extView.Until.Equal(base.Add(7*24*time.Hour)) {
		t.Fatalf("extension UpcomingDetailed = %+v, %v", extView, err)
	}
	k := calKey{r.p.ID(), r.p.owner}
	if _, ok := r.svc.cached(k, midEv.Event); !ok {
		t.Fatalf("extension busy-only read evicted %s from owner calendar cache", midEv.Event)
	}
	if _, ok := r.svc.cached(k, farEv.Event); !ok {
		t.Fatalf("extension busy-only read evicted %s from owner calendar cache", farEv.Event)
	}
	// Booking midEv uses the preserved owner cache without an extra provider Event() lookup.
	_ = r.book(t, meetingwire.MeetingBookingRequest{
		Provider: r.p.ID(),
		EventID:  midEv.Event,
		Repeat:   meetingwire.MeetingBookingRepeatOnce,
	})
	r.p.mu.Lock()
	eventAsks := r.p.eventAsk
	r.p.mu.Unlock()
	if eventAsks != 0 {
		t.Fatalf("provider Event() calls after extension read = %d, want 0 (cache preserved)", eventAsks)
	}
	// Owner read after extension read still returns the full 30-day horizon and all 3 events.
	ownerAfter, err := r.svc.UpcomingDetailed(context.Background(), time.Time{}, 30, false)
	if err != nil || len(ownerAfter.Events) != 3 || !ownerAfter.Until.Equal(ownerBefore.Until) {
		t.Fatalf("owner UpcomingDetailed after = %+v, %v; want 3 events until %v", ownerAfter, err, ownerBefore.Until)
	}
}
