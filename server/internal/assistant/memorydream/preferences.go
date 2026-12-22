package memorydream

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	ProgressKey   = "assistant.memory_dream"
	Interval      = 24 * time.Hour
	batchBytes    = 12000
	messageBytes  = 3000
	excerptSuffix = "\n[Message truncated]"
)

// Checkpoint scope values persisted in MemoryDreamProgressRecord.Scope. They identify the pass that owns a recovered
// run independently of the binding's current main session (the main chat can be rotated while a run is interrupted).
const (
	progressScopeMain   = "main"
	progressScopeLeader = "leader"
)

type target struct {
	machine, session, cwd, assistant string
}

// LeaderProgressKey is the per-conversation watermark setting for a direction leader's dream pass. The main chat keeps
// the historical ProgressKey ("assistant.memory_dream"); every leader transcript gets its own key so its checkpoint
// never overwrites the main chat's or another leader's. The value is the same MemoryDreamProgressRecord shape.
func LeaderProgressKey(session string) string {
	return ProgressKey + ".leader." + session
}

// preferenceCheckpoint stores the finished run's progress record under key. The package-level PreferenceCheckpoint
// keeps the legacy main-chat key for callers that do not carry a scope.
func preferenceCheckpoint(key string) Checkpoint {
	return func(_ context.Context, run Run) (string, any, error) {
		if run.Change != nil && run.Change.Progress != nil {
			return key, *run.Change.Progress, nil
		}
		return "", nil, nil
	}
}

type Snapshot = assistantwire.MemoryDreamSnapshot
type Page = assistantwire.MemoryDreamTranscriptPage

type PreferencesHost interface {
	Recent(context.Context, string, string) (Page, error)
	Memory(context.Context, string, string) (Snapshot, error)
	Generate(context.Context, string) (string, error)
	CanWrite(context.Context, string, string) bool
	Apply(context.Context, Run, Change, bool) (WriteState, error)
	Message(proto.Item) (string, bool)
	Nonce() string
	Log(string, ...any)
}

type Preferences struct {
	journal     Journal
	store       Store
	host        PreferencesHost
	evidence    bool
	progressKey string
	scope       string
}

func PreferencesOn(store Store, host PreferencesHost) Preferences {
	return Preferences{journal: At(store), store: store, host: host, progressKey: ProgressKey, scope: progressScopeMain}
}

// WithProgressKey points the pass at a per-scope watermark setting. The main chat keeps the default ProgressKey;
// each direction leader uses LeaderProgressKey(session) so its checkpoint never overwrites another scope's.
func (p Preferences) WithProgressKey(key string) Preferences {
	p.progressKey = key
	return p
}

// WithScope records the pass ownership on the persisted checkpoint so recovery identifies the scope even after the
// binding's current main session changes. The main pass keeps the default main scope.
func (p Preferences) WithScope(scope string) Preferences {
	p.scope = scope
	return p
}

func (p Preferences) key() string {
	if p.progressKey == "" {
		return ProgressKey
	}
	return p.progressKey
}

func (p Preferences) Run(ctx context.Context, machine, session, cwd, assistant string) {
	target := target{machine: machine, session: session, cwd: cwd, assistant: assistant}
	var progress Progress
	if _, err := p.store.Setting(ctx, p.key(), &progress); err != nil {
		p.host.Log("memory dreaming: read progress: %v", err)
		return
	}
	wait := func(reason assistantwire.MemoryDreamReason, next time.Time) {
		if err := p.journal.Wait(ctx, reason, next); err != nil {
			p.host.Log("memory dreaming: save waiting state: %v", err)
		}
	}
	if next := progress.CheckedAt.Add(Interval); time.Now().Before(next) {
		wait(assistantwire.MemoryDreamReasonDailyLimit, next)
		return
	}
	if progress.Machine != target.machine || progress.Session != target.session {
		progress.Seq, progress.History = 0, ""
	}
	page, err := p.host.Recent(ctx, machine, session)
	if err != nil {
		wait(assistantwire.MemoryDreamReasonComputerOffline, time.Time{})
		return
	}
	if page.History != "" {
		if progress.History != "" && progress.History != page.History {
			progress.Seq = 0
		}
		progress.History = page.History
	}
	// A turn that holds a private space's one-time borrow is never distilled (spaceborrow, #29609).
	batch := collectMessages(spaceborrow.Without(session, page.Items), progress.Seq, p.host.Message)
	messages, sources, seq := batch.messages, batch.ids, batch.seq
	if len(messages) == 0 {
		wait(assistantwire.MemoryDreamReasonNoInput, time.Time{})
		return
	}
	snapshot, err := p.host.Memory(ctx, machine, cwd)
	if err != nil {
		wait(assistantwire.MemoryDreamReasonMemory, time.Time{})
		return
	}
	if !snapshot.Transactional || snapshot.Revision == "" {
		wait(assistantwire.MemoryDreamReasonComputerUpdate, time.Time{})
		return
	}
	if !p.host.CanWrite(ctx, machine, session) {
		return
	}

	progress.Machine, progress.Session, progress.CheckedAt = target.machine, target.session, time.Now().UTC()
	progress.Scope = p.scope
	run, err := p.journal.Begin(ctx, assistantwire.MemoryDreamKindPreferences, progress.CheckedAt, p.host.Nonce())
	if err != nil {
		if !errors.Is(err, ErrActive) {
			p.host.Log("memory dreaming: begin run: %v", err)
		}
		return
	}
	finish := func(state assistantwire.MemoryDreamState, reason assistantwire.MemoryDreamReason) {
		// A timed-out model still has a terminal status. The database lease continues to fence retired managers.
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var checkpoint Checkpoint
		if state != assistantwire.MemoryDreamStateFailed {
			checkpoint = preferenceCheckpoint(p.key())
		}
		if err := p.journal.Finish(save, run, state, reason, time.Now(), checkpoint); err != nil {
			p.host.Log("memory dreaming: finish run: %v", err)
		}
	}
	if err := p.store.PutSetting(ctx, p.key(), progress); err != nil {
		p.host.Log("memory dreaming: save progress: %v", err)
		finish(assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonMemory)
		return
	}
	wait(assistantwire.MemoryDreamReasonDailyLimit, progress.CheckedAt.Add(Interval))
	var body string
	var evidenceIDs []string
	if p.evidence {
		body, evidenceIDs, err = p.generateEvidence(ctx, batch, snapshot)
	} else {
		input, _ := json.Marshal(struct {
			Current  *string  `json:"current_note"`
			Index    string   `json:"memory_index"`
			Messages []string `json:"user_messages"`
		}{snapshot.Note, snapshot.Index, messages})
		body, err = p.host.Generate(ctx, string(input))
	}
	body = strings.TrimSpace(body)
	if err != nil || len(body) > 4000 || strings.ContainsRune(body, 0) {
		finish(assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonModel)
		return
	}
	if !p.host.CanWrite(ctx, machine, session) {
		finish(assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted)
		return
	}
	progress.Seq = seq
	change := Change{Progress: &progress, Cwd: target.cwd, Revision: snapshot.Revision}
	if p.evidence {
		evidence := assistantwire.MemoryDreamPreferenceEvidenceSummary{
			Status: assistantwire.MemoryDreamPreferenceEvidenceStatusUnavailable,
			RunID:  run.ID,
		}
		if body != "" && len(evidenceIDs) > 0 {
			evidence.Status = assistantwire.MemoryDreamPreferenceEvidenceStatusVerified
			evidence.SourceMessageCount = len(evidenceIDs)
		}
		change.PreferenceEvidence = &evidence
	}
	if body != "" {
		change.Before, change.After = snapshot.Body, body
		if snapshot.Note != nil {
			change.BeforeRaw = *snapshot.Note
			change.AfterRaw = renderDreamNoteContent(snapshot.Note, body)
		} else if snapshot.Body == "" {
			change.AfterRaw = renderDreamNoteContent(nil, body)
		}
		change.Summary = Summary(change.Before, change.After)
		change.Sources = conversationSources(target, sources)
		if p.evidence {
			change.Sources = conversationSources(target, evidenceIDs)
		}
	}
	if err := p.journal.Prepare(ctx, run, change); err != nil {
		p.host.Log("memory dreaming: record write intent: %v", err)
		return
	}
	if change.After == "" {
		finish(assistantwire.MemoryDreamStateNoChange, "")
		return
	}
	pStore, hasProv := provenance.StoreOf(p.store)
	afterRaw, hasAfterRaw := dreamAfterRaw(change)
	var state WriteState
	var applyErr error
	blocked := false
	lockErr := provenance.WithArtifactLock(pStore, dreamArtifactID(machine, change.Cwd), func() error {
		if hasProv {
			if berr := ensureDreamBaselineLocked(ctx, pStore, machine, session, change); berr != nil {
				p.host.Log("memory dreaming: seed baseline provenance: %v", berr)
				return berr
			}
			if hasAfterRaw {
				provReq := dreamProvenanceRequest(run.ID, machine, session, change, afterRaw)
				decision, gerr := provenance.GuardAutomatedWriteLocked(ctx, pStore, provReq, p.host.Log)
				if gerr != nil {
					p.host.Log("memory dreaming: provenance guard: %v", gerr)
					return gerr
				}
				if !decision.Allowed() {
					blocked = true
					return nil
				}
			} else if provenance.GuardMode() == assistantwire.ProvenanceGuardEnforce {
				pinned, perr := isOwnerPinnedDreamLocked(ctx, pStore, machine, change.Cwd)
				if perr != nil {
					p.host.Log("memory dreaming: check provenance pin: %v", perr)
					return perr
				}
				if pinned {
					p.host.Log("memory dreaming: skipping owner-pinned update in enforce mode without raw frontmatter")
					blocked = true
					return nil
				}
			}
		}
		// Once the journal commits, never run the model again for this operation. A lost reply is reconciled by ID.
		state, applyErr = p.host.Apply(ctx, run, change, !p.host.CanWrite(ctx, machine, session))
		if applyErr != nil {
			return nil
		}
		if hasProv && state == Applied && hasAfterRaw {
			provReq := dreamProvenanceRequest(run.ID, machine, session, change, afterRaw)
			if rerr := recordDreamProvenanceDedupLocked(ctx, pStore, provReq, run.ID, afterRaw); rerr != nil {
				p.host.Log("memory dreaming: record provenance: %v", rerr)
			}
		}
		return nil
	})
	if lockErr != nil {
		finish(assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonMemory)
		return
	}
	if blocked {
		finish(assistantwire.MemoryDreamStateNoChange, "")
		return
	}
	if applyErr != nil {
		p.host.Log("memory dreaming: awaiting write receipt: %v", applyErr)
		return
	}
	finish(Outcome(state))
}

const dreamNoteHeader = "---\ntitle: User preferences and corrections\ndescription: Background summary of stable user preferences and corrections\nmetadata:\n  type: user\n---\n\n"

// renderDreamNoteContent matches localext.dreamUpdatedPair byte-for-byte so provenance snapshots
// and rollback/approve writes preserve dreaming.md YAML frontmatter and line endings identically.
func renderDreamNoteContent(beforeRaw *string, body string) string {
	cleanBody := strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if beforeRaw == nil {
		if cleanBody == "" {
			return ""
		}
		return dreamNoteHeader + cleanBody + "\n"
	}
	raw := *beforeRaw
	if cleanBody == "" {
		return raw
	}
	open, header, closeDelim, oldBody := splitDreamFrontmatter(raw)
	b := cleanBody
	leading := oldBody[:len(oldBody)-len(strings.TrimLeft(oldBody, "\r\n"))]
	trailing := ""
	if middle := strings.TrimLeft(oldBody, "\r\n"); middle != "" {
		trailing = middle[len(strings.TrimRight(middle, "\r\n")):]
	}
	if strings.Contains(open+oldBody, "\r\n") {
		b = strings.ReplaceAll(b, "\n", "\r\n")
	}
	first, _, _ := strings.Cut(b, "\n")
	if open == "" && strings.TrimRight(strings.TrimPrefix(first, "\ufeff"), " \t\r") == "---" && leading == "" {
		open, closeDelim = "---\n", "---\n"
	}
	if closeDelim != "" && !strings.HasSuffix(closeDelim, "\n") {
		closeDelim += "\n"
	}
	return open + header + closeDelim + leading + b + trailing
}

func splitDreamFrontmatter(raw string) (open, header, closeDelim, body string) {
	first, rest, found := strings.Cut(raw, "\n")
	if !found || strings.TrimRight(strings.TrimPrefix(first, "\ufeff"), " \t\r") != "---" {
		return "", "", "", raw
	}
	start := 0
	for line := range strings.SplitAfterSeq(rest, "\n") {
		marker := strings.TrimRight(line, " \t\r\n")
		if marker != "---" && marker != "..." {
			start += len(line)
			continue
		}
		return first + "\n", rest[:start], line, rest[start+len(line):]
	}
	return "", "", "", raw
}

func dreamArtifactScope(machine, cwd string) string {
	return assistantwire.MachineArtifactScope(wireids.MachineID(machine), cwd, "")
}

func dreamArtifactID(machine, cwd string) assistantwire.ProvenanceArtifactID {
	return assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, dreamArtifactScope(machine, cwd), "dreaming.md")
}

// dreamBeforeRaw returns the genuine raw pre-change bytes when available.
// For legacy body-only intents (Before != "" with empty BeforeRaw), it returns ("", false)
// instead of fabricating a standard YAML header that could overwrite custom frontmatter.
func dreamBeforeRaw(change Change) (string, bool) {
	if change.BeforeRaw != "" {
		return change.BeforeRaw, true
	}
	if change.Before == "" {
		return "", true
	}
	return "", false
}

// dreamAfterRaw returns genuine raw post-change bytes when stored or derivable from BeforeRaw.
// For legacy body-only intents lacking both AfterRaw and BeforeRaw, it returns ("", false).
func dreamAfterRaw(change Change) (string, bool) {
	if change.AfterRaw != "" {
		return change.AfterRaw, true
	}
	if change.BeforeRaw != "" && change.After != "" {
		before := change.BeforeRaw
		return renderDreamNoteContent(&before, change.After), true
	}
	return "", false
}

func dreamProvenanceRequest(runID assistantwire.MemoryDreamOperationID, machine, session string, change Change, afterRaw string) provenance.WriteRequest {
	return provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, dreamArtifactScope(machine, change.Cwd), "dreaming.md",
		assistantwire.ProvenanceSourceAutomatedRetro, afterRaw,
	).WithAuthor("memory_dream").
		WithMachine(wireids.MachineID(machine)).
		WithSessionRef(session).
		WithLineage(assistantwire.ProvenanceLineageID(runID)).
		WithNote(change.Summary)
}

func isOwnerPinnedDreamLocked(ctx context.Context, pStore provenance.Store, machine, cwd string) (bool, error) {
	if pStore == nil {
		return false, nil
	}
	latest, err := pStore.LatestArtifactProvenanceVersion(ctx, dreamArtifactID(machine, cwd))
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return latest.PinnedOwner || latest.Source.IsOwner(), nil
}

// ensureDreamBaselineLocked records a pre-existing dreaming.md file as v1 (owner_manual) when PG has no
// prior provenance history yet, using only genuine raw bytes (never synthesizing frontmatter from body-only intents).
func ensureDreamBaselineLocked(ctx context.Context, pStore provenance.Store, machine, session string, change Change) error {
	baseline, ok := dreamBeforeRaw(change)
	if !ok || baseline == "" {
		return nil
	}
	scope := dreamArtifactScope(machine, change.Cwd)
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md")
	_, err := pStore.LatestArtifactProvenanceVersion(ctx, artID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return err
	}
	req := provenance.NewWriteRequest(
		assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md",
		assistantwire.ProvenanceSourceOwnerManual, baseline,
	).WithAuthor("owner").
		WithMachine(wireids.MachineID(machine)).
		WithSessionRef(session).
		WithNote("legacy baseline before automated memory dream")
	_, err = provenance.RecordVersionLocked(ctx, pStore, req)
	return err
}

func recordDreamProvenanceDedupLocked(ctx context.Context, pStore provenance.Store, req provenance.WriteRequest, runID assistantwire.MemoryDreamOperationID, content string) error {
	latest, err := pStore.LatestArtifactProvenanceVersion(ctx, req.ArtifactID())
	if err == nil && latest.LineageID == assistantwire.ProvenanceLineageID(runID) && latest.ContentDigest == db.ArtifactContentDigest(content) {
		return nil
	}
	if err != nil && !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return err
	}
	_, err = provenance.RecordVersionLocked(ctx, pStore, req)
	return err
}

func PreferenceCheckpoint(_ context.Context, run Run) (string, any, error) {
	if run.Change != nil && run.Change.Progress != nil {
		return ProgressKey, *run.Change.Progress, nil
	}
	return "", nil, nil
}

func Outcome(state WriteState) (assistantwire.MemoryDreamState, assistantwire.MemoryDreamReason) {
	switch state {
	case Applied:
		return assistantwire.MemoryDreamStateChanged, ""
	case Unchanged:
		return assistantwire.MemoryDreamStateNoChange, ""
	case Conflict:
		return assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonChangedElsewhere
	default:
		return assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted
	}
}

func Messages(items []proto.Item, after int, message func(proto.Item) (string, bool)) ([]string, []string, int) {
	batch := collectMessages(items, after, message)
	return batch.messages, batch.ids, batch.seq
}

func collectMessages(items []proto.Item, after int, message func(proto.Item) (string, bool)) preferenceMessageBatch {
	var batch preferenceMessageBatch
	seq, groupSeq, left := after, after, batchBytes
	for _, it := range items {
		if it.Seq <= after || it.Role != "user" || it.FullSize > 0 || it.Wake || it.Source != nil || it.Task != nil || it.Compact != nil || it.ToolUseID != "" {
			continue
		}
		text, ok := message(it)
		if !ok {
			continue
		}
		original := text
		if len(text) > messageBytes {
			text = clip(text, messageBytes-len(excerptSuffix)) + excerptSuffix
		}
		// The checkpoint cannot skip a sequence group that would not fit in this pass.
		if it.Seq != groupSeq && (left <= 0 || len(text) > left) {
			break
		}
		batch.messages = append(batch.messages, text)
		batch.sources = append(batch.sources, preferenceSourceMessage{ID: it.ID, Text: text, original: original})
		if it.ID != "" && len(batch.ids) < 8 {
			batch.ids = append(batch.ids, it.ID)
		}
		seq, groupSeq = max(seq, it.Seq), it.Seq
		left -= len(text)
	}
	batch.seq = seq
	return batch
}

func clip(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	for !utf8.RuneStart(text[maxBytes]) {
		maxBytes--
	}
	return text[:maxBytes]
}

func conversationSources(target target, ids []string) []assistantwire.MemoryDreamSource {
	link := deeplink.ConversationOf(target.session, target.machine, target.assistant)
	if len(ids) == 0 {
		return []assistantwire.MemoryDreamSource{{Href: link, Kind: assistantwire.MemoryDreamSourceKindConversation}}
	}
	sources := make([]assistantwire.MemoryDreamSource, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			sources = append(sources, assistantwire.MemoryDreamSource{Href: deeplink.At(link, id), Kind: assistantwire.MemoryDreamSourceKindMessage})
			seen[id] = true
		}
	}
	return sources
}

// Summary uses the first new line in the already validated result without asking another model.
func Summary(before, after string) string {
	old := map[string]bool{}
	for line := range strings.SplitSeq(before, "\n") {
		old[strings.TrimSpace(line)] = true
	}
	for line := range strings.SplitSeq(after, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !old[line] {
			return clip(line, 156)
		}
	}
	return ""
}
