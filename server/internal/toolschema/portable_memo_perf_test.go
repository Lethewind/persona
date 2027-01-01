package toolschema

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// portableByParsing is Portable deciding from the decoded schema on every call.
func portableByParsing(schema json.RawMessage) json.RawMessage {
	v, err := decodeSchema(schema)
	if err != nil || len(schemaProblems(v)) == 0 {
		return schema
	}
	fixSchema(v)
	b, err := json.Marshal(v)
	if err != nil {
		return schema
	}
	return b
}

// sotaByRendering is SOTADefinition rendering the guidance and deciding from the decoded schema on every call.
func sotaByRendering(tool proto.Tool, lang string) proto.Tool {
	tool.Description = strings.TrimSuffix(tool.Description, prompts.MCPLanguageGuidance(lang))
	if len(tool.InputSchema) == 0 {
		tool.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	tool.InputSchema = portableByParsing(tool.InputSchema)
	if tool.Name == "phone_clipboard_set" {
		tool.InputSchema, tool.Description = ClipboardFileDefinition(tool.InputSchema, tool.Description)
	}
	return tool
}

func forgetCleanSchemas() {
	cleanSchemas.mu.Lock()
	defer cleanSchemas.mu.Unlock()
	cleanSchemas.m = nil
}

func sameSlice(a, b json.RawMessage) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// checkPortable asks twice, so a schema is met both before and after it could be remembered.
func checkPortable(t *testing.T, schema json.RawMessage) {
	t.Helper()
	before := bytes.Clone(schema)
	want := portableByParsing(schema)
	for call := range 2 {
		got := Portable(schema)
		if !bytes.Equal(got, want) || (got == nil) != (want == nil) {
			t.Fatalf("call %d: Portable(%.300q) = %.300q, want %.300q", call, before, got, want)
		}
		if sameSlice(got, schema) != sameSlice(want, schema) {
			t.Fatalf("call %d: Portable(%.300q) returned the wrong slice", call, before)
		}
	}
	if !bytes.Equal(schema, before) {
		t.Fatalf("Portable changed its input %.300q", before)
	}
}

func TestPortableMatchesParsingOnRealTools(t *testing.T) {
	forgetCleanSchemas()
	for _, lang := range []string{"", "en", "ja"} {
		for _, tool := range realTools(lang) {
			checkPortable(t, tool.InputSchema)
			checkPortable(t, prompts.SOTATool(tool.Name, lang).InputSchema)
		}
	}
}

func TestPortableMatchesParsingOnEdges(t *testing.T) {
	forgetCleanSchemas()
	checkPortable(t, nil)
	for _, schema := range []string{
		``, ` `, `null`, `true`, `{}`, " {}\n", `[]`, `{`, `nul`, `{}x`, `{} {}`, `{"enum":[""]} x`,
		`{"enum":[]}`, `{"enum":[""]}`, `{"enum":["a",""]}`, `{"enum":[{},[],null,""]}`, `{"required":"a","enum":""}`,
		`{"enum":["a"],"enum":[""]}`, `{"enum":[""],"enum":["a"]}`, `{"required":["a"],"required":[]}`,
		`{"properties":{"a":{}},"properties":{"b":{}},"required":["a"]}`, `{"properties":null,"required":["a"]}`,
		`{"\u0065num":[""]}`, `{"properties":{"\u0061":{}},"required":["a"]}`,
		"{\"properties\":{\"\xff\":{}},\"required\":[\"\xfe\"]}", "{\"title\":\"\u2028<&>\",\"enum\":[\"\"]}",
		`{"const":{"required":["x"],"enum":[""]}}`,
		`{"maximum":123456789012345678901234567890}`, `{"maximum":123456789012345678901234567890,"enum":["",1e400]}`,
		strings.Repeat(`{"not":`, 10001) + `{}` + strings.Repeat(`}`, 10001),
		seedImport, linkWithOneOf,
	} {
		checkPortable(t, json.RawMessage(schema))
	}
}

func TestPortableMatchesParsingOnEditedTools(t *testing.T) {
	forgetCleanSchemas()
	rng := rand.New(rand.NewSource(1))
	pieces := []string{`"required":["zz"],`, `"enum":["",1],`, `"enum":[],`, `"properties":{},`,
		`"not":{"required":["q"]},`, `{`, `}`, `,`, `\u0061`, "\xff", ` `}
	tools := realTools("en")
	for range 2000 {
		schema := tools[rng.Intn(len(tools))].InputSchema
		at := rng.Intn(len(schema))
		if brace := bytes.IndexByte(schema[at:], '{'); brace >= 0 {
			at += brace + 1
		}
		piece := json.RawMessage(pieces[rng.Intn(len(pieces))])
		checkPortable(t, slices.Concat(schema[:at], piece, schema[at:]))
	}
}

func TestPortableRemembersOnlyCleanSchemas(t *testing.T) {
	forgetCleanSchemas()
	for _, schema := range []string{seedImport, linkWithOneOf} {
		Portable(json.RawMessage(schema))
		if n := len(cleanSchemas.m); n != 0 {
			t.Fatalf("%.80q was remembered", schema)
		}
	}
	clean := `{"type":"object","properties":{"id":{"type":"string"}}}`
	for range 2 {
		own := json.RawMessage(clean)
		if got := Portable(own); !sameSlice(got, own) {
			t.Fatal("a clean schema did not come back as the caller's own slice")
		}
		if n := len(cleanSchemas.m); n != 1 {
			t.Fatalf("%d digests kept for one clean schema", n)
		}
	}
}

// A digest put in by hand shows that a remembered schema is not decoded again.
func TestPortableTrustsARememberedDigest(t *testing.T) {
	forgetCleanSchemas()
	t.Cleanup(forgetCleanSchemas)
	schema := json.RawMessage(seedImport)
	cleanSchemas.add(sha256.Sum256(schema))
	if got := Portable(schema); !sameSlice(got, schema) {
		t.Fatal("a remembered schema was decoded again")
	}
}

func TestPortableFollowsABufferUsedAgain(t *testing.T) {
	forgetCleanSchemas()
	buf := json.RawMessage(`{"enum":["a","b"]}`)
	if got := Portable(buf); !sameSlice(got, buf) {
		t.Fatal("rewrote a clean schema")
	}
	copy(buf, `{"enum":["a", ""]}`)
	if got := Portable(buf); string(got) != `{"enum":["a"]}` {
		t.Fatalf("Portable = %s after the buffer changed", got)
	}
}

func TestPortableFixesAFreshSliceEveryTime(t *testing.T) {
	schema := json.RawMessage(linkWithOneOf)
	want := portableByParsing(schema)
	for call := range 3 {
		got := Portable(schema)
		if !bytes.Equal(got, want) {
			t.Fatalf("call %d: Portable = %s, want %s", call, got, want)
		}
		clear(got)
	}
	if string(schema) != linkWithOneOf {
		t.Fatal("a fixed schema shares bytes with the input")
	}
}

func TestCleanSchemasStayBounded(t *testing.T) {
	forgetCleanSchemas()
	for i := range 3 * cleanSchemasMost {
		Portable(fmt.Appendf(nil, `{"title":"%d"}`, i))
		if n := len(cleanSchemas.m); n != i%cleanSchemasMost+1 {
			t.Fatalf("%d digests kept after %d schemas", n, i+1)
		}
	}
}

func TestSOTADefinitionMatchesRenderingEveryTime(t *testing.T) {
	tools := slices.Concat([]proto.Tool{{Name: "bare"}}, realTools("en"), realTools("ja"))
	for _, tool := range tools {
		for _, lang := range []string{"", "en", "zh-Hans", "ja", "xx"} {
			if got, want := SOTADefinition(tool, lang), sotaByRendering(tool, lang); !reflect.DeepEqual(got, want) {
				t.Fatalf("SOTADefinition(%s, %q) = %.300q %.300q, want %.300q %.300q", tool.Name, lang,
					got.Description, got.InputSchema, want.Description, want.InputSchema)
			}
		}
	}
}

func TestLanguageGuidanceIsRemembered(t *testing.T) {
	guidances.Clear()
	for _, lang := range []string{"", "en", "ja"} {
		want := languageGuidance(lang)
		if got, ok := guidances.Load(lang); !ok || got != want {
			t.Errorf("the guidance for %q was not remembered", lang)
		}
	}
}

func TestPortableAndGuidanceConcurrently(t *testing.T) {
	forgetCleanSchemas()
	guidances.Clear()
	tools := realTools("en")
	fixed := portableByParsing(json.RawMessage(linkWithOneOf))
	langs := []string{"", "en", "ja"}
	var texts []string
	for _, lang := range langs {
		texts = append(texts, prompts.MCPLanguageGuidance(lang))
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 300 {
				shared := tools[(g+i)%len(tools)].InputSchema
				if !sameSlice(Portable(shared), shared) {
					t.Error("a clean schema did not come back as it was")
				}
				distinct := json.RawMessage(fmt.Sprintf(`{"title":"%d-%d"}`, g, i))
				if !sameSlice(Portable(distinct), distinct) {
					t.Error("a distinct clean schema did not come back as it was")
				}
				got := Portable(json.RawMessage(linkWithOneOf))
				if !bytes.Equal(got, fixed) {
					t.Error("a schema that needs fixing was not fixed")
				}
				clear(got)
				if l := (g + i) % len(langs); languageGuidance(langs[l]) != texts[l] {
					t.Errorf("wrong guidance for %q", langs[l])
				}
			}
		})
	}
	wg.Wait()
}
