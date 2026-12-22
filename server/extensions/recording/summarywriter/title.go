package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	livealgo "github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/livealgo/wire"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	swprompt "github.com/nwverse/persona/server/extensions/recording/summarywriter/prompts"
)

// TitleResult reports one automatic title call.
type titleResult struct {
	ID    kbdoc.DomainID
	Title string
	Set   bool
}

// TitleResult is the exported alias of the unexported result record.
type TitleResult = titleResult

// TitleRecordings names due recordings with the live-title model. It strictly
// respects user titles, web renames and calendar titles (LiveTitleDue); only
// unnamed recordings with enough new text are called. It returns the number of
// model calls made.
func (s *Service) TitleRecordings(ctx context.Context, max int) (int, error) {
	if max <= 0 {
		max = 2
	}
	if s.model == nil {
		return 0, nil
	}
	ids, err := s.listRecordingIDs(ctx)
	if err != nil {
		return 0, err
	}
	now := s.clock()
	type due struct {
		id kbdoc.DomainID
		m  *Meta
	}
	var todo []due
	for _, id := range ids {
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return 0, err
		}
		if !exists {
			continue
		}
		in := livealgo.TitleDueInput{
			Complete: m.Complete, Trimmed: m.Trimmed(), Kind: wire.RecordingKind(m.Kind),
			Renamed: m.Renamed, Title: m.Title, CalendarTitle: calendarTitle(m),
			AITitleFrom: wire.TitleSource(m.AITitleFrom), Chars: m.Chars,
			LiveTitles: m.LiveTitles, LiveTitleChars: m.LiveTitleChars,
			Updated: m.Updated, LiveTitleAt: m.LiveTitleAt,
		}
		if livealgo.LiveTitleDue(in, now) {
			todo = append(todo, due{id, m})
		}
	}
	sort.SliceStable(todo, func(i, j int) bool { return todo[i].m.Updated.After(todo[j].m.Updated) })
	calls := 0
	for _, d := range todo {
		if calls >= max || ctx.Err() != nil {
			break
		}
		called, err := s.titleRecording(ctx, d.id, d.m, now)
		if called {
			calls++
		}
		if err != nil {
			if isModelOutage(err) {
				break
			}
			return calls, err
		}
	}
	return calls, nil
}

func (s *Service) titleRecording(ctx context.Context, did kbdoc.DomainID, m *Meta, now time.Time) (bool, error) {
	segRaw, err := s.loadPart(ctx, did, kbdoc.DocSegments)
	if err != nil {
		return false, err
	}
	var segs []matwire.RecordingSegment
	if len(segRaw) > 0 {
		if err := json.Unmarshal(segRaw, &segs); err != nil {
			return false, err
		}
	}
	var text []string
	for _, sg := range segs {
		if sg.Echo {
			continue
		}
		if t := strings.Join(strings.Fields(sg.Text), " "); t != "" {
			text = append(text, t)
		}
	}
	joined := strings.Join(text, "\n")
	transcript := livealgo.HeadAndTail(joined, livealgo.LiveTitleHead, livealgo.LiveTitleTail)
	zone := s.zoneFor(m)
	in := swprompt.TitleInput{
		Meeting: m.Kind == KindMeeting || m.MinutesAsked,
		Start:   m.StartedAt.In(zone), Minutes: int(m.Duration / 60),
		Language: m.Language, Transcript: transcript,
	}
	if m.AITitleFrom == "live" {
		in.Current = m.AITitle
	}
	owner := swprompt.Owner{Owner: s.ownerNameOrDefault(), Language: languagePromptName(m.Language)}
	raw, err := s.completeJSON(ctx, PurposeMeetingTitle, swprompt.TitleSystem(owner), swprompt.TitleUser(in), 300)
	if err != nil {
		if isModelOutage(err) || ctx.Err() != nil {
			return false, err
		}
		// Even a failed call counts as a live-title attempt for throttling.
		_ = s.bumpLiveTitleAttempt(ctx, did, now)
		return true, err
	}
	var out struct {
		Title string `json:"title"`
		Keep  bool   `json:"keep"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		_ = s.bumpLiveTitleAttempt(ctx, did, now)
		return true, err
	}
	title := livealgo.TitleLine(out.Title)
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists || cur.Trimmed() {
			return kbdoc.Commit{}, errTitleSkipped
		}
		cur.LiveTitles++
		cur.LiveTitleAt = now.UTC()
		cur.LiveTitleChars = m.Chars
		settled := cur.AITitleFrom == "summary" || cur.AITitleFrom == "minutes"
		named := cur.Title != "" || cur.Renamed != "" || calendarTitle(cur) != ""
		if !settled && !named && title != "" && !(out.Keep && cur.AITitleFrom == "live" && cur.AITitle != "") {
			cur.AITitle, cur.AITitleFrom = title, "live"
			cur.Name = deriveName(cur, s.zoneFor(cur))
			cur.Updated = now.UTC()
		}
		rawMeta, merr := encodeMeta(cur)
		if merr != nil {
			return kbdoc.Commit{}, merr
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: rawMeta}},
		}, nil
	})
	if err != nil && !errors.Is(err, errTitleSkipped) {
		return true, err
	}
	return true, nil
}

var errTitleSkipped = errors.New("live title skipped")

func (s *Service) bumpLiveTitleAttempt(ctx context.Context, did kbdoc.DomainID, now time.Time) error {
	_, err := s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists || cur.Trimmed() {
			return kbdoc.Commit{}, errTitleSkipped
		}
		cur.LiveTitles++
		cur.LiveTitleAt = now.UTC()
		rawMeta, merr := encodeMeta(cur)
		if merr != nil {
			return kbdoc.Commit{}, merr
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: rawMeta}},
		}, nil
	})
	if errors.Is(err, errTitleSkipped) {
		return nil
	}
	return err
}
