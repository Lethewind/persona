package rig

import (
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Synthetic-pack test helpers. Every fixture is generated from scratch inside
// t.TempDir; no external pack or art is read.

func pkTestPNG(t *testing.T, path string, w, h int, px func(x, y int) color.NRGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, px(x, y))
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func pkTestSolidPNG(t *testing.T, path string, w, h int, c color.NRGBA) {
	t.Helper()
	pkTestPNG(t, path, w, h, func(int, int) color.NRGBA { return c })
}

type pkTestBuilder struct {
	t   *testing.T
	dir string
	doc Doc
}

func pkTestNew(t *testing.T) *pkTestBuilder {
	t.Helper()
	dir := t.TempDir()
	b := &pkTestBuilder{t: t, dir: dir}
	b.doc = Doc{
		"format":  pkFormat,
		"version": float64(pkVersion),
		"id":      "pk-test",
		"label":   "PK Test",
		"size":    []int{512, 512},
		"variants": []any{
			Doc{"id": "base", "label": "Base", "base": "base.png"},
		},
		"parts": Doc{
			"eyes": Doc{
				"rect": []int{88, 156, 320, 92},
				"states": Doc{
					"open":   "eyes/open.png",
					"half":   "eyes/half.png",
					"closed": "eyes/closed.png",
				},
			},
			"mouth": Doc{
				"rect": []int{221, 286, 64, 48},
				"shapes": Doc{
					"X": "mouth/X.png", "A": "mouth/A.png", "I": "mouth/I.png",
					"U": "mouth/U.png", "E": "mouth/E.png", "O": "mouth/O.png",
				},
			},
		},
		"rig": Doc{
			"regions": Doc{
				"head": Doc{"ellipse": []float64{253, 230, 175, 165}},
			},
		},
	}
	b.writeImages()
	b.save()
	return b
}

func (b *pkTestBuilder) writeImages() {
	c := color.NRGBA{R: 200, G: 120, B: 60, A: 255}
	pkTestSolidPNG(b.t, filepath.Join(b.dir, "base.png"), 512, 512, c)
	for _, s := range []string{"open", "half", "closed"} {
		pkTestSolidPNG(b.t, filepath.Join(b.dir, "eyes", s+".png"), 320, 92, c)
	}
	for _, s := range []string{"X", "A", "I", "U", "E", "O"} {
		pkTestSolidPNG(b.t, filepath.Join(b.dir, "mouth", s+".png"), 64, 48, c)
	}
}

func (b *pkTestBuilder) save() {
	b.t.Helper()
	data, err := json.MarshalIndent(b.doc, "", "  ")
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "pack.json"), data, 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b *pkTestBuilder) load() *Pack {
	b.t.Helper()
	p, err := Load(b.dir)
	if err != nil {
		b.t.Fatalf("Load: %v", err)
	}
	return p
}

func pkTestFatalErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

func pkTestFloat(t *testing.T, d Doc, path ...string) float64 {
	t.Helper()
	var cur any = d
	for _, k := range path {
		m, ok := cur.(Doc)
		if !ok {
			t.Fatalf("not a doc at %v", path)
		}
		cur = m[k]
	}
	f, ok := cur.(float64)
	if !ok {
		t.Fatalf("expected float64 at %v, got %T", path, cur)
	}
	return f
}

func TestPkLoadMinimalDefaults(t *testing.T) {
	b := pkTestNew(t)
	p := b.load()

	if p.ID != "pk-test" || p.Label != "PK Test" || p.W != 512 || p.H != 512 {
		t.Fatalf("bad identity/size: %+v", p)
	}
	if p.Poster != [4]int{0, 0, 512, 512} {
		t.Fatalf("default poster = %v", p.Poster)
	}
	if len(p.Images) != 10 {
		t.Fatalf("images = %d, want 10", len(p.Images))
	}
	if img := p.Images["eyes/open.png"]; img == nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 92 {
		t.Fatalf("open sprite not decoded at 320x92: %+v", img)
	}

	rig := pkDoc(p.Spec["rig"])
	if got := pkTestFloat(t, rig, "pin_margin"); got != 16 {
		t.Fatalf("pin_margin = %v", got)
	}
	if got := pkTestFloat(t, rig, "motion_scale"); got != 1 {
		t.Fatalf("motion_scale = %v", got)
	}
	if got := pkTestFloat(t, rig, "head", "turn_px"); got != 3 {
		t.Fatalf("turn_px = %v", got)
	}
	if got := pkTestFloat(t, rig, "head", "face_turn_px"); got != 7 {
		t.Fatalf("face_turn_px = %v", got)
	}
	if got := pkTestFloat(t, rig, "breath", "amp_px"); got != 1.6 {
		t.Fatalf("amp_px = %v", got)
	}
	if got := pkTestFloat(t, rig, "breath", "ground"); got != 512 {
		t.Fatalf("ground = %v", got)
	}
	edges := rig["pin_edges"].([]any)
	if len(edges) != 4 || edges[0] != true || edges[3] != true {
		t.Fatalf("pin_edges = %v", edges)
	}
	regions := pkDoc(rig["regions"])
	head := pkDoc(regions["head"])
	if got := head["feather"].(float64); got != 41.25 {
		t.Fatalf("default head feather = %v", got)
	}
	face := regions["face"].(Doc)
	fe := face["ellipse"].([]any)
	if fe[0] != float64(253) || fe[1] != 239.9 || fe[2] != 120.75 || fe[3] != float64(99) {
		t.Fatalf("derived face ellipse = %v", fe)
	}
	if face["feather"] != 32.18 {
		t.Fatalf("derived face feather = %v", face["feather"])
	}
	body := regions["body"].(Doc)
	br := body["rect"].([]any)
	if br[1] != 380.15 || br[3] != 131.85000000000002 {
		t.Fatalf("derived body rect = %v", br)
	}
	if body["feather"] != 54.86 {
		t.Fatalf("derived body feather = %v", body["feather"])
	}
	neck := rig["neck"].([]any)
	if neck[0] != 253.0 || neck[1] != 395.0 {
		t.Fatalf("derived neck = %v", neck)
	}
	// The checksum must be the SHA-256 of the sorted sha256sum listing.
	hashes := map[string]string{"pack.json": pkSHA256Hex(mustReadFile(t, filepath.Join(b.dir, "pack.json")))}
	for rel, img := range p.Images {
		_ = img
		hashes[rel] = pkSHA256Hex(mustReadFile(t, filepath.Join(b.dir, filepath.FromSlash(rel))))
	}
	want := pkSHA256Hex([]byte(pkSha256Listing(hashes)))
	if p.SHA256 != want {
		t.Fatalf("sha256 = %s, want %s", p.SHA256, want)
	}
	if p.VariantIndex("base") != 0 || p.VariantIndex("missing") != -1 {
		t.Fatalf("VariantIndex wrong")
	}
	if vs := p.Variants(); len(vs) != 1 || vs[0]["id"] != "base" {
		t.Fatalf("Variants = %v", vs)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPkLoadMissingAndBadDir(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope")); err == nil ||
		!strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("missing dir error = %v", err)
	}
	empty := t.TempDir()
	if _, err := Load(empty); err == nil || !strings.Contains(err.Error(), "no pack.json") {
		t.Fatalf("empty dir error = %v", err)
	}
}

func TestPkValidationTable(t *testing.T) {
	cases := []struct {
		name string
		mut  func(d Doc)
		want string
	}{
		{"format", func(d Doc) { d["format"] = "other" }, `format: expected "rig2d-pack"`},
		{"version", func(d Doc) { d["version"] = 2 }, "version: expected 1"},
		{"version bool", func(d Doc) { d["version"] = true }, "version: expected 1"},
		{"id pattern", func(d Doc) { d["id"] = "-x" }, "id: expected an id matching"},
		{"size", func(d Doc) { d["size"] = []int{512} }, "size: expected [W, H]"},
		{"size range", func(d Doc) { d["size"] = []int{63, 512} }, "size[0] (W): expected an integer in [64, 4096]"},
		{"size float", func(d Doc) { d["size"] = json.RawMessage(`[512.0, 512]`) }, "size[0] (W): expected an integer"},
		{"unknown key", func(d Doc) { d["typo"] = 1 }, "only the keys"},
		{"missing parts", func(d Doc) { delete(d, "parts") }, "missing required key 'parts'"},
		{"eyes empty", func(d Doc) {
			pkDoc(d["parts"])["eyes"] = []any{}
		}, "parts.eyes: expected an eye part object"},
		{"rect out", func(d Doc) {
			pkDoc(pkDoc(d["parts"])["eyes"])["rect"] = []int{88, 156, 999, 92}
		}, "inside the 512x512 canvas"},
		{"missing eye state", func(d Doc) {
			delete(pkDoc(pkDoc(pkDoc(d["parts"])["eyes"])["states"]), "open")
		}, "missing required open"},
		{"bad path", func(d Doc) {
			pkDoc(pkDoc(pkDoc(d["parts"])["mouth"])["shapes"])["X"] = "../x.png"
		}, "a relative path to a .png file"},
		{"absolute path", func(d Doc) {
			pkDoc(pkDoc(pkDoc(d["parts"])["mouth"])["shapes"])["X"] = "/x.png"
		}, "a relative path to a .png file"},
		{"missing mouth shape", func(d Doc) {
			delete(pkDoc(pkDoc(pkDoc(d["parts"])["mouth"])["shapes"]), "O")
		}, "missing required O"},
		{"dup variant", func(d Doc) {
			d["variants"] = []any{
				Doc{"id": "a", "base": "base.png"}, Doc{"id": "a", "base": "base.png"},
			}
		}, "variants[1].id: expected a unique variant id"},
		{"bad variant id", func(d Doc) {
			pkDoc(d["variants"].([]any)[0])["id"] = "Bad"
		}, "variants[0].id: expected a variant id matching"},
		{"no head region", func(d Doc) {
			delete(pkDoc(pkDoc(d["rig"])["regions"]), "head")
		}, "rig.regions: missing required key 'head'"},
		{"two shapes", func(d Doc) {
			pkDoc(pkDoc(d["rig"])["regions"])["head"] = Doc{
				"ellipse": []float64{1, 2, 3, 4}, "rect": []float64{0, 0, 10, 10},
			}
		}, `exactly one of "ellipse", "rect", "mask"`},
		{"bad ellipse", func(d Doc) {
			pkDoc(pkDoc(d["rig"])["regions"])["head"] = Doc{"ellipse": []float64{1, 2, -3, 4}}
		}, "rx, ry > 0"},
		{"mask feather", func(d Doc) {
			pkDoc(pkDoc(d["rig"])["regions"])["head"] = Doc{"mask": "m.png", "feather": 3}
		}, "no feather with a mask"},
		{"neck out", func(d Doc) { pkDoc(d["rig"])["neck"] = []float64{512, 10} }, "a point inside the 512x512 canvas"},
		{"pin margin", func(d Doc) { pkDoc(d["rig"])["pin_margin"] = 300 }, "rig.pin_margin"},
		{"pin edges", func(d Doc) { pkDoc(d["rig"])["pin_edges"] = []any{true, false} }, "rig.pin_edges"},
		{"turn range", func(d Doc) { pkDoc(d["rig"])["head"] = Doc{"turn_px": 999} }, "rig.head.turn_px"},
		{"bad deformer radius", func(d Doc) {
			pkDoc(d["rig"])["deformers"] = Doc{"d": []any{Doc{"at": []float64{1, 2}, "radius": 0.1, "move": []float64{3, 4}}}}
		}, "rig.deformers.d[0].radius"},
		{"poster small", func(d Doc) { d["poster"] = Doc{"crop": []int{0, 0, 15, 15}} }, "poster.crop"},
		{"bad expression eye", func(d Doc) {
			d["expressions"] = Doc{"s": Doc{"eyes": "nope"}}
		}, "expressions.s.eyes: expected an eye state"},
		{"bad expression weight", func(d Doc) {
			d["expressions"] = Doc{"s": Doc{"deform": Doc{"nope": 1.0}}}
		}, "a name defined in the pack (none)"},
		{"bad gaze", func(d Doc) {
			d["expressions"] = Doc{"s": Doc{"gaze": []float64{2, 0}}}
		}, "expressions.s.gaze"},
		{"idle range", func(d Doc) { d["idle"] = Doc{"blink_every_s": []float64{5, 2}} }, "idle.blink_every_s"},
		{"listen not object", func(d Doc) { d["listen"] = "quiet" }, `listen: expected an object, got "quiet"`},
		{"listen unknown key", func(d Doc) { d["listen"] = Doc{"intensity": 0.5} }, "listen: expected only the keys"},
		{"listen temperament", func(d Doc) { d["listen"] = Doc{"temperament": "shy"} }, `listen.temperament: expected "quiet" or "lively", got "shy"`},
		{"listen temperament type", func(d Doc) { d["listen"] = Doc{"temperament": 1} }, "listen.temperament: expected"},
		{"listen react high", func(d Doc) { d["listen"] = Doc{"react": 1.5} }, "listen.react: expected a number in [0, 1]"},
		{"listen react negative", func(d Doc) { d["listen"] = Doc{"react": -0.1} }, "listen.react: expected a number in [0, 1]"},
		{"listen react type", func(d Doc) { d["listen"] = Doc{"react": "often"} }, "listen.react: expected a number"},
		{"listen cap low", func(d Doc) { d["listen"] = Doc{"intensity_max": 0.05} }, "listen.intensity_max: expected a number in [0.1, 1]"},
		{"listen cap high", func(d Doc) { d["listen"] = Doc{"intensity_max": 1.2} }, "listen.intensity_max: expected a number in [0.1, 1]"},
		{"listen cap bool", func(d Doc) { d["listen"] = Doc{"intensity_max": true} }, "listen.intensity_max: expected a number"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := pkTestNew(t)
			tc.mut(b.doc)
			b.save()
			_, err := Load(b.dir)
			pkTestFatalErr(t, err, tc.want)
		})
	}
}

func TestPkImageSizeAndMissing(t *testing.T) {
	t.Run("wrong exact size", func(t *testing.T) {
		b := pkTestNew(t)
		pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", "open.png"), 10, 10, color.NRGBA{A: 255})
		_, err := Load(b.dir)
		pkTestFatalErr(t, err, "eyes/open.png (parts.eyes[0].states.open): image is 10x10, expected 320x92")
	})
	t.Run("missing file", func(t *testing.T) {
		b := pkTestNew(t)
		if err := os.Remove(filepath.Join(b.dir, "mouth", "A.png")); err != nil {
			t.Fatal(err)
		}
		_, err := Load(b.dir)
		pkTestFatalErr(t, err, "mouth/A.png (parts.mouth.shapes.A): cannot read")
	})
	t.Run("not png signature", func(t *testing.T) {
		b := pkTestNew(t)
		if err := os.WriteFile(filepath.Join(b.dir, "base.png"), []byte("not a png"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(b.dir)
		pkTestFatalErr(t, err, "base.png (variants[0].base): not a PNG file")
	})
}

func TestPkIrisAtMostAndCenters(t *testing.T) {
	b := pkTestNew(t)
	eye := pkDoc(pkDoc(b.doc["parts"])["eyes"])
	eye["iris"] = Doc{
		"image":   "eyes/iris.png",
		"centers": []any{[]float64{250, 200}},
		"range":   []float64{10, 5},
	}
	pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", "iris.png"), 40, 40, color.NRGBA{R: 1, A: 255})
	b.save()
	p := b.load()
	iris := pkDoc(pkDoc(p.Spec["parts"])["eyes"].([]any)[0])["iris"].(Doc)
	if iris["image"] != "eyes/iris.png" {
		t.Fatalf("iris not normalized: %v", iris)
	}

	// An iris larger than the rect is rejected.
	b2 := pkTestNew(t)
	pkDoc(pkDoc(b2.doc["parts"])["eyes"])["iris"] = Doc{
		"image": "eyes/iris.png", "centers": []any{[]float64{250, 200}}, "range": []float64{1, 1},
	}
	pkTestSolidPNG(t, filepath.Join(b2.dir, "eyes", "iris.png"), 400, 100, color.NRGBA{A: 255})
	b2.save()
	_, err := Load(b2.dir)
	pkTestFatalErr(t, err, "eyes/iris.png (parts.eyes[0].iris.image): image is 400x100, expected at most 320x92")

	// A centre outside the rect is rejected.
	b3 := pkTestNew(t)
	pkDoc(pkDoc(b3.doc["parts"])["eyes"])["iris"] = Doc{
		"image": "eyes/iris.png", "centers": []any{[]float64{10, 10}}, "range": []float64{1, 1},
	}
	pkTestSolidPNG(t, filepath.Join(b3.dir, "eyes", "iris.png"), 10, 10, color.NRGBA{A: 255})
	b3.save()
	_, err = Load(b3.dir)
	pkTestFatalErr(t, err, "a point inside the eye rect [88, 156, 320, 92]")
}

func TestPkVariantPartsMergeAndCopy(t *testing.T) {
	b := pkTestNew(t)
	parts := pkDoc(b.doc["parts"])
	parts["brows"] = Doc{
		"rect":   []int{100, 120, 300, 40},
		"states": Doc{"neutral": "brows/neutral.png", "up": "brows/up.png"},
	}
	parts["overlays"] = Doc{"blush": Doc{"rect": []int{120, 250, 272, 40}, "image": "overlays/blush.png"}}
	pkTestSolidPNG(t, filepath.Join(b.dir, "brows", "neutral.png"), 300, 40, color.NRGBA{A: 255})
	pkTestSolidPNG(t, filepath.Join(b.dir, "brows", "up.png"), 300, 40, color.NRGBA{A: 255})
	pkTestSolidPNG(t, filepath.Join(b.dir, "overlays", "blush.png"), 272, 40, color.NRGBA{A: 255})

	b.doc["variants"] = []any{
		Doc{"id": "base", "base": "base.png"},
		Doc{"id": "night", "base": "base.png", "background": []int{30, 34, 48}, "parts": Doc{
			"eyes": []any{Doc{
				"states": Doc{"open": "eyes/half.png"},
				"iris":   Doc{"image": "eyes/iris.png", "clip": Doc{"open": "eyes/half.png"}},
			}},
			"mouth":    Doc{"shapes": Doc{"X": "mouth/A.png"}},
			"brows":    Doc{"states": Doc{"up": "brows/neutral.png"}},
			"overlays": Doc{"blush": Doc{"image": "overlays/blush.png"}},
		}},
	}
	// iris base so the override is legal
	pkDoc(pkDoc(parts["eyes"]))["iris"] = Doc{
		"image": "eyes/iris.png", "centers": []any{[]float64{250, 200}}, "range": []float64{10, 5},
		"clip": Doc{"open": "eyes/open.png"},
	}
	pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", "iris.png"), 20, 20, color.NRGBA{A: 255})
	b.save()
	p := b.load()

	night := p.VariantParts(1)
	eyes := night["eyes"].([]any)
	eye := eyes[0].(Doc)
	if eye["states"].(Doc)["open"] != "eyes/half.png" {
		t.Fatalf("eye state override not applied: %v", eye["states"])
	}
	iris := eye["iris"].(Doc)
	if iris["image"] != "eyes/iris.png" {
		t.Fatalf("iris image should stay the base when not overridden: %v", iris)
	}
	if iris["clip"].(Doc)["open"] != "eyes/half.png" {
		t.Fatalf("iris clip merge failed: %v", iris["clip"])
	}
	if night["mouth"].(Doc)["shapes"].(Doc)["X"] != "mouth/A.png" {
		t.Fatalf("mouth override failed")
	}
	if night["brows"].(Doc)["states"].(Doc)["up"] != "brows/neutral.png" {
		t.Fatalf("brows override failed")
	}
	if night["overlays"].(Doc)["blush"].(Doc)["image"] != "overlays/blush.png" {
		t.Fatalf("overlay override failed")
	}
	// Index 0 is the untouched base parts.
	base := p.VariantParts(0)
	if base["eyes"].([]any)[0].(Doc)["states"].(Doc)["open"] != "eyes/open.png" {
		t.Fatalf("base parts changed")
	}
	// Mutating a returned copy must not touch the pack or later copies.
	eye["states"].(Doc)["open"] = "MUTATED"
	again := p.VariantParts(1)
	if again["eyes"].([]any)[0].(Doc)["states"].(Doc)["open"] != "eyes/half.png" {
		t.Fatalf("VariantParts did not return a fresh deep copy")
	}
	if p.VariantParts(99) != nil {
		t.Fatalf("out-of-range VariantParts should be nil")
	}
}

func TestPkVariantOverrideByName(t *testing.T) {
	b := pkTestNew(t)
	eyes := pkDoc(b.doc["parts"])["eyes"].(Doc)
	eyes2 := Doc{
		"name":   "eyes2",
		"rect":   []int{200, 156, 120, 92},
		"states": eyes["states"],
	}
	b.doc["parts"].(Doc)["eyes"] = []any{eyes, eyes2}
	pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", "open2.png"), 120, 92, color.NRGBA{A: 255})
	// eyes2 reuses the same state paths in the doc above, but its own sprites
	// must match its rect: point its states at the 120-wide files.
	for _, s := range []string{"open", "half", "closed"} {
		pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", s+"2.png"), 120, 92, color.NRGBA{A: 255})
	}
	eyes2["states"] = Doc{"open": "eyes/open2.png", "half": "eyes/half2.png", "closed": "eyes/closed2.png"}
	b.doc["variants"] = []any{
		Doc{"id": "base", "base": "base.png"},
		Doc{"id": "v", "base": "base.png", "parts": Doc{
			"eyes": []any{Doc{"name": "eyes2", "states": Doc{"open": "eyes/half2.png"}}},
		}},
	}
	b.save()
	p := b.load()
	parts := p.VariantParts(1)
	es := parts["eyes"].([]any)
	if es[0].(Doc)["states"].(Doc)["open"] != "eyes/open.png" {
		t.Fatalf("eye0 should be untouched: %v", es[0].(Doc)["states"])
	}
	if es[1].(Doc)["states"].(Doc)["open"] != "eyes/half2.png" {
		t.Fatalf("named eye2 override wrong: %v", es[1].(Doc)["states"])
	}
}

func TestPkChecksums(t *testing.T) {
	b := pkTestNew(t)
	// Build a correct SHA256SUMS from every file Load references plus pack.json.
	hashes := map[string]string{}
	_ = filepath.Walk(b.dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(b.dir, path)
		rel = filepath.ToSlash(rel)
		if rel == pkSumsFile {
			return nil
		}
		hashes[rel] = pkSHA256Hex(mustReadFile(t, path))
		return nil
	})
	if err := os.WriteFile(filepath.Join(b.dir, pkSumsFile), []byte(pkSha256Listing(hashes)), 0o644); err != nil {
		t.Fatal(err)
	}
	p := b.load()
	want := pkSHA256Hex([]byte(pkSha256Listing(hashes)))
	if p.SHA256 != want {
		t.Fatalf("sha mismatch %s vs %s", p.SHA256, want)
	}

	// Tamper an image after the sums were written.
	t.Run("tampered image", func(t *testing.T) {
		b2 := pkTestNew(t)
		h2 := pkTestAllHashes(t, b2.dir)
		pkTestWriteSums(t, b2.dir, h2)
		f, err := os.OpenFile(filepath.Join(b2.dir, "eyes", "open.png"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte{0})
		_ = f.Close()
		_, err = Load(b2.dir)
		pkTestFatalErr(t, err, "changed since import")
	})
	// A sums file missing one listing entry.
	t.Run("missing listing", func(t *testing.T) {
		b2 := pkTestNew(t)
		h2 := pkTestAllHashes(t, b2.dir)
		text := pkSha256Listing(h2)
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		_ = os.WriteFile(filepath.Join(b2.dir, pkSumsFile), []byte(strings.Join(lines[1:], "\n")+"\n"), 0o644)
		_, err := Load(b2.dir)
		pkTestFatalErr(t, err, "is not listed")
	})
	// An extra unreferenced entry.
	t.Run("extra listing", func(t *testing.T) {
		b2 := pkTestNew(t)
		h2 := pkTestAllHashes(t, b2.dir)
		text := pkSha256Listing(h2) + strings.Repeat("0", 64) + "  ghost.png\n"
		_ = os.WriteFile(filepath.Join(b2.dir, pkSumsFile), []byte(text), 0o644)
		_, err := Load(b2.dir)
		pkTestFatalErr(t, err, "lists ghost.png")
	})
	// A malformed line.
	t.Run("malformed line", func(t *testing.T) {
		b2 := pkTestNew(t)
		_ = os.WriteFile(filepath.Join(b2.dir, pkSumsFile), []byte("garbage\n"), 0o644)
		_, err := Load(b2.dir)
		pkTestFatalErr(t, err, "SHA256SUMS: line 1")
	})
}

func pkTestAllHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	h := map[string]string{}
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)
		if rel == pkSumsFile {
			return nil
		}
		h[rel] = pkSHA256Hex(mustReadFile(t, path))
		return nil
	})
	return h
}

func pkTestWriteSums(t *testing.T, dir string, h map[string]string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, pkSumsFile), []byte(pkSha256Listing(h)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPkRejectSymlinks(t *testing.T) {
	b := pkTestNew(t)
	if err := os.Remove(filepath.Join(b.dir, "eyes", "open.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(b.dir, "base.png"), filepath.Join(b.dir, "eyes", "open.png")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	_, err := Load(b.dir)
	pkTestFatalErr(t, err, "symbolic links are not allowed")

	// A symlinked SHA256SUMS is rejected too.
	b2 := pkTestNew(t)
	if err := os.Symlink(filepath.Join(b2.dir, "pack.json"), filepath.Join(b2.dir, pkSumsFile)); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	_, err = Load(b2.dir)
	pkTestFatalErr(t, err, "symbolic links are not allowed")
}

func TestPkMaskRegionDefaults(t *testing.T) {
	b := pkTestNew(t)
	pkDoc(pkDoc(b.doc["rig"])["regions"])["head"] = Doc{"mask": "masks/head.png"}
	pkTestSolidPNG(t, filepath.Join(b.dir, "masks", "head.png"), 512, 512, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	// Paint a hard white ellipse matching the reference geometry.
	m := image.NewGray(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			dx := (float64(x) - 253) / 175
			dy := (float64(y) - 230) / 165
			if dx*dx+dy*dy <= 1 {
				m.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	f, err := os.Create(filepath.Join(b.dir, "masks", "head.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, m); err != nil {
		t.Fatal(err)
	}
	f.Close()
	b.save()
	p := b.load()
	neck := p.Spec["rig"].(Doc)["neck"].([]any)
	if neck[0] != 253.0 {
		t.Fatalf("mask neck x = %v", neck[0])
	}
	if neck[1] != 395.5 {
		t.Fatalf("mask neck y = %v (bbox bottom should be maxY+0.5)", neck[1])
	}
	body := p.Spec["rig"].(Doc)["regions"].(Doc)["body"].(Doc)
	if body["rect"].([]any)[1] != 380.6 {
		t.Fatalf("numpy-style mask body top = %v", body["rect"])
	}
}

func TestPkPNG16BitRounding(t *testing.T) {
	b := pkTestNew(t)
	// Replace the open sprite with an 8x8 Gray16 image of known 16-bit values.
	vals := []uint16{0, 1, 128, 255, 256, 1000, 65534, 65535}
	g := image.NewGray16(image.Rect(0, 0, 8, 8))
	for i, v := range vals {
		g.SetGray16(i, 0, color.Gray16{Y: v})
	}
	g.SetGray16(7, 7, color.Gray16{Y: 65535})
	if err := os.Remove(filepath.Join(b.dir, "eyes", "open.png")); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(b.dir, "eyes", "open.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, g); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// Rect is 8x8 now: every state sprite must match it.
	for _, s := range []string{"half", "closed"} {
		pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", s+".png"), 8, 8, color.NRGBA{A: 255})
	}
	pkDoc(pkDoc(b.doc["parts"])["eyes"])["rect"] = []int{0, 0, 8, 8}
	b.save()
	p := b.load()
	img := p.Images["eyes/open.png"]
	if img.Bounds().Dx() != 8 || img.Bounds().Dy() != 8 {
		t.Fatalf("dims %v", img.Bounds())
	}
	for i, v := range vals {
		want := pkU16ToU8(v)
		got := img.PixOffset(i, 0)
		if img.Pix[got] != want || img.Pix[got+3] != 255 {
			t.Fatalf("pixel %d value %d -> r=%d a=%d, want %d/255", i, v, img.Pix[got], img.Pix[got+3], want)
		}
	}
}

func TestPkPNGPalette(t *testing.T) {
	b := pkTestNew(t)
	pal := color.Palette{color.NRGBA{R: 10, G: 20, B: 30, A: 255}, color.NRGBA{R: 40, G: 50, B: 60, A: 128}}
	pm := image.NewPaletted(image.Rect(0, 0, 4, 4), pal)
	pm.SetColorIndex(0, 0, 0)
	pm.SetColorIndex(1, 0, 1)
	if err := os.Remove(filepath.Join(b.dir, "eyes", "closed.png")); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Create(filepath.Join(b.dir, "eyes", "closed.png"))
	if err := png.Encode(f, pm); err != nil {
		t.Fatal(err)
	}
	f.Close()
	pkDoc(pkDoc(b.doc["parts"])["eyes"])["rect"] = []int{0, 0, 4, 4}
	// other eye states must match the rect too; resize them to 4x4.
	for _, s := range []string{"open", "half"} {
		pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", s+".png"), 4, 4, color.NRGBA{A: 255})
	}
	b.save()
	p := b.load()
	img := p.Images["eyes/closed.png"]
	if c := img.NRGBAAt(0, 0); c != (color.NRGBA{R: 10, G: 20, B: 30, A: 255}) {
		t.Fatalf("palette pixel0 = %v", c)
	}
	if c := img.NRGBAAt(1, 0); c != (color.NRGBA{R: 40, G: 50, B: 60, A: 128}) {
		t.Fatalf("palette pixel1 = %v", c)
	}
}

func TestPkOversizedPNGHeaderRejected(t *testing.T) {
	b := pkTestNew(t)
	pkDoc(pkDoc(b.doc["parts"])["eyes"])["rect"] = []int{0, 0, 8, 8}
	for _, s := range []string{"half", "closed"} {
		pkTestSolidPNG(t, filepath.Join(b.dir, "eyes", s+".png"), 8, 8, color.NRGBA{A: 255})
	}
	b.save()
	// Replace open.png with a well-formed PNG header claiming 5000x5000.
	header := pkTestIHDR(5000, 5000)
	if err := os.WriteFile(filepath.Join(b.dir, "eyes", "open.png"), header, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(b.dir)
	pkTestFatalErr(t, err, "exceeds the 4096")
}

func pkTestIHDR(w, h int) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8] = 8
	ihdr[9] = 6
	chunk := []byte{0, 0, 0, 13, 'I', 'H', 'D', 'R'}
	chunk = append(chunk, ihdr...)
	crc := crc32.ChecksumIEEE(chunk[4:])
	var cb [4]byte
	binary.BigEndian.PutUint32(cb[:], crc)
	chunk = append(chunk, cb[:]...)
	return append(append([]byte{}, pkPNGSig...), chunk...)
}

func TestPkTextBound(t *testing.T) {
	dir := t.TempDir()
	big := make([]byte, pkMaxTextBytes+1)
	for i := range big {
		big[i] = ' '
	}
	// A huge extension string keeps the JSON superficially plausible; the read
	// bound must trip before decoding.
	_ = os.WriteFile(filepath.Join(dir, "pack.json"), big, 0o644)
	_, err := Load(dir)
	pkTestFatalErr(t, err, "pack.json: file exceeds")
}

func TestPkExtensionKeysIgnored(t *testing.T) {
	b := pkTestNew(t)
	b.doc["_artist"] = "synthetic"
	b.doc["x-tool"] = Doc{"note": "ignored"}
	b.doc["expressions"] = Doc{"smile": Doc{"_note": "kept-looking-but-ignored?"}}
	b.save()
	// A top-level extension key is accepted; an extension key inside a look is
	// stripped by pkObj and not treated as a look key.
	p := b.load()
	if _, ok := p.Spec["_artist"]; ok {
		t.Fatal("extension key must not appear in normalized spec")
	}
	expr := pkDoc(p.Spec["expressions"])["smile"].(Doc)
	if _, ok := expr["_note"]; ok {
		t.Fatal("nested extension key should be filtered from the look")
	}
}

func TestPkDumpJSONRoundTrip(t *testing.T) {
	v := Doc{"b": 1, "a": []any{1, 2, Doc{"k": "v"}}}
	out := DumpJSON(v, 0)
	if !strings.HasPrefix(out, "{\n") || !strings.HasSuffix(out, "}\n") {
		t.Fatalf("DumpJSON layout wrong: %q", out)
	}
	var back Doc
	if err := json.Unmarshal([]byte(out), &back); err != nil {
		t.Fatal(err)
	}
	if back["b"].(float64) != 1 {
		t.Fatalf("round trip: %v", back)
	}
	if compact := DumpJSON("x", 0); compact != `"x"` {
		t.Fatalf("scalar dump = %q", compact)
	}
}

func TestPkRoundModes(t *testing.T) {
	// Use runtime float variables so the product is IEEE multiplication,
	// matching the loader path (constant expressions fold at compile time).
	faceFeather := pkRound(float64(41.25)*float64(0.78), 2)
	if faceFeather != 32.18 {
		t.Fatalf("python-style round = %v", faceFeather)
	}
	// The numpy scale-and-rint quirk at the binary tie-adjacent value.
	v := 395.5 - 0.045*2*165.5
	if pkRoundNP(v, 2) != 380.6 {
		t.Fatalf("numpy round = %v", pkRoundNP(v, 2))
	}
	if pkRound(v, 2) != 380.61 {
		t.Fatalf("python round = %v", pkRound(v, 2))
	}
}

func TestPkDecodePNGSignature(t *testing.T) {
	if _, err := pkDecodePNG([]byte("nope"), "x"); err == nil ||
		!strings.Contains(err.Error(), "not a PNG file") {
		t.Fatalf("signature error = %v", err)
	}
	if _, err := pkDecodePNG(append(append([]byte{}, pkPNGSig...), 0, 1, 2), "x"); err == nil ||
		!strings.Contains(err.Error(), "cannot decode PNG") {
		t.Fatalf("decode error = %v", err)
	}
}

func TestPkListen(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listen any
		want   Listen
	}{
		{"absent", nil, Listen{"quiet", 0.5, 0.45}},
		{"empty", Doc{}, Listen{"quiet", 0.5, 0.45}},
		{"quiet", Doc{"temperament": "quiet"}, Listen{"quiet", 0.5, 0.45}},
		{"lively", Doc{"temperament": "lively", "_note": "ignored"}, Listen{"lively", 1, 0.85}},
		{"lively react", Doc{"temperament": "lively", "react": 0.3}, Listen{"lively", 0.3, 0.85}},
		{"lively cap", Doc{"temperament": "lively", "intensity_max": 0.6}, Listen{"lively", 1, 0.6}},
		{"quiet overrides", Doc{"react": 0.8, "intensity_max": 1}, Listen{"quiet", 0.8, 1}},
		{"bounds", Doc{"react": 0, "intensity_max": 0.1}, Listen{"quiet", 0, 0.1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := pkTestNew(t)
			if tc.listen != nil {
				b.doc["listen"] = tc.listen
				b.save()
			}
			p := b.load()
			if got := p.Listen(); got != tc.want {
				t.Fatalf("Listen() = %+v, want %+v", got, tc.want)
			}
			// A scaled view keeps it.
			v, err := p.View(256, 256)
			if err != nil {
				t.Fatal(err)
			}
			if got := v.Listen(); got != tc.want {
				t.Fatalf("view Listen() = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := (&Pack{}).Listen(); got != (Listen{"quiet", 0.5, 0.45}) {
		t.Fatalf("pack without a spec: %+v", got)
	}
}
