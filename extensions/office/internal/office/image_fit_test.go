package office

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// minimalPNGHeader builds a valid PNG signature + IHDR chunk declaring w×h pixels.
// image.DecodeConfig only reads the IHDR chunk, so large dimensions require negligible memory.
func minimalPNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	var ihdr [17]byte
	copy(ihdr[0:4], "IHDR")
	binary.BigEndian.PutUint32(ihdr[4:8], w)
	binary.BigEndian.PutUint32(ihdr[8:12], h)
	ihdr[12] = 8 // bit depth
	ihdr[13] = 2 // truecolor
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr[:])
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr[:]))
	return buf.Bytes()
}

func TestFitOverflowAndExtremeAspectRatios(t *testing.T) {
	const docxMaxW, docxMaxH = int64(pageWidthEMU), int64(pageWidthEMU) * 4 / 3

	cases := []struct {
		name       string
		w, h       int
		maxW, maxH int64
		wantW      int64 // 0 means only check bounds
		wantH      int64
	}{
		{"small unscaled", 100, 50, docxMaxW, docxMaxH, 100 * emuPerPx, 50 * emuPerPx},
		{"docx 1600x900", 1600, 900, docxMaxW, docxMaxH, docxMaxW, 3223974},
		{"pptx 800x600 full", 800, 600, bodyW, bodyH, 5801784, bodyH},
		{"pptx 800x600 right", 800, 600, bodyW * 42 / 100, bodyH, 4416552, 3312414},
		{"200M square overflows cy*maxW", 200_000_000, 200_000_000, docxMaxW, docxMaxH, docxMaxW, docxMaxW},
		{"1B x 500M overflows cy*maxW", 1_000_000_000, 500_000_000, docxMaxW, docxMaxH, docxMaxW, docxMaxW / 2},
		{"MaxInt32 square", math.MaxInt32, math.MaxInt32, docxMaxW, docxMaxH, docxMaxW, docxMaxW},
		{"huge int overflows w*emuPerPx", math.MaxInt / 2, math.MaxInt / 2, docxMaxW, docxMaxH, docxMaxW, docxMaxW},
		{"extreme wide 100M x 1", 100_000_000, 1, docxMaxW, docxMaxH, docxMaxW, 1},
		{"extreme tall 1 x 100M", 1, 100_000_000, docxMaxW, docxMaxH, 1, docxMaxH},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cx, cy := fit(tc.w, tc.h, tc.maxW, tc.maxH)
			if cx <= 0 || cy <= 0 {
				t.Fatalf("fit(%d, %d, %d, %d) = (%d, %d), must be positive", tc.w, tc.h, tc.maxW, tc.maxH, cx, cy)
			}
			if cx > tc.maxW || cy > tc.maxH {
				t.Fatalf("fit(%d, %d, %d, %d) = (%d, %d), exceeds bounds", tc.w, tc.h, tc.maxW, tc.maxH, cx, cy)
			}
			if tc.wantW > 0 && (cx != tc.wantW || cy != tc.wantH) {
				t.Fatalf("fit(%d, %d, %d, %d) = (%d, %d), want (%d, %d)", tc.w, tc.h, tc.maxW, tc.maxH, cx, cy, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestDocxAndPptxLargeImageDimensionsEmitValidExtents(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "huge.png")
	if err := os.WriteFile(imgPath, minimalPNGHeader(200_000_000, 200_000_000), 0o644); err != nil {
		t.Fatal(err)
	}
	md := []byte("# Heading\n\n![Huge](huge.png)\n")

	t.Run("docx", func(t *testing.T) {
		data, err := Docx(md, dir, "Huge")
		if err != nil {
			t.Fatalf("Docx: %v", err)
		}
		var doc struct {
			Extents []struct {
				Cx int64 `xml:"cx,attr"`
				Cy int64 `xml:"cy,attr"`
			} `xml:"body>p>r>drawing>inline>extent"`
		}
		if err := xml.Unmarshal([]byte(parts(t, data)["word/document.xml"]), &doc); err != nil {
			t.Fatalf("unmarshal document.xml: %v", err)
		}
		if len(doc.Extents) != 1 {
			t.Fatalf("got %d extents, want 1", len(doc.Extents))
		}
		ext := doc.Extents[0]
		if ext.Cx <= 0 || ext.Cy <= 0 || ext.Cx > pageWidthEMU || ext.Cy > pageWidthEMU*4/3 {
			t.Fatalf("invalid docx extent: %+v", ext)
		}
	})

	t.Run("pptx", func(t *testing.T) {
		data, err := Pptx(md, dir, "Huge")
		if err != nil {
			t.Fatalf("Pptx: %v", err)
		}
		rects := slideRects(t, parts(t, data)["ppt/slides/slide1.xml"])
		pic, ok := rects["picture"]
		if !ok {
			t.Fatalf("missing picture rect in %+v", rects)
		}
		if pic.cx != bodyH || pic.cy != bodyH || pic.x < 0 || pic.y < 0 || pic.x+pic.cx > slideW || pic.y+pic.cy > slideH {
			t.Fatalf("invalid pptx picture rect: %+v, want square %dx%d", pic, bodyH, bodyH)
		}
	})
}
