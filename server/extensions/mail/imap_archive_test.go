package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestArchiveRepairIsFolderLocal(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	const other = "b:m:WA" // account b, folder X
	for _, tc := range []struct {
		name, cursor string
		validity     uint32
		want         string
	}{
		{"legacy", `{"a":1,"b:m:WA":99}`, 7, "2"},
		{"bad top", `{"a":"x","a#v":7,"a#t":1799999999,"b:m:WA":99}`, 7, "2"},
		{"impossible top", `{"a":9,"a#v":7,"a#t":1799999999,"b:m:WA":99}`, 7, "2"},
		{"missing top", `{"a#v":7,"a#t":1799999999,"b:m:WA":99}`, 7, "2"},
		{"inverted gap", `{"a":4,"a#v":7,"a#t":1799999999,"a#f":5,"a#h":3,"b:m:WA":99}`, 7, "2"},
		{"renumber", `{"a":8,"a#v":7,"a#e":2,"a#t":1799999999,"a#f":2,"a#h":6,"b:m:WA":99}`, 8, "v8-e3:2"},
		{"no date fence", `{"a":8,"a#v":7,"b:m:WA":99}`, 8, ""},
		{"invalid without date", `{"a":-1,"b:m:WA":99}`, 7, ""},
		{"null", "null", 7, ""},
		{"truncated", `{"a":1,`, 7, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(_ context.Context, opt ListOptions) (*ListResult, error) {
				if opt.AccountID != "a" || opt.Mailbox != "INBOX" || opt.BeforeUID != 0 {
					t.Fatalf("unexpected read %+v", opt)
				}
				return &ListResult{UIDValidity: tc.validity, UIDNext: 3, Messages: []MailSummary{
					{UID: 2, Date: now.Format(time.RFC3339)}, {UID: 1, Date: now.Add(-time.Second).Format(time.RFC3339)},
				}}, nil
			}
			checkpoint := tc.cursor
			for poll := 0; poll < 2; poll++ {
				a := NewArchive(checkpoint, list, now)
				result, err := a.ReadFolder(t.Context(), "a", "INBOX")
				if err != nil || result.More || result.FirstErr != nil || result.GapErr != nil {
					t.Fatalf("poll %d: %+v, %v", poll, result, err)
				}
				if poll == 0 && tc.want != "" {
					if len(result.Messages) != 1 || result.Messages[0].Receipt != tc.want {
						t.Fatalf("receipts %+v, want %q", result.Messages, tc.want)
					}
				} else if len(result.Messages) != 0 {
					t.Fatalf("replayed mail %+v", result.Messages)
				}
				checkpoint = a.Cursor(true)
				var cur map[string]uint32
				if json.Unmarshal([]byte(checkpoint), &cur) != nil || cur["a"] != 2 || cur["a#v"] != tc.validity || cur["a#h"] != 0 || cur["a#f"] != 0 {
					t.Fatal(checkpoint)
				}
				if tc.cursor != "null" && json.Valid([]byte(tc.cursor)) && cur[other] != 99 {
					t.Fatalf("other folder changed: %s", checkpoint)
				}
			}
		})
	}
}

func TestArchiveGenerationChangesDuringGap(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, tc := range []struct {
		name           string
		validity, next uint32
	}{
		{"generation", 12, 2}, {"stalled", 11, 10}, {"zero boundary", 11, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const cursor = `{"acc":12,"acc#f":1,"acc#h":10,"acc#v":11}`
			calls := 0
			a := NewArchive(cursor, func(ctx context.Context, opt ListOptions) (*ListResult, error) {
				calls++
				switch opt.BeforeUID {
				case 0:
					return &ListResult{UIDValidity: 11, Messages: []MailSummary{{UID: 12}}}, nil
				case 10:
					return &ListResult{UIDValidity: tc.validity, HasMore: true, NextBeforeUID: tc.next, Messages: []MailSummary{{UID: 3}}}, nil
				default:
					return nil, fmt.Errorf("unbounded read %+v", opt)
				}
			}, now)
			result, err := a.ReadFolder(t.Context(), "acc", "INBOX")
			if err != nil || result.GapErr == nil || !result.More || len(result.Messages) != 0 || calls != 2 || a.Cursor(false) != cursor {
				t.Fatalf("mixed or lost gap: %+v %v calls=%d %s", result, err, calls, a.Cursor(false))
			}
		})
	}
}

func TestArchiveCancelledRebuildKeepsCheckpoint(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	const broken = `{"acc":`
	a := NewArchive(broken, func(ctx context.Context, _ ListOptions) (*ListResult, error) { return nil, ctx.Err() }, time.Now())
	result, err := a.ReadFolder(ctx, "acc", "INBOX")
	if !errors.Is(err, context.Canceled) || a.Cursor(false) != broken {
		t.Fatalf("replaced checkpoint: %+v %v %q", result, err, a.Cursor(false))
	}
}

func TestArchivePartialRebuildRetainsUnlistedFolders(t *testing.T) {
	const broken = `{"acc":`
	a := NewArchive(broken, func(context.Context, ListOptions) (*ListResult, error) {
		return &ListResult{UIDValidity: 2, Messages: []MailSummary{{UID: 42}}}, nil
	}, time.Now())
	result, err := a.ReadFolder(t.Context(), "acc", "INBOX")
	if err != nil || result.FirstErr != nil || len(result.Messages) != 0 || a.Cursor(false) != broken {
		t.Fatalf("published a partial replacement: %+v %v %q", result, err, a.Cursor(false))
	}
	if a.Cursor(true) != `{"acc":42,"acc#v":2}` {
		t.Fatalf("complete replacement = %q", a.Cursor(true))
	}
}

func TestArchiveCanceledDuringList(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := NewArchive("{}", func(context.Context, ListOptions) (*ListResult, error) {
		cancel()
		return nil, errors.New("interrupted")
	}, time.Now())
	if _, err := a.ReadFolder(ctx, "alpha", "INBOX"); !errors.Is(err, context.Canceled) || a.Cursor(true) != "{}" {
		t.Fatalf("cancellation: %v cursor %s", err, a.Cursor(true))
	}
}

func TestArchiveCanceledWhileFillingGap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const cursor = `{"alpha":9,"alpha#f":1,"alpha#h":8}`
	calls := 0
	a := NewArchive(cursor, func(_ context.Context, o ListOptions) (*ListResult, error) {
		calls++
		switch o.BeforeUID {
		case 0:
			return &ListResult{Messages: []MailSummary{{UID: 10}}}, nil
		case 8:
			return &ListResult{Messages: []MailSummary{{UID: 7}}, HasMore: true, NextBeforeUID: 7}, nil
		case 7:
			cancel()
			return nil, ctx.Err()
		default:
			t.Fatalf("unexpected boundary %d", o.BeforeUID)
			return nil, nil
		}
	}, time.Now())
	page, err := a.ReadFolder(ctx, "alpha", "INBOX")
	if !errors.Is(err, context.Canceled) || calls != 3 || len(page.Messages) != 0 || a.Cursor(true) != cursor {
		t.Fatalf("calls %d page %+v error %v cursor %s", calls, page, err, a.Cursor(true))
	}
}

func TestArchiveExpungedNewestPageKeepsValidHoleCursor(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	const initial = `{"acc":10,"acc#v":7}`

	// Poll 1: the newest page had messages above NextBeforeUID=20 during UID SEARCH,
	// all expunged before FETCH, and the gap page hits a transient error.
	poll1 := NewArchive(initial, func(_ context.Context, opt ListOptions) (*ListResult, error) {
		switch opt.BeforeUID {
		case 0:
			return &ListResult{UIDValidity: 7, UIDNext: 60, HasMore: true, NextBeforeUID: 20}, nil
		case 20:
			return nil, errors.New("temporary gap error")
		default:
			t.Fatalf("unexpected poll 1 read %+v", opt)
			return nil, nil
		}
	}, now)
	res1, err := poll1.ReadFolder(t.Context(), "acc", "INBOX")
	if err != nil || res1.FirstErr != nil || res1.GapErr == nil || !res1.More {
		t.Fatalf("poll 1 = %+v, %v", res1, err)
	}
	checkpoint := poll1.Cursor(true)
	var cur map[string]uint32
	if err := json.Unmarshal([]byte(checkpoint), &cur); err != nil {
		t.Fatalf("invalid checkpoint JSON %q: %v", checkpoint, err)
	}
	if cur["acc#f"] != 10 || cur["acc#h"] != 20 || cur["acc"] < cur["acc#h"] {
		t.Fatalf("persisted invalid hole cursor (holeTop > top): %s", checkpoint)
	}

	// Poll 2: resumes the valid gap cursor and archives UID 15 without resetting to seed mode.
	poll2 := NewArchive(checkpoint, func(_ context.Context, opt ListOptions) (*ListResult, error) {
		switch opt.BeforeUID {
		case 0:
			return &ListResult{UIDValidity: 7, UIDNext: 60, Messages: []MailSummary{{UID: 15, Date: now.Format(time.RFC3339)}}}, nil
		case 20:
			return &ListResult{UIDValidity: 7, UIDNext: 60, Messages: []MailSummary{{UID: 15, Date: now.Format(time.RFC3339)}}}, nil
		default:
			t.Fatalf("unexpected poll 2 read %+v", opt)
			return nil, nil
		}
	}, now)
	res2, err := poll2.ReadFolder(t.Context(), "acc", "INBOX")
	if err != nil || res2.FirstErr != nil || res2.GapErr != nil || res2.More {
		t.Fatalf("poll 2 = %+v, %v", res2, err)
	}
	if len(res2.Messages) != 1 || res2.Messages[0].Summary.UID != 15 || res2.Messages[0].Receipt != "15" {
		t.Fatalf("poll 2 lost gap message: %+v (cursor %s)", res2.Messages, poll2.Cursor(true))
	}
}
