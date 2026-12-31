package transcript

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// The cold prefix scans: the user input index (navigation.go) and the turn highlights (timeline_highlights.go) of a
// big file opened cold need lines 1..base, which the page cache has not parsed. A scan decodes every one of them: on a
// transcript of a few GB that takes minutes, longer than a hub call waits (#28382). Run under File.mu and with the
// request's context, it held every other read of the session (pages, catch-up, watch, info) for as long as the
// request lived, and a request the hub gave up on threw away what it had read, so the next one started over from
// line 1 and the scan never finished.
//
// So a scan runs outside File.mu, on its own goroutine, and once started it reads to the end of the prefix whether or
// not anyone still waits: a request waits for it only until its own context ends and leaves it running, and the next
// request finds it further on or done. It reads only what it captured when it started (the file's path, inode,
// generation and window, and a copy of what the File's branch tree keeps across a rebuild) and keeps what it builds to
// itself, the cold lines' branch tree included: building that tree is most of the work on a big file. The File takes
// the result under File.mu, briefly, adding the lines it parsed itself to the tree, and only while the file is still
// the version scanned, its parsed window has not moved and its tree keeps what it kept: otherwise the scan starts again.
// A File read again from the start (rewritten, replaced, rewound) or parsed to its first line stops and drops its
// scans.

// The projection a cold prefix scan builds: the user inputs, or the turn highlights (a scan's highlights).
const (
	coldScanInputs     = false
	coldScanHighlights = true
)

// coldScanChunk is how many lines a scan reads between looks at whether it was stopped.
const coldScanChunk = 512

// errColdScanStopped: the File dropped the scan before it finished (the file it read is not the File's any more).
var errColdScanStopped = errors.New("transcript: cold scan stopped")

// errColdScanChanged: the file under the path is not the one the scan started on.
var errColdScanChanged = errors.New("transcript changed during navigation read")

// coldScanLineHook, when set (tests), is called for every line a cold prefix scan visits.
var coldScanLineHook atomic.Pointer[func(highlights bool, seq int)]

func coldScanLine(highlights bool, seq int) {
	if h := coldScanLineHook.Load(); h != nil {
		(*h)(highlights, seq)
	}
}

// coldScan is one scan of lines 1..end of a version of a File's transcript.
type coldScan struct {
	highlights bool
	// The version scanned: the File installs the result only while these are still its own.
	path string
	ino  uint64
	gen  int
	win  *window
	end  int
	// withTree: the scan builds the branch tree of the lines it reads, to install the File's tree (the other
	// projection had not installed it when this one started). kept is what the File's tree kept across a rebuild then.
	withTree  bool
	kept      branchTree
	hotRecs   []treeRec       // hot-window tree recs captured at scan start for full-file items filtering
	hotSize   int64           // f.offset at scan start; items persistence requires exact match on Claude files
	ephemeral bool            // f.tree had ephemeral manual/told state at scan start; skip shared items write
	hidden    map[string]bool // full-file f.tree.hidden snapshot when !withTree
	withdrawn map[string]bool // full-file f.tree.withdrawn snapshot when !withTree

	stop atomic.Bool   // set by the File that dropped the scan
	done chan struct{} // closed when the scan ends: read through, stopped or failed

	codex, sidechain bool

	// Built by the scan's goroutine only; read by the File only after done is closed.
	meta   Meta
	tree   *branchTree // the cold lines' branches, from kept (withTree)
	inputs []inputGroup
	events []highlightEvent
	dir    map[string]itemStem
	locs   map[string]itemLocation
	err    error
}

// coldScanSlot is where the File keeps its scan of the projection (highlights or inputs). Callers hold f.mu.
func (f *File) coldScanSlot(highlights bool) **coldScan {
	if highlights {
		return &f.highlightScan
	}
	return &f.inputScan
}

// coldStructureInstalled says the projection is installed. Callers hold f.mu.
func (f *File) coldStructureInstalled(highlights bool) bool {
	if highlights {
		return f.coldHighlights != nil
	}
	return f.coldInputs != nil
}

// coldTreeInstalled says the other projection already installed the cold lines' branch records in the File's tree.
// Callers hold f.mu.
func (f *File) coldTreeInstalled(highlights bool) bool {
	if highlights {
		return f.coldInputs != nil
	}
	return f.coldHighlights != nil
}

// ensureColdStructure installs the projection for lines 1..f.base, starting the scan or joining the one
// under way. f.mu is released while it waits for the scan and held again when it returns. It returns ctx's error when
// ctx ends first: the scan goes on. Callers hold f.mu.
func (f *File) ensureColdStructure(ctx context.Context, highlights bool) error {
	for {
		if err := ctx.Err(); err != nil || f.base == 0 || f.coldStructureInstalled(highlights) {
			return err
		}
		if !f.coldDiskChecked {
			f.coldDiskChecked = true
			if f.loadColdDisk() {
				continue
			}
		}
		s := f.coldScanFor(highlights)
		f.mu.Unlock()
		var err error
		select {
		case <-s.done:
		case <-ctx.Done():
			err = ctx.Err()
		}
		f.mu.Lock()
		if err != nil {
			return err
		}
		if err := f.installColdScan(s); err != nil {
			return err
		}
	}
}

// coldScanFor is the File's scan of the projection for the version it reads now, started when there is none. Callers hold f.mu.
func (f *File) coldScanFor(highlights bool) *coldScan {
	slot := f.coldScanSlot(highlights)
	if s := *slot; s != nil {
		if s.of(f) {
			return s
		}
		s.stop.Store(true)
	}
	s := &coldScan{
		highlights: highlights, path: f.Path, ino: f.ino, gen: f.gen, win: f.win, end: f.base,
		withTree:  !f.coldTreeInstalled(highlights),
		hotSize:   f.offset,
		ephemeral: f.tree.hasEphemeralState(),
		meta:      Meta{Sidechain: f.meta.Sidechain, Codex: f.win.codex, OrcaRollout: f.win.orca},
		codex:     f.win.codex, sidechain: f.meta.Sidechain,
		done: make(chan struct{}),
	}
	if s.withTree {
		s.kept = f.tree.keptCopy()
		tree := f.tree.keptCopy()
		s.tree = &tree
		if hot := f.hotRecs(); len(hot) > 0 {
			s.hotRecs = append([]treeRec(nil), hot...)
		}
	} else if f.tree != nil {
		s.hidden = cloneSet(f.tree.hidden)
		s.withdrawn = cloneSet(f.tree.withdrawn)
	}
	*slot = s
	go s.run()
	return s
}

// of says s scans the version of the file f reads now. Callers hold f.mu.
func (s *coldScan) of(f *File) bool {
	return s.ino == f.ino && s.gen == f.gen && s.win == f.win && f.win != nil && f.base <= s.end
}

// dropColdScans stops the File's scans: what they read is not the File's any more, or not needed. Callers hold f.mu.
func (f *File) dropColdScans() {
	for _, slot := range []**coldScan{&f.inputScan, &f.highlightScan} {
		if s := *slot; s != nil {
			s.stop.Store(true)
			*slot = nil
		}
	}
}

// installColdScan takes a finished scan's result into the File, when the file is still the version scanned and the
// projection is still missing; otherwise it drops the scan and the caller's loop starts another for the version read
// now. A scan that failed reading reports its error. Callers hold f.mu: what it does under it is adding the File's
// own lines to the tree the scan built, which is what the cold prefix scan did after its lines before (#20752).
func (f *File) installColdScan(s *coldScan) error {
	slot := f.coldScanSlot(s.highlights)
	if *slot == s {
		*slot = nil
	}
	switch {
	case errors.Is(s.err, errColdScanStopped):
		return nil
	case s.err != nil:
		return s.err
	case !s.of(f) || f.base == 0 || f.coldStructureInstalled(s.highlights):
		return nil
	}
	if !f.coldTreeInstalled(s.highlights) {
		// The tree the scan built is for lines 1..end under the roots and marks the File's tree had when it started.
		// An older page parsed meanwhile moved f.base back and put lines it covers in f.tree too, and a rewind or a
		// withdrawal changed what the tree keeps: either way it does not fit, and the scan starts again.
		if !s.withTree || f.base != s.end || !f.tree.sameKept(s.kept) {
			return nil
		}
		tree := s.tree
		for _, rec := range f.hotRecs() {
			tree.add(rec)
		}
		if tree.openTo != "" { // a cut whose end the scan and the File's lines both lack: read again without waiting for it
			whole := s.kept.keptCopy()
			whole.endCuts(tree.recs)
			for _, rec := range tree.recs {
				whole.add(rec)
			}
			tree = &whole
		}
		f.items = withoutLines(f.items, tree.hidden)
		tree.syncWithdrawn(f.items)
		tree.flips = nil
		f.tree, f.treeWhole = tree, true
		f.saveBranchesNow()
	}
	if s.highlights {
		f.coldHighlights = &coldHighlightStructure{events: s.events}
	} else {
		f.coldInputs = &coldInputStructure{inputs: s.inputs}
	}
	if len(s.dir) > 0 || len(s.locs) > 0 {
		idx := f.itemIdx()
		idx.forgetSaved()
		for stem, v := range s.dir {
			if _, ok := idx.stems[stem]; !ok {
				idx.stems[stem] = v
			}
		}
		for id, loc := range s.locs {
			if _, ok := idx.locs[id]; !ok {
				idx.locs[id] = loc
			}
		}
	}
	f.syncIndexTreeLocked()
	return nil
}

// run reads lines 1..end and builds the projection, outside File.mu.
func (s *coldScan) run() {
	defer close(s.done)
	fh, err := openTranscript(s.path)
	if err != nil {
		s.err = err
		return
	}
	st, err := statOpenedTranscript(fh)
	if err == nil && ((s.ino != 0 && inode(st) != s.ino) || st.Size() < s.win.lineStart(s.end+1, s.win.end)) {
		err = errColdScanChanged
	}
	if err != nil {
		_ = fh.Close()
		s.err = err
		return
	}
	visit := s.visitInput
	if s.highlights {
		visit = s.visitHighlight
	}
	for first := 1; first <= s.end; first += coldScanChunk {
		if s.stop.Load() {
			_ = fh.Close()
			s.err = errColdScanStopped
			return
		}
		if err := readNavigationLines(context.Background(), fh, s.win, first, min(first+coldScanChunk-1, s.end), visit); err != nil {
			_ = fh.Close()
			s.err = err
			return
		}
	}
	sample, sampleOK := diskindex.Sample(fh, st.Size())
	store := diskStore()
	var existingItems []byte
	var existingMeta diskindex.Meta
	if sampleOK && store != nil {
		if payload, meta, ok := store.GetRecord("items", s.path); ok && itemIndexMetaValid(meta, fh, st, inode(st)) {
			existingItems = payload
			existingMeta = meta
		}
	}
	// Close the transcript handle before any cache write; Windows cannot rename
	// a path another handle holds and readers must not pin the transcript.
	_ = fh.Close()
	if !sampleOK || store == nil {
		return
	}
	s.saveColdDisk(store, st, sample)
	s.saveColdDirDisk(store, st, sample, existingItems, existingMeta)
}

// keepTree adds the line just decoded to the scan's branch tree and to its
// persisted line/item directory.
func (s *coldScan) keepTree(seq int, items []proto.Item) {
	tl := s.meta.tree
	if s.withTree && tl.uuid != "" && !tl.sidechain && !s.meta.Sidechain && !s.meta.Codex {
		s.tree.add(tl.rec(items))
	}
	s.recordLine(seq, tl.uuid, tl.sidechain, items)
	s.meta.tree = treeLine{}
}

func (s *coldScan) recordLine(seq int, uuid string, sidechain bool, items []proto.Item) {
	if s.win == nil || seq < 1 || seq >= len(s.win.starts) {
		return
	}
	off, end := s.win.starts[seq-1], s.win.starts[seq]
	n := end - off - 1
	if off < 0 || n <= 0 {
		return
	}
	stem := itemStem{seq: seq, off: off, n: int(n)}
	if !s.codex && uuid != "" && !sidechain && !s.sidechain {
		if s.dir == nil {
			s.dir = map[string]itemStem{}
		}
		s.dir[uuid] = stem
	}
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		if s.locs == nil {
			s.locs = map[string]itemLocation{}
		}
		s.locs[it.ID] = itemLocation{seq: seq, off: off, n: int(n)}
		if s.dir == nil {
			s.dir = map[string]itemStem{}
		}
		s.dir[uuidOf(it.ID)] = stem
	}
}

func (s *coldScan) visitInput(seq int, line []byte) {
	coldScanLine(coldScanInputs, seq)
	items := navigationInputLine(seq, line, &s.meta)
	s.keepTree(seq, items)
	for i := range items {
		if items[i].Role == "user" && items[i].Kind == proto.KindText {
			items[i] = LightItem(items[i])
		}
	}
	s.inputs = append(s.inputs, inputGroups(items, nil)...)
}

func (s *coldScan) visitHighlight(seq int, line []byte) {
	coldScanLine(coldScanHighlights, seq)
	items := navigationHighlightLine(seq, line, &s.meta)
	s.keepTree(seq, items)
	for _, it := range items {
		s.events = append(s.events, extractHighlightEvent(it))
	}
}

const coldRecordVersion = 3 // 2: treeRec.seq. 3: an Orca chat's lines read without what Orca puts around them.

type coldRecord struct {
	hasTree, hasInputs, hasHighlights bool
	manual, marked, told              map[string]bool
	recs                              []treeRec
	inputs                            []inputGroup
	events                            []highlightEvent
}

func sameDiskMeta(a, b diskindex.Meta) bool {
	return a.Inode() == b.Inode() && a.Size() == b.Size() && a.Sample() == b.Sample() &&
		a.ModTime().Equal(b.ModTime()) && a.ChangeTime().Equal(b.ChangeTime())
}

func encodeColdTag(end int, w *window, codex, sidechain bool) []byte {
	if w == nil || end < 0 || end >= len(w.starts) {
		return nil
	}
	var e diskEnc
	e.u8(coldRecordVersion)
	e.i64(int64(end))
	e.i64(int64(w.start))
	e.i64(w.starts[end])
	var flags byte
	if codex {
		flags |= 1
	}
	if sidechain {
		flags |= 2
	}
	e.u8(flags)
	return e.b
}

func cloneSet(m map[string]bool) map[string]bool {
	if m == nil {
		return nil
	}
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}

func (s *coldScan) saveColdDisk(store *diskindex.Store, st os.FileInfo, sample uint32) {
	tag := encodeColdTag(s.end, s.win, s.codex, s.sidechain)
	if tag == nil {
		return
	}
	meta := diskindex.NewMeta(s.ino, st.Size(), st.ModTime(), diskindex.FileChangeTime(st), sample, tag)
	diskWriteMu.Lock()
	defer diskWriteMu.Unlock()
	var rec coldRecord
	if payload, oldMeta, ok := store.GetRecord("cold-projections", s.path); ok && sameDiskMeta(oldMeta, meta) && bytes.Equal(oldMeta.Tag(), tag) {
		if old, ok := decodeColdRecord(payload); ok {
			rec = old
		}
	}
	if s.withTree && s.tree != nil {
		rec.hasTree = true
		rec.manual = cloneSet(s.kept.manual)
		rec.marked = cloneSet(s.kept.marked)
		rec.told = cloneSet(s.kept.told)
		rec.recs = append([]treeRec(nil), s.tree.recs...)
	}
	if !rec.hasTree {
		return
	}
	if s.highlights {
		rec.hasHighlights = true
		rec.events = append([]highlightEvent(nil), s.events...)
	} else {
		rec.hasInputs = true
		rec.inputs = append([]inputGroup(nil), s.inputs...)
	}
	_ = store.PutRecord("cold-projections", s.path, meta, encodeColdRecord(rec))
}

func (s *coldScan) saveColdDirDisk(store *diskindex.Store, st os.FileInfo, sample uint32, existing []byte, existingMeta diskindex.Meta) {
	if len(s.dir) == 0 && len(s.locs) == 0 {
		return
	}
	var hidden, withdrawn map[string]bool
	hasTree := !s.codex && !s.sidechain
	if hasTree {
		// Never persist ephemeral terminal-only state (manual/told) into the shared items
		// record, and require exact file size match so hotRecs/snapshot cover all bytes.
		if s.ephemeral || st.Size() != s.hotSize {
			return
		}
		if s.tree != nil {
			if len(s.hotRecs) > 0 {
				full := &branchTree{}
				for _, r := range s.tree.recs {
					full.add(r)
				}
				for _, r := range s.hotRecs {
					full.add(r)
				}
				hidden, withdrawn = full.hidden, full.withdrawn
			} else {
				hidden, withdrawn = s.tree.hidden, s.tree.withdrawn
			}
		} else {
			hidden, withdrawn = s.hidden, s.withdrawn
		}
	}
	ino := inode(st)
	if ino == 0 {
		ino = s.ino
	}
	meta := diskindex.NewMeta(ino, st.Size(), st.ModTime(), diskindex.FileChangeTime(st), sample, []byte{itemIndexRecordVersion})
	diskWriteMu.Lock()
	defer diskWriteMu.Unlock()
	var basePayload []byte
	payload, oldMeta, oldOK := store.GetRecord("items", s.path)
	if oldOK && bytes.Equal(oldMeta.Tag(), meta.Tag()) {
		diffIno := ino != 0 && oldMeta.Inode() != 0 && oldMeta.Inode() != ino
		if !sameDiskMeta(oldMeta, meta) && (diffIno || oldMeta.Size() >= meta.Size()) && !isCurrentDiskFile(s.path, meta) {
			return
		}
		if sameDiskMeta(oldMeta, meta) {
			basePayload = payload
		} else if existingMeta.Size() > 0 && sameDiskMeta(oldMeta, existingMeta) {
			basePayload = existing
		}
	}
	idx := &itemIndex{locs: map[string]itemLocation{}, stems: map[string]itemStem{}}
	if len(basePayload) > 0 {
		if old, ok := decodeItemIndex(basePayload); ok {
			idx = old
		}
	}
	if hasTree {
		for stem := range idx.stems {
			if hidden[stem] || withdrawn[stem] {
				delete(idx.stems, stem)
			}
		}
		for id, loc := range idx.locs {
			u := uuidOf(id)
			if hidden[u] {
				delete(idx.locs, id)
				continue
			}
			want := withdrawn[u]
			if loc.withdrawn != want {
				loc.withdrawn = want
				idx.locs[id] = loc
			}
		}
	}
	for stem, v := range s.dir {
		if hasTree && (hidden[stem] || withdrawn[stem]) {
			continue
		}
		if _, ok := idx.stems[stem]; !ok {
			idx.stems[stem] = v
		}
	}
	for id, loc := range s.locs {
		u := uuidOf(id)
		if hasTree {
			if hidden[u] {
				continue
			}
			loc.withdrawn = withdrawn[u]
		}
		if old, ok := idx.locs[id]; !ok {
			idx.locs[id] = loc
		} else if hasTree && old.withdrawn != loc.withdrawn {
			old.withdrawn = loc.withdrawn
			idx.locs[id] = old
		}
	}
	if len(idx.locs) == 0 && len(idx.stems) == 0 {
		if oldOK {
			store.DeleteRecord("items", s.path)
		}
		return
	}
	_ = store.PutRecord("items", s.path, meta, encodeItemIndex(idx))
}

// loadColdDisk installs a persisted cold prefix projection after checking the
// envelope checksum and exact file identity (inode, size, mtime/ctime, sampled
// bytes) plus the window/base it was built for. Any mismatch is a silent miss.
func (f *File) loadColdDisk() bool {
	if f.base == 0 || f.win == nil || f.Path == "" {
		return false
	}
	store := diskStore()
	if store == nil {
		return false
	}
	payload, meta, ok := store.GetRecord("cold-projections", f.Path)
	if !ok {
		return false
	}
	fh, err := f.openNavigationFile()
	if err != nil {
		return false
	}
	st, err := statOpenedTranscript(fh)
	if err != nil || st.Size() != f.offset || (f.ino != 0 && inode(st) != f.ino) {
		_ = fh.Close()
		return false
	}
	sample, ok := diskindex.Sample(fh, st.Size())
	ino := inode(st)
	_ = fh.Close()
	if !ok {
		return false
	}
	reject := func() bool {
		store.DeleteRecord("cold-projections", f.Path)
		return false
	}
	tag := encodeColdTag(f.base, f.win, f.win.codex, f.meta.Sidechain)
	if tag == nil || !bytes.Equal(meta.Tag(), tag) || meta.Inode() != ino || meta.Size() != st.Size() ||
		!meta.ModTime().Equal(st.ModTime()) || meta.Sample() != sample {
		return reject()
	}
	ct := diskindex.FileChangeTime(st)
	if !meta.ChangeTime().IsZero() && !ct.IsZero() && !meta.ChangeTime().Equal(ct) {
		return reject()
	}
	rec, ok := decodeColdRecord(payload)
	if !ok || !rec.hasTree {
		return reject()
	}
	if !f.tree.sameKept(branchTree{manual: rec.manual, marked: rec.marked, told: rec.told}) {
		return reject()
	}
	tree := &branchTree{manual: cloneSet(rec.manual), marked: cloneSet(rec.marked), told: cloneSet(rec.told)}
	for _, r := range rec.recs {
		tree.add(r)
	}
	tree.flips = nil
	for _, r := range f.hotRecs() {
		tree.add(r)
	}
	f.items = withoutLines(f.items, tree.hidden)
	tree.syncWithdrawn(f.items)
	tree.flips = nil
	f.tree, f.treeWhole = tree, true
	f.saveBranchesNow()
	if rec.hasInputs {
		f.coldInputs = &coldInputStructure{inputs: rec.inputs}
	}
	if rec.hasHighlights {
		f.coldHighlights = &coldHighlightStructure{events: rec.events}
	}
	if rec.hasInputs || rec.hasHighlights {
		f.syncIndexTreeLocked()
	}
	return rec.hasInputs || rec.hasHighlights
}

func encodeColdRecord(rec coldRecord) []byte {
	var e diskEnc
	e.u8(coldRecordVersion)
	var flags byte
	if rec.hasTree {
		flags |= 1
	}
	if rec.hasInputs {
		flags |= 2
	}
	if rec.hasHighlights {
		flags |= 4
	}
	e.u8(flags)
	if rec.hasTree {
		e.writeSet(rec.manual)
		e.writeSet(rec.marked)
		e.writeSet(rec.told)
		e.u32(uint32(len(rec.recs)))
		for _, r := range rec.recs {
			e.treeRec(r)
		}
	}
	if rec.hasInputs {
		e.u32(uint32(len(rec.inputs)))
		for _, g := range rec.inputs {
			e.inputGroup(g)
		}
	}
	if rec.hasHighlights {
		e.u32(uint32(len(rec.events)))
		for _, ev := range rec.events {
			e.highlightEvent(ev)
		}
	}
	return e.b
}

func decodeColdRecord(b []byte) (coldRecord, bool) {
	d := diskDec{b: b}
	var rec coldRecord
	if d.u8() != coldRecordVersion || d.err {
		return rec, false
	}
	flags := d.u8()
	rec.hasTree, rec.hasInputs, rec.hasHighlights = flags&1 != 0, flags&2 != 0, flags&4 != 0
	if rec.hasTree {
		rec.manual = d.readSet()
		rec.marked = d.readSet()
		rec.told = d.readSet()
		n := int(d.u32())
		if d.err || n < 0 || n > len(b) {
			return rec, false
		}
		rec.recs = make([]treeRec, n)
		for i := range rec.recs {
			rec.recs[i] = d.treeRec()
			if d.err {
				return rec, false
			}
		}
	}
	if rec.hasInputs {
		n := int(d.u32())
		if d.err || n < 0 || n > len(b) {
			return rec, false
		}
		rec.inputs = make([]inputGroup, n)
		for i := range rec.inputs {
			rec.inputs[i] = d.inputGroup()
			if d.err {
				return rec, false
			}
		}
	}
	if rec.hasHighlights {
		n := int(d.u32())
		if d.err || n < 0 || n > len(b) {
			return rec, false
		}
		rec.events = make([]highlightEvent, n)
		for i := range rec.events {
			rec.events[i] = d.highlightEvent()
			if d.err {
				return rec, false
			}
		}
	}
	if d.err || d.at != len(b) {
		return rec, false
	}
	return rec, true
}

func (e *diskEnc) writeSet(m map[string]bool) {
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	e.u32(uint32(len(keys)))
	for _, k := range keys {
		e.str(k)
	}
}

func (d *diskDec) readSet() map[string]bool {
	n := int(d.u32())
	if d.err || n < 0 || n > len(d.b) {
		d.err = true
		return nil
	}
	if n == 0 {
		return nil
	}
	m := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		m[d.str()] = true
	}
	return m
}

func boolByte(v bool) byte {
	if v {
		return 1
	}
	return 0
}

func diskTime(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func diskTimeFrom(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func (e *diskEnc) treeRec(r treeRec) {
	e.i64(int64(r.seq))
	e.str(r.uuid)
	e.str(r.parent)
	var flags byte
	if r.prompt {
		flags |= 1
	}
	if r.reply {
		flags |= 2
	}
	if r.user {
		flags |= 4
	}
	if r.system {
		flags |= 8
	}
	if r.turnEnd {
		flags |= 16
	}
	if r.compact {
		flags |= 32
	}
	if r.turnStart {
		flags |= 64
	}
	if r.wake {
		flags |= 128
	}
	e.u8(flags)
	var flags2 byte
	if r.round {
		flags2 |= 1
	}
	if r.hasOutcome {
		flags2 |= 2
	}
	e.u8(flags2)
	e.str(r.errorLine)
	e.str(r.preview)
	e.str(r.itemID)
	e.i64(diskTime(r.ts))
	e.bytes(r.raw)
}

func (d *diskDec) treeRec() treeRec {
	var r treeRec
	r.seq = int(d.i64())
	r.uuid = d.str()
	r.parent = d.str()
	f := d.u8()
	r.prompt, r.reply, r.user, r.system = f&1 != 0, f&2 != 0, f&4 != 0, f&8 != 0
	r.turnEnd, r.compact, r.turnStart, r.wake = f&16 != 0, f&32 != 0, f&64 != 0, f&128 != 0
	f2 := d.u8()
	r.round, r.hasOutcome = f2&1 != 0, f2&2 != 0
	r.errorLine = d.str()
	r.preview = d.str()
	r.itemID = d.str()
	r.ts = diskTimeFrom(d.i64())
	r.raw = append([]byte(nil), d.bytes(64<<20)...)
	return r
}

func (e *diskEnc) strings(v []string) {
	e.u32(uint32(len(v)))
	for _, s := range v {
		e.str(s)
	}
}

func (d *diskDec) strings() []string {
	n := int(d.u32())
	if d.err || n < 0 || n > len(d.b) {
		d.err = true
		return nil
	}
	out := make([]string, n)
	for i := range out {
		out[i] = d.str()
	}
	return out
}

func (e *diskEnc) inputGroup(g inputGroup) {
	p := g.position
	e.str(p.ID)
	e.i64(int64(p.Seq))
	e.str(p.Preview)
	e.str(p.Answer)
	e.i64(int64(p.Attachments))
	e.strings(p.Marks)
	e.str(p.Origin)
	e.i64(int64(p.ChangedFiles))
	e.i64(int64(g.start))
	e.u8(boolByte(g.present))
	e.u8(boolByte(g.hasBody))
	e.u8(boolByte(g.excluded))
	e.u8(boolByte(g.otherExchange))
}

func (d *diskDec) inputGroup() inputGroup {
	var g inputGroup
	p := &g.position
	p.ID = d.str()
	p.Seq = int(d.i64())
	p.Preview = d.str()
	p.Answer = d.str()
	p.Attachments = int(d.i64())
	p.Marks = d.strings()
	p.Origin = d.str()
	p.ChangedFiles = int(d.i64())
	g.start = int(d.i64())
	g.present = d.u8() != 0
	g.hasBody = d.u8() != 0
	g.excluded = d.u8() != 0
	g.otherExchange = d.u8() != 0
	return g
}

func (e *diskEnc) highlightEvent(ev highlightEvent) {
	e.str(ev.id)
	e.i64(int64(ev.seq))
	e.str(ev.role)
	e.str(ev.kind)
	e.str(ev.toolUseID)
	e.u8(boolByte(ev.isError))
	e.u8(boolByte(ev.queued))
	e.u8(boolByte(ev.wake))
	e.u8(boolByte(ev.isUserBlock))
	e.u8(boolByte(ev.userPresent))
	e.u8(boolByte(ev.ignore))
	e.u8(boolByte(ev.otherExchange))
	e.str(ev.origin)
	e.u8(boolByte(ev.supervisionUser))
	e.u8(boolByte(ev.isSupervisionSource))
	e.u8(boolByte(ev.isSupervisionUserLevel))
	e.str(ev.decisionTool)
	e.u8(boolByte(ev.isDecisionUnanswered))
	e.u8(boolByte(ev.isDecisionJSON))
	e.u8(boolByte(ev.isAskUserOwnerAnswered))
	e.str(ev.supervisionTool)
	e.str(ev.taskReviewVerdict)
	e.u8(boolByte(ev.taskReviewUserCheck))
	e.u8(boolByte(ev.taskReviewBackground))
	e.str(ev.supervisionFinishVis)
}

func (d *diskDec) highlightEvent() highlightEvent {
	var ev highlightEvent
	ev.id = d.str()
	ev.seq = int(d.i64())
	ev.role = d.str()
	ev.kind = d.str()
	ev.toolUseID = d.str()
	ev.isError = d.u8() != 0
	ev.queued = d.u8() != 0
	ev.wake = d.u8() != 0
	ev.isUserBlock = d.u8() != 0
	ev.userPresent = d.u8() != 0
	ev.ignore = d.u8() != 0
	ev.otherExchange = d.u8() != 0
	ev.origin = d.str()
	ev.supervisionUser = d.u8() != 0
	ev.isSupervisionSource = d.u8() != 0
	ev.isSupervisionUserLevel = d.u8() != 0
	ev.decisionTool = d.str()
	ev.isDecisionUnanswered = d.u8() != 0
	ev.isDecisionJSON = d.u8() != 0
	ev.isAskUserOwnerAnswered = d.u8() != 0
	ev.supervisionTool = d.str()
	ev.taskReviewVerdict = d.str()
	ev.taskReviewUserCheck = d.u8() != 0
	ev.taskReviewBackground = d.u8() != 0
	ev.supervisionFinishVis = d.str()
	return ev
}
