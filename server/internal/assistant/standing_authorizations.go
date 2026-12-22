package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/agentcomm"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const standingAuthorizationsKey = "assistant.standing_authorizations"

var (
	errStandingConflict     = errors.New("standing authorizations changed; read the current revision and try again")
	errStandingRequiresCard = errors.New("standing authorizations changed; owner confirmation is required")
	errLaunchClaimMismatch  = errors.New("planned launch target changed before dispatch")
)

// StandingAuthorization is a user-approved computer/directory grant or explicit message scope.
// Conditions are retained verbatim; only independently verified conditions permit automatic answers.
type StandingAuthorization struct {
	ID         string                    `json:"id"`
	MachineID  string                    `json:"machine_id"`
	Directory  string                    `json:"directory"`
	Actions    []string                  `json:"actions"`
	Conditions []string                  `json:"conditions"`
	Quote      string                    `json:"quote"`
	Source     string                    `json:"source"`
	GrantedAt  time.Time                 `json:"granted_at"`
	Reversible bool                      `json:"reversible"`
	Messages   *MessageAuthorization     `json:"messages,omitempty"`
	Identity   *proto.RepositoryIdentity `json:"identity,omitempty"`
}

// StandingAuthorizations keeps the revision and server-owned revoked scopes even after all grants are revoked.
type StandingAuthorizations struct {
	Revision       int64                     `json:"revision"`
	Authorizations []StandingAuthorization   `json:"authorizations"`
	RevokedScopes  []cardpolicy.RevokedScope `json:"revoked_scopes,omitempty"`
}

type standingCASStore interface {
	CompareSetting(context.Context, string, int64, any) (bool, error)
}

func (s *Service) standingAuthorizations(ctx context.Context) (StandingAuthorizations, error) {
	list := StandingAuthorizations{Authorizations: []StandingAuthorization{}}
	st := s.store()
	if st == nil {
		return list, nil
	}
	if _, err := st.Setting(ctx, standingAuthorizationsKey, &list); err != nil {
		return list, err
	}
	if list.Authorizations == nil {
		list.Authorizations = []StandingAuthorization{}
	}
	// Interpret the intermediate shape safely in this build while matching the normalized value used by CAS
	// comparisons. The migration rewrites durable JSON so older builds reject the grant instead of widening it.
	normalizeDelegationTargets(&list)
	return list, nil
}

func (s *Service) standingForDirectory(ctx context.Context, machine, cwd string) ([]StandingAuthorization, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	return s.standingForDirectoryFromList(ctx, list, machine, cwd)
}

func (s *Service) standingForDirectoryFromList(ctx context.Context, list StandingAuthorizations, machine, cwd string) ([]StandingAuthorization, error) {
	out := []StandingAuthorization{}
	if !path.IsAbs(cwd) || strings.Contains(cwd, "\\") {
		return out, nil
	}
	if !strings.Contains(cwd, "/../") && !strings.HasSuffix(cwd, "/..") {
		cwd = path.Clean(cwd)
	}
	for _, grant := range list.Authorizations {
		if grant.Messages != nil || grant.MachineID != machine {
			continue
		}
		if matches, err := s.standingScopeMatches(ctx, machine, grant.Directory, cwd); err != nil {
			return nil, err
		} else if matches {
			out = append(out, grant)
		}
	}
	return out, nil
}

func validStandingDirectory(dir string) bool { return cardpolicy.ValidStandingDirectory(dir) }

func checkStandingGrant(grant StandingAuthorization) error {
	if grant.Messages != nil {
		if err := checkMessageAuthorization(grant); err != nil {
			return err
		}
	}
	return cardpolicy.CheckStandingGrantFields(grant.Messages != nil, grant.MachineID, grant.Directory, grant.Actions, grant.Conditions, grant.Quote, grant.Source)
}

// prepareStandingChange never changes an existing grant in place. A changed scope gets a new identity and approval.
func normalizeDelegationTargets(list *StandingAuthorizations) {
	for i := range list.Authorizations {
		m := list.Authorizations[i].Messages
		if m != nil && m.Delegation != nil && m.Target == "" {
			messages := *m
			messages.Target = agentCommunicationLegacyTarget
			list.Authorizations[i].Messages = &messages
		}
	}
}

func grantEqualModuloIdentity(a, b StandingAuthorization) bool {
	a.Identity, b.Identity = nil, nil
	return reflect.DeepEqual(a, b)
}

func prepareStandingChange(before StandingAuthorizations, in StandingAuthorizations, now time.Time) (StandingAuthorizations, error) {
	out, _, err := prepareStandingChangeWith(before, in, now, false, nil, nil)
	return out, err
}

func prepareStandingChangeWith(before, in StandingAuthorizations, now time.Time, clearRevoked bool, removeRevoked []cardpolicy.RevokedScopeSelector, read func(machine, dir string) (proto.RepositoryIdentity, bool)) (StandingAuthorizations, []cardpolicy.RevokedScope, error) {
	if in.Revision != before.Revision {
		return StandingAuthorizations{}, nil, errStandingConflict
	}
	normalizeDelegationTargets(&before)
	if len(in.Authorizations) > 64 {
		return StandingAuthorizations{}, nil, errors.New("at most 64 standing authorizations are allowed")
	}
	baseRevoked, removedSelected := cardpolicy.PrepareStandingRevokedBase(before.RevokedScopes, clearRevoked, removeRevoked)
	out := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: []StandingAuthorization{}, RevokedScopes: slices.Clone(baseRevoked)}
	seen := map[string]bool{}
	normalizeDelegationTargets(&in)
	var added, removed []StandingAuthorization
	for _, grant := range in.Authorizations {
		if err := checkStandingGrant(grant); err != nil {
			return StandingAuthorizations{}, nil, err
		}
		if grant.Conditions == nil {
			grant.Conditions = []string{}
		}
		if grant.ID == "" {
			if grant.Messages != nil && grant.Messages.Delegation != nil {
				if err := agentcomm.ValidDeadline(grant.Messages.Delegation.ExpiresAt, now); err != nil {
					return StandingAuthorizations{}, nil, err
				}
			}
			grant.ID, grant.GrantedAt, grant.Identity = "sa_"+randomHex(12), now.UTC(), nil
			if grant.Messages == nil {
				grant.Identity = cardpolicy.CaptureVerifiedIdentity(read, grant.MachineID, grant.Directory)
			}
			added = append(added, grant)
		} else if i := slices.IndexFunc(before.Authorizations, func(old StandingAuthorization) bool { return old.ID == grant.ID }); i < 0 || !grantEqualModuloIdentity(before.Authorizations[i], grant) {
			return StandingAuthorizations{}, nil, errors.New("existing grant IDs cannot be edited; remove the old grant and add a new one without an ID")
		} else {
			grant.Identity = before.Authorizations[i].Identity
		}
		if seen[grant.ID] {
			return StandingAuthorizations{}, nil, errors.New("duplicate authorization ID")
		}
		seen[grant.ID] = true
		out.Authorizations = append(out.Authorizations, grant)
	}
	for _, old := range before.Authorizations {
		if !seen[old.ID] {
			removed = append(removed, old)
		}
	}
	next, err := cardpolicy.ApplyStandingRevocations(baseRevoked, standingRevokedInputs(removed), standingRevokedInputs(added), standingRevokedInputs(out.Authorizations), read)
	if err != nil {
		return StandingAuthorizations{}, nil, err
	}
	out.RevokedScopes = next
	return out, removedSelected, nil
}

func (s *Service) saveStandingAuthorizations(ctx context.Context, expected int64, after StandingAuthorizations) error {
	st, ok := s.store().(standingCASStore)
	if !ok {
		return errors.New("standing authorizations need a persistent revision-aware database")
	}
	if updated, err := st.CompareSetting(ctx, standingAuthorizationsKey, expected, after); err != nil {
		return err
	} else if !updated {
		return errStandingConflict
	}
	return nil
}

func (s *Service) getStandingAuthorizations(ctx context.Context) (string, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(list)
	return string(raw), err
}

func standingAuthorizationCard(l i18n.Lang, removed, added []StandingAuthorization, names map[string]string) settings.CardDiffGroup {
	group := settings.CardDiffGroup{
		Title: i18n.T(l, "assistant-settings_tool.title_standing_authorizations"),
		Note:  i18n.T(l, "assistant-standing_authorizations.impact"),
	}
	show := func(grant StandingAuthorization) string {
		if grant.Messages != nil {
			return messageScopeText(l, *grant.Messages) + "\n" + grant.Quote
		}
		return i18n.T(l, "assistant-standing_authorizations.folder_grant", i18n.Args{
			"computer": names[grant.MachineID], "folder": grant.Directory,
			"actions": strings.Join(grant.Actions, ", "), "conditions": strings.Join(grant.Conditions, ", "),
			"quote": grant.Quote,
		})
	}
	for _, grant := range removed {
		group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: show(grant)})
	}
	for _, grant := range added {
		group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "added"), Before: show(grant)})
	}
	if len(group.Fields) == 0 {
		group.Note += "\n" + i18n.T(l, "assistant-standing_authorizations.reordered")
	}
	return group
}

func standingGrantDiff(before, after []StandingAuthorization) ([]StandingAuthorization, []StandingAuthorization, []string) {
	return cardpolicy.StandingGrantDiff(before, after, func(g StandingAuthorization) string { return g.ID }, func(g StandingAuthorization) string { return g.MachineID })
}

func (s *Service) setStandingAuthorizations(ctx context.Context, value json.RawMessage) (*ownChange, error) {
	var wire struct {
		Revision            *int64                            `json:"revision"`
		Authorizations      *[]StandingAuthorization          `json:"authorizations"`
		ClearRevokedScopes  bool                              `json:"clear_revoked_scopes,omitempty"`
		RemoveRevokedScopes []cardpolicy.RevokedScopeSelector `json:"remove_revoked_scopes,omitempty"`
	}
	if err := json.Unmarshal(value, &wire); err != nil {
		return nil, err
	}
	if wire.Revision == nil || wire.Authorizations == nil {
		return nil, errors.New("value must contain revision and authorizations")
	}
	before, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := s.store().(standingCASStore); !ok {
		return nil, errors.New("standing authorizations need a persistent revision-aware database")
	}
	after, removedSelected, err := prepareStandingChangeWith(before, StandingAuthorizations{Revision: *wire.Revision, Authorizations: *wire.Authorizations}, time.Now(), wire.ClearRevokedScopes, wire.RemoveRevokedScopes, newStandingIdentityReader(ctx, s))
	if err != nil {
		return nil, err
	}
	clearedRevoked := wire.ClearRevokedScopes && len(before.RevokedScopes) > 0
	if reflect.DeepEqual(before.Authorizations, after.Authorizations) && !clearedRevoked && len(removedSelected) == 0 {
		return &ownChange{summary: "Standing authorizations are unchanged."}, nil
	}
	oldJSON, _ := json.MarshalIndent(before, "", "  ")
	newJSON, _ := json.MarshalIndent(after, "", "  ")
	removed, added, machines := standingGrantDiff(before.Authorizations, after.Authorizations)
	names := s.machineApprovalNames(ctx, machines)
	cardGroup := func(l i18n.Lang) settings.CardDiffGroup {
		g := standingAuthorizationCard(l, removed, added, names)
		for _, desc := range cardpolicy.RevokedHistoryRemovalDescriptions(clearedRevoked, len(before.RevokedScopes), removedSelected) {
			g.Fields = append(g.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: desc})
		}
		return g
	}
	return &ownChange{
		applyChecksProposal: true,
		decisionClass:       standingChangeDecisionClass(before.Authorizations, after.Authorizations),
		preview:             &settingChangePreview{before: settings.RedactJSONForPreview(oldJSON), after: settings.RedactJSONForPreview(newJSON)},
		proposalDigest:      settingProposalDigest(standingAuthorizationsKey, "set", string(oldJSON), string(newJSON)),
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{cardGroup(l)})
		},
		cardText: func(l i18n.Lang) string {
			group := cardGroup(l)
			var msgScopes, fields [][2]string
			for _, grant := range added {
				if grant.Messages != nil {
					msgScopes = append(msgScopes, [2]string{messageScopeText(l, *grant.Messages), grant.Quote})
				}
			}
			for _, f := range group.Fields {
				fields = append(fields, [2]string{f.Label, f.Before})
			}
			return cardpolicy.StandingFormatCardLines(group.Title, group.Note, settings.DiffLabel(l, "added"), msgScopes, fields)
		}, apply: func(ctx context.Context) (string, error) {
			return s.applyStandingAuthorizationsChange(ctx, before, after, removed, added, wire.ClearRevokedScopes, wire.RemoveRevokedScopes)
		}}, nil
}

func (s *Service) applyStandingAuthorizationsChange(ctx context.Context, before, after StandingAuthorizations, removed, added []StandingAuthorization, clearRevoked bool, removeRevoked []cardpolicy.RevokedScopeSelector) (string, error) {
	applyRead := newStandingIdentityReader(ctx, s)
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	save, removedInputs := after, standingRevokedInputs(removed)
	save.Authorizations = slices.Clone(after.Authorizations)
	for i := range save.Authorizations {
		if g := &save.Authorizations[i]; g.Messages == nil && g.Identity == nil {
			g.Identity = cardpolicy.CarryForwardGrantIdentity(g.MachineID, g.Directory, removedInputs, applyRead)
		}
	}
	nextRevoked, err := cardpolicy.VerifyAndApplyStandingApproval(
		before.RevokedScopes, removedInputs, standingRevokedInputs(added),
		standingRevokedInputs(save.Authorizations), clearRevoked, removeRevoked, applyRead, approvalops.ErrStale,
	)
	if err != nil {
		return "", err
	}
	save.RevokedScopes = nextRevoked
	if err := s.saveStandingAuthorizations(ctx, before.Revision, save); errors.Is(err, errStandingConflict) {
		return "", fmt.Errorf("%w: %w", approvalops.ErrStale, err)
	} else if err != nil {
		return "", err
	}
	return s.getStandingAuthorizations(ctx)
}

func standingChangeDecisionClass(before, after []StandingAuthorization) proto.DecisionClass {
	class := proto.DecisionDirection
	for _, g := range after {
		if !slices.ContainsFunc(before, func(old StandingAuthorization) bool { return grantEqualModuloIdentity(old, g) }) {
			class = cardpolicy.StandingGrantDecisionClass(class, g.Messages != nil, g.Reversible, g.Actions)
		}
	}
	return class
}

func (s *Service) standingAuthorizationRoutes() {
	s.handle("GET /api/v1/assistant/standing-authorizations", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		list, err := s.standingAuthorizations(r.Context())
		if s.store() == nil || err != nil {
			s.logf("standing authorizations: list: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, list)
	})
	s.handle("DELETE /api/v1/assistant/standing-authorizations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		before, err := s.standingAuthorizations(r.Context())
		if err != nil || s.store() == nil {
			s.logf("standing authorizations: read before revocation: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if i := slices.IndexFunc(before.Authorizations, func(grant StandingAuthorization) bool { return grant.ID == r.PathValue("id") }); i >= 0 {
			after := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: slices.Delete(slices.Clone(before.Authorizations), i, i+1), RevokedScopes: cardpolicy.UpdateRevokedScopesWithSnapshots(before.RevokedScopes, standingRevokedInputs(before.Authorizations[i:i+1]), nil, newStandingIdentityReader(r.Context(), s))}
			if err := s.saveStandingAuthorizations(r.Context(), before.Revision, after); err != nil {
				s.logf("standing authorizations: revoke: %v", err)
				status, key := http.StatusServiceUnavailable, "http-status.unavailable"
				if errors.Is(err, errStandingConflict) {
					status, key = http.StatusConflict, "assistant-standing_authorizations.conflict"
				}
				apierr.Write(w, status, i18n.Err(key))
				return
			}
			before = after
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": before.Revision})
	})
}

func standingRevokedInputs(gs []StandingAuthorization) (out []cardpolicy.RevokedScopeInput) {
	for _, g := range gs {
		if g.Messages == nil {
			out = append(out, cardpolicy.NewRevokedScopeInput(g.MachineID, g.Directory, g.Identity))
		}
	}
	return out
}
func newStandingIdentityReader(ctx context.Context, s *Service) func(machine, dir string) (proto.RepositoryIdentity, bool) {
	return cardpolicy.CachedIdentityReader(func(m, d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, m, d) })
}
func readStandingIdentity(ctx context.Context, s *Service, machine, dir string) (proto.RepositoryIdentity, bool) {
	var out proto.RepositoryIdentity
	if s.call(ctx, machine, "git.status", map[string]any{"cwd": dir, "identity_only": true}, &out) != nil || out.Version != 1 || !path.IsAbs(out.Cwd) {
		return proto.RepositoryIdentity{}, false
	}
	return out, true
}
func standingTaskPaths(t PlanTask, extra ...string) []string {
	var repos []string
	targetDir := ""
	if t.WorkspaceResolved != nil {
		targetDir = t.WorkspaceResolved.TargetDir
		for _, repo := range t.WorkspaceResolved.Repositories {
			repos = append(repos, repo.AbsolutePath)
		}
	}
	return cardpolicy.StandingTaskPaths(t.containerWorkspace(), t.scratchWorkspace() || t.spaceWorkspace(), t.Cwd, taskRunDir(t), targetDir, repos, extra)
}
func standingTaskUnverifiedAliases(t PlanTask, sourceCwd string) map[string]string {
	if t.Workspace == nil || t.Workspace.Mode != workspaceNew || t.WorkspaceResolved == nil || !t.WorkspaceResolved.Created {
		return nil
	}
	return cardpolicy.WorktreeUnverifiedAliases(t.Machine, sourceCwd, t.WorkspaceResolved.Path, firstNonEmpty(t.WorkspaceResolved.Branch, t.Workspace.Branch))
}
func standingRevocationMatchesTaskFromList(ctx context.Context, s *Service, list StandingAuthorizations, t PlanTask, confirmed []string, aliases map[string]string, extra ...string) (bool, []string) {
	if len(list.RevokedScopes) == 0 || t.Skipped || t.Machine == "" {
		return false, nil
	}
	state, keys := cardpolicy.MatchedRevokedScopeKeysWithAliases(cardpolicy.FilterRevokedScopes(list.RevokedScopes, confirmed), confirmed, t.Machine, standingTaskPaths(t, extra...), aliases, func(d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, t.Machine, d) })
	return state != cardpolicy.ScopeNoMatch, keys
}
func standingRevocationBlocksTask(ctx context.Context, s *Service, t PlanTask, extra ...string) (bool, int64, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return true, 0, err
	}
	blocked, _ := standingRevocationMatchesTaskFromList(ctx, s, list, t, nil, nil, extra...)
	return blocked, list.Revision, nil
}
func standingRevocationBlocksAutoStart(ctx context.Context, s *Service, tasks []PlanTask) (bool, int64) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil || len(list.RevokedScopes) == 0 {
		return err != nil, list.Revision
	}
	blocked := false
	for i := range tasks {
		if b, matched := standingRevocationMatchesTaskFromList(ctx, s, list, tasks[i], nil, nil); b {
			blocked, tasks[i].StandingConfirmedScopes = true, matched
		}
	}
	return blocked, list.Revision
}

type standingLaunchHoldError struct {
	machine, target, sourceCwd string
	scopes                     []string
	releasedWorktree           bool
}

func (e *standingLaunchHoldError) Error() string {
	return "standing authorization was revoked for the launch directory; owner confirmation is required"
}

// prepareStandingLaunchAttempt checks standing revocations (exempting only owner-confirmed scope or
// unverified-path keys on Start cards), freezes the launch prompt, and claims the target atomically.
func (s *Service) prepareStandingLaunchAttempt(ctx context.Context, t *PlanTask, sourceCwd, sourceRunDir string, buildPrompt func(StandingAuthorizations) (string, error)) (string, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return "", fmt.Errorf("read standing authorizations: %w", err)
	}
	if t.OwnerStarted && t.planID == "" {
		return buildPrompt(list)
	}
	var confirmed []string
	if t.OwnerStarted {
		confirmed = t.StandingConfirmedScopes
	}
	hold := &standingLaunchHoldError{machine: t.Machine, target: taskRunDir(*t), sourceCwd: sourceCwd}
	aliases := standingTaskUnverifiedAliases(*t, sourceCwd)
	for attempt := range 2 {
		if blocked, matched := standingRevocationMatchesTaskFromList(ctx, s, list, *t, confirmed, aliases, sourceCwd, sourceRunDir); blocked {
			hold.scopes = cardpolicy.MergeScopeKeys(confirmed, matched)
			return "", hold
		}
		builtPrompt, berr := buildPrompt(list)
		if berr != nil {
			return "", berr
		}
		claimID, changed := "lc_"+randomHex(8), false
		if t.planID != "" {
			changed, err = s.claimPlanTaskWithStandingRevision(ctx, t.planID, t.planIndex, list.Revision, func(pt *PlanTask) error {
				if (t.TodoID != "" && pt.TodoID != t.TodoID) || pt.StandingHoldPlanID != "" || (pt.run != nil && t.run != nil && *pt.run != *t.run) {
					return errLaunchClaimMismatch
				}
				pt.Machine, pt.Cwd, pt.Repo, pt.WorkspaceResolved, pt.LaunchClaimID = t.Machine, t.Cwd, t.Repo, t.WorkspaceResolved, claimID
				return nil
			})
		}
		if t.planID == "" || (errors.Is(err, errPlanNotFound) && list.Revision == 0 && len(list.RevokedScopes) == 0) {
			s.standingMu.Lock()
			cur, rerr := s.standingAuthorizations(ctx)
			s.standingMu.Unlock()
			if rerr != nil {
				return "", fmt.Errorf("read standing authorizations: %w", rerr)
			}
			if changed, err = true, nil; cur.Revision != list.Revision {
				err = db.ErrSettingRevisionConflict
			}
		}
		if errors.Is(err, db.ErrSettingRevisionConflict) && attempt == 0 {
			if list, err = s.standingAuthorizations(ctx); err != nil {
				return "", fmt.Errorf("read standing authorizations: %w", err)
			}
			continue
		} else if errors.Is(err, db.ErrSettingRevisionConflict) {
			return "", hold
		} else if err != nil {
			return "", err
		} else if !changed {
			return "", errLaunchClaimMismatch
		}
		t.LaunchClaimID = claimID
		return builtPrompt, nil
	}
	return "", hold
}

func (s *Service) buildStandingHoldTask(ctx context.Context, conversation string, t PlanTask, target string, scopes []string, releasedWorktree bool, sourceCwd string) (string, PlanTask) {
	holdConv := conversation
	if t.Parent != "" {
		if parent, ok := s.todoNow(t.Parent); ok && parent.Origin != "" {
			holdConv = parent.Origin
		}
	}
	if holdConv == "" {
		holdConv = s.settings(ctx).Main
	}
	holdTask := t
	holdTask.ReuseTodo, holdTask.TodoID, holdTask.ReservedTodoID, holdTask.MachinePolicy = t.TodoID, "", "", machineFixed
	holdTask.Queue, holdTask.Placement, holdTask.StartOpID, holdTask.startAttempt, holdTask.WorkspaceError, holdTask.LaunchClaimID, holdTask.StandingHoldPlanID = nil, nil, "", nil, nil, "", ""
	holdTask.StandingConfirmedScopes = slices.Clone(scopes)
	holdTask.Error, holdTask.ErrorCode, holdTask.ErrorArgs, holdTask.RetryWith = "", "", nil, nil
	holdTask.OwnerStarted, holdTask.UserRequested, holdTask.OwnerRequestedVerified = false, false, false
	if releasedWorktree && sourceCwd != "" {
		holdTask.Cwd, holdTask.WorkspaceResolved = sourceCwd, nil
	} else if t.usesPreparedWorkspace() {
		holdTask.WorkspaceResolved = nil
	}
	holdTask.noteWhy(fmt.Sprintf("Owner confirmation required for %s:%s", t.Machine, firstNonEmpty(target, t.Cwd)))
	return holdConv, holdTask
}

// createStandingHoldPlan holds t's launch for the owner on a card; false, with *err the refusal, when no card could start it.
func (s *Service) createStandingHoldPlan(ctx context.Context, planID, conversation string, i int, t PlanTask, hold *standingLaunchHoldError, release func(), err *error) bool {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	holdID := cardpolicy.StandingHoldPlanID(planID, i, t.TodoID)
	holdConv, holdTask := s.buildStandingHoldTask(wctx, conversation, t, hold.target, hold.scopes, hold.releasedWorktree, hold.sourceCwd)
	if *err = s.refuseUnstartableCard(wctx, &TaskPlan{Tasks: []PlanTask{holdTask}}, permconfirm.OutcomeStartFailed); *err != nil {
		_ = s.patchPlanTask(wctx, planID, i, func(pt *PlanTask) { // its launch is let go, and a released worktree's directory restored
			if pt.StartOpID, pt.LaunchClaimID = "", ""; hold.releasedWorktree && hold.sourceCwd != "" {
				pt.Cwd, pt.WorkspaceResolved = hold.sourceCwd, nil
			}
		})
		return false // the start fails with it, as any other start failure
	}
	if planID != "" {
		if err := s.patchPlanTask(wctx, planID, i, func(pt *PlanTask) {
			if pt.TodoID == t.TodoID || pt.TodoID == "" {
				pt.StartOpID, pt.startAttempt, pt.LaunchClaimID, pt.Queue = "", nil, "", nil
				pt.StandingHoldPlanID, pt.StandingConfirmedScopes = holdID, slices.Clone(hold.scopes)
				if hold.releasedWorktree && hold.sourceCwd != "" {
					pt.Cwd, pt.WorkspaceResolved = hold.sourceCwd, nil
				}
			}
		}); err != nil {
			s.logf("task %s: bind standing hold plan %s: %v", t.TodoID, holdID, err)
		}
	}
	if t.Queue != nil {
		s.todosChanged(wctx)
	}
	if release != nil {
		release()
	}
	s.saveStandingHoldPlanIfAbsent(wctx, holdID, holdConv, holdTask)
	return true
}

func (s *Service) saveStandingHoldPlanIfAbsent(ctx context.Context, holdID, conv string, holdTask PlanTask) {
	if existing, err := s.loadPlan(ctx, holdID); err == nil && existing != nil {
		return
	}
	now := time.Now().UTC()
	holdPlan := &TaskPlan{ID: holdID, Conversation: conv, Tasks: []PlanTask{holdTask}, State: planOpen, CreatedAt: now, UpdatedAt: now}
	if err := s.savePlan(ctx, holdPlan); err != nil {
		s.logf("task %s: save standing hold plan %s: %v", holdTask.ReuseTodo, holdID, err)
		return
	}
	s.appendPlanFeed(ctx, conv, holdPlan, now)
	s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, s.planWithSuggestion(ctx, holdPlan, s.lang(ctx)))})
	s.scheduleOpenPlanSuspectedRefresh(conv)
}

func persistOpenPlanStandingConfirmedScopes(ctx context.Context, s *Service, id string, tasks []PlanTask) {
	cardpolicy.RetryOpenPlanStandingKeyWrite(id, func() (bool, bool, error) {
		cur, err := s.loadPlan(ctx, id)
		if err != nil {
			return false, false, err
		}
		if cur.State != planOpen || len(cur.Tasks) != len(tasks) {
			return true, false, nil
		}
		changed := false
		for i := range cur.Tasks {
			if merged := cardpolicy.MergeScopeKeys(cur.Tasks[i].StandingConfirmedScopes, tasks[i].StandingConfirmedScopes); !slices.Equal(cur.Tasks[i].StandingConfirmedScopes, merged) {
				cur.Tasks[i].StandingConfirmedScopes, changed = merged, true
			}
		}
		if !changed {
			return true, false, nil
		}
		prev := cur.UpdatedAt
		moved, err := s.movePlanVersion(ctx, cur, planOpen, &prev)
		return moved, !moved, err
	}, s.logf)
}

func (s *Service) ensureStandingHoldPlan(ctx context.Context, p *TaskPlan, i int, pt PlanTask) {
	if existing, err := s.loadPlan(ctx, pt.StandingHoldPlanID); pt.StandingHoldPlanID == "" || (err == nil && existing != nil) {
		return
	}
	if todo, ok := s.todoNow(pt.TodoID); !ok || todo.DoneAt != nil || len(todo.Agents) > 0 {
		return
	}
	holdConv, holdTask := s.buildStandingHoldTask(ctx, p.Conversation, pt, firstNonEmpty(taskRunDir(pt), pt.Cwd), pt.StandingConfirmedScopes, false, "")
	if err := s.refuseUnstartableCard(ctx, &TaskPlan{Tasks: []PlanTask{holdTask}}, permconfirm.OutcomeStartFailed); err != nil { // no card nobody can start
		_, ferr := s.failStartAttempt(ctx, p.ID, i, pt, err.Error())
		s.logf("task %s: standing hold refused: %v (failing it: %v)", pt.TodoID, err, ferr)
		_ = s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) { t.Error, t.StandingHoldPlanID = err.Error(), "" })
		return
	}
	s.saveStandingHoldPlanIfAbsent(ctx, pt.StandingHoldPlanID, holdConv, holdTask)
}
