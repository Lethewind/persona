package promisecheck

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the assistant-root behaviour this component needs. Eligible applies the saved switch and the main/supervisor
// scope; LastTurn reads the exact settled exchange; SameTurn refuses a newer turn; QueueReminder admits the advisory
// through the existing durable relay.
type Host interface {
	Eligible(ctx context.Context, machine, session string) bool
	LastTurn(ctx context.Context, machine, session string) (reply string, items []proto.Item, err error)
	SameTurn(now, last proto.Session) bool
	QueueReminder(ctx context.Context, machine, session, text string) error
}

// Module checks settled turns. The zero Module has no dependencies; only NewModule makes one.
type Module struct {
	base                  platform.Base
	host                  Host
	ids                   func(agentref.Ref) assistantwire.SessionRef
	mu                    sync.Mutex
	seats                 supervisionstore.Directory
	detections, untracked uint64
}

var _ seam.Module = (*Module)(nil)

// NewModule is the promise check over base and host, with ids converting the kernel's session reference. Nil
// dependencies are defects.
func NewModule(base platform.Base, host Host, ids func(agentref.Ref) assistantwire.SessionRef) *Module {
	if base == nil || host == nil || ids == nil {
		defect.Raise("promisecheck.NewModule", "the base, host or ids is nil")
	}
	return &Module{base: base, host: host, ids: ids, seats: supervisionstore.Open(base.Store(), "", "", nil)}
}

// Name is the module's kernel name.
func (*Module) Name() seam.ModuleName { return seam.NewModuleName("promise-check") }

// Register takes the settled-turn slot. A zero Module is a defect.
func (m *Module) Register(k seam.Kernel) {
	if m == nil || m.base == nil || m.host == nil || m.ids == nil {
		defect.Raise("promisecheck.Module.Register", "a Module comes from NewModule")
	}
	k.TurnSettled(m.TurnSettled)
}

// TurnSettled runs after the conversation stayed still. The kernel has already excluded meeting side exchanges. It
// runs on its own goroutine so a slow item read cannot delay the other modules' settled hooks.
func (m *Module) TurnSettled(ctx context.Context, ref agentref.Ref) {
	ids := m.ids(ref)
	go m.Check(ctx, ids.MachineID, ids.SessionID)
}

// Check runs the advisory for one settled conversation.
func (m *Module) Check(ctx context.Context, machine, session string) {
	if !m.host.Eligible(ctx, machine, session) {
		return
	}
	last, ok := m.base.Session(ctx, machine, session)
	if !ok || !last.Assistant || last.Archived || last.Starting || last.TurnError != "" ||
		last.Status != proto.StatusDone && last.Status != proto.StatusIdle {
		return
	}
	reply, items, err := m.host.LastTurn(ctx, machine, session)
	if err != nil {
		return
	}
	store := m.base.Store()
	if store == nil {
		return
	}
	st, _ := store.(receiptStore)
	check := evaluateTurn(reply, items)
	if len(check.labels) == 0 && (st == nil || len(check.resolved)+len(check.actions) == 0) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now, ok := m.base.Session(ctx, machine, session)
	if !ok || now.Starting || now.Status != proto.StatusDone && now.Status != proto.StatusIdle || !m.host.SameTurn(now, last) {
		return
	}
	// Per-conversation fingerprints survive restart and compaction; never store reply text here.
	scope := digest(machine + "/" + session)
	key := "assistant.promise_check_seen." + scope
	seen := map[string]bool{}
	if _, err := store.Setting(ctx, key, &seen); err != nil {
		return
	}
	if seen == nil {
		seen = map[string]bool{}
	}
	list := unseen(check.list, seen)
	single := unseen(check.single, seen)
	gap := min(len(list), max(0, len(check.list)-check.recorded))
	if gap == 0 {
		list = nil
	}
	role := "main"
	if gap+len(single) > 0 {
		if seat, ok := m.seats.ActiveSupervisor(ctx, session); ok {
			role = "direction"
			if seat.IsSpace() {
				role = "space"
			}
		}
	}
	if st != nil {
		pending := map[string]string{}
		// List coverage is an estimate. Prefer references without an exact
		// title match, and never consume a separate recurring sentence.
		for _, group := range [][]string{list[len(list)-gap:], single} {
			for _, h := range group {
				pending[h] = check.labels[h]
				if role == "space" {
					pending[h] = ""
				}
			}
		}
		if len(pending)+len(check.resolved)+len(check.actions) > 0 {
			if err := st.ApplyPromiseReceipts(ctx, scope, session, pending, check.resolved, check.actions...); err != nil {
				m.base.Logf("promise check: receipt store unavailable")
				return
			}
		}
	}
	if gap+len(single) == 0 {
		return
	}
	for _, h := range list {
		seen[h] = true
	}
	for _, h := range single {
		seen[h] = true
	}
	if err := store.PutSetting(ctx, key, seen); err != nil {
		return
	}
	if gap > 0 {
		m.logGap(key, role, "list", list, coverage{len(check.list), check.recorded}, gap)
	}
	var followups, cadences []string
	for _, h := range single {
		if check.labels[h] == "follow-up" {
			followups = append(followups, h)
		} else {
			cadences = append(cadences, h)
		}
	}
	text := prompts.RenderPromiseCheckReminder(string(m.base.Lang(ctx)))
	if len(followups) > 0 {
		m.logGap(key, role, "single_followup", followups, check.followups, len(followups))
	}
	if len(cadences) > 0 {
		m.logGap(key, role, "single_cadence", cadences, check.cadences, len(cadences))
		text = prompts.RenderCadenceCheck(string(m.base.Lang(ctx)))
	}
	if err := m.host.QueueReminder(ctx, machine, session, text); err != nil {
		for _, h := range list {
			delete(seen, h)
		}
		for _, h := range single {
			delete(seen, h)
		}
		// Admission can fail because the turn context was cancelled.
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := store.PutSetting(rollback, key, seen); err != nil {
			m.base.Logf("promise check: reminder rollback failed")
		}
		m.base.Logf("promise check: reminder admission failed")
	}
}

// Called under m.mu. Only scoped digests and aggregate counts leave the checker.
func (m *Module) logGap(key, role, rule string, hashes []string, counts coverage, gap int) {
	m.detections++
	m.untracked += uint64(gap)
	slices.Sort(hashes)
	fingerprint := sha256.Sum256([]byte(key + strings.Join(hashes, "")))
	m.base.Logf("promise_check session_role=%s K=%d M=%d untracked_count=%d fingerprint_hash=%x rule=%s detections_total=%d untracked_total=%d",
		role, counts.total, counts.covered, gap, fingerprint, rule, m.detections, m.untracked)
}
