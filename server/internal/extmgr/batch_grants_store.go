package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/connector"
)

// batchGrantsKey is the manager settings key holding persisted WritePolicy batch approvals.
const batchGrantsKey = "connector_write_policy_batches"

// settingBatchGrantStore persists active WritePolicy batch grants in the manager's settings table, mirroring
// settingRuleStore (chat_rules_store.go). Corrupt entries are skipped per element and a missing database is skipped
// gracefully so startup never blocks or breaks in-memory batch state.
type settingBatchGrantStore struct {
	h  *Manager
	mu sync.Mutex
}

var _ connector.BatchGrantStore = (*settingBatchGrantStore)(nil)

func (s *settingBatchGrantStore) Load(ctx context.Context) ([]connector.PersistedBatchGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == nil || s.h.store == nil {
		return nil, nil
	}
	var raw json.RawMessage
	if _, err := s.h.store.Setting(ctx, batchGrantsKey, &raw); err != nil {
		s.h.logf("write policy batches: read %s: %v", batchGrantsKey, err)
		return nil, fmt.Errorf("read %s: %w", batchGrantsKey, err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		s.h.logf("write policy batches: %s is not a list (%v): ignored", batchGrantsKey, err)
		return nil, nil
	}
	out := make([]connector.PersistedBatchGrant, 0, len(elements))
	for i, elem := range elements {
		var g *connector.PersistedBatchGrant
		err := json.Unmarshal(elem, &g)
		if err == nil && g == nil {
			err = errors.New("null")
		}
		if err != nil {
			s.h.logf("write policy batches: element %d of %s is malformed (%v): skipped", i, batchGrantsKey, err)
			continue
		}
		out = append(out, *g)
	}
	return out, nil
}

func (s *settingBatchGrantStore) Save(ctx context.Context, grants []connector.PersistedBatchGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h == nil || s.h.store == nil {
		return nil
	}
	if grants == nil {
		grants = []connector.PersistedBatchGrant{}
	}
	if err := s.h.store.PutSetting(ctx, batchGrantsKey, grants); err != nil {
		s.h.logf("write policy batches: save %s: %v", batchGrantsKey, err)
		return err
	}
	return nil
}
