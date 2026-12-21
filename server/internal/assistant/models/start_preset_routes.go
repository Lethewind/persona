package models

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
)

// StartPresetRoutes: GET /api/v1/assistant/worker-presets?machine=<id> lists the Agent presets (the active model
// profile's tiers) a task can start with on that computer: the presets whose launcher the machine has, each with its
// launcher, model, effort, description and whether its launcher is unavailable now. An extension granted the
// assistant.start_defaults hub scope reads it to name the presets of its start defaults; the list is read-only and never
// carries credentials.
func (c *Component) StartPresetRoutes() {
	c.host.Handle("GET /api/v1/assistant/worker-presets", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		machine := r.URL.Query().Get("machine")
		m, ok := c.host.MachineByName(ctx, machine)
		if !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		out, err := c.MachinePresets(ctx, m.ID, "") // by id: the rest of the manager addresses machines so, not by name or ssh alias
		if err != nil {
			apierr.Write(w, http.StatusBadGateway, err)
			return
		}
		raw, _ := json.Marshal(map[string]any{"presets": out})
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	})
}

// MachinePresets are the Agent presets machine (an id) can start in host ("": its own launcher list): the profile in
// use's tiers whose launcher it has (PickerTiers), each marked unavailable while its launcher's latest check says it
// does not work. GET /api/v1/assistant/worker-presets lists them, and Agents read them before starting one
// (PresetsOn, agent_presets.go: dispatch_read's overview, a2a_sessions).
func (c *Component) MachinePresets(ctx context.Context, machine, host string) ([]WorkerPreset, error) {
	launchers, err := c.PickerLaunchersOn(ctx, machine, host)
	if err != nil {
		return nil, err
	}
	_, tiers := c.PickerTiers(ctx, machine, launchers)
	out := make([]WorkerPreset, 0, len(tiers))
	for _, t := range tiers {
		_, unavailable := c.LauncherUnusableFor(ctx, machine, t.Launcher, cmp.Or(t.ResolvedModel, t.Model))
		out = append(out, WorkerPreset{
			Name: t.Name, Launcher: t.Launcher, Model: t.Model, ResolvedModel: t.ResolvedModel,
			Effort: t.Effort, ResolvedEffort: t.ResolvedEffort, Speed: t.Speed, FallbackModels: t.FallbackModels,
			Description: t.Description, Unavailable: unavailable,
		})
	}
	return out, nil
}

// WorkerPreset is one row of GET /api/v1/assistant/worker-presets.
type WorkerPreset struct {
	Name           string   `json:"name"`
	Launcher       string   `json:"launcher"`
	Model          string   `json:"model,omitempty"`
	ResolvedModel  string   `json:"resolved_model,omitempty"`
	Effort         string   `json:"effort,omitempty"`
	ResolvedEffort string   `json:"resolved_effort,omitempty"`
	Speed          string   `json:"speed,omitempty"`
	FallbackModels []string `json:"fallback_models,omitempty"`
	Description    string   `json:"description,omitempty"`
	// Unavailable: the launcher's latest check says it does not work right now (for example a usage limit with a
	// reset still ahead); absent check results leave it false, so an unchecked preset is offered.
	Unavailable bool `json:"unavailable,omitempty"`
}

// Runs is what preset p runs on, in a line (ModelTier.Runs without a permission mode, which Agent-started Agents do
// not take from a tier).
func (p WorkerPreset) Runs() string {
	run := ModelTier{Launcher: p.Launcher, Model: cmp.Or(p.Model, p.ResolvedModel), Effort: cmp.Or(p.Effort, p.ResolvedEffort), Speed: p.Speed}.Runs()
	if len(p.FallbackModels) > 0 {
		run += " (fallback: " + strings.Join(p.FallbackModels, " / ") + ")"
	}
	return run
}
