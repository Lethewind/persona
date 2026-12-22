package rulebooks

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/factbooks"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The managed rulebook calls an extension makes (docs/assistant/rulebooks.md), relayed by the extension manager after
// it checked the extension's live grant (assistantwire.EntriesReader / EntriesWriter). The assistant holds the rest:
// only type rule entries of a rulebook the owner set up (no other memory), the writer (the owner on the extension's
// app screen, or a conversation of the rulebook's writer roles) and the atomic ledger write.

// entriesWriteRawEntry carries an entry's wire bytes untouched until the
// write boundary decodes them through AssistantEntry.UnmarshalJSONStrict.
// It is a named opaque type instead of a json.RawMessage struct field, which
// the wire-type ratchet counts as a raw-json weak type.
type entriesWriteRawEntry json.RawMessage

// UnmarshalJSON keeps the entry's bytes verbatim for the separate strict pass.
func (e *entriesWriteRawEntry) UnmarshalJSON(data []byte) error {
	*e = entriesWriteRawEntry(append([]byte(nil), data...))
	return nil
}

// entriesWriteRawParams is the strict-decoding shape of the entries.write
// envelope: Entry stays raw so AssistantEntry.UnmarshalJSONStrict can vet it on
// its own, because the outer decoder's DisallowUnknownFields cannot cross the
// custom UnmarshalJSON.
//
// keep in sync with assistantwire.EntriesWriteParams
type entriesWriteRawParams struct {
	Entry          entriesWriteRawEntry          `json:"entry"`
	OwnerUIToken   string                        `json:"owner_ui_token,omitempty"`
	CallerSession  string                        `json:"caller_session,omitempty"`
	ReplaceIDs     []assistantwire.LedgerEntryID `json:"replace_ids,omitempty"`
	ExpectedHeadID assistantwire.LedgerEntryID   `json:"expected_head_id,omitempty"`
	IdempotencyKey string                        `json:"idempotency_key,omitempty"`
}

// Request answers the managed rulebook calls; false for any other method.
func (c *Component) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	switch method {
	case assistantwire.MethodAssistantRulebooksList:
		var p assistantwire.RulebooksListParams
		if err := strictParams(method, params, &p); err != nil {
			return nil, true, err
		}
		if id := assistantwire.EntriesReader(ctx); id != "" {
			if allowed, _ := c.host.EntriesReadAccess(id); !allowed {
				return nil, true, rulebookDenied(method, extwire.ScopeAssistantEntriesRead)
			}
		}
		return assistantwire.RulebooksListResult{Rulebooks: c.LoadRulebooks(ctx), Factbooks: c.loadFactbooks(ctx)}, true, nil
	case assistantwire.MethodAssistantEntriesWrite:
		// The entry bytes are decoded apart from the envelope: the outer
		// decoder's DisallowUnknownFields cannot cross AssistantEntry's custom
		// UnmarshalJSON, so the entry gets its own strict decode and an unknown
		// field inside it fails the write instead of being silently dropped.
		var raw entriesWriteRawParams
		if err := strictParams(method, params, &raw); err != nil {
			return nil, true, err
		}
		p := assistantwire.EntriesWriteParams{
			OwnerUIToken:   raw.OwnerUIToken,
			CallerSession:  raw.CallerSession,
			ReplaceIDs:     raw.ReplaceIDs,
			ExpectedHeadID: raw.ExpectedHeadID,
			IdempotencyKey: raw.IdempotencyKey,
		}
		if len(raw.Entry) > 0 {
			if err := p.Entry.UnmarshalJSONStrict([]byte(raw.Entry)); err != nil {
				return nil, true, conversationsInvalid(method, err.Error())
			}
		}
		out, err := c.writeRulebookEntry(ctx, p, time.Now())
		return out, true, err
	case assistantwire.MethodAssistantEntriesWithdraw:
		var p assistantwire.EntriesWithdrawParams
		if err := strictParams(method, params, &p); err != nil {
			return nil, true, err
		}
		out, err := c.withdrawRulebookEntry(ctx, p)
		return out, true, err
	}
	return nil, false, nil
}

type managedEntriesStore interface {
	AssistantEntry(context.Context, string) (proto.AssistantEntry, error)
	WriteAssistantManagedEntry(context.Context, db.ManagedEntryWrite) (db.ManagedEntryWritten, error)
}

func (c *Component) managedEntriesDB() managedEntriesStore {
	st, _ := c.host.Store().(managedEntriesStore)
	return st
}

// rulebookWriter is who makes a managed write: the extension, and whether the owner made it on its app screen, or the
// conversation whose writer role the hub checked (session).
type rulebookWriter struct {
	extension string
	owner     bool
	session   string
}

// rulebookWriterFor checks that the write may be made to cfg: by the owner on the extension's app screen (the
// extension manager spent the owner token, and the rulebook takes writes from the app), or for a conversation of one
// of cfg's writer roles.
func (c *Component) rulebookWriterFor(ctx context.Context, method string, cfg assistantwire.RulebookConfig, callerSession string) (rulebookWriter, error) {
	ext, owner := assistantwire.EntriesWriter(ctx)
	if ext == "" {
		return rulebookWriter{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
	}
	if owner && cfg.Writers.AppUI {
		return rulebookWriter{extension: ext, owner: true}, nil
	}
	if c.rulebookWriterRole(ctx, cfg, callerSession) {
		return rulebookWriter{extension: ext, session: strings.TrimSpace(callerSession)}, nil
	}
	return rulebookWriter{}, &rpc.Error{Code: "permission_denied", Message: method + ": rulebook " + cfg.Slug + " takes this write only from the owner on the app screen or a conversation of its writer roles"}
}

// rulebookWriterRole says whether conversation session (its id, or machine/id) holds one of cfg's writer roles: main is
// the main conversation; leader any leader; leader:<x> the leader whose conversation id or direction project is x.
func (c *Component) rulebookWriterRole(ctx context.Context, cfg assistantwire.RulebookConfig, session string) bool {
	session = strings.TrimSpace(session)
	if i := strings.LastIndex(session, "/"); i >= 0 {
		session = session[i+1:]
	}
	if session == "" {
		return false
	}
	main := c.host.MainConversation(ctx)
	leader := c.host.IsLeader(ctx, session)
	for _, role := range cfg.Writers.Roles {
		switch {
		case role == "main":
			if main != "" && session == main {
				return true
			}
		case role == "leader":
			if leader {
				return true
			}
		case strings.HasPrefix(role, "leader:") && leader:
			want := strings.TrimPrefix(role, "leader:")
			if want == session {
				return true
			}
			if p, _ := c.host.DirectionProject(ctx, session); p != "" && p == want {
				return true
			}
		}
	}
	return false
}

// WriterCheck says whether conversation holds one of the writer roles of the rulebook slug names, which the
// owner set up (assistantwire.MethodRulebookWriterCheck). The extension manager's write gate asks it before letting a
// connector action whose only effect is that rulebook's ledger run without a card; the write itself is checked again
// when the extension relays it (rulebookWriterFor). Fails closed.
func (c *Component) WriterCheck(ctx context.Context, slug, conversation string) bool {
	slug, conversation = strings.TrimSpace(slug), strings.TrimSpace(conversation)
	if slug == "" || conversation == "" {
		return false
	}
	cfg, ok := c.rulebook(ctx, slug)
	return ok && c.rulebookWriterRole(ctx, cfg, conversation)
}

// managedRule is the rulebook e belongs to, when it is a rule of a rulebook the owner set up (the write scope
// reaches no other entry).
func (c *Component) managedRule(ctx context.Context, method string, e proto.AssistantEntry) (assistantwire.RulebookConfig, error) {
	if e.Type != "rule" || e.Rule == nil || strings.TrimSpace(e.Rule.Rulebook) == "" {
		return assistantwire.RulebookConfig{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
	}
	cfg, ok := c.rulebook(ctx, e.Rule.Rulebook)
	if !ok {
		return cfg, &rpc.Error{Code: "permission_denied", Message: method + ": rulebook " + e.Rule.Rulebook + " is not set up (assistant.rulebooks)"}
	}
	return cfg, nil
}

func (c *Component) writeRulebookEntry(ctx context.Context, p assistantwire.EntriesWriteParams, now time.Time) (assistantwire.EntriesWriteResult, error) {
	const method = assistantwire.MethodAssistantEntriesWrite
	st := c.managedEntriesDB()
	if st == nil {
		return assistantwire.EntriesWriteResult{}, errors.New("entries require the manager database")
	}
	e := p.Entry
	e.Type = proto.AssistantEntryType(strings.TrimSpace(string(e.Type)))
	e.Text = strings.TrimSpace(e.Text)
	// A typed fact part is the managed factbook path (factbooks_rpc.go); the rule path below keeps the rulebook
	// writer-role and owner-screen authorization unchanged.
	if e.Fact != nil {
		return c.writeFactbookEntry(ctx, p, now)
	}
	if e.Rule != nil {
		rule := *e.Rule
		rule.Rulebook, rule.Key, rule.Group = strings.TrimSpace(rule.Rulebook), strings.TrimSpace(rule.Key), strings.TrimSpace(rule.Group)
		e.Rule = &rule
	}
	cfg, err := c.managedRule(ctx, method, e)
	if err != nil {
		return assistantwire.EntriesWriteResult{}, err
	}
	w, err := c.rulebookWriterFor(ctx, method, cfg, p.CallerSession)
	if err != nil {
		return assistantwire.EntriesWriteResult{}, err
	}
	if e.Status == "" {
		e.Status = "active"
	}
	if e.Status != "active" {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "a write is active; withdraw with assistant.entries.withdraw")
	}
	if e.Decision != nil {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "a rule has no decision fields")
	}
	if !e.ExpiresAt.IsZero() && !e.ExpiresAt.After(now) {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, "expires_at is in the past")
	}
	personal := false
	replace := ledgerIDs(p.ReplaceIDs)
	for _, id := range append([]string{e.Supersedes}, replace...) {
		if id == "" {
			continue
		}
		old, err := st.AssistantEntry(ctx, id)
		if errors.Is(err, db.ErrEntryNotFound) {
			return assistantwire.EntriesWriteResult{}, &rpc.Error{Code: "not_found", Message: method + ": no entry " + id}
		}
		if err != nil {
			return assistantwire.EntriesWriteResult{}, err
		}
		if old.Type != "rule" || old.Rule == nil || old.Rule.Rulebook != cfg.Slug {
			return assistantwire.EntriesWriteResult{}, rulebookDenied(method, extwire.ScopeAssistantEntriesWrite)
		}
		personal = personal || id == e.Supersedes && old.Scope.Personal // a personal rule's successor stays personal
	}
	e.ID = proto.AssistantEntryID(rulebookRecordID("write", w.extension, p.IdempotencyKey))
	e.At = time.Time{}
	e.Scope = rulebookScope(cfg, e.Scope)
	e.Scope.Personal = e.Scope.Personal || personal
	c.stampRulebookWriter(&e, w, e.Text)
	if err := validManagedEntry(e); err != nil {
		return assistantwire.EntriesWriteResult{}, conversationsInvalid(method, err.Error())
	}
	idemKey := strings.TrimSpace(p.IdempotencyKey)
	op := rulebookStagedOp{
		Format:         rulebookOpFormat,
		Action:         "write",
		Slug:           cfg.Slug,
		Extension:      w.extension,
		Session:        w.session,
		IdempotencyKey: idemKey,
		Entry:          e,
		Replace:        p.ReplaceIDs,
		ExpectedHead:   p.ExpectedHeadID,
	}
	opPayload, err := encodeRulebookStagedOp(op)
	if err != nil {
		return assistantwire.EntriesWriteResult{}, err
	}
	var lineage assistantwire.ProvenanceLineageID
	if idemKey != "" {
		lineage = assistantwire.ProvenanceLineageID("rulebook:write:" + string(e.ID))
	}
	pStore, _ := provenance.StoreOf(c.host.Store())
	var res assistantwire.EntriesWriteResult
	err = provenance.WithArtifactLock(pStore, rulebookArtifactID(cfg.Slug), func() error {
		// Check idempotency BEFORE provenance staging so retries never create duplicate staged entries.
		if idemKey != "" {
			if prev, lookupErr := st.AssistantEntry(ctx, string(e.ID)); lookupErr == nil {
				if prev.Rule == nil || prev.Rule.Rulebook != cfg.Slug {
					return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another rulebook"}
				}
				var replaced []string
				for _, rid := range replace {
					if _, doneErr := st.AssistantEntry(ctx, db.RetirementID(string(prev.ID), rid)); doneErr == nil {
						replaced = append(replaced, rid)
					}
				}
				id := assistantwire.LedgerEntryID(prev.ID)
				res = assistantwire.EntriesWriteResult{Entry: prev, ID: id, HeadID: id, ReplacedIDs: wireLedgerIDs(replaced), Deduplicated: true}
				return nil
			} else if !errors.Is(lookupErr, db.ErrEntryNotFound) {
				return lookupErr
			}
		}
		if err := c.guardRulebookProvenanceLocked(ctx, method, cfg, w, op, opPayload, lineage); err != nil {
			return err
		}
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{Entry: e, ReplaceIDs: replace, ExpectedHeadID: strings.TrimSpace(string(p.ExpectedHeadID))})
		if err != nil {
			return managedEntryWriteErr(method, err)
		}
		if out.Deduplicated && (out.Entry.Rule == nil || out.Entry.Rule.Rulebook != cfg.Slug) {
			return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another rulebook"}
		}
		if !out.Deduplicated {
			c.recordRulebookProvenanceLocked(ctx, cfg, w, now, "rulebook write")
			c.rulebookChanged(string(out.Entry.ID), string(out.Entry.ID), "active", cfg.Slug, out.Entry.Scope.Personal)
			for _, id := range out.ReplacedIDs {
				c.rulebookChanged(id, db.RetirementID(string(out.Entry.ID), id), "superseded", cfg.Slug, out.Entry.Scope.Personal)
			}
		}
		id := assistantwire.LedgerEntryID(out.Entry.ID)
		res = assistantwire.EntriesWriteResult{Entry: out.Entry, ID: id, HeadID: id, ReplacedIDs: wireLedgerIDs(out.ReplacedIDs), Deduplicated: out.Deduplicated}
		return nil
	})
	return res, err
}

func (c *Component) withdrawRulebookEntry(ctx context.Context, p assistantwire.EntriesWithdrawParams) (assistantwire.EntriesWithdrawResult, error) {
	const method = assistantwire.MethodAssistantEntriesWithdraw
	st := c.managedEntriesDB()
	if st == nil {
		return assistantwire.EntriesWithdrawResult{}, errors.New("entries require the manager database")
	}
	id := strings.TrimSpace(string(p.ID))
	p.Status, p.Reason = assistantwire.EntryWithdrawStatus(strings.TrimSpace(string(p.Status))), strings.TrimSpace(p.Reason)
	if id == "" || p.Reason == "" || !p.Status.Valid() {
		return assistantwire.EntriesWithdrawResult{}, conversationsInvalid(method, "id, reason and status superseded or wrong are required")
	}
	target, err := st.AssistantEntry(ctx, id)
	if errors.Is(err, db.ErrEntryNotFound) {
		return assistantwire.EntriesWithdrawResult{}, &rpc.Error{Code: "not_found", Message: method + ": no entry " + id}
	}
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	// A managed factbook entry follows the fact withdrawal policy (factbooks_rpc.go); legacy type=fact entries
	// without a Fact part fall through to managedRule and are refused as before.
	if target.Fact != nil {
		return c.withdrawFactbookEntry(ctx, p, target)
	}
	cfg, err := c.managedRule(ctx, method, target)
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	w, err := c.rulebookWriterFor(ctx, method, cfg, p.CallerSession)
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	rule := *target.Rule
	rule.SupersedeNote = p.Reason
	rec := target
	rec.Rule = &rule
	rec.ID = proto.AssistantEntryID(rulebookRecordID("withdraw", w.extension, p.IdempotencyKey))
	rec.Supersedes = string(target.ID)
	rec.Status = proto.AssistantEntryStatus(p.Status)
	rec.At = time.Time{}
	rec.ExpiresAt = time.Time{}
	rec.ExtID = ""
	c.stampRulebookWriter(&rec, w, p.Reason)
	if err := validManagedEntry(rec); err != nil {
		return assistantwire.EntriesWithdrawResult{}, conversationsInvalid(method, err.Error())
	}
	idemKey := strings.TrimSpace(p.IdempotencyKey)
	op := rulebookStagedOp{
		Format:         rulebookOpFormat,
		Action:         "withdraw",
		Slug:           cfg.Slug,
		Extension:      w.extension,
		Session:        w.session,
		IdempotencyKey: idemKey,
		Entry:          rec,
		ExpectedHead:   p.ExpectedHeadID,
		TargetEntry:    assistantwire.LedgerEntryID(target.ID),
		WithdrawAs:     p.Status,
		Reason:         p.Reason,
	}
	opPayload, err := encodeRulebookStagedOp(op)
	if err != nil {
		return assistantwire.EntriesWithdrawResult{}, err
	}
	var lineage assistantwire.ProvenanceLineageID
	if idemKey != "" {
		lineage = assistantwire.ProvenanceLineageID("rulebook:withdraw:" + string(rec.ID))
	}
	pStore, _ := provenance.StoreOf(c.host.Store())
	var res assistantwire.EntriesWithdrawResult
	err = provenance.WithArtifactLock(pStore, rulebookArtifactID(cfg.Slug), func() error {
		// Check idempotency BEFORE provenance staging so retries never create duplicate staged entries.
		if idemKey != "" {
			if prev, lookupErr := st.AssistantEntry(ctx, string(rec.ID)); lookupErr == nil {
				if prev.Supersedes != string(target.ID) {
					return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another entry"}
				}
				rid := assistantwire.LedgerEntryID(prev.ID)
				res = assistantwire.EntriesWithdrawResult{Entry: prev, ID: rid, HeadID: rid}
				return nil
			} else if !errors.Is(lookupErr, db.ErrEntryNotFound) {
				return lookupErr
			}
		}
		if err := c.guardRulebookProvenanceLocked(ctx, method, cfg, w, op, opPayload, lineage); err != nil {
			return err
		}
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{Entry: rec, ExpectedHeadID: strings.TrimSpace(string(p.ExpectedHeadID))})
		if err != nil {
			return managedEntryWriteErr(method, err)
		}
		if out.Deduplicated && out.Entry.Supersedes != string(target.ID) {
			return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another entry"}
		}
		if !out.Deduplicated {
			c.recordRulebookProvenanceLocked(ctx, cfg, w, time.Now(), "rulebook withdraw")
			c.rulebookChanged(string(target.ID), string(out.Entry.ID), string(p.Status), cfg.Slug, out.Entry.Scope.Personal)
		}
		rid := assistantwire.LedgerEntryID(out.Entry.ID)
		res = assistantwire.EntriesWithdrawResult{Entry: out.Entry, ID: rid, HeadID: rid}
		return nil
	})
	return res, err
}

// stampRulebookWriter sets who wrote e: the owner's own words on the extension's screen (user, verbatim, its source the
// screen), or the extension's curation (enkeep, agent trust) that can never claim the owner's.
func (c *Component) stampRulebookWriter(e *proto.AssistantEntry, w rulebookWriter, words string) {
	if w.owner {
		e.By, e.Trust = "user", "user_verbatim"
		e.Source = proto.AssistantEntrySource{UI: w.extension}
		e.Quote = words
		e.RelayedVia = []string{}
		return
	}
	e.By, e.Trust = "enkeep", "agent"
	e.Source.UI = ""
	if w.session != "" { // the conversation whose writer role the hub checked: who wrote it, kept with the entry
		e.Source.Session = w.session
	}
}

// rulebookScope is the scope a rulebook's entry is stored with: the entry's own where it names one, else the rulebook's,
// executor assistant by default. Personal is kept when either says so.
func rulebookScope(cfg assistantwire.RulebookConfig, in proto.AssistantEntryScope) proto.AssistantEntryScope {
	out := in
	if out.Executor == "" {
		out.Executor = cfg.Scope.Executor
	}
	if out.Executor == "" {
		out.Executor = "assistant"
	}
	if len(out.Machine) == 0 {
		out.Machine = slices.Clone(cfg.Scope.Machine)
	}
	if len(out.Project) == 0 {
		out.Project = slices.Clone(cfg.Scope.Project)
	}
	out.Personal = out.Personal || cfg.Scope.Personal
	return out
}

// rulebookRecordID is a new rulebook entry's id: derived from the writing extension and its idempotency key, so a
// repeat finds the first write; random without a key.
func rulebookRecordID(kind, extension, key string) string {
	return managedRecordID("rulebook", kind, extension, key)
}

// managedRecordID is a new managed-book entry's id: derived from the book family (rulebook or factbook), the
// operation kind, the writing extension and its idempotency key, so a repeat finds the first write; random without a
// key. Distinct family/kind prefixes keep rule and fact idempotency namespaces apart.
func managedRecordID(family, kind, extension, key string) string {
	if key = strings.TrimSpace(key); key != "" {
		return entrySourceID(family, kind, extension, key)
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "entry_" + hex.EncodeToString(b)
}

// rulebookChanged tells subscribed extensions that entry id changed (record is the appended entry).
func (c *Component) rulebookChanged(id, record, status, rulebook string, personal bool) {
	c.rulebookViewChanged(rulebook) // its copy on a computer follows, debounced (rulebook_materialize.go)
	if err := c.host.EntriesChanged(assistantwire.AssistantEntriesChanged{ID: id, RecordID: record, Status: status, Rulebook: rulebook, Personal: personal}); err != nil {
		c.host.Logf("entries: change notification could not be delivered")
	}
}

const (
	rulebookSnapshotFormat = "rulebook_snapshot_v1"
	rulebookOpFormat       = "rulebook_op_v1"
)

type rulebookSnapshot struct {
	Format         string                 `json:"format"`
	Slug           string                 `json:"slug"`
	ActiveEntries  []proto.AssistantEntry `json:"active_entries"`
	ActiveMarkdown string                 `json:"active_markdown"`
}

type rulebookStagedOp struct {
	Format         string                            `json:"format"`
	Action         string                            `json:"action"`
	Slug           string                            `json:"slug"`
	Extension      string                            `json:"extension,omitempty"`
	Session        string                            `json:"session,omitempty"`
	IdempotencyKey string                            `json:"idempotency_key,omitempty"`
	Entry          proto.AssistantEntry              `json:"entry"`
	Replace        []assistantwire.LedgerEntryID     `json:"replace,omitempty"`
	ExpectedHead   assistantwire.LedgerEntryID       `json:"expected_head,omitempty"`
	TargetEntry    assistantwire.LedgerEntryID       `json:"target_entry,omitempty"`
	WithdrawAs     assistantwire.EntryWithdrawStatus `json:"withdraw_as,omitempty"`
	Reason         string                            `json:"reason,omitempty"`
}

func rulebookArtifactID(slug string) assistantwire.ProvenanceArtifactID {
	return assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindRulebook, "", slug)
}

func encodeRulebookStagedOp(op rulebookStagedOp) (string, error) {
	b, err := json.Marshal(op)
	return string(b), err
}

func (c *Component) buildRulebookSnapshot(ctx context.Context, cfg assistantwire.RulebookConfig, now time.Time) (string, error) {
	entries, err := c.Entries(ctx, cfg.Slug, true)
	if err != nil {
		return "", err
	}
	active := make([]proto.AssistantEntry, 0, len(entries))
	for _, e := range entries {
		if e.Rule != nil && e.Rule.Rulebook == cfg.Slug && Active(e, now) {
			active = append(active, e)
		}
	}
	slices.SortStableFunc(active, func(a, b proto.AssistantEntry) int {
		return cmp.Or(cmp.Compare(a.Rule.Key, b.Rule.Key), cmp.Compare(a.ID, b.ID))
	})
	rendered := Render(cfg, entries, now)
	b, err := json.Marshal(rulebookSnapshot{
		Format:         rulebookSnapshotFormat,
		Slug:           cfg.Slug,
		ActiveEntries:  active,
		ActiveMarkdown: rendered.ActiveMarkdown,
	})
	return string(b), err
}

func (c *Component) guardRulebookProvenanceLocked(ctx context.Context, method string, cfg assistantwire.RulebookConfig, w rulebookWriter, op rulebookStagedOp, proposed string, lineage assistantwire.ProvenanceLineageID) error {
	pStore, ok := provenance.StoreOf(c.host.Store())
	if !ok || w.owner {
		return nil
	}
	req := provenance.NewWriteRequest(
		assistantwire.ArtifactKindRulebook, "", cfg.Slug,
		assistantwire.ProvenanceSourceAgentProposal, proposed,
	).WithAuthor(w.extension).WithSessionRef(w.session).WithLineage(lineage)
	decision, err := provenance.GuardAutomatedWriteLocked(ctx, pStore, req, c.host.Logf)
	if err != nil {
		return err
	}
	if !decision.Allowed() {
		if op.Action == "withdraw" && lineage != "" {
			var existingOp rulebookStagedOp
			if json.Unmarshal([]byte(decision.Staged().ProposedContent), &existingOp) == nil &&
				existingOp.TargetEntry != "" && existingOp.TargetEntry != op.TargetEntry {
				return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": idempotency_key was used for another entry"}
			}
		}
		return &rpc.Error{
			Code:    "provenance_staged",
			Message: method + ": rulebook " + cfg.Slug + " is owner-pinned; write staged as " + string(decision.Staged().StageID),
		}
	}
	return nil
}

func (c *Component) recordRulebookProvenanceLocked(ctx context.Context, cfg assistantwire.RulebookConfig, w rulebookWriter, now time.Time, note string) {
	pStore, ok := provenance.StoreOf(c.host.Store())
	if !ok {
		return
	}
	content, err := c.buildRulebookSnapshot(ctx, cfg, now)
	if err != nil {
		c.host.Logf("provenance: build rulebook snapshot %s: %v", cfg.Slug, err)
		return
	}
	source := assistantwire.ProvenanceSourceAgentProposal
	author := w.extension
	if w.owner {
		source = assistantwire.ProvenanceSourceOwnerManual
		author = "owner"
	}
	req := provenance.NewWriteRequest(assistantwire.ArtifactKindRulebook, "", cfg.Slug, source, content).
		WithAuthor(author).WithSessionRef(w.session).WithNote(note)
	if _, err := provenance.RecordVersionLocked(ctx, pStore, req); err != nil {
		c.host.Logf("provenance: record rulebook %s: %v", cfg.Slug, err)
	}
}

func rulebookEntryFingerprint(e proto.AssistantEntry) string {
	var ruleCopy *proto.AssistantEntryRule
	if e.Rule != nil {
		r := *e.Rule
		r.SupersedeNote = ""
		ruleCopy = &r
	}
	var exp time.Time
	if !e.ExpiresAt.IsZero() {
		exp = e.ExpiresAt.UTC()
	}
	b, _ := json.Marshal(struct {
		Text      string                    `json:"text"`
		Category  []string                  `json:"category"`
		Tag       []string                  `json:"tag"`
		Scope     proto.AssistantEntryScope `json:"scope"`
		ExpiresAt time.Time                 `json:"expires_at"`
		Rule      *proto.AssistantEntryRule `json:"rule,omitempty"`
	}{
		Text:      e.Text,
		Category:  e.Category,
		Tag:       e.Tag,
		Scope:     e.Scope,
		ExpiresAt: exp,
		Rule:      ruleCopy,
	})
	return string(b)
}

// RestoreSnapshot handles both approved staged rulebook operations (rulebook_op_v1) and full
// historical snapshot rollbacks (rulebook_snapshot_v1). It reconciles assistant_entries first,
// synchronizes any materialized target view under views.pushing (updating views.sent so ViewLoop
// never reverts it), and returns the canonical rulebook_snapshot_v1 JSON for provenance recording.
func (c *Component) RestoreSnapshot(ctx context.Context, slug, payload string) (string, error) {
	cfg, ok := c.rulebook(ctx, slug)
	if !ok {
		return "", provenance.ErrNotFound
	}
	st := c.managedEntriesDB()
	if st == nil || c.entriesDB() == nil {
		return "", provenance.ErrUnavailable
	}
	var header struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal([]byte(payload), &header); err != nil || header.Format == "" {
		return "", provenance.ErrInvalidRequest
	}
	switch header.Format {
	case rulebookOpFormat:
		return c.applyStagedRulebookOp(ctx, cfg, st, payload)
	case rulebookSnapshotFormat:
		return c.restoreRulebookSnapshot(ctx, cfg, st, payload)
	default:
		return "", provenance.ErrInvalidRequest
	}
}

func (c *Component) applyStagedRulebookOp(ctx context.Context, cfg assistantwire.RulebookConfig, st managedEntriesStore, payload string) (string, error) {
	var op rulebookStagedOp
	if err := json.Unmarshal([]byte(payload), &op); err != nil || op.Slug != cfg.Slug {
		return "", provenance.ErrInvalidRequest
	}
	switch op.Action {
	case "write":
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{
			Entry:          op.Entry,
			ReplaceIDs:     ledgerIDs(op.Replace),
			ExpectedHeadID: strings.TrimSpace(string(op.ExpectedHead)),
		})
		if err != nil {
			var conflict *db.EntryConflictError
			if errors.As(err, &conflict) {
				return "", provenance.ErrConflict
			}
			return "", err
		}
		if out.Deduplicated && (out.Entry.Rule == nil || out.Entry.Rule.Rulebook != cfg.Slug) {
			return "", provenance.ErrConflict
		}
		if !out.Deduplicated {
			c.rulebookChanged(string(out.Entry.ID), string(out.Entry.ID), "active", cfg.Slug, out.Entry.Scope.Personal)
			for _, id := range out.ReplacedIDs {
				c.rulebookChanged(id, db.RetirementID(string(out.Entry.ID), id), "superseded", cfg.Slug, out.Entry.Scope.Personal)
			}
		}
	case "withdraw":
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{
			Entry:          op.Entry,
			ExpectedHeadID: strings.TrimSpace(string(op.ExpectedHead)),
		})
		if err != nil {
			var conflict *db.EntryConflictError
			if errors.As(err, &conflict) {
				return "", provenance.ErrConflict
			}
			return "", err
		}
		if out.Deduplicated && out.Entry.Supersedes != string(op.TargetEntry) {
			return "", provenance.ErrConflict
		}
		if !out.Deduplicated {
			c.rulebookChanged(string(op.TargetEntry), string(out.Entry.ID), string(op.WithdrawAs), cfg.Slug, out.Entry.Scope.Personal)
		}
	default:
		return "", provenance.ErrInvalidRequest
	}
	if err := c.materializeRulebookNow(ctx, cfg, "approved"); err != nil {
		return "", err
	}
	return c.buildRulebookSnapshot(ctx, cfg, time.Now())
}

func (c *Component) restoreRulebookSnapshot(ctx context.Context, cfg assistantwire.RulebookConfig, st managedEntriesStore, payload string) (string, error) {
	var snap rulebookSnapshot
	if err := json.Unmarshal([]byte(payload), &snap); err != nil || (snap.Slug != "" && snap.Slug != cfg.Slug) {
		return "", provenance.ErrInvalidRequest
	}
	now := time.Now()
	all, err := c.Entries(ctx, cfg.Slug, true)
	if err != nil {
		return "", err
	}
	currentActive := make([]proto.AssistantEntry, 0, len(all))
	for _, e := range all {
		if e.Rule != nil && e.Rule.Rulebook == cfg.Slug && Active(e, now) {
			currentActive = append(currentActive, e)
		}
	}
	wantCount := map[string]int{}
	for _, want := range snap.ActiveEntries {
		if want.Rule == nil || want.Rule.Rulebook != cfg.Slug {
			continue
		}
		wantCount[rulebookEntryFingerprint(want)]++
	}
	keptCount := map[string]int{}
	var toWithdraw []proto.AssistantEntry
	for _, cur := range currentActive {
		fp := rulebookEntryFingerprint(cur)
		if keptCount[fp] < wantCount[fp] {
			keptCount[fp]++
			continue
		}
		toWithdraw = append(toWithdraw, cur)
	}
	var toInsert []proto.AssistantEntry
	for _, want := range snap.ActiveEntries {
		if want.Rule == nil || want.Rule.Rulebook != cfg.Slug {
			continue
		}
		fp := rulebookEntryFingerprint(want)
		if keptCount[fp] > 0 {
			keptCount[fp]--
			continue
		}
		toInsert = append(toInsert, want)
	}
	ownerWriter := rulebookWriter{extension: "provenance_rollback", owner: true}
	// Withdraw first so any reclaimed rule.Key slot is free before re-inserting restored entries.
	for _, cur := range toWithdraw {
		rule := *cur.Rule
		rule.SupersedeNote = "owner rollback"
		rec := cur
		rec.Rule = &rule
		rec.ID = proto.AssistantEntryID(rulebookRecordID("rollback-withdraw", "provenance", ""))
		rec.Supersedes = string(cur.ID)
		rec.Status = "superseded"
		rec.At = time.Time{}
		rec.ExpiresAt = time.Time{}
		rec.ExtID = ""
		c.stampRulebookWriter(&rec, ownerWriter, "owner rollback")
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{Entry: rec})
		if err != nil {
			return "", err
		}
		if err := c.host.EntriesChanged(assistantwire.AssistantEntriesChanged{
			ID: string(cur.ID), RecordID: string(out.Entry.ID), Status: "superseded", Rulebook: cfg.Slug, Personal: out.Entry.Scope.Personal,
		}); err != nil {
			c.host.Logf("entries: change notification could not be delivered")
		}
	}
	for _, want := range toInsert {
		rule := *want.Rule
		rule.SupersedeNote = ""
		rec := want
		rec.Rule = &rule
		rec.ID = proto.AssistantEntryID(rulebookRecordID("rollback-restore", "provenance", ""))
		rec.Supersedes = ""
		rec.Status = "active"
		rec.At = time.Time{}
		rec.ExtID = ""
		c.stampRulebookWriter(&rec, ownerWriter, rec.Text)
		out, err := st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{Entry: rec})
		if err != nil {
			return "", err
		}
		if err := c.host.EntriesChanged(assistantwire.AssistantEntriesChanged{
			ID: string(out.Entry.ID), RecordID: string(out.Entry.ID), Status: "active", Rulebook: cfg.Slug, Personal: out.Entry.Scope.Personal,
		}); err != nil {
			c.host.Logf("entries: change notification could not be delivered")
		}
	}
	if err := c.materializeRulebookNow(ctx, cfg, "rollback"); err != nil {
		return "", err
	}
	return payload, nil
}

func rulebookDenied(method, scope string) error {
	data, _ := json.Marshal(map[string]string{"scope": scope})
	return &rpc.Error{Code: "permission_denied", Message: method + " is limited to rules of a managed rulebook (" + scope + ")", Data: data}
}

// managedEntryWriteErr codes a ledger failure for the extension: conflict with the current head, not_found, or
// invalid_params for an entry the ledger refuses.
func managedEntryWriteErr(method string, err error) error {
	var c *db.EntryConflictError
	switch {
	case errors.As(err, &c):
		data, _ := json.Marshal(assistantwire.EntriesConflict{CurrentHeadID: assistantwire.LedgerEntryID(c.CurrentHeadID), ExistingID: assistantwire.LedgerEntryID(c.ExistingID)})
		return &rpc.Error{Code: assistantwire.CodeConflict, Message: method + ": " + c.Reason, Data: data}
	case errors.Is(err, db.ErrEntryNotFound):
		return &rpc.Error{Code: "not_found", Message: method + ": " + err.Error()}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return err
}

// validManagedEntry is the ledger's own check of e, made before the write so a refusal is the caller's invalid_params.
func validManagedEntry(e proto.AssistantEntry) error {
	db.NormalizeAssistantEntry(&e)
	return db.ValidateAssistantEntry(e)
}

func ledgerIDs(in []assistantwire.LedgerEntryID) []string {
	out := make([]string, 0, len(in))
	for _, id := range in {
		out = append(out, strings.TrimSpace(string(id)))
	}
	return out
}

func wireLedgerIDs(in []string) []assistantwire.LedgerEntryID {
	out := make([]assistantwire.LedgerEntryID, 0, len(in))
	for _, id := range in {
		out = append(out, assistantwire.LedgerEntryID(id))
	}
	return out
}

// --- Managed factbook thin wiring (component package internal/assistant/factbooks) ---
//
// The factbooks component owns the authorization matrix and write/withdraw orchestration. This package keeps only
// these dispatch methods and the Host adapter that bridges the settings, the db ledger store and the change-event bus
// to the component's seams.

// factbookHost adapts *Component to factbooks.Host.
type factbookHost struct{ s *Component }

func (h factbookHost) Configs(ctx context.Context) []assistantwire.FactbookConfig {
	return h.s.loadFactbooks(ctx)
}

func (h factbookHost) Store() factbooks.Store {
	return factbookStoreAdapter{st: h.s.managedEntriesDB()}
}

func (h factbookHost) EmitChange(_ context.Context, ev assistantwire.AssistantEntriesChanged) {
	if err := h.s.host.EntriesChanged(ev); err != nil {
		h.s.host.Logf("entries: change notification could not be delivered")
	}
}

// factbookStoreAdapter maps the managed-store interface and db error types to the component's seam.
type factbookStoreAdapter struct{ st managedEntriesStore }

func (a factbookStoreAdapter) Entry(ctx context.Context, id string) (proto.AssistantEntry, error) {
	e, err := a.st.AssistantEntry(ctx, id)
	if errors.Is(err, db.ErrEntryNotFound) {
		return e, factbooks.ErrNotFound
	}
	return e, err
}

func (a factbookStoreAdapter) WriteManaged(ctx context.Context, w assistantwire.FactbookStoreWrite) (assistantwire.FactbookStoreWritten, error) {
	out, err := a.st.WriteAssistantManagedEntry(ctx, db.ManagedEntryWrite{
		Entry:          w.Entry,
		ReplaceIDs:     ledgerIDs(w.ReplaceIDs),
		ExpectedHeadID: strings.TrimSpace(string(w.ExpectedHeadID)),
	})
	if err != nil {
		var c *db.EntryConflictError
		if errors.As(err, &c) {
			return assistantwire.FactbookStoreWritten{}, &assistantwire.FactbookConflict{
				CurrentHeadID: assistantwire.LedgerEntryID(c.CurrentHeadID),
				ExistingID:    assistantwire.LedgerEntryID(c.ExistingID),
				Reason:        c.Reason,
			}
		}
		if errors.Is(err, db.ErrEntryNotFound) {
			return assistantwire.FactbookStoreWritten{}, factbooks.ErrNotFound
		}
		return assistantwire.FactbookStoreWritten{}, err
	}
	return assistantwire.FactbookStoreWritten{Entry: out.Entry, ReplacedIDs: wireLedgerIDs(out.ReplacedIDs), Deduplicated: out.Deduplicated}, nil
}

// writeFactbookEntry is the dispatch entry for assistant.entries.write fact entries; the orchestration lives in
// the factbooks component.
func (c *Component) writeFactbookEntry(ctx context.Context, p assistantwire.EntriesWriteParams, now time.Time) (assistantwire.EntriesWriteResult, error) {
	if c.managedEntriesDB() == nil {
		return assistantwire.EntriesWriteResult{}, errors.New("entries require the manager database")
	}
	return factbooks.WriteEntry(ctx, factbookHost{s: c}, p, now)
}

// withdrawFactbookEntry is the dispatch entry for assistant.entries.withdraw fact entries.
func (c *Component) withdrawFactbookEntry(ctx context.Context, p assistantwire.EntriesWithdrawParams, target proto.AssistantEntry) (assistantwire.EntriesWithdrawResult, error) {
	if c.managedEntriesDB() == nil {
		return assistantwire.EntriesWithdrawResult{}, errors.New("entries require the manager database")
	}
	return factbooks.WithdrawEntry(ctx, factbookHost{s: c}, p, target)
}
