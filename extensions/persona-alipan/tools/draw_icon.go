// Command draw_icon generates the original persona-alipan icon: a rounded
// square blue gradient-like background with a flat white cloud and an upload
// arrow. It depicts no existing character and is not the mark of any external
// service (Alipan/Alibaba trademark rights remain with their owners).
//
// Usage: go run ./tools/draw_icon.go assets/icon.png
package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
)

const S = 512

func main() {
	img := image.NewRGBA(image.Rect(0, 0, S, S))
	bgTop := color.RGBA{R: 38, G: 122, B: 240, A: 255}
	bgBottom := color.RGBA{R: 20, G: 78, B: 200, A: 255}
	radius := 112

	for y := 0; y < S; y++ {
		for x := 0; x < S; x++ {
			if !insideRoundRect(x, y, S, radius) {
				continue
			}
			t := float64(y) / float64(S)
			img.Set(x, y, lerpColor(bgTop, bgBottom, t))
		}
	}

	white := color.RGBA{R: 245, G: 250, B: 255, A: 255}
	blue := color.RGBA{R: 30, G: 110, B: 225, A: 255}

	// Cloud body: overlapping circles + rounded base rectangle.
	fillCircle(img, 196, 268, 62, white)
	fillCircle(img, 262, 232, 82, white)
	fillCircle(img, 330, 270, 58, white)
	fillRoundRect(img, 150, 268, 372, 352, 42, white)

	// Upload arrow cut into the cloud (blue on white): shaft + head.
	fillRoundRect(img, 244, 250, 268, 322, 12, blue)
	drawThickLine(img, 256, 268, 256, 214, 22, blue)
	drawThickLine(img, 256, 214, 208, 258, 22, blue)
	drawThickLine(img, 256, 214, 304, 258, 22, blue)

	// Small tray line under arrow.
	fillRoundRect(img, 214, 312, 298, 328, 8, blue)

	out := os.Args[1]
	f, err := os.Create(out)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		panic(err)
	}
}

func lerpColor(a, b color.RGBA, t float64) color.RGBA {
	return color.RGBA{
		R: uint8(float64(a.R) + (float64(b.R)-float64(a.R))*t),
		G: uint8(float64(a.G) + (float64(b.G)-float64(a.G))*t),
		B: uint8(float64(a.B) + (float64(b.B)-float64(a.B))*t),
		A: 255,
	}
}

func insideRoundRect(x, y, s, r int) bool {
	if x < r && y < r {
		return (x-r)*(x-r)+(y-r)*(y-r) <= r*r
	}
	if x >= s-r && y < r {
		return (x-(s-r))*(x-(s-r))+(y-r)*(y-r) <= r*r
	}
	if x < r && y >= s-r {
		return (x-r)*(x-r)+(y-(s-r))*(y-(s-r)) <= r*r
	}
	if x >= s-r && y >= s-r {
		return (x-(s-r))*(x-(s-r))+(y-(s-r))*(y-(s-r)) <= r*r
	}
	return true
}

func fillRoundRect(img *image.RGBA, x0, y0, x1, y1, r int, c color.Color) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if insideRoundRect(x, y, 100000, r) || (x >= x0+r && x < x1-r) || (y >= y0+r && y < y1-r) {
				// Corner test relative to the rect itself.
				cx, cy := x, y
				if x < x0+r && y < y0+r {
					if (x-(x0+r))*(x-(x0+r))+(y-(y0+r))*(y-(y0+r)) > r*r {
						continue
					}
				}
				if x >= x1-r && y < y0+r {
					if (x-(x1-r-1))*(x-(x1-r-1))+(y-(y0+r))*(y-(y0+r)) > r*r {
						continue
					}
				}
				if x < x0+r && y >= y1-r {
					if (x-(x0+r))*(x-(x0+r))+(y-(y1-r-1))*(y-(y1-r-1)) > r*r {
						continue
					}
				}
				if x >= x1-r && y >= y1-r {
					if (x-(x1-r-1))*(x-(x1-r-1))+(y-(y1-r-1))*(y-(y1-r-1)) > r*r {
						continue
					}
				}
				_ = cx
				_ = cy
				img.Set(x, y, c)
			}
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, r int, c color.Color) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r && x >= 0 && y >= 0 && x < S && y < S {
				img.Set(x, y, c)
			}
		}
	}
}

func drawThickLine(img *image.RGBA, x0, y0, x1, y1, w int, c color.Color) {
	steps := 200
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		x := int(float64(x0) + float64(x1-x0)*t)
		y := int(float64(y0) + float64(y1-y0)*t)
		fillCircle(img, x, y, w/2, c)
	}
}
