package importer

import (
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// ---------------------------------------------------------------------------
// synthetic fixture helpers (geometric data only)
// ---------------------------------------------------------------------------

func impTestPNG(t *testing.T, path string, w, h int, paint func(*image.NRGBA)) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0
	}
	if paint != nil {
		paint(img)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if err := png.Encode(fh, img); err != nil {
		t.Fatal(err)
	}
}

func impDecodeTestPNG(t *testing.T, path string) (image.Image, error) {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	return png.Decode(fh)
}

func impFillRect(img *image.NRGBA, r image.Rectangle, c color.NRGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if x >= 0 && y >= 0 && x < img.Bounds().Dx() && y < img.Bounds().Dy() {
				img.SetNRGBA(x, y, c)
			}
		}
	}
}

// impReferenceFixture writes the 512x512 reference layout sprites:
// eyes rect [88,156,320,92], mouth rect [221,286,64,48].
func impReferenceFixture(t *testing.T, dir string, canvas bool) (sprites string, rects string) {
	t.Helper()
	sprites = filepath.Join(dir, "sprites")
	if err := os.MkdirAll(sprites, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "base.png")
	impTestPNG(t, base, 512, 512, func(img *image.NRGBA) {
		impFillRect(img, img.Bounds(), color.NRGBA{R: 236, G: 240, B: 245, A: 255})
	})
	eyeW, eyeH := 320, 92
	for _, st := range []string{"open", "half", "closed"} {
		if canvas {
			impTestPNG(t, filepath.Join(sprites, "eyes_"+st+".png"), 512, 512, func(img *image.NRGBA) {
				impFillRect(img, image.Rect(88, 156, 408, 248), color.NRGBA{R: 20, G: 20, B: 20, A: 255})
			})
		} else {
			impTestPNG(t, filepath.Join(sprites, "eyes_"+st+".png"), eyeW, eyeH, func(img *image.NRGBA) {
				impFillRect(img, img.Bounds(), color.NRGBA{R: 20, G: 20, B: 20, A: 255})
			})
		}
	}
	mouthW, mouthH := 64, 48
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		if canvas {
			impTestPNG(t, filepath.Join(sprites, "mouth_"+sh+".png"), 512, 512, func(img *image.NRGBA) {
				impFillRect(img, image.Rect(221, 286, 285, 334), color.NRGBA{R: 120, G: 30, B: 30, A: 255})
			})
		} else {
			impTestPNG(t, filepath.Join(sprites, "mouth_"+sh+".png"), mouthW, mouthH, func(img *image.NRGBA) {
				impFillRect(img, img.Bounds(), color.NRGBA{R: 120, G: 30, B: 30, A: 255})
			})
		}
	}
	rects = filepath.Join(dir, "rects.json")
	doc := map[string]any{
		"size":  []int{512, 512},
		"id":    "ref-pack",
		"label": "Ref",
		"eyes":  map[string]any{"rect": []int{88, 156, 320, 92}},
		"mouth": map[string]any{"rect": []int{221, 286, 64, 48}},
	}
	if canvas {
		// Full-canvas layers: rects omitted to derive the bbox.
		doc["eyes"] = map[string]any{}
		doc["mouth"] = map[string]any{}
	}
	impWriteJSON(t, rects, doc)
	return sprites, rects
}

func impWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func impReadPackJSON(t *testing.T, out string) Doc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, "pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc Doc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func impBuildRef(t *testing.T, dir string, canvas bool, modify func(*Options)) (*rig.Pack, string) {
	t.Helper()
	sprites, rects := impReferenceFixture(t, dir, canvas)
	out := filepath.Join(dir, "pack")
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out}
	if modify != nil {
		modify(&o)
	}
	p, err := Build(o)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return p, out
}

// ---------------------------------------------------------------------------
// deriveRig (section 10.5)
// ---------------------------------------------------------------------------

func TestDeriveRigReferenceLayout(t *testing.T) {
	r := deriveRig(512, 512, [][4]int{{88, 156, 320, 92}}, [4]int{221, 286, 64, 48})
	regions := r["regions"].(Doc)
	head := regions["head"].(Doc)
	face := regions["face"].(Doc)
	body := regions["body"].(Doc)

	wantEllipse := func(d Doc, key string) []float64 {
		a := d[key].([]any)
		return []float64{impToFloat(a[0]), impToFloat(a[1]), impToFloat(a[2]), impToFloat(a[3])}
	}
	headE := wantEllipse(head, "ellipse")
	for i, want := range []float64{250.5, 229.87, 176, 165.54} {
		if headE[i] != want {
			t.Errorf("head ellipse[%d] = %v, want %v", i, headE[i], want)
		}
	}
	if head["feather"].(float64) != 44.5 {
		t.Errorf("head feather = %v want 44.5", head["feather"])
	}
	faceE := wantEllipse(face, "ellipse")
	for i, want := range []float64{250.5, 239.66, 120, 99.68} {
		if faceE[i] != want {
			t.Errorf("face ellipse[%d] = %v, want %v", i, faceE[i], want)
		}
	}
	if face["feather"].(float64) != 35.6 {
		t.Errorf("face feather = %v want 35.6", face["feather"])
	}
	bodyR := body["rect"].([]any)
	if impToFloat(bodyR[1]) != 380.28 || impToFloat(bodyR[3]) != 131.72 {
		t.Errorf("body rect = %v want y 380.28 h 131.72", bodyR)
	}
	if body["feather"].(float64) != 60.52 {
		t.Errorf("body feather = %v want 60.52", body["feather"])
	}
	neck := r["neck"].([]any)
	if impToFloat(neck[0]) != 250.5 || impToFloat(neck[1]) != 394.52 {
		t.Errorf("neck = %v want [250.5 394.52]", neck)
	}
	if r["pin_margin"].(int) != 16 {
		t.Errorf("pin_margin = %v want 16", r["pin_margin"])
	}
	hd := r["head"].(Doc)
	if hd["turn_px"].(float64) != 3.03 || hd["face_turn_px"].(float64) != 7.12 {
		t.Errorf("head = %v want turn 3.03 face 7.12", hd)
	}
	if r["breath"].(Doc)["amp_px"].(float64) != 1.6 {
		t.Errorf("breath = %v want 1.6", r["breath"])
	}
	pts := r["deformers"].(Doc)["smile_corners"].([]any)
	p0 := pts[0].(Doc)
	at0 := p0["at"].([]any)
	if impToFloat(at0[0]) != 224.2 || impToFloat(at0[1]) != 306.16 {
		t.Errorf("smile0 at = %v want [224.2 306.16]", at0)
	}
	if p0["radius"].(float64) != 16 {
		t.Errorf("smile radius = %v want 16", p0["radius"])
	}
	mv0 := p0["move"].([]any)
	if impToFloat(mv0[0]) != -1.07 || impToFloat(mv0[1]) != -3.03 {
		t.Errorf("smile0 move = %v want [-1.07 -3.03]", mv0)
	}
	p1 := pts[1].(Doc)
	at1 := p1["at"].([]any)
	if impToFloat(at1[0]) != 281.8 {
		t.Errorf("smile1 x = %v want 281.8", at1[0])
	}
}

func TestDeriveExpressionsOnlyUsesPresentParts(t *testing.T) {
	eye := map[string]bool{"smile": true, "wide": true}
	mouth := map[string]bool{"smile": true}
	brow := map[string]bool{"up": true, "knit": true}
	ov := map[string]bool{"blush": true}
	def := map[string]bool{"smile_corners": true}
	out := deriveExpressions(eye, mouth, brow, ov, def, true)
	smile := out["smile"].(Doc)
	if smile["eyes"] != "smile" || smile["mouth_rest"] != "smile" {
		t.Errorf("smile look wrong: %v", smile)
	}
	if smile["overlays"].(Doc)["blush"] != 0.8 {
		t.Errorf("blush weight wrong: %v", smile["overlays"])
	}
	if smile["deform"].(Doc)["smile_corners"] != 1 {
		t.Errorf("deform wrong: %v", smile["deform"])
	}
	think := out["thinking"].(Doc)
	gaze := think["gaze"].([]any)
	if impToFloat(gaze[0]) != 0.7 || impToFloat(gaze[1]) != -0.8 {
		t.Errorf("thinking gaze wrong: %v", gaze)
	}
	// Without iris the gaze key is dropped; empty looks are omitted.
	out2 := deriveExpressions(map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, false)
	if len(out2) != 0 {
		t.Errorf("expected no derived looks, got %v", out2)
	}
}

// ---------------------------------------------------------------------------
// full build
// ---------------------------------------------------------------------------

func TestBuildMinimalReference(t *testing.T) {
	dir := t.TempDir()
	p, out := impBuildRef(t, dir, false, nil)
	if p.ID != "ref-pack" || p.W != 512 || p.H != 512 {
		t.Fatalf("pack identity wrong: %+v", p)
	}
	if p.Label != "Ref" {
		t.Errorf("label = %q", p.Label)
	}
	for _, rel := range []string{
		"pack.json", "SHA256SUMS", "base.png",
		"eyes/open.png", "eyes/half.png", "eyes/closed.png",
		"mouth/X.png", "mouth/A.png", "mouth/I.png", "mouth/U.png", "mouth/E.png", "mouth/O.png",
	} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}
	doc := impReadPackJSON(t, out)
	if doc["format"] != "rig2d-pack" || int(impToFloat(doc["version"])) != 1 {
		t.Errorf("format/version wrong: %v %v", doc["format"], doc["version"])
	}
	// The returned pack must carry the loader-computed content hash.
	if len(p.SHA256) != 64 {
		t.Errorf("pack sha256 = %q", p.SHA256)
	}
	impVerifySums(t, out, p.SHA256)
}

func impVerifySums(t *testing.T, out, packSHA string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	reLine := regexp.MustCompile(`^[0-9a-f]{64}  .+\.png$|^[0-9a-f]{64}  pack\.json$`)
	var listing strings.Builder
	for _, line := range lines {
		if !reLine.MatchString(line) {
			t.Fatalf("bad sums line %q", line)
		}
		parts := strings.SplitN(line, "  ", 2)
		raw, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(parts[1])))
		if err != nil {
			t.Fatal(err)
		}
		if impSHA256Hex(raw) != parts[0] {
			t.Errorf("checksum mismatch for %s", parts[1])
		}
		listing.WriteString(line + "\n")
	}
	// Lines must be sorted by path.
	paths := []string{}
	for _, line := range lines {
		paths = append(paths, strings.SplitN(line, "  ", 2)[1])
	}
	if sort.StringsAreSorted(paths) == false {
		t.Errorf("SHA256SUMS not sorted: %v", paths)
	}
	wantPackSHA := impSHA256Hex([]byte(listing.String()))
	if packSHA != "" && packSHA != wantPackSHA {
		t.Errorf("Pack.SHA256 %s != sha256(listing) %s", packSHA, wantPackSHA)
	}
}

func TestBuildDefaultIDAndLabel(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	out := filepath.Join(dir, "pack")
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	// RECTS id is ref-pack here; override id/label.
	o.ID, o.Label = "my-id", "My Label"
	o.Out = filepath.Join(dir, "pack2")
	p2, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if p2.ID != "my-id" || p2.Label != "My Label" {
		t.Errorf("overrides not applied: %q %q", p2.ID, p2.Label)
	}
	if p.ID == "my-id" {
		t.Errorf("first build mutated by later options")
	}
}

// ---------------------------------------------------------------------------
// 10.3 full-canvas layers and alpha bounding boxes
// ---------------------------------------------------------------------------

func TestBuildFullCanvasLayersDeriveRects(t *testing.T) {
	dir := t.TempDir()
	p, out := impBuildRef(t, dir, true, nil)
	if p == nil {
		t.Fatal("nil pack")
	}
	// Eye output must be cropped to the opaque union bbox (320x92).
	img, err := impDecodeTestPNG(t, filepath.Join(out, "eyes", "open.png"))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 320 || img.Bounds().Dy() != 92 {
		t.Errorf("eye crop size = %dx%d want 320x92", img.Bounds().Dx(), img.Bounds().Dy())
	}
	mimg, err := impDecodeTestPNG(t, filepath.Join(out, "mouth", "X.png"))
	if err != nil {
		t.Fatal(err)
	}
	if mimg.Bounds().Dx() != 64 || mimg.Bounds().Dy() != 48 {
		t.Errorf("mouth crop size = %dx%d want 64x48", mimg.Bounds().Dx(), mimg.Bounds().Dy())
	}
}

func TestPartRectRejectsMixedSizes(t *testing.T) {
	b := newBuilder(newSources(t.TempDir()), 100, 100)
	// One rect-sized and one canvas-sized layer without explicit rect.
	dir := t.TempDir()
	impTestPNG(t, filepath.Join(dir, "a.png"), 10, 10, nil)
	impTestPNG(t, filepath.Join(dir, "b.png"), 100, 100, nil)
	src := newSources(dir)
	b.src = src
	_, err := b.partRect(nil, "x.rect", map[string]string{"a": "a.png", "b": "b.png"})
	if err == nil || !strings.Contains(err.Error(), "full-canvas") {
		t.Fatalf("expected full-canvas error, got %v", err)
	}
}

func TestAlphaBBox(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	impFillRect(img, image.Rect(2, 3, 7, 9), color.NRGBA{A: 255})
	box := impAlphaBBox([]*image.NRGBA{img})
	if box != [4]int{2, 3, 5, 6} {
		t.Errorf("bbox = %v want [2 3 5 6]", box)
	}
	empty := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	if box2 := impAlphaBBox([]*image.NRGBA{empty}); box2[2] != 0 {
		t.Errorf("empty bbox should be zero, got %v", box2)
	}
}

// ---------------------------------------------------------------------------
// iris layer splitting (10.3 / 10.5)
// ---------------------------------------------------------------------------

func TestIrisLayerTwoBlobsCentres(t *testing.T) {
	// 512 canvas; eye rect [88,156,320,92]; two iris blobs 24x24 whose
	// middles are at canvas (170,202) and (330,202).
	img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	// blob width 24: middle = min + 11.5; place minX so middles are 169.5/...
	// Instead assert the formula via exact geometry below.
	impFillRect(img, image.Rect(158, 190, 182, 214), color.NRGBA{R: 10, G: 10, B: 10, A: 255})
	impFillRect(img, image.Rect(318, 190, 342, 214), color.NRGBA{R: 10, G: 10, B: 10, A: 255})
	rect := [4]int{88, 156, 320, 92}
	crop, centres, err := impIrisImage(img, rect, 512, 512, "test")
	if err != nil {
		t.Fatal(err)
	}
	if crop.Bounds().Dx() != 24 || crop.Bounds().Dy() != 24 {
		t.Errorf("iris crop = %dx%d want 24x24", crop.Bounds().Dx(), crop.Bounds().Dy())
	}
	if len(centres) != 2 {
		t.Fatalf("centres = %v want 2", centres)
	}
	want0 := [2]float64{158 + 11.5, 190 + 11.5}
	if centres[0] != want0 {
		t.Errorf("centre0 = %v want %v", centres[0], want0)
	}
}

func TestIrisLayerDifferentSizesRejected(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	impFillRect(img, image.Rect(10, 10, 30, 30), color.NRGBA{A: 255})   // 20x20
	impFillRect(img, image.Rect(100, 10, 130, 30), color.NRGBA{A: 255}) // 30x20
	_, _, err := impIrisImage(img, [4]int{0, 0, 512, 512}, 512, 512, "iris")
	if err == nil || !strings.Contains(err.Error(), "different sizes") {
		t.Fatalf("expected different-sizes error, got %v", err)
	}
}

func TestBuildIrisAutoCentersAndRange(t *testing.T) {
	dir := t.TempDir()
	sprites := filepath.Join(dir, "sprites")
	os.MkdirAll(sprites, 0o755)
	impTestPNG(t, filepath.Join(dir, "base.png"), 512, 512, func(img *image.NRGBA) {
		impFillRect(img, img.Bounds(), color.NRGBA{A: 255})
	})
	// Open eye: two disjoint openings centred at canvas (170,202)/(330,202),
	// each 60x40. Half/closed are plain rect sprites.
	paintOpen := func(img *image.NRGBA) {
		impFillRect(img, image.Rect(52, 26, 112, 66), color.NRGBA{R: 20, G: 20, B: 20, A: 255})
		impFillRect(img, image.Rect(212, 26, 272, 66), color.NRGBA{R: 20, G: 20, B: 20, A: 255})
	}
	impTestPNG(t, filepath.Join(sprites, "eyes_open.png"), 320, 92, paintOpen)
	for _, st := range []string{"half", "closed"} {
		impTestPNG(t, filepath.Join(sprites, "eyes_"+st+".png"), 320, 92, func(img *image.NRGBA) {
			impFillRect(img, img.Bounds(), color.NRGBA{R: 20, A: 255})
		})
	}
	// Small iris (the iris itself, not a layer), 20x20.
	impTestPNG(t, filepath.Join(sprites, "eyes_iris.png"), 20, 20, func(img *image.NRGBA) {
		impFillRect(img, img.Bounds(), color.NRGBA{R: 40, G: 80, B: 160, A: 255})
	})
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		impTestPNG(t, filepath.Join(sprites, "mouth_"+sh+".png"), 64, 48, nil)
	}
	rects := filepath.Join(dir, "rects.json")
	impWriteJSON(t, rects, Doc{
		"eyes":  Doc{"rect": []int{88, 156, 320, 92}},
		"mouth": Doc{"rect": []int{221, 286, 64, 48}},
	})
	out := filepath.Join(dir, "pack")
	p, err := Build(Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	doc := impReadPackJSON(t, out)
	eye := doc["parts"].(Doc)["eyes"].(Doc)
	iris := eye["iris"].(Doc)
	centers := iris["centers"].([]any)
	if len(centers) != 2 {
		t.Fatalf("centers = %v want 2", centers)
	}
	c0 := centers[0].([]any)
	// Even-width openings have half-integer pixel centroids; the importer
	// rounds to the nearest half pixel.
	if impToFloat(c0[0]) != 169.5 || impToFloat(c0[1]) != 201.5 {
		t.Errorf("center0 = %v want [169.5 201.5]", c0)
	}
	c1 := centers[1].([]any)
	if impToFloat(c1[0]) != 329.5 || impToFloat(c1[1]) != 201.5 {
		t.Errorf("center1 = %v want [329.5 201.5]", c1)
	}
	rng := iris["range"].([]any)
	// (60-20)/4 = 10, (40-20)/4 = 5.
	if impToFloat(rng[0]) != 10 || impToFloat(rng[1]) != 5 {
		t.Errorf("range = %v want [10 5]", rng)
	}
	// The loaded pack exposes the iris through its normalized spec.
	loadedEye := p.Spec["parts"].(Doc)["eyes"].([]any)[0].(Doc)
	if loadedEye["iris"] == nil {
		t.Error("loaded pack should contain an iris")
	}
}

func TestRigOverrideFileMerges(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	rigPath := filepath.Join(dir, "rig.json")
	impWriteJSON(t, rigPath, Doc{
		"head": Doc{"turn_px": 5.5},
		// A regions entry replaces the derived one whole (PACK_FORMAT 10.1).
		"regions": Doc{"head": Doc{
			"ellipse": []any{250.5, 230.0, 180.0, 170.0},
			"feather": 99.0,
		}},
	})
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects,
		Out: filepath.Join(dir, "pack"), Rig: rigPath}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	rig := p.Spec["rig"].(Doc)
	hd := rig["head"].(Doc)
	if impToFloat(hd["turn_px"]) != 5.5 {
		t.Errorf("turn_px override = %v", hd["turn_px"])
	}
	// face_turn_px survives the key-by-key head merge.
	if impToFloat(hd["face_turn_px"]) != 7.12 {
		t.Errorf("face_turn_px lost in merge: %v", hd)
	}
	head := rig["regions"].(Doc)["head"].(Doc)
	if impToFloat(head["feather"]) != 99 {
		t.Errorf("head feather override = %v", head["feather"])
	}
	ell := head["ellipse"].([]any)
	if impToFloat(ell[2]) != 180 {
		t.Errorf("head entry should be replaced whole, ellipse = %v", ell)
	}
	// Derived sibling regions survive the regions map merge.
	if _, ok := rig["regions"].(Doc)["face"]; !ok {
		t.Error("derived face region lost")
	}
}

func TestSizeMismatchRejected(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	impWriteJSON(t, rects, Doc{"size": []int{256, 256}, "eyes": Doc{"rect": []int{0, 0, 10, 10}}, "mouth": Doc{"rect": []int{0, 0, 10, 10}}})
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "out")}
	if _, err := Build(o); err == nil || !strings.Contains(err.Error(), "size:") {
		t.Fatalf("expected size mismatch, got %v", err)
	}
}

func TestConnectedComponentsAndMerge(t *testing.T) {
	// Two disjoint 2x2 blocks plus a ring+inner dot that must merge.
	plane := make([]byte, 8*8)
	set := func(x, y int) { plane[y*8+x] = 255 }
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			set(x, y)
		}
	}
	for y := 4; y < 6; y++ {
		for x := 4; x < 6; x++ {
			set(x, y)
		}
	}
	// diagonal connectivity bridges the blocks via (2,2) and (3,3)
	set(2, 2)
	set(3, 3)
	comps := impConnectedComponents(plane, 8, 8, 0)
	if len(comps) != 1 {
		t.Errorf("expected diagonal merge into 1 component, got %d", len(comps))
	}
}

// ---------------------------------------------------------------------------
// validation / path safety
// ---------------------------------------------------------------------------

func TestBuildMissingSprites(t *testing.T) {
	dir := t.TempDir()
	sprites := filepath.Join(dir, "sprites")
	os.MkdirAll(sprites, 0o755)
	impTestPNG(t, filepath.Join(dir, "base.png"), 64, 64, nil)
	rects := filepath.Join(dir, "rects.json")
	impWriteJSON(t, rects, Doc{"eyes": Doc{"rect": []int{0, 0, 10, 10}}, "mouth": Doc{"rect": []int{0, 0, 10, 10}}})
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "out")}
	_, err := Build(o)
	if err == nil || !strings.Contains(err.Error(), "missing eye sprites") {
		t.Fatalf("expected missing eye error, got %v", err)
	}
}

func TestBadRectRejected(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	// Overwrite rects with an out-of-canvas rect.
	impWriteJSON(t, rects, Doc{
		"eyes":  Doc{"rect": []int{500, 0, 320, 92}},
		"mouth": Doc{"rect": []int{221, 286, 64, 48}},
	})
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "out")}
	_, err := Build(o)
	if err == nil || !strings.Contains(err.Error(), "expected [x, y, w, h]") {
		t.Fatalf("expected rect error, got %v", err)
	}
}

func TestBuildKeepsListen(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	impWriteJSON(t, rects, Doc{"eyes": Doc{"rect": []int{88, 156, 320, 92}}, "mouth": Doc{"rect": []int{221, 286, 64, 48}},
		"listen": Doc{"temperament": "lively", "react": 0.7}})
	out := filepath.Join(dir, "out")
	p, err := Build(Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	if l := p.Listen(); l != (rig.Listen{Temperament: "lively", React: 0.7, IntensityMax: 0.85}) {
		t.Fatalf("Listen() = %+v", l)
	}
	if l, _ := impReadPackJSON(t, out)["listen"].(Doc); l["temperament"] != "lively" {
		t.Fatalf("pack.json listen = %v", l)
	}
	// An invalid one fails the build like any other pack error.
	impWriteJSON(t, rects, Doc{"eyes": Doc{"rect": []int{88, 156, 320, 92}}, "mouth": Doc{"rect": []int{221, 286, 64, 48}},
		"listen": Doc{"react": 2}})
	_, err = Build(Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "bad")})
	if err == nil || !strings.Contains(err.Error(), "listen.react") {
		t.Fatalf("expected a listen.react error, got %v", err)
	}
}

func TestUnknownRectsKeyRejected(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	impWriteJSON(t, rects, Doc{"bogus": 1, "eyes": Doc{}, "mouth": Doc{}})
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "out")}
	_, err := Build(o)
	if err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("expected unknown key error, got %v", err)
	}
}

func TestDuplicateDiscoveryForms(t *testing.T) {
	dir := t.TempDir()
	s := newSources(dir)
	os.MkdirAll(filepath.Join(dir, "mouth"), 0o755)
	impTestPNG(t, filepath.Join(dir, "mouth_X.png"), 4, 4, nil)
	impTestPNG(t, filepath.Join(dir, "mouth", "X.png"), 4, 4, nil)
	_, err := s.discover("mouth", "", nil, "")
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
}

func TestPreviewPathSafety(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "pack")
	if err := checkPreviewPath(filepath.Join(dir, "sheet.txt")); err == nil {
		t.Error("expected non-png rejection")
	}
	if err := checkPreviewPath(filepath.Join(dir, "sheet.png")); err != nil {
		t.Errorf("valid png path rejected: %v", err)
	}
	os.MkdirAll(filepath.Join(dir, "adir"), 0o755)
	if err := checkPreviewPath(filepath.Join(dir, "adir")); err == nil {
		t.Error("expected directory rejection")
	}
	// Inside-out containment.
	if !impInside(out, filepath.Join(out, "sheet.png")) {
		t.Error("expected inside detection")
	}
	if impInside(out, filepath.Join(dir, "other.png")) {
		t.Error("outside path must not be inside")
	}
}

func TestPreviewInsideOutRejectedBeforeBuild(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	out := filepath.Join(dir, "pack")
	o := Options{
		Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out,
		Preview: filepath.Join(out, "sheet.png"),
	}
	_, err := Build(o)
	if err == nil || !strings.Contains(err.Error(), "must not be inside") {
		t.Fatalf("expected containment error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// transactional writes / force
// ---------------------------------------------------------------------------

func TestForceSemanticsAndAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	_, out := impBuildRef(t, dir, false, nil)

	// Rebuild without force over a non-empty dir: refused, old pack intact.
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: filepath.Join(dir, "sprites"),
		Rects: filepath.Join(dir, "rects.json"), Out: out}
	_, err := Build(o)
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("expected non-empty error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "pack.json")); err != nil {
		t.Fatal("existing pack damaged by refused build")
	}

	// Force replaces it.
	o.Force = true
	p, err := Build(o)
	if err != nil {
		t.Fatalf("force build: %v", err)
	}
	if p.ID != "ref-pack" {
		t.Errorf("rebuilt pack id %q", p.ID)
	}

	// Force refuses a non-pack directory.
	other := filepath.Join(dir, "plain")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "marker.txt"), []byte("x"), 0o644)
	o2 := Options{Base: filepath.Join(dir, "base.png"), Sprites: filepath.Join(dir, "sprites"),
		Rects: filepath.Join(dir, "rects.json"), Out: other, Force: true}
	if _, err := Build(o2); err == nil || !strings.Contains(err.Error(), "only replaces a pack directory") {
		t.Fatalf("expected pack-only force error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "marker.txt")); err != nil {
		t.Fatal("non-pack dir was modified")
	}
}

func TestFailedBuildLeavesNoOutput(t *testing.T) {
	dir := t.TempDir()
	sprites := filepath.Join(dir, "sprites")
	os.MkdirAll(sprites, 0o755)
	impTestPNG(t, filepath.Join(dir, "base.png"), 64, 64, nil)
	rects := filepath.Join(dir, "rects.json")
	impWriteJSON(t, rects, Doc{
		"eyes":  Doc{"rect": []int{0, 0, 10, 10}},
		"mouth": Doc{"rect": []int{0, 0, 10, 10}},
	})
	out := filepath.Join(dir, "out")
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: out}
	if _, err := Build(o); err == nil {
		t.Fatal("expected failure")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output dir should not exist after failed build, stat err=%v", err)
	}
}

// ---------------------------------------------------------------------------
// variants (10.4)
// ---------------------------------------------------------------------------

func TestVariantsDiscoveryAndOverrides(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, false)
	// Add a brows set and a night variant brows override under variants/night.
	impTestPNG(t, filepath.Join(sprites, "brows_up.png"), 100, 20, nil)
	impTestPNG(t, filepath.Join(sprites, "brows_neutral.png"), 100, 20, nil)
	nightDir := filepath.Join(sprites, "variants", "night")
	os.MkdirAll(nightDir, 0o755)
	impTestPNG(t, filepath.Join(nightDir, "brows_up.png"), 100, 20, nil)
	impWriteJSON(t, rects, Doc{
		"id":    "var-pack",
		"eyes":  Doc{"rect": []int{88, 156, 320, 92}},
		"mouth": Doc{"rect": []int{221, 286, 64, 48}},
		"brows": Doc{"rect": []int{100, 100, 100, 20}},
		"variants": []any{
			Doc{"id": "base", "label": "Default"},
			Doc{"id": "night", "label": "Night", "base": "night_base.png"},
		},
	})
	impTestPNG(t, filepath.Join(dir, "night_base.png"), 512, 512, nil)
	// Variant base is resolved relative to RECTS.json dir first.
	o := Options{Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "pack")}
	p, err := Build(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Spec["variants"].([]any)) != 2 {
		t.Fatalf("variants = %v", p.Spec["variants"])
	}
	if _, err := os.Stat(filepath.Join(o.Out, "variants", "night", "base.png")); err != nil {
		t.Errorf("variant base missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.Out, "variants", "night", "brows", "up.png")); err != nil {
		t.Errorf("variant brow override missing: %v", err)
	}
	vd := p.Spec["variants"].([]any)[1].(Doc)
	parts := vd["parts"].(Doc)
	brows := parts["brows"].(Doc)
	if brows["states"].(Doc)["up"] != "variants/night/brows/up.png" {
		t.Errorf("variant override rel wrong: %v", brows)
	}
}

// ---------------------------------------------------------------------------
// preview (10.7)
// ---------------------------------------------------------------------------

func TestPreviewWritesSheet(t *testing.T) {
	dir := t.TempDir()
	p, out := impBuildRef(t, dir, false, func(o *Options) {
		o.Preview = filepath.Join(dir, "sheet.png")
	})
	if _, err := os.Stat(filepath.Join(dir, "sheet.png")); err != nil {
		t.Fatalf("preview not written during build: %v", err)
	}
	img, err := impDecodeTestPNG(t, filepath.Join(dir, "sheet.png"))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() < impTileW || img.Bounds().Dy() <= impLabelH {
		t.Fatalf("sheet too small: %v", img.Bounds())
	}
	// Standalone Preview on the loaded pack.
	sheet2 := filepath.Join(dir, "sheet2.png")
	if err := Preview(p, sheet2); err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if _, err := impDecodeTestPNG(t, sheet2); err != nil {
		t.Fatal(err)
	}
	// Preview into a missing parent is created.
	sheet3 := filepath.Join(dir, "nested", "deep", "s.png")
	if err := Preview(p, sheet3); err != nil {
		t.Fatalf("Preview nested: %v", err)
	}
	_ = out
}

func TestPreviewRejectsBadPath(t *testing.T) {
	dir := t.TempDir()
	p, _ := impBuildRef(t, dir, false, nil)
	if err := Preview(p, filepath.Join(dir, "noext")); err == nil {
		t.Fatal("expected extension error")
	}
}
