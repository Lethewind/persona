package botguard

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

const policyKey = "bot/policy"

// Only the data a receiver needs. Neither the secret nor a visitor's grants
// enter the projection. The manager always checks the saved pairing again.
type policy struct {
	App        string          `json:"app"`
	Generation int64           `json:"generation"`
	Owner      string          `json:"owner"`
	Chat       string          `json:"chat"`
	Pair       string          `json:"pair"`
	Groups     map[string]bool `json:"groups"`
	Visitors   map[string]bool `json:"visitors"`
}

type settings struct {
	Enabled bool   `json:"enabled"`
	App     string `json:"app_id"`
	Owner   *struct {
		ID   string    `json:"open_id"`
		Chat string    `json:"chat_id"`
		At   time.Time `json:"at"`
	} `json:"owner"`
	Groups []struct {
		ID      string `json:"chat_id"`
		Mention bool   `json:"require_owner_mention"`
	} `json:"topic_chats"`
	Access struct {
		Allowed []struct {
			ID string `json:"id"`
		} `json:"allowed_chats"`
		Blocked []struct {
			ID string `json:"id"`
		} `json:"blocked_chats"`
	} `json:"group_access"`
}

func (s settings) project(gen int64) policy {
	p := policy{App: s.App, Generation: gen, Groups: map[string]bool{}, Visitors: map[string]bool{}}
	if !s.Enabled || s.Owner == nil {
		return p
	}
	p.Owner, p.Chat, p.Pair = s.Owner.ID, s.Owner.Chat, s.Owner.At.UTC().Format(time.RFC3339Nano)
	for _, g := range s.Groups {
		p.Groups[g.ID] = g.Mention
	}
	for _, g := range s.Access.Allowed {
		p.Visitors[g.ID] = true
	}
	for _, g := range s.Access.Blocked {
		delete(p.Visitors, g.ID)
		delete(p.Groups, g.ID)
	}
	return p
}

func readPolicy(ctx context.Context, store syncsucc.SettingReader, key string, hold *capabilitywire.Hold) (policy, error) {
	st, ok := store.(interface {
		SettingWithTenure(context.Context, string, string, any) (capabilitywire.Tenure, error)
	})
	if !ok || hold == nil {
		return policy{}, capabilitywire.ErrNotOwner
	}
	var s settings
	now, err := st.SettingWithTenure(ctx, key, hold.Capability, &s)
	if err != nil {
		return policy{}, err
	}
	if now != hold.Tenure {
		return policy{}, capabilitywire.ErrNotOwner
	}
	return s.project(now.Generation), nil
}

// Publish writes the current policy to the verified installation's active run.
func Publish(ctx context.Context, store syncsucc.SettingReader, key string, hold *capabilitywire.Hold, rec extension.Record, run string) error {
	p, err := readPolicy(ctx, store, key, hold)
	if err != nil {
		return err
	}
	backend, ok := store.(syncsucc.Backend)
	if !ok || rec.ID != string(hold.Tenure.Extension) {
		return capabilitywire.ErrNotOwner
	}
	h, err := syncsucc.Open(backend, rec, run)
	if err != nil {
		return err
	}
	res, err := h.RecordsGet(ctx, wire.RecordsGetParams{Collection: "chat", Keys: []string{policyKey}})
	if err != nil {
		return err
	}
	if len(res.Results) != 1 {
		return errors.New("missing policy record result")
	}
	var rev int64
	if r := res.Results[0].Record; r != nil {
		rev, err = strconv.ParseInt(r.Revision, 10, 64)
		if err != nil {
			return err
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	op, err := ext.RecordPut("chat", policyKey, rev, []byte(policyKey), raw)
	if err != nil {
		return err
	}
	_, err = h.RecordsCommit(ctx, wire.RecordsCommitParams{Ops: []wire.RecordOperation{op}})
	return err
}

// Accept checks the host's pairing for a private press or an owner message.
// Only a verified process supplies the platform attestation. It may never
// choose a conversation or attach a legacy thread alias.
func Accept(ctx context.Context, store syncsucc.SettingReader, key string, hold *capabilitywire.Hold, m *channel.Message) error {
	p, err := readPolicy(ctx, store, key, hold)
	if err != nil {
		return err
	}
	if p.Owner == "" || p.Chat == "" || p.App == "" {
		return capabilitywire.ErrNotOwner
	}
	if m == nil {
		return nil
	}
	if !m.VerifiedOwner() || m.TargetOverride != nil || m.Thread != "" {
		return capabilitywire.ErrNotOwner
	}
	switch m.ChatKind {
	case channel.ChatKindDirect:
		if m.ChatID == p.Chat && m.TopicID == "" {
			return nil
		}
	case channel.ChatKindGroup, channel.ChatKindTopic:
		if _, ok := p.Groups[m.ChatID]; ok && m.ChatID != p.Chat && (m.ChatKind == channel.ChatKindTopic) == (m.TopicID != "") {
			return nil
		}
	}
	return capabilitywire.ErrNotOwner
}
