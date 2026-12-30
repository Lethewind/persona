package transcript

import (
	"bytes"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// turnOriginMaxUserItems bounds how many non-tool-result user items TurnOrigin carries on one session.items reply.
	// Exceeding this cap marks TurnOrigin incomplete so callers fail closed rather than receiving a huge or truncated list.
	turnOriginMaxUserItems = 128

	// turnOriginMaxBriefItems bounds how many brief-candidate items TurnOrigin carries for SelectBriefInput.
	turnOriginMaxBriefItems = 32

	// turnOriginColdMaxBytes bounds detached backwards reading in the unparsed cold prefix when locating the latest
	// turn's opening entry on a huge cold-opened transcript.
	turnOriginColdMaxBytes int64 = 64 << 20 // 64 MiB

	// turnOriginColdChunkBytes is one detached backwards chunk read in the cold prefix.
	turnOriginColdChunkBytes int64 = 4 << 20 // 4 MiB
)

// isTurnOpeningUserInput matches turnread.SplitLastTurn's non-queued user-input boundary: a user text (non-blank) or
// image item that is not a tool result, not a task notice, and not queued.
func isTurnOpeningUserInput(it proto.Item) bool {
	if it.Role != "user" || it.ToolUseID != "" || it.Task != nil || it.Queued {
		return false
	}
	switch it.Kind {
	case proto.KindText:
		return strings.TrimSpace(it.Text) != ""
	case proto.KindImage:
		return true
	}
	return false
}

// isTurnOriginUserItem reports whether it must be inspected for turn provenance / owner-consent checks: any
// non-tool-result user item (text, image, wake, queued, peer, injected, task notice, etc.) or any item
// (regardless of Role or Kind) carrying wake/source/injected/peer provenance or task provenance that is not
// a verified synchronous foreground subagent tool_result (Role=="user", Kind==KindToolResult, ToolUseID!="",
// Task.SyncResult==true). Queued/background subagent reports rewritten by agentPeer/agentNotification leave
// SyncResult false and are preserved for fail-closed rejection.
func isTurnOriginUserItem(it proto.Item) bool {
	if it.Wake || it.Source != nil || it.Injected != nil || it.From != "" {
		return true
	}
	if it.Task != nil && !(it.Role == "user" && it.Kind == proto.KindToolResult && it.ToolUseID != "" && it.Task.SyncResult) {
		return true
	}
	return it.Role == "user" && it.Kind != proto.KindToolResult && it.ToolUseID == ""
}

// isBriefRelevantItem reports whether it can be inspected or selected by turnread.SelectBriefInput.
func isBriefRelevantItem(it proto.Item) bool {
	if it.Wake && !it.Queued {
		return true
	}
	return it.Role == "user" && it.Kind == proto.KindText && (it.Task == nil || it.Wake)
}

// CompactTurnOriginItems returns a newly allocated ascending slice containing only the items that
// ExtractTurnOrigin can read from a prefix of already-read rows: its first item (the oldest block of a group at the
// edge, which may itself be neither a user nor a brief item) and every item matching isTurnOriginUserItem or
// isBriefRelevantItem. Non-relevant payloads (large tool results, assistant steps, ...) are dropped so a long read
// prefix can be released before the next batch. The result is a copy and never aliases items' backing array.
func CompactTurnOriginItems(items []proto.Item) []proto.Item {
	if len(items) == 0 {
		return nil
	}
	kept := make([]proto.Item, 0, len(items))
	for i, it := range items {
		if i == 0 || isTurnOriginUserItem(it) || isBriefRelevantItem(it) {
			kept = append(kept, it)
		}
	}
	return kept
}

func sameTurnOriginEntry(prev, cur proto.Item) bool {
	if cur.Seq > 0 && prev.Seq == cur.Seq {
		return true
	}
	if p, _, ok := strings.Cut(cur.ID, "#"); ok && p != "" {
		if q, _, ok2 := strings.Cut(prev.ID, "#"); ok2 && q == p {
			return true
		}
	}
	return false
}

// ExtractTurnOrigin computes an authoritative TurnOrigin from an ascending slice of items.
// reachedStart must be true when items starts at the beginning of the conversation (no older unparsed items exist).
// When the latest turn's opening entry is found inside items (with no unsplit prefix gap), Complete is true unless
// the user-item cap is exceeded.
func ExtractTurnOrigin(items []proto.Item, reachedStart bool) *proto.TurnOrigin {
	if len(items) == 0 {
		return nil
	}
	openIdx := -1
	for i := len(items) - 1; i >= 0; i-- {
		if isTurnOpeningUserInput(items[i]) {
			anchor := items[i]
			for i > 0 && sameTurnOriginEntry(items[i-1], anchor) {
				i--
			}
			openIdx = i
			break
		}
	}
	if openIdx < 0 {
		// Check for a trailing unqueued non-user wake (e.g. a background task completion notice or /loop fire that
		// started a turn without a user prompt). Preserve it as the opening item so TurnProvenance still sees
		// TurnScheduled and SelectBriefInput can pick the wake.
		for i := len(items) - 1; i >= 0; i-- {
			if items[i].Wake && !items[i].Queued {
				op := items[i]
				return (&proto.TurnOrigin{
					Complete:          true,
					AllRoleProvenance: true,
					Opening:           &op,
					UserItems:         []proto.Item{op},
					BriefItems:        extractBriefItems(items, i),
				}).WithoutMemoryInjections()
			}
		}
		return &proto.TurnOrigin{Complete: false}
	}
	// If an unqueued wake appeared AFTER openIdx (e.g. an idle background-task notice or /loop fire that opened a
	// brand-new turn after the previous user turn ended), that wake opened the latest turn, not the older user message.
	for i := len(items) - 1; i > openIdx; i-- {
		if items[i].Wake && !items[i].Queued {
			op := items[i]
			var userItems []proto.Item
			for _, it := range items[i:] {
				if !isTurnOriginUserItem(it) {
					continue
				}
				if len(userItems) >= turnOriginMaxUserItems {
					return &proto.TurnOrigin{Complete: false}
				}
				userItems = append(userItems, it)
			}
			return (&proto.TurnOrigin{
				Complete:          true,
				AllRoleProvenance: true,
				Opening:           &op,
				UserItems:         userItems,
				BriefItems:        extractBriefItems(items, i),
			}).WithoutMemoryInjections()
		}
	}
	// If the opening entry sits at index 0 and we did not reach the start of history, an earlier block of the same
	// multipart entry (same Seq / base ID) could lie before items[0]; fail closed in that case.
	if openIdx == 0 && !reachedStart {
		return &proto.TurnOrigin{Complete: false}
	}

	turn := items[openIdx:]
	opening := turn[0]
	var userItems []proto.Item
	for _, it := range turn {
		if !isTurnOriginUserItem(it) {
			continue
		}
		if len(userItems) >= turnOriginMaxUserItems {
			return &proto.TurnOrigin{Complete: false}
		}
		userItems = append(userItems, it)
	}
	briefItems := extractBriefItems(items, openIdx)
	return (&proto.TurnOrigin{
		Complete:          true,
		AllRoleProvenance: true,
		Opening:           &opening,
		UserItems:         userItems,
		BriefItems:        briefItems,
	}).WithoutMemoryInjections()
}

// extractBriefItems collects the trailing brief-relevant items (ending at the latest turn) sufficient for
// turnread.SelectBriefInput to reach the same result as on the full slice. It walks backwards until it passes any
// SourceAutoContinue chain and captures the deciding origin item (owner text with non-empty stripped content, wake,
// or non-auto-continue sourced item).
func extractBriefItems(items []proto.Item, openIdx int) []proto.Item {
	// Walk backwards from the end of items until we have the deciding item for SelectBriefInput.
	var rev []proto.Item
	skippedCont := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if !isBriefRelevantItem(it) {
			continue
		}
		if len(rev) >= turnOriginMaxBriefItems {
			return nil
		}
		rev = append(rev, it)
		resumedWake := skippedCont && it.Wake && !it.Queued
		if resumedWake {
			break
		}
		if it.Role != "user" || it.Kind != proto.KindText || (it.Task != nil && !it.Wake) {
			continue
		}
		src := prompts.ItemSource(it)
		if src != nil && src.Kind == proto.SourceAutoContinue && !it.Wake {
			skippedCont = true
			continue
		}
		if src == nil && it.From == "" && !it.Wake {
			// Context-only user text is skipped by SelectBriefInput; keep walking backwards if StripSnapshot empties it.
			if strings.TrimSpace(StripSnapshot(it.Text)) == "" {
				continue
			}
			// We found a non-empty user text item; if it is at or before openIdx we have everything needed.
			if i <= openIdx {
				break
			}
			// Even inside the current turn (e.g. a queued owner message), SelectBriefInput would stop on it.
			break
		}
		// Non-auto-continue sourced item, peer message, or user text wake: SelectBriefInput stops here.
		break
	}
	if len(rev) == 0 {
		return nil
	}
	slices.Reverse(rev)
	return rev
}

// LatestTurnOrigin returns the authoritative TurnOrigin for the latest turn of f (beforeSeq == 0).
// It first inspects the already-parsed items in f.items (covering arbitrarily long turns already in memory, e.g. >2,000
// items) and, if f was opened cold with an unparsed prefix (f.base > 0) whose hot tail does not contain the opening
// user input, performs a bounded detached backwards scan of the cold prefix without mutating f.items or f.base.
// Returns nil when the file is empty; returns &proto.TurnOrigin{Complete: false} when the opening entry cannot be
// proven within the bounded scan budget.
func (f *File) LatestTurnOrigin() *proto.TurnOrigin {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.items) == 0 && f.base == 0 {
		return nil
	}
	// Fast path: check f.items already parsed in memory. f.items always begins on a whole transcript line boundary
	// (openWindow/loadOlder/Refresh never split a line), so any unqueued user input or wake inside f.items is the
	// authoritative latest turn opener.
	if len(f.items) > 0 {
		hasOpener := false
		for i := len(f.items) - 1; i >= 0; i-- {
			if isTurnOpeningUserInput(f.items[i]) || (f.items[i].Wake && !f.items[i].Queued) {
				hasOpener = true
				break
			}
		}
		if hasOpener {
			if origin := extractTurnOriginWholeLines(f.items); origin != nil && origin.Complete {
				return origin
			}
			// If extractTurnOriginWholeLines returned !Complete (e.g. exceeded turnOriginMaxUserItems), fail closed.
			return &proto.TurnOrigin{Complete: false}
		}
	}
	if f.base == 0 || f.win == nil {
		return &proto.TurnOrigin{Complete: false}
	}
	// Cold prefix path: the latest turn's opening entry lies in lines 1..f.base.
	return f.scanColdLatestTurnOriginLocked()
}

// scanColdLatestTurnOriginLocked scans lines 1..f.base backwards in bounded chunks to locate the latest turn's opening
// user input and collect every non-tool-result user item between it and the end of f.items. It does not mutate f.items,
// f.base, or f.tree. Callers hold f.mu.
func (f *File) scanColdLatestTurnOriginLocked() *proto.TurnOrigin {
	w := f.win
	if w == nil || f.base <= 0 || f.Path == "" {
		return &proto.TurnOrigin{Complete: false}
	}
	fh, err := openTranscript(f.Path)
	if err != nil {
		return &proto.TurnOrigin{Complete: false}
	}
	defer fh.Close()
	st, err := statOpenedTranscript(fh)
	if err != nil || (f.ino != 0 && inode(st) != f.ino) || st.Size() < w.end {
		return &proto.TurnOrigin{Complete: false}
	}

	// Fail fast if hot tail already exceeds the user-item cap.
	hotUserCount := 0
	for _, it := range f.items {
		if isTurnOriginUserItem(it) {
			hotUserCount++
			if hotUserCount > turnOriginMaxUserItems {
				return &proto.TurnOrigin{Complete: false}
			}
		}
	}

	// Walk backwards through lines 1..f.base in detached chunks up to turnOriginColdMaxBytes.
	hi := f.base
	var spent int64
	var coldChunks [][]proto.Item // newest chunk first; reversed once opening is found
	foundOpen := false

	for hi > 0 && spent < turnOriginColdMaxBytes {
		endOff := w.lineStart(hi+1, w.end)
		if endOff <= w.starts[0] {
			break
		}
		budget := min(turnOriginColdChunkBytes, turnOriginColdMaxBytes-spent)
		// Pick the earliest line start within budget before endOff.
		lo := hi
		for lo > 1 && endOff-w.starts[lo-2] <= budget {
			lo--
		}
		if endOff-w.starts[lo-1] > budget {
			// Single line larger than remaining budget: cannot prove what it contains, fail closed.
			return &proto.TurnOrigin{Complete: false}
		}
		chunkBytes := endOff - w.starts[lo-1]
		data := make([]byte, chunkBytes)
		if nr, rerr := fh.ReadAt(data, w.starts[lo-1]); rerr != nil || nr != len(data) {
			return &proto.TurnOrigin{Complete: false}
		}
		spent += chunkBytes

		// Parse only user-input-capable lines in this chunk (skipping giant assistant/tool payloads).
		meta := Meta{Sidechain: f.meta.Sidechain, Codex: w.codex, OrcaRollout: w.orca}
		var chunkItems []proto.Item
		seq := lo
		rem := data
		for {
			nl := bytes.IndexByte(rem, '\n')
			if nl < 0 {
				break
			}
			line := rem[:nl]
			rem = rem[nl+1:]
			if len(bytes.TrimSpace(line)) > 0 {
				if parsed := turnOriginParseLine(seq, line, &meta); len(parsed) > 0 {
					for _, it := range parsed {
						u := uuidOf(it.ID)
						if f.tree != nil && f.tree.hidden[u] {
							continue
						}
						if f.tree != nil && f.tree.withdrawn[u] {
							it.Withdrawn = true
						}
						lightIt, _ := light(it, false)
						chunkItems = append(chunkItems, lightIt)
					}
				}
			}
			seq++
		}
		coldChunks = append(coldChunks, chunkItems)
		// Check whether this chunk contains an unqueued opening user input or unqueued wake.
		for i := len(chunkItems) - 1; i >= 0; i-- {
			if isTurnOpeningUserInput(chunkItems[i]) || (chunkItems[i].Wake && !chunkItems[i].Queued) {
				foundOpen = true
				break
			}
		}
		hi = lo - 1
		if foundOpen {
			break
		}
	}

	if !foundOpen {
		return &proto.TurnOrigin{Complete: false}
	}

	// Stitch cold chunks (oldest first) plus hot tail items and extract TurnOrigin.
	slices.Reverse(coldChunks)
	var combined []proto.Item
	for _, ch := range coldChunks {
		combined = append(combined, ch...)
	}
	// Preserve hot tail's user/brief items (non-user items are not needed by ExtractTurnOrigin).
	// Merge in order by taking items from f.items that are relevant to turn origin or brief selection.
	for _, it := range f.items {
		if isTurnOriginUserItem(it) || isBriefRelevantItem(it) {
			combined = append(combined, it)
		}
	}
	// If the first chunk started at line 1 (hi == 0), we reached the start of history; otherwise, the opening
	// line is complete because chunks always start on whole line boundaries (lo..hi), so no multipart entry can
	// be split across the chunk boundary.
	return extractTurnOriginWholeLines(combined)
}

// extractTurnOriginWholeLines is ExtractTurnOrigin when items is guaranteed to start on a whole transcript line
// boundary (so an opening entry at index 0 cannot be missing earlier blocks from the same line).
func extractTurnOriginWholeLines(items []proto.Item) *proto.TurnOrigin {
	return ExtractTurnOrigin(items, true)
}

// turnOriginParseLine parses only lines that can emit user inputs or wake notices, avoiding full decoding of
// assistant/tool-output lines during detached cold-prefix scanning.
func turnOriginParseLine(seq int, line []byte, meta *Meta) []proto.Item {
	if meta.Codex {
		return codexNavigationInput(seq, line, meta)
	}
	var h struct {
		Type       string `json:"type"`
		Subtype    string `json:"subtype"`
		Attachment *struct {
			Type string `json:"type"`
		} `json:"attachment"`
	}
	if unmarshalLine(line, &h) != nil {
		return nil
	}
	switch {
	case h.Type == "user":
		return ParseLine(seq, line, meta)
	case h.Type == "system" && (h.Subtype == "local_command" || h.Subtype == "scheduled_task_fire"):
		return ParseLine(seq, line, meta)
	case h.Type == "attachment" && h.Attachment != nil && h.Attachment.Type == "queued_command":
		return ParseLine(seq, line, meta)
	default:
		return nil
	}
}
