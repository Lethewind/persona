package uiplacementshttp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Setting uses the public owner's presentation view for persona_settings.
type Setting struct {
	manager w.UIPlacementManagerID
	hello   func(context.Context) w.Hello
	store   func() Store
	publish func(context.Context, w.UIPlacementInvalidation)
	// backgroundActivity links the core/message.background-activity leaf to the canonical
	// assistant.main_background_folded bool for persona_settings get/set/reset/restore. Nil keeps
	// the generic layout tool usable in tests and compositions without the profile seam.
	backgroundActivity *BackgroundActivityBridge
}

// NewSetting binds the same store and publisher as Routes. Discovery never reads the layout row.
func NewSetting(manager string, hello func(context.Context) w.Hello, store func() Store, publish func(context.Context, w.UIPlacementInvalidation)) Setting {
	return Setting{manager: w.UIPlacementManagerID(manager), hello: hello, store: store, publish: publish}
}

// WithBackgroundActivityBridge installs the canonical fold bridge for the persona_settings surface.
func (s Setting) WithBackgroundActivityBridge(b *BackgroundActivityBridge) Setting {
	s.backgroundActivity = b
	return s
}

// NewBackgroundLinkedSetting builds the persona_settings resource with the canonical
// main_background_folded bridge wired in. The bridge is constructed per call over the same
// store seam as Routes; its fold merge is an atomic UpdateSetting row update, so multiple
// bridge instances are safe and no long-lived Service field is required. Keeping the wiring
// inside this subpackage also keeps the assistant-root source-line count from growing.
func NewBackgroundLinkedSetting(manager string, hello func(context.Context) w.Hello, store func() Store, publish func(context.Context, w.UIPlacementInvalidation), afterChange func(context.Context)) Setting {
	bridge := NewStoreBackgroundActivityBridge(store, afterChange)
	return NewSetting(manager, hello, store, publish).WithBackgroundActivityBridge(bridge)
}

var errLayoutChanged = errors.New("Interface Layout changed. Get the current layout and try again")

var ErrUnavailable = errors.New("shared Interface Layout is unavailable on this manager")

func (s Setting) source(ctx context.Context) (w.UIPlacementOwnerRef, Store) {
	owner := s.hello(ctx).UIPlacementsOwner
	if owner.Kind != w.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID != s.manager {
		return owner, nil
	}
	return owner, s.store()
}

// Available reports whether this manager can serve the public layout.
func (s Setting) Available(ctx context.Context) bool {
	_, st := s.source(ctx)
	return st != nil
}

func (s Setting) read(ctx context.Context) (w.UIPlacementState, json.RawMessage, error) {
	owner, st := s.source(ctx)
	if st == nil {
		return w.UIPlacementState{}, nil, ErrUnavailable
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, settingKey(owner), &raw)
	if err != nil {
		return w.UIPlacementState{}, nil, err
	}
	if !found {
		// Preview the same initial state as the apps without committing a row before approval.
		initial, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", UpgradeBaseline())
		if err != nil {
			return w.UIPlacementState{}, nil, err
		}
		raw = initial.Stored
	}
	state, err := readPresentation(raw)
	if err == nil && state.Layout.Owner != owner {
		err = errLayoutChanged
	}
	return state, raw, err
}

func readPresentation(raw json.RawMessage) (w.UIPlacementState, error) {
	return uiplacementsadapt.Read(uiplacementsadapt.Record{Stored: raw, EntryPresentation: true}, presentationRecommendation(publicRecommendation()))
}

// presentationPlacementView is the EntryPresentation view every persona_settings read/edit uses.
func presentationPlacementView() placementView {
	return placementView{recommendation: presentationRecommendation(publicRecommendation()), unified: true}
}

// A restore may remove a newly adopted binding. Only the exact previous row can
// do this. Bind its bytes and a fresh nonce to the committed opaque revision.
type undoLayout struct {
	Nonce    w.UIPlacementRevision `json:"nonce"`
	Scopes   []w.UIPlacementScope  `json:"scopes"`
	Previous []byte                `json:"previous"`
}

func (u undoLayout) revision() w.UIPlacementRevision {
	raw, _ := json.Marshal(u)
	return w.UIPlacementRevision(fmt.Sprintf("%x", sha256.Sum256(raw)))
}

type proposal struct {
	setting Setting
	owner   w.UIPlacementOwnerRef
	base    w.UIPlacementRevision
	next    w.UIPlacementRevision
	stored  json.RawMessage
	undo    undoLayout
	scopes  []w.UIPlacementScope
	changes []layoutDiff
	digest  string
	// backgroundOps are the validated operations of a non-restore proposal. The shared scope-aware sync decision
	// derives explicit-leaf intent from them; a target-less restore carries no ops and relies on the committed
	// before/after visibility diff instead.
	backgroundOps []w.UIPlacementOp
}

// Prepare validates the entire edit in memory. A nil proposal means no visible change.
func (s Setting) Prepare(ctx context.Context, action string, value json.RawMessage) (*proposal, error) {
	state, raw, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	ops, restore, err := operations(state, action, value)
	if err != nil || len(ops) == 0 && restore == nil {
		return nil, err
	}
	p := &proposal{setting: s, owner: state.Layout.Owner, base: state.Layout.Revision, undo: undoLayout{Nonce: newRevision(), Previous: raw}}
	if restore != nil {
		p.scopes = restore.Scopes
	} else {
		p.scopes = changedScopes(ops)
	}
	p.undo.Scopes = p.scopes
	p.next = p.undo.revision()
	if restore != nil {
		if restore.revision() != p.base {
			return nil, errLayoutChanged
		}
		rebound, err := uiplacementsadapt.RebindRevision(uiplacementsadapt.Record{Stored: restore.Previous}, p.next)
		if err != nil {
			return nil, err
		}
		p.stored = rebound.Stored
	} else {
		req := w.UIPlacementPatch{Owner: p.owner, Revision: p.base, Operations: ops}
		result, err := uiplacementsadapt.Patch(uiplacementsadapt.Record{Stored: raw, EntryPresentation: true}, state.Recommendation, req, p.next)
		if err != nil {
			return nil, err
		}
		if result.Rejection != nil {
			return nil, fmt.Errorf("layout edit rejected (%s). Check the entry choices and order with get", result.Rejection.Code)
		}
		p.stored = result.Stored
		p.backgroundOps = ops
	}
	if err != nil {
		return nil, err
	}
	if len(p.stored) > maxRecordBytes {
		return nil, errRecordTooLarge
	}
	after, err := readPresentation(p.stored)
	if err != nil {
		return nil, err
	}
	if after.Layout.Owner != p.owner {
		return nil, errLayoutChanged
	}
	// Diff against the same canonical projection Get returns, not the raw stored row. The canonical bool can have
	// changed out of band (the dedicated main_background_folded setting writes only the profile), leaving the stored
	// leaf stale. Without this overlay an explicit toggle equal to that stale stored value produced an empty diff and
	// was swallowed as "unchanged", so the canonical value never converged. Reconciliation mutates only this read
	// projection; p.undo.Previous still holds the true stored bytes for restore.
	if s.backgroundActivity != nil {
		_ = s.backgroundActivity.Reconcile(ctx, &state)
	}
	p.changes = diffLayouts(state.Effective, after.Effective, p.scopes)
	if len(p.changes) == 0 {
		return nil, nil
	}
	// Approval replay must compare the complete proposal without its fresh revision.
	after.Layout.Revision = p.base
	b, _ := json.Marshal(after.Layout)
	p.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

// Digest identifies the exact proposed state for durable and batch approvals.
func (p *proposal) Digest() string { return p.digest }

// Audit captures changed values and a single-use restore call for reversible settings history.
func (p *proposal) Audit() (json.RawMessage, json.RawMessage, json.RawMessage) {
	before, after := make([]any, 0, len(p.changes)), make([]any, 0, len(p.changes))
	for _, d := range p.changes {
		before = append(before, d.before)
		after = append(after, d.after)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	undo, _ := json.Marshal(map[string]any{"action": "set", "key": "appearance.ui_placements", "value": map[string]any{"restore": p.undo}})
	return a, b, undo
}

// PrepareRestore validates the revision-bound inverse before any row is written.
func (s Setting) PrepareRestore(ctx context.Context, args json.RawMessage) (*proposal, error) {
	var call struct {
		Value struct {
			Restore *undoLayout `json:"restore"`
		} `json:"value"`
	}
	if json.Unmarshal(args, &call) != nil || call.Value.Restore == nil {
		return nil, errLayoutChanged
	}
	raw, _ := json.Marshal(call.Value)
	p, err := s.Prepare(ctx, "set", raw)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errLayoutChanged
	}
	return p, nil
}

// StorageKey identifies the layout row to fence before preparing a batch.
func (s Setting) StorageKey(ctx context.Context) string {
	return settingKey(s.hello(ctx).UIPlacementsOwner)
}

// BackgroundFold includes the linked profile change in the same transaction as the layout.
func (p *proposal) BackgroundFold() (bool, bool) {
	target, sync := backgroundCommittedSync(p.undo.Previous, p.stored, presentationPlacementView(), p.backgroundOps)
	if !sync || p.setting.backgroundActivity == nil {
		return false, false
	}
	return BackgroundActivityFolded(target)
}

// Stage supplies the exact row precondition and replacement for a guarded batch write.
func (p *proposal) Stage(ctx context.Context, stage func(string, json.RawMessage, json.RawMessage) error) error {
	if p.setting.hello(ctx).UIPlacementsOwner != p.owner {
		return errLayoutChanged
	}
	return stage(settingKey(p.owner), p.undo.Previous, p.stored)
}

// Apply compares the approved revision under the same row lock as HTTP edits.
func (p *proposal) Apply(ctx context.Context) (string, error) {
	st := p.setting.store()
	if st == nil || p.setting.hello(ctx).UIPlacementsOwner != p.owner {
		return "", errLayoutChanged
	}
	_, err := st.UpdateSetting(ctx, settingKey(p.owner), func(current json.RawMessage) (json.RawMessage, error) {
		if len(current) == 0 && p.base == "initial" || slices.Equal(current, p.undo.Previous) {
			return p.stored, nil
		}
		return nil, errLayoutChanged
	})
	if err != nil {
		return "", err
	}
	// Converge the canonical fold bool from the committed result before broadcasting, so a failed canonical write
	// is reported to the caller instead of leaving the two surfaces divergent.
	if err := p.syncBackgroundActivity(ctx); err != nil {
		return "", err
	}
	p.Publish(ctx)
	return "Interface Layout saved.", nil
}

// syncBackgroundActivity mirrors the HTTP route's committed-result sync for persona_settings set/reset/restore. The
// shared scope-aware decision diffs the restored/edited row against the previous image across every scope, so a
// target-less restore that only brings back a legacy narrower override converges the canonical fold bool; an explicit
// leaf operation always wins; unrelated layout edits leave a fold value changed from the canonical settings key
// untouched.
func (p *proposal) syncBackgroundActivity(ctx context.Context) error {
	b := p.setting.backgroundActivity
	if b == nil {
		return nil
	}
	view := presentationPlacementView()
	target, sync := backgroundCommittedSync(p.undo.Previous, p.stored, view, p.backgroundOps)
	if !sync {
		return nil
	}
	return b.SetVisibility(ctx, target)
}

// Publish invalidates affected scopes only after a successful commit.
func (p *proposal) Publish(ctx context.Context) {
	notify(ctx, p.setting.publish, w.UIPlacementInvalidation{Owner: p.owner, Revision: p.next, Scopes: p.scopes})
}
