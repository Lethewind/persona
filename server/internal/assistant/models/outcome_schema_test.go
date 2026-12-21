package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
)

func TestTodoOutcomeSchemaValid(t *testing.T) {
	s := TodoOutcomeSchema()
	if s == nil {
		t.Fatal("TodoOutcomeSchema returned nil")
	}
	var _ *ai.Schema = s
}
