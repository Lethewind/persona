package bot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// policy is a single host-written snapshot in this installation's records.
// An empty owner in a valid snapshot is an explicit unpair.
type policy struct {
	App        string          `json:"app"`
	Generation int64           `json:"generation"`
	Owner      string          `json:"owner"`
	Chat       string          `json:"chat"`
	Pair       string          `json:"pair"`
	Groups     map[string]bool `json:"groups"` // chat -> owner must mention
	Visitors   map[string]bool `json:"visitors"`
}

var errPolicy = errors.New("bot policy missing or stale")

func (s *Service) policy(ctx context.Context) (policy, error) {
	const key = "bot/policy"
	var p policy
	if s.cfg.records == nil {
		return p, errPolicy
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{key}})
	if err != nil {
		return p, err
	}
	if len(res.Results) != 1 || res.Results[0].Key != key || !res.Results[0].Found || res.Results[0].Record == nil {
		return p, errPolicy
	}
	raw, err := ext.StorageValue(res.Results[0].Record.DataB64)
	if err != nil || json.Unmarshal(raw, &p) != nil || p.App != s.cfg.appID || p.Generation <= 0 || p.Owner != "" && (p.Chat == "" || p.Pair == "") {
		return p, errPolicy
	}
	return p, nil
}

type visitorSource struct {
	Message, Chat, Sender, Pair string
	Generation                  int64
}

func visitorKey(id string) string { return fmt.Sprintf("visitor/%x", sha256.Sum256([]byte(id))) }
func (s *Service) visitor(ctx context.Context, id string) (visitorSource, error) {
	var v visitorSource
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{visitorKey(id)}})
	if err != nil {
		return v, err
	}
	if len(res.Results) != 1 {
		return v, errPolicy
	}
	record := res.Results[0].Record
	if record == nil {
		return v, nil
	}
	raw, err := ext.StorageValue(record.DataB64)
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(raw, &v)
	return v, err
}

// Remember the destination before handing the question to the host. A
// redelivery may repeat the same evidence but cannot change it.
func (s *Service) keepVisitor(ctx context.Context, who policy, m wire.ChannelMessage) error {
	v := visitorSource{m.ID, m.ChatID, m.Guest.SenderID, who.Pair, who.Generation}
	old, err := s.visitor(ctx, m.ID)
	if err != nil || old == v {
		return err
	}
	if old.Message != "" {
		return errPolicy
	}
	key := visitorKey(m.ID)
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	op, err := ext.RecordPut(receiptCollection, key, 0, []byte(key), raw)
	if err != nil {
		return err
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: []wire.RecordOperation{op}})
	return err
}
