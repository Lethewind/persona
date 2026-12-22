package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// reportDeploymentFailure admits the fingerprint/wake in one durable-relay write for a task or the server-resolved main chat; never an arbitrary target.
func (s *Service) reportDeploymentFailure(ctx context.Context, machine string, f assistantwire.DeploymentFailure, now time.Time) (string, error) {
	if f.Skip != nil {
		return s.publishDeploymentSkip(ctx, f, now)
	}
	if err := deploymentwake.Check(f); err != nil {
		return "", err
	}
	cfg := s.settings(ctx) //nolint:gocritic
	to, from, fromTitle, route, text := "", "", "", "", ""
	if f.Target == deploymentwake.TargetMain {
		main, ok := deploymentwake.ResolveMain(cfg.Main, cfg.mainRouteMachine(), machine, s.sameMachine)
		if !ok {
			return "unowned", nil
		}
		to, from, fromTitle, route = main, deploymentwake.FromMain, deploymentwake.FromTitleMain, deploymentwake.TargetMain
		text = prompts.RenderDeploymentFailureMain(prompts.DeploymentFailure{Language: answerLanguage(string(s.botLang(ctx))), TodoID: cfg.Main, Batch: f.Batch, Stage: f.Stage, Log: f.Log, PRs: f.PRs, Summary: f.Summary})
	} else {
		if f.TodoID == "" {
			return "unowned", nil
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return "", err
		}
		task, ok := s.todoNow(string(f.TodoID))
		if !ok || task.DoneAt != nil || task.CancelledAt != nil {
			return "unowned", nil
		}
		if !slices.ContainsFunc(task.Agents, func(a TodoAgent) bool {
			return a.MachineID == machine && a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
		}) {
			return "unowned", nil
		}
		if to = s.effectiveSupervisor(ctx, cfg, task); to == "" {
			return "unowned", nil
		}
		from, fromTitle, route = task.ID, task.Title, task.ID
		text = prompts.RenderDeploymentFailure(prompts.DeploymentFailure{Language: answerLanguage(string(s.botLang(ctx))), TodoID: task.ID, Batch: f.Batch, Stage: f.Stage, Log: f.Log, PRs: f.PRs, Summary: f.Summary})
	}
	identity, _ := json.Marshal(deploymentwake.IdentityParts(machine, route, f.Fingerprint))
	sum := sha256.Sum256(identity)
	key := hex.EncodeToString(sum[:])
	msg := relayMsg{From: from, FromTitle: fromTitle, Tool: "deployment_failure", Text: text, At: now, OnceID: "deployment-" + key}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return "", errors.New("the relay queue cannot be read")
	}
	if at, seen := b.st.DeploymentFailures[key]; seen && now.Sub(at) < 24*time.Hour {
		b.mu.Unlock()
		return "duplicate", nil
	}
	prevSeen, prevQueue := b.st.DeploymentFailures, b.st.Queue
	b.st.DeploymentFailures = maps.Clone(prevSeen)
	if b.st.DeploymentFailures == nil {
		b.st.DeploymentFailures = map[string]time.Time{}
	}
	for id, at := range b.st.DeploymentFailures {
		if now.Sub(at) >= 24*time.Hour {
			delete(b.st.DeploymentFailures, id)
		}
	}
	b.st.DeploymentFailures[key] = now
	msg.OnceID += "-" + now.Format("20060102T150405.000000000")
	msg.QueuedAt, msg.Depth = now, len(prevQueue[to])+1
	b.st.Queue = maps.Clone(prevQueue)
	b.st.Queue[to] = append(slices.Clone(prevQueue[to]), msg)
	if err := s.saveRelayLocked(); err != nil {
		b.st.DeploymentFailures, b.st.Queue = prevSeen, prevQueue
		b.mu.Unlock()
		return "", err
	}
	b.mu.Unlock()
	s.publish(ctx)
	s.drainIfIdle(ctx, s.directionMachine(ctx, cfg, to), to)
	return "queued", nil
}
