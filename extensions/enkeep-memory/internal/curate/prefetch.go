package curate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

var errPrefetchSkipped = errors.New("skipped")

// requestKey is a request's identity: everything the model sees and the limits it is held to.
func requestKey(r model.Request) string {
	h := sha256.New()
	for _, p := range []string{r.Step, string(r.Tier), r.System, r.User, string(r.Schema), fmt.Sprint(r.MaxTokens)} {
		fmt.Fprintf(h, "%d:%s\x00", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// prefetchProbe records atomic live and peak watermarks for bounded-window observability.
// Every prefetchWindow populates a probe (using an internal default when opts.probe is nil)
// and emits the three peak watermarks at the end of its Close() summary log line; tests may
// supply an external probe through prefetchOpts to assert live counters directly.
type prefetchProbe struct {
	liveReqs         atomic.Int64
	maxLiveReqs      atomic.Int64
	bufferedResps    atomic.Int64
	maxBufferedResps atomic.Int64
	inFlight         atomic.Int64
	maxInFlight      atomic.Int64
}

func recordWatermark(cur, peak *atomic.Int64, delta int64) {
	v := cur.Add(delta)
	if delta > 0 {
		for {
			old := peak.Load()
			if v <= old || peak.CompareAndSwap(old, v) {
				break
			}
		}
	}
}

// prefetchOpts carries optional window sizing and external watermark probes for package-internal
// tests. Always zero-valued in production (written only by tests; production uses default K = 3*W
// and an internal prefetchProbe logged on Close()).
type prefetchOpts struct {
	windowSize int            // <=0: default 3*W (12 at W=4)
	probe      *prefetchProbe // nil in production (uses internal probe logged on Close())
}

// prefetchSnap holds the pre-Stage-2 immutable snapshot taken on the main goroutine so background
// producer and worker goroutines never touch c.St.S, c.Cfg, b.Reg, or ledger-state.json.
type prefetchSnap struct {
	cfg              Config
	lang             string
	regTypes         []string
	regPreds         []schema.Predicate
	stageLedger      string
	recordingLexicon string
	provByRef        map[string]*schema.Provenance
}

func (s prefetchSnap) reqSnapshotFor(u *Unit) digestReqSnapshot {
	lex := ""
	if isRecordingUnit(u) {
		lex = s.recordingLexicon
	}
	return digestReqSnapshot{
		cfg:        s.cfg,
		lang:       s.lang,
		regTypes:   s.regTypes,
		regPreds:   s.regPreds,
		provenance: s.provByRef[u.Ref],
		ledger:     s.stageLedger,
		lexicon:    lex,
	}
}

type prefetchUsageRec struct {
	step                  string
	inTokens, outTokens   int
	cacheRead, cacheWrite int
}

type prefetchSlot struct {
	seq            int
	rk             string
	step           string
	done           chan struct{}
	resp           model.Response
	err            error
	finished       bool // protected by prefetchWindow.mu
	evicted        bool // protected by prefetchWindow.mu
	buffered       bool // protected by prefetchWindow.mu
	creditReleased bool // protected by prefetchWindow.mu
}

type prefetchJob struct {
	slot *prefetchSlot
	req  model.Request
}

// prefetchWindow streams daily digest requests on demand behind a fixed worker pool and a bounded
// slot window so live model.Request count stays <= W+1 and completed unconsumed model.Response
// count stays <= K (default K = 3*W, 12 at W=4), independent of the day's total unit count N.
//
// Complete, Advance, noteUnitProgress, and Close are called exclusively on the main Stage-2
// goroutine; background producer and worker goroutines never read c.St.S, never call c.logf, and
// never touch metered or store.Record.
//
// Duplicate request keys: in production RunDaily, requestKey hashes User JSON containing u.Ref
// (Chat), u.Day, and disjoint line ranges from dailyParts, so identical keys do not arise unless
// a source returns duplicate (kind, id) entries. If duplicate (Ref, Day, Lines) units ever enter
// RunDaily, they also share the same Done key: the consumer hits Done on the second occurrence and
// skips Complete, so Advance/Close evicts the extra prefetched slot and accounts its usage cleanly
// on the main goroutine. When a consumer invokes Complete for repeated identical keys, byKey serves
// matching slots in strict FIFO arrival order under mu.
type prefetchWindow struct {
	c        *Curator
	day      string
	next     *model.Metered
	rawModel model.Model
	workers  int
	winSize  int
	probe    *prefetchProbe
	// cacheSystem marks daily requests as a multi-unit repeated step. warmFirst additionally requires a hub
	// that advertises the capability: the producer lets only the first call start and waits for its answer
	// before handing out the remaining jobs, so concurrent cold calls do not all write the same static prefix.
	cacheSystem bool
	warmFirst   bool

	pctx        context.Context
	pcancel     context.CancelFunc
	stopProduce chan struct{}
	stopOnce    sync.Once
	down        atomic.Bool

	credits chan struct{}    // cap = K (default 3*W); bounds total in-flight + buffered slots <= K
	jobs    chan prefetchJob // unbuffered; bounds live model.Request count <= W+1

	mu           sync.Mutex
	window       []*prefetchSlot            // active slots in ascending seq order
	byKey        map[string][]*prefetchSlot // FIFO queue of active slots per requestKey
	consumerSeq  int                        // next partSeq expected by the consumer
	producedSeq  int                        // highest partSeq decided by the producer (-1 initially)
	producerDone bool
	prodNotify   chan struct{} // closed and replaced whenever producedSeq/producerDone/closed changes
	pendingUsage []prefetchUsageRec
	closed       bool

	startTime   time.Time
	lastLog     time.Time
	unitsTotal  int
	skippedDone int
	attempted   int
	completed   int
	hits        int

	wg        sync.WaitGroup
	closeOnce sync.Once
}

func (c *Curator) newPrefetchWindow(ctx context.Context, day string, metered *model.Metered,
	admitted []triage.Decision, byRef map[string]*Unit, b *graph.Builder, owner []string, k *known,
	sharedLexicon, sharedLedger *string, prior *forcedDayDone, opts prefetchOpts) *prefetchWindow {
	w := c.Workers
	if w > model.LimitConcurrent {
		w = model.LimitConcurrent
	}
	if w < 1 {
		w = 1
	}
	winSize := opts.windowSize
	if winSize <= 0 {
		winSize = 3 * w
	}

	// Capture every immutable input on the main goroutine before launching background goroutines.
	var regTypes []string
	var regPreds []schema.Predicate
	if b != nil && b.Reg != nil {
		regTypes = slices.Clone(b.Reg.Types)
		regPreds = b.Reg.List()
	}
	// RunDaily always passes a non-nil sharedLedger snapshot captured before Stage 2;
	// the prior/c.ledgerDigest fallbacks exist only for direct newPrefetchWindow unit tests.
	stageLedger := ""
	if sharedLedger != nil {
		stageLedger = *sharedLedger
	} else if prior != nil {
		stageLedger = prior.ledgerDigest
	} else {
		stageLedger = c.ledgerDigest()
	}
	recLex := ""
	if sharedLexicon != nil {
		recLex = *sharedLexicon
	} else {
		for _, d := range admitted {
			if u := byRef[d.Chat]; u != nil && isRecordingUnit(u) {
				recLex = buildRecordingLexicon(c.state(), DefaultRecordingLexiconBytes)
				break
			}
		}
	}
	st := c.state()
	provByRef := make(map[string]*schema.Provenance, len(admitted))
	for _, d := range admitted {
		if u := byRef[d.Chat]; u != nil {
			if _, ok := provByRef[u.Ref]; !ok {
				provByRef[u.Ref] = unitProvenance(u, st)
			}
		}
	}
	snap := prefetchSnap{
		cfg:              c.Config(),
		lang:             c.language(),
		regTypes:         regTypes,
		regPreds:         regPreds,
		stageLedger:      stageLedger,
		recordingLexicon: recLex,
		provByRef:        provByRef,
	}

	probe := opts.probe
	if probe == nil {
		probe = &prefetchProbe{}
	}
	pctx, pcancel := context.WithCancel(ctx)
	now := time.Now()
	p := &prefetchWindow{
		c:           c,
		day:         day,
		next:        metered,
		rawModel:    c.Model,
		workers:     w,
		winSize:     winSize,
		probe:       probe,
		pctx:        pctx,
		pcancel:     pcancel,
		stopProduce: make(chan struct{}),
		credits:     make(chan struct{}, winSize),
		jobs:        make(chan prefetchJob),
		byKey:       map[string][]*prefetchSlot{},
		producedSeq: -1,
		prodNotify:  make(chan struct{}),
		startTime:   now,
		lastLog:     now,
		unitsTotal:  len(admitted),
	}
	p.cacheSystem = model.BatchCache("daily", len(admitted) >= 2)
	p.warmFirst = p.cacheSystem && model.ModelSupportsCacheSystem(metered)

	p.wg.Add(w)
	for range w {
		go p.runWorker()
	}
	p.wg.Add(1)
	go p.runProducer(admitted, byRef, owner, k, prior, snap)
	return p
}

func (p *prefetchWindow) incLiveReq() {
	if p.probe != nil {
		recordWatermark(&p.probe.liveReqs, &p.probe.maxLiveReqs, 1)
	}
}

func (p *prefetchWindow) decLiveReq() {
	if p.probe != nil {
		recordWatermark(&p.probe.liveReqs, &p.probe.maxLiveReqs, -1)
	}
}

func (p *prefetchWindow) incBufferedResp() {
	if p.probe != nil {
		recordWatermark(&p.probe.bufferedResps, &p.probe.maxBufferedResps, 1)
	}
}

func (p *prefetchWindow) decBufferedResp() {
	if p.probe != nil {
		recordWatermark(&p.probe.bufferedResps, &p.probe.maxBufferedResps, -1)
	}
}

func (p *prefetchWindow) incInFlight() {
	if p.probe != nil {
		recordWatermark(&p.probe.inFlight, &p.probe.maxInFlight, 1)
	}
}

func (p *prefetchWindow) decInFlight() {
	if p.probe != nil {
		recordWatermark(&p.probe.inFlight, &p.probe.maxInFlight, -1)
	}
}

func (p *prefetchWindow) triggerStopProduce() {
	p.stopOnce.Do(func() { close(p.stopProduce) })
}

func (p *prefetchWindow) shouldStopProduce() bool {
	if p.down.Load() || p.pctx.Err() != nil {
		return true
	}
	select {
	case <-p.stopProduce:
		return true
	default:
		return false
	}
}

// broadcastProdLocked wakes any consumer waiting on producer progress. Caller holds p.mu.
func (p *prefetchWindow) broadcastProdLocked() {
	close(p.prodNotify)
	p.prodNotify = make(chan struct{})
}

// clearSlotRespLocked clears a buffered response and updates the probe before any credit release.
// Caller holds p.mu.
func (p *prefetchWindow) clearSlotRespLocked(s *prefetchSlot) {
	if s.buffered {
		s.buffered = false
		s.resp = model.Response{}
		p.decBufferedResp()
	}
}

// releaseSlotCreditLocked returns a slot's single credit at most once. Caller holds p.mu.
// The receive from p.credits cannot block because every active slot owns one token in p.credits.
func (p *prefetchWindow) releaseSlotCreditLocked(s *prefetchSlot) {
	if s.creditReleased {
		return
	}
	s.creditReleased = true
	<-p.credits
}

func (p *prefetchWindow) removeFromWindowLocked(target *prefetchSlot) {
	for i, s := range p.window {
		if s == target {
			copy(p.window[i:], p.window[i+1:])
			p.window[len(p.window)-1] = nil
			p.window = p.window[:len(p.window)-1]
			return
		}
	}
}

func (p *prefetchWindow) removeFromByKeyLocked(target *prefetchSlot) {
	q := p.byKey[target.rk]
	for i, s := range q {
		if s == target {
			copy(q[i:], q[i+1:])
			q[len(q)-1] = nil
			q = q[:len(q)-1]
			if len(q) == 0 {
				delete(p.byKey, target.rk)
			} else {
				p.byKey[target.rk] = q
			}
			return
		}
	}
}

func (p *prefetchWindow) abortUnsentSlot(s *prefetchSlot, err error) {
	p.mu.Lock()
	s.finished = true
	s.err = err
	if s.evicted || p.closed {
		p.releaseSlotCreditLocked(s)
	}
	close(s.done)
	p.mu.Unlock()
}

func (p *prefetchWindow) runProducer(admitted []triage.Decision, byRef map[string]*Unit, owner []string, k *known, prior *forcedDayDone, snap prefetchSnap) {
	defer p.wg.Done()
	defer func() {
		close(p.jobs)
		p.mu.Lock()
		p.producerDone = true
		p.broadcastProdLocked()
		p.mu.Unlock()
	}()
	seq := 0
	warm := p.warmFirst
	for _, d := range admitted {
		u := byRef[d.Chat]
		if u == nil {
			continue
		}
		for _, part := range dailyParts(u, d) {
			for _, wp := range dailyForcedPlanWithLang(snap.lang, u, part.d, part.part, k, prior) {
				curSeq := seq
				seq++

				if p.shouldStopProduce() {
					return
				}

				p.mu.Lock()
				alreadyPassed := curSeq < p.consumerSeq
				if alreadyPassed || wp.matchedKey != "" {
					if wp.matchedKey != "" {
						p.skippedDone++
					}
					if curSeq > p.producedSeq {
						p.producedSeq = curSeq
						p.broadcastProdLocked()
					}
					p.mu.Unlock()
					continue
				}
				p.mu.Unlock()

				// Cheap DoneHas / stored-raw check before taking a window credit or building request JSON.
				// DoneHas reads s.S.Done / s.doneIdx under store.doneMu.RLock (and ensureDoneIndex
				// may acquire the write lock if the index needs initial build or torn-tail repair,
				// serialized against PutDone / flushDoneOverlayLocked). Reusing a valid raw/<key>.json
				// left on disk by an interrupted throttle window avoids redundant daily model calls.
				if prior == nil && p.c.St != nil {
					key := dailyDoneKeyWithLang(snap.lang, u, wp.d, k)
					if ok, err := p.c.St.DoneHas(key); (err == nil && ok) || p.c.hasValidRawDaily(key) {
						p.mu.Lock()
						p.skippedDone++
						if curSeq > p.producedSeq {
							p.producedSeq = curSeq
							p.broadcastProdLocked()
						}
						p.mu.Unlock()
						continue
					}
				}

				select {
				case p.credits <- struct{}{}:
				case <-p.stopProduce:
					return
				case <-p.pctx.Done():
					return
				}

				if p.shouldStopProduce() {
					<-p.credits
					return
				}
				p.mu.Lock()
				if curSeq < p.consumerSeq || p.closed {
					if curSeq > p.producedSeq {
						p.producedSeq = curSeq
						p.broadcastProdLocked()
					}
					closed := p.closed
					p.mu.Unlock()
					<-p.credits
					if closed {
						return
					}
					continue
				}
				p.mu.Unlock()

				req, _ := buildDigestRequest(snap.reqSnapshotFor(u), u, wp.d, owner, k)
				req.CacheSystem = p.cacheSystem
				rk := requestKey(req)
				p.incLiveReq()

				slot := &prefetchSlot{
					seq:  curSeq,
					rk:   rk,
					step: req.Step,
					done: make(chan struct{}),
				}
				p.mu.Lock()
				if curSeq < p.consumerSeq || p.closed {
					if curSeq > p.producedSeq {
						p.producedSeq = curSeq
						p.broadcastProdLocked()
					}
					closed := p.closed
					p.mu.Unlock()
					req = model.Request{}
					p.decLiveReq()
					<-p.credits
					if closed {
						return
					}
					continue
				}
				p.window = append(p.window, slot)
				p.byKey[rk] = append(p.byKey[rk], slot)
				if curSeq > p.producedSeq {
					p.producedSeq = curSeq
					p.broadcastProdLocked()
				}
				p.mu.Unlock()

				job := prefetchJob{slot: slot, req: req}
				req = model.Request{}
				select {
				case p.jobs <- job:
				case <-p.stopProduce:
					job.req = model.Request{}
					p.decLiveReq()
					p.abortUnsentSlot(slot, errPrefetchSkipped)
					return
				case <-p.pctx.Done():
					job.req = model.Request{}
					p.decLiveReq()
					p.abortUnsentSlot(slot, p.pctx.Err())
					return
				}
				if warm {
					// Do not hand another job to the pool until this first call has finished, successfully or not.
					// A failed first call closes done too, so the remaining units are never held behind it.
					select {
					case <-slot.done:
						warm = false
					case <-p.stopProduce:
						return
					case <-p.pctx.Done():
						return
					}
				}
			}
		}
	}
}

func (p *prefetchWindow) runWorker() {
	defer p.wg.Done()
	for job := range p.jobs {
		s := job.slot
		req := job.req
		job.req = model.Request{}

		p.mu.Lock()
		skip := s.evicted || p.closed
		p.mu.Unlock()
		if skip || p.down.Load() || p.pctx.Err() != nil {
			req = model.Request{}
			p.decLiveReq()
			err := p.pctx.Err()
			if err == nil {
				err = errPrefetchSkipped
			}
			p.finishSlot(s, model.Response{}, err, false)
			continue
		}

		p.incInFlight()
		resp, err := p.rawModel.Complete(p.pctx, req)
		p.decInFlight()

		req = model.Request{}
		p.decLiveReq()

		if errors.Is(err, model.ErrUnavailable) {
			p.down.Store(true)
			p.triggerStopProduce()
		}
		p.finishSlot(s, resp, err, true)
	}
}

func (p *prefetchWindow) finishSlot(s *prefetchSlot, resp model.Response, err error, calledModel bool) {
	p.mu.Lock()
	if calledModel {
		p.attempted++
	}
	s.finished = true
	if s.evicted || p.closed {
		if err == nil {
			p.pendingUsage = append(p.pendingUsage, prefetchUsageRec{
				step:      s.step,
				inTokens:  resp.InTokens,
				outTokens: resp.OutTokens, cacheRead: resp.CacheReadTokens, cacheWrite: resp.CacheWriteTokens,
			})
		}
		resp = model.Response{}
		s.err = err
		p.releaseSlotCreditLocked(s)
		close(s.done)
		p.mu.Unlock()
		return
	}
	s.err = err
	if err == nil {
		s.resp = resp
		s.buffered = true
		p.incBufferedResp()
	}
	close(s.done)
	p.mu.Unlock()
}

// Complete serves a prefetched daily response when its requestKey matches an active window slot;
// misses (unreadable splits, rewrites, live registry changes, or non-refusal prefetch errors) pass
// straight through to the underlying metered model. A prefetched content-policy refusal (ErrRefused)
// is returned directly without re-sending the refused input. Main goroutine only.
func (p *prefetchWindow) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	p.drainPendingUsage()

	if r.Step != "daily" {
		return p.next.Complete(ctx, r)
	}

	for {
		p.mu.Lock()
		ready := p.closed || p.producerDone || p.producedSeq >= p.consumerSeq
		notify := p.prodNotify
		p.mu.Unlock()
		if ready {
			break
		}
		select {
		case <-notify:
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}

	rk := requestKey(r)
	p.mu.Lock()
	var s *prefetchSlot
	if q := p.byKey[rk]; len(q) > 0 {
		s = q[0]
		if len(q) == 1 {
			delete(p.byKey, rk)
		} else {
			p.byKey[rk] = q[1:]
		}
		p.removeFromWindowLocked(s)
	}
	p.mu.Unlock()

	if s == nil {
		return p.next.Complete(ctx, r)
	}

	select {
	case <-s.done:
	case <-ctx.Done():
		p.mu.Lock()
		if s.finished {
			if s.err == nil {
				p.pendingUsage = append(p.pendingUsage, prefetchUsageRec{
					step:      s.step,
					inTokens:  s.resp.InTokens,
					outTokens: s.resp.OutTokens, cacheRead: s.resp.CacheReadTokens, cacheWrite: s.resp.CacheWriteTokens,
				})
			}
			p.clearSlotRespLocked(s)
			p.releaseSlotCreditLocked(s)
		} else {
			s.evicted = true
		}
		p.mu.Unlock()
		p.drainPendingUsage()
		return model.Response{}, ctx.Err()
	}

	p.mu.Lock()
	resp, err := s.resp, s.err
	p.clearSlotRespLocked(s)
	p.releaseSlotCreditLocked(s)
	if err == nil {
		p.hits++
	}
	p.mu.Unlock()

	if err != nil {
		if errors.Is(err, model.ErrRefused) {
			return model.Response{}, err
		}
		return p.next.Complete(ctx, r)
	}
	p.recordUsage(s.step, resp.InTokens, resp.OutTokens, resp.CacheReadTokens, resp.CacheWriteTokens)
	return resp, nil
}

// Advance notifies the window that the consumer finished part seq, evicting any unconsumed slots
// with slot.seq <= seq so unreadable splits, rewrites, or key misses never stall the window head.
// Main goroutine only.
func (p *prefetchWindow) Advance(seq int) {
	var finishedUsage []prefetchUsageRec
	p.mu.Lock()
	if seq+1 > p.consumerSeq {
		p.consumerSeq = seq + 1
	}
	kept := p.window[:0]
	for _, s := range p.window {
		if s.seq <= seq {
			p.removeFromByKeyLocked(s)
			if s.finished {
				if s.err == nil {
					finishedUsage = append(finishedUsage, prefetchUsageRec{
						step:      s.step,
						inTokens:  s.resp.InTokens,
						outTokens: s.resp.OutTokens, cacheRead: s.resp.CacheReadTokens, cacheWrite: s.resp.CacheWriteTokens,
					})
				}
				p.clearSlotRespLocked(s)
				p.releaseSlotCreditLocked(s)
			} else {
				s.evicted = true
			}
		} else {
			kept = append(kept, s)
		}
	}
	for i := len(kept); i < len(p.window); i++ {
		p.window[i] = nil
	}
	p.window = kept
	p.mu.Unlock()

	for _, rec := range finishedUsage {
		p.recordUsage(rec.step, rec.inTokens, rec.outTokens, rec.cacheRead, rec.cacheWrite)
	}
	p.drainPendingUsage()
}

// noteUnitProgress emits throttled streaming progress logs strictly on the main goroutine.
func (p *prefetchWindow) noteUnitProgress(unitsDone int) {
	if unitsDone%prefetchProgressEveryUnits != 0 && time.Since(p.lastLog) < prefetchProgressInterval {
		return
	}
	p.mu.Lock()
	completed := p.completed
	skippedDone := p.skippedDone
	elapsed := time.Since(p.startTime)
	p.lastLog = time.Now()
	p.mu.Unlock()
	p.c.logf("daily %s prefetch progress units=%d/%d completed=%d skipped_done=%d elapsed=%.0fs",
		p.day, unitsDone, p.unitsTotal, completed, skippedDone, elapsed.Seconds())
}

func (p *prefetchWindow) recordUsage(step string, inTokens, outTokens, cacheRead, cacheWrite int) {
	if p.next != nil {
		p.next.Calls++
		model.RecordUsage(p.next.Usage, p.next.Day, step, model.Response{
			InTokens: inTokens, OutTokens: outTokens, CacheReadTokens: cacheRead, CacheWriteTokens: cacheWrite})
	}
	p.mu.Lock()
	p.completed++
	p.mu.Unlock()
}

func (p *prefetchWindow) drainPendingUsage() {
	p.mu.Lock()
	if len(p.pendingUsage) == 0 {
		p.mu.Unlock()
		return
	}
	recs := p.pendingUsage
	p.pendingUsage = nil
	p.mu.Unlock()
	for _, rec := range recs {
		p.recordUsage(rec.step, rec.inTokens, rec.outTokens, rec.cacheRead, rec.cacheWrite)
	}
}

// Close stops the producer and worker pool, waits for all background goroutines to exit, accounts
// usage for any completed-but-unconsumed slots on the main goroutine, releases all buffered
// references, and logs the stable summary line. Safe to call more than once.
func (p *prefetchWindow) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.broadcastProdLocked()
		p.mu.Unlock()

		p.triggerStopProduce()
		p.pcancel()
		p.wg.Wait()

		p.mu.Lock()
		var leftoverUsage []prefetchUsageRec
		for _, s := range p.window {
			if s.finished && s.err == nil {
				leftoverUsage = append(leftoverUsage, prefetchUsageRec{
					step:      s.step,
					inTokens:  s.resp.InTokens,
					outTokens: s.resp.OutTokens, cacheRead: s.resp.CacheReadTokens, cacheWrite: s.resp.CacheWriteTokens,
				})
			}
			p.clearSlotRespLocked(s)
			p.releaseSlotCreditLocked(s)
		}
		p.window = nil
		p.byKey = nil
		leftoverUsage = append(leftoverUsage, p.pendingUsage...)
		p.pendingUsage = nil
		p.mu.Unlock()

		for _, rec := range leftoverUsage {
			p.recordUsage(rec.step, rec.inTokens, rec.outTokens, rec.cacheRead, rec.cacheWrite)
		}

		p.mu.Lock()
		completed := p.completed
		attempted := p.attempted
		skippedDone := p.skippedDone
		elapsed := time.Since(p.startTime)
		p.mu.Unlock()

		// The prefix and first five fields are preserved verbatim for existing test hooks and
		// log parsers; the three integer peak watermarks are appended at the tail for production
		// bound verification.
		p.c.logf("prefetched %d of %d calls with %d workers in %.1fs (skipped_done=%d) max_live_reqs=%d max_buffered_resps=%d max_in_flight=%d",
			completed, attempted, p.workers, elapsed.Seconds(), skippedDone,
			p.probe.maxLiveReqs.Load(), p.probe.maxBufferedResps.Load(), p.probe.maxInFlight.Load())
	})
}

// prefetchProgressEveryUnits and prefetchProgressInterval bound streaming progress logs:
// every 50 admitted units or at least every 15 seconds, whichever comes first at a unit boundary.
const (
	prefetchProgressEveryUnits = 50
	prefetchProgressInterval   = 15 * time.Second
)
