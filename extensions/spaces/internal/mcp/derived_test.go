package mcp

import (
	"fmt"
	"testing"
)

func TestQueryDerivedValuesAfterTransition(t *testing.T) {
	st := &memStore{}
	s := start(t, st)
	defer s.finish()
	s.done("space_write", `{"template":"project"}`)
	s.done("type_write", `{"merge":true,"type":{"key":"task","props":[{"key":"needs_attention","name":"Review","kind":"text"}]}}`)
	written := s.done("entity_write", `{"entities":[`+
		`{"type":"goal","title":"Release"},`+
		`{"type":"task","title":"Test","status":"进行中","values":{"goal":"Release","due":"2026-11-10","needs_attention":"manual"}},`+
		`{"type":"task","title":"Build","status":"完成","values":{"goal":"Release"}},`+
		`{"type":"task","title":"Skip","status":"取消","values":{"goal":"Release"}}]}`)
	goal := get(t, written, "entities", 0, "id")
	task := get(t, written, "entities", 1, "id")

	check := func(phase string, progress float64) {
		t.Helper()
		before := string(st.data)
		q := s.done("query", fmt.Sprintf(`{"type":"task","where":[{"field":"phase","op":"eq","value":%q},`+
			`{"field":"needs_attention","op":"eq","value":"manual"}]}`, phase))
		e := asMap(t, get(t, q, "entities", 0))
		if get(t, q, "total") != float64(1) || e["id"] != task || e["phase"] != phase || get(t, e, "values", "needs_attention") != "manual" {
			t.Errorf("query for %s with a user-defined needs_attention = %v", phase, q)
		}
		// Dropped tasks count as backlinks but are excluded from percent_done.
		g := s.done("query", fmt.Sprintf(`{"id":%q}`, goal))
		values := asMap(t, get(t, g, "entities", 0, "values"))
		if values["tasks"] != float64(3) || values["progress"] != progress {
			t.Errorf("goal after %s = %v, want 3 tasks and progress %v", phase, values, progress)
		}
		if string(st.data) != before {
			t.Error("query changed the stored records")
		}
	}
	check("doing", 0.5)
	s.done("entity_write", fmt.Sprintf(`{"id":%q,"status":"完成"}`, task))
	check("done", 1)
}
