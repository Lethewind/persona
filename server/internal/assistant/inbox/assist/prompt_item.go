package assist

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PromptItemIn renders one item as a model prompt in language. The source supplies its kind wording and the
// connector-specific document fields.
func (s *Sorter) PromptItemIn(it *record.InboxItem, language string) prompts.InboxItem {
	return inboxreconcile.BuildInboxPromptItem(language, it.Kind, it.Source, s.desk.KindWords(it.Source, it.Kind), it.Context,
		it.Mail != nil && it.Mail.Direct, it.Connector, it.Doc, it.Lark, it.Moment)
}

// TriagePromptItem separates the newest message from the older conversation context the triage model sees. The
// larkcli DM path keeps its established bare-preview boundary; other connector chat items bundle earlier history in
// Context while Preview/Sender name only the newest message, so they get the same Latest boundary with the newest
// sender prefixed. Non-chat kinds and items without bundled history keep the flat rendering.
func (s *Sorter) TriagePromptItem(it *record.InboxItem, language string) prompts.InboxItem {
	p := s.PromptItemIn(it, language)
	if it.Connector == nil {
		return p
	}
	if rules, ok := s.desk.Rules(it.Source); ok {
		p.Latest = rules.InboxLatestText(it.Kind, it.Preview, it.Sender, it.Context)
	} else if inboxreconcile.IsConnectorChatKind(it.Kind) && strings.TrimSpace(it.Context) != "" {
		p.Latest = inboxreconcile.TriageConnectorLatestLine(it.Preview, it.Sender, textfmt.OneLine, textfmt.ClipRunes)
	}
	return p
}
