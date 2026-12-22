package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// poolOwnerBook records which execution pool started which work, so a pool's max_concurrent_tasks never counts work
// another pool started. Two pools may run the same launcher (a deploy pool and a general pool on one gateway
// launcher); a count by launcher alone lets one pool's running tasks fill the other's cap. Ownership is noted at the
// start:
//
//   - to-dos: a plan task or agent_start admitted through a pool owns its to-do for that pool. After a restart the
//     entry is rebuilt from the plan task's saved Pool (refreshPoolOwners).
//   - sessions: an HTTP start through a pool owns its session once it releases its reservation. These live in memory
//     only, so a restart forgets them.
//
// Work with no noted owner keeps counting against every pool whose launchers and computers it matches, as it did
// before ownership existed: forgetting an owner can only make a pool more careful, never let it run over its cap.
type poolOwnerBook struct {
	mu       sync.Mutex
	todos    map[string]poolTodoOwner
	sessions map[[2]string]poolSessionOwner // (canonical machine id, session id)
}

type poolTodoOwner struct {
	pool string // canonical pool id, "" when the to-do's plan task names none
	// planID is the plan the entry was read from; "" for an entry noted by a start in this process.
	planID string
}

type poolSessionOwner struct {
	pool  string
	noted time.Time
}

// poolSessionKeep bounds how long a session's ownership outlives the session in the fleet snapshot.
const poolSessionKeep = 24 * time.Hour

// canonicalPoolID is poolRef's canonical pool id, so an alias and the id own the same work; poolRef as given when the
// module is off or the pool is unknown.
func (s *Service) canonicalPoolID(ctx context.Context, poolRef string) string {
	poolRef = strings.TrimSpace(poolRef)
	if poolRef == "" || s.execPools == nil {
		return poolRef
	}
	if id, ok := s.execPools.PoolID(ctx, poolRef); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	return poolRef
}

// notePoolTodo records that todoID's work runs for poolRef.
func (s *Service) notePoolTodo(ctx context.Context, todoID, poolRef string) {
	todoID = strings.TrimSpace(todoID)
	pool := s.canonicalPoolID(ctx, poolRef)
	if todoID == "" || pool == "" {
		return
	}
	s.poolOwners.mu.Lock()
	defer s.poolOwners.mu.Unlock()
	if s.poolOwners.todos == nil {
		s.poolOwners.todos = map[string]poolTodoOwner{}
	}
	s.poolOwners.todos[todoID] = poolTodoOwner{pool: pool}
}

// notePoolSession records that the session on machine runs for poolRef.
func (s *Service) notePoolSession(ctx context.Context, machine, session, poolRef string) {
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	pool := s.canonicalPoolID(ctx, poolRef)
	if machine == "" || session == "" || pool == "" {
		return
	}
	key := [2]string{s.canonical(machine), session}
	s.poolOwners.mu.Lock()
	defer s.poolOwners.mu.Unlock()
	if s.poolOwners.sessions == nil {
		s.poolOwners.sessions = map[[2]string]poolSessionOwner{}
	}
	s.poolOwners.sessions[key] = poolSessionOwner{pool: pool, noted: time.Now()}
}

// todoPool is the pool that owns todoID's work, "" none. It takes only poolOwners.mu, so admission may call it while
// holding admission.mu.
func (s *Service) todoPool(todoID string) string {
	s.poolOwners.mu.Lock()
	defer s.poolOwners.mu.Unlock()
	return s.poolOwners.todos[todoID].pool
}

// sessionOwnerPool is the pool noted for the session itself (canonical machine id), "" none. It takes only
// poolOwners.mu.
func (s *Service) sessionOwnerPool(canon, session string) string {
	s.poolOwners.mu.Lock()
	defer s.poolOwners.mu.Unlock()
	return s.poolOwners.sessions[[2]string{canon, session}].pool
}

// sessionPool is the pool that owns the session: its own record, else the record of the open to-do it works for.
func (s *Service) sessionPool(machine, session string) string {
	canon := s.canonical(machine)
	if pool := s.sessionOwnerPool(canon, session); pool != "" {
		return pool
	}
	s.todos.mu.RLock()
	todoID := s.todos.activeBySession[[2]string{machine, session}]
	if todoID == "" {
		// The todo book keys agents by the machine id they were linked with, which may be an alias.
		for key, id := range s.todos.activeBySession {
			if key[1] == session && s.canonical(key[0]) == canon {
				todoID = id
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	if todoID == "" {
		return ""
	}
	return s.todoPool(todoID)
}

// refreshPoolOwners rebuilds the to-do ownership a restart lost from each open to-do's plan task, and forgets
// ownership of finished to-dos and long-gone sessions. It reads plans from the store, so callers run it outside
// admission.mu.
func (s *Service) refreshPoolOwners(ctx context.Context) {
	type openTodo struct{ id, planID string }
	var open []openTodo
	openIDs := map[string]bool{}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		openIDs[t.ID] = true
		if t.PlanID != "" {
			open = append(open, openTodo{t.ID, t.PlanID})
		}
	}
	s.todos.mu.RUnlock()

	var missing []openTodo
	var stale [][2]string
	now := time.Now()
	s.poolOwners.mu.Lock()
	for id := range s.poolOwners.todos {
		if !openIDs[id] {
			delete(s.poolOwners.todos, id)
		}
	}
	for _, t := range open {
		if owner, ok := s.poolOwners.todos[t.id]; !ok || (owner.planID != "" && owner.planID != t.planID) {
			missing = append(missing, t)
		}
	}
	for key, owner := range s.poolOwners.sessions {
		if now.Sub(owner.noted) >= poolSessionKeep {
			stale = append(stale, key)
		}
	}
	s.poolOwners.mu.Unlock()

	// The fleet lock is taken outside poolOwners.mu, so the two never nest.
	var gone [][2]string
	for _, key := range stale {
		if _, listed := s.fleetPrevious(key[0])[key[1]]; !listed {
			gone = append(gone, key)
		}
	}
	if len(gone) > 0 {
		s.poolOwners.mu.Lock()
		for _, key := range gone {
			delete(s.poolOwners.sessions, key)
		}
		s.poolOwners.mu.Unlock()
	}

	for _, t := range missing {
		pool := ""
		if p, err := s.loadPlan(ctx, t.planID); err == nil {
			for _, task := range p.Tasks {
				if task.TodoID == t.id {
					pool = s.canonicalPoolID(ctx, task.Pool)
					break
				}
			}
		} else if !errors.Is(err, errPlanNotFound) {
			continue // a store failure: try again next time instead of recording "no pool"
		}
		s.poolOwners.mu.Lock()
		if s.poolOwners.todos == nil {
			s.poolOwners.todos = map[string]poolTodoOwner{}
		}
		// A start in this process (planID "") noted while the plan was read wins over what the plan says.
		if owner, noted := s.poolOwners.todos[t.id]; !noted || owner.planID != "" {
			s.poolOwners.todos[t.id] = poolTodoOwner{pool: pool, planID: t.planID}
		}
		s.poolOwners.mu.Unlock()
	}
}
