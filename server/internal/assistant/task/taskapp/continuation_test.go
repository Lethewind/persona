package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestContinuationReleasesOnlyTheStoppedLinks(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	reused := NewAgentLink("box", "reused", now, "")
	relinked := NewAgentLink("box", "relinked", now, "")
	old := NewAgentLink("box", "old", now.Add(32*time.Nanosecond), "/work")
	stopped := AgentLinks{reused, relinked, old}
	data, err := json.Marshal(stopped)
	if err != nil || strings.Contains(string(data), "/work") {
		t.Fatalf("stored identities = %s, %v", data, err)
	}
	stopped = nil
	if err := json.Unmarshal(data, &stopped); err != nil {
		t.Fatal(err)
	}
	relinked.key.LinkedAt = now.Add(time.Second)
	old.key.LinkedAt = now // storage precision
	current := AgentLinks{reused, relinked, old, NewAgentLink("other", "old", now, "")}
	if got := stopped.Replaced(current, reused.MachineID(), reused.SessionID()); !slices.Equal(got, AgentLinks{old}) {
		t.Fatalf("expected only the original stopped link, got %+v", got)
	}
}

type releaseFailure struct {
	sessions []string
	err      error
}

func (f *releaseFailure) ReleaseTodoAgent(_ context.Context, _, _, session string, _ time.Time) error {
	f.sessions = append(f.sessions, session)
	if session == "second" {
		return f.err
	}
	return nil
}

func TestContinuationPublishesOnlyCommittedReleases(t *testing.T) {
	now := time.Now().UTC()
	links := AgentLinks{
		NewAgentLink("box", "first", now, "/one"),
		NewAgentLink("box", "second", now, "/two"),
		NewAgentLink("box", "third", now, "/three"),
	}
	store := &releaseFailure{err: errors.New("release failed")}
	r := NewReplacement(links)
	r.Release(t.Context(), store, "task", links, "box", "replacement", now.Add(time.Second))
	if !slices.Equal(store.sessions, []string{"first", "second"}) || !slices.Equal(r.Released(), links[:1]) {
		t.Fatalf("release calls %v, published %+v", store.sessions, r.Released())
	}
	var drained []string
	err := r.Finish(t.Context(), func(_ context.Context, _, cwd string) { drained = append(drained, cwd) })
	if !errors.Is(err, store.err) || !r.ReleaseFailed() || !slices.Equal(drained, []string{"/one"}) {
		t.Fatalf("drained %v, err %v", drained, err)
	}
}

func TestContinuationDeliveryWriteFailureLogged(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, state := range []string{"accepted", "rejected", "unknown"} {
		var log string
		record := func(write context.Context, id, machine, session, agent, status, detail string) (assistantwire.TodoContextHandoff, error) {
			if _, ok := write.Deadline(); !ok || write.Err() != nil {
				t.Fatal("expected an independent, bounded write")
			}
			if id != "handoff_test" || machine != "box" || session != "target" || agent != "codex" || status != state || detail != "detail" {
				t.Fatalf("wrong handoff arguments: %q %q %q %q %q %q", id, machine, session, agent, status, detail)
			}
			return assistantwire.TodoContextHandoff{}, errors.New("injected delivery error")
		}
		RecordPlannedHandoff(ctx, time.Second, "todo_test", "handoff_test", "box", "target", "codex", state, "detail",
			record, func(format string, args ...any) { log = fmt.Sprintf(format, args...) })
		if !strings.Contains(log, "todo_test: record "+state+" handoff handoff_test: injected delivery error") {
			t.Fatalf("missing %s delivery error: %s", state, log)
		}
	}
}

func TestContinuationActivationRechecksBothLinks(t *testing.T) {
	now := time.Now().UTC()
	old := NewAgentLink("box", "old", now, "")
	next := NewAgentLink("box", "next", now.Add(time.Second), "")
	stopped := AgentLinks{old}
	current := AgentLinks{old, next}
	changed := errors.New("changed membership")
	release := func(_ context.Context, _ string, links AgentLinks, at time.Time, checks ...func() bool) error {
		if !slices.Equal(links, stopped) || !at.Equal(next.key.LinkedAt) || !checks[0]() {
			t.Fatalf("unexpected release: %+v at %v", links, at)
		}
		for i := range current {
			before := current[i]
			current[i].key.LinkedAt = now.Add(time.Minute)
			if checks[0]() {
				t.Errorf("release permitted after relinking %q", before.SessionID())
			}
			current[i] = before
		}
		return changed
	}
	err := stopped.SettleActivation(t.Context(), "task", next, true, func() AgentLinks { return current }, changed, release)
	if !errors.Is(err, changed) {
		t.Fatalf("expected membership conflict, got %v", err)
	}
}
