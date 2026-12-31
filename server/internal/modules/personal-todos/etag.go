package personaltodos

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reqbody"
)

// personalTodoListRevision is an optional cheap revision probe implemented by the shared to-do ledger.
// It stays a module-local capability assertion (matching personalTodoSource) so modapi.PersonalTodoPort
// retains its pinned public surface.
type personalTodoListRevision interface {
	ListRevision(ctx context.Context) (string, bool)
}

type listETagState = reqbody.ListETagCache

func newListETagState() *listETagState { return reqbody.NewListETagCache() }

func listDayBucket(now time.Time, loc *time.Location) string { return reqbody.DayBucket(now, loc) }

func listRevisionETag(baseKey string, nextBoundary time.Time) string {
	return reqbody.RevisionWeakETag("pt1", baseKey, nextBoundary)
}

func listBodyETag(scope, dayBucket string, raw []byte) string {
	return reqbody.BodyWeakETag("pt1", scope, dayBucket, raw)
}

func writeNotModified(w http.ResponseWriter, tag string) { reqbody.WriteNotModified(w, tag) }

func writeTaggedJSON(w http.ResponseWriter, r *http.Request, tag string, raw []byte) {
	reqbody.WriteTaggedJSON(w, r, tag, raw)
}
