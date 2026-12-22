package imessage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
)

// Wire error codes the built-in reader returned on the node's connector.* RPCs (persona server/internal/proto:
// CodeNoPermission and CodeNoChat). The package's node program answers with the same codes so the manager's
// existing mapping and the parity goldens stay unchanged.
const (
	codeNoPermission = "no_permission"
	codeNoChat       = "no_chat"
)

// NewReader builds the production Mac reader: the current user's home (the node runs the program as the owner),
// the start way the node reports for its privacy attribution (PERSONA_NODE_VIA; launchd when the node did not
// set it), and the program macOS attributes the node's Full Disk Access grant to (PERSONA_NODE_PRIVACY_PROGRAM,
// set on darwin by the node). Tests construct Reader directly against the synthetic fixture.
func NewReader() *Reader {
	home, _ := os.UserHomeDir()
	via := os.Getenv("PERSONA_NODE_VIA")
	if via == "" {
		via = "launchd"
	}
	return &Reader{Home: home, Via: via, Executable: os.Getenv("PERSONA_NODE_PRIVACY_PROGRAM")}
}

// Serve answers the connector.* RPCs on this computer with r: the same method set, parameter rules and JSON shapes
// as the built-in module's serveLocalConnector at the commit pinned in ../../port.json. mac says whether this
// program runs on a Mac (the node only starts the darwin build there, but the in-process tests pass it explicitly).
//
// The three failures the manager acts on are *ext.Error with the built-in wire codes; the no-permission message is
// the reader's own status sentence (the same Chinese guide text the built-in list carries). Every other error is
// returned as the reader produced it, so the ext layer encodes it like any program error.
func Serve(ctx context.Context, r *Reader, mac bool, method string, params json.RawMessage) (any, error) {
	var p struct {
		ID     string `json:"id"`
		Chat   string `json:"chat"`
		Before string `json:"before"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
		Query  string `json:"query"`
		Days   int    `json:"days"` // connector.changes: where the first page starts; connector.search: how far back
		Keep   string `json:"keep"` // contacts (default) | all
	}
	if raw := bytes.TrimSpace(params); len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &ext.Error{Message: "invalid parameters"}
		}
	}
	if method == imessagewire.MethodList {
		list := []imessagewire.ReaderEntry{}
		if mac {
			list = append(list, imessagewire.ReaderEntry{ID: imessagewire.ReaderID(ID), ReaderStatus: r.Status(ctx)})
		}
		return map[string]any{"connectors": list}, nil
	}
	switch method {
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
	default:
		return nil, &ext.Error{Message: "unknown method " + method}
	}
	if p.ID != ID || !mac {
		return nil, &ext.Error{Message: "no connector " + p.ID + " on this machine"}
	}
	if p.Days <= 0 {
		p.Days = 30 // the first page of changes: a month back
		if method == imessagewire.MethodSearch {
			p.Days = 365
		}
	} else if p.Days > 36500 {
		p.Days = 36500
	}
	since := time.Now().AddDate(0, 0, -p.Days)
	var res any
	var err error
	switch method {
	case imessagewire.MethodChats: // keep is empty for the app's own view: every conversation
		res, err = r.Chats(ctx, p.Limit, p.Before, p.Keep)
	case imessagewire.MethodOlder:
		res, err = r.Messages(ctx, p.Chat, p.Limit, p.Before, p.Keep)
	case imessagewire.MethodChanges:
		res, err = r.Changes(ctx, p.Cursor, p.Limit, since, p.Keep)
	case imessagewire.MethodSearch:
		var hits []Hit
		hits, err = r.Search(ctx, p.Query, p.Limit, since, p.Keep)
		res = map[string]any{"hits": hits}
	}
	switch {
	case errors.Is(err, ErrNoPermission):
		return nil, &ext.Error{Code: codeNoPermission, Message: string(r.Status(ctx).Error)}
	case errors.Is(err, ErrNoChat):
		return nil, &ext.Error{Code: codeNoChat, Message: "no such conversation"}
	case err != nil:
		return nil, err
	}
	return res, nil
}
