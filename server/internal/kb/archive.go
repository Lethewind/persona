package kb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb/kblexicon"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Defined in the contract package kbwire (docs/server/architecture.md "Contract packages"); the old names stay.
type (
	Source        = kbwire.Source
	SourceChat    = kbwire.SourceChat
	SourceMessage = kbwire.SourceMessage
)

// attributeChat keeps a connector's ownership separate from its archive-source name.
// Once attributed, another connector cannot append to or take over that chat.
func attributeChat(c *Chat, src Source) error {
	owner := src.Name()
	if named, ok := src.(interface{ ConnectorID() string }); ok && named.ConnectorID() != "" {
		owner = named.ConnectorID()
	}
	if c.Connector != "" && c.Connector != owner {
		return fmt.Errorf("archive connector mismatch for %s", c.ID)
	}
	c.Connector = owner
	return nil
}

// Engine runs the pipeline: archive, compress, evolve, tag, prune (docs/assistant/knowledge.md).
type Engine struct {
	// Changed is installed on Store by ObserveChanges before the pipeline starts.
	Changed func(Change)
	// MineObserved reports only owner identity metadata, never message contents.
	MineObserved func(source, name string, handles []Handle)
	Store        *Store
	Sources      []Source
	Model        Model
	ModelFor     func(string) Model
	Owner        string // how the owner is called (the AI writes the Chinese "I" for them); SetOwner changes it later
	Logf         func(string, ...any)
	// ExtraDirs are directories outside the data dir that Search also reads (Markdown files, read only): notes the
	// user keeps elsewhere, e.g. a git repository of facts. Absolute paths.
	ExtraDirs []string
	// LexiconDir is the primary knowledge-base directory whose .lexicon.json supplies aliases and domains. Empty
	// uses Store.Dir for a writable primary store; a read-only shared archive then uses no lexicon unless the primary
	// directory is supplied explicitly.
	LexiconDir string
	// AliasExpand enables single-scan synonymous OR groups in kb_search. It is off by default.
	AliasExpand bool
	// Index mirrors an entity into the hub's Postgres index (optional).
	Index func(kind, id, name string, t Tagging, oneLine string, updated time.Time)
	// Unindex removes index rows (recordings deleted or past their retention; optional).
	Unindex func(kind string, ids []string)
	// Align says whether a message Ingest is handed is one the knowledge base already has from another source (the
	// Lark user sync reading a message the Lark gateway archived: NewGatewayAligner). Such a message is received (its
	// ID joins the chat's receipts, so it is not asked about again) but not written. Called under the ingest lock,
	// once per message not received before; optional.
	Align func(src Source, sc SourceChat, m SourceMessage) (dup bool)
	// RecordingDaysFunc is how many days a recording's text (transcript, summary, live log) is kept (the assistant's
	// recording_text_days; <= 0: forever; nil: DefaultRecordingDays).
	RecordingDaysFunc func() int
	// AudioDaysFunc is how many days a recording's audio is kept (the assistant's recording_audio_days, formerly
	// recording_days; <= 0: forever; nil: AudioDays' fallback): the phone's window and the tombstones'.
	AudioDaysFunc func() int
	// MinutesDaysFunc is how many days a meeting's minutes are kept once its transcript went (the assistant's
	// minutes_days; nil or <= 0: forever); finite windows are never fewer than RecordingDaysFunc's (MinutesDays).
	MinutesDaysFunc func() int
	// EarlierMeetingsInAnswers lets the material of an answer (MeetingMaterial) and the room's meeting_earlier hold
	// earlier meetings: only those marked not private (meeting.go, "The private mark"). The manager turns it on.
	EarlierMeetingsInAnswers bool
	// MeetingChanged is told of recording id's meeting parts that changed (PartRoom, PartAsks, PartPrivate,
	// PartFollowup, PartPhotos, PartLines, PartTopics, PartHighlights): the manager's meeting_live event. Called
	// outside the store's locks; optional.
	MeetingChanged func(id string, parts []string)
	// DayRecapClock is the evening routine's time of day (whether or not the routine is on); the recap time is 30
	// minutes before it, in the owner's zone (Store.Zone, the routine's). Nil, or a time that is not one: 21:30.
	DayRecapClock func() (hour, minute int)
	// DayRecordingName is a day recording's name in the owner's language for its day (YYYY-MM-DD), unless the user
	// titled it; nil or "": the knowledge base's own.
	DayRecordingName func(day string) string
	// OwnerLanguage is the owner's language on the hub (an i18n code) for new knowledge explanations
	// and the fallback for recordings without a language (language.go). Nil or invalid: zh-Hans.
	OwnerLanguage func() i18n.Lang
	// HandleKey is the hub's key for the senders' identity hints (handles.go); without it none are kept.
	HandleKey []byte
	// TopicsOn says whether the knowledge points curation runs (topics.go; assistant.kb_topics). nil: it does.
	TopicsOn func() bool
	// Pacing is the rewrite pacing in force (pacing.go; assistant.kb_rewrite_pacing), asked at every scan; nil: no
	// waits, the steps as they ran before pacing (the hub's knowledge base always sets it).
	Pacing func() Pacing
	// ProjectsExistingOnly enables top-down project governance: when true, automatic chat compression only classifies
	// into existing projects and never auto-creates new standalone top-level projects.
	ProjectsExistingOnly func() bool
	// TranscriptionReady says whether the manager can transcribe on the hub now (meeting_transcription_ready): asked
	// only when the first upload naming a mode names hub, so it must answer at once (a cached value). nil: never
	// ready, and such an upload is device mode with TranscriptionUnavailable.
	TranscriptionReady func() bool

	// Limits (zero: defaults).
	ChatsPerRun  int // how many recently active chats an archive run looks at (100)
	FirstPage    int // how many messages a chat seen for the first time starts with (100)
	PagesPerChat int // pages read per chat and run (10)
	// AttachmentDays: attachments of older messages are not downloaded (they would be pruned anyway; 30).
	AttachmentDays int
	// AttachmentDaysBySource: AttachmentDays for the chats of one source (kb.attachment_days_by_source), e.g. years
	// for a chat source whose history is imported with its images; non-positive values are ignored.
	AttachmentDaysBySource map[string]int
	// TextDays: older messages are not written at all (365). Prune deletes such days, and anything that wrote them
	// again (a chat's first page, a mailbox's first read, imported history) would bring them back after every prune.
	TextDays int
	// TrashDays: soft-deleted project batches in .trash/ older than this are permanently removed during Prune (30).
	TrashDays int
	// SelectDays: inactive mine-rule staging files in select/ older than this are removed during Prune (14).
	SelectDays int
	// Selection is the selection document (selection.go) that decides what daily ingestion, the history import and
	// pruning keep, read each time it is needed (nil result: Defaults; KeepEverything when the document cannot be
	// read now, under which nothing is pruned). A nil func means no selection at all: everything is kept for
	// TextDays, as before it.
	Selection func() *Selection

	// failed: attachment downloads that failed this run (logged once per chat); atomic, as a history import
	// (WriteHistory) may download while the archive runs.
	failed atomic.Int32

	find findCache // what Find read last time, kept while the files are unchanged (find_cache.go)

	lexiconOnce   sync.Once
	lexiconLoader *kblexicon.Loader

	extraDirProbeMu sync.Mutex
	extraDirProbes  map[string]*extraDirProbe // probes still reading, keyed by directory path

	// Retries are the steps' backoffs, shared by the engines a caller builds over the same store one after another (the
	// hub's settings changed), so they carry over (#4247); nil: the engine's own.
	Retries    *Retries
	ownRetries Retries

	// itemAliasScanNext throttles the background scan for hollow duplicate aliases (items_alias_dedup.go).
	itemAliasScanMu   sync.Mutex
	itemAliasScanNext time.Time

	// ownerNow is how the owner is called as the knowledge base loop last read it (SetOwner); its lanes read it while
	// it is set (#4247), so it is not the Owner field. Nil: Owner.
	ownerNow atomic.Pointer[string]

	// clock is what the day recordings take for now (tests); nil: time.Now.
	clock func() time.Time
	// recordings is the recording module's write side (recording_port.go: RecordingProvider, SetRecordingProvider); nil
	// without the module.
	recordings recordingwire.Provider
}

// Retries are the knowledge base steps' failures and when each may be tried again (retrySet, one per step).
type Retries struct {
	projects   retrySet // projects whose rewrite failed, by slug (RefreshProjects)
	topics     retrySet // sources whose distill call failed ("<kind>/<id>") and topics whose merge failed ("topics/<slug>")
	recordings retrySet // recordings whose summary failed, by id (SummarizeRecordings)
	items      retrySet // documents, meetings and events whose tagging batch failed ("<kind>/<id>", TagItems)
}

func (e *Engine) retries() *Retries {
	if e.Retries != nil {
		return e.Retries
	}
	return &e.ownRetries
}

// SetOwner sets how the owner is called in the models' prompts from now on; safe while the lanes run.
func (e *Engine) SetOwner(owner string) { e.ownerNow.Store(&owner) }

// ownerName is how the owner is called: what SetOwner set last, else Owner.
func (e *Engine) ownerName() string {
	if o := e.ownerNow.Load(); o != nil {
		return *o
	}
	return e.Owner
}

func (e *Engine) modelFor(id string) Model {
	if e.ModelFor != nil {
		return e.ModelFor(id)
	}
	return e.Model
}

func (e *Engine) logf(f string, a ...any) {
	if e.Logf != nil {
		e.Logf("kb: "+f, a...)
	}
}

func (e *Engine) index(kind, id, name string, t Tagging, one string, updated time.Time) {
	if e.Index != nil {
		e.Index(kind, id, name, t, one, updated)
	}
}

func or(n, d int) int {
	if n <= 0 {
		return d
	}
	return n
}

// TextCutoff is the start of the oldest day Prune keeps (in the archive's zone): a message before it is past
// TextDays and is not written (the history import stops there too).
func (e *Engine) TextCutoff() time.Time { return e.textCutoff() }

// textCutoff is TextCutoff.
func (e *Engine) textCutoff() time.Time { return e.CutoffFor(e.TextDays) }

// Retention is the engine's retention settings, which the selection's null days fall back to.
func (e *Engine) Retention() Retention {
	return Retention{TextDays: e.TextDays, AttachmentDays: e.AttachmentDays, AttachmentDaysBySource: e.AttachmentDaysBySource}
}

// selection is the document in force: nil when the engine has none (Selection nil), Defaults when it returns nil.
func (e *Engine) selection() *Selection {
	if e.Selection == nil {
		return nil
	}
	if s := e.Selection(); s != nil {
		return s
	}
	d := Defaults()
	return &d
}

// CutoffFor is the start of the oldest day a line kept days days still has (in the archive's zone): a message
// before it is not written (TextCutoff is CutoffFor of TextDays).
func (e *Engine) CutoffFor(days int) time.Time {
	zone := e.Store.Zone()
	d := time.Now().AddDate(0, 0, -or(days, or(e.TextDays, 365))).In(zone)
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, zone)
}

// AttachmentDaysFor is how many days the attachments of a source's chats are kept: its AttachmentDaysBySource,
// else AttachmentDays (30), and never longer than TextDays. An attachment belongs to its line: a message past the
// text retention is not written (so its attachment is never downloaded) and its day file is deleted, so an
// attachment kept longer would be a file no line points to any more.
func (e *Engine) AttachmentDaysFor(source string) int {
	d := or(e.AttachmentDays, 30)
	if days := e.AttachmentDaysBySource[source]; days > 0 {
		d = days
	}
	return min(d, or(e.TextDays, 365))
}

// Prune deletes message days past TextDays and attachment days past each chat's AttachmentDaysFor: the same days
// textCutoff and line stop writing. With a selection, each line's days are its deciding rule's (PruneSelected), and
// documents past the days the user set for them go too (pruneDocs); a selection that cannot be read now
// (Selection.Stopgap) prunes nothing: the next round tries again. The count is of day files, attachment days and documents.
func (e *Engine) Prune(now time.Time) (removed int) {
	defer func() {
		if removed > 0 {
			e.Store.SearchIndexPurge() // what retention removed leaves the search index at its next update
		}
	}()
	deduped := e.reconcileHollowItemsDue(now)
	if sel := e.selection(); sel != nil {
		if sel.Stopgap() {
			return deduped
		}
		removed = e.Store.PruneSelected(now, sel, e.Retention()) + e.pruneDocs(now, sel)
	} else {
		removed = e.Store.PruneBySource(now, or(e.TextDays, 365), e.AttachmentDaysFor)
	}
	removed += deduped
	removed += e.Store.PruneTrash(now, e.TrashDays)
	removed += e.Store.PruneSelect(now, e.SelectDays)
	e.Store.syncIndexIfRelevant()
	return removed
}

// ChatID is the knowledge-base id of a source chat.
func ChatID(source, id string) string { return SafeID(source + "-" + id) }

// PersonID is the knowledge-base id of a sender.
func PersonID(source, id string) string { return SafeID(source + "-" + id) }

// Archive reads what is new in the recently active chats of every source and appends it to the day files.
// It returns the ids of chats that got new messages.
func (e *Engine) Archive(ctx context.Context) ([]string, error) {
	var changed []string
	for _, src := range e.Sources {
		chats, err := src.Chats(ctx, or(e.ChatsPerRun, 100))
		if err != nil {
			return changed, fmt.Errorf("%s chats: %w", src.Name(), err)
		}
		for _, sc := range chats {
			if ctx.Err() != nil {
				return changed, ctx.Err()
			}
			e.failed.Store(0)
			n, err := e.archiveChat(ctx, src, sc)
			if n := e.failed.Load(); n > 0 {
				e.logf("%s: %d attachment(s) not downloaded", sc.Name, n)
			}
			if err != nil {
				e.logf("archive %s %s: %v", src.Name(), sc.ID, err)
				continue
			}
			if n > 0 {
				changed = append(changed, ChatID(src.Name(), sc.ID))
			}
		}
	}
	return changed, nil
}

func (e *Engine) archiveChat(ctx context.Context, src Source, sc SourceChat) (int, error) {
	id := ChatID(src.Name(), sc.ID)
	c, ok := e.Store.Chat(id)
	if !ok {
		c = &Chat{ID: id, Source: src.Name(), SourceID: sc.ID, Kind: sc.Kind, Name: sc.Name, Created: time.Now().UTC()}
	}
	if err := attributeChat(c, src); err != nil {
		return 0, err
	}
	if sc.Name != "" {
		c.Name = sc.Name
	}
	if sc.Kind != "" {
		c.Kind = sc.Kind
	}
	// Nothing new since the last run (the list's time is the last message's).
	if ok && !sc.UpdatedAt.IsZero() && !sc.UpdatedAt.After(c.LastAt) {
		return 0, nil
	}
	cursor := c.Cursor
	limit := 100
	if cursor == "" {
		limit = or(e.FirstPage, 100)
	}
	total := 0
	cut := e.textCutoff()
	for page := 0; page < or(e.PagesPerChat, 10); page++ {
		msgs, newer, more, err := src.Messages(ctx, sc, cursor, limit)
		if err != nil {
			// Earlier pages are in the day files already: keep their cursor, or the next run writes them again.
			if total > 0 {
				if serr := e.saveArchived(c, cursor, total, sc.UpdatedAt); serr != nil {
					e.logf("archive %s: save progress: %v", c.ID, serr)
				}
			}
			return total, err
		}
		var lines []Line
		lastAt := c.LastAt
		for _, m := range msgs {
			// Already archived: the cursor's own message, or (topic groups, read from the newest page each time) anything
			// not newer than the last archived message. Past the retention: the newest page of a quiet chat goes back years.
			if m.Position != "" && m.Position == cursor || c.Messages > 0 && !m.At.After(c.LastAt) || m.At.Before(cut) {
				continue
			}
			l := e.line(ctx, src.Download, c, m)
			if l.Text == "" {
				continue
			}
			lines = append(lines, l)
			e.notePerson(c, src.Name(), m)
			c.Mine = c.Mine || m.Mine
			if m.At.After(c.LastAt) {
				c.LastAt = m.At
			}
		}
		if err := e.Store.AppendMessages(c, lines); err != nil {
			// This page is not archived: LastAt goes back to before it, or the next run skips its messages as seen.
			// The earlier pages are, so keep their cursor as when a fetch fails.
			c.LastAt = lastAt
			if total > 0 {
				if serr := e.saveArchived(c, cursor, total, sc.UpdatedAt); serr != nil {
					e.logf("archive %s: save progress: %v", c.ID, serr)
				}
			}
			return total, err
		}
		total += len(lines)
		if newer != "" {
			cursor = newer
		}
		// Topic groups only page backwards: one page per run, the newest.
		if !more || sc.Topic || newer == "" {
			break
		}
	}
	return total, e.saveArchived(c, cursor, total, sc.UpdatedAt)
}

// saveArchived records how far a chat's archive got: the cursor to go on from and the n lines written. c is the copy
// the run started from and changed as it read; the chat is read again under chatMu and gets only what the run owns
// (name, kind, cursor, LastAt, the owner's part, the people it noted, the counters), so what a history import or a
// compression wrote meanwhile stays. c gets the chat as written.
func (e *Engine) saveArchived(c *Chat, cursor string, n int, listed time.Time) error {
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	if err := e.Store.recoverIngest(c.ID); err != nil {
		return err
	}
	cur, ok := e.Store.Chat(c.ID)
	if !ok {
		cur = c
		cur.Messages, cur.Pending = 0, 0
	} else {
		cur.Name, cur.Kind = c.Name, c.Kind
		cur.Mine = cur.Mine || c.Mine
		for _, p := range c.People {
			cur.People = addUnique(cur.People, p)
		}
		if c.LastAt.After(cur.LastAt) {
			cur.LastAt = c.LastAt
		}
	}
	cur.Cursor = cursor
	cur.Messages += n
	cur.Pending += n
	if cur.LastAt.IsZero() {
		cur.LastAt = listed
	}
	if err := e.Store.PutChat(cur); err != nil {
		return err
	}
	*c = *cur
	e.index(KindChat, c.ID, c.Name, c.Tagging, c.OneLine, c.LastAt)
	return nil
}

// docLink is a link to a Feishu or Lark document, wiki page or minutes in a message: each becomes a stub item
// (noteDoc) keyed by its token, which a source that reads the content itself (the Lark user sync) later fills in
// (CollectItems' link-token alignment, items_canonical.go). The token is only a leading alphanumeric run;
// parseKBDocURL applies the per-kind length and truncation rules before a stub is written.
var docLink = lazyre.New(`(?i)https?://(?:[\w-]+\.)*(?:feishu\.cn|larksuite\.com|larkoffice\.com)/(?:[\w.~-]+/)*?(?:docx|docs|doc|wiki|sheets|sheet|base|bitable|mindnotes|slides|minutes|file)/[A-Za-z0-9]+`)

// parseKBDocURL recognises the same Lark document hosts and path kinds as the link-token alignment. known is false
// for any other host or path; noteDoc keeps accepting those because its tests and generic callers use arbitrary
// URLs. For a known document path, valid is false for an empty, truncated or wrong-length token.
func parseKBDocURL(raw string) (kind, token string, known, valid bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false, false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", "", false, false
	}
	host := strings.ToLower(u.Hostname())
	knownHost := false
	for _, h := range []string{"feishu.cn", "larksuite.com", "larkoffice.com"} {
		if host == h || strings.HasSuffix(host, "."+h) {
			knownHost = true
			break
		}
	}
	if !knownHost {
		return "", "", false, false
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+1 < len(segs); i++ {
		s := strings.ToLower(segs[i])
		if !linkKinds[s] {
			continue
		}
		seg := segs[i+1]
		end := 0
		for end < len(seg) {
			c := seg[end]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
				end++
				continue
			}
			break
		}
		token = seg[:end]
		return s, token, true, token != "" && !docLinkEllipsis(seg[end:]) && validDocTokenLength(s, token)
	}
	return "", "", false, false
}

// validDocTokenLength mirrors the syncalgo parser: 27 characters for docx, wiki and base tokens, while older
// spreadsheets keep their 22-character form and current ones use 27. Other kinds have variable legacy identifiers.
func validDocTokenLength(kind, token string) bool {
	switch kind {
	case "docx", "wiki", "base", "bitable":
		return len(token) == 27
	case "sheets", "sheet":
		return len(token) == 22 || len(token) == 27
	default:
		return len(token) >= 16
	}
}

// docLinkEllipsis reports whether an ellipsis immediately follows a token. A preview can cut a link there and append
// either form, in the middle of a quoted message or at its end. Percent-encoded spellings are accepted as well.
func docLinkEllipsis(s string) bool {
	if strings.HasPrefix(s, "…") || strings.HasPrefix(s, "...") {
		return true
	}
	const encodedLen = len("%E2%80%A6")
	return len(s) >= encodedLen && (strings.EqualFold(s[:encodedLen], "%E2%80%A6") || strings.EqualFold(s[:encodedLen], "%2E%2E%2E"))
}

// messageDocLinks returns the valid document links in message text, at most five as before. The text after each
// regexp match is inspected too: the match ends before CJK text and punctuation, so a trailing Unicode ellipsis is
// not part of the URL it returned.
func messageDocLinks(text string) []string {
	matches := docLink.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}
	links := make([]string, 0, min(5, len(matches)))
	for _, loc := range matches {
		u := text[loc[0]:loc[1]]
		if docLinkEllipsis(text[loc[1]:]) {
			continue
		}
		if _, _, known, valid := parseKBDocURL(u); !known || !valid {
			continue
		}
		links = append(links, u)
		if len(links) == 5 {
			break
		}
	}
	return links
}

// DownloadFunc saves one media path of a message to dst (Source.Download, or a connector's attachments).
type DownloadFunc func(ctx context.Context, media, dst string) error

// line turns a message into an archive line; images and files are saved under attachments/<day>/ while the message
// is within its source's attachment days (AttachmentDaysFor). download nil: none are.
func (e *Engine) line(ctx context.Context, download DownloadFunc, c *Chat, m SourceMessage) Line {
	return e.buildLine(ctx, download, c, m, false, e.AttachmentDaysFor(c.Source))
}

// buildLine is line with the message's attachment days (the selection's decision, else AttachmentDaysFor); history
// (WriteHistory) downloads images only, writes a placeholder naming the kind of any other attachment, and notes no
// documents (imported history is archive only: nothing for the model to tag).
func (e *Engine) buildLine(ctx context.Context, download DownloadFunc, c *Chat, m SourceMessage, history bool, attDays int) Line {
	sender := m.SenderName
	if m.Mine {
		sender = "我" // i18n-ignore: archive data
	}
	if sender == "" {
		sender = "?"
	}
	text := strings.TrimSpace(m.Text)
	if m.Type == "SYSTEM" && text == "" {
		return Line{}
	}
	day := m.At.In(e.Store.Zone()).Format("2006-01-02")
	recent := time.Since(m.At) <= time.Duration(attDays)*24*time.Hour
	if history {
		if !isImage(m.Type) && len(m.Media) == 0 && text == "" {
			if p := mediaPlaceholder(m.Type); p != attachmentPlaceholder {
				text = p // a voice message or video that came without its media reference
			}
		}
		for i, media := range m.Media {
			if !historyImage(m.Type, media) {
				kind := m.Type
				if kind == "POST" { // a post's embedded video or file, by its reference
					kind = mediaKind(kind, media)
				}
				text += " " + mediaPlaceholder(kind)
				continue
			}
			text += " " + e.attach(ctx, download, c, m, i, media, day, recent)
		}
		return Line{At: m.At, Sender: sender, Text: appendFallbackReactions(strings.TrimSpace(text), m)}
	}
	if !recent {
		if len(m.Media) > 0 {
			text += " " + attachmentPlaceholder
		}
		return Line{At: m.At, Sender: sender, Text: appendFallbackReactions(strings.TrimSpace(text), m)}
	}
	for i, media := range m.Media {
		text += " " + e.attach(ctx, download, c, m, i, media, day, true)
	}
	for _, u := range messageDocLinks(text) {
		e.noteDoc(u, c, m.At)
	}
	return Line{At: m.At, Sender: sender, Text: appendFallbackReactions(text, m)}
}

// attachmentPlaceholder stands for an attachment that is not saved (too old, not downloaded, or failed).
const attachmentPlaceholder = "[附件]" // i18n-ignore: archive data

// attach saves a message's i-th media into the content-addressed pool (attachments/by-hash/<sha256[:2]>/<sha256><ext>),
// deduplicating identical payloads across chats and days, and returns the markdown link the line gets or the
// placeholder when it is not saved.
func (e *Engine) attach(ctx context.Context, download DownloadFunc, c *Chat, m SourceMessage, i int, media, day string, recent bool) string {
	if !recent || download == nil {
		return attachmentPlaceholder
	}
	tmp, err := e.Store.attachmentTempFile()
	if err != nil {
		e.failed.Add(1)
		return attachmentPlaceholder
	}
	defer os.Remove(tmp)
	if err := download(ctx, media, tmp); err != nil {
		if !errors.Is(err, ErrDownloadAborted) { // an aborted write keeps nothing of the line anyway
			e.failed.Add(1)
		}
		return attachmentPlaceholder
	}
	rel, err := e.Store.storeAttachmentFromTemp(tmp, media, m.Type)
	if err != nil {
		e.failed.Add(1)
		return attachmentPlaceholder
	}
	return fmt.Sprintf("%s(%s)", attachmentPlaceholder, rel)
}

// A filename must keep the raw identity, including punctuation, case and long
// suffixes. Lowercase full hashes stay distinct on case-insensitive filesystems.
// Missing IDs have no replay identity: give each delivery's attachment its own
// name instead of overwriting the previous anonymous message's file. Existing
// links and files keep their names; no legacy filename is reused or rewritten.
func attachmentName(id string, i int, media, typ string) string {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	if id == "" {
		key = "anonymous-" + strings.ToLower(rand.Text())
	}
	return fmt.Sprintf("message-%s-%d%s", key, i, extOf(media, typ))
}

// isImage: a message whose media are pictures (a rich-text post's are its inline images).
func isImage(typ string) bool { return typ == "IMAGE" || typ == "POST" }

// historyImage: imported history downloads this media of a message. An image message's are pictures; a rich-text
// post's are mostly its inline images, but a post can embed a video or a file too, so one whose reference names a
// file type that is no picture is not downloaded (the import downloads images only; the downloader also refuses
// what does not come back as an image).
func historyImage(typ, media string) bool {
	switch typ {
	case "IMAGE":
		return true
	case "POST":
		return mediaKind(typ, media) == typ
	}
	return false
}

// mediaKind is the type a media reference says it is by its file extension (VIDEO, FILE, AUDIO), else typ.
func mediaKind(typ, media string) string {
	ext := strings.ToLower(filepath.Ext(strings.SplitN(media, "?", 2)[0]))
	switch ext {
	case ".mp4", ".mov", ".m4v", ".avi", ".mkv", ".webm":
		return "VIDEO"
	case ".mp3", ".m4a", ".aac", ".amr", ".wav", ".ogg", ".opus", ".silk":
		return "AUDIO"
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".zip", ".rar", ".7z", ".txt", ".csv", ".key", ".pages", ".numbers":
		return "FILE"
	}
	return typ
}

// mediaPlaceholder names the kind of an attachment imported history does not download.
func mediaPlaceholder(typ string) string {
	switch typ {
	case "VIDEO", "MEDIA":
		return "[视频]" // i18n-ignore: archive data
	case "FILE":
		return "[文件]" // i18n-ignore: archive data
	case "AUDIO", "VOICE":
		return "[语音]" // i18n-ignore: archive data
	}
	return attachmentPlaceholder
}

func extOf(media, typ string) string {
	if ext := filepath.Ext(strings.SplitN(media, "?", 2)[0]); ext != "" && len(ext) <= 6 {
		return ext
	}
	if typ == "IMAGE" || typ == "POST" {
		return ".jpg"
	}
	return ""
}

// notePerson links the sender and the chat both ways. The person is read again and written under personMu
// (updatePerson), so another writer's chats, projects or tags are kept.
func (e *Engine) notePerson(c *Chat, source string, m SourceMessage) {
	if m.Mine {
		if e.MineObserved != nil {
			handles := slices.Clone(m.SenderHandles)
			if m.SenderID != "" {
				handles = append(handles, Handle{Kind: source, Value: m.SenderID})
			}
			e.MineObserved(source, m.SenderName, handles)
		}
		return
	}
	if m.SenderID == "" {
		return
	}
	pid := PersonID(source, m.SenderID)
	linked := false
	create := func() *Person {
		return &Person{ID: pid, Source: source, SourceID: m.SenderID, Name: m.SenderName, Connector: c.Connector}
	}
	p, written, err := e.Store.updatePerson(pid, false, create, func(p *Person) bool {
		if p.Status == "ignored" || (p.Connector != "" && p.Connector != c.Connector) {
			return false
		}
		linked = true
		attributed := false
		if p.Connector == "" && c.Connector != "" {
			known := len(p.Chats) > 0
			for _, id := range p.Chats {
				if id == c.ID {
					continue
				}
				other, exists := e.Store.Chat(id)
				if !exists || other.Connector != c.Connector {
					known = false
					break
				}
			}
			if known {
				p.Connector = c.Connector
				attributed = true
			}
		}
		nameChanged := false
		if m.SenderName != "" && p.Name != m.SenderName {
			p.Name = m.SenderName
			nameChanged = true
		}
		before, seen := len(p.Chats), p.LastSeen
		p.Chats = addUnique(p.Chats, c.ID)
		if m.At.After(p.LastSeen) {
			p.LastSeen = m.At
		}
		e.addHandles(pid, m.SenderHandles)
		// Only write when something a reader cares about changed (not on every message of a busy group).
		return !p.Persisted || attributed || nameChanged || len(p.Chats) != before || p.LastSeen.Sub(seen) > time.Hour
	})
	if linked {
		c.People = addUnique(c.People, pid)
	}
	if written && err == nil {
		e.index(KindPerson, p.ID, p.Name, p.Tagging, p.Note, p.LastSeen)
	}
}

// noteDoc remembers a document link seen in a chat. Under a selection it writes no stub for a document the user keeps
// from being read (a per-item read false) nor one already past its days (Selection.DocDays: a per-item days, as a stub
// has no signals), so neither an excluded nor a pruned document comes back through an old message that links it.
func (e *Engine) noteDoc(u string, chat *Chat, at time.Time) {
	id := SafeID(u[strings.LastIndex(u, "/")+1:])
	pathKind, token, known, valid := parseKBDocURL(u)
	if known {
		if !valid {
			return
		}
		// The URL may carry a query or fragment; the token, not the raw final path segment, is the item identity.
		id = SafeID(token)
	}
	// A minutes link is a meeting: the Lark user sync files the minutes themselves under meetings with the same token,
	// so the stub and the synced minutes are one item.
	kind := KindDoc
	if pathKind == "minutes" || (!known && strings.Contains(u, "/minutes/")) {
		kind = KindMeeting
	}
	if _, ok, err := e.Store.itemMetadata(context.Background(), kind, id); err != nil || ok {
		return
	}
	now := time.Now().UTC()
	it := &Item{Kind: kind, ID: id, URL: u, At: at, Where: chat.ID, Source: chat.Connector, Seen: now}
	if sel := e.selection(); sel != nil {
		if x := sel.Item(chat.Connector, ItemDoc, id); x != nil && !x.Read {
			return
		}
		if days, ok := sel.DocDays(DocFacts{Source: chat.Connector, ID: id}); ok && docExpired(it, now, days) {
			return
		}
	}
	if canonical, ok := e.Store.canonicalItemByName(kind, id); ok {
		// The canonical record already knows this alias. Merge the link sighting instead of recreating the
		// hollow file that a previous reconciliation removed. A repeat with nothing new returns before any
		// full-item read or metadata lock.
		if !e.restrictedSightingChanges(canonical, it) {
			return
		}
		_, _, _ = e.convergeHollowPair(kind, canonical.ID, "", it)
		return
	}
	_ = e.Store.PutItem(it)
}
