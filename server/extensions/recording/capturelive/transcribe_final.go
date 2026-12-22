package capturelive

import (
	"context"
	"errors"
	"sort"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// FinalPassRunner is the original replay seam: Run receives one contiguous
// PCM window. New implementations should expose RunAt (or the offset-aware
// Run signature below) so returned windows can be placed at their absolute
// recording positions.
type FinalPassRunner interface {
	Run(ctx context.Context, id string, pcm []byte) ([]livealgo.FinalWindow, error)
}

// AbsoluteFinalPassRunner receives the absolute sample offset of pcm within
// the recording. fromSamples is measured at audioRate from sample zero, even
// when earlier spans were holes.
type AbsoluteFinalPassRunner interface {
	RunAt(ctx context.Context, id string, fromSamples int64, pcm []byte) ([]livealgo.FinalWindow, error)
}

// offsetFinalPassRunner is the offset-aware Run signature. It is kept separate
// from FinalPassRunner because Go has no overloaded methods; RunFinalPass
// accepts either shape for source compatibility with existing replay wiring.
type offsetFinalPassRunner interface {
	Run(ctx context.Context, id string, fromSamples int64, pcm []byte) ([]livealgo.FinalWindow, error)
}

// FinalResult is the merged final transcript. It is an alias to the
// unexported record so the library's app-exported-record count stays zero
// (same shape as summarywriter's MinutesResult).
type FinalResult = finalResult

type finalResult struct {
	Segments []livealgo.TranscriptSegment
	Timing   livealgo.TranscriptTiming
	Windows  []livealgo.FinalWindow
}

// RunFinalPass streams every held PCM span for id through the final runner and
// merges the result with the live projection. Span boundaries come from the
// durable audio state, so a hole at zero or in the middle does not end the
// pass: iteration jumps to the next held span and continues transcribing the
// audio after the hole. Every offset passed to the runner is absolute.
func (s *Service) RunFinalPass(ctx context.Context, id string, runner any) (*FinalResult, error) {
	if runner == nil {
		return nil, newWireError(501, codeCapabilityDisabled, "final pass runner is not configured")
	}
	if s.Quiescing() {
		return nil, ErrQuiescing
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	const windowBytes = int64(1 << 20)
	var windows []livealgo.FinalWindow

	if s.audio != nil {
		state, err := s.audio.State(ctx, id)
		if err != nil {
			we, ok := asWireError(err)
			if !ok {
				return nil, err
			}
			return nil, we
		}
		spans := append([][2]int64(nil), state.spans...)
		if len(spans) == 0 && state.confirmedTo > 0 {
			// Narrow fakes and older hosts may expose only the held-to mark.
			// Treat that as one span; ReadRange still stops at any real hole.
			spans = [][2]int64{{0, state.confirmedTo}}
		}
		sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })

		for _, span := range spans {
			from := span[0]
			end := span[1]
			if from < 0 || end <= from {
				continue
			}
			for from < end {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if s.Quiescing() {
					return nil, ErrQuiescing
				}
				r, err := s.audio.ReadRange(ctx, id, from, windowBytes)
				if err != nil {
					we, ok := asWireError(err)
					if !ok {
						return nil, err
					}
					return nil, we
				}
				if len(r.pcm) > 0 {
					win, err := runFinalPassPCM(ctx, runner, id, from, r.pcm)
					if err != nil {
						return nil, err
					}
					windows = append(windows, win...)
				}
				if r.eof || r.next <= from {
					// No forward progress at this position. If this is a hole
					// inside the advertised span, move on to the next span
					// instead of aborting the whole recording.
					break
				}
				from = r.next
			}
		}
	}

	s.recMu.RLock()
	var live []livealgo.TranscriptSegment
	if st := s.recs[id]; st != nil {
		live = make([]livealgo.TranscriptSegment, 0, len(st.live))
		for _, sg := range st.live {
			live = append(live, livealgo.TranscriptSegment{Start: sg.Start, End: sg.End, Text: sg.Text})
		}
	}
	s.recMu.RUnlock()

	merged := livealgo.MergeFinal(windows, live)
	timing := livealgo.FinalTiming(windows, live, livealgo.TranscriptExact)
	if merged == nil {
		merged = []livealgo.TranscriptSegment{}
	}
	return &FinalResult{Segments: merged, Timing: timing, Windows: windows}, nil
}

// runFinalPassPCM dispatches to the offset-aware runner shape when available.
// The legacy three-argument Run remains supported for existing replay
// implementations; it simply cannot place windows after a hole by itself.
func runFinalPassPCM(ctx context.Context, runner any, id string, from int64, pcm []byte) ([]livealgo.FinalWindow, error) {
	switch r := runner.(type) {
	case AbsoluteFinalPassRunner:
		return r.RunAt(ctx, id, from, pcm)
	case offsetFinalPassRunner:
		return r.Run(ctx, id, from, pcm)
	case FinalPassRunner:
		return r.Run(ctx, id, pcm)
	default:
		return nil, newWireError(501, codeCapabilityDisabled, "final pass runner has no supported Run method")
	}
}

// FinalizeAudio marks the audio range final after a successful final pass. It
// is the extension-side counterpart of the Core AudioMarkFinal decision:
// idempotent and safe when the audio directory is absent (the port maps that
// to a no-op classified success where supported).
func (s *Service) FinalizeAudio(ctx context.Context, id string) error {
	if s.audio == nil {
		return nil
	}
	if err := s.audio.MarkFinal(ctx, id); err != nil {
		var we *wireError
		if errors.As(err, &we) && we.Code() == codeNotFound {
			return nil
		}
		return err
	}
	s.recMu.Lock()
	if st := s.recs[id]; st != nil {
		st.final = true
	}
	s.recMu.Unlock()
	return nil
}
