package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/netshape"
)

func TestCreditWindowControlReserveClamping(t *testing.T) {
	cases := []struct {
		name        string
		cwnd        int
		wantReserve int
		wantBulkLim int
		wantCtrlLim int
	}{
		{name: "zero", cwnd: 0, wantReserve: 0, wantBulkLim: 0, wantCtrlLim: 0},
		{name: "one_byte", cwnd: 1, wantReserve: 0, wantBulkLim: 1, wantCtrlLim: 1},
		{name: "two_bytes", cwnd: 2, wantReserve: 1, wantBulkLim: 1, wantCtrlLim: 2},
		{name: "three_bytes", cwnd: 3, wantReserve: 1, wantBulkLim: 2, wantCtrlLim: 3},
		{name: "small_512B", cwnd: 512, wantReserve: 256, wantBulkLim: 256, wantCtrlLim: 512},
		{name: "half_reserve", cwnd: controlCreditReserve / 2, wantReserve: controlCreditReserve / 4, wantBulkLim: controlCreditReserve / 4, wantCtrlLim: controlCreditReserve / 2},
		{name: "equal_reserve", cwnd: controlCreditReserve, wantReserve: controlCreditReserve / 2, wantBulkLim: controlCreditReserve / 2, wantCtrlLim: controlCreditReserve},
		{name: "window_min", cwnd: windowMin, wantReserve: controlCreditReserve, wantBulkLim: windowMin - controlCreditReserve, wantCtrlLim: windowMin},
		{name: "window_init", cwnd: windowInit, wantReserve: controlCreditReserve, wantBulkLim: windowInit - controlCreditReserve, wantCtrlLim: windowInit},
		{name: "window_max", cwnd: windowMax, wantReserve: controlCreditReserve, wantBulkLim: windowMax - controlCreditReserve, wantCtrlLim: windowMax},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := creditWindow{cwnd: tc.cwnd}
			requireEqual(t, w.controlReserve(), tc.wantReserve)
			requireEqual(t, w.limitFor(LaneControl), tc.wantCtrlLim)
			requireEqual(t, w.limitFor(LaneInteractive), tc.wantBulkLim)
			requireEqual(t, w.limitFor(LaneEvents), tc.wantBulkLim)
			requireEqual(t, w.limitFor(LaneBulk), tc.wantBulkLim)

			fsBulk := w.frameSize()
			fsCtrl := w.frameSizeFor(LaneControl)
			require(t, fsBulk > 0 && fsCtrl > 0, "frame sizes must stay positive: bulk=%d ctrl=%d", fsBulk, fsCtrl)

			if tc.cwnd == 0 {
				require(t, !w.roomFor(LaneControl, 1), "zero window must reject control frames")
				require(t, !w.roomFor(LaneBulk, 1), "zero window must reject bulk frames")
				return
			}

			require(t, fsBulk <= tc.wantBulkLim, "bulk frame %d exceeds bulk limit %d", fsBulk, tc.wantBulkLim)
			require(t, fsCtrl <= tc.wantCtrlLim, "control frame %d exceeds control limit %d", fsCtrl, tc.wantCtrlLim)
			require(t, w.roomFor(LaneBulk, fsBulk), "idle window must admit a bulk frame (%d <= %d)", fsBulk, tc.wantBulkLim)
			require(t, w.roomFor(LaneControl, fsCtrl), "idle window must admit a control frame (%d <= %d)", fsCtrl, tc.wantCtrlLim)
			// Bulk cannot exceed its capped limit even when inFlight == 0.
			require(t, !w.roomFor(LaneBulk, tc.wantBulkLim+1), "bulk must not cross into control reserve")
			// Control cannot exceed total cwnd even when inFlight == 0.
			require(t, !w.roomFor(LaneControl, tc.wantCtrlLim+1), "control must not exceed cwnd")
		})
	}
}

func TestLaneControlCreditNotStarvedUnderSaturation(t *testing.T) {
	windows := []struct {
		name string
		cwnd int
	}{
		{name: "small_4KiB", cwnd: 4 << 10},
		{name: "window_min", cwnd: windowMin},
		{name: "window_init", cwnd: windowInit},
	}

	for _, wtc := range windows {
		for _, floodLane := range []Lane{LaneInteractive, LaneBulk} {
			t.Run(fmt.Sprintf("%s/%s", wtc.name, floodLane), func(t *testing.T) {
				now := time.Unix(1_000_000, 0)
				lw := newLaneWriter(io.Discard, nil, nil, nil)
				lw.win.cwnd = wtc.cwnd
				lw.win.rate = 64_000 // also exercise slow-link creditBudget path

				bulkPayload := bytes.Repeat([]byte("b"), 256<<10)
				flood := &outLine{b: bulkPayload, lane: floodLane, credit: true, queued: now, done: make(chan error, 1)}
				if _, err := lw.enqueue(flood); err != nil {
					t.Fatal(err)
				}

				// Saturate the non-control lane until it stops on its credit cap.
				for {
					batch, _ := lw.fillLocked(nil, nil, now)
					require(t, lw.win.inFlight <= lw.win.limitFor(floodLane),
						"flood lane %s exceeded cap: inFlight=%d limit=%d cwnd=%d",
						floodLane, lw.win.inFlight, lw.win.limitFor(floodLane), lw.win.cwnd)
					require(t, lw.win.inFlight <= lw.win.cwnd, "inFlight %d exceeded cwnd %d", lw.win.inFlight, lw.win.cwnd)
					if len(batch) == 0 {
						break
					}
				}
				require(t, lw.win.inFlight > 0, "flood lane made no progress before stall")
				require(t, lw.win.cwnd-lw.win.inFlight >= lw.win.controlReserve(),
					"control reserve violated: cwnd=%d inFlight=%d reserve=%d",
					lw.win.cwnd, lw.win.inFlight, lw.win.controlReserve())

				inFlightBeforeUncredited := lw.win.inFlight

				// 1. Uncredited LaneControl RPCs (ping, sessions.list) dispatch immediately without touching inFlight.
				ping := &outLine{b: []byte(`{"id":"c1","method":"ping"}`), lane: LaneControl, credit: false, queued: now, done: make(chan error, 1)}
				list := &outLine{b: []byte(`{"id":"c2","method":"sessions.list"}`), lane: LaneControl, credit: false, queued: now, done: make(chan error, 1)}
				if _, err := lw.enqueue(ping); err != nil {
					t.Fatal(err)
				}
				if _, err := lw.enqueue(list); err != nil {
					t.Fatal(err)
				}
				batch, finished := lw.fillLocked(nil, nil, now)
				hs, _ := heads(t, batch)
				require(t, len(hs) == 2 && hs[0].lane == LaneControl && hs[1].lane == LaneControl,
					"expected both uncredited control frames immediately, got %+v", hs)
				require(t, len(finished) == 2, "expected both control lines to finish immediately")
				requireEqual(t, lw.win.inFlight, inFlightBeforeUncredited)

				// 2. Credited LaneControl frames fit in the reserved floor without waiting for flood ACKs.
				reserve := lw.win.controlReserve()
				ctrlSmall := &outLine{b: bytes.Repeat([]byte("c"), reserve/2), lane: LaneControl, credit: true, queued: now, done: make(chan error, 1)}
				if _, err := lw.enqueue(ctrlSmall); err != nil {
					t.Fatal(err)
				}
				batch, finished = lw.fillLocked(nil, nil, now)
				hs, ps := heads(t, batch)
				require(t, len(hs) == 1 && hs[0].lane == LaneControl && hs[0].fin,
					"expected credited control frame to dispatch immediately, got %+v", hs)
				requireEqual(t, len(ps[0]), reserve/2)
				require(t, len(finished) == 1 && finished[0] == ctrlSmall, "credited control line did not finish")
				require(t, lw.win.inFlight <= lw.win.cwnd, "inFlight %d exceeded cwnd %d", lw.win.inFlight, lw.win.cwnd)

				// 3. Multi-frame credited LaneControl line fragments to controlReserve and gets priority on ACK.
				ctrlLarge := &outLine{b: bytes.Repeat([]byte("L"), 2*reserve+17), lane: LaneControl, credit: true, queued: now, done: make(chan error, 1)}
				if _, err := lw.enqueue(ctrlLarge); err != nil {
					t.Fatal(err)
				}
				// Ack everything so far; flood lane is still queued with >200 KiB left.
				requireOK(t, lw.acked(lw.seq, clockMS(now)))
				lw.win.cwnd = wtc.cwnd // keep constrained window to verify fragmentation under saturation

				ctrlDone := false
				for !ctrlDone {
					batch, finished = lw.fillLocked(nil, nil, now)
					require(t, len(batch) > 0, "stalled while draining multi-frame control line")
					require(t, lw.win.inFlight <= lw.win.cwnd, "inFlight %d exceeded cwnd %d", lw.win.inFlight, lw.win.cwnd)
					hs, _ = heads(t, batch)
					require(t, hs[0].lane == LaneControl, "flood lane overtook queued control line: %+v", hs)
					for _, l := range finished {
						if l == ctrlLarge {
							ctrlDone = true
						}
					}
					requireOK(t, lw.acked(lw.seq, clockMS(now)))
					lw.win.cwnd = wtc.cwnd
				}
				require(t, flood.off < len(flood.b), "expected control line to finish well before bulk flood drained")
			})
		}
	}
}

func TestSmallPeerWindowNoBulkDeadlock(t *testing.T) {
	for _, cwnd := range []int{4096, 2048, 512, 16, 2, 1} {
		t.Run(fmt.Sprintf("cwnd_%d", cwnd), func(t *testing.T) {
			now := time.Unix(1_000_000, 0)
			lw := newLaneWriter(io.Discard, nil, nil, nil)
			lw.win.cwnd = cwnd

			payloadLen := min(3*cwnd+7, 16<<10)
			if payloadLen < 24 {
				payloadLen = 24
			}
			wantBulk := bytes.Repeat([]byte("d"), payloadLen)
			bulk := &outLine{b: wantBulk, lane: LaneBulk, credit: true, queued: now, done: make(chan error, 1)}
			if _, err := lw.enqueue(bulk); err != nil {
				t.Fatal(err)
			}

			var wire bytes.Buffer
			completed := false
			for step := 0; !completed && step < payloadLen+64; step++ {
				lw.win.cwnd = cwnd // pin peer's small advertised window
				batch, finished := lw.fillLocked(nil, nil, now)
				require(t, len(batch) > 0, "bulk deadlocked on small window cwnd=%d (off=%d/%d)", cwnd, bulk.off, len(bulk.b))
				require(t, lw.win.inFlight <= cwnd, "inFlight %d exceeded small cwnd %d", lw.win.inFlight, cwnd)
				require(t, lw.win.inFlight <= lw.win.limitFor(LaneBulk),
					"bulk inFlight %d exceeded bulk cap %d (cwnd=%d)", lw.win.inFlight, lw.win.limitFor(LaneBulk), cwnd)

				hs, _ := heads(t, batch)
				for _, h := range hs {
					require(t, h.size <= lw.win.limitFor(LaneBulk), "frame size %d exceeded bulk limit %d", h.size, lw.win.limitFor(LaneBulk))
				}
				wire.Write(batch)
				for _, l := range finished {
					if l == bulk {
						completed = true
					}
				}
				requireOK(t, lw.acked(lw.seq, clockMS(now)))
			}
			require(t, completed, "bulk line did not finish on cwnd=%d", cwnd)

			fr := newFrameReader(&wire, payloadLen+1024)
			require(t, fr.Scan(), "reassembly failed: %v", fr.Err())
			require(t, bytes.Equal(fr.Bytes(), wantBulk), "reassembled payload mismatch")
			require(t, !fr.Scan() && fr.Err() == nil, "unexpected trailing frame or error: %v", fr.Err())
		})
	}
}

func TestLaneControlCreditWindowUpdateAndCloseAccounting(t *testing.T) {
	t.Run("window_shrink_gives_control_first_recovery", func(t *testing.T) {
		now := time.Unix(1_000_000, 0)
		lw := newLaneWriter(io.Discard, nil, nil, nil)
		lw.win.cwnd = windowInit

		bulk := &outLine{b: bytes.Repeat([]byte("x"), 128<<10), lane: LaneBulk, credit: true, queued: now, done: make(chan error, 1)}
		if _, err := lw.enqueue(bulk); err != nil {
			t.Fatal(err)
		}
		for {
			b, _ := lw.fillLocked(nil, nil, now)
			if len(b) == 0 {
				break
			}
		}
		// Simulate cwnd shrinking to windowMin while more than windowMin is still in flight.
		firstSeq := lw.win.sent[0].seq
		lw.win.cwnd = windowMin
		ctrl := &outLine{b: bytes.Repeat([]byte("p"), 1024), lane: LaneControl, credit: true, queued: now, done: make(chan error, 1)}
		if _, err := lw.enqueue(ctrl); err != nil {
			t.Fatal(err)
		}
		// While inFlight > cwnd, neither lane may send.
		b, _ := lw.fillLocked(nil, nil, now)
		requireEqual(t, len(b), 0)

		// Drain ACKs one frame at a time; as soon as inFlight <= cwnd - 1024 (still > limitFor(LaneBulk) when applicable),
		// control must dispatch without overflowing cwnd.
		ctrlSent := false
		for seq := firstSeq; seq <= lw.seq && !ctrlSent; seq++ {
			requireOK(t, lw.acked(seq, clockMS(now)))
			lw.win.cwnd = windowMin
			batch, finished := lw.fillLocked(nil, nil, now)
			if len(batch) > 0 {
				require(t, lw.win.inFlight <= lw.win.cwnd, "inFlight %d exceeded shrunk cwnd %d", lw.win.inFlight, lw.win.cwnd)
				hs, _ := heads(t, batch)
				requireEqual(t, hs[0].lane, LaneControl)
				for _, l := range finished {
					if l == ctrl {
						ctrlSent = true
					}
				}
			}
		}
		require(t, ctrlSent, "control line never dispatched after window shrink and ACKs")
		requireOK(t, lw.acked(lw.seq, clockMS(now)))
		requireEqual(t, lw.win.inFlight, 0)
	})

	t.Run("close_and_write_error_release_stalled_lines", func(t *testing.T) {
		for _, mode := range []string{"close", "write_error"} {
			t.Run(mode, func(t *testing.T) {
				var failErr error
				var failMu sync.Mutex
				closed := make(chan struct{})
				var sink io.Writer = &buffered{}
				var failWrite atomic.Bool
				errBoom := errors.New("transport broken")
				if mode == "write_error" {
					sink = writerFunc(func(p []byte) (int, error) {
						if failWrite.Load() {
							return 0, errBoom
						}
						return len(p), nil
					})
				}

				lw := newLaneWriter(sink, closed, func(err error) {
					failMu.Lock()
					failErr = err
					failMu.Unlock()
				}, nil)
				lw.win.cwnd = windowMin
				lw.start()

				var gBulk, gCtrl writeGroup
				bulkPayload := bytes.Repeat([]byte("z"), 64<<10)
				gBulk.count, gBulk.bytes = 1, int64(len(bulkPayload))
				bulk := &outLine{group: &gBulk, charge: int64(len(bulkPayload)), b: bulkPayload, lane: LaneBulk, credit: true, queued: time.Now(), done: make(chan error, 1)}
				if _, err := lw.enqueue(bulk); err != nil {
					t.Fatal(err)
				}
				// Wait for bulk to saturate its 4 KiB cap and stall.
				eventually(t, func() bool {
					lw.mu.Lock()
					defer lw.mu.Unlock()
					return !lw.busy && lw.win.inFlight == lw.win.limitFor(LaneBulk)
				})

				// Enqueue a multi-frame credited control line that uses the 4 KiB reserve and stalls on its 2nd frame.
				ctrlPayload := bytes.Repeat([]byte("c"), 3*controlCreditReserve)
				gCtrl.count, gCtrl.bytes = 1, int64(len(ctrlPayload))
				ctrl := &outLine{group: &gCtrl, charge: int64(len(ctrlPayload)), b: ctrlPayload, lane: LaneControl, credit: true, queued: time.Now(), done: make(chan error, 1)}
				if _, err := lw.enqueue(ctrl); err != nil {
					t.Fatal(err)
				}
				eventually(t, func() bool {
					lw.mu.Lock()
					defer lw.mu.Unlock()
					return !lw.busy && lw.win.inFlight == lw.win.cwnd
				})

				// Also enqueue an unstarted waiting control line to verify NotSent wrapping on close/error.
				waitingPayload := []byte(`{"id":"w1","method":"ping"}`)
				gCtrl.mu.Lock()
				gCtrl.count++
				gCtrl.bytes += int64(len(waitingPayload))
				gCtrl.mu.Unlock()
				waiting := &outLine{group: &gCtrl, charge: int64(len(waitingPayload)), b: waitingPayload, lane: LaneControl, credit: true, queued: time.Now(), done: make(chan error, 1)}
				if _, err := lw.enqueue(waiting); err != nil {
					t.Fatal(err)
				}

				if mode == "close" {
					close(closed)
				} else {
					failWrite.Store(true)
					lw.mu.Lock()
					seq := lw.seq
					lw.mu.Unlock()
					requireOK(t, lw.acked(seq, clockMS(time.Now())))
				}

				for _, l := range []*outLine{bulk, ctrl, waiting} {
					err := receiveWithin(t, l.done, 5*time.Second, "stalled line did not finish on "+mode)
					require(t, err != nil, "expected error for line on %s", mode)
				}
				if mode == "close" {
					eventually(t, func() bool {
						gBulk.mu.Lock()
						defer gBulk.mu.Unlock()
						gCtrl.mu.Lock()
						defer gCtrl.mu.Unlock()
						return gBulk.count == 0 && gBulk.bytes == 0 && gCtrl.count == 0 && gCtrl.bytes == 0
					})
				} else {
					eventually(t, func() bool {
						failMu.Lock()
						defer failMu.Unlock()
						return errors.Is(failErr, errBoom)
					})
					gBulk.mu.Lock()
					requireEqual(t, gBulk.count, 0)
					requireEqual(t, gBulk.bytes, int64(0))
					gBulk.mu.Unlock()
					gCtrl.mu.Lock()
					requireEqual(t, gCtrl.count, 0)
					requireEqual(t, gCtrl.bytes, int64(0))
					gCtrl.mu.Unlock()
				}
			})
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestLaneControlCreditConcurrentStressRace hammers a live laneWriter with
// concurrent large lane-1/lane-3 floods, interleaved lane-0 control bursts
// (credited and uncredited), and intermittent ACKs under -race.
func TestLaneControlCreditConcurrentStressRace(t *testing.T) {
	closed := make(chan struct{})
	defer close(closed)

	type writtenFrame struct {
		lane Lane
		seq  uint64
		size int
	}
	var (
		lw          *laneWriter
		recMu       sync.Mutex
		written     []writtenFrame
		maxInFlight int
		maxOverCwnd int
		parseErr    error
		frameCh     = make(chan uint64, 4096)
	)

	sink := writerFunc(func(p []byte) (int, error) {
		var hs []frameHead
		b := p
		for len(b) > 0 {
			h, err := parseHead(b)
			if err != nil {
				recMu.Lock()
				if parseErr == nil {
					parseErr = err
				}
				recMu.Unlock()
				return len(p), nil
			}
			hs = append(hs, h)
			b = b[frameHeader+h.size:]
		}
		lw.mu.Lock()
		inFlight, cwnd := lw.win.inFlight, lw.win.cwnd
		lw.mu.Unlock()

		recMu.Lock()
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		if inFlight > cwnd && inFlight-cwnd > maxOverCwnd {
			maxOverCwnd = inFlight - cwnd
		}
		var lastSeq uint64
		for _, h := range hs {
			if h.kind == frameData {
				written = append(written, writtenFrame{lane: h.lane, seq: h.seq, size: h.size})
				lastSeq = h.seq
			}
		}
		recMu.Unlock()
		if lastSeq > 0 {
			select {
			case frameCh <- lastSeq:
			default:
			}
		}
		return len(p), nil
	})

	lw = newLaneWriter(sink, closed, func(err error) { t.Errorf("unexpected fail: %v", err) }, nil)
	lw.win.cwnd = windowMin // tight 8 KiB window: 4 KiB bulk cap + 4 KiB control reserve
	lw.start()

	// Pause ACKs initially while flooding lane 1 and lane 3, so non-control lanes hit their cap immediately.
	ackGate := make(chan struct{})
	ackStop := make(chan struct{})
	var ackWG sync.WaitGroup
	ackWG.Add(1)
	go func() {
		defer ackWG.Done()
		var highest uint64
		for {
			select {
			case <-ackStop:
				return
			case seq := <-frameCh:
				if seq > highest {
					highest = seq
				}
				select {
				case <-ackGate:
					// Keep pressure tight without shrinking below bytes already in flight.
					_ = lw.acked(highest, clockMS(time.Now()))
					lw.mu.Lock()
					if lw.win.cwnd > windowMin && lw.win.inFlight <= windowMin {
						lw.win.cwnd = windowMin
					}
					lw.mu.Unlock()
				case <-ackStop:
					return
				}
			}
		}
	}()

	// Launch concurrent large floods on LaneInteractive (lane 1) and LaneBulk (lane 3).
	var floodWG sync.WaitGroup
	floodLines := make([]*outLine, 0, 16)
	var floodLinesMu sync.Mutex
	for _, lane := range []Lane{LaneInteractive, LaneBulk} {
		floodWG.Add(1)
		go func(lane Lane) {
			defer floodWG.Done()
			payload := bytes.Repeat([]byte("f"), 32<<10)
			for range 8 {
				l := &outLine{b: payload, lane: lane, credit: true, queued: time.Now(), done: make(chan error, 1)}
				if _, err := lw.enqueue(l); err != nil {
					t.Errorf("enqueue flood %s: %v", lane, err)
					return
				}
				floodLinesMu.Lock()
				floodLines = append(floodLines, l)
				floodLinesMu.Unlock()
			}
		}(lane)
	}

	// Wait until the floods saturate the non-control credit cap while ACKs are still paused.
	eventually(t, func() bool {
		lw.mu.Lock()
		defer lw.mu.Unlock()
		return lw.win.inFlight >= lw.win.limitFor(LaneBulk)
	})

	// While ACKs remain completely paused (bulk/lane-1 stalled!), dispatch lane-0 control frames:
	// 1) Multiple uncredited ping / sessions.list control frames.
	for i := range 20 {
		l := &outLine{b: fmt.Appendf(nil, `{"id":"p%d","method":"ping"}`, i), lane: LaneControl, credit: false, queued: time.Now(), done: make(chan error, 1)}
		if _, err := lw.enqueue(l); err != nil {
			t.Fatal(err)
		}
		requireOK(t, receiveWithin(t, l.done, 2*time.Second, "uncredited control stalled during saturation"))
	}
	// 2) Credited lane-0 frames fitting inside the 4 KiB reserved floor.
	for i := range 4 {
		l := &outLine{b: bytes.Repeat([]byte("k"), controlCreditReserve/4), lane: LaneControl, credit: true, queued: time.Now(), done: make(chan error, 1)}
		if _, err := lw.enqueue(l); err != nil {
			t.Fatal(err)
		}
		requireOK(t, receiveWithin(t, l.done, 2*time.Second, fmt.Sprintf("credited control #%d stalled during saturation", i)))
	}

	// Now open the ACK gate and continue blasting concurrent lane-0 control bursts while the floods drain.
	close(ackGate)
	// Kick an initial ACK for frames sent before ackGate opened.
	lw.mu.Lock()
	initSeq := lw.seq
	lw.mu.Unlock()
	requireOK(t, lw.acked(initSeq, clockMS(time.Now())))

	var ctrlWG sync.WaitGroup
	ctrlWG.Add(1)
	go func() {
		defer ctrlWG.Done()
		for i := range 60 {
			credit := i%3 == 0
			size := 64
			if credit {
				size = 512
			}
			l := &outLine{b: bytes.Repeat([]byte("c"), size), lane: LaneControl, credit: credit, queued: time.Now(), done: make(chan error, 1)}
			if _, err := lw.enqueue(l); err != nil {
				t.Errorf("enqueue control: %v", err)
				return
			}
			select {
			case err := <-l.done:
				if err != nil {
					t.Errorf("control burst %d failed: %v", i, err)
					return
				}
			case <-time.After(5 * time.Second):
				t.Errorf("control burst %d stalled", i)
				return
			}
		}
	}()

	floodWG.Wait()
	ctrlWG.Wait()

	// Drain all remaining flood lines by pumping ACKs until every flood line completes.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		floodLinesMu.Lock()
		lines := append([]*outLine(nil), floodLines...)
		floodLinesMu.Unlock()
		for _, l := range lines {
			select {
			case err := <-l.done:
				if err != nil {
					t.Errorf("flood drain: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("flood line did not drain")
				return
			}
		}
	}()

	// Pump ACKs in case the last seq was dropped from frameCh.
	for !ready(drainDone) {
		lw.mu.Lock()
		seq := lw.seq
		lw.mu.Unlock()
		if seq > 0 {
			_ = lw.acked(seq, clockMS(time.Now()))
		}
		select {
		case <-drainDone:
		case <-time.After(2 * time.Millisecond):
		}
	}

	close(ackStop)
	ackWG.Wait()

	recMu.Lock()
	over := maxOverCwnd
	seen := len(written)
	pErr := parseErr
	recMu.Unlock()
	requireOK(t, pErr)
	requireEqual(t, over, 0)
	require(t, seen > 0, "expected frames to be written")
}

func TestControlRPCsStayFastUnderLane1AndBulkSaturation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		controlMethods := []string{"ping", "sessions.list", "stream.ack"}
		bulkMethods := []string{"file.chunk", "stream.data"}
		link := netshape.Config{Rate: 200_000, Delay: 80 * time.Millisecond, Queue: 512 << 10}
		a, b := netshape.Pipe(link, link)
		h, n := New("h", a), New("n", b)
		h.EnableLanes(controlMethods, bulkMethods)
		n.EnableLanes(controlMethods, bulkMethods)
		n.CreditReplies("large.read")

		largeReply := strings.Repeat("r", 300_000)
		n.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "large.read":
				return map[string]string{"data": largeReply}, nil
			case "sessions.list":
				return map[string]any{"sessions": []string{"s1", "s2"}}, nil
			default:
				return map[string]bool{"ok": true}, nil
			}
		}
		serveDuplex(t, h, a, n, b)
		requireOK(t, h.UpgradeLanes(context.Background()))

		// Start simultaneous LaneInteractive (large.read) and LaneBulk (NotifyBulk) saturation from node -> hub.
		var satWG sync.WaitGroup
		satWG.Add(2)
		go func() {
			defer satWG.Done()
			items := strings.Repeat("b", 120_000)
			for range 6 {
				_ = n.NotifyBulk(context.Background(), "session.items", map[string]string{"items": items})
			}
		}()
		go func() {
			defer satWG.Done()
			var out map[string]string
			_ = h.Call(context.Background(), "large.read", map[string]any{}, &out)
		}()

		eventually(t, func() bool {
			st := n.LaneStats()
			return st.Lanes[LaneBulk].SentFrames+st.Lanes[LaneInteractive].SentFrames >= 8
		})

		// Control-plane RPCs (ping and sessions.list) must remain low-latency while lane 1 & lane 3 saturate.
		for _, method := range []string{"ping", "sessions.list"} {
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			requireOK(t, h.Call(ctx, method, map[string]any{}, nil))
			cancel()
			elapsed := time.Since(start)
			require(t, elapsed <= 1500*time.Millisecond, "%s took %s under lane-1/bulk saturation", method, elapsed)

			st := n.LaneStats()
			require(t, st.InFlight <= st.Window, "in-flight %d exceeded window %d", st.InFlight, st.Window)
		}

		satWG.Wait()
	})
}
