package assistantwire

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/jsonsubset"
)

// Every PlanPermissionReview in spec/fixtures/plan-permissions reads into the generated Go type, writes back as the
// same JSON, and holds to schema/wire/plan-permissions.schema.json (#35900).
func TestPlanPermissionsSamplesRoundTrip(t *testing.T) {
	schemaBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "wire", "plan-permissions.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := jsonsubset.Compile(schemaBytes)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "plan-permissions", "reviews.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name     string `json:"name"`
			Expected struct {
				Review json.RawMessage `json:"review"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("spec/fixtures/plan-permissions/reviews.json has no cases")
	}
	for _, c := range doc.Cases {
		var got PlanPermissionReview
		d := json.NewDecoder(bytes.NewReader(c.Expected.Review))
		d.DisallowUnknownFields()
		if err := d.Decode(&got); err != nil {
			t.Fatalf("%s: decode: %v", c.Name, err)
		}
		out, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var wantVal, gotVal any
		if err := json.Unmarshal(c.Expected.Review, &wantVal); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out, &gotVal); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(wantVal, gotVal) {
			t.Errorf("%s: round-trip mismatch\n want %s\n got  %s", c.Name, c.Expected.Review, out)
		}
		if problem := checkTodoView(t, root, "PlanPermissionReview", out); problem != "" {
			t.Errorf("%s: schema violation: %s", c.Name, problem)
		}
	}
}
