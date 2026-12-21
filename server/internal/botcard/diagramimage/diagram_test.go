package diagramimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// ---- wire literal helpers (Bindable* are json.RawMessage aliases) ----

func fnum(v float64) *wire.BindableNumber {
	b, _ := json.Marshal(v)
	r := wire.BindableNumber(b)
	return &r
}

func fstr(v string) *wire.BindableString {
	b, _ := json.Marshal(v)
	r := wire.BindableString(b)
	return &r
}

func fcolor(v string) *wire.BindableColor {
	b, _ := json.Marshal(v)
	r := wire.BindableColor(b)
	return &r
}

func ftone(v string) *wire.BindableTone {
	b, _ := json.Marshal(v)
	r := wire.BindableTone(b)
	return &r
}

// craneDiagram builds a tower-crane-like diagram with tower, jib, trolley,
// pulley and the required CJK labels 吊臂 / 小车 / 滑轮. viewBox 800x520.
func craneDiagram() *wire.Component {
	blue := fcolor("blue")
	gray := fcolor("gray")
	amber := fcolor("amber")
	dark := fcolor("gray")
	strokeW3 := fnum(3)
	strokeW2 := fnum(2)
	strokeW4 := fnum(4)

	nodes := []wire.DiagramNode{
		// ground
		{Kind: wire.DiagramNodeKindLine, X: fnum(40), Y: fnum(480), X2: fnum(760), Y2: fnum(480),
			StrokeColor: gray, StrokeWidth: fnum(3)},
		// tower mast outline
		{Kind: wire.DiagramNodeKindRect, X: fnum(372), Y: fnum(150), W: fnum(28), H: fnum(330),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// tower X braces (one path per two bays)
		{Kind: wire.DiagramNodeKindPath, D: "M372 190 L400 230 M400 190 L372 230 M372 270 L400 310 M400 270 L372 310 M372 350 L400 390 M400 350 L372 390 M372 430 L400 470 M400 430 L372 470",
			StrokeColor: blue, StrokeWidth: strokeW2},
		// tower top cap
		{Kind: wire.DiagramNodeKindRect, X: fnum(360), Y: fnum(132), W: fnum(52), H: fnum(18),
			FillColor: blue},
		// jib chords (slightly rising to the right)
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(140), X2: fnum(720), Y2: fnum(104),
			StrokeColor: blue, StrokeWidth: strokeW3},
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(158), X2: fnum(720), Y2: fnum(122),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// jib zigzag braces
		{Kind: wire.DiagramNodeKindPath,
			D:           "M430 135 L452 147 L474 130 L496 142 L518 125 L540 137 L562 120 L584 132 L606 115 L628 127 L650 110 L672 122 L694 107",
			StrokeColor: blue, StrokeWidth: strokeW2},
		// counter-jib chords
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(140), X2: fnum(180), Y2: fnum(168),
			StrokeColor: blue, StrokeWidth: strokeW3},
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(158), X2: fnum(180), Y2: fnum(186),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// counterweight
		{Kind: wire.DiagramNodeKindRect, X: fnum(150), Y: fnum(160), W: fnum(44), H: fnum(52),
			FillColor: gray},
		// trolley
		{Kind: wire.DiagramNodeKindRect, X: fnum(540), Y: fnum(120), W: fnum(26), H: fnum(16), Rx: fnum(3),
			FillColor: amber, StrokeColor: dark, StrokeWidth: fnum(1.5)},
		// hoist cable
		{Kind: wire.DiagramNodeKindLine, X: fnum(553), Y: fnum(136), X2: fnum(553), Y2: fnum(250),
			StrokeColor: dark, StrokeWidth: strokeW2},
		// pulley
		{Kind: wire.DiagramNodeKindCircle, X: fnum(553), Y: fnum(262), R: fnum(11),
			FillColor: fcolor("#ffffff"), StrokeColor: dark, StrokeWidth: strokeW4},
		// hook
		{Kind: wire.DiagramNodeKindPath, D: "M553 273 C553 292 532 292 537 278",
			StrokeColor: dark, StrokeWidth: strokeW3},
		// labels (model data, Chinese is allowed in test fixtures)
		{Kind: wire.DiagramNodeKindText, X: fnum(640), Y: fnum(86), Text: fstr("吊臂"),
			TextAnchor: wire.DiagramTextAnchorMiddle, FillColor: blue},
		{Kind: wire.DiagramNodeKindText, X: fnum(553), Y: fnum(104), Text: fstr("小车"),
			TextAnchor: wire.DiagramTextAnchorMiddle, FillColor: fcolor("orange")},
		{Kind: wire.DiagramNodeKindText, X: fnum(580), Y: fnum(268), Text: fstr("滑轮"),
			FillColor: dark},
	}
	return &wire.Component{
		Type:         wire.ComponentDiagram,
		Alt:          "crane diagram",
		ViewBox:      []float64{0, 0, 800, 520},
		DiagramNodes: nodes,
	}
}

func simpleDiagram() *wire.Component {
	return &wire.Component{
		Type:    wire.ComponentDiagram,
		Alt:     "simple shapes",
		ViewBox: []float64{0, 0, 200, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindRect, X: fnum(10), Y: fnum(10), W: fnum(60), H: fnum(40),
				FillColor: fcolor("blue"), StrokeColor: fcolor("indigo"), StrokeWidth: fnum(2)},
			{Kind: wire.DiagramNodeKindLine, X: fnum(80), Y: fnum(10), X2: fnum(190), Y2: fnum(90),
				StrokeColor: fcolor("red"), StrokeWidth: fnum(3)},
			{Kind: wire.DiagramNodeKindPath, D: "M10 80 Q40 50 70 80 T130 80",
				FillColor: fcolor("green"), StrokeColor: fcolor("teal"), StrokeWidth: fnum(2)},
			{Kind: wire.DiagramNodeKindCircle, X: fnum(160), Y: fnum(30), R: fnum(14),
				FillColor: fcolor("amber")},
		},
	}
}

func decodePNG(t *testing.T, data []byte) image.Image {
	t.Helper()
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatalf("output missing PNG magic bytes: % x", data[:min(8, len(data))])
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("png decode: %v", err)
	}
	return img
}

// luminanceVariance returns the population variance of per-pixel luminance and
// the count of pixels clearly different from the white background.
func luminanceStats(img image.Image) (variance float64, nonWhite int) {
	b := img.Bounds()
	var sum, sumSq float64
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			lum := 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
			sum += lum
			sumSq += lum * lum
			n++
			if uint8(r>>8) < 245 || uint8(g>>8) < 245 || uint8(bl>>8) < 245 {
				nonWhite++
			}
		}
	}
	if n == 0 {
		return 0, 0
	}
	mean := sum / float64(n)
	variance = sumSq/float64(n) - mean*mean
	if variance < 0 {
		variance = 0
	}
	return variance, nonWhite
}

// darkPixels counts pixels in rect with luminance below 180 (ink/glyph pixels).
func darkPixels(img image.Image, rect image.Rectangle) int {
	count := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			lum := 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
			if lum < 180 {
				count++
			}
		}
	}
	return count
}

func TestRenderPNGSimpleShapes(t *testing.T) {
	data, err := RenderPNG(simpleDiagram(), Options{FontPath: FindFont()})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	if got := img.Bounds().Dx(); got != 1400 {
		t.Errorf("width = %d, want 1400", got)
	}
	if got := img.Bounds().Dy(); got != 700 {
		t.Errorf("height = %d, want 700", got)
	}
	v, nonWhite := luminanceStats(img)
	if v < 20 {
		t.Errorf("luminance variance = %.2f, want clearly non-blank (>20)", v)
	}
	if nonWhite < 1000 {
		t.Errorf("non-white pixels = %d, want > 1000", nonWhite)
	}
}

func TestRenderPNGCraneDiagramCJK(t *testing.T) {
	font := FindFont() // empty on a host without any CJK font; shapes must still render
	data, err := RenderPNG(craneDiagram(), Options{FontPath: font})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	b := img.Bounds()
	if b.Dx() != 1400 || b.Dy() != 910 {
		t.Fatalf("dims = %dx%d, want 1400x910", b.Dx(), b.Dy())
	}
	v, nonWhite := luminanceStats(img)
	if v < 20 {
		t.Errorf("luminance variance = %.2f, want non-blank content", v)
	}
	if nonWhite < 3000 {
		t.Errorf("non-white pixels = %d, want > 3000 (crane structure)", nonWhite)
	}
	if font == "" {
		t.Skip("no CJK font discovered; shape assertions above still ran")
	}

	// viewBox 800x520 -> scale 1.75, origin (0,0). Crop tight windows around
	// each label's expected glyph box and require real ink.
	scale := 1.75
	cases := []struct {
		name string
		rect image.Rectangle
	}{
		{"jib-label-吊臂", image.Rect(
			int((640-70)*scale), int((86-26)*scale),
			int((640+70)*scale), int((86+6)*scale))},
		{"trolley-label-小车", image.Rect(
			int((553-55)*scale), int((104-22)*scale),
			int((553+55)*scale), int((104+6)*scale))},
		{"pulley-label-滑轮", image.Rect(
			int(580*scale)-4, int((268-20)*scale),
			int((580+70)*scale), int((268+6)*scale))},
	}
	for _, tc := range cases {
		if n := darkPixels(img, tc.rect); n < 25 {
			t.Errorf("%s region %v has %d dark pixels, want >= 25 CJK glyph ink", tc.name, tc.rect, n)
		}
	}
}

func TestRenderPNGMissingFontDegrades(t *testing.T) {
	// No font: shapes still render and text is omitted by the robust default.
	data, err := RenderPNG(simpleDiagram(), Options{FontPath: "/nonexistent/no-such-font.ttf"})
	if err != nil {
		t.Fatalf("default should degrade without font, got %v", err)
	}
	img := decodePNG(t, data)
	if _, nonWhite := luminanceStats(img); nonWhite < 1000 {
		t.Fatalf("shapes missing in degraded render: %d non-white px", nonWhite)
	}

	// RequireFont turns the same situation into the typed error.
	if _, err := RenderPNG(simpleDiagram(), Options{FontPath: "/nonexistent/no-such-font.ttf", RequireFont: true}); !errors.Is(err, ErrNoFont) {
		t.Fatalf("RequireFont error = %v, want ErrNoFont", err)
	}
}

func TestRenderPNGRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		d    *wire.Component
	}{
		{"nil", nil},
		{"wrong type", &wire.Component{Type: wire.ComponentChart, ViewBox: []float64{0, 0, 10, 10}}},
		{"missing viewBox", &wire.Component{Type: wire.ComponentDiagram, DiagramNodes: craneDiagram().DiagramNodes}},
		{"bad viewBox width", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 0, 10}, DiagramNodes: craneDiagram().DiagramNodes}},
		{"too few viewBox", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 10}, DiagramNodes: craneDiagram().DiagramNodes}},
		{"no nodes", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 10, 10}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RenderPNG(tc.d, Options{}); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestRenderPNGRejectsOversizedPathAndNodes(t *testing.T) {
	// A safe-charset path longer than the schema's 4096-char cap.
	longD := ""
	for i := 0; i < maxPathLen+10; i++ {
		longD += "L1 1 "
	}
	d := &wire.Component{
		Type:    wire.ComponentDiagram,
		ViewBox: []float64{0, 0, 100, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindPath, D: longD},
		},
	}
	if _, err := RenderPNG(d, Options{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("long path error = %v, want ErrTooLarge", err)
	}

	many := make([]wire.DiagramNode, maxTopNodes+1)
	for i := range many {
		many[i] = wire.DiagramNode{Kind: wire.DiagramNodeKindRect, X: fnum(1), Y: fnum(1), W: fnum(2), H: fnum(2)}
	}
	d2 := &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 100, 100}, DiagramNodes: many}
	if _, err := RenderPNG(d2, Options{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too many nodes error = %v, want ErrTooLarge", err)
	}
}

func TestFindFontDiscoversHostCJK(t *testing.T) {
	// On the dev/CI host a CJK font is expected; discovery must at least not
	// panic and must return a readable file when one exists.
	p := FindFont()
	if p == "" {
		t.Skip("no CJK font installed")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("FindFont returned unreadable %q: %v", p, err)
	}
}

// hostilePathDiagram builds a one-path diagram whose d is model-produced path
// data. A real fill is required so the rasterizer actually processes the
// geometry (fill="none" would skip the scan path).
func hostilePathDiagram(d string) *wire.Component {
	return &wire.Component{
		Type:    wire.ComponentDiagram,
		ViewBox: []float64{0, 0, 100, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindPath, D: d, FillColor: fcolor("#000000")},
		},
	}
}

// TestRenderPNGHostilePathNeverPanics is the regression guard for the unified
// recover boundary around oksvg.ReadIconStream (parse/CompilePath/AddArc) and
// icon.Draw. Malformed or hostile model-produced path data must degrade to an
// error (or a valid image when oksvg ignores the bad segment), never crash the
// process. The degenerate "V8h5e9" sequence folds to a huge relative
// horizontal exponent (h5e9 == 5e9 user units), which makes the pinned
// rasterx/freetype scanner hit an integer divide-by-zero at scale 1; it must
// come back as a typed render error rather than a panic.
func TestRenderPNGHostilePathNeverPanics(t *testing.T) {
	cases := []struct {
		name string
		d    string
	}{
		{"huge exponent coordinate", "V8h5e9"},
		{"uppercase exponent", "M0 0 L1E9 0"},
		{"zero-radius arc", "M0 0 A 0 0 0 0 0 10 10"},
		{"arc equal endpoints", "M0 0 A 1 1 0 0 0 0 0"},
		{"arc sweep flags", "M0 0 A 1 1 0 1 1 0 0"},
		{"huge arc radii", "M0 0 A 1e999 1e999 0 0 0 10 10"},
		{"huge coordinates", "M0 0 L 1000000000000000000000000000000 1000000000000000000000000000000"},
		{"truncated arc params", "M0 0 A 1 1 0 0 0 10"},
		{"garbled command mix", "V8h5e8Cs2cz1T34Ah-Q404Z0l1a55Sh3879+-hHL+"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("RenderPNG panicked on hostile path %q: %v", tc.d, r)
					}
				}()
				// TargetWidth 100 with a 100-wide viewBox gives scale 1, the
				// scale at which the degenerate sequence triggers the library
				// divide-by-zero. Font is irrelevant (no text) and pinned to a
				// missing path so the test stays fast and host-independent.
				data, err = RenderPNG(hostilePathDiagram(tc.d), Options{
					TargetWidth: 100, MaxHeight: 100, FontPath: "/nonexistent/no-font.ttf",
				})
			}()
			if err != nil {
				// Any error is acceptable as long as it is a converted failure,
				// not an escaped panic. The known divide-by-zero case must be
				// explicitly classified as a rasterizer panic.
				if tc.name == "huge exponent coordinate" && !strings.Contains(err.Error(), "panic") {
					t.Fatalf("expected recovered rasterizer panic for %q, got %v", tc.d, err)
				}
				return
			}
			if len(data) == 0 {
				t.Fatalf("hostile path %q produced nil data and nil error", tc.d)
			}
		})
	}

	// Directly assert the canonical panic case returns a non-nil error through
	// the public API (the load-bearing regression assertion).
	if _, err := RenderPNG(hostilePathDiagram("V8h5e9"), Options{
		TargetWidth: 100, MaxHeight: 100, FontPath: "/nonexistent/no-font.ttf",
	}); err == nil {
		t.Fatal("degenerate huge-coordinate path must return an error, got nil")
	}
}

// TestBuildSVGRoundedRectEmitsRy locks the rx/ry fix: oksvg/rasterx drops a
// rounded rect when ry is absent (it treats ry=0 as "use plain rectangle").
func TestBuildSVGRoundedRectEmitsRy(t *testing.T) {
	nodes := []wire.DiagramNode{{Kind: wire.DiagramNodeKindRect, X: fnum(1), Y: fnum(2),
		W: fnum(10), H: fnum(10), Rx: fnum(3)}}
	var texts []textOp
	svg := buildSVG(viewBox{w: 100, h: 100}, nodes, 2, &texts)
	if !strings.Contains(svg, `rx="3"`) || !strings.Contains(svg, `ry="3"`) {
		t.Fatalf("rounded rect missing paired rx/ry: %s", svg)
	}
	// Stroke width is expressed in viewBox units and must be scaled to device
	// pixels (oksvg does not scale stroke width with the transform).
	nodes[0].StrokeWidth = fnum(1.5)
	svg = buildSVG(viewBox{w: 100, h: 100}, nodes, 2, &texts)
	if !strings.Contains(svg, `stroke-width="3"`) {
		t.Fatalf("stroke-width was not multiplied by scale 2: %s", svg)
	}
}

// TestBuildSVGPreservesColorAlpha verifies 8-digit hex alpha reaches the SVG
// as fill-opacity instead of being discarded by hexColor.
func TestBuildSVGPreservesColorAlpha(t *testing.T) {
	nodes := []wire.DiagramNode{{Kind: wire.DiagramNodeKindRect, X: fnum(1), Y: fnum(1),
		W: fnum(10), H: fnum(10), FillColor: fcolor("#ff000080")}}
	var texts []textOp
	svg := buildSVG(viewBox{w: 100, h: 100}, nodes, 1, &texts)
	if !strings.Contains(svg, `fill="#ff0000"`) || !strings.Contains(svg, `fill-opacity="0.5019`) {
		t.Fatalf("color alpha not emitted: %s", svg)
	}
}

// TestRenderPNGNonZeroViewBoxOriginAlignsShapes exercises the transform fix:
// a shape at the viewBox origin offset must land at the canvas origin, matching
// the text mapping (p-vb)*scale.
func TestRenderPNGNonZeroViewBoxOriginAlignsShapes(t *testing.T) {
	d := &wire.Component{
		Type:    wire.ComponentDiagram,
		ViewBox: []float64{50, 50, 100, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindRect, X: fnum(50), Y: fnum(50), W: fnum(20), H: fnum(20),
				FillColor: fcolor("#0000ff")},
		},
	}
	// scale 2 -> 200x200 canvas; rect maps to device (0,0)-(40,40).
	data, err := RenderPNG(d, Options{TargetWidth: 200, MaxHeight: 200, FontPath: "/nonexistent/no-font.ttf"})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	if b := img.Bounds(); b.Dx() != 200 || b.Dy() != 200 {
		t.Fatalf("dims = %dx%d, want 200x200", b.Dx(), b.Dy())
	}
	// Top-left 12x12 window must be blue ink if the origin transform is right.
	if n := darkPixels(img, image.Rect(2, 2, 14, 14)); n < 50 {
		t.Fatalf("origin-offset rect not aligned to canvas corner, dark px=%d", n)
	}
}

func TestApplyTextContrast(t *testing.T) {
	ink := paletteInk
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for _, tc := range []struct {
		name string
		fill shapeFill
		text textOp
		want color.NRGBA
	}{
		{name: "default ink on dark neutral fill becomes white",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: toneColorForTest("neutral"), opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: white},
		{name: "explicit neutral ink on dark fill still becomes white",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: toneColorForTest("danger"), opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: white},
		{name: "already white on dark fill unchanged",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: toneColorForTest("positive"), opacity: 1},
			text: textOp{x: 50, y: 20, color: white}, want: white},
		{name: "ink on light fill unchanged",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: color.NRGBA{R: 240, G: 240, B: 240, A: 255}, opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: ink},
		{name: "low opacity dark fill keeps ink",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: toneColorForTest("neutral"), opacity: 0.15},
			text: textOp{x: 50, y: 20, color: ink}, want: ink},
		{name: "transparent fill keeps ink",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: color.NRGBA{}, opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: ink},
		{name: "text outside shape unchanged",
			fill: shapeFill{x: 0, y: 0, w: 100, h: 40, color: toneColorForTest("neutral"), opacity: 1},
			text: textOp{x: 150, y: 60, color: ink}, want: ink},
		{name: "smallest containing shape wins",
			fill: shapeFill{x: 0, y: 0, w: 200, h: 100, color: toneColorForTest("neutral"), opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: ink},
		{name: "circle fill also triggers contrast",
			fill: shapeFill{x: 50, y: 20, w: 20, circle: true, color: toneColorForTest("caution"), opacity: 1},
			text: textOp{x: 50, y: 20, color: ink}, want: white},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fills := []shapeFill{tc.fill}
			if tc.name == "smallest containing shape wins" {
				fills = append(fills, shapeFill{x: 10, y: 5, w: 60, h: 30, color: color.NRGBA{R: 255, G: 255, B: 255, A: 255}, opacity: 1})
			}
			texts := []textOp{tc.text}
			applyTextContrast(texts, fills)
			if texts[0].color != tc.want {
				t.Fatalf("color = %#v, want %#v", texts[0].color, tc.want)
			}
		})
	}
}

func toneColorForTest(tone string) color.NRGBA {
	c, ok := toneColor(tone)
	if !ok {
		panic(tone)
	}
	return c
}

// lightPixels counts near-white pixels, the signature of white text on a dark fill.
func lightPixels(img image.Image, rect image.Rectangle) int {
	count := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			lum := 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
			if lum > 230 {
				count++
			}
		}
	}
	return count
}

func TestRenderPNGTextOnDarkFillIsReadable(t *testing.T) {
	font := FindFont()
	if font == "" {
		t.Skip("no CJK font on this host")
	}
	d := &wire.Component{Type: wire.ComponentDiagram, Alt: "contrast", ViewBox: []float64{0, 0, 100, 40}, DiagramNodes: []wire.DiagramNode{
		{Kind: wire.DiagramNodeKindRect, X: fnum(0), Y: fnum(0), W: fnum(100), H: fnum(40), FillTone: ftone("neutral")},
		{Kind: wire.DiagramNodeKindText, X: fnum(50), Y: fnum(24), Text: fstr("label"), TextAnchor: wire.DiagramTextAnchorMiddle, FillTone: ftone("neutral")},
	}}
	data, err := RenderPNG(d, Options{FontPath: font, TargetWidth: 500})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	// Interior away from the rect's own border: white glyphs must be present.
	interior := image.Rect(30, 10, 470, 170)
	if got := lightPixels(img, interior); got < 20 {
		t.Fatalf("light glyph pixels on dark fill = %d, want >= 20", got)
	}
}

func TestApplyTextContrastSkipsInvisibleShapes(t *testing.T) {
	// A fully transparent shape (opacity 0, or inside an opacity-0 group) is not
	// a background: the visible dark shape underneath still drives contrast.
	fills := []shapeFill{
		{x: 0, y: 0, w: 200, h: 100, color: toneColorForTest("neutral"), opacity: 1},
		{x: 10, y: 5, w: 60, h: 30, color: toneColorForTest("neutral"), opacity: 0},
	}
	texts := []textOp{{x: 50, y: 20, color: paletteInk}}
	applyTextContrast(texts, fills)
	if texts[0].color != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("invisible small fill must not hide the dark shape: %#v", texts[0].color)
	}
}

func TestApplyTextContrastEqualAreaUsesTopmostShape(t *testing.T) {
	ink := paletteInk
	dark := toneColorForTest("neutral")
	light := color.NRGBA{R: 245, G: 245, B: 245, A: 255}
	mk := func(c color.NRGBA) shapeFill { return shapeFill{x: 0, y: 0, w: 100, h: 40, color: c, opacity: 1} }
	texts := []textOp{{x: 50, y: 20, color: ink}}
	applyTextContrast(texts, []shapeFill{mk(dark), mk(light)})
	if texts[0].color != ink {
		t.Fatalf("topmost light fill should keep ink: %#v", texts[0].color)
	}
	texts = []textOp{{x: 50, y: 20, color: ink}}
	applyTextContrast(texts, []shapeFill{mk(light), mk(dark)})
	if texts[0].color != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("topmost dark fill should switch to white: %#v", texts[0].color)
	}
}
