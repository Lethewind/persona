package importer

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

const (
	impTileW   = 200
	impLabelH  = 18
	impLabelPx = 28
)

type impTile struct {
	img   *image.NRGBA
	label string
}

// Preview renders the contact sheet for a loaded pack and writes it as a
// PNG (PACK_FORMAT.md 10.7).
func Preview(p *rig.Pack, path string) error {
	if err := checkPreviewPath(path); err != nil {
		return err
	}
	if int64(p.W*p.H)*int64(len(p.Variants())) > 128<<20 {
		return impFail("preview exceeds the image memory budget")
	}
	sheet, err := contactSheet(p)
	if err != nil {
		return impFail("%s: cannot build the preview (%s)", path, impOneLine(err.Error()))
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := enc.Encode(&buf, sheet); err != nil {
		return impFail("%s: cannot encode the preview (%s)", path, impOneLine(err.Error()))
	}
	abs, _ := filepath.Abs(path)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return impFail("%s: cannot write the preview (%s)", path, impOSErrText(err))
	}
	if err := os.WriteFile(abs, buf.Bytes(), 0o644); err != nil {
		return impFail("%s: cannot write the preview (%s)", path, impOSErrText(err))
	}
	return nil
}

// impRenderCopy calls the reused renderer and copies the frame immediately.
func impRenderCopy(r *rig.Renderer, st rig.State) *image.NRGBA {
	src := r.Render(st)
	b := src.Bounds()
	out := image.NewNRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		srcOff := src.PixOffset(b.Min.X, y)
		dstOff := out.PixOffset(b.Min.X, y)
		copy(out.Pix[dstOff:dstOff+4*b.Dx()], src.Pix[srcOff:srcOff+4*b.Dx()])
	}
	return out
}

// contactSheet builds the full diagnostic sheet: variant frames and rig
// view, eye states and gazes, mouth shapes, brows, overlays and looks.
func contactSheet(p *rig.Pack) (*image.NRGBA, error) {
	r := rig.NewRenderer(p)
	rows := [][]impTile{}

	row0 := []impTile{}
	for i, v := range p.Variants() {
		frame := impRenderCopy(r, rig.Rest(i))
		row0 = append(row0, impMakeTile(frame, "variant "+impDocID(v), false))
	}
	rigFrame := impRenderCopy(r, rig.Rest(0))
	row0 = append(row0, impMakeTile(impRigView(p, rigFrame), "rig regions", false))
	rows = append(rows, row0)

	parts := p.Spec["parts"].(Doc)
	eyes := parts["eyes"].([]any)
	eyeRect := impUnionRect(eyes)

	eyeStates := []string{}
	if firstEye, ok := eyes[0].(Doc); ok {
		if states, ok := firstEye["states"].(Doc); ok {
			eyeStates = impSortedKeys(states)
		}
	}
	// Python order: open/half/closed first alphabetically as
	// closed, half, open, then every extra state alphabetically.
	sort.SliceStable(eyeStates, func(i, j int) bool {
		return impEyeStateOrder(eyeStates[i]) < impEyeStateOrder(eyeStates[j]) ||
			(impEyeStateOrder(eyeStates[i]) == impEyeStateOrder(eyeStates[j]) && eyeStates[i] < eyeStates[j])
	})
	row := []impTile{}
	for _, state := range eyeStates {
		closure := 0.0
		switch state {
		case "half":
			closure = 0.5
		case "closed":
			closure = 1.0
		}
		st := rig.Rest(0)
		st.Eyes = closure
		st.EyeOpenState = state
		frame := impRenderCopy(r, st)
		crop := impCropClamped(frame, eyeRect, 8)
		row = append(row, impMakeTile(crop, "eyes "+state, false))
	}
	hasIris := false
	for _, e := range eyes {
		if ed, ok := e.(Doc); ok {
			if iris, ok := ed["iris"]; ok && iris != nil {
				hasIris = true
			}
		}
	}
	if hasIris {
		gazes := [][2]float64{{-1, 0}, {1, 0}, {0, -1}, {0, 1}}
		for _, g := range gazes {
			st := rig.Rest(0)
			st.Gaze = g
			frame := impRenderCopy(r, st)
			crop := impCropClamped(frame, eyeRect, 8)
			label := "gaze " + impSigned(g[0]) + "," + impSigned(g[1])
			row = append(row, impMakeTile(crop, label, false))
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}

	mouth := parts["mouth"].(Doc)
	mouthRect := impRectFromDoc(mouth["rect"])
	mouthShapes := []string{}
	if shapes, ok := mouth["shapes"].(Doc); ok {
		mouthShapes = impSortedKeys(shapes)
	}
	order := []string{"X", "A", "I", "U", "E", "O"}
	seen := map[string]bool{}
	mouthOrder := []string{}
	for _, s := range order {
		if _, ok := mouthShapesSet(mouthShapes)[s]; ok {
			mouthOrder = append(mouthOrder, s)
			seen[s] = true
		}
	}
	for _, s := range mouthShapes {
		if !seen[s] {
			mouthOrder = append(mouthOrder, s)
		}
	}
	row = []impTile{}
	for _, shape := range mouthOrder {
		st := rig.Rest(0)
		st.Mouth = shape
		frame := impRenderCopy(r, st)
		crop := impCropClamped(frame, mouthRect, 6)
		row = append(row, impMakeTile(crop, "mouth "+shape, true))
	}
	rows = append(rows, row)

	row = []impTile{}
	if brows, ok := parts["brows"].(Doc); ok && brows != nil {
		if states, ok := brows["states"].(Doc); ok {
			browRect := impRectFromDoc(brows["rect"])
			for _, state := range impSortedKeys(states) {
				st := rig.Rest(0)
				st.Brows = state
				frame := impRenderCopy(r, st)
				crop := impCropClamped(frame, browRect, 8)
				row = append(row, impMakeTile(crop, "brows "+state, false))
			}
		}
	}
	if overlays, ok := parts["overlays"].(Doc); ok {
		for _, name := range impSortedKeys(overlays) {
			o := overlays[name].(Doc)
			ovRect := impRectFromDoc(o["rect"])
			st := rig.Rest(0)
			st.Overlays = map[string]float64{name: 1.0}
			frame := impRenderCopy(r, st)
			crop := impCropClamped(frame, ovRect, 8)
			row = append(row, impMakeTile(crop, "overlay "+name, false))
		}
	}
	// Every look in pack.expressions is shown (PACK_FORMAT 10.7); sorted
	// for deterministic sheet layout since JSON objects are unordered in Go.
	exprs, _ := p.Spec["expressions"].(Doc)
	for _, name := range impSortedKeys(exprs) {
		look, ok := exprs[name].(Doc)
		if !ok {
			continue
		}
		st := rig.Rest(0)
		if v, ok := look["eyes"].(string); ok {
			st.EyeOpenState = v
		}
		if v, ok := look["mouth_rest"].(string); ok {
			st.Mouth = v
		}
		if v, ok := look["brows"].(string); ok {
			st.Brows = v
		}
		if ov, ok := look["overlays"].(Doc); ok {
			st.Overlays = impFloatMap(ov)
		}
		if df, ok := look["deform"].(Doc); ok {
			st.Deform = impFloatMap(df)
		}
		if g, ok := look["gaze"].([]any); ok && len(g) == 2 {
			st.Gaze = [2]float64{impToFloat(g[0]), impToFloat(g[1])}
		}
		frame := impRenderCopy(r, st)
		row = append(row, impMakeTile(frame, "look "+name, false))
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	return impSheet(rows), nil
}

func mouthShapesSet(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func impEyeStateOrder(s string) int {
	switch s {
	case "open", "half", "closed":
		return 0
	default:
		return 1
	}
}

func impDocID(d rig.Doc) string {
	if id, ok := d["id"].(string); ok {
		return id
	}
	return ""
}

func impSigned(v float64) string {
	if v >= 0 {
		return "+" + strconv.Itoa(int(v))
	}
	return strconv.Itoa(int(v))
}

func impFloatMap(d Doc) map[string]float64 {
	out := map[string]float64{}
	for k, v := range d {
		if f, ok := impFloat(v); ok {
			out[k] = f
		}
	}
	return out
}

// impUnionRect returns the union bounding rect [x, y, w, h] of eye rects.
func impUnionRect(eyes []any) [4]int {
	minX, minY := math.MaxInt, math.MaxInt
	maxX, maxY := 0, 0
	for _, e := range eyes {
		ed := e.(Doc)
		r := impRectFromDoc(ed["rect"])
		if r[0] < minX {
			minX = r[0]
		}
		if r[1] < minY {
			minY = r[1]
		}
		if r[0]+r[2] > maxX {
			maxX = r[0] + r[2]
		}
		if r[1]+r[3] > maxY {
			maxY = r[1] + r[3]
		}
	}
	return [4]int{minX, minY, maxX - minX, maxY - minY}
}

// impMakeTile scales an image to fit a TILE x TILE box. Enlarging small
// mouth sprites uses nearest neighbour; everything else uses bilinear.
func impMakeTile(src *image.NRGBA, label string, nearest bool) impTile {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	s := math.Min(float64(impTileW)/float64(w), float64(impTileW)/float64(h))
	tw := maxInt(1, int(math.RoundToEven(float64(w)*s)))
	th := maxInt(1, int(math.RoundToEven(float64(h)*s)))
	dst := image.NewNRGBA(image.Rect(0, 0, tw, th))
	if nearest && s > 1 {
		draw.NearestNeighbor.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	} else {
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	}
	runes := []rune(label)
	if len(runes) > impLabelPx {
		label = string(runes[:impLabelPx])
	}
	return impTile{img: dst, label: label}
}

// impSheet lays tiles out in rows of TILE-wide cells; each row is as tall
// as its tallest tile plus a label line.
func impSheet(rows [][]impTile) *image.NRGBA {
	maxTiles := 0
	for _, row := range rows {
		if len(row) > maxTiles {
			maxTiles = len(row)
		}
	}
	width := maxTiles * impTileW
	type line struct {
		img *image.NRGBA
		h   int
	}
	lines := make([]line, 0, len(rows))
	totalH := 0
	for _, row := range rows {
		height := 0
		for _, t := range row {
			if t.img.Bounds().Dy() > height {
				height = t.img.Bounds().Dy()
			}
		}
		lineH := height + impLabelH
		lineImg := image.NewNRGBA(image.Rect(0, 0, width, lineH))
		fillNRGBA(lineImg, color.NRGBA{R: 48, G: 48, B: 48, A: 255})
		for i, t := range row {
			tw, th := t.img.Bounds().Dx(), t.img.Bounds().Dy()
			x0 := i*impTileW + (impTileW-tw)/2
			y0 := (height - th) / 2
			draw.Draw(lineImg, image.Rect(x0, y0, x0+tw, y0+th), t.img, t.img.Bounds().Min, draw.Over)
			d := &font.Drawer{
				Dst:  lineImg,
				Src:  image.NewUniform(color.NRGBA{R: 230, G: 230, B: 230, A: 255}),
				Face: basicfont.Face7x13,
				Dot:  fixed.P(i*impTileW+4, height+13),
			}
			d.DrawString(t.label)
		}
		lines = append(lines, line{lineImg, lineH})
		totalH += lineH
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, totalH))
	y := 0
	for _, ln := range lines {
		draw.Draw(out, image.Rect(0, y, width, y+ln.h), ln.img, image.Point{}, draw.Src)
		y += ln.h
	}
	return out
}

func fillNRGBA(img *image.NRGBA, c color.NRGBA) {
	for i := 0; i+3 < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
}
