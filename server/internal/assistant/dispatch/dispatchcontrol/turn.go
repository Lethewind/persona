package dispatchcontrol

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	r "github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/proto"
)

// ShadowProject avoids an extra transcript read for followed sessions unless
// this project is opted in. Publication independently rechecks the setting.
func ShadowProject(ctx context.Context, store SettingStore, project string) bool {
	raw, err := ReadMode(ctx, store)
	if err != nil {
		return false
	}
	c, err := Parse([]byte(raw))
	return err == nil && c.Mode == "shadow" && (len(c.Projects) == 0 || slices.Contains(c.Projects, project))
}

// Only opaque, alphabetic fingerprints enter semantic grouping. Its counter
// normalizer must not erase numbers in paths, arguments or business results.
func fingerprint(parts ...string) string {
	return strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' {
			return c - '0' + 'g'
		}
		return c
	}, Digest(parts...))
}

type observation struct {
	event      r.StallEvent
	ref, round string
}

func (o observation) valid() bool { return o.ref != "" && o.round != "" }

func observed(use proto.Item, kind, key, result string) observation {
	ref := Digest(use.ID, use.ToolUseID)
	round := use.AssistantRound
	return observation{r.NewStallEvent(kind, key, key, result, false, ref).WithRound(round), ref, round}
}

// Turn processes a settled, bounded transcript. An unidentifiable or
// incomplete operation cannot confirm a match. No new model call is made.
func Turn(ctx context.Context, store any, id, project, machine, session string, since time.Time, items []proto.Item) (bool, error) {
	if id == "" || machine == "" || session == "" || since.IsZero() || len(items) == 0 || len(items) > 2048 {
		return false, nil
	}
	scope := Digest(id, machine, session, since.UTC().Format(time.RFC3339Nano))
	uses := map[string]proto.Item{}
	results := map[string]bool{}
	var previous observation
	var candidate *sample
	reset := func() { previous = observation{}; candidate = nil }
	push := func(o observation) {
		candidate = nil
		if previous.valid() && previous.round != o.round && previous.ref != o.ref {
			marks := r.MarkStalls([]r.StallEvent{previous.event, o.event})
			if len(marks) == 1 {
				m := marks[0]
				refs := []string{Digest(scope, previous.ref), Digest(scope, o.ref)}
				rounds := []string{Digest(scope, previous.round), Digest(scope, o.round)}
				failure := Digest(scope, m.Type(), m.Key())
				ev := r.EvaluateSignal(r.NewSignalInput().WithTodo(id).WithKind("stalled").WithStretchKey(refs[1]).WithFailure(failure).WithEvidence(refs...))
				if ev.Action() == r.ActionKeep && !ev.Escalate() {
					candidate = &sample{Trigger: ev.TriggerID(), Failure: failure, Signal: ev.Signal(), Pattern: m.Type(), Evidence: refs, Rounds: rounds, Proposal: ev.Action()}
				}
			}
		}
		previous = o
	}
	for _, it := range items {
		if it.TS.Before(since) {
			continue
		}
		if it.Kind == proto.KindThinking {
			continue
		}
		if it.Kind == proto.KindFold || it.FullSize != 0 || it.Stored != nil && !it.Stored.Complete || it.Withdrawn || it.RetiredSegment || it.ID == "" || it.Wake || it.Injected != nil {
			reset()
			clear(uses)
			continue
		}
		switch it.Kind {
		case proto.KindText:
			if it.Role == "user" {
				reset()
				clear(uses)
				continue
			}
			if it.Role != "assistant" || it.Narration {
				continue
			}
			if !validRound(it) || strings.TrimSpace(it.Text) == "" || counterOnly(it.Text) {
				reset()
				continue
			}
			push(observed(it, r.EventConclusion, fingerprint(strings.TrimSpace(it.Text)), ""))
		case proto.KindToolUse:
			if it.ToolUseID == "" || !validRound(it) || len(it.ToolInput) == 0 || len(it.ToolInput) > 8192 || !json.Valid(it.ToolInput) || rejectDuplicateGuardKeys(it.ToolInput) != nil {
				return false, nil
			}
			if _, ok := uses[it.ToolUseID]; ok || results[it.ToolUseID] {
				return false, nil
			}
			uses[it.ToolUseID] = it
		case proto.KindToolResult:
			use, ok := uses[it.ToolUseID]
			if !ok || results[it.ToolUseID] || it.Role != "user" {
				return false, nil
			}
			results[it.ToolUseID] = true
			delete(uses, it.ToolUseID)
			if !completeResult(it) || strings.TrimSpace(it.Text) == "" {
				reset()
				continue
			}
			switch use.ToolName {
			case "TodoWrite", "TaskUpdate":
				key, ok := activeCommitment(use, it)
				if !ok {
					reset()
					continue
				}
				push(observed(use, r.EventPromise, key, ""))
			case "report_to_supervisor", "mcp__persona__report_to_supervisor":
				var report struct {
					Kind, Text, Phase string
					Evidence          []string
					Step, Steps       int
					Wait              json.RawMessage `json:"wait_state"`
				}
				if !successful(it) || json.Unmarshal(use.ToolInput, &report) != nil || report.Kind != "progress" || report.Phase == "waiting" || len(report.Wait) > 0 || len(report.Evidence) > 0 || strings.TrimSpace(report.Text) == "" || counterOnly(report.Text) {
					reset()
					continue
				}
				push(observed(use, r.EventConclusion, fingerprint(report.Text, strconv.Itoa(report.Step), strconv.Itoa(report.Steps)), ""))
			case "Read", "Grep", "Glob", "Bash":
				if it.Outcome != nil && (it.Outcome.Git != nil || len(it.Outcome.Files) > 0 || it.Outcome.Patch != "") {
					reset()
					continue
				}
				if strings.TrimSpace(it.Text) == "" || counterOnly(it.Text) {
					reset()
					continue
				}
				var input map[string]json.RawMessage
				if json.Unmarshal(use.ToolInput, &input) != nil || !knownRead(use.ToolName, input) {
					reset()
					continue
				}
				raw, _ := json.Marshal(input)
				status := ""
				if it.Outcome != nil {
					status = it.Outcome.Status
					if it.Outcome.ExitCode != nil {
						status += strconv.Itoa(*it.Outcome.ExitCode)
					}
				}
				push(observed(use, r.EventAction, fingerprint(use.ToolName, string(raw)), fingerprint(it.Text, status, strconv.FormatBool(it.IsError))))
			default:
				// Includes waits, owner decisions, edits and unclassified operations.
				reset()
			}
		default:
			reset()
		}
	}
	if candidate == nil || len(uses) != 0 {
		return false, nil
	}
	return publish(ctx, store, id, project, *candidate)
}

func validRound(it proto.Item) bool {
	return it.Role == "assistant" && len(it.AssistantRound) == 64 && strings.Trim(it.AssistantRound, "0123456789abcdef") == ""
}
func completeResult(it proto.Item) bool {
	o := it.Outcome
	if o == nil {
		return true
	}
	return o.Persisted == nil && o.Tail == "" && !o.PatchCut && (o.Status == proto.OutcomeOK || o.Status == proto.OutcomeFailed || o.Status == proto.OutcomeNoMatch)
}

// A plan snapshot can repeat old entries. Require an explicit in-progress
// declaration in the matching call, and a successful resulting snapshot.
// Completion or a changed plan clears the pending pair before publication.
func activeCommitment(use, result proto.Item) (string, bool) {
	p := result.PlanSnapshot
	if !successful(result) || p == nil || p.Total != len(p.Items) || p.Total == 0 {
		return "", false
	}
	var in struct {
		TaskID string `json:"taskId"`
		Status string
		Todos  []struct{ Content, Status string }
	}
	if json.Unmarshal(use.ToolInput, &in) != nil {
		return "", false
	}
	var key string
	for _, step := range p.Items {
		if step.Status != proto.PlanSnapshotItemStatusInProgress {
			continue
		}
		if key != "" || step.ID == "" || strings.TrimSpace(step.Subject) == "" {
			return "", false
		}
		switch use.ToolName {
		case "TaskUpdate":
			if in.Status != "in_progress" || in.TaskID == "" || string(step.ID) != "task:"+in.TaskID {
				return "", false
			}
		case "TodoWrite":
			idx, err := strconv.Atoi(strings.TrimPrefix(string(step.ID), "todo:"))
			if err != nil || idx < 0 || idx >= len(in.Todos) || in.Todos[idx].Status != "in_progress" || in.Todos[idx].Content != step.Subject {
				return "", false
			}
		}
		snapshot, _ := json.Marshal(p)
		key = fingerprint(string(step.ID), string(snapshot))
	}
	return key, key != ""
}

func successful(it proto.Item) bool {
	return !it.IsError && (it.Outcome == nil || it.Outcome.Status == proto.OutcomeOK)
}

// Unknown commands may be waiting or writing even if they print the same output.
func knownRead(name string, input map[string]json.RawMessage) bool {
	field := map[string]string{"Bash": "command", "Read": "file_path", "Grep": "pattern", "Glob": "pattern"}[name]
	var arg string
	if json.Unmarshal(input[field], &arg) != nil || strings.TrimSpace(arg) == "" {
		return false
	}
	if name != "Bash" {
		return true
	}
	if strings.ContainsAny(arg, ";&|<>$`\\\n\r") || strings.Contains(arg, "--pre") {
		return false
	}
	switch strings.Fields(arg)[0] {
	case "grep", "rg", "cat", "head", "tail", "ls", "wc", "stat":
		return !strings.Contains(arg, " -f") && !strings.Contains(arg, "--follow")
	}
	return false
}
