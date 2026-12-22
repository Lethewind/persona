package store

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/importer"
)

// These integration tests use only generated geometric PNGs (no external
// assets) and t.TempDir. They exercise the whole-zip ImportZip pipeline
// against the real rig/importer packages.

func writeGeoPNG(t *testing.T, path string, w, h int, c color.NRGBA) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// referenceParts writes the known-valid 512x512 simple layout and returns
// (base path, sprites dir, rects path).
func referenceParts(t *testing.T, dir string) (string, string, string) {
	t.Helper()
	base := filepath.Join(dir, "base.png")
	writeGeoPNG(t, base, 512, 512, color.NRGBA{R: 236, G: 240, B: 245, A: 255})
	sprites := filepath.Join(dir, "sprites")
	for _, st := range []string{"open", "half", "closed"} {
		writeGeoPNG(t, filepath.Join(sprites, "eyes_"+st+".png"), 320, 92, color.NRGBA{R: 20, G: 20, B: 20, A: 255})
	}
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		writeGeoPNG(t, filepath.Join(sprites, "mouth_"+sh+".png"), 64, 48, color.NRGBA{R: 120, G: 30, B: 30, A: 255})
	}
	rects := filepath.Join(dir, "rects.json")
	doc := `{"eyes":[88,156,320,92],"mouth":[221,286,64,48]}`
	if err := os.WriteFile(rects, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return base, sprites, rects
}

func zipTree(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := w.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = f.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImportPartsZipBuildsAndActivates(t *testing.T) {
	dir := t.TempDir()
	referenceParts(t, dir)
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	data := zipTree(t, dir)
	res := s.ImportZip(data, "ref-parts.zip", "new_version", "", true)
	if res["ok"] != true {
		t.Fatalf("parts import failed: %v", res["errors"])
	}
	if res["pack"] != "ref-parts" || res["version"] != 1 || res["activated"] != true {
		t.Fatalf("result = %v", res)
	}
	if removed, ok := res["removed"].([]int); !ok || removed == nil {
		t.Fatalf("removed should be a non-nil []int, got %#v", res["removed"])
	}
	// Warnings are stored in meta.json and come back via Pack report.
	pk, err := s.Pack("ref-parts", 1)
	if err != nil {
		t.Fatal(err)
	}
	report := pk["report"].(map[string]any)
	if warns := asList(report["warnings"]); len(warns) == 0 {
		t.Fatal("expected persisted import warnings in Pack report")
	}
	metaOnDisk, err := os.ReadFile(filepath.Join(s.vdir("ref-parts", 1), "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(metaOnDisk, []byte(`"warnings"`)) {
		t.Fatal("meta.json missing warnings")
	}
	sum := res["summary"].(map[string]any)
	if sum["kind"] != "parts" || sum["id_from"] != "name" {
		t.Fatalf("summary kind/id_from = %v/%v", sum["kind"], sum["id_from"])
	}
	d, meta, err := s.Active()
	if err != nil || d == "" {
		t.Fatalf("Active dir=%q meta=%v err=%v", d, meta, err)
	}
	if meta["pack"] != "ref-parts" || meta["source"] != "upload" {
		t.Fatalf("active meta=%v", meta)
	}
	// The committed version must contain the metadata and a loadable pack.
	if _, err := os.Stat(filepath.Join(d, "pack.json")); err != nil {
		t.Fatalf("committed pack.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "meta.json")); err != nil {
		t.Fatalf("committed meta.json missing: %v", err)
	}
}

func TestImportReadyPackZipCopiesAndVerifies(t *testing.T) {
	src := t.TempDir()
	base, sprites, _ := referenceParts(t, src)
	// importer.Build reads the normalized form; the store's parts path
	// performs this conversion from the short [x,y,w,h] form.
	normRects := filepath.Join(src, "rects.normalized.json")
	normDoc := `{"eyes":{"rect":[88,156,320,92]},"mouth":{"rect":[221,286,64,48]}}`
	if err := os.WriteFile(normRects, []byte(normDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	built := filepath.Join(src, "built")
	p, err := importer.Build(importer.Options{
		Base: base, Sprites: sprites, Rects: normRects, Out: built, ID: "ready-pack", Label: "Ready",
	})
	if err != nil {
		t.Fatalf("importer.Build: %v", err)
	}
	if p.ID != "ready-pack" {
		t.Fatalf("built id=%q", p.ID)
	}
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip(zipTree(t, built), "ready.zip", "new_pack", "", false)
	if res["ok"] != true {
		t.Fatalf("ready import failed: %v", res["errors"])
	}
	if res["pack"] != "ready-pack" {
		t.Fatalf("pack=%v", res["pack"])
	}
	// A second new_pack import of the same id gets a unique -2 id.
	res2 := s.ImportZip(zipTree(t, built), "ready.zip", "new_pack", "", false)
	if res2["ok"] != true {
		t.Fatalf("second ready import: %v", res2["errors"])
	}
	if res2["pack"] != "ready-pack-2" {
		t.Fatalf("unique id = %v, want ready-pack-2", res2["pack"])
	}
}
