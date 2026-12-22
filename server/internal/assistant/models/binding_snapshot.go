package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BindingSnapshot describes the effective choice and the records the evaluator actually read,
// including independent model and permission parents. A snapshot carries no lock or credentials.
type BindingSnapshot struct {
	purpose             string
	effective, override assistantwire.ModelBinding
	revision            int64
	revisions           map[string]int64
	digest              string
}

func (b BindingSnapshot) Effective() assistantwire.ModelBinding { return b.effective }
func (b BindingSnapshot) Revision() int64                       { return b.revision }
func (b BindingSnapshot) Revisions() map[string]int64           { return maps.Clone(b.revisions) }

// Each validation gets its own memo. An earlier preview may have populated the caller's memo
// or installed a prospective launcher list.
type freshManagedReadKey struct{}

func (c *Component) freshModelRead(ctx context.Context) context.Context {
	ctx = c.host.WithoutRequestDeviceMemo(ctx)
	ctx = context.WithValue(ctx, ManagedSnapshotKey{}, nil)
	ctx = context.WithValue(ctx, freshManagedReadKey{}, true)
	return WithSettingsMemo(context.WithValue(ctx, SettingsMemoKey{}, nil))
}

// ReadBinding resolves one purpose without building the settings catalog or opening provider keys.
func (c *Component) ReadBinding(ctx context.Context, id string) (BindingSnapshot, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	e, err := c.bindingEvaluator(ctx)
	if err != nil {
		return BindingSnapshot{}, err
	}
	return e.readBinding(id)
}

func (c *Component) bindingEvaluator(ctx context.Context) (modelEvaluator, error) {
	ctx = c.freshModelRead(ctx)
	stored, ok := c.StoredLaunchersKnown(ctx)
	if !ok {
		return modelEvaluator{}, errManagedLaunchersRead
	}
	return c.modelEvaluator(WithManagedSnapshot(ctx, stored)), nil
}

func (e modelEvaluator) readBinding(id string) (BindingSnapshot, error) {
	p, err := e.definition(id)
	if err != nil {
		return BindingSnapshot{}, err
	}
	if p.Kind == "api" {
		e.ctx = e.c.withInheritanceSnapshot(e.ctx)
	}
	b, _, err := e.bindingSnapshot(p)
	return b, err
}

// CheckBinding rechecks the choice immediately before handing it to the conversation owner.
func (c *Component) CheckBinding(ctx context.Context, approved BindingSnapshot) error {
	current, err := c.ReadBinding(ctx, approved.purpose)
	if err != nil {
		return err
	}
	if current.digest != approved.digest {
		return ErrModelConflict
	}
	return nil
}

// DefaultLauncherEdit binds both ends of a launcher change across a potentially slow machine probe.
type DefaultLauncherEdit struct {
	before  BindingSnapshot
	next    assistantwire.ModelBinding
	machine string
	target  inheritanceRevisionBinding
}

func (edit DefaultLauncherEdit) Before() BindingSnapshot { return edit.before }

func (c *Component) PrepareDefaultLauncher(ctx context.Context, machine, name string) (DefaultLauncherEdit, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	e, err := c.bindingEvaluator(ctx)
	if err != nil {
		return DefaultLauncherEdit{}, err
	}
	before, err := e.readBinding("assistant")
	if err != nil {
		return DefaultLauncherEdit{}, err
	}
	next := MergeModel(before.override, assistantwire.ModelBinding{Provider: LauncherProvider(name)})
	return DefaultLauncherEdit{before: before, next: next, machine: machine, target: c.inheritanceRevisionBinding(e.ctx, machine, next)}, nil
}

func (c *Component) ChangeDefaultLauncher(ctx context.Context, edit DefaultLauncherEdit) error {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	e, err := c.bindingEvaluator(ctx)
	if err != nil {
		return err
	}
	current, err := e.readBinding("assistant")
	if err != nil {
		return err
	}
	if current.digest != edit.before.digest || c.inheritanceRevisionBinding(e.ctx, edit.machine, edit.next) != edit.target {
		return ErrModelConflict
	}
	return c.SaveModelRecord(ctx, "assistant", current.revision, edit.next)
}

func (e modelEvaluator) bindingSnapshot(p ModelPurpose) (BindingSnapshot, modelEvaluation, error) {
	revisions := make(map[string]int64)
	e.readRecord = func(id string) (ModelRecord, error) {
		r, err := e.c.ModelRecord(e.ctx, id)
		revisions[id] = r.Revision
		return r, err
	}
	result, err := e.evaluate(p, nil, nil)
	if err != nil {
		return BindingSnapshot{}, result, err
	}
	b := BindingSnapshot{purpose: p.ID, effective: result.effective, override: result.record.Binding, revision: result.record.Revision, revisions: revisions}
	// The execution fingerprint deliberately omits permission mode and config directory.
	// Keep the complete binding and the inherited permission default in the approval.
	defaultMode := ""
	if p.Kind == "launcher" {
		defaultMode = e.c.host.Settings(e.ctx).defaultPermissionMode
	}
	b.digest = bindingDigest(p.ID, p.MachineID, revisions, result.record.Binding, b.effective, defaultMode, e.c.inheritanceRevisionBinding(e.ctx, p.MachineID, b.effective))
	return b, result, nil
}

// Only model choices, revision numbers and provider fingerprints enter this private comparison.
func bindingDigest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// profileBindingDigest covers the records touched by a profile, their inheritance paths,
// and the providers the switch would use. The caller also checks the catalog revision.
func (e modelEvaluator) profileBindingDigest(purposes map[string]assistantwire.ModelBinding, launchers map[string]LauncherModels) (string, error) {
	bindings := make(map[string]string, len(purposes))
	providers := make(map[string]string)
	next := e.prospective(purposes, profileLauncherSnapshot(e.c.StoredLaunchers(e.ctx), launchers))
	for id := range purposes {
		p, err := e.definition(id)
		if err != nil {
			return "", err
		}
		basis, _, err := e.bindingSnapshot(p)
		if err != nil {
			return "", err
		}
		target, err := next.resolve(id, nil)
		if err != nil {
			return "", err
		}
		bindings[id] = bindingDigest(basis.digest, target, e.c.inheritanceRevisionBinding(next.ctx, p.MachineID, target))
	}
	for name := range launchers {
		provider := LauncherProvider(name)
		providers[provider] = e.c.ModelBindingFingerprint(e.ctx, assistantwire.ModelBinding{Provider: provider})
	}
	return bindingDigest(bindings, providers), nil
}
