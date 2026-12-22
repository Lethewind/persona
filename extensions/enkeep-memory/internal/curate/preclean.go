package curate

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// PrecleanStats reports what deterministic pre-model cleaning removed before triage and L0 extraction.
type PrecleanStats struct {
	LinesBefore            int
	LinesAfter             int
	BytesBefore            int
	BytesAfter             int
	BoilerplateLines       int
	TemplateLines          int
	CronLines              int
	SupervisorForwardLines int
	S3UnitsDropped         int
	CronUnitsDropped       int
}

var (
	// supervisorForwardRe matches supervisor-to-supervisor conversation_send/a2a forwarding templates and
	// scheduled/heartbeat patrol notices. Purely structural, zero personal names.
	supervisorForwardRe = regexp.MustCompile(`(?i)` +
		`\[conversation_send\]|\bconversation_send\b.{0,32}(转发|发送|发给|同步|通知|转交|forward|relay)|` +
		`\[a2a_send\]|\[supervisor[-_ ]?(forward|relay|patrol|handoff)\]|\[heartbeat\]|` +
		`【(主管转发|主管同步|主管转交|定时巡检|巡检通报|自动巡检|心跳巡检)】|` +
		`(主管间转发|来自[^。\n]{0,16}主管转发|由[^。\n]{0,16}主管通过\s*conversation_send\s*转发)|` +
		`\bforwarded\s+from\s+(another\s+)?supervisor\b|\bheartbeat\s+(check|ping|patrol)\b|心跳巡检触发`)

	// unitMetaDevRe detects agent/extension/prompt meta-development context (pure structural file/artifact names).
	unitMetaDevRe = regexp.MustCompile(`(?i)\b(persona-extension\.json|SKILL\.md|AGENTS\.md|CLAUDE\.md|daily\.md|daily\.schema\.json|v05_types\.go)\b|prompts/[a-z0-9._-]+\.(md|json)`)
	// unitBuildCmdRe detects concrete engineering build/git/test/container commands in S3 text lines.
	unitBuildCmdRe = regexp.MustCompile(`(?i)\b(go\s+(test|build|vet|run)|npm\s+(run|test|install)|pnpm\s+|cargo\s+(test|build)|pytest\b|xcodebuild\b|docker(\s+compose)?\b|git\s+(commit|push|rebase|merge|checkout)|gh\s+pr\b|make\b)|跑构建|跑单测|跑门禁`)
	// workCallsRe extracts tool-call counts from formatted S3 folded work lines ("N 次工具调用").
	workCallsRe = regexp.MustCompile(`(\d+)\s*次工具调用`)
)

// IsSupervisorForwardPrompt reports whether text is a supervisor-to-supervisor conversation_send forwarding template
// or heartbeat/patrol envelope that should be stripped before triage and L0 extraction.
func IsSupervisorForwardPrompt(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	return supervisorForwardRe.MatchString(t)
}

func tagValue(tags []string, prefix string) string {
	return provenance.TagValue(tags, prefix)
}

func hasTag(tags []string, want string) bool {
	return provenance.HasTag(tags, want)
}

func setSessionClassTag(u *Unit, cls entry.SessionClass) {
	if u == nil || !cls.Valid() {
		return
	}
	if tagValue(u.Meta.Tags, "session_class:") != "" {
		return
	}
	u.Meta.Tags = append(u.Meta.Tags, "session_class:"+string(cls))
}

func unitWorkspace(u *Unit, st *store.State) string {
	if u == nil {
		return ""
	}
	if ws := tagValue(u.Meta.Tags, "workspace:"); ws != "" {
		return ws
	}
	if st != nil && st.SeenSessions != nil {
		if id, ok := strings.CutPrefix(u.Ref, srcs.KindAgents+"/"); ok {
			if seen := st.SeenSessions[id]; seen != nil && seen.Project != "" {
				p := strings.TrimRight(strings.TrimSpace(seen.Project), "/\\")
				if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
					p = p[i+1:]
				}
				if p != "" && p != "." && p != ".." && p != "~" {
					return p
				}
			}
		}
	}
	return ""
}

// ClassifyUnitSession deterministically classifies a unit's interaction SessionClass using universal structural
// features only (never hardcoded personal workspace names).
func ClassifyUnitSession(u Unit, st *store.State) entry.SessionClass {
	var seenByPersona bool
	var seenClass entry.SessionClass
	if st != nil && st.SeenSessions != nil {
		if id, ok := strings.CutPrefix(u.Ref, srcs.KindAgents+"/"); ok {
			if seen := st.SeenSessions[id]; seen != nil {
				seenByPersona = seen.ByPersona
				seenClass = seen.SessionClass
			}
		}
	}
	s1Check := provenance.S1LinesNotAllCron
	if strings.HasPrefix(u.Ref, "chats/persona-") && len(u.Lines) > 0 {
		bodies := make([]string, len(u.Lines))
		for i, l := range u.Lines {
			bodies[i] = l.Body
		}
		s1Check = provenance.CheckS1Lines(bodies)
	}
	cls, needsAgentLines := provenance.SessionClassMeta(provenance.SessionClassInput{
		Ref:           u.Ref,
		Kind:          u.Meta.Kind,
		Name:          u.Meta.Name,
		Tags:          u.Meta.Tags,
		S1Lines:       s1Check,
		SeenByPersona: seenByPersona,
		SeenClass:     seenClass,
	})
	if !needsAgentLines {
		return cls
	}
	var (
		userTurns       int
		humanProseChars int
		foldCalls       int
		fileEdits       int
		metaDevHits     int
		metaDevEdited   bool
		hasBuildCmd     bool
		hasRelayed      bool
		firstPromptSeen bool
		firstDispatched bool
		totalUserLike   int
		scheduledLines  int
	)
	for _, l := range u.Lines {
		relayed := strings.HasPrefix(l.Body, relay.RelayedMark)
		rawBody := strings.TrimPrefix(l.Body, relay.RelayedMark)
		if relayed {
			hasRelayed = true
		}
		switch l.Speaker {
		case srcs.SpeakerPersona:
			totalUserLike++
			if !firstPromptSeen {
				firstPromptSeen = true
				firstDispatched = true
			}
			if IsCronOrScheduledPrompt(rawBody) {
				scheduledLines++
			}
			if unitMetaDevRe.MatchString(rawBody) {
				metaDevHits++
			}
		case srcs.SpeakerWork:
			if m := workCallsRe.FindStringSubmatch(rawBody); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					foldCalls += n
				}
			}
			if strings.Contains(rawBody, "改了 ") {
				fileEdits++
				if unitMetaDevRe.MatchString(rawBody) {
					metaDevEdited = true
					metaDevHits++
				}
			}
		case norm.Me:
			totalUserLike++
			if !firstPromptSeen {
				firstPromptSeen = true
				if !relayed && (relay.Classify(rawBody) == relay.Persona || IsSupervisorForwardPrompt(rawBody)) {
					firstDispatched = true
				}
			}
			if IsCronOrScheduledPrompt(rawBody) {
				scheduledLines++
			}
			if unitMetaDevRe.MatchString(rawBody) {
				metaDevHits++
			}
			if !relayed && relay.Classify(rawBody) == relay.None && !IsSupervisorForwardPrompt(rawBody) {
				clean := relay.StripBoilerplate(rawBody)
				if clean != "" {
					userTurns++
					humanProseChars += utf8.RuneCountInString(clean)
					if unitBuildCmdRe.MatchString(clean) {
						hasBuildCmd = true
					}
				}
			}
		default:
			if unitMetaDevRe.MatchString(rawBody) {
				metaDevHits++
			}
			if unitBuildCmdRe.MatchString(rawBody) {
				hasBuildCmd = true
			}
		}
	}
	if totalUserLike > 0 && scheduledLines == totalUserLike {
		return entry.SessionScheduled
	}
	if firstDispatched {
		return entry.SessionDispatchedTask
	}
	if metaDevEdited || (metaDevHits > 0 && foldCalls >= 3) {
		return entry.SessionMetaDev
	}
	if !hasRelayed && userTurns >= 2 && fileEdits == 0 && !hasBuildCmd && float64(foldCalls)/float64(userTurns) < 1.5 {
		avgLen := float64(humanProseChars) / float64(userTurns)
		if avgLen >= 15 || (userTurns >= 3 && humanProseChars >= 30) {
			return entry.SessionDirectHuman
		}
	}
	return entry.SessionCodingAgent
}

// UnitSessionClass returns the effective SessionClass for u, nil-safe on u and st.
func UnitSessionClass(u *Unit, st *store.State) entry.SessionClass {
	if u == nil {
		return ""
	}
	return ClassifyUnitSession(*u, st)
}

// IsCronOrScheduledPrompt reports whether text is a T3 automated cron/scheduled/batch-patrol script prompt that
// must be stripped before triage and L0 extraction so it never pollutes workflow or persona entries.
func IsCronOrScheduledPrompt(text string) bool {
	return provenance.IsCronOrScheduledPrompt(text)
}

// IsScheduledUnit reports whether u is marked as a scheduled/cron automation session by its metadata or ref.
func IsScheduledUnit(u Unit) bool {
	return provenance.IsScheduledMeta(u.Ref, u.Meta.Kind, u.Meta.Name)
}

// PrecleanUnits deterministically strips Persona platform boilerplate, T3 cron/scheduled automation prompts, and
// multi-session repeated S3 dispatch templates from units before they reach triage or L0 extraction models.
// Historical S3 templates from st.Entries (when st is non-nil) and same-day S3 verbatim repeats (>=3 sessions)
// are both stripped; exit-side TemplateOnly filtering remains as a secondary backstop.
func PrecleanUnits(units []Unit, st *store.State) ([]Unit, PrecleanStats) {
	var stats PrecleanStats
	tpl := map[string]bool{}
	if st != nil && len(st.Entries) > 0 {
		maps.Copy(tpl, st.TemplateQuotes())
	}
	s3Batch := map[string][]string{}
	for _, u := range units {
		if u.Entity != srcs.KindAgents || IsScheduledUnit(u) {
			continue
		}
		for _, l := range u.Lines {
			if l.Speaker == srcs.SpeakerPersona || l.Speaker == norm.Me || l.Speaker == srcs.SpeakerTest {
				body := strings.TrimPrefix(l.Body, relay.RelayedMark)
				if clean := relay.StripBoilerplate(body); clean != "" {
					s3Batch[u.Ref] = append(s3Batch[u.Ref], clean)
				}
			}
		}
	}
	maps.Copy(tpl, entry.BatchTemplateLines(s3Batch))

	out := make([]Unit, 0, len(units))
	for _, u := range units {
		if IsScheduledUnit(u) {
			for _, l := range u.Lines {
				stats.LinesBefore++
				stats.BytesBefore += len(l.Body)
				stats.CronLines++
			}
			stats.CronUnitsDropped++
			continue
		}
		// Classify before stripping lines so stripping dispatch headers never promotes a dispatched session.
		sessionCls := ClassifyUnitSession(u, st)
		isS3 := u.Entity == srcs.KindAgents
		kept := make([]norm.Line, 0, len(u.Lines))
		unitCronStripped := 0
		for _, l := range u.Lines {
			stats.LinesBefore++
			stats.BytesBefore += len(l.Body)

			relayed := strings.HasPrefix(l.Body, relay.RelayedMark)
			rawBody := strings.TrimPrefix(l.Body, relay.RelayedMark)
			clean := relay.StripBoilerplate(rawBody)
			if clean == "" {
				stats.BoilerplateLines++
				continue
			}
			if IsSupervisorForwardPrompt(clean) {
				stats.SupervisorForwardLines++
				continue
			}
			if IsCronOrScheduledPrompt(clean) {
				stats.CronLines++
				unitCronStripped++
				continue
			}
			if isS3 && (l.Speaker == srcs.SpeakerPersona || l.Speaker == norm.Me || l.Speaker == srcs.SpeakerTest) {
				if entry.IsTemplateLine(clean, tpl) {
					stats.TemplateLines++
					continue
				}
			}
			if relayed {
				l.Body = relay.RelayedMark + clean
			} else {
				l.Body = clean
			}
			kept = append(kept, l)
			stats.LinesAfter++
			stats.BytesAfter += len(l.Body)
		}
		if len(kept) == 0 {
			if unitCronStripped > 0 {
				stats.CronUnitsDropped++
				continue
			}
			if isS3 {
				stats.S3UnitsDropped++
				continue
			}
		}
		u.Lines = kept
		setSessionClassTag(&u, sessionCls)
		out = append(out, u)
	}
	return out, stats
}
