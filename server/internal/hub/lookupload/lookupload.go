// Package lookupload turns validated uploaded look frames into the persona package file set the hub writes for an
// upload: scaled avatar PNGs, the .edit/ APNG masters, and the per-state dot frames with their marks, plus the
// persona.json projection. It is a pure image/metadata projection with no hub, store or I/O dependency, kept out of
// the hub root package so the root stays focused on routes, validation and storage orchestration.
//
//persona:layer library
package lookupload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"time"

	"golang.org/x/image/draw"

	"github.com/nwverse/persona/server/internal/lookmedia"
)

const (
	// Kind is persona.json's source.kind for a look the hub built from an upload.
	Kind = "upload"
	// EditDir holds the unmarked frame masters (ignored by the persona walker) used for later PATCH edits.
	EditDir = ".edit"
	// DotSide is the dot frame side in pixels (48 pt @3x).
	DotSide = lookmedia.DotSide // 144 px
	// superSampling draws dot marks at this multiple and scales down for smooth edges.
	superSampling = 3
)

// avatarSides are the avatar sides; the apps pick the smallest one big enough for what they draw.
var avatarSides = []int{64, 128, 256, 512}

var (
	accent   = color.NRGBA{0xF0, 0x8C, 0x1E, 0xFF} // the working arc and the lit thinking dot: Mochi's orange
	needsYou = color.NRGBA{0xE5, 0x48, 0x4D, 0xFF} // make_persona.py's NEEDS_YOU
	dim      = color.NRGBA{150, 150, 158, 0xFF}    // the thinking dots not lit
	offlineZ = color.NRGBA{72, 72, 84, 0xFF}       // the offline z's
	white    = color.NRGBA{0xFF, 0xFF, 0xFF, 0xFF}
)

// OwnState is one state whose frames the user supplied themselves. Its fields stay unexported so a new library
// package introduces no exported-field records; NewOwnState builds it and BuildFiles reads it inside the package.
type OwnState struct {
	frames []lookmedia.Frame
	mark   bool
}

// NewOwnState builds an OwnState from the caller's frames and mark choice.
func NewOwnState(frames []lookmedia.Frame, mark bool) OwnState {
	return OwnState{frames: frames, mark: mark}
}

// DotState is the dot frame manifest entry for one state.
type DotState struct {
	file   string
	fps    int
	frames int
}

// NewDotState builds a dot entry that names only its file (fps/frames are omitted for a still).
func NewDotState(file string) DotState { return DotState{file: file} }

// File is the dot PNG path inside the package.
func (d DotState) File() string { return d.file }

// SourceColor records the chosen theme color provenance.
type SourceColor struct {
	seed string
	auto bool
}

// NewSourceColor builds a source color provenance.
func NewSourceColor(seed string, auto bool) *SourceColor {
	return &SourceColor{seed: seed, auto: auto}
}

// Seed is the hex seed (or the color mode) recorded for the color.
func (c *SourceColor) Seed() string {
	if c == nil {
		return ""
	}
	return c.seed
}

// Auto reports whether the color was extracted automatically.
func (c *SourceColor) Auto() bool { return c != nil && c.auto }

// SourceState records whether a state has its own picture and whether its mark is drawn.
type SourceState struct {
	own  bool
	mark bool
}

// NewSourceState builds a source state flag pair.
func NewSourceState(own, mark bool) SourceState { return SourceState{own: own, mark: mark} }

// Own reports whether the state uses the user's own frames.
func (s SourceState) Own() bool { return s.own }

// Mark reports whether the state's mark is drawn.
func (s SourceState) Mark() bool { return s.mark }

// Source is persona.json's source block for an uploaded look.
type Source struct {
	kind       string
	uploadedAt string
	color      *SourceColor
	states     map[string]SourceState
}

// NewSource builds the source block for an uploaded look.
func NewSource(kind, uploadedAt string, color *SourceColor, states map[string]SourceState) Source {
	return Source{kind: kind, uploadedAt: uploadedAt, color: color, states: states}
}

// Kind is the source kind ("upload").
func (s Source) Kind() string { return s.kind }

// UploadedAt is the RFC3339 upload timestamp.
func (s Source) UploadedAt() string { return s.uploadedAt }

// Color is the chosen theme color provenance, or nil for a legacy manifest without it.
func (s Source) Color() *SourceColor { return s.color }

// States is the per-state own/mark map.
func (s Source) States() map[string]SourceState { return s.states }

// Manifest is the full persona.json the hub reads and writes for uploaded looks. Its fields are unexported: the
// JSON wire shape lives in manifestWire below, and the hub reads it through accessors.
type Manifest struct {
	format          int
	id              string
	name            string
	subtitle        string
	avatarSizes     map[string]string
	avatarSafe      float64
	dotSize         int
	dotStates       map[string]DotState
	colors          *lookmedia.LookColors
	appIconFallback string
	source          Source
}

// Format is the persona format version.
func (m Manifest) Format() int { return m.format }

// ID is the look id.
func (m Manifest) ID() string { return m.id }

// Name is the display name.
func (m Manifest) Name() string { return m.name }

// Subtitle is the optional subtitle.
func (m Manifest) Subtitle() string { return m.subtitle }

// AvatarSizes maps each avatar side to its package path.
func (m Manifest) AvatarSizes() map[string]string { return m.avatarSizes }

// DotSize is the canonical dot side in pixels.
func (m Manifest) DotSize() int { return m.dotSize }

// DotStates maps each state to its dot manifest entry.
func (m Manifest) DotStates() map[string]DotState { return m.dotStates }

// Colors is the resolved light/dark palette, or nil when the manifest has none.
func (m Manifest) Colors() *lookmedia.LookColors { return m.colors }

// AppIconFallback is the default app icon look id.
func (m Manifest) AppIconFallback() string { return m.appIconFallback }

// Source is the upload provenance block.
func (m Manifest) Source() Source { return m.source }

// The wire structs below carry persona.json's exact JSON tags. They are unexported types, so a new library package
// introduces no exported-field record; only the tags define the file format.

type manifestWire struct {
	Format   int    `json:"format"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Subtitle string `json:"subtitle,omitempty"`
	Avatar   struct {
		Sizes map[string]string `json:"sizes"`
		Safe  float64           `json:"safe"`
	} `json:"avatar"`
	Dot struct {
		Size   int                `json:"size"`
		States map[string]dotWire `json:"states"`
	} `json:"dot"`
	Colors          *lookmedia.LookColors `json:"colors,omitempty"`
	AppIconFallback string                `json:"app_icon_fallback,omitempty"`
	Source          sourceWire            `json:"source"`
}

type dotWire struct {
	File   string `json:"file"`
	FPS    int    `json:"fps,omitempty"`
	Frames int    `json:"frames,omitempty"`
}

type sourceColorWire struct {
	Seed string `json:"seed"`
	Auto bool   `json:"auto"`
}

type sourceStateWire struct {
	Own  bool `json:"own"`
	Mark bool `json:"mark"`
}

type sourceWire struct {
	Kind       string                     `json:"kind"`
	UploadedAt string                     `json:"uploaded_at"`
	Color      *sourceColorWire           `json:"color,omitempty"`
	States     map[string]sourceStateWire `json:"states,omitempty"`
}

// UnmarshalJSON decodes persona.json's wire shape into the unexported Manifest fields.
func (m *Manifest) UnmarshalJSON(raw []byte) error {
	var w manifestWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	m.format = w.Format
	m.id = w.ID
	m.name = w.Name
	m.subtitle = w.Subtitle
	m.avatarSizes = w.Avatar.Sizes
	m.avatarSafe = w.Avatar.Safe
	m.dotSize = w.Dot.Size
	m.dotStates = make(map[string]DotState, len(w.Dot.States))
	for state, d := range w.Dot.States {
		m.dotStates[state] = DotState{file: d.File, fps: d.FPS, frames: d.Frames}
	}
	m.colors = w.Colors
	m.appIconFallback = w.AppIconFallback
	m.source = sourceFromWire(w.Source)
	return nil
}

func sourceFromWire(w sourceWire) Source {
	s := Source{kind: w.Kind, uploadedAt: w.UploadedAt}
	if w.Color != nil {
		s.color = &SourceColor{seed: w.Color.Seed, auto: w.Color.Auto}
	}
	if len(w.States) > 0 {
		s.states = make(map[string]SourceState, len(w.States))
		for state, st := range w.States {
			s.states[state] = SourceState{own: st.Own, mark: st.Mark}
		}
	}
	return s
}

// BuildFiles projects one complete package file set for an uploaded look. states is the canonical ordered state
// list (owned by the hub root) and format/appIconFallback are the persona.json format and default look id.
func BuildFiles(states []string, format int, appIconFallback, id, name, subtitle string, mainFrames []lookmedia.Frame, ownStates map[string]OwnState, colorMode string, chosenColor color.NRGBA, at time.Time) (map[string][]byte, error) {
	files := map[string][]byte{}
	sizes := map[string]string{}
	if err := AddAvatarFiles(files, sizes, mainFrames[0].Image()); err != nil {
		return nil, err
	}
	if len(mainFrames) > 1 {
		b, err := EncodeEditFrames(mainFrames)
		if err != nil {
			return nil, err
		}
		files[EditDir+"/main.png"] = b
	}

	dotStates := make(map[string]DotState, len(states))
	sourceStates := make(map[string]SourceState)
	for _, st := range states {
		dotFile := "dot/" + st + ".png"
		if own, ok := ownStates[st]; ok {
			editBytes, err := EncodeEditFrames(own.frames)
			if err != nil {
				return nil, err
			}
			files[EditDir+"/"+st+".png"] = editBytes
			entry, data, err := RenderOwnDotState(st, own.frames, own.mark)
			if err != nil {
				return nil, err
			}
			files[dotFile] = data
			dotStates[st] = entry
			sourceStates[st] = SourceState{own: true, mark: own.mark}
		} else {
			entry, data, err := RenderAutoDotState(st, mainFrames)
			if err != nil {
				return nil, err
			}
			files[dotFile] = data
			dotStates[st] = entry
		}
	}

	var (
		pal      lookmedia.LookColors
		srcColor SourceColor
	)
	if colorMode == "auto" {
		p, s := lookmedia.ExtractAutoSeed(mainFrames[0].Image())
		pal = lookmedia.Palette(p, s)
		srcColor = SourceColor{seed: lookmedia.FormatHexColor(p), auto: true}
	} else {
		pal = lookmedia.Palette(chosenColor, lookmedia.DefaultSecondary(chosenColor))
		srcColor = SourceColor{seed: colorMode, auto: false}
	}

	manifestBytes, err := MarshalManifest(format, appIconFallback, id, name, subtitle, sizes, dotStates, &pal, Source{
		kind:       Kind,
		uploadedAt: at.Format(time.RFC3339),
		color:      &srcColor,
		states:     sourceStates,
	})
	if err != nil {
		return nil, err
	}
	files["persona.json"] = manifestBytes
	return files, nil
}

// AddAvatarFiles writes every avatar side from frame0 into files and records the side->path map.
func AddAvatarFiles(files map[string][]byte, sizes map[string]string, frame0 *image.RGBA) error {
	for _, side := range avatarSides {
		f := fmt.Sprintf("avatar/%d.png", side)
		b, err := EncodePNG(Scaled(frame0, side))
		if err != nil {
			return err
		}
		files[f] = b
		sizes[fmt.Sprint(side)] = f
	}
	return nil
}

// EncodeEditFrames scales unmarked square frames to dot size and encodes them as PNG/APNG for .edit/ (never original bytes).
func EncodeEditFrames(frames []lookmedia.Frame) ([]byte, error) {
	small := make([]lookmedia.Frame, len(frames))
	for i, f := range frames {
		img := f.Image()
		if img.Bounds().Dx() != DotSide || img.Bounds().Dy() != DotSide {
			img = Scaled(img, DotSide)
		}
		small[i] = lookmedia.NewFrame(img, f.DelayMS())
	}
	return lookmedia.EncodeAPNG(small)
}

// RenderAutoDotState renders an automatic state from the main frames. Automatic offline always stays still.
func RenderAutoDotState(state string, mainFrames []lookmedia.Frame) (DotState, []byte, error) {
	src := mainFrames
	// Automatic offline always stays still (frame 0, gray, asleep).
	if state == "offline" && len(src) > 1 {
		src = []lookmedia.Frame{lookmedia.NewFrame(mainFrames[0].Image(), 0)}
	}
	return renderDotFrames(state, src, state != "idle")
}

// RenderOwnDotState renders a state with the user's own frames and an explicit mark choice.
func RenderOwnDotState(state string, frames []lookmedia.Frame, mark bool) (DotState, []byte, error) {
	return renderDotFrames(state, frames, mark && state != "idle")
}

func renderDotFrames(state string, frames []lookmedia.Frame, marked bool) (DotState, []byte, error) {
	rendered := make([]lookmedia.Frame, len(frames))
	for i, f := range frames {
		rendered[i] = lookmedia.NewFrame(
			RenderDot(f.Image(), state, marked),
			f.DelayMS(),
		)
	}
	data, count, fps, err := lookmedia.EncodeDotAPNG(rendered, lookmedia.MaxDotFileBytes)
	if err != nil {
		return DotState{}, nil, err
	}
	entry := DotState{file: "dot/" + state + ".png"}
	if count > 1 {
		entry.fps = fps
		entry.frames = count
	}
	return entry, data, nil
}

// MarshalManifest builds the indented persona.json bytes for an uploaded look.
func MarshalManifest(format int, appIconFallback, id, name, subtitle string, sizes map[string]string, states map[string]DotState, colors *lookmedia.LookColors, src Source) ([]byte, error) {
	var w manifestWire
	w.Format = format
	w.ID = id
	w.Name = name
	w.Subtitle = subtitle
	w.Avatar.Sizes = sizes
	w.Avatar.Safe = 1
	w.Dot.Size = DotSide
	w.Dot.States = make(map[string]dotWire, len(states))
	for state, entry := range states {
		w.Dot.States[state] = dotWire{File: entry.file, FPS: entry.fps, Frames: entry.frames}
	}
	w.Colors = colors
	w.AppIconFallback = appIconFallback
	w.Source = sourceToWire(src)
	raw, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func sourceToWire(s Source) sourceWire {
	w := sourceWire{Kind: s.kind, UploadedAt: s.uploadedAt}
	if s.color != nil {
		w.Color = &sourceColorWire{Seed: s.color.seed, Auto: s.color.auto}
	}
	if len(s.states) > 0 {
		w.States = make(map[string]sourceStateWire, len(s.states))
		for state, st := range s.states {
			w.States[state] = sourceStateWire{Own: st.own, Mark: st.mark}
		}
	}
	return w
}

// Scaled resizes src to a square side×side RGBA with smooth Catmull-Rom sampling.
func Scaled(src image.Image, side int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.CatmullRom.Scale(out, out.Bounds(), src, src.Bounds(), draw.Src, nil)
	return out
}

// EncodePNG encodes img as a best-compression PNG.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderDot renders one dot frame: the image in a circle with the subtle white rim, plus the state's mark when
// marked is true (drawn at superSampling times the size and scaled down). Mark colors stay unchanged.
func RenderDot(square *image.RGBA, state string, marked bool) *image.RGBA {
	W := DotSide * superSampling
	c := &canvas{RGBA: image.NewRGBA(image.Rect(0, 0, W, W)), w: float64(W)}
	photo := Scaled(square, W)
	if marked && state == "offline" {
		grayOut(photo)
	}
	c.circle(photo)
	c.ring(0.012, color.NRGBA{0xFF, 0xFF, 0xFF, 110}) // the white rim every package has
	if marked {
		switch state {
		case "thinking":
			c.thinking()
		case "working":
			c.ring(0.075, withAlpha(accent, 60))
			c.arc(0.075, -90, 20, accent) // frame 0 of the generated packages: from the top, a third of the way round
		case "needs_you":
			c.ring(0.07, needsYou)
		case "offline":
			c.sleeping()
		}
	}
	return Scaled(c.RGBA, DotSide)
}

// canvas draws the dot's marks on a W×W image: shapes are given in fractions of the side, colors blended over what is
// there (supersampling smooths their edges).
type canvas struct {
	*image.RGBA
	w float64
}

// circle puts photo inside the circle the frame is, leaving the corners clear.
func (c *canvas) circle(photo *image.RGBA) {
	r := c.w / 2
	for y := 0; y < c.Rect.Dy(); y++ {
		for x := 0; x < c.Rect.Dx(); x++ {
			if math.Hypot(float64(x)+0.5-r, float64(y)+0.5-r) <= r {
				c.SetRGBA(x, y, photo.RGBAAt(x, y))
			}
		}
	}
}

// ring is a ring of width wf (a fraction of the side) along the inside of the edge.
func (c *canvas) ring(wf float64, col color.NRGBA) {
	c.arc(wf, 0, 360, col)
}

// arc is the ring between from and to degrees (0 at three o'clock, clockwise, as PIL's arc), with round ends.
func (c *canvas) arc(wf, from, to float64, col color.NRGBA) {
	w := c.w * wf
	r := c.w/2 - w/2 // the middle of the stroke
	full := to-from >= 360
	cx := c.w / 2
	end := func(deg float64) (float64, float64) {
		a := deg * math.Pi / 180
		return cx + r*math.Cos(a), cx + r*math.Sin(a)
	}
	ax, ay := end(from)
	bx, by := end(to)
	c.each(func(x, y float64) bool {
		d := math.Abs(math.Hypot(x-cx, y-cx) - r)
		if d > w/2 {
			return false
		}
		if full {
			return true
		}
		deg := math.Mod(math.Atan2(y-cx, x-cx)*180/math.Pi-from+720, 360)
		return deg <= to-from || math.Hypot(x-ax, y-ay) <= w/2 || math.Hypot(x-bx, y-by) <= w/2
	}, col)
}

// thinking is the thought bubble at the top right with three dots, the first one lit (frame 0 of the generated packs).
func (c *canvas) thinking() {
	W := c.w
	cx, cy, r := W*0.76, W*0.19, W*0.15
	halfW, halfH := r, r*0.72
	bubble := func(x, y float64) bool { return inRoundRect(x, y, cx-halfW, cy-halfH, cx+halfW, cy+halfH, halfH) }
	tail := func(x, y float64) bool { return math.Hypot(x-(cx-r*0.7), y-(cy+r*0.77)) <= r*0.15 }
	// A soft outline first, so the white bubble stays apart from a light picture.
	outline := W * 0.012
	c.each(func(x, y float64) bool {
		return inRoundRect(x, y, cx-halfW-outline, cy-halfH-outline, cx+halfW+outline, cy+halfH+outline, halfH+outline) ||
			math.Hypot(x-(cx-r*0.7), y-(cy+r*0.77)) <= r*0.15+outline
	}, color.NRGBA{0, 0, 0, 40})
	c.each(func(x, y float64) bool { return bubble(x, y) || tail(x, y) }, color.NRGBA{0xFF, 0xFF, 0xFF, 250})
	for k := range 3 {
		x0 := cx + float64(k-1)*r*0.55
		rr, col := r*0.14, dim
		if k == 0 {
			rr, col = r*0.17, accent
		}
		c.each(func(x, y float64) bool { return math.Hypot(x-x0, y-cy) <= rr }, col)
	}
}

// sleeping is three z's rising out of the top right, on a light halo so they read on a dark picture too.
func (c *canvas) sleeping() {
	W := c.w
	stroke := math.Max(2, W*0.026)
	// A still frame: the z's apart, growing and fading as they rise (the generated packages move them up instead).
	for k, z := range [3]struct{ x, y, size float64 }{{0.60, 0.40, 0.07}, {0.70, 0.27, 0.09}, {0.81, 0.11, 0.11}} {
		size := W * z.size
		x, y := W*z.x, W*z.y
		a := 255 - 40*k
		pts := [][2]float64{{x, y}, {x + size, y}, {x, y + size}, {x + size, y + size}}
		near := func(width float64) func(px, py float64) bool {
			return func(px, py float64) bool {
				for i := range 3 {
					if segmentDist(px, py, pts[i], pts[i+1]) <= width/2 {
						return true
					}
				}
				return false
			}
		}
		c.each(near(stroke*2), withAlpha(white, uint8(a*3/5)))
		c.each(near(stroke), withAlpha(offlineZ, uint8(a)))
	}
}

// each blends col over every pixel whose center in is true for.
func (c *canvas) each(in func(x, y float64) bool, col color.NRGBA) {
	for y := 0; y < c.Rect.Dy(); y++ {
		for x := 0; x < c.Rect.Dx(); x++ {
			if in(float64(x)+0.5, float64(y)+0.5) {
				c.blend(x, y, col)
			}
		}
	}
}

// blend puts col (straight alpha) over the pixel (premultiplied): out = col·a + dst·(1 − a).
func (c *canvas) blend(x, y int, col color.NRGBA) {
	a := uint32(col.A)
	if a == 0 {
		return
	}
	d := c.RGBAAt(x, y)
	mix := func(s, d uint8) uint8 { return uint8((uint32(s)*a + uint32(d)*(255-a)) / 255) }
	c.SetRGBA(x, y, color.RGBA{R: mix(col.R, d.R), G: mix(col.G, d.G), B: mix(col.B, d.B), A: uint8(a + uint32(d.A)*(255-a)/255)})
}

func withAlpha(c color.NRGBA, a uint8) color.NRGBA {
	c.A = a
	return c
}

// grayOut fades the picture to the offline state's gray: color down to a fifth, a little darker.
func grayOut(img *image.RGBA) {
	for i := 0; i+3 < len(img.Pix); i += 4 {
		r, g, b := float64(img.Pix[i]), float64(img.Pix[i+1]), float64(img.Pix[i+2])
		l := 0.299*r + 0.587*g + 0.114*b
		f := func(v float64) uint8 { return uint8(math.Max(0, math.Min(255, (l+(v-l)*0.2)*0.92))) }
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = f(r), f(g), f(b)
	}
}

func inRoundRect(x, y, x0, y0, x1, y1, rad float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Max(x0+rad, math.Min(x, x1-rad))
	cy := math.Max(y0+rad, math.Min(y, y1-rad))
	return math.Hypot(x-cx, y-cy) <= rad
}

func segmentDist(px, py float64, a, b [2]float64) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t := 0.0
	if l := dx*dx + dy*dy; l > 0 {
		t = math.Max(0, math.Min(1, ((px-a[0])*dx+(py-a[1])*dy)/l))
	}
	return math.Hypot(px-(a[0]+t*dx), py-(a[1]+t*dy))
}
