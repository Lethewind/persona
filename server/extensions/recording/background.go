package recordingext

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

const (
	backgroundMinutes = 2
	backgroundTitles  = 2
	backgroundRecaps  = 1
	backgroundPoll    = 2 * time.Minute
)

// backgroundWriters is the durable-work lane. Every operation derives its
// queue from committed recording state, so a process restart is just another
// scan and does not need an in-memory job journal.
type backgroundWriters interface {
	WriteMinutes(ctx context.Context, max int) (int, error)
	TitleRecordings(ctx context.Context, max int) (int, error)
	WriteDayRecaps(ctx context.Context, max int) (int, error)
	PushDayRecaps(ctx context.Context, max int) (int, error)
}

type backgroundRunner struct {
	writers backgroundWriters
	wake    chan struct{}
	ticks   <-chan time.Time

	mu     sync.Mutex
	paused bool
	active int
	idle   chan struct{}
}

func newBackgroundRunner(writers backgroundWriters, ticks <-chan time.Time) *backgroundRunner {
	return &backgroundRunner{
		writers: writers,
		wake:    make(chan struct{}, 1),
		ticks:   ticks,
		idle:    closedIdle(),
	}
}

func closedIdle() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// wake coalesces any number of KB change notifications into at most one
// additional scan.
func (r *backgroundRunner) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *backgroundRunner) start(ctx context.Context) {
	r.wakeUp()
	go r.loop(ctx)
}

func (r *backgroundRunner) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			r.run(ctx)
		case <-r.ticks:
			r.run(ctx)
		}
	}
}

func (r *backgroundRunner) run(ctx context.Context) {
	r.mu.Lock()
	if r.paused || ctx.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.active++
	if r.active == 1 {
		r.idle = make(chan struct{})
	}
	r.mu.Unlock()
	defer r.finish()

	// Each lane has its own bounded batch. One model/KB failure does not stop
	// the other durable queues; the next wake or two-minute poll retries it.
	_, _ = r.writers.WriteMinutes(ctx, backgroundMinutes)
	_, _ = r.writers.TitleRecordings(ctx, backgroundTitles)
	_, _ = r.writers.WriteDayRecaps(ctx, backgroundRecaps)
	_, _ = r.writers.PushDayRecaps(ctx, backgroundRecaps)
}

func (r *backgroundRunner) finish() {
	r.mu.Lock()
	r.active--
	if r.active == 0 {
		close(r.idle)
	}
	r.mu.Unlock()
}

// drain prevents new rounds and waits for the current bounded round.
func (r *backgroundRunner) drain(ctx context.Context) error {
	r.mu.Lock()
	r.paused = true
	idle := r.idle
	r.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *backgroundRunner) resume() {
	r.mu.Lock()
	r.paused = false
	r.mu.Unlock()
	// Re-scan after a canceled drain so a wake consumed while paused is not
	// lost. This remains a coalesced notification.
	r.wakeUp()
}

func (r *backgroundRunner) status() (paused bool, active int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused, r.active
}

var _ backgroundWriters = (*summarywriter.Service)(nil)
