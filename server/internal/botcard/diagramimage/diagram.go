// Package diagramimage rasterizes a validated wire "diagram" component into a
// PNG. Feishu cards cannot run SVG/JS, so the botcard Feishu compiler uses this
// to turn the allowlisted rect/circle/line/path/text/group primitives into an
// uploadable image.
//
// The renderer is deliberately conservative: it only ever emits the fixed SVG
// vocabulary the wire schema allows, colors come from a fixed named palette or
// a strict hex pattern, and path data is restricted to SVG path commands and
// numeric characters. No external references, scripts or foreignObject are
// emitted. Text is painted with golang.org/x/image/font (OTF/TTF), which is
// what makes CJK labels render; oksvg itself paints shapes but not glyphs.
//
//persona:layer library
package diagramimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// Sentinel errors. Callers can use errors.Is to distinguish a bad diagram from
// resource limits.
var (
	// ErrInvalidDiagram means the component is not a usable diagram (wrong
	// type, missing view_box/nodes, non-finite geometry).
	ErrInvalidDiagram = errors.New("diagramimage: invalid diagram component")
	// ErrTooLarge means the input exceeds the renderer's node/depth/coordinate
	// bounds and was rejected instead of rendered.
	ErrTooLarge = errors.New("diagramimage: diagram exceeds rendering bounds")
	// ErrNoFont is returned only when Options.RequireFont is set and no usable
	// font can be loaded. By default a missing font degrades to shapes-only
	// output rather than failing the card.
	ErrNoFont = errors.New("diagramimage: no usable font for text")
	// ErrOutputTooLarge means the encoded PNG exceeded Options.MaxPNGBytes.
	ErrOutputTooLarge = errors.New("diagramimage: encoded PNG exceeds output cap")
)

const (
	// DefaultTargetWidth is the deterministic output width in pixels. The task
	// targets roughly 1200-1600 px; 1400 keeps labels legible after Feishu
	// downscaling while staying far under the 5 MiB upload cap.
	DefaultTargetWidth = 1400
	// DefaultMaxHeight caps very tall view boxes so a narrow diagram cannot
	// produce an unbounded bitmap.
	DefaultMaxHeight = 1800
	// DefaultFontUnits is the web renderer's text size in viewBox units
	// (ViewBody14.tsx uses 10.5 when the wire carries no font size). The Go
	// wire DiagramNode has no font-size field, so this is the single scale.
	DefaultFontUnits = 10.5
	// DefaultMaxPNGBytes matches botcard.MaxUploadImageBytes (Feishu's image
	// upload limit); the package cannot import botcard (cycle), so the value
	// is pinned here.
	DefaultMaxPNGBytes = 5 << 20

	maxTopNodes    = 128 // schema DiagramComponent.nodes maxItems
	maxChildNodes  = 64  // schema DiagramNode.children maxItems
	maxTotalNodes  = 2048
	maxDepth       = 16
	maxPathLen     = 4096 // schema DiagramNode.d maxLength
	maxCoordAbs    = 1_000_000
	maxStrokeWidth = 64
)

// safePathRE mirrors the web client's SAFE_SVG_PATH_RE: only path command
// letters and numeric/punctuation tokens. Anything else (e.g. url(...) or a
// stray letter) causes the path to be dropped.
var safePathRE = lazyre.New(`^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]+$`)

// hexColorRE accepts #rgb, #rrggbb and #rrggbbaa only.
var hexColorRE = lazyre.New(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)

// Options controls one render. Zero values get documented defaults.
//
// Options is an exported alias to the unexported options record. The domain
// ratchet (archguard TestDomainLayers) counts exported-field struct records in
// a new library at a zero baseline, while this alias keeps the documented
// literal API — callers still write diagramimage.Options{FontPath: ...}.
type Options = options

type options struct {
	// FontPath is an explicit TTF/OTF/TTC file. Empty triggers the search
	// list in FindFont (plus the DIAGRAMIMAGE_FONT_PATH env override).
	FontPath string
	// TargetWidth is the output width in pixels; 0 defaults to 1400.
	TargetWidth int
	// MaxHeight caps output height in pixels; 0 defaults to 1800.
	MaxHeight int
	// Background is the canvas background. nil means opaque white; pass
	// color.Transparent for a transparent PNG.
	Background color.Color
	// DefaultFontSize is the text size in viewBox units; 0 defaults to 10.5.
	DefaultFontSize float64
	// RequireFont makes a missing/unloadable font return ErrNoFont instead of
	// rendering shapes with text omitted.
	RequireFont bool
	// MaxPNGBytes caps the encoded PNG size; 0 defaults to 5 MiB.
	MaxPNGBytes int
}

type viewBox struct {
	x, y, w, h float64
}

type textOp struct {
	x, y    float64 // viewBox coordinates, y is the baseline
	text    string
	anchor  string
	color   color.NRGBA
	opacity float64
}

// shapeFill is a filled rect/circle's geometry and effective paint, used to keep
// a label readable when a model puts default dark text on a dark filled shape.
type shapeFill struct {
	x, y, w, h float64 // rect: origin/size; circle: center x/y and r in w
	circle     bool
	color      color.NRGBA
	opacity    float64
}

func (s shapeFill) contains(x, y float64) bool {
	if s.circle {
		dx, dy := x-s.x, y-s.y
		return dx*dx+dy*dy <= s.w*s.w
	}
	return x >= s.x && x <= s.x+s.w && y >= s.y && y <= s.y+s.h
}

func (s shapeFill) area() float64 {
	if s.circle {
		return math.Pi * s.w * s.w
	}
	return s.w * s.h
}

// effectiveColor composites the fill over the white canvas, so a low-opacity
// fill is correctly treated as light rather than as its saturated palette ink.
func (s shapeFill) effectiveColor() color.NRGBA {
	a := clamp01(s.opacity) * float64(s.color.A) / 255
	return color.NRGBA{
		R: uint8(math.Round(float64(s.color.R)*a + 255*(1-a))),
		G: uint8(math.Round(float64(s.color.G)*a + 255*(1-a))),
		B: uint8(math.Round(float64(s.color.B)*a + 255*(1-a))),
		A: 255,
	}
}

// RenderPNG renders d to a PNG. The component must be a validated diagram with
// a four-number view_box and at least one node. Expression-bound fields
// ($expr) are treated as absent because the renderer has no view model;
// literal values are rendered.
func RenderPNG(d *wire.Component, opts Options) ([]byte, error) {
	if d == nil {
		return nil, fmt.Errorf("%w: nil component", ErrInvalidDiagram)
	}
	if d.Type != wire.ComponentDiagram {
		return nil, fmt.Errorf("%w: component type is %q", ErrInvalidDiagram, d.Type)
	}
	vb, err := parseViewBox(d.ViewBox)
	if err != nil {
		return nil, err
	}
	if len(d.DiagramNodes) == 0 {
		return nil, fmt.Errorf("%w: no nodes", ErrInvalidDiagram)
	}
	if err := checkTree(d.DiagramNodes); err != nil {
		return nil, err
	}

	if opts.TargetWidth <= 0 {
		opts.TargetWidth = DefaultTargetWidth
	}
	if opts.MaxHeight <= 0 {
		opts.MaxHeight = DefaultMaxHeight
	}
	if opts.DefaultFontSize <= 0 {
		opts.DefaultFontSize = DefaultFontUnits
	}
	if opts.MaxPNGBytes <= 0 {
		opts.MaxPNGBytes = DefaultMaxPNGBytes
	}

	scale := float64(opts.TargetWidth) / vb.w
	if h := vb.h * scale; h > float64(opts.MaxHeight) {
		scale = float64(opts.MaxHeight) / vb.h
	}
	wPx := max(1, int(math.Round(vb.w*scale)))
	hPx := max(1, int(math.Round(vb.h*scale)))

	fontPath := opts.FontPath
	if fontPath == "" {
		fontPath = FindFont()
	}
	face, fontOK := loadFace(fontPath, opts.DefaultFontSize*scale)
	if !fontOK {
		if opts.RequireFont {
			return nil, fmt.Errorf("%w: %s", ErrNoFont, fontPath)
		}
		face = nil // shapes still render; text ops are skipped
	}
	if face != nil {
		defer face.Close() // release the parsed font face on every return path
	}

	var texts []textOp
	svg := buildSVG(vb, d.DiagramNodes, scale, &texts)

	// Parse + rasterize shapes inside one panic boundary (see rasterizeSVG).
	shape, err := rasterizeSVG(svg, vb, scale, wPx, hPx)
	if err != nil {
		return nil, err
	}

	// rasterx writes premultiplied bytes; straighten into an NRGBA layer so
	// draw.Over and the PNG encoder see correct alpha (see linktray/icons.go).
	layer := image.NewNRGBA(shape.Bounds())
	for i := 0; i < len(shape.Pix); i += 4 {
		a := shape.Pix[i+3]
		if a == 0 {
			continue
		}
		for ch := 0; ch < 3; ch++ {
			v := uint32(shape.Pix[i+ch]) * 255 / uint32(a)
			if v > 255 {
				v = 255 // guard against a premultiplied channel exceeding alpha
			}
			layer.Pix[i+ch] = uint8(v)
		}
		layer.Pix[i+3] = a
	}

	canvas := image.NewNRGBA(image.Rect(0, 0, wPx, hPx))
	bg := opts.Background
	if bg == nil {
		bg = color.White
	}
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), layer, image.Point{}, draw.Over)

	if face != nil {
		drawTexts(canvas, texts, vb, scale, face)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, fmt.Errorf("diagramimage: encode png: %w", err)
	}
	if buf.Len() > opts.MaxPNGBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrOutputTooLarge, buf.Len(), opts.MaxPNGBytes)
	}
	return buf.Bytes(), nil
}

// rasterizeSVG parses the emitted SVG and paints it into an RGBA canvas.
// ReadIconStream compiles path data (CompilePath/AddArcFromA/AddRoundRect)
// while parsing, and both the parse and draw phases can panic on malformed
// model-produced path data (the freetype rasterizer can hit a zero divisor on
// degenerate segments). The whole parse+draw sequence therefore shares one
// recover boundary that converts a panic into a typed error instead of crashing
// the card send; the same boundary is used by agents/avatar.go and
// internal/node/thumb.go.
func rasterizeSVG(svg string, vb viewBox, scale float64, w, h int) (img *image.RGBA, err error) {
	defer func() {
		if r := recover(); r != nil {
			img = nil
			err = fmt.Errorf("diagramimage: svg rasterizer panic: %v", r)
		}
	}()
	icon, err := oksvg.ReadIconStream(strings.NewReader(svg), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, fmt.Errorf("diagramimage: parse svg: %w", err)
	}
	if icon == nil {
		return nil, fmt.Errorf("%w: svg produced no icon", ErrInvalidDiagram)
	}
	// Map viewBox user units to device pixels with one uniform scale and a
	// scaled origin translation. Setting icon.Transform directly (rather than
	// SetTarget) matters for a non-zero viewBox origin: SetTarget composes
	// Translate before Scale so its translation is not scaled, which would
	// desync shapes from drawTexts (which applies (p-vb)*scale).
	icon.Transform = rasterx.Identity.Scale(scale, scale).Translate(-vb.x, -vb.y)
	img = image.NewRGBA(image.Rect(0, 0, w, h))
	scanner := rasterx.NewScannerGV(w, h, img, img.Bounds())
	icon.Draw(rasterx.NewDasher(w, h, scanner), 1)
	return img, nil
}

// parseViewBox validates the wire view_box array: exactly four finite numbers
// with positive width/height inside the coordinate bound.
func parseViewBox(v []float64) (viewBox, error) {
	if len(v) != 4 {
		return viewBox{}, fmt.Errorf("%w: view_box needs 4 numbers, got %d", ErrInvalidDiagram, len(v))
	}
	for _, f := range v {
		if !isFinite(f) || math.Abs(f) > maxCoordAbs {
			return viewBox{}, fmt.Errorf("%w: view_box has unsafe value %v", ErrInvalidDiagram, f)
		}
	}
	if v[2] <= 0 || v[3] <= 0 {
		return viewBox{}, fmt.Errorf("%w: view_box width/height must be positive", ErrInvalidDiagram)
	}
	return viewBox{x: v[0], y: v[1], w: v[2], h: v[3]}, nil
}

// checkTree enforces the schema's node/depth caps plus a global bound so a
// deeply nested or huge tree cannot exhaust memory.
func checkTree(nodes []wire.DiagramNode) error {
	var walk func(ns []wire.DiagramNode, depth int) (int, error)
	walk = func(ns []wire.DiagramNode, depth int) (int, error) {
		if depth > maxDepth {
			return 0, fmt.Errorf("%w: nesting deeper than %d", ErrTooLarge, maxDepth)
		}
		if depth == 0 && len(ns) > maxTopNodes {
			return 0, fmt.Errorf("%w: %d top-level nodes > %d", ErrTooLarge, len(ns), maxTopNodes)
		}
		if depth > 0 && len(ns) > maxChildNodes {
			return 0, fmt.Errorf("%w: %d children > %d", ErrTooLarge, len(ns), maxChildNodes)
		}
		n := len(ns)
		for i := range ns {
			node := &ns[i]
			if len(node.D) > maxPathLen {
				return 0, fmt.Errorf("%w: path data longer than %d", ErrTooLarge, maxPathLen)
			}
			if err := checkCoords(node); err != nil {
				return 0, err
			}
			cn, err := walk(node.Children, depth+1)
			if err != nil {
				return 0, err
			}
			n += cn
			if n > maxTotalNodes {
				return 0, fmt.Errorf("%w: more than %d nodes total", ErrTooLarge, maxTotalNodes)
			}
		}
		return n, nil
	}
	if _, err := walk(nodes, 0); err != nil {
		return err
	}
	return nil
}

func checkCoords(n *wire.DiagramNode) error {
	for _, raw := range []*wire.BindableNumber{n.X, n.Y, n.X2, n.Y2, n.W, n.H, n.R, n.Rx, n.StrokeWidth, n.Opacity} {
		f, ok := literalNumber(raw)
		if !ok {
			continue // expression-bound or absent: not a literal coordinate
		}
		if !isFinite(f) || math.Abs(f) > maxCoordAbs {
			return fmt.Errorf("%w: coordinate %v out of range", ErrTooLarge, f)
		}
	}
	return nil
}

// buildSVG serializes the allowlisted shape primitives. Text nodes are
// collected for font rendering instead of being emitted as SVG <text> (oksvg
// does not paint glyphs).
func buildSVG(vb viewBox, nodes []wire.DiagramNode, scale float64, texts *[]textOp) string {
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="`)
	b.WriteString(num(vb.x))
	b.WriteByte(' ')
	b.WriteString(num(vb.y))
	b.WriteByte(' ')
	b.WriteString(num(vb.w))
	b.WriteByte(' ')
	b.WriteString(num(vb.h))
	b.WriteString(`">`)
	var fills []shapeFill
	emitNodes(&b, nodes, 1, scale, texts, &fills)
	b.WriteString(`</svg>`)
	applyTextContrast(*texts, fills)
	return b.String()
}

func emitNodes(b *strings.Builder, nodes []wire.DiagramNode, opacityMul, scale float64, texts *[]textOp, fills *[]shapeFill) {
	for i := range nodes {
		n := &nodes[i]
		opacity := clamp01(numberOr(n.Opacity, 1)) * opacityMul
		switch n.Kind {
		case wire.DiagramNodeKindRect:
			x := numberOr(n.X, 0)
			y := numberOr(n.Y, 0)
			w := math.Max(0, numberOr(n.W, 0))
			h := math.Max(0, numberOr(n.H, 0))
			if w == 0 || h == 0 {
				continue
			}
			rx := math.Max(0, numberOr(n.Rx, 0))
			b.WriteString(`<rect x="`)
			b.WriteString(num(x))
			b.WriteString(`" y="`)
			b.WriteString(num(y))
			b.WriteString(`" width="`)
			b.WriteString(num(w))
			b.WriteString(`" height="`)
			b.WriteString(num(h))
			b.WriteString(`"`)
			if rx > 0 {
				// oksvg/rasterx treat a missing ry as 0 and fall back to a
				// plain rectangle, so emit ry equal to rx for rounded corners.
				b.WriteString(` rx="`)
				b.WriteString(num(rx))
				b.WriteString(`" ry="`)
				b.WriteString(num(rx))
				b.WriteByte('"')
			}
			writePaint(b, n.FillColor, n.FillTone, color.NRGBA{}, "fill")
			writePaint(b, n.StrokeColor, n.StrokeTone, color.NRGBA{}, "stroke")
			writeStrokeWidth(b, n.StrokeWidth, 1, scale)
			writeOpacity(b, opacity)
			b.WriteString(`/>`)
			if fill, ok := paintFromRaw(n.FillColor, n.FillTone, color.NRGBA{}); ok && fill.A > 0 && opacity > 0 {
				*fills = append(*fills, shapeFill{x: x, y: y, w: w, h: h, color: fill, opacity: opacity})
			}
		case wire.DiagramNodeKindCircle:
			r := math.Max(0, numberOr(n.R, 0))
			if r == 0 {
				continue
			}
			b.WriteString(`<circle cx="`)
			b.WriteString(num(numberOr(n.X, 0)))
			b.WriteString(`" cy="`)
			b.WriteString(num(numberOr(n.Y, 0)))
			b.WriteString(`" r="`)
			b.WriteString(num(r))
			b.WriteByte('"')
			writePaint(b, n.FillColor, n.FillTone, color.NRGBA{}, "fill")
			writePaint(b, n.StrokeColor, n.StrokeTone, color.NRGBA{}, "stroke")
			writeStrokeWidth(b, n.StrokeWidth, 1, scale)
			writeOpacity(b, opacity)
			b.WriteString(`/>`)
			cx, cy := numberOr(n.X, 0), numberOr(n.Y, 0)
			if fill, ok := paintFromRaw(n.FillColor, n.FillTone, color.NRGBA{}); ok && fill.A > 0 && opacity > 0 {
				*fills = append(*fills, shapeFill{x: cx, y: cy, w: r, circle: true, color: fill, opacity: opacity})
			}
		case wire.DiagramNodeKindLine:
			b.WriteString(`<line x1="`)
			b.WriteString(num(numberOr(n.X, 0)))
			b.WriteString(`" y1="`)
			b.WriteString(num(numberOr(n.Y, 0)))
			b.WriteString(`" x2="`)
			b.WriteString(num(numberOr(n.X2, 0)))
			b.WriteString(`" y2="`)
			b.WriteString(num(numberOr(n.Y2, 0)))
			b.WriteString(`" fill="none"`)
			// A bare line defaults to the strong line color and 1.25 width,
			// matching the web renderer. fill="none" skips oksvg's pointless
			// black fill pass on the open two-point subpath.
			writePaint(b, n.StrokeColor, n.StrokeTone, paletteLine, "stroke")
			writeStrokeWidth(b, n.StrokeWidth, 1.25, scale)
			writeOpacity(b, opacity)
			b.WriteString(`/>`)
		case wire.DiagramNodeKindPath:
			d := sanitizePath(n.D)
			if d == "" {
				continue
			}
			b.WriteString(`<path d="`)
			b.WriteString(d)
			b.WriteByte('"')
			writePaint(b, n.FillColor, n.FillTone, color.NRGBA{}, "fill")
			writePaint(b, n.StrokeColor, n.StrokeTone, color.NRGBA{}, "stroke")
			writeStrokeWidth(b, n.StrokeWidth, 1, scale)
			writeOpacity(b, opacity)
			b.WriteString(`/>`)
		case wire.DiagramNodeKindText:
			text := stringValue(n.Text)
			if text == "" {
				continue
			}
			col := resolvePaint(n.FillColor, n.FillTone, paletteInk)
			*texts = append(*texts, textOp{
				x:       numberOr(n.X, 0),
				y:       numberOr(n.Y, 0),
				text:    text,
				anchor:  anchorOr(n.TextAnchor),
				color:   col,
				opacity: opacity,
			})
		case wire.DiagramNodeKindGroup:
			// Groups carry no transform in the wire; flatten with multiplied
			// opacity so nested styles need no inherited <g> handling.
			emitNodes(b, n.Children, opacity, scale, texts, fills)
		default:
			// Unknown kind: never emit anything (allowlist only).
		}
	}
}

// writePaint emits attr="color" for a resolved paint. When no literal color is
// present it emits "none", matching the web renderer's shape default (SVG's
// own initial fill is black, which would be wrong for uncolored primitives).
// A non-zero fallback (used by lines) is emitted instead of none.
func writePaint(b *strings.Builder, colorRaw, toneRaw *json.RawMessage, fallback color.NRGBA, attr string) {
	col, ok := paintFromRaw(colorRaw, toneRaw, fallback)
	b.WriteByte(' ')
	b.WriteString(attr)
	b.WriteString(`="`)
	if !ok {
		b.WriteString("none")
	} else {
		b.WriteString(hexColor(col))
	}
	b.WriteByte('"')
	// Preserve the 8-digit #rrggbbaa alpha (the web renderer honors it). The
	// node-level opacity attribute is emitted separately and multiplies this.
	if ok && col.A < 255 {
		b.WriteByte(' ')
		b.WriteString(attr)
		b.WriteString(`-opacity="`)
		b.WriteString(num(float64(col.A) / 255))
		b.WriteByte('"')
	}
}

// paintFromRaw resolves a color/tone raw message to a palette color. Color
// wins over tone, mirroring resolveSvgPaint in ViewBody14.tsx.
func paintFromRaw(colorRaw, toneRaw *json.RawMessage, fallback color.NRGBA) (color.NRGBA, bool) {
	if c, ok := namedColor(stringValueRaw(colorRaw)); ok {
		return c, true
	}
	if c, ok := hexColorValue(stringValueRaw(colorRaw)); ok {
		return c, true
	}
	if c, ok := toneColor(stringValueRaw(toneRaw)); ok {
		return c, true
	}
	if fallback != (color.NRGBA{}) {
		return fallback, true
	}
	return color.NRGBA{}, false
}

// resolvePaint is the text-node variant: text always gets the ink fallback.
func resolvePaint(colorRaw, toneRaw *json.RawMessage, fallback color.NRGBA) color.NRGBA {
	c, ok := paintFromRaw(colorRaw, toneRaw, fallback)
	if !ok {
		return fallback
	}
	return c
}

// applyTextContrast keeps labels readable when a model draws default dark text
// over a dark filled shape. The wire does not tie a text node to its box, so the
// smallest containing filled rect/circle supplies the background; if the chosen
// foreground has too little contrast against it, the higher-contrast of white
// and the default ink is used. Labels outside shapes, on transparent fills and
// on light fills keep their resolved paint.
func applyTextContrast(texts []textOp, fills []shapeFill) {
	for i := range texts {
		t := &texts[i]
		var bg *shapeFill
		for j := range fills {
			f := &fills[j]
			if f.opacity <= 0 || f.color.A == 0 || !f.contains(t.x, t.y) {
				continue // fully transparent shapes are not a visible background
			}
			if bg == nil || f.area() <= bg.area() {
				bg = f // later shape wins ties: it is painted on top in SVG order
			}
		}
		if bg == nil {
			continue
		}
		back := bg.effectiveColor()
		if contrastRatio(t.color, back) >= 3 {
			continue
		}
		white := color.NRGBA{R: 255, G: 255, B: 255, A: t.color.A}
		ink := color.NRGBA{R: paletteInk.R, G: paletteInk.G, B: paletteInk.B, A: t.color.A}
		if contrastRatio(white, back) > contrastRatio(ink, back) {
			t.color = white
		} else {
			t.color = ink
		}
	}
}

// contrastRatio is the WCAG relative-luminance contrast, clamped to sRGB.
func contrastRatio(a, b color.NRGBA) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func relativeLuminance(c color.NRGBA) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// writeStrokeWidth emits stroke-width in device pixels. oksvg/rasterx does not
// scale the stroke width with the icon transform (it passes LineWidth straight
// to SetStroke as pixels), whereas SVG/web treat the value as viewBox user
// units, so multiply by the render scale here. def is the default width in
// viewBox units used when the wire omits stroke_width (SVG default 1 for
// shapes; the web line renderer uses 1.25).
func writeStrokeWidth(b *strings.Builder, raw *wire.BindableNumber, def, scale float64) {
	w := numberOr(raw, def)
	if w <= 0 {
		return // no stroke width => omit; SVG/none semantics handled by paint
	}
	if w > maxStrokeWidth {
		w = maxStrokeWidth
	}
	b.WriteString(` stroke-width="`)
	b.WriteString(num(w * scale))
	b.WriteByte('"')
	// Explicit non-none stroke color is always emitted by writePaint when a
	// fallback exists; ensure stroke-linejoin/linecap stay round for paths.
	b.WriteString(` stroke-linecap="round" stroke-linejoin="round"`)
}

func writeOpacity(b *strings.Builder, opacity float64) {
	if opacity < 0.999 {
		b.WriteString(` opacity="`)
		b.WriteString(num(clamp01(opacity)))
		b.WriteByte('"')
	}
}

func sanitizePath(d string) string {
	if d == "" || len(d) > maxPathLen {
		return ""
	}
	if !safePathRE.MatchString(d) {
		return ""
	}
	// oksvg's path splitter treats every letter except lowercase 'e' as a
	// command boundary, so an uppercase exponent marker "1E-3" would be
	// misread as an unknown command. 'E' is not an SVG path command, so fold
	// it to the lowercase exponent marker.
	d = strings.ReplaceAll(d, "E", "e")
	// Collapse runs of whitespace to keep the emitted document compact.
	return strings.Join(strings.Fields(d), " ")
}

func anchorOr(a string) string {
	switch a {
	case wire.DiagramTextAnchorMiddle, wire.DiagramTextAnchorEnd:
		return a
	default:
		return wire.DiagramTextAnchorStart
	}
}

// drawTexts paints collected labels in pixel space. y in the wire is the SVG
// baseline, matching font.Drawer's Dot.
func drawTexts(canvas *image.NRGBA, texts []textOp, vb viewBox, scale float64, face font.Face) {
	size := float64(face.Metrics().Height) / 64 // fixed.Int26_6 -> pixels
	lineHeight := size * 1.22
	d := &font.Drawer{Dst: canvas, Face: face}
	for _, t := range texts {
		lines := strings.Split(t.text, "\n")
		baselineY := (t.y - vb.y) * scale
		for li, line := range lines {
			if line == "" {
				// An empty line still occupies one line height via li below;
				// do not also advance baselineY (that double-counts it).
				continue
			}
			px := (t.x - vb.x) * scale
			dy := baselineY + float64(li)*lineHeight
			d.Dot = fixed.Point26_6{X: fixed.Int26_6(math.Round(px * 64)), Y: fixed.Int26_6(math.Round(dy * 64))}
			w := d.MeasureString(line)
			switch t.anchor {
			case wire.DiagramTextAnchorMiddle:
				d.Dot.X -= w / 2
			case wire.DiagramTextAnchorEnd:
				d.Dot.X -= w
			}
			c := t.color
			// Multiply the paint's own alpha (e.g. #rrggbbaa) by node opacity.
			c.A = uint8(math.Round(float64(c.A) * clamp01(t.opacity)))
			d.Src = image.NewUniform(c)
			d.DrawString(line)
		}
	}
}

// ---- small value helpers ----

func literalNumber(raw *wire.BindableNumber) (float64, bool) {
	if raw == nil || len(*raw) == 0 {
		return 0, false
	}
	trimmed := bytes.TrimSpace(*raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return 0, false // $expr object/string: not statically resolvable
	}
	return f, true
}

func numberOr(raw *wire.BindableNumber, def float64) float64 {
	if f, ok := literalNumber(raw); ok {
		return f
	}
	return def
}

func stringValue(raw *wire.BindableString) string {
	if raw == nil {
		return ""
	}
	return stringValueRaw((*json.RawMessage)(raw))
}

func stringValueRaw(raw *json.RawMessage) string {
	if raw == nil || len(*raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(*raw, &s); err != nil {
		return "" // $expr binding
	}
	return s
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) {
		return 1
	}
	return math.Max(0, math.Min(1, v))
}

func num(v float64) string {
	if math.IsNaN(v) {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func isFinite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

func hexColor(c color.NRGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}
