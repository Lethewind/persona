package activityread

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func Dates(from, to time.Time, zone *time.Location) []string {
	first := from.In(zone)
	last := to.Add(-time.Nanosecond).In(zone)
	end := time.Date(last.Year(), last.Month(), last.Day(), 0, 0, 0, 0, time.UTC)
	day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.UTC)
	var dates []string
	for ; !day.After(end); day = day.AddDate(0, 0, 1) {
		dates = append(dates, day.Format(time.DateOnly))
	}
	return dates
}

func minuteInWindow(stamp string, zone *time.Location, from, to time.Time) bool {
	const layout = "2006-01-02 15:04"
	minute, err := time.ParseInLocation(layout, stamp, zone)
	if err != nil || minute.Format(layout) != stamp || minute.Before(from) || minute.Add(time.Minute).After(to) {
		return false
	}
	_, offset := minute.Zone()
	for _, nearby := range []time.Time{minute.Add(-24 * time.Hour), minute.Add(24 * time.Hour)} {
		_, other := nearby.Zone()
		alternate := minute.Add(time.Duration(offset-other) * time.Second)
		if alternate.Format(layout) == stamp && (alternate.Before(from) || alternate.Add(time.Minute).After(to)) {
			return false
		}
	}
	return true
}

func ChatDays(ctx context.Context, engine *kb.Engine, from, to time.Time, size int) ([]wire.ActivityChatDay, bool, error) {
	chats := engine.Store.Chats()
	slices.SortFunc(chats, func(left, right *kb.Chat) int { return strings.Compare(left.ID, right.ID) })
	out := []wire.ActivityChatDay{}
	remaining := size - envelopeBytes
	for _, chat := range chats {
		if chat.LastAt.Before(from) || tagged(chat.Tagging) {
			continue
		}
		for _, date := range Dates(from, to, engine.Store.ChatZone(chat.ID)) {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			messages, _, _, identity, err := engine.DayWithIdentity(chat.ID, date)
			if errors.Is(err, kb.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, false, err
			}
			if tagged(identity.Chat.Tagging) {
				continue
			}
			day := wire.ActivityChatDay{Date: date, Chat: identity.Chat.Name, Kind: wire.ActivityChatKindChat, Lines: []string{}}
			if identity.Chat.Source == "mail" {
				day.Kind = wire.ActivityChatKindMail
			}
			for _, message := range messages {
				at := identity.Messages[message.N].At
				if at.IsZero() {
					if len(message.Text) < 6 || !minuteInWindow(date+" "+message.Text[:5], identity.Zone, from, to) {
						continue
					}
				} else if at.Before(from) || !at.Before(to) {
					continue
				}
				if len(day.Lines) == 0 {
					header, _ := json.Marshal(day)
					remaining -= len(header) + 1
				}
				line, _ := json.Marshal(message.Text)
				remaining -= len(line) + 1
				if remaining < 0 || len(out) == maxDays {
					if len(day.Lines) != 0 {
						out = append(out, day)
					}
					return out, true, nil
				}
				day.Lines = append(day.Lines, message.Text)
			}
			if len(day.Lines) != 0 {
				out = append(out, day)
			}
		}
	}
	return out, false, nil
}

func Projects(store *kb.Store, from, to time.Time, limit int) ([]wire.ActivityProjectLine, bool) {
	const scanLimit = 200
	zone := store.Zone()
	partial := false
	var out []wire.ActivityProjectLine
	for _, project := range store.Projects() {
		if !project.Live() || project.Status == "ignored" || tagged(project.Tagging) || linked(store, project.Items) || slices.ContainsFunc(project.Chats, func(id string) bool {
			chat, ok := store.Chat(id)
			return ok && tagged(chat.Tagging)
		}) {
			continue
		}
		lines := store.Log(project.Slug, scanLimit+1)
		if len(lines) > scanLimit {
			partial = partial || lines[0] >= "- "+from.In(zone).Format("2006-01-02 15:04")
			lines = lines[1:]
		}
		for _, line := range lines {
			if len(line) >= 18 && strings.HasPrefix(line, "- ") && minuteInWindow(line[2:18], zone, from, to) {
				out = append(out, wire.ActivityProjectLine{Project: project.Name, Line: textfmt.Clip(line, source.WordsMax)})
			}
		}
	}
	slices.SortStableFunc(out, func(left, right wire.ActivityProjectLine) int { return strings.Compare(left.Line, right.Line) })
	return out[max(0, len(out)-limit):], partial || len(out) > limit
}

func Meetings(store *kb.Store, from, to time.Time, limit int) ([]wire.ActivityMinutes, bool, error) {
	recordings := store.Recordings()
	slices.SortStableFunc(recordings, func(left, right *kb.Recording) int { return right.StartedAt.Compare(left.StartedAt) })
	var out []wire.ActivityMinutes
	for _, recording := range recordings {
		if !recording.IsMeeting() || !recording.HasClock() || recording.StartedAt.Before(from) || !recording.StartedAt.Before(to) || tagged(recording.Tagging) ||
			linked(store, recording.Items) || hiddenMeeting(store, recording.Meeting) || hiddenMeeting(store, recording.ImportedMeeting) {
			continue
		}
		minutes, err := store.ReadMinutes(string(recording.ID))
		if errors.Is(err, kb.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if len(out) == limit {
			slices.Reverse(out)
			return out, true, nil
		}
		meeting := wire.ActivityMinutes{Title: minutes.Title, At: recording.StartedAt}
		for _, point := range minutes.Points {
			meeting.Points = append(meeting.Points, point.Text)
		}
		for _, decision := range minutes.Decisions {
			meeting.Decisions = append(meeting.Decisions, decision.Text)
		}
		for _, action := range minutes.Actions {
			meeting.Actions = append(meeting.Actions, action.What)
		}
		out = append(out, meeting)
	}
	slices.Reverse(out)
	return out, false, nil
}

func tagged(tags kb.Tagging) bool {
	if slices.ContainsFunc(tags.SensitiveCategories, kbwire.IsSensitiveCategory) {
		return true
	}
	return slices.ContainsFunc(tags.Tags, func(tag string) bool {
		return kbwire.IsSensitiveCategory(tag) || strings.TrimSpace(tag) == "健康" // i18n-ignore: legacy archive tag
	})
}

func hiddenItem(store *kb.Store, kind, id string) bool {
	item, ok := store.Item(kind, id)
	return ok && (knowledge.DocSensitive(item.Sensitive, item.Category) || tagged(item.Tagging))
}

func linked(store *kb.Store, refs []string) bool {
	return slices.ContainsFunc(refs, func(ref string) bool {
		kind, id, ok := strings.Cut(ref, "/")
		return ok && hiddenItem(store, kind, id)
	})
}

func hiddenMeeting(store *kb.Store, meeting *recordingwire.MeetingRef) bool {
	return meeting != nil && hiddenItem(store, string(meeting.Kind), string(meeting.ID))
}
