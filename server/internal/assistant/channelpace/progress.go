package channelpace

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	progressStepsMost = 4   // the latest steps a progress message shows
	progressLiveMost  = 800 // how much of the end of what is being written, in characters

	// runMessageKey is the run's Ext key for the message its progress is in, the Lark bot's card too: the root drops it
	// with the turn, so the next turn of a held run writes a message of its own and leaves the answer alone.
	runMessageKey = "card"
	// noMessage: the progress message of this turn cannot be changed, so nothing more is sent for it.
	noMessage = "-"
)

// Progress is a run's progress in a plugin's channel: one message with what the turn is doing, changed in place as it
// goes on, which the answer then replaces.
type Progress struct {
	view channel.View
	run  channel.Run
	l    i18n.Lang
	call channelroute.ChannelsCall
	logf func(string, ...any)
}

// NewProgress is run's progress in channel view; run is a copy.
func NewProgress(view channel.View, run channel.Run, l i18n.Lang, call channelroute.ChannelsCall, logf func(string, ...any)) Progress {
	return Progress{view: view, run: run, l: l, call: call, logf: logf}
}

// Draws: the channel can change a message it sent, and only the owner reads the chat, since steps name files and commands.
func (p Progress) Draws() bool {
	return connectedIM(p.view, p.run.Channel) && p.view.Capabilities.Progress && channel.PrivateReply(p.run.Ext)
}

// Show writes the progress as it is now. It answers what the run is to keep under Ext's "card" when that changed.
func (p Progress) Show(ctx context.Context, took time.Duration, steps []string, live string) (keep string) {
	if !p.Draws() {
		return ""
	}
	text := channel.Split(progressText(p.l, took, steps, live), p.view.Capabilities.MaxText)[0]
	if p.run.Ext[runMessageKey] != "" {
		p.edit(ctx, text)
		return ""
	}
	id, err := channelroute.SendCard(ctx, p.call, p.view, turnRef(&p.run)+":progress", text, p.run.ReplyTo, nil)
	if err != nil {
		p.logf("channels: %s: progress: %v", p.view.ID, err)
	}
	return textfmt.FirstNonEmpty(id, noMessage)
}

// Into has the answer sent under ref take the message's place when it is one piece without pictures; it reports whether
// it did. Any other answer goes out as always, and the message says that the turn is over.
func (p Progress) Into(ctx context.Context, ref string, took time.Duration) func(params map[string]any) bool {
	ended := false
	return func(params map[string]any) bool {
		text, _ := params["text"].(string)
		_, pictures := params["images"]
		_, files := params["files"]
		// Only a send can return the receipt for work that outlives this turn.
		if params["ref"] == ref && !pictures && !files && params["work_pending"] != true {
			if p.edit(ctx, text) {
				ended = true
				return true
			}
			return false
		}
		if !ended {
			ended = true
			p.End(ctx, took)
		}
		return false
	}
}

// End says on the message that the turn is over.
func (p Progress) End(ctx context.Context, took time.Duration) {
	p.edit(ctx, i18n.T(p.l, "assistant-channels_plugin.progress_done", i18n.Args{"took": channel.Duration(p.l, took)}))
}

// Fold says on the message that a later one gets the answer.
func (p Progress) Fold(ctx context.Context) { p.edit(ctx, i18n.T(p.l, "assistant-feishu.folded")) }

func (p Progress) edit(ctx context.Context, text string) bool {
	message := p.run.Ext[runMessageKey]
	if message == "" || message == noMessage || !p.Draws() {
		return false
	}
	err := channelroute.EditMessage(ctx, p.call, p.view.ID, message, text)
	if err != nil {
		p.logf("channels: %s: progress: %v", p.view.ID, err)
	}
	return err == nil
}

// progressText is the time so far, the latest steps and the end of what is being written.
func progressText(l i18n.Lang, took time.Duration, steps []string, live string) string {
	lines := []string{i18n.T(l, "assistant-channels_plugin.progress_took", i18n.Args{"took": channel.Duration(l, took)})}
	if earlier := len(steps) - progressStepsMost; earlier > 0 {
		lines = append(lines, i18n.T(l, "assistant-channels_plugin.progress_earlier", i18n.Args{"count": earlier}))
		steps = steps[earlier:]
	}
	for _, step := range steps {
		if step = textfmt.OneLine(step); step != "" {
			lines = append(lines, "- "+textfmt.Clip(step, 200))
		}
	}
	if words := []rune(strings.TrimSpace(live)); len(words) > progressLiveMost {
		lines = append(lines, "…"+string(words[len(words)-progressLiveMost:]))
	} else if len(words) > 0 {
		lines = append(lines, string(words))
	}
	return strings.Join(lines, "\n")
}
