package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/screen"
)

// screenCheck is screen.CheckClaude's refusal code for typing into the box now ("" when it may).
func screenCheck(ansi string) (string, screen.Input) { return screen.CheckClaude(ansi) }

// openTranscript notes where a resumed conversation's new lines start: what is in its transcript already was said
// before this process.
func (b *bridge) openTranscript() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rowAt = time.Now()
	if !b.spec.Resume {
		return nil
	}
	if b.path = tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session); b.path != "" {
		if st, err := os.Stat(b.path); err == nil {
			b.offset = st.Size()
		}
	}
	return nil
}

// readTranscript translates what the transcript gained since the last read.
func (b *bridge) readTranscript() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.path == "" {
		if b.path = tuisubmit.FindTranscript(b.spec.ConfigDirs, b.spec.Session); b.path == "" {
			return
		}
		if b.spec.Resume { // not there at start: only what comes from now on
			if st, err := os.Stat(b.path); err == nil {
				b.offset = st.Size()
			}
			return
		}
	}
	f, err := os.Open(b.path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(b.offset, io.SeekStart); err != nil {
		return
	}
	data, err := io.ReadAll(f)
	if err != nil || len(data) == 0 {
		return
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return // a line still being written
	}
	b.offset += int64(end + 1)
	b.rowAt = time.Now()
	for _, line := range bytes.Split(data[:end], []byte("\n")) {
		if b.inputJournal != nil {
			b.emitInputOutcomes(b.inputJournal.Observe(line))
		}
		for _, ev := range b.tr.Row(line) {
			b.out.Emit(ev)
		}
	}
}

// idleQuiet is how long a turn's transcript must be quiet, its screen showing no turn running, before the bridge
// ends the turn without a line that says so (a local command such as /compact writes none).
var idleQuiet = 15 * time.Second

// watch follows the transcript and the screen until Claude Code exits; it returns its exit status.
func (b *bridge) watch(ctx context.Context) int {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
		b.readTranscript()
		if i%4 != 0 {
			continue
		}
		plain, _, err := b.screens(ctx)
		if dead, status := b.dead(ctx); dead || err != nil {
			b.readTranscript()
			fmt.Fprintf(b.stderr, "assistant-tui: %s\n", b.ended(ctx, plain, status, false))
			return status
		}
		b.screenState(plain)
	}
}

// screenState reports background work as it changes, and ends a turn the screen shows over that no line ended.
func (b *bridge) screenState(plain string) {
	b.mu.Lock()
	tasks, emitTasks := b.taskInventory.Update(plain)
	// The translator is also touched by readTranscript and the undelivered path, so its idle
	// predicate and state transition must stay under b.mu; only the emits happen outside it.
	var idleEvents []map[string]any
	quiet := b.interruptMark.ScreenQuiet(idleQuiet, time.Now()) // short window after Esc (#33624 R2-Q3)
	if b.tr.Busy() && time.Since(b.rowAt) > quiet && claude.InputBoxVisible(plain) && !screen.Choosing(plain) && !screen.ClaudeSpinnerRunning.MatchString(plain) {
		idleEvents = b.tr.Idle()
		steerrest.BindIdleSettle(idleEvents, &b.interruptMark) // keep the short window when idle() is nil (#33624 R3-P2)
	}
	b.mu.Unlock()
	if emitTasks {
		list := make([]map[string]any, len(tasks))
		for i, t := range tasks {
			list[i] = map[string]any{"description": t}
		}
		b.out.Emit(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": list})
	}
	for _, ev := range idleEvents {
		b.out.Emit(ev)
	}
}
