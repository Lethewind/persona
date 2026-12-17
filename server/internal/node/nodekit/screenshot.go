package nodekit

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"

	"github.com/nwverse/persona/server/internal/proto"
)

// ScreenshotImage is the screenshot cua-driver wrote, as a JPEG when that is smaller (a window's transparent corners
// on white): a desktop's PNG runs to megabytes.
func ScreenshotImage(path string) *proto.Image {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	return screenshotFromBytes(data)
}

// screenshotFromBytes encodes raw screenshot bytes (PNG or JPEG) straight from memory without touching disk.
// It converts to JPEG (quality 85) whenever JPEG is smaller, skipping the expensive full-frame white-matte
// compositing when the source image is already opaque.
func screenshotFromBytes(data []byte) *proto.Image {
	if len(data) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return &proto.Image{Mime: http.DetectContentType(data), Data: base64.StdEncoding.EncodeToString(data)}
	}
	return encodeImage(img, data)
}

// encodeImage encodes img as JPEG (quality 85) when that is smaller than origBytes (or smaller than PNG when origBytes
// is nil), preserving transparent pixels over a white matte only when the image actually contains transparency.
func encodeImage(img image.Image, origBytes []byte) *proto.Image {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}

	encImg := opaqueForJPEG(img)
	var j bytes.Buffer
	jErr := jpeg.Encode(&j, encImg, &jpeg.Options{Quality: 85})

	if len(origBytes) > 0 {
		if jErr == nil && j.Len() < len(origBytes) {
			return &proto.Image{
				Mime:   "image/jpeg",
				Data:   base64.StdEncoding.EncodeToString(j.Bytes()),
				Width:  w,
				Height: h,
			}
		}
		// Keep the original bytes and their detected MIME type (e.g. a JPEG from the iPhone bridge or a tiny PNG).
		return &proto.Image{
			Mime:   http.DetectContentType(origBytes),
			Data:   base64.StdEncoding.EncodeToString(origBytes),
			Width:  w,
			Height: h,
		}
	}

	// No pre-encoded original bytes (for example, a cropped dirty ROI): pick the smaller of fast lossless PNG and JPEG.
	var p bytes.Buffer
	pErr := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&p, img)
	if jErr == nil && (pErr != nil || j.Len() < p.Len()) {
		return &proto.Image{
			Mime:   "image/jpeg",
			Data:   base64.StdEncoding.EncodeToString(j.Bytes()),
			Width:  w,
			Height: h,
		}
	}
	if pErr == nil {
		return &proto.Image{
			Mime:   "image/png",
			Data:   base64.StdEncoding.EncodeToString(p.Bytes()),
			Width:  w,
			Height: h,
		}
	}
	return nil
}

// encodeImageLossless encodes img as lossless PNG for high-fidelity regions (such as on-demand zoom_region crops).
func encodeImageLossless(img image.Image) *proto.Image {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	var p bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&p, img); err != nil {
		return nil
	}
	return &proto.Image{
		Mime:   "image/png",
		Data:   base64.StdEncoding.EncodeToString(p.Bytes()),
		Width:  w,
		Height: h,
	}
}

// opaqueForJPEG returns an opaque image ready for jpeg.Encode without allocating or compositing when img already has
// no transparent pixels. For an opaque *image.NRGBA, non-premultiplied and premultiplied RGBA bytes are identical, so
// we construct a zero-copy *image.RGBA view to hit jpeg.Encode's fast RGBA encoder path.
func opaqueForJPEG(img image.Image) image.Image {
	switch v := img.(type) {
	case *image.YCbCr, *image.Gray, *image.Gray16, *image.CMYK:
		return v
	case *image.RGBA:
		if v.Opaque() {
			return v
		}
	case *image.NRGBA:
		if v.Opaque() {
			return &image.RGBA{Pix: v.Pix, Stride: v.Stride, Rect: v.Rect}
		}
	default:
		if op, ok := img.(interface{ Opaque() bool }); ok && op.Opaque() {
			return img
		}
	}
	b := img.Bounds()
	flat := image.NewRGBA(b)
	draw.Draw(flat, b, &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(flat, b, img, b.Min, draw.Over)
	return flat
}

type subImager interface {
	SubImage(r image.Rectangle) image.Image
}

// cropImage extracts rectangle r from img using zero-copy SubImage when supported.
func cropImage(img image.Image, r image.Rectangle) image.Image {
	r = r.Intersect(img.Bounds())
	if r.Empty() {
		return nil
	}
	if si, ok := img.(subImager); ok {
		return si.SubImage(r)
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(dst, dst.Bounds(), img, r.Min, draw.Src)
	return dst
}
