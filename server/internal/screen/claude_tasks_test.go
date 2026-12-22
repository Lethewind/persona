package screen

import (
	"slices"
	"testing"
)

func TestClaudeBackgroundTasksFromTheScreen(t *testing.T) {
	plain := "  ◐ Bash: sleep 40\n  ⏵⏵ bypass permissions on · 1 shell · ← 2 agents\n"
	if got := ClaudeBackgroundTasks(plain); !slices.Equal(got, []string{"Bash: sleep 40"}) {
		t.Fatalf("tasks %q", got)
	}
	subagents := "  ◐ Agent: review module A\n  ◐ Agent: review module B\n  ⏵⏵ bypass permissions on · 2 local agents\n"
	if got := ClaudeBackgroundTasks(subagents); !slices.Equal(got, []string{"Agent: review module A", "Agent: review module B"}) {
		t.Fatalf("local agents %q", got)
	}
	if !ClaudeHasRunningTask("❯ \n  ⏵⏵ bypass permissions on · 1 local agent") {
		t.Fatal("expected local agent in mode line to count as a running task")
	}
	if !ClaudeHasRunningTask("❯ \n  ⏵⏵ bypass permissions on · 2 background agents") {
		t.Fatal("expected background agents in mode line to count as running tasks")
	}
	if got := ClaudeBackgroundTasks("  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"); len(got) != 0 {
		t.Fatalf("tasks on an idle screen %q", got)
	}
}

func TestClaudeBackgroundTasksIgnoreCountsAboveThePrompt(t *testing.T) {
	const screen = "· Previous activity · 1 shell\n❯ \n"
	for _, tt := range []struct {
		footer string
		want   int
	}{
		{"  ⏵⏵ bypass permissions on · 1 shell", 1},
		{"  ⏵⏵ bypass permissions on", 0},
	} {
		if got := ClaudeBackgroundTasks(screen + tt.footer); len(got) != tt.want {
			t.Errorf("footer %q: got %d tasks, want %d", tt.footer, len(got), tt.want)
		}
		if tt.want == 1 && !ClaudeHasRunningTask(screen+tt.footer) {
			t.Errorf("footer %q: want running task", tt.footer)
		}
		if tt.want == 0 && ClaudeHasRunningTask(screen+tt.footer) {
			t.Errorf("footer %q: want no running task", tt.footer)
		}
	}
}

func TestClaudeSpinnerPattern(t *testing.T) {
	if !ClaudeSpinnerRunning.MatchString("· Zesting…\n") || ClaudeSpinnerRunning.MatchString("✻ Brewed for 4s · done 2:14 AM\n") {
		t.Fatal("spinner")
	}
}

func TestClaudeTaskInventoryRefreshesUnchangedSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name   string
		screen string
		count  int
	}{
		{"finished", "bypass permissions on", 0},
		{"running", "bypass permissions on · 1 shell", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var inv ClaudeTaskInventory
			if tasks, emit := inv.Update(tt.screen); !emit || len(tasks) != tt.count {
				t.Fatalf("first read: emit=%v tasks=%d", emit, len(tasks))
			}
			if _, emit := inv.Update(tt.screen); emit {
				t.Fatal("unchanged screen must not emit again")
			}
			inv.Reset()
			tasks, emit := inv.Update(tt.screen)
			if !emit || tasks == nil && tt.count != 0 {
				t.Fatalf("after reset: emit=%v tasks=%v", emit, tasks)
			}
			if len(tasks) != tt.count {
				t.Fatalf("after reset tasks=%d, want %d", len(tasks), tt.count)
			}
		})
	}
}

func TestClaudeBackgroundTasksBoundsLargeAndOverflowingCounts(t *testing.T) {
	cases := []struct {
		name  string
		plain string
	}{
		{
			name:  "single overflowing count",
			plain: "  · 99999999999999999999 monitors\n",
		},
		{
			name:  "sum of overflowing counts wraps negative",
			plain: "  · 99999999999999999999 shells · 99999999999999999999 monitors\n",
		},
		{
			name:  "large non-overflowing count",
			plain: "❯ \n  · 100000 monitors\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("ClaudeBackgroundTasks panicked: %v", r)
					}
				}()
				got = ClaudeBackgroundTasks(tc.plain)
			}()
			if !ClaudeHasRunningTask(tc.plain) {
				t.Fatal("expected ClaudeHasRunningTask to report running task")
			}
			if len(got) == 0 {
				t.Fatal("expected non-empty bounded task list for non-zero count")
			}
			if len(got) > 64 {
				t.Fatalf("len(tasks) = %d, want bounded <= 64", len(got))
			}
		})
	}
}

func TestClaudeBackgroundTasksSelectsTrailingRowsNearModeLine(t *testing.T) {
	single := "  ◐ Bash: earlier finished task\n  ◐ Agent: old task\n  ◐ Bash: sleep 40\n  ⏵⏵ bypass permissions on · 1 shell\n"
	if got := ClaudeBackgroundTasks(single); !slices.Equal(got, []string{"Bash: sleep 40"}) {
		t.Fatalf("single live task = %q, want [\"Bash: sleep 40\"]", got)
	}

	multi := "  ◐ Bash: old task\n  ◐ Agent: review module A\n  ◐ Agent: review module B\n  ⏵⏵ bypass permissions on · 2 local agents\n"
	if got := ClaudeBackgroundTasks(multi); !slices.Equal(got, []string{"Agent: review module A", "Agent: review module B"}) {
		t.Fatalf("two live tasks = %q, want [\"Agent: review module A\" \"Agent: review module B\"]", got)
	}
}

func TestClaudeBackgroundTasksIgnoresEffortIndicatorRows(t *testing.T) {
	withShellAndEffort := "" +
		"  ◐ Bash: sleep 40\n" +
		"                                                        ◐ medium · /effort\n" +
		"──────────────────────────────────────────────────────────────────────────\n" +
		"❯ \n" +
		"  ⏵⏵ bypass permissions on · 1 shell\n"
	if got := ClaudeBackgroundTasks(withShellAndEffort); !slices.Equal(got, []string{"Bash: sleep 40"}) {
		t.Fatalf("shell + effort indicator = %q, want [\"Bash: sleep 40\"]", got)
	}

	effortOnly := "" +
		"                                                        ◐ high · /effort\n" +
		"❯ \n" +
		"  ⏵⏵ bypass permissions on · 1 shell\n"
	if got := ClaudeBackgroundTasks(effortOnly); !slices.Equal(got, []string{"background task"}) {
		t.Fatalf("effort indicator only = %q, want [\"background task\"]", got)
	}

	pickerRow := "" +
		"  ◐ Agent: review module A\n" +
		"   ◐ Medium effort (default) ←/→ to adjust\n" +
		"❯ \n" +
		"  ⏵⏵ bypass permissions on · 1 local agent\n"
	if got := ClaudeBackgroundTasks(pickerRow); !slices.Equal(got, []string{"Agent: review module A"}) {
		t.Fatalf("agent + model picker effort = %q, want [\"Agent: review module A\"]", got)
	}

	taskMentioningEffort := "" +
		"  ◐ Bash: echo medium · /effort\n" +
		"                                                        ◐ medium · /effort\n" +
		"❯ \n" +
		"  ⏵⏵ bypass permissions on · 1 shell\n"
	if got := ClaudeBackgroundTasks(taskMentioningEffort); !slices.Equal(got, []string{"Bash: echo medium · /effort"}) {
		t.Fatalf("bash mentioning /effort = %q, want [\"Bash: echo medium · /effort\"]", got)
	}
}
