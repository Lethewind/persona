package executionpools

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Execution pools (docs/assistant/execution-pools.md): a named capability pool bundles member computers, ordered
// ExecutionSpec candidates, and an optional concurrency cap behind one stable ID.
//
// Pools are only the ones the owner saves (#18707): none is derived from model settings, model profiles or default
// slots, and pools never write model settings.
//   - Every change appends a rollback point (up to maxPoolPoints), and rollbacks are themselves undoable.

const (
	execPoolsKey       = "execution.pools"        // []storedExecutionPool
	execPoolStateKey   = "execution.pools.state"  // execPoolState
	execPoolLedgerKey  = "execution.pools.ledger" // []ledgerExecutionPool
	maxExecPools       = 64
	maxPoolPoints      = 10
	maxPoolCandidates  = 16
	maxPoolAliases     = 8
	maxPoolMachines    = 64
	maxPoolConcurrency = 1000
	poolNameLimit      = 60
	poolDescLimit      = 240
	execPoolFresh      = 5 * time.Second
)

var execPoolIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// reservedPoolIDs are the path words under /api/v1/execution/pools/: a pool called one could not be saved at its own
// address (PUT .../slots is the default slots').
var reservedPoolIDs = []string{"slots", "rollback", "resolve"}

// validPoolID: id can be a pool's id.
func validPoolID(id string) bool {
	return execPoolIDPattern.MatchString(id) && !slices.Contains(reservedPoolIDs, id)
}

var (
	errPoolRevision   = errors.New("execution pool catalog revision mismatch")
	errPoolNotFound   = errors.New("no such execution pool")
	errPoolNoRollback = errors.New("no execution pool rollback point")
)

func poolErr(err error) error {
	switch {
	case errors.Is(err, errPoolRevision):
		return i18n.Err("assistant-execution.err_pool_revision")
	case errors.Is(err, errPoolNotFound):
		return i18n.Err("assistant-execution.err_pool_not_found")
	case errors.Is(err, errPoolNoRollback):
		return i18n.Err("assistant-execution.err_pool_no_rollback")
	}
	return err
}

// storedExecutionPool is the persisted record of a saved pool.
type storedExecutionPool struct {
	proto.ExecutionPoolConfig
}

// execPoolBook caches saved pools for reads; any write updates it immediately.
type execPoolBook struct {
	mu      sync.Mutex
	gen     uint64
	fetched time.Time
	list    []storedExecutionPool
}

func (b *execPoolBook) set(list []storedExecutionPool) {
	b.mu.Lock()
	b.gen++
	b.list = slices.Clone(list)
	b.fetched = time.Now()
	b.mu.Unlock()
}

func (b *execPoolBook) invalidate() {
	b.mu.Lock()
	b.gen++
	b.fetched = time.Time{}
	b.list = nil
	b.mu.Unlock()
}

func (s *Service) poolCatalog(ctx context.Context) ([]storedExecutionPool, bool) {
	b := &s.book
	b.mu.Lock()
	if !b.fetched.IsZero() && time.Since(b.fetched) < execPoolFresh {
		list := slices.Clone(b.list)
		b.mu.Unlock()
		return list, true
	}
	gen := b.gen
	b.mu.Unlock()
	list, err := s.readPoolCatalog(ctx)
	if err != nil {
		s.logf("execution: read %s: %v", execPoolsKey, err)
		return nil, false
	}
	b.mu.Lock()
	if b.gen == gen {
		b.gen++
		b.list = slices.Clone(list)
		b.fetched = time.Now()
	} else if !b.fetched.IsZero() {
		list = slices.Clone(b.list)
	}
	b.mu.Unlock()
	return list, true
}

func (s *Service) readPoolCatalog(ctx context.Context) ([]storedExecutionPool, error) {
	st := s.h.Settings()
	if st == nil {
		return nil, nil
	}
	var list []storedExecutionPool
	if _, err := st.Setting(ctx, execPoolsKey, &list); err != nil {
		return nil, err
	}
	return list, nil
}

type execPoolPoint struct {
	Revision int64                   `json:"revision"`
	At       time.Time               `json:"at"`
	Action   string                  `json:"action"`
	Pool     proto.ExecutionPoolID   `json:"pool,omitempty"`
	IDs      []proto.ExecutionPoolID `json:"ids"`
}

type execPoolState struct {
	Revision int64           `json:"revision"`
	Points   []execPoolPoint `json:"points,omitempty"`
}

type ledgerExecutionPool struct {
	storedExecutionPool
	Point int64 `json:"point"`
}

type execPoolRecords struct {
	catalog []storedExecutionPool
	state   execPoolState
	ledger  []ledgerExecutionPool
}

func (s *Service) readPoolRecords(ctx context.Context) (execPoolRecords, error) {
	var r execPoolRecords
	st := s.h.Settings()
	if st == nil {
		return r, nil
	}
	var err error
	if r.catalog, err = s.readPoolCatalog(ctx); err != nil {
		return r, err
	}
	for key, out := range map[string]any{execPoolStateKey: &r.state, execPoolLedgerKey: &r.ledger} {
		if _, err := st.Setting(ctx, key, out); err != nil {
			return r, err
		}
	}
	return r, nil
}

func (r *execPoolRecords) point(now time.Time, action string, poolID proto.ExecutionPoolID) {
	p := execPoolPoint{Revision: r.state.Revision, At: now, Action: action, Pool: poolID, IDs: []proto.ExecutionPoolID{}}
	for _, item := range r.catalog {
		p.IDs = append(p.IDs, item.ID)
		r.ledger = append(r.ledger, ledgerExecutionPool{storedExecutionPool: item, Point: p.Revision})
	}
	r.state.Points = append(r.state.Points, p)
	if n := len(r.state.Points) - maxPoolPoints; n > 0 {
		r.state.Points = slices.Delete(r.state.Points, 0, n)
	}
	r.keepPoints()
	r.state.Revision++
}

func (r *execPoolRecords) keepPoints() {
	kept := map[int64]bool{}
	for _, p := range r.state.Points {
		kept[p.Revision] = true
	}
	r.ledger = slices.DeleteFunc(r.ledger, func(item ledgerExecutionPool) bool { return !kept[item.Point] })
}

func (r *execPoolRecords) restore(i int, now time.Time) []storedExecutionPool {
	p := r.state.Points[i]
	out := []storedExecutionPool{}
	for _, item := range r.ledger {
		if item.Point == p.Revision {
			cp := item.storedExecutionPool
			cp.Updated = now
			out = append(out, cp)
		}
	}
	r.state.Points = slices.Delete(r.state.Points, i, i+1)
	r.keepPoints()
	return out
}

func (s *Service) storePoolRecords(ctx context.Context, r execPoolRecords) error {
	if s.h.Settings() == nil {
		return errors.New("settings store is unavailable")
	}
	catalog, ledger := r.catalog, r.ledger
	if catalog == nil {
		catalog = []storedExecutionPool{}
	}
	if ledger == nil {
		ledger = []ledgerExecutionPool{}
	}
	if err := s.h.PutSettings(ctx, map[string]any{
		execPoolsKey:      catalog,
		execPoolStateKey:  r.state,
		execPoolLedgerKey: ledger,
	}); err != nil {
		return err
	}
	s.book.set(catalog)
	return nil
}

// poolCandidates returns the pool's ordered candidates, falling back to its flat candidate-0 fields.
func poolCandidates(p proto.ExecutionPoolConfig) []proto.ExecutionPoolCandidate {
	if len(p.Candidates) > 0 {
		return slices.Clone(p.Candidates)
	}
	return []proto.ExecutionPoolCandidate{{
		Spec:           p.Spec,
		Launcher:       p.Launcher,
		Speed:          p.Speed,
		PermissionMode: p.PermissionMode,
	}}
}

// normalizePoolConfig canonicalizes flat/candidate fields, trims slices, and applies safe defaults.
func normalizePoolConfig(in proto.ExecutionPoolConfig) proto.ExecutionPoolConfig {
	out := in
	out.ID = proto.ExecutionPoolID(strings.TrimSpace(out.ID.String()))
	out.Name = strings.TrimSpace(out.Name)
	out.Description = strings.TrimSpace(out.Description)
	if out.Kind == "" {
		out.Kind = proto.ExecutionPoolNode
	}
	out.Machines = cleanUniqueStrings(out.Machines)
	out.Aliases = cleanUniqueStrings(out.Aliases)
	out.Aliases = slices.DeleteFunc(out.Aliases, func(a string) bool { return a == out.ID.String() })
	if out.Kind == proto.ExecutionPoolNode && out.MemberMode == "" {
		if len(out.Machines) > 0 {
			out.MemberMode = proto.PoolMembersExplicit
		} else {
			out.MemberMode = proto.PoolMembersAutoMatching
		}
	}
	if out.Kind == proto.ExecutionPoolAPI {
		out.MemberMode = ""
	}

	out.Spec = out.Spec.Trimmed()
	out.Launcher = strings.TrimSpace(out.Launcher)
	out.Speed = strings.TrimSpace(out.Speed)
	out.PermissionMode = strings.TrimSpace(out.PermissionMode)

	var cands []proto.ExecutionPoolCandidate
	if len(out.Candidates) > 0 {
		for _, c := range out.Candidates {
			cands = append(cands, proto.ExecutionPoolCandidate{
				Spec:           c.Spec.Trimmed(),
				Launcher:       strings.TrimSpace(c.Launcher),
				Speed:          strings.TrimSpace(c.Speed),
				PermissionMode: strings.TrimSpace(c.PermissionMode),
			})
		}
	} else {
		cands = []proto.ExecutionPoolCandidate{{
			Spec:           out.Spec,
			Launcher:       out.Launcher,
			Speed:          out.Speed,
			PermissionMode: out.PermissionMode,
		}}
	}
	// Mirror candidate 0 onto flat fields; omit Candidates slice for single-candidate pools.
	out.Spec = cands[0].Spec
	out.Launcher = cands[0].Launcher
	out.Speed = cands[0].Speed
	out.PermissionMode = cands[0].PermissionMode
	if len(cands) > 1 {
		out.Candidates = cands
	} else {
		out.Candidates = nil
	}
	return out
}

func cleanUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// launcherAgrees: spec names no runtime and no channel other than launcher aliasSpec's own.
func launcherAgrees(aliasSpec, spec proto.ExecutionSpec) bool {
	return (spec.Runtime == "" || spec.Runtime == aliasSpec.Runtime) && (spec.Channel == "" || spec.Channel == aliasSpec.Channel)
}

func poolHasAnyTarget(c proto.ExecutionPoolCandidate) bool {
	return c.Launcher != "" || c.Spec.Runtime != "" || c.Spec.Channel != "" || c.Spec.Model != ""
}

func checkExecutionPool(in proto.ExecutionPoolConfig, existing []storedExecutionPool, decl execDecl) (proto.ExecutionPoolConfig, error) {
	p := normalizePoolConfig(in)
	idStr := p.ID.String()
	bad := func(field string) error {
		return i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": cmp.Or(idStr, "(empty)"), "field": field})
	}
	if !validPoolID(idStr) {
		return p, i18n.Err("assistant-execution.err_pool_id", i18n.Args{"id": idStr})
	}
	if len([]rune(p.Name)) > poolNameLimit {
		return p, bad("name")
	}
	if len([]rune(p.Description)) > poolDescLimit {
		return p, bad("description")
	}
	if !p.Kind.Valid() {
		return p, bad("kind")
	}
	if p.Kind == proto.ExecutionPoolNode {
		if !p.MemberMode.Valid() {
			return p, bad("member_mode")
		}
		if len(p.Machines) > maxPoolMachines {
			return p, bad("machines")
		}
		if p.MemberMode == proto.PoolMembersExplicit && len(p.Machines) == 0 {
			return p, bad("machines")
		}
	}
	if p.MaxConcurrentTasks < 0 || p.MaxConcurrentTasks > maxPoolConcurrency {
		return p, bad("max_concurrent_tasks")
	}
	if len(p.Aliases) > maxPoolAliases {
		return p, bad("aliases")
	}
	for _, a := range p.Aliases {
		if !execPoolIDPattern.MatchString(a) {
			return p, bad("aliases")
		}
	}
	cands := poolCandidates(p)
	if len(cands) == 0 || len(cands) > maxPoolCandidates {
		return p, bad("candidates")
	}
	for i, c := range cands {
		if !poolHasAnyTarget(c) {
			return p, bad("candidates")
		}
		if c.Spec.Model != "" && !proto.ValidModelID(c.Spec.Model) {
			return p, bad("model")
		}
		if c.Speed != "" && !slices.Contains(proto.Speeds, c.Speed) {
			return p, bad("speed")
		}
		// As every other start path holds it: a mode no start takes is refused here, not by a node's CLI later.
		if c.PermissionMode != "" && !slices.Contains(proto.PermissionModes, c.PermissionMode) {
			return p, bad("permission_mode")
		}
		// A candidate starts under the launcher it names (resolvePoolCandidateVerdict), so one that also names a
		// runtime or a channel that is not its launcher's says two things: the pool would start one while it shows
		// and checks the other.
		aliasSpec, hasAlias := decl.Alias(c.Launcher)
		if hasAlias && !launcherAgrees(aliasSpec, c.Spec) {
			return p, bad("launcher")
		}
		if p.Kind == proto.ExecutionPoolNode {
			if c.Launcher != "" && hasAlias {
				if cands[i].Spec.Runtime == "" {
					cands[i].Spec.Runtime = aliasSpec.Runtime
				}
				if cands[i].Spec.Channel == "" {
					cands[i].Spec.Channel = aliasSpec.Channel
				}
			}
			// Native local-login channel ("native:<runtime>"): valid even before any computer reports the login online.
			// Keep Launcher empty when the caller did not pin one so resolution binds to each computer's actual native
			// launcher alias rather than hardcoding nativeRT.
			if nativeRT, isNative := proto.NativeChannelRuntime(cands[i].Spec.Channel); isNative {
				if cands[i].Spec.Runtime == "" {
					cands[i].Spec.Runtime = nativeRT
				} else if cands[i].Spec.Runtime != nativeRT {
					return p, bad("channel")
				}
				if !decl.HasRuntime(nativeRT) {
					return p, i18n.Err("assistant-execution.reason_runtime_unknown", i18n.Args{"runtime": nativeRT})
				}
				_, reported, defaultListed, _, _, _ := decl.CheckChannelModel(cands[i].Spec.Channel, "default")
				if cands[i].Spec.Model == "default" && (!reported || !defaultListed) {
					cands[i].Spec.Model = ""
				}
				if reported {
					v := decl.Resolve(cands[i].Spec, "")
					if v.Blocked() {
						return p, v.Err()
					}
					cands[i].Spec.Model = v.Spec().Model
					cands[i].Spec.Effort = v.Spec().Effort
				}
				continue
			}
			// Fully specified (runtime, channel) without launcher: validate and project onto a concrete launcher alias.
			if c.Launcher == "" && c.Spec.Runtime != "" && c.Spec.Channel != "" {
				if cands[i].Spec.Model == "default" {
					if _, chKnown, defaultListed, _, _, _ := decl.CheckChannelModel(cands[i].Spec.Channel, "default"); chKnown && !defaultListed {
						cands[i].Spec.Model = ""
					}
				}
				v := decl.Resolve(cands[i].Spec, "")
				if v.Blocked() {
					return p, v.Err()
				}
				cands[i].Launcher = v.Launcher()
				cands[i].Spec.Runtime = v.Spec().Runtime
				cands[i].Spec.Channel = v.Spec().Channel
				cands[i].Spec.Model = v.Spec().Model
				cands[i].Spec.Effort = v.Spec().Effort
			} else if c.Launcher == "" && (c.Spec.Runtime != "" || c.Spec.Channel != "" || c.Spec.Model != "") {
				// Runtime-optional or channel-optional candidate: keep unspecified dimensions empty for late
				// per-machine resolution, while validating any explicitly declared runtime/channel/model now.
				if c.Spec.Runtime != "" && !decl.HasRuntime(c.Spec.Runtime) {
					return p, i18n.Err("assistant-execution.reason_runtime_unknown", i18n.Args{"runtime": c.Spec.Runtime})
				}
				if c.Spec.Channel != "" {
					if _, isShell := proto.ShellChannelLauncher(c.Spec.Channel); !isShell {
						if cands[i].Spec.Model == "default" {
							_, chKnown, defaultListed, _, _, _ := decl.CheckChannelModel(cands[i].Spec.Channel, "default")
							if !chKnown {
								return p, i18n.Err("assistant-execution.reason_channel_unknown", i18n.Args{"channel": c.Spec.Channel})
							}
							if !defaultListed {
								cands[i].Spec.Model = ""
							}
						}
						displayName, chKnown, listed, modelOK, canonical, suffixEffort := decl.CheckChannelModel(c.Spec.Channel, cands[i].Spec.Model)
						if !chKnown {
							return p, i18n.Err("assistant-execution.reason_channel_unknown", i18n.Args{"channel": c.Spec.Channel})
						}
						if cands[i].Spec.Model != "" {
							if listed {
								cands[i].Spec.Model = canonical
								if cands[i].Spec.Effort == "" {
									cands[i].Spec.Effort = suffixEffort
								}
							} else if !modelOK {
								return p, i18n.Err("assistant-execution.reason_model_not_offered", i18n.Args{
									"channel": cmp.Or(displayName, c.Spec.Channel),
									"model":   cands[i].Spec.Model,
								})
							}
						}
					}
				}
			} else if c.Launcher != "" && hasAlias && cands[i].Spec.Runtime != "" && cands[i].Spec.Channel != "" {
				// Pinned launcher alias: validate channel/model and normalize default/effort while keeping c.Launcher.
				if _, isShell := proto.ShellChannelLauncher(cands[i].Spec.Channel); !isShell {
					if cands[i].Spec.Model == "default" {
						if _, chKnown, defaultListed, _, _, _ := decl.CheckChannelModel(cands[i].Spec.Channel, "default"); chKnown && !defaultListed {
							cands[i].Spec.Model = ""
						}
					}
					v := decl.Resolve(cands[i].Spec, "")
					if v.Blocked() {
						return p, v.Err()
					}
					cands[i].Spec.Runtime = v.Spec().Runtime
					cands[i].Spec.Channel = v.Spec().Channel
					cands[i].Spec.Model = v.Spec().Model
					cands[i].Spec.Effort = v.Spec().Effort
				}
			}
		}
	}
	p.Spec = cands[0].Spec
	p.Launcher = cands[0].Launcher
	p.Speed = cands[0].Speed
	p.PermissionMode = cands[0].PermissionMode
	if len(cands) > 1 {
		p.Candidates = cands
	} else {
		p.Candidates = nil
	}

	// Ensure no alias or ID collision with other saved pools.
	for _, other := range existing {
		if other.ID == p.ID {
			continue
		}
		otherID := other.ID.String()
		if slices.Contains(p.Aliases, otherID) {
			return p, i18n.Err("assistant-execution.err_pool_alias_taken", i18n.Args{"alias": otherID, "pool": otherID})
		}
		if slices.Contains(other.Aliases, idStr) {
			return p, i18n.Err("assistant-execution.err_pool_alias_taken", i18n.Args{"alias": idStr, "pool": otherID})
		}
		for _, a := range p.Aliases {
			if slices.Contains(other.Aliases, a) {
				return p, i18n.Err("assistant-execution.err_pool_alias_taken", i18n.Args{"alias": a, "pool": otherID})
			}
		}
	}
	return p, nil
}

// effectivePool is a saved pool's configuration as reads see it.
type effectivePool struct {
	config proto.ExecutionPoolConfig
}

// effectiveExecutionPools are the saved pools, by id. Pools are only ever the ones the owner saved: none is derived
// from model settings or profiles (#18707).
func (s *Service) effectiveExecutionPools(ctx context.Context) []effectivePool {
	stored, _ := s.poolCatalog(ctx)
	return effectivePoolsFromStored(stored)
}

func effectivePoolsFromStored(stored []storedExecutionPool) []effectivePool {
	out := make([]effectivePool, 0, len(stored))
	for _, item := range stored {
		cfg := normalizePoolConfig(item.ExecutionPoolConfig)
		if cfg.Source == "" {
			cfg.Source = proto.PoolSourceExplicit
		}
		out = append(out, effectivePool{config: cfg})
	}
	slices.SortFunc(out, func(a, b effectivePool) int {
		return cmp.Compare(a.config.ID, b.config.ID)
	})
	return out
}

// lookupEffectivePool finds an effective pool by exact ID first, then by alias.
func (s *Service) lookupEffectivePool(ctx context.Context, idOrAlias string) (effectivePool, bool) {
	needle := strings.TrimSpace(idOrAlias)
	if needle == "" {
		return effectivePool{}, false
	}
	return findEffectivePool(s.effectiveExecutionPools(ctx), needle)
}

// findEffectivePool is lookupEffectivePool over pools: the one whose id is needle, else the one that keeps it as an alias.
func findEffectivePool(pools []effectivePool, needle string) (effectivePool, bool) {
	for _, p := range pools {
		if p.config.ID.String() == needle {
			return p, true
		}
	}
	for _, p := range pools {
		if slices.Contains(p.config.Aliases, needle) {
			return p, true
		}
	}
	return effectivePool{}, false
}

// saveExecutionPool creates, updates, or materializes a pool atomically with optimistic revision check.
func (s *Service) saveExecutionPool(ctx context.Context, in proto.ExecutionPoolConfig, revision *int64) (proto.ExecutionPoolConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, err := s.readPoolRecords(ctx)
	if err != nil {
		return proto.ExecutionPoolConfig{}, err
	}
	if revision != nil && *revision != r.state.Revision {
		return proto.ExecutionPoolConfig{}, errPoolRevision
	}
	decl := s.h.ExecDecl(ctx)
	checked, err := checkExecutionPool(in, r.catalog, decl)
	if err != nil {
		return proto.ExecutionPoolConfig{}, err
	}

	now := time.Now().UTC()
	idx := slices.IndexFunc(r.catalog, func(item storedExecutionPool) bool { return item.ID == checked.ID })
	if idx < 0 && len(r.catalog) >= maxExecPools {
		return proto.ExecutionPoolConfig{}, i18n.Err("assistant-execution.err_pool_field", i18n.Args{"pool": checked.ID.String(), "field": "pools"})
	}

	// Provenance is server-owned: only a pool an older hub saved from a generated one keeps it.
	checked.LegacyRef = ""
	if idx >= 0 {
		checked.LegacyRef = r.catalog[idx].LegacyRef
	}
	checked.Source = proto.PoolSourceExplicit
	checked.Updated = now

	r.point(now, "save", checked.ID)
	stored := storedExecutionPool{ExecutionPoolConfig: checked}
	if idx >= 0 {
		r.catalog[idx] = stored
	} else {
		r.catalog = append(r.catalog, stored)
	}
	if err := s.storePoolRecords(ctx, r); err != nil {
		return proto.ExecutionPoolConfig{}, err
	}
	return checked, nil
}

// deleteExecutionPool removes a saved pool.
func (s *Service) deleteExecutionPool(ctx context.Context, id string, revision *int64) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()

	r, err := s.readPoolRecords(ctx)
	if err != nil {
		return err
	}
	if revision != nil && *revision != r.state.Revision {
		return errPoolRevision
	}
	poolID := proto.ExecutionPoolID(id)
	idx := slices.IndexFunc(r.catalog, func(item storedExecutionPool) bool { return item.ID == poolID })
	if idx < 0 {
		return errPoolNotFound
	}
	now := time.Now().UTC()
	r.point(now, "delete", poolID)
	r.catalog = slices.Delete(r.catalog, idx, idx+1)
	return s.storePoolRecords(ctx, r)
}

// rollbackExecutionPools restores a previous rollback point (newest when revision is nil).
func (s *Service) rollbackExecutionPools(ctx context.Context, revision *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, err := s.readPoolRecords(ctx)
	if err != nil {
		return err
	}
	if len(r.state.Points) == 0 {
		return errPoolNoRollback
	}
	idx := len(r.state.Points) - 1
	if revision != nil {
		idx = slices.IndexFunc(r.state.Points, func(p execPoolPoint) bool { return p.Revision == *revision })
		if idx < 0 {
			return errPoolNoRollback
		}
	}
	now := time.Now().UTC()
	restored := r.restore(idx, now)
	r.point(now, "rollback", "")
	r.catalog = restored
	return s.storePoolRecords(ctx, r)
}

func (s *Service) executionPoolCatalogView(ctx context.Context) (proto.ExecutionPoolCatalogView, error) {
	// Read revision state and pool catalog together under s.mu so a response never mixes them across saves.
	s.mu.Lock()
	var state execPoolState
	if st := s.h.Settings(); st != nil {
		if _, err := st.Setting(ctx, execPoolStateKey, &state); err != nil {
			s.mu.Unlock()
			return proto.ExecutionPoolCatalogView{}, err
		}
	}
	stored, err := s.readPoolCatalog(ctx)
	if err != nil {
		s.mu.Unlock()
		return proto.ExecutionPoolCatalogView{}, err
	}
	s.book.set(stored)
	s.mu.Unlock()
	decl := s.h.ExecDecl(ctx)
	effective := effectivePoolsFromStored(stored)
	pools := make([]proto.ExecutionPoolView, 0, len(effective))
	for _, ep := range effective {
		pools = append(pools, s.buildExecutionPoolView(ctx, ep, decl))
	}
	rollbacks := make([]proto.ExecutionPoolRevision, 0, len(state.Points))
	for i := len(state.Points) - 1; i >= 0; i-- {
		p := state.Points[i]
		ids := slices.Clone(p.IDs)
		if ids == nil {
			ids = []proto.ExecutionPoolID{}
		}
		rollbacks = append(rollbacks, proto.ExecutionPoolRevision{
			Revision: p.Revision,
			At:       p.At,
			Action:   p.Action,
			Pool:     p.Pool,
			IDs:      ids,
		})
	}
	return proto.ExecutionPoolCatalogView{
		Revision:  state.Revision,
		Pools:     pools,
		Rollbacks: rollbacks,
	}, nil
}

func (s *Service) buildExecutionPoolView(ctx context.Context, ep effectivePool, decl execDecl) proto.ExecutionPoolView {
	ready := []string{}
	if ep.config.Kind == proto.ExecutionPoolNode {
		cands := poolCandidates(ep.config)
		for _, mID := range s.poolCandidateMachines(ctx, ep.config, decl, nil) {
			if !decl.MachineOnline(mID) {
				continue
			}
			for _, c := range cands {
				v := resolvePoolCandidateVerdict(decl, c, mID, proto.ExecutionSpec{})
				if !v.blocked() {
					ready = append(ready, mID)
					break
				}
			}
		}
	}
	active := s.countPoolActiveTasks(ctx, ep.config)
	if ep.config.Kind == proto.ExecutionPoolNode {
		if claims, err := s.poolGroupClaims(ctx, poolAdmissionGroupName(ep.config.ID)); err == nil {
			active += claims
		}
	}
	avail := -1
	if ep.config.MaxConcurrentTasks > 0 {
		avail = max(0, ep.config.MaxConcurrentTasks-active)
	}
	return proto.ExecutionPoolView{
		ExecutionPoolConfig: ep.config,
		ReadyMachines:       ready,
		ActiveTasks:         active,
		AvailableSlots:      avail,
	}
}
