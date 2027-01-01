package driver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

const (
	tickPathA    = "11111111-2222-4333-8444-5555555555a1"
	tickPathB    = "11111111-2222-4333-8444-5555555555b2"
	tickPathC    = "11111111-2222-4333-8444-5555555555c3"
	tickPathZst  = "11111111-2222-4333-8444-5555555555d4"
	tickPathLate = "11111111-2222-4333-8444-5555555555e5"
	tickPathFork = "99999999-2222-4333-8444-5555555555f6"
)

// oracleSeed and oracleSyncDisk resolve the rollout path separately for every
// read, as a specification of what one sync must leave behind.
func oracleSeed(d *Driver, st *sessionState, canonical string) {
	path, err := d.store.PathFor(canonical)
	if err != nil {
		return
	}
	history, err := traexstore.ReadHistoryToken(path)
	if err != nil {
		return
	}
	items, offset, partial, err := d.store.Tail(canonical, 0, 1)
	if err != nil && !partial {
		return
	}
	if st.book == nil {
		st.book = newSeqBook()
	}
	st.book.seedDisk(items)
	st.book.adoptCount(int64(len(items)))
	st.book.setHistory(history)
	st.cursor = offset
	st.rolloutPath = path
	st.cursorSeeded = true
	st.diskKnown = true
	if st.AppThread == "" {
		st.AppThread = canonical
	}
}

func oracleSyncDisk(d *Driver, st *sessionState, sid, canonical string) {
	if !st.cursorSeeded {
		oracleSeed(d, st, canonical)
		return
	}
	offset := st.cursor
	var curHistory string
	rewritten := false
	path, err := d.store.PathFor(canonical)
	if err == nil {
		curHistory, err = traexstore.ReadHistoryToken(path)
		if err != nil {
			return
		}
		prevHistory := st.book.historyToken()
		if prevHistory != "" && curHistory != "" && curHistory != prevHistory {
			rewritten = true
		} else if offset > 0 {
			if fi, err := os.Stat(path); err == nil && fi.Size() < offset {
				rewritten = true
			}
		}
	}
	if rewritten {
		items, next, partial, err := d.store.Tail(canonical, 0, 1)
		if err != nil && !partial {
			return
		}
		st.book.resetDisk(items, curHistory)
		st.cursor = next
		st.rolloutPath = path
		st.log = append(st.log[:0], items...)
		st.logHistory = curHistory
		d.pushRewriteReset(sid, curHistory, items)
		return
	}
	items, next, partial, err := d.store.Tail(canonical, offset, 0)
	if err != nil && !partial {
		return
	}
	st.cursor = next
	st.rolloutPath = path
	if curHistory != "" {
		st.book.setHistory(curHistory)
	}
	for _, it := range items {
		st.book.assignItem(it)
	}
}

func oracleTick(t *testing.T, d *Driver) {
	t.Helper()
	sessions, err := d.store.Scan()
	if err != nil {
		t.Errorf("Scan: %v", err)
	}
	for _, s := range sessions {
		sid := d.identity.ResolveNodeID(s.ID)
		st := d.stateFor(sid)
		if st.AppThread == "" {
			st.AppThread = s.ID
		}
		oracleSyncDisk(d, st, sid, s.ID)
	}
}

func tickPathTick(t *testing.T, d *Driver) {
	t.Helper()
	sessions, err := d.store.Scan()
	if err != nil {
		t.Errorf("Scan: %v", err)
	}
	d.tailDisk(context.Background(), sessions)
}

// tickPathDriver is never started, so its pushes have no peer.
func tickPathDriver(t *testing.T, home string) *Driver {
	t.Helper()
	d, err := New(Config{
		Home:         home,
		SocketPath:   filepath.Join(home, "absent.sock"),
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

func tickPathLine(id, text string) string {
	return `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"` + id +
		`","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}` + "\n"
}

// tickPathTree edits a home and gives every edit a later modification time.
type tickPathTree struct {
	t    *testing.T
	home string
	mod  time.Time
}

func newTickPathTree(t *testing.T) *tickPathTree {
	return &tickPathTree{t: t, home: t.TempDir(), mod: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
}

func (r *tickPathTree) check(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *tickPathTree) rollout(day, ids string) string {
	return filepath.Join(r.home, "sessions", "2026", "12", day, "rollout-2026-12-"+day+"T10-00-00-"+ids+".jsonl")
}

func (r *tickPathTree) archived(path string) string {
	return filepath.Join(r.home, "archived_sessions", filepath.Base(path))
}

func (r *tickPathTree) touch(path string) {
	r.t.Helper()
	r.mod = r.mod.Add(time.Minute)
	r.check(os.Chtimes(path, r.mod, r.mod))
}

func (r *tickPathTree) write(path, body string) {
	r.t.Helper()
	r.check(os.MkdirAll(filepath.Dir(path), 0o755))
	r.check(os.WriteFile(path, []byte(body), 0o644))
	r.touch(path)
}

func (r *tickPathTree) add(path, body string) {
	r.t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	r.check(err)
	_, err = f.WriteString(body)
	r.check(err)
	r.check(f.Close())
	r.touch(path)
}

func (r *tickPathTree) move(from, to string) {
	r.t.Helper()
	r.check(os.MkdirAll(filepath.Dir(to), 0o755))
	r.check(os.Rename(from, to))
}

func TestTickPathMatchesPerReadResolution(t *testing.T) {
	ids := []string{tickPathA, tickPathB, tickPathC, tickPathZst, tickPathLate}
	modes := []struct {
		name      string
		got, want func(t *testing.T, d *Driver)
	}{
		{"watcher", tickPathTick, oracleTick},
		{"live", func(_ *testing.T, d *Driver) {
			for _, id := range ids {
				d.syncDisk(d.stateFor(id), id, id)
			}
		}, func(_ *testing.T, d *Driver) {
			for _, id := range ids {
				oracleSyncDisk(d, d.stateFor(id), id, id)
			}
		}},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			r := newTickPathTree(t)
			a, b := r.rollout("20", tickPathA), r.rollout("21", tickPathB)
			c := r.archived(r.rollout("21", tickPathC))
			bodyA := metaLine(tickPathA) + "\n" + tickPathLine("a1", "one") + tickPathLine("a2", "two")
			half := tickPathLine("b2", "parked")
			steps := []struct {
				name string
				run  func()
			}{
				{"seed", func() {
					r.write(a, bodyA)
					r.write(b, metaLine(tickPathB)+"\n"+tickPathLine("b1", "one")+half[:40])
					r.write(c, metaLine(tickPathC)+"\n"+tickPathLine("c1", "one"))
					r.write(r.rollout("21", tickPathZst)+".zst", "not plain JSONL")
				}},
				{"idle", func() {}},
				{"append and complete a parked line", func() {
					r.add(a, tickPathLine("a3", "three")+half[:25])
					r.add(b, half[40:])
				}},
				{"malformed line", func() { r.add(a, "}\n"+tickPathLine("a4", "caf\u00e9")) }},
				{"rewrite in place", func() { r.write(a, strings.Replace(bodyA, "two", "TWO", 1)) }},
				{"truncate", func() {
					r.check(os.Truncate(b, int64(len(metaLine(tickPathB))+1)))
					r.touch(b)
				}},
				{"atomic replace", func() {
					tmp := filepath.Join(r.home, "replacement")
					r.write(tmp, bodyA+tickPathLine("a5", "five"))
					r.move(tmp, a)
				}},
				{"newer fork", func() {
					r.write(r.rollout("22", tickPathB+"_"+tickPathFork), metaLine(tickPathB)+"\n"+tickPathLine("f1", "fork"))
				}},
				{"older fork wins again", func() { r.add(b, tickPathLine("b3", "back")) }},
				{"archive", func() { r.move(a, r.archived(a)) }},
				{"delete", func() { r.check(os.Remove(c)) }},
				{"append archived and recreate", func() {
					r.add(r.archived(a), tickPathLine("a6", "six"))
					r.write(c, metaLine(tickPathC)+"\n"+tickPathLine("c2", "again"))
				}},
				{"compress", func() { r.move(r.archived(a), r.archived(a)+".zst") }},
				{"late session", func() {
					r.write(r.rollout("23", tickPathLate), metaLine(tickPathLate)+"\n"+tickPathLine("e1", "late"))
				}},
			}
			got, want := tickPathDriver(t, r.home), tickPathDriver(t, r.home)
			for _, step := range steps {
				step.run()
				mode.got(t, got)
				mode.want(t, want)
				if len(got.sessions) != len(want.sessions) {
					t.Fatalf("%s: %d sessions, want %d", step.name, len(got.sessions), len(want.sessions))
				}
				for id, w := range want.sessions {
					if g := got.sessions[id]; !reflect.DeepEqual(g, w) {
						t.Fatalf("%s: session %s\n got %+v\nwant %+v", step.name, id, g, w)
					}
				}
			}
			for _, id := range []string{tickPathA, tickPathB, tickPathC} {
				if len(got.sessions[id].log) == 0 {
					t.Errorf("session %s was never reset", id)
				}
			}
			if st := got.sessions[tickPathLate]; !st.cursorSeeded {
				t.Error("late session was not seeded")
			}
			if st := got.sessions[tickPathZst]; st != nil && st.cursorSeeded {
				t.Error("compressed rollout was read")
			}
		})
	}
}

// The rollout lies outside the home, so only the path in the scan result can
// lead to it.
func TestTickPathUsesScannedPath(t *testing.T) {
	r := newTickPathTree(t)
	path := r.rollout("21", tickPathA)
	body := metaLine(tickPathA) + "\n" + tickPathLine("a1", "one")
	r.write(path, body)
	d := tickPathDriver(t, t.TempDir())
	sessions := []traexstore.Session{{ID: tickPathA, Path: path}}

	d.tailDisk(context.Background(), sessions)
	st := d.stateFor(tickPathA)
	if !st.cursorSeeded || st.cursor != int64(len(body)) {
		t.Fatalf("seed: seeded %v, cursor %d, want %d", st.cursorSeeded, st.cursor, len(body))
	}
	more := tickPathLine("a2", "two")
	r.add(path, more)
	d.tailDisk(context.Background(), sessions)
	if want := int64(len(body) + len(more)); st.cursor != want {
		t.Fatalf("tail: cursor %d, want %d", st.cursor, want)
	}
}

func TestTickPathChangeAfterScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(r *tickPathTree, path string)
	}{
		{"moved", func(r *tickPathTree, path string) {
			r.move(path, r.archived(path))
			r.add(r.archived(path), tickPathLine("a2", "two"))
		}},
		{"superseded", func(r *tickPathTree, _ string) {
			r.write(r.rollout("22", tickPathA+"_"+tickPathFork), metaLine(tickPathA)+"\n"+tickPathLine("f1", "fork"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTickPathTree(t)
			path := r.rollout("21", tickPathA)
			r.write(path, metaLine(tickPathA)+"\n"+tickPathLine("a1", "one"))
			got, want := tickPathDriver(t, r.home), tickPathDriver(t, r.home)
			tickPathTick(t, got)
			oracleTick(t, want)

			sessions, err := got.store.Scan()
			if err != nil {
				t.Fatal(err)
			}
			tc.change(r, path)
			got.tailDisk(context.Background(), sessions)
			if !reflect.DeepEqual(got.sessions, want.sessions) {
				t.Fatal("a tick with the earlier scan changed the session")
			}

			tickPathTick(t, got)
			oracleTick(t, want)
			if !reflect.DeepEqual(got.sessions, want.sessions) {
				t.Fatal("the next tick did not converge")
			}
			if len(got.sessions[tickPathA].log) == 0 {
				t.Fatal("the next tick did not pick up the change")
			}
		})
	}
}

// A live item or a takeover reads the newer rollout between the scan and the
// session's turn. The earlier scan must not take the session back.
func TestTickPathKeepsRolloutNewerThanScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seeded bool
		read   func(d *Driver, st *sessionState) error
	}{
		{"live item", true, func(d *Driver, _ *sessionState) error {
			d.emitLiveItem(tickPathA, runtimesdk.SessionItem{ID: "l1", Kind: "text", Role: "assistant", Text: "live"})
			return nil
		}},
		{"takeover", false, func(d *Driver, st *sessionState) error {
			return d.seedStateFromDisk(st, tickPathA)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTickPathTree(t)
			path := r.rollout("21", tickPathA)
			r.write(path, metaLine(tickPathA)+"\n"+tickPathLine("a1", "one"))
			d := tickPathDriver(t, r.home)
			if tc.seeded {
				tickPathTick(t, d)
			}
			sessions, err := d.store.Scan()
			if err != nil {
				t.Fatal(err)
			}
			newer := r.rollout("22", tickPathA+"_"+tickPathFork)
			r.write(newer, metaLine(tickPathA)+"\n"+tickPathLine("f1", "fork"))

			st := d.stateFor(tickPathA)
			if err := tc.read(d, st); err != nil {
				t.Fatal(err)
			}
			state := func() []any {
				return []any{st.rolloutPath, st.cursor, st.book.historyToken(), st.book.highWater(), len(st.log)}
			}
			want := state()
			if want[0] != newer {
				t.Fatalf("read %v, want the newer rollout", want[0])
			}
			d.tailDisk(context.Background(), sessions)
			if got := state(); !reflect.DeepEqual(got, want) {
				t.Errorf("the earlier scan left %v, want %v", got, want)
			}
			tickPathTick(t, d)
			if got := state(); !reflect.DeepEqual(got, want) {
				t.Errorf("the next tick left %v, want %v", got, want)
			}
		})
	}
}

// A session started by this driver has a cursor before it has a rollout. Its
// first sync must record the file, or every later tick would resolve it again.
func TestTickPathLearnsRolloutOfStartedSession(t *testing.T) {
	r := newTickPathTree(t)
	path := r.rollout("21", tickPathA)
	r.write(path, metaLine(tickPathA)+"\n"+tickPathLine("a1", "one"))
	d := tickPathDriver(t, r.home)
	st := d.stateFor(tickPathA)
	st.book, st.cursorSeeded = newSeqBook(), true
	tickPathTick(t, d)
	if st.rolloutPath != path || st.book.highWater() != 1 {
		t.Fatalf("read %d items from %q, want 1 from %q", st.book.highWater(), st.rolloutPath, path)
	}
}

func TestTickPathTailsFromCursor(t *testing.T) {
	r := newTickPathTree(t)
	path := r.rollout("21", tickPathA)
	r.write(path, metaLine(tickPathA)+"\n"+tickPathLine("a1", "one"))
	d := tickPathDriver(t, r.home)
	tickPathTick(t, d)
	st := d.stateFor(tickPathA)
	history := st.book.historyToken()
	st.book = newSeqBook() // forgets a1, so reading it again would show
	st.book.setHistory(history)
	r.add(path, tickPathLine("a2", "two"))
	tickPathTick(t, d)
	if got := st.book.highWater(); got != 1 {
		t.Fatalf("read %d items after the cursor, want 1", got)
	}
}

func TestTickPathSyncHoldsDiskMu(t *testing.T) {
	r := newTickPathTree(t)
	r.write(r.rollout("21", tickPathA), metaLine(tickPathA)+"\n"+tickPathLine("a1", "one"))
	d := tickPathDriver(t, r.home)
	st := d.stateFor(tickPathA)
	st.diskMu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tickPathTick(t, d)
	}()
	select {
	case <-done:
		t.Error("synced while another sync held diskMu")
	case <-time.After(50 * time.Millisecond):
	}
	st.diskMu.Unlock()
	<-done
}

func TestTickPathConcurrentLiveSync(t *testing.T) {
	const lines = 100
	r := newTickPathTree(t)
	path := r.rollout("21", tickPathA)
	r.write(path, metaLine(tickPathA)+"\n"+tickPathLine("seed", "seed"))
	d := tickPathDriver(t, r.home)
	tickPathTick(t, d)
	st := d.stateFor(tickPathA)

	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, run := range []func(){
		func() { tickPathTick(t, d) },
		func() { d.syncDisk(st, tickPathA, tickPathA) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					run()
				}
			}
		}()
	}
	for i := range lines {
		r.add(path, tickPathLine(fmt.Sprintf("m%d", i), fmt.Sprintf("line %d", i)))
	}
	close(done)
	wg.Wait()
	tickPathTick(t, d)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.cursor != fi.Size() {
		t.Errorf("cursor %d, want %d", st.cursor, fi.Size())
	}
	if len(st.log) != 0 {
		t.Error("appends were taken for a rewrite")
	}
	seq, dup := st.book.assignItem(runtimesdk.SessionItem{ID: "probe", Kind: "text", Role: "assistant", Text: "probe"})
	if dup || seq != lines+2 {
		t.Errorf("next seq %d (dup %v), want %d", seq, dup, lines+2)
	}
}
