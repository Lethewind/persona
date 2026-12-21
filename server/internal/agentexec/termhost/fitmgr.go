package termhost

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// FitCheckEvery is how often a drive looks whether its fit still holds and whether the hub still renews it.
var FitCheckEvery = 2 * time.Second

// FitSweepEvery is how often a connection looks again for fits it could not give back yet.
var FitSweepEvery = time.Minute

// Fit drives the session's terminal by fitting it to the app's grid. A drive before it on the same pane hands its
// fit over (no size given back in between); the fit waits until a drive letting go of the pane has.
func (m *Manager) Fit(ctx context.Context, id string, f host.Fitter, pane host.PaneRef, p ControlRequest) (WatchOutcome, error) {
	book := BookFor(m.d.Dir())
	var inherited *fit
	if old := m.d.TermStreamOf(id); old != nil {
		old.mu.Lock()
		if old.fit != nil && old.fit.pane == pane {
			old.handover, inherited = true, old.fit
		}
		old.mu.Unlock()
		m.d.SetTermStream(id, nil)
	}
	unlock := book.Lock(pane.String())
	rec := fitRecord{ID: NewFitID(), Kind: pane.Kind, Pane: pane.String(), At: time.Now()}
	kept := false
	cols, rows, hold, err := f.Fit(ctx, pane, p.Cols(), p.Rows(), p.Takeover(), func(h string) error {
		rec.Hold = h
		if err := book.Keep(rec); err != nil {
			return err
		}
		kept = true
		return nil
	})
	if err != nil {
		// Whatever may be at the phone's size now goes back: a fit whose outcome is unknown (hold), or the last drive's,
		// handed over to this one that did not come (under this drive's record once kept, else still under its own).
		switch {
		case hold != "":
			m.UnfitRecord(f, pane.String(), rec.ID, hold)
		case inherited != nil && kept:
			m.UnfitRecord(f, pane.String(), rec.ID, rec.Hold)
		case inherited != nil:
			m.UnfitRecord(inherited.f, pane.String(), inherited.id, inherited.hold)
		case kept:
			book.Drop(pane.String(), rec.ID)
		}
		unlock()
		if errors.Is(err, host.ErrUnsupported) { // an Orca without the call: the plain view, as before
			return WatchOutcome{}, ErrNoStream
		}
		return WatchOutcome{}, err
	}
	rec.Hold = hold
	if kerr := book.Keep(rec); kerr != nil {
		m.d.Logf("terminal %s: the fit's record could not be updated: %v", id, kerr)
	}
	unlock()
	sctx, cancel := context.WithCancel(m.d.ConnContext(ctx)) // ends with the connection, as Watch's (#5331)
	s := NewLeasedStream(cancel, nil, Size{}, 0, m.d.LeaseDuration())
	s.mu.Lock()
	s.fit = &fit{f: f, pane: pane, hold: hold, id: rec.ID, cols: cols, rows: rows}
	s.mu.Unlock()
	m.d.SetTermStream(id, s)
	go m.fitLoop(sctx, id, s)
	m.d.Logf("terminal %s: fitted %s to %d×%d for the app driving it", id, pane.String(), cols, rows)
	return WatchOutcome{cols: cols, rows: rows, control: true, fitted: true}, nil
}

// unfitRecord gives a fit back (the pane's lock held) and drops its record, or leaves the record for a sweep when the
// host could not tell.
func (m *Manager) UnfitRecord(f host.Fitter, pane, id, hold string) {
	ctx, cancel := context.WithTimeout(context.Background(), FitUnfitWait)
	defer cancel()
	book := BookFor(m.d.Dir())
	if err := f.Unfit(ctx, hold); err != nil {
		m.d.Logf("terminal %s: the computer's size could not be given back yet (%v); it is tried again later", pane, err)
		book.Orphan(id)
		return
	}
	book.Drop(pane, id)
}

// fitLoop holds a fit until the hub lets go (unwatch, a watch that replaces it, its connection ending: ctx), the
// lease runs out, the fit is taken back at the computer or the terminal goes; then the size goes back, and when the
// end was not the hub's word, terminal.end tells it why.
func (m *Manager) fitLoop(ctx context.Context, id string, s *Stream) {
	t := time.NewTicker(FitCheckEvery)
	defer t.Stop()
	var why error
	for why == nil {
		select {
		case <-ctx.Done():
			m.LetGoFit(s)
			return
		case <-t.C:
		}
		if s.LeaseOver() {
			why = errors.New("the hub stopped renewing the terminal control")
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, FitCheckEvery*2)
		err := s.fit.f.FitHeld(cctx, s.fit.hold)
		cancel()
		if errors.Is(err, host.ErrTakenOver) || errors.Is(err, host.ErrGone) {
			why = err
		}
	}
	m.LetGoFit(s)
	mine := m.d.RemoveTermStreamIfCurrent(id, s)
	s.CancelFunc()()
	m.d.Logf("terminal %s: the fit ended: %v", id, why)
	if mine && m.d.HasPeer() {
		m.d.NotifyTerminalEnd(id, why.Error(), true, errors.Is(why, host.ErrTakenOver), errors.Is(why, host.ErrTakenBack))
	}
}

// letGoFit gives the drive's fit back, once, unless the next drive took it over as it is.
func (m *Manager) LetGoFit(s *Stream) {
	s.mu.Lock()
	if s.leaving {
		s.mu.Unlock()
		return
	}
	s.leaving = true
	handover, f := s.handover, s.fit
	s.mu.Unlock()
	if f == nil {
		return
	}
	unlock := BookFor(m.d.Dir()).Lock(f.pane.String())
	defer unlock()
	if handover {
		return // the next drive's record replaces this one
	}
	m.UnfitRecord(f.f, f.pane.String(), f.id, f.hold)
}

// SweepFits gives back the fits no drive holds at once and then every FitSweepEvery, as long as the connection lasts.
func (m *Manager) SweepFits(ctx context.Context) {
	for {
		m.SweepFitsOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(FitSweepEvery):
		}
	}
}

// SweepFitsOnce gives back what no drive holds now (one look at the book; nothing to do is a map read).
func (m *Manager) SweepFitsOnce(ctx context.Context) {
	for _, r := range BookFor(m.d.Dir()).Left() {
		if ctx.Err() != nil {
			return
		}
		m.sweepFit(r)
	}
}

func (m *Manager) sweepFit(r fitRecord) {
	book := BookFor(m.d.Dir())
	unlock := book.Lock(r.Pane)
	defer unlock()
	if !book.Still(r) {
		return // a drive fitted the pane since: its record replaced this one
	}
	f := m.d.FitterForKind(r.Kind)
	if f == nil {
		book.Drop(r.Pane, r.ID) // no host of that kind on this node: nothing can give it back
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), FitUnfitWait)
	defer cancel()
	if err := f.Unfit(ctx, r.Hold); err != nil {
		if time.Since(r.At) > FitRecordMaxAge {
			book.Drop(r.Pane, r.ID)
		}
		return
	}
	m.d.Logf("terminal: gave %s back its size from before a phone drove it (a fit an earlier run left)", r.Pane)
	book.Drop(r.Pane, r.ID)
}
