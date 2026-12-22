package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// checkedSettingsStore is the manager database's revision-checked multi-row transaction. It is the same facility the
// approved settings batch uses: every expected row is compared and every value is written in one database transaction,
// so a conflict or an error rolls all of them back.
type checkedSettingsStore interface {
	SettingsWithRevisions(context.Context, map[string]any) (map[string]int64, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

// A definite compare conflict is replayed against a fresh snapshot. A layout change then fails the adapter's own
// revision check and becomes the usual 409; only an independent profile edit can let the same request commit.
const backgroundPatchAttempts = 8

// patchChecked commits the public layout row and, when the batch moves the managed fold leaf, the canonical profile
// field in one checked settings transaction. Notifications run only after that transaction commits.
func (h handler) patchChecked(w http.ResponseWriter, ctx context.Context, st checkedSettingsStore, owner assistantwire.UIPlacementOwnerRef,
	view placementView, req assistantwire.UIPlacementPatch) {
	layoutKey := settingKey(owner)
	var timelineFold *bool
	for attempt := 1; ; attempt++ {
		var beforeRaw json.RawMessage
		revisions, err := st.SettingsWithRevisions(ctx, map[string]any{layoutKey: &beforeRaw})
		if err != nil {
			unavailable(w)
			return
		}
		switch {
		case req.Owner != owner:
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch})
			return
		case !validBatchSize(req.Operations):
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
			return
		case len(beforeRaw) == 0:
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true})
			return
		}

		if hasTimelineAdoption(req.Operations) {
			timelineFold, err = h.readTimelineFold(ctx, beforeRaw, timelineFold)
			if err != nil {
				unavailable(w)
				return
			}
		}
		record := view.record(beforeRaw)
		record.TimelineFold = timelineFold
		update, err := uiplacementsadapt.Patch(record, view.recommendation, req, newRevision())
		if err != nil {
			unavailable(w)
			return
		}
		if update.Rejection != nil {
			reject(w, *update.Rejection)
			return
		}
		if len(update.Stored) > maxRecordBytes {
			apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
			return
		}

		targetVis, sync := backgroundCommittedSync(beforeRaw, update.Stored, view, req.Operations)
		requestedVis, explicitSet := backgroundActivityVisibility(req.Operations)
		writeFold := !update.TimelineOnly && (sync || explicitSet)
		values := map[string]any{layoutKey: update.Stored}
		expected := map[string]int64{layoutKey: revisions[layoutKey]}
		if writeFold {
			visibility := requestedVis
			if sync {
				visibility = targetVis
			}
			folded, supported := BackgroundActivityFolded(visibility)
			if !supported {
				unavailable(w)
				return
			}
			var profileRaw json.RawMessage
			profileRevisions, err := st.SettingsWithRevisions(ctx, map[string]any{backgroundActivityProfileKey: &profileRaw})
			if err != nil {
				unavailable(w)
				return
			}
			nextProfile, err := mergeBackgroundActivityFold(profileRaw, folded)
			if err != nil {
				unavailable(w)
				return
			}
			values[backgroundActivityProfileKey] = nextProfile
			expected[backgroundActivityProfileKey] = profileRevisions[backgroundActivityProfileKey]
		}

		_, saved, err := st.CompareSettingsRevisions(ctx, expected, values)
		if err != nil {
			unavailable(w)
			return
		}
		if !saved {
			if attempt >= backgroundPatchAttempts {
				reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true})
				return
			}
			continue
		}

		if writeFold {
			h.backgroundActivity.profileCommitted(ctx)
		}
		scopes := update.Scopes
		if len(scopes) == 0 {
			scopes = changedScopes(req.Operations)
		}
		notify(ctx, h.publish, assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: update.Receipt.Layout.Revision, Scopes: scopes,
		})
		apierr.WriteJSON(w, update.Receipt)
		return
	}
}
