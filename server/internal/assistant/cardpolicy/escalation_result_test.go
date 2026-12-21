package cardpolicy

import (
	"encoding/json"
	"testing"
)

func TestEscalationResultIsBackgroundJSON(t *testing.T) {
	text, err := EscalationResult(`The card went one level up its custody chain, to "lead".`)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Background bool   `json:"background"`
		Message    string `json:"message"`
	}
	if json.Unmarshal([]byte(text), &got) != nil || !got.Background || got.Message != `The card went one level up its custody chain, to "lead".` {
		t.Fatalf("not background JSON: %s", text)
	}
}
