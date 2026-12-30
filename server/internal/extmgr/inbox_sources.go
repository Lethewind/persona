package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extmgr/sourcesubs"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/subscriptionsui"
)

// The manager's half of the built-in sources of the Inbox Sources pages (sourcesubs.BuiltinHost; #5278,
// docs/extensions/subscriptions.md "Pages"): the connectors' switches and rules, and mail's accounts. They are the ones
// Settings › Connectors and an extension's page already change, so either place shows the other's change.

func (b subscriptionHost) Reads() *sourcesubs.Reads  { return &b.h.inboxReads }
func (b subscriptionHost) InboxEvery() time.Duration { return inboxPoll }

func (b subscriptionHost) Describe(ctx context.Context, src *subscriptionsui.Builtin) {
	src.SyncHealth = b.h.projectConnectorSync(src.ID, src.SyncHealth, src.Inbox, src.Archive)
	if src.ID == "mail" {
		b.mail(ctx, src)
	}
	b.rules(src)
}

func (b subscriptionHost) SourceEntry(ctx context.Context, id string) (assistantwire.InboxSource, bool) {
	c := b.h.connectorOf(id)
	if c == nil {
		return assistantwire.InboxSource{}, false
	}
	in := assistantwire.InboxSource{ID: c.ID(), Name: connector.DisplayName(ctx, c), Extension: fromExtension(c.ID()), Migrated: isMigrated(c.ID())}
	withAbilities(&in, c)
	return in, true
}

// AccountOn is the mail account on domain.
func (b subscriptionHost) AccountOn(domain string) (source, account string) {
	h := b.h
	if h.mail == nil || h.connectors.Get("mail") == nil {
		return "", ""
	}
	if accounts, err := h.mail.ListAccounts(); err == nil {
		for _, a := range accounts {
			if _, d, ok := strings.Cut(strings.ToLower(a.Email), "@"); ok && d == domain {
				return "mail", a.Email
			}
		}
	}
	return "", ""
}

// mail is the mail source's accounts: every account's inbox is read each mail round, with no switch for it.
func (b subscriptionHost) mail(ctx context.Context, src *subscriptionsui.Builtin) {
	h := b.h
	if h.mail == nil {
		return
	}
	on := h.connectors.Feeds("mail", connector.FeedInbox) // its Add to Inbox switch (#5307)
	src.Inbox, src.InboxEvery, src.Mutable, src.Read = &on, int(inboxMailPoll/time.Second), true, nil
	health := h.mailSync(ctx)
	enabled := src.Status != connector.StateDisabled && !h.inboxVisibilityBlocksSource("mail")
	inboxOn := enabled && on
	src.SyncHealth = h.projectMailSync(health, enabled, src.Inbox, src.Archive)
	at := h.sourceHealthTime()
	if inboxOn {
		src.Read = syncInboxRead(health[connectorwire.SyncInboxAccounts][""].WithElapsed(at, inboxMailPoll))
	}
	accounts, err := h.mail.ListAccounts()
	if err != nil {
		return
	}
	for _, a := range accounts {
		out := subscriptionsui.Account{ID: a.ID.String(), Name: a.Email}
		if inboxOn {
			out.Read = syncInboxRead(health[connectorwire.SyncInboxAccount][connectorwire.SyncSubject(a.ID)].WithElapsed(at, inboxMailPoll))
			if out.Read == nil {
				out.Read = h.inboxReads.Get("mail:" + a.ID.String())
				if out.Read != nil && out.Read.Error != "" {
					out.Read = nil
				}
			}
		}
		src.Accounts = append(src.Accounts, out)
	}
}

func syncInboxRead(h connectorwire.SyncHealth) *subscriptionsui.Read {
	if h.LastAttemptAt.IsZero() {
		return nil
	}
	r := &subscriptionsui.Read{At: h.LastAttemptAt}
	if h.Alertable() {
		r.Error = string(h.Code)
	}
	if !h.LastSuccessAt.IsZero() {
		r.OK = &h.LastSuccessAt
	}
	return r
}

// rules are a source's own triage rules where it can have them: a plugin's that declares triage_rules, lark-cli's
// option; the others' items follow the Inbox's rules.
func (b subscriptionHost) rules(src *subscriptionsui.Builtin) {
	h := b.h
	if src.Extension != "" && h.extensions != nil {
		if p := h.extensions.reg.Get(src.Extension); p != nil && declaresTriageRules(p.Schema) {
			src.RulesOwn, src.Rules, src.RulesLocked = true, h.extensionTriageRules(src.Extension), p.ReadOnly()
		}
		return
	}
	if rules, ok := h.InboxSourceRules(src.ID); ok && rules.InboxTriageRules() {
		var o struct {
			Rules string `json:"triage_rules"`
		}
		_ = json.Unmarshal(h.optionsOf(src.ID), &o)
		src.RulesOwn, src.Rules = true, strings.TrimSpace(o.Rules)
	}
}

// SetFeed is the connector's own switch.
func (b subscriptionHost) SetFeed(ctx context.Context, id string, feed connector.Feed, on bool) error {
	if b.h.connectors.Get(id) == nil {
		return fmt.Errorf("no connector %q", id)
	}
	return b.h.setConnectorFeed(ctx, id, feed, on)
}

func (b subscriptionHost) SetRules(ctx context.Context, id, rules string) error {
	h := b.h
	c := h.connectors.Get(id)
	if c == nil {
		return fmt.Errorf("no connector %q", id)
	}
	rules = strings.TrimSpace(rules)
	if hp := h.extensions.ownerOf(c); hp != nil {
		title := i18n.T(h.userLang(), "hub-self_settings_sources.title", i18n.Args{"name": connector.DisplayName(ctx, c)})
		raw, _ := json.Marshal(rules)
		change, err := h.setExtensionTriageRules(hp.id, title, raw)
		if err != nil {
			return err
		}
		if change.apply == nil { // unchanged
			return nil
		}
		_, err = change.apply(ctx, nil)
		return err
	}
	sourceRules, ok := h.InboxSourceRules(id)
	if !ok || !sourceRules.InboxTriageRules() {
		return errors.New("this source has no triage rules of its own")
	}
	edit := func(before json.RawMessage) (json.RawMessage, error) {
		var o map[string]json.RawMessage
		if err := json.Unmarshal(before, &o); err != nil || o == nil {
			o = map[string]json.RawMessage{}
		}
		o["triage_rules"], _ = json.Marshal(rules)
		return json.Marshal(o)
	}
	return h.changeConnectorSettings(ctx, id, connectorPatch{editOptions: edit})
}
