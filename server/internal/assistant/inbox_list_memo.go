package assistant

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// inboxListMemoOn: off, GET /api/v1/inbox encodes every item again, as before the memo.
const inboxListMemoOn = true

// inboxMemoVerify is set by the package's tests (TestMain): every list also encodes each kept item again and notes a
// difference (inboxMemoStale), so a change of an item that forgets nothing (touched, ChainAdd, saveInboxPrepared)
// fails the run.
var inboxMemoVerify bool

// inboxListing is the list of all (or not) as the bytes of an answer.
func inboxListing(all bool) ledger.Listing {
	if inboxMemoVerify {
		return ledger.NewListing(all).Verifying(&inboxMemoStale)
	}
	return ledger.NewListing(all)
}

// inboxListResponse is GET /api/v1/inbox's typed answer when the item memo is off. stored_sources is unknown when the
// store could not supply it; an older client ignores it either way.
type inboxListResponse struct {
	AsOf          time.Time                         `json:"as_of"`
	Items         []record.InboxItem                `json:"items"`
	StoredSources *assistantwire.InboxStoredSources `json:"stored_sources,omitempty"`
	Triage        assist.TriageStatus               `json:"triage"`
	AIVisible     bool                              `json:"ai_visible,omitempty"`
}

// writeInboxList writes GET /api/v1/inbox's answer for all (and POST /api/v1/inbox/refresh's): the bytes
// apierr.WriteJSON writes of inboxListResponse, its keys in declaration order, HTML escaped as encoding/json escapes
// them and a newline at the end, with each item's kept bytes in place.
func (s *Service) writeInboxList(w http.ResponseWriter, r *http.Request, all, omitFolded bool) {
	presence := s.inboxPresence(r)
	r, collected := inboxview.StartList(r)
	if inboxListMemoOn {
		var hints inboxview.Hints
		owner := fullRole(r)
		items, ids, asOf, ok := s.inbox.ListBytes(inboxListing(all).Owner(owner).WithoutFolded(omitFolded), owner && s.inboxTodoLinkReader() != nil, &hints)
		collected(len(items))
		if ok {
			if !s.projectInboxBytes(w, r, ids, hints, items) || inboxview.WriteList(w, items, asOf, s.inboxTriageJSON(), presence) {
				return
			}
		}
	}
	q := ledger.NewListQuery(all)
	if omitFolded {
		q = q.WithOmitFolded()
	}
	res := s.inbox.List(q)
	items, asOf := res.Items(), res.AsOf()
	if s.projectInboxItems(w, r, items) {
		apierr.WriteJSON(w, inboxListResponse{AsOf: asOf, Items: items, StoredSources: presence, Triage: s.inboxTriage()})
	}
}

func (s *Service) inboxTriageJSON() json.RawMessage {
	raw, _ := json.Marshal(s.inboxTriage()) // Triage contains only strings and counts.
	return raw
}

func (s *Service) projectInboxBytes(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints, raws [][]byte) bool {
	if len(ids) == 0 || !fullRole(r) {
		return true
	}
	projected, ok := s.readInboxProjection(w, r, ids, hints)
	inboxview.AppendProjections(raws, ids, projected)
	return ok
}

// Tests check memoized rows against fresh encodings even when the whole list hits.
var inboxMemoStale inboxview.Verification
