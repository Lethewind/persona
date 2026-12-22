package ledger

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

func TestMapRetryNoticeMovesToUserAndSystemStaysStatic(t *testing.T) {
	var requests []model.Request
	m := &stubMapModel{fn: func(attempt int, r model.Request) (any, error) {
		requests = append(requests, r)
		if attempt == 1 {
			return mapOutput{Mappings: []mapAssignment{{EntryID: "e1", Text: "область"}}}, nil
		}
		return mapOutput{}, nil
	}}
	res := &MapResult{}
	_, contaminated, err := callMapWithPurityGuard(context.Background(), m, model.Small, "", "en",
		mapInput{Language: "en"}, 4000, false, res, true)
	if err != nil {
		t.Fatal(err)
	}
	if contaminated != 1 || len(requests) != 2 {
		t.Fatalf("contaminated = %d, requests = %d; want 1 and 2", contaminated, len(requests))
	}
	if requests[0].System != requests[1].System {
		t.Fatal("retry changed the system prompt")
	}
	if strings.Contains(requests[0].User, "retry_notice") {
		t.Fatal("first request unexpectedly carries a retry notice")
	}
	if !strings.Contains(requests[1].User, "retry_notice") {
		t.Fatal("retry notice is missing from the user payload")
	}
	if !requests[0].CacheSystem || !requests[1].CacheSystem {
		t.Fatal("the repeated map batch did not keep the cache policy on both attempts")
	}
}
