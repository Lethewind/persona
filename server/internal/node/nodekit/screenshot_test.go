package nodekit

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// makeSyntheticScreen builds a deterministic realistic photographic+UI screen so PNG cannot trivially LZ-collapse it
// and JPEG Q85 beats PNG cleanly on large frames, matching real desktop screenshots.
func makeSyntheticScreen(w, h int, seed uint8) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	state := uint32(seed)*2654435761 + 0x9e3779b9
	for y := 0; y < h; y++ {
		off := y * img.Stride
		for x := 0; x < w; x++ {
			// xorshift32 for subtle photographic grain that defeats PNG deflate while JPEG compresses smoothly.
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			grain := uint8(state & 0x0f)
			r := uint8((x*255/max(w, 1) + int(grain)) & 0xff)
			g := uint8((y*255/max(h, 1) + int((state>>4)&0x0f)) & 0xff)
			b := uint8((((x + y) * 127 / max(w+h, 1)) + int((state>>8)&0x0f)) & 0xff)
			img.Pix[off+0] = r
			img.Pix[off+1] = g
			img.Pix[off+2] = b
			img.Pix[off+3] = 0xff
			off += 4
		}
	}
	return img
}

func encodePNGBytes(t testing.TB, img image.Image, level png.CompressionLevel) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: level}).Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeProtoImage(t testing.TB, im *proto.Image) (image.Image, string) {
	t.Helper()
	if im == nil {
		t.Fatal("expected non-nil proto.Image")
	}
	raw, err := base64.StdEncoding.DecodeString(im.Data)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	decoded, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("image decode: %v", err)
	}
	return decoded, format
}

func TestScreenshotFromBytesAndFileBackwardCompat(t *testing.T) {
	// Missing / empty file returns nil.
	if got := ScreenshotImage(filepath.Join(t.TempDir(), "missing.png")); got != nil {
		t.Fatalf("missing file: %+v", got)
	}
	if got := screenshotFromBytes(nil); got != nil {
		t.Fatalf("nil bytes: %+v", got)
	}

	// Large opaque textured PNG converts to smaller JPEG via zero-copy opaque path.
	big := makeSyntheticScreen(640, 360, 1)
	bigPNG := encodePNGBytes(t, big, png.DefaultCompression)
	p := filepath.Join(t.TempDir(), "big.png")
	if err := os.WriteFile(p, bigPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	gotFile := ScreenshotImage(p)
	gotMem := screenshotFromBytes(bigPNG)
	if gotFile == nil || gotMem == nil {
		t.Fatal("expected encoded images")
	}
	if gotFile.Mime != "image/jpeg" || gotMem.Mime != "image/jpeg" {
		t.Fatalf("expected jpeg compression for textured PNG: file=%s mem=%s", gotFile.Mime, gotMem.Mime)
	}
	if gotFile.Data != gotMem.Data || gotFile.Width != 640 || gotFile.Height != 360 {
		t.Fatalf("file vs mem mismatch: %dx%d", gotFile.Width, gotFile.Height)
	}

	// Transparent pixels are composited on white when converted to JPEG.
	trans := makeSyntheticScreen(320, 200, 2)
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			trans.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
		}
	}
	transPNG := encodePNGBytes(t, trans, png.DefaultCompression)
	gotTrans := screenshotFromBytes(transPNG)
	dec, format := decodeProtoImage(t, gotTrans)
	if format != "jpeg" {
		t.Fatalf("expected jpeg for large transparent screenshot, got %s", format)
	}
	r, g, b, _ := dec.At(4, 4).RGBA()
	if r>>8 < 245 || g>>8 < 245 || b>>8 < 245 {
		t.Fatalf("expected transparent corner matted on white, got rgb=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// YCbCr (already JPEG) passes through opaque fast path cleanly.
	var jbuf bytes.Buffer
	if err := jpeg.Encode(&jbuf, big, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	gotJPG := screenshotFromBytes(jbuf.Bytes())
	if gotJPG == nil || gotJPG.Width != 640 || gotJPG.Height != 360 || gotJPG.Mime != "image/jpeg" {
		t.Fatalf("unexpected jpeg roundtrip: %+v", gotJPG)
	}

	// Non-image bytes fall back to passthrough without error.
	weird := []byte("not-a-valid-image-payload")
	gotWeird := screenshotFromBytes(weird)
	if gotWeird == nil || gotWeird.Data != base64.StdEncoding.EncodeToString(weird) {
		t.Fatalf("expected raw passthrough: %+v", gotWeird)
	}
}

func TestFrameTrackerUnchangedFastAndDecoded(t *testing.T) {
	tr := newDefaultFrameTracker()
	img := makeSyntheticScreen(512, 384, 3)
	pngDefault := encodePNGBytes(t, img, png.DefaultCompression)
	pngFast := encodePNGBytes(t, img, png.BestSpeed)

	// Non-diff call returns full image without diff metadata, while seeding baseline.
	r1 := tr.ProcessBytes([]string{"s1|win:10", "s1|app:notes"}, pngDefault, frameDiffOptions{Diff: false})
	if r1.Image == nil || r1.Unchanged || r1.DirtyRect != nil || r1.FullWidth != 0 || r1.FullHeight != 0 {
		t.Fatalf("non-diff call must be backward compatible: %+v", r1)
	}

	// Byte-identical PNG with diff=true via alias key hits raw-hash fast path -> Unchanged=true, Image=nil.
	r2 := tr.ProcessBytes([]string{"s1|app:notes"}, pngDefault, frameDiffOptions{Diff: true})
	if !r2.Unchanged || r2.Image != nil || r2.DirtyRect != nil || r2.FullWidth != 512 || r2.FullHeight != 384 {
		t.Fatalf("expected unchanged fast path, got: %+v", r2)
	}

	// Visually identical PNG compressed differently (different raw bytes, same pixels) hits tile-hash match -> Unchanged=true.
	if bytes.Equal(pngDefault, pngFast) {
		t.Fatal("expected different PNG compression bytes")
	}
	r3 := tr.ProcessBytes([]string{"s1|win:10"}, pngFast, frameDiffOptions{Diff: true})
	if !r3.Unchanged || r3.Image != nil || r3.FullWidth != 512 || r3.FullHeight != 384 {
		t.Fatalf("expected unchanged decoded tile path, got: %+v", r3)
	}
}

func TestFrameTrackerDirtyROIAndPadding(t *testing.T) {
	tr := newDefaultFrameTracker()
	base := makeSyntheticScreen(640, 480, 7)
	basePNG := encodePNGBytes(t, base, png.BestSpeed)

	// Seed baseline.
	_ = tr.ProcessBytes([]string{"s1|desktop"}, basePNG, frameDiffOptions{Diff: true})

	// Mutate a localized box inside tile (3, 2) -> pixels [200..230, 140..170].
	next := makeSyntheticScreen(640, 480, 7)
	for y := 140; y < 170; y++ {
		for x := 200; x < 230; x++ {
			next.SetNRGBA(x, y, color.NRGBA{R: 250, G: 10, B: 20, A: 255})
		}
	}
	nextPNG := encodePNGBytes(t, next, png.BestSpeed)

	res := tr.ProcessBytes([]string{"s1|desktop"}, nextPNG, frameDiffOptions{Diff: true})
	if res.Unchanged || res.Image == nil || res.DirtyRect == nil {
		t.Fatalf("expected dirty ROI result, got: %+v", res)
	}
	if res.FullWidth != 640 || res.FullHeight != 480 {
		t.Fatalf("expected full 640x480, got %dx%d", res.FullWidth, res.FullHeight)
	}
	// Tile col=3 -> [192,256), row=2 -> [128,192), padded by 16 -> [176,272) x [112,208), size 96x96.
	want := proto.ImageRect{X: 176, Y: 112, Width: 96, Height: 96}
	if *res.DirtyRect != want {
		t.Fatalf("DirtyRect = %+v, want %+v", *res.DirtyRect, want)
	}
	if res.Image.Width != want.Width || res.Image.Height != want.Height {
		t.Fatalf("cropped image size %dx%d, want %dx%d", res.Image.Width, res.Image.Height, want.Width, want.Height)
	}

	// Verify decoded cropped pixel at the mutated region is red-dominant.
	dec, _ := decodeProtoImage(t, res.Image)
	b := dec.Bounds()
	px, py := b.Min.X+(210-want.X), b.Min.Y+(150-want.Y)
	r, g, bl, _ := dec.At(px, py).RGBA()
	if r>>8 < 200 || g>>8 > 60 || bl>>8 > 60 {
		t.Fatalf("cropped ROI pixel mismatch at (%d,%d): rgb=(%d,%d,%d)", px, py, r>>8, g>>8, bl>>8)
	}

	// Sending the updated frame again reports Unchanged=true.
	res2 := tr.ProcessBytes([]string{"s1|desktop"}, nextPNG, frameDiffOptions{Diff: true})
	if !res2.Unchanged || res2.Image != nil {
		t.Fatalf("expected unchanged after baseline update, got: %+v", res2)
	}
}

func TestFrameTrackerLargeChangeAndResizeReturnFullFrame(t *testing.T) {
	tr := newDefaultFrameTracker()
	img1 := makeSyntheticScreen(512, 512, 1)
	img2 := makeSyntheticScreen(512, 512, 2) // 100% changed (> 45%)
	img3 := makeSyntheticScreen(640, 480, 2) // resized

	_ = tr.ProcessImage([]string{"s1|w"}, img1, frameDiffOptions{Diff: true})

	rLarge := tr.ProcessImage([]string{"s1|w"}, img2, frameDiffOptions{Diff: true})
	if rLarge.Unchanged || rLarge.DirtyRect != nil || rLarge.Image == nil || rLarge.Image.Width != 512 || rLarge.Image.Height != 512 {
		t.Fatalf("large change should return full frame: %+v", rLarge)
	}

	rResize := tr.ProcessImage([]string{"s1|w"}, img3, frameDiffOptions{Diff: true})
	if rResize.Unchanged || rResize.DirtyRect != nil || rResize.Image == nil || rResize.Image.Width != 640 || rResize.Image.Height != 480 {
		t.Fatalf("resize should return full frame: %+v", rResize)
	}
}

func TestFrameTrackerZoomRegionLosslessAndPreservesBaseline(t *testing.T) {
	tr := newDefaultFrameTracker()
	base := makeSyntheticScreen(400, 300, 5)
	basePNG := encodePNGBytes(t, base, png.BestSpeed)

	// Seed baseline with base.
	_ = tr.ProcessBytes([]string{"s1|win:9"}, basePNG, frameDiffOptions{Diff: false})

	// Modify pixels both inside and outside the zoom region.
	updated := makeSyntheticScreen(400, 300, 5)
	updated.SetNRGBA(350, 250, color.NRGBA{R: 12, G: 240, B: 34, A: 255}) // inside zoom region (clamped)
	updated.SetNRGBA(20, 20, color.NRGBA{R: 255, G: 255, B: 0, A: 255})   // outside zoom region
	updatedPNG := encodePNGBytes(t, updated, png.BestSpeed)

	// Request a zoom region extending past bottom-right edge (should clamp to [320,400) x [220,300)).
	zres := tr.ProcessBytes([]string{"s1|win:9"}, updatedPNG, frameDiffOptions{
		Diff:       true,
		ZoomRegion: &proto.ImageRect{X: 320, Y: 220, Width: 200, Height: 200},
	})
	if zres.Unchanged || zres.Image == nil || zres.DirtyRect == nil {
		t.Fatalf("expected zoom result: %+v", zres)
	}
	if zres.Image.Mime != "image/png" {
		t.Fatalf("zoom region must be lossless PNG, got %s", zres.Image.Mime)
	}
	wantRect := proto.ImageRect{X: 320, Y: 220, Width: 80, Height: 80}
	if *zres.DirtyRect != wantRect || zres.FullWidth != 400 || zres.FullHeight != 300 {
		t.Fatalf("zoom rect=%+v full=%dx%d", zres.DirtyRect, zres.FullWidth, zres.FullHeight)
	}
	dec, format := decodeProtoImage(t, zres.Image)
	if format != "png" {
		t.Fatalf("decoded format = %s, want png", format)
	}
	b := dec.Bounds()
	r, g, bl, a := dec.At(b.Min.X+(350-320), b.Min.Y+(250-220)).RGBA()
	if r>>8 != 12 || g>>8 != 240 || bl>>8 != 34 || a>>8 != 255 {
		t.Fatalf("lossless pixel mismatch: rgba=(%d,%d,%d,%d)", r>>8, g>>8, bl>>8, a>>8)
	}

	// Next diff=true without ZoomRegion MUST still detect the change at (20,20) because ZoomRegion did not clobber baseline!
	dres := tr.ProcessBytes([]string{"s1|win:9"}, updatedPNG, frameDiffOptions{Diff: true})
	if dres.Unchanged || dres.Image == nil {
		t.Fatalf("zoom must not overwrite diff baseline: %+v", dres)
	}
}

func TestFrameTrackerLRUEvictionAndConcurrency(t *testing.T) {
	tr := newFrameTracker(frameTrackerConfig{MaxEntries: 4})
	img := makeSyntheticScreen(128, 128, 9)
	raw := encodePNGBytes(t, img, png.BestSpeed)

	for i := 0; i < 10; i++ {
		_ = tr.ProcessBytes([]string{fmt.Sprintf("k-%d", i)}, raw, frameDiffOptions{Diff: true})
	}
	if tr.Len() != 4 {
		t.Fatalf("LRU length = %d, want 4", tr.Len())
	}

	// Concurrent stress test under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := fmt.Sprintf("sess-%d", id%5)
			for i := 0; i < 20; i++ {
				_ = tr.ProcessBytes([]string{key}, raw, frameDiffOptions{Diff: i%2 == 0})
			}
		}(g)
	}
	wg.Wait()
	if tr.Len() > 4 {
		t.Fatalf("LRU exceeded cap: %d", tr.Len())
	}
}

func BenchmarkScreenshotEncode(b *testing.B) {
	opaque := makeSyntheticScreen(1920, 1080, 1)
	opaquePNG := encodePNGBytes(b, opaque, png.BestSpeed)

	b.Run("Opaque1080pFromBytes", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(opaquePNG)))
		for i := 0; i < b.N; i++ {
			if im := screenshotFromBytes(opaquePNG); im == nil {
				b.Fatal("nil image")
			}
		}
	})

	b.Run("Opaque1080pEncodeOnly", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if im := encodeImage(opaque, nil); im == nil {
				b.Fatal("nil image")
			}
		}
	})
}

func BenchmarkTileDiffUnchanged(b *testing.B) {
	img := makeSyntheticScreen(1920, 1080, 4)
	raw := encodePNGBytes(b, img, png.BestSpeed)

	b.Run("RawBytesFastPath1080p", func(b *testing.B) {
		tr := newDefaultFrameTracker()
		_ = tr.ProcessBytes([]string{"bench|desktop"}, raw, frameDiffOptions{Diff: true})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := tr.ProcessBytes([]string{"bench|desktop"}, raw, frameDiffOptions{Diff: true})
			if !res.Unchanged {
				b.Fatal("expected unchanged")
			}
		}
	})

	b.Run("DecodedTiles1080p", func(b *testing.B) {
		tr := newDefaultFrameTracker()
		_ = tr.ProcessImage([]string{"bench|desktop"}, img, frameDiffOptions{Diff: true})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := tr.ProcessImage([]string{"bench|desktop"}, img, frameDiffOptions{Diff: true})
			if !res.Unchanged {
				b.Fatal("expected unchanged")
			}
		}
	})
}

func BenchmarkTileDiffDirtyROI(b *testing.B) {
	base := makeSyntheticScreen(1920, 1080, 4)
	changed := makeSyntheticScreen(1920, 1080, 4)
	for y := 400; y < 480; y++ {
		for x := 700; x < 820; x++ {
			changed.SetNRGBA(x, y, color.NRGBA{R: 255, G: 128, B: 0, A: 255})
		}
	}

	tr := newDefaultFrameTracker()
	frames := [2]image.Image{base, changed}
	_ = tr.ProcessImage([]string{"bench|roi"}, base, frameDiffOptions{Diff: true})

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := tr.ProcessImage([]string{"bench|roi"}, frames[(i+1)&1], frameDiffOptions{Diff: true})
		if res.DirtyRect == nil || res.Image == nil {
			b.Fatalf("expected dirty ROI, got %+v", res)
		}
	}
}
