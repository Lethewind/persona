package summarywriter

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	minutesalgo "github.com/nwverse/persona/server/extensions/recording/minutesalgo"
)

// contextBody is the prompt context escaping the legacy prompts.ContextBody
// applies to untrusted material text (escape a leading '<' tag).
func contextBody(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return strings.NewReplacer("<", "&lt;").Replace(s)
}

// buildMinutesLines turns the stored segments, photos and artifacts into the
// ordered citation lines the minutes model reads. It mirrors writeMinutes'
// line assembly: echo segments are excluded (Persona's own voice stays out of
// the meeting transcript), positions index the stored segments, photo and
// artifact word-lines are interleaved by time.
func buildMinutesLines(segs []wire.RecordingSegment, photos *materialalgo.PhotoBook, arts *materialalgo.ArtifactBook) (lines []minutesalgo.Line, materialsTruncated bool) {
	lines = make([]minutesalgo.Line, 0, len(segs))
	for i, sg := range segs {
		if sg.Echo {
			continue
		}
		t := strings.Join(strings.Fields(sg.Text), " ")
		if t == "" {
			continue
		}
		end := sg.End
		if end < sg.Start {
			end = sg.Start
		}
		lines = append(lines, minutesalgo.Line{
			N:       i + 1, // citations index the segment slice, echo included
			At:      sg.Start,
			End:     end,
			Text:    clipRunes(t, materialalgo.MinutesLineRunes),
			Speaker: string(sg.Speaker),
			Unsure:  sg.SpeakerUnsure,
		})
	}
	if photos != nil {
		for _, p := range photos.Photos {
			words := materialalgo.PhotoWords(materialalgo.PhotoText{
				N: p.N, At: p.At, Caption: p.Caption, Text: p.Text, Note: p.Note,
			}, true, contextBody)
			if words != "" {
				lines = append(lines, minutesalgo.Line{Photo: p.N, At: p.At, Text: words})
			}
		}
	}
	if arts != nil {
		remaining := minutesArtifactTotalRunes
		for _, a := range arts.Artifacts {
			text := strings.Join(strings.Fields(a.Content), " ")
			if text != "" {
				limit := min(materialalgo.MinutesArtifactRunes, remaining)
				n := len([]rune(text))
				if n > limit {
					materialsTruncated = true
					if limit > 0 {
						text = clipRunes(text, limit)
						remaining -= limit
					} else {
						text = ""
					}
				} else {
					remaining -= n
				}
			}
			wt := materialalgo.ArtifactText{
				N: a.N, Kind: a.Kind, Source: a.Source, At: a.At, Sharer: a.Sharer,
				Title: a.Title, URL: a.URL, Content: text, Caption: a.Caption, Note: a.Note,
				UnreadableReason: a.UnreadableReason, HasImage: a.HasImage,
			}
			words := materialalgo.ArtifactWords(wt, true, contextBody)
			if words != "" {
				lines = append(lines, minutesalgo.Line{Artifact: a.N, At: a.At, Text: words})
			}
		}
	}
	slices.SortStableFunc(lines, func(a, b minutesalgo.Line) int { return cmp.Compare(a.At, b.At) })
	return lines, materialsTruncated
}

const minutesArtifactTotalRunes = 6000

// clipRunes folds whitespace already done by callers and clips to n runes with
// the SDK ellipsis helper semantics.
func clipRunes(s string, n int) string {
	return minutesalgo.ClipAtMost(s, n)
}

// loadBooks reads the photos and artifacts books (empty when absent).
func (s *Service) loadBooks(ctx context.Context, id kbdoc.DomainID) (*materialalgo.PhotoBook, *materialalgo.ArtifactBook, error) {
	photos := &materialalgo.PhotoBook{Photos: []materialalgo.StoredPhoto{}}
	if raw, err := s.loadBookRaw(ctx, id, kbdoc.BookPhotos); err != nil {
		return nil, nil, err
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, photos); err != nil {
			return nil, nil, err
		}
	}
	arts := &materialalgo.ArtifactBook{Artifacts: []materialalgo.StoredArtifact{}}
	if raw, err := s.loadBookRaw(ctx, id, kbdoc.BookArtifacts); err != nil {
		return nil, nil, err
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, arts); err != nil {
			return nil, nil, err
		}
	}
	return photos, arts, nil
}

func (s *Service) loadBookRaw(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) ([]byte, error) {
	patch, err := s.store.ReadBook(ctx, id, book)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return patch.Data, nil
}
