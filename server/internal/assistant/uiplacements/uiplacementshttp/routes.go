// Package uiplacementshttp serves the Manager's placement resource over HTTP.
//
//persona:layer application
package uiplacementshttp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxOperations      = 64
	maxConfirmedLeaves = 256
	maxRecordBytes     = 256 << 10
)

// Store provides a read of the committed row and an atomic edit, including first write.
type Store interface {
	Setting(context.Context, string, any) (bool, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

type handler struct {
	manager       assistantwire.UIPlacementManagerID
	store         func() Store
	publish       func(context.Context, assistantwire.UIPlacementInvalidation)
	initialPublic func() []assistantwire.UIPlacementBucket
	public        assistantwire.UIPlacementRecommendation
	presentation  assistantwire.UIPlacementRecommendation
	// backgroundActivity bridges the core/message.background-activity leaf to the canonical
	// assistant.main_background_folded setting. Nil in unit tests and deployments without the
	// assistant profile seam; the catalog and generic placement behavior still work without it.
	backgroundActivity *BackgroundActivityBridge
}

// RouteOption configures optional handler seams.
type RouteOption func(*handler)

// WithBackgroundActivityBridge installs the single-source bridge for the background-activity leaf.
func WithBackgroundActivityBridge(bridge *BackgroundActivityBridge) RouteOption {
	return func(h *handler) { h.backgroundActivity = bridge }
}

// Routes binds each exact resource to this Manager and its independently stored owner records. The variadic options
// keep the historical five-argument call sites (including tests) unchanged.
func Routes(bind func(string, http.HandlerFunc), manager string, store func() Store, publish func(context.Context, assistantwire.UIPlacementInvalidation), initialPublic func() []assistantwire.UIPlacementBucket, options ...RouteOption) {
	h := handler{manager: assistantwire.UIPlacementManagerID(manager), store: store, publish: publish,
		initialPublic: initialPublic, public: publicRecommendation()}
	h.presentation = presentationRecommendation(h.public)
	for _, option := range options {
		option(&h)
	}
	bind(assistantwire.RouteUIPlacementsGet, h.serve)
	bind(assistantwire.RouteUIPlacementsPatch, h.serve)
	bind(assistantwire.RoutePrivatePlacementsGet, h.serve)
	bind(assistantwire.RoutePrivatePlacementsPatch, h.serve)
}

func (h handler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	owner := assistantwire.UIPlacementOwnerRef{
		HubScope: r.Header.Get(assistantwire.UIPlacementHubHeader), ManagerID: h.manager,
		Kind: assistantwire.UIPlacementOwnerKindHubPublic,
	}
	if id := r.PathValue("id"); id != "" {
		if id != h.manager.String() {
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch})
			return
		}
		owner.Kind = assistantwire.UIPlacementOwnerKindAssistantPrivate
	}
	query := r.URL.Query()
	timelineRequested := query.Has(assistantwire.UIPlacementTimelineQuery)
	if timelineRequested && (owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || !assistantwire.ValidUIPlacementTimelineQuery(query)) {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	st := h.store()
	if owner.HubScope == "" || st == nil {
		unavailable(w)
		return
	}
	view := placementView{recommendation: h.public}
	if values, requested := r.URL.Query()["view"]; requested {
		if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || len(values) != 1 || values[0] != assistantwire.CapabilityUIPlacementsEntryPresentationV1 {
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
			return
		}
		view = placementView{recommendation: h.presentation, unified: true}
	} else if owner.Kind == assistantwire.UIPlacementOwnerKindAssistantPrivate {
		var err error
		view.recommendation, err = privateRecommendation(r.Context(), st)
		if err != nil {
			unavailable(w)
			return
		}
	}
	if timelineRequested {
		view.timeline = true
		view.recommendation = timelineRecommendation(view.recommendation)
	}
	if r.Method == http.MethodPatch {
		h.patch(w, r, st, owner, view)
	} else {
		h.get(w, r, st, owner, view)
	}
}

type placementView struct {
	recommendation assistantwire.UIPlacementRecommendation
	unified        bool
	timeline       bool
}

func (view placementView) record(raw json.RawMessage) uiplacementsadapt.Record {
	return uiplacementsadapt.Record{Stored: raw, EntryPresentation: view.unified, IncludeTimeline: view.timeline}
}

// backgroundScopeVisibilityMap resolves the managed leaf's effective visibility in a committed placement row for
// every scope the adapter projects, keyed by wire scope. It applies the same projection the read path uses but
// deliberately does not run canonical reconciliation, so two committed rows can be diffed as stored. ok is false
// when the row cannot be read.
func backgroundScopeVisibilityMap(raw json.RawMessage, view placementView) (map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility, bool) {
	state, err := uiplacementsadapt.Read(view.record(raw), view.recommendation)
	if err != nil {
		return nil, false
	}
	vis := make(map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility)
	for _, bucket := range state.Effective {
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == messageBackgroundActivity {
				vis[bucket.Scope] = entry.Visibility
			}
		}
	}
	return vis, true
}

// resolveBackgroundScopeVisibility returns the leaf visibility for scope, falling back through the ancestor chain
// host:formFactor -> formFactor -> global when a narrower scope is absent from the projection. A scope can disappear
// from projection after its sole override is cleared (the layout/recommendation no longer names it), and the restored
// image can bring it back; the ancestor fallback keeps that move visible on both sides of the diff.
func resolveBackgroundScopeVisibility(vis map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility, scope assistantwire.UIPlacementScope) (assistantwire.UIPlacementVisibility, bool) {
	if v, ok := vis[scope]; ok {
		return v, true
	}
	if _, formFactor, ok := strings.Cut(scope.String(), ":"); ok && formFactor != "" {
		if v, ok := vis[assistantwire.UIPlacementScope(formFactor)]; ok {
			return v, true
		}
	}
	if v, ok := vis[assistantwire.UIPlacementScope("global")]; ok {
		return v, true
	}
	return "", false
}

// backgroundExplicitSetTarget returns the target scope of the last explicit set_visibility operation on the managed
// leaf. A batch sends one edit per leaf; the last write wins, matching sequential adapter application.
func backgroundExplicitSetTarget(ops []assistantwire.UIPlacementOp) (assistantwire.UIPlacementScope, bool) {
	var scope assistantwire.UIPlacementScope
	found := false
	for _, op := range ops {
		if op.Op != assistantwire.UIPlacementOpSetVisibility || op.Target == nil || op.Target.ID != messageBackgroundActivity {
			continue
		}
		scope = op.Target.Scope
		found = true
	}
	return scope, found
}

// backgroundCommittedSync resolves the canonical fold visibility a committed placement batch must write after a PATCH
// or persona_settings restore. It diffs the leaf across the union of projected scopes in the before and after rows, so
// a move confined to a legacy narrower scope (clear/restore of ios:compact, harmony:compact, android:compact) is
// detected even when the global sheet never changes. The target rule is:
//
//  1. global moved (beforeGlobal != afterGlobal): target afterGlobal;
//  2. otherwise one or more narrower scopes moved: if every moved narrow scope's post visibility agrees on one
//     supported value, target that value; otherwise fall back to afterGlobal;
//  3. nothing moved: sync only when the batch explicitly targets the leaf. An explicit set_visibility resolves the
//     committed after value at its own target scope (so a same-value rewrite on a legacy narrow scope still expresses
//     intent); any other touched batch uses afterGlobal. An unrelated edit (move_before, order/slot clear) returns
//     sync=false and never clobbers a canonical value changed out of band.
func backgroundCommittedSync(beforeRaw, afterRaw json.RawMessage, view placementView, ops []assistantwire.UIPlacementOp) (assistantwire.UIPlacementVisibility, bool) {
	after, afterOK := backgroundScopeVisibilityMap(afterRaw, view)
	if !afterOK {
		return "", false
	}
	before, beforeOK := backgroundScopeVisibilityMap(beforeRaw, view)
	target := backgroundSyncDecision(before, beforeOK, after, afterOK, ops)
	return target, target != ""
}

// backgroundSyncDecision applies the three-tier target rule to two already-projected scope visibility maps. It is
// separated from row loading so the absent-scope ancestor fallback and disagreement paths can be pinned with synthetic
// projections.
func backgroundSyncDecision(before map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility, beforeOK bool, after map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility, afterOK bool, ops []assistantwire.UIPlacementOp) assistantwire.UIPlacementVisibility {
	afterGlobal, afterGlobalOK := resolveBackgroundScopeVisibility(after, "global")
	beforeGlobal, beforeGlobalOK := resolveBackgroundScopeVisibility(before, "global")
	if beforeOK && afterGlobalOK && beforeGlobalOK && beforeGlobal != afterGlobal {
		return afterGlobal
	}

	scopes := make(map[assistantwire.UIPlacementScope]struct{})
	for scope := range before {
		scopes[scope] = struct{}{}
	}
	for scope := range after {
		scopes[scope] = struct{}{}
	}
	var movedAfter []assistantwire.UIPlacementVisibility
	for scope := range scopes {
		if scope == "global" {
			continue
		}
		beforeVis, beforePresent := resolveBackgroundScopeVisibility(before, scope)
		afterVis, afterPresent := resolveBackgroundScopeVisibility(after, scope)
		if !beforePresent || !afterPresent || beforeVis == afterVis {
			continue
		}
		movedAfter = append(movedAfter, afterVis)
	}
	if len(movedAfter) > 0 {
		target := movedAfter[0]
		unanimous := true
		for _, vis := range movedAfter[1:] {
			if vis != target {
				unanimous = false
				break
			}
		}
		if unanimous {
			if _, supported := BackgroundActivityFolded(target); supported {
				return target
			}
		}
		if afterGlobalOK {
			return afterGlobal
		}
		return target
	}

	if !backgroundActivityVisibilityTouched(ops) {
		return ""
	}
	if scope, explicit := backgroundExplicitSetTarget(ops); explicit {
		if target, ok := resolveBackgroundScopeVisibility(after, scope); ok {
			return target
		}
	}
	if afterGlobalOK {
		return afterGlobal
	}
	return ""
}

// A Manager can be rebound to another Hub. A previously accepted layout belongs to its original complete owner.
func settingKey(owner assistantwire.UIPlacementOwnerRef) string {
	return strings.Join([]string{"ui_placements", string(owner.Kind), owner.HubScope, owner.ManagerID.String()}, "/")
}

func (h handler) get(w http.ResponseWriter, r *http.Request, st Store, owner assistantwire.UIPlacementOwnerRef, view placementView) {
	ctx, key := r.Context(), settingKey(owner)
	var stored json.RawMessage
	found, err := st.Setting(ctx, key, &stored)
	if err == nil && !found {
		stored, err = st.UpdateSetting(ctx, key, func(current json.RawMessage) (json.RawMessage, error) {
			if len(current) != 0 {
				return nil, nil
			}
			baseline := view.recommendation.Baseline
			if owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic {
				baseline = h.public.Baseline
				if h.initialPublic != nil {
					baseline = h.initialPublic()
				}
			}
			row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, newRevision(), baseline)
			if len(row.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			return row.Stored, err
		})
	}
	if err != nil {
		unavailable(w)
		return
	}
	state, err := uiplacementsadapt.Read(view.record(stored), view.recommendation)
	if err != nil || state.Layout.Owner != owner {
		unavailable(w)
		return
	}
	// The canonical fold bool wins on every read (legacy and negotiated presentation views), so historical rows and
	// rows edited from another side converge. A canonical read failure leaves the stored projection usable; the
	// settings layer serves its last-good value.
	if h.backgroundActivity != nil && owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic {
		_ = h.backgroundActivity.Reconcile(ctx, &state)
	}
	apierr.WriteJSON(w, state)
}

var errRecordTooLarge = errors.New("placement setting exceeds its size limit")

func (h handler) patch(w http.ResponseWriter, r *http.Request, st Store, owner assistantwire.UIPlacementOwnerRef, view placementView) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, assistantwire.UIPlacementBodyMax))
	if err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	var req assistantwire.UIPlacementPatch
	if err := jsonv2.Unmarshal(body, &req); err != nil {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	if !validateBackgroundActivityOps(req.Operations) {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	if hasTimelineOperations(req.Operations) {
		if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic {
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
			return
		}
		if !view.timeline {
			view.timeline = true
			view.recommendation = timelineRecommendation(view.recommendation)
		}
	}
	// The settings-row bridge can stage the canonical profile fold in the same checked transaction as the layout.
	// Other Store implementations keep the historical single-row path below.
	if owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && h.backgroundActivity.commitsProfileRow() {
		if checked, ok := st.(checkedSettingsStore); ok {
			h.patchChecked(w, r.Context(), checked, owner, view, req)
			return
		}
	}
	var result uiplacementsadapt.Record
	var beforeRaw json.RawMessage
	var timelineFold *bool
	if hasTimelineAdoption(req.Operations) && h.backgroundActivity != nil {
		var current json.RawMessage
		found, err := st.Setting(r.Context(), settingKey(owner), &current)
		if err != nil {
			unavailable(w)
			return
		}
		if found {
			timelineFold, err = h.readTimelineFold(r.Context(), current, timelineFold)
			if err != nil {
				unavailable(w)
				return
			}
		}
	}
	_, err = st.UpdateSetting(r.Context(), settingKey(owner), func(current json.RawMessage) (json.RawMessage, error) {
		switch {
		case req.Owner != owner:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}
		case !validBatchSize(req.Operations):
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}
		case len(current) == 0:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true}
		default:
			// Capture the pre-commit row bytes the adapter patches, so the post-commit sync can diff every scope
			// (including legacy narrower sheets) and tell a leaf move (clear/adopt/undo) from an unrelated edit.
			beforeRaw = append(json.RawMessage(nil), current...)
			record := view.record(current)
			record.TimelineFold = timelineFold
			update, err := uiplacementsadapt.Patch(record, view.recommendation, req, newRevision())
			if err != nil {
				return nil, err
			}
			if len(update.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			result = update
		}
		return result.Stored, nil
	})
	switch {
	case errors.Is(err, errRecordTooLarge):
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
	case err != nil:
		unavailable(w)
	case result.Rejection != nil:
		reject(w, *result.Rejection)
	default:
		scopes := result.Scopes
		if len(scopes) == 0 {
			scopes = changedScopes(req.Operations)
		}
		// Converge the canonical profile bool with the committed placement leaf on both wire views. The placement
		// row remains the generic layout/revision record; read-side reconciliation makes the bool authoritative.
		//
		// Sync from the committed before/after rows rather than the request op: clear_override, adopt_recommendation
		// and undo_grouped_adoption do not carry the final visibility, and the adapter resolves it. The diff covers
		// every scope so a move confined to a legacy narrower sheet is not missed. An explicit leaf set always
		// expresses intent (including a same-value rewrite that must win over an out-of-band canonical change); every
		// other batch syncs only when a committed leaf actually moved, so an unrelated layout edit never clobbers a
		// fold value changed from another surface.
		if h.backgroundActivity != nil && owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && !result.TimelineOnly {
			targetVis, sync := backgroundCommittedSync(beforeRaw, result.Stored, view, req.Operations)
			requestedVis, explicitSet := backgroundActivityVisibility(req.Operations)
			if sync {
				if err := h.backgroundActivity.SetVisibility(r.Context(), targetVis); err != nil {
					unavailable(w)
					return
				}
			} else if explicitSet {
				// Projection unreadable but the validated request carries the value; preserve the direct-write seam.
				if err := h.backgroundActivity.SetVisibility(r.Context(), requestedVis); err != nil {
					unavailable(w)
					return
				}
			}
		}
		notify(r.Context(), h.publish, assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: result.Receipt.Layout.Revision, Scopes: scopes,
		})
		apierr.WriteJSON(w, result.Receipt)
	}
}

func notify(ctx context.Context, publish func(context.Context, assistantwire.UIPlacementInvalidation), event assistantwire.UIPlacementInvalidation) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	publish(ctx, event)
}

func validBatchSize(operations []assistantwire.UIPlacementOp) bool {
	if len(operations) == 0 || len(operations) > maxOperations {
		return false
	}
	var confirmed int
	for _, op := range operations {
		confirmed += len(op.Confirmed)
	}
	return confirmed <= maxConfirmedLeaves
}

func changedScopes(operations []assistantwire.UIPlacementOp) []assistantwire.UIPlacementScope {
	// The adapter owns the same scope derivation for persisted markers; delegate so the HTTP broadcast and the
	// stored undo scopes never diverge. Target-less ops (protected undo) contribute no scope here.
	return uiplacementsadapt.OperationScopes(operations)
}

func newRevision() assistantwire.UIPlacementRevision {
	return assistantwire.UIPlacementRevision(rand.Text())
}

func reject(w http.ResponseWriter, rejection assistantwire.UIPlacementRejection) {
	status := http.StatusBadRequest
	switch {
	case rejection.Reread:
		status = http.StatusConflict
	case rejection.Code == assistantwire.UIPlacementRejectCodeOwnerMismatch:
		status = http.StatusForbidden
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	apierr.WriteJSON(w, rejection)
}

func unavailable(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeUIPlacementsUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
}
