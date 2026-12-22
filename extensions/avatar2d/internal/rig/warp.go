package rig

import (
	"encoding/binary"
	"image"
	"math"
)

const spacing = 7

type vec struct{ x, y float32 }
type basis struct {
	roll                          vec
	head, yaw, breath, body, hair float32
}
type bump struct {
	center, move vec
	radius       float32
}
type grid struct {
	w, h, n      int
	edges        [4]bool
	margin       float64
	fields       []basis
	nodes, moved []vec
	fixed        []point
	flats        []uint64
	spread       []uint64
	pad          []byte
	deform       map[string][]bump
}

func smoothWeight(v float64) float64 { t := min(1., max(0., v)); return t * t * (3 - 2*t) }
func (g *grid) pin(x, y int) float64 {
	d := max(g.w, g.h)
	for i, v := range [4]int{x, y, g.w - 1 - x, g.h - 1 - y} {
		if g.edges[i] {
			d = min(d, v)
		}
	}
	return smoothWeight(float64(d) / g.margin)
}
func reflectEdge(x, n int) int {
	if x < 0 {
		return -x
	}
	if x >= n {
		return 2*n - 2 - x
	}
	return x
}
func region(p *Pack, r Doc, x, y float64) float64 {
	if r == nil {
		return 0
	}
	if name, ok := r["mask"].(string); ok {
		m := p.Images[name]
		var sum float64
		for j := -3; j <= 3; j++ {
			for i := -3; i <= 3; i++ {
				sum += maskPixel(m, reflectEdge(min(int(x), p.W-1)+i, p.W), reflectEdge(min(int(y), p.H-1)+j, p.H))
			}
		}
		return sum / 49
	}
	dist := 0.
	if a := r["ellipse"]; a != nil {
		dx, dy := x-coord(a, 0), y-coord(a, 1)
		u := math.Hypot(dx/coord(a, 2), dy/coord(a, 3))
		if u > 1 {
			dist = math.Hypot(dx, dy) * (1 - 1/u)
		}
	} else {
		a := r["rect"]
		dx, dy := x-coord(a, 0), y-coord(a, 1)
		dist = math.Hypot(max(-dx, dx-coord(a, 2), 0), max(-dy, dy-coord(a, 3), 0))
	}
	if dist == 0 {
		return 1
	}
	return 1 - smoothWeight(dist/realNum(r["feather"]))
}
func newGrid(p *Pack) *grid {
	rig := obj(p.Spec["rig"])
	nx, ny := coord(rig["neck"], 0), coord(rig["neck"], 1)
	head := obj(rig["head"])
	breath := obj(rig["breath"])
	ground := float64(p.H)
	if breath["ground"] != nil {
		ground = realNum(breath["ground"])
	}
	g := &grid{w: p.W, h: p.H, n: (p.W+spacing-2)/spacing + 1, margin: max(1., realNum(rig["pin_margin"])), edges: [4]bool{true, true, true, true}, deform: map[string][]bump{}}
	for i, v := range list(rig["pin_edges"]) {
		g.edges[i] = v == true
	}
	count := g.n * ((p.H+spacing-2)/spacing + 1)
	g.fields = make([]basis, count)
	g.nodes = make([]vec, count)

	regions := obj(rig["regions"])
	for k := range count {
		ix, iy := k%g.n*spacing, k/g.n*spacing
		x, y := float64(ix), float64(iy)
		pin := g.pin(ix, iy)
		weight := func(name string) float64 { return region(p, obj(regions[name]), x, y) * pin }
		wh := weight("head")
		wb := max(wh, weight("body"))
		profile := min(1., max(0., (ground-y)/max(1., ground-ny)))
		g.fields[k] = basis{vec{float32((ny - y) * wh), float32((x - nx) * wh)}, float32(wh), float32(realNum(head["turn_px"])*wh + realNum(head["face_turn_px"])*weight("face")), float32(realNum(breath["amp_px"]) * profile * wb), float32(wb), float32(weight("hair"))}
	}
	pair := func(v any) vec { return vec{float32(coord(v, 0)), float32(coord(v, 1))} }
	for name, points := range obj(rig["deformers"]) {
		for _, v := range list(points) {
			pt := obj(v)
			g.deform[name] = append(g.deform[name], bump{pair(pt["at"]), pair(pt["move"]), float32(realNum(pt["radius"]))})
		}
	}
	return g
}
func (g *grid) apply(dst, src *image.NRGBA, s State) {
	if len(g.spread) != g.w*g.h+g.w+1 {
		g.spread = make([]uint64, g.w*g.h+g.w+1)
	}
	spread(g.spread, src.Pix, g.w, image.Rect(0, 0, g.w, g.h))
	g.applySpread(dst, src, g.spread, s)
}

// applySpread warps src, whose pixels are also given in lanes form with one
// row and one pixel of zero slack (see spread).
func (g *grid) applySpread(dst, src *image.NRGBA, l []uint64, s State) {
	pix, still := g.prepare(src, s)
	if still {
		copy(dst.Pix, src.Pix)
		return
	}
	g.rows(pix, l[:g.w*g.h+g.w+1], s, func(y int) []byte { return dst.Pix[y*g.w*4:][:g.w*4] })
}

// spread writes the pixels of r, in an image w pixels wide, to l in lanes
// form, so the sampler does not unpack them for each lookup.
func spread(l []uint64, pix []byte, w int, r image.Rectangle) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := pix[(y*w+r.Min.X)*4:][:r.Dx()*4]
		out := l[y*w+r.Min.X:][:r.Dx()]
		for i := range out {
			out[i] = lanes(uint64(binary.LittleEndian.Uint32(row[i*4:])))
		}
	}
}

// prepare places the mesh nodes for s. It reports a still frame, which is
// the source as it is, or returns the source pixels with the slack the
// sampler reads: two pixels at a time and one row below, with zero weight
// past the last column or row.
func (g *grid) prepare(src *image.NRGBA, s State) ([]byte, bool) {
	roll, pitch, yaw, breath := float32(s.HeadRoll*math.Pi/180), float32(s.HeadPitch-s.HeadLift), float32(s.HeadYaw), float32(-s.Breath)
	if roll == 0 && pitch == 0 && yaw == 0 && breath == 0 && s.Shift == [2]float64{} && s.HairLag == [2]float64{} && len(s.Deform) == 0 {
		return nil, true
	}
	if g.fixed == nil {
		g.fixed = make([]point, len(g.nodes))
	}
	for i, b := range g.fields {
		v := vec{float32(i%g.n*spacing) - (b.roll.x*roll + b.yaw*yaw + b.body*float32(s.Shift[0]) + b.hair*float32(s.HairLag[0])), float32(i/g.n*spacing) - (b.roll.y*roll + b.head*pitch + b.breath*breath + b.body*float32(s.Shift[1]) + b.hair*float32(s.HairLag[1]))}
		g.nodes[i] = v
		g.fixed[i] = point{int(math.Round(float64(v.x) * nodeOne)), int(math.Round(float64(v.y) * nodeOne))}
	}
	pix := src.Pix
	if need := (g.w*g.h + g.w + 1) * 4; cap(pix) >= need {
		pix = pix[:need]
	} else {
		g.pad = append(append(g.pad[:0], pix...), make([]byte, need-len(pix))...)
		pix = g.pad
	}
	return pix, false
}

// Mesh positions are fixed point, 1/256 pixel at the nodes. Inside a 7x7
// cell the bilinear weights are (7-t)(7-j), t(7-j), (7-t)j and tj, so every
// pixel position is an exact integer in units of 1/(256*49) pixel and moves
// by a constant step along a cell row. Samples are taken at 1/32 pixel.
type point struct{ x, y int }

const (
	nodeOne = 256
	cellOne = nodeOne * spacing * spacing
	toSub   = cellOne / 32
)

// at is the mesh position of pixel (x, y) in cell units, the same value the
// row stepping in rows reaches.
func (g *grid) at(x, y int) point {
	col, row := min(x/spacing, g.n-2), min(y/spacing, len(g.fixed)/g.n-2)
	t, j := x-col*spacing, y-row*spacing
	i := row*g.n + col
	a, b, c, d := g.fixed[i], g.fixed[i+1], g.fixed[i+g.n], g.fixed[i+g.n+1]
	wa, wb, wc, wd := (spacing-t)*(spacing-j), t*(spacing-j), (spacing-t)*j, t*j
	return point{a.x*wa + b.x*wb + c.x*wc + d.x*wd, a.y*wa + b.y*wb + c.y*wc + d.y*wd}
}

// Each lane has 20 bits: an 8-bit sample times a 10-bit bilinear
// weight, plus rounding, fits without carrying into the next channel.
func lanes(c uint64) uint64 { return (c & 255) | (c&0xff00)<<12 | (c&0xff0000)<<24 }

// sample writes the bilinear sample at (qx, qy) in 1/32 pixels, which must
// lie inside the image. src has the slack described in apply.
func sample(out, src []byte, qx, qy, w int) {
	a := ((qy>>5)*w + qx>>5) * 4
	u, v := uint64(qx&31), uint64(qy&31)
	top := binary.LittleEndian.Uint64(src[a:])
	bottom := binary.LittleEndian.Uint64(src[a+w*4:])
	t := lanes(top)*(32-u) + lanes(top>>32)*u
	b := lanes(bottom)*(32-u) + lanes(bottom>>32)*u
	rgb := (t*(32-v) + b*v + 512*(1+1<<20+1<<40)) >> 10
	binary.LittleEndian.PutUint32(out, uint32(rgb&255|(rgb>>12)&0xff00|(rgb>>24)&0xff0000)|0xff000000)
}

// rows warps the image top to bottom. Row y is drawn into row(y), then local
// deformers and pinned edges are applied to it. src is the source image with
// slack, l the same pixels in lanes form.
//
// A bilinear mesh cell samples inside the bounding box of its four control
// points. If the entire footprint is one colour, including all interpolation
// neighbours, no pixel in that cell needs a lookup. Cells are drawn a band of
// seven rows at a time, one output row after another, so reads and writes
// stream through memory: between frames the caches have usually gone cold,
// and sequential access is what keeps a frame cheap then.
func (g *grid) rows(src []byte, l []uint64, s State, row func(int) []byte) {
	moved, area := g.bumps(s.Deform)
	bands := len(g.nodes) / g.n
	maxX, maxY := (g.w-1)*cellOne, (g.h-1)*cellOne
	stride := uint(g.w)
	if cap(g.flats) < g.n {
		g.flats = make([]uint64, g.n)
	}
	flats := g.flats[:g.n]
	for band := 0; band+1 < bands; band++ {
		y := band * spacing
		h := min(spacing, g.h-y)
		if band+2 == bands {
			h = g.h - y
		}
		for col := 0; col+1 < g.n; col++ {
			x := col * spacing
			i := band*g.n + col
			flats[col] = 0
			if h == spacing && x+spacing < g.w && y+h < g.h {
				flats[col] = g.flat(src, g.nodes[i], g.nodes[i+1], g.nodes[i+g.n], g.nodes[i+g.n+1])
			}
		}
		for j := range h {
			line := row(y + j)
			for col := 0; col+1 < g.n; col++ {
				x := col * spacing
				w := min(spacing, g.w-x)
				if col+2 == g.n {
					w = g.w - x
				}
				span := line[x*4:][:w*4]
				if f := flats[col]; f != 0 {
					binary.LittleEndian.PutUint64(span, f)
					binary.LittleEndian.PutUint64(span[8:], f)
					binary.LittleEndian.PutUint64(span[16:], f)
					binary.LittleEndian.PutUint32(span[24:], uint32(f))
					continue
				}
				i := band*g.n + col
				a, b, c, d := g.fixed[i], g.fixed[i+1], g.fixed[i+g.n], g.fixed[i+g.n+1]
				lx, ly := a.x*(spacing-j)+c.x*j, a.y*(spacing-j)+c.y*j
				rx, ry := b.x*(spacing-j)+d.x*j, b.y*(spacing-j)+d.y*j
				px, py := lx*spacing, ly*spacing
				// The body of sample, inlined: this loop is most of a frame.
				for t := 0; t < len(span); t += 4 {
					qx := uint(min(max(px, 0), maxX)+toSub/2) / toSub
					qy := uint(min(max(py, 0), maxY)+toSub/2) / toSub
					px += rx - lx
					py += ry - ly
					k := (qy>>5)*stride + qx>>5
					u, v := uint64(qx&31), uint64(qy&31)
					top, bottom := l[k:k+2], l[k+stride:k+stride+2]
					t0 := top[0]*(32-u) + top[1]*u
					b0 := bottom[0]*(32-u) + bottom[1]*u
					rgb := (t0*(32-v) + b0*v + 512*(1+1<<20+1<<40)) >> 10
					binary.LittleEndian.PutUint32(span[t:], uint32(rgb&255|(rgb>>12)&0xff00|(rgb>>24)&0xff0000)|0xff000000)
				}
			}
			yy := y + j
			// Local deformers move the pixels near them, on top of the mesh.
			if yy >= area.Min.Y && yy < area.Max.Y {
				for x := area.Min.X; x < area.Max.X; x++ {
					m := moved[(yy-area.Min.Y)*area.Dx()+x-area.Min.X]
					if m == (vec{}) {
						continue
					}
					p := g.at(x, yy)
					qx := max(0, min((g.w-1)*32, int(float32(p.x)/toSub+m.x*32+.5)))
					qy := max(0, min((g.h-1)*32, int(float32(p.y)/toSub+m.y*32+.5)))
					sample(line[x*4:], src, qx, qy, g.w)
				}
			}
			// Pinned edges stay where they are.
			if g.edges[2] {
				k := ((yy+1)*g.w - 1) * 4
				binary.LittleEndian.PutUint32(line[(g.w-1)*4:], binary.LittleEndian.Uint32(src[k:])|0xff000000)
			}
			if g.edges[3] && yy == g.h-1 {
				for x := range g.w {
					k := (yy*g.w + x) * 4
					binary.LittleEndian.PutUint32(line[x*4:], binary.LittleEndian.Uint32(src[k:])|0xff000000)
				}
			}
		}
	}
}

// bumps returns how far local deformers move each pixel of area.
func (g *grid) bumps(weights map[string]float64) ([]vec, image.Rectangle) {
	area := image.Rectangle{}
	for name, weight := range weights {
		if weight == 0 {
			continue
		}
		for _, b := range g.deform[name] {
			area = area.Union(image.Rect(int(b.center.x-b.radius), int(b.center.y-b.radius), int(b.center.x+b.radius)+2, int(b.center.y+b.radius)+2))
		}
	}
	area = area.Intersect(image.Rect(0, 0, g.w, g.h))
	if area.Empty() {
		return nil, image.Rectangle{}
	}
	n := area.Dx() * area.Dy()
	if cap(g.moved) < n {
		g.moved = make([]vec, n)
	}
	moved := g.moved[:n]
	clear(moved)
	for name, weight := range weights {
		if weight == 0 {
			continue
		}
		for _, b := range g.deform[name] {
			cx, cy, r := b.center.x, b.center.y, b.radius
			for y := max(0, int(cy-r)); y < min(g.h, int(cy+r)+2); y++ {
				dy := float32(y) - cy
				for x := max(0, int(cx-r)); x < min(g.w, int(cx+r)+2); x++ {
					dx := float32(x) - cx
					q := 1 - (dx*dx+dy*dy)/(r*r)
					if q <= 0 {
						continue
					}
					k := q * q * float32(weight*g.pin(x, y))
					m := &moved[(y-area.Min.Y)*area.Dx()+x-area.Min.X]
					m.x -= k * b.move.x
					m.y -= k * b.move.y
				}
			}
		}
	}
	return moved, area
}

// flat returns the colour of a cell whose whole footprint is one colour,
// twice over, or 0.
func (g *grid) flat(src []byte, a, b, c, d vec) uint64 {
	left := max(0, int(min(a.x, b.x, c.x, d.x))-1)
	right := min(g.w, int(max(a.x, b.x, c.x, d.x))+2)
	top := max(0, int(min(a.y, b.y, c.y, d.y))-1)
	bottom := min(g.h, int(max(a.y, b.y, c.y, d.y))+2)
	if right-left < 2 || bottom <= top || right-left > 20 || bottom-top > 20 {
		return 0
	}
	start := (top*g.w + left) * 4
	pixel := binary.LittleEndian.Uint32(src[start:])
	twice := uint64(pixel) * 0x100000001
	for j := top; j < bottom; j++ {
		line := src[(j*g.w+left)*4 : (j*g.w+right)*4]
		for k := 0; k <= len(line)-8; k += 8 {
			if binary.LittleEndian.Uint64(line[k:]) != twice {
				return 0
			}
		}
		if binary.LittleEndian.Uint32(line[len(line)-4:]) != pixel {
			return 0
		}
	}
	return twice
}
