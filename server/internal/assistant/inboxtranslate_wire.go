package assistant

import (
	"context"
	"sort"

	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The translation component's side of the root package (internal/assistant/inboxtranslate): the component on first
// use, its Host, and the inbox's side of translation, which reads and writes the inbox's book under its lock and so
// stays with the inbox — the background pass that translates new mail into its item before it is opened, the
// translation an item keeps of a mail, and a mail folder's generation, which keys a mail's translation in the cache.

// inboxtranslate is the Service's translation component (internal/assistant/inboxtranslate), which the inbox's book
// holds, where the translation cache was. A Service gets it at its first use, a Service a test builds as a literal
// too, with nothing translated yet, as the book's cache and the Service's replies had before the move.
func (s *Service) inboxtranslate() *inboxtranslate.Component {
	if c := s.inbox.translation.Load(); c != nil {
		return c
	}
	s.inbox.translation.CompareAndSwap(nil, inboxtranslate.New(inboxtranslateHost{s, s, s}))
	return s.inbox.translation.Load()
}

// inboxtranslateHost is the translation component's Host: the Service it forwards to, held in a field (platform_host.go
// says why).
type inboxtranslateHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ inboxtranslate.Host = inboxtranslateHost{}

func (h inboxtranslateHost) MailBody(ctx context.Context, ref assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error) {
	return h.s.inboxMailBody(ctx, ref)
}

func (h inboxtranslateHost) MailGeneration(folder string) uint32 { return h.s.mailGeneration(folder) }

func (h inboxtranslateHost) ModelJSON(ctx context.Context, purpose string, system string, input string, maxTokens int, out any) error {
	return h.s.inboxModelJSON(ctx, purpose, system, input, maxTokens, out)
}

func (h inboxtranslateHost) Models() *models.Component { return h.s.models() }

func (h inboxtranslateHost) StoredMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target string, fingerprint string) (inboxtranslate.MailTranslation, bool) {
	return h.s.storedMailTranslation(ctx, ref, target, fingerprint)
}

type InboxTranslation = assistantwire.InboxTranslation

type translateJob struct {
	it      *InboxItem
	target  string
	account string
	mailbox string
	uid     uint32
	last    string
}

// translateInbox translates what needs it, in the background, one pass at a time.
func (s *Service) translateInbox(ctx context.Context) {
	// Like triageInbox: the pass outlives the caller, since a pull to refresh answers before it is done.
	ctx = context.WithoutCancel(ctx)
	if v, _ := s.settingsLastGood(ctx); !inboxTranslateEnabledOf(v) {
		return // automatic translation is off; POST /translate/mail still works
	}
	cfg := s.inboxConfig(ctx)
	targets := cfg.Translate
	if len(targets) == 0 {
		return
	}
	fingerprint, err := s.inboxtranslate().Fingerprint(ctx)
	b := &s.inbox
	if err != nil || !b.translating.TryLock() {
		return
	}
	b.mu.Lock()
	var jobs []translateJob
	for _, it := range b.items {
		uidCount := 0
		if it.Mail != nil {
			uidCount = len(it.Mail.UIDs)
		}
		for _, t := range targets {
			if !inboxtranslate.MailPassCandidate(it.Mail != nil, it.open(), uidCount, it.BodyOf == it.Last,
				it.Translations[t], it.Last, fingerprint, it.Title+"\n"+it.Preview, t) {
				continue
			}
			jobs = append(jobs, translateJob{it, t, it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[uidCount-1], it.Last})
		}
	}
	b.mu.Unlock()
	if len(jobs) == 0 {
		b.translating.Unlock()
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].it.UpdatedAt.After(jobs[j].it.UpdatedAt) }) // newest first
	go func() {
		defer b.translating.Unlock()
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			if v, _ := s.settingsLastGood(ctx); !inboxTranslateEnabledOf(v) {
				return // switched off while this pass was queued: the remaining jobs wait
			}
			allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, j.it)
			if visibilityErr != nil {
				s.logf("inbox: translate %s: chat visibility: %v", j.it.ID, visibilityErr)
				return
			}
			if !allowed {
				continue
			}
			t, err := s.inboxtranslate().MailFresh(ctx, assistantwire.InboxMailRef{AccountID: j.account, UID: j.uid, Mailbox: j.mailbox}, j.target, fingerprint)
			if err != nil {
				if paused, _ := modelPaused(err); paused { // the rest wait for the next pass
					return
				}
				s.logf("inbox: translate %s into %s: %v", j.it.ID, j.target, err)
				continue
			}
			b.mu.Lock()
			if j.it.Last != j.last { // new mail in the thread meanwhile: the next pass
				b.mu.Unlock()
				continue
			}
			w := beginWrite(j.it)
			if j.it.Translations == nil {
				j.it.Translations = map[string]*InboxTranslation{}
			}
			j.it.Translations[j.target] = &InboxTranslation{Subject: t.Subject, Preview: clip(oneLine(t.Text), 200), Text: t.Text,
				Clipped: t.Clipped, Of: j.last, ModelFingerprint: t.ModelFingerprint}
			b.settle(w)
			b.mu.Unlock()
			// Undone (#4981), the item holds what its row does: the next pass makes this one again, from the cache.
			s.saveWrites(ctx, []*inboxWrite{w}, "its translation")
		}
	}()
}

// storedMailTranslation is the translation an inbox item keeps of this mail, made by the model fingerprint names.
func (s *Service) storedMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (inboxtranslate.MailTranslation, bool) {
	if s.inboxReady(ctx) != nil {
		return inboxtranslate.MailTranslation{}, false
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	folder := assistantwire.MailFolderKey(ref.AccountID, ref.Mailbox)
	for _, it := range b.items {
		m := it.Mail
		if m == nil || m.folderKey() != folder || len(m.UIDs) == 0 || m.UIDs[len(m.UIDs)-1] != ref.UID {
			continue
		}
		if t := it.Translations[target]; t != nil && t.Of == it.Last && t.Text != "" && t.ModelFingerprint == fingerprint {
			return inboxtranslate.MailTranslation{Subject: t.Subject, Text: t.Text, Clipped: t.Clipped, ModelFingerprint: fingerprint}, true
		}
	}
	return inboxtranslate.MailTranslation{}, false
}

// mailGeneration is folder's generation: it goes up each time the server renumbers the folder's messages (a new
// UIDVALIDITY, inbox_mail.go), so a translation kept by a message's UID is never another message's.
func (s *Service) mailGeneration(folder string) uint32 {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mailBaselines[folder+"#e"]
}
