package tooltelemetry

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

const mainBudgetFreshness = 90 * time.Second

type mainBudgetCache struct {
	mu      sync.Mutex
	current mainBudgetObservation
}

type mainBudgetObservation struct {
	session       string
	revision      string
	seenAt        time.Time
	client        assistantwire.SOTAClientBudget
	sceneAware    bool
	tools         []proto.Tool
	language      string
	advertisement *assistantwire.CapabilityBudgetAdvertisement
}

func validBudgetObservation(client *assistantwire.SOTAClientBudget) bool {
	return client != nil && client.Client.Valid() && client.BudgetBytes >= 0 && client.BudgetBytes <= 128_000
}

func (c *mainBudgetCache) observe(session, revision, lang string, client *assistantwire.SOTAClientBudget, sceneAware bool, tools []proto.Tool, full bool, now time.Time) {
	if session == "" || !validBudgetObservation(client) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	identity := *client
	identity.Advertised = nil
	same := c.current.session == session && c.current.revision == revision && c.current.client == identity && c.current.sceneAware == sceneAware
	if full {
		if !same {
			c.current = mainBudgetObservation{session: session, revision: revision, client: identity, sceneAware: sceneAware}
		}
		c.current.tools, c.current.language = slices.Clone(tools), lang
	} else if !same {
		return
	}
	c.current.seenAt = now
	if ad := client.Advertised; ad != nil && ad.Session.String() == session && revision != "" && ad.Revision == revision {
		cap := toolfold.SOTADiscoveryBudget(client.BudgetBytes)
		if ad.UsedBytes >= 0 && ad.UsedBytes <= cap && ad.PromotedCount >= 0 && ad.PromotedCount <= 4096 {
			c.current.advertisement = &assistantwire.CapabilityBudgetAdvertisement{
				Revision: revision, UsedBytes: ad.UsedBytes, PromotedCount: ad.PromotedCount, RemainingBytes: cap - ad.UsedBytes,
			}
		}
	}
}

func (c *mainBudgetCache) get(session string, now time.Time) mainBudgetObservation {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session == "" || c.current.session != session || now.Sub(c.current.seenAt) > mainBudgetFreshness {
		return mainBudgetObservation{}
	}
	return c.current
}

// ApplyMainSurface is the single-scene entry point for compact main discovery.
func (c *Component) ApplyMainSurface(ctx context.Context, reply map[string]any, visibility assistantwire.ToolVisibilityDecision,
	session, lang string, client *assistantwire.SOTAClientBudget, declared func(string) toolfold.Sensitivity) {
	c.applySOTASurface(ctx, toolfold.SceneMain, false, reply, visibility, session, lang, client, declared)
}

// ApplySOTASurface prepares the scene's manager-authorized candidates and loading preferences.
// The MCP connection owns Portable normalization and the shared byte decision.
func (c *Component) ApplySOTASurface(ctx context.Context, scene toolfold.Scene, reply map[string]any, visibility assistantwire.ToolVisibilityDecision,
	session, lang string, client *assistantwire.SOTAClientBudget, declared func(string) toolfold.Sensitivity) {
	c.applySOTASurface(ctx, scene, true, reply, visibility, session, lang, client, declared)
}

func (c *Component) applySOTASurface(ctx context.Context, scene toolfold.Scene, sceneAware bool, reply map[string]any, visibility assistantwire.ToolVisibilityDecision,
	session, lang string, client *assistantwire.SOTAClientBudget, declared func(string) toolfold.Sensitivity) {
	if c.toolBudgets != nil {
		if b := settings.SOTAToolBudgets(c.toolBudgets(ctx)); b != nil {
			reply["sota_budgets"] = b
		}
	}
	if !scene.SupportsSOTASurface() {
		return
	}
	revision, _ := reply["revision"].(string)
	tools, full := reply["tools"].([]proto.Tool)
	if !full {
		if scene == toolfold.SceneMain && reply["unchanged"] == true {
			c.budget.observe(session, revision, lang, client, sceneAware, nil, false, time.Now())
		}
		return
	}
	if sceneAware {
		tools = foldadapt.Surface(scene, tools, lang, visibility.Denylist...)
		reply["sota_scene"] = scene.Name()
	} else {
		tools = foldadapt.MainSurface(tools, lang, visibility.Denylist...)
	}
	p, err := c.readPins(ctx)
	if err != nil && !errors.Is(err, errDatabaseUnavailable) {
		c.logf("capability pinning: read compact surface: %v", err)
	}
	// The compact surface advertises the canonical task_* tools. Attribute pins saved under the
	// legacy todo_* names to them so an upgraded owner's choice keeps working at runtime.
	p = p.canonicalTaskPins()
	var hints []assistantwire.SOTALoadingHint
	for _, tool := range tools {
		mode := p.mode(capabilityKey{assistantwire.CapabilityTool, tool.Name}, scene)
		locked := toolfold.SOTASensitivityOf(tool.Name, declared) == toolfold.SensitivityHigh
		if mode == assistantwire.CapabilityPinDefault && !locked {
			continue
		}
		if mode == assistantwire.CapabilityPinDefault {
			mode = "" // omit the default for a lock-only entry
		}
		hints = append(hints, assistantwire.SOTALoadingHint{Name: tool.Name, Requested: mode, Locked: locked})
	}
	reply["tools"], reply["sota_surface"], reply["folding"] = tools, true, true
	if len(hints) > 0 {
		reply["sota_loading"] = hints
	}
	if scene == toolfold.SceneMain {
		c.budget.observe(session, revision, lang, client, sceneAware, tools, true, time.Now())
	}
}
