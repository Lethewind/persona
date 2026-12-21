package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// The pure threshold/role resolution lives in the leaf idlecompact package; these root wrappers keep the existing
// call sites and the Settings field coupling in one place.
func idleAutoCompactOf(v Settings) bool { return idlecompact.AutoEnabled(v.IdleAutoCompact) }

// idleAutoCompactMainLeadsOnlyOf is opt-in: nil or false keeps compacting every Assistant conversation when idle.
func idleAutoCompactMainLeadsOnlyOf(v Settings) bool {
	return idlecompact.MainLeadsOnly(v.IdleAutoCompactMainLeadsOnly)
}

func idleAutoCompactMinutesOf(v Settings) int { return idlecompact.Minutes(v.IdleAutoCompactMinutes) }

func idleAutoCompactTokensOf(v Settings) int { return idlecompact.Tokens(v.IdleAutoCompactTokens) }

func agyIdleAutoCompactOf(v Settings) bool { return idlecompact.AgyEnabled(v.AgyIdleAutoCompact) }

func agyIdleAutoCompactMinutesOf(v Settings) int {
	return idlecompact.AgyMinutes(v.AgyIdleAutoCompactMinutes)
}

func agyIdleAutoCompactTokensOf(v Settings) int {
	return idlecompact.AgyTokens(v.AgyIdleAutoCompactTokens)
}

func (s *Service) idleAutoCompact(ctx context.Context) bool {
	return idleAutoCompactOf(s.settings(ctx))
}

func (s *Service) idleAutoCompactMinutes(ctx context.Context) int {
	return idleAutoCompactMinutesOf(s.settings(ctx))
}

func (s *Service) idleAutoCompactTokens(ctx context.Context) int {
	return idleAutoCompactTokensOf(s.settings(ctx))
}

func (s *Service) idleReleaseMinutes(ctx context.Context) int {
	return idlecompact.ReleaseMinutes(s.settings(ctx).IdleReleaseMinutes)
}

// idleCompactionPolicy is what the main conversation's sends carry (idle_compaction). The release fields go only once
// saved, so a hub where neither was set keeps the node's own release rule: 20 minutes, and compaction first at 75% of
// the window. A saved idle_auto_compact_tokens is also the release-time threshold, whatever idle_auto_compact says:
// that switch turns off only the compaction before unattended messages, and compaction before a release ran before it.
func (s *Service) idleCompactionPolicy(ctx context.Context) assistantwire.IdleCompaction {
	cfg := s.settings(ctx)
	c := assistantwire.IdleCompaction{
		Enabled: idleAutoCompactOf(cfg), IdleMinutes: idleAutoCompactMinutesOf(cfg), ContextTokens: idleAutoCompactTokensOf(cfg),
	}
	if v := cfg.IdleReleaseMinutes; v != nil && assistantwire.ReleaseMinutesValid(*v) {
		c.ReleaseMinutes = *v
	}
	if tokens, ok := idlecompact.ReleaseTokens(cfg.IdleAutoCompactTokens); ok {
		c.ReleaseTokens = tokens
	}
	return c
}

func (s *Service) agyIdleAutoCompact(ctx context.Context) bool {
	return agyIdleAutoCompactOf(s.settings(ctx))
}

func (s *Service) agyIdleAutoCompactMinutes(ctx context.Context) int {
	return agyIdleAutoCompactMinutesOf(s.settings(ctx))
}

func (s *Service) agyIdleAutoCompactTokens(ctx context.Context) int {
	return agyIdleAutoCompactTokensOf(s.settings(ctx))
}

// agyIdleCompactionPolicy is what node.configure carries (agy_idle_compaction). The agy_idle_auto_compact_* settings
// hold the task Agents to their thresholds; Antigravity assistant conversations (the main chat and the leaders' among
// them) follow the assistant's own idle_auto_compact_* settings, as Claude Code main chats do (#17260), and the agy
// switch still turns all of it off. The main and lead chats also have a shorter trigger at main_compact_window.
func (s *Service) agyIdleCompactionPolicy(_ context.Context, cfg Settings) assistantwire.AgyIdleCompaction {
	return assistantwire.AgyIdleCompaction{
		Enabled:                agyIdleAutoCompactOf(cfg),
		IdleMinutes:            agyIdleAutoCompactMinutesOf(cfg),
		ContextTokens:          agyIdleAutoCompactTokensOf(cfg),
		AssistantOff:           !idleAutoCompactOf(cfg),
		AssistantIdleMinutes:   idleAutoCompactMinutesOf(cfg),
		AssistantContextTokens: idleAutoCompactTokensOf(cfg),
		MainCompactWindow:      mainCompactWindowOf(cfg),
		AssistantMainLeadsOnly: idleAutoCompactMainLeadsOnlyOf(cfg),
	}
}

// agyMainCompactSessions places the main and direction lead conversations on the nodes that run their active
// sessions. The broader model-following role also includes the background supervisor.
func (s *Service) agyMainCompactSessions(ctx context.Context, cfg Settings) map[string][]string {
	refs := s.leadSessions(ctx, cfg)
	// Outside directions map a synthetic leader ID to an Agent. Only assistant leads qualify here.
	refs = slices.DeleteFunc(refs, func(ref SessionRef) bool {
		return ref.SessionID == cfg.BackgroundSupervisor || !s.supervisionRoleOf(ctx, ref.SessionID).IsLeader()
	})
	if cfg.Main != "" {
		refs = append(refs, SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: cfg.Main})
	}
	store, hasLogical := s.store().(logicalhistory.LogicalConversationStore)
	byMachine := make(map[string][]string)
	for _, ref := range refs {
		if hasLogical {
			c, err := store.LogicalConversation(ctx, ref.MachineID, ref.SessionID)
			if err != nil {
				continue
			}
			if c != nil {
				active, ok := c.Active()
				if c.Deleted || !ok {
					continue
				}
				ref = SessionRef{MachineID: active.MachineID, SessionID: active.SessionID}
			}
		}
		if ref.MachineID != "" && ref.SessionID != "" {
			byMachine[ref.MachineID] = append(byMachine[ref.MachineID], ref.SessionID)
		}
	}
	return byMachine
}

type agyNodeConfigPush struct {
	mu          sync.Mutex
	policyMu    sync.Mutex // serialize policy snapshots for connects and live updates
	pushMu      sync.Mutex
	lastPolicy  map[string]string
	pendingByID map[string][]string
}

func (b *agyNodeConfigPush) rememberPolicy(machine, policy string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lastPolicy[machine] == policy {
		return false
	}
	if b.lastPolicy == nil {
		b.lastPolicy = make(map[string]string)
	}
	b.lastPolicy[machine] = policy
	return true
}

func (b *agyNodeConfigPush) forgetPolicy(machine string) {
	b.mu.Lock()
	delete(b.lastPolicy, machine)
	b.mu.Unlock()
}

func (s *Service) pendingInteractionSessionsFor(machine string) []string {
	if machine == "" {
		return []string{}
	}
	s.fleet.mu.Lock()
	seen := map[string]struct{}{}
	for _, p := range s.fleet.interactions {
		if p == nil || p.claimed || p.ix.MachineID != machine || p.ix.SessionID == "" {
			continue
		}
		seen[p.ix.SessionID] = struct{}{}
	}
	s.fleet.mu.Unlock()
	out := make([]string, 0, len(seen))
	for sid := range seen {
		out = append(out, sid)
	}
	sort.Strings(out)
	return out
}

func (s *Service) agyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	s.agyNodePush.policyMu.Lock()
	defer s.agyNodePush.policyMu.Unlock()
	saved, ok := s.settingsLastGood(ctx)
	if !ok {
		return devicewire.NodeCall{}, false
	}
	cfg := s.effective(ctx, saved)
	policy := s.agyIdleCompactionPolicy(ctx, cfg)
	policy.MainCompactSessions = s.agyMainCompactSessions(ctx, cfg)[machine]
	encoded, err := json.Marshal(policy)
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	pending := s.pendingInteractionSessionsFor(machine)
	wbc := cfg.on(featurechannel.FeatureWorktreeBuildCache())
	raw, err := json.Marshal(map[string]any{
		"agy_idle_compaction":          json.RawMessage(encoded),
		"pending_interaction_sessions": pending,
		"worktree_build_cache":         wbc,
	})
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	// Do not latch lastPolicy before the connect-time node.configure RPC succeeds: if delivery fails or times out,
	// a later syncAgyIdleCompactionToNodes must still push the policy instead of mistaking it for already delivered.
	s.agyNodePush.forgetPolicy(machine)
	s.agyNodePush.mu.Lock()
	if s.agyNodePush.pendingByID == nil {
		s.agyNodePush.pendingByID = map[string][]string{}
	}
	s.agyNodePush.pendingByID[machine] = slices.Clone(pending)
	s.agyNodePush.mu.Unlock()
	return devicewire.NodeCall{MachineID: machine, Method: "node.configure", Params: raw}, true
}

func (s *Service) syncAgyIdleCompactionToNodes(ctx context.Context) {
	d := s.devs
	if d == nil {
		return
	}
	s.agyNodePush.policyMu.Lock()
	defer s.agyNodePush.policyMu.Unlock()
	saved, ok := s.settingsLastGood(ctx)
	if !ok {
		return
	}
	cfg := s.effective(ctx, saved)
	policy := s.agyIdleCompactionPolicy(ctx, cfg)
	sessions := s.agyMainCompactSessions(ctx, cfg)
	wbc := cfg.on(featurechannel.FeatureWorktreeBuildCache())
	wbcTag := "0"
	if wbc {
		wbcTag = "1"
	}
	for _, m := range d.List() {
		if !m.Online || s.machinePending(ctx, m.ID) {
			continue
		}
		policy.MainCompactSessions = sessions[m.ID]
		encoded, err := json.Marshal(policy)
		if err != nil {
			continue
		}
		raw, err := json.Marshal(map[string]any{
			"agy_idle_compaction":  json.RawMessage(encoded),
			"worktree_build_cache": wbc,
		})
		if err != nil {
			continue
		}
		key := string(encoded) + "|wbc=" + wbcTag
		if !s.agyNodePush.rememberPolicy(m.ID, key) {
			continue
		}
		go func() {
			s.agyNodePush.pushMu.Lock()
			defer s.agyNodePush.pushMu.Unlock()
			s.agyNodePush.mu.Lock()
			current := s.agyNodePush.lastPolicy[m.ID] == key
			s.agyNodePush.mu.Unlock()
			if !current {
				return
			}
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := d.CallNode(cctx, m.ID, "node.configure", raw); err != nil {
				s.agyNodePush.mu.Lock()
				if s.agyNodePush.lastPolicy[m.ID] == key {
					delete(s.agyNodePush.lastPolicy, m.ID)
				}
				s.agyNodePush.mu.Unlock()
				s.logf("[%s] agy idle compaction configure: %v", m.ID, err)
			}
		}()
	}
}

func (s *Service) syncPendingInteractionsToNode(machine string) {
	d := s.devs
	if d == nil || machine == "" || !d.Has(machine) {
		return
	}
	pending := s.pendingInteractionSessionsFor(machine)
	s.agyNodePush.mu.Lock()
	prev, seen := s.agyNodePush.pendingByID[machine]
	if seen && slices.Equal(prev, pending) {
		s.agyNodePush.mu.Unlock()
		return
	}
	if !seen && len(pending) == 0 {
		if s.agyNodePush.pendingByID == nil {
			s.agyNodePush.pendingByID = map[string][]string{}
		}
		s.agyNodePush.pendingByID[machine] = []string{}
		s.agyNodePush.mu.Unlock()
		return
	}
	if s.agyNodePush.pendingByID == nil {
		s.agyNodePush.pendingByID = map[string][]string{}
	}
	s.agyNodePush.pendingByID[machine] = slices.Clone(pending)
	s.agyNodePush.mu.Unlock()
	go func() {
		s.agyNodePush.pushMu.Lock()
		defer s.agyNodePush.pushMu.Unlock()
		latest := s.pendingInteractionSessionsFor(machine)
		raw, err := json.Marshal(map[string]any{"pending_interaction_sessions": latest})
		if err != nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.CallNode(cctx, machine, "node.configure", raw); err != nil {
			s.logf("[%s] pending interactions configure: %v", machine, err)
		}
	}()
}
