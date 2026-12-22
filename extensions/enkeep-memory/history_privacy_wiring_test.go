package main

// Synthetic end-to-end wiring coverage for the history lane's shared privacy
// keyword and block-list configuration. No real labels or message text appear.

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
)

func TestRunHistoryExecutePassesPrivacyAndBlockLists(t *testing.T) {
	cases := []struct {
		name          string
		configure     func(*curate.Config)
		wantExcluded  int
		wantModel     int32
		wantCommitted int
		forbidden     string
		contained     string
	}{
		{
			name: "privacy-keywords",
			configure: func(cf *curate.Config) {
				cf.PrivateKeywords = []string{"Newer imported"}
			},
			wantModel:     1,
			wantCommitted: 1,
			forbidden:     "Newer imported",
			contained:     "Reply",
		},
		{
			name: "block-senders",
			configure: func(cf *curate.Config) {
				cf.BlockSenders = []string{"SynthPol"}
			},
			wantModel:     1,
			wantCommitted: 1,
			forbidden:     "Newer imported",
			contained:     "Reply",
		},
		{
			name: "block-chat-display-name",
			configure: func(cf *curate.Config) {
				cf.BlockChats = []string{"  synthetic h2-open-dm  "}
			},
			wantExcluded: 1,
			wantModel:    0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newQueuedH2App(t, curate.HistoryModePilot)
			a.c.UpdateConfig(func(cf *curate.Config) {
				cf.HistoryLane.PilotMonths = []string{"2025-06"}
				tc.configure(cf)
			})
			fake := &wiringFakeCaller{}
			sink := &wiringRecordingSink{}
			pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
			a.histSeams = wiringSeams(fake, sink, pinned)

			rep, err := a.RunHistoryExecute(t.Context())
			if err != nil {
				t.Fatalf("RunHistoryExecute: %v", err)
			}
			if rep.ExcludedByBlockedChat != tc.wantExcluded {
				t.Errorf("excluded_by_blocked_chat = %d, want %d", rep.ExcludedByBlockedChat, tc.wantExcluded)
			}
			if rep.ModelCalls != int(tc.wantModel) || fake.calls.Load() != tc.wantModel {
				t.Errorf("model calls report/caller = %d/%d, want %d", rep.ModelCalls, fake.calls.Load(), tc.wantModel)
			}
			if rep.Committed != tc.wantCommitted {
				t.Errorf("committed = %d, want %d; report=%+v", rep.Committed, tc.wantCommitted, rep)
			}
			if commits, _ := sink.snapshot(); len(commits) != tc.wantCommitted {
				t.Errorf("sink commits = %d, want %d", len(commits), tc.wantCommitted)
			}
			if tc.wantModel == 0 {
				return
			}
			reqs := fake.requests()
			if len(reqs) != 1 {
				t.Fatalf("requests = %d, want 1", len(reqs))
			}
			if strings.Contains(reqs[0].UserJSON, tc.forbidden) {
				t.Fatalf("wired model request contains %q", tc.forbidden)
			}
			if !strings.Contains(reqs[0].UserJSON, tc.contained) {
				t.Fatalf("wired model request does not retain %q", tc.contained)
			}
		})
	}
}
