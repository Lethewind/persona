// Package checkpointfork owns checkpoint worktree fork candidates (Labs: workspace_checkpoint_rewind): it creates
// isolated managed worktrees from a session turn's hidden checkpoint, starts a candidate session with a compact
// handoff, persists each candidate's relation to its source checkpoint, and exposes adopt/discard through REST and the
// workspace_fork tool.
//
//persona:layer application
package checkpointfork

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Host is what the component takes from the rest of the assistant: the platform base and routes, the Labs switches,
// role resolution through the live /model-roles catalog, to-do linking and Main/Direction tool authorization.
type Host interface {
	platform.Base
	platform.Routes

	LabsOn(ctx context.Context) (rewind, roles bool)
	ResolveRoleLaunch(ctx context.Context, machine, role string) (RoleLaunch, error)
	LinkTodoAgent(ctx context.Context, todoID, machine, session, title, cwd, agent string) error
	CanonicalMachine(machine string) string
	// Forks says of machine's session whether it may fork with workspace_fork (a Main or Direction conversation), and
	// whether it may be forked: not while it is in a private-chat visitor's tree, or whose tree cannot be told.
	Forks(ctx context.Context, machine, session string) (tool, forkable bool)
}

// RoleLaunch is the concrete launch a fork role resolves to through the unified /model-roles catalog.
type RoleLaunch = assistantwire.CheckpointForkRoleLaunch

// Store is the durable fork record store implemented by *db.DB. Components without one keep records in memory.
type Store interface {
	CheckpointFork(ctx context.Context, id string) (*assistantwire.CheckpointFork, error)
	CheckpointForkByIdempotencyKey(ctx context.Context, machineID, key string) (*assistantwire.CheckpointFork, error)
	CheckpointForkByCandidate(ctx context.Context, machineID, candidateSessionID string) (*assistantwire.CheckpointFork, error)
	CheckpointForksBySource(ctx context.Context, machineID, sourceSessionID string, turn int64) ([]assistantwire.CheckpointFork, error)
	PutCheckpointFork(ctx context.Context, rec assistantwire.CheckpointFork, expectedRevision int64) (*assistantwire.CheckpointFork, error)
	ClaimCheckpointFork(ctx context.Context, id, token string, expectedRevision int64, now, staleBefore time.Time) (*assistantwire.CheckpointFork, error)
	ReleaseCheckpointForkClaim(ctx context.Context, id, token string, expectedRevision int64) error
}

// Component is the checkpoint fork component. New makes one for tests; Shared returns the one bound to host for a
// manager process, so REST and tool calls share storeless state too.
type Component struct {
	host   Host
	mu     sync.Mutex
	book   map[string]assistantwire.CheckpointFork
	claims map[string]forkResolutionClaim
}

// forkResolutionClaim is one in-memory fallback resolution claim; durable stores keep the claim columns in
// checkpoint_forks instead.
type forkResolutionClaim struct {
	token string
	at    time.Time
}

var sharedComponents sync.Map

// New makes a component over host with its own in-memory fallback book.
func New(host Host) *Component {
	return &Component{
		host:   host,
		book:   map[string]assistantwire.CheckpointFork{},
		claims: map[string]forkResolutionClaim{},
	}
}

// Shared returns the component bound to host. host must be comparable (the assistant's *Service is a pointer).
func Shared(host Host) *Component {
	if existing, ok := sharedComponents.Load(host); ok {
		return existing.(*Component)
	}
	created, _ := sharedComponents.LoadOrStore(host, New(host))
	return created.(*Component)
}

// ToolName is the conditional workspace_fork MCP tool name.
const ToolName = "workspace_fork"

const (
	// maxPrompt bounds a fork's optional initial instruction.
	maxPrompt = 64 << 10
	// maxBranch bounds a fork branch name.
	maxBranch = 255
	// maxTitle bounds a fork candidate title.
	maxTitle = 300
	// maxKey bounds an idempotency key, parent to-do or fork id.
	maxKey = 200
	// forkCallWait bounds one node worktree call; startWait bounds starting the candidate session.
	forkCallWait       = 3 * time.Minute
	startWait          = 3 * time.Minute
	stopWait           = 30 * time.Second
	checkpointListWait = 20 * time.Second
	// forkResolveClaimLease lets a resolver reclaim a claim left behind by a crashed Manager process.
	forkResolveClaimLease = 10 * time.Minute
)

// apiError carries the HTTP status and stable code a handler writes for a component refusal.
type apiError struct {
	status int
	code   string
	msg    string
	cause  error
}

func (e *apiError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.code
}

func (e *apiError) Unwrap() error { return e.cause }

func newAPIError(status int, code string, cause error) error {
	return &apiError{status: status, code: code, cause: cause}
}

func apiErrorf(status int, code, format string, args ...any) error {
	return &apiError{status: status, code: code, msg: fmt.Sprintf(format, args...)}
}

func writeError(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeCode := ae.status
		if writeCode == 0 {
			writeCode = http.StatusInternalServerError
		}
		apierr.WriteCode(w, writeCode, ae.code, err)
		return
	}
	apierr.Call(w, err)
}

func (c *Component) forkStore() Store {
	if c.host == nil {
		return nil
	}
	st, ok := c.host.Store().(Store)
	if !ok {
		return nil
	}
	return st
}

func (c *Component) canonicalMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if c.host != nil && machine != "" {
		return c.host.CanonicalMachine(machine)
	}
	return machine
}

func (c *Component) lookupFork(ctx context.Context, id string) (*assistantwire.CheckpointFork, error) {
	if st := c.forkStore(); st != nil {
		rec, err := st.CheckpointFork(ctx, id)
		if errors.Is(err, db.ErrCheckpointForkNotFound) {
			return nil, nil
		}
		return rec, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.book[id]
	if !ok {
		return nil, nil
	}
	copyRec := rec
	return &copyRec, nil
}

func (c *Component) lookupForkByIdempotencyKey(ctx context.Context, machineID, key string) (*assistantwire.CheckpointFork, error) {
	if key == "" {
		return nil, nil
	}
	if st := c.forkStore(); st != nil {
		rec, err := st.CheckpointForkByIdempotencyKey(ctx, machineID, key)
		if errors.Is(err, db.ErrCheckpointForkNotFound) {
			return nil, nil
		}
		return rec, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rec := range c.book {
		if string(rec.MachineID) == machineID && rec.IdempotencyKey == key {
			copyRec := rec
			return &copyRec, nil
		}
	}
	return nil, nil
}

func (c *Component) lookupForkByCandidate(ctx context.Context, machineID, candidateSessionID string) (*assistantwire.CheckpointFork, error) {
	if st := c.forkStore(); st != nil {
		rec, err := st.CheckpointForkByCandidate(ctx, machineID, candidateSessionID)
		if errors.Is(err, db.ErrCheckpointForkNotFound) {
			return nil, nil
		}
		return rec, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rec := range c.book {
		if string(rec.MachineID) == machineID && string(rec.CandidateSessionID) == candidateSessionID {
			copyRec := rec
			return &copyRec, nil
		}
	}
	return nil, nil
}

func (c *Component) listForksBySource(ctx context.Context, machineID, sourceSessionID string, turn int64) ([]assistantwire.CheckpointFork, error) {
	if st := c.forkStore(); st != nil {
		return st.CheckpointForksBySource(ctx, machineID, sourceSessionID, turn)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []assistantwire.CheckpointFork
	for _, rec := range c.book {
		if string(rec.MachineID) == machineID && string(rec.SourceSessionID) == sourceSessionID && rec.SourceTurn == turn {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return string(out[i].ID) < string(out[j].ID)
		}
		return out[i].UpdatedAt.Before(out[j].UpdatedAt)
	})
	return out, nil
}

// claimResolution claims one active candidate for adopt or discard before any side effect. A concurrent resolver
// loses the compare-and-swap and must re-read the record rather than stop or delete the candidate's work.
func (c *Component) claimResolution(ctx context.Context, id string, expectedRevision int64, now time.Time) (*assistantwire.CheckpointFork, string, error) {
	token := newForkID()
	if st := c.forkStore(); st != nil {
		rec, err := st.ClaimCheckpointFork(ctx, id, token, expectedRevision, now, now.Add(-forkResolveClaimLease))
		if errors.Is(err, db.ErrCheckpointForkConflict) {
			return nil, "", newAPIError(http.StatusConflict, "checkpoint_fork_conflict", err)
		}
		if err != nil {
			return nil, "", err
		}
		return rec, token, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.book == nil {
		c.book = map[string]assistantwire.CheckpointFork{}
	}
	if c.claims == nil {
		c.claims = map[string]forkResolutionClaim{}
	}
	rec, ok := c.book[id]
	if !ok || rec.Revision != expectedRevision || rec.State != assistantwire.CheckpointForkActive {
		return nil, "", newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("fork record changed"))
	}
	if held, ok := c.claims[id]; ok && held.token != "" && now.Sub(held.at) < forkResolveClaimLease {
		return nil, "", newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("fork record is being resolved"))
	}
	c.claims[id] = forkResolutionClaim{token: token, at: now}
	rec.UpdatedAt = now
	c.book[id] = rec
	copyRec := rec
	return &copyRec, token, nil
}

// releaseResolution drops a claim after a failed side effect so a later attempt can resolve the candidate again.
func (c *Component) releaseResolution(ctx context.Context, rec assistantwire.CheckpointFork, token string) {
	if st := c.forkStore(); st != nil {
		if err := st.ReleaseCheckpointForkClaim(ctx, string(rec.ID), token, rec.Revision); err != nil {
			c.host.Logf("checkpoint fork: release resolution claim %s: %v", shortID(string(rec.ID)), err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if current, ok := c.book[string(rec.ID)]; ok && current.Revision == rec.Revision && c.claims[string(rec.ID)].token == token {
		delete(c.claims, string(rec.ID))
		c.book[string(rec.ID)] = current
	}
}

func isResolutionConflict(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.code == "checkpoint_fork_conflict"
}

func (c *Component) putFork(ctx context.Context, rec assistantwire.CheckpointFork, expectedRevision int64) (*assistantwire.CheckpointFork, error) {
	if st := c.forkStore(); st != nil {
		saved, err := st.PutCheckpointFork(ctx, rec, expectedRevision)
		if errors.Is(err, db.ErrCheckpointForkConflict) {
			return nil, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", err)
		}
		return saved, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.book == nil {
		c.book = map[string]assistantwire.CheckpointFork{}
	}
	if expectedRevision == 0 {
		if _, exists := c.book[string(rec.ID)]; exists {
			return nil, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("fork record already exists"))
		}
		for _, existing := range c.book {
			if string(existing.MachineID) == string(rec.MachineID) && string(existing.CandidateSessionID) == string(rec.CandidateSessionID) {
				return nil, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("candidate already recorded"))
			}
			if rec.IdempotencyKey != "" && string(existing.MachineID) == string(rec.MachineID) && existing.IdempotencyKey == rec.IdempotencyKey {
				return nil, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("idempotency key already recorded"))
			}
		}
		rec.Revision = 1
		c.book[string(rec.ID)] = rec
		copyRec := rec
		return &copyRec, nil
	}
	current, exists := c.book[string(rec.ID)]
	if !exists || current.Revision != expectedRevision {
		return nil, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("fork record changed"))
	}
	rec.Revision = current.Revision + 1
	c.book[string(rec.ID)] = rec
	delete(c.claims, string(rec.ID))
	copyRec := rec
	return &copyRec, nil
}
