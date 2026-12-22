package wire

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestV14RFC44LLMDecodeCardEndToEnd(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "extension", "examples", "assistant", "v14-llm-decode.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := ParseAssistantView(raw)
	if err != nil {
		t.Fatalf("ParseAssistantView rejected RFC 4.4 LLM Decode card: %v", err)
	}
	if err := CheckAssistantView(v); err != nil {
		t.Fatalf("CheckAssistantView rejected parsed RFC 4.4 card: %v", err)
	}
	if !HasV14Features(v) || !NeedsV14Fallback(v, 13) || NeedsV14Fallback(v, 14) {
		t.Fatalf("unexpected v14 fallback detection: has=%v need13=%v need14=%v",
			HasV14Features(v), NeedsV14Fallback(v, 13), NeedsV14Fallback(v, 14))
	}

	// Verify lossless JSON round-trip preserves DataModel, $expr bindings, DiagramNodes, and Action.ValueBindings.
	reencoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	var wantDoc, gotDoc any
	_ = json.Unmarshal(raw, &wantDoc)
	_ = json.Unmarshal(reencoded, &gotDoc)
	if !reflect.DeepEqual(wantDoc, gotDoc) {
		t.Fatalf("round-trip mismatch:\nwant: %s\n got: %s", raw, reencoded)
	}

	// Evaluate RFC 4.4 $expr bindings across Batch = 1, 32, 128, 256.
	stats := v.Sections[1].Items[0].Stats
	aiExpr := stats[0].Bindings["value"]
	toneExpr := stats[0].Bindings["tone"]
	utilExpr := stats[1].Bindings["value"]
	tputExpr := stats[2].Bindings["value"]
	selectedBatchExpr := v.Sections[3].Items[0].Action.ValueBindings["selected_batch"]

	cases := []struct {
		batch      float64
		wantAI     string
		wantTone   string
		wantUtil   string
		wantTput   string
		wantSelect string
	}{
		{1, "1.00 FLOP/B", "caution", "0.6%", "143", "1"},
		{32, "30.87 FLOP/B", "caution", "19.8%", "4410", "32"},
		{128, "111.67 FLOP/B", "caution", "71.6%", "15952", "128"},
		{256, "198.05 FLOP/B", "positive", "100.0%", "22286", "256"},
	}
	for _, tc := range cases {
		model := map[string]any{
			"batch":           tc.batch,
			"weights_gb":      14.0,
			"kv_gb_per_seq":   0.016,
			"flops_per_tok_g": 14.0,
			"peak_tflops":     312.0,
			"mem_bw_tbs":      2.0,
			"ridge_point":     156.0,
		}
		gotAI, err := EvalExpr(aiExpr, model)
		if err != nil || gotAI != tc.wantAI {
			t.Errorf("batch=%v AI: got (%v, %v), want %q", tc.batch, gotAI, err, tc.wantAI)
		}
		gotTone, err := EvalExpr(toneExpr, model)
		if err != nil || gotTone != tc.wantTone {
			t.Errorf("batch=%v tone: got (%v, %v), want %q", tc.batch, gotTone, err, tc.wantTone)
		}
		gotUtil, err := EvalExpr(utilExpr, model)
		if err != nil || gotUtil != tc.wantUtil {
			t.Errorf("batch=%v util: got (%v, %v), want %q", tc.batch, gotUtil, err, tc.wantUtil)
		}
		gotTput, err := EvalExpr(tputExpr, model)
		if err != nil || gotTput != tc.wantTput {
			t.Errorf("batch=%v throughput: got (%v, %v), want %q", tc.batch, gotTput, err, tc.wantTput)
		}
		gotSel, err := EvalExpr(selectedBatchExpr, model)
		if err != nil || gotSel != tc.wantSelect {
			t.Errorf("batch=%v selected_batch: got (%v, %v), want %q", tc.batch, gotSel, err, tc.wantSelect)
		}
	}
}

func TestV14ExprAll28OpsAndSafeDivByZero(t *testing.T) {
	if len(ExprOps) != 28 {
		t.Fatalf("expected exactly 28 ExprOps, got %d: %v", len(ExprOps), ExprOps)
	}
	model := map[string]any{
		"a":    10.0,
		"b":    3.0,
		"nums": []any{1.0, 2.0, 3.0},
		"mode": "fast",
	}
	tests := []struct {
		expr string
		want any
	}{
		{`{"$expr":["add",1,2,3]}`, 6.0},
		{`{"$expr":["sub",10,4]}`, 6.0},
		{`{"$expr":["mul",3,4]}`, 12.0},
		{`{"$expr":["div",10,2]}`, 5.0},
		{`{"$expr":["div",10,0]}`, nil}, // safe div-by-zero
		{`{"$expr":["mod",10,3]}`, 1.0},
		{`{"$expr":["mod",10,0]}`, nil}, // safe mod-by-zero
		{`{"$expr":["round",3.14159,2]}`, 3.14},
		{`{"$expr":["clamp",15,0,10]}`, 10.0},
		{`{"$expr":["min",5,2,9]}`, 2.0},
		{`{"$expr":["max",5,2,9]}`, 9.0},
		{`{"$expr":["eq",2,2]}`, true},
		{`{"$expr":["ne",2,3]}`, true},
		{`{"$expr":["lt",1,2]}`, true},
		{`{"$expr":["lte",2,2]}`, true},
		{`{"$expr":["gt",3,2]}`, true},
		{`{"$expr":["gte",3,3]}`, true},
		{`{"$expr":["and",true,true]}`, true},
		{`{"$expr":["or",false,true]}`, true},
		{`{"$expr":["not",false]}`, true},
		{`{"$expr":["if",true,"yes","no"]}`, "yes"},
		{`{"$expr":["fmt","a={0},b={1}",["get","a"],["get","b"]]}`, "a=10,b=3"},
		{`{"$expr":["concat","x","-","y"]}`, "x-y"},
		{`{"$expr":["fixed",1.2345,2]}`, "1.23"},
		{`{"$expr":["percent",0.256,1]}`, "25.6%"},
		{`{"$expr":["len",["get","nums"]]}`, 3.0},
		{`{"$expr":["index",["get","nums"],1]}`, 2.0},
		{`{"$expr":["lookup",["get","mode"],{"fast":"turbo","slow":"safe"},"default"]}`, "turbo"},
		{`{"$expr":["map",["get","nums"],["mul",["get","$item"],2]]}`, []any{2.0, 4.0, 6.0}},
	}
	for _, tc := range tests {
		got, err := EvalExpr(json.RawMessage(tc.expr), model)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", tc.expr, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.expr, got, tc.want)
		}
	}
}

func TestV14RejectsOversizedModelAndLimits(t *testing.T) {
	// 1. Oversized model (> 32 KB).
	big := fmt.Sprintf(`{"fallback":"f","model":{"k0":"%s","k1":"%s","k2":"%s","k3":"%s","k4":"%s","k5":"%s","k6":"%s","k7":"%s","k8":"%s","k9":"%s","k10":"%s","k11":"%s","k12":"%s","k13":"%s","k14":"%s","k15":"%s","k16":"%s"},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`,
		strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000),
		strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000),
		strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000),
		strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000), strings.Repeat("a", 2000),
		strings.Repeat("a", 2000))
	if _, err := ParseAssistantView([]byte(big)); err == nil {
		t.Fatal("expected oversized >32KB DataModel to be rejected")
	}

	// 2. Too many keys recursively (> 128).
	var kvs []string
	for i := range 65 {
		kvs = append(kvs, fmt.Sprintf(`"k%d":%d`, i, i))
	}
	var nested []string
	for i := range 65 {
		nested = append(nested, fmt.Sprintf(`"n%d":%d`, i, i))
	}
	tooManyKeys := fmt.Sprintf(`{"fallback":"f","model":{%s,"sub":{%s}},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`,
		strings.Join(kvs, ","), strings.Join(nested, ","))
	if _, err := ParseAssistantView([]byte(tooManyKeys)); err == nil {
		t.Fatal("expected >128 recursive keys in DataModel to be rejected")
	}

	// 3. Nesting depth > 4 (root=1, a=2, b=3, c=4, d=5).
	tooDeep := `{"fallback":"f","model":{"a":{"b":{"c":{"d":{"e":1}}}}},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`
	if _, err := ParseAssistantView([]byte(tooDeep)); err == nil {
		t.Fatal("expected depth 5 DataModel to be rejected")
	}

	// 4. Array length > 256.
	elems := strings.Repeat("1,", 256) + "1"
	tooLongArr := fmt.Sprintf(`{"fallback":"f","model":{"arr":[%s]},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`, elems)
	if _, err := ParseAssistantView([]byte(tooLongArr)); err == nil {
		t.Fatal("expected array length 257 in DataModel to be rejected")
	}

	// 5. Leaf string > 2000 chars.
	tooLongStr := fmt.Sprintf(`{"fallback":"f","model":{"s":"%s"},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`, strings.Repeat("x", 2001))
	if _, err := ParseAssistantView([]byte(tooLongStr)); err == nil {
		t.Fatal("expected >2000 char leaf string in DataModel to be rejected")
	}
}

func TestV14RejectsInvalidOpsDeepASTNestedMapAndPrototypeAttacks(t *testing.T) {
	// Invalid op.
	if err := CheckExprCall(json.RawMessage(`{"$expr":["eval","1+1"]}`)); err == nil {
		t.Fatal("expected non-allowlisted op eval to be rejected")
	}
	// Deep AST (> 8).
	deep := `{"$expr":["add",1,["add",1,["add",1,["add",1,["add",1,["add",1,["add",1,["add",1,["add",1,1]]]]]]]]]}`
	if err := CheckExprCall(json.RawMessage(deep)); err == nil {
		t.Fatal("expected AST depth > 8 to be rejected")
	}
	// Too many AST nodes (> 200).
	terms := make([]string, 0, 15)
	for range 15 {
		sub := make([]string, 0, 15)
		for range 15 {
			sub = append(sub, "1")
		}
		terms = append(terms, `["add",`+strings.Join(sub, ",")+`]`)
	}
	hugeAST := `{"$expr":["add",` + strings.Join(terms, ",") + `]}`
	if err := CheckExprCall(json.RawMessage(hugeAST)); err == nil {
		t.Fatal("expected AST > 200 nodes to be rejected")
	}
	// Nested map inside map.
	nestedMap := `{"$expr":["map",["get","a"],["map",["get","b"],["get","$item"]]]}`
	if err := CheckExprCall(json.RawMessage(nestedMap)); err == nil {
		t.Fatal("expected nested map to be rejected")
	}

	// Prototype-chain attacks across DataModel, $expr get, $expr lookup, Action.set, and ControlBar.bind.
	protoCases := []struct {
		name string
		raw  string
	}{
		{"model __proto__", `{"fallback":"f","model":{"__proto__":{"polluted":true}},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`},
		{"model constructor", `{"fallback":"f","model":{"a":{"constructor":"x"}},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`},
		{"model prototype", `{"fallback":"f","model":{"prototype":1},"sections":[{"items":[{"type":"text","text":"hi"}]}]}`},
		{"get __proto__", `{"fallback":"f","sections":[{"items":[{"type":"text","text":{"$expr":["get","__proto__"]}}]}]}`},
		{"get dotted constructor", `{"fallback":"f","sections":[{"items":[{"type":"text","text":{"$expr":["get","a.constructor"]}}]}]}`},
		{"lookup prototype", `{"fallback":"f","sections":[{"items":[{"type":"text","text":{"$expr":["lookup","x",{"prototype":"bad"}]}}]}]}`},
		{"action.set __proto__", `{"fallback":"f","sections":[{"items":[{"type":"button","title":"x","action":{"id":"a","set":{"__proto__":1}}}]}]}`},
		{"control_bar bind constructor", `{"fallback":"f","sections":[{"items":[{"type":"control_bar","kind":"pills","bind":"constructor","options":[{"label":"A","value":1},{"label":"B","value":2}]}]}]}`},
	}
	for _, tc := range protoCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseAssistantView([]byte(tc.raw)); err == nil {
				t.Fatalf("%s: expected prototype-chain payload to be rejected", tc.name)
			}
		})
	}
}

func TestV14RejectsBadActionsDiagramsAndControlBars(t *testing.T) {
	badCases := []struct {
		name string
		raw  string
	}{
		{"set with reply", `{"fallback":"f","sections":[{"items":[{"type":"button","title":"x","action":{"id":"a","reply":"hi","set":{"k":1}}}]}]}`},
		{"set with confirm", `{"fallback":"f","sections":[{"items":[{"type":"button","title":"x","action":{"id":"a","confirm":"sure?","set":{"k":1}}}]}]}`},
		{"set with submit", `{"fallback":"f","sections":[{"items":[{"type":"button","title":"x","action":{"id":"a","submit":true,"set":{"k":1}}}]}]}`},
		{"diagram script in d", `{"fallback":"f","sections":[{"items":[{"type":"diagram","alt":"a","view_box":[0,0,100,100],"nodes":[{"kind":"path","d":"M0 0 <script>alert(1)</script>"}]}]}]}`},
		{"diagram url in d", `{"fallback":"f","sections":[{"items":[{"type":"diagram","alt":"a","view_box":[0,0,100,100],"nodes":[{"kind":"path","d":"url(https://evil.example/x)"}]}]}]}`},
		{"diagram foreignObject in d", `{"fallback":"f","sections":[{"items":[{"type":"diagram","alt":"a","view_box":[0,0,100,100],"nodes":[{"kind":"path","d":"foreignObject"}]}]}]}`},
		{"diagram negative view_box width", `{"fallback":"f","sections":[{"items":[{"type":"diagram","alt":"a","view_box":[0,0,-10,100],"nodes":[{"kind":"rect","x":0,"y":0,"w":10,"h":10}]}]}]}`},
		{"control_bar slider step zero", `{"fallback":"f","sections":[{"items":[{"type":"control_bar","kind":"slider","bind":"x","min":0,"max":10,"step":0}]}]}]}`},
		{"control_bar slider min>=max", `{"fallback":"f","sections":[{"items":[{"type":"control_bar","kind":"slider","bind":"x","min":10,"max":10,"step":1}]}]}]}`},
		{"control_bar pills 1 option", `{"fallback":"f","sections":[{"items":[{"type":"control_bar","kind":"pills","bind":"x","options":[{"label":"Only","value":1}]}]}]}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseAssistantView([]byte(tc.raw)); err == nil {
				t.Fatalf("%s: expected invalid v14 view to be rejected", tc.name)
			}
		})
	}
}

func TestV14ExprEqNeUncomparableSlicesAndMaps(t *testing.T) {
	model := map[string]any{
		"arr1":  []any{1.0, 2.0, 3.0},
		"arr2":  []any{1, 2.0, 3},
		"arr3":  []any{1.0, 2.0, 4.0},
		"obj1":  map[string]any{"k": "v", "n": 1.0, "nested": []any{true, 2}},
		"obj2":  map[string]any{"k": "v", "n": 1, "nested": []any{true, 2.0}},
		"obj3":  map[string]any{"k": "other", "n": 1.0},
		"items": []any{1.0, 2.0},
	}
	tests := []struct {
		name string
		expr string
		want bool
	}{
		{"eq_same_slice", `{"$expr":["eq",["get","arr1"],["get","arr1"]]}`, true},
		{"eq_equal_slice_mixed_numbers", `{"$expr":["eq",["get","arr1"],["get","arr2"]]}`, true},
		{"eq_diff_slice", `{"$expr":["eq",["get","arr1"],["get","arr3"]]}`, false},
		{"ne_diff_slice", `{"$expr":["ne",["get","arr1"],["get","arr3"]]}`, true},
		{"ne_equal_slice", `{"$expr":["ne",["get","arr1"],["get","arr2"]]}`, false},
		{"eq_same_map", `{"$expr":["eq",["get","obj1"],["get","obj1"]]}`, true},
		{"eq_equal_map_nested", `{"$expr":["eq",["get","obj1"],["get","obj2"]]}`, true},
		{"eq_diff_map", `{"$expr":["eq",["get","obj1"],["get","obj3"]]}`, false},
		{"ne_diff_map", `{"$expr":["ne",["get","obj1"],["get","obj3"]]}`, true},
		{"eq_slice_vs_map", `{"$expr":["eq",["get","arr1"],["get","obj1"]]}`, false},
		{"eq_slice_vs_scalar", `{"$expr":["eq",["get","arr1"],"[1 2 3]"]}`, false},
		{"eq_map_expr_results", `{"$expr":["eq",["map",["get","items"],["mul",["get","$item"],2]],["map",["get","items"],["add",["get","$item"],["get","$item"]]]]}`, true},
		{"ne_map_expr_results", `{"$expr":["ne",["map",["get","items"],["mul",["get","$item"],2]],["get","items"]]}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			b, ok := got.(bool)
			if !ok || b != tc.want {
				t.Fatalf("got %#v, want %v", got, tc.want)
			}
		})
	}
}

func TestHasV14FeaturesNestedHolders(t *testing.T) {
	expr := json.RawMessage(`{"$expr":["get","status"]}`)
	boundBadge := func() *Badge {
		return &Badge{Bindings: map[string]json.RawMessage{"text": expr}}
	}
	setAct := func() *Action {
		return &Action{ID: "local", Set: &SetActionTarget{AdditionalProperties: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}}
	}
	boundAct := func() *Action {
		return &Action{ID: "act", ValueBindings: map[string]json.RawMessage{"v": expr}}
	}
	f := func(v float64) *float64 { return &v }

	plain := &View{
		Title: "Plain v13",
		Sections: []Section{{
			Items: []Component{
				{Type: ComponentHeader, Title: "H", Badges: []Badge{{Text: "ok"}}},
				{Type: ComponentGrid, Tiles: []Tile{{Title: "T", Badge: &Badge{Text: "ok"}}}},
			},
		}},
	}
	if HasV14Features(plain) || NeedsV14Fallback(plain, 13) {
		t.Fatal("expected plain v13 view to report HasV14Features=false")
	}

	cases := []struct {
		name string
		view *View
	}{
		{
			name: "header_badges",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentHeader, Title: "H", Badges: []Badge{{Bindings: map[string]json.RawMessage{"text": expr}}},
			}}}}},
		},
		{
			name: "tile_badge",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGrid, Tiles: []Tile{{Title: "T", Badge: boundBadge()}},
			}}}}},
		},
		{
			name: "tile_action_set",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGrid, Tiles: []Tile{{Title: "T", Action: setAct()}},
			}}}}},
		},
		{
			name: "tile_control_value_bindings",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGrid, Tiles: []Tile{{Key: "t1", Title: "T", Control: &RowControl{Kind: RowControlKindSwitch, Name: "sw", Action: *boundAct()}}},
			}}}}},
		},
		{
			name: "tile_row_actions_set",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGrid, Tiles: []Tile{{Title: "T", Actions: []RowAction{{Title: "Set", Action: *setAct()}}}},
			}}}}},
		},
		{
			name: "graph_node_badge",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGraph, Nodes: []GraphNode{{ID: "n1", Title: "N1", Badge: boundBadge()}},
			}}}}},
		},
		{
			name: "graph_node_action",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentGraph, Nodes: []GraphNode{{ID: "n1", Title: "N1", Action: setAct()}},
			}}}}},
		},
		{
			name: "scene_pin_action",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentScene, Pins: []ScenePin{{ID: "p1", At: []float64{0, 0}, Label: "L", Action: setAct()}},
			}}}}},
		},
		{
			name: "map_marker_action",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentMap, Markers: []MapMarker{{ID: "m1", Lat: f(0), Lon: f(0), Label: "M", Action: boundAct()}},
			}}}}},
		},
		{
			name: "crumb_action",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentBreadcrumb, Crumbs: []Crumb{{Title: "C", Action: setAct()}},
			}}}}},
		},
		{
			name: "tree_entry_badge",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentFileTree, Entries: []TreeEntry{{Path: "a.go", Badge: boundBadge()}},
			}}}}},
		},
		{
			name: "comment_badge",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentCommentThread, Comments: []Comment{{Author: "a", Badge: boundBadge()}},
			}}}}},
		},
		{
			name: "diff_thread_comment_badge",
			view: &View{Sections: []Section{{Items: []Component{{
				Type: ComponentDiff, Threads: []Thread{{Side: DiffSideNew, Line: 1, Comments: []Comment{{Author: "a", Badge: boundBadge()}}}},
			}}}}},
		},
		{
			name: "nested_view_pages_tile_badge",
			view: &View{
				Sections: []Section{{Items: []Component{{Type: ComponentText, Text: "root"}}}},
				Pages: map[string]View{
					"detail": {Sections: []Section{{Items: []Component{{
						Type: ComponentGrid, Tiles: []Tile{{Title: "T", Badge: boundBadge()}},
					}}}}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !HasV14Features(tc.view) {
				t.Fatalf("%s: expected HasV14Features=true", tc.name)
			}
			if !NeedsV14Fallback(tc.view, 13) {
				t.Fatalf("%s: expected NeedsV14Fallback(v, 13)=true", tc.name)
			}
			if NeedsV14Fallback(tc.view, 14) {
				t.Fatalf("%s: expected NeedsV14Fallback(v, 14)=false", tc.name)
			}
		})
	}
}

func TestV14ExprFmtSinglePassNoRescanOrAmplification(t *testing.T) {
	model := map[string]any{
		"note":  "see {1}",
		"other": "secret",
	}
	tests := []struct {
		name string
		expr string
		want string
	}{
		{
			name: "literal placeholder in substituted value",
			expr: `{"$expr":["fmt","{0}: {1}",["get","note"],["get","other"]]}`,
			want: "see {1}: secret",
		},
		{
			name: "swapped placeholders",
			expr: `{"$expr":["fmt","{0} {1}","{1}","{0}"]}`,
			want: "{1} {0}",
		},
		{
			name: "chained placeholders do not amplify exponentially",
			expr: `{"$expr":["fmt","{0}{0}{0}{0}","{1}{1}{1}{1}","{2}{2}{2}{2}","{3}{3}{3}{3}","{4}{4}{4}{4}","0123456789"]}`,
			want: strings.Repeat("{1}", 16),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if err != nil {
				t.Fatalf("EvalExpr failed: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q (len=%d), want %q (len=%d)", got, len(fmt.Sprint(got)), tc.want, len(tc.want))
			}
		})
	}
}

func TestV14ExprStringOutputBoundsAndPercentOverflow(t *testing.T) {
	t.Run("nested_fmt_amplification_rejected", func(t *testing.T) {
		// Depth 5, 11 AST nodes, valid schema: 10^5 * 10 = 1 MB without an output cap.
		expr := `{"$expr":["fmt","{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}",` +
			`["fmt","{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}",` +
			`["fmt","{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}",` +
			`["fmt","{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}",` +
			`["fmt","{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}","0123456789"]]]]]}`
		if err := CheckExprNode(json.RawMessage(expr)); err != nil {
			t.Fatalf("test setup: expression must be schema-valid: %v", err)
		}
		got, err := EvalExpr(json.RawMessage(expr), nil)
		if err == nil {
			t.Fatalf("expected nested fmt exceeding %d bytes to fail, got len=%d", DataModelBytesMost, len(fmt.Sprint(got)))
		}
	})

	t.Run("unbounded_concat_rejected", func(t *testing.T) {
		chunk := strings.Repeat("a", DataModelStringMost)
		model := map[string]any{"s": chunk}
		// Two nested concats yielding 20 * 2000 = 40,000 bytes (> DataModelBytesMost = 32,768).
		ten := `["concat",["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"]]`
		expr := `{"$expr":["concat",` + ten + `,` + ten + `]}`
		if err := CheckExprNode(json.RawMessage(expr)); err != nil {
			t.Fatalf("test setup: expression must be schema-valid: %v", err)
		}
		got, err := EvalExpr(json.RawMessage(expr), model)
		if err == nil {
			t.Fatalf("expected concat exceeding %d bytes to fail, got len=%d", DataModelBytesMost, len(fmt.Sprint(got)))
		}
	})

	t.Run("fmt_placeholder_edge_cases", func(t *testing.T) {
		// Verify exact single-pass placeholder matching: double-digit index, leading-zero literal, unclosed brace, unknown index.
		expr := `{"$expr":["fmt","{0} {00} {10} {15} {x} { {0","a0","a1","a2","a3","a4","a5","a6","a7","a8","a9","a10"]}`
		got, err := EvalExpr(json.RawMessage(expr), nil)
		if err != nil {
			t.Fatalf("EvalExpr failed: %v", err)
		}
		want := "a0 {00} a10 {15} {x} { {0"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("percent_overflow_returns_empty", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			expr string
		}{
			{"positive_overflow", `{"$expr":["percent",1e308,1]}`},
			{"negative_overflow", `{"$expr":["percent",-1e308,2]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := EvalExpr(json.RawMessage(tc.expr), nil)
				if err != nil {
					t.Fatalf("EvalExpr failed: %v", err)
				}
				if got != "" {
					t.Fatalf("got %q, want empty string on percent overflow", got)
				}
			})
		}
	})
}

func TestV14ExprNumericTruthinessNormalizationAndArrayIndex(t *testing.T) {
	model := map[string]any{
		"int_nonzero":     5,
		"int_zero":        0,
		"int64_nonzero":   int64(7),
		"int64_zero":      int64(0),
		"num_nonzero":     json.Number("3"),
		"num_zero":        json.Number("0"),
		"num_overflow":    json.Number("1e999"),
		"nums":            []any{json.Number("5"), json.Number("0"), json.Number("1e999")},
		"arr":             []any{"a", "b", "c"},
		"idx_int":         1,
		"idx_int64":       int64(2),
		"idx_num":         json.Number("1"),
		"lookup_overflow": map[string]any{"big": json.Number("1e999")},
	}
	tests := []struct {
		name string
		expr string
		want any
	}{
		{"if_int_nonzero", `{"$expr":["if",["get","int_nonzero"],"yes","no"]}`, "yes"},
		{"if_int_zero", `{"$expr":["if",["get","int_zero"],"yes","no"]}`, "no"},
		{"if_int64_nonzero", `{"$expr":["if",["get","int64_nonzero"],"yes","no"]}`, "yes"},
		{"if_int64_zero", `{"$expr":["if",["get","int64_zero"],"yes","no"]}`, "no"},
		{"if_index_json_number_nonzero", `{"$expr":["if",["index",["get","nums"],0],"yes","no"]}`, "yes"},
		{"if_index_json_number_zero", `{"$expr":["if",["index",["get","nums"],1],"yes","no"]}`, "no"},
		{"and_int_nonzero", `{"$expr":["and",["get","int_nonzero"],["get","int64_nonzero"]]}`, true},
		{"or_int_nonzero", `{"$expr":["or",["get","int_zero"],["get","int_nonzero"]]}`, true},
		{"not_int_nonzero", `{"$expr":["not",["get","int_nonzero"]]}`, false},
		{"not_int_zero", `{"$expr":["not",["get","int_zero"]]}`, true},
		{"map_if_item_json_number", `{"$expr":["map",["get","nums"],["if",["get","$item"],"truthy","falsy"]]}`, []any{"truthy", "falsy", "falsy"}},
		{"map_item_normalizes_json_number", `{"$expr":["map",["get","nums"],["get","$item"]]}`, []any{5.0, 0.0, nil}},
		{"index_normalizes_json_number", `{"$expr":["index",["get","nums"],0]}`, 5.0},
		{"index_overflow_json_number_is_nil", `{"$expr":["index",["get","nums"],2]}`, nil},
		{"get_overflow_json_number_is_nil", `{"$expr":["get","num_overflow"]}`, nil},
		{"lookup_overflow_json_number_is_nil", `{"$expr":["lookup","big",["get","lookup_overflow"]]}`, nil},
		{"get_array_by_int_index", `{"$expr":["get","arr",["get","idx_int"]]}`, "b"},
		{"get_array_by_int64_index", `{"$expr":["get","arr",["get","idx_int64"]]}`, "c"},
		{"get_array_by_json_number_index", `{"$expr":["get","arr",["get","idx_num"]]}`, "b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v (%T), want %#v (%T)", got, got, tc.want, tc.want)
			}
		})
	}
}
