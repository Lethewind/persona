package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	coldKindEntriesIndex = "entries_index"

	coldEntriesIndexMagic       = "EKIX"
	coldEntriesIndexVersion     = uint16(1)
	coldEntriesIndexBlockTarget = 64
	coldEntriesIndexHeaderSize  = 16
	coldEntriesIndexFooterSize  = 16
	coldEntriesIndexRecHdrSize  = 26 // uint16 idLen + int64 entryOff + uint32 entryLen + int64 evOff + uint32 evLen
	coldEntriesIndexDirHdrSize  = 14 // int64 blockOff + uint32 blockLen + uint16 firstIDLen
)

type coldEntriesIndexRecord struct {
	id       string
	entryOff int64
	entryLen int
	evOff    int64
	evLen    int
}

type coldIndexBlock struct {
	firstID  string
	blockOff int64
	blockLen uint32
}

// writeColdEntriesIndex writes a compact, ID-sorted, block-indexed binary
// segment for point lookups into the cold entries and evidence segments.
// Records must be sorted strictly ascending by id (duplicate IDs keep first).
func writeColdEntriesIndex(w io.Writer, recs []coldEntriesIndexRecord) error {
	// Defensive dedup & sort check: ensure strict ascending ID order with first-wins.
	clean := make([]coldEntriesIndexRecord, 0, len(recs))
	needSort := false
	for i := range recs {
		r := recs[i]
		if r.id == "" || len(r.id) > 0xFFFF || r.entryLen <= 0 || r.entryLen > coldSegMaxLine || r.entryOff < 0 || r.evLen < 0 || r.evLen > coldSegMaxLine || r.evOff < 0 {
			continue
		}
		if len(clean) > 0 && r.id < clean[len(clean)-1].id {
			needSort = true
		}
		clean = append(clean, r)
	}
	if needSort {
		sort.SliceStable(clean, func(i, j int) bool { return clean[i].id < clean[j].id })
	}
	// Deduplicate keeping first occurrence (matches streamSegmentWithOffset first-wins).
	deduped := clean[:0]
	for _, r := range clean {
		if len(deduped) > 0 && deduped[len(deduped)-1].id == r.id {
			continue
		}
		deduped = append(deduped, r)
	}

	blockCount := 0
	if len(deduped) > 0 {
		blockCount = (len(deduped) + coldEntriesIndexBlockTarget - 1) / coldEntriesIndexBlockTarget
	}

	var hdr [coldEntriesIndexHeaderSize]byte
	copy(hdr[0:4], coldEntriesIndexMagic)
	binary.LittleEndian.PutUint16(hdr[4:6], coldEntriesIndexVersion)
	binary.LittleEndian.PutUint16(hdr[6:8], coldEntriesIndexBlockTarget)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(deduped)))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(blockCount))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}

	dir := make([]coldIndexBlock, 0, blockCount)
	var curOff int64 = coldEntriesIndexHeaderSize
	var recHdr [coldEntriesIndexRecHdrSize]byte

	for start := 0; start < len(deduped); start += coldEntriesIndexBlockTarget {
		end := start + coldEntriesIndexBlockTarget
		if end > len(deduped) {
			end = len(deduped)
		}
		blkStart := curOff
		var blkLen uint32
		for i := start; i < end; i++ {
			r := deduped[i]
			binary.LittleEndian.PutUint16(recHdr[0:2], uint16(len(r.id)))
			binary.LittleEndian.PutUint64(recHdr[2:10], uint64(r.entryOff))
			binary.LittleEndian.PutUint32(recHdr[10:14], uint32(r.entryLen))
			binary.LittleEndian.PutUint64(recHdr[14:22], uint64(r.evOff))
			binary.LittleEndian.PutUint32(recHdr[22:26], uint32(r.evLen))
			if _, err := w.Write(recHdr[:]); err != nil {
				return err
			}
			if _, err := io.WriteString(w, r.id); err != nil {
				return err
			}
			recBytes := uint32(coldEntriesIndexRecHdrSize + len(r.id))
			blkLen += recBytes
			curOff += int64(recBytes)
		}
		dir = append(dir, coldIndexBlock{
			firstID:  deduped[start].id,
			blockOff: blkStart,
			blockLen: blkLen,
		})
	}

	dirOff := curOff
	var dirLen uint32
	var dirHdr [coldEntriesIndexDirHdrSize]byte
	for _, blk := range dir {
		binary.LittleEndian.PutUint64(dirHdr[0:8], uint64(blk.blockOff))
		binary.LittleEndian.PutUint32(dirHdr[8:12], blk.blockLen)
		binary.LittleEndian.PutUint16(dirHdr[12:14], uint16(len(blk.firstID)))
		if _, err := w.Write(dirHdr[:]); err != nil {
			return err
		}
		if _, err := io.WriteString(w, blk.firstID); err != nil {
			return err
		}
		dirLen += uint32(coldEntriesIndexDirHdrSize + len(blk.firstID))
	}

	var footer [coldEntriesIndexFooterSize]byte
	binary.LittleEndian.PutUint64(footer[0:8], uint64(dirOff))
	binary.LittleEndian.PutUint32(footer[8:12], dirLen)
	copy(footer[12:16], coldEntriesIndexMagic)
	_, err := w.Write(footer[:])
	return err
}

// writeSparseEntriesIndexFile atomically writes an EKIX sparse binary index file to path,
// returning its committed byte length and hex sha256 digest.
func writeSparseEntriesIndexFile(path string, recs []coldEntriesIndexRecord) (int64, string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return 0, "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	bw := bufio.NewWriterSize(tmp, 64*1024)
	h := sha256.New()
	cw := &countingHashWriter{w: bw, h: h}
	if err := writeColdEntriesIndex(cw, recs); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return 0, "", err
	}
	return cw.n, hex.EncodeToString(h.Sum(nil)), nil
}

type countingHashWriter struct {
	w io.Writer
	h io.Writer
	n int64
}

func (c *countingHashWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		_, _ = c.h.Write(p[:n])
		c.n += int64(n)
	}
	return n, err
}

// openSparseEntriesIndexPath opens an EKIX binary index at path and loads ONLY the compact
// sparse block directory (one first-key per 64 records) into memory. When expectedSize >= 0,
// the file size must match expectedSize exactly.
func openSparseEntriesIndexPath(path string, expectedSize int64) (*os.File, []coldIndexBlock, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	fileSize := fi.Size()
	if (expectedSize >= 0 && fileSize != expectedSize) || fileSize < coldEntriesIndexHeaderSize+coldEntriesIndexFooterSize {
		_ = f.Close()
		return nil, nil, fmt.Errorf("entries_index %s size mismatch (%d != %d)", filepath.Base(path), fileSize, expectedSize)
	}

	var hdr [coldEntriesIndexHeaderSize]byte
	if n, err := f.ReadAt(hdr[:], 0); err != nil || n != len(hdr) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("read entries_index header: %w", err)
	}
	if string(hdr[0:4]) != coldEntriesIndexMagic {
		_ = f.Close()
		return nil, nil, errors.New("invalid entries_index header magic")
	}
	ver := binary.LittleEndian.Uint16(hdr[4:6])
	blkSize := binary.LittleEndian.Uint16(hdr[6:8])
	recordCount := binary.LittleEndian.Uint32(hdr[8:12])
	blockCount := binary.LittleEndian.Uint32(hdr[12:16])
	if ver != coldEntriesIndexVersion || blkSize == 0 {
		_ = f.Close()
		return nil, nil, fmt.Errorf("unsupported entries_index version %d", ver)
	}

	var footer [coldEntriesIndexFooterSize]byte
	if n, err := f.ReadAt(footer[:], fileSize-coldEntriesIndexFooterSize); err != nil || n != len(footer) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("read entries_index footer: %w", err)
	}
	if string(footer[12:16]) != coldEntriesIndexMagic {
		_ = f.Close()
		return nil, nil, errors.New("invalid entries_index footer magic")
	}
	dirOff := int64(binary.LittleEndian.Uint64(footer[0:8]))
	dirLen := binary.LittleEndian.Uint32(footer[8:12])
	if dirOff < coldEntriesIndexHeaderSize || dirOff > fileSize-coldEntriesIndexFooterSize || dirLen > coldSegMaxLine || int64(dirLen) != fileSize-coldEntriesIndexFooterSize-dirOff {
		_ = f.Close()
		return nil, nil, errors.New("corrupt entries_index directory bounds")
	}

	if blockCount == 0 {
		if dirLen != 0 || recordCount != 0 || dirOff != coldEntriesIndexHeaderSize {
			_ = f.Close()
			return nil, nil, errors.New("inconsistent empty entries_index header/footer")
		}
		return f, nil, nil
	}
	if recordCount == 0 || blockCount > recordCount || uint64(blockCount)*(coldEntriesIndexDirHdrSize+1) > uint64(dirLen) {
		_ = f.Close()
		return nil, nil, errors.New("invalid entries_index block or record count")
	}

	rawDir := make([]byte, dirLen)
	if n, err := f.ReadAt(rawDir, dirOff); err != nil || n != len(rawDir) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("read entries_index directory: %w", err)
	}

	blocks := make([]coldIndexBlock, 0, blockCount)
	pos := 0
	for len(blocks) < int(blockCount) {
		if pos+coldEntriesIndexDirHdrSize > len(rawDir) {
			_ = f.Close()
			return nil, nil, errors.New("truncated entries_index directory entry")
		}
		bOff := int64(binary.LittleEndian.Uint64(rawDir[pos : pos+8]))
		bLen := binary.LittleEndian.Uint32(rawDir[pos+8 : pos+12])
		idLen := int(binary.LittleEndian.Uint16(rawDir[pos+12 : pos+14]))
		pos += coldEntriesIndexDirHdrSize
		if idLen == 0 || pos+idLen > len(rawDir) {
			_ = f.Close()
			return nil, nil, errors.New("truncated entries_index directory key")
		}
		if bOff < coldEntriesIndexHeaderSize || bOff > dirOff || bLen == 0 || bLen > coldSegMaxLine || int64(bLen) > dirOff-bOff {
			_ = f.Close()
			return nil, nil, errors.New("invalid entries_index block range")
		}
		firstID := string(rawDir[pos : pos+idLen])
		pos += idLen
		if len(blocks) > 0 && firstID <= blocks[len(blocks)-1].firstID {
			_ = f.Close()
			return nil, nil, errors.New("entries_index directory not strictly ascending")
		}
		blocks = append(blocks, coldIndexBlock{
			firstID:  firstID,
			blockOff: bOff,
			blockLen: bLen,
		})
	}
	if pos != len(rawDir) {
		_ = f.Close()
		return nil, nil, errors.New("trailing bytes in entries_index directory")
	}
	return f, blocks, nil
}

// validateSparseEntriesIndexPath verifies an EKIX binary index file's header, footer, directory,
// optional expected byte size, and optional sha256 digest without retaining its blocks.
func validateSparseEntriesIndexPath(path string, expectedSize int64, expectedSHA string) (uint32, error) {
	f, blocks, err := openSparseEntriesIndexPath(path, expectedSize)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var hdr [coldEntriesIndexHeaderSize]byte
	if n, err := f.ReadAt(hdr[:], 0); err != nil || n != len(hdr) {
		return 0, fmt.Errorf("read entries_index header: %w", err)
	}
	recordCount := binary.LittleEndian.Uint32(hdr[8:12])
	if len(blocks) == 0 && recordCount != 0 {
		return 0, errors.New("entries_index empty directory with nonzero record count")
	}
	if expectedSHA != "" {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return 0, err
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != expectedSHA {
			return 0, fmt.Errorf("entries_index %s sha256 %s != %s", filepath.Base(path), got, expectedSHA)
		}
	}
	return recordCount, nil
}

// openSparseEntriesIndex opens the persisted entries_index segment and loads
// ONLY the compact sparse block directory (one first-key per 64 entries) into
// memory, performing zero full-segment scan.
func (c *segColdStore) openSparseEntriesIndex() (*os.File, []coldIndexBlock, error) {
	if c == nil || c.man == nil {
		return nil, nil, errors.New("cold tier: missing manifest")
	}
	seg := c.man.segment(coldKindEntriesIndex)
	if seg == nil {
		return nil, nil, os.ErrNotExist
	}
	f, blocks, err := openSparseEntriesIndexPath(c.path(seg), seg.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("cold tier: %w", err)
	}
	return f, blocks, nil
}

// lookupInSparseEntriesIndex locates id in the sparse block directory via
// binary search and reads at most one small index block (~3-8 KB) via ReadAt.
func lookupInSparseEntriesIndex(f *os.File, blocks []coldIndexBlock, id string, buf *[]byte) (coldEntryOffset, bool) {
	if f == nil || len(blocks) == 0 || id == "" {
		return coldEntryOffset{}, false
	}
	if id < blocks[0].firstID {
		return coldEntryOffset{}, false
	}
	// Find the rightmost block whose firstID <= id.
	idx := sort.Search(len(blocks), func(i int) bool {
		return blocks[i].firstID > id
	}) - 1
	if idx < 0 || idx >= len(blocks) {
		return coldEntryOffset{}, false
	}
	blk := blocks[idx]
	bLen := int(blk.blockLen)
	if bLen <= 0 || bLen > coldSegMaxLine {
		return coldEntryOffset{}, false
	}
	var scratch []byte
	if buf != nil {
		if cap(*buf) < bLen {
			*buf = make([]byte, bLen)
		} else {
			*buf = (*buf)[:bLen]
		}
		scratch = *buf
	} else {
		scratch = make([]byte, bLen)
	}
	n, err := f.ReadAt(scratch, blk.blockOff)
	if err != nil || n != bLen {
		return coldEntryOffset{}, false
	}

	pos := 0
	for pos < len(scratch) {
		if pos+coldEntriesIndexRecHdrSize > len(scratch) {
			return coldEntryOffset{}, false
		}
		idLen := int(binary.LittleEndian.Uint16(scratch[pos : pos+2]))
		entOff := int64(binary.LittleEndian.Uint64(scratch[pos+2 : pos+10]))
		entLen := int(binary.LittleEndian.Uint32(scratch[pos+10 : pos+14]))
		evOff := int64(binary.LittleEndian.Uint64(scratch[pos+14 : pos+22]))
		evLen := int(binary.LittleEndian.Uint32(scratch[pos+22 : pos+26]))
		pos += coldEntriesIndexRecHdrSize
		if idLen == 0 || pos+idLen > len(scratch) {
			return coldEntryOffset{}, false
		}
		recID := scratch[pos : pos+idLen]
		pos += idLen
		cmp := compareBytesToString(recID, id)
		if cmp == 0 {
			if entOff < 0 || entLen <= 0 || entLen > coldSegMaxLine || evOff < 0 || evLen < 0 || evLen > coldSegMaxLine {
				return coldEntryOffset{}, false
			}
			return coldEntryOffset{
				entryOff: entOff,
				entryLen: entLen,
				evOff:    evOff,
				evLen:    evLen,
			}, true
		}
		if cmp > 0 {
			return coldEntryOffset{}, false
		}
	}
	return coldEntryOffset{}, false
}

func compareBytesToString(b []byte, s string) int {
	n := len(b)
	if len(s) < n {
		n = len(s)
	}
	for i := 0; i < n; i++ {
		if b[i] != s[i] {
			if b[i] < s[i] {
				return -1
			}
			return 1
		}
	}
	if len(b) < len(s) {
		return -1
	}
	if len(b) > len(s) {
		return 1
	}
	return 0
}

// hasValidEntriesIndex validates that c has an entries_index segment on disk
// matching manifest byte size and valid header/footer magic without reading
// the full index segment.
func (c *segColdStore) hasValidEntriesIndex() bool {
	if c == nil || c.man == nil {
		return false
	}
	seg := c.man.segment(coldKindEntriesIndex)
	if seg == nil {
		return false
	}
	f, err := os.Open(c.path(seg))
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	fileSize := fi.Size()
	if fileSize != seg.Bytes || fileSize < coldEntriesIndexHeaderSize+coldEntriesIndexFooterSize {
		return false
	}
	var hdr [coldEntriesIndexHeaderSize]byte
	if n, err := f.ReadAt(hdr[:], 0); err != nil || n != len(hdr) {
		return false
	}
	if string(hdr[0:4]) != coldEntriesIndexMagic ||
		binary.LittleEndian.Uint16(hdr[4:6]) != coldEntriesIndexVersion ||
		binary.LittleEndian.Uint16(hdr[6:8]) == 0 {
		return false
	}
	recordCount := binary.LittleEndian.Uint32(hdr[8:12])
	blockCount := binary.LittleEndian.Uint32(hdr[12:16])
	var footer [coldEntriesIndexFooterSize]byte
	if n, err := f.ReadAt(footer[:], fileSize-coldEntriesIndexFooterSize); err != nil || n != len(footer) {
		return false
	}
	if string(footer[12:16]) != coldEntriesIndexMagic {
		return false
	}
	dirOff := int64(binary.LittleEndian.Uint64(footer[0:8]))
	dirLen := binary.LittleEndian.Uint32(footer[8:12])
	if dirOff < coldEntriesIndexHeaderSize || dirOff > fileSize-coldEntriesIndexFooterSize || dirLen > coldSegMaxLine || int64(dirLen) != fileSize-coldEntriesIndexFooterSize-dirOff {
		return false
	}
	if blockCount == 0 {
		return dirLen == 0 && recordCount == 0 && dirOff == coldEntriesIndexHeaderSize
	}
	return recordCount > 0 && blockCount <= recordCount && uint64(blockCount)*(coldEntriesIndexDirHdrSize+1) <= uint64(dirLen)
}

// lookupEntrySparse resolves one cold entry (with evidence when present) using
// the persisted sparse entries_index without scanning entries or evidence segments.
// Returns (entry, found, usedSparse, err).
func (c *segColdStore) lookupEntrySparse(id string) (*entry.Entry, bool, bool, error) {
	if c == nil || c.man == nil || id == "" || c.man.segment(coldKindEntriesIndex) == nil {
		return nil, false, false, nil
	}
	idxFile, blocks, err := c.openSparseEntriesIndex()
	if err != nil {
		return nil, false, false, nil
	}
	defer idxFile.Close()

	var idxBuf []byte
	loc, ok := lookupInSparseEntriesIndex(idxFile, blocks, id, &idxBuf)
	if !ok {
		return nil, false, true, nil
	}
	entSeg := c.man.segment(coldKindEntries)
	if entSeg == nil {
		return nil, false, true, nil
	}
	ef, err := os.Open(c.path(entSeg))
	if err != nil {
		return nil, false, true, fmt.Errorf("cold tier: open %s: %w", entSeg.File, err)
	}
	defer ef.Close()

	buf := make([]byte, loc.entryLen)
	n, err := ef.ReadAt(buf, loc.entryOff)
	if err != nil || n != loc.entryLen {
		return nil, false, true, nil
	}
	e := &entry.Entry{}
	if err := json.Unmarshal(bytes.TrimSpace(buf[:n]), e); err != nil || e.ID != id {
		return nil, false, true, nil
	}
	if loc.evLen > 0 {
		evSeg := c.man.segment(coldKindEvidence)
		if evSeg != nil {
			vf, err := os.Open(c.path(evSeg))
			if err != nil {
				return nil, false, true, fmt.Errorf("cold tier: open %s: %w", evSeg.File, err)
			}
			defer vf.Close()
			if cap(buf) < loc.evLen {
				buf = make([]byte, loc.evLen)
			} else {
				buf = buf[:loc.evLen]
			}
			n, err := vf.ReadAt(buf, loc.evOff)
			if err != nil || n != loc.evLen {
				return nil, false, true, nil
			}
			var rec coldEvidenceRec
			if err := json.Unmarshal(bytes.TrimSpace(buf[:n]), &rec); err != nil || rec.ID != id {
				return nil, false, true, nil
			}
			e.Evidence = rec.Evidence
		}
	}
	return e, true, true, nil
}

// HasColdEntriesIndex reports whether s's unloaded cold tier carries a valid
// persisted sparse entries_index segment on disk.
func (s *State) HasColdEntriesIndex() bool {
	if s == nil || s.coldStore == nil {
		return false
	}
	cs, ok := s.coldStore.(*segColdStore)
	if !ok || cs == nil {
		return false
	}
	return cs.hasValidEntriesIndex()
}

// ensureColdEntriesIndexLocked builds and atomically registers a persisted
// entries_index segment for an existing cold generation that lacks one (or when
// force is set and bytes differ), without altering any existing cold data
// segments or re-tiering state.json. Call with the store lock held.
func (s *Store) ensureColdEntriesIndexLocked(dryRun, force bool) (hasIndex, needed, built bool, err error) {
	if s == nil || s.cold == nil || s.coldLoaded || s.cold.man == nil || s.Dir == "" || s.NoEvents {
		return false, false, false, nil
	}
	valid := s.cold.hasValidEntriesIndex()
	if valid && !force {
		return true, false, false, nil
	}
	if dryRun {
		return valid, !valid || force, false, nil
	}

	entSeg := s.cold.man.segment(coldKindEntries)
	if entSeg == nil {
		return false, false, false, nil
	}

	capHint := entSeg.Records
	if capHint < 0 {
		capHint = 0
	}
	byID := make(map[string]coldEntriesIndexRecord, capHint)
	if err := s.cold.streamSegmentWithOffset(coldKindEntries, func(off int64, line []byte) error {
		id := strings.TrimSpace(extractColdRecordID(line))
		if id == "" {
			return nil
		}
		if _, exists := byID[id]; !exists {
			byID[id] = coldEntriesIndexRecord{
				id:       id,
				entryOff: off,
				entryLen: len(line),
			}
		}
		return nil
	}); err != nil {
		return valid, true, false, err
	}
	if s.cold.man.segment(coldKindEvidence) != nil && len(byID) > 0 {
		if err := s.cold.streamSegmentWithOffset(coldKindEvidence, func(off int64, line []byte) error {
			id := strings.TrimSpace(extractColdRecordID(line))
			if id == "" {
				return nil
			}
			if rec, ok := byID[id]; ok && rec.evLen == 0 {
				rec.evOff = off
				rec.evLen = len(line)
				byID[id] = rec
			}
			return nil
		}); err != nil {
			return valid, true, false, err
		}
	}

	recs := make([]coldEntriesIndexRecord, 0, len(byID))
	for _, rec := range byID {
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].id < recs[j].id })

	prevSeg := s.cold.man.segment(coldKindEntriesIndex)
	seg, fresh, err := s.writeColdSegment(coldKindEntriesIndex, s.cold.man.Generation, len(recs), prevSeg, func(w io.Writer) error {
		return writeColdEntriesIndex(w, recs)
	})
	if err != nil {
		return valid, true, false, err
	}
	if !fresh && valid {
		return true, false, false, nil
	}

	// Atomically update cold/manifest.json with the new entries_index segment.
	nextMan := *s.cold.man
	nextMan.Segments = slices.Clone(s.cold.man.Segments)
	replaced := false
	for i := range nextMan.Segments {
		if nextMan.Segments[i].Kind == coldKindEntriesIndex {
			nextMan.Segments[i] = seg
			replaced = true
			break
		}
	}
	if !replaced {
		nextMan.Segments = append(nextMan.Segments, seg)
	}
	mb, err := json.MarshalIndent(&nextMan, "", "  ")
	if err != nil {
		if fresh {
			_ = os.Remove(filepath.Join(s.coldDir(), seg.File))
		}
		return valid, true, false, err
	}
	if err := writeAtomic(filepath.Join(s.coldDir(), ColdManifestName), append(mb, '\n')); err != nil {
		if fresh {
			_ = os.Remove(filepath.Join(s.coldDir(), seg.File))
		}
		return valid, true, false, err
	}
	if prevSeg != nil && prevSeg.File != "" && prevSeg.File != seg.File {
		_ = os.Remove(filepath.Join(s.coldDir(), prevSeg.File))
	}

	// Publish updated cold store handle to s and s.S.
	updatedCold := &segColdStore{dir: s.cold.dir, man: &nextMan}
	s.cold = updatedCold
	if s.S != nil {
		s.S.coldStore = updatedCold
	}
	return true, true, true, nil
}
