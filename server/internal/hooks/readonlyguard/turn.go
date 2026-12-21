// Package readonlyguard tracks repeated refusals in runtime hook turns.
//
//persona:layer library
package readonlyguard

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// unknownBatchRefusalLimit bounds consecutive refusals only when the transcript
// cannot confirm whether sibling tool calls belong to the same assistant message.
const unknownBatchRefusalLimit = 4

// DenialKey distinguishes commands locally. It never contains raw input.
type DenialKey struct {
	tool, reason string
	command      [32]byte
}

func RefusalKey(tool string, verdict readonlycmd.Verdict, input json.RawMessage) DenialKey {
	key := DenialKey{tool: tool, reason: verdict.Code}
	if tool == "Bash" {
		name := verdict.Subject
		if name == "Bash" {
			name = ""
			var line string
			if raw, ok := shellread.InputCommand(input, false); ok && json.Unmarshal(raw, &line) == nil {
				name = shellread.SingleCommandName(line)
			}
		}
		if name != "" {
			key.command = sha256.Sum256([]byte(name))
		}
	}
	return key
}

// Turn tracks consecutive denials independently for the parent and each child.
type Turn struct {
	workers map[string]refusal
	replays map[[2]string]bool
	alerted map[DenialKey]bool
}

type refusal struct {
	key           DenialKey
	use           string
	batch         string
	previousUse   string
	previousBatch string
	unknownCount  int
}

func (t *Turn) Refuse(agent, use string, messages ToolMessages, key DenialKey) (stop, alert bool) {
	event := [2]string{agent, use}
	if stopped, seen := t.replays[event]; seen && use != "" {
		return stopped, false
	}
	prior := t.workers[agent]
	batch := messages.byUse[use]
	next := refusal{key: key, use: use, batch: batch, unknownCount: 1}
	repeated := false
	if prior.unknownCount > 0 && prior.key == key && (key.tool != "Bash" || key.command != [32]byte{}) {
		confirmed := messages.byUse[prior.use]
		priorBatch := prior.batch
		if confirmed != "" {
			priorBatch = confirmed
			if batch == "" && messages.latest != "" && messages.latest != confirmed {
				batch = messages.latest
			}
		}
		previousBatch := cmp.Or(messages.byUse[prior.previousUse], prior.previousBatch)
		delayed := previousBatch != "" && confirmed != "" && previousBatch != confirmed
		sameBatch := priorBatch != "" && batch != "" && priorBatch == batch
		crossed := priorBatch != "" && batch != "" && priorBatch != batch
		if sameBatch {
			// Sibling tool_use blocks in the same assistant message are not retries;
			// keep the unknown-batch counter unchanged so a large parallel batch never trips the cap.
			next.previousUse = prior.previousUse
			next.previousBatch = previousBatch
			next.unknownCount = prior.unknownCount
			repeated = delayed
		} else {
			next.previousUse = prior.use
			next.previousBatch = priorBatch
			next.unknownCount = prior.unknownCount + 1
			repeated = crossed || delayed || next.unknownCount >= unknownBatchRefusalLimit
		}
	}
	// Never forcibly kill the agent turn on repeated read-only denials; keep emitting one
	// advisory alert per denial key so supervisors can observe loops without aborting work.
	stop = false
	if t.workers == nil {
		t.workers = make(map[string]refusal)
	}
	t.workers[agent] = next
	if use != "" {
		if t.replays == nil {
			t.replays = make(map[[2]string]bool)
		}
		t.replays[event] = stop
	}
	alert = repeated && !t.alerted[key]
	if alert {
		if t.alerted == nil {
			t.alerted = make(map[DenialKey]bool)
		}
		t.alerted[key] = true
	}
	return stop, alert
}

func (t *Turn) Reset() {
	clear(t.workers)
	clear(t.replays)
}

func (t *Turn) Progress(agent string) {
	delete(t.workers, agent)
}
