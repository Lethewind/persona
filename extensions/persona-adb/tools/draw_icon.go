package main

// Generates a simple original icon for persona-adb: rounded-square dark
// background with a green robot/android-ish glyph and a terminal prompt.
import (
	"image"
	"image/color"
	"image/png"
	"os"
)

func main() {
	const S = 512
	img := image.NewRGBA(image.Rect(0, 0, S, S))
	bg := color.RGBA{R: 18, G: 24, B: 38, A: 255}
	green := color.RGBA{R: 74, G: 222, B: 128, A: 255}
	greenDark := color.RGBA{R: 34, G: 197, B: 94, A: 255}
	white := color.RGBA{R: 235, G: 245, B: 255, A: 255}

	// rounded square background
	radius := 110
	for y := 0; y < S; y++ {
		for x := 0; x < S; x++ {
			if insideRoundRect(x, y, S, radius) {
				img.Set(x, y, bg)
			}
		}
	}
	// android head: rounded rect centered upper area
	fillRoundRect(img, 156, 120, 400, 300, 46, green)
	// eyes
	fillCircle(img, 215, 196, 16, bg)
	fillCircle(img, 297, 196, 16, bg)
	// antennae
	drawThickLine(img, 200, 128, 178, 84, 14, green)
	drawThickLine(img, 356, 128, 378, 84, 14, green)
	fillCircle(img, 176, 80, 16, greenDark)
	fillCircle(img, 380, 80, 16, greenDark)
	// terminal window lower band
	fillRoundRect(img, 96, 330, 416, 452, 28, color.RGBA{R: 10, G: 14, B: 24, A: 235})
	// prompt chevron >
	drawThickLine(img, 132, 372, 158, 392, 12, white)
	drawThickLine(img, 158, 392, 132, 412, 12, white)
	// text bar
	fillRoundRect(img, 176, 380, 360, 404, 12, green)
	fillRoundRect(img, 132, 424, 300, 442, 9, color.RGBA{R: 120, G: 200, B: 150, A: 255})

	f, err := os.Create(os.Args[1])
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		panic(err)
	}
}

func insideRoundRect(x, y, s, r int) bool {
	if x < r && y < r {
		return (x-r)*(x-r)+(y-r)*(y-r) <= r*r
	}
	if x >= s-r && y < r {
		return (x-(s-r-1))*(x-(s-r-1))+(y-r)*(y-r) <= r*r
	}
	if x < r && y >= s-r {
		return (x-r)*(x-r)+(y-(s-r-1))*(y-(s-r-1)) <= r*r
	}
	if x >= s-r && y >= s-r {
		return (x-(s-r-1))*(x-(s-r-1))+(y-(s-r-1))*(y-(s-r-1)) <= r*r
	}
	return true
}

func fillRoundRect(img *image.RGBA, x0, y0, x1, y1, r int, c color.Color) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			cx, cy := x, y
			if x < x0+r && y < y0+r {
				cx, cy = x0+r, y0+r
			} else if x >= x1-r && y < y0+r {
				cx, cy = x1-r-1, y0+r
			} else if x < x0+r && y >= y1-r {
				cx, cy = x0+r, y1-r-1
			} else if x >= x1-r && y >= y1-r {
				cx, cy = x1-r-1, y1-r-1
			}
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r {
				img.Set(x, y, c)
			}
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, r int, c color.Color) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r {
				img.Set(x, y, c)
			}
		}
	}
}

func drawThickLine(img *image.RGBA, x0, y0, x1, y1, w int, c color.Color) {
	steps := 200
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		x := int(float64(x0) + t*float64(x1-x0))
		y := int(float64(y0) + t*float64(y1-y0))
		fillCircle(img, x, y, w/2, c)
	}
}
