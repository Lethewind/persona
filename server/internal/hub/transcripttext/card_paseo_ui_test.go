package transcripttext

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// paseoCards is the persona-view blocks md now holds, each checked as the apps check one.
func paseoCards(t *testing.T, md string) []*wire.View {
	t.Helper()
	var out []*wire.View
	for _, blk := range wire.AssistantViewBlocks(md) {
		if blk.Language != "persona-view" {
			continue
		}
		v, err := blk.Parse()
		if err != nil {
			t.Fatalf("block %d: %v\n%s", blk.Index, err, blk.Raw)
		}
		out = append(out, v)
	}
	return out
}

func onlyItem(t *testing.T, v *wire.View) wire.Component {
	t.Helper()
	if len(v.Sections) != 1 || len(v.Sections[0].Items) == 0 {
		t.Fatalf("sections = %+v", v.Sections)
	}
	return v.Sections[0].Items[0]
}

func TestPaseoUITableBecomesATableCard(t *testing.T) {
	md := "Two features are still off.\n\n```paseo-ui\n" + `{
  "type": "table",
  "title": "尚未开启或未配置完整的功能",
  "columns": ["功能", "当前状态"],
  "rows": [
    ["Inbox AI 分身、助手自动代答", "关闭"],
    ["独立 reviewer Agent", "未配置"]
  ],
  "caption": "跨机器新建 Agent 时，还要看目标机器的启动器配置。"
}` + "\n```\n\nThe rest is on."
	got := ConvertPaseoUI(i18n.ZhHans, md)
	if strings.Contains(got, "paseo-ui") || !strings.HasPrefix(got, "Two features are still off.\n\n```persona-view\n") || !strings.HasSuffix(got, "```\n\nThe rest is on.") {
		t.Fatalf("text = %q", got)
	}
	cards := paseoCards(t, got)
	if len(cards) != 1 {
		t.Fatalf("cards = %d", len(cards))
	}
	v := cards[0]
	if v.Sections[0].Title != "尚未开启或未配置完整的功能" {
		t.Fatalf("title = %q", v.Sections[0].Title)
	}
	table := onlyItem(t, v)
	if table.Type != wire.ComponentTable || len(table.Columns) != 2 || table.Columns[0].Title != "功能" || len(table.Rows) != 2 ||
		table.Rows[1][1] != "未配置" || table.Caption != "跨机器新建 Agent 时，还要看目标机器的启动器配置。" {
		t.Fatalf("table = %+v", table)
	}
	if !strings.Contains(v.Fallback, "独立 reviewer Agent · 未配置") || !strings.HasPrefix(v.Fallback, "尚未开启或未配置完整的功能\n") {
		t.Fatalf("fallback = %q", v.Fallback)
	}
}

func TestPaseoUITableRowsAsObjectsFooterAlignAndLimits(t *testing.T) {
	var cols []string
	row := map[string]any{}
	for i := range 10 {
		c := string(rune('A' + i))
		cols = append(cols, c)
		row[c] = i
	}
	rows := make([]any, 120)
	for i := range rows {
		rows[i] = row
	}
	raw, _ := json.Marshal(map[string]any{"type": "table", "columns": cols, "rows": rows, "footer": []any{"Sum"}})
	v := paseoUIView(i18n.En, raw)
	table := onlyItem(t, v)
	if len(table.Columns) != 8 || len(table.Rows) != 100 || table.Rows[0][2] != "2" || table.Columns[1].Align != wire.TableAlignEnd {
		t.Fatalf("table = %d columns, %d rows, %+v", len(table.Columns), len(table.Rows), table.Columns[1])
	}
	if table.Caption != "Showing 8 of 10 columns\nShowing the first 100 of 121 rows" {
		t.Fatalf("caption = %q", table.Caption)
	}
	if err := wire.CheckAssistantView(v); err != nil {
		t.Fatal(err)
	}

	v = paseoUIView(i18n.En, json.RawMessage(`{"type":"table","columns":["Region",{"label":"Income","align":"left"},"Δ"],
		"rows":[["East",1280,"+18%"],{"Region":"South","Income":960,"Δ":"n/a"}],"footer":["Total",2240,"+14%"]}`))
	table = onlyItem(t, v)
	if table.Columns[0].Align != "" || table.Columns[1].Align != wire.TableAlignStart || table.Columns[2].Align != "" ||
		len(table.Rows) != 3 || table.Rows[1][1] != "960" || table.Rows[2][0] != "Total" {
		t.Fatalf("table = %+v", table)
	}
}

func TestPaseoUICharts(t *testing.T) {
	v := paseoUIView(i18n.En, json.RawMessage(`{ "type": "bar", "title": "Income", "unit": "k", "data": [
  { "label": "Online", "value": 120 }, { "label": "Store", "value": "86" }, { "label": "Agents", "value": 45, "tone": "green" } ] }`))
	chart := onlyItem(t, v)
	if chart.Type != wire.ComponentChart || chart.Kind != wire.ChartKindBar || chart.Unit != "k" || len(chart.Series) != 1 ||
		len(chart.Series[0].Points) != 3 || chart.Series[0].Points[1].Value != 86 || chart.Series[0].Points[1].Display != "86" {
		t.Fatalf("chart = %+v", chart)
	}
	if v.Fallback != "Income\nOnline 120 k, Store 86, Agents 45 k" {
		t.Fatalf("fallback = %q", v.Fallback)
	}

	// Several series, one left out past four; a null leaves its point out of every series; no names get numbers.
	v = paseoUIView(i18n.En, json.RawMessage(`{ "type": "line", "categories": ["Mon","Tue","Wed"], "area": true,
  "series": [{"values":[1,2,3]},{"values":[4,null,6],"tone":"danger"},{"values":[1,1,1]},{"values":[2,2,2]},{"values":[3,3,3]}] }`))
	chart = onlyItem(t, v)
	if chart.Kind != wire.ChartKindArea || len(chart.Series) != 4 || chart.Series[0].Name != "Series 1" || chart.Series[1].Tone != wire.ToneDanger ||
		len(chart.Series[0].Points) != 2 || chart.Series[0].Points[1].Label != "Wed" || chart.Detail != "Showing 4 of 5 series" {
		t.Fatalf("chart = %+v", chart)
	}
	if err := wire.CheckAssistantView(v); err != nil {
		t.Fatal(err)
	}
}

func TestPaseoUIPieAndDonut(t *testing.T) {
	var data []string
	for i := range 10 {
		data = append(data, `{"label":"s`+string(rune('0'+i))+`","value":1}`)
	}
	v := paseoUIView(i18n.En, json.RawMessage(`{"type":"donut","center":{"value":"312","label":"tickets"},"data":[`+strings.Join(data, ",")+`]}`))
	chart := onlyItem(t, v)
	points := chart.Series[0].Points
	if chart.Kind != wire.ChartKindDonut || chart.Center != "312 tickets" || len(points) != 8 || points[7].Label != "Other" || points[7].Value != 3 {
		t.Fatalf("chart = %+v", chart)
	}
	if err := wire.CheckAssistantView(v); err != nil {
		t.Fatal(err)
	}
	if v := paseoUIView(i18n.En, json.RawMessage(`{"type":"pie","data":[{"label":"a","value":-1},{"label":"b","value":2}]}`)); v != nil {
		t.Fatalf("a negative slice = %+v", v)
	}
	if row := onlyItem(t, paseoUIView(i18n.En, json.RawMessage(`{"type":"pie","data":[{"label":"All","value":5}]}`))); row.Type != wire.ComponentRow || row.Value != "5" {
		t.Fatalf("one slice = %+v", row)
	}
}

func TestPaseoUIStatsProgressChecklistStepsButtons(t *testing.T) {
	v := paseoUIView(i18n.En, json.RawMessage(`{ "type": "stat", "items": [
  { "label": "Income", "value": "¥42.8k", "delta": "+12%", "note": "vs last week" },
  { "label": "Refunds", "value": "1.2%", "delta": "-0.3", "good": "down" },
  { "label": "a", "value": "1" }, { "label": "b", "value": "2" }, { "label": "c", "value": "3" },
  { "label": "d", "value": "4" }, { "label": "e", "value": "5" } ] }`))
	items := v.Sections[0].Items
	if len(items) != 2 || len(items[0].Stats) != 4 || len(items[1].Stats) != 3 {
		t.Fatalf("grids = %+v", items)
	}
	if s := items[0].Stats[0]; s.Detail != "↑ +12% vs last week" || s.Tone != wire.TonePositive {
		t.Fatalf("stat = %+v", s)
	}
	if s := items[0].Stats[1]; s.Detail != "↓ -0.3" || s.Tone != wire.TonePositive {
		t.Fatalf("lower is better = %+v", s)
	}

	v = paseoUIView(i18n.En, json.RawMessage(`{ "type": "progress", "items": [{ "label": "Build", "value": 72 }, { "label": "Cases", "value": 50, "max": 50 }] }`))
	if p := v.Sections[0].Items; *p[0].Ratio != 0.72 || p[0].Detail != "72%" || p[0].Tone != "" || p[1].Detail != "50 / 50" || p[1].Tone != wire.TonePositive {
		t.Fatalf("progress = %+v %+v", p[0], p[1])
	}

	v = paseoUIView(i18n.ZhHans, json.RawMessage(`{ "type": "checklist", "title": "Release", "items": [
  { "text": "Tests pass", "done": true }, { "text": "Canary", "state": "doing", "note": "20 min left" }, "[ ] Roll out", "[!] Sign-off" ], }`))
	rows := v.Sections[0].Items
	if len(rows) != 4 || rows[0].Badge.Text != "已完成" || rows[1].Subtitle != "20 min left" || rows[1].Badge.Tone != wire.ToneCaution ||
		rows[2].Title != "Roll out" || rows[3].Badge.Tone != wire.ToneDanger {
		t.Fatalf("checklist = %+v", rows)
	}
	if v.Fallback != "Release\n[已完成] Tests pass\n[进行中] Canary · 20 min left\n[待办] Roll out\n[受阻] Sign-off" {
		t.Fatalf("fallback = %q", v.Fallback)
	}

	v = paseoUIView(i18n.En, json.RawMessage(`{ "type": "steps", "steps": [
  { "title": "Freeze", "state": "done", "time": "Mon" }, { "title": "Ship", "time": "Wed", "detail": "All at once." } ] }`))
	if rows := v.Sections[0].Items; rows[0].Title != "1. Freeze" || rows[0].Value != "Mon" || rows[1].Badge != nil || rows[1].Subtitle != "All at once." {
		t.Fatalf("steps = %+v", rows)
	}

	v = paseoUIView(i18n.En, json.RawMessage(`{ "type": "buttons", "title": "Next?", "buttons": [
  { "label": "Go on", "message": "Yes, roll it out.", "style": "primary" }, { "label": "Stop" } ] }`))
	if items := v.Sections[0].Items; len(items) != 3 || items[0].Type != wire.ComponentText || items[1].Subtitle != "Yes, roll it out." ||
		items[2].Action != nil || v.Fallback != "Next?\nReply with one of these:\n· Go on\n· Stop" {
		t.Fatalf("buttons = %+v, %q", items, v.Fallback)
	}
}

func TestPaseoUIUnreadableStaysCode(t *testing.T) {
	for _, md := range []string{
		"```paseo-ui\n{\"type\":\"table\"\n```",                // not JSON
		"```paseo-ui\n{\"type\":\"gauge\",\"value\":1}\n```",   // unknown type
		"```paseo-ui\n{\"type\":\"table\",\"columns\":[\"A\"]", // not closed
		"```json\n{\"type\":\"table\",\"columns\":[\"A\"],\"rows\":[]}\n```",
		"````md\n```paseo-ui\n{\"type\":\"bar\",\"data\":[{\"label\":\"a\",\"value\":1}]}\n```\n````", // an example
	} {
		if got := ConvertPaseoUI(i18n.En, md); got != md {
			t.Errorf("%q became %q", md, got)
		}
	}
}

func TestPaseoUIKeepsTheReplysOwnCardsWhereTheyAre(t *testing.T) {
	bar := "```paseo-ui\n{\"type\":\"bar\",\"title\":\"T\",\"data\":[{\"label\":\"a\",\"value\":1}]}\n```\n"
	own := "```persona-view\n{\"fallback\":\"own\",\"sections\":[{\"items\":[{\"type\":\"text\",\"text\":\"own\"}]}]}\n```\n"
	// Before one of the reply's own cards: its words, so the own card keeps index 0.
	got := ConvertPaseoUI(i18n.En, bar+own+bar)
	blocks := wire.AssistantViewBlocks(got)
	if len(blocks) != 2 || !strings.HasPrefix(got, "T\na 1\n```persona-view\n{\"fallback\":\"own\"") || !strings.Contains(string(blocks[1].Raw), `"kind":"bar"`) {
		t.Fatalf("text = %q", got)
	}
	// Past three cards a reply: words.
	got = ConvertPaseoUI(i18n.En, own+own+bar+bar)
	if n := len(wire.AssistantViewBlocks(got)); n != 3 || !strings.HasSuffix(got, "T\na 1\n") {
		t.Fatalf("%d cards: %q", n, got)
	}
}

func TestPaseoUIStatGridLimitsChartColorsAndTrailingCommaComments(t *testing.T) {
	t.Run("stat_card_with_more_than_12_items_splits_within_6_per_grid", func(t *testing.T) {
		var items []map[string]any
		for i := range 13 {
			items = append(items, map[string]any{"label": "Metric " + string(rune('A'+i)), "value": i + 1})
		}
		raw, _ := json.Marshal(map[string]any{"type": "stat", "title": "KPIs", "items": items})
		md := "```paseo-ui\n" + string(raw) + "\n```"
		got := ConvertPaseoUI(i18n.En, md)
		cards := paseoCards(t, got)
		if len(cards) != 1 {
			t.Fatalf("expected 1 rendered persona-view card for 13 stats, got %d (%q)", len(cards), got)
		}
		grids := cards[0].Sections[0].Items
		if len(grids) != 3 {
			t.Fatalf("expected 3 stat_grid components for 13 stats, got %d", len(grids))
		}
		total := 0
		for i, g := range grids {
			if len(g.Stats) == 0 || len(g.Stats) > wire.StatsMost {
				t.Fatalf("grid %d has %d stats (limit %d)", i, len(g.Stats), wire.StatsMost)
			}
			total += len(g.Stats)
		}
		if total != 13 {
			t.Fatalf("total stats = %d, want 13", total)
		}
	})

	t.Run("stat_card_with_long_note_bounds_fields_within_string_limit", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{
			"type": "stat",
			"items": []map[string]any{
				{"label": "Summary", "value": "99%", "note": strings.Repeat("detail ", 400)},
			},
		})
		md := "```paseo-ui\n" + string(raw) + "\n```"
		got := ConvertPaseoUI(i18n.En, md)
		cards := paseoCards(t, got)
		if len(cards) != 1 {
			t.Fatalf("expected 1 rendered persona-view card for long stat note, got %d (%q)", len(cards), got)
		}
	})

	t.Run("multi_series_chart_with_colliding_mapped_colors_still_renders", func(t *testing.T) {
		md := "```paseo-ui\n" + `{
  "type": "bar",
  "title": "Traffic",
  "categories": ["Mon", "Tue"],
  "series": [
    {"name": "Web", "values": [10, 20], "tone": "blue"},
    {"name": "API", "values": [5, 15], "tone": "cyan"}
  ]
}` + "\n```"
		got := ConvertPaseoUI(i18n.En, md)
		cards := paseoCards(t, got)
		if len(cards) != 1 {
			t.Fatalf("expected 1 rendered chart card when blue/cyan collide, got %d (%q)", len(cards), got)
		}
		chart := onlyItem(t, cards[0])
		if chart.Series[0].Color != wire.ColorBlue || chart.Series[1].Color != "" {
			t.Fatalf("series colors = (%q, %q), want (%q, %q)", chart.Series[0].Color, chart.Series[1].Color, wire.ColorBlue, "")
		}
	})

	t.Run("relaxed_json_trailing_comma_followed_by_comment", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "line_comment",
				body: "{\n  \"type\": \"stat\",\n  \"items\": [\n    {\"label\": \"CPU\", \"value\": \"42%\"}, // current load\n  ]\n}",
			},
			{
				name: "block_comment",
				body: "{\n  \"type\": \"stat\",\n  \"items\": [\n    {\"label\": \"CPU\", \"value\": \"42%\"}, /* current load */\n  ]\n}",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				md := "```paseo-ui\n" + tc.body + "\n```"
				got := ConvertPaseoUI(i18n.En, md)
				cards := paseoCards(t, got)
				if len(cards) != 1 {
					t.Fatalf("expected 1 rendered card for %s, got %d (%q)", tc.name, len(cards), got)
				}
			})
		}
	})
}
