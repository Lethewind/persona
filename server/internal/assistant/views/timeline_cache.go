package views

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only summaries from the same model, prompt and source window can enter prev.
func timelineCacheRows(turns []timelineTurnMaterial, cached map[proto.UserInputItemID]db.TimelineTurnJudgment, modelFP string) map[proto.UserInputItemID]db.TimelineTurnJudgment {
	valid := make(map[proto.UserInputItemID]db.TimelineTurnJudgment)
	for _, t := range turns {
		r, ok := cached[t.item]
		if ok && r.PromptVersion == TimelineImportancePromptVer && r.ModelFP == modelFP &&
			modelFP != "" && strings.HasPrefix(r.ContentHash, t.hash+":") {
			valid[t.item] = r
		} else if ok {
			// Preserve the dependency if this stale row becomes valid again.
			valid[t.item] = db.TimelineTurnJudgment{}
		}
	}
	return valid
}

// Store source:input[:peers]. The input represents exactly the prev sent
// to the model. A separate field watches summaries first created in the
// same transaction. Those cannot be inputs, but later edits invalidate
// their dependents. Filling other holes leaves the snapshot unchanged.
func timelineContextKey(turns []timelineTurnMaterial, idx int, sent, peers map[proto.UserInputItemID]db.TimelineTurnJudgment) string {
	key := turns[idx].hash + ":" + timelinePrevKey(turns, idx, sent, 3)
	if len(peers) > 0 {
		if edits := timelinePrevKey(turns, idx, peers, 3); edits[0] != '0' {
			key += ":" + edits
		}
	}
	return key
}

func timelineContextMatches(turns []timelineTurnMaterial, idx int, valid map[proto.UserInputItemID]db.TimelineTurnJudgment, key string) bool {
	fields := strings.Split(key, ":")
	if (len(fields) != 2 && len(fields) != 3) || fields[0] != turns[idx].hash {
		return false
	}
	for _, field := range fields[1:] {
		if len(field) != 33 || field[0] < '0' || field[0] > '3' || timelinePrevKey(turns, idx, valid, field[0]-'0') != field {
			return false
		}
	}
	return true
}

// The low bit selects the immediate predecessor, the next bit the older one.
func timelinePrevKey(turns []timelineTurnMaterial, idx int, rows map[proto.UserInputItemID]db.TimelineTurnJudgment, include byte) string {
	mask := byte(0)
	deps := make(map[proto.UserInputItemID]db.TimelineTurnJudgment, 2)
	for i := max(0, idx-2); i < idx; i++ {
		bit := byte(1 << (idx - 1 - i))
		id := turns[i].item
		if row, ok := rows[id]; ok && include&bit != 0 {
			mask |= bit
			deps[id] = row
		}
	}
	raw, _ := json.Marshal(buildTimelinePrevSummary(turns, idx, deps))
	sum := sha256.Sum256(raw)
	return string('0'+mask) + hex.EncodeToString(sum[:16])
}

func buildTimelinePrevSummary(turns []timelineTurnMaterial, idx int, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) []string {
	start := max(0, idx-2)
	if start >= idx {
		return nil
	}
	var out []string
	used := 0
	for i := start; i < idx; i++ {
		t := turns[i]
		askBit := firstSentenceRunes(t.ask, timelinePrevAskRunes)
		ansBit := firstSentenceRunes(t.answer, timelinePrevAnsRunes)
		if j, ok := cached[t.item]; ok && len(j.Marks) > 0 && strings.TrimSpace(j.Reason) != "" {
			ansBit = "[" + strings.Join(j.Marks, ",") + "] " + clipRunes(j.Reason, timelinePrevAnsRunes)
		}
		line := strings.TrimSpace("U: " + askBit + " | A: " + ansBit)
		if line == "U:  | A:" {
			continue
		}
		n := utf8.RuneCountInString(line)
		if used+n > timelinePrevMaxRunes {
			line = clipRunes(line, max(0, timelinePrevMaxRunes-used))
			if line != "" {
				out = append(out, line)
			}
			break
		}
		used += n
		out = append(out, line)
	}
	return out
}
