package imessage

// parity_test.go replays the reader goldens T16271-2 wrote from the built-in reader at the persona commit pinned
// in ../../port.json (testdata/parity/reader/*.json). Each golden is one serveLocalConnector case
// {method, params, mac, result} or {method, params, mac, error:{code, message}}; this package's Serve is the
// verbatim port of that dispatch, so every decoded result JSON and every error code+message must match. The hub
// goldens (testdata/parity/hub/*.json) are consumed by the E2-E4 hub program tests.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

// parityGolden is one reader/*.json file, the same envelope the parity writer records.
type parityGolden struct {
	Name   string          `json:"-"` // the golden file name without .json, set by the loader
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Mac    bool            `json:"mac"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// parityRoot returns the extension-root testdata directory from this package's test working directory
// (internal/imessage).
func parityRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "..", "..", "testdata")
}

func loadParityReaderCases(t *testing.T) []parityGolden {
	t.Helper()
	dir := filepath.Join(parityRoot(t), "parity", "reader")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read parity reader goldens: %v", err)
	}
	var cases []parityGolden
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var g parityGolden
		if err := json.Unmarshal(raw, &g); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		g.Name = strings.TrimSuffix(e.Name(), ".json")
		cases = append(cases, g)
	}
	if len(cases) == 0 {
		t.Fatal("no parity reader cases found")
	}
	return cases
}

// parityErrorEnvelope maps a Serve error to the {code, message} envelope the golden records, exactly as the
// writer's parityErrorOf mapped the built-in *rpc.Error (an error without a wire code keeps code "").
func parityErrorEnvelope(err error) (code, message string) {
	var ee *ext.Error
	if errors.As(err, &ee) {
		return ee.Code, ee.Message
	}
	return "", err.Error()
}

// newParityReader builds the reader the parity consumer drives: the copied synthetic home by absolute path,
// sqlite3 from PATH (the same -json check the copied tests use; the suite requires sqlite3 >= 3.33), the
// resident-node via value and the Persona app path the launchd guide names.
func newParityReader(t *testing.T) *Reader {
	t.Helper()
	return &Reader{
		Home:       filepath.Join(parityRoot(t), "home"),
		SQLite:     sqlite3WithJSON(t),
		Via:        "launchd",
		Executable: "/Applications/Persona.app/Contents/MacOS/personad",
	}
}

func TestParityReaderGoldens(t *testing.T) {
	ctx := context.Background()
	cases := loadParityReaderCases(t)
	r := newParityReader(t)
	for _, g := range cases {
		t.Run(g.Name, func(t *testing.T) {
			got, err := Serve(ctx, r, g.Mac, g.Method, g.Params)
			if g.Error != nil {
				if err == nil {
					t.Fatalf("Serve succeeded with %s, want error %+v", mustJSON(got), g.Error)
				}
				code, msg := parityErrorEnvelope(err)
				if code != g.Error.Code || msg != g.Error.Message {
					t.Fatalf("error = {%q, %q}, want {%q, %q} (raw: %v)", code, msg, g.Error.Code, g.Error.Message, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Serve: %v", err)
			}
			gotJSON, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var gotAny, wantAny any
			if err := json.Unmarshal(gotJSON, &gotAny); err != nil {
				t.Fatalf("decode got: %v\n%s", err, gotJSON)
			}
			if err := json.Unmarshal(g.Result, &wantAny); err != nil {
				t.Fatalf("decode golden: %v", err)
			}
			if !reflect.DeepEqual(gotAny, wantAny) {
				t.Errorf("result JSON differs from the built-in golden\n got: %s\nwant: %s",
					mustIndent(gotJSON), mustIndent(g.Result))
			}
		})
	}
}

// TestParityWritesNoData runs every parity case with PERSONA_EXTENSION_DATA pointed at an empty directory and
// asserts the reader/Serve path leaves it empty: the Mac program reads only the Messages and address-book files
// through sqlite3 and writes nothing under its data directory (it has no data of its own).
func TestParityWritesNoData(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PERSONA_EXTENSION_DATA", dataDir)
	ctx := context.Background()
	cases := loadParityReaderCases(t)
	r := newParityReader(t)
	for _, g := range cases {
		_, _ = Serve(ctx, r, g.Mac, g.Method, g.Params)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the reader wrote %v under PERSONA_EXTENSION_DATA=%s", names, dataDir)
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "<marshal error: " + err.Error() + ">"
	}
	return string(b)
}

func mustIndent(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}
