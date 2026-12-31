package formats

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestExtractCardFormPreservesProseAndDropsControls(t *testing.T) {
	card := map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"title": map[string]any{"tag": "plain_text", "content": "Approval Needed"},
		},
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag":  "form",
					"name": "approval_form_internal",
					"elements": []any{
						map[string]any{
							"tag":     "markdown",
							"content": "Review the release plan before confirming.",
						},
						map[string]any{
							"tag":  "div",
							"text": map[string]any{"tag": "lark_md", "content": "Scope: payment worker rollout"},
						},
						map[string]any{
							"tag":         "input",
							"name":        "reason_field",
							"label":       map[string]any{"tag": "plain_text", "content": "HIDDEN_INPUT_LABEL"},
							"placeholder": map[string]any{"tag": "plain_text", "content": "HIDDEN_INPUT_PLACEHOLDER"},
						},
						map[string]any{
							"tag":         "select_static",
							"name":        "env_select",
							"placeholder": map[string]any{"tag": "plain_text", "content": "HIDDEN_SELECT_PLACEHOLDER"},
							"options": []any{
								map[string]any{"text": map[string]any{"tag": "plain_text", "content": "HIDDEN_SELECT_OPT"}, "value": "prod"},
							},
						},
						map[string]any{
							"tag":  "multi_select_static",
							"name": "checks_select",
							"options": []any{
								map[string]any{"text": map[string]any{"tag": "plain_text", "content": "HIDDEN_MULTI_OPT"}, "value": "chk_1"},
							},
						},
						map[string]any{
							"tag":  "checker",
							"name": "ack_checker",
							"text": map[string]any{"tag": "plain_text", "content": "HIDDEN_CHECKER_TEXT"},
						},
						map[string]any{
							"tag": "column_set",
							"columns": []any{
								map[string]any{
									"tag": "column",
									"elements": []any{
										map[string]any{
											"tag":              "button",
											"name":             "submit_approve",
											"form_action_type": "submit",
											"text":             map[string]any{"tag": "plain_text", "content": "HIDDEN_SUBMIT_BTN"},
											"behaviors": []any{
												map[string]any{"type": "callback", "value": map[string]any{"token": "HIDDEN_CALLBACK_SECRET"}},
											},
										},
									},
								},
								map[string]any{
									"tag": "column",
									"elements": []any{
										map[string]any{
											"tag":  "button",
											"text": map[string]any{"tag": "plain_text", "content": "View Spec"},
											"behaviors": []any{
												map[string]any{"type": "open_url", "default_url": "https://docs.example.com/spec/42"},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	text, cov, reason := ExtractCardText(raw)
	if cov != CardCoverageFull || reason != "" {
		t.Fatalf("ExtractCardText coverage = (%q, %q), want (full, \"\")", cov, reason)
	}
	want := strings.Join([]string{
		"Approval Needed",
		"Review the release plan before confirming.",
		"Scope: payment worker rollout",
		"View Spec (https://docs.example.com/spec/42)",
	}, "\n")
	if text != want {
		t.Fatalf("ExtractCardText =\n%s\n\nwant:\n%s", text, want)
	}
	for _, hidden := range []string{
		"approval_form_internal",
		"HIDDEN_INPUT_LABEL",
		"HIDDEN_INPUT_PLACEHOLDER",
		"HIDDEN_SELECT_PLACEHOLDER",
		"HIDDEN_SELECT_OPT",
		"HIDDEN_MULTI_OPT",
		"HIDDEN_CHECKER_TEXT",
		"HIDDEN_SUBMIT_BTN",
		"HIDDEN_CALLBACK_SECRET",
	} {
		if strings.Contains(text, hidden) {
			t.Fatalf("form control or callback payload leaked: %s", hidden)
		}
	}

	body := ExtractCardBodyText(card)
	wantBody := strings.Join([]string{
		"Review the release plan before confirming.",
		"Scope: payment worker rollout",
		"View Spec (https://docs.example.com/spec/42)",
	}, "\n")
	if body != wantBody {
		t.Fatalf("ExtractCardBodyText =\n%s\n\nwant:\n%s", body, wantBody)
	}
}

func TestExtractCardTablePersonsColumnResolvesMentionsAndRedactsUnmapped(t *testing.T) {
	card := map[string]any{
		"schema": "2.0",
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "table",
					"columns": []any{
						map[string]any{"name": "task", "display_name": "Task", "data_type": "text"},
						map[string]any{"name": "owners", "display_name": "Owners", "data_type": "persons"},
						map[string]any{"name": "reviewer", "display_name": "Reviewer", "data_type": "persons"},
					},
					"rows": []any{
						map[string]any{
							"task":     "Deploy hub",
							"owners":   []any{"ou_test_alice", "ou_test_unmapped_1", map[string]any{"id": "on_test_bob"}},
							"reviewer": "ou_test_alice",
						},
						map[string]any{
							"task":     "Rotate key",
							"owners":   []any{"ou_test_unmapped_2", map[string]any{"open_id": "on_test_unmapped_3"}},
							"reviewer": map[string]any{"id": map[string]any{"open_id": "ou_test_alice"}},
						},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("with mention map renders mapped names and omits unmapped IDs", func(t *testing.T) {
		mentions := [][4]string{
			{"@_user_1", "ou_test_alice", "open_id", "Alice"},
			{"@_user_2", "on_test_bob", "union_id", "Bob"},
		}
		got := extractMessageTextWithMentions(raw, mentions)
		want := strings.Join([]string{
			"Task | Owners | Reviewer",
			"Deploy hub | Alice, Bob | Alice",
			"Rotate key | Alice",
		}, "\n")
		if got != want {
			t.Fatalf("extractMessageTextWithMentions =\n%s\n\nwant:\n%s", got, want)
		}
		for _, leaked := range []string{"ou_test_", "on_test_"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("raw person ID leaked (%s) in:\n%s", leaked, got)
			}
		}
	})

	t.Run("without mention map omits all raw person IDs", func(t *testing.T) {
		text, cov, reason := ExtractCardText(raw)
		if cov != CardCoverageFull || reason != "" {
			t.Fatalf("coverage = (%q, %q), want (full, \"\")", cov, reason)
		}
		want := strings.Join([]string{
			"Task | Owners | Reviewer",
			"Deploy hub",
			"Rotate key",
		}, "\n")
		if text != want {
			t.Fatalf("ExtractCardText =\n%s\n\nwant:\n%s", text, want)
		}
		for _, leaked := range []string{"ou_test_", "on_test_"} {
			if strings.Contains(text, leaked) {
				t.Fatalf("raw person ID leaked (%s) in:\n%s", leaked, text)
			}
		}

		body := ExtractCardBodyText(card)
		if body != "Deploy hub\nRotate key" {
			t.Fatalf("ExtractCardBodyText = %q, want %q", body, "Deploy hub\nRotate key")
		}
	})
}

func TestExtractCardTableOptionsColumnResolvesLabels(t *testing.T) {
	card := map[string]any{
		"schema": "2.0",
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "table",
					"columns": []any{
						map[string]any{
							"name":         "status",
							"display_name": "Status",
							"data_type":    "options",
							"options": []any{
								map[string]any{"name": "opt_1", "text": "Approved"},
								map[string]any{"value": "opt_2", "text": map[string]any{"tag": "plain_text", "content": "Pending"}},
								map[string]any{"key": "opt_3", "label": map[string]any{"i18n": map[string]any{"en_us": "Blocked"}}},
								map[string]any{"id": "opt_4", "label": "Archived"},
							},
						},
						map[string]any{
							"name":         "priority",
							"display_name": "Priority",
							"data_type":    "options",
							"options": map[string]any{
								"p0": "Critical",
								"p1": map[string]any{"text": map[string]any{"content": "High"}},
							},
						},
					},
					"rows": []any{
						map[string]any{
							"status":   "opt_1",
							"priority": map[string]any{"value": "p0"},
						},
						map[string]any{
							"status":   []any{"opt_2", map[string]any{"key": "opt_3"}, map[string]any{"text": "Manual Review"}},
							"priority": []any{"p1", map[string]any{"label": map[string]any{"i18n": map[string]any{"en_us": "Escalated"}}}},
						},
						map[string]any{
							"status":   map[string]any{"id": "opt_4"},
							"priority": map[string]any{"value": "p_missing_without_label"},
						},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	text, cov, reason := ExtractCardText(raw)
	if cov != CardCoverageFull || reason != "" {
		t.Fatalf("coverage = (%q, %q), want (full, \"\")", cov, reason)
	}
	want := strings.Join([]string{
		"Status | Priority",
		"Approved | Critical",
		"Pending, Blocked, Manual Review | High, Escalated",
		"Archived",
	}, "\n")
	if text != want {
		t.Fatalf("ExtractCardText =\n%s\n\nwant:\n%s", text, want)
	}
	for _, internalKey := range []string{"opt_1", "opt_2", "opt_3", "opt_4", "p0", "p1", "p_missing_without_label"} {
		if strings.Contains(text, internalKey) {
			t.Fatalf("internal option key leaked: %s in:\n%s", internalKey, text)
		}
	}

	body := ExtractCardBodyText(card)
	wantBody := strings.Join([]string{
		"Approved",
		"Critical",
		"Pending",
		"Blocked",
		"Manual Review",
		"High",
		"Escalated",
		"Archived",
	}, "\n")
	if body != wantBody {
		t.Fatalf("ExtractCardBodyText =\n%s\n\nwant:\n%s", body, wantBody)
	}
}

func TestExtractCardChartTitlesAndSpecSuppression(t *testing.T) {
	t.Run("titled chart preserves title and subtext without leaking chart_spec data", func(t *testing.T) {
		card := map[string]any{
			"schema": "2.0",
			"header": map[string]any{"title": map[string]any{"content": "Weekly Metrics"}},
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag":   "chart",
						"title": "API Latency",
						"chart_spec": map[string]any{
							"type": "bar",
							"title": map[string]any{
								"visible": true,
								"text":    "API Latency",
								"subtext": map[string]any{"tag": "plain_text", "content": "P99 in milliseconds"},
							},
							"data": map[string]any{
								"values": []any{
									map[string]any{"x": "Mon", "text": "LEAK_POINT_1", "y": 42},
									map[string]any{"x": "Tue", "content": "LEAK_POINT_2", "y": 55},
								},
							},
							"axes":    []any{map[string]any{"title": map[string]any{"text": "LEAK_AXIS_TITLE"}}},
							"legends": map[string]any{"title": map[string]any{"text": "LEAK_LEGEND_TITLE"}},
							"tooltip": map[string]any{"title": "LEAK_TOOLTIP"},
						},
					},
				},
			},
		}
		raw, _ := json.Marshal(card)
		text, cov, reason := ExtractCardText(raw)
		if cov != CardCoveragePartial || reason != CardReasonPartialBlocks {
			t.Fatalf("coverage = (%q, %q), want (partial, card_partial_blocks)", cov, reason)
		}
		want := "Weekly Metrics\nAPI Latency\nP99 in milliseconds"
		if text != want {
			t.Fatalf("text = %q, want %q", text, want)
		}
		for _, secret := range []string{"LEAK_POINT_1", "LEAK_POINT_2", "LEAK_AXIS_TITLE", "LEAK_LEGEND_TITLE", "LEAK_TOOLTIP"} {
			if strings.Contains(text, secret) {
				t.Fatalf("chart_spec payload leaked: %s", secret)
			}
		}
	})

	t.Run("vchart_spec visible false title is omitted and chart-only card stays opaque", func(t *testing.T) {
		raw := json.RawMessage(`{
			"schema": "2.0",
			"body": {
				"elements": [{
					"tag": "chart",
					"vchart_spec": {
						"type": "line",
						"title": {"visible": false, "text": "HIDDEN_CHART_TITLE", "subtext": "HIDDEN_SUBTEXT"},
						"series": [{"label": {"text": "LEAK_SERIES"}}]
					}
				}]
			}
		}`)
		text, cov, reason := ExtractCardText(raw)
		if text != "" || cov != CardCoverageOpaque || reason != CardReasonOpaque {
			t.Fatalf("got (%q, %q, %q), want (\"\", opaque, card_opaque)", text, cov, reason)
		}
	})

	t.Run("untitled chart yields empty text and preserves Format A fallback", func(t *testing.T) {
		formatB := `{"schema":"2.0","card_link":{"url":"https://charts.example.com/q2"},"body":{"elements":[{"tag":"chart","chart_spec":{"type":"bar","data":{"values":[{"label":"LEAK_BAR","text":"LEAK_BAR_TEXT"}]}}}]}}`
		text, cov, reason := ExtractCardText(json.RawMessage(`{"schema":"2.0","body":{"elements":[{"tag":"chart","chart_spec":{"type":"bar"}}]}}`))
		if text != "" || cov != CardCoverageOpaque || reason != CardReasonOpaque {
			t.Fatalf("untitled chart = (%q, %q, %q), want (\"\", opaque, card_opaque)", text, cov, reason)
		}

		formatA := `{"title":"Q2 Summary","elements":[[{"tag":"text","text":"Revenue up 12%"}]]}`
		got := ResolveCardText(formatB, formatA)
		want := "Q2 Summary\nRevenue up 12%\nhttps://charts.example.com/q2"
		if got != want {
			t.Fatalf("ResolveCardText = %q, want %q", got, want)
		}
	})

	t.Run("fallback wrapper card skips chart_spec and vchart_spec", func(t *testing.T) {
		raw := json.RawMessage(`{
			"custom_wrapper": {
				"title": "Dashboard Snapshot",
				"chart_spec": {
					"type": "bar",
					"data": {"values": [{"text": "LEAK_FALLBACK_CHART_SPEC"}]}
				},
				"vchart_spec": {
					"type": "pie",
					"legends": {"title": {"text": "LEAK_FALLBACK_VCHART_SPEC"}}
				},
				"nested_chart": {
					"tag": "chart",
					"chart_spec": {
						"title": {"text": "Nested Error Rate", "subtext": "Last 24h"},
						"data": {"values": [{"text": "LEAK_NESTED_POINT"}]}
					}
				}
			}
		}`)
		got := ExtractMessageText(raw)
		want := "Dashboard Snapshot\nNested Error Rate\nLast 24h"
		if got != want {
			t.Fatalf("ExtractMessageText =\n%s\n\nwant:\n%s", got, want)
		}
		for _, secret := range []string{"LEAK_FALLBACK_CHART_SPEC", "LEAK_FALLBACK_VCHART_SPEC", "LEAK_NESTED_POINT"} {
			if strings.Contains(got, secret) {
				t.Fatalf("fallback chart spec leaked: %s", secret)
			}
		}
	})
}

func TestPropertyCardExtractV2Invariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate unique synthetic tokens so substring checks are unambiguous.
		formProse := fmt.Sprintf("FORM_PROSE_%d", rapid.IntRange(1000, 999999).Draw(t, "formProseID"))
		hiddenCallback := fmt.Sprintf("HIDDEN_CB_%d", rapid.IntRange(1000, 999999).Draw(t, "hiddenCBID"))
		hiddenInput := fmt.Sprintf("HIDDEN_IN_%d", rapid.IntRange(1000, 999999).Draw(t, "hiddenInID"))

		mappedID := fmt.Sprintf("ou_test_mapped_%d", rapid.IntRange(1000, 999999).Draw(t, "mappedID"))
		mappedName := fmt.Sprintf("MappedUser_%d", rapid.IntRange(1000, 999999).Draw(t, "mappedNameID"))
		unmappedOpenID := fmt.Sprintf("ou_test_unmapped_%d", rapid.IntRange(1000, 999999).Draw(t, "unmappedOpenID"))
		unmappedUnionID := fmt.Sprintf("on_test_unmapped_%d", rapid.IntRange(1000, 999999).Draw(t, "unmappedUnionID"))

		optKey1 := fmt.Sprintf("opt_key_%d", rapid.IntRange(100, 9999).Draw(t, "optKey1"))
		optLabel1 := fmt.Sprintf("OptLabelA_%d", rapid.IntRange(1000, 999999).Draw(t, "optLabel1"))
		optKey2 := fmt.Sprintf("opt_key2_%d", rapid.IntRange(100, 9999).Draw(t, "optKey2"))
		optLabel2 := fmt.Sprintf("OptLabelB_%d", rapid.IntRange(1000, 999999).Draw(t, "optLabel2"))
		mdCell := fmt.Sprintf("MD_CELL_%d", rapid.IntRange(1000, 999999).Draw(t, "mdCellID"))

		chartSentinel1 := fmt.Sprintf("VCHART_POINT_%d", rapid.IntRange(1000, 999999).Draw(t, "chartSentinel1"))
		chartSentinel2 := fmt.Sprintf("VCHART_AXIS_%d", rapid.IntRange(1000, 999999).Draw(t, "chartSentinel2"))
		chartTitle := fmt.Sprintf("ChartTitle_%d", rapid.IntRange(1000, 999999).Draw(t, "chartTitleID"))
		chartSubtext := fmt.Sprintf("ChartSub_%d", rapid.IntRange(1000, 999999).Draw(t, "chartSubID"))

		includeMapped := rapid.Bool().Draw(t, "includeMapped")
		personCellStyle := rapid.IntRange(0, 2).Draw(t, "personCellStyle")
		optionSpecStyle := rapid.IntRange(0, 2).Draw(t, "optionSpecStyle")
		optionCellStyle := rapid.IntRange(0, 2).Draw(t, "optionCellStyle")
		chartSpecKey := rapid.SampledFrom([]string{"chart_spec", "vchart_spec"}).Draw(t, "chartSpecKey")
		chartTitleMode := rapid.IntRange(0, 2).Draw(t, "chartTitleMode") // 0: none, 1: visible, 2: hidden
		fallbackWrapped := rapid.Bool().Draw(t, "fallbackWrapped")

		var personCell any
		switch personCellStyle {
		case 0:
			if includeMapped {
				personCell = []any{mappedID, unmappedOpenID, unmappedUnionID}
			} else {
				personCell = unmappedOpenID
			}
		case 1:
			if includeMapped {
				personCell = map[string]any{"id": mappedID}
			} else {
				personCell = map[string]any{"id": unmappedOpenID}
			}
		default:
			if includeMapped {
				personCell = []any{map[string]any{"open_id": mappedID}, map[string]any{"union_id": unmappedUnionID}}
			} else {
				personCell = []any{map[string]any{"id": unmappedOpenID}, unmappedUnionID}
			}
		}

		var colOptions any
		switch optionSpecStyle {
		case 0:
			colOptions = []any{
				map[string]any{"name": optKey1, "text": optLabel1},
				map[string]any{"value": optKey2, "text": map[string]any{"tag": "plain_text", "content": optLabel2}},
			}
		case 1:
			colOptions = []any{
				map[string]any{"key": optKey1, "label": map[string]any{"i18n": map[string]any{"en_us": optLabel1}}},
				map[string]any{"id": optKey2, "label": optLabel2},
			}
		default:
			colOptions = map[string]any{
				optKey1: optLabel1,
				optKey2: map[string]any{"text": map[string]any{"content": optLabel2}},
			}
		}

		var optionCell any
		wantLabels := []string{optLabel1}
		switch optionCellStyle {
		case 0:
			optionCell = optKey1
		case 1:
			optionCell = map[string]any{"value": optKey1}
		default:
			optionCell = []any{optKey1, map[string]any{"key": optKey2}}
			wantLabels = append(wantLabels, optLabel2)
		}

		specObj := map[string]any{
			"type": "bar",
			"data": map[string]any{
				"values": []any{
					map[string]any{"label": chartSentinel1, "text": chartSentinel1, "content": chartSentinel1},
				},
			},
			"axes": []any{
				map[string]any{"title": map[string]any{"text": chartSentinel2}},
			},
		}
		switch chartTitleMode {
		case 1:
			specObj["title"] = map[string]any{
				"visible": true,
				"text":    chartTitle,
				"subtext": chartSubtext,
			}
		case 2:
			specObj["title"] = map[string]any{
				"visible": false,
				"text":    chartTitle,
				"subtext": chartSubtext,
			}
		}

		formElem := map[string]any{
			"tag":  "form",
			"name": "form_prop",
			"elements": []any{
				map[string]any{"tag": "markdown", "content": formProse},
				map[string]any{
					"tag":         "input",
					"name":        "in_prop",
					"placeholder": map[string]any{"tag": "plain_text", "content": hiddenInput},
				},
				map[string]any{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": hiddenCallback},
					"behaviors": []any{
						map[string]any{"type": "callback", "value": map[string]any{"k": hiddenCallback}},
					},
				},
			},
		}
		tableElem := map[string]any{
			"tag": "table",
			"columns": []any{
				map[string]any{"name": "owners", "display_name": "Owners", "data_type": "persons"},
				map[string]any{"name": "status", "display_name": "Status", "data_type": "options", "options": colOptions},
				map[string]any{"name": "notes", "display_name": "Notes", "data_type": "lark_md"},
			},
			"rows": []any{
				map[string]any{
					"owners": personCell,
					"status": optionCell,
					"notes":  mdCell,
				},
			},
		}
		chartElem := map[string]any{
			"tag":        "chart",
			chartSpecKey: specObj,
		}

		var payload map[string]any
		if fallbackWrapped {
			payload = map[string]any{
				"envelope_v2": map[string]any{
					"a_form":  formElem,
					"b_table": tableElem,
					"c_chart": chartElem,
					"d_raw_spec": map[string]any{
						chartSpecKey: map[string]any{
							"data": map[string]any{"values": []any{map[string]any{"text": chartSentinel1}}},
						},
					},
				},
			}
		} else {
			payload = map[string]any{
				"schema": "2.0",
				"body": map[string]any{
					"elements": []any{formElem, tableElem, chartElem},
				},
			}
		}

		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		mentions := [][4]string{
			{"@_user_1", mappedID, "open_id", mappedName},
		}

		out1 := extractMessageTextWithMentions(raw, mentions)
		out2 := extractMessageTextWithMentions(raw, mentions)
		if out1 != out2 {
			t.Fatalf("non-deterministic output:\n1: %q\n2: %q", out1, out2)
		}
		if !utf8.ValidString(out1) {
			t.Fatalf("output is not valid UTF-8: %q", out1)
		}
		if gotRunes := utf8.RuneCountInString(out1); gotRunes > maxCardExtractRunes {
			t.Fatalf("output exceeded maxCardExtractRunes: %d > %d", gotRunes, maxCardExtractRunes)
		}

		// 1. ZERO unmapped person IDs leak.
		for _, leakedID := range []string{unmappedOpenID, unmappedUnionID} {
			if strings.Contains(out1, leakedID) {
				t.Fatalf("unmapped person ID %q leaked into output:\n%s", leakedID, out1)
			}
		}
		// 2. ZERO VChart data-point or axis sentinels leak.
		for _, leakedChart := range []string{chartSentinel1, chartSentinel2} {
			if strings.Contains(out1, leakedChart) {
				t.Fatalf("chart spec sentinel %q leaked into output:\n%s", leakedChart, out1)
			}
		}
		// 3. ZERO hidden form control/callback sentinels leak.
		for _, leakedControl := range []string{hiddenCallback, hiddenInput} {
			if strings.Contains(out1, leakedControl) {
				t.Fatalf("hidden form control %q leaked into output:\n%s", leakedControl, out1)
			}
		}
		// 4. Form prose, option labels, markdown cells, mapped person names, and visible chart titles are preserved.
		if !strings.Contains(out1, formProse) {
			t.Fatalf("form prose %q missing from output:\n%s", formProse, out1)
		}
		if !strings.Contains(out1, mdCell) {
			t.Fatalf("markdown table cell %q missing from output:\n%s", mdCell, out1)
		}
		for _, wantLabel := range wantLabels {
			if !strings.Contains(out1, wantLabel) {
				t.Fatalf("option label %q missing from output:\n%s", wantLabel, out1)
			}
		}
		if includeMapped && !strings.Contains(out1, mappedName) {
			t.Fatalf("mapped person name %q missing from output:\n%s", mappedName, out1)
		}
		switch chartTitleMode {
		case 1:
			if !strings.Contains(out1, chartTitle) || !strings.Contains(out1, chartSubtext) {
				t.Fatalf("visible chart title/subtext (%q, %q) missing from output:\n%s", chartTitle, chartSubtext, out1)
			}
		case 2:
			if strings.Contains(out1, chartTitle) || strings.Contains(out1, chartSubtext) {
				t.Fatalf("hidden chart title/subtext (%q, %q) leaked into output:\n%s", chartTitle, chartSubtext, out1)
			}
		}

		// Also verify ExtractCardText (without mentions) on structured cards never leaks any person IDs,
		// stays deterministic, valid UTF-8, and within maxCardExtractRunes.
		if !fallbackWrapped {
			text1, cov1, reason1 := ExtractCardText(raw)
			text2, cov2, reason2 := ExtractCardText(raw)
			if text1 != text2 || cov1 != cov2 || reason1 != reason2 {
				t.Fatalf("ExtractCardText non-deterministic: (%q,%q,%q) vs (%q,%q,%q)", text1, cov1, reason1, text2, cov2, reason2)
			}
			if !utf8.ValidString(text1) || utf8.RuneCountInString(text1) > maxCardExtractRunes {
				t.Fatalf("ExtractCardText invalid UTF-8 or rune overflow: runes=%d", utf8.RuneCountInString(text1))
			}
			for _, leakedID := range []string{mappedID, unmappedOpenID, unmappedUnionID, chartSentinel1, chartSentinel2} {
				if strings.Contains(text1, leakedID) {
					t.Fatalf("ExtractCardText leaked %q:\n%s", leakedID, text1)
				}
			}
			if cov1 != CardCoveragePartial || reason1 != CardReasonPartialBlocks {
				t.Fatalf("ExtractCardText with chart coverage = (%q, %q), want (partial, card_partial_blocks)", cov1, reason1)
			}
		}
	})
}

func TestPropertyCardExtractV2BoundsAndUTF8(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		repeatCount := rapid.IntRange(1, 1200).Draw(t, "repeatCount")
		chunk := rapid.SampledFrom([]string{"alpha ", "beta-123 ", "café ", "emoji🚀 ", "line\n"}).Draw(t, "chunk")
		unmappedID := fmt.Sprintf("ou_test_trunc_%d", rapid.IntRange(1000, 999999).Draw(t, "unmappedID"))
		chartSentinel := fmt.Sprintf("VCHART_TRUNC_%d", rapid.IntRange(1000, 999999).Draw(t, "chartSentinel"))

		card := map[string]any{
			"schema": "2.0",
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag":  "form",
						"name": "large_form",
						"elements": []any{
							map[string]any{"tag": "markdown", "content": strings.Repeat(chunk, repeatCount)},
						},
					},
					map[string]any{
						"tag": "table",
						"columns": []any{
							map[string]any{"name": "owners", "display_name": "Owners", "data_type": "persons"},
						},
						"rows": []any{
							map[string]any{"owners": []any{unmappedID}},
						},
					},
					map[string]any{
						"tag": "chart",
						"chart_spec": map[string]any{
							"type": "bar",
							"data": map[string]any{"values": []any{map[string]any{"text": chartSentinel}}},
						},
					},
				},
			},
		}
		raw, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		text, _, _ := ExtractCardText(raw)
		if !utf8.ValidString(text) {
			t.Fatalf("ExtractCardText produced invalid UTF-8")
		}
		if got := utf8.RuneCountInString(text); got > maxCardExtractRunes {
			t.Fatalf("ExtractCardText exceeded maxCardExtractRunes: %d > %d", got, maxCardExtractRunes)
		}
		if strings.Contains(text, unmappedID) {
			t.Fatalf("unmapped person ID %q leaked", unmappedID)
		}
		if strings.Contains(text, chartSentinel) {
			t.Fatalf("chart sentinel %q leaked", chartSentinel)
		}
	})
}
