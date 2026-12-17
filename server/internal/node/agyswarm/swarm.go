// Package agyswarm parses Antigravity multi-account session IDs and reads
// read-only Swarm Board state from .system_generated/swarm/ inside a verified
// conversation brain root.
//
//persona:layer library
package agyswarm

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// DefaultLimit is the default message count returned when limit is omitted.
	DefaultLimit = 100
	// MaxLimit caps the maximum number of messages returned in a single board read.
	MaxLimit = 500

	swarmMetaMaxBytes    = 64 << 10  // 64 KiB for swarm.json
	swarmPlanMaxBytes    = 256 << 10 // 256 KiB for plan.json
	swarmMembersMaxBytes = 256 << 10 // 256 KiB for members.json

	// BoardMaxFileBytes caps the tail window scanned from board.jsonl.
	BoardMaxFileBytes = 8 << 20 // 8 MiB
	// BoardMaxLineBytes caps a single JSONL line read from board.jsonl.
	BoardMaxLineBytes = 512 << 10 // 512 KiB
	// MessageMaxTextBytes caps one message's text field (UTF-8 safe truncation).
	MessageMaxTextBytes = 128 << 10 // 128 KiB
	// ResponseMaxMessageBytes caps cumulative message payload bytes per response.
	ResponseMaxMessageBytes = 2 << 20 // 2 MiB
)

const (
	systemGeneratedDir = ".system_generated"
	swarmDirRel        = ".system_generated/swarm"
	swarmMetaFile      = "swarm.json"
	swarmPlanFile      = "plan.json"
	swarmMembersFile   = "members.json"
	swarmBoardFile     = "board.jsonl"
)

type rawSwarmMeta struct {
	Version   int    `json:"version"`
	Backend   string `json:"backend"`
	SwarmID   string `json:"swarm_id"`
	CreatedAt string `json:"created_at"`
}

type rawSwarmMember struct {
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	DesiredState   string `json:"desired_state"`
	DesiredModel   string `json:"desired_model"`
	AppliedModel   string `json:"applied_model"`
	WorkspaceMode  string `json:"workspace_mode"`
	Phase          string `json:"phase"`
	WakeMode       string `json:"wake_mode"`
	WaitSince      int    `json:"wait_since"`
	LastReadSeq    int    `json:"last_read_seq"`
	Killed         bool   `json:"killed"`
	Model          string `json:"model"`
}

type rawSwarmRoster struct {
	Title   string                    `json:"title"`
	Members map[string]rawSwarmMember `json:"members"`
}

type rawSwarmPlan struct {
	Goal    *proto.SwarmGoal    `json:"goal"`
	Tasks   map[string]string   `json:"tasks"`
	Threads []proto.SwarmThread `json:"threads"`
}

type rawBoardMessage struct {
	Seq       int    `json:"seq"`
	Agent     string `json:"agent"`
	Text      string `json:"text"`
	Time      string `json:"time"`
	Kind      string `json:"kind"`
	RequestID string `json:"request_id"`
}

// ValidConversationID matches nodeclient.ValidSessionID: 8-64 hex/hyphen characters.
func ValidConversationID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' || c == '-') {
			return false
		}
	}
	return true
}

// IsUUID reports whether s is a canonical 36-character hex UUID (8-4-4-4-12).
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

func validPrefix(prefix string) bool {
	if len(prefix) < 2 || len(prefix) > 64 {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return !strings.Contains(prefix, "..")
}

// ExtractConversationID extracts the underlying Antigravity conversation ID and session ID prefix
// from a runtime session ID (e.g. "agy-<uuid>", "agy2-<uuid>", "agy-work-<uuid>", or custom "<prefix><uuid>").
func ExtractConversationID(sessionID, runtimeID string) (conversation, prefix string, ok bool) {
	if sessionID == "" || strings.ContainsAny(sessionID, "@/\\") || strings.Contains(sessionID, "..") {
		return "", "", false
	}
	if runtimeID != "" {
		pfx := runtimeID + "-"
		if rest, matched := strings.CutPrefix(sessionID, pfx); matched && ValidConversationID(rest) {
			return rest, pfx, true
		}
	}
	if rest, matched := strings.CutPrefix(sessionID, "agy-"); matched && ValidConversationID(rest) {
		return rest, "agy-", true
	}
	if len(sessionID) > 37 {
		tail := sessionID[len(sessionID)-36:]
		sep := sessionID[len(sessionID)-37]
		pfx := sessionID[:len(sessionID)-36]
		if (sep == '-' || sep == '_') && IsUUID(tail) && validPrefix(pfx) {
			return tail, pfx, true
		}
	}
	return "", "", false
}

// MemberState normalizes a raw members.json entry into Persona's unified Swarm member state.
func MemberState(phase, wakeMode string, killed bool) proto.SwarmMemberState {
	switch {
	case killed || phase == "STOPPED" || phase == "KILLED":
		return proto.SwarmMemberStateStopped
	case phase == "RUNNING" && wakeMode == "working":
		return proto.SwarmMemberStateWorking
	case phase == "RUNNING" && (wakeMode == "mentions" || wakeMode == "all"):
		return proto.SwarmMemberStateWaiting
	default:
		return proto.SwarmMemberStateUnknown
	}
}

// openSwarmRoot verifies .system_generated and .system_generated/swarm are real directories (no symlinks)
// inside brain and opens .system_generated/swarm as a confined os.Root.
func openSwarmRoot(brain *os.Root) (*os.Root, error) {
	if brain == nil {
		return nil, os.ErrNotExist
	}
	sysInfo, err := brain.Lstat(systemGeneratedDir)
	if err != nil || !sysInfo.IsDir() || sysInfo.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrNotExist
	}
	swarmInfo, err := brain.Lstat(swarmDirRel)
	if err != nil || !swarmInfo.IsDir() || swarmInfo.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrNotExist
	}
	swarmRoot, err := brain.OpenRoot(swarmDirRel)
	if err != nil {
		return nil, err
	}
	opened, err := swarmRoot.Stat(".")
	if err != nil || !os.SameFile(swarmInfo, opened) {
		_ = swarmRoot.Close()
		return nil, os.ErrNotExist
	}
	return swarmRoot, nil
}

// readRegularCapped reads a regular file (never a symlink) strictly within dir up to maxBytes.
func readRegularCapped(dir *os.Root, name string, maxBytes int64) (raw []byte, exists bool, oversized bool) {
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	if info.Size() > maxBytes {
		return nil, true, true
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, false, false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, false, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, false
	}
	if int64(len(data)) > maxBytes {
		return nil, true, true
	}
	return data, true, false
}

func isRegularFile(dir *os.Root, name string) bool {
	info, err := dir.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

// ReadWorkers reads the compact backward-compatible worker roster for session.info.
func ReadWorkers(openBrain func(string) (*os.Root, error), conversation string) []proto.SwarmWorker {
	if openBrain == nil || !ValidConversationID(conversation) {
		return nil
	}
	brain, err := openBrain(conversation)
	if err != nil {
		return nil
	}
	defer brain.Close()
	swarmRoot, err := openSwarmRoot(brain)
	if err != nil {
		return nil
	}
	defer swarmRoot.Close()
	raw, exists, oversized := readRegularCapped(swarmRoot, swarmMembersFile, swarmMembersMaxBytes)
	if !exists || oversized {
		return nil
	}
	var roster rawSwarmRoster
	if json.Unmarshal(raw, &roster) != nil {
		return nil
	}
	var workers []proto.SwarmWorker
	for _, name := range slices.Sorted(maps.Keys(roster.Members)) {
		member := roster.Members[name]
		if member.Role == "worker" && strings.TrimSpace(name) != "" {
			workers = append(workers, proto.SwarmWorker{
				Name:  name,
				State: MemberState(member.Phase, member.WakeMode, member.Killed),
			})
		}
	}
	return workers
}

// ReadInfo reads both the backward-compatible swarm_workers list and the lightweight SwarmSummary
// for session.info without scanning plan.json or board.jsonl.
func ReadInfo(openBrain func(string) (*os.Root, error), conversation string) ([]proto.SwarmWorker, *proto.SwarmSummary) {
	if openBrain == nil || !ValidConversationID(conversation) {
		return nil, nil
	}
	brain, err := openBrain(conversation)
	if err != nil {
		return nil, nil
	}
	defer brain.Close()
	swarmRoot, err := openSwarmRoot(brain)
	if err != nil {
		return nil, nil
	}
	defer swarmRoot.Close()

	var (
		hasMeta   bool
		meta      rawSwarmMeta
		hasRoster bool
		roster    rawSwarmRoster
	)
	if raw, exists, oversized := readRegularCapped(swarmRoot, swarmMetaFile, swarmMetaMaxBytes); exists && !oversized {
		if json.Unmarshal(raw, &meta) == nil {
			hasMeta = true
		}
	}
	if raw, exists, oversized := readRegularCapped(swarmRoot, swarmMembersFile, swarmMembersMaxBytes); exists && !oversized {
		if json.Unmarshal(raw, &roster) == nil {
			hasRoster = true
		}
	}
	if !hasMeta && !hasRoster && !isRegularFile(swarmRoot, swarmBoardFile) && !isRegularFile(swarmRoot, swarmPlanFile) {
		return nil, nil
	}

	var workers []proto.SwarmWorker
	summary := &proto.SwarmSummary{
		Present: true,
		SwarmID: proto.SwarmID(strings.TrimSpace(meta.SwarmID)),
		Title:   strings.TrimSpace(roster.Title),
	}
	if hasRoster {
		for _, name := range slices.Sorted(maps.Keys(roster.Members)) {
			if strings.TrimSpace(name) == "" {
				continue
			}
			member := roster.Members[name]
			state := MemberState(member.Phase, member.WakeMode, member.Killed)
			summary.MemberCount++
			if member.Role == "worker" {
				summary.WorkerCount++
				switch state {
				case proto.SwarmMemberStateWorking:
					summary.WorkingCount++
				case proto.SwarmMemberStateWaiting:
					summary.WaitingCount++
				case proto.SwarmMemberStateStopped:
					summary.StoppedCount++
				}
				workers = append(workers, proto.SwarmWorker{Name: name, State: state})
			}
		}
		summary.Active = summary.WorkingCount+summary.WaitingCount > 0
	}
	return workers, summary
}

// ReadBoard reads the complete (or summary/incremental) read-only Swarm Board for conversation.
func ReadBoard(
	openBrain func(string) (*os.Root, error),
	conversation, sessionID string,
	q proto.SwarmQuery,
	resolveSession func(convID string) string,
) proto.SwarmBoard {
	board := proto.EmptySwarmBoard(sessionID)
	if openBrain == nil || !ValidConversationID(conversation) {
		return board
	}
	brain, err := openBrain(conversation)
	if err != nil {
		return board
	}
	defer brain.Close()
	swarmRoot, err := openSwarmRoot(brain)
	if err != nil {
		return board
	}
	defer swarmRoot.Close()

	var (
		hasMeta   bool
		meta      rawSwarmMeta
		hasRoster bool
		roster    rawSwarmRoster
		hasPlan   bool
		hasBoard  bool
		truncated bool
	)

	if raw, exists, oversized := readRegularCapped(swarmRoot, swarmMetaFile, swarmMetaMaxBytes); exists {
		if oversized {
			truncated = true
			hasMeta = true
		} else if json.Unmarshal(raw, &meta) == nil {
			hasMeta = true
		}
	}

	if raw, exists, oversized := readRegularCapped(swarmRoot, swarmMembersFile, swarmMembersMaxBytes); exists {
		if oversized {
			truncated = true
			hasRoster = true
		} else if json.Unmarshal(raw, &roster) == nil {
			hasRoster = true
		}
	}

	var plan *proto.SwarmPlan
	if !q.Summary {
		if raw, exists, oversized := readRegularCapped(swarmRoot, swarmPlanFile, swarmPlanMaxBytes); exists {
			if oversized {
				truncated = true
				hasPlan = true
			} else if p := parsePlan(raw); p != nil {
				plan = p
				hasPlan = true
			}
		}
	}

	var lastPostByAgent map[string]int
	if !q.Summary {
		msgs, latestSeq, lastPosts, hasMore, boardTrunc, boardExists := readBoardJSONL(swarmRoot, q)
		hasBoard = boardExists
		lastPostByAgent = lastPosts
		board.LatestSeq = latestSeq
		board.HasMore = hasMore
		if boardTrunc {
			truncated = true
		}
		if msgs != nil {
			board.Messages = msgs
		}
	} else {
		// Summary mode skips reading plan.json and board.jsonl bodies; check file presence only if meta/roster missing.
		if !hasMeta && !hasRoster {
			hasPlan = isRegularFile(swarmRoot, swarmPlanFile)
			hasBoard = isRegularFile(swarmRoot, swarmBoardFile)
		}
	}

	if !hasMeta && !hasRoster && !hasPlan && !hasBoard {
		return board
	}

	board.Present = true
	board.Truncated = truncated
	board.Plan = plan

	mergedMeta := proto.SwarmMeta{
		SwarmID:   proto.SwarmID(strings.TrimSpace(meta.SwarmID)),
		Title:     strings.TrimSpace(roster.Title),
		Backend:   strings.TrimSpace(meta.Backend),
		Version:   meta.Version,
		CreatedAt: strings.TrimSpace(meta.CreatedAt),
	}
	if mergedMeta != (proto.SwarmMeta{}) {
		board.Swarm = &mergedMeta
	}

	if hasRoster && len(roster.Members) > 0 {
		members := make([]proto.SwarmMember, 0, len(roster.Members))
		activeWorkers := 0
		for name, raw := range roster.Members {
			if strings.TrimSpace(name) == "" {
				continue
			}
			state := MemberState(raw.Phase, raw.WakeMode, raw.Killed)
			if raw.Role == "worker" && (state == proto.SwarmMemberStateWorking || state == proto.SwarmMemberStateWaiting) {
				activeWorkers++
			}
			convID := strings.TrimSpace(raw.ConversationID)
			var resolvedSID string
			if convID != "" && resolveSession != nil {
				resolvedSID = resolveSession(convID)
			}
			members = append(members, proto.SwarmMember{
				Name:           name,
				Role:           proto.SwarmMemberRole(raw.Role),
				State:          state,
				Phase:          proto.SwarmMemberPhase(raw.Phase),
				WakeMode:       raw.WakeMode,
				DesiredState:   proto.SwarmDesiredState(raw.DesiredState),
				WorkspaceMode:  raw.WorkspaceMode,
				Killed:         raw.Killed,
				Model:          raw.Model,
				AppliedModel:   raw.AppliedModel,
				DesiredModel:   raw.DesiredModel,
				ConversationID: wireids.ConversationID(convID),
				SessionID:      wireids.SessionID(resolvedSID),
				WaitSince:      raw.WaitSince,
				LastReadSeq:    raw.LastReadSeq,
				LastPostSeq:    lastPostByAgent[name],
			})
		}
		slices.SortFunc(members, compareMembers)
		board.Members = members
		board.Active = activeWorkers > 0
	}

	return board
}

func compareMembers(a, b proto.SwarmMember) int {
	ac := a.Role == proto.SwarmMemberRoleCoordinator
	bc := b.Role == proto.SwarmMemberRoleCoordinator
	if ac != bc {
		if ac {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.Name, b.Name)
}

func parsePlan(raw []byte) *proto.SwarmPlan {
	var p rawSwarmPlan
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	out := &proto.SwarmPlan{}
	if p.Goal != nil && (strings.TrimSpace(p.Goal.Title) != "" || strings.TrimSpace(p.Goal.Line) != "") {
		out.Goal = &proto.SwarmGoal{
			Title: p.Goal.Title,
			Line:  p.Goal.Line,
		}
	}
	if len(p.Tasks) > 0 {
		out.Tasks = p.Tasks
	}
	if len(p.Threads) > 0 {
		out.Threads = p.Threads
	}
	if out.Goal == nil && len(out.Tasks) == 0 && len(out.Threads) == 0 {
		return nil
	}
	return out
}

func readBoardJSONL(dir *os.Root, q proto.SwarmQuery) (messages []proto.SwarmMessage, latestSeq int, lastPosts map[string]int, hasMore bool, truncated bool, exists bool) {
	info, err := dir.Lstat(swarmBoardFile)
	if err != nil || !info.Mode().IsRegular() {
		return []proto.SwarmMessage{}, 0, nil, false, false, false
	}
	f, err := dir.Open(swarmBoardFile)
	if err != nil {
		return []proto.SwarmMessage{}, 0, nil, false, false, false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return []proto.SwarmMessage{}, 0, nil, false, false, false
	}

	fileTruncated := false
	if opened.Size() > BoardMaxFileBytes {
		if _, err := f.Seek(opened.Size()-BoardMaxFileBytes, io.SeekStart); err != nil {
			return []proto.SwarmMessage{}, 0, nil, false, false, true
		}
		fileTruncated = true
	}

	br := bufio.NewReaderSize(io.LimitReader(f, BoardMaxFileBytes+1), 64<<10)
	if fileTruncated {
		if err := discardLine(br); err != nil && !errors.Is(err, io.EOF) {
			return []proto.SwarmMessage{}, 0, nil, true, true, true
		}
	}

	var parsed []proto.SwarmMessage
	lastPosts = map[string]int{}
	for {
		line, oversized, rerr := readBoundedLine(br, BoardMaxLineBytes)
		if oversized {
			truncated = true
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var raw rawBoardMessage
			if json.Unmarshal(trimmed, &raw) == nil && raw.Seq > 0 {
				text, clipped := truncateUTF8(raw.Text, MessageMaxTextBytes)
				if clipped {
					truncated = true
				}
				if raw.Seq > latestSeq {
					latestSeq = raw.Seq
				}
				if raw.Agent != "" && raw.Seq > lastPosts[raw.Agent] {
					lastPosts[raw.Agent] = raw.Seq
				}
				parsed = append(parsed, proto.SwarmMessage{
					Seq:       raw.Seq,
					Agent:     raw.Agent,
					Text:      text,
					Time:      raw.Time,
					Kind:      proto.SwarmMessageKind(raw.Kind),
					RequestID: proto.SwarmRequestID(raw.RequestID),
				})
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			break
		}
	}

	slices.SortStableFunc(parsed, func(a, b proto.SwarmMessage) int {
		return cmp.Compare(a.Seq, b.Seq)
	})

	limit := DefaultLimit
	if q.Limit != nil {
		limit = *q.Limit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	if limit < 0 {
		limit = 0
	}

	if limit == 0 {
		more := latestSeq > q.SinceSeq || (fileTruncated && len(parsed) == 0 && opened.Size() > 0)
		return []proto.SwarmMessage{}, latestSeq, lastPosts, more, truncated || fileTruncated, true
	}

	if q.SinceSeq > 0 {
		// Incremental mode: messages with seq > since_seq in ascending order.
		start := 0
		for start < len(parsed) && parsed[start].Seq <= q.SinceSeq {
			start++
		}
		candidates := parsed[start:]
		selected := make([]proto.SwarmMessage, 0, min(limit, len(candidates)))
		usedBytes := 0
		for _, m := range candidates {
			if len(selected) >= limit {
				break
			}
			cost := messagePayloadCost(m)
			if len(selected) > 0 && usedBytes+cost > ResponseMaxMessageBytes {
				truncated = true
				break
			}
			selected = append(selected, m)
			usedBytes += cost
		}
		hasMore = len(selected) < len(candidates)
		if fileTruncated && (len(parsed) == 0 || parsed[0].Seq > q.SinceSeq+1) {
			truncated = true
		}
		return selected, latestSeq, lastPosts, hasMore, truncated, true
	}

	// Tail mode (since_seq == 0): latest limit messages, returned in ascending seq order.
	selected := make([]proto.SwarmMessage, 0, min(limit, len(parsed)))
	usedBytes := 0
	for i := len(parsed) - 1; i >= 0 && len(selected) < limit; i-- {
		m := parsed[i]
		cost := messagePayloadCost(m)
		if len(selected) > 0 && usedBytes+cost > ResponseMaxMessageBytes {
			truncated = true
			break
		}
		selected = append(selected, m)
		usedBytes += cost
	}
	slices.Reverse(selected)
	hasMore = len(selected) < len(parsed) || fileTruncated
	if fileTruncated {
		truncated = true
	}
	return selected, latestSeq, lastPosts, hasMore, truncated, true
}

func messagePayloadCost(m proto.SwarmMessage) int {
	return len(m.Text) + len(m.Agent) + len(m.Time) + len(m.Kind) + len(m.RequestID) + 64
}

func discardLine(br *bufio.Reader) error {
	for {
		_, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return err
	}
}

func readBoundedLine(br *bufio.Reader, maxBytes int) (line []byte, oversized bool, err error) {
	var buf []byte
	for {
		chunk, rerr := br.ReadSlice('\n')
		if !oversized {
			if len(buf)+len(chunk) > maxBytes {
				oversized = true
				buf = nil
			} else if len(chunk) > 0 {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		return buf, oversized, rerr
	}
}

func truncateUTF8(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}
