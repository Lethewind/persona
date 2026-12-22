package importer

import (
	"image"
	"math"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// impRigTints are the region tints of the preview rig view (PACK_FORMAT
// 10.7): head red, face green, body blue, hair yellow.
var impRigTints = map[string][3]float64{
	"head": {255, 60, 60},
	"face": {60, 255, 60},
	"body": {70, 110, 255},
	"hair": {255, 230, 40},
}

// impRigView darkens the rest frame and tints it by rig region weights,
// then draws the pin margin, neck pivot cross and deformer circles with
// their move directions.
func impRigView(p *rig.Pack, frame *image.NRGBA) *image.NRGBA {
	w, h := frame.Bounds().Dx(), frame.Bounds().Dy()
	out := image.NewNRGBA(frame.Bounds())
	for i := 0; i < len(frame.Pix); i += 4 {
		out.Pix[i] = uint8(float64(frame.Pix[i]) * 0.55)
		out.Pix[i+1] = uint8(float64(frame.Pix[i+1]) * 0.55)
		out.Pix[i+2] = uint8(float64(frame.Pix[i+2]) * 0.55)
		out.Pix[i+3] = 255
	}
	rigDoc := p.Spec["rig"].(Doc)
	regions := rigDoc["regions"].(Doc)
	maskBlur := map[string][]float64{}
	for name, regionAny := range regions {
		region, ok := regionAny.(Doc)
		if !ok {
			continue
		}
		tint, known := impRigTints[name]
		if !known {
			continue
		}
		var blurred []float64
		if maskPath, hasMask := region["mask"].(string); hasMask {
			blurred = impMaskWeightField(p, maskPath, w, h, maskBlur, name)
		}
		feather := impToFloat(region["feather"])
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				var weight float64
				if blurred != nil {
					weight = blurred[y*w+x]
				} else {
					weight = impShapeWeight(region, float64(x), float64(y), feather)
				}
				wgt := weight * 0.35
				if wgt <= 0 {
					continue
				}
				idx := out.PixOffset(x, y)
				for c := 0; c < 3; c++ {
					base := float64(out.Pix[idx+c])
					mixed := base*(1-wgt) + tint[c]*wgt
					out.Pix[idx+c] = uint8(math.Max(0, math.Min(255, mixed)))
				}
			}
		}
	}

	pinMargin := int(impToFloat(rigDoc["pin_margin"]))
	impDrawRectOutline(out, pinMargin, pinMargin, w-1-pinMargin, h-1-pinMargin, [3]uint8{255, 255, 255}, 1)
	neck := rigDoc["neck"].([]any)
	nx, ny := int(math.Round(impToFloat(neck[0]))), int(math.Round(impToFloat(neck[1])))
	impDrawCross(out, nx, ny, 7, 2, [3]uint8{255, 255, 255})

	deformers, _ := rigDoc["deformers"].(Doc)
	for _, ptsAny := range deformers {
		pts, ok := ptsAny.([]any)
		if !ok {
			continue
		}
		for _, ptAny := range pts {
			pt := ptAny.(Doc)
			at := pt["at"].([]any)
			ax, ay := impToFloat(at[0]), impToFloat(at[1])
			radius := impToFloat(pt["radius"])
			move := pt["move"].([]any)
			mx, my := impToFloat(move[0]), impToFloat(move[1])
			cx, cy := int(math.Round(ax)), int(math.Round(ay))
			impDrawCircle(out, cx, cy, int(math.Round(radius)), [3]uint8{255, 0, 255}, 1)
			tipX, tipY := int(math.Round(ax+4*mx)), int(math.Round(ay+4*my))
			impDrawArrow(out, cx, cy, tipX, tipY, [3]uint8{255, 0, 255}, 1)
		}
	}
	return out
}

// impShapeWeight is region_weight for an ellipse or rect region.
func impShapeWeight(region Doc, x, y, feather float64) float64 {
	var dist float64
	if ell, ok := region["ellipse"].([]any); ok {
		cx, cy, rx, ry := impToFloat(ell[0]), impToFloat(ell[1]), impToFloat(ell[2]), impToFloat(ell[3])
		dx, dy := x-cx, y-cy
		r := math.Sqrt((dx/rx)*(dx/rx) + (dy/ry)*(dy/ry))
		if r > 1 {
			dist = math.Hypot(dx, dy) * (1 - 1/math.Max(r, 1e-9))
		}
	} else if rect, ok := region["rect"].([]any); ok {
		rx0, ry0, rw, rh := impToFloat(rect[0]), impToFloat(rect[1]), impToFloat(rect[2]), impToFloat(rect[3])
		rx1, ry1 := rx0+rw, ry0+rh
		dx := math.Max(math.Max(rx0-x, x-rx1), 0)
		dy := math.Max(math.Max(ry0-y, y-ry1), 0)
		dist = math.Hypot(dx, dy)
	} else {
		return 0
	}
	if feather <= 0 {
		if dist <= 0 {
			return 1
		}
		return 0
	}
	t := math.Max(0, math.Min(1, dist/feather))
	return 1 - t*t*(3-2*t)
}

// impMaskWeightField loads a pack mask, turns it into a 0..1 weight field
// and applies a 7x7 box blur (cv2.blur with G=7).
func impMaskWeightField(p *rig.Pack, path string, w, h int, cache map[string][]float64, key string) []float64 {
	if field, ok := cache[path]; ok {
		return field
	}
	img := p.Images[path]
	if img == nil {
		return nil
	}
	gray := impMaskFromRGBA(img)
	gw, gh := gray.Bounds().Dx(), gray.Bounds().Dy()
	raw := make([]float64, gw*gh)
	for i, v := range gray.Pix {
		raw[i] = float64(v) / 255.0
	}
	blurred := impBoxBlur7(raw, gw, gh)
	field := make([]float64, w*h)
	for y := 0; y < h; y++ {
		sy := int(math.Min(float64(gh-1), math.Max(0, float64(y))))
		for x := 0; x < w; x++ {
			sx := int(math.Min(float64(gw-1), math.Max(0, float64(x))))
			field[y*w+x] = blurred[sy*gw+sx]
		}
	}
	cache[path] = field
	_ = key
	return field
}

// impBoxBlur7 applies a separable normalized 7-tap box blur.
func impBoxBlur7(src []float64, w, h int) []float64 {
	tmp := make([]float64, w*h)
	dst := make([]float64, w*h)
	const r = 3
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			sum := 0.0
			for dx := -r; dx <= r; dx++ {
				xx := x + dx
				if xx < 0 {
					xx = 0
				} else if xx >= w {
					xx = w - 1
				}
				sum += src[y*w+xx]
			}
			tmp[y*w+x] = sum / 7.0
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			sum := 0.0
			for dy := -r; dy <= r; dy++ {
				yy := y + dy
				if yy < 0 {
					yy = 0
				} else if yy >= h {
					yy = h - 1
				}
				sum += tmp[yy*w+x]
			}
			dst[y*w+x] = sum / 7.0
		}
	}
	return dst
}

// ---------------------------------------------------------------- primitives

func impSetPixel(img *image.NRGBA, x, y int, c [3]uint8) {
	if x < 0 || y < 0 || x >= img.Bounds().Dx() || y >= img.Bounds().Dy() {
		return
	}
	i := img.PixOffset(x, y)
	img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c[0], c[1], c[2], 255
}

func impDrawLine(img *image.NRGBA, x0, y0, x1, y1 int, c [3]uint8, thickness int) {
	dx := absInt(x1 - x0)
	dy := absInt(y1 - y0)
	sx := 1
	if x0 > x1 {
		sx = -1
	}
	sy := 1
	if y0 > y1 {
		sy = -1
	}
	err := dx - dy
	for {
		impFillDisc(img, x0, y0, thickness/2, c)
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

func impFillDisc(img *image.NRGBA, cx, cy, r int, c [3]uint8) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			if (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r+r {
				impSetPixel(img, x, y, c)
			}
		}
	}
}

func impDrawRectOutline(img *image.NRGBA, x0, y0, x1, y1 int, c [3]uint8, thickness int) {
	impDrawLine(img, x0, y0, x1, y0, c, thickness)
	impDrawLine(img, x0, y1, x1, y1, c, thickness)
	impDrawLine(img, x0, y0, x0, y1, c, thickness)
	impDrawLine(img, x1, y0, x1, y1, c, thickness)
}

func impDrawCircle(img *image.NRGBA, cx, cy, r int, c [3]uint8, thickness int) {
	if r < 1 {
		r = 1
	}
	x, y := r, 0
	err := 1 - r
	for x >= y {
		impSetPixel(img, cx+x, cy+y, c)
		impSetPixel(img, cx+y, cy+x, c)
		impSetPixel(img, cx-y, cy+x, c)
		impSetPixel(img, cx-x, cy+y, c)
		impSetPixel(img, cx-x, cy-y, c)
		impSetPixel(img, cx-y, cy-x, c)
		impSetPixel(img, cx+y, cy-x, c)
		impSetPixel(img, cx+x, cy-y, c)
		if thickness > 1 {
			impSetPixel(img, cx+x-1, cy+y, c)
		}
		y++
		if err < 0 {
			err += 2*y + 1
		} else {
			x--
			err += 2*(y-x) + 1
		}
	}
}

func impDrawCross(img *image.NRGBA, cx, cy, half, thickness int, c [3]uint8) {
	impDrawLine(img, cx-half, cy, cx+half, cy, c, thickness)
	impDrawLine(img, cx, cy-half, cx, cy+half, c, thickness)
}

func impDrawArrow(img *image.NRGBA, x0, y0, x1, y1 int, c [3]uint8, thickness int) {
	impDrawLine(img, x0, y0, x1, y1, c, thickness)
	angle := math.Atan2(float64(y1-y0), float64(x1-x0))
	head := 6.0
	for _, da := range []float64{math.Pi * 0.82, -math.Pi * 0.82} {
		hx := int(math.Round(float64(x1) + head*math.Cos(angle+da)))
		hy := int(math.Round(float64(y1) + head*math.Sin(angle+da)))
		impDrawLine(img, x1, y1, hx, hy, c, thickness)
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
