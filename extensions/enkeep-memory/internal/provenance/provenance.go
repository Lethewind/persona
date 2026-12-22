// Package provenance owns the single derivation of a unit's birth-context
// provenance (which system/space/workspace/session a piece of material was
// spoken in) shared by the live daily extraction lane (internal/curate) and
// the historical lane (internal/history). There is only one ref-prefix ->
// source-code table and one metadata session-class derivation (equivalently
// moved from curate/preclean.go); channels differ only in how they fetch
// source metadata and whether S3 agent line/state heuristics are available.
package provenance

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

var (
	// cronStrongRe detects explicit cron schedules, scheduled-job markers,
	// batch patrol/export directives, and third-person automated "send summary
	// to user" prompts (moved identically from curate/preclean.go).
	cronStrongRe = regexp.MustCompile(`(?i)` +
		`\bcron(\s+(expression|job|trigger|schedule|task))?\b|\bcrontab\b|\[scheduled\]|\[cron\]|` +
		`\bscheduled\s+(run|trigger|job|task|patrol|export|check)\b|定时触发|定时任务触发|` +
		`(?:^|\s)(?:\*|\d+(?:-\d+)?(?:/\d+)?)\s+(?:\*|\d+(?:-\d+)?(?:/\d+)?)\s+(?:\*|\d+)\s+(?:\*|\d+)\s+(?:\*|\d+)(?:\s|$)|` +
		`(把|将).{0,24}(摘要|结果|报告|汇总|清单|文本|统计).{0,12}(发给|发送给|推送给|汇报给)用户|` +
		`(摘要|报告|结果)(文本)?(直接)?(发给|发送给|推送给)用户|` +
		`\bsend\s+(the\s+)?(summary|digest|report)\s+(text\s+)?to\s+(the\s+)?user\b|` +
		`(每日|每天|每小时|每周|定时|定期|自动).{0,16}(导出|采集|拉取|同步|巡检|扫描|抓取|备份|清理).{0,24}(先.{0,12}再|增量拉取|校验|写入|落盘|推送|汇总|发给用户|脚本|任务)|` +
		`(增量拉取|全量拉取|批量巡检|定时巡检|定时导出|自动巡检|每日导出用量|用量数据导出|自动化巡检)`)

	cronFreqRe     = regexp.MustCompile(`(?i)每日|每天|每小时|每周|定时|定期|自动执行|\b(daily|hourly|weekly|scheduled|periodic)\b`)
	cronPipelineRe = regexp.MustCompile(`(?i)先采集|再校验|批量导出|自动同步|健康检查|导出用量|落库|写入文件|静默执行|无需打扰|\b(batch\s+(check|export|sync)|incremental\s+pull|health\s*check)\b`)
	cronOutputRe   = regexp.MustCompile(`(?i)无异常则静默|无变化则跳过|仅异常时通知|严格按以下格式输出|stdout|exit\s*code`)

	scheduledMetaNameRe = regexp.MustCompile(`(?i)\bcron\b|\bscheduled\s+(job|task|run)\b|定时(任务|巡检|导出|拉取|同步|汇总|播报|推送)|每日(导出|巡检|拉取|同步|汇总|用量)`)
)

// SystemCodeStrict maps a prefixed unit reference ("<kind>/<id>") and optional
// metadata kind to the entry source code (entry.Src*). It is the single shared
// prefix -> code table across both lanes.
//
// Bare IDs (no slash) are NOT auto-prefixed here: bare queue chat ID
// normalization belongs solely to SplitRef on the history lane so that legacy
// curate.unitCode keeps byte-identical return values on every input (including
// bare IDs and Ref=="" with Kind=="segments"). Unknown or empty inputs without
// kind=="segments" return "" — never guessing S8.
func SystemCodeStrict(ref, kind string) string {
	switch {
	case strings.HasPrefix(ref, "chats/persona-"):
		return entry.SrcAssistant // S1: the user's chats with the assistant
	case strings.HasPrefix(ref, "agents/"):
		return entry.SrcAgent // S3: other agents' sessions
	case strings.HasPrefix(ref, "segments/") || kind == "segments":
		return entry.SrcTools // S4: dug tool/segment sessions
	case strings.HasPrefix(ref, "asks/"):
		return entry.SrcAsk // S2: ask_user interactions
	case strings.HasPrefix(ref, "todos/"):
		return entry.SrcTodo // S5: to-dos and their decisions
	case strings.HasPrefix(ref, "about/"):
		return entry.SrcAbout // S7: the user's about-me notes
	case strings.HasPrefix(ref, "memory/"):
		return entry.SrcMemory // S6: the assistant's hand-written memory
	case strings.HasPrefix(ref, "recordings/"):
		return entry.SrcRecording // S11: recordings and minutes
	case strings.HasPrefix(ref, "ledger/"):
		return entry.SrcLedger // S12: structured ledger entries
	case strings.HasPrefix(ref, "chats/"):
		return entry.SrcChat // S8: connected message sources
	}
	return ""
}

// SplitRef splits a history queue reference into its KB entity kind, entity id,
// and normalized "<kind>/<id>" reference.
//
//   - Empty/blank references return ("", "", "").
//   - Slashed references "<kind>/<id>" with both parts non-empty return
//     (kind, id, kind+"/"+id); malformed slashed references ("/x", "chats/")
//     return ("", "", "").
//   - A bare ID (no slash) is a KB chat ID under the history queue convention,
//     so it normalizes to ("chats", id, "chats/"+id).
func SplitRef(ref string) (entityKind, id, normRef string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", ""
	}
	if k, tail, ok := strings.Cut(ref, "/"); ok {
		if k == "" || tail == "" {
			return "", "", ""
		}
		return k, tail, k + "/" + tail
	}
	return "chats", ref, "chats/" + ref
}

// TagValue returns the trimmed value of the first tag carrying prefix.
func TagValue(tags []string, prefix string) string {
	for _, t := range tags {
		if v, ok := strings.CutPrefix(t, prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// HasTag reports whether tags contain want exactly.
func HasTag(tags []string, want string) bool {
	return slices.Contains(tags, want)
}

// IsCronOrScheduledPrompt reports whether text is a T3 automated cron/scheduled/
// batch-patrol script prompt (moved identically from curate/preclean.go).
func IsCronOrScheduledPrompt(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	if cronStrongRe.MatchString(t) {
		return true
	}
	signals := 0
	if cronFreqRe.MatchString(t) {
		signals++
	}
	if cronPipelineRe.MatchString(t) {
		signals++
	}
	if cronOutputRe.MatchString(t) {
		signals++
	}
	return signals >= 2
}

// IsScheduledMeta reports whether metadata or ref marks a unit as a scheduled/
// cron automation session (moved identically from curate/preclean.go).
func IsScheduledMeta(ref, kind, name string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch k {
	case "scheduled", "cron", "cronjob", "automation":
		return true
	}
	r := strings.ToLower(strings.TrimSpace(ref))
	if strings.HasPrefix(r, "cron/") || strings.HasPrefix(r, "scheduled/") {
		return true
	}
	return scheduledMetaNameRe.MatchString(strings.TrimSpace(name))
}

// S1LineCheck reports the result of running the S1 all-cron line check on a
// unit's lines.
type S1LineCheck uint8

const (
	// S1LinesUnknown means the caller did not inspect lines; an untagged S1
	// assistant chat stays empty rather than guessing direct_human.
	S1LinesUnknown S1LineCheck = iota
	// S1LinesAllCron means the unit has >=1 line and every line matches
	// IsCronOrScheduledPrompt -> SessionScheduled.
	S1LinesAllCron
	// S1LinesNotAllCron means lines were checked and at least one line is not
	// a cron prompt (or live preclean saw 0 lines) -> SessionDirectHuman.
	S1LinesNotAllCron
)

// CheckS1Lines evaluates the S1 all-cron line check shared by the live and
// history lanes on raw line bodies (stripping relay.RelayedMark). An empty
// slice returns S1LinesUnknown so callers without line access never guess.
func CheckS1Lines(bodies []string) S1LineCheck {
	if len(bodies) == 0 {
		return S1LinesUnknown
	}
	for _, b := range bodies {
		body := strings.TrimPrefix(b, relay.RelayedMark)
		if !IsCronOrScheduledPrompt(body) {
			return S1LinesNotAllCron
		}
	}
	return S1LinesAllCron
}

// SessionClassInput carries the metadata (and optional caller-supplied S1 line
// check and live SeenSession facts) for the single shared session-class
// derivation moved from curate/preclean.go.
type SessionClassInput struct {
	Ref           string
	Kind          string
	Name          string
	Tags          []string
	S1Lines       S1LineCheck
	SeenByPersona bool
	SeenClass     entry.SessionClass
}

// SessionClassMeta is the single shared metadata session-class classifier
// moved identically from curate/preclean.go. When needsAgentLines is true, the
// unit is an S3/agent session without a decisive metadata/state label: live
// preclean continues with its S3 line heuristics, while the history lane leaves
// SessionClass empty.
func SessionClassMeta(in SessionClassInput) (cls entry.SessionClass, needsAgentLines bool) {
	if IsScheduledMeta(in.Ref, in.Kind, in.Name) {
		return entry.SessionScheduled, false
	}
	if raw := TagValue(in.Tags, "session_class:"); raw != "" {
		if c, ok := entry.ParseSessionClass(raw); ok {
			return c, false
		}
	}
	src := SystemCodeStrict(in.Ref, in.Kind)
	if src == entry.SrcAssistant {
		switch in.S1Lines {
		case S1LinesAllCron:
			return entry.SessionScheduled, false
		case S1LinesNotAllCron:
			return entry.SessionDirectHuman, false
		default:
			return "", false
		}
	}
	if src == entry.SrcTools || in.Kind == "segments" {
		return entry.SessionCodingAgent, false
	}
	if src != entry.SrcAgent && in.Kind != "agent" {
		return "", false
	}
	if HasTag(in.Tags, "by_persona") || in.SeenByPersona {
		return entry.SessionDispatchedTask, false
	}
	if in.SeenClass.Valid() {
		return in.SeenClass, false
	}
	return "", true
}

// Input is the channel-neutral set of birth-context facts a channel supplies.
// When SessionClassProvided is true, the caller already ran its classifier
// (even if the result is ""); Derive only normalizes SessionClass and never
// re-runs SessionClassMeta.
type Input struct {
	Ref                  string
	Kind                 string // kbsrc.Meta.Kind
	Name                 string // kbsrc.Meta.Name
	Space                string // kbsrc.Meta.Space
	Workspace            string // resolved workspace/project name
	Tags                 []string
	S1Lines              S1LineCheck
	SessionClass         entry.SessionClass
	SessionClassProvided bool
}

// Derive builds the optional provenance block. It returns nil when every
// dimension is empty so callers omit the block instead of persisting an empty
// object. Space and Workspace are trimmed; SessionClass is normalized.
func Derive(in Input) *schema.Provenance {
	sys := SystemCodeStrict(in.Ref, in.Kind)
	space := strings.TrimSpace(in.Space)
	workspace := strings.TrimSpace(in.Workspace)
	var cls entry.SessionClass
	if in.SessionClassProvided {
		if strings.TrimSpace(string(in.SessionClass)) != "" {
			if c, ok := entry.ParseSessionClass(string(in.SessionClass)); ok {
				cls = c
			}
		}
	} else {
		cls, _ = SessionClassMeta(SessionClassInput{
			Ref:     in.Ref,
			Kind:    in.Kind,
			Name:    in.Name,
			Tags:    in.Tags,
			S1Lines: in.S1Lines,
		})
	}
	if sys == "" && space == "" && workspace == "" && cls == "" {
		return nil
	}
	return &schema.Provenance{
		System:       sys,
		Space:        space,
		Workspace:    workspace,
		SessionClass: string(cls),
	}
}
