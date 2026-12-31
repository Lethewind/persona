package devices

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A machine's small updates (a usage report, a sessions.patch) change a few entries of what the manager keeps of it:
// the tests compare them with the code that copied everything kept each time, and the benchmarks measure them.

var stateCopyNow = time.Unix(1_790_000_010, 0)

// usageApplyBefore is applyWithSessionDeltas as it was with a copy of all of the machine's buckets.
func usageApplyBefore(u *usageBook, machine string, params json.RawMessage, now time.Time) (bool, []proto.UsageBucket, []sessionUsage) {
	var p struct {
		Buckets   []proto.UsageReportBucket `json:"buckets"`
		Full      bool                      `json:"full"`
		Add       bool                      `json:"add"`
		Load      float64                   `json:"load"`
		CPUs      int                       `json:"cpus"`
		Launchers bool                      `json:"launchers"`
		Dirs      []proto.UsageDir          `json:"dirs"`
	}
	if json.Unmarshal(params, &p) != nil || p.Full && p.Add {
		return false, nil, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.machines == nil {
		u.machines = map[string]*machineUsage{}
	}
	m := u.machines[machine]
	if m == nil {
		m = &machineUsage{buckets: map[usageKey]proto.UsageBucket{}}
		u.machines[machine] = m
	}
	var prev map[usageKey]proto.UsageBucket
	if !p.Add && len(p.Buckets) > 0 && len(m.buckets) > 0 {
		prev = make(map[usageKey]proto.UsageBucket, len(m.buckets))
		maps.Copy(prev, m.buckets)
	}
	if p.Full {
		for k := range m.buckets {
			if k.agent == "" || usagemeter.FileMetered(k.agent) {
				delete(m.buckets, k)
				delete(m.sessionBuckets, k)
			}
		}
	}
	// Node batches were admitted against their processing minute. Retain the
	// incoming delta even if this manager crossed a minute while it was in flight.
	cutoff := now.Add(-usageNodeWindow).Truncate(time.Minute).Unix()
	if p.Add {
		cutoff -= int64(time.Minute / time.Second)
	}
	for k := range m.buckets {
		if k.minute < cutoff {
			delete(m.buckets, k)
			delete(m.sessionBuckets, k)
		}
	}
	for _, x := range usableDirs(p.Dirs) {
		if m.dirs == nil {
			m.dirs = map[string]proto.UsageDir{}
		}
		if old, ok := m.dirs[x.Dir]; !ok || replacesResolution(old, x) {
			m.dirs[x.Dir] = x
		}
	}
	var touched map[string]string
	var deltas []proto.UsageBucket
	var sessionUsages []sessionUsage
	for _, rb := range p.Buckets {
		b := rb.UsageBucket
		k := keyOf(b)
		if b.Minute < cutoff && !p.Add {
			continue
		}
		if p.Add {
			if b.Input > 0 || b.Output > 0 || b.CacheRead > 0 || b.CacheWrite > 0 {
				deltas = append(deltas, b)
			}
			for sid, c := range rb.Sessions {
				if sid == "" || (c.Input <= 0 && c.Output <= 0 && c.CacheRead <= 0 && c.CacheWrite <= 0) {
					continue
				}
				sessionUsages = append(sessionUsages, sessionUsage{
					machine:   wireids.MachineID(machine),
					sessionID: wireids.SessionID(sid),
					agent:     b.Agent,
					byModel: map[string]proto.UsageCounts{
						b.Model: {
							Input:      max(c.Input, 0),
							Output:     max(c.Output, 0),
							CacheRead:  max(c.CacheRead, 0),
							CacheWrite: max(c.CacheWrite, 0),
						},
					},
					incremental: true,
				})
			}
			old := m.buckets[k]
			b.Input += old.Input
			b.Output += old.Output
			b.CacheRead += old.CacheRead
			b.CacheWrite += old.CacheWrite
			b.Requests += old.Requests
		} else {
			old := prev[k]
			delta := proto.UsageBucket{
				Minute:     b.Minute,
				Model:      b.Model,
				Launcher:   b.Launcher,
				Agent:      b.Agent,
				Dir:        b.Dir,
				Input:      max(b.Input-old.Input, 0),
				Output:     max(b.Output-old.Output, 0),
				CacheRead:  max(b.CacheRead-old.CacheRead, 0),
				CacheWrite: max(b.CacheWrite-old.CacheWrite, 0),
				Requests:   max(b.Requests-old.Requests, 0),
			}
			if delta.Input > 0 || delta.Output > 0 || delta.CacheRead > 0 || delta.CacheWrite > 0 {
				deltas = append(deltas, delta)
			}
			if len(rb.Sessions) > 0 {
				if m.sessionBuckets == nil {
					m.sessionBuckets = map[usageKey]map[string]proto.UsageCounts{}
				}
				prevSess := m.sessionBuckets[k]
				for sid, c := range rb.Sessions {
					if sid == "" {
						continue
					}
					if p.Full || prevSess == nil || prevSess[sid] != c {
						if touched == nil {
							touched = map[string]string{}
						}
						touched[sid] = b.Agent
					}
				}
				m.sessionBuckets[k] = maps.Clone(rb.Sessions)
			} else if m.sessionBuckets != nil {
				delete(m.sessionBuckets, k)
			}
		}
		m.buckets[k] = b
	}
	if !p.Add {
		m.load, m.cpus, m.at, m.launchers = p.Load, p.CPUs, now, p.Launchers
		if len(touched) > 0 {
			sums := make(map[string]map[string]proto.UsageCounts, len(touched))
			for bk, sessMap := range m.sessionBuckets {
				for sid := range touched {
					if c, ok := sessMap[sid]; ok {
						in, out, cr, cw := max(c.Input, 0), max(c.Output, 0), max(c.CacheRead, 0), max(c.CacheWrite, 0)
						if in+out+cr+cw == 0 {
							continue
						}
						perModel := sums[sid]
						if perModel == nil {
							perModel = map[string]proto.UsageCounts{}
							sums[sid] = perModel
						}
						cur := perModel[bk.model]
						cur.Input += in
						cur.Output += out
						cur.CacheRead += cr
						cur.CacheWrite += cw
						perModel[bk.model] = cur
					}
				}
			}
			for sid, agent := range touched {
				perModel := sums[sid]
				if len(perModel) == 0 {
					continue
				}
				sessionUsages = append(sessionUsages, sessionUsage{
					machine:   wireids.MachineID(machine),
					sessionID: wireids.SessionID(sid),
					agent:     agent,
					byModel:   perModel,
				})
			}
		}
	}
	if len(sessionUsages) > 1 {
		sort.Slice(sessionUsages, func(i, j int) bool {
			return sessionUsages[i].sessionID < sessionUsages[j].sessionID
		})
	}
	return true, deltas, sessionUsages
}

// listTakeBefore is listBase.take as it was with a new array for each list.
func listTakeBefore(b *listBase, list []proto.Session, raws []string, patched bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if raws == nil || len(raws) != len(list) { // a list json.Unmarshal decoded whole: no rows to patch
		b.known, b.ids, b.raws, b.sessions = false, b.ids[:0], nil, nil
		return
	}
	b.ids = b.ids[:0]
	for i := range list {
		b.ids = append(b.ids, list[i].SessionID)
	}
	b.raws, b.sessions, b.known = raws, slices.Clone(list), true
	if patched {
		b.patches++
		return
	}
	b.patches, b.asked = 0, false
}

// usageApplied is what a report returned.
type usageApplied struct {
	ok       bool
	deltas   []proto.UsageBucket
	order    []wireids.SessionID // of sessions as returned
	sessions []sessionUsage
}

// usageOutcome puts an additive report's rows of one session in one order: they are read off a map and then sorted by
// session only.
func usageOutcome(ok bool, deltas []proto.UsageBucket, sessions []sessionUsage) usageApplied {
	var order []wireids.SessionID
	for _, s := range sessions {
		order = append(order, s.sessionID)
	}
	slices.SortFunc(sessions, func(a, b sessionUsage) int { return cmp.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return usageApplied{ok, deltas, order, sessions}
}

func usageReport(tb testing.TB, flags string, buckets ...proto.UsageReportBucket) json.RawMessage {
	tb.Helper()
	raw, err := json.Marshal(buckets)
	if err != nil {
		tb.Fatal(err)
	}
	return json.RawMessage(fmt.Sprintf(`{"buckets":%s,"load":1.5,"cpus":8,"launchers":true%s}`, raw, flags))
}

// usageCase applies the same reports to a book of each kind and compares what they return and keep after each.
type usageCase struct {
	t           *testing.T
	before, now usageBook
}

func (c *usageCase) report(machine string, params json.RawMessage, at time.Time) usageApplied {
	c.t.Helper()
	want := usageOutcome(usageApplyBefore(&c.before, machine, params, at))
	got := usageOutcome(c.now.applyWithSessionDeltas(machine, params, at))
	if !reflect.DeepEqual(got, want) {
		c.t.Fatalf("%s\nreturned %+v\nwant     %+v", params, got, want)
	}
	if !reflect.DeepEqual(c.now.machines, c.before.machines) {
		c.t.Fatalf("%s\nkept %+v\nwant %+v", params, c.now.machines[machine], c.before.machines[machine])
	}
	return got
}

func TestUsageReportComparesWithWhatWasKept(t *testing.T) {
	minute := stateCopyNow.Unix() / 60 * 60
	oldest := stateCopyNow.Add(-usageNodeWindow).Truncate(time.Minute).Unix()
	bucket := func(minute int64, agent string, in int64, sessions map[string]proto.UsageCounts) proto.UsageReportBucket {
		return proto.UsageReportBucket{Sessions: sessions,
			UsageBucket: proto.UsageBucket{Minute: minute, Model: "m", Agent: agent, Input: in, Output: 1, Requests: 1}}
	}
	inputs := func(a usageApplied) []int64 {
		var out []int64
		for _, d := range a.deltas {
			out = append(out, d.Input)
		}
		return out
	}
	s1 := func(in int64) map[string]proto.UsageCounts { return map[string]proto.UsageCounts{"s1": {Input: in}} }
	for _, tc := range []struct {
		name   string
		kept   []proto.UsageReportBucket
		flags  string
		report []proto.UsageReportBucket
		want   []int64 // the returned deltas' input
	}{
		{"nothing kept", nil, "", []proto.UsageReportBucket{bucket(minute, "claude", 10, s1(10))}, []int64{10}},
		{"one changed", []proto.UsageReportBucket{bucket(minute, "claude", 10, s1(10)), bucket(minute-60, "claude", 7, s1(7))}, "",
			[]proto.UsageReportBucket{bucket(minute, "claude", 15, s1(15))}, []int64{5}},
		{"a bucket twice: both compare with the kept one", []proto.UsageReportBucket{bucket(minute, "claude", 10, nil)}, "",
			[]proto.UsageReportBucket{bucket(minute, "claude", 15, s1(15)), bucket(minute, "claude", 20, nil)}, []int64{5, 10}},
		{"full: compares with what it deletes", []proto.UsageReportBucket{bucket(minute, "claude", 10, s1(10)), bucket(minute, "grok", 3, nil)}, `,"full":true`,
			[]proto.UsageReportBucket{bucket(minute, "claude", 15, s1(15)), bucket(minute, "claude", 12, s1(12)), bucket(minute, "grok", 4, nil)}, []int64{5, 2, 1}},
		{"full and empty", []proto.UsageReportBucket{bucket(minute, "claude", 10, s1(10)), bucket(minute, "grok", 3, nil)}, `,"full":true`, nil, nil},
		{"the window's first minute and the one before", []proto.UsageReportBucket{bucket(oldest, "claude", 10, s1(10))}, "",
			[]proto.UsageReportBucket{bucket(oldest-60, "claude", 5, s1(5)), bucket(oldest, "claude", 12, s1(12))}, []int64{2}},
		{"additive: twice adds twice", []proto.UsageReportBucket{bucket(minute, "grok", 10, nil)}, `,"add":true`,
			[]proto.UsageReportBucket{bucket(minute, "grok", 2, s1(2)), bucket(minute, "grok", 3, s1(3))}, []int64{2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := usageCase{t: t}
			c.report("box", usageReport(t, "", tc.kept...), stateCopyNow)
			if got := inputs(c.report("box", usageReport(t, tc.flags, tc.report...), stateCopyNow)); !slices.Equal(got, tc.want) {
				t.Fatalf("input deltas = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUsageReportsMatchTheFullCopy(t *testing.T) {
	rnd := rand.New(rand.NewPCG(20, 26))
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	for range 50 {
		c := usageCase{t: t}
		at := stateCopyNow
		for range 40 {
			at = at.Add(time.Duration(rnd.IntN(90)) * time.Minute) // some 30 h in all: buckets leave the window
			var buckets []proto.UsageReportBucket
			for range rnd.IntN(8) {
				b := proto.UsageReportBucket{UsageBucket: proto.UsageBucket{
					Minute: at.Unix()/60*60 - int64(rnd.IntN(2)*rnd.IntN(1600))*60, Model: pick("m1", "m2"), Agent: pick("claude", "codex", "", "grok"),
					Launcher: pick("", "claude"), Dir: pick("", "~/code/app"),
					Input: rnd.Int64N(50) - 2, CacheWrite: rnd.Int64N(3), CacheRead: rnd.Int64N(3), Output: rnd.Int64N(50), Requests: rnd.IntN(3)}}
				for range rnd.IntN(4) {
					if b.Sessions == nil {
						b.Sessions = map[string]proto.UsageCounts{}
					}
					b.Sessions[pick("", "s1", "s2", "s3", "s4")] = proto.UsageCounts{Input: rnd.Int64N(4) - 1, Output: rnd.Int64N(3)}
				}
				buckets = append(buckets, b)
				if rnd.IntN(4) == 0 {
					b.Input += 5
					buckets = append(buckets, b)
				}
			}
			flags := pick("", "", "", `,"full":true`, `,"add":true`, `,"dirs":[{"dir":"~/code/app"}]`, `,"full":true,"add":true`, `,"load":"high"`)
			c.report(pick("box", "box", "mini"), usageReport(t, flags, buckets...), at)
		}
	}
}

// Every machine's usage lane reports into the one book while the routes read it, and a machine let go can still report
// beside the one that took its place (forgetIfStopped): here runtime usage, whose buckets no other report changes, so
// what each report returns does not depend on their order.
func TestUsageReportsFromManyMachines(t *testing.T) {
	const machines, reports = 4, 60
	minute := stateCopyNow.Unix() / 60 * 60
	metered := func(i int) json.RawMessage {
		var buckets []proto.UsageReportBucket
		for back := range 3 {
			n := int64(i + 1)
			buckets = append(buckets, proto.UsageReportBucket{Sessions: map[string]proto.UsageCounts{"s1": {Input: n}},
				UsageBucket: proto.UsageBucket{Minute: minute - int64(back+i/20)*60, Model: "m", Agent: "claude", Input: n, Requests: i + 1}})
		}
		if i%10 == 9 { // reconnected
			return usageReport(t, `,"full":true`, buckets...)
		}
		return usageReport(t, "", buckets...)
	}
	runtime := func(i int) json.RawMessage {
		return usageReport(t, `,"add":true`, proto.UsageReportBucket{Sessions: map[string]proto.UsageCounts{"s2": {Output: 2}},
			UsageBucket: proto.UsageBucket{Minute: minute - int64(i%3)*60, Model: "m", Agent: "grok", Output: 2, Requests: 1}})
	}
	var book, want usageBook
	var wg sync.WaitGroup
	for n := range machines {
		id := fmt.Sprintf("box-%d", n)
		for _, params := range []func(int) json.RawMessage{metered, runtime} {
			var expected []usageApplied
			for i := range reports {
				expected = append(expected, usageOutcome(usageApplyBefore(&want, id, params(i), stateCopyNow)))
			}
			wg.Go(func() {
				for i, w := range expected {
					if got := usageOutcome(book.applyWithSessionDeltas(id, params(i), stateCopyNow)); !reflect.DeepEqual(got, w) {
						t.Errorf("%s report %d = %+v, want %+v", id, i, got, w)
					}
				}
			})
		}
	}
	wg.Go(func() {
		for range reports {
			book.summary(stateCopyNow, time.UTC)
			book.card("box-0", stateCopyNow, time.UTC)
			book.buckets("box-1")
		}
	})
	wg.Wait()
	if !reflect.DeepEqual(book.machines, want.machines) {
		t.Fatalf("kept %+v, want %+v", book.machines, want.machines)
	}
}

func listedRow(tb testing.TB, s proto.Session) string {
	tb.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		tb.Fatal(err)
	}
	return string(raw)
}

func TestListBaseMatchesANewArrayPerList(t *testing.T) {
	rnd := rand.New(rand.NewPCG(20, 27))
	row := func(id string) (proto.Session, string) {
		at := time.Unix(1_790_000_000+rnd.Int64N(1000), 0).UTC()
		s := proto.Session{SessionID: id, Title: fmt.Sprint("title ", rnd.IntN(1000)), Status: proto.StatusIdle, ActivityAt: &at}
		return s, listedRow(t, s)
	}
	ids := func() []string {
		var out []string
		for _, i := range rnd.Perm(12)[:rnd.IntN(13)] {
			out = append(out, fmt.Sprint("s", i))
		}
		return out
	}
	for range 60 {
		var got, want listBase
		// taken gives each base its own list, then changes that one in place as its keeper does (takeRows, detach).
		taken := func(gotList, wantList []proto.Session, raws []string, patched bool) {
			got.take(gotList, raws, patched)
			listTakeBefore(&want, wantList, raws, patched)
			for i := range gotList {
				gotList[i].MachineID, gotList[i].Status = "box", proto.StatusUnknown
			}
		}
		for step := range 40 {
			switch op := rnd.IntN(10); {
			case op == 0 || step == 0: // a whole list
				list, raws := []proto.Session{}, []string{}
				for _, id := range ids() {
					s, raw := row(id)
					list, raws = append(list, s), append(raws, raw)
				}
				if len(list) > 0 && rnd.IntN(8) == 0 { // an id twice: no patch applies to it
					list, raws = append(list, list[0]), append(raws, raws[0])
				}
				if rnd.IntN(8) == 0 { // decoded without its rows
					raws = nil
				}
				taken(list, slices.Clone(list), raws, false)
			case op == 1:
				got.forget()
				want.forget()
			case op == 2:
				got.lost()
				want.lost()
			default:
				patch := map[string]any{"base": want.patches}
				rows := map[string]json.RawMessage{}
				order := slices.Clone(want.ids)
				if rnd.IntN(2) == 0 {
					order = ids()
					patch["order"] = order
				}
				for _, id := range order {
					if !slices.Contains(want.ids, id) || rnd.IntN(4) == 0 {
						_, raw := row(id)
						rows[id] = json.RawMessage(raw)
					}
				}
				if len(rows) > 0 && rnd.IntN(10) == 0 {
					rows["stranger"] = json.RawMessage(`{}`)
				}
				patch["rows"] = rows
				params, err := json.Marshal(patch)
				if err != nil {
					t.Fatal(err)
				}
				full, list, raws, delta, ask := got.apply(params)
				wantFull, wantList, wantRaws, wantDelta, wantAsk := want.apply(params)
				if string(full) != string(wantFull) || (full == nil) != (wantFull == nil) || ask != wantAsk || !reflect.DeepEqual(list, wantList) ||
					!reflect.DeepEqual(raws, wantRaws) || !reflect.DeepEqual(delta, wantDelta) {
					t.Fatalf("%s\ngives %s %+v %+v %t\nwant  %s %+v %+v %t", params, full, list, delta, ask, wantFull, wantList, wantDelta, wantAsk)
				}
				if full != nil {
					taken(list, wantList, raws, true)
				}
			}
			if got.known != want.known || got.patches != want.patches || got.asked != want.asked || !slices.Equal(got.ids, want.ids) ||
				!slices.Equal(got.raws, want.raws) || !slices.EqualFunc(got.sessions, want.sessions, func(a, b proto.Session) bool { return reflect.DeepEqual(a, b) }) {
				t.Fatalf("base %+v\nwant %+v", &got, &want)
			}
			for _, s := range got.sessions[len(got.sessions):cap(got.sessions)] {
				if !reflect.ValueOf(s).IsZero() {
					t.Fatalf("%s is not listed any more, and still held", s.SessionID)
				}
			}
		}
	}
}

// A machine's lists and patches apply on its session lane while its connection ends (detach marks the kept rows in
// place), the routes read them, and the read loop asks whether the node can send its list again: the base stays what
// the node wrote.
func TestSessionPatchesWhileTheKeptListChanges(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box", Name: "box"})
	m.info.Capabilities = []string{nodeproto.SessionListPatch}
	const rounds = 150
	want := make([]proto.Session, 8)
	for i := range want {
		want[i] = proto.Session{SessionID: fmt.Sprint("s", i), Title: "first", Status: proto.StatusIdle}
	}
	whole := func() {
		params, err := json.Marshal(map[string]any{"sessions": want})
		if err != nil {
			t.Fatal(err)
		}
		m.onEvent("sessions.changed", params)
	}
	whole()
	var wg sync.WaitGroup
	wg.Go(func() {
		for range rounds {
			m.detach(errors.New("connection lost"), false)
		}
	})
	var done atomic.Bool
	wg.Go(func() {
		for !done.Load() {
			m.sessionsWhere(func(s *proto.Session) bool { return s.Status == proto.StatusUnknown })
			m.canResyncSessionList(nil)
		}
	})
	base := 0
	for i := range rounds {
		if i%5 == 4 {
			whole()
			base = 0
		}
		s := want[0]
		s.Title = fmt.Sprint("title ", i)
		if i%3 == 0 { // it ends, and another starts
			s = proto.Session{SessionID: fmt.Sprint("new", i), Title: "new", Status: proto.StatusIdle}
		}
		want = append(slices.Clone(want[1:]), s)
		order := make([]string, len(want))
		for j := range want {
			order[j] = want[j].SessionID
		}
		params, err := json.Marshal(map[string]any{"base": base, "order": order, "rows": map[string]json.RawMessage{s.SessionID: json.RawMessage(listedRow(t, s))}})
		if err != nil {
			t.Fatal(err)
		}
		m.onEvent(nodeproto.EventSessionsPatch, params)
		base++
	}
	done.Store(true)
	wg.Wait()
	_, list, _, _, _ := m.listBase.apply(json.RawMessage(fmt.Sprintf(`{"base":%d}`, base)))
	if !slices.EqualFunc(list, want, func(a, b proto.Session) bool { return listedRow(t, a) == listedRow(t, b) }) {
		t.Fatalf("base = %+v\nwant   %+v", list, want)
	}
}

// ---- benchmarks ----

// usageBenchWindow is a node's whole window of n buckets, three models a minute, each of one of 40 sessions.
func usageBenchWindow(b *testing.B, n int) json.RawMessage {
	buckets := make([]proto.UsageReportBucket, n)
	for i := range buckets {
		buckets[i] = usageBenchBucket(i, stateCopyNow.Unix()/60*60-int64(i/3)*60, 0)
	}
	return usageReport(b, `,"full":true`, buckets...)
}

func usageBenchBucket(i int, minute, more int64) proto.UsageReportBucket {
	c := proto.UsageCounts{Input: 100 + more, CacheWrite: 2000, CacheRead: 90000, Output: 700 + more, Requests: 3}
	return proto.UsageReportBucket{Sessions: map[string]proto.UsageCounts{fmt.Sprintf("session-%04d", i%40): c},
		UsageBucket: proto.UsageBucket{Minute: minute, Model: fmt.Sprint("model-", i%3), Launcher: "claude", Agent: "claude", Dir: "~/code/app",
			Input: c.Input, CacheWrite: c.CacheWrite, CacheRead: c.CacheRead, Output: c.Output, Requests: c.Requests}}
}

// The window is 26 hours, 1,560 minutes, with a bucket for each minute's model, agent and directory: 300 is a few hours
// of work, 1,500 a day of it, 4,500 a computer whose Agents run three models around the clock.
var usageBenchSizes = []int{300, 1500, 4500}

// A working node's report each 10 s: the current minute's three buckets.
func BenchmarkUsageReportOfOneMinute(b *testing.B) {
	for _, n := range usageBenchSizes {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var book usageBook
			book.apply("box", usageBenchWindow(b, n), stateCopyNow)
			var reports [2]json.RawMessage
			for v := range reports {
				var buckets []proto.UsageReportBucket
				for i := range 3 {
					buckets = append(buckets, usageBenchBucket(i, stateCopyNow.Unix()/60*60, int64(v+1)))
				}
				reports[v] = usageReport(b, "", buckets...)
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				book.applyWithSessionDeltas("box", reports[i%2], stateCopyNow)
				i++
			}
		})
	}
}

// Runtime usage as it is flushed: one bucket added to the current minute's.
func BenchmarkUsageAdditiveReport(b *testing.B) {
	for _, n := range usageBenchSizes {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var book usageBook
			book.apply("box", usageBenchWindow(b, n), stateCopyNow)
			params := usageReport(b, `,"add":true`, usageBenchBucket(0, stateCopyNow.Unix()/60*60, 0))
			b.ReportAllocs()
			for b.Loop() {
				book.applyWithSessionDeltas("box", params, stateCopyNow)
			}
		})
	}
}

// A reconnected node's whole window: over the one kept, and to a manager that keeps none yet.
func BenchmarkUsageWholeWindow(b *testing.B) {
	for _, n := range usageBenchSizes {
		params := usageBenchWindow(b, n)
		b.Run(fmt.Sprint("again/", n), func(b *testing.B) {
			var book usageBook
			book.apply("box", params, stateCopyNow)
			b.ReportAllocs()
			for b.Loop() {
				book.applyWithSessionDeltas("box", params, stateCopyNow)
			}
		})
		b.Run(fmt.Sprint("first/", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var book usageBook
				book.applyWithSessionDeltas("box", params, stateCopyNow)
			}
		})
	}
}

// One changed row, from the patch to the forwarded list. A busy machine lists 150 sessions of about 1 KB
// (proto/session_list.go).
func BenchmarkSessionsPatchOfOneRow(b *testing.B) {
	for _, n := range []int{50, 150, 450} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			d := New(Options{Hub: &fakeHost{}, Store: newMemStore(), Logf: func(string, ...any) {}})
			d.opts.OnEvent = func(string, string, json.RawMessage) bool { return true }
			m := newMachine(d, MachineConfig{ID: "box", Name: "box"})
			list := make([]proto.Session, n)
			for i := range list {
				list[i] = proto.Session{SessionID: fmt.Sprintf("s%03d", i), Title: "Run the tests", Cwd: "/home/me/code/app", Status: proto.StatusIdle,
					Agent: "claude", Model: "model-1", UpdatedAt: stateCopyNow, LastText: strings.Repeat("x", 600)}
			}
			whole, err := json.Marshal(map[string]any{"sessions": list})
			if err != nil {
				b.Fatal(err)
			}
			m.onEvent("sessions.changed", whole)
			rows := [2]string{listedRow(b, list[n/2])}
			list[n/2].Status = proto.StatusWorking
			rows[1] = listedRow(b, list[n/2])
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				m.onEvent(nodeproto.EventSessionsPatch, fmt.Appendf(nil, `{"base":%d,"rows":{%q:%s}}`, i, list[n/2].SessionID, rows[(i+1)%2]))
				i++
			}
			if m.listBase.patches != i {
				b.Fatalf("%d of %d patches applied", m.listBase.patches, i)
			}
		})
	}
}
