package office

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestColNumberBounds(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		// Valid OOXML boundaries (A=1..XFD=16384).
		{"A", 1},
		{"Z", 26},
		{"AA", 27},
		{"AZ", 52},
		{"BA", 53},
		{"ZZ", 702},
		{"AAA", 703},
		{"ALL", 1000},
		{"XFC", maxCols - 1},
		{"XFD", maxCols},

		// Past OOXML max column (XFD = 16384) or int64 overflow candidates.
		{"XFE", 0},
		{"XGA", 0},
		{"ZZZ", 0},
		{"AAAA", 0},
		{"AAAAAAA", 0},
		{"AAAAAAA1", 0},
		{strings.Repeat("A", 16), 0},
		{strings.Repeat("Z", 32), 0},
		{strings.Repeat("A", 1024), 0},

		// Empty and non-A..Z characters.
		{"", 0},
		{"a", 0},
		{"A1", 0},
		{"$A", 0},
		{"@", 0},
		{"[", 0},
		{"A B", 0},
		{"中", 0},
	}
	for _, tc := range cases {
		if got := colNumber(tc.in); got != tc.want {
			t.Errorf("colNumber(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func makeMinimalXlsx(t *testing.T, sheetXML string, shared []string) []byte {
	t.Helper()
	entries := map[string]string{
		"xl/workbook.xml": `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ` +
			`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Sheet1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/>` +
			`</Relationships>`,
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
			`<sheetData>` + sheetXML + `</sheetData></worksheet>`,
	}
	if len(shared) > 0 {
		var sst strings.Builder
		sst.WriteString(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
		for _, s := range shared {
			sst.WriteString(`<si><t>` + esc(s) + `</t></si>`)
		}
		sst.WriteString(`</sst>`)
		entries["xl/sharedStrings.xml"] = sst.String()
	}
	return makeZip(t, entries)
}

func openZipParts(t *testing.T, data []byte) map[string]*zip.File {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}
	return files
}

type checkedXlsxSheetReport struct {
	FirstRow []any   `json:"first_row"`
	Range    string  `json:"range"`
	Cells    float64 `json:"cells"`
}

func checkedXlsxSheet(t *testing.T, data []byte) checkedXlsxSheetReport {
	t.Helper()
	raw, err := json.Marshal(check(t, data, ".xlsx"))
	if err != nil {
		t.Fatalf("marshal check result: %v", err)
	}
	var report struct {
		Sheets []checkedXlsxSheetReport `json:"sheets"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("unmarshal check result: %v", err)
	}
	if len(report.Sheets) != 1 {
		t.Fatalf("got %d sheets, want 1", len(report.Sheets))
	}
	return report.Sheets[0]
}

func TestCheckSheetOutOfRangeColumnCoordsNoOOM(t *testing.T) {
	t.Run("malformed and overflow refs alongside valid cells", func(t *testing.T) {
		sheetXML := `<row r="1">` +
			`<c r="A1" t="inlineStr"><is><t>Title</t></is></c>` +
			`<c r="AAAAAAA1"><v>boom</v></c>` +
			`<c r="XFE1"><v>oob</v></c>` +
			`<c r="` + strings.Repeat("A", 20) + `1"><v>wrap</v></c>` +
			`<c r="B1" t="inlineStr"><is><t>Count</t></is></c>` +
			`</row>` +
			`<row r="2"><c r="B2"><v>42</v></c></row>`
		data := makeMinimalXlsx(t, sheetXML, nil)

		// Direct checkSheet invocation on in-memory zip.
		direct, err := checkSheet(openZipParts(t, data), "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("checkSheet: %v", err)
		}
		gotRow, ok := direct["first_row"].([]string)
		if !ok || fmt.Sprint(gotRow) != "[Title Count]" {
			t.Fatalf("direct first_row = %#v, want [Title Count]", direct["first_row"])
		}
		if direct["range"] != "A1:B2" || direct["cells"] != 6 {
			t.Fatalf("direct info = %#v, want range=A1:B2 cells=6", direct)
		}

		// End-to-end Check invocation.
		s := checkedXlsxSheet(t, data)
		if fmt.Sprint(s.FirstRow) != "[Title Count]" || s.Range != "A1:B2" || s.Cells != 6 {
			t.Fatalf("Check sheet = %#v", s)
		}
	})

	t.Run("only out-of-range refs", func(t *testing.T) {
		sheetXML := `<row r="1">` +
			`<c r="AAAAAAA1"><v>boom</v></c>` +
			`<c r="XFE1"><v>oob</v></c>` +
			`<c r="$XFE$1"><v>abs</v></c>` +
			`</row>`
		data := makeMinimalXlsx(t, sheetXML, nil)

		direct, err := checkSheet(openZipParts(t, data), "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("checkSheet: %v", err)
		}
		if gotRow, _ := direct["first_row"].([]string); len(gotRow) != 0 {
			t.Fatalf("first_row = %#v, want empty", gotRow)
		}
		if _, hasRange := direct["range"]; hasRange {
			t.Fatalf("unexpected range: %v", direct["range"])
		}
		if direct["cells"] != 3 {
			t.Fatalf("cells = %v, want 3", direct["cells"])
		}
	})

	t.Run("invalid explicit ref does not reset implicit column cursor", func(t *testing.T) {
		sheetXML := `<row r="1">` +
			`<c r="A1" t="inlineStr"><is><t>Keep</t></is></c>` +
			`<c r="XFE1"><v>bad</v></c>` +
			`<c t="inlineStr"><is><t>Implicit</t></is></c>` +
			`</row>`
		data := makeMinimalXlsx(t, sheetXML, nil)

		direct, err := checkSheet(openZipParts(t, data), "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("checkSheet: %v", err)
		}
		gotRow := direct["first_row"].([]string)
		if fmt.Sprint(gotRow) != "[Keep  Implicit]" || direct["range"] != "A1:C1" {
			t.Fatalf("got first_row=%q range=%v, want [Keep \"\" Implicit] A1:C1", gotRow, direct["range"])
		}
	})

	t.Run("implicit cell past XFD is ignored", func(t *testing.T) {
		sheetXML := `<row r="1">` +
			`<c r="A1" t="inlineStr"><is><t>Start</t></is></c>` +
			`<c r="XFD1"><v>Max</v></c>` +
			`<c><v>PastMax</v></c>` +
			`</row>`
		data := makeMinimalXlsx(t, sheetXML, nil)

		direct, err := checkSheet(openZipParts(t, data), "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("checkSheet: %v", err)
		}
		if direct["range"] != "A1:XFD1" {
			t.Fatalf("range = %v, want A1:XFD1", direct["range"])
		}
		gotRow := direct["first_row"].([]string)
		wantTail := fmt.Sprintf("…（还有 %d 个）", maxCols-firstRowLimit)
		if len(gotRow) != firstRowLimit+1 || gotRow[0] != "Start" || gotRow[firstRowLimit] != wantTail {
			t.Fatalf("first_row len=%d [0]=%q [last]=%q", len(gotRow), gotRow[0], gotRow[len(gotRow)-1])
		}
	})
}

func TestCheckSheetValidWideHeaderSummaryPreserved(t *testing.T) {
	t.Run("exact 30 columns has no ellipsis", func(t *testing.T) {
		var row strings.Builder
		row.WriteString(`<row r="1">`)
		for i := range firstRowLimit {
			fmt.Fprintf(&row, `<c r="%s" t="inlineStr"><is><t>H%d</t></is></c>`, cellRef(i, 0), i+1)
		}
		row.WriteString(`</row>`)
		data := makeMinimalXlsx(t, row.String(), nil)

		s := checkedXlsxSheet(t, data)
		if s.Range != "A1:AD1" {
			t.Fatalf("range = %v, want A1:AD1", s.Range)
		}
		got := s.FirstRow
		if len(got) != firstRowLimit || got[0] != "H1" || got[firstRowLimit-1] != "H30" {
			t.Fatalf("first_row len=%d [0]=%v [29]=%v", len(got), got[0], got[len(got)-1])
		}
	})

	t.Run("dense 35 columns keeps first 30 and remaining count", func(t *testing.T) {
		var row strings.Builder
		row.WriteString(`<row r="1">`)
		for i := range 35 {
			fmt.Fprintf(&row, `<c r="%s" t="inlineStr"><is><t>C%d</t></is></c>`, cellRef(i, 0), i+1)
		}
		row.WriteString(`</row>`)
		data := makeMinimalXlsx(t, row.String(), nil)

		s := checkedXlsxSheet(t, data)
		if s.Range != "A1:AI1" {
			t.Fatalf("range = %v, want A1:AI1", s.Range)
		}
		got := s.FirstRow
		if len(got) != firstRowLimit+1 || got[0] != "C1" || got[firstRowLimit-1] != "C30" || got[firstRowLimit] != "…（还有 5 个）" {
			t.Fatalf("first_row = %v", got)
		}
	})

	t.Run("wide 1000-column sheet preserves dense and sparse summary", func(t *testing.T) {
		// Dense cols 1..1000 via shared strings for cols 1..30 and inline values beyond.
		var row strings.Builder
		row.WriteString(`<row r="1">`)
		for i := range 1000 {
			fmt.Fprintf(&row, `<c r="%s"><v>%d</v></c>`, cellRef(i, 0), i+1)
		}
		row.WriteString(`</row>`)
		denseData := makeMinimalXlsx(t, row.String(), nil)

		denseDirect, err := checkSheet(openZipParts(t, denseData), "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("dense checkSheet: %v", err)
		}
		denseRow := denseDirect["first_row"].([]string)
		if denseDirect["range"] != "A1:ALL1" || len(denseRow) != firstRowLimit+1 ||
			denseRow[0] != "1" || denseRow[29] != "30" || denseRow[30] != "…（还有 970 个）" {
			t.Fatalf("dense = range:%v first_row:%v", denseDirect["range"], denseRow)
		}

		// Sparse out-of-order: ALL1 (col 1000) appears before A1 and C1.
		sparseXML := `<row r="1">` +
			`<c r="ALL1" t="s"><v>1</v></c>` +
			`<c r="C1" t="inlineStr"><is><t>Gamma</t></is></c>` +
			`<c r="A1" t="s"><v>0</v></c>` +
			`</row>`
		sparseData := makeMinimalXlsx(t, sparseXML, []string{"Alpha", "Far"})
		s := checkedXlsxSheet(t, sparseData)
		got := s.FirstRow
		if s.Range != "A1:ALL1" || len(got) != firstRowLimit+1 ||
			got[0] != "Alpha" || got[1] != "" || got[2] != "Gamma" || got[29] != "" || got[30] != "…（还有 970 个）" {
			t.Fatalf("sparse = range:%v first_row:%v", s.Range, got)
		}
	})

	t.Run("sparse XFD1 stays bounded and accurate", func(t *testing.T) {
		sheetXML := `<row r="1">` +
			`<c r="A1" t="inlineStr"><is><t>Head</t></is></c>` +
			`<c r="$XFD$1"><v>Tail</v></c>` +
			`</row>`
		data := makeMinimalXlsx(t, sheetXML, nil)
		files := openZipParts(t, data)

		direct, err := checkSheet(files, "xl/worksheets/sheet1.xml", nil)
		if err != nil {
			t.Fatalf("checkSheet: %v", err)
		}
		gotRow := direct["first_row"].([]string)
		wantTail := fmt.Sprintf("…（还有 %d 个）", maxCols-firstRowLimit)
		if direct["range"] != "A1:XFD1" || len(gotRow) != firstRowLimit+1 ||
			gotRow[0] != "Head" || gotRow[1] != "" || gotRow[29] != "" || gotRow[30] != wantTail {
			t.Fatalf("XFD1 = range:%v first_row:%q", direct["range"], gotRow)
		}
		if cap(gotRow) > firstRowLimit+4 {
			t.Fatalf("XFD1 first_row backing capacity = %d, expected bounded near %d", cap(gotRow), firstRowLimit+1)
		}

		// Verify sparse high-column parsing does not allocate a 16,384-element row slice (~512 KiB)
		// compared to an otherwise identical narrow two-cell sheet.
		narrowData := makeMinimalXlsx(t, `<row r="1"><c r="A1" t="inlineStr"><is><t>Head</t></is></c><c r="B1"><v>Tail</v></c></row>`, nil)
		narrowFiles := openZipParts(t, narrowData)
		measure := func(parts map[string]*zip.File) uint64 {
			const runs = 16
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range runs {
				if _, err := checkSheet(parts, "xl/worksheets/sheet1.xml", nil); err != nil {
					t.Fatalf("checkSheet: %v", err)
				}
			}
			runtime.ReadMemStats(&after)
			return (after.TotalAlloc - before.TotalAlloc) / runs
		}
		narrowBytes := measure(narrowFiles)
		xfdBytes := measure(files)
		if xfdBytes > narrowBytes+64*1024 {
			t.Fatalf("XFD1 checkSheet allocated %d B/op vs narrow %d B/op (delta > 64 KiB)", xfdBytes, narrowBytes)
		}
	})
}
