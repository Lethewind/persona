package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	invInlineFlag          = uint32(1 << 31) // val bit31=1 in invCompactEntry -> inline singleton (df==1)
	invBitsetFlag          = uint32(1 << 31) // offset bit31=1 in invMultiMeta -> bitset index
	invMaxDocsHard         = (1 << 30) - 1   // inline (docID<<1)|inAnchor fits in 31 bits
	invMaxPostingBytesHard = (1 << 31) - 1   // invMultiMeta.offset reserves bit31 for invBitsetFlag
	invMaxMultiEntriesHard = (1 << 31) - 1   // invCompactEntry.val reserves bit31 for invInlineFlag
	invMaxBitsetsHard      = (1 << 31) - 1   // invMultiMeta.offset bitset index fits in 31 bits
	invWordMinDFBase       = uint32(512)
	invWordMinLen          = 4
	invWordMaxLen          = 32
	invFlagStable          = uint8(1 << 0)
	invFlagPinned          = uint8(1 << 1)
	invFlagPrivate         = uint8(1 << 2)
	invCJKStart            = rune(0x4e00)
	invCJKEnd              = rune(0x9fff)
	invDirBuckets          = 4096
	invMaxPairChunk        = 500_000 // ~4.0 MiB max transient pair buffer reused across tables
)

var (
	errInvIndexLimitExceeded = errors.New("recall live index bit-width limit exceeded")
	// Production defaults equal the exact hard bit-width ceilings; overridable in tests.
	invMaxDocsLimit         uint64 = invMaxDocsHard
	invMaxPostingBytesLimit uint64 = invMaxPostingBytesHard
)

// invCompactEntry is an 8-byte, pointer-free sorted dictionary entry.
// When val has invInlineFlag set, the term appears in exactly 1 document:
//   - hasAnchor=true:  docID = (val &^ invInlineFlag) >> 1, inAnchor = (val & 1) != 0
//   - hasAnchor=false: docID = val &^ invInlineFlag
//
// Otherwise val indexes invPostingTable.multi for terms with df >= 2.
type invCompactEntry struct {
	key uint32
	val uint32
}

// invMultiMeta holds posting metadata for terms with df >= 2 (12 bytes, pointer-free).
type invMultiMeta struct {
	dfPublic uint32
	dfTotal  uint32
	offset   uint32 // bit31=1 -> bitset index; bit31=0 -> byte offset in postings
}

// invTermSlot is an unpacked lookup handle returned by invPostingTable.lookup.
type invTermSlot struct {
	key       uint32
	dfPublic  uint32
	dfTotal   uint32
	offset    uint32 // bitset or postings offset (multi only)
	inlineDoc uint32
	inlineAnc bool
	isInline  bool
}

func (s invTermSlot) df(allowLife bool) int {
	if allowLife {
		return int(s.dfTotal)
	}
	return int(s.dfPublic)
}

func (s invTermSlot) isBitset() bool {
	return !s.isInline && (s.offset&invBitsetFlag != 0)
}

func (s invTermSlot) bitsetIndex() int {
	return int(s.offset &^ invBitsetFlag)
}

type invPostingTable struct {
	entries     []invCompactEntry
	multi       []invMultiMeta
	dir         []uint32 // len == invDirBuckets+1 when non-empty
	dirShift    uint8
	postings    []byte
	bitsets     []uint64
	bitsetWords int
	publicCount uint32
	hasAnchor   bool
}

func (t *invPostingTable) lookup(exactKey uint32) (invTermSlot, bool) {
	if len(t.entries) == 0 {
		return invTermSlot{}, false
	}
	b := exactKey >> t.dirShift
	lo := int(t.dir[b])
	hi := int(t.dir[b+1])
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		k := t.entries[mid].key
		if k < exactKey {
			lo = mid + 1
		} else if k > exactKey {
			hi = mid
		} else {
			v := t.entries[mid].val
			if v&invInlineFlag != 0 {
				payload := v &^ invInlineFlag
				var docID uint32
				var inAnc bool
				if t.hasAnchor {
					docID = payload >> 1
					inAnc = (payload & 1) != 0
				} else {
					docID = payload
				}
				dfPub := uint32(0)
				if docID < t.publicCount {
					dfPub = 1
				}
				return invTermSlot{
					key:       exactKey,
					dfPublic:  dfPub,
					dfTotal:   1,
					inlineDoc: docID,
					inlineAnc: inAnc,
					isInline:  true,
				}, true
			}
			m := t.multi[v]
			return invTermSlot{
				key:      exactKey,
				dfPublic: m.dfPublic,
				dfTotal:  m.dfTotal,
				offset:   m.offset,
			}, true
		}
	}
	return invTermSlot{}, false
}

// invWordSlot is a pointer-free slot for frequent >=4-char pure ASCII words.
// Exact byte equality is verified against keyArena to eliminate hash collisions.
type invWordSlot struct {
	hash      uint64
	keyOff    uint32
	keyLen    uint16
	dfPublic  uint32
	dfTotal   uint32
	bitsetIdx uint32
}

type invWordTable struct {
	slots       []invWordSlot
	mask        uint32
	keyArena    []byte
	bitsets     []uint64
	bitsetWords int
}

func (t *invWordTable) lookup(word string) (invWordSlot, bool) {
	if len(t.slots) == 0 || len(word) < invWordMinLen || len(word) > invWordMaxLen {
		return invWordSlot{}, false
	}
	h := fnv1a(word)
	pos := uint32(h) & t.mask
	for {
		s := t.slots[pos]
		if s.hash == 0 {
			return invWordSlot{}, false
		}
		if s.hash == h && int(s.keyLen) == len(word) &&
			string(t.keyArena[s.keyOff:s.keyOff+uint32(s.keyLen)]) == word {
			return s, true
		}
		pos = (pos + 1) & t.mask
	}
}

func (s invWordSlot) df(allowLife bool) int {
	if allowLife {
		return int(s.dfTotal)
	}
	return int(s.dfPublic)
}

func (t *invWordTable) setWordBit(word []byte, docID uint32) {
	if len(t.slots) == 0 || len(word) < invWordMinLen || len(word) > invWordMaxLen {
		return
	}
	h := fnv1a(word)
	pos := uint32(h) & t.mask
	for {
		s := t.slots[pos]
		if s.hash == 0 {
			return
		}
		if s.hash == h && int(s.keyLen) == len(word) && bytes.Equal(t.keyArena[s.keyOff:s.keyOff+uint32(s.keyLen)], word) {
			t.bitsets[int(s.bitsetIdx)*t.bitsetWords+int(docID>>6)] |= uint64(1) << (docID & 63)
			return
		}
		pos = (pos + 1) & t.mask
	}
}

type liveIndexStateDiff struct {
	targetState    *store.State
	excluded       excludedContactSet
	entityNames    map[string][]string
	suppressed     []uint32
	changedEntries []*entry.Entry
}

// recallLiveInvertedIndex is a compact, pointer-free inverted index built in
// the background alongside RecallIndex. DocIDs are partitioned so [0..publicCount)
// are non-private entries and [publicCount..totalDocs) are owner-private entries.
type recallLiveInvertedIndex struct {
	baseState      *store.State
	snapSeq        uint64
	deltaGen       uint64
	buildGen       uint64
	spaceDomainsFP string
	excluded       excludedContactSet
	entityNames    map[string][]string

	docs           []*entry.Entry
	docFlags       []uint8
	publicCount    uint32
	totalDocs      uint32
	clusterEntries []*entry.Entry // entries in baseState with non-empty Members (incl. blocked at build time)

	idSlots []uint32
	idMask  uint32

	cjkBigrams    invPostingTable
	asciiShort    invPostingTable
	asciiTrigrams invPostingTable
	asciiWords    invWordTable

	diffMu    sync.Mutex
	diffCache *liveIndexStateDiff
}

func (idx *recallLiveInvertedIndex) docLimit(allowLife bool) uint32 {
	if idx == nil {
		return 0
	}
	if allowLife {
		return idx.totalDocs
	}
	return idx.publicCount
}

func (idx *recallLiveInvertedIndex) lookupDocID(id string) (uint32, bool) {
	if idx == nil || len(idx.idSlots) == 0 || id == "" {
		return 0, false
	}
	pos := uint32(fnv1a(id)) & idx.idMask
	for {
		v := idx.idSlots[pos]
		if v == 0 {
			return 0, false
		}
		d := v - 1
		if idx.docs[d].ID == id {
			return d, true
		}
		pos = (pos + 1) & idx.idMask
	}
}

func mixU32(k uint32) uint32 {
	k ^= k >> 16
	k *= 0x7feb352d
	k ^= k >> 15
	k *= 0x846ca68b
	k ^= k >> 16
	return k
}

func fnv1a[T ~string | ~[]byte](s T) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	if h == 0 {
		return 1
	}
	return h
}

func nextPow2(n int) int {
	if n <= 16 {
		return 16
	}
	return 1 << bits.Len(uint(n-1))
}

func asciiAlnumCode(b byte) uint32 {
	if b >= '0' && b <= '9' {
		return uint32(b-'0') + 1
	}
	if b >= 'a' && b <= 'z' {
		return uint32(b-'a') + 11
	}
	if b >= 'A' && b <= 'Z' {
		return uint32(b-'A') + 11
	}
	return 0
}

func asciiShortKeyBytes(s string) (uint32, bool) {
	if len(s) == 2 {
		c0, c1 := asciiAlnumCode(s[0]), asciiAlnumCode(s[1])
		if c0 == 0 || c1 == 0 {
			return 0, false
		}
		return (c0 << 6) | c1, true
	}
	if len(s) == 3 {
		c0, c1, c2 := asciiAlnumCode(s[0]), asciiAlnumCode(s[1]), asciiAlnumCode(s[2])
		if c0 == 0 || c1 == 0 || c2 == 0 {
			return 0, false
		}
		return (c0 << 12) | (c1 << 6) | c2, true
	}
	return 0, false
}

func cjkBigramKey(r0, r1 rune) uint32 {
	return (uint32(r0-invCJKStart) << 15) | uint32(r1-invCJKStart)
}

func lowerASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isPrintableNonSpaceASCII(b byte) bool {
	return b >= 0x21 && b <= 0x7e
}

func isInvASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isInvAllASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return len(s) > 0
}

func isInvPureASCIIWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isInvASCIIAlphaNum(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

func uvarintLen(v uint32) uint32 {
	switch {
	case v < 1<<7:
		return 1
	case v < 1<<14:
		return 2
	case v < 1<<21:
		return 3
	case v < 1<<28:
		return 4
	default:
		return 5
	}
}

// ---------- Token Scanners (Zero Allocations) ----------

func scanCJKOnly(s string, onCJK func(key uint32)) {
	prevCJK := int32(-1)
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x80 {
			prevCJK = -1
			i++
			continue
		}
		if b >= 0xE4 && b <= 0xE9 && i+2 < len(s) && (s[i+1]&0xC0) == 0x80 && (s[i+2]&0xC0) == 0x80 {
			r := rune(b&0x0F)<<12 | rune(s[i+1]&0x3F)<<6 | rune(s[i+2]&0x3F)
			if r >= invCJKStart && r <= invCJKEnd {
				cur := int32(r - invCJKStart)
				if prevCJK >= 0 {
					onCJK((uint32(prevCJK) << 15) | uint32(cur))
				}
				prevCJK = cur
				i += 3
				continue
			}
			prevCJK = -1
			i += 3
			continue
		}
		prevCJK = -1
		_, sz := utf8.DecodeRuneInString(s[i:])
		if sz <= 0 {
			sz = 1
		}
		i += sz
	}
}

func scanASCIITrigramsOnly(s string, onTri func(key uint32)) {
	triRun := 0
	var bPrev2, bPrev1 byte
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x80 && isPrintableNonSpaceASCII(b) {
			lb := lowerASCIIByte(b)
			triRun++
			if triRun >= 3 {
				onTri(uint32(bPrev2)<<16 | uint32(bPrev1)<<8 | uint32(lb))
			}
			bPrev2 = bPrev1
			bPrev1 = lb
		} else {
			triRun = 0
		}
	}
}

func scanASCIIWordsOnly(s string, wordBuf *[invWordMaxLen]byte, onShort func(key uint32), onWord func(word []byte)) {
	wordLen := 0
	wordTooLong := false

	flush := func() {
		if !wordTooLong {
			if wordLen == 2 && onShort != nil {
				onShort((asciiAlnumCode(wordBuf[0]) << 6) | asciiAlnumCode(wordBuf[1]))
			} else if wordLen == 3 && onShort != nil {
				onShort((asciiAlnumCode(wordBuf[0]) << 12) | (asciiAlnumCode(wordBuf[1]) << 6) | asciiAlnumCode(wordBuf[2]))
			} else if wordLen >= invWordMinLen && onWord != nil {
				onWord(wordBuf[:wordLen])
			}
		}
		wordLen = 0
		wordTooLong = false
	}

	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x80 && isInvASCIIAlphaNum(b) {
			if !wordTooLong {
				if wordLen < invWordMaxLen {
					wordBuf[wordLen] = lowerASCIIByte(b)
					wordLen++
				} else {
					wordTooLong = true
				}
			}
		} else if wordLen > 0 || wordTooLong {
			flush()
		}
	}
	if wordLen > 0 || wordTooLong {
		flush()
	}
}

// ---------- Compact Radix-Partitioned Table Builder ----------

// packPair packs (exactKey <= 30 bits, docID <= 30 bits, inAnchor) into one uint64.
// Bit 0 stores anchorInv (0 = inAnchor, 1 = body-only) so ascending sort places
// anchor occurrences before body occurrences for the same (key, docID).
func packPair(key, docID uint32, inAnchor bool) uint64 {
	var anc uint64 = 1
	if inAnchor {
		anc = 0
	}
	return (uint64(key) << 34) | (uint64(docID) << 1) | anc
}

func unpackPair(p uint64) (key, docID uint32, inAnchor bool) {
	key = uint32(p >> 34)
	docID = uint32((p >> 1) & 0x1ffffffff)
	inAnchor = (p & 1) == 0
	return key, docID, inAnchor
}

type keyBinRange struct {
	loBin uint32 // inclusive bin index [0..255]
	hiBin uint32 // exclusive bin index [1..256]
	count uint32
}

// buildCompactPostingTable builds a 100%-dense sorted invPostingTable with
// inline df==1 entries and bounded transient memory (<= ~10 MiB pair buffer).
func buildCompactPostingTable(
	ctx context.Context,
	docs []*entry.Entry,
	entityNames map[string][]string,
	publicCount uint32,
	bitsetThresh uint32,
	bitsetWords int,
	dirShift uint8,
	histShift uint8,
	hasAnchor bool,
	pairBuf *[]uint64,
	scanFn func(s string, emit func(key uint32)),
) (invPostingTable, bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return invPostingTable{}, false, nil
	}
	if len(docs) == 0 {
		return invPostingTable{publicCount: publicCount, hasAnchor: hasAnchor, dirShift: dirShift}, true, nil
	}

	// Pass 0: zero-allocation histogram & total pair count across 256 contiguous key bins.
	var hist [256]uint32
	var totalPairs uint64
	var tBuf [32]string
	countEmit := func(k uint32) {
		hist[k>>histShift]++
		totalPairs++
	}
	for i, e := range docs {
		if i&255 == 0 && ctx != nil && ctx.Err() != nil {
			return invPostingTable{}, false, nil
		}
		for _, s := range memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, entityNames) {
			if len(s) < 2 {
				continue
			}
			scanFn(s, countEmit)
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return invPostingTable{}, false, nil
	}
	if totalPairs == 0 {
		return invPostingTable{publicCount: publicCount, hasAnchor: hasAnchor, dirShift: dirShift}, true, nil
	}

	// Group contiguous histogram bins into bounded chunks (<= invMaxPairChunk pairs each).
	var ranges []keyBinRange
	var maxChunk uint32
	curLo := uint32(0)
	curCnt := uint32(0)
	for b := uint32(0); b < 256; b++ {
		c := hist[b]
		if c == 0 {
			continue
		}
		if curCnt > 0 && curCnt+c > invMaxPairChunk {
			ranges = append(ranges, keyBinRange{loBin: curLo, hiBin: b, count: curCnt})
			if curCnt > maxChunk {
				maxChunk = curCnt
			}
			curLo = b
			curCnt = c
		} else {
			if curCnt == 0 {
				curLo = b
			}
			curCnt += c
		}
	}
	if curCnt > 0 {
		ranges = append(ranges, keyBinRange{loBin: curLo, hiBin: 256, count: curCnt})
		if curCnt > maxChunk {
			maxChunk = curCnt
		}
	}

	// Reuse ONE bounded pair buffer across all contiguous key chunks and tables.
	if cap(*pairBuf) < int(maxChunk) {
		allocCap := int(maxChunk)
		if len(docs) >= 8192 && allocCap < invMaxPairChunk {
			allocCap = invMaxPairChunk
		}
		*pairBuf = make([]uint64, 0, allocCap)
	}
	buf := (*pairBuf)[:0]
	var entries []invCompactEntry
	var multi []invMultiMeta
	var postings []byte
	var bitsets []uint64
	var processedPairs uint64

	var curDocID uint32
	var curAnchor bool
	var curLoBin, curHiBin uint32
	var curAllBins bool
	collectEmit := func(k uint32) {
		if !curAllBins {
			bin := k >> histShift
			if bin < curLoBin || bin >= curHiBin {
				return
			}
		}
		buf = append(buf, packPair(k, curDocID, curAnchor))
	}

	for rngIdx, rng := range ranges {
		if ctx != nil && ctx.Err() != nil {
			return invPostingTable{}, false, nil
		}
		buf = buf[:0]
		curAllBins = len(ranges) == 1
		curLoBin = rng.loBin
		curHiBin = rng.hiBin
		for i, e := range docs {
			if i&255 == 0 && ctx != nil && ctx.Err() != nil {
				return invPostingTable{}, false, nil
			}
			curDocID = uint32(i)
			curAnchor = false
			for _, s := range memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, entityNames) {
				if len(s) < 2 {
					continue
				}
				scanFn(s, collectEmit)
			}
		}
		if ctx != nil && ctx.Err() != nil {
			return invPostingTable{}, false, nil
		}

		// In-place sort (zero extra allocations).
		slices.Sort(buf)
		if ctx != nil && ctx.Err() != nil {
			return invPostingTable{}, false, nil
		}

		// First linear pass over sorted chunk: count unique keys, multi terms, exact posting bytes, bitsets.
		chunkKeys := 0
		chunkMulti := 0
		chunkPostBytes := 0
		chunkBitsets := 0
		n := len(buf)
		for i := 0; i < n; {
			k, firstDoc, firstAnc := unpackPair(buf[i])
			df := uint32(1)
			prevDoc := firstDoc
			v0 := firstDoc
			if hasAnchor {
				v0 <<= 1
				if firstAnc {
					v0 |= 1
				}
			}
			bLen := uvarintLen(v0)
			i++
			for i < n {
				k2, d2, anc2 := unpackPair(buf[i])
				if k2 != k {
					break
				}
				if d2 != prevDoc {
					delta := d2 - prevDoc
					prevDoc = d2
					df++
					v := delta
					if hasAnchor {
						v <<= 1
						if anc2 {
							v |= 1
						}
					}
					bLen += uvarintLen(v)
				}
				i++
			}
			chunkKeys++
			if df >= 2 {
				chunkMulti++
				if df >= bitsetThresh {
					chunkBitsets++
				} else {
					chunkPostBytes += int(bLen)
				}
			}
		}

		processedPairs += uint64(rng.count)
		isLastChunk := rngIdx == len(ranges)-1
		estCap := func(curLen, need int) int {
			minNeed := curLen + need
			if isLastChunk || processedPairs == 0 || processedPairs >= totalPairs {
				return minNeed
			}
			est := int(uint64(minNeed) * totalPairs / processedPairs)
			est += est/12 + 64
			if est < minNeed {
				return minNeed
			}
			return est
		}
		if uint64(len(multi))+uint64(chunkMulti) > invMaxMultiEntriesHard {
			return invPostingTable{}, false, fmt.Errorf("%w: multi entries %d exceeds %d",
				errInvIndexLimitExceeded, uint64(len(multi))+uint64(chunkMulti), invMaxMultiEntriesHard)
		}
		if uint64(len(postings))+uint64(chunkPostBytes) > invMaxPostingBytesLimit {
			return invPostingTable{}, false, fmt.Errorf("%w: postings bytes %d exceeds %d",
				errInvIndexLimitExceeded, uint64(len(postings))+uint64(chunkPostBytes), invMaxPostingBytesLimit)
		}
		bsBaseIdx := len(bitsets) / max(bitsetWords, 1)
		if uint64(bsBaseIdx)+uint64(chunkBitsets) > invMaxBitsetsHard {
			return invPostingTable{}, false, fmt.Errorf("%w: bitsets %d exceeds %d",
				errInvIndexLimitExceeded, uint64(bsBaseIdx)+uint64(chunkBitsets), invMaxBitsetsHard)
		}
		if cap(entries)-len(entries) < chunkKeys {
			next := make([]invCompactEntry, len(entries), estCap(len(entries), chunkKeys))
			copy(next, entries)
			entries = next
		}
		if cap(multi)-len(multi) < chunkMulti {
			next := make([]invMultiMeta, len(multi), estCap(len(multi), chunkMulti))
			copy(next, multi)
			multi = next
		}
		postBase := len(postings)
		if chunkPostBytes > 0 {
			if cap(postings)-len(postings) < chunkPostBytes {
				nextCap := estCap(len(postings), chunkPostBytes)
				if uint64(nextCap) > invMaxPostingBytesLimit {
					nextCap = int(invMaxPostingBytesLimit)
				}
				next := make([]byte, len(postings), nextCap)
				copy(next, postings)
				postings = next
			}
			postings = postings[:postBase+chunkPostBytes]
		}
		if chunkBitsets > 0 {
			bsNeed := chunkBitsets * bitsetWords
			bsOldLen := len(bitsets)
			if cap(bitsets)-len(bitsets) < bsNeed {
				next := make([]uint64, len(bitsets), bsOldLen+bsNeed)
				copy(next, bitsets)
				bitsets = next
			}
			bitsets = bitsets[:bsOldLen+bsNeed]
			clear(bitsets[bsOldLen:])
		}
		postOff := postBase
		curBS := bsBaseIdx

		// Second linear pass over sorted chunk: emit compact entries, multi meta, varint postings, bitsets.
		for i := 0; i < n; {
			start := i
			k, firstDoc, firstAnc := unpackPair(buf[i])
			df := uint32(1)
			dfPub := uint32(0)
			if firstDoc < publicCount {
				dfPub = 1
			}
			prevDoc := firstDoc
			i++
			for i < n {
				k2, d2, _ := unpackPair(buf[i])
				if k2 != k {
					break
				}
				if d2 != prevDoc {
					prevDoc = d2
					df++
					if d2 < publicCount {
						dfPub++
					}
				}
				i++
			}

			if df == 1 {
				payload := firstDoc
				if hasAnchor {
					payload <<= 1
					if firstAnc {
						payload |= 1
					}
				}
				entries = append(entries, invCompactEntry{key: k, val: invInlineFlag | payload})
				continue
			}

			mIdx := uint32(len(multi))
			entries = append(entries, invCompactEntry{key: k, val: mIdx})

			if df >= bitsetThresh {
				multi = append(multi, invMultiMeta{
					dfPublic: dfPub,
					dfTotal:  df,
					offset:   invBitsetFlag | uint32(curBS),
				})
				bsWordOff := curBS * bitsetWords
				lastDoc := ^uint32(0)
				for j := start; j < i; j++ {
					_, d, _ := unpackPair(buf[j])
					if d == lastDoc {
						continue
					}
					lastDoc = d
					bitsets[bsWordOff+int(d>>6)] |= uint64(1) << (d & 63)
				}
				curBS++
			} else {
				multi = append(multi, invMultiMeta{
					dfPublic: dfPub,
					dfTotal:  df,
					offset:   uint32(postOff),
				})
				lastDoc := ^uint32(0)
				for j := start; j < i; j++ {
					_, d, anc := unpackPair(buf[j])
					if d == lastDoc {
						continue
					}
					var delta uint32
					if lastDoc == ^uint32(0) {
						delta = d
					} else {
						delta = d - lastDoc
					}
					lastDoc = d
					v := delta
					if hasAnchor {
						v <<= 1
						if anc {
							v |= 1
						}
					}
					postOff += binary.PutUvarint(postings[postOff:], uint64(v))
				}
			}
		}
	}

	if ctx != nil && ctx.Err() != nil {
		return invPostingTable{}, false, nil
	}

	// Build 12-bit prefix directory (16 KB) for O(log(N/4096)) lookup.
	dir := make([]uint32, invDirBuckets+1)
	for i := range entries {
		dir[(entries[i].key>>dirShift)+1]++
	}
	for b := 1; b <= invDirBuckets; b++ {
		dir[b] += dir[b-1]
	}

	return invPostingTable{
		entries:     entries,
		multi:       multi,
		dir:         dir,
		dirShift:    dirShift,
		postings:    postings,
		bitsets:     bitsets,
		bitsetWords: bitsetWords,
		publicCount: publicCount,
		hasAnchor:   hasAnchor,
	}, true, nil
}

// buildFrequentASCIIWords uses Misra-Gries heavy-hitter sketching (bounded to
// <= 2048 candidates, ~150 KB peak) followed by an exact verification pass to
// construct bitsets only for high-DF >=4-char ASCII words.
func buildFrequentASCIIWords(
	ctx context.Context,
	docs []*entry.Entry,
	entityNames map[string][]string,
	publicCount uint32,
	minDF uint32,
	bitsetWords int,
) (invWordTable, bool) {
	if ctx != nil && ctx.Err() != nil {
		return invWordTable{}, false
	}
	if uint32(len(docs)) < minDF {
		return invWordTable{}, true
	}

	const maxSketch = 2048
	sketch := make(map[string]*int, maxSketch)
	var tBuf [32]string
	var wordBuf [invWordMaxLen]byte
	addWord := func(w []byte) {
		if ptr, ok := sketch[string(w)]; ok {
			*ptr++
			return
		}
		if len(sketch) < maxSketch {
			v := 1
			sketch[string(w)] = &v
			return
		}
		for k, ptr := range sketch {
			if *ptr <= 1 {
				delete(sketch, k)
			} else {
				*ptr--
			}
		}
	}
	step := 1
	if len(docs) >= 4096 {
		step = 8
	}
	for i := 0; i < len(docs); i += step {
		if (i/step)&255 == 0 && ctx != nil && ctx.Err() != nil {
			return invWordTable{}, false
		}
		for _, s := range memsrc.ExtractRecallMatchText(tBuf[:0], docs[i], nil, nil, entityNames) {
			if len(s) >= invWordMinLen {
				scanASCIIWordsOnly(s, &wordBuf, nil, addWord)
			}
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return invWordTable{}, false
	}
	if len(sketch) == 0 {
		return invWordTable{}, true
	}

	// Exact DF counting over the <= 2048 candidate words.
	type candWord struct {
		dfPub   uint32
		dfTotal uint32
		prevDoc uint32
	}
	exact := make(map[string]*candWord, len(sketch))
	for k := range sketch {
		exact[k] = &candWord{}
	}
	sketch = nil

	var curDocStamp uint32
	var curIsPublic bool
	countWord := func(w []byte) {
		cw, ok := exact[string(w)]
		if !ok || cw.prevDoc == curDocStamp {
			return
		}
		cw.prevDoc = curDocStamp
		cw.dfTotal++
		if curIsPublic {
			cw.dfPub++
		}
	}
	for i, e := range docs {
		if i&255 == 0 && ctx != nil && ctx.Err() != nil {
			return invWordTable{}, false
		}
		curDocStamp = uint32(i) + 1
		curIsPublic = uint32(i) < publicCount
		for _, s := range memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, entityNames) {
			if len(s) >= invWordMinLen {
				scanASCIIWordsOnly(s, &wordBuf, nil, countWord)
			}
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return invWordTable{}, false
	}

	kept := 0
	arenaBytes := 0
	for k, cw := range exact {
		if cw.dfTotal >= minDF {
			kept++
			arenaBytes += len(k)
		}
	}
	if kept == 0 {
		return invWordTable{}, true
	}

	sz := nextPow2((kept*10)/6 + 1)
	slots := make([]invWordSlot, sz)
	mask := uint32(sz - 1)
	keyArena := make([]byte, 0, arenaBytes)
	bitsets := make([]uint64, kept*bitsetWords)
	var bsIdx uint32
	for k, cw := range exact {
		if cw.dfTotal < minDF {
			continue
		}
		off := uint32(len(keyArena))
		keyArena = append(keyArena, k...)
		h := fnv1a(k)
		pos := uint32(h) & mask
		for slots[pos].hash != 0 {
			pos = (pos + 1) & mask
		}
		slots[pos] = invWordSlot{
			hash:      h,
			keyOff:    off,
			keyLen:    uint16(len(k)),
			dfPublic:  cw.dfPub,
			dfTotal:   cw.dfTotal,
			bitsetIdx: bsIdx,
		}
		bsIdx++
	}
	exact = nil

	tbl := invWordTable{
		slots:       slots,
		mask:        mask,
		keyArena:    keyArena,
		bitsets:     bitsets,
		bitsetWords: bitsetWords,
	}

	// Populate bitsets for kept high-DF words.
	var curWordDocID uint32
	setBit := func(w []byte) { tbl.setWordBit(w, curWordDocID) }
	for i, e := range docs {
		if i&255 == 0 && ctx != nil && ctx.Err() != nil {
			return invWordTable{}, false
		}
		curWordDocID = uint32(i)
		for _, s := range memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, entityNames) {
			if len(s) >= invWordMinLen {
				scanASCIIWordsOnly(s, &wordBuf, nil, setBit)
			}
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return invWordTable{}, false
	}
	return tbl, true
}

// buildRecallLiveIndexCtx builds the compact zero-pointer inverted index for st
// sequentially per sub-table while honoring ctx cancellation per 256-entry batch.
func buildRecallLiveIndexCtx(
	ctx context.Context,
	st *store.State,
	entityNames map[string][]string,
	excluded excludedContactSet,
	snapSeq, deltaGen, buildGen uint64,
) *recallLiveInvertedIndex {
	return buildRecallLiveIndexCtxWithSpaces(ctx, st, entityNames, excluded, nil, snapSeq, deltaGen, buildGen)
}

func buildRecallLiveIndexCtxWithSpaces(
	ctx context.Context,
	st *store.State,
	entityNames map[string][]string,
	excluded excludedContactSet,
	spaceDomains map[string]string,
	snapSeq, deltaGen, buildGen uint64,
) *recallLiveInvertedIndex {
	idx, _ := buildRecallLiveIndexCtxErrWithSpaces(ctx, st, entityNames, excluded, spaceDomains, snapSeq, deltaGen, buildGen)
	return idx
}

func buildRecallLiveIndexCtxErr(
	ctx context.Context,
	st *store.State,
	entityNames map[string][]string,
	excluded excludedContactSet,
	snapSeq, deltaGen, buildGen uint64,
) (*recallLiveInvertedIndex, error) {
	return buildRecallLiveIndexCtxErrWithSpaces(ctx, st, entityNames, excluded, nil, snapSeq, deltaGen, buildGen)
}

func buildRecallLiveIndexCtxErrWithSpaces(
	ctx context.Context,
	st *store.State,
	entityNames map[string][]string,
	excluded excludedContactSet,
	spaceDomains map[string]string,
	snapSeq, deltaGen, buildGen uint64,
) (*recallLiveInvertedIndex, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}
	idx := &recallLiveInvertedIndex{
		baseState:      st,
		snapSeq:        snapSeq,
		deltaGen:       deltaGen,
		buildGen:       buildGen,
		spaceDomainsFP: memsrc.SpaceDomainsFingerprint(spaceDomains),
		excluded:       excluded,
		entityNames:    entityNames,
	}
	if st == nil || len(st.Entries) == 0 {
		return idx, nil
	}

	pubDocs := make([]*entry.Entry, 0, len(st.Entries))
	var privDocs []*entry.Entry
	var clusterEntries []*entry.Entry
	scanned := 0
	for _, e := range st.Entries {
		if scanned&255 == 0 && ctx != nil && ctx.Err() != nil {
			return nil, nil
		}
		scanned++
		if e != nil && len(e.Members) > 0 {
			clusterEntries = append(clusterEntries, e)
		}
		cls, ok := liveEligibleEntryClassWithSpaces(st, e, entityNames, excluded, spaceDomains, true)
		if !ok {
			continue
		}
		if cls != memsrc.RecallPrivacyOwnerPrivate && memsrc.IsKnownPublicRecallDomain(e.Domain) {
			pubDocs = append(pubDocs, e)
		} else {
			privDocs = append(privDocs, e)
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}
	idx.clusterEntries = clusterEntries

	totalCount := uint64(len(pubDocs)) + uint64(len(privDocs))
	if totalCount > invMaxDocsLimit {
		return nil, fmt.Errorf("%w: document count %d exceeds %d", errInvIndexLimitExceeded, totalCount, invMaxDocsLimit)
	}

	sort.Slice(pubDocs, func(i, j int) bool { return pubDocs[i].ID < pubDocs[j].ID })
	sort.Slice(privDocs, func(i, j int) bool { return privDocs[i].ID < privDocs[j].ID })

	publicCount := uint32(len(pubDocs))
	docs := append(pubDocs, privDocs...)
	totalDocs := uint32(len(docs))
	idx.docs = docs
	idx.publicCount = publicCount
	idx.totalDocs = totalDocs
	if totalDocs == 0 {
		return idx, nil
	}

	flags := make([]uint8, totalDocs)
	idSz := nextPow2((int(totalDocs)*10)/6 + 1)
	idSlots := make([]uint32, idSz)
	idMask := uint32(idSz - 1)
	for i, e := range docs {
		var f uint8
		if e.Status == entry.Stable {
			f |= invFlagStable
		}
		if e.Pinned || e.User != nil {
			f |= invFlagPinned
		}
		if uint32(i) >= publicCount {
			f |= invFlagPrivate
		}
		flags[i] = f
		pos := uint32(fnv1a(e.ID)) & idMask
		for idSlots[pos] != 0 {
			pos = (pos + 1) & idMask
		}
		idSlots[pos] = uint32(i) + 1
	}
	idx.docFlags = flags
	idx.idSlots = idSlots
	idx.idMask = idMask

	bitsetWords := (int(totalDocs) + 63) / 64
	bitsetThresh := uint32(512)
	if t := totalDocs / 16; t > bitsetThresh {
		bitsetThresh = t
	}
	wordMinDF := invWordMinDFBase
	if t := totalDocs / 32; t > wordMinDF {
		wordMinDF = t
	}

	// Build each compact sub-table sequentially reusing ONE bounded pair buffer
	// (<= ~4 MiB) so transient build allocations never stack.
	var pairBuf []uint64
	var ok bool
	var err error
	idx.cjkBigrams, ok, err = buildCompactPostingTable(ctx, docs, entityNames, publicCount, bitsetThresh, bitsetWords, 18, 22, false, &pairBuf, scanCJKOnly)
	if !ok {
		return nil, err
	}
	idx.asciiTrigrams, ok, err = buildCompactPostingTable(ctx, docs, entityNames, publicCount, bitsetThresh, bitsetWords, 12, 16, false, &pairBuf, scanASCIITrigramsOnly)
	if !ok {
		return nil, err
	}
	var shortWordBuf [invWordMaxLen]byte
	idx.asciiShort, ok, err = buildCompactPostingTable(ctx, docs, entityNames, publicCount, bitsetThresh, bitsetWords, 6, 10, false, &pairBuf, func(s string, emit func(uint32)) {
		scanASCIIWordsOnly(s, &shortWordBuf, emit, nil)
	})
	if !ok {
		return nil, err
	}
	pairBuf = nil
	idx.asciiWords, ok = buildFrequentASCIIWords(ctx, docs, entityNames, publicCount, wordMinDF, bitsetWords)
	if !ok {
		return nil, nil
	}
	return idx, nil
}

func excludedContactSetsEqual(a, b excludedContactSet) bool {
	return maps.Equal(a, b)
}

func entityNameLookupsEqual(a, b map[string][]string) bool {
	return maps.EqualFunc(a, b, slices.Equal)
}

func (idx *recallLiveInvertedIndex) diffForState(
	ctx context.Context,
	st *store.State,
	excluded excludedContactSet,
	entityNames map[string][]string,
) (*liveIndexStateDiff, bool) {
	if ctx != nil && ctx.Err() != nil {
		return nil, false
	}
	idx.diffMu.Lock()
	if c := idx.diffCache; c != nil && c.targetState == st &&
		excludedContactSetsEqual(c.excluded, excluded) &&
		entityNameLookupsEqual(c.entityNames, entityNames) {
		idx.diffMu.Unlock()
		return c, true
	}
	idx.diffMu.Unlock()

	excludedSame := excludedContactSetsEqual(idx.excluded, excluded)
	entitySame := entityNameLookupsEqual(idx.entityNames, entityNames)

	var suppressed []uint32
	var changed []*entry.Entry
	supSeen := map[uint32]struct{}{}
	addSup := func(d uint32) {
		if _, ok := supSeen[d]; !ok {
			supSeen[d] = struct{}{}
			suppressed = append(suppressed, d)
		}
	}

	if st == nil {
		suppressed = make([]uint32, len(idx.docs))
		for i := range idx.docs {
			suppressed[i] = uint32(i)
		}
	} else {
		var baseEntries map[string]*entry.Entry
		if idx.baseState != nil {
			baseEntries = idx.baseState.Entries
		}
		if st == idx.baseState && excludedSame && entitySame {
			// Exact match; nothing changed.
		} else if !entitySame {
			scanned := 0
			for id, cur := range st.Entries {
				if scanned&255 == 0 && ctx != nil && ctx.Err() != nil {
					return nil, false
				}
				scanned++
				if cur == nil {
					continue
				}
				if oldDoc, ok := idx.lookupDocID(id); ok {
					addSup(oldDoc)
				}
				changed = append(changed, cur)
			}
			for i, e := range idx.docs {
				if i&255 == 0 && ctx != nil && ctx.Err() != nil {
					return nil, false
				}
				if st.Entries[e.ID] == nil {
					addSup(uint32(i))
				}
			}
		} else {
			unchanged := 0
			replaced := 0
			scanned := 0
			for id, cur := range st.Entries {
				if scanned&255 == 0 && ctx != nil && ctx.Err() != nil {
					return nil, false
				}
				scanned++
				if basePtr, ok := baseEntries[id]; ok {
					if basePtr == cur {
						unchanged++
						if !excludedSame && cur != nil {
							if oldDoc, wasIdx := idx.lookupDocID(id); wasIdx {
								if excluded.matchEntry(cur) {
									addSup(oldDoc)
								}
							} else if !excluded.matchEntry(cur) && idx.excluded.matchEntry(cur) {
								changed = append(changed, cur)
							}
						}
						continue
					}
					replaced++
				}
				if oldDoc, wasIdx := idx.lookupDocID(id); wasIdx {
					addSup(oldDoc)
				}
				if cur != nil {
					changed = append(changed, cur)
				}
			}
			if unchanged+replaced < len(baseEntries) {
				for i, e := range idx.docs {
					if i&255 == 0 && ctx != nil && ctx.Err() != nil {
						return nil, false
					}
					if st.Entries[e.ID] != e {
						addSup(uint32(i))
					}
				}
			}
			// Re-evaluate cluster parents whose pointer stayed identical while any
			// direct member changed pointer or contact-exclusion status.
			if len(idx.clusterEntries) > 0 {
				for i, p := range idx.clusterEntries {
					if i&255 == 0 && ctx != nil && ctx.Err() != nil {
						return nil, false
					}
					if p == nil || st.Entries[p.ID] != p {
						continue
					}
					memberChanged := false
					for _, mid := range p.Members {
						baseMem := baseEntries[mid]
						curMem := st.Entries[mid]
						if baseMem != curMem {
							memberChanged = true
							break
						}
						if !excludedSame && curMem != nil &&
							excluded.matchEntry(curMem) != idx.excluded.matchEntry(curMem) {
							memberChanged = true
							break
						}
					}
					if !memberChanged {
						continue
					}
					oldDoc, wasIdx := idx.lookupDocID(p.ID)
					if wasIdx {
						addSup(oldDoc)
					}
					alreadyAdded := !excludedSame && !wasIdx && !excluded.matchEntry(p) && idx.excluded.matchEntry(p)
					if !alreadyAdded {
						changed = append(changed, p)
					}
				}
			}
		}
	}

	diff := &liveIndexStateDiff{
		targetState:    st,
		excluded:       excluded,
		entityNames:    entityNames,
		suppressed:     suppressed,
		changedEntries: changed,
	}
	idx.diffMu.Lock()
	idx.diffCache = diff
	idx.diffMu.Unlock()
	return diff, true
}

// ---------- Query Execution ----------

type invTokenMode uint8

const (
	invModeMissing    invTokenMode = iota
	invModeExactTable              // exact slot in cjkBigrams or asciiShort
	invModeVerified                // verified doc list + optional wordBitset
)

type invVerifiedDoc struct {
	docID uint32
}

type invResolvedToken struct {
	mode               invTokenMode
	tokLower           string
	needBoundary       bool
	isASCII            bool
	table              *invPostingTable
	slot               invTermSlot
	hasWordBS          bool
	wordSlot           invWordSlot
	verified           []invVerifiedDoc // docs NOT in wordBS (already excludes suppressed)
	invDF              int              // exact DF within inv
	includesSuppressed bool             // true only for invModeExactTable before suppression subtraction
}

func bitsetTest(bs []uint64, bsBase int, docID uint32) bool {
	return (bs[bsBase+int(docID>>6)] & (uint64(1) << (docID & 63))) != 0
}

func forEachBitsetDoc(
	bitsets []uint64,
	bsBase, bsWords int,
	docLimit uint32,
	fn func(docID uint32),
) {
	maxWord := (int(docLimit) + 63) / 64
	if maxWord > bsWords {
		maxWord = bsWords
	}
	for w := 0; w < maxWord; w++ {
		word := bitsets[bsBase+w]
		for word != 0 {
			bit := bits.TrailingZeros64(word)
			word &= word - 1
			d := uint32(w*64 + bit)
			if d >= docLimit {
				return
			}
			fn(d)
		}
	}
}

func forEachPosting(
	tbl *invPostingTable,
	slot invTermSlot,
	docLimit uint32,
	fn func(docID uint32, inAnchor bool),
) {
	if slot.isInline {
		if slot.inlineDoc < docLimit {
			fn(slot.inlineDoc, slot.inlineAnc)
		}
		return
	}
	if slot.isBitset() {
		forEachBitsetDoc(tbl.bitsets, slot.bitsetIndex()*tbl.bitsetWords, tbl.bitsetWords, docLimit, func(d uint32) {
			fn(d, false)
		})
		return
	}
	count := int(slot.dfTotal)
	p := tbl.postings[slot.offset:]
	var docID uint32
	pos := 0
	for k := 0; k < count; k++ {
		v, n := binary.Uvarint(p[pos:])
		if n <= 0 {
			return
		}
		pos += n
		var delta uint32
		var inAnchor bool
		if tbl.hasAnchor {
			inAnchor = (v & 1) != 0
			delta = uint32(v >> 1)
		} else {
			delta = uint32(v)
		}
		if k == 0 {
			docID = delta
		} else {
			docID += delta
		}
		if docID >= docLimit {
			return
		}
		fn(docID, inAnchor)
	}
}

func forEachWordBitset(
	tbl *invWordTable,
	slot invWordSlot,
	docLimit uint32,
	fn func(docID uint32),
) {
	forEachBitsetDoc(tbl.bitsets, int(slot.bitsetIdx)*tbl.bitsetWords, tbl.bitsetWords, docLimit, fn)
}

func singleTokenMatchInSlice(texts []string, tokLower string, isASCII, needBoundary bool) bool {
	tlen := len(tokLower)
	for _, hay := range texts {
		if len(hay) < tlen {
			continue
		}
		if !isASCII {
			if strings.Contains(hay, tokLower) {
				return true
			}
			continue
		}
		b0 := tokLower[0]
		b1 := tokLower[1]
		for i, limit := 0, len(hay)-tlen; i <= limit; i++ {
			if lowerASCIIByte(hay[i]) != b0 || lowerASCIIByte(hay[i+1]) != b1 {
				continue
			}
			end := i + tlen
			if needBoundary && ((i > 0 && isInvASCIIAlphaNum(hay[i-1])) || (end < len(hay) && isInvASCIIAlphaNum(hay[end]))) {
				continue
			}
			ok := true
			for k := 2; k < tlen; k++ {
				if lowerASCIIByte(hay[i+k]) != tokLower[k] {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	return false
}

func matchSingleTokenInDoc(
	e *entry.Entry,
	entityNames map[string][]string,
	tokLower string,
	isASCII, needBoundary bool,
	tBuf []string,
) bool {
	texts := memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, entityNames)
	return singleTokenMatchInSlice(texts, tokLower, isASCII, needBoundary)
}

type invKeyRef struct {
	tbl  *invPostingTable
	slot invTermSlot
	df   int
}

func intersectSortedDocIDs(a, b []uint32, out []uint32) []uint32 {
	out = out[:0]
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			out = append(out, a[i])
			i++
			j++
		} else if a[i] < b[j] {
			i++
		} else {
			j++
		}
	}
	return out
}

func decodePostingsToSlice(tbl *invPostingTable, slot invTermSlot, docLimit uint32, dst []uint32) []uint32 {
	dst = dst[:0]
	forEachPosting(tbl, slot, docLimit, func(d uint32, _ bool) {
		dst = append(dst, d)
	})
	return dst
}

func (idx *recallLiveInvertedIndex) resolveToken(
	ctx context.Context,
	rawTok string,
	allowLife bool,
	suppressed map[uint32]struct{},
	tBuf []string,
) invResolvedToken {
	tok := strings.ToLower(rawTok)
	if len(tok) < 2 || idx == nil || idx.docLimit(allowLife) == 0 {
		return invResolvedToken{mode: invModeMissing, tokLower: tok}
	}
	docLimit := idx.docLimit(allowLife)
	isASCII := isInvAllASCII(tok)
	needBoundary := isASCII && len(tok) <= 3 && isInvPureASCIIWord(tok)

	// 1. Exact 2-rune CJK bigram -> O(1) lookup, zero verification.
	if !isASCII && len(tok) == 6 {
		r0, n0 := utf8.DecodeRuneInString(tok)
		r1, n1 := utf8.DecodeRuneInString(tok[n0:])
		if n0 == 3 && n1 == 3 && r0 >= invCJKStart && r0 <= invCJKEnd && r1 >= invCJKStart && r1 <= invCJKEnd {
			slot, ok := idx.cjkBigrams.lookup(cjkBigramKey(r0, r1))
			if !ok || slot.df(allowLife) == 0 {
				return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: false}
			}
			return invResolvedToken{
				mode:               invModeExactTable,
				tokLower:           tok,
				isASCII:            false,
				table:              &idx.cjkBigrams,
				slot:               slot,
				invDF:              slot.df(allowLife),
				includesSuppressed: true,
			}
		}
	}

	// 2. Exact 2..3-byte pure [a-z0-9] word-boundary token -> O(1) lookup, zero verification.
	if needBoundary {
		if key, ok := asciiShortKeyBytes(tok); ok {
			slot, found := idx.asciiShort.lookup(key)
			if !found || slot.df(allowLife) == 0 {
				return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: true, needBoundary: true}
			}
			return invResolvedToken{
				mode:               invModeExactTable,
				tokLower:           tok,
				needBoundary:       true,
				isASCII:            true,
				table:              &idx.asciiShort,
				slot:               slot,
				invDF:              slot.df(allowLife),
				includesSuppressed: true,
			}
		}
	}

	// 3. Extract all indexable keys (CJK bigrams + printable non-space ASCII trigrams).
	var keyRefs [32]invKeyRef
	nKeys := 0
	addKey := func(tbl *invPostingTable, k uint32) bool {
		slot, ok := tbl.lookup(k)
		if !ok || slot.df(allowLife) == 0 {
			return false
		}
		for j := 0; j < nKeys; j++ {
			if keyRefs[j].tbl == tbl && keyRefs[j].slot.key == slot.key {
				return true
			}
		}
		if nKeys < len(keyRefs) {
			keyRefs[nKeys] = invKeyRef{tbl: tbl, slot: slot, df: slot.df(allowLife)}
			nKeys++
		}
		return true
	}

	triRun := 0
	var bPrev2, bPrev1 byte
	prevCJK := int32(-1)
	for i := 0; i < len(tok); {
		b := tok[i]
		if b < 0x80 {
			prevCJK = -1
			if isPrintableNonSpaceASCII(b) {
				triRun++
				if triRun >= 3 {
					if !addKey(&idx.asciiTrigrams, uint32(bPrev2)<<16|uint32(bPrev1)<<8|uint32(b)) {
						return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: isASCII}
					}
				}
				bPrev2 = bPrev1
				bPrev1 = b
			} else {
				triRun = 0
			}
			i++
			continue
		}
		triRun = 0
		r, sz := utf8.DecodeRuneInString(tok[i:])
		if r >= invCJKStart && r <= invCJKEnd {
			cur := int32(r - invCJKStart)
			if prevCJK >= 0 {
				if !addKey(&idx.cjkBigrams, (uint32(prevCJK)<<15)|uint32(cur)) {
					return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: isASCII}
				}
			}
			prevCJK = cur
		} else {
			prevCJK = -1
		}
		if sz <= 0 {
			sz = 1
		}
		i += sz
	}

	// 4. Exotic token with zero indexable keys (e.g. "a b" or non-CJK Unicode entity).
	if nKeys == 0 {
		var verified []invVerifiedDoc
		for d := uint32(0); d < docLimit; d++ {
			if d&255 == 0 && ctx != nil && ctx.Err() != nil {
				return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: isASCII}
			}
			if suppressed != nil {
				if _, skip := suppressed[d]; skip {
					continue
				}
			}
			if matchSingleTokenInDoc(idx.docs[d], idx.entityNames, tok, isASCII, needBoundary, tBuf) {
				verified = append(verified, invVerifiedDoc{docID: d})
			}
		}
		if len(verified) == 0 {
			return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: isASCII}
		}
		return invResolvedToken{
			mode:         invModeVerified,
			tokLower:     tok,
			needBoundary: needBoundary,
			isASCII:      isASCII,
			verified:     verified,
			invDF:        len(verified),
		}
	}

	// 5. Check optional frequent-word bitset W (exact subset of TrueMatches).
	var hasWordBS bool
	var wordSlot invWordSlot
	wordCount := 0
	var wordBSBase int
	if isASCII && len(tok) >= invWordMinLen && len(tok) <= invWordMaxLen && isInvPureASCIIWord(tok) {
		if ws, ok := idx.asciiWords.lookup(tok); ok && ws.df(allowLife) > 0 {
			hasWordBS = true
			wordSlot = ws
			wordCount = ws.df(allowLife)
			wordBSBase = int(ws.bitsetIdx) * idx.asciiWords.bitsetWords
			if suppressed != nil {
				for d := range suppressed {
					if d < docLimit && bitsetTest(idx.asciiWords.bitsets, wordBSBase, d) {
						wordCount--
					}
				}
			}
		}
	}

	refs := keyRefs[:nKeys]
	for i := 1; i < len(refs); i++ {
		cur := refs[i]
		j := i - 1
		for j >= 0 && refs[j].df > cur.df {
			refs[j+1] = refs[j]
			j--
		}
		refs[j+1] = cur
	}

	maxIntersect := len(refs)
	if maxIntersect > 4 {
		maxIntersect = 4
	}
	// Bitset storage is chosen by dfTotal, whereas refs is sorted by df(allowLife).
	// Never infer storage type from sort order: use word-wise bitset AND only when
	// every intersected slot is a bitset; otherwise drive from the smallest-df
	// non-bitset slot and intersect each remaining slot according to its own type.
	driverIdx := -1
	for k := 0; k < maxIntersect; k++ {
		if !refs[k].slot.isBitset() {
			driverIdx = k
			break
		}
	}
	var cands []uint32
	if driverIdx < 0 {
		bsWords := refs[0].tbl.bitsetWords
		maxWord := (int(docLimit) + 63) / 64
		if maxWord > bsWords {
			maxWord = bsWords
		}
		for w := 0; w < maxWord; w++ {
			acc := refs[0].tbl.bitsets[refs[0].slot.bitsetIndex()*bsWords+w]
			for k := 1; k < maxIntersect && acc != 0; k++ {
				acc &= refs[k].tbl.bitsets[refs[k].slot.bitsetIndex()*refs[k].tbl.bitsetWords+w]
			}
			if hasWordBS {
				acc &^= idx.asciiWords.bitsets[wordBSBase+w]
			}
			for acc != 0 {
				bit := bits.TrailingZeros64(acc)
				acc &= acc - 1
				d := uint32(w*64 + bit)
				if d >= docLimit {
					break
				}
				cands = append(cands, d)
			}
		}
	} else {
		driver := refs[driverIdx]
		cands = decodePostingsToSlice(driver.tbl, driver.slot, docLimit, make([]uint32, 0, driver.df))
		var scratch, tmp []uint32
		for k := 0; k < maxIntersect && len(cands) > 0; k++ {
			if k == driverIdx {
				continue
			}
			r := refs[k]
			if r.slot.isBitset() {
				bsBase := r.slot.bitsetIndex() * r.tbl.bitsetWords
				n := 0
				for _, d := range cands {
					if bitsetTest(r.tbl.bitsets, bsBase, d) {
						cands[n] = d
						n++
					}
				}
				cands = cands[:n]
			} else {
				scratch = decodePostingsToSlice(r.tbl, r.slot, docLimit, scratch)
				tmp = intersectSortedDocIDs(cands, scratch, tmp)
				cands, tmp = tmp, cands
			}
		}
	}

	var verified []invVerifiedDoc
	for _, d := range cands {
		if hasWordBS && bitsetTest(idx.asciiWords.bitsets, wordBSBase, d) {
			continue
		}
		if suppressed != nil {
			if _, skip := suppressed[d]; skip {
				continue
			}
		}
		if matchSingleTokenInDoc(idx.docs[d], idx.entityNames, tok, isASCII, needBoundary, tBuf) {
			verified = append(verified, invVerifiedDoc{docID: d})
		}
	}

	totalDF := wordCount + len(verified)
	if totalDF == 0 {
		return invResolvedToken{mode: invModeMissing, tokLower: tok, isASCII: isASCII}
	}
	return invResolvedToken{
		mode:         invModeVerified,
		tokLower:     tok,
		needBoundary: needBoundary,
		isASCII:      isASCII,
		hasWordBS:    hasWordBS,
		wordSlot:     wordSlot,
		verified:     verified,
		invDF:        totalDF,
	}
}

type candAccSlot struct {
	docID    uint32 // docID+1 (0 = empty)
	termMask uint64
	entMask  uint16
	projMask uint16
}

type candAccumulator struct {
	slots []candAccSlot
	mask  uint32
	count int
}

func newCandAccumulator(initCap int) candAccumulator {
	sz := nextPow2(initCap)
	return candAccumulator{
		slots: make([]candAccSlot, sz),
		mask:  uint32(sz - 1),
	}
}

func (c *candAccumulator) grow() {
	old := c.slots
	nsz := len(old) * 2
	ns := make([]candAccSlot, nsz)
	mask := uint32(nsz - 1)
	for i := range old {
		s := old[i]
		if s.docID == 0 {
			continue
		}
		pos := mixU32(s.docID) & mask
		for ns[pos].docID != 0 {
			pos = (pos + 1) & mask
		}
		ns[pos] = s
	}
	c.slots = ns
	c.mask = mask
}

func (c *candAccumulator) getOrInsert(docID uint32) *candAccSlot {
	if (c.count+1)*10 >= len(c.slots)*6 {
		c.grow()
	}
	want := docID + 1
	pos := mixU32(want) & c.mask
	for {
		s := &c.slots[pos]
		if s.docID == 0 {
			s.docID = want
			c.count++
			return s
		}
		if s.docID == want {
			return s
		}
		pos = (pos + 1) & c.mask
	}
}

// queryLiveRecallCandidatesWithIndex executes the single production live-recall
// candidate lookup using the compact inverted index plus exact incremental delta
// and sidecar evaluation.
func queryLiveRecallCandidatesWithIndex(
	ctx context.Context,
	inv *recallLiveInvertedIndex,
	in RecallProjectionInputs,
	derived *recallSnapshotDerived,
	req memsrc.RecallRequest,
	opts memsrc.RecallIndexOptions,
) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}

	allowLife := memsrc.RecallRequestAllowsLife(req)
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	var wantIDs map[string]bool
	if req.Trigger == memsrc.RecallTriggerMissRetry && len(req.ItemIDs) > 0 {
		wantIDs = make(map[string]bool, len(req.ItemIDs))
		for _, id := range req.ItemIDs {
			if id = strings.TrimSpace(id); id != "" {
				wantIDs[id] = true
			}
		}
	}

	qTerms, occRuns := memsrc.TokenizeRecallQueryTerms(req.Query)
	if len(qTerms) > 64 {
		qTerms = qTerms[:64]
	}
	ents, projs := memsrc.NormalizeRecallRequestAnchors(req.Entities, req.Projects)
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 && len(wantIDs) == 0 {
		return nil, nil
	}
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 {
		return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), nil
	}

	matcher := memsrc.NewRecallTokenMatcher(qTerms, ents, projs)
	var tBuf [32]string

	var suppressed map[uint32]struct{}
	var deltaEntries []*entry.Entry
	if inv != nil && inv.spaceDomainsFP != memsrc.SpaceDomainsFingerprint(in.SpaceDomains) {
		inv = nil
	}
	if inv == nil {
		if in.State != nil && len(in.State.Entries) > 0 {
			deltaEntries = make([]*entry.Entry, 0, len(in.State.Entries))
			for _, e := range in.State.Entries {
				if e != nil {
					deltaEntries = append(deltaEntries, e)
				}
			}
		}
	} else {
		if in.State != inv.baseState ||
			!excludedContactSetsEqual(derived.excluded, inv.excluded) ||
			!entityNameLookupsEqual(derived.entityNames, inv.entityNames) {
			diff, ok := inv.diffForState(ctx, in.State, derived.excluded, derived.entityNames)
			if !ok {
				return nil, nil
			}
			deltaEntries = diff.changedEntries
			if len(diff.suppressed) > 0 {
				suppressed = make(map[uint32]struct{}, len(diff.suppressed))
				for _, d := range diff.suppressed {
					suppressed[d] = struct{}{}
				}
			}
		}
		if req.ExitQuarantine.Len() > 0 && inv.totalDocs > 0 {
			addQuarantined := func(id string) {
				if d, ok := inv.lookupDocID(id); ok && req.ExitQuarantine.Has(inv.docs[d].ID) {
					if suppressed == nil {
						suppressed = make(map[uint32]struct{}, req.ExitQuarantine.Len())
					}
					suppressed[d] = struct{}{}
				}
			}
			req.ExitQuarantine.Range(func(qid string) {
				addQuarantined(qid)
				addQuarantined("led:" + qid)
				addQuarantined("pt:" + qid)
			})
		}
	}

	docLimit := inv.docLimit(allowLife)
	totalDocs := int(docLimit)
	var supDF, extraDF [64]int
	var supEntDF, supProjDF, extraEntDF, extraProjDF [16]int

	if suppressed != nil {
		for d := range suppressed {
			if d >= docLimit {
				continue
			}
			totalDocs--
			texts := memsrc.ExtractRecallMatchText(tBuf[:0], inv.docs[d], nil, nil, inv.entityNames)
			tM, eM, pM := matcher.Match(texts)
			for m := tM; m != 0; m &= m - 1 {
				supDF[bits.TrailingZeros64(m)]++
			}
			for m := eM; m != 0; m &= m - 1 {
				supEntDF[bits.TrailingZeros16(m)]++
			}
			for m := pM; m != 0; m &= m - 1 {
				supProjDF[bits.TrailingZeros16(m)]++
			}
		}
	}

	var deltaCands, sidecarCands []liveScanCand
	for i, e := range deltaEntries {
		if i&255 == 0 && ctx != nil && ctx.Err() != nil {
			return nil, nil
		}
		if !liveEligibleEntryWithSpaces(in.State, e, derived.entityNames, derived.excluded, in.SpaceDomains, allowLife) || req.ExitQuarantine.Has(e.ID) {
			continue
		}
		totalDocs++
		texts := memsrc.ExtractRecallMatchText(tBuf[:0], e, nil, nil, derived.entityNames)
		tM, eM, pM := matcher.Match(texts)
		for m := tM; m != 0; m &= m - 1 {
			extraDF[bits.TrailingZeros64(m)]++
		}
		for m := eM; m != 0; m &= m - 1 {
			extraEntDF[bits.TrailingZeros16(m)]++
		}
		for m := pM; m != 0; m &= m - 1 {
			extraProjDF[bits.TrailingZeros16(m)]++
		}
		if tM != 0 || eM != 0 || pM != 0 {
			deltaCands = append(deltaCands, liveScanCand{e: e, termMask: tM, entMask: eM, projMask: pM})
		}
	}
	for i := range derived.sidecars {
		cls := derived.sidecarCls[i]
		if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) || req.ExitQuarantine.Has(derived.sidecars[i].ID) {
			continue
		}
		totalDocs++
		texts := memsrc.ExtractRecallMatchText(tBuf[:0], nil, &derived.sidecars[i], nil, nil)
		tM, eM, pM := matcher.Match(texts)
		for m := tM; m != 0; m &= m - 1 {
			extraDF[bits.TrailingZeros64(m)]++
		}
		for m := eM; m != 0; m &= m - 1 {
			extraEntDF[bits.TrailingZeros16(m)]++
		}
		for m := pM; m != 0; m &= m - 1 {
			extraProjDF[bits.TrailingZeros16(m)]++
		}
		if tM != 0 || eM != 0 || pM != 0 {
			sidecarCands = append(sidecarCands, liveScanCand{sidecarIdx: i, termMask: tM, entMask: eM, projMask: pM})
		}
	}

	var resolvedTerms [64]invResolvedToken
	var resolvedEnts, resolvedProjs [16]invResolvedToken
	var df [64]int
	var entDF, projDF [16]int

	for i := range qTerms {
		rt := inv.resolveToken(ctx, qTerms[i].Token, allowLife, suppressed, tBuf[:0])
		if ctx != nil && ctx.Err() != nil {
			return nil, nil
		}
		resolvedTerms[i] = rt
		d := rt.invDF + extraDF[i]
		if rt.includesSuppressed {
			d -= supDF[i]
		}
		if d < 0 {
			d = 0
		}
		df[i] = d
	}
	for i, ent := range ents {
		rt := inv.resolveToken(ctx, ent, allowLife, suppressed, tBuf[:0])
		if ctx != nil && ctx.Err() != nil {
			return nil, nil
		}
		resolvedEnts[i] = rt
		d := rt.invDF + extraEntDF[i]
		if rt.includesSuppressed {
			d -= supEntDF[i]
		}
		if d < 0 {
			d = 0
		}
		entDF[i] = d
	}
	for i, pr := range projs {
		rt := inv.resolveToken(ctx, pr, allowLife, suppressed, tBuf[:0])
		if ctx != nil && ctx.Err() != nil {
			return nil, nil
		}
		resolvedProjs[i] = rt
		d := rt.invDF + extraProjDF[i]
		if rt.includesSuppressed {
			d -= supProjDF[i]
		}
		if d < 0 {
			d = 0
		}
		projDF[i] = d
	}

	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}

	stats := &memsrc.RecallCorpusStats{TotalDocs: totalDocs}
	var allWeights [64]int
	if len(qTerms) > 0 {
		stats.TermDF = make([]int, len(qTerms))
		for i := range qTerms {
			stats.TermDF[i] = df[i]
			allWeights[i] = memsrc.RecallTermIDFWeight(df[i], totalDocs)
		}
		if totalDocs >= 500 {
			memsrc.SuppressRecallBigramValleys(occRuns, stats.TermDF, allWeights[:len(qTerms)])
		}
	}
	if len(ents) > 0 {
		stats.EntityDF = make(map[string]int, len(ents))
		for i, ent := range ents {
			stats.EntityDF[ent] = entDF[i]
		}
	}
	if len(projs) > 0 {
		stats.ProjectDF = make(map[string]int, len(projs))
		for i, pr := range projs {
			stats.ProjectDF[pr] = projDF[i]
		}
	}
	scorer := memsrc.NewRecallContentScorer(qTerms, allWeights[:len(qTerms)], stats.TermDF, entDF[:len(ents)], projDF[:len(projs)], totalDocs)
	activeMask := scorer.ActiveMask()
	if activeMask == 0 && len(ents) == 0 && len(projs) == 0 {
		if len(wantIDs) > 0 {
			return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), stats
		}
		return nil, stats
	}

	minFloor := scorer.MinFloor()
	var deferEntMask, deferProjMask uint16
	deferMaxScore := 0
	isBroadBitset := func(rt *invResolvedToken) bool {
		if rt.mode == invModeExactTable && rt.slot.isBitset() {
			return true
		}
		if rt.mode == invModeVerified && rt.hasWordBS && len(rt.verified) == 0 {
			return true
		}
		return false
	}
	for i := range ents {
		if w, spec := scorer.EntityWeight(i); !spec && isBroadBitset(&resolvedEnts[i]) {
			deferEntMask |= uint16(1) << uint(i)
			deferMaxScore += w
		}
	}
	for i := range projs {
		if w, spec := scorer.ProjectWeight(i); !spec && isBroadBitset(&resolvedProjs[i]) {
			deferProjMask |= uint16(1) << uint(i)
			deferMaxScore += w
		}
	}
	if deferMaxScore >= minFloor {
		deferEntMask = 0
		deferProjMask = 0
	}

	acc := newCandAccumulator(256)
	if inv != nil && docLimit > 0 {
		for m := activeMask; m != 0; m &= m - 1 {
			i := bits.TrailingZeros64(m)
			bit := uint64(1) << uint(i)
			rt := &resolvedTerms[i]
			switch rt.mode {
			case invModeExactTable:
				forEachPosting(rt.table, rt.slot, docLimit, func(d uint32, _ bool) {
					if suppressed != nil {
						if _, skip := suppressed[d]; skip {
							return
						}
					}
					slot := acc.getOrInsert(d)
					slot.termMask |= bit
				})
			case invModeVerified:
				if rt.hasWordBS {
					forEachWordBitset(&inv.asciiWords, rt.wordSlot, docLimit, func(d uint32) {
						if suppressed != nil {
							if _, skip := suppressed[d]; skip {
								return
							}
						}
						slot := acc.getOrInsert(d)
						slot.termMask |= bit
					})
				}
				for _, vd := range rt.verified {
					slot := acc.getOrInsert(vd.docID)
					slot.termMask |= bit
				}
			}
		}

		expandStruct := func(rt *invResolvedToken, isEnt bool, idxBit uint16) {
			switch rt.mode {
			case invModeExactTable:
				forEachPosting(rt.table, rt.slot, docLimit, func(d uint32, _ bool) {
					if suppressed != nil {
						if _, skip := suppressed[d]; skip {
							return
						}
					}
					slot := acc.getOrInsert(d)
					if isEnt {
						slot.entMask |= idxBit
					} else {
						slot.projMask |= idxBit
					}
				})
			case invModeVerified:
				if rt.hasWordBS {
					forEachWordBitset(&inv.asciiWords, rt.wordSlot, docLimit, func(d uint32) {
						if suppressed != nil {
							if _, skip := suppressed[d]; skip {
								return
							}
						}
						slot := acc.getOrInsert(d)
						if isEnt {
							slot.entMask |= idxBit
						} else {
							slot.projMask |= idxBit
						}
					})
				}
				for _, vd := range rt.verified {
					slot := acc.getOrInsert(vd.docID)
					if isEnt {
						slot.entMask |= idxBit
					} else {
						slot.projMask |= idxBit
					}
				}
			}
		}
		for i := range ents {
			bit := uint16(1) << uint(i)
			if deferEntMask&bit != 0 {
				continue
			}
			expandStruct(&resolvedEnts[i], true, bit)
		}
		for i := range projs {
			bit := uint16(1) << uint(i)
			if deferProjMask&bit != 0 {
				continue
			}
			expandStruct(&resolvedProjs[i], false, bit)
		}
	}

	testDeferred := func(rt *invResolvedToken, d uint32) bool {
		if rt.mode == invModeExactTable {
			return bitsetTest(rt.table.bitsets, rt.slot.bitsetIndex()*rt.table.bitsetWords, d)
		}
		return bitsetTest(inv.asciiWords.bitsets, int(rt.wordSlot.bitsetIdx)*inv.asciiWords.bitsetWords, d)
	}

	const maxLiveCandidates = 32
	var top [maxLiveCandidates]liveRecallHit
	topN, minIdx, minScore := 0, 0, 0
	recomputeMin := func() {
		minIdx, minScore = 0, top[0].score
		for i := 1; i < topN; i++ {
			if top[i].score < minScore || (top[i].score == minScore && top[i].e.ID > top[minIdx].e.ID) {
				minIdx, minScore = i, top[i].score
			}
		}
	}
	pushTop := func(e *entry.Entry, score int) {
		if topN < maxLiveCandidates {
			top[topN] = liveRecallHit{e: e, score: score}
			topN++
			if topN == maxLiveCandidates {
				recomputeMin()
			}
		} else if score > minScore || (score == minScore && e.ID < top[minIdx].e.ID) {
			top[minIdx] = liveRecallHit{e: e, score: score}
			recomputeMin()
		}
	}

	if inv != nil && acc.count > 0 {
		for i := range acc.slots {
			s := acc.slots[i]
			if s.docID == 0 {
				continue
			}
			d := s.docID - 1
			eMask := s.entMask
			pMask := s.projMask
			for m := deferEntMask; m != 0; m &= m - 1 {
				idxBit := bits.TrailingZeros16(m)
				if testDeferred(&resolvedEnts[idxBit], d) {
					eMask |= uint16(1) << uint(idxBit)
				}
			}
			for m := deferProjMask; m != 0; m &= m - 1 {
				idxBit := bits.TrailingZeros16(m)
				if testDeferred(&resolvedProjs[idxBit], d) {
					pMask |= uint16(1) << uint(idxBit)
				}
			}
			score, ok := scorer.Score(s.termMask, eMask, pMask, 0)
			if !ok {
				continue
			}
			flags := inv.docFlags[d]
			if flags&invFlagStable != 0 {
				score += 10
			}
			if flags&invFlagPinned != 0 {
				score += 10
			}
			pushTop(inv.docs[d], score)
		}
	}

	for _, c := range deltaCands {
		score, ok := scorer.Score(c.termMask, c.entMask, c.projMask, 0)
		if !ok {
			continue
		}
		if c.e.Status == entry.Stable {
			score += 10
		}
		if c.e.Pinned || c.e.User != nil {
			score += 10
		}
		pushTop(c.e, score)
	}

	if ctx != nil && ctx.Err() != nil {
		return nil, nil
	}

	winSlice := top[:topN]
	sort.Slice(winSlice, func(i, j int) bool {
		if winSlice[i].score != winSlice[j].score {
			return winSlice[i].score > winSlice[j].score
		}
		return winSlice[i].e.ID < winSlice[j].e.ID
	})

	out := make([]memsrc.RecallItem, 0, topN+len(sidecarCands))
	seen := make(map[string]bool, topN+len(wantIDs))
	if in.State != nil && topN > 0 {
		for _, h := range winSlice {
			src := recallSourceFromEntryWithLookupSpaces(in.State, h.e, derived.entityNames, derived.excluded, in.SpaceDomains)
			if entryTombstoned(in.State, h.e, derived.excluded, in.Tombstones) {
				src.Tombstoned = true
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}

	for _, c := range sidecarCands {
		if _, ok := scorer.Score(c.termMask, c.entMask, c.projMask, 0); !ok {
			continue
		}
		if it, _, ok := memsrc.ProjectRecallSource(derived.sidecars[c.sidecarIdx], opts, day); ok && !seen[it.ID] {
			out = append(out, it)
			seen[it.ID] = true
		}
	}

	if len(wantIDs) > 0 {
		for _, it := range projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day) {
			if !seen[it.ID] {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}
	return out, stats
}
