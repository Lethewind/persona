package desktop

import (
	"strings"
	"testing"
)

// The gateway's model list is the first JSON value of its answer, as the node read it before #35431: bytes after
// it do not throw the gateway's list away for the profile's static one.
func TestMapGatewayModelsReadsTheFirstValue(t *testing.T) {
	for _, body := range []string{`{"data":[{"id":"claude-sonnet-x"}]}`, `{"data":[{"id":"claude-sonnet-x"}]}` + "\n{}"} {
		got := MapGatewayModels(strings.NewReader(body), AppConfig{})
		if len(got) != 1 || got[0].ID != "claude-sonnet-x" {
			t.Fatalf("%q: %+v, want the gateway's one model", body, got)
		}
	}
	if got := MapGatewayModels(strings.NewReader(`{"data":`), AppConfig{}); got != nil {
		t.Fatalf("a cut answer: %+v, want nil", got)
	}
}
