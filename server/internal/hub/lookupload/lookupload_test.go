package lookupload

import (
	"encoding/json"
	"image"
	"image/color"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/lookmedia"
	"github.com/nwverse/persona/server/internal/testkit"
)

// testStates is the canonical ordered state list the hub root owns (personaStates); the projection takes it as a
// value so this package stays independent of the root.
var testStates = []string{"idle", "thinking", "working", "needs_you", "offline"}

func noisyFrames(t *testing.T, rng *rand.Rand, n int) []lookmedia.Frame {
	t.Helper()
	out := make([]lookmedia.Frame, n)
	for i := range n {
		img := image.NewRGBA(image.Rect(0, 0, 160, 160))
		for p := 0; p < len(img.Pix); p += 4 {
			img.Pix[p] = uint8(rng.Intn(256))
			img.Pix[p+1] = uint8(rng.Intn(256))
			img.Pix[p+2] = uint8(rng.Intn(256))
			img.Pix[p+3] = 255
		}
		out[i] = lookmedia.NewFrame(img, 120)
	}
	return out
}

// TestBuildFilesWorstCaseStaysUnderPackageBudget mirrors the hub's openPersona 16 MiB package total: .edit/ masters
// are a dot directory the persona walker skips, so only avatar/, dot/ and persona.json count.
func TestBuildFilesWorstCaseStaysUnderPackageBudget(t *testing.T) {
	testkit.Slow(t, "encodes five worst-case animations to measure their size")
	rng := rand.New(rand.NewSource(7))

	mainFrames := noisyFrames(t, rng, 1)
	own := make(map[string]OwnState, len(testStates))
	for _, st := range testStates {
		own[st] = NewOwnState(noisyFrames(t, rng, lookmedia.MaxOutputFrames), st != "idle")
	}
	files, err := BuildFiles(testStates, 1, "persona", "u-worst001", "WorstCase", "", mainFrames, own, "auto", color.NRGBA{}, time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for name, b := range files {
		if isDotEntry(name) {
			continue // personaFiles skips dot entries and dot directories such as .edit/
		}
		total += int64(len(b))
	}
	const personaMaxTotal = 16 << 20
	if total > personaMaxTotal {
		t.Fatalf("worst-case package total %d > %d (16 MB)", total, personaMaxTotal)
	}
	t.Logf("worst-case 5x36 animated noisy package total: %d bytes (%.2f MB)", total, float64(total)/(1<<20))
}

// isDotEntry reports whether a slash path's first segment is a dot entry, matching personaFiles' skip rule.
func isDotEntry(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return strings.HasPrefix(first, ".")
}

func solidFrame(t *testing.T, side int, c color.RGBA) lookmedia.Frame {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			img.SetRGBA(x, y, c)
		}
	}
	return lookmedia.NewFrame(img, 100)
}

// TestBuildFilesProjection asserts the file set and persona.json projection are the exact shape the hub writes.
func TestBuildFilesProjection(t *testing.T) {
	main := []lookmedia.Frame{solidFrame(t, 128, color.RGBA{58, 123, 213, 255}), solidFrame(t, 128, color.RGBA{70, 140, 230, 255})}
	own := map[string]OwnState{"working": NewOwnState([]lookmedia.Frame{solidFrame(t, 144, color.RGBA{40, 140, 230, 255})}, true)}
	files, err := BuildFiles(testStates, 1, "persona", "u-proj001", "Name", "Sub", main, own, "#E8A054", color.NRGBA{0xE8, 0xA0, 0x54, 0xFF}, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	for _, side := range []string{"64", "128", "256", "512"} {
		if _, ok := files["avatar/"+side+".png"]; !ok {
			t.Errorf("missing avatar/%s.png", side)
		}
	}
	for _, st := range testStates {
		if _, ok := files["dot/"+st+".png"]; !ok {
			t.Errorf("missing dot/%s.png", st)
		}
	}
	if _, ok := files[EditDir+"/main.png"]; !ok {
		t.Error("multi-frame main should write an .edit/main.png master")
	}
	if _, ok := files[EditDir+"/working.png"]; !ok {
		t.Error("own working state should write an .edit/working.png master")
	}
	raw, ok := files["persona.json"]
	if !ok {
		t.Fatal("missing persona.json")
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Format() != 1 || m.ID() != "u-proj001" || m.Name() != "Name" || m.Subtitle() != "Sub" {
		t.Fatalf("manifest identity wrong: %+v", m)
	}
	if m.Source().Kind() != Kind || m.Source().UploadedAt() != "2026-12-18T10:00:00Z" {
		t.Fatalf("source projection wrong: %+v", m.Source())
	}
	if m.AppIconFallback() != "persona" || m.DotSize() != DotSide {
		t.Fatalf("fallback/dot size wrong: fallback=%q size=%d", m.AppIconFallback(), m.DotSize())
	}
	if len(m.DotStates()) != len(testStates) {
		t.Fatalf("dot states = %d, want %d", len(m.DotStates()), len(testStates))
	}
	if got := m.Source().States()["working"]; !got.Own() || !got.Mark() {
		t.Fatalf("working source state = %+v, want own+mark", got)
	}
	if _, ok := m.Source().States()["idle"]; ok {
		t.Error("automatic idle state must not appear in source.states")
	}
	// Every dot frame decodes at the canonical dot side.
	for _, st := range testStates {
		anim, err := lookmedia.Decode(files["dot/"+st+".png"])
		if err != nil {
			t.Fatalf("decode dot/%s: %v", st, err)
		}
		if anim.Width() != DotSide || anim.Height() != DotSide {
			t.Fatalf("dot/%s size = %dx%d, want %d", st, anim.Width(), anim.Height(), DotSide)
		}
	}
}
