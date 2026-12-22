package rig

import (
	"image"
	"math"
	"slices"
)

type variant struct {
	base     *image.NRGBA
	parts    Doc
	overlays []string
}

// Renderer owns the working surfaces for one call. Render reuses the output.
type Renderer struct {
	pack        *Pack
	variants    []variant
	warp        *grid
	front, back canvas
	out         *image.NRGBA
}

// A canvas holds a variant's base outside the rectangles the sprites of the
// last frame drew, so a frame restores only those instead of the whole image.
type canvas struct {
	img   *image.NRGBA
	base  *image.NRGBA
	dirty []image.Rectangle
	// The image in lanes form for the warp, kept up to date for the
	// rectangles that changed, or entirely after a full copy.
	lanes   []uint64
	changed []image.Rectangle
	full    bool
}

func (c *canvas) spread() {
	w, h := c.img.Rect.Dx(), c.img.Rect.Dy()
	if len(c.lanes) != w*h+w+1 {
		c.lanes = make([]uint64, w*h+w+1)
		c.full = true
	}
	if c.full {
		spread(c.lanes, c.img.Pix, w, c.img.Rect)
		return
	}
	for _, r := range c.changed {
		spread(c.lanes, c.img.Pix, w, r)
	}
}

// Surfaces keep one row and one pixel of zeroed slack after the image so the
// warp can sample them without copying (see grid.apply).
func surface(w, h int) *image.NRGBA {
	return &image.NRGBA{Pix: make([]byte, (w*h+w+1)*4)[:w*h*4], Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
}
func NewRenderer(p *Pack) *Renderer {
	r := &Renderer{pack: p, front: canvas{img: surface(p.W, p.H)}, out: surface(p.W, p.H), warp: newGrid(p)}
	// Share static canvases between variants that only override sprites.
	backgrounds := map[struct {
		source string
		color  [4]byte
	}]*image.NRGBA{}
	for i, v := range list(p.Spec["variants"]) {
		m := obj(v)
		bg := m["background"]
		if bg == nil {
			bg = p.Spec["background"]
		}
		color := [4]byte{byte(coord(bg, 0)), byte(coord(bg, 1)), byte(coord(bg, 2)), 255}
		key := struct {
			source string
			color  [4]byte
		}{m["base"].(string), color}
		b := backgrounds[key]
		if b == nil {
			b = surface(p.W, p.H)
			backgrounds[key] = b
			for k := 0; k < len(b.Pix); k += 4 {
				copy(b.Pix[k:], color[:])
			}
			r.blit(b, m["base"], image.Point{}, 1)
		}
		parts := p.VariantParts(i)
		var names []string
		for name := range obj(parts["overlays"]) {
			names = append(names, name)
		}
		slices.Sort(names)
		r.variants = append(r.variants, variant{b, parts, names})
	}
	return r
}
func (r *Renderer) image(path any) *image.NRGBA { key, _ := path.(string); return r.pack.Images[key] }

// blit returns the rectangle it may have changed.
func (r *Renderer) blit(dst *image.NRGBA, path any, at image.Point, mix float64) image.Rectangle {
	src := r.image(path)
	if src == nil || mix <= .5/255 {
		return image.Rectangle{}
	}
	width := min(src.Rect.Dx(), dst.Rect.Dx()-at.X)
	if width <= 0 {
		return image.Rectangle{}
	}
	for y := 0; y < min(src.Rect.Dy(), dst.Rect.Dy()-at.Y); y++ {
		s := src.Pix[y*src.Stride:][:4*width]
		d := dst.Pix[(at.Y+y)*dst.Stride+at.X*4:][:4*width]
		for i := 0; i < len(s); i += 4 {
			a := int(s[i+3])
			if a == 0 {
				continue
			}
			if a == 255 && mix >= 1 {
				copy(d[i:i+4], s[i:i+4])
				continue
			}
			for j := i; j < i+3; j++ {
				v := (int(s[j])*a+127)/255 + (int(d[j])*(255-a)+127)/255
				if mix < 1 {
					v = rint(float64(d[j])*(1-mix) + float64(v)*mix)
				}
				d[j] = byte(v)
			}
		}
	}
	return image.Rect(at.X, at.Y, at.X+width, at.Y+src.Rect.Dy()).Intersect(dst.Rect)
}
func maskPixel(m *image.NRGBA, x, y int) float64 {
	if m == nil || x < 0 || y < 0 || x >= m.Rect.Dx() || y >= m.Rect.Dy() {
		return 0
	}
	p := m.Pix[y*m.Stride+x*4:]
	l := (4899*int(p[0]) + 9617*int(p[1]) + 1868*int(p[2]) + 8192) >> 14
	return float64((l*int(p[3])+127)/255) / 255
}

// iris returns the rectangle it may have changed.
func (r *Renderer) iris(dst *image.NRGBA, eye Doc, state string, gaze [2]float64) image.Rectangle {
	spec := obj(eye["iris"])
	if spec == nil || state == "half" || state == "closed" {
		return image.Rectangle{}
	}
	src := r.image(spec["image"])
	if src == nil {
		return image.Rectangle{}
	}
	rect := box(eye["rect"])
	clip := r.image(obj(spec["clip"])[state])
	over := obj(spec["over"])[state]
	base := r.image(obj(eye["states"])[state])
	if base == nil {
		return image.Rectangle{}
	}
	opacity := func(x, y int) float64 {
		x -= rect.Min.X
		y -= rect.Min.Y
		if clip != nil {
			return maskPixel(clip, x, y)
		}
		x = min(max(x, 0), base.Rect.Dx()-1)
		y = min(max(y, 0), base.Rect.Dy()-1)
		return float64(base.Pix[y*base.Stride+4*x+3]) / 255
	}
	for _, center := range list(spec["centers"]) {
		cx, cy := coord(center, 0), coord(center, 1)
		if clip == nil && over == nil && opacity(rint(cx), rint(cy)) < .5 {
			continue
		}
		qx := rint(4 * (cx + gaze[0]*coord(spec["range"], 0) - float64(src.Rect.Dx()-1)*.5))
		qy := rint(4 * (cy + gaze[1]*coord(spec["range"], 1) - float64(src.Rect.Dy()-1)*.5))
		ox, oy := qx>>2, qy>>2
		fx, fy := qx&3, qy&3
		bounds := rect.Intersect(image.Rect(ox, oy, ox+src.Rect.Dx()+1, oy+src.Rect.Dy()+1)).Intersect(dst.Rect)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				m := opacity(x, y)
				if m == 0 {
					continue
				}
				var pm [4]int
				for j, wy := range [2]int{4 - fy, fy} {
					sy := y - oy - j
					if wy == 0 || sy < 0 || sy >= src.Rect.Dy() {
						continue
					}
					for i, wx := range [2]int{4 - fx, fx} {
						sx := x - ox - i
						if wx == 0 || sx < 0 || sx >= src.Rect.Dx() {
							continue
						}
						c := src.Pix[sy*src.Stride+4*sx:]
						a := wx * wy * int(c[3])
						pm[3] += a
						for k := range 3 {
							pm[k] += a * int(c[k])
						}
					}
				}
				d := dst.Pix[y*dst.Stride+4*x:]
				for k := range 3 {
					d[k] = byte(float64(d[k]) + float64(pm[k]-int(d[k])*pm[3])*m/(16*255) + .5)
				}
			}
		}
	}
	return rect.Intersect(dst.Rect).Union(r.blit(dst, over, rect.Min, 1))
}
func (r *Renderer) compose(c *canvas, v variant, s State) {
	dst := c.img
	c.full = c.base != v.base
	c.changed = append(c.changed[:0], c.dirty...)
	if c.full {
		copy(dst.Pix, v.base.Pix)
		c.base = v.base
	} else {
		for _, d := range c.dirty {
			for y := d.Min.Y; y < d.Max.Y; y++ {
				k := dst.PixOffset(d.Min.X, y)
				copy(dst.Pix[k:k+4*d.Dx()], v.base.Pix[k:])
			}
		}
	}
	c.dirty = c.dirty[:0]
	defer func() { c.changed = append(c.changed, c.dirty...) }()
	drawn := func(d image.Rectangle) {
		if !d.Empty() {
			c.dirty = append(c.dirty, d)
		}
	}
	p := v.parts
	for _, e := range list(p["eyes"]) {
		eye := obj(e)
		states := obj(eye["states"])
		name := s.EyeOpenState
		if states[name] == nil {
			name = "open"
		}
		if s.Eyes >= .75 {
			name = "closed"
		} else if s.Eyes >= .3 {
			name = "half"
		}
		drawn(r.blit(dst, states[name], box(eye["rect"]).Min, 1))
		drawn(r.iris(dst, eye, name, s.Gaze))
	}
	brow := obj(p["brows"])
	if s.Brows == "" {
		s.Brows = "neutral"
	}
	drawn(r.blit(dst, obj(brow["states"])[s.Brows], box(brow["rect"]).Min, 1))
	mouth := obj(p["mouth"])
	shapes := obj(mouth["shapes"])
	if shapes[s.Mouth] == nil {
		s.Mouth = "X"
	}
	drawn(r.blit(dst, shapes[s.Mouth], box(mouth["rect"]).Min, 1))
	for _, name := range v.overlays {
		if a := s.Overlays[name]; a > 0 {
			o := obj(obj(p["overlays"])[name])
			drawn(r.blit(dst, o["image"], box(o["rect"]).Min, a))
		}
	}
}

// Render draws the frame for s. The result is reused by the next call.
func (r *Renderer) Render(s State) *image.NRGBA {
	src := r.canvas(s)
	r.front.spread()
	r.warp.applySpread(r.out, src, r.front.lanes, s)
	return r.out
}

// canvas composes the unwarped frame for s.
func (r *Renderer) canvas(s State) *image.NRGBA {
	i, j := s.Variant, s.VariantTo
	if i < 0 || i >= len(r.variants) {
		i = 0
	}
	if j < 0 || j >= len(r.variants) || s.VariantMix <= 0 {
		j = i
	}
	if s.VariantMix >= 1 {
		i = j
	}
	r.compose(&r.front, r.variants[i], s)
	if i != j {
		if r.back.img == nil {
			r.back.img = surface(r.pack.W, r.pack.H)
		}
		r.compose(&r.back, r.variants[j], s)
		a := s.VariantMix
		back := r.back.img.Pix
		for k, c := range r.front.img.Pix {
			r.front.img.Pix[k] = byte(math.RoundToEven(float64(c)*(1-a) + float64(back[k])*a))
		}
		r.front.base = nil // no longer the base outside the sprites
		r.front.full = true
	}
	return r.front.img
}
