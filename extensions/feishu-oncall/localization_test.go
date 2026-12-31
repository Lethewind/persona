package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestLocalizationAndDiagnosticVisibility(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct{ Description string }
		}
		Contributes struct {
			Tools []wire.MCPToolItem `json:"mcp_tools"`
		}
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	var described int
	for _, field := range m.Configuration.Properties {
		if field.Description != "" {
			described++
		}
	}
	if described != 39 || len(m.Contributes.Tools) != 12 {
		t.Fatalf("expected 39 setting and 12 tool descriptions, got %d and %d", described, len(m.Contributes.Tools))
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := os.ReadFile(filepath.Join("l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var labels struct {
			Configuration map[string]struct{ Title, Description string }
			Tools         map[string]struct{ Description string } `json:"mcp_tools"`
		}
		if err := json.Unmarshal(raw, &labels); err != nil {
			t.Fatal(err)
		}
		for name, field := range m.Configuration.Properties {
			entry := labels.Configuration[name]
			if strings.TrimSpace(entry.Title) == "" || field.Description != "" && strings.TrimSpace(entry.Description) == "" {
				t.Errorf("%s missing setting %s", lang, name)
			}
			if lang == "en" && field.Description != entry.Description {
				t.Errorf("manifest and English setting %s disagree", name)
			}
		}
		for _, tool := range m.Contributes.Tools {
			id := string(tool.ID)
			d := labels.Tools[id].Description
			if strings.TrimSpace(d) == "" || lang == "en" && d != tool.Description {
				t.Errorf("%s missing or stale tool %s", lang, id)
			}
			if tool.Agents != (id == diagnosticTool) || tool.Agents && (tool.Access != "read" || !tool.ExternalData) {
				t.Errorf("incorrect agent exposure for %s", id)
			}
		}
	}
}

// Inspect the actual label calls. Comparing two catalogs alone would miss
// stale keys common to both files.
func TestLocalizedUIKeysAtCallSites(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	format := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(src, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || (name.Name != "uiText" && name.Name != "cardText") {
				return true
			}
			lit, ok := call.Args[len(call.Args)-1].(*ast.BasicLit)
			if !ok {
				return true
			}
			key, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, lang := range []string{"en", "ja"} {
				value := localizedLabel(lang, key)
				if uiLabels[lang][key] == "" || strings.Join(format.FindAllString(value, -1), " ") != strings.Join(format.FindAllString(key, -1), " ") {
					t.Errorf("%s: missing or invalid %s translation of %q", path, lang, key)
				}
			}
			return true
		})
	}
}

func TestEnglishPromptInstructions(t *testing.T) {
	markers := regexp.MustCompile(`\[(群聊@我|诊断助手触发|诊断助手入群|诊断助手接单|诊断助手待收口提醒)\]`)
	han := regexp.MustCompile(`\p{Han}`)
	paths, err := filepath.Glob("assets/prompts/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatal("missing prompts", err)
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if han.Match(markers.ReplaceAll(body, nil)) {
			t.Errorf("%s contains non-English instructions outside event markers", path)
		}
	}
}

// Keep examples neutral without adding removed terms to public test data.
func TestGenericIncidentFixtures(t *testing.T) {
	for suite, examples := range map[string][]string{
		"business":                {"缓存未命中", "未启用缓存"},
		"conversation":            {"缓存异常"},
		"direct":                  {"缓存加载失败"},
		"evidence":                {"缓存丢失"},
		"group_message":           {"排查缓存", "缓存异常"},
		"intake":                  {"请求排查缓存异常"},
		"intake_performance":      {"请查缓存失败原因"},
		"group_routes":            {"view_key="},
		"main":                    {"队列测试群", "缓存索引失败", "缓存限流", "服务例会"},
		"v040":                    {"队列消费超时", "队列助手", "网关助手", "request_id=demo_request_a"},
		"fast_close_and_playbook": {"data77"},
	} {
		raw, err := os.ReadFile(suite + "_test.go")
		if err != nil {
			t.Fatal(err)
		}
		for _, example := range examples {
			if !strings.Contains(string(raw), example) {
				t.Errorf("%s: missing synthetic fixture %q", suite, example)
			}
		}
	}
}
