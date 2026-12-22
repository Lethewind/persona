package driver

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// 1x1 PNG bytes.
const png1x1 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

func TestDecodeImageDataRawAndDataURL(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(png1x1)
	if err != nil {
		t.Fatal(err)
	}

	got, mime, err := decodeImageData(runtimesdk.SendImage{Mime: "image/png", Data: png1x1})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(raw) || mime != "image/png" {
		t.Fatalf("raw decode mismatch len=%d mime=%q", len(got), mime)
	}

	dataURL := "data:image/png;base64," + png1x1
	got, mime, err = decodeImageData(runtimesdk.SendImage{Data: dataURL})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(raw) || mime != "image/png" {
		t.Fatalf("data URL decode mismatch len=%d mime=%q", len(got), mime)
	}
}

func TestDecodeImageDataBadBase64(t *testing.T) {
	if _, _, err := decodeImageData(runtimesdk.SendImage{Data: "!!!not-base64!!!"}); err == nil {
		t.Fatal("expected error for invalid base64")
	}
}

func TestImageExt(t *testing.T) {
	cases := map[string]string{
		"image/png":                ".png",
		"image/jpeg":               ".jpg",
		"image/gif":                ".gif",
		"image/webp":               ".webp",
		"":                         ".png",
		"application/octet-stream": ".png",
	}
	for mime, want := range cases {
		if got := imageExt(mime, ""); got != want {
			t.Errorf("imageExt(%q) = %q want %q", mime, got, want)
		}
	}
	if got := imageExt("", "photo.JPG"); got != ".jpg" {
		t.Fatalf("name extension = %q want .jpg", got)
	}
}

func TestMaterializeImagesWritesPrivateFiles(t *testing.T) {
	d := &Driver{}
	t.Cleanup(func() {
		if d.imageDir != "" {
			_ = os.RemoveAll(d.imageDir)
		}
	})

	items, err := d.materializeImages([]runtimesdk.SendImage{
		{Mime: "image/png", Data: png1x1, Name: "a.png"},
		{Mime: "image/jpeg", Data: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("jpeg-bytes"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %d want 2", len(items))
	}
	for _, in := range items {
		if in.Type != "localImage" || in.Path == "" {
			t.Fatalf("bad image input %+v", in)
		}
		info, err := os.Stat(in.Path)
		if err != nil {
			t.Fatalf("materialized file missing: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("image perm = %o want 0600", info.Mode().Perm())
		}
	}
	// Directory is private.
	dirInfo, err := os.Stat(d.imageDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("image dir perm = %o want 0700", dirInfo.Mode().Perm())
	}
	// Paths live outside the scanned TRAE home (temp dir).
	if strings.Contains(items[0].Path, "trae-home") {
		t.Fatal("images must not be written inside the scanned home")
	}
}

func TestBuildTurnInputOrder(t *testing.T) {
	// Pure text.
	in := buildTurnInput("hello", nil)
	if len(in) != 1 || in[0].Type != "text" || in[0].Text != "hello" {
		t.Fatalf("text input = %+v", in)
	}
	// Pure image: no empty text block.
	img := appserver.LocalImageInput("/tmp/a.png")
	in = buildTurnInput("", []appserver.InputItem{img})
	if len(in) != 1 || in[0].Type != "localImage" || in[0].Path != "/tmp/a.png" {
		t.Fatalf("image-only input = %+v", in)
	}
	// Text + image preserves text first then the image block.
	in = buildTurnInput("look", []appserver.InputItem{img})
	if len(in) != 2 || in[0].Type != "text" || in[1].Type != "localImage" {
		t.Fatalf("text+image input = %+v", in)
	}
}

func TestMaterializeImagesAfterCloseDoesNotLeakDir(t *testing.T) {
	d, err := New(Config{Home: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	items, err := d.materializeImages([]runtimesdk.SendImage{
		{Mime: "image/png", Data: png1x1, Name: "late.png"},
	})
	if len(items) > 0 && items[0].Path != "" {
		dir := filepath.Dir(items[0].Path)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	if err == nil {
		t.Fatalf("materializeImages after Close succeeded and leaked temp image dir: %+v", items)
	}
}

func TestMaterializeImagesConcurrentWithCloseHasNoRaceAndNoLeak(t *testing.T) {
	for i := 0; i < 32; i++ {
		d, err := New(Config{Home: t.TempDir()})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		start := make(chan struct{})
		var (
			wg        sync.WaitGroup
			items     []appserver.InputItem
			matErr    error
			leakedDir string
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			items, matErr = d.materializeImages([]runtimesdk.SendImage{
				{Mime: "image/png", Data: png1x1, Name: "race.png"},
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = d.Close()
		}()
		close(start)
		wg.Wait()

		if matErr == nil && len(items) > 0 && items[0].Path != "" {
			dir := filepath.Dir(items[0].Path)
			if _, statErr := os.Stat(dir); statErr == nil {
				leakedDir = dir
			}
		}
		if leakedDir != "" {
			_ = os.RemoveAll(leakedDir)
			t.Fatalf("iteration %d: materializeImages left temp dir %q on disk after Close", i, leakedDir)
		}
	}
}
