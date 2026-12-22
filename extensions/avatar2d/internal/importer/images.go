package importer

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sort"
	"strconv"
	"strings"
)

var impPNGSignature = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// impDecodePNG decodes PNG bytes to an 8-bit straight-alpha NRGBA image.
// Gray / gray+alpha / RGB / 16-bit inputs are accepted, matching
// rig2d.pack.decode_png.
func impDecodePNG(data []byte, where string) (*image.NRGBA, error) {
	if len(data) < len(impPNGSignature) || !bytes.Equal(data[:len(impPNGSignature)], impPNGSignature) {
		return nil, impFail("%s: not a PNG file", where)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, impFail("%s: cannot decode PNG: %s", where, impOneLine(err.Error()))
	}
	if img.Bounds().Empty() {
		return nil, impFail("%s: cannot decode PNG", where)
	}
	switch t := img.(type) {
	case *image.NRGBA:
		return t, nil
	case *image.Gray:
		out := image.NewNRGBA(t.Bounds())
		for y := t.Rect.Min.Y; y < t.Rect.Max.Y; y++ {
			for x := t.Rect.Min.X; x < t.Rect.Max.X; x++ {
				g := t.GrayAt(x, y).Y
				i := out.PixOffset(x, y)
				out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = g, g, g, 255
			}
		}
		return out, nil
	case *image.Gray16:
		out := image.NewNRGBA(t.Bounds())
		for y := t.Rect.Min.Y; y < t.Rect.Max.Y; y++ {
			for x := t.Rect.Min.X; x < t.Rect.Max.X; x++ {
				v := impDown16(t.Gray16At(x, y).Y)
				i := out.PixOffset(x, y)
				out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = v, v, v, 255
			}
		}
		return out, nil
	case *image.NRGBA64:
		out := image.NewNRGBA(t.Bounds())
		for y := t.Rect.Min.Y; y < t.Rect.Max.Y; y++ {
			for x := t.Rect.Min.X; x < t.Rect.Max.X; x++ {
				c := t.NRGBA64At(x, y)
				i := out.PixOffset(x, y)
				out.Pix[i+0] = impDown16(c.R)
				out.Pix[i+1] = impDown16(c.G)
				out.Pix[i+2] = impDown16(c.B)
				out.Pix[i+3] = impDown16(c.A)
			}
		}
		return out, nil
	case *image.RGBA64:
		out := image.NewNRGBA(t.Bounds())
		for y := t.Rect.Min.Y; y < t.Rect.Max.Y; y++ {
			for x := t.Rect.Min.X; x < t.Rect.Max.X; x++ {
				c := t.RGBA64At(x, y)
				i := out.PixOffset(x, y)
				out.Pix[i+0] = impDown16(c.R)
				out.Pix[i+1] = impDown16(c.G)
				out.Pix[i+2] = impDown16(c.B)
				out.Pix[i+3] = impDown16(c.A)
			}
		}
		return out, nil
	default:
		// *image.RGBA, *image.Paletted and any other model: convert via At.
		b := img.Bounds()
		out := image.NewNRGBA(b)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				nr, ok := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				if !ok {
					return nil, impFail("%s: unsupported PNG color model", where)
				}
				out.SetNRGBA(x, y, nr)
			}
		}
		return out, nil
	}
}

// impDown16 maps a 16-bit sample to 8-bit with the same rounding as
// ((v + 128) // 257) in the Python decoder.
func impDown16(v uint16) uint8 {
	return uint8((uint32(v) + 128) / 257)
}

// impEncodePNG encodes an NRGBA (color) or Gray (mask) image at maximum
// compression, matching cv2 IMWRITE_PNG_COMPRESSION 9.
func impEncodePNG(img any) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	switch t := img.(type) {
	case *image.NRGBA:
		if err := enc.Encode(&buf, t); err != nil {
			return nil, impFail("cannot encode PNG: %s", impOneLine(err.Error()))
		}
	case *image.Gray:
		if err := enc.Encode(&buf, t); err != nil {
			return nil, impFail("cannot encode PNG: %s", impOneLine(err.Error()))
		}
	default:
		return nil, impFail("cannot encode PNG: unsupported image type %T", img)
	}
	return buf.Bytes(), nil
}

// impMaskFromRGBA is luma x alpha, so white-on-black, white-on-transparent
// and plain gray images all mean what they look like.
func impMaskFromRGBA(img *image.NRGBA) *image.Gray {
	b := img.Bounds()
	out := image.NewGray(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			i := img.PixOffset(x, y)
			r, g, bl, a := img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3]
			luma := 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)
			v := luma * float64(a) / 255.0
			out.SetGray(x, y, color.Gray{Y: uint8(math.Round(v))})
		}
	}
	return out
}

// impAlphaBBox returns the union bounding box [x, y, w, h] of nonzero alpha
// over canvas-sized layers, or nil when every layer is empty.
func impAlphaBBox(imgs []*image.NRGBA) [4]int {
	var minX, minY, maxX, maxY int
	found := false
	for _, img := range imgs {
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.Pix[img.PixOffset(x, y)+3] > 0 {
					if !found {
						minX, maxX = x, x
						minY, maxY = y, y
						found = true
					} else {
						if x < minX {
							minX = x
						}
						if x > maxX {
							maxX = x
						}
						if y < minY {
							minY = y
						}
						if y > maxY {
							maxY = y
						}
					}
				}
			}
		}
	}
	if !found {
		return [4]int{}
	}
	return [4]int{minX, minY, maxX - minX + 1, maxY - minY + 1}
}

// impCropNRGBA returns a fresh copy of the rect region of img.
func impCropNRGBA(img *image.NRGBA, r [4]int) *image.NRGBA {
	x, y, w, h := r[0], r[1], r[2], r[3]
	sub := img.SubImage(image.Rect(x, y, x+w, y+h)).(*image.NRGBA)
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(out.Pix, sub.Pix[sub.PixOffset(x, y):])
	// SubImage may have a non-zero origin and a wider stride; copy row by
	// row to be safe.
	for row := 0; row < h; row++ {
		srcOff := sub.PixOffset(x, y+row)
		dstOff := out.PixOffset(0, row)
		copy(out.Pix[dstOff:dstOff+4*w], sub.Pix[srcOff:srcOff+4*w])
	}
	return out
}

// impCropClamped crops with a margin, clamping to the image bounds.
func impCropClamped(img *image.NRGBA, r [4]int, margin int) *image.NRGBA {
	W, H := img.Bounds().Dx(), img.Bounds().Dy()
	x0 := maxInt(0, r[0]-margin)
	y0 := maxInt(0, r[1]-margin)
	x1 := minInt(W, r[0]+r[2]+margin)
	y1 := minInt(H, r[1]+r[3]+margin)
	return impCropNRGBA(img, [4]int{x0, y0, x1 - x0, y1 - y0})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// impComponent is one 8-connected foreground area.
type impComponent struct {
	Area int
	MinX int
	MinY int
	MaxX int
	MaxY int
	SumX int64
	SumY int64
}

// impConnectedComponents labels foreground pixels (v >= threshold when
// threshold > 0, or v > 0 when threshold == 0) with 8-connectivity and
// returns their statistics. The input plane is w*h bytes, row major.
func impConnectedComponents(plane []byte, w, h, threshold int) []impComponent {
	n := w * h
	labels := make([]int32, n)
	parent := []int32{0}
	var find func(int32) int32
	find = func(a int32) int32 {
		for parent[a] != a {
			parent[a] = parent[parent[a]]
			a = parent[a]
		}
		return a
	}
	union := func(a, b int32) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}
	foreground := func(v byte) bool {
		if threshold == 0 {
			return v > 0
		}
		return int(v) >= threshold
	}
	next := int32(1)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			idx := y*w + x
			if !foreground(plane[idx]) {
				continue
			}
			neighbors := []int32{}
			if x > 0 {
				if l := labels[idx-1]; l != 0 {
					neighbors = append(neighbors, l)
				}
			}
			if y > 0 {
				if x > 0 {
					if l := labels[idx-w-1]; l != 0 {
						neighbors = append(neighbors, l)
					}
				}
				if l := labels[idx-w]; l != 0 {
					neighbors = append(neighbors, l)
				}
				if x+1 < w {
					if l := labels[idx-w+1]; l != 0 {
						neighbors = append(neighbors, l)
					}
				}
			}
			if len(neighbors) == 0 {
				labels[idx] = next
				parent = append(parent, next)
				next++
			} else {
				m := neighbors[0]
				for _, l := range neighbors[1:] {
					if find(l) < find(m) {
						m = l
					}
				}
				labels[idx] = m
				for _, l := range neighbors {
					union(l, m)
				}
			}
		}
	}
	// Resolve roots and accumulate statistics.
	comps := map[int32]*impComponent{}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			l := labels[y*w+x]
			if l == 0 {
				continue
			}
			root := find(l)
			c, ok := comps[root]
			if !ok {
				c = &impComponent{MinX: x, MinY: y, MaxX: x, MaxY: y}
				comps[root] = c
			}
			c.Area++
			c.SumX += int64(x)
			c.SumY += int64(y)
			if x < c.MinX {
				c.MinX = x
			}
			if x > c.MaxX {
				c.MaxX = x
			}
			if y < c.MinY {
				c.MinY = y
			}
			if y > c.MaxY {
				c.MaxY = y
			}
		}
	}
	out := make([]impComponent, 0, len(comps))
	for _, c := range comps {
		out = append(out, *c)
	}
	return out
}

// impLayerBlobs returns [x, y, w, h] boxes of the separate drawings in a
// layer, left to right: 8-connected alpha areas with overlapping boxes
// merged (a ring plus pupil, or a detached highlight, is one drawing).
func impLayerBlobs(img *image.NRGBA) [][4]int {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	alpha := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			alpha[y*w+x] = img.Pix[img.PixOffset(b.Min.X+x, b.Min.Y+y)+3]
		}
	}
	comps := impConnectedComponents(alpha, w, h, 0)
	boxes := make([][4]int, 0, len(comps)) // x0, y0, x1, y1 exclusive
	for _, c := range comps {
		boxes = append(boxes, [4]int{c.MinX, c.MinY, c.MaxX + 1, c.MaxY + 1})
	}
	merged := true
	for merged {
		merged = false
		for i := 0; i < len(boxes); i++ {
			for j := i + 1; j < len(boxes); j++ {
				a, bb := boxes[i], boxes[j]
				if a[0] < bb[2] && bb[0] < a[2] && a[1] < bb[3] && bb[1] < a[3] {
					boxes[i] = [4]int{
						minInt(a[0], bb[0]), minInt(a[1], bb[1]),
						maxInt(a[2], bb[2]), maxInt(a[3], bb[3]),
					}
					boxes = append(boxes[:j], boxes[j+1:]...)
					merged = true
					break
				}
			}
			if merged {
				break
			}
		}
	}
	sort.Slice(boxes, func(i, j int) bool { return boxLess(boxes[i], boxes[j]) })
	out := make([][4]int, len(boxes))
	for i, bx := range boxes {
		out[i] = [4]int{bx[0], bx[1], bx[2] - bx[0], bx[3] - bx[1]}
	}
	return out
}

func boxLess(a, b [4]int) bool {
	for k := 0; k < 4; k++ {
		if a[k] != b[k] {
			return a[k] < b[k]
		}
	}
	return false
}

// impIrisImage splits a full-canvas or eye-rect-sized iris layer into its
// drawings and returns the stored iris crop plus the centres (canvas
// coordinates) of the drawings inside the eye rect. Any other image is the
// iris itself and is returned unchanged with no centres.
func impIrisImage(img *image.NRGBA, rect [4]int, canvasW, canvasH int, where string) (*image.NRGBA, [][2]float64, error) {
	x, y, w, h := rect[0], rect[1], rect[2], rect[3]
	gotW, gotH := img.Bounds().Dx(), img.Bounds().Dy()
	var offX, offY int
	switch {
	case gotW == canvasW && gotH == canvasH:
		offX, offY = 0, 0
	case gotW == w && gotH == h:
		offX, offY = x, y
	case gotW <= w && gotH <= h:
		return img, nil, nil
	default:
		return nil, nil, impFail("%s: image is %dx%d, expected the iris itself (at most the eye rect's %dx%d) or a full-canvas %dx%d layer",
			where, gotW, gotH, w, h, canvasW, canvasH)
	}
	blobs := impLayerBlobs(img)
	if len(blobs) == 0 {
		return nil, nil, impFail("%s: the iris layer is fully transparent", where)
	}
	type sizePair struct{ w, h int }
	sizeSet := map[sizePair]bool{}
	minW, maxW := blobs[0][2], blobs[0][2]
	minH, maxH := blobs[0][3], blobs[0][3]
	for _, bx := range blobs {
		sizeSet[sizePair{bx[2], bx[3]}] = true
		if bx[2] < minW {
			minW = bx[2]
		}
		if bx[2] > maxW {
			maxW = bx[2]
		}
		if bx[3] < minH {
			minH = bx[3]
		}
		if bx[3] > maxH {
			maxH = bx[3]
		}
	}
	if maxW-minW > impLayerSizeTolerance || maxH-minH > impLayerSizeTolerance {
		sizes := make([]string, 0, len(sizeSet))
		for s := range sizeSet {
			sizes = append(sizes, strconv.Itoa(s.w)+"x"+strconv.Itoa(s.h))
		}
		sort.Strings(sizes)
		return nil, nil, impFail("%s: the iris layer holds %d drawings of different sizes (%s); draw the same iris on every eye, or export just one",
			where, len(blobs), strings.Join(sizes, ", "))
	}
	// Centres use the renderer convention: the image centre ((w-1)/2,
	// (h-1)/2) in pixel-index coordinates.
	centres := make([][2]float64, len(blobs))
	for i, bx := range blobs {
		centres[i] = [2]float64{
			float64(offX+bx[0]) + float64(bx[2]-1)/2.0,
			float64(offY+bx[1]) + float64(bx[3]-1)/2.0,
		}
	}
	inside := []int{}
	for i, c := range centres {
		cx, cy := c[0], c[1]
		if float64(x) <= cx && cx <= float64(x+w) && float64(y) <= cy && cy <= float64(y+h) {
			inside = append(inside, i)
		}
	}
	pick := 0
	if len(inside) > 0 {
		pick = inside[0]
	}
	bx := blobs[pick]
	crop := impCropNRGBA(img, [4]int{bx[0], bx[1], bx[2], bx[3]})
	layerCentres := make([][2]float64, 0, len(inside))
	for _, i := range inside {
		layerCentres = append(layerCentres, centres[i])
	}
	return crop, layerCentres, nil
}
