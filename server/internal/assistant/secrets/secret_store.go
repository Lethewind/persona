package secrets

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// secretStoreErrMessage maps structured, non-secret SecretError codes from StoreSecret to clear actionable messages
// without ever forwarding raw op/provider error text.
func secretStoreErrMessage(err error, fallback string, committed bool) string {
	var se *extmgr.SecretError
	if !errors.As(err, &se) {
		return fallback
	}
	suffix := "; nothing was written"
	if committed {
		suffix = "; check item metadata before retrying"
	}
	switch se.Code {
	case "authorization_required":
		return "1Password CLI authorization for the resident extension process is required before this write; no desktop prompt was triggered by the store check. On the configured computer open Settings › Extensions › 1Password › Connection, click Check again and approve the 1Password prompt, then retry the secret store operation" + suffix
	case "locked", "not_signed_in":
		return "1Password on the resident computer is locked or op is not authorized; unlock 1Password and re-authorize op in Settings › Extensions › 1Password › Connection before retrying (no desktop prompt was triggered)" + suffix
	case "op_missing":
		return "1Password CLI (op) is not installed on the configured resident computer" + suffix
	case "offline":
		return "the configured 1Password computer is offline" + suffix
	case "not_found":
		return "the target 1Password vault or item was not found; check vault/item IDs with `personad tool onepassword_vaults` or `personad tool onepassword_search`" + suffix
	case "rate_limited":
		return "1Password rate limit reached; wait before retrying" + suffix
	case "refused":
		return "1Password refused this storage target (passkeys, attachments, unsupported section, or item changed)" + suffix
	}
	return fallback
}

// secretStoreErrResult preserves structured proto.ToolError* kinds alongside the fixed non-secret message so
// `personad tool secret_store` returns accurate exit codes (unavailable / rate_limited / failed).
func secretStoreErrResult(err error, fallback string, committed bool) proto.ToolResult {
	msg := secretStoreErrMessage(err, fallback, committed)
	var se *extmgr.SecretError
	if errors.As(err, &se) {
		switch se.Code {
		case "authorization_required", "locked", "not_signed_in", "op_missing", "offline":
			return proto.ErrorResult(proto.ToolErrorUnavailable, msg, 0)
		case "rate_limited":
			return proto.ErrorResult(proto.ToolErrorRateLimited, msg, 0)
		}
	}
	return proto.TextResult(msg, true)
}

type secretStorage interface {
	SecretProviderOf(string) (extension.SecretProvider, bool)
	StoreSecret(context.Context, extension.SecretProvider, wire.SecretStoreParams, string) (wire.SecretStoreResult, error)
}
type storePending struct {
	target               wire.SecretStoreTarget
	provider             extension.SecretProvider
	machine, session, by string
	until                time.Time
}

// Approvals are the 1Password writes the user approved on a card and the Agent has yet to commit, by the key the
// provider prepared for each: one commit each, from the session that asked, within two minutes, at most 128 at a time.
type Approvals struct {
	mu      sync.Mutex
	pending map[string]storePending
}

// Tool arguments hold metadata or sealed bytes, never paths or plaintext. Source files are CLI-local.
type storeToolArgs struct {
	Phase  string                 `json:"phase"`
	Target wire.SecretStoreTarget `json:"target"`
	KeyID  string                 `json:"key_id,omitempty"`
	Sealed string                 `json:"sealed,omitempty"`
}

func decodeStore(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return errors.New("invalid secret storage request")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid secret storage request")
	}
	return nil
}

// secretStoreSessionProbeBudget bounds live presence and inventory reads after
// a hub cache miss. A timeout is uncertainty, never proof of absence.
const secretStoreSessionProbeBudget = 8 * time.Second

func localCallerRow(machine, session string) proto.Session {
	return proto.Session{MachineID: machine, SessionID: session}
}

// matchSessionID finds the rows that name id as their primary id or a machine-known alias (prefixes never), and how
// many there are. Archived and deleted rows count: an alias of a conversation the archive or the deletion ledger holds
// names that conversation, and must never fall through to a live probe that cannot tell it from a primary id.
func matchSessionID(list []proto.Session, id string) (proto.Session, int) {
	if id == "" {
		return proto.Session{}, 0
	}
	var match proto.Session
	matches := 0
	for _, row := range list {
		if proto.SessionNamesID(row, id) {
			match = row
			matches++
		}
	}
	return match, matches
}

// resolveUnlistedSession resolves a caller the assistant did not vouch for. A row the machine lists under the caller's
// id or one of its aliases resolves to that row's primary id, so the ledgers and the guest check see the conversation
// itself rather than an alias; an archived, deleted or ambiguous one is refused outright. A node attestation covers a
// locally verified process whose session is hidden by the display filter or has not reached the hub yet, so for it an
// unreadable list is no refusal. Otherwise an id no list names passes only from the hub's exact cache: the live probe
// decides absence, and a live hit without a row is uncertainty. Every positive path passes the deletion and archive
// ledgers (Host.VerifySession).
func (c *Component) resolveUnlistedSession(ctx context.Context, machine, session string, attested bool) (proto.Session, bool, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, secretStoreSessionProbeBudget)
	defer cancel()
	id, assume := session, attested
	list, err := c.host.Sessions(probeCtx, machine)
	if err != nil && !attested {
		return proto.Session{}, false, true
	}
	if match, n := matchSessionID(list, session); err == nil && n > 0 {
		if n > 1 || match.Archived || match.IsDeleted() {
			return proto.Session{}, false, false
		}
		id, assume = match.SessionID, true
	}
	row, found, absent, err := c.host.VerifySession(probeCtx, machine, id, assume)
	if err != nil || (!found && !absent && !assume) {
		return proto.Session{}, false, true
	}
	return row, found, false
}

// resolveCallerSession applies the assistant, node-attested and live fallbacks.
// uncertain is true only when presence could not be established; a false known
// result with uncertain false is an authoritative absence.
func (c *Component) resolveCallerSession(ctx context.Context, machine, session string, asAssistant bool) (row proto.Session, known, uncertain bool) {
	if session == "" {
		return proto.Session{}, false, false
	}
	if asAssistant && c.host.AssistantCaller(ctx, machine, session) {
		if r, ok := c.host.Session(ctx, machine, session); ok {
			row = r
		}
		return row, true, false
	}
	attested := assistantwire.VerifiedSecretStoreCaller(ctx, session)
	return c.resolveUnlistedSession(ctx, machine, session, attested)
}

// Store is the secret_store tool, which machine's session (an Agent's, or the assistant's own conversation when
// asAssistant) calls with raw: prepare puts the target on a card and, once a device the hub vouched for approved it,
// has the provider prepare the one write; commit hands the provider the sealed fields of that write and answers only
// the fields' op:// references.
func (c *Component) Store(ctx context.Context, machine, session string, raw json.RawMessage, asAssistant bool) proto.ToolResult {
	bad := func(msg string) proto.ToolResult { return proto.TextResult(msg, true) }
	if len(raw) > wire.SecretStoreSealedMost*2 {
		return bad("secret storage request too large")
	}
	var a storeToolArgs
	if decodeStore(raw, &a) != nil || a.Target.Validate() != nil {
		return bad("invalid secret storage metadata; use personad tool secret_store --from-file with field files")
	}
	hs, ok := c.host.Refs().(secretStorage)
	if !ok || !c.host.Hello(ctx).SecretHandoffGate || !c.host.KnowsMachine(machine) {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "secret storage is unavailable on this manager or computer", 0)
	}
	row, known, uncertain := c.resolveCallerSession(ctx, machine, session, asAssistant)
	if uncertain {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "could not verify the local Agent session right now; retry in a moment; nothing was written", 0)
	}
	if !known {
		return bad("secret storage requires a known local Agent session")
	}
	// Both the id the caller gave and the row's primary id: a guest's session reached under an alias is still a guest's.
	for _, id := range slices.Compact([]string{session, cmp.Or(row.SessionID, session)}) {
		guest, err := c.host.IsGuestSession(ctx, machine, id)
		if err != nil {
			return proto.ErrorResult(proto.ToolErrorUnavailable, "could not verify the session's guest status right now; retry in a moment; nothing was written", 0)
		}
		if guest {
			return bad("secret storage is unavailable in this session")
		}
	}
	prov, on := hs.SecretProviderOf("op://store/target/field")
	if !on {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "no enabled op secret provider", 0)
	}
	in := wire.SecretStoreParams{Phase: a.Phase, Target: a.Target, Machine: machine, Session: session, KeyID: a.KeyID, Sealed: a.Sealed}
	by := ""
	switch a.Phase {
	case "prepare":
		if a.KeyID != "" || len(a.Sealed) != 0 {
			return bad("invalid secret storage preparation")
		}
		in.Phase = "describe"
		desc, err := hs.StoreSecret(ctx, prov, in, "")
		if err != nil {
			return secretStoreErrResult(err, "could not describe the secret storage target", false)
		}
		if desc.Target.Validate() != nil {
			return bad("could not describe the secret storage target")
		}
		in.Target = desc.Target
		agent := strings.TrimSpace(row.Title)
		if agent == "" {
			agent = session
		}
		vaultLabel := desc.VaultName + " (" + in.Target.Vault + ")"
		itemLabel := in.Target.Title
		if in.Target.Item != "" {
			itemLabel += " (" + in.Target.Item + ")"
		}
		l := c.host.Lang(ctx)
		operation := i18n.T(l, "assistant-secret_store."+in.Target.Operation)
		input := proto.SecretHandoffInput{Agent: agent, MachineName: c.host.MachineName(machine), StoreOperation: in.Target.Operation, Prompt: i18n.T(l, "assistant-secret_store.note")}
		for _, f := range in.Target.Fields {
			input.Variables = append(input.Variables, proto.SecretHandoffVariable{Name: f.Name, Provider: prov.Extension, ProviderName: prov.Name, Title: operation + " › " + vaultLabel + " › " + itemLabel})
		}
		cardRaw, _ := json.Marshal(input)
		now := time.Now().UTC()
		ix := proto.Interaction{ID: "ix_" + randomHex(12), MachineID: machine, SessionID: session, SessionTitle: row.Title, Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, ToolTitle: i18n.T(l, "assistant-secret_store.title"), ToolInput: cardRaw,
			Summary: i18n.T(l, "assistant-secret_store.summary", i18n.Args{"agent": agent, "machine": c.host.MachineName(machine), "operation": operation, "item": itemLabel, "vault": vaultLabel, "count": len(in.Target.Fields)}), CreatedAt: now, ExpiresAt: now.Add(c.host.OwnerCardMaxWait()), SeenTTLSeconds: secondsCeil(c.host.HandoffCardWait())}
		r, err := c.host.AskSecretForm(ctx, ix)
		approver, vouched := c.host.HandoffApprover(ix.ID)
		if err != nil {
			return proto.ErrorResult(proto.ToolErrorUnanswered, "secret storage approval interrupted; nothing was written", 0)
		}
		if !vouched || !proto.SecretHandoffApproves(r) || time.Now().After(ix.ExpiresAt) {
			kind := proto.ToolErrorDeclined
			if !proto.SecretHandoffDeclines(r) && time.Now().After(ix.ExpiresAt) {
				kind = proto.ToolErrorUnanswered
			}
			return proto.ErrorResult(kind, "secret storage was not explicitly approved on its card; nothing was written", 0)
		}
		by = "device:" + approver
		in.Phase = "prepare"
		out, err := hs.StoreSecret(ctx, prov, in, by)
		if err != nil {
			return secretStoreErrResult(err, "secret storage preparation failed", false)
		}
		if out.KeyID == "" || out.Key == "" {
			return bad("secret storage preparation failed")
		}
		// A node cannot substitute a target after the card was approved.
		before, _ := json.Marshal(in.Target)
		after, _ := json.Marshal(out.Target)
		if !bytes.Equal(before, after) {
			return bad("secret storage target changed after approval")
		}
		book := c.book
		book.mu.Lock()
		defer book.mu.Unlock()
		if book.pending == nil {
			book.pending = map[string]storePending{}
		}
		for id, p := range book.pending {
			if time.Now().After(p.until) {
				delete(book.pending, id)
			}
		}
		if len(book.pending) >= 128 {
			return bad("too many pending secret writes")
		}
		book.pending[out.KeyID] = storePending{in.Target, prov, machine, session, by, time.Now().Add(2 * time.Minute)}
		b, _ := json.Marshal(out)
		return proto.TextResult(string(b), false)
	case "commit":
		book := c.book
		book.mu.Lock()
		p, found := book.pending[a.KeyID]
		// Another session cannot consume or invalidate the owner's pending operation.
		if found && p.machine == machine && p.session == session {
			delete(book.pending, a.KeyID)
		} else {
			found = false
		}
		book.mu.Unlock()
		before, _ := json.Marshal(a.Target)
		after, _ := json.Marshal(p.target)
		if !found || time.Now().After(p.until) || p.provider != prov || !bytes.Equal(before, after) || len(a.Sealed) == 0 || len(a.Sealed) > wire.SecretStoreSealedMost {
			return bad("secret storage approval is gone, changed or expired; nothing was written")
		}
		out, err := hs.StoreSecret(ctx, prov, in, p.by)
		if err != nil {
			return secretStoreErrResult(err, "secret storage failed; check item metadata before retrying", true)
		}
		// No arbitrary provider response can become a tool answer.
		refs := map[string]string{}
		var deleted []string
		for _, f := range p.target.Fields {
			if f.Delete {
				deleted = append(deleted, f.Name)
				continue
			}
			ref := out.References[f.Name]
			if scheme, valid := extension.ReferenceScheme(ref); !valid || scheme != "op" {
				return bad("secret storage completed without valid field references; do not retry blindly")
			}
			refs[f.Name] = ref
		}
		ans := map[string]any{"references": refs}
		if len(deleted) > 0 {
			ans["deleted"] = deleted
		}
		b, _ := json.Marshal(ans)
		return proto.TextResult(string(b), false)
	default:
		return bad("use personad tool secret_store --from-file; internal phase must be prepare or commit")
	}
}
