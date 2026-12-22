package codexmodel_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

func writeCodexConfig(t *testing.T, content string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestReadConfigTopLevelAllHandlesMultilineValuesAndEscapes(t *testing.T) {
	t.Run("multiline basic string with fake header and fake model", func(t *testing.T) {
		home := writeCodexConfig(t, ""+
			"developer_instructions = \"\"\"\n"+
			"Example:\n"+
			"model = \"not-the-real-model\"\n"+
			"[not_a_table]\n"+
			"\"\"\"\n"+
			"model = \"gpt-5.5\" # active model\n"+
			"model_reasoning_effort = 'high'\n"+
			"model_catalog_json = \"catalog.json\"\n"+
			"\n"+
			"[profiles.fast]\n"+
			"model = \"profile-only\"\n"+
			"model_reasoning_effort = \"low\"\n",
		)
		model, rawModel, effort, catalog := codexmodel.ReadConfigTopLevelAll(home)
		if model != "gpt-5.5" || rawModel != "gpt-5.5" || effort != "high" || catalog != "catalog.json" {
			t.Fatalf("got (%q, %q, %q, %q), want (\"gpt-5.5\", \"gpt-5.5\", \"high\", \"catalog.json\")",
				model, rawModel, effort, catalog)
		}
	})

	t.Run("multiline array before top-level settings", func(t *testing.T) {
		home := writeCodexConfig(t, ""+
			"matrix = [\n"+
			"  [\"tag\"],\n"+
			"]\n"+
			"model = \"gpt-5.5\"\n"+
			"model_reasoning_effort = \"medium\"\n",
		)
		model, rawModel, effort, _ := codexmodel.ReadConfigTopLevelAll(home)
		if model != "gpt-5.5" || rawModel != "gpt-5.5" || effort != "medium" {
			t.Fatalf("got (%q, %q, %q), want (\"gpt-5.5\", \"gpt-5.5\", \"medium\")", model, rawModel, effort)
		}
	})

	t.Run("windows escaped basic string path", func(t *testing.T) {
		home := writeCodexConfig(t, "model_catalog_json = \"C:\\\\Users\\\\alice\\\\.codex\\\\models.json\" # custom\n")
		_, _, _, catalog := codexmodel.ReadConfigTopLevelAll(home)
		want := `C:\Users\alice\.codex\models.json`
		if catalog != want {
			t.Fatalf("catalog = %q, want %q", catalog, want)
		}
	})

	t.Run("quoted paths with hash or apostrophe and trailing comment", func(t *testing.T) {
		cases := []struct {
			name string
			line string
			want string
		}{
			{
				name: "apostrophe in basic string with comment",
				line: "model_catalog_json = \"/Users/alice's Mac/models.json\" # custom catalog\n",
				want: "/Users/alice's Mac/models.json",
			},
			{
				name: "hash in basic string with comment",
				line: "model_catalog_json = \"/work/C#proj/models.json\" # custom catalog\n",
				want: "/work/C#proj/models.json",
			},
			{
				name: "hash in literal string with comment",
				line: "model_catalog_json = '/work/C#proj/models.json' # custom catalog\n",
				want: "/work/C#proj/models.json",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := writeCodexConfig(t, tc.line)
				_, _, _, catalog := codexmodel.ReadConfigTopLevelAll(home)
				if catalog != tc.want {
					t.Fatalf("catalog = %q, want %q", catalog, tc.want)
				}
			})
		}
	})

	t.Run("ReadCacheEntries opens catalog path containing apostrophe and hash with trailing comment", func(t *testing.T) {
		home := t.TempDir()
		sub := filepath.Join(home, "alice's #1 catalog")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		catPath := filepath.Join(sub, "models.json")
		catBody := `{"models":[{"slug":"custom-codex","display_name":"Custom Codex","visibility":"list"}]}`
		if err := os.WriteFile(catPath, []byte(catBody), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := "model_catalog_json = " + codexmodel.TomlValue(catPath) + " # user catalog\n"
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		entries, ok := codexmodel.ReadCacheEntries(home)
		if !ok || len(entries) != 1 || entries[0].ModelID() != "custom-codex" {
			t.Fatalf("ReadCacheEntries = (%+v, %v), want single custom-codex entry", entries, ok)
		}
	})

	t.Run("long top-level line above 64KiB before model", func(t *testing.T) {
		longLine := "developer_instructions = \"" + strings.Repeat("a", 80<<10) + "\"\n"
		home := writeCodexConfig(t, longLine+"model = \"gpt-5.5\"\nmodel_reasoning_effort = \"high\"\n")
		model, rawModel, effort, _ := codexmodel.ReadConfigTopLevelAll(home)
		if model != "gpt-5.5" || rawModel != "gpt-5.5" || effort != "high" {
			t.Fatalf("got (%q, %q, %q), want (\"gpt-5.5\", \"gpt-5.5\", \"high\")", model, rawModel, effort)
		}
	})

	t.Run("utf8 bom and crlf", func(t *testing.T) {
		home := writeCodexConfig(t, "\ufeffmodel = \"gpt-5.5\"\r\nmodel_reasoning_effort = \"low\"\r\n")
		model, rawModel, effort, _ := codexmodel.ReadConfigTopLevelAll(home)
		if model != "gpt-5.5" || rawModel != "gpt-5.5" || effort != "low" {
			t.Fatalf("got (%q, %q, %q), want (\"gpt-5.5\", \"gpt-5.5\", \"low\")", model, rawModel, effort)
		}
	})

	t.Run("invalid model string keeps rawModel and ignores non-string values", func(t *testing.T) {
		home := writeCodexConfig(t, "model = \"GPT 5.5\"\nmodel_reasoning_effort = true\n")
		model, rawModel, effort, _ := codexmodel.ReadConfigTopLevelAll(home)
		if model != "" || rawModel != "GPT 5.5" || effort != "" {
			t.Fatalf("got (%q, %q, %q), want (\"\", \"GPT 5.5\", \"\")", model, rawModel, effort)
		}
	})
}

func TestTomlScalarDecodesCarriageReturnEscape(t *testing.T) {
	in := "line1\r\nline2"
	got, ok := codexmodel.TomlScalar(codexmodel.TomlValue(in))
	if !ok || got != in {
		t.Fatalf("TomlScalar(TomlValue(%q)) = (%q, %v), want (%q, true)", in, got, ok, in)
	}
}
