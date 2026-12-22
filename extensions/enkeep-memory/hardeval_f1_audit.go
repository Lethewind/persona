package main

import (
	"bufio"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	f1RecoverSchema    = "recoverable_schema"
	f1RecoverSpeaker   = "recoverable_speaker"
	f1RecoverOwnership = "recoverable_ownership_or_scope"
	f1RecoverGrounding = "recoverable_grounding"
	f1GuardrailOnly    = "intentional_guardrail"
	f1RecoverOther     = "other_rejection"
	f1VerdictHigh      = "recoverable_capture_loss_high"
	f1VerdictMedium    = "possible_capture_loss_medium"
	f1VerdictGuardrail = "intentional_guardrail_only"
	f1VerdictNoSignal  = "no_prior_rejection_signal"
)

func classifyRejectionRecoverability(code string) string {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "SCHEMA":
		return f1RecoverSchema
	case "SPEAKER_UNRESOLVED", "QUOTE_WRONG_SPEAKER", "SPEAKER_MISMATCH", "PERSON_UNRESOLVED":
		return f1RecoverSpeaker
	case "NOT_ABOUT_OWNER", "NOT_SELF", "INTERACTION_NOT_TO_AI", "IMPACT_OBJECT",
		"TIER_NOT_ALLOWED", "FACET_NOT_ALLOWED", "ASSISTANT_SOURCE", "SELF_WORD":
		return f1RecoverOwnership
	case "QUOTE_NOT_FOUND", "QUOTE_WRONG_LINE", "ENTITY_NOT_IN_EVIDENCE",
		"DETAIL_NOT_IN_EVIDENCE", "ANCHOR_NOT_FOUND", "JUDGEMENT_UNGROUNDED":
		return f1RecoverGrounding
	case "PRIVATE_FINANCE", "SENSITIVE_OFF", "SECRET", "CRON_PROMPT":
		return f1GuardrailOnly
	default:
		return f1RecoverOther
	}
}

func isRecoverableBucket(bucket string) bool {
	switch bucket {
	case f1RecoverSchema, f1RecoverSpeaker, f1RecoverOwnership, f1RecoverGrounding:
		return true
	default:
		return false
	}
}

// classifySourceChannel maps a raw Done.Chat unit ref strictly to an synthetic source-channel bucket.
// Raw chat/session/person/project names are never returned.
func classifySourceChannel(chat string) string {
	c := strings.ToLower(strings.TrimSpace(chat))
	if c == "" {
		return "unknown_unjoined"
	}
	prefix := c
	if i := strings.IndexAny(c, "/:"); i > 0 {
		prefix = c[:i]
	}
	switch prefix {
	case "assistant", "conv", "conversation":
		return "S1_assistant"
	case "ask", "interaction", "interactions", "card", "cards":
		return "S2_ask_user"
	case "agent", "agents", "session", "sessions":
		return "S3_agent_session"
	case "segment", "segments", "tool", "tools":
		return "S4_tool_segment"
	case "todo", "todos":
		return "S5_todo"
	case "memory", "memories", "feedback":
		return "S6_memory_note"
	case "about":
		return "S7_about"
	case "chat", "chats", "mail", "email", "feishu", "lark", "wechat", "slack", "doc", "docs", "code", "message", "messages":
		return "S8_chat_or_sync"
	case "kb", "people", "project", "projects":
		return "S9_kb"
	case "recording", "recordings", "meeting", "meetings", "minutes":
		return "S11_recording"
	case "ledger", "rulebook", "entry", "entries":
		return "S12_ledger"
	case "sent":
		return "S13_sent"
	default:
		return "other_unit"
	}
}

type auditDoneMeta struct {
	Key     string
	Day     string
	Step    string
	Chat    string
	Channel string
	Tier    string
	Passed  int
	Flagged int
	Reject  int
}

func resolveStateFileAndDir(stateInput string) (stateFile, stateDir string, err error) {
	fi, err := os.Stat(stateInput)
	if err != nil {
		return "", "", err
	}
	if fi.IsDir() {
		return filepath.Join(stateInput, "state.json"), stateInput, nil
	}
	return stateInput, filepath.Dir(stateInput), nil
}

func loadAllDoneIndex(stateDir string, st *store.State) (byDayKey map[string]auditDoneMeta, byKey map[string]auditDoneMeta) {
	byDayKey = map[string]auditDoneMeta{}
	byKey = map[string]auditDoneMeta{}
	add := func(d *store.Done) {
		if d == nil || d.Key == "" {
			return
		}
		meta := auditDoneMeta{
			Key:     d.Key,
			Day:     heDay(d.Day),
			Step:    d.Step,
			Chat:    d.Chat,
			Channel: classifySourceChannel(d.Chat),
			Tier:    d.Tier,
			Passed:  d.Passed,
			Flagged: d.Flagged,
			Reject:  d.Reject,
		}
		if meta.Day != "" {
			byDayKey[meta.Day+"|"+meta.Key] = meta
		}
		if _, exists := byKey[meta.Key]; !exists || meta.Chat != "" {
			byKey[meta.Key] = meta
		}
	}
	if st != nil {
		for _, d := range st.Done {
			add(d)
		}
	}
	readJSONL := func(path string, gz bool) {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		var sc *bufio.Scanner
		if gz {
			gr, err := gzip.NewReader(f)
			if err != nil {
				return
			}
			defer gr.Close()
			sc = bufio.NewScanner(gr)
		} else {
			sc = bufio.NewScanner(f)
		}
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var d store.Done
			if json.Unmarshal([]byte(line), &d) == nil {
				add(&d)
			}
		}
	}
	readJSONL(filepath.Join(stateDir, "done-index.jsonl"), false)
	if files, err := filepath.Glob(filepath.Join(stateDir, "archive", "done-*.jsonl.gz")); err == nil {
		sort.Strings(files)
		for _, p := range files {
			readJSONL(p, true)
		}
	}
	return byDayKey, byKey
}

func loadAllRejections(stateDir string, st *store.State) (all []store.Rejection, liveCount, archivedCount int) {
	seen := map[string]bool{}
	add := func(r store.Rejection) bool {
		day := heDay(r.Day)
		if day != "" {
			r.Day = day
		}
		sum := sha1.Sum([]byte(r.Claim))
		sig := r.Day + "|" + r.Key + "|" + r.Class + "|" + r.Code + "|" + hex.EncodeToString(sum[:8])
		if seen[sig] {
			return false
		}
		seen[sig] = true
		all = append(all, r)
		return true
	}
	if st != nil {
		for _, r := range st.Rejections {
			if add(r) {
				liveCount++
			}
		}
	}
	if files, err := filepath.Glob(filepath.Join(stateDir, "archive", "rejections-*.jsonl.gz")); err == nil {
		sort.Strings(files)
		for _, p := range files {
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			gr, err := gzip.NewReader(f)
			if err != nil {
				f.Close()
				continue
			}
			sc := bufio.NewScanner(gr)
			sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				var r store.Rejection
				if json.Unmarshal([]byte(line), &r) == nil {
					if add(r) {
						archivedCount++
					}
				}
			}
			gr.Close()
			f.Close()
		}
	}
	return all, liveCount, archivedCount
}

var f1EnglishStop = map[string]bool{
	"always": true, "never": true, "before": true, "after": true, "with": true, "without": true,
	"from": true, "that": true, "this": true, "these": true, "those": true, "should": true,
	"must": true, "when": true, "where": true, "what": true, "which": true, "about": true,
	"into": true, "onto": true, "over": true, "under": true, "only": true, "also": true,
	"just": true, "more": true, "most": true, "some": true, "each": true, "every": true,
	"very": true, "make": true, "made": true, "have": true, "does": true, "done": true,
	"will": true, "would": true, "could": true, "they": true, "them": true, "their": true,
	"user": true, "assistant": true, "agent": true, "task": true, "work": true,
}

var f1CJKStop = map[string]bool{
	"不要": true, "不能": true, "可以": true, "应该": true, "需要": true, "用户": true,
	"助手": true, "如果": true, "时候": true, "直接": true, "默认": true, "问题": true,
	"进行": true, "已经": true, "没有": true, "不是": true, "或者": true, "因为": true,
	"所以": true, "然后": true, "一个": true, "这个": true, "那个": true, "这样": true,
	"那样": true, "要求": true, "情况": true, "方式": true, "处理": true, "确认": true,
}

type f1TokenBag struct {
	cjkBi map[string]bool
	words map[string]bool
}

func extractF1Tokens(s string) f1TokenBag {
	bag := f1TokenBag{
		cjkBi: map[string]bool{},
		words: map[string]bool{},
	}
	rs := []rune(s)
	for i := 0; i+1 < len(rs); i++ {
		if unicode.Is(unicode.Han, rs[i]) && unicode.Is(unicode.Han, rs[i+1]) {
			bi := string(rs[i : i+2])
			if !f1CJKStop[bi] {
				bag.cjkBi[bi] = true
			}
		}
	}
	for _, idt := range collabExtractIdents(s) {
		if len(idt) < 4 || f1EnglishStop[idt] || collabEntityNoiseStop[idt] {
			continue
		}
		bag.words[idt] = true
	}
	return bag
}

func (b f1TokenBag) weight() int {
	return len(b.cjkBi) + 2*len(b.words)
}

func overlapF1Bags(a, b f1TokenBag) (cov float64, cjkHits, wordHits int) {
	for bi := range b.cjkBi {
		if a.cjkBi[bi] {
			cjkHits++
		}
	}
	for w := range b.words {
		if a.words[w] {
			wordHits++
		}
	}
	denom := min(a.weight(), b.weight())
	if denom <= 0 {
		return 0, cjkHits, wordHits
	}
	return float64(cjkHits+2*wordHits) / float64(denom), cjkHits, wordHits
}

type f1LexProfile struct {
	want    f1TokenBag
	mistake f1TokenBag
	sit     f1TokenBag
}

func buildF1LexProfile(inc collabIncident) f1LexProfile {
	return f1LexProfile{
		want:    extractF1Tokens(inc.Want),
		mistake: extractF1Tokens(inc.Mistake),
		sit:     extractF1Tokens(inc.Situation),
	}
}

func scoreRejectionMatch(prof f1LexProfile, inc collabIncident, claim string) (score float64, sharedBi, sharedIdents int) {
	claim = strings.TrimSpace(claim)
	if claim == "" {
		return 0, 0, 0
	}
	cb := extractF1Tokens(claim)
	if cb.weight() == 0 {
		return 0, 0, 0
	}
	wCov, wCJK, wWord := overlapF1Bags(prof.want, cb)
	mCov, mCJK, mWord := overlapF1Bags(prof.mistake, cb)
	sCov, sCJK, sWord := overlapF1Bags(prof.sit, cb)

	coreCJK := max(wCJK, mCJK)
	coreWord := max(wWord, mWord)
	sharedBi = coreCJK
	sharedIdents = coreWord
	if coreCJK == 0 && coreWord == 0 {
		sharedBi = sCJK
		sharedIdents = sWord
	}

	score = max(wCov, mCov)
	if sCov*0.65 > score {
		score = sCov * 0.65
	}
	if score > 1.0 {
		score = 1.0
	}
	return score, sharedBi, sharedIdents
}

func dayShift(day string, deltaDays int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, deltaDays).Format("2006-01-02")
}

// f1MatchedRejection is strictly synthetic: only day, hashed key prefix, enum codes/classes/channels, and numeric scores.
type f1MatchedRejection struct {
	Day            string  `json:"day"`
	KeyPrefix      string  `json:"key_prefix"`
	Code           string  `json:"code"`
	Class          string  `json:"class"`
	Recoverability string  `json:"recoverability"`
	SourceChannel  string  `json:"source_channel"`
	Step           string  `json:"step,omitempty"`
	DoneJoined     bool    `json:"done_joined"`
	SameSession    bool    `json:"same_session,omitempty"`
	MatchTier      string  `json:"match_tier"` // high | medium | same_session_only
	MatchScore     float64 `json:"match_score"`
	SharedBigrams  int     `json:"shared_bigrams"`
	SharedIdents   int     `json:"shared_idents"`
}

// f1AuditCaseReport holds synthetic pre-incident capture-loss diagnostics for one F1 incident.
type f1AuditCaseReport struct {
	ID                       string               `json:"id"`
	Source                   string               `json:"source"`
	Day                      string               `json:"day"`
	G                        bool                 `json:"g"`
	Entity                   bool                 `json:"entity"`
	HasSessionID             bool                 `json:"has_session_id"`
	PriorWindowDays          int                  `json:"prior_window_days"`
	WindowRejectionsTotal    int                  `json:"window_rejections_total"`
	WindowDoneJoinedTotal    int                  `json:"window_done_joined_total"`
	WindowCodeCounts         map[string]int       `json:"window_code_counts,omitempty"`
	WindowChannelCounts      map[string]int       `json:"window_channel_counts,omitempty"`
	WindowRunSchemaRejected  int                  `json:"window_run_schema_rejected"`
	WindowRunRefusals        int                  `json:"window_run_refusals"`
	SameSessionPriorDone     int                  `json:"same_session_prior_done"`
	SameSessionPriorRej      int                  `json:"same_session_prior_rejections"`
	SameDayLagRejections     int                  `json:"same_day_lag_rejections"`
	HighMatchCount           int                  `json:"high_match_count"`
	MediumMatchCount         int                  `json:"medium_match_count"`
	RecoverableHighCount     int                  `json:"recoverable_high_count"`
	RecoverableMediumCount   int                  `json:"recoverable_medium_count"`
	PrimaryRecoverableBucket string               `json:"primary_recoverable_bucket,omitempty"`
	PrimaryCode              string               `json:"primary_code,omitempty"`
	PrimaryChannel           string               `json:"primary_channel,omitempty"`
	BestMatchScore           float64              `json:"best_match_score"`
	AuditVerdict             string               `json:"audit_verdict"`
	TopMatches               []f1MatchedRejection `json:"top_matches,omitempty"`
}

type f1AuditReport struct {
	Label                     string              `json:"label"`
	Cell                      string              `json:"cell"`
	WindowDays                int                 `json:"window_days"`
	TotalIncidents            int                 `json:"total_incidents"`
	F1Count                   int                 `json:"f1_count"`
	LiveRejectionsLoaded      int                 `json:"live_rejections_loaded"`
	ArchivedRejectionsLoaded  int                 `json:"archived_rejections_loaded"`
	TotalUniqueRejections     int                 `json:"total_unique_rejections"`
	DoneIndexKeysLoaded       int                 `json:"done_index_keys_loaded"`
	VerdictCounts             map[string]int      `json:"verdict_counts"`
	RecoverableByBucket       map[string]int      `json:"recoverable_by_bucket"`
	RecoverableByCode         map[string]int      `json:"recoverable_by_code"`
	RecoverableByChannel      map[string]int      `json:"recoverable_by_channel"`
	GlobalPreMaxDayCodeCounts map[string]int      `json:"global_pre_max_day_code_counts"`
	Cases                     []f1AuditCaseReport `json:"cases"`
}

func shortKeyPrefix(k string) string {
	k = strings.TrimSpace(k)
	if len(k) > 8 {
		return k[:8]
	}
	return k
}

// hardevalF1Audit joins F1 (no-prior-memory) incidents against pre-incident rejections and done-index source units
// by (day, key), emitting strictly synthetic IDs and category counts with zero quotes or real names.
func hardevalF1Audit(args []string) error {
	fs := flag.NewFlagSet("hardeval f1-audit", flag.ContinueOnError)
	statePath := fs.String("state", "", "snapshot directory or path to state.json (read only)")
	casesPath := fs.String("cases", "", "path to collab.json incidents file")
	attrPath := fs.String("attribution", "", "path to failure-attribution.json")
	cell := fs.String("cell", "16384/decisions-query-sim", "attribution cell key used to select F1 incidents")
	windowDays := fs.Int("window-days", 30, "lookback window in days strictly before accident day (0 = all prior days)")
	outDir := fs.String("out", "", "optional directory to write f1-audit-<label>.{json,md}")
	label := fs.String("label", "f1", "output label")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*statePath) == "" || strings.TrimSpace(*casesPath) == "" {
		return errors.New("-state and -cases are required")
	}
	stateFile, stateDir, err := resolveStateFileAndDir(*statePath)
	if err != nil {
		return err
	}
	st, err := readState(stateFile)
	if err != nil {
		return err
	}
	set, err := readCollabSetFile(*casesPath)
	if err != nil {
		return err
	}
	attr, err := loadFailureAttribution(*attrPath)
	if err != nil {
		return err
	}

	byDayKey, byKey := loadAllDoneIndex(stateDir, st)
	allRejs, liveN, archN := loadAllRejections(stateDir, st)

	incByID := make(map[string]collabIncident, len(set.Incidents))
	for _, inc := range set.Incidents {
		incByID[inc.ID] = inc
	}

	type f1Target struct {
		inc    collabIncident
		g      bool
		entity bool
	}
	var targets []f1Target
	if attr != nil {
		for _, row := range attr.Rows {
			isF1 := len(row.Matched) == 0
			if c, ok := row.Cells[*cell]; ok && c.Cls != "" {
				isF1 = strings.HasPrefix(c.Cls, "F1") || len(row.Matched) == 0
			}
			if !isF1 {
				continue
			}
			inc, ok := incByID[row.ID]
			if !ok {
				inc = collabIncident{ID: row.ID, Day: row.Day}
			}
			targets = append(targets, f1Target{inc: inc, g: row.G, entity: row.Entity || inc.Entity})
		}
	} else {
		for _, inc := range set.Incidents {
			if !inc.PriorMemory && !hasPriorRuleMemory(st, inc) {
				targets = append(targets, f1Target{inc: inc, entity: inc.Entity})
			}
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].inc.Day != targets[j].inc.Day {
			return targets[i].inc.Day < targets[j].inc.Day
		}
		return targets[i].inc.ID < targets[j].inc.ID
	})

	maxDay := ""
	for _, t := range targets {
		if t.inc.Day > maxDay {
			maxDay = t.inc.Day
		}
	}

	globalPreCodes := map[string]int{}
	for _, r := range allRejs {
		if r.Day != "" && (maxDay == "" || r.Day < maxDay) {
			globalPreCodes[r.Code]++
		}
	}

	rep := f1AuditReport{
		Label:                     *label,
		Cell:                      *cell,
		WindowDays:                *windowDays,
		TotalIncidents:            len(set.Incidents),
		F1Count:                   len(targets),
		LiveRejectionsLoaded:      liveN,
		ArchivedRejectionsLoaded:  archN,
		TotalUniqueRejections:     len(allRejs),
		DoneIndexKeysLoaded:       len(byKey),
		VerdictCounts:             map[string]int{},
		RecoverableByBucket:       map[string]int{},
		RecoverableByCode:         map[string]int{},
		RecoverableByChannel:      map[string]int{},
		GlobalPreMaxDayCodeCounts: globalPreCodes,
		Cases:                     make([]f1AuditCaseReport, 0, len(targets)),
	}

	for _, t := range targets {
		inc := t.inc
		prof := buildF1LexProfile(inc)
		winStart := ""
		if *windowDays > 0 && inc.Day != "" {
			winStart = dayShift(inc.Day, -*windowDays)
		}

		cr := f1AuditCaseReport{
			ID:                  inc.ID,
			Source:              inc.Source,
			Day:                 inc.Day,
			G:                   t.g,
			Entity:              t.entity,
			HasSessionID:        strings.TrimSpace(inc.SessionID) != "",
			PriorWindowDays:     *windowDays,
			WindowCodeCounts:    map[string]int{},
			WindowChannelCounts: map[string]int{},
		}

		// Count same-session prior done units strictly < inc.Day.
		sid := strings.TrimSpace(inc.SessionID)
		if sid != "" {
			for _, dm := range byDayKey {
				if dm.Day != "" && dm.Day < inc.Day && strings.Contains(dm.Chat, sid) {
					cr.SameSessionPriorDone++
				}
			}
		}

		// Count run-level obs_rejected:SCHEMA and Refusals in [winStart, inc.Day).
		for _, run := range st.Runs {
			if run == nil {
				continue
			}
			rDay := heDay(run.Period)
			if rDay == "" {
				rDay = heDay(run.Started)
			}
			if rDay == "" || rDay >= inc.Day || (winStart != "" && rDay < winStart) {
				continue
			}
			if n := run.Counts["obs_rejected:SCHEMA"]; n > 0 {
				cr.WindowRunSchemaRejected += n
			}
			for _, ref := range run.Refusals {
				if rd := heDay(ref.Day); rd != "" && rd < inc.Day && (winStart == "" || rd >= winStart) {
					cr.WindowRunRefusals++
				}
			}
		}

		var matches []f1MatchedRejection
		for _, rej := range allRejs {
			if rej.Day == "" {
				continue
			}
			dm, joined := byDayKey[rej.Day+"|"+rej.Key]
			if !joined {
				dm, joined = byKey[rej.Key]
			}
			channel := "unknown_unjoined"
			step := ""
			sameSess := false
			if joined {
				channel = dm.Channel
				step = dm.Step
				if sid != "" && strings.Contains(dm.Chat, sid) {
					sameSess = true
				}
			}
			// Also check unit ref overlap if inc.Units is populated.
			if !sameSess && joined && len(inc.Units) > 0 && dm.Chat != "" {
				uKey := dm.Chat + "@" + rej.Day
				if slices.Contains(inc.Units, uKey) {
					sameSess = true
				}
			}

			if rej.Day == inc.Day {
				sc, bi, idt := scoreRejectionMatch(prof, inc, rej.Claim)
				if sameSess || (sc >= 0.25 && (bi >= 3 || idt >= 1)) {
					cr.SameDayLagRejections++
				}
				continue
			}
			if rej.Day >= inc.Day {
				continue
			}

			inWindow := winStart == "" || rej.Day >= winStart
			if inWindow {
				cr.WindowRejectionsTotal++
				if joined {
					cr.WindowDoneJoinedTotal++
				}
				cr.WindowCodeCounts[rej.Code]++
				cr.WindowChannelCounts[channel]++
			}
			if sameSess {
				cr.SameSessionPriorRej++
			}

			sc, bi, idt := scoreRejectionMatch(prof, inc, rej.Claim)
			tier := ""
			switch {
			case (sc >= 0.35 && (bi >= 3 || idt >= 2)) || (sameSess && sc >= 0.20 && (bi >= 2 || idt >= 1)):
				tier = "high"
			case sc >= 0.22 && (bi >= 2 || idt >= 2):
				tier = "medium"
			case sameSess:
				tier = "same_session_only"
			}
			if tier == "" {
				continue
			}

			recBucket := classifyRejectionRecoverability(rej.Code)
			mr := f1MatchedRejection{
				Day:            rej.Day,
				KeyPrefix:      shortKeyPrefix(rej.Key),
				Code:           rej.Code,
				Class:          rej.Class,
				Recoverability: recBucket,
				SourceChannel:  channel,
				Step:           step,
				DoneJoined:     joined,
				SameSession:    sameSess,
				MatchTier:      tier,
				MatchScore:     sc,
				SharedBigrams:  bi,
				SharedIdents:   idt,
			}
			matches = append(matches, mr)
			if sc > cr.BestMatchScore {
				cr.BestMatchScore = sc
			}
			switch tier {
			case "high":
				cr.HighMatchCount++
				if isRecoverableBucket(recBucket) {
					cr.RecoverableHighCount++
				}
			case "medium":
				cr.MediumMatchCount++
				if isRecoverableBucket(recBucket) {
					cr.RecoverableMediumCount++
				}
			case "same_session_only":
				if isRecoverableBucket(recBucket) {
					cr.RecoverableMediumCount++
				}
			}
		}

		sort.SliceStable(matches, func(i, j int) bool {
			tierRank := func(t string) int {
				switch t {
				case "high":
					return 3
				case "medium":
					return 2
				default:
					return 1
				}
			}
			if ri, rj := tierRank(matches[i].MatchTier), tierRank(matches[j].MatchTier); ri != rj {
				return ri > rj
			}
			if matches[i].MatchScore != matches[j].MatchScore {
				return matches[i].MatchScore > matches[j].MatchScore
			}
			return matches[i].Day > matches[j].Day
		})
		if len(matches) > 8 {
			cr.TopMatches = matches[:8]
		} else {
			cr.TopMatches = matches
		}

		// Determine verdict and primary recoverable bucket/code/channel.
		var bestRec *f1MatchedRejection
		hasGuardrailOnly := false
		for i := range matches {
			m := &matches[i]
			if isRecoverableBucket(m.Recoverability) {
				if bestRec == nil {
					bestRec = m
				}
			} else if m.Recoverability == f1GuardrailOnly {
				hasGuardrailOnly = true
			}
		}
		switch {
		case cr.RecoverableHighCount > 0 && bestRec != nil:
			cr.AuditVerdict = f1VerdictHigh
			cr.PrimaryRecoverableBucket = bestRec.Recoverability
			cr.PrimaryCode = bestRec.Code
			cr.PrimaryChannel = bestRec.SourceChannel
		case cr.RecoverableMediumCount > 0 && bestRec != nil:
			cr.AuditVerdict = f1VerdictMedium
			cr.PrimaryRecoverableBucket = bestRec.Recoverability
			cr.PrimaryCode = bestRec.Code
			cr.PrimaryChannel = bestRec.SourceChannel
		case hasGuardrailOnly:
			cr.AuditVerdict = f1VerdictGuardrail
		default:
			cr.AuditVerdict = f1VerdictNoSignal
		}

		rep.VerdictCounts[cr.AuditVerdict]++
		if cr.PrimaryRecoverableBucket != "" {
			rep.RecoverableByBucket[cr.PrimaryRecoverableBucket]++
			rep.RecoverableByCode[cr.PrimaryCode]++
			rep.RecoverableByChannel[cr.PrimaryChannel]++
		}
		rep.Cases = append(rep.Cases, cr)
	}

	md := formatF1AuditMarkdown(rep)
	if dir := strings.TrimSpace(*outDir); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "f1-audit-"+*label+".json"), b, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "f1-audit-"+*label+".md"), []byte(md), 0o600); err != nil {
			return err
		}
	}
	fmt.Print(md)
	return nil
}

func formatF1AuditMarkdown(rep f1AuditReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# hardeval f1-audit (%s)\n\n", rep.Label)
	fmt.Fprintf(&b, "- cell: `%s` | f1_incidents: **%d/%d** | lookback_window: %d days\n",
		rep.Cell, rep.F1Count, rep.TotalIncidents, rep.WindowDays)
	fmt.Fprintf(&b, "- rejections_loaded: %d unique (live=%d, archived=%d) | done_index_keys: %d\n",
		rep.TotalUniqueRejections, rep.LiveRejectionsLoaded, rep.ArchivedRejectionsLoaded, rep.DoneIndexKeysLoaded)

	fmt.Fprintf(&b, "\n## F1 capture-loss verdict distribution\n\n| verdict | count |\n|---|---:|\n")
	for _, k := range []string{f1VerdictHigh, f1VerdictMedium, f1VerdictGuardrail, f1VerdictNoSignal} {
		fmt.Fprintf(&b, "| `%s` | %d |\n", k, rep.VerdictCounts[k])
	}

	if len(rep.RecoverableByBucket) > 0 {
		fmt.Fprintf(&b, "\n## recoverable capture-loss breakdown (by primary bucket / code / channel)\n\n| dimension | category | f1_cases |\n|---|---|---:|\n")
		writeMap := func(dim string, m map[string]int) {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "| %s | `%s` | %d |\n", dim, k, m[k])
			}
		}
		writeMap("bucket", rep.RecoverableByBucket)
		writeMap("code", rep.RecoverableByCode)
		writeMap("channel", rep.RecoverableByChannel)
	}

	fmt.Fprintf(&b, "\n## per-incident anonymized F1 audit\n\n")
	fmt.Fprintf(&b, "| id | src | day | win_rejs (joined) | run_SCHEMA | high/med recov | best_score | primary_code | channel | verdict |\n|---|---|---|---:|---:|---:|---:|---|---|---|\n")
	for _, c := range rep.Cases {
		code := c.PrimaryCode
		if code == "" {
			code = "-"
		}
		ch := c.PrimaryChannel
		if ch == "" {
			ch = "-"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %d (%d) | %d | %d/%d | %.2f | `%s` | `%s` | `%s` |\n",
			c.ID, c.Source, c.Day, c.WindowRejectionsTotal, c.WindowDoneJoinedTotal,
			c.WindowRunSchemaRejected, c.RecoverableHighCount, c.RecoverableMediumCount,
			c.BestMatchScore, code, ch, c.AuditVerdict)
	}
	return b.String()
}
