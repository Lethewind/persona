package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncClock is a fake clock the tests that run steps on several goroutines can share.
type syncClock struct {
	mu  sync.RWMutex
	now time.Time
}

func (c *syncClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *syncClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *syncClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// recordingPacingModel is pacingModel that keeps the compressions' inputs and can run a hook inside a call (a message
// archived, or a write made, while the model works).
type recordingPacingModel struct {
	pacingModel
	hookMu        sync.Mutex
	chatUsers     []string
	onChatCall    func(callNum int)
	onProjectCall func(callNum int)
	chatSeq       int
	projectSeq    int
}

func (m *recordingPacingModel) JSONMax(ctx context.Context, system, user string, maxTokens int, out any) error {
	switch out.(type) {
	case *chatDigest:
		m.hookMu.Lock()
		m.chatSeq++
		seq := m.chatSeq
		m.chatUsers = append(m.chatUsers, user)
		hook := m.onChatCall
		m.hookMu.Unlock()
		if hook != nil {
			hook(seq)
		}
	case *projectDigest:
		m.hookMu.Lock()
		m.projectSeq++
		seq := m.projectSeq
		hook := m.onProjectCall
		m.hookMu.Unlock()
		if hook != nil {
			hook(seq)
		}
	}
	return m.pacingModel.JSONMax(ctx, system, user, maxTokens, out)
}

// Each paced step runs at the end of its wait with nothing more arriving: a chat with fewer than 50 new messages, a
// project with one mark (and one marked every half hour, which is rewritten every cooldown, not starved), a project
// with one new timeline line, a topic with fewer than merge_batch candidates.
func TestPacedStepsDrainWithoutFurtherNews(t *testing.T) {
	t.Run("Chat", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		pacingChat(t, e, "c1", "alpha", clock.now)

		// Initial compression so CompressedAt is set.
		say(t, e, "c1", clock.now, 2)
		clock.advance(compressQuiet + time.Minute)
		pacingRound(t, e)
		firstAt := mustChat(t, e, "c1").CompressedAt
		if chats, _, _, _ := m.counts(); chats != 1 {
			t.Fatalf("initial compressions = %d, want 1", chats)
		}

		// One small burst (<50 lines), then zero new events forever.
		clock.now = firstAt.Add(15 * time.Minute)
		say(t, e, "c1", clock.now, 3)

		// Sweep every 2 minutes (production kbPoll cadence) through 2h59m: must stay waiting.
		for step := 2 * time.Minute; step < 3*time.Hour; step += 2 * time.Minute {
			clock.now = firstAt.Add(step)
			if len(e.DueForCompression(clock.now)) != 0 {
				t.Fatalf("chat compressed early at +%v", step)
			}
		}

		// Next periodic sweep after 3h with no new messages must compress all 3 waiting messages.
		clock.now = firstAt.Add(3 * time.Hour)
		due := e.DueForCompression(clock.now)
		if len(due) != 1 || due[0].ID != "c1" {
			t.Fatalf("at +3h with no new events, DueForCompression = %v, want [c1]", due)
		}
		if err := e.Compress(context.Background(), due[0]); err != nil {
			t.Fatal(err)
		}
		if c := mustChat(t, e, "c1"); c.Pending != 0 {
			t.Fatalf("after +3h compression, Pending = %d, want 0", c.Pending)
		}
		if chats, _, _, _ := m.counts(); chats != 2 {
			t.Fatalf("total chat compressions = %d, want 2", chats)
		}
	})

	t.Run("ProjectOneMark", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		slug := rewrittenProject(t, e, clock, m)
		start := clock.now

		// Exactly one stale mark arrives, then nothing else ever happens.
		clock.now = start.Add(10 * time.Minute)
		markNews(t, e, slug, "single update")

		for step := 2 * time.Minute; step < 4*time.Hour; step += 2 * time.Minute {
			clock.now = start.Add(step)
			if n := e.RefreshProjects(context.Background(), 3); n != 0 {
				t.Fatalf("project rewritten early at +%v", step)
			}
		}
		clock.now = start.Add(4 * time.Hour)
		if n := e.RefreshProjects(context.Background(), 3); n != 1 {
			t.Fatalf("at +4h with no new events, RefreshProjects = %d, want 1", n)
		}
		if p := mustProject(t, e, slug); p.Dirty {
			t.Fatal("project still dirty after +4h rewrite")
		}
	})

	t.Run("ProjectMarkedEveryHalfHour", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		slug := rewrittenProject(t, e, clock, m)
		start := clock.now

		// A new mark arrives every 30 minutes for 8 hours; RewrittenAt must NOT reset on marks.
		var rewritesAt []time.Duration
		for step := 2 * time.Minute; step <= 8*time.Hour; step += 2 * time.Minute {
			clock.now = start.Add(step)
			if step%(30*time.Minute) == 0 {
				markNews(t, e, slug, "periodic mark at "+step.String())
			}
			if e.RefreshProjects(context.Background(), 3) > 0 {
				rewritesAt = append(rewritesAt, step)
			}
		}
		if len(rewritesAt) != 2 || rewritesAt[0] != 4*time.Hour || rewritesAt[1] != 8*time.Hour {
			t.Fatalf("rewrites under continuous marks = %v, want [4h0m0s 8h0m0s]", rewritesAt)
		}
	})

	t.Run("Distill", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		slug, err := e.Apply(KindProject, "Alpha Launch", Update{Name: "Alpha Launch", Kind: "long", Log: "kickoff"})
		if err != nil {
			t.Fatal(err)
		}
		if n := e.DistillTopics(context.Background(), 2); n != 1 {
			t.Fatalf("initial distill = %d, want 1", n)
		}
		start := clock.now

		// Append exactly 1 line (< distillBatch=8), align log.md mtime to fake clock, then zero further events.
		clock.now = start.Add(30 * time.Minute)
		markNews(t, e, slug, "one lone timeline line")
		logPath := e.Store.path(KindProject, slug, "log.md")
		if err := os.Chtimes(logPath, clock.now, clock.now); err != nil {
			t.Fatal(err)
		}

		for step := 32 * time.Minute; step < 6*time.Hour; step += 2 * time.Minute {
			clock.now = start.Add(step)
			if n := e.DistillTopics(context.Background(), 2); n != 0 {
				t.Fatalf("distilled early at +%v", step)
			}
		}
		clock.now = start.Add(6 * time.Hour)
		if n := e.DistillTopics(context.Background(), 2); n != 1 {
			t.Fatalf("at +6h with no new events, DistillTopics = %d, want 1", n)
		}
		if mark := e.Store.topicMark(KindProject, slug); mark.Lines != 2 {
			t.Fatalf("distill mark lines = %d, want 2", mark.Lines)
		}
	})

	t.Run("Merge", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		start := clock.now

		// Only 3 candidates (<20), then nothing else ever arrives.
		pendingTopic(t, e, "small-topic", 3, start)
		for step := 2 * time.Minute; step < 12*time.Hour; step += 2 * time.Minute {
			clock.now = start.Add(step)
			if n := e.RefreshTopics(context.Background(), 2); n != 0 {
				t.Fatalf("merged early at +%v", step)
			}
		}
		clock.now = start.Add(12 * time.Hour)
		if n := e.RefreshTopics(context.Background(), 2); n != 1 {
			t.Fatalf("at +12h with no new events, RefreshTopics = %d, want 1", n)
		}
		if tp, _ := e.Store.Topic("small-topic"); tp.Dirty || tp.Waiting != 0 || !tp.WaitingSince.IsZero() {
			t.Fatalf("topic not settled after +12h merge: %+v", tp)
		}
	})
}

// A project writer holding a copy read before a rewrite or a refresh request (items, recordings, chat states, another
// user update) neither restarts the cooldown commitProject stamped nor drops a refresh asked meanwhile; and the steps
// run together without a data race.
func TestStaleProjectWritesKeepPacingState(t *testing.T) {
	t.Run("RewrittenAt", func(t *testing.T) {
		dir := t.TempDir()
		clock := &syncClock{now: pacingStart().Add(9 * time.Hour)}
		inModel := make(chan struct{})
		releaseModel := make(chan struct{})

		m := &recordingPacingModel{}
		m.onProjectCall = func(seq int) {
			if seq == 1 {
				close(inModel)
				<-releaseModel
			}
		}
		st, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
		e.clock = clock.Now

		slug, err := e.Apply(KindProject, "Alpha Launch", Update{Name: "Alpha Launch", Kind: "long", Log: "kickoff"})
		if err != nil {
			t.Fatal(err)
		}

		// The rewrite stops inside its model call, before commitProject.
		doneRefresh := make(chan int, 1)
		go func() {
			doneRefresh <- e.RefreshProjects(context.Background(), 3)
		}()
		<-inModel

		// Another writer reads the project before the commit (RewrittenAt still zero, Dirty still true).
		staleCopy, ok := e.Store.Project(slug)
		if !ok {
			t.Fatal("project missing")
		}
		staleCopy.Items = append(staleCopy.Items, KindDoc+"/doc-1")

		// The rewrite commits: RewrittenAt now, Dirty false.
		close(releaseModel)
		if n := <-doneRefresh; n != 1 {
			t.Fatalf("initial RefreshProjects = %d, want 1", n)
		}
		committed := mustProject(t, e, slug)
		if committed.Dirty || !committed.RewrittenAt.Equal(clock.Now().UTC()) {
			t.Fatalf("after commit: dirty=%v rewritten_at=%v", committed.Dirty, committed.RewrittenAt)
		}

		// The other writer writes its copy back through putEntity, as those writers do.
		if err := e.Store.putEntity(KindProject, staleCopy.Slug, staleCopy, &staleCopy.Tagging, false); err != nil {
			t.Fatal(err)
		}

		// The rewrite's time stays, so the project is not rewritten again a minute later.
		after := mustProject(t, e, slug)
		clock.Advance(time.Minute)
		extraRewrites := e.RefreshProjects(context.Background(), 3)
		if !after.RewrittenAt.Equal(committed.RewrittenAt) || extraRewrites != 0 {
			t.Fatalf("a stale write moved rewritten_at %v -> %v (dirty=%v) and the project was rewritten %d more time(s) at once",
				committed.RewrittenAt, after.RewrittenAt, after.Dirty, extraRewrites)
		}
	})

	t.Run("RefreshAsked", func(t *testing.T) {
		dir := t.TempDir()
		clock := &syncClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		st, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
		e.clock = clock.Now

		slug, err := e.Apply(KindProject, "Alpha Launch", Update{Name: "Alpha Launch", Kind: "long", Log: "kickoff"})
		if err != nil {
			t.Fatal(err)
		}
		if n := e.RefreshProjects(context.Background(), 3); n != 1 {
			t.Fatalf("initial rewrite = %d, want 1", n)
		}

		// A background writer reads the project while it is clean and in its cooldown.
		clock.Advance(10 * time.Minute)
		staleBg, ok := e.Store.Project(slug)
		if !ok {
			t.Fatal("project missing")
		}
		staleBg.Items = append(staleBg.Items, KindDoc+"/doc-2")

		// Meanwhile the owner asks for a refresh (forgetting a source asks the same).
		if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true}); err != nil {
			t.Fatal(err)
		}
		if p := mustProject(t, e, slug); !p.Dirty || !p.RefreshAsked {
			t.Fatalf("explicit refresh not persisted: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
		}

		// The background writer writes its copy back.
		if err := e.Store.putEntity(KindProject, staleBg.Slug, staleBg, &staleBg.Tagging, false); err != nil {
			t.Fatal(err)
		}

		// The refresh stays asked for, and the next round rewrites the project.
		after := mustProject(t, e, slug)
		rewrote := e.RefreshProjects(context.Background(), 3)
		if !after.RefreshAsked || !after.Dirty || rewrote != 1 {
			t.Fatalf("a stale write dropped the refresh: dirty=%v refresh_asked=%v, next RefreshProjects=%d (want 1)",
				after.Dirty, after.RefreshAsked, rewrote)
		}
	})

	t.Run("RefreshDuringRewrite", func(t *testing.T) {
		// A refresh asked while the model writes the rewrite is not cleared by it: the commit finds the project
		// changed since its snapshot and leaves the marks, and the next round rewrites again.
		clock := &syncClock{now: pacingStart().Add(9 * time.Hour)}
		m := &recordingPacingModel{}
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
		e.clock = clock.Now
		slug, err := e.Apply(KindProject, "Alpha Launch", Update{Name: "Alpha Launch", Kind: "long", Log: "kickoff"})
		if err != nil {
			t.Fatal(err)
		}
		m.onProjectCall = func(seq int) {
			if seq == 1 {
				if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true}); err != nil {
					t.Error(err)
				}
			}
		}
		e.RefreshProjects(context.Background(), 3)
		if p := mustProject(t, e, slug); !p.Dirty || !p.RefreshAsked || !p.RewrittenAt.IsZero() {
			t.Fatalf("the rewrite cleared a refresh asked while it ran: dirty=%v refresh_asked=%v rewritten_at=%v", p.Dirty, p.RefreshAsked, p.RewrittenAt)
		}
		clock.Advance(time.Minute)
		if n := e.RefreshProjects(context.Background(), 3); n != 1 {
			t.Fatalf("the next round rewrote %d, want 1", n)
		}
		if p := mustProject(t, e, slug); p.Dirty || p.RefreshAsked {
			t.Fatalf("after the next rewrite: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
		}
	})

	// A copy read while a refresh's rewrite runs, and written after it committed, holds the marks that rewrite took in:
	// it brings back neither the refresh (a second rewrite a minute later, past the cooldown) nor the dirty mark. What
	// a writer marks itself on such a copy stays: a refresh asked for on it, and its own news (after the cooldown).
	t.Run("CopyReadBeforeARewrite", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			mark             func(p *Project)
			dirty, refresh   bool
			rewritesInMinute int
		}{
			{name: "ItsMarksAsRead", mark: func(p *Project) { p.Items = append(p.Items, KindDoc+"/doc-concurrent") }},
			{name: "ItsOwnNews", mark: func(p *Project) { p.markDirty() }, dirty: true},
			{name: "ItsOwnRefresh", mark: func(p *Project) { p.askRewrite() }, dirty: true, refresh: true, rewritesInMinute: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clock := &syncClock{now: pacingStart().Add(9 * time.Hour)}
				inModel, release := make(chan struct{}), make(chan struct{})
				m := &recordingPacingModel{}
				m.onProjectCall = func(seq int) {
					if seq == 2 { // the refresh's rewrite
						close(inModel)
						<-release
					}
				}
				st, err := NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				e := &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
				e.clock = clock.Now
				slug, err := e.Apply(KindProject, "Alpha Cooldown", Update{Name: "Alpha Cooldown", Kind: "long", Log: "init"})
				if err != nil {
					t.Fatal(err)
				}
				if n := e.RefreshProjects(context.Background(), 3); n != 1 {
					t.Fatalf("first rewrite = %d, want 1", n)
				}
				clock.Advance(10 * time.Minute)
				if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true}); err != nil {
					t.Fatal(err)
				}
				done := make(chan int, 1)
				go func() { done <- e.RefreshProjects(context.Background(), 3) }()
				<-inModel
				stale, ok := e.Store.Project(slug) // dirty and refresh_asked, as read
				if !ok {
					t.Fatal("project missing")
				}
				close(release)
				if n := <-done; n != 1 {
					t.Fatalf("the refresh's rewrite = %d, want 1", n)
				}
				if p := mustProject(t, e, slug); p.Dirty || p.RefreshAsked {
					t.Fatalf("after the rewrite: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
				}
				tc.mark(stale)
				if tc.dirty && !tc.refresh {
					// Give the stale writer real news. A dirty mark alone can now
					// settle without a model call when the evidence is unchanged.
					if err := e.Store.appendProjectLog(slug, clock.Now(), "source", "scope expanded", ""); err != nil {
						t.Fatal(err)
					}
				}
				if err := e.Store.putEntity(KindProject, stale.Slug, stale, &stale.Tagging, false); err != nil {
					t.Fatal(err)
				}
				clock.Advance(time.Minute)
				p := mustProject(t, e, slug)
				if p.Dirty != tc.dirty || p.RefreshAsked != tc.refresh {
					t.Fatalf("after the stale write: dirty=%v refresh_asked=%v, want %v and %v", p.Dirty, p.RefreshAsked, tc.dirty, tc.refresh)
				}
				if n := e.RefreshProjects(context.Background(), 3); n != tc.rewritesInMinute {
					t.Fatalf("a minute after the rewrite: %d rewrites, want %d", n, tc.rewritesInMinute)
				}
				if tc.dirty && !tc.refresh {
					clock.Advance(DefaultPacing().projectEvery)
					if n := e.RefreshProjects(context.Background(), 3); n != 1 {
						t.Fatalf("the copy's own news after the cooldown: %d rewrites, want 1", n)
					}
				}
			})
		}
	})

	// A write that retires a project (ignored as noise, merged away) clears its mark: the rounds pass it over.
	t.Run("RetiringWriteClearsTheMark", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
		now := pacingStart()
		if err := st.PutProject(&Project{Slug: "noise", Name: "Noise", Kind: "short", Status: "active", Dirty: true, Created: now, Updated: now}); err != nil {
			t.Fatal(err)
		}
		p := mustProject(t, e, "noise")
		p.Status, p.Dirty = "ignored", false
		if err := st.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if p := mustProject(t, e, "noise"); p.Dirty {
			t.Fatal("an ignored project kept its dirty mark")
		}
	})

	t.Run("Parallel", func(t *testing.T) {
		dir := t.TempDir()
		clock := &syncClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		st, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st, Model: m, Owner: "me", Logf: func(string, ...any) {}, Pacing: DefaultPacing}
		e.clock = clock.Now

		slug, err := e.Apply(KindProject, "Race Proj", Update{Name: "Race Proj", Kind: "long", Log: "init"})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			for i := range 20 {
				_, _ = e.Apply(KindProject, slug, Update{Log: fmt.Sprintf("bg %d", i), Source: "Agent"})
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				_, _ = e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true})
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				clock.Advance(30 * time.Minute)
				e.RefreshProjects(context.Background(), 3)
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				e.DistillTopics(context.Background(), 2)
				e.RefreshTopics(context.Background(), 2)
			}
		}()
		wg.Wait()
	})
}

// The pacing's marks survive a stop between a step's two writes, a clock set back, a read-only store and a backlog of
// 200 projects.
func TestPacingSurvivesStopsClockStepsAndBacklogs(t *testing.T) {
	t.Run("StopBetweenSummaryAndMeta", func(t *testing.T) {
		dir := t.TempDir()
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, dir, clock, m, DefaultPacing())
		slug := rewrittenProject(t, e, clock, m)

		// A refresh is asked for; the hub stops after summary.md was written, before meta.json cleared the marks.
		clock.advance(10 * time.Minute)
		if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true}); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(e.Store.path(KindProject, slug, "summary.md"), []byte("# Alpha Launch\n\nPartial crash summary\n")); err != nil {
			t.Fatal(err)
		}

		// Restart with a fresh Store and Engine over the same directory.
		e2 := pacingEngine(t, dir, clock, m, DefaultPacing())
		if n := e2.RefreshProjects(context.Background(), 3); n != 1 {
			t.Fatalf("after restart recovery, RefreshProjects = %d, want 1", n)
		}
		if p := mustProject(t, e2, slug); p.Dirty || p.RefreshAsked {
			t.Fatalf("marks not cleared after restart recovery: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
		}
	})

	t.Run("StopBetweenTopicPointsAndMeta", func(t *testing.T) {
		dir := t.TempDir()
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, dir, clock, m, DefaultPacing())
		start := clock.now
		pendingTopic(t, e, "crash-topic", 5, start)

		// The hub stops after a merge emptied points.json, before meta.json cleared Dirty, Waiting and WaitingSince.
		raw, err := json.MarshalIndent(topicFile{Next: 2, Points: []TopicPoint{{ID: "p1", Kind: "fact", Text: "already merged"}}}, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFile(e.Store.path(KindTopic, "crash-topic", topicPointsFile), append(raw, '\n')); err != nil {
			t.Fatal(err)
		}

		// After a restart past merge_wait, the topic is settled without a model call.
		clock.now = start.Add(12 * time.Hour)
		e2 := pacingEngine(t, dir, clock, m, DefaultPacing())
		e2.RefreshTopics(context.Background(), 2)
		if _, _, _, merges := m.counts(); merges != 0 {
			t.Fatalf("model calls on already-emptied topic = %d, want 0", merges)
		}
		if tp, _ := e2.Store.Topic("crash-topic"); tp.Dirty || tp.Waiting != 0 || !tp.WaitingSince.IsZero() {
			t.Fatalf("topic meta not settled after restart: %+v", tp)
		}
	})

	t.Run("ClockSetBack", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(12 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())

		// Project rewritten at 12:00, marked dirty at 12:05.
		slug := rewrittenProject(t, e, clock, m)
		clock.advance(5 * time.Minute)
		markNews(t, e, slug, "before clock step back")

		// Topic candidate filed at 12:05.
		pendingTopic(t, e, "clock-topic", 2, clock.now)

		// Chat compressed at 12:05, then 2 new messages at 12:06.
		pacingChat(t, e, "c-clock", "alpha", clock.now)
		say(t, e, "c-clock", clock.now, 2)
		clock.advance(compressQuiet + time.Minute)
		if err := e.Compress(context.Background(), mustChat(t, e, "c-clock")); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Minute)
		say(t, e, "c-clock", clock.now, 2)

		// The clock is set back two hours.
		clock.advance(-2 * time.Hour)

		// A wait whose start is in the future has ended (waited): the project and the topic go on at once.
		if n := e.RefreshProjects(context.Background(), 3); n != 1 {
			t.Fatalf("clock backwards stalled project rewrite: got %d, want 1", n)
		}
		if n := e.RefreshTopics(context.Background(), 2); n != 1 {
			t.Fatalf("clock backwards stalled topic merge: got %d, want 1", n)
		}
		// The chat's interval has ended too; whether it is quiet still goes by its last message (as before pacing).
		if !DefaultPacing().chatDue(mustChat(t, e, "c-clock"), clock.now) {
			t.Fatal("chatDue returned false when CompressedAt is in the future")
		}
		if len(e.DueForCompression(clock.now)) != 0 {
			t.Fatal("a chat whose last message is in the future counted as quiet")
		}
	})

	t.Run("SeedKeywordsReadOnly", func(t *testing.T) {
		dir := t.TempDir()
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		rw := pacingEngine(t, dir, clock, &pacingModel{}, DefaultPacing())
		p := &Project{Slug: "need-kw", Name: "Need KW", Kind: "long", Status: "active", Created: clock.now.Add(-24 * time.Hour)}
		if err := rw.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}

		// A read-only store marks nothing and leaves no marker, so a writable start still runs the backfill.
		roStore, err := OpenReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		roEng := &Engine{Store: roStore, Logf: func(string, ...any) {}}
		roEng.clock = func() time.Time { return clock.now }
		if n := roEng.SeedKeywords(60 * 24 * time.Hour); n != 0 {
			t.Fatalf("read-only SeedKeywords marked %d projects", n)
		}
		marker := filepath.Join(dir, KindProject, seedKeywordsFile)
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("a read-only start wrote %s without marking any project", marker)
		}
		if n := rw.SeedKeywords(60 * 24 * time.Hour); n != 1 {
			t.Fatalf("the writable start after it marked %d, want 1", n)
		}
	})

	t.Run("SeedKeywordsWriteFails", func(t *testing.T) {
		// A project the backfill could not mark leaves the marker unwritten, so the next start tries again.
		dir := t.TempDir()
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		e := pacingEngine(t, dir, clock, &pacingModel{}, DefaultPacing())
		p := &Project{Slug: "need-kw", Name: "Need KW", Kind: "long", Status: "active", Created: clock.now.Add(-24 * time.Hour)}
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
		projectDir := filepath.Dir(e.Store.entityPath(KindProject, "need-kw"))
		if err := os.Chmod(projectDir, 0o555); err != nil {
			t.Fatal(err)
		}
		n := e.SeedKeywords(60 * 24 * time.Hour)
		if err := os.Chmod(projectDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("marked %d with the project unwritable", n)
		}
		if _, err := os.Stat(filepath.Join(dir, KindProject, seedKeywordsFile)); err == nil {
			t.Fatal("the marker was written although a project could not be marked")
		}
		if n := e.SeedKeywords(60 * 24 * time.Hour); n != 1 {
			t.Fatalf("the next start marked %d, want 1", n)
		}
		if _, err := os.Stat(filepath.Join(dir, KindProject, seedKeywordsFile)); err != nil {
			t.Fatalf("no marker after a backfill that marked everything: %v", err)
		}
	})

	t.Run("Backlog", func(t *testing.T) {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &pacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
		start := clock.now
		for i := range 200 {
			slug := fmt.Sprintf("proj-%03d", i)
			p := &Project{Slug: slug, Name: fmt.Sprintf("Project %03d", i), Kind: "long", Status: "active",
				Created: start.Add(-24 * time.Hour), Updated: start, RewrittenAt: start.UTC(), Dirty: true}
			if err := e.Store.putEntity(KindProject, slug, p, &p.Tagging, false); err != nil {
				t.Fatal(err)
			}
		}
		clock.now = start.Add(3*time.Hour + 59*time.Minute)
		if n := e.RefreshProjects(context.Background(), 3); n != 0 {
			t.Fatalf("rewrote %d of 200 projects before 4h cooldown ended", n)
		}
		clock.now = start.Add(4 * time.Hour)
		rounds := 0
		for {
			n := e.RefreshProjects(context.Background(), 3)
			if n == 0 {
				break
			}
			rounds++
			if rounds > 100 {
				t.Fatalf("failed to drain 200 projects within 100 rounds")
			}
		}
		if _, projects, _, _ := m.counts(); projects != 200 {
			t.Fatalf("drained projects = %d, want 200", projects)
		}
		for _, p := range e.Store.Projects() {
			if p.Dirty {
				t.Fatalf("project %s still dirty after drain", p.Slug)
			}
		}
	})
}

// Fewer than chat_min_lines long messages that waited out chat_min_interval can hold more than one call reads
// (compressInput): they are compressed oldest first in as many calls as it takes, and every one reaches the model.
func TestLongWaitingMessagesAllReachTheModel(t *testing.T) {
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &recordingPacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	pacingChat(t, e, "c-big", "alpha", clock.now)

	// A first compression, so the chat has a last one.
	say(t, e, "c-big", clock.now, 1)
	clock.advance(compressQuiet + time.Minute)
	if err := e.Compress(context.Background(), mustChat(t, e, "c-big")); err != nil {
		t.Fatal(err)
	}
	firstAt := mustChat(t, e, "c-big").CompressedAt

	// Within the interval, 30 messages of about 1.2KB each (36KB, more than one call's 24KB); the first one says
	// something no other does.
	appendCustom := func(at time.Time, text string) {
		c := mustChat(t, e, "c-big")
		if err := e.Store.AppendMessages(c, []Line{{At: at, Sender: "Sam", Text: text}}); err != nil {
			t.Fatal(err)
		}
		c = mustChat(t, e, "c-big")
		c.Pending++
		c.LastAt = at
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	pad := strings.Repeat("x", 1200)
	appendCustom(firstAt.Add(15*time.Minute), "SENTINEL_EARLY_DECISION "+pad)
	for i := 1; i < 30; i++ {
		appendCustom(firstAt.Add(time.Duration(15+i*4)*time.Minute), fmt.Sprintf("later msg %d %s", i, pad))
	}
	// Fewer than 50: they wait out the interval.
	if isDue(e, "c-big", firstAt.Add(2*time.Hour+59*time.Minute)) {
		t.Fatal("30 messages became due before 3h")
	}

	// At the end of the interval the rounds compress them, one call's worth at a time, oldest first.
	clock.now = firstAt.Add(3 * time.Hour)
	calls := 0
	for due := e.DueForCompression(clock.now); len(due) > 0; due = e.DueForCompression(clock.now) {
		if calls++; calls > 5 {
			t.Fatal("the backlog does not shrink")
		}
		if err := e.Compress(context.Background(), due[0]); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Minute)
	}
	if c := mustChat(t, e, "c-big"); c.Pending != 0 || c.CompressMore || calls != 2 {
		t.Fatalf("after %d call(s): pending %d, more %v; want 2 calls and nothing pending", calls, c.Pending, c.CompressMore)
	}
	read := strings.Join(m.chatUsers[1:], "\n")
	for i := 1; i < 30; i++ {
		if strings.Count(read, fmt.Sprintf("later msg %d x", i)) != 1 {
			t.Fatalf("message %d reached the model %d time(s), want once", i, strings.Count(read, fmt.Sprintf("later msg %d x", i)))
		}
	}
	if strings.Count(read, "SENTINEL_EARLY_DECISION") != 1 {
		t.Fatal("the oldest waiting message did not reach the model")
	}
}

// Messages that waited out the pacing do not make a burst cost more calls than it did before pacing: a compression
// the 50-line threshold starts in the middle of a burst loses the race with the messages archived while it runs, and
// then waits for the chat to go quiet (or 50 more), instead of running at every round only to lose it again.
func TestPacingAddsNoCompressionsMidBurst(t *testing.T) {
	runScenario := func(pace Pacing) int {
		clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
		m := &recordingPacingModel{}
		e := pacingEngine(t, t.TempDir(), clock, m, pace)
		pacingChat(t, e, "c-burst", "alpha", clock.now)

		// Initial compression at T0.
		say(t, e, "c-burst", clock.now, 2)
		clock.advance(compressQuiet + time.Minute)
		if err := e.Compress(context.Background(), mustChat(t, e, "c-burst")); err != nil {
			t.Fatal(err)
		}
		t0 := mustChat(t, e, "c-burst").CompressedAt

		// T0 + 15m: small 15-message exchange, then quiet until T0 + 1h.
		say(t, e, "c-burst", t0.Add(15*time.Minute), 15)
		clock.now = t0.Add(30 * time.Minute)
		for _, c := range e.DueForCompression(clock.now) {
			if err := e.Compress(context.Background(), c); err != nil {
				t.Fatal(err)
			}
		}

		// T0 + 1h00m..1h10m: a 40-message active burst arrives (35 msgs by 1h08m, 3 msgs during 1h08m call, 2 msgs during 1h09m call).
		// If a mid-burst compression triggers at 1h08m (Pending==50), the remaining burst messages arrive while it runs.
		inflightDelivered := 0
		m.onChatCall = func(seq int) {
			if clock.now.Equal(t0.Add(68*time.Minute)) && inflightDelivered == 0 {
				inflightDelivered = 1
				say(t, e, "c-burst", t0.Add(68*time.Minute+30*time.Second), 3)
			} else if clock.now.Equal(t0.Add(69*time.Minute)) && inflightDelivered == 1 {
				inflightDelivered = 2
				say(t, e, "c-burst", t0.Add(69*time.Minute+30*time.Second), 2)
			}
		}
		say(t, e, "c-burst", t0.Add(68*time.Minute), 35)
		clock.now = t0.Add(68 * time.Minute)
		for _, c := range e.DueForCompression(clock.now) {
			if err := e.Compress(context.Background(), c); err != nil {
				t.Fatal(err)
			}
		}
		if inflightDelivered < 1 {
			// Unpaced path did not trigger mid-burst: deliver the remaining 5 messages on schedule at 1h09m & 1h10m.
			say(t, e, "c-burst", t0.Add(69*time.Minute), 3)
			say(t, e, "c-burst", t0.Add(70*time.Minute), 2)
		} else {
			// Run 1h09m and 1h10m scans as the loop does.
			for _, min := range []time.Duration{69 * time.Minute, 70 * time.Minute} {
				clock.now = t0.Add(min)
				for _, c := range e.DueForCompression(clock.now) {
					if err := e.Compress(context.Background(), c); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		// Quiet period until settled (T0 + 5h).
		for min := 71 * time.Minute; min <= 5*time.Hour; min += time.Minute {
			clock.now = t0.Add(min)
			for _, c := range e.DueForCompression(clock.now) {
				if err := e.Compress(context.Background(), c); err != nil {
					t.Fatal(err)
				}
			}
		}
		if mustChat(t, e, "c-burst").Pending != 0 {
			t.Fatalf("chat did not settle under pace %+v", pace)
		}
		chats, _, _, _ := m.counts()
		return chats
	}

	unpaced := runScenario(Pacing{})
	paced := runScenario(DefaultPacing())
	t.Logf("the same two bursts: %d compression call(s) before pacing, %d with it", unpaced, paced)
	if paced > unpaced {
		t.Fatalf("pacing made %d compression calls, more than the %d before it", paced, unpaced)
	}
}

// A reference-only project keeps no summary of its own, so a refresh is refused: its mark would never clear.
func TestReferenceOnlyProjectRefusesRefresh(t *testing.T) {
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	e := pacingEngine(t, t.TempDir(), clock, &pacingModel{}, DefaultPacing())
	mode := referenceOnly
	slug, err := e.ApplyUser(KindProject, "RefOnly", UserUpdate{
		Update:      Update{Name: "RefOnly", Kind: "long"},
		ProjectMode: &mode,
		SourceURLs:  []string{"https://example.com/spec"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.ApplyUser(KindProject, slug, UserUpdate{Refresh: true})
	if p := mustProject(t, e, slug); !errors.Is(err, ErrReferenceOnly) || p.Dirty || p.RefreshAsked {
		t.Fatalf("a reference-only project took a refresh (err=%v): dirty=%v refresh_asked=%v", err, p.Dirty, p.RefreshAsked)
	}
}
