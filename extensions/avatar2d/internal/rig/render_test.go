package rig

import (
	"archive/zip"
	"bytes"
	"image"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// Compare the flat-cell fast path to the full displacement map, including
// dimensions whose final pixel lies exactly on a mesh node.
func TestGridFastPath(t *testing.T) {
	for _, size := range []image.Point{{X: 64, Y: 64}, {X: 112, Y: 96}, {X: 512, Y: 128}} {
		w, h := size.X, size.Y
		p := &Pack{W: w, H: h, Spec: Doc{"rig": Doc{"regions": Doc{"head": Doc{"ellipse": []any{32., 28., 23., 34.}, "feather": 18.}}, "head": Doc{"turn_px": 3.}, "neck": []any{30., 45.}, "pin_margin": 7.}}}
		g := newGrid(p)
		src := surface(w, h)
		a, b := surface(w, h), surface(w, h)
		rng := rand.New(rand.NewSource(81))
		for i := range w * h {
			c := src.Pix[i*4:]
			c[3] = 255
			if i%w > w/2 || i%43 == 4 {
				c[0], c[1], c[2] = byte(rng.Intn(256)), 196, 22
			}
		}
		for _, yaw := range []float64{-.8, 0., .55, 1.} {
			s := State{HeadRoll: 3, HeadYaw: yaw, Shift: [2]float64{.9, -.3}}
			g.apply(a, src, s)
			s.Deform = map[string]float64{"unused": 1}
			g.apply(b, src, s)
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Fatalf("fast path changed pixels at %dx%d, yaw %g", w, h, yaw)
			}
		}
	}
}

// refWarp is the mesh warp written out per pixel: the bilinear position in
// its cell, local deformers, pinned edges, then a bilinear sample with
// explicit edge clamping. apply must match it exactly.
func refWarp(g *grid, src []byte, s State) []byte {
	w, h := g.w, g.h
	out := make([]byte, w*h*4)
	moved := make([]vec, w*h)
	for name, weight := range s.Deform {
		for _, b := range g.deform[name] {
			for y := range h {
				for x := range w {
					dx, dy := float32(x)-b.center.x, float32(y)-b.center.y
					if x < int(b.center.x-b.radius) || x >= int(b.center.x+b.radius)+2 || y < int(b.center.y-b.radius) || y >= int(b.center.y+b.radius)+2 {
						continue
					}
					q := 1 - (dx*dx+dy*dy)/(b.radius*b.radius)
					if q <= 0 || weight == 0 {
						continue
					}
					k := q * q * float32(weight*g.pin(x, y))
					moved[y*w+x].x -= k * b.move.x
					moved[y*w+x].y -= k * b.move.y
				}
			}
		}
	}
	rows := len(g.fixed) / g.n
	for y := range h {
		for x := range w {
			col, row := min(x/spacing, g.n-2), min(y/spacing, rows-2)
			t, j := x-col*spacing, y-row*spacing
			i := row*g.n + col
			a, b, c, d := g.fixed[i], g.fixed[i+1], g.fixed[i+g.n], g.fixed[i+g.n+1]
			px := a.x*(7-t)*(7-j) + b.x*t*(7-j) + c.x*(7-t)*j + d.x*t*j
			py := a.y*(7-t)*(7-j) + b.y*t*(7-j) + c.y*(7-t)*j + d.y*t*j
			var qx, qy int
			if m := moved[y*w+x]; m != (vec{}) {
				qx = max(0, min((w-1)*32, int(float32(px)/392+m.x*32+.5)))
				qy = max(0, min((h-1)*32, int(float32(py)/392+m.y*32+.5)))
			} else {
				qx = (min(max(px, 0), (w-1)*cellOne) + 196) / 392
				qy = (min(max(py, 0), (h-1)*cellOne) + 196) / 392
			}
			if (g.edges[2] && x == w-1) || (g.edges[3] && y == h-1) {
				qx, qy = x*32, y*32
			}
			ix, iy, u, v := qx>>5, qy>>5, qx&31, qy&31
			at := func(x, y int) [3]int {
				p := src[(min(y, h-1)*w+min(x, w-1))*4:]
				return [3]int{int(p[0]), int(p[1]), int(p[2])}
			}
			p00, p01, p10, p11 := at(ix, iy), at(ix+1, iy), at(ix, iy+1), at(ix+1, iy+1)
			for k := range 3 {
				top := p00[k]*(32-u) + p01[k]*u
				bottom := p10[k]*(32-u) + p11[k]*u
				out[(y*w+x)*4+k] = byte((top*(32-v) + bottom*v + 512) >> 10)
			}
			out[(y*w+x)*4+3] = 255
		}
	}
	return out
}

func TestGridMatchesReference(t *testing.T) {
	for _, size := range []image.Point{{X: 64, Y: 64}, {X: 113, Y: 99}, {X: 120, Y: 85}} {
		w, h := size.X, size.Y
		p := &Pack{W: w, H: h, Spec: Doc{"rig": Doc{
			"regions":    Doc{"head": Doc{"ellipse": []any{32., 28., 23., 34.}, "feather": 18.}, "body": Doc{"rect": []any{0., 50., float64(w), 40.}, "feather": 12.}},
			"head":       Doc{"turn_px": 3.},
			"neck":       []any{30., 45.},
			"breath":     Doc{"amp_px": 1.6},
			"pin_edges":  []any{true, true, w != 113, true},
			"deformers":  Doc{"smile": []any{Doc{"at": []any{24., 40.}, "move": []any{-1.5, -2.5}, "radius": 9.}, Doc{"at": []any{36., 41.}, "move": []any{1.5, -2.5}, "radius": 8.}}},
			"pin_margin": 7.}}}
		g := newGrid(p)
		src := surface(w, h)
		rng := rand.New(rand.NewSource(5))
		for i := range w * h {
			c := src.Pix[i*4:]
			c[3] = 255
			if i%w > w/3 || i%37 == 4 {
				c[0], c[1], c[2] = byte(rng.Intn(256)), byte(rng.Intn(256)), 22
			}
		}
		dst := surface(w, h)
		for k, s := range []State{
			{HeadRoll: 3, HeadYaw: -.8, Shift: [2]float64{.9, -.3}, Breath: .7},
			{HeadRoll: -6, HeadPitch: 2, HeadLift: -1, Breath: -1, Deform: map[string]float64{"smile": 1}},
			{HeadRoll: 1.5, HeadYaw: .55, Shift: [2]float64{-2.4, 1.1}, Deform: map[string]float64{"smile": .4, "none": 1}},
		} {
			g.apply(dst, src, s)
			if want := refWarp(g, src.Pix, s); !bytes.Equal(dst.Pix, want) {
				t.Fatalf("%dx%d state %d differs from the reference", w, h, k)
			}
		}
	}
}

// A renderer that restores only last frame's sprite rectangles draws what a
// fresh one draws, through mouth, blink, deformer and look changes.
func TestComposeRestoresSprites(t *testing.T) {
	p := testPlaceholder(t)
	a := NewAnimator(p, 25, 3, 0)
	r := NewRenderer(p)
	a.ReplyStarted()
	a.Expression("smile", 1, -1, 5, "")
	a.Expression("blink", 1, -1, 12, "")
	for i := range 40 {
		if i == 20 {
			a.ReplyEnded()
			if len(p.Variants()) > 1 {
				a.SwitchVariant(1, a.Frame, 6)
			}
		}
		s := a.Step([]string{"A", "X", "O", "E", "U", "I"}[i%6], .7)
		if i%7 == 3 {
			s.Deform = map[string]float64{"smile_corners": 1}
		}
		fresh := NewRenderer(p).Render(s).Pix
		if got := r.Render(s).Pix; !bytes.Equal(got, fresh) {
			t.Fatalf("frame %d differs from a full redraw", i)
		}
	}
}

func testPlaceholder(t *testing.T) *Pack {
	t.Helper()
	z, err := zip.OpenReader("placeholder.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	dir := t.TempDir()
	root := dir
	for _, f := range z.File {
		path := filepath.Join(dir, filepath.FromSlash(f.Name))
		if f.FileInfo().IsDir() {
			continue
		}
		if filepath.Base(path) == "pack.json" {
			root = filepath.Dir(path)
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil || os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, b, 0o644) != nil {
			t.Fatal("unpack placeholder", err)
		}
	}
	p, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.View(160, 272)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
