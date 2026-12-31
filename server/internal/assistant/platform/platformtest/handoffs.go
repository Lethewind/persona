package platformtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Handoffs stores delivery records independently of the agent link writer,
// so a test can fail the link and still observe the recorded delivery.
type Handoffs struct {
	mu                 sync.Mutex
	rows               map[string]db.TodoContextHandoffRow
	byOp               map[string]string
	accepted           string
	failUpdateDelivery error
}

func NewHandoffs(accepted string, failUpdateDelivery error) *Handoffs {
	return &Handoffs{
		rows: make(map[string]db.TodoContextHandoffRow), byOp: make(map[string]string),
		accepted: accepted, failUpdateDelivery: failUpdateDelivery,
	}
}

func (f *Handoffs) CreateTodoContextHandoff(_ context.Context, r db.TodoContextHandoffRow) (*db.TodoContextHandoffRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	opKey := r.TodoID + "|" + r.OperationID
	if id, exists := f.byOp[opKey]; exists {
		cp := f.rows[id]
		return &cp, false, nil
	}
	f.rows[r.ID] = r
	f.byOp[opKey] = r.ID
	cp := r
	return &cp, true, nil
}

func (f *Handoffs) UpdateTodoContextHandoffDelivery(_ context.Context, id, targetMachine, targetSession, targetAgent, deliveryStatus, deliveryError string, at time.Time) (*db.TodoContextHandoffRow, error) {
	if f.failUpdateDelivery != nil {
		return nil, f.failUpdateDelivery
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return nil, errors.New("not found")
	}
	if targetMachine != "" {
		r.TargetMachine = targetMachine
	}
	if targetSession != "" {
		r.TargetSession = targetSession
	}
	if targetAgent != "" {
		r.TargetAgent = targetAgent
	}
	r.DeliveryStatus = deliveryStatus
	r.DeliveryError = deliveryError
	r.UpdatedAt = at
	if deliveryStatus == f.accepted && r.DeliveredAt == nil {
		r.DeliveredAt = &at
	}
	f.rows[id] = r
	cp := r
	return &cp, nil
}

func (f *Handoffs) GetTodoContextHandoff(_ context.Context, id string) (*db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.rows[id]; ok {
		cp := r
		return &cp, nil
	}
	return nil, nil
}

func (f *Handoffs) GetTodoContextHandoffByOperation(_ context.Context, todoID, operationID string) (*db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.byOp[todoID+"|"+operationID]; ok {
		cp := f.rows[id]
		return &cp, nil
	}
	return nil, nil
}

func (f *Handoffs) ListTodoContextHandoffs(_ context.Context, todoID string) ([]db.TodoContextHandoffRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []db.TodoContextHandoffRow
	for _, r := range f.rows {
		if r.TodoID == todoID {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.TodoContextHandoffRow) int {
		if byTime := b.CreatedAt.Compare(a.CreatedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out, nil
}
