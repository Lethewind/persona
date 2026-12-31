package rolepipeline

import (
	"fmt"
	"math/rand"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var timeType = reflect.TypeFor[time.Time]()

// docFiller sets every field of a pipeline document by reflection, so a field added later is covered without a change
// here. With full set nothing is left nil, empty or zero.
type docFiller struct {
	t    *testing.T
	r    *rand.Rand
	full bool
}

func (f docFiller) doc() *assistantwire.RolePipeline {
	p := new(assistantwire.RolePipeline)
	f.fill(reflect.ValueOf(p).Elem(), "RolePipeline")
	return p
}

func (f docFiller) fill(v reflect.Value, path string) {
	f.t.Helper()
	if v.Type() == timeType {
		v.Set(reflect.ValueOf(f.time()))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			f.fill(v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Pointer:
		if f.full || f.r.Intn(2) == 0 {
			v.Set(reflect.New(v.Type().Elem()))
			f.fill(v.Elem(), path)
		}
	case reflect.Slice:
		if n := f.size(); n >= 0 {
			v.Set(reflect.MakeSlice(v.Type(), n, n))
			for i := range n {
				f.fill(v.Index(i), path+"[]")
			}
		}
	case reflect.Map:
		if n := f.size(); n >= 0 {
			v.Set(reflect.MakeMap(v.Type()))
			for range n {
				key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
				f.fill(key, path+"{key}")
				f.fill(elem, path+"{}")
				v.SetMapIndex(key, elem)
			}
		}
	case reflect.String:
		texts := []string{"plain", "ready", "agent_not_readonly", "a value nobody knows", "bad \xff\xfe text", "<b>&\u2028\"\\\n", ""}
		if f.full {
			texts = texts[:len(texts)-1]
		}
		v.SetString(texts[f.r.Intn(len(texts))])
	case reflect.Bool:
		v.SetBool(f.full || f.r.Intn(2) == 0)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(f.r.Intn(4)))
		if f.full {
			v.SetInt(int64(f.r.Intn(1e6) + 1))
		}
	default:
		f.t.Fatalf("%s is a %s: teach docFiller and refs about it, and copyCached if it holds a reference", path, v.Kind())
	}
}

// size is a slice or map length; -1 leaves it nil.
func (f docFiller) size() int {
	if f.full {
		return 2
	}
	return f.r.Intn(5) - 1
}

func (f docFiller) time() time.Time {
	at := time.Date(2026, 3, 4, 5, 6, 7, f.r.Intn(1e9), time.UTC)
	times := []time.Time{
		at, at.In(time.Local), at.In(time.FixedZone("east", 5*3600+1800)), at.In(time.FixedZone("odd", -3600-17)),
		at.In(time.FixedZone("zero", 0)), time.Now(), {}, time.Time{}.In(time.FixedZone("east", 3600)),
	}
	if f.full {
		times = times[:len(times)-2]
	}
	return times[f.r.Intn(len(times))]
}

// refs maps the address of everything v can be changed through to its path. A time's *Location is left out: it is
// never written.
func refs(v reflect.Value, path string, out map[uintptr]string) map[uintptr]string {
	if v.Type() == timeType {
		return out
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			refs(v.Field(i), path+"."+v.Type().Field(i).Name, out)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			out[v.Pointer()] = path
			refs(v.Elem(), path, out)
		}
	case reflect.Slice:
		if v.Cap() > 0 {
			out[v.Pointer()] = path
		}
		for i := range v.Len() {
			refs(v.Index(i), path+"[]", out)
		}
	case reflect.Map:
		if !v.IsNil() {
			out[v.Pointer()] = path
		}
		for it := v.MapRange(); it.Next(); {
			refs(it.Value(), path+"{}", out)
		}
	}
	return out
}

func sharedRefs(a, b *assistantwire.RolePipeline) []string {
	var shared []string
	of := refs(reflect.ValueOf(a), "p", map[uintptr]string{})
	for ptr, path := range refs(reflect.ValueOf(b), "p", map[uintptr]string{}) {
		if _, ok := of[ptr]; ok {
			shared = append(shared, path)
		}
	}
	return shared
}

// scribble overwrites everything reachable from v, as a caller that edits its copy might.
func scribble(v reflect.Value) {
	if v.Type() == timeType {
		v.SetZero()
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			scribble(v.Field(i))
		}
	case reflect.Pointer:
		if !v.IsNil() {
			scribble(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			scribble(v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			v.SetMapIndex(key, reflect.Zero(v.Type().Elem()))
		}
	case reflect.String:
		v.SetString("scribbled")
	default:
		v.SetZero()
	}
}

// A document that went through Clone once does not change on a second trip, and copyCached gives that same document
// without sharing anything a caller could write through.
func TestCopyCachedIsClone(t *testing.T) {
	if copyCached(nil) != nil {
		t.Fatal("the copy of no document is a document")
	}
	for _, full := range []bool{true, false} {
		t.Run(fmt.Sprintf("full=%v", full), func(t *testing.T) {
			for seed := range int64(100) {
				stored := Clone(docFiller{t, rand.New(rand.NewSource(seed)), full}.doc())
				if stored == nil {
					t.Fatalf("seed %d: Clone failed", seed)
				}
				want, got := Clone(stored), copyCached(stored)
				if !reflect.DeepEqual(want, stored) {
					t.Fatalf("seed %d: a stored document changes in JSON\nstored %+v\nagain  %+v", seed, stored, want)
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatalf("seed %d: copyCached differs from Clone\nwant %+v\ngot  %+v", seed, want, got)
				}
				if shared := sharedRefs(stored, got); len(shared) > 0 {
					t.Fatalf("seed %d: copyCached shares %v with its source", seed, shared)
				}
				scribble(reflect.ValueOf(got))
				if !reflect.DeepEqual(want, stored) {
					t.Fatalf("seed %d: editing the copy changed its source", seed)
				}
			}
		})
	}
}

// cloneBook is the Book's cache as it was when every read went through Clone.
type cloneBook map[string]*assistantwire.RolePipeline

func (b cloneBook) cached(id string) *assistantwire.RolePipeline {
	if p := b[id]; p != nil {
		return Clone(p)
	}
	return nil
}

func (b cloneBook) cachedMany(ids []string) (map[string]*assistantwire.RolePipeline, []string) {
	loaded, seen := make(map[string]*assistantwire.RolePipeline, len(ids)), map[string]bool{}
	var missing []string
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if p := b[id]; p != nil {
			loaded[id] = Clone(p)
		} else {
			missing = append(missing, id)
		}
	}
	return loaded, missing
}

func (b cloneBook) outstanding() map[string]*assistantwire.RolePipeline {
	var out map[string]*assistantwire.RolePipeline
	for id, p := range b {
		if p != nil && (p.Delivery != nil || needsStageHandoff(p) || NeedsReceiptWatch(p) || automaticNudgeNeedsProbe(p) || hasPendingRecovery(p) || PendingParallelStarts(p) || mayHandOver(p)) {
			if out == nil {
				out = map[string]*assistantwire.RolePipeline{}
			}
			out[id] = Clone(p)
		}
	}
	return out
}

func (b cloneBook) setCached(id string, p *assistantwire.RolePipeline) {
	cur := b[id]
	if cur == nil || p.CreatedAt.After(cur.CreatedAt) || p.CreatedAt.Equal(cur.CreatedAt) && p.Revision > cur.Revision {
		b[id] = Clone(p)
	}
}

func (b cloneBook) saveCached(p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	saved, err := CleanupCached(b[string(p.TodoID)], p, expected)
	if err == nil {
		b[string(p.TodoID)] = Clone(p)
	}
	return saved, err
}

// After any sequence of writes the Book answers what it answered when it cloned on every read, whatever its callers
// did to earlier answers.
func TestBookReadsMatchCloneBook(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	outstandingSeen, quietSeen := 0, 0
	for seed := range int64(12) {
		r := rand.New(rand.NewSource(seed))
		book, ref := &Book{}, cloneBook{}
		for step := range 40 {
			at := fmt.Sprintf("seed %d step %d", seed, step)
			id := ids[r.Intn(len(ids))]
			p := docFiller{t, r, false}.doc()
			if r.Intn(2) == 0 { // a plain settled document, so that not every one is outstanding
				p = benchPipeline(t, r.Intn(2) == 0)
				p.State = assistantwire.RolePipelineStateCompleted
			}
			p.TodoID = assistantwire.RolePipelineTodoID(id)
			p.CreatedAt = benchTime.Add(time.Duration(r.Intn(2)) * time.Hour)
			p.Revision = int64(r.Intn(3))
			p.Current = min(p.Current, max(len(p.Stages)-1, 0))
			switch r.Intn(5) {
			case 0, 1:
				book.SetCached(id, p)
				ref.setCached(id, p)
			case 2:
				book.PutCachedIfAbsent(id, p)
				if ref[id] == nil {
					ref[id] = Clone(p)
				}
			case 3:
				expected, q := int64(r.Intn(3)), *p
				got, gotErr := book.SaveCached(p, expected)
				want, wantErr := ref.saveCached(&q, expected)
				if gotErr != wantErr || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: SaveCached = %+v, %v, want %+v, %v", at, got, gotErr, want, wantErr)
				}
				scribble(reflect.ValueOf(got)) // the caller's, not the cache's
			case 4:
				book.DropCached(id)
				delete(ref, id)
			}

			one, many := book.Cached(id), []string{"nobody", "c", id, "a", "nobody", id, "e"}[r.Intn(7):]
			if want := ref.cached(id); !reflect.DeepEqual(one, want) {
				t.Fatalf("%s: Cached(%s) = %+v, want %+v", at, id, one, want)
			}
			loaded, missing := book.CachedMany(many)
			wantLoaded, wantMissing := ref.cachedMany(many)
			if !reflect.DeepEqual(loaded, wantLoaded) || !reflect.DeepEqual(missing, wantMissing) {
				t.Fatalf("%s: CachedMany(%v) = %+v, %v, want %+v, %v", at, many, loaded, missing, wantLoaded, wantMissing)
			}
			open, wantOpen := book.Outstanding(), ref.outstanding()
			if !reflect.DeepEqual(open, wantOpen) {
				t.Fatalf("%s: Outstanding = %+v, want %+v", at, open, wantOpen)
			}
			outstandingSeen, quietSeen = outstandingSeen+len(open), quietSeen+len(ref)-len(open)

			// The exported Outstanding also takes documents that never went through Clone, and normalizes them.
			raw := cloneBook{id: p}
			if got, want := Outstanding(raw), raw.outstanding(); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: Outstanding of a raw document = %+v, want %+v", at, got, want)
			}

			scribble(reflect.ValueOf(one))
			for _, answers := range []map[string]*assistantwire.RolePipeline{loaded, open} {
				for _, p := range answers {
					scribble(reflect.ValueOf(p))
				}
			}
		}
	}
	if outstandingSeen == 0 || quietSeen == 0 {
		t.Fatalf("the documents do not cover both sides of Outstanding: %d outstanding, %d not", outstandingSeen, quietSeen)
	}
}

// A cold document reads as Clone gives it, whatever its loader and earlier readers did to theirs.
func TestBookColdReadsMatchClone(t *testing.T) {
	for seed := range int64(20) {
		p := docFiller{t, rand.New(rand.NewSource(seed)), true}.doc()
		book, want := &Book{}, Clone(p)
		book.SetColdCached(0, "cold", p)
		scribble(reflect.ValueOf(p))
		for range 2 {
			loaded, missing := book.CachedMany([]string{"cold"})
			if len(missing) != 0 || !reflect.DeepEqual(loaded["cold"], want) {
				t.Fatalf("seed %d: CachedMany = %+v, %v, want %+v", seed, loaded["cold"], missing, want)
			}
			scribble(reflect.ValueOf(loaded["cold"]))
		}
	}
}

// Readers own what they get: each edits its copies while others read and a writer replaces the documents. Every copy is
// one whole revision, and under -race a reference shared with the cache is a reported race.
func TestBookReadersOwnTheirCopies(t *testing.T) {
	const revisions = 40
	ids := []string{"a", "b", "c"}
	docAt := func(id string, rev int64) *assistantwire.RolePipeline {
		p := docFiller{t, rand.New(rand.NewSource(1)), true}.doc()
		mark := id + strconv.FormatInt(rev, 10)
		p.TodoID, p.Title, p.Revision, p.CreatedAt = assistantwire.RolePipelineTodoID(id), mark, rev, benchTime
		p.Current = 0
		p.Delivery.StartFrom.Cwd = mark
		p.Stages[1].VerifySeats[1].Findings[1] = mark
		p.Reworks[1].Checks[1].Artifacts[1].Label = mark
		p.RecoveryOps[1].RetiredSeats[1].Findings[1] = mark
		p.HotSwapReceipts = map[string]string{"key": mark}
		return p
	}
	book := &Book{}
	docs := map[string][]*assistantwire.RolePipeline{}
	for _, id := range ids {
		for rev := range int64(revisions) {
			docs[id] = append(docs[id], docAt(id, rev+1))
		}
		book.SetCached(id, docs[id][0])
	}
	check := func(id string, p *assistantwire.RolePipeline) {
		if p == nil {
			t.Errorf("%s is missing", id)
			return
		}
		mark := id + strconv.FormatInt(p.Revision, 10)
		for _, got := range []string{p.Title, p.Delivery.StartFrom.Cwd, p.Stages[1].VerifySeats[1].Findings[1],
			p.Reworks[1].Checks[1].Artifacts[1].Label, p.RecoveryOps[1].RetiredSeats[1].Findings[1], p.HotSwapReceipts["key"]} {
			if got != mark {
				t.Errorf("%s: a copy of revision %s holds %q", id, mark, got)
			}
		}
		scribble(reflect.ValueOf(p))
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for rev := 1; rev < revisions; rev++ {
			for _, id := range ids {
				book.SetCached(id, docs[id][rev])
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			for i := range revisions {
				id := ids[i%len(ids)]
				check(id, book.Cached(id))
				loaded, _ := book.CachedMany(ids)
				open := book.Outstanding()
				for _, id := range ids {
					check(id, loaded[id])
					check(id, open[id])
				}
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if got, want := book.Cached(id), Clone(docs[id][revisions-1]); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after the readers' edits = %+v, want %+v", id, got, want)
		}
	}
}
