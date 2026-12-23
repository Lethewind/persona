package rolepipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type roundHost struct {
	*deliveryFixture
	start    func() (proto.Session, error)
	next     int
	failLoad bool
}

func (h *roundHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	if h.failLoad {
		h.failLoad = false
		return nil, errors.New("temporary read failure")
	}
	return h.load()
}

func TestRoundTimeoutAfterTemporaryFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := parallelPipeline(t, 2, "@qa", "@sec")
		h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, failLoad: true}
		ScheduleSeatTimeout(t.Context(), h, 1, p)
		time.Sleep(SeatTimeout + time.Minute)
		synctest.Wait()
		got, _ := h.load()
		if got.State != assistantwire.RolePipelineNeedsUser {
			t.Fatalf("lost timeout after failed read: %s", got.State)
		}
	})
}

func TestRoundBlockedReceiptCannotReplaceLockedHead(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	receipt := assistantwire.RolePipelineReceipt{StageIndex: 1, SeatRole: "@qa", Kind: assistantwire.RoleReceiptBlocked, Head: strings.Repeat("b", 40)}
	if _, err := Decide(p, receipt, time.Now()); !errors.Is(err, ErrInvalid) || p.Stages[1].VerifySeats[0].Head != LastProducedHead(p) {
		t.Fatalf("blocked receipt changed the locked commit: %+v, %v", p.Stages[1].VerifySeats[0], err)
	}
}

func TestRoundReceiptDoesNotRetryAcrossRework(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	store := newTestCASStore(p)
	save := func(next *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
		if expected == 0 {
			p.ReworkRounds++
			EnterParallelStage(p, p.Current)
			if _, err := store.save(p, 0, now); err != nil {
				t.Fatal(err)
			}
		}
		return store.save(next, expected, now)
	}
	_, _, err := ApplyReceipt(store.load, save, seatReceipt(1, "@qa", LastProducedHead(p), "pass"), 0, time.Now())
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("old receipt accepted after rework: %v", err)
	}
}

func (h *roundHost) Producer(context.Context, *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool) {
	return assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/work"}, true
}
func (h *roundHost) StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error) {
	return h.start()
}
func (h *roundHost) LinkSeat(context.Context, assistantwire.RolePipelineStageSession) error {
	h.links++
	return nil
}
func (h *roundHost) ReleaseProducers(context.Context) error { return nil }
func (h *roundHost) NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) {
	h.next++
}

func TestRoundStaggeredTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := parallelPipeline(t, 2, "@qa", "@sec")
		now := time.Now()
		SeatStarted(p, 1, "@qa", "box", "early", now)
		SeatStarted(p, 1, "@sec", "box", "late", now.Add(10*time.Second))
		h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}}
		ScheduleSeatTimeout(t.Context(), h, 1, p)
		time.Sleep(time.Minute)
		if _, _, err := ApplyReceipt(h.load, h.save, seatReceipt(1, "@qa", LastProducedHead(p), "pass"), 0, time.Now()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(SeatTimeout - time.Minute)
		synctest.Wait()
		if h.next != 0 || h.releases != 0 {
			t.Errorf("advanced on an empty timeout: next=%d releases=%d", h.next, h.releases)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		latest, _ := h.load()
		if latest.State != assistantwire.RolePipelineNeedsUser || h.next != 1 {
			t.Fatalf("last seat did not expire: %s, transitions=%d", latest.State, h.next)
		}
	})
}

func TestRoundReworkResetsParallelSeats(t *testing.T) {
	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.Stages = append(p.Stages, testPipeline(t, 2).Stages[2])
	head := LastProducedHead(p)
	for _, role := range []string{"@qa", "@sec"} {
		if _, err := Decide(p, seatReceipt(1, role, head, "pass"), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	target := 1
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: "changes", ReworkToStage: &target}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, seat := range p.Stages[target].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending || seat.Head != head || seat.SessionID != "" {
			t.Fatalf("stale seat after rework: %+v", seat)
		}
	}
}

type reportRoundHost struct {
	PersonalHost
	*testCASStore
	onLoad func()
}

func (h *reportRoundHost) On(context.Context) bool { return true }
func (h *reportRoundHost) Load(context.Context) (*assistantwire.RolePipeline, error) {
	p, err := h.load()
	if h.onLoad != nil {
		h.onLoad()
		h.onLoad = nil
	}
	return p, err
}
func (h *reportRoundHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *reportRoundHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}

func TestRoundReportRechecksSeat(t *testing.T) {
	for _, change := range []string{"document", "round", "session", "machine", "head", "sibling"} {
		t.Run(change, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@qa", "@sec")
			SeatStarted(p, 1, "@qa", "box", "original", time.Now())
			h := &reportRoundHost{testCASStore: newTestCASStore(p)}
			h.onLoad = func() {
				switch change {
				case "document":
					p.CreatedAt = p.CreatedAt.Add(time.Second)
				case "round":
					p.ReworkRounds++
				case "session":
					p.Stages[1].VerifySeats[0].SessionID = "replacement"
				case "machine":
					p.Stages[1].VerifySeats[0].MachineID = "another"
				case "head":
					p.Stages[1].VerifySeats[0].Head = strings.Repeat("b", 40)
				case "sibling":
					SeatStarted(p, 1, "@sec", "box", "other", time.Now())
				}
				if _, err := h.save(p, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			out := HandleReport(t.Context(), h, "box", "original", "blocked", "", "", "", "stuck", nil, nil, time.Now())
			got, _ := h.load()
			stale := change != "sibling"
			if out.Refused != stale || (got.Stages[1].VerifySeats[0].State == assistantwire.RolePipelineSeatStateRunning) != stale {
				t.Fatalf("report=%+v, seat=%+v", out, got.Stages[1].VerifySeats[0])
			}
		})
	}
}

func TestRoundStaleSeatStart(t *testing.T) {
	for _, change := range []string{"document", "round", "head", "replaced"} {
		t.Run(change, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@qa", "@sec")
			SeatStarted(p, 1, "@sec", "box", "other", time.Now())
			h := &roundHost{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}}
			h.start = func() (proto.Session, error) {
				switch change {
				case "document":
					p.CreatedAt = p.CreatedAt.Add(time.Second)
				case "round":
					p.ReworkRounds++
				case "head":
					p.Stages[1].VerifySeats[0].Head = strings.Repeat("b", 40)
				case "replaced":
					SeatStarted(p, 1, "@qa", "box", "replacement", time.Now())
				}
				if _, err := h.save(p, 0, time.Now()); err != nil {
					t.Error(err)
				}
				if change == "replaced" {
					return proto.Session{}, errors.New("old start failed")
				}
				return proto.Session{SessionID: "stale"}, nil
			}
			initial, _ := h.load()
			DispatchParallel(t.Context(), h, initial)
			got, _ := h.load()
			if got.Revision != 1 || h.links != 0 || change != "replaced" && h.releases != 1 {
				t.Fatalf("stale start changed current seat: rev=%d seat=%+v links=%d released=%d", got.Revision, got.Stages[1].VerifySeats[0], h.links, h.releases)
			}
		})
	}
}
