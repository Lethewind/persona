package transcript

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// spliceRun plays one random session over a File that keeps the record it last wrote, or (whole) one made to forget it
// before every step, which is how every record was written before: read back, merged and encoded whole. It returns the
// record on disk and the File's index after each step.
func spliceRun(t *testing.T, seed int64, path string, whole bool) (steps []string, records, indexes [][]byte, spliced int) {
	t.Helper()
	defer diskindex.ConfigureRoot(filepath.Join(t.TempDir(), "index"), 64<<20)()
	scanCache.mu.Lock()
	scanCache.entries = nil
	scanCache.mu.Unlock()
	store := diskStore()
	if store == nil {
		t.Fatal("no store")
	}
	rng := rand.New(rand.NewSource(seed))
	n, uuids := 0, []string{}
	line := func(kind int) string {
		n++
		id := fmt.Sprintf("%02x-%d", rng.Intn(256), n) // keys land anywhere in the record
		parent := "null"
		if len(uuids) > 0 {
			at := len(uuids) - 1
			if rng.Intn(9) == 0 { // gone back over: an earlier branch is hidden
				at = rng.Intn(len(uuids))
			}
			parent = `"` + uuids[at] + `"`
		}
		if rng.Intn(25) == 0 && len(uuids) > 0 { // a record written twice
			id = uuids[rng.Intn(len(uuids))]
		}
		uuids = append(uuids, id)
		head := fmt.Sprintf(`{"parentUuid":%s,"uuid":%q,"timestamp":"2026-11-05T01:00:%02dZ",`, parent, id, n%60)
		switch kind {
		case 0:
			return head + fmt.Sprintf(`"type":"user","message":{"role":"user","content":"prompt %d"}}`, n)
		case 1:
			return head + fmt.Sprintf(`"type":"assistant","message":{"id":"m%d","role":"assistant","content":[{"type":"text","text":"one %d"},{"type":"text","text":"two"},{"type":"tool_use","id":"t%d","name":"Bash","input":{"command":"ls"}}]}}`, n, n, n)
		case 2: // cut on pages: its item gets a blob
			return head + fmt.Sprintf(`"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":%q}]}}`, n, strings.Repeat(fmt.Sprintf("output %d\n", n), 1500))
		case 3:
			return head + `"type":"system","subtype":"turn_duration","durationMs":5}`
		case 4:
			return `{"type":"ai-title","aiTitle":"a line without an item"}`
		case 5:
			return "{not json \xff\xfe"
		}
		return head + fmt.Sprintf(`"type":"assistant","message":{"id":"m%d","role":"assistant","content":[{"type":"text","text":"bad \xff bytes %d"}]}}`, n, n) + "\r"
	}
	write := func(s string, flag int) {
		fh, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fh.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := fh.Close(); err != nil {
			t.Fatal(err)
		}
	}
	some := func(most int) string {
		var sb strings.Builder
		for range 1 + rng.Intn(most) {
			sb.WriteString(line(rng.Intn(7)) + "\n")
		}
		return sb.String()
	}
	write(some(40), os.O_TRUNC)
	f := NewFile(path)
	for step := range 70 {
		if whole && f.idx != nil {
			f.idx.forgetSaved()
		}
		what := "append"
		switch rng.Intn(14) {
		case 0:
			what = "partial line, then its end"
			l := line(1)
			write(l[:len(l)/2], os.O_APPEND)
			if _, err := f.Refresh(); err != nil {
				t.Fatal(err)
			}
			if whole && f.idx != nil {
				f.idx.forgetSaved()
			}
			write(l[len(l)/2:]+"\n", os.O_APPEND)
		case 1:
			what = "record deleted"
			store.DeleteRecord("items", path)
			write(some(3), os.O_APPEND)
		case 2:
			what = "record changed by another reader"
			if payload, meta, ok := store.GetRecord("items", path); ok {
				other, ok := decodeItemIndex(payload)
				if !ok {
					t.Fatal("record does not decode")
				}
				seq := 1 + rng.Intn(f.lines) // among the lines this File holds, or before them
				other.locs[fmt.Sprintf("other-%d#0", step)] = itemLocation{seq: seq, off: 0, n: 5}
				other.stems[fmt.Sprintf("other-%d", step)] = itemStem{seq: seq, off: 0, n: 5}
				if err := store.PutRecord("items", path, meta, encodeItemIndex(other)); err != nil {
					t.Fatal(err)
				}
			}
			write(some(3), os.O_APPEND)
		case 3:
			what = "another File reads the appended lines first"
			write(some(4), os.O_APPEND)
			g := NewFile(path)
			if _, err := g.Refresh(); err != nil {
				t.Fatal(err)
			}
		case 4:
			what = "older page"
			f.Page(f.base+1, 5)
			write(some(2), os.O_APPEND)
		case 5:
			what = "rewritten"
			uuids = uuids[:0]
			write(some(30), os.O_TRUNC)
		case 6:
			what = "corrupt record"
			for _, p := range recordFiles(t, store.Dir(), "items") {
				if err := os.WriteFile(p, []byte("nothing"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(some(3), os.O_APPEND)
		default:
			write(some(3), os.O_APPEND)
		}
		kept := f.idx != nil && f.idx.saved != nil
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		if kept && f.idx != nil && f.idx.saved != nil {
			spliced++
		}
		payload, _, _ := store.GetRecord("items", path)
		if f.idx != nil {
			if f.idx.saved != nil && !bytes.Equal(f.idx.record(), encodeItemIndex(f.idx)) {
				t.Fatalf("seed %d step %d (%s): the kept record is not the index", seed, step, what)
			}
			indexes = append(indexes, encodeItemIndex(f.idx))
		} else {
			indexes = append(indexes, nil)
		}
		steps, records = append(steps, what), append(records, payload)
	}
	return steps, records, indexes, spliced
}

// A record made by putting the new entries into the one last written is the record of the whole index, through
// branches gone back over, records written twice, cut items, lines without items, other readers of the same file and
// records lost, changed or corrupted on disk.
func TestItemIndexSpliceMatchesWholeRecord(t *testing.T) {
	windowWas := windowBytes
	defer func() { windowBytes = windowWas }()
	total := 0
	for seed := range int64(12) {
		windowBytes = windowWas
		if seed%2 == 1 {
			windowBytes = 6 << 10 // opened by its end, with older lines not parsed
		}
		path := filepath.Join(t.TempDir(), "session.jsonl")
		_, want, wantIndex, _ := spliceRun(t, seed, path, true)
		steps, got, gotIndex, spliced := spliceRun(t, seed, path, false)
		total += spliced
		for i := range want {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("seed %d step %d (%s): record of %d bytes, want the %d bytes of the whole path", seed, i, steps[i], len(got[i]), len(want[i]))
			}
			if !bytes.Equal(gotIndex[i], wantIndex[i]) {
				t.Fatalf("seed %d step %d (%s): the File's index is not the whole path's", seed, i, steps[i])
			}
		}
	}
	if total < 100 {
		t.Fatalf("only %d steps kept their record: the test does not reach the splice", total)
	}
}

// The record kept goes when the index changes in another way than a line adding its keys: a cold scan brings the older
// lines, lines another reader had paged back are given up again, and a line is written again without its first item.
func TestItemIndexSpliceForgets(t *testing.T) {
	windowWas := windowBytes
	windowBytes = 32 << 10
	defer func() { windowBytes = windowWas }()
	open := func(t *testing.T) (f *File, add func(uuid, content string)) {
		t.Helper()
		isolateLongSession(t)
		path, last := longSession(t, 256<<10)
		f = NewFile(path)
		return f, func(uuid, content string) {
			t.Helper()
			fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer fh.Close()
			if _, err := fmt.Fprintf(fh, `{"parentUuid":%q,"type":"assistant","uuid":%q,"message":{"id":"m","role":"assistant","content":[%s]}}`+"\n", last, uuid, content); err != nil {
				t.Fatal(err)
			}
		}
	}
	refresh := func(t *testing.T, f *File) {
		t.Helper()
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		if payload, _, _ := diskStore().GetRecord("items", f.Path); f.idx.saved == nil || !bytes.Equal(payload, encodeItemIndex(f.idx)) {
			t.Fatal("the record on disk is not the File's index")
		}
	}
	const text = `{"type":"text","text":"step"}`
	t.Run("cold scan", func(t *testing.T) {
		f, _ := open(t)
		refresh(t, f)
		stems := len(f.idx.stems)
		if _, err := f.CompactUserInputs(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
		if len(f.idx.stems) == stems {
			t.Fatal("the scan brought no line")
		}
		if f.idx.saved != nil {
			t.Fatal("the record without the scan's lines was kept")
		}
	})
	t.Run("another reader's older lines", func(t *testing.T) {
		f, add := open(t)
		refresh(t, f)
		g := NewFile(f.Path)
		refresh(t, g)
		g.Page(g.base+1, 5)
		add("one", text)
		refresh(t, g)
		refresh(t, f)
		older := func() (n int) {
			for _, loc := range f.idx.locs {
				if loc.seq <= f.base {
					n++
				}
			}
			return n
		}
		if older() == 0 {
			t.Fatal("the other reader's older lines are not in the index")
		}
		add("two", text)
		refresh(t, f)
		if n := older(); n != 0 {
			t.Fatalf("%d older lines stayed", n)
		}
	})
	t.Run("an older line's blob", func(t *testing.T) {
		f, add := open(t)
		refresh(t, f)
		if _, err := f.CompactUserInputs(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
		add("one", text)
		refresh(t, f)
		f.Page(f.base+1, 5)
		refresh(t, f)
	})
	t.Run("added to, not written whole", func(t *testing.T) {
		f, add := open(t)
		refresh(t, f)
		id := f.items[len(f.items)-1].ID
		payload, meta, _ := diskStore().GetRecord("items", f.Path)
		payload = bytes.Replace(payload, []byte(id), []byte(strings.Replace(id, "#", "_", 1)), 1)
		if err := diskStore().PutRecord("items", f.Path, meta, payload); err != nil {
			t.Fatal(err)
		}
		f.idx.saved = payload
		add("one", text)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := diskStore().GetRecord("items", f.Path); bytes.Contains(got, []byte(id)) || !bytes.Contains(got, []byte("one#0")) {
			t.Fatal("the record was encoded whole")
		}
	})
	t.Run("a write that failed", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("a read-only directory still takes files here")
		}
		f, add := open(t)
		refresh(t, f)
		dir := filepath.Join(diskStore().Dir(), "records", "items")
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		add("one", text)
		_, err := f.Refresh()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if payload, _, _ := diskStore().GetRecord("items", f.Path); err != nil || bytes.Contains(payload, []byte("one#0")) {
			t.Fatal("the record was written", err)
		}
		add("two", text)
		refresh(t, f)
	})
	t.Run("a line written again", func(t *testing.T) {
		f, add := open(t)
		add("again", text)
		refresh(t, f)
		loc, stem := f.idx.locs["again#0"], f.idx.stems["again"]
		add("again", `{"type":"text","text":""},`+text)
		refresh(t, f)
		if f.idx.locs["again#0"] != loc || f.idx.stems["again"] == stem {
			t.Fatal("the line's first item was not left out")
		}
	})
}

// addEntries puts keys before, between and after the entries there, into empty lists, and next to keys they are a
// prefix of; the entries' flags and blobs are carried as they are.
func TestItemIndexSpliceOrder(t *testing.T) {
	digest := bytes.Repeat([]byte{7}, 32)
	blob, err := diskindex.NewBlobRef(digest, 48, 9)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"", "\x00", "a", "a#0", "a#1", "a#10", "b", "\xff", "\xff\xff", "é#0", "z"}
	rng := rand.New(rand.NewSource(1))
	for range 400 {
		idx := &itemIndex{locs: map[string]itemLocation{}, stems: map[string]itemStem{}}
		add := func(odds int) {
			for _, k := range keys {
				if rng.Intn(odds) == 0 {
					loc := itemLocation{seq: rng.Intn(9), off: rng.Int63(), n: rng.Intn(99), withdrawn: rng.Intn(2) == 0}
					if rng.Intn(2) == 0 {
						loc.blob, loc.hasBlob = blob, true
					}
					if _, ok := idx.locs[k]; !ok {
						idx.locs[k], idx.newLocs = loc, append(idx.newLocs, k)
					}
				}
				if rng.Intn(odds) == 0 {
					if _, ok := idx.stems[k]; !ok {
						idx.stems[k], idx.newStems = itemStem{seq: rng.Intn(9), off: rng.Int63(), n: rng.Intn(99)}, append(idx.newStems, k)
					}
				}
			}
		}
		add(1 + rng.Intn(4))
		idx.saved, idx.newLocs, idx.newStems = encodeItemIndex(idx), nil, nil
		before := bytes.Clone(idx.saved)
		add(1 + rng.Intn(3))
		if got, want := idx.record(), encodeItemIndex(idx); !bytes.Equal(got, want) {
			t.Fatalf("record\n%x\nwant\n%x", got, want)
		}
		if !bytes.Equal(idx.saved, before) {
			t.Fatal("the record kept was written into")
		}
	}
}
