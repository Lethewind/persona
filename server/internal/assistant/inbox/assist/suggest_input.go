package assist

import (
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// suggestReported is one externally visible step the processing conversation says it or an Agent took. The hub
// records the statement without treating it as execution the program observed.
type suggestReported struct {
	Text string `json:"text"`
	By   string `json:"by"`
}

// SuggestReported names the reported-step shape outside this package without making the record an exported one.
type SuggestReported = suggestReported

// suggestIn is one inbox_suggest call: what the conversation says it did and the item or task it names.
type suggestIn struct {
	Kind      string                              `json:"kind"`
	Text      string                              `json:"text"`
	Note      string                              `json:"note"`
	Handback  bool                                `json:"handback"`
	Outcome   string                              `json:"outcome"`
	Recap     string                              `json:"recap"`
	Title     string                              `json:"title"`
	Summary   string                              `json:"summary"`
	Machine   string                              `json:"machine"`
	Session   string                              `json:"session"`
	Cwd       string                              `json:"cwd"`
	Tier      string                              `json:"tier"`
	Model     string                              `json:"model"`
	Readonly  bool                                `json:"readonly"`
	Due       string                              `json:"due"`
	Related   []string                            `json:"related"`
	Links     []assistantwire.InboxSuggestionLink `json:"links,omitempty"`
	Artifacts []assistantwire.InboxSuggestionLink `json:"artifacts,omitempty"`
	Mentions  []connector.InboxMention            `json:"mentions"`
	Changes   []assistantwire.DocChange           `json:"changes"`
	Follow    *assistantwire.TwinFollowInput      `json:"follow"`
	Reported  *suggestReported                    `json:"reported"`
	TaskLink  *assistantwire.TwinTaskLinkInput    `json:"task_link,omitempty"`
	// Item names the event: needed from a conversation it was handed to (Hand to AI).
	Item           string `json:"item"`
	ProcessingTurn string `json:"processing_turn"`
}

// SuggestIn names the suggestion input outside this package; the defined record itself stays unexported.
type SuggestIn = suggestIn

// Check validates and normalizes the tool input in place. The caller maps a refusal to its own tool-facing error type.
func (in *suggestIn) Check() error {
	repText, repBy := "", ""
	if in.Reported != nil {
		repText, repBy = in.Reported.Text, in.Reported.By
	}
	var validateLink func() error
	if in.TaskLink != nil {
		validateLink = func() error { return taskapp.ValidateTwinTaskLink(in.TaskLink) }
	}
	kind, text, outcome, machine, session, due, tier, model, rText, rBy, err := inboxreconcile.CheckSuggestCore(
		in.Kind, in.Text, in.Outcome, in.Machine, in.Session, in.Item, in.Due, in.Recap, in.Tier, in.Model,
		in.Handback, in.Readonly, in.Follow != nil, in.TaskLink != nil, len(in.Changes) > 0, len(in.Mentions) > 0,
		in.Reported != nil, repText, repBy, validateLink, outboundtext.DraftPlaceholder,
	)
	if err != nil {
		return err
	}
	in.Kind, in.Text, in.Outcome, in.Machine, in.Session, in.Due, in.Tier, in.Model = kind, text, outcome, machine, session, due, tier, model
	if in.Reported != nil {
		in.Reported.Text, in.Reported.By = rText, rBy
	}
	if len(in.Mentions) > 0 {
		normalized, err := outboundtext.NormalizeReplyMentions(in.Text, in.Mentions)
		if err != nil {
			return err
		}
		in.Mentions = normalized
	}
	return nil
}
