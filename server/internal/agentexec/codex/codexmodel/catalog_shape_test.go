package codexmodel_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
)

// catalogEntry is a Codex model entry with every field Codex requires (CatalogFields), and a few it reads.
func catalogEntry(slug, visibility string, levels ...string) map[string]any {
	ls := []map[string]any{}
	for _, l := range levels {
		ls = append(ls, map[string]any{"effort": l, "description": l})
	}
	return map[string]any{"slug": slug, "display_name": slug, "description": "From example-gateway", "visibility": visibility,
		"supported_reasoning_levels": ls, "shell_type": "shell_command", "supported_in_api": true, "priority": 1,
		"support_verbosity": false, "truncation_policy": map[string]any{"mode": "tokens", "limit": 10000},
		"experimental_supported_tools": []string{}, "context_window": 1000000}
}

func catalogJSON(entries ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"models": entries})
	return string(b)
}

// codexCatalogBody is a Codex model catalog as a gateway serves it: a listed model with levels, one that takes none,
// and a hidden one.
var codexCatalogBody = catalogJSON(catalogEntry("example-big", "list", "low", "high"), catalogEntry("example-plain", "list"),
	catalogEntry("example-hidden", "hide", "low"))

// openAIModelsBody is OpenAI's model list, which Codex cannot read as a catalog.
const openAIModelsBody = `{"object":"list","data":[{"id":"example-big","object":"model"}]}`

func TestIsCodexCatalogNeedsWhatCodexNeeds(t *testing.T) {
	if !codexmodel.IsCatalog([]byte(codexCatalogBody)) {
		t.Fatal("a whole catalog is none")
	}
	without := func(field string) map[string]any {
		e := catalogEntry("a", "list", "low")
		delete(e, field)
		return e
	}
	with := func(field string, v any) map[string]any {
		e := catalogEntry("a", "list", "low")
		e[field] = v
		return e
	}
	cases := map[string]string{
		"empty":         `{"models":[]}`,
		"not JSON":      `{"models":[`,
		"OpenAI's list": openAIModelsBody,
		"the four fields the first check read": catalogJSON(map[string]any{"slug": "a", "display_name": "A", "visibility": "list",
			"supported_reasoning_levels": []any{}}),
		"duplicate slug":         catalogJSON(catalogEntry("a", "list"), catalogEntry("a", "list")),
		"empty slug":             catalogJSON(catalogEntry(" ", "list")),
		"slug a number":          catalogJSON(with("slug", 7)),
		"nothing listed":         catalogJSON(catalogEntry("a", "hide")),
		"priority a string":      catalogJSON(with("priority", "1")),
		"priority a fraction":    catalogJSON(with("priority", 1.5)),
		"limit in exponent form": catalogJSON(with("truncation_policy", map[string]any{"mode": "tokens", "limit": json.RawMessage("1e4")})),
		"levels null":            catalogJSON(with("supported_reasoning_levels", nil)),
		"a level no description": catalogJSON(with("supported_reasoning_levels", []any{map[string]any{"effort": "low"}})),
		"a level a word":         catalogJSON(with("supported_reasoning_levels", []any{"low"})),
		"truncation no limit":    catalogJSON(with("truncation_policy", map[string]any{"mode": "tokens"})),
		"tools null":             catalogJSON(with("experimental_supported_tools", nil)),
		"no slug":                catalogJSON(without("slug")),
	}
	for field := range codexmodel.CatalogFields {
		cases["no "+field] = catalogJSON(without(field))
	}
	for name, body := range cases {
		if codexmodel.IsCatalog([]byte(body)) {
			t.Errorf("%s: taken for a catalog", name)
		}
	}
	// What Codex reads with a default may be missing.
	e := catalogEntry("a", "list")
	delete(e, "description")
	delete(e, "context_window")
	if !codexmodel.IsCatalog([]byte(catalogJSON(e))) {
		t.Error("an entry without the optional fields is none")
	}
}
