package codexdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestRecoverSeedRejectsChangedThread(t *testing.T) {
	for _, tc := range []struct {
		name, method, reply string
		afterResume         bool
	}{
		{"missing queue", "thread/queue/list", "{}", false},
		{"more pages", "thread/queue/list", `{"data":[],"nextCursor":"more"}`, false},
		{"new submission", "thread/queue/list", `{"data":[{}]}`, true},
		{"wrong origin", "thread/read", `{"thread":{"id":"original","originator":"other","turns":[]}}`, false},
		{"different thread", "thread/resume", `{"thread":{"id":"other","originator":"persona","turns":[]}}`, true},
		{"missing history", "thread/resume", `{"thread":{"id":"original","originator":"persona"}}`, true},
		{"new turn", "thread/resume", `{"thread":{"id":"original","originator":"persona","turns":[{}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resumed, injected := false, false
			call := func(method string, params, result any) error {
				var reply string
				switch method {
				case "thread/queue/list":
					reply = `{"data":[]}`
				case "thread/read", "thread/resume":
					resumed = method == "thread/resume"
					reply = `{"thread":{"id":"original","originator":"persona","turns":[]}}`
				default:
					t.Fatalf("unexpected %s", method)
				}
				if method == tc.method && resumed == tc.afterResume {
					reply = tc.reply
					injected = true
				}
				return json.Unmarshal([]byte(reply), result)
			}
			if err := RecoverSeed(t.Context(), call, "original", "persona", "model", ""); err == nil || !injected || resumed != tc.afterResume {
				t.Fatalf("recovery: %v, injected=%v, resumed=%v", err, injected, resumed)
			}
		})
	}
}

func TestSeedEffortRequiresCompleteCatalog(t *testing.T) {
	offline := errors.New("unavailable")
	call := func(method string, params, result any) error {
		if method != "model/list" {
			t.Fatalf("unexpected %s", method)
		}
		return offline
	}
	if err := CheckSeedEffort(t.Context(), call, "model", "low"); !errors.Is(err, offline) {
		t.Fatalf("catalog failure: %v", err)
	}
	if err := CheckSeedEffort(t.Context(), call, "model", ""); err != nil {
		t.Fatal(err)
	}
}

func TestNativeSeedQueueReceipts(t *testing.T) {
	pages := 0
	call := func(_ context.Context, method string, params, result any) error {
		switch method {
		case "thread/queue/list":
			pages++
			if pages == 1 {
				return json.Unmarshal([]byte(`{"data":[],"nextCursor":"next"}`), result)
			}
			if params.(queueListParams).Cursor != "next" {
				t.Fatal("lost cursor")
			}
			return json.Unmarshal([]byte(`{"data":[{"clientUserMessageId":"wanted"}]}`), result)
		case "thread/queue/add":
			return json.Unmarshal([]byte(`{"queuedSubmission":{"id":"queued","clientUserMessageId":"other"}}`), result)
		default:
			t.Fatalf("unexpected %s", method)
			return nil
		}
	}
	if found, err := SubmissionPending(t.Context(), call, "thread", "wanted"); err != nil || !found || pages != 2 {
		t.Fatalf("pending=%v, pages=%d: %v", found, pages, err)
	}
	if err := AddSubmission(t.Context(), call, "thread", "wanted", SteerInput("hello")); err == nil {
		t.Fatal("accepted another message's receipt")
	}
}

func TestSubmissionPendingClientIDAndPaginationBounds(t *testing.T) {
	t.Run("matches snake_case client_id with trimming and case folding", func(t *testing.T) {
		call := func(_ context.Context, method string, _ any, result any) error {
			if method != "thread/queue/list" {
				t.Fatalf("unexpected %s", method)
			}
			return json.Unmarshal([]byte(`{"data":[{"id":"q1","client_id":"  ABC-123  "}]}`), result)
		}
		found, err := SubmissionPending(t.Context(), call, "thread", "abc-123")
		if err != nil || !found {
			t.Fatalf("SubmissionPending = (%v, %v), want (true, nil)", found, err)
		}
	})

	t.Run("empty target id probes first page without matching entries lacking client id", func(t *testing.T) {
		for _, emptyID := range []string{"", "   "} {
			pages := 0
			call := func(_ context.Context, method string, _ any, result any) error {
				if method != "thread/queue/list" {
					t.Fatalf("unexpected %s", method)
				}
				pages++
				if pages > 2 {
					return errors.New("unexpected extra page")
				}
				return json.Unmarshal([]byte(`{"data":[{"id":"q1","input":[{"type":"text","text":"local"}]}],"nextCursor":"p2"}`), result)
			}
			found, err := SubmissionPending(t.Context(), call, "thread", emptyID)
			if err != nil || found || pages != 1 {
				t.Fatalf("SubmissionPending(%q) = (%v, %v) after %d pages, want (false, nil) after 1 page", emptyID, found, err, pages)
			}
		}
	})

	t.Run("rejects repeated nextCursor instead of looping indefinitely", func(t *testing.T) {
		errLoop := errors.New("unbounded pagination loop")
		pages := 0
		call := func(_ context.Context, method string, _ any, result any) error {
			if method != "thread/queue/list" {
				t.Fatalf("unexpected %s", method)
			}
			pages++
			if pages > 5 {
				return errLoop
			}
			return json.Unmarshal([]byte(`{"data":[],"nextCursor":"stuck"}`), result)
		}
		found, err := SubmissionPending(t.Context(), call, "thread", "wanted")
		if found || !errors.Is(err, ErrQueuePaginationIncomplete) || errors.Is(err, errLoop) || pages != 2 {
			t.Fatalf("repeated cursor = (%v, %v) after %d pages, want (false, ErrQueuePaginationIncomplete) after 2 pages", found, err, pages)
		}
	})

	t.Run("stops at codexQueueMaxPages instead of paginating unboundedly", func(t *testing.T) {
		errLoop := errors.New("unbounded pagination loop")
		pages := 0
		call := func(_ context.Context, method string, _ any, result any) error {
			if method != "thread/queue/list" {
				t.Fatalf("unexpected %s", method)
			}
			pages++
			if pages > codexQueueMaxPages+5 {
				return errLoop
			}
			reply := fmt.Sprintf(`{"data":[],"nextCursor":"cursor-%d"}`, pages)
			return json.Unmarshal([]byte(reply), result)
		}
		found, err := SubmissionPending(t.Context(), call, "thread", "wanted")
		if found || !errors.Is(err, ErrQueuePaginationIncomplete) || errors.Is(err, errLoop) || pages != codexQueueMaxPages {
			t.Fatalf("page limit = (%v, %v) after %d pages, want (false, ErrQueuePaginationIncomplete) after %d pages",
				found, err, pages, codexQueueMaxPages)
		}
	})

	t.Run("mid-pagination failure wraps ErrQueuePaginationIncomplete", func(t *testing.T) {
		transient := errors.New("connection reset mid-pagination")
		pages := 0
		call := func(_ context.Context, _ string, _ any, result any) error {
			pages++
			if pages == 1 {
				return json.Unmarshal([]byte(`{"data":[{"id":"q1","client_id":"other"}],"nextCursor":"c2"}`), result)
			}
			return transient
		}
		found, err := SubmissionPending(t.Context(), call, "thread", "wanted")
		if found || !errors.Is(err, ErrQueuePaginationIncomplete) || !errors.Is(err, transient) || pages != 2 {
			t.Fatalf("mid-pagination transient = (%v, %v) after %d pages, want (false, ErrQueuePaginationIncomplete wrapping transient) after 2 pages",
				found, err, pages)
		}

		pages = 0
		unsupported := NewRPCError(-32601, "method not found")
		callUnsupported := func(_ context.Context, _ string, _ any, result any) error {
			pages++
			if pages == 1 {
				return json.Unmarshal([]byte(`{"data":[],"nextCursor":"c2"}`), result)
			}
			return unsupported
		}
		found, err = SubmissionPending(t.Context(), callUnsupported, "thread", "wanted")
		if found || !errors.Is(err, ErrQueuePaginationIncomplete) || !errors.Is(err, unsupported) || pages != 2 {
			t.Fatalf("mid-pagination -32601 = (%v, %v) after %d pages, want ErrQueuePaginationIncomplete wrapping unsupported error after 2 pages",
				found, err, pages)
		}
	})
}

func TestEnqueueCodexDesktopNoFallbackOnIncompletePagination(t *testing.T) {
	home := t.TempDir()
	const threadID = "11111111-2222-4333-8444-555555555555"

	origPaginated := CodexPaginatedThreadOf
	origWithoutGone := WithoutGoneRollout
	origAppThread := CodexAppThreadOf
	origStamp := CodexSQLiteStamp
	origQuery := QuerySQLite
	origBundled := BundledCodexCLIs
	origStart := StartCodexStdio
	origOpen := OpenCodexQueueThread
	t.Cleanup(func() {
		CodexPaginatedThreadOf = origPaginated
		WithoutGoneRollout = origWithoutGone
		CodexAppThreadOf = origAppThread
		CodexSQLiteStamp = origStamp
		QuerySQLite = origQuery
		BundledCodexCLIs = origBundled
		StartCodexStdio = origStart
		OpenCodexQueueThread = origOpen
	})

	CodexPaginatedThreadOf = func(Source) (AppThread, bool) { return AppThread{}, false }
	WithoutGoneRollout = func(src Source, _ *CodexListPass) Source { return src }
	CodexAppThreadOf = func(Source) (AppThread, bool) { return AppThread{}, false }
	CodexSQLiteStamp = func() string { return "" }
	QuerySQLite = func(context.Context, string, string, any) error { return errors.New("no db") }
	BundledCodexCLIs = func() []string { return nil }

	cases := []struct {
		name         string
		callFn       func(pages *int) func(ctx context.Context, method string, params any, out any) error
		wantFallback bool
		wantUncert   bool
	}{
		{
			name: "repeated nextCursor does not fall back to blind CLI enqueue",
			callFn: func(pages *int) func(context.Context, string, any, any) error {
				return func(_ context.Context, method string, _ any, out any) error {
					if method != "thread/queue/list" {
						t.Fatalf("unexpected RPC method %q", method)
					}
					*pages++
					return json.Unmarshal([]byte(`{"data":[],"nextCursor":"stuck"}`), out)
				}
			},
			wantFallback: false,
			wantUncert:   true,
		},
		{
			name: "exhausted codexQueueMaxPages does not fall back to blind CLI enqueue",
			callFn: func(pages *int) func(context.Context, string, any, any) error {
				return func(_ context.Context, method string, _ any, out any) error {
					if method != "thread/queue/list" {
						t.Fatalf("unexpected RPC method %q", method)
					}
					*pages++
					reply := fmt.Sprintf(`{"data":[],"nextCursor":"cursor-%d"}`, *pages)
					return json.Unmarshal([]byte(reply), out)
				}
			},
			wantFallback: false,
			wantUncert:   true,
		},
		{
			name: "mid-pagination transport failure does not fall back to blind CLI enqueue",
			callFn: func(pages *int) func(context.Context, string, any, any) error {
				return func(_ context.Context, method string, _ any, out any) error {
					if method != "thread/queue/list" {
						t.Fatalf("unexpected RPC method %q", method)
					}
					*pages++
					if *pages == 1 {
						return json.Unmarshal([]byte(`{"data":[{"id":"q1","client_id":"other"}],"nextCursor":"cursor-2"}`), out)
					}
					return errors.New("rpc timeout on page 2")
				}
			},
			wantFallback: false,
			wantUncert:   true,
		},
		{
			name: "unsupported method error still falls back to CLI enqueue",
			callFn: func(pages *int) func(context.Context, string, any, any) error {
				return func(_ context.Context, method string, _ any, _ any) error {
					if method != "thread/queue/list" {
						t.Fatalf("unexpected RPC method %q", method)
					}
					*pages++
					return errors.New("method not found")
				}
			},
			wantFallback: true,
			wantUncert:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pages := 0
			fallbackOpened := false
			StartCodexStdio = func(context.Context, string, string, string) (*CodexStdio, error) {
				return NewCodexStdio(tc.callFn(&pages), func() {}), nil
			}
			OpenCodexQueueThread = func(context.Context, string, Source) error {
				fallbackOpened = true
				return errors.New("fallback stop")
			}

			d := NewDriver(NewDeps(nil, &sync.Mutex{}, home, newQueueFakeCache(), queueFakeWithdrawals{}, nil, nil, nil, nil))
			ctx := d.withSendTrace(t.Context(), "client-msg-1")
			err := d.EnqueueCodexDesktop(ctx, "/usr/local/bin/codex", Source{home: home, thread: threadID}, []TurnInput{turnTextInput{Type: "text", Text: "hello"}})
			if err == nil {
				t.Fatal("EnqueueCodexDesktop succeeded unexpectedly")
			}
			if fallbackOpened != tc.wantFallback {
				t.Fatalf("fallbackOpened = %v, want %v (err=%v)", fallbackOpened, tc.wantFallback, err)
			}
			if gotUncert := MaybeDelivered(err); gotUncert != tc.wantUncert {
				t.Fatalf("MaybeDelivered(err) = %v, want %v (err=%v)", gotUncert, tc.wantUncert, err)
			}
		})
	}
}
