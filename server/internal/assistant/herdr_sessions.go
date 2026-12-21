package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// Blocked named herdr sessions (#14898): per computer, named herdr sessions (`herdr --session <name>`) kept out of
// Persona (internal/devices herdrsessions.go). Same get / add / remove flow as agents.hidden_dirs and
// agents.blocked_claude_dirs: every change waits for user approval and offers rollback.

// HerdrSessions is where each computer's named herdr sessions and blocked list are kept (internal/devices.Devices).
type HerdrSessions interface {
	HerdrSessions(ctx context.Context, id string) (proto.HerdrSessionsState, error)
	EditBlockedHerdrSessions(ctx context.Context, id string, edit func([]string) ([]string, error)) ([]string, error)
}

func (s *Service) blockedHerdrSessionsSetting() ownSetting {
	return ownSetting{
		Setting: settings.BlockedHerdrSessionsEntry(),
		get:     s.getBlockedHerdrSessions,
		change:  s.changeBlockedHerdrSessions,
	}
}

func (s *Service) getBlockedHerdrSessions(ctx context.Context) (string, error) {
	if s.herdrSessions == nil {
		return "No machines.", nil
	}
	var b strings.Builder
	for _, m := range s.strictFleetMachines() {
		st, err := s.herdrSessions.HerdrSessions(ctx, m.ID)
		if err != nil {
			return "", err
		}
		b.WriteString(settings.FormatBlockedHerdrMachine(m.ID, m.Name, st))
	}
	if b.Len() == 0 {
		return "No machines.", nil
	}
	return b.String(), nil
}

func (s *Service) changeBlockedHerdrSessions(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
	if s.herdrSessions == nil {
		return nil, errors.New("blocked herdr sessions are kept with the computers, and this manager carries none")
	}
	machine, rawSession, err := settings.ParseBlockedHerdrInput(action, v)
	if err != nil {
		return nil, err
	}
	m, ok := s.fleetMachine(strings.TrimSpace(machine))
	if !ok {
		return nil, fmt.Errorf("no machine %q", machine)
	}
	session, ok := proto.CleanHerdrSessionName(rawSession)
	if !ok {
		return nil, fmt.Errorf("bad herdr session name %q: letters, digits, '-', '_' and '.' only (not default or persona-*)", rawSession)
	}
	st, err := s.herdrSessions.HerdrSessions(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	plan, err := settings.PlanBlockedHerdrChange(action, m.ID, m.Name, session, st.Blocked)
	if err != nil || plan == nil {
		return nil, err
	}
	if plan.Noop() != "" {
		return &ownChange{summary: plan.Noop()}, nil
	}
	ch := &ownChange{
		summary:  plan.Summary(),
		cardText: plan.CardText,
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.herdrSessions.EditBlockedHerdrSessions(ctx, m.ID, plan.Edit); err != nil {
				return "", err
			}
			return plan.Applied(), nil
		},
	}
	if s.confirmedFleetMachine(ctx, m.ID) {
		ch.reversible = &reversibleSetting{
			before: plan.Before(), after: plan.After(), restoreArgs: plan.RestoreArgs(),
			customSave: func(ctx context.Context) (string, error) {
				if _, err := s.herdrSessions.EditBlockedHerdrSessions(ctx, m.ID, plan.CheckedEdit); err != nil {
					return "", err
				}
				return plan.Applied(), nil
			},
		}
	}
	return ch, nil
}
