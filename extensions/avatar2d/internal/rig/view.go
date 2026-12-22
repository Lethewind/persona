package rig

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"strconv"
)

func obj(x any) Doc    { v, _ := x.(Doc); return v }
func list(x any) []any { a, _ := x.([]any); return a }
func realNum(x any) float64 {
	switch f := x.(type) {
	case float64:
		return f
	case int:
		return float64(f)
	}
	return 0
}
func coord(x any, i int) float64 {
	a := list(x)
	if i >= len(a) {
		return 0
	}
	return realNum(a[i])
}
func rint(x float64) int { return int(math.RoundToEven(x)) }
func box(x any) image.Rectangle {
	a, b := int(coord(x, 0)), int(coord(x, 1))
	return image.Rect(a, b, a+int(coord(x, 2)), b+int(coord(x, 3)))
}
func (p *Pack) Frame(aspect float64) [4]int {
	parts := obj(p.Spec["parts"])
	face := box(obj(parts["mouth"])["rect"])
	for _, eye := range list(parts["eyes"]) {
		face = face.Union(box(obj(eye)["rect"]))
	}
	x, y, w, h := p.Poster[0], p.Poster[1], p.Poster[2], p.Poster[3]
	fw := max(float64(w), float64(h)*aspect)
	fw = min(fw, float64(p.W), float64(p.H)*aspect)
	iw := min(p.W, max(1, rint(fw)))
	ih := min(p.H, max(1, rint(float64(iw)/aspect)))
	if math.Abs(float64(ih)*aspect-float64(iw)) > 1 {
		iw = min(p.W, max(1, rint(float64(ih)*aspect)))
	}
	cx := float64(x) + float64(w-iw)/2
	cy := float64(y) + float64(h-ih)/2
	if iw < w {
		cx = min(max(float64(face.Min.X+face.Max.X-iw)/2, float64(x)), float64(x+w-iw))
	}
	if ih < h {
		cy = min(max(float64(face.Min.Y+face.Max.Y)/2-.4*float64(ih), float64(y)), float64(y+h-ih))
	}
	return [4]int{min(max(0, rint(cx)), p.W-iw), min(max(0, rint(cy)), p.H-ih), iw, ih}
}

type axis struct{ off, n, m int }

func (a axis) scale() float64          { return float64(a.m) / float64(a.n) }
func (a axis) point(v float64) float64 { return (v-float64(a.off)+.5)*a.scale() - .5 }
func (a axis) edges(x, y int) (int, int) {
	return max(0, (x-a.off)*a.m/a.n), min(a.m, ((y-a.off)*a.m+a.n-1)/a.n)
}

// The filter is anchored to the canvas (not the individual sprite), so
// adjacent transparent layers keep the same phase at non-integral scales.
type tap struct {
	index  int
	weight float64
}

func (a axis) filter(first, last, start, length int, linear bool) [][]tap {
	f := make([][]tap, last-first)
	for i := first; i < last; i++ {
		left := float64(i)/a.scale() + float64(a.off-start)
		right := float64(i+1)/a.scale() + float64(a.off-start)
		if linear {
			v := (left + right - 1) / 2
			j := int(math.Floor(v))
			t := v - float64(j)
			for k, w := range []float64{1 - t, t} {
				idx := j + k
				if length == a.n && start == a.off {
					idx = min(length-1, max(0, idx))
				}
				if idx >= 0 && idx < length {
					f[i-first] = append(f[i-first], tap{idx, w})
				}
			}
			continue
		}
		for j := max(0, int(math.Floor(left))); j < min(length, int(math.Ceil(right))); j++ {
			w := (min(float64(j+1), right) - max(float64(j), left)) * a.scale()
			f[i-first] = append(f[i-first], tap{j, w})
		}
	}
	return f
}
func resample(src *image.NRGBA, org image.Point, r image.Rectangle, x, y axis) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	linear := x.m > x.n || y.m > y.n
	fx := x.filter(r.Min.X, r.Max.X, org.X, src.Rect.Dx(), linear)
	fy := y.filter(r.Min.Y, r.Max.Y, org.Y, src.Rect.Dy(), linear)
	for j, ys := range fy {
		for i, xs := range fx {
			var red, green, blue, alpha float64
			for _, b := range ys {
				for _, a := range xs {
					k := b.index*src.Stride + a.index*4
					c := src.Pix[k : k+4]
					w := float64(c[3]) * a.weight * b.weight
					alpha += w
					red += float64(c[0]) * w
					green += float64(c[1]) * w
					blue += float64(c[2]) * w
				}
			}
			if aa := math.RoundToEven(alpha); aa > 0 {
				d := dst.Pix[j*dst.Stride+i*4:]
				d[0] = byte(min(255, rint(red/aa)))
				d[1] = byte(min(255, rint(green/aa)))
				d[2] = byte(min(255, rint(blue/aa)))
				d[3] = byte(aa)
			}
		}
	}
	return dst
}
func (p *Pack) View(w, h int) (*Pack, error) {
	if w < 1 || h < 1 || w > 4096 || h > 4096 {
		return nil, fmt.Errorf("invalid view %dx%d", w, h)
	}
	frame := p.Frame(float64(w) / float64(h))
	if w == p.W && h == p.H && frame == [4]int{0, 0, w, h} {
		return p, nil
	}
	x, y := axis{frame[0], frame[2], w}, axis{frame[1], frame[3], h}
	sx, sy := x.scale(), y.scale()
	iso := math.Sqrt(sx * sy)
	// Bound the immutable per-variant canvases independently of file size.
	if int64(w*h)*int64(len(list(p.Spec["variants"]))) > 64<<20 {
		return nil, fmt.Errorf("view variants exceed the memory budget")
	}
	raw, err := json.Marshal(p.Spec)
	if err != nil {
		return nil, err
	}
	var d Doc
	if err = json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	q := &Pack{Dir: p.Dir, ID: p.ID, Label: p.Label, SHA256: p.SHA256, W: w, H: h, Spec: d, Images: map[string]*image.NRGBA{}, Poster: [4]int{0, 0, w, h}}
	d["size"] = []any{float64(w), float64(h)}
	d["poster"] = Doc{"crop": []any{0., 0., float64(w), float64(h)}}
	clip := func(b image.Rectangle) image.Rectangle {
		x0, x1 := x.edges(b.Min.X, b.Max.X)
		y0, y1 := y.edges(b.Min.Y, b.Max.Y)
		if x0 >= x1 || y0 >= y1 {
			x0 = min(w-1, x0)
			y0 = min(h-1, y0)
			return image.Rect(x0, y0, x0+1, y0+1)
		}
		return image.Rect(x0, y0, x1, y1)
	}
	var pixels int64
	placed := func(v any, b image.Rectangle, iris bool) string {
		src, _ := v.(string)
		key := fmt.Sprintf("%v:%v:%s", b, iris, src)
		if q.Images[key] != nil || err != nil {
			return key
		}
		im := p.Images[src]
		if im == nil {
			err = fmt.Errorf("missing image %q", src)
			return key
		}
		r := clip(b)
		ax, ay := x, y
		org := b.Min
		if iris {
			iw, ih := im.Rect.Dx(), im.Rect.Dy()
			nw, nh := min(r.Dx(), max(1, rint(float64(iw)*sx))), min(r.Dy(), max(1, rint(float64(ih)*sy)))
			ax, ay = axis{0, iw, nw}, axis{0, ih, nh}
			org = image.Point{}
			r = image.Rect(0, 0, nw, nh)
		}
		pixels += int64(r.Dx() * r.Dy())
		if pixels > 128<<20 {
			err = fmt.Errorf("scaled images exceed the memory budget")
			return key
		}
		q.Images[key] = resample(im, org, r, ax, ay)
		return key
	}
	pair := func(v any) []any { return []any{x.point(coord(v, 0)), y.point(coord(v, 1))} }
	distance := func(v any) []any { return []any{sx * coord(v, 0), sy * coord(v, 1)} }
	transform := func(part Doc, b image.Rectangle) {
		if part == nil {
			return
		}
		r := clip(b)
		if part["rect"] != nil {
			part["rect"] = []any{float64(r.Min.X), float64(r.Min.Y), float64(r.Dx()), float64(r.Dy())}
		}
		for _, field := range []string{"states", "shapes", "clip", "over"} {
			a := obj(part[field])
			for k, v := range a {
				a[k] = placed(v, b, false)
			}
		}
		if part["image"] != nil {
			part["image"] = placed(part["image"], b, false)
		}
		if a := obj(part["iris"]); a != nil {
			if a["image"] != nil {
				a["image"] = placed(a["image"], b, true)
			}
			if a["range"] != nil {
				a["range"] = distance(a["range"])
			}
			for _, v := range list(a["centers"]) {
				c := list(v)
				c[0] = min(max(x.point(coord(v, 0)), float64(r.Min.X)), float64(r.Max.X))
				c[1] = min(max(y.point(coord(v, 1)), float64(r.Min.Y)), float64(r.Max.Y))
			}
			for _, field := range []string{"clip", "over"} {
				m := obj(a[field])
				for k, v := range m {
					m[k] = placed(v, b, false)
				}
			}
		}
	}
	orig := obj(p.Spec["parts"])
	eyes := list(orig["eyes"])
	parts := func(m Doc) {
		for _, k := range []string{"mouth", "brows"} {
			transform(obj(m[k]), box(obj(orig[k])["rect"]))
		}
		for k, v := range obj(m["overlays"]) {
			transform(obj(v), box(obj(obj(orig["overlays"])[k])["rect"]))
		}
		for i, v := range list(m["eyes"]) {
			transform(obj(v), box(obj(eyes[i])["rect"]))
		}
		for k, v := range obj(m["eyes"]) {
			i, _ := strconv.Atoi(k)
			if i >= 0 && i < len(eyes) {
				transform(obj(v), box(obj(eyes[i])["rect"]))
			}
		}
	}
	parts(obj(d["parts"]))
	canvas := image.Rect(0, 0, p.W, p.H)
	for _, v := range list(d["variants"]) {
		a := obj(v)
		a["base"] = placed(a["base"], canvas, false)
		parts(obj(a["parts"]))
	}
	rig := obj(d["rig"])
	for _, v := range obj(rig["regions"]) {
		a := obj(v)
		if a["mask"] != nil {
			a["mask"] = placed(a["mask"], canvas, false)
			continue
		}
		for _, key := range []string{"ellipse", "rect"} {
			if b := list(a[key]); len(b) == 4 {
				b[0], b[1], b[2], b[3] = x.point(realNum(b[0])), y.point(realNum(b[1])), realNum(b[2])*sx, realNum(b[3])*sy
			}
		}
		a["feather"] = realNum(a["feather"]) * iso
	}
	for _, v := range obj(rig["deformers"]) {
		for _, t := range list(v) {
			a := obj(t)
			a["at"] = pair(a["at"])
			a["move"] = distance(a["move"])
			a["radius"] = max(.5, realNum(a["radius"])*iso)
		}
	}
	edges := []any{x.off == 0, y.off == 0, x.off+x.n == p.W, y.off+y.n == p.H}
	for i, b := range list(rig["pin_edges"]) {
		if b == false {
			edges[i] = false
		}
	}
	rig["pin_edges"] = edges
	neck := pair(rig["neck"])
	breath := obj(rig["breath"])
	ground := float64(p.H)
	if breath["ground"] != nil {
		ground = realNum(breath["ground"])
	}
	breath["ground"] = max(y.point(ground), realNum(neck[1])+1)
	breath["amp_px"] = realNum(breath["amp_px"]) * sy
	rig["neck"] = []any{min(max(realNum(neck[0]), 0), float64(w-1)), min(max(realNum(neck[1]), 0), float64(h-1))}
	rig["pin_margin"] = min(max(realNum(rig["pin_margin"])*iso, 1), float64(min(w, h))/2)
	motion := float64(min(p.W, p.H)) / 512
	if rig["motion_scale"] != nil {
		motion = realNum(rig["motion_scale"])
	}
	rig["motion_scale"] = motion * iso
	head := obj(rig["head"])
	for _, k := range []string{"turn_px", "face_turn_px"} {
		head[k] = realNum(head[k]) * sx
	}
	if err != nil {
		return nil, err
	}
	return q, nil
}
