// Package logread reads durable conversation rows and projects physical items onto logical histories.
//
//persona:layer application
package logread

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Bound retains small normalized items verbatim and bounds every other field together.
// It does not mutate input or pretend a runtime's truncated/lazy/folded page is complete.
func Bound(it proto.Item) (logwire.Item, error) {
	if !conversationlog.ValidIdentity(it.ID, it.Seq, it.Role, it.Kind) {
		return logwire.Item{}, errors.New("invalid conversation item identity")
	}
	raw, err := json.Marshal(it)
	if err != nil {
		return logwire.Item{}, err
	}
	complete := it.FullSize == 0 && it.Fold == nil && it.Kind != proto.KindVisualization &&
		(it.Image == nil || (!it.Image.Lazy && it.Image.Data != ""))
	row := logwire.Item{Item: it, Complete: complete, SourceBytes: len(raw)}
	if len(raw) <= logwire.MaxItemBytes {
		return row, nil
	}
	// An overflow can be in any nested metadata, not only Text or ToolInput.
	// Keep a bounded skeleton and the runtime item reference for on-demand recovery.
	prefix := conversationlog.Prefix
	row.Item = proto.Item{ID: it.ID, Seq: it.Seq, TS: it.TS, Role: it.Role, Kind: it.Kind,
		Text: prefix(it.Text, logwire.PreviewBytes), ToolName: prefix(it.ToolName, 256),
		ToolUseID: prefix(it.ToolUseID, 512), ClientMsgID: prefix(it.ClientMsgID, 512),
		IsError: it.IsError, Queued: it.Queued, Wake: it.Wake,
		FullSize: max(it.FullSize, len(it.Text))}
	row.Item.From = prefix(it.From, 512)
	if it.Source != nil {
		row.Item.Source = &proto.MessageSource{
			Kind:             prefix(it.Source.Kind, 64),
			ConversationID:   prefix(it.Source.ConversationID, 512),
			Title:            prefix(it.Source.Title, 512),
			Push:             prefix(it.Source.Push, 64),
			ScheduleRunID:    prefix(it.Source.ScheduleRunID, 512),
			TaskResultTurnID: proto.TaskResultTurnID(prefix(string(it.Source.TaskResultTurnID), 512)),
			OwnerSubscribed:  it.Source.OwnerSubscribed,
			OwnerQuoted:      it.Source.OwnerQuoted,
		}
	}
	if it.Injected != nil {
		row.Item.Injected = &proto.Injected{Kind: prefix(it.Injected.Kind, 64), State: prefix(it.Injected.State, 64),
			Level: prefix(it.Injected.Level, 64), Title: prefix(it.Injected.Title, 512),
			Machine: prefix(it.Injected.Machine, 512), TodoID: prefix(it.Injected.TodoID, 512), Line: prefix(it.Injected.Line, logwire.PreviewBytes)}
	}
	if it.Image != nil {
		row.Item.Image = &proto.Image{Mime: prefix(it.Image.Mime, 128), Lazy: true,
			Width: it.Image.Width, Height: it.Image.Height}
	}
	row.Complete = false
	// Escaping can expand one preview byte into six JSON bytes. Bound the
	// serialized skeleton too, so one escaped output cannot block page ingestion.
	for budget := logwire.PreviewBytes; ; budget /= 2 {
		raw, err := json.Marshal(row.Item)
		if err != nil {
			return logwire.Item{}, err
		}
		if len(raw) <= logwire.MaxItemBytes {
			break
		}
		if budget == 0 {
			return logwire.Item{}, errors.New("conversation item reference exceeds limit")
		}
		row.Item.Text = prefix(row.Item.Text, budget/2)
		if row.Item.Injected != nil {
			row.Item.Injected.Line = prefix(row.Item.Injected.Line, budget/2)
		}
	}
	return row, nil
}
