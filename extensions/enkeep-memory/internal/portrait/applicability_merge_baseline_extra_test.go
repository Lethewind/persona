package portrait

// Second pre-change baseline for internal/portrait, recorded on the unmodified
// implementation before the applicability-merge rework. It pins a
// cognitive-pattern ledger item that carries a source space, a pair of
// duplicate claims whose source spaces differ, and Refresh: the first write,
// the early return on an unchanged basis, and the model pass (the stub records
// a digest of the system prompt and user payload). Synthetic English fixtures
// only, zero real model calls.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type extraPortraitCall struct {
	Step   string `json:"step"`
	System string `json:"system_sha256"`
	User   string `json:"user_sha256"`
}

type extraPortraitModel struct {
	calls []extraPortraitCall
}

func (m *extraPortraitModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	ss := sha256.Sum256([]byte(r.System))
	us := sha256.Sum256([]byte(r.User))
	m.calls = append(m.calls, extraPortraitCall{Step: r.Step, System: hex.EncodeToString(ss[:])[:16], User: hex.EncodeToString(us[:])[:16]})
	return model.Response{Text: `{"dimension_summaries":{}}`, Model: "stub-extra"}, nil
}

type extraPortraitRefresh struct {
	Step        string              `json:"step"`
	Mode        string              `json:"mode"`
	BasisHash   string              `json:"basis_hash"`
	FileSHA256  string              `json:"file_sha256"`
	SameAsFirst bool                `json:"same_as_first"`
	Calls       []extraPortraitCall `json:"calls,omitempty"`
}

type portraitExtraBaselineSnapshot struct {
	Sections   []DimensionSection       `json:"sections"`
	ExportView entry.PortraitExportView `json:"export_view"`
	Refresh    []extraPortraitRefresh   `json:"refresh"`
}

func emitOrCompareExtraPortraitBaseline(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err == nil {
		if string(want) != string(got) {
			t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
		}
		return
	}
	if !os.IsNotExist(err) {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(got)
	_ = gz.Close()
	enc := base64.StdEncoding.EncodeToString(buf.Bytes())
	const chunkSize = 420
	total := (len(enc) + chunkSize - 1) / chunkSize
	for i := 0; i < total; i++ {
		start := i * chunkSize
		end := min(start+chunkSize, len(enc))
		part := enc[start:end]
		idx := i
		t.Run(fmt.Sprintf("chunk_%02d", idx), func(t *testing.T) {
			t.Fatalf("GOLDREC|%s|%02d|%02d|%s", tag, idx, total, part)
		})
	}
}

func extraPortraitState() *store.State {
	mk := func(id, typ, text, space, day string, count int) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Persona, Grain: entry.Class, Type: typ,
			Text:   text,
			Status: entry.Stable, Origin: entry.SelfReport, OriginSpace: space,
			Count: count, First: day, Last: day,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: day,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Space: space,
				Quote: "In my words: " + text,
			}},
		}
	}
	a := mk("px-dup-a", "thinking", "Checks the frost forecast before covering the seedlings.", "", "2026-12-02", 5)
	b := mk("px-dup-b", "thinking", "Checks the frost forecast before covering the seedlings.", "synth-work", "2026-12-01", 1)
	c := mk("px-dup-c", "thinking", "Weighs soil drainage first when choosing between raised beds.", "synth-work", "2026-12-03", 4)
	d := mk("px-dup-d", "thinking", "Weighs soil drainage first when choosing between raised beds.", "", "2026-11-30", 1)
	g := mk("px-guard", "boundary", "The library reading room opens at nine on weekday mornings.", "synth-life", "2026-12-01", 2)
	g.GuardrailExempt = true
	return &store.State{Entries: map[string]*entry.Entry{a.ID: a, b.ID: b, c.ID: c, d.ID: d, g.ID: g}}
}

func extraPortraitLedger() []entry.ResidentLedgerItem {
	return []entry.ResidentLedgerItem{
		{
			ID: "lgx-cog-1", Kind: entry.LedgerKindCognitivePattern, Status: entry.LedgerStatusActive,
			Text:        "Counts the seed packets twice before agreeing to a planting date.",
			OriginSpace: "synth-work", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
		},
		{
			ID: "lgx-guard-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
			Text:            "Baking pans stay on the lower pantry shelf beside the flour tins.",
			GuardrailExempt: true, OriginSpace: "synth-life", EvidenceCount: 3, LastEvidenceAt: "2026-12-05",
		},
	}
}

func extraPortraitFileSHA(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "portrait.json"))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

func TestApplicabilityMergePortraitBaselineExtraGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }
	var snap portraitExtraBaselineSnapshot

	p := Build(extraPortraitState(), BuildOptions{
		Now:         fixedNow,
		Lang:        "en",
		DataThrough: "2026-12-06",
		LedgerItems: extraPortraitLedger(),
	})
	p.Normalize()
	snap.Sections = p.Sections
	snap.ExportView = p.ExportView()

	dir := t.TempDir()
	st := extraPortraitState()
	first, err := Refresh(context.Background(), st, dir, RefreshOptions{
		Lang: "en", DataThrough: "2026-12-06", LedgerItems: extraPortraitLedger(), Now: nowFn, SkipModel: true,
	})
	if err != nil {
		t.Fatalf("first Refresh: %v", err)
	}
	firstSHA := extraPortraitFileSHA(t, dir)
	snap.Refresh = append(snap.Refresh, extraPortraitRefresh{Step: "first", Mode: first.Mode, BasisHash: first.BasisHash,
		FileSHA256: firstSHA, SameAsFirst: true})

	again, err := Refresh(context.Background(), st, dir, RefreshOptions{
		Lang: "en", DataThrough: "2026-12-06", LedgerItems: extraPortraitLedger(), Now: nowFn, SkipModel: true,
	})
	if err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	againSHA := extraPortraitFileSHA(t, dir)
	snap.Refresh = append(snap.Refresh, extraPortraitRefresh{Step: "early_return", Mode: again.Mode, BasisHash: again.BasisHash,
		FileSHA256: againSHA, SameAsFirst: againSHA == firstSHA})

	m := &extraPortraitModel{}
	withModel, err := Refresh(context.Background(), st, dir, RefreshOptions{
		Model: m, Lang: "en", DataThrough: "2026-12-06", LedgerItems: extraPortraitLedger(), Now: nowFn,
	})
	if err != nil {
		t.Fatalf("model Refresh: %v", err)
	}
	modelSHA := extraPortraitFileSHA(t, dir)
	snap.Refresh = append(snap.Refresh, extraPortraitRefresh{Step: "model", Mode: withModel.Mode, BasisHash: withModel.BasisHash,
		FileSHA256: modelSHA, SameAsFirst: modelSHA == firstSHA, Calls: m.calls})

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	emitOrCompareExtraPortraitBaseline(t, "portrait_extra", filepath.Join("testdata", "applicability_merge_portrait_extra_baseline.json"), got)
}
