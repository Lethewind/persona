package ai

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
)

// Only configured pairs get a budget. Routing, credential rotation and client
// reconstruction must not give a provider another minute's worth of requests.
var modelBudgets sync.Map // [2]string{provider, normalized model} -> *modelBudget

type modelBudget struct {
	mu     sync.Mutex
	active int
	starts []time.Time
}

// One admission belongs to one Chat. Hold its slot through the entire stream,
// charging each outbound attempt (including compatibility retries) against RPM.
type modelAdmission struct {
	limit  aiwire.ModelLimit
	budget *modelBudget
	next   http.RoundTripper
}

func admissionFor(cfg Config) *modelAdmission {
	limit := cfg.ModelLimit
	if limit.Provider == "" || (limit.RPM <= 0 && limit.MaxConcurrent <= 0) ||
		normalizeGateModel(limit.Model) != normalizeGateModel(cfg.Model) {
		return nil
	}
	return &modelAdmission{limit: limit}
}

func (a *modelAdmission) acquire(ctx context.Context) error {
	key := [2]string{a.limit.Provider, normalizeGateModel(a.limit.Model)}
	v, _ := modelBudgets.LoadOrStore(key, &modelBudget{})
	b := v.(*modelBudget)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	at := now()
	if rpm := a.limit.RPM; rpm > 0 {
		cutoff := at.Add(-time.Minute)
		for len(b.starts) > 0 && !b.starts[0].After(cutoff) {
			b.starts = b.starts[1:]
		}
		if len(b.starts) >= rpm {
			return &PausedError{Pause{Reason: ReasonBusy, Until: b.starts[len(b.starts)-rpm].Add(time.Minute)}}
		}
	}
	if a.budget == nil {
		if maxActive := a.limit.MaxConcurrent; maxActive > 0 && b.active >= maxActive {
			return &PausedError{Pause{Reason: ReasonBusy, Until: at}}
		}
		b.active++
		a.budget = b
	}
	if a.limit.RPM > 0 {
		b.starts = append(b.starts, at)
	}
	return nil
}

func (a *modelAdmission) release() {
	if b := a.budget; b != nil {
		b.mu.Lock()
		b.active--
		b.mu.Unlock()
	}
}

func (a *modelAdmission) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := a.acquire(req.Context()); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	if a.next == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return a.next.RoundTrip(req)
}
