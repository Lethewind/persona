package recording

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	toolMeetingArtifacts = "meeting_artifacts"
	toolMeetingReadDoc   = "meeting_read_doc"
	artifactPreviewRunes = 400
)

// roomArtifacts delivers queued shared meeting artifacts (magic-share documents, chat images, files,
// and links, plus later updates) into recording id's ready meeting room, one message per look, right
// beside roomPhotos. An ask always goes first (the caller's gate and the room's one-ask turn slot).
// Like photos, an artifact whose sends fail photoSendTries times lets batches proceed and is retried
// under the same idempotent client_msg_id ("artifact-<recording_id>-<n>-v<version>").
func (s *Recordings) roomArtifacts(ctx context.Context, store roomStore, id string, r recordingwire.Recording, now time.Time, queued []recordingwire.RoomArtifact, rd *roomRead) (time.Time, bool) {
	if len(queued) == 0 {
		return time.Time{}, false
	}
	room := r.Conv.Room
	target, verdict := s.attendeeCheckRead(ctx, recordingwire.SessionRef{MachineID: room.MachineID, SessionID: room.SessionID}, now, id, rd)
	switch verdict {
	case "":
	case attendeeBusy:
		return now.Add(feedBusyPoll), true
	default:
		return now.Add(feedRetry), true
	}
	release, _, ok := s.room.take(id)
	if !ok {
		return now.Add(feedBusyPoll), true
	}
	defer release()

	loc := s.location(ctx)
	src := &proto.MessageSource{Kind: proto.SourceMeeting, Title: feedMeetingName(r, loc)}
	lang := string(s.lang(ctx))

	recID := string(r.ID)
	if canon, ok := recordingwire.RecordingID(recID); ok {
		recID = canon
	} else if canon, ok := recordingwire.RecordingID(id); ok {
		recID = canon
	} else if recID == "" {
		recID = strings.ToLower(strings.TrimSpace(id))
	}

	type artMsg struct {
		msgID string
		art   recordingwire.RoomArtifact
	}
	msgs := make([]artMsg, 0, len(queued))
	for _, a := range queued {
		msgs = append(msgs, artMsg{
			msgID: fmt.Sprintf("artifact-%s-%d-v%d", recID, a.N, a.Version),
			art:   a,
		})
	}
	tries := func(m artMsg) int {
		if n := s.room.photoTriesOf(m.msgID); n >= photoSendTries {
			return n
		}
		return 0
	}
	slices.SortStableFunc(msgs, func(a, b artMsg) int { return cmp.Compare(tries(a), tries(b)) })

	for _, m := range msgs {
		a := m.art
		var images []proto.Image
		if a.HasImage {
			mime, data, err := store.artifactImage(ctx, id, a.N)
			if err != nil {
				if !errors.Is(err, recordingwire.ErrArtifactNotFound) {
					s.logf("meeting %s: artifact %d image: %v", short(id), a.N, err)
				}
			} else if len(data) > 0 {
				images = []proto.Image{{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}}
			}
		}
		content := strings.TrimSpace(a.Content)
		truncated := false
		if utf8.RuneCountInString(content) > recordingwire.RoomArtifactRunes {
			content = textfmt.Clip(content, recordingwire.RoomArtifactRunes)
			truncated = true
		}
		text := prompts.RenderMeetingRoomArtifact(prompts.MeetingRoomArtifact{
			Lang:             lang,
			N:                a.N,
			Kind:             string(a.Kind),
			Source:           string(a.Source),
			At:               meetingClock(a.At),
			Sharer:           oneLine(a.Sharer),
			Title:            oneLine(a.Title),
			URL:              strings.TrimSpace(a.URL),
			Content:          content,
			Caption:          oneLine(a.Caption),
			Note:             oneLine(a.Note),
			UnreadableReason: oneLine(a.UnreadableReason),
			Updated:          a.Updated,
			Truncated:        truncated,
		})
		sent, n := s.roomSendPhoto(ctx, target.ref, m.msgID, text, src, images)
		switch {
		case sent:
			if err := store.writers.ArtifactForwarded(id, a.N, a.Version); err != nil {
				s.logf("meeting %s: artifact %d forwarded: %v", short(id), a.N, err)
			}
			return now.Add(feedBusyPoll), true
		case n < photoSendTries:
			return now.Add(feedRetry), true
		default:
			return now.Add(feedRetry), false
		}
	}
	return time.Time{}, false
}

// artifactsTool serves the room's meeting_artifacts tool: lists all shared artifacts captured in this
// meeting or returns the full stored content of one artifact when n is specified.
func artifactsTool(w *writers.Writers, recording string, args json.RawMessage, lang string) proto.ToolResult {
	var a struct {
		N *int `json:"n"`
	}
	if len(args) > 0 && json.Unmarshal(args, &a) != nil {
		return proto.TextResult("n must be a positive integer artifact number", true)
	}
	arts, _, err := w.Artifacts(recording)
	if err != nil {
		return proto.TextResult("this meeting's shared artifacts are not available now", true)
	}
	if len(arts) == 0 {
		return proto.TextResult("(no shared documents, links, or media have been captured in this meeting yet)", false)
	}
	if a.N != nil {
		if *a.N < 1 {
			return proto.TextResult("n must be a positive integer artifact number", true)
		}
		for _, art := range arts {
			if art.N == *a.N {
				return proto.TextResult(formatArtifactFull(art, lang), false)
			}
		}
		return proto.TextResult(fmt.Sprintf("there is no shared artifact %d in this meeting", *a.N), true)
	}
	items := make([]prompts.MeetingRoomArtifactListItem, 0, len(arts))
	for _, art := range arts {
		status := "shared"
		if art.Source == recordingwire.ArtifactSourceMagicShare {
			if art.EndedAt.IsZero() {
				status = "currently shared on screen"
			} else {
				status = "screen share ended"
			}
		}
		var preview string
		var fullRunes int
		if txt := strings.TrimSpace(art.Content); txt != "" {
			preview = textfmt.Clip(txt, artifactPreviewRunes)
			if nRunes := utf8.RuneCountInString(txt); nRunes > artifactPreviewRunes {
				fullRunes = nRunes
			}
		}
		items = append(items, prompts.MeetingRoomArtifactListItem{
			N:                art.N,
			Kind:             string(art.Kind),
			Source:           string(art.Source),
			At:               meetingClock(art.At),
			Status:           status,
			Sharer:           oneLine(art.Sharer),
			Title:            oneLine(art.Title),
			URL:              strings.TrimSpace(art.URL),
			Caption:          oneLine(art.Caption),
			Note:             oneLine(art.Note),
			UnreadableReason: oneLine(art.UnreadableReason),
			Preview:          preview,
			FullRunes:        fullRunes,
		})
	}
	return proto.TextResult(prompts.RenderMeetingRoomArtifactList(prompts.MeetingRoomArtifactList{
		Lang:  lang,
		Items: items,
	}), false)
}

func formatArtifactFull(art recordingwire.Artifact, lang string) string {
	status := ""
	if art.Source == recordingwire.ArtifactSourceMagicShare {
		if art.EndedAt.IsZero() {
			status = "currently shared on screen"
		} else {
			status = "screen share ended"
		}
	}
	return prompts.RenderMeetingRoomArtifactFull(prompts.MeetingRoomArtifactFull{
		Lang:             lang,
		N:                art.N,
		Kind:             string(art.Kind),
		Source:           string(art.Source),
		At:               meetingClock(art.At),
		Status:           status,
		Sharer:           oneLine(art.Sharer),
		Title:            oneLine(art.Title),
		URL:              strings.TrimSpace(art.URL),
		Caption:          oneLine(art.Caption),
		Note:             oneLine(art.Note),
		UnreadableReason: oneLine(art.UnreadableReason),
		Content:          strings.TrimSpace(art.Content),
	})
}

const sensitiveMeetingDocReason = "document is marked sensitive and cannot be opened in a meeting"

func readDocShortError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "reading that document timed out"
	case errors.Is(err, recordingwire.ErrArtifactNotFound):
		return "that document was not found"
	default:
		return "could not read that document right now"
	}
}

// artifactAllowsOwnerFallback reports whether a captured artifact may fall back to the owner's user token
// when the bot lacks access: screen-shared documents (magic_share) always qualify because they are already
// shown to the room, while meeting chat links qualify only when posted by the owner's open_id.
func artifactAllowsOwnerFallback(art recordingwire.Artifact) bool {
	return art.Source == recordingwire.ArtifactSourceMagicShare || art.OwnerShared
}

type meetingDocFilter func(content string, urls ...string) (filtered string, sensitive bool)

// readDocTool serves the room's meeting_read_doc tool: reads a recognized cloud document or wiki URL
// in read-only mode via the capture module's registered CaptureDocReader. Owner user-token fallback is
// permitted only when the requested document matches a screen-shared artifact or an owner-posted chat link
// captured in this meeting; links posted by other participants and arbitrary URLs use only the bot's identity.
func (s *Recordings) readDocTool(ctx context.Context, w *writers.Writers, filter meetingDocFilter, recording string, args json.RawMessage) proto.ToolResult {
	var a struct {
		URL      string `json:"url"`
		Artifact *int   `json:"artifact"`
	}
	if json.Unmarshal(args, &a) != nil {
		return proto.TextResult("provide url (a cloud document link) or artifact (an artifact number)", true)
	}
	arts, _, artsErr := w.Artifacts(recording)
	rawURL := strings.TrimSpace(a.URL)
	allowOwner := false
	if rawURL == "" && a.Artifact != nil {
		if *a.Artifact < 1 {
			return proto.TextResult("artifact must be a positive integer", true)
		}
		if artsErr != nil {
			return proto.TextResult("this meeting's shared artifacts are not available now", true)
		}
		for _, art := range arts {
			if art.N == *a.Artifact {
				rawURL = strings.TrimSpace(art.URL)
				allowOwner = rawURL != "" && artifactAllowsOwnerFallback(art)
				break
			}
		}
		if rawURL == "" {
			return proto.TextResult(fmt.Sprintf("shared artifact %d does not have a readable URL", *a.Artifact), true)
		}
	}
	if rawURL == "" {
		return proto.TextResult("url or artifact is required", true)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return proto.TextResult("url must be a valid http or https cloud document link", true)
	}
	if !allowOwner && artsErr == nil {
		for _, art := range arts {
			if art.URL != "" && recordingwire.SameArtifactURL(art.URL, rawURL) && artifactAllowsOwnerFallback(art) {
				allowOwner = true
				break
			}
		}
	}
	_, rec, _ := w.MeetingRead(recording)
	doc, ok, err := s.readCaptureDoc(ctx, rec, rawURL, allowOwner)
	if err != nil {
		return proto.TextResult(readDocShortError(err), true)
	}
	if !ok {
		return proto.TextResult("this URL is not a supported cloud document or wiki link", true)
	}
	if doc.UsedOwnerToken {
		var sensitive bool
		doc.Content, sensitive = filter(doc.Content, rawURL, doc.URL)
		if sensitive {
			return proto.TextResult(sensitiveMeetingDocReason, true)
		}
	}
	content := strings.TrimSpace(doc.Content)
	if content != "" {
		content = textfmt.Clip(content, recordingwire.MaxArtifactContent)
	}
	unreadable := ""
	if content == "" {
		unreadable = oneLine(doc.UnreadableReason)
	}
	rendered := prompts.RenderMeetingRoomReadDoc(prompts.MeetingRoomReadDoc{
		Lang:             string(s.lang(ctx)),
		Title:            oneLine(doc.Title),
		URL:              strings.TrimSpace(cmp.Or(doc.URL, rawURL)),
		UnreadableReason: unreadable,
		Content:          content,
	})
	return proto.TextResult(rendered, false)
}
