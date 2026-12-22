package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// A camera's page shows its current picture, only for a camera that is there, online and not hidden.
func TestCameraPageShowsItsPicture(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 64, 36)), nil); err != nil {
		t.Fatal(err)
	}
	f := newFakeHA(t)
	asked := 0
	f.more = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/api/camera_proxy/") {
			return false
		}
		asked++
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(frame.Bytes())
		return true
	}
	f.state["camera.porch"] = State{EntityID: "camera.porch", State: "idle", Attributes: map[string]any{"friendly_name": "Porch"}}
	f.state["camera.off"] = State{EntityID: "camera.off", State: "unavailable", Attributes: map[string]any{"friendly_name": "Off"}}
	f.state["camera.away"] = State{EntityID: "camera.away", State: "idle", Attributes: map[string]any{"friendly_name": "Away"}}
	f.areas = `[["living","Living",["camera.porch","camera.off"]],["away","Away",["camera.away"]]]`
	a := newTestApp(t, f, Config{HiddenAreas: []string{"Away"}})

	page := func(e string, version int) *wire.Component {
		t.Helper()
		v, err := a.render(context.Background(), reqV(version, pageState{Entity: e}, "", nil))
		if err != nil {
			t.Fatal(err)
		}
		for _, sec := range v.Sections {
			for _, c := range sec.Items {
				if c.Type == wire.ComponentImage {
					return &c
				}
			}
		}
		return nil
	}
	c := page("camera.porch", 6)
	if c == nil || c.Src == nil || !strings.HasSuffix(c.Src.Ref, ":camera.porch") {
		t.Fatalf("camera page's picture = %+v", c)
	}
	if page("camera.off", 6) != nil || page("light.living", 6) != nil || page("camera.porch", 5) != nil {
		t.Error("a picture for an offline camera, a light or an app without images")
	}
	read := func(ref string) (*wire.UIImage, error) {
		return a.image(context.Background(), &ext.ImageRequest{UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: ref}})
	}
	img, err := read(c.Src.Ref)
	if err != nil || img.Data != base64.StdEncoding.EncodeToString(frame.Bytes()) {
		t.Fatalf("picture = %+v, %v", img, err)
	}
	asked = 0
	for _, e := range []string{"camera.away", "camera.off", "camera.none", "light.living", "camera.porch/../../states", ""} {
		if _, err := read(fmt.Sprintf("%s1:%s", cameraRefPrefix, e)); err == nil {
			t.Errorf("%q answered a picture", e)
		}
	}
	if asked != 0 {
		t.Errorf("asked Home Assistant for %d pictures it should not have", asked)
	}
}

// A camera image whose dimensions are <= snapshotSide (1600 px) but whose encoded size exceeds wire.ImageBytesMost
// (4 MB) is re-encoded as JPEG so the hub's wire.CheckImage accepts it.
func TestCameraImageReencodesOversizedPNG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1500, 1200))
	for y := range 1200 {
		for x := range 1500 {
			src.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x ^ y), A: 255})
		}
	}
	var rawPNG bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&rawPNG, src); err != nil {
		t.Fatal(err)
	}
	if rawPNG.Len() <= wire.ImageBytesMost || rawPNG.Len() > snapshotMax {
		t.Fatalf("fixture PNG size = %d, want (%d, %d]", rawPNG.Len(), wire.ImageBytesMost, snapshotMax)
	}

	f := newFakeHA(t)
	f.more = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/api/camera_proxy/") {
			return false
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(rawPNG.Bytes())
		return true
	}
	f.state["camera.porch"] = State{EntityID: "camera.porch", State: "idle", Attributes: map[string]any{"friendly_name": "Porch"}}
	f.areas = `[["living","Living",["camera.porch"]]]`
	a := newTestApp(t, f, Config{})

	img, err := a.image(context.Background(), &ext.ImageRequest{
		UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: cameraRefPrefix + "1:camera.porch"},
	})
	if err != nil {
		t.Fatalf("camera image failed: %v", err)
	}
	checked, err := wire.CheckImage(img)
	if err != nil {
		t.Fatalf("wire.CheckImage rejected camera image: %v", err)
	}
	if checked.Mime != "image/jpeg" {
		t.Errorf("mime = %q, want image/jpeg", checked.Mime)
	}
	if len(checked.Data) > wire.ImageBytesMost {
		t.Errorf("decoded bytes = %d > %d", len(checked.Data), wire.ImageBytesMost)
	}
}

// An undecodable image over wire.ImageBytesMost or an unsupported image type returns a clear error instead of a
// payload the hub would refuse.
func TestCameraImageRejectsUnresizableOrUnsupported(t *testing.T) {
	// Synthesize an undecodable image/webp payload over 4 MB (still under snapshotMax).
	bigWebP := make([]byte, wire.ImageBytesMost+1024)
	copy(bigWebP[0:4], "RIFF")
	copy(bigWebP[8:12], "WEBP")

	// Minimal BMP header (http.DetectContentType -> image/bmp, rejected by wire.ImageTypes).
	smallBMP := append([]byte{'B', 'M'}, make([]byte, 64)...)

	for _, tc := range []struct {
		name     string
		mime     string
		body     []byte
		wantCode string
	}{
		{name: "undecodable over 4MB", mime: "image/webp", body: bigWebP, wantCode: "too_large"},
		{name: "unsupported bmp", mime: "image/bmp", body: smallBMP, wantCode: "invalid_image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHA(t)
			f.more = func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasPrefix(r.URL.Path, "/api/camera_proxy/") {
					return false
				}
				w.Header().Set("Content-Type", tc.mime)
				_, _ = w.Write(tc.body)
				return true
			}
			f.state["camera.porch"] = State{EntityID: "camera.porch", State: "idle", Attributes: map[string]any{"friendly_name": "Porch"}}
			f.areas = `[["living","Living",["camera.porch"]]]`
			a := newTestApp(t, f, Config{})

			_, err := a.image(context.Background(), &ext.ImageRequest{
				UIImageParams: wire.UIImageParams{Contribution: pageUI, Ref: cameraRefPrefix + "1:camera.porch"},
			})
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != tc.wantCode {
				t.Fatalf("err = %v, want *ext.Error{Code: %q}", err, tc.wantCode)
			}
		})
	}
}
