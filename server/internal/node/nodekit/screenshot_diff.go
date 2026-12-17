package nodekit

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"image"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultTileSize is the edge length in pixels of each diff tile (64x64).
	DefaultTileSize = 64
	// DefaultDirtyPadding expands the merged dirty tile bounding box on each side before clamping to image bounds.
	DefaultDirtyPadding = 16
	// DefaultDirtyAreaThreshold is the maximum fraction of total image area for which a cropped ROI is returned.
	// Larger changes fall back to returning the full frame.
	DefaultDirtyAreaThreshold = 0.45
	// DefaultMaxTrackedFrames bounds the LRU frame signature cache across sessions/windows.
	DefaultMaxTrackedFrames = 128
)

// frameDiffOptions controls visual diffing and on-demand ROI zoom cropping for one screenshot.
type frameDiffOptions struct {
	Diff       bool
	ZoomRegion *proto.ImageRect
}

// frameDiffResult is the encoded visual outcome of processing a screenshot through frameTracker.
type frameDiffResult struct {
	Image      *proto.Image
	Unchanged  bool
	DirtyRect  *proto.ImageRect
	FullWidth  int
	FullHeight int
}

// frameTrackerConfig configures a frameTracker; zero values pick package defaults.
type frameTrackerConfig struct {
	TileSize           int
	Padding            int
	DirtyAreaThreshold float64
	MaxEntries         int
}

// frameTracker maintains a bounded, concurrency-safe LRU of per-tile pixel signatures for static-frame deduplication
// and dirty-rect ROI cropping. Pure Go, zero cgo, identical on linux and darwin.
type frameTracker struct {
	mu                 sync.Mutex
	tileSize           int
	padding            int
	dirtyAreaThreshold float64
	maxEntries         int
	order              *list.List // front = most recently used
	entries            map[string]*list.Element
}

type trackedFrameEntry struct {
	key   string
	frame *frameSignature
}

type frameSignature struct {
	width    int
	height   int
	tileSize int
	cols     int
	rows     int
	rawLen   int
	rawHash  [32]byte
	hasRaw   bool
	tiles    [][2]uint64
}

// newFrameTracker constructs a frameTracker with the given configuration.
func newFrameTracker(cfg frameTrackerConfig) *frameTracker {
	tileSize := cfg.TileSize
	if tileSize <= 0 {
		tileSize = DefaultTileSize
	}
	padding := cfg.Padding
	if padding < 0 {
		padding = 0
	} else if padding == 0 && cfg.TileSize == 0 && cfg.DirtyAreaThreshold == 0 && cfg.MaxEntries == 0 {
		padding = DefaultDirtyPadding
	}
	threshold := cfg.DirtyAreaThreshold
	if threshold <= 0 || threshold > 1 {
		threshold = DefaultDirtyAreaThreshold
	}
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultMaxTrackedFrames
	}
	return &frameTracker{
		tileSize:           tileSize,
		padding:            padding,
		dirtyAreaThreshold: threshold,
		maxEntries:         maxEntries,
		order:              list.New(),
		entries:            make(map[string]*list.Element, maxEntries),
	}
}

// newDefaultFrameTracker constructs a frameTracker with package defaults (64px tiles, 16px padding, 45% threshold, 128 LRU).
func newDefaultFrameTracker() *frameTracker {
	return newFrameTracker(frameTrackerConfig{
		TileSize:           DefaultTileSize,
		Padding:            DefaultDirtyPadding,
		DirtyAreaThreshold: DefaultDirtyAreaThreshold,
		MaxEntries:         DefaultMaxTrackedFrames,
	})
}

// Reset clears all tracked frame baselines.
func (t *frameTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.order.Init()
	clear(t.entries)
}

// Len returns the number of cached frame keys currently held.
func (t *frameTracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// ProcessBytes processes raw screenshot bytes (PNG/JPEG) according to opts:
//   - ZoomRegion != nil: clamps to frame bounds, crops, and returns a lossless PNG (does not overwrite diff baseline).
//   - Diff == true: fast-paths byte-identical PNGs without decoding, otherwise computes 64x64 tile diff against the
//     previous frame for keys; returns Unchanged=true (Image=nil) if identical, a cropped DirtyRect ROI if <= 45% area
//     changed, or the full image otherwise.
//   - Diff == false && ZoomRegion == nil: encodes full image cleanly (no diff metadata) while seeding the baseline for
//     future diff=true calls on the same keys.
func (t *frameTracker) ProcessBytes(keys []string, rawBytes []byte, opts frameDiffOptions) frameDiffResult {
	if len(rawBytes) == 0 {
		return frameDiffResult{}
	}
	cleanKeys := filterKeys(keys)

	var rawHash [32]byte
	hasRawHash := false
	if opts.Diff && opts.ZoomRegion == nil && len(cleanKeys) > 0 {
		rawHash = sha256.Sum256(rawBytes)
		hasRawHash = true
		if prev := t.lookup(cleanKeys); prev != nil && prev.hasRaw && prev.rawLen == len(rawBytes) && prev.rawHash == rawHash {
			return frameDiffResult{
				Unchanged:  true,
				FullWidth:  prev.width,
				FullHeight: prev.height,
			}
		}
	}

	img, _, err := image.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return frameDiffResult{Image: screenshotFromBytes(rawBytes)}
	}
	if !hasRawHash && len(cleanKeys) > 0 && opts.ZoomRegion == nil {
		rawHash = sha256.Sum256(rawBytes)
		hasRawHash = true
	}
	return t.processDecoded(cleanKeys, img, rawBytes, rawHash, hasRawHash, opts)
}

// ProcessImage runs the same ZoomRegion / Tile Diff / baseline-seeding pipeline directly on an in-memory image.Image.
func (t *frameTracker) ProcessImage(keys []string, img image.Image, opts frameDiffOptions) frameDiffResult {
	if img == nil {
		return frameDiffResult{}
	}
	return t.processDecoded(filterKeys(keys), img, nil, [32]byte{}, false, opts)
}

func (t *frameTracker) processDecoded(keys []string, img image.Image, rawBytes []byte, rawHash [32]byte, hasRawHash bool, opts frameDiffOptions) frameDiffResult {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return frameDiffResult{}
	}

	if opts.ZoomRegion != nil {
		x0, y0, x1, y1 := clampRect(*opts.ZoomRegion, w, h)
		if x1 > x0 && y1 > y0 {
			sub := cropImage(img, image.Rect(b.Min.X+x0, b.Min.Y+y0, b.Min.X+x1, b.Min.Y+y1))
			return frameDiffResult{
				Image:      encodeImageLossless(sub),
				DirtyRect:  &proto.ImageRect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0},
				FullWidth:  w,
				FullHeight: h,
			}
		}
		// Empty or out-of-bounds zoom region: fall back safely to full image.
		return frameDiffResult{
			Image:      encodeImage(img, rawBytes),
			FullWidth:  w,
			FullHeight: h,
		}
	}

	var sig *frameSignature
	if len(keys) > 0 {
		sig = computeFrameSignature(img, t.tileSize, len(rawBytes), rawHash, hasRawHash)
	}

	if !opts.Diff {
		if sig != nil {
			t.store(keys, sig)
		}
		return frameDiffResult{
			Image: encodeImage(img, rawBytes),
		}
	}

	var prev *frameSignature
	if sig != nil {
		prev = t.swap(keys, sig)
	}

	if prev == nil || prev.width != w || prev.height != h || prev.tileSize != sig.tileSize || len(prev.tiles) != len(sig.tiles) {
		return frameDiffResult{
			Image: encodeImage(img, rawBytes),
		}
	}

	minCol, maxCol := sig.cols, -1
	minRow, maxRow := sig.rows, -1
	for r := 0; r < sig.rows; r++ {
		rowOff := r * sig.cols
		for c := 0; c < sig.cols; c++ {
			if sig.tiles[rowOff+c] != prev.tiles[rowOff+c] {
				if c < minCol {
					minCol = c
				}
				if c > maxCol {
					maxCol = c
				}
				if r < minRow {
					minRow = r
				}
				if r > maxRow {
					maxRow = r
				}
			}
		}
	}

	if maxCol < 0 {
		return frameDiffResult{
			Unchanged:  true,
			FullWidth:  w,
			FullHeight: h,
		}
	}

	x0 := max(0, minCol*t.tileSize-t.padding)
	y0 := max(0, minRow*t.tileSize-t.padding)
	x1 := min(w, (maxCol+1)*t.tileSize+t.padding)
	y1 := min(h, (maxRow+1)*t.tileSize+t.padding)

	dirtyArea := int64(x1-x0) * int64(y1-y0)
	fullArea := int64(w) * int64(h)
	if fullArea > 0 && float64(dirtyArea) <= float64(fullArea)*t.dirtyAreaThreshold {
		sub := cropImage(img, image.Rect(b.Min.X+x0, b.Min.Y+y0, b.Min.X+x1, b.Min.Y+y1))
		return frameDiffResult{
			Image:      encodeImage(sub, nil),
			DirtyRect:  &proto.ImageRect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0},
			FullWidth:  w,
			FullHeight: h,
		}
	}

	return frameDiffResult{
		Image: encodeImage(img, rawBytes),
	}
}

func clampRect(r proto.ImageRect, w, h int) (x0, y0, x1, y1 int) {
	if r.Width <= 0 || r.Height <= 0 {
		return 0, 0, 0, 0
	}
	x0 = min(max(r.X, 0), w)
	y0 = min(max(r.Y, 0), h)
	x1 = min(max(r.X+r.Width, x0), w)
	y1 = min(max(r.Y+r.Height, y0), h)
	return x0, y0, x1, y1
}

func filterKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

func (t *frameTracker) lookup(keys []string) *frameSignature {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		if el, ok := t.entries[k]; ok {
			t.order.MoveToFront(el)
			return el.Value.(*trackedFrameEntry).frame
		}
	}
	return nil
}

func (t *frameTracker) store(keys []string, sig *frameSignature) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		t.putLocked(k, sig)
	}
}

func (t *frameTracker) swap(keys []string, sig *frameSignature) *frameSignature {
	t.mu.Lock()
	defer t.mu.Unlock()
	var prev *frameSignature
	for _, k := range keys {
		if el, ok := t.entries[k]; ok {
			prev = el.Value.(*trackedFrameEntry).frame
			break
		}
	}
	for _, k := range keys {
		t.putLocked(k, sig)
	}
	return prev
}

func (t *frameTracker) putLocked(key string, sig *frameSignature) {
	if el, ok := t.entries[key]; ok {
		el.Value.(*trackedFrameEntry).frame = sig
		t.order.MoveToFront(el)
		return
	}
	el := t.order.PushFront(&trackedFrameEntry{key: key, frame: sig})
	t.entries[key] = el
	for len(t.entries) > t.maxEntries {
		back := t.order.Back()
		if back == nil {
			break
		}
		t.order.Remove(back)
		delete(t.entries, back.Value.(*trackedFrameEntry).key)
	}
}

// computeFrameSignature hashes every tileSize×tileSize block of img into a dual-64 (128-bit) fingerprint.
func computeFrameSignature(img image.Image, tileSize, rawLen int, rawHash [32]byte, hasRaw bool) *frameSignature {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	cols := (w + tileSize - 1) / tileSize
	rows := (h + tileSize - 1) / tileSize
	tiles := make([][2]uint64, cols*rows)

	switch v := img.(type) {
	case *image.RGBA:
		hashPix4Tiles(v.Pix, v.Stride, w, h, tileSize, cols, rows, tiles)
	case *image.NRGBA:
		hashPix4Tiles(v.Pix, v.Stride, w, h, tileSize, cols, rows, tiles)
	case *image.Gray:
		hashPix1Tiles(v.Pix, v.Stride, w, h, tileSize, cols, rows, tiles)
	default:
		hashGenericTiles(img, b, tileSize, cols, rows, tiles)
	}

	return &frameSignature{
		width:    w,
		height:   h,
		tileSize: tileSize,
		cols:     cols,
		rows:     rows,
		rawLen:   rawLen,
		rawHash:  rawHash,
		hasRaw:   hasRaw,
		tiles:    tiles,
	}
}

const (
	tileSeed1 uint64 = 0x243f6a8885a308d3
	tileSeed2 uint64 = 0x13198a2e03707344
	tileMul1  uint64 = 0x9e3779b97f4a7c15
	tileMul2  uint64 = 0xbf58476d1ce4e5b9
)

func mixTileWord(h1, h2, v uint64) (uint64, uint64) {
	h1 = (h1 ^ v) * tileMul1
	h1 ^= h1 >> 31
	h2 = (h2 + v*tileMul2) ^ (h2 >> 27)
	h2 *= 0x94d049bb133111eb
	return h1, h2
}

func hashPix4Tiles(pix []byte, stride, w, h, tileSize, cols, rows int, tiles [][2]uint64) {
	for tr := 0; tr < rows; tr++ {
		y0 := tr * tileSize
		y1 := min(y0+tileSize, h)
		for tc := 0; tc < cols; tc++ {
			x0 := tc * tileSize
			x1 := min(x0+tileSize, w)
			h1, h2 := tileSeed1^uint64(x1-x0), tileSeed2^uint64(y1-y0)
			byteStart := x0 * 4
			byteEnd := x1 * 4
			for y := y0; y < y1; y++ {
				row := pix[y*stride+byteStart : y*stride+byteEnd]
				i := 0
				for ; i+8 <= len(row); i += 8 {
					v := binary.LittleEndian.Uint64(row[i : i+8])
					h1, h2 = mixTileWord(h1, h2, v)
				}
				if i+4 <= len(row) {
					v := uint64(binary.LittleEndian.Uint32(row[i : i+4]))
					h1, h2 = mixTileWord(h1, h2, v)
				}
			}
			tiles[tr*cols+tc] = [2]uint64{h1, h2}
		}
	}
}

func hashPix1Tiles(pix []byte, stride, w, h, tileSize, cols, rows int, tiles [][2]uint64) {
	for tr := 0; tr < rows; tr++ {
		y0 := tr * tileSize
		y1 := min(y0+tileSize, h)
		for tc := 0; tc < cols; tc++ {
			x0 := tc * tileSize
			x1 := min(x0+tileSize, w)
			h1, h2 := tileSeed1^uint64(x1-x0), tileSeed2^uint64(y1-y0)
			for y := y0; y < y1; y++ {
				row := pix[y*stride+x0 : y*stride+x1]
				i := 0
				for ; i+8 <= len(row); i += 8 {
					v := binary.LittleEndian.Uint64(row[i : i+8])
					h1, h2 = mixTileWord(h1, h2, v)
				}
				for ; i < len(row); i++ {
					h1, h2 = mixTileWord(h1, h2, uint64(row[i]))
				}
			}
			tiles[tr*cols+tc] = [2]uint64{h1, h2}
		}
	}
}

func hashGenericTiles(img image.Image, b image.Rectangle, tileSize, cols, rows int, tiles [][2]uint64) {
	w, h := b.Dx(), b.Dy()
	for tr := 0; tr < rows; tr++ {
		y0 := tr * tileSize
		y1 := min(y0+tileSize, h)
		for tc := 0; tc < cols; tc++ {
			x0 := tc * tileSize
			x1 := min(x0+tileSize, w)
			h1, h2 := tileSeed1^uint64(x1-x0), tileSeed2^uint64(y1-y0)
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
					v := uint64(r>>8) | (uint64(g>>8) << 8) | (uint64(bl>>8) << 16) | (uint64(a>>8) << 24)
					h1, h2 = mixTileWord(h1, h2, v)
				}
			}
			tiles[tr*cols+tc] = [2]uint64{h1, h2}
		}
	}
}
