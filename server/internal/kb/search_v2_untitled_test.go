package kb

import (
	"strings"
	"testing"
)

func TestHybridFilteredUntitled(t *testing.T) {
	for _, pad := range []string{"", strings.Repeat("x", 65537)} {
		e, dir := tierTestEngine(t)
		writeTestLexicon(t, e, `{"version":1,"equivalents":[["driftwood","larch"]]}`)
		for id, title := range map[string]string{"blank": "  ", "named": "timber"} {
			tierWrite(t, dir, "docs/"+id+".json", "{\n\"id\":\""+id+"\",\n\"title\":\""+title+"\",\n\"source\":\"withheld"+pad+"\",\n\"note\":\"larch glade\"\n}")
		}
		hide := func(line string) bool { return strings.Contains(line, "withheld") }
		for _, q := range []string{"larch", "larch glade", "driftwood", "larch absentword"} {
			e.AliasExpand = q == "driftwood"
			for range 2 {
				text, n, _, cut, expanded := e.SearchCoverage(q, KindDoc, false, 10, nil, hide)
				if n != 1 || cut || expanded != (q == "driftwood") || strings.Contains(text, "blank") || !strings.Contains(text, "docs/named.json") || strings.Contains(text, "withheld") {
					t.Errorf("padding=%d query=%q n=%d cut=%v alias=%v text=%.300s", len(pad), q, n, cut, expanded, text)
				}
				groups := e.SearchTieredResults(q, KindDoc, false, 10, nil, hide)
				if len(groups) != 1 || groups[0].Entry.ID != "named" || groups[0].Count != 1 || len(groups[0].Hits) != 1 || groups[0].Hits[0].Path != "docs/named.json" {
					t.Errorf("padding=%d query=%q groups=%+v", len(pad), q, groups)
				}
			}
		}
	}
}
