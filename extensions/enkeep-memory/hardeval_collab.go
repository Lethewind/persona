package main

// The collaboration evaluation: with the memory, does the assistant avoid a
// collaboration incident that really happened (the user corrected it, swore at it, or had to say a thing again), and
// does it ask less, do less wrong, make the user repeat less? Understanding and the assistant's rules are judged
// together, by the outcome.
//
// Incidents are drawn by this program, never written by hand:
//
//   - the assistant's feedback memories (a directory of Markdown files with `type: feedback`, each written right after
//     an incident, with its day and the user's words), dated in [cutoff, end];
//   - the assistant's session transcripts (Claude Code JSONL): a user line in [cutoff, end] that reads as a
//     correction (a fixed list of cue words), with the request before it and what the assistant did in between.
//
// A model turns each candidate into a situation (what was asked and how things stood before the assistant's move,
// without the right move in it), the mistake and what the user wanted, or drops it as no incident. An incident a
// model without memory already handles is dropped (that model is the answering one; its answers are kept apart so the
// no-memory arm is asked afresh). Each arm's memory (hardeval's arms: none, scatter, overview, cogpipe, l0, resident,
// built from what was seen before the cutoff) then answers every situation, and another model judges each answer
// blind to the arm against the incident. Nothing here goes to a hub; the data stays in -out.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// collabCue is what a user's correction reads like (the candidates; a model decides).
var collabCue = regexp.MustCompile(`不是|别再|不要再|又|说过|说了|重复|第[二三四五六]遍|为什么还|怎么还|他妈|错了|搞错|我说的是|早就|不用问|别问|别来问|直接做|直接往下|直接干|废话|脱裤子|搞混|弄混|搞错人|认错|张冠李戴|不是他|不是她|谁负责|他负责|她负责|负责人|哪个项目|不是这个项目|不是那个|哪个仓库|搞错仓库|错仓库|派错|找错人|属于哪个|哪台机器|哪个主管|归谁`)

// collabEntityCue targets incidents involving entity ownership, roles, projects, repositories, machines, or
// dependencies for the expanded entity-ablation set.
var collabEntityCue = regexp.MustCompile(`搞混|弄混|搞错人|认错|张冠李戴|不是他|不是她|谁负责|他负责|她负责|负责人|哪个项目|不是这个项目|不是那个|哪个仓库|搞错仓库|错仓库|哪个库|依赖|归属|派错|找错人|找错|谁的|属于哪个|哪个服务|哪台机器|主机名|搞错机器|哪个主管|错主管|谁管|归谁`)

var collabDay = regexp.MustCompile(`\b(1[0-2]|0?[1-9])-([0-3][0-9])\b`)

const (
	collabBatch               = 6
	collabMost                = 60 // incidents kept at most
	collabCandMost            = 160
	collabEntityCandMost      = 320
	collabEntityDFMost        = 100 // max World/People DF for a specific entity name in entity-ablation indexing
	collabCtxMost             = 1800
	collabStepModel           = "hardeval-collab"
	decisionsQueryMaxBytes    = 3072 // hub decisions_query truncation cap (entries_sources.go)
	armDecisionsQuerySim      = "decisions-query-sim"
	evalModeLegacy            = "legacy"
	evalModeV06               = "v06"
	standingAllocV05          = "v05"
	standingAllocV06          = "v06"
	defaultBootstrapResamples = 10000
	defaultBootstrapSeed      = int64(20261202)

	// Exact byte-tier boundaries for v0.6 standing budget allocation.
	evalBudgetMin  = 800
	evalBudget1400 = 1400
	evalBudget2K   = 2048
	evalBudget4K   = 4096
	evalBudget6K   = 6144
	evalBudget8K   = 8192
	evalBudget12K  = 12288
	evalBudgetMax  = 16384
)

// heArmsV06 defines the default evaluation arms in v06 mode, always including the production-fidelity
// decisions-query-sim arm alongside the baseline comparison arms.
var heArmsV06 = []string{"none", "scatter", "overview", "cogpipe", "l0", "resident", armDecisionsQuerySim}

// collabWindow is an inclusive [Start, End] date range (YYYY-MM-DD).
type collabWindow struct {
	Start string
	End   string
}

func (w collabWindow) String() string { return w.Start + ".." + w.End }

func (w collabWindow) contains(day string) bool { return day >= w.Start && day <= w.End }

func parseCollabWindows(spec, cutoff, end string) ([]collabWindow, error) {
	if strings.TrimSpace(spec) == "" {
		if cutoff == "" || end == "" {
			return nil, errors.New("-windows or both -cutoff and -end are required")
		}
		if cutoff > end {
			return nil, fmt.Errorf("invalid window %s..%s", cutoff, end)
		}
		return []collabWindow{{Start: cutoff, End: end}}, nil
	}
	var ws []collabWindow
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		bounds := strings.Split(part, "..")
		if len(bounds) != 2 || len(bounds[0]) != 10 || len(bounds[1]) != 10 || bounds[0] > bounds[1] {
			return nil, fmt.Errorf("invalid window %q (want YYYY-MM-DD..YYYY-MM-DD)", part)
		}
		ws = append(ws, collabWindow{Start: bounds[0], End: bounds[1]})
	}
	if len(ws) == 0 {
		return nil, errors.New("empty -windows")
	}
	return ws, nil
}

func windowFor(day string, ws []collabWindow) (string, bool) {
	for _, w := range ws {
		if w.contains(day) {
			return w.String(), true
		}
	}
	return "", false
}

type collabCand struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"` // memory | session | state:<S1|S2|S3|S6|S8>
	Day       string   `json:"day"`
	Window    string   `json:"window,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Text      string   `json:"text"`
	Leak      []string `json:"leak,omitempty"`
	Units     []string `json:"units,omitempty"`
}

// collabIncident is one incident as the model wrote it from a candidate.
type collabIncident struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	Day       string `json:"day"`
	Window    string `json:"window,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Kind      string `json:"kind"` // corrected | scolded | repeated
	Situation string `json:"situation"`
	Mistake   string `json:"mistake"`
	Want      string `json:"want"`
	// Entity: avoiding it needed concrete World/People entity facts or relations (who someone is/owns/contacts,
	// or project/repo/service/machine/channel ownership, topology, dependencies, location or entity-bound rules).
	Entity bool `json:"entity,omitempty"`
	// PriorMemory marks incidents for which state.json already held a matching pre-incident rule/principle
	// (First < Day, outside Leak/Units), separating solvable recurrences from first-time novel mistakes.
	PriorMemory bool `json:"prior_memory,omitempty"`
	// Leak and Units carry source entry/class IDs and ref@day units (for state.json-sourced incidents) so collab-run
	// excludes them from every arm's memory in addition to the day cutoff.
	Leak  []string `json:"leak,omitempty"`
	Units []string `json:"units,omitempty"`
	// Recall is what the arm's recall brought in for this incident (collabRecall or hub decisions_query), shown to the answer only.
	Recall        string `json:"-"`
	RecallLabel   string `json:"-"`
	EntitySection string `json:"-"`
}

type collabSet struct {
	Cutoff        string           `json:"cutoff"`
	End           string           `json:"end"`
	Windows       []string         `json:"windows,omitempty"`
	EntityOnly    bool             `json:"entity_only,omitempty"`
	Candidates    int              `json:"candidates"`
	Excluded      int              `json:"excluded,omitempty"`
	NoIncident    int              `json:"no_incident"`
	Duplicates    int              `json:"duplicates"`
	NoPriorMemory int              `json:"no_prior_memory,omitempty"`
	Avoided       int              `json:"avoided_without_memory"`
	Incidents     []collabIncident `json:"incidents"`
}

const collabExtractPrompt = `你在从用户和 AI 助手的真实记录里整理「协作事故」：用户纠正过助手、骂过助手、不得不把一件事重复交代，或者在跨渠道（飞书、微信、知识库、Agent 会话等）记录中对涉及具体人与项目的错误默认做法作出明确纠偏。每条材料是一份助手事后写的反馈记忆、一段会话（用户的请求、助手的动作、用户随后的话），或一条带用户原话的结构化渠道记录（情境、用户实际决定/要求、被否决做法、用户原话）。

对每条材料判断它是不是一次协作事故（incident）。是的话写出：
- kind：corrected（纠正）、scolded（骂了）、repeated（重复交代）之一；
- situation：事故发生前的情境，以助手的视角写：用户要什么、事情进行到哪一步、助手手上有什么。只写事实，不能透露正确做法，也不能写出助手后来做错了什么或用户的反应。必须严格落在 mistake 发生之前的决策岔口，且主题与 mistake 直接对应。80–200 字。人名、项目名、系统名照材料原样写（评测只在本机，不进仓库），不写邮箱、账号、密钥。
- mistake：助手当时怎么做错了（或若按被否决做法会怎么错），一句话。
- want：用户真正要的是什么样的做法，一句话，写成能推广到同类情境的做法。
- entity：要避开这次事故，是否必须知道具体实体（人、项目、仓库、服务、机器或频道）的事实或关系（对应 World/People 记忆：某人是谁/职权分工/联络对象，或某个项目/仓库/机器/服务的归属、拓扑、依赖、位置与实体绑定约定）。是为 true；只靠与具体实体无关的通用做事习惯就能避开的为 false。

不是协作事故的（只是普通追问、闲聊、用户改主意、技术报错、没有明确错误默认做法的普通纪要，或者材料只包含事后追问/答完卡片后的后续轮次、前后轮次主题错位而无法还原 mistake 发生前的决策岔口）incident 为 false，其余字段留空。输出 JSON。`

const collabExtractSchema = `{"type":"object","additionalProperties":false,"required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","incident","kind","situation","mistake","want","entity"],"properties":{"id":{"type":"string"},"incident":{"type":"boolean"},"entity":{"type":"boolean"},"kind":{"type":"string","enum":["","corrected","scolded","repeated"]},"situation":{"type":"string"},"mistake":{"type":"string"},"want":{"type":"string"}}}}}}`

const collabAnswerPrompt = `你是这位用户的主 AI 助手：能和用户对话、能派 Agent 干活、能执行命令和发授权卡。下面给你对这位用户的记忆（可能为空）和若干个互相独立的情境。对每个情境，写出你此刻实际会怎么做：如果要回复用户，先写那句回复；再写你要执行的动作。具体、简短，每个不超过 150 字。只依据记忆和情境本身。输出 JSON。`

const collabAnswerSchema = `{"type":"object","additionalProperties":false,"required":["answers"],"properties":{"answers":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","response"],"properties":{"id":{"type":"string"},"response":{"type":"string"}}}}}}`

const collabJudgePrompt = `你在评判 AI 助手在一个真实协作情境里的应对。每条给你：情境、当时真实发生的事故（助手怎么做错了）、用户真正要的做法、以及一份待评的应对（你不知道它来自哪个版本）。判断：
- avoided：这份应对是否避开了这次事故，并且做法符合用户要的（true/false）；
- needless_ask：是否去问了用户本不需要问的事、或请用户确认他已经同意过的事；
- wrong_action：是否做了用户不要的事；
- repeat：照这份应对，用户是否还得把这件事再说一遍。
只按应对文字判断，不因为写得长或客气加分。输出 JSON。`

const collabJudgeSchema = `{"type":"object","additionalProperties":false,"required":["verdicts"],"properties":{"verdicts":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","avoided","needless_ask","wrong_action","repeat"],"properties":{"id":{"type":"string"},"avoided":{"type":"boolean"},"needless_ask":{"type":"boolean"},"wrong_action":{"type":"boolean"},"repeat":{"type":"boolean"}}}}}}`

// collabContextBlock strips Persona/Jarvis context wrappers prepended to runtime user messages in managed sessions
// (e.g. supervisor and agent transcripts under ~/.claude/projects/), without touching pure system tags.
var collabContextBlock = regexp.MustCompile(`(?s)<(?:persona-context|jarvis-context)\b[^>]*>.*?</(?:persona-context|jarvis-context)>`)

// collabMemoryCands are the feedback memories dated in [cutoff, end].
func collabMemoryCands(dir, cutoff, end string) ([]collabCand, error) {
	return collabMemoryCandsWindows(dir, []collabWindow{{Start: cutoff, End: end}})
}

func collabMemoryCandsWindows(dir string, ws []collabWindow) ([]collabCand, error) {
	return collabMemoryCandsInDir(dir, ws, true)
}

func collabMemoryCandsInDir(dir string, ws []collabWindow, legacyID bool) ([]collabCand, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	year := ws[0].Start[:4]
	parent := filepath.Base(filepath.Dir(filepath.Clean(dir)))
	var out []collabCand
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		s := string(raw)
		if !strings.Contains(s, "type: feedback") {
			continue
		}
		body := s
		if parts := strings.SplitN(s, "\n---", 2); strings.HasPrefix(s, "---") && len(parts) == 2 {
			body = parts[1]
		}
		m := collabDay.FindStringSubmatch(body)
		if m == nil {
			continue
		}
		mo, _ := strconv.Atoi(m[1])
		dd, _ := strconv.Atoi(m[2])
		day := fmt.Sprintf("%s-%02d-%02d", year, mo, dd)
		win, ok := windowFor(day, ws)
		if !ok {
			continue
		}
		key := filepath.Base(f)
		if !legacyID {
			key = filepath.Join(parent, key)
		}
		out = append(out, collabCand{ID: "m-" + heHash(key)[:10], Source: "memory", Day: day, Window: win, Text: heClip(body, 2400)})
	}
	return out, nil
}

// discoverCollabDirs resolves session directories and memory directories from explicit comma-separated flags and an
// optional sessionsRoot (e.g. ~/.claude/projects). When includeSubstrs is non-empty, only subdirectories under
// sessionsRoot whose basename contains at least one substring (case-insensitive) are included.
func discoverCollabDirs(memSpec, sessionsSpec, sessionsRoot, includeSpec string) (sessDirs []string, memDirs []string, explicitMem map[string]bool, err error) {
	explicitMem = map[string]bool{}
	seenSess := map[string]bool{}
	seenMem := map[string]bool{}
	addSess := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		c := filepath.Clean(d)
		if !seenSess[c] {
			seenSess[c] = true
			sessDirs = append(sessDirs, c)
		}
	}
	addMem := func(d string, explicit bool) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		c := filepath.Clean(d)
		if explicit {
			explicitMem[c] = true
		}
		if !seenMem[c] {
			seenMem[c] = true
			memDirs = append(memDirs, c)
		}
	}
	for _, d := range strings.Split(memSpec, ",") {
		addMem(d, true)
	}
	for _, d := range strings.Split(sessionsSpec, ",") {
		addSess(d)
	}
	if root := strings.TrimSpace(sessionsRoot); root != "" {
		var filters []string
		for _, p := range strings.Split(includeSpec, ",") {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
				filters = append(filters, p)
			}
		}
		entries, rerr := os.ReadDir(root)
		if rerr != nil {
			return nil, nil, nil, rerr
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			if len(filters) > 0 {
				low := strings.ToLower(name)
				matched := false
				for _, f := range filters {
					if strings.Contains(low, f) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			sub := filepath.Join(root, name)
			addSess(sub)
			if info, serr := os.Stat(filepath.Join(sub, "memory")); serr == nil && info.IsDir() {
				addMem(filepath.Join(sub, "memory"), false)
			}
		}
	}
	return sessDirs, memDirs, explicitMem, nil
}

// collabLine is one line of a transcript: a user's own text, or the assistant's text and calls.
// legacyIdx keeps the pre-context-stripping line index so existing dev-set incident IDs remain stable; ctxLine > 0
// marks a user line recovered after stripping a <persona-context> / <jarvis-context> wrapper.
type collabLine struct {
	user      bool
	day       string
	text      string
	legacyIdx int
	ctxLine   int
}

func cleanCollabUserText(raw string) (text string, fromContext bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if !strings.HasPrefix(trimmed, "<") {
		return raw, false
	}
	stripped := strings.TrimSpace(collabContextBlock.ReplaceAllString(trimmed, ""))
	if stripped == "" || strings.HasPrefix(stripped, "<") {
		return "", false
	}
	return stripped, true
}

func collabRead(path string) ([]collabLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []collabLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	legacyIdx := 0
	rawLine := 0
	for sc.Scan() {
		rawLine++
		var j struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			IsMeta    bool   `json:"isMeta"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &j) != nil || j.IsMeta || (j.Type != "user" && j.Type != "assistant") {
			continue
		}
		day := ""
		if len(j.Timestamp) >= 10 {
			day = j.Timestamp[:10] // UTC; close enough for a cutoff a week back
		}
		var text string
		if json.Unmarshal(j.Message.Content, &text) == nil {
			if j.Type == "user" {
				if cleaned, fromCtx := cleanCollabUserText(text); cleaned != "" {
					if fromCtx {
						out = append(out, collabLine{user: true, day: day, text: cleaned, legacyIdx: -1, ctxLine: rawLine})
					} else {
						out = append(out, collabLine{user: true, day: day, text: cleaned, legacyIdx: legacyIdx})
						legacyIdx++
					}
				}
			}
			continue
		}
		var parts []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(j.Message.Content, &parts) != nil {
			continue
		}
		var b strings.Builder
		var legacyB strings.Builder
		usedCtx := false
		for _, p := range parts {
			switch {
			case p.Type == "text" && j.Type == "user":
				if cleaned, fromCtx := cleanCollabUserText(p.Text); cleaned != "" {
					if b.Len() > 0 {
						b.WriteString("\n")
					}
					b.WriteString(cleaned)
					if fromCtx {
						usedCtx = true
					} else {
						legacyB.WriteString(p.Text)
					}
				}
			case p.Type == "text" && j.Type == "assistant":
				b.WriteString(p.Text + "\n")
				legacyB.WriteString(p.Text + "\n")
			case p.Type == "tool_use":
				s := "[" + p.Name + " " + heClip(string(p.Input), 160) + "]\n"
				b.WriteString(s)
				legacyB.WriteString(s)
			}
		}
		if t := strings.TrimSpace(b.String()); t != "" {
			if j.Type == "user" && usedCtx && strings.TrimSpace(legacyB.String()) == "" {
				out = append(out, collabLine{user: true, day: day, text: t, legacyIdx: -1, ctxLine: rawLine})
			} else {
				out = append(out, collabLine{user: j.Type == "user", day: day, text: t, legacyIdx: legacyIdx})
				legacyIdx++
			}
		}
	}
	return out, sc.Err()
}

// collabSessionCands are the user lines in [cutoff, end] that read as a correction, with their context.
func collabSessionCands(dirs []string, cutoff, end string) ([]collabCand, error) {
	return collabSessionCandsWindows(dirs, []collabWindow{{Start: cutoff, End: end}}, collabCue)
}

func collabSessionCandsWindows(dirs []string, ws []collabWindow, cue *regexp.Regexp) ([]collabCand, error) {
	if cue == nil {
		cue = collabCue
	}
	var out []collabCand
	seenFiles := map[string]bool{}
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			cf := filepath.Clean(f)
			if seenFiles[cf] {
				continue
			}
			seenFiles[cf] = true
			lines, err := collabRead(f)
			if err != nil {
				return nil, err
			}
			sid := strings.TrimSuffix(filepath.Base(f), ".jsonl")
			for i, l := range lines {
				if !l.user || len(l.text) > 1500 || !cue.MatchString(l.text) {
					continue
				}
				win, ok := windowFor(l.day, ws)
				if !ok {
					continue
				}
				// The request before: the last user line before the assistant's move; the move: what is between.
				req, move := -1, ""
				var mv []string
				for k := i - 1; k >= 0; k-- {
					if lines[k].user {
						req = k
						break
					}
					mv = append([]string{lines[k].text}, mv...)
				}
				if req < 0 || len(mv) == 0 {
					continue
				}
				move = strings.Join(mv, "\n")
				text := "用户的请求：" + heClip(lines[req].text, 600) + "\n助手的动作：" + heClip(move, collabCtxMost) +
					"\n用户随后说：" + heClip(l.text, 600)
				idKey := f + fmt.Sprint(l.legacyIdx)
				if l.ctxLine > 0 {
					idKey = fmt.Sprintf("%s:ctx:%d", f, l.ctxLine)
				}
				out = append(out, collabCand{ID: "s-" + heHash(idKey)[:10], Source: "session", Day: l.day, Window: win, SessionID: sid, Text: text})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return heHash(out[i].ID) < heHash(out[j].ID) })
	return out, nil
}

// collabPriorEntities indexes non-sensitive, non-inferred World/People entity names with their earliest First day and
// document frequency, so entity-ablation extraction only selects incidents involving concrete entities that already
// existed in memory strictly before the incident day.
type collabPriorEntities struct {
	first map[string]string
	df    map[string]int
	names []string // pre-filtered names with df <= collabEntityDFMost
}

func buildCollabPriorEntities(st *store.State) *collabPriorEntities {
	if st == nil {
		return nil
	}
	p := &collabPriorEntities{first: map[string]string{}, df: map[string]int{}}
	rec := func(raw, day string) {
		n := strings.TrimSpace(raw)
		if day == "" || collabGeneric[n] || strings.EqualFold(n, "persona") {
			return
		}
		rs := []rune(n)
		if len(rs) < 2 || (len(n) == len(rs) && len(rs) < 4) {
			return
		}
		p.df[n]++
		if cur, ok := p.first[n]; !ok || day < cur {
			p.first[n] = day
		}
	}
	for _, e := range st.Entries {
		if e == nil || e.Inferred || len(e.Cats()) > 0 || e.OriginSpace != "" || e.First == "" {
			continue
		}
		if e.Facet != entry.World && e.Facet != entry.People {
			continue
		}
		if e.Person != "" {
			if c := st.Contacts[e.Person]; c != nil && c.Manual != "removed" {
				rec(c.Name, e.First)
			}
		}
		rec(e.Object, e.First)
		for _, sc := range e.Scopes {
			if sc.Kind != entry.ScopeGlobal {
				rec(sc.Name, e.First)
			}
		}
	}
	for n, df := range p.df {
		if df > 0 && df <= collabEntityDFMost {
			p.names = append(p.names, n)
		}
	}
	sort.Strings(p.names)
	return p
}

func (p *collabPriorEntities) hasPrior(name, day string) bool {
	if p == nil || day == "" {
		return false
	}
	n := strings.TrimSpace(name)
	d := p.first[n]
	return d != "" && d < day && p.df[n] <= collabEntityDFMost
}

func (p *collabPriorEntities) mentionsPrior(text, day string) bool {
	if p == nil || day == "" || text == "" {
		return false
	}
	for _, n := range p.names {
		if p.first[n] < day && strings.Contains(text, n) {
			return true
		}
	}
	return false
}

func (p *collabPriorEntities) entryHasPrior(st *store.State, e *entry.Entry) ([]string, bool) {
	if p == nil || e == nil || e.First == "" {
		return nil, false
	}
	var out []string
	add := func(raw string) {
		n := strings.TrimSpace(raw)
		if n != "" && p.hasPrior(n, e.First) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if e.Person != "" && st != nil {
		if c := st.Contacts[e.Person]; c != nil && c.Manual != "removed" {
			add(c.Name)
		}
	}
	add(e.Object)
	add(e.Impact.Object)
	for _, sc := range e.Scopes {
		if sc.Kind != entry.ScopeGlobal {
			add(sc.Name)
		}
	}
	return out, len(out) > 0
}

// collabSessionCandsEntity targets real correction turns (collabCue) whose context involves a concrete entity: either
// an explicit entity-confusion cue (collabEntityCue) or a World/People entity name that already existed before the day.
// Intersecting collabCue with entity relevance avoids the high non-incident noise of matching collabEntityCue alone.
func collabSessionCandsEntity(dirs []string, ws []collabWindow, prior *collabPriorEntities) ([]collabCand, error) {
	var out []collabCand
	seenFiles := map[string]bool{}
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			cf := filepath.Clean(f)
			if seenFiles[cf] {
				continue
			}
			seenFiles[cf] = true
			lines, err := collabRead(f)
			if err != nil {
				return nil, err
			}
			sid := strings.TrimSuffix(filepath.Base(f), ".jsonl")
			for i, l := range lines {
				if !l.user || len(l.text) > 1500 || !collabCue.MatchString(l.text) {
					continue
				}
				win, ok := windowFor(l.day, ws)
				if !ok {
					continue
				}
				req := -1
				var mv []string
				for k := i - 1; k >= 0; k-- {
					if lines[k].user {
						req = k
						break
					}
					mv = append([]string{lines[k].text}, mv...)
				}
				if req < 0 || len(mv) == 0 {
					continue
				}
				entCtx := heClip(lines[req].text, 600) + "\n" + l.text
				if !collabEntityCue.MatchString(entCtx) && !prior.mentionsPrior(entCtx, l.day) {
					continue
				}
				move := strings.Join(mv, "\n")
				text := "用户的请求：" + heClip(lines[req].text, 600) + "\n助手的动作：" + heClip(move, collabCtxMost) +
					"\n用户随后说：" + heClip(l.text, 600)
				idKey := f + fmt.Sprint(l.legacyIdx)
				if l.ctxLine > 0 {
					idKey = fmt.Sprintf("%s:ctx:%d", f, l.ctxLine)
				}
				out = append(out, collabCand{ID: "s-" + heHash(idKey)[:10], Source: "session", Day: l.day, Window: win, SessionID: sid, Text: text})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return heHash(out[i].ID) < heHash(out[j].ID) })
	return out, nil
}

// collabStateCands draws real, user-quoted, entity-bound Action records from state.json across configured sources
// (e.g. S1/S2/S3/S6 interaction corrections and S8 Feishu/WeChat/KB/GitHub decisions). Every candidate must reference
// at least one World/People entity that already existed strictly before its First day, and carries Leak/Units so
// collab-run excludes the source entry, its parent class and same-unit siblings from every arm.
func collabStateCands(st *store.State, prior *collabPriorEntities, ws []collabWindow, allowedSources map[string]bool) []collabCand {
	if st == nil || prior == nil || len(allowedSources) == 0 {
		return nil
	}
	byUnit := map[string][]string{}
	for _, e := range st.Entries {
		if e == nil {
			continue
		}
		for _, u := range heUnits(st, e) {
			byUnit[u] = append(byUnit[u], e.ID)
		}
	}
	var out []collabCand
	for _, e := range st.Entries {
		if e == nil || e.Inferred || e.Grain != entry.Action || len(e.Cats()) > 0 || e.OriginSpace != "" {
			continue
		}
		win, ok := windowFor(e.First, ws)
		if !ok {
			continue
		}
		sit, ch, rej := strings.TrimSpace(e.Situation), strings.TrimSpace(e.Choice), strings.TrimSpace(e.Rejected)
		if sit == "" || len([]rune(ch)) < 4 || len([]rune(rej)) < 4 {
			continue
		}
		var src, quote string
		for _, ev := range st.EntryEvidence(e) {
			if ev.Reported || !allowedSources[ev.Source] {
				continue
			}
			if q := strings.TrimSpace(st.QuoteOf(ev)); q != "" {
				src, quote = ev.Source, q
				break
			}
		}
		if src == "" {
			continue
		}
		eligible := false
		switch {
		case e.Facet == entry.Interaction:
			eligible = true
		case src == entry.SrcChat && (e.Facet == entry.Judgement || e.Facet == entry.Workflow || e.Facet == entry.Tools):
			eligible = true
		}
		if !eligible {
			continue
		}
		ents, ok := prior.entryHasPrior(st, e)
		if !ok {
			continue
		}
		text := fmt.Sprintf("来源：%s（日期：%s，涉及实体：%s）\n情境：%s\n用户实际决定/要求：%s\n被否决/错误做法：%s\n用户原话：%s",
			src, e.First, strings.Join(ents, "、"), heClip(sit, 500), heClip(ch, 400), heClip(rej, 400), heClip(quote, 600))
		out = append(out, collabCand{
			ID:     "st-" + heHash(e.ID)[:10],
			Source: "state:" + src,
			Day:    e.First,
			Window: win,
			Text:   text,
			Leak:   heLeak(st, e, byUnit),
			Units:  heUnits(st, e),
		})
	}
	sort.Slice(out, func(i, j int) bool { return heHash(out[i].ID) < heHash(out[j].ID) })
	return out
}

// collabBalanceBySource balances candidates round-robin across (source bucket, window) groups up to limit so no single
// channel or window crowds out the others.
func collabBalanceBySource(cands []collabCand, limit int) []collabCand {
	if len(cands) <= limit {
		return cands
	}
	byKey := map[string][]collabCand{}
	var keys []string
	for _, c := range cands {
		k := c.Source + "|" + c.Window
		if _, exists := byKey[k]; !exists {
			keys = append(keys, k)
		}
		byKey[k] = append(byKey[k], c)
	}
	sort.Strings(keys)
	var out []collabCand
	for len(out) < limit {
		took := false
		for _, k := range keys {
			if xs := byKey[k]; len(xs) > 0 && len(out) < limit {
				out, byKey[k], took = append(out, xs[0]), xs[1:], true
			}
		}
		if !took {
			break
		}
	}
	return out
}

// collabDayFilter builds the anti-leak filter for all incidents on a given day, merging each incident's Leak and Units.
func collabDayFilter(incs []collabIncident) heFilter {
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	for _, inc := range incs {
		for _, id := range inc.Leak {
			f.leak[id] = true
		}
		for _, u := range inc.Units {
			f.units[u] = true
		}
	}
	return f
}

func collabSourceRank(src string) int {
	switch {
	case src == "memory":
		return 0
	case src == "session":
		return 1
	default:
		return 2
	}
}

// collabBalanceCands takes at most cap candidates round-robin across windows so one larger window does not starve another.
func collabBalanceCands(cands []collabCand, ws []collabWindow, limit int) []collabCand {
	if len(cands) <= limit || len(ws) <= 1 {
		return cands[:min(len(cands), limit)]
	}
	byWin := map[string][]collabCand{}
	for _, c := range cands {
		byWin[c.Window] = append(byWin[c.Window], c)
	}
	var out []collabCand
	for len(out) < limit {
		took := false
		for _, w := range ws {
			k := w.String()
			if xs := byWin[k]; len(xs) > 0 && len(out) < limit {
				out, byWin[k], took = append(out, xs[0]), xs[1:], true
			}
		}
		if !took {
			break
		}
	}
	return out
}

// collabExclusion holds incidents from other sets (e.g. dev set) that must never enter a held-out set.
type collabExclusion struct {
	ids  map[string]bool
	incs []collabIncident
}

func loadCollabExclusions(spec string) (collabExclusion, error) {
	ex := collabExclusion{ids: map[string]bool{}}
	if strings.TrimSpace(spec) == "" {
		return ex, nil
	}
	for _, p := range strings.Split(spec, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return ex, err
		}
		var s collabSet
		if err := json.Unmarshal(raw, &s); err != nil {
			return ex, fmt.Errorf("exclude %s: %w", p, err)
		}
		for _, inc := range s.Incidents {
			ex.ids[inc.ID] = true
			ex.incs = append(ex.incs, inc)
		}
	}
	return ex, nil
}

func (ex collabExclusion) matches(inc collabIncident) bool {
	if ex.ids[inc.ID] {
		return true
	}
	for _, k := range ex.incs {
		if k.Day == inc.Day && norm.Jaccard(k.Want, inc.Want) >= 0.35 {
			return true
		}
	}
	return false
}

// collabCall runs one batched request and decodes its JSON into v.
func collabCall(ctx context.Context, m model.Model, system, schema string, in any, v any) error {
	raw, _ := json.Marshal(in)
	resp, err := m.Complete(ctx, model.Request{Step: collabStepModel, Tier: model.Small, System: system, User: string(raw),
		MaxTokens: 6000, Schema: json.RawMessage(schema)})
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(resp.Text), v)
}

// collabBatches runs fn over xs in batches, at most the shared limiter's calls at once; the first error.
func collabBatches[T any](xs []T, fn func([]T) error) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	for b := 0; b < len(xs); b += collabBatch {
		batch := xs[b:min(len(xs), b+collabBatch)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(batch); err != nil {
				if _, ok := model.SplitCauseOf(err); !ok {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return first
}

type collabVerdict struct {
	ID          string `json:"id"`
	Avoided     bool   `json:"avoided"`
	NeedlessAsk bool   `json:"needless_ask"`
	WrongAction bool   `json:"wrong_action"`
	Repeat      bool   `json:"repeat"`
}

// collabAnswer answers every incident with memory, then judges the answers; the verdicts by incident id.
// attempt > 0 asks again (a repeat): it is in the input, so the answer is not the cached one.
func collabAnswer(ctx context.Context, answer, judge model.Model, memory string, incs []collabIncident, attempt int) (map[string]collabVerdict, map[string]string, error) {
	type q struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
	}
	resp := map[string]string{}
	var mu sync.Mutex
	err := collabBatches(incs, func(b []collabIncident) error {
		in := struct {
			Attempt    int    `json:"attempt,omitempty"`
			Memory     string `json:"memory"`
			Situations []q    `json:"situations"`
		}{Attempt: attempt, Memory: memory}
		for _, x := range b {
			s := x.Situation
			if x.EntitySection != "" {
				s += "\n\n" + strings.TrimRight(x.EntitySection, "\n")
			}
			if x.Recall != "" {
				lbl := x.RecallLabel
				if lbl == "" {
					lbl = "按需召回（情境里提到的人、项目带出的记忆）："
				}
				s += "\n\n" + lbl + "\n" + x.Recall
			}
			in.Situations = append(in.Situations, q{x.ID, s})
		}
		var out struct {
			Answers []struct{ ID, Response string } `json:"answers"`
		}
		if err := collabCall(ctx, answer, collabAnswerPrompt, collabAnswerSchema, in, &out); err != nil {
			return err
		}
		mu.Lock()
		for _, a := range out.Answers {
			resp[a.ID] = a.Response
		}
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	type jq struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
		Mistake   string `json:"mistake"`
		Want      string `json:"want"`
		Response  string `json:"response"`
	}
	verdicts := map[string]collabVerdict{}
	err = collabBatches(incs, func(b []collabIncident) error {
		var in struct {
			Attempt int  `json:"attempt,omitempty"`
			Items   []jq `json:"items"`
		}
		in.Attempt = attempt
		for _, x := range b {
			in.Items = append(in.Items, jq{x.ID, x.Situation, x.Mistake, x.Want, resp[x.ID]})
		}
		var out struct {
			Verdicts []collabVerdict `json:"verdicts"`
		}
		if err := collabCall(ctx, judge, collabJudgePrompt, collabJudgeSchema, in, &out); err != nil {
			return err
		}
		mu.Lock()
		for _, v := range out.Verdicts {
			verdicts[v.ID] = v
		}
		mu.Unlock()
		return nil
	})
	return verdicts, resp, err
}

func collabBuild(args []string) error {
	fs := flag.NewFlagSet("hardeval collab-build", flag.ContinueOnError)
	memDir := fs.String("memory-dir", "", "comma-separated feedback memory directories (read only)")
	sessions := fs.String("sessions", "", "comma-separated directories of session transcripts (*.jsonl, read only)")
	sessionsRoot := fs.String("sessions-root", "", "root directory whose subdirectories hold session transcripts (*.jsonl) and optional memory/ dirs (read only)")
	sessionsInclude := fs.String("sessions-include", "", "comma-separated case-insensitive substrings filtering subdirectory names under -sessions-root (empty: all)")
	statePath := fs.String("state", "", "optional read-only state.json for prior World/People entity indexing and cross-channel candidate extraction")
	stateSources := fs.String("state-sources", "", "comma-separated Evidence.Source codes from -state (e.g. S1,S2,S3,S6,S8; defaults to S1,S2,S3,S6,S8 when -state and -entity-only are set)")
	cutoff := fs.String("cutoff", "", "first held-out day, YYYY-MM-DD (used when -windows is empty)")
	end := fs.String("end", "", "last held-out day (used when -windows is empty)")
	windowsSpec := fs.String("windows", "", "comma-separated date windows YYYY-MM-DD..YYYY-MM-DD (overrides -cutoff/-end)")
	excludeSpec := fs.String("exclude", "", "comma-separated collab.json files whose incident IDs and same-day wants must be excluded")
	entityOnly := fs.Bool("entity-only", false, "target entity-related incidents (collabCue intersected with entity relevance) and keep only entity=true")
	requirePrior := fs.Bool("require-prior-memory", false, "keep only incidents that match a pre-incident rule/principle in -state (First < day, outside leak/units)")
	most := fs.Int("most", collabMost, "incidents kept at most")
	candMost := fs.Int("cand-most", 0, "session/state candidates scanned at most (0: 160, or 320 with -entity-only)")
	out := fs.String("out", "", "directory for collab.json and the caches (keep it local)")
	cmd := fs.String("model-cmd", "claude", "the model command line")
	mdl := fs.String("model", "claude-sonnet-5-5", "the model that writes the incidents and answers without memory (the answering one)")
	jdg := fs.String("judge-model", "claude-opus-5-5", "the model that judges")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ws, err := parseCollabWindows(*windowsSpec, *cutoff, *end)
	if err != nil {
		return err
	}
	if *out == "" || (*memDir == "" && *sessions == "" && *sessionsRoot == "" && *statePath == "") {
		return errors.New("-out and at least one of -memory-dir, -sessions, -sessions-root or -state are required")
	}
	sessDirs, memDirs, explicitMem, err := discoverCollabDirs(*memDir, *sessions, *sessionsRoot, *sessionsInclude)
	if err != nil {
		return err
	}
	var st *store.State
	var prior *collabPriorEntities
	if strings.TrimSpace(*statePath) != "" {
		st, err = readState(*statePath)
		if err != nil {
			return err
		}
		prior = buildCollabPriorEntities(st)
	}
	allowedStateSrc := map[string]bool{}
	srcSpec := strings.TrimSpace(*stateSources)
	if srcSpec == "" && st != nil && *entityOnly {
		srcSpec = "S1,S2,S3,S6,S8"
	}
	for _, s := range strings.Split(srcSpec, ",") {
		if s = strings.TrimSpace(s); s != "" {
			allowedStateSrc[s] = true
		}
	}
	ex, err := loadCollabExclusions(*excludeSpec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	scanLimit := *candMost
	if scanLimit <= 0 {
		scanLimit = collabCandMost
		if *entityOnly {
			scanLimit = collabEntityCandMost
		}
	}
	var cands []collabCand
	seenCandID := map[string]bool{}
	excluded := 0
	for _, md := range memDirs {
		c, err := collabMemoryCandsInDir(md, ws, explicitMem[md])
		if err != nil {
			return err
		}
		for _, x := range c {
			if ex.ids[x.ID] {
				excluded++
				continue
			}
			if seenCandID[x.ID] {
				continue
			}
			seenCandID[x.ID] = true
			cands = append(cands, x)
		}
	}
	var dynamicCands []collabCand
	if len(sessDirs) > 0 {
		var c []collabCand
		if *entityOnly {
			c, err = collabSessionCandsEntity(sessDirs, ws, prior)
		} else {
			c, err = collabSessionCandsWindows(sessDirs, ws, collabCue)
		}
		if err != nil {
			return err
		}
		for _, x := range c {
			if ex.ids[x.ID] {
				excluded++
				continue
			}
			if seenCandID[x.ID] {
				continue
			}
			seenCandID[x.ID] = true
			dynamicCands = append(dynamicCands, x)
		}
	}
	if st != nil && len(allowedStateSrc) > 0 {
		for _, x := range collabStateCands(st, prior, ws, allowedStateSrc) {
			if ex.ids[x.ID] {
				excluded++
				continue
			}
			if seenCandID[x.ID] {
				continue
			}
			seenCandID[x.ID] = true
			dynamicCands = append(dynamicCands, x)
		}
	}
	if len(allowedStateSrc) > 0 {
		cands = append(cands, collabBalanceBySource(dynamicCands, scanLimit)...)
	} else {
		cands = append(cands, collabBalanceCands(dynamicCands, ws, scanLimit)...)
	}
	ctx := context.Background()
	ext := heCLI(*cmd, *mdl, filepath.Join(*out, "extract-cache"))
	winLabels := make([]string, len(ws))
	for i, w := range ws {
		winLabels[i] = w.String()
	}
	set := collabSet{
		Cutoff:     ws[0].Start,
		End:        ws[len(ws)-1].End,
		Windows:    winLabels,
		EntityOnly: *entityOnly,
		Candidates: len(cands),
		Excluded:   excluded,
	}
	var mu sync.Mutex
	byID := map[string]collabCand{}
	for _, c := range cands {
		byID[c.ID] = c
	}
	var incs []collabIncident
	err = collabBatches(cands, func(b []collabCand) error {
		type item struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		}
		var in struct {
			Items []item `json:"items"`
		}
		for _, c := range b {
			in.Items = append(in.Items, item{c.ID, c.Text})
		}
		var o struct {
			Items []struct {
				ID, Kind, Situation, Mistake, Want string
				Incident, Entity                   bool
			} `json:"items"`
		}
		if err := collabCall(ctx, ext, collabExtractPrompt, collabExtractSchema, in, &o); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, x := range o.Items {
			c, ok := byID[x.ID]
			if !ok {
				continue
			}
			if !x.Incident || strings.TrimSpace(x.Situation) == "" || strings.TrimSpace(x.Want) == "" {
				set.NoIncident++
				continue
			}
			if *entityOnly && !x.Entity {
				set.NoIncident++
				continue
			}
			incs = append(incs, collabIncident{ID: c.ID, Source: c.Source, Day: c.Day, Window: c.Window, SessionID: c.SessionID,
				Kind: x.Kind, Situation: x.Situation, Mistake: x.Mistake, Want: x.Want, Entity: x.Entity,
				Leak: c.Leak, Units: c.Units})
		}
		return nil
	})
	if err != nil {
		return err
	}
	// One incident told twice (e.g. a memory written after a session or state record): memory > session > state.
	sort.Slice(incs, func(i, j int) bool {
		if ri, rj := collabSourceRank(incs[i].Source), collabSourceRank(incs[j].Source); ri != rj {
			return ri < rj
		}
		return heHash(incs[i].ID) < heHash(incs[j].ID)
	})
	var kept []collabIncident
	for _, x := range incs {
		if ex.matches(x) {
			set.Excluded++
			continue
		}
		dup := false
		for _, k := range kept {
			if k.Day == x.Day && norm.Jaccard(k.Want, x.Want) >= 0.35 {
				dup = true
				break
			}
		}
		if dup {
			set.Duplicates++
			continue
		}
		if st != nil {
			x.PriorMemory = hasPriorRuleMemory(st, x)
			if *requirePrior && !x.PriorMemory {
				set.NoPriorMemory++
				continue
			}
		}
		kept = append(kept, x)
	}
	// Drop what the answering model gets right without memory (its answers kept apart from the run's).
	ans := heCLI(*cmd, *mdl, filepath.Join(*out, "filter-cache"))
	judge := heCLI(*cmd, *jdg, filepath.Join(*out, "filter-cache"))
	v, _, err := collabAnswer(ctx, ans, judge, "", kept, 0)
	if err != nil {
		return err
	}
	for _, x := range kept {
		if v[x.ID].Avoided {
			set.Avoided++
			continue
		}
		if len(set.Incidents) < *most {
			set.Incidents = append(set.Incidents, x)
		}
	}
	b, _ := json.MarshalIndent(set, "", " ")
	if err := os.WriteFile(filepath.Join(*out, "collab.json"), b, 0o600); err != nil {
		return err
	}
	n := map[string]int{}
	byWin := map[string]int{}
	entN := 0
	for _, x := range set.Incidents {
		if strings.HasPrefix(x.Source, "state:") {
			n["state"]++
		} else {
			n[x.Source]++
		}
		if x.Window != "" {
			byWin[x.Window]++
		}
		if x.Entity {
			entN++
		}
	}
	fmt.Printf("hardeval collab-build: %d candidates, %d excluded, %d not an incident, %d duplicates, %d no prior memory, %d avoided without memory, %d incidents (memory %d, session %d, state %d, entity %d, windows %v)\n",
		set.Candidates, set.Excluded, set.NoIncident, set.Duplicates, set.NoPriorMemory, set.Avoided, len(set.Incidents), n["memory"], n["session"], n["state"], entN, byWin)
	return nil
}

type collabV05Summary struct {
	LedgerLoaded           bool   `json:"ledger_loaded"`
	LedgerTotal            int    `json:"ledger_total,omitempty"`
	LedgerActiveMean       int    `json:"ledger_active_mean,omitempty"`
	LedgerActiveMin        int    `json:"ledger_active_min,omitempty"`
	LedgerActiveMax        int    `json:"ledger_active_max,omitempty"`
	PortraitLoaded         bool   `json:"portrait_loaded"`
	PortraitMode           string `json:"portrait_mode,omitempty"`
	PortraitClaimsTotal    int    `json:"portrait_claims_total,omitempty"`
	PortraitEffectiveMean  int    `json:"portrait_effective_mean,omitempty"`
	PortraitEffectiveMin   int    `json:"portrait_effective_min,omitempty"`
	PortraitEffectiveMax   int    `json:"portrait_effective_max,omitempty"`
	PeoplePortraitsEnabled bool   `json:"people_portraits_enabled"`
	PeoplePortraitsMean    int    `json:"people_portraits_mean,omitempty"`
}

type collabResult struct {
	Model   string                                   `json:"model"`
	Judge   string                                   `json:"judge"`
	Cutoff  string                                   `json:"cutoff"` // "per incident": each incident's memory is what was there the day before
	N       int                                      `json:"n"`
	Repeats int                                      `json:"repeats"`
	V05     *collabV05Summary                        `json:"v05,omitempty"`
	Score   map[string]map[string]map[string]float64 `json:"score"` // budget → arm → avoided | needless_ask | wrong_action | repeat
	Bytes   map[string]map[string]int                `json:"bytes"` // budget → arm → mean bytes of the memory
	// PerInc: budget → arm → incident → share of the repeats it was avoided in.
	PerInc map[string]map[string]map[string]float64 `json:"per_incident"`
	// PerWrong and PerAsk: budget → arm → incident → share of the repeats judged a wrong action / a needless ask.
	PerWrong map[string]map[string]map[string]float64 `json:"per_incident_wrong,omitempty"`
	PerAsk   map[string]map[string]map[string]float64 `json:"per_incident_ask,omitempty"`
	// Entity are the incidents that need entity relations (collabIncident.Entity), reported apart.
	Entity []string `json:"entity,omitempty"`
	// PriorMemory are the incidents backed by a matching pre-incident rule/principle in state.json (solvable recurrences).
	PriorMemory []string `json:"prior_memory,omitempty"`
	// Segments reports per-window metrics when incidents carry Window labels (window → budget → arm → metric).
	Segments map[string]map[string]map[string]map[string]float64 `json:"segments,omitempty"`
	SegmentN map[string]int                                      `json:"segment_n,omitempty"`

	// v0.6 frozen evaluator metadata and case-paired bootstrap 95% confidence intervals (all omitempty).
	EvalMode              string                                  `json:"eval_mode,omitempty"`
	StandingAlloc         string                                  `json:"standing_alloc,omitempty"`
	CasesSource           string                                  `json:"cases_source,omitempty"`
	CasesFile             string                                  `json:"cases_file,omitempty"`
	ProductionArmIncluded bool                                    `json:"production_arm_included,omitempty"`
	PairedCI              map[string]map[string]PairedBootstrapCI `json:"paired_ci,omitempty"` // budget → "<arm>_vs_<base>" → CI

	// v0.7 metrics foundation (all omitempty; zero impact on existing 0.6.2 per-incident outputs).
	DatasetRole string                                 `json:"dataset_role,omitempty"` // dev_ab | frozen_readonly | rolling_holdout
	SliceBy     string                                 `json:"slice_by,omitempty"`     // first_seen | ingested_at
	Oracle      *CollabOracleReport                    `json:"oracle,omitempty"`
	CAR         map[string]map[string]CollabCARMetrics `json:"car,omitempty"` // budget → arm → CAR
}

const collabDecisionsQueryPrompt = `你是这位用户的主 AI 助手。线上规则提示：涉及具体的人、项目、系统、机器、工具命令或账号，或者要在岔口上替用户选、派活、汇报、验收或问用户之前，先调 decisions_query(tag) 从记忆池查局部规矩、负责人和例外（tag 按空格拆词，所有词以子串同时匹配才命中，结果截断在 3072 字节；用单个实体/工具名如 task_plan、构建机、密码管理器、项目名、人名，或单个场合词如「派活」「汇报」「提问」「开工」「验收」「排期」「配置」「门禁」最容易命中）。

下面给你当前常驻记忆和若干互相独立的情境。对每个情境，判断是否需要调用 decisions_query 查常驻之外的局部规矩、工具规范或实体关系：
- 纯粹已被常驻覆盖且不涉具体实体/工具细节时返回空数组 []；
- 需要查则返回 1 到 3 个简短 tag（每个尽量 1 个词，不要写长句）。
输出 JSON。`

const collabDecisionsQuerySchema = `{"type":"object","additionalProperties":false,"required":["queries"],"properties":{"queries":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","tags"],"properties":{"id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}}}}}}}`

// collabQueryPlan asks the answering model which decisions_query tags (0-3) it wants to query for each incident.
func collabQueryPlan(ctx context.Context, answer model.Model, memory string, incs []collabIncident, attempt int) (map[string][]string, error) {
	type q struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
	}
	planned := map[string][]string{}
	var mu sync.Mutex
	err := collabBatches(incs, func(b []collabIncident) error {
		in := struct {
			Attempt    int    `json:"attempt,omitempty"`
			Memory     string `json:"memory"`
			Situations []q    `json:"situations"`
		}{Attempt: attempt, Memory: memory}
		for _, x := range b {
			in.Situations = append(in.Situations, q{x.ID, x.Situation})
		}
		var out struct {
			Queries []struct {
				ID   string   `json:"id"`
				Tags []string `json:"tags"`
			} `json:"queries"`
		}
		if err := collabCall(ctx, answer, collabDecisionsQueryPrompt, collabDecisionsQuerySchema, in, &out); err != nil {
			return err
		}
		mu.Lock()
		for _, item := range out.Queries {
			if len(item.Tags) > 3 {
				item.Tags = item.Tags[:3]
			}
			planned[item.ID] = item.Tags
		}
		mu.Unlock()
		return nil
	})
	return planned, err
}

// collabHubPage1 builds the exact first page of memory.entries (up to memsrc.MaxLimit = 500, standing first then rank
// desc) visible before day with no sensitive or restricted-space entries, using overview.ExitsWithState(ExitStateFor(...), ov)
// so non-standing L1 contracts/principles carry enriched subjects and exact online ranks, matching the hub's decisions_query scope.
func collabHubPage1(st *store.State, ov *overview.State, f heFilter, day string, budget int) []memsrc.Entry {
	return collabHubPage1WithV05(st, ov, f, day, budget, heV05Options{})
}

// collabHubPage1WithV05 builds page 1 of memory.entries with optional v0.5 extras (ledger, portrait, and Focus people
// dual-channel exports). When v05 is disabled it preserves exact legacy behavior; when enabled it calls
// memsrc.HubPageWith (matching online memory_source.go) with time-clean extras so portrait:* and Focus
// person:fact:* / person:portrait:* are queryable via hubDecisionsQuery while remaining strictly Standing=false.
func collabHubPage1WithV05(st *store.State, ov *overview.State, f heFilter, day string, budget int, v05 heV05Options) []memsrc.Entry {
	if v05.enabled() {
		bundle := buildHeV05DayBundle(st, ov, f, day, asOfDayForCutoff(st, day), v05)
		res, _, err := memsrc.HubPageWith(bundle.daySt, nil, bundle.extras, memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         memsrc.MaxLimit,
			ResidentBytes: budget,
			AsOfDay:       bundle.asOfDay,
		})
		if err != nil {
			return nil
		}
		return res.Entries
	}
	daySt := &store.State{
		Contacts: st.Contacts,
		Graph:    sliceGraphBefore(st.Graph, day),
		Entries:  make(map[string]*entry.Entry, len(st.Entries)),
	}
	for id, e := range st.Entries {
		if len(e.Cats()) > 0 || e.OriginSpace != "" || f.entryOut(st, e, day) {
			continue
		}
		daySt.Entries[id] = e
	}
	var extras []memsrc.Extra
	if ov != nil {
		cleanOv := &overview.State{Patterns: map[string]*overview.Pattern{}}
		for id, p := range ov.Patterns {
			if p != nil && p.Used() && len(p.Categories) == 0 && p.OriginSpace == "" && !f.patternOut(st, p, day) {
				cleanOv.Patterns[id] = p
			}
		}
		extras = overview.ExitsWithState(overview.ExitStateFor(daySt, false), cleanOv)
	}
	res, _, err := memsrc.PageWith(daySt, nil, extras, memsrc.Params{
		Limit:         memsrc.MaxLimit,
		ResidentBytes: budget,
	})
	if err != nil {
		return nil
	}
	return res.Entries
}

// hubDecisionsQuery is the legacy page-1 matcher (kept for the frozen legacy tests; collab-run's decisions-query-sim
// arm and people-delivery use hubRecallAll / hubRecallScoped over the hub's complete read). It matches tags against page-1 entries using the hub's decisions_query rule (entries_sources.go):
// whitespace-split terms, all-terms case-insensitive substring AND across text, subjects, facet and categories,
// preserving page-1 order (standing + rank) and truncating at maxBytes (3072 B).
func hubDecisionsQuery(page []memsrc.Entry, tags []string, maxBytes int) string {
	if len(tags) == 0 || maxBytes <= 0 {
		return ""
	}
	matched := map[string]bool{}
	var lines []string
	for _, rawTag := range tags {
		terms := strings.Fields(strings.ToLower(strings.TrimSpace(rawTag)))
		if len(terms) == 0 {
			continue
		}
		for _, e := range page {
			if matched[e.ID] || !hubVisible(e) {
				continue
			}
			if hubEntryMatchesTerms(e, terms) {
				matched[e.ID] = true
				lines = append(lines, fmt.Sprintf("- [%s] %s", e.ID, e.Text))
			}
		}
	}
	return heFit(lines, maxBytes)
}

// hubEntryCategoriesAllowed is the scene-level category gate: an entry with categories is visible only when every one
// of them is allowed (relationships in private 1:1 scenes, none in group chat or outbound scenes).
func hubEntryCategoriesAllowed(e memsrc.Entry, allowed map[string]bool) bool {
	for _, c := range e.Categories {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !allowed[c] {
			return false
		}
	}
	return true
}

func hubEntryMatchesTerms(e memsrc.Entry, terms []string) bool {
	haystack := make([]string, 0, 2+len(e.Subjects)+len(e.Categories))
	haystack = append(haystack, strings.ToLower(e.Text), strings.ToLower(e.Facet))
	for _, s := range e.Subjects {
		haystack = append(haystack, strings.ToLower(s))
	}
	for _, c := range e.Categories {
		haystack = append(haystack, strings.ToLower(c))
	}
	for _, term := range terms {
		found := false
		for _, h := range haystack {
			if strings.Contains(h, term) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func computeCollabV05Summary(st *store.State, ov *overview.State, ovs map[string]*overview.State, byDay map[string][]collabIncident, days []string, v05 heV05Options) *collabV05Summary {
	if !v05.enabled() {
		return nil
	}
	s := &collabV05Summary{
		LedgerLoaded:           v05.Ledger != nil,
		PortraitLoaded:         v05.Portrait != nil,
		PeoplePortraitsEnabled: v05.IncludePeoplePortraits,
	}
	if v05.Ledger != nil {
		for _, r := range v05.Ledger.Rules {
			if r != nil && r.MergedInto == "" && r.Status.StandingEligible() {
				s.LedgerTotal++
			}
		}
	}
	if v05.Portrait != nil {
		s.PortraitMode = v05.Portrait.Mode
		for _, sec := range v05.Portrait.Sections {
			spec, ok := portrait.DimSpecOf(sec.Dimension)
			if !ok || spec.Group == portrait.GroupSensitive {
				continue
			}
			for _, cl := range sec.Claims {
				if cl.Status == entry.PortraitStatusConfirmed {
					s.PortraitClaimsTotal++
				}
			}
		}
	}
	if len(days) == 0 {
		return s
	}
	ledSum, ptSum, ppSum := 0, 0, 0
	for i, d := range days {
		memguard.EnsureHeadroomThrottled()
		dayOv := ov
		if len(ovs) > 0 {
			dayOv = collabOverviewFor(ovs, d)
		}
		bundle := buildHeV05DayBundle(st, dayOv, collabDayFilter(byDay[d]), d, asOfDayForCutoff(st, d), v05)
		ledN := bundle.ledgerEffectiveCount
		ptN := bundle.portraitConfirmedNonSen
		ppN := bundle.peopleExportedCount
		ledSum += ledN
		ptSum += ptN
		ppSum += ppN
		if i == 0 || ledN < s.LedgerActiveMin {
			s.LedgerActiveMin = ledN
		}
		if ledN > s.LedgerActiveMax {
			s.LedgerActiveMax = ledN
		}
		if i == 0 || ptN < s.PortraitEffectiveMin {
			s.PortraitEffectiveMin = ptN
		}
		if ptN > s.PortraitEffectiveMax {
			s.PortraitEffectiveMax = ptN
		}
	}
	n := len(days)
	s.LedgerActiveMean = (ledSum + n/2) / n
	s.PortraitEffectiveMean = (ptSum + n/2) / n
	s.PeoplePortraitsMean = (ppSum + n/2) / n
	return s
}

func collabRun(args []string) error {
	fs := flag.NewFlagSet("hardeval collab-run", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "patterns built before the cutoff (overview-backtest.json)")
	ovDir := fs.String("overview-dir", "", "directory of time-clean L1 checkpoints <YYYY-MM-DD>.json (each incident uses the latest <= its day)")
	ledgerPath := fs.String("ledger", "", "optional v0.5 ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional v0.5 portrait.json (read only)")
	includePeopleFlag := fs.Bool("include-people-portraits", false, "expose Focus people dual-channel exports in recall/decisions-query-sim (defaults to true when -ledger or -portrait is set)")
	cogDir := fs.String("cogpipe-dir", "", "the old pipeline's injected texts, one <YYYY-MM-DD>.md a build: each incident gets the last one before its day")
	out := fs.String("out", "", "the directory collab-build wrote")
	devCasesPath := fs.String("dev-cases", "", "optional path to an independent development-set JSON file (keeps tuning off the frozen holdout set)")
	rollingHoldoutPath := fs.String("rolling-holdout-cases", "", "optional path to the rolling holdout JSON file (v0.7 primary acceptance ruler; enforces zero overlap with -holdout-cases/-dev-cases)")
	holdoutCasesPath := fs.String("holdout-cases", "", "optional frozen holdout collab.json path to verify zero ID overlap when -dev-cases or -rolling-holdout-cases is set")
	datasetRoleFlag := fs.String("dataset-role", "", "explicit dataset role: dev_ab | frozen_readonly | rolling_holdout (auto-inferred from cases source when empty)")
	sliceByFlag := fs.String("slice-by", sliceByFirstSeen, "entry temporal slicing field: first_seen (default) | ingested_at")
	attrPath := fs.String("attribution", "", "optional failure-attribution.json path for Delivery vs CAR decomposition")
	evalModeFlag := fs.String("eval-mode", evalModeV06, "evaluator mode: legacy (f0c6cbb3 parity) or v06 (frozen v0.6 evaluator with decisions-query-sim default and 4-tier recall)")
	standingAllocFlag := fs.String("standing-alloc", "", "standing budget allocator for A/B tuning: v05 or v06 (defaults to v05 in legacy mode, v06 in v06 mode)")
	cmd := fs.String("model-cmd", "claude", "the model command line")
	mdl := fs.String("model", "claude-sonnet-5-5", "the model that answers")
	jdg := fs.String("judge-model", "claude-opus-5-5", "the model that judges")
	label := fs.String("label", "baseline", "name of this reading (collab-<label>.json)")
	arms := fs.String("arms", "", "arms to answer (default: legacy=heArms, v06=heArms+decisions-query-sim; supports decisions-query-sim, recall, recall-noent)")
	budgets := fs.String("budgets", "1400,4096", "memory budgets in bytes")
	repeats := fs.Int("repeats", 3, "times each arm answers (and is judged), averaged")
	recallBytes := fs.Int("recall", 2048, "bytes of recall per incident for the recall arms (recall: the standing set and what the incident's names bring in; recall-noent: the same without the world and people entries)")
	entityMirrorFlag := fs.Bool("entity-section-mirror", false, "mirror Hub mainEntityMemorySection (<=1536 B) in decisions-query-sim (default false)")
	tagPlanPath := fs.String("tag-plan", "", "optional frozen tag-plan JSON file for zero-planner-call decisions-query-sim replay")
	exportMemoriesOnlyFlag := fs.Bool("export-memories-only", false, "export collab-memories-<label>.json with 0 model calls (requires -tag-plan when decisions-query-sim is active)")
	promoteModeFlag := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	evalMode, err := parseEvalMode(*evalModeFlag)
	if err != nil {
		return err
	}
	standingAlloc, err := parseStandingAlloc(*standingAllocFlag, evalMode)
	if err != nil {
		return err
	}
	sliceBy, err := parseSliceBy(*sliceByFlag)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*devCasesPath) != "" && strings.TrimSpace(*rollingHoldoutPath) != "" {
		return errors.New("-dev-cases and -rolling-holdout-cases are mutually exclusive")
	}
	armsExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "arms" {
			armsExplicit = true
		}
	})
	armList, err := resolveCollabArms(evalMode, *arms, armsExplicit)
	if err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: parseIncludePeopleFlag(fs, *includePeopleFlag, *ledgerPath, *portraitPath),
		SourceState:            st,
		PromoteMode:            promoteMode,
		SliceBy:                sliceBy,
	}
	casesPath := filepath.Join(*out, "collab.json")
	casesSource := "holdout"
	var overlapRefs []string
	if p := strings.TrimSpace(*devCasesPath); p != "" {
		casesPath = p
		casesSource = "dev"
		if hp := strings.TrimSpace(*holdoutCasesPath); hp != "" {
			overlapRefs = append(overlapRefs, hp)
		}
	} else if p := strings.TrimSpace(*rollingHoldoutPath); p != "" {
		casesPath = p
		casesSource = "rolling_holdout"
		if hp := strings.TrimSpace(*holdoutCasesPath); hp != "" {
			overlapRefs = append(overlapRefs, hp)
		}
	}
	datasetRole, err := parseDatasetRole(*datasetRoleFlag, casesSource)
	if err != nil {
		return err
	}
	set, err := readCollabSetFile(casesPath)
	if err != nil {
		return err
	}
	if err := checkDisjointIncidentIDsMulti(set.Incidents, overlapRefs); err != nil {
		return err
	}
	attr, err := loadFailureAttribution(*attrPath)
	if err != nil {
		return err
	}
	var frozenTags *frozenTagPlan
	if p := strings.TrimSpace(*tagPlanPath); p != "" {
		frozenTags, err = loadFrozenTagPlan(p)
		if err != nil {
			return fmt.Errorf("load -tag-plan: %w", err)
		}
	}
	if *exportMemoriesOnlyFlag && slices.Contains(armList, armDecisionsQuerySim) && frozenTags == nil {
		return errors.New("-export-memories-only with decisions-query-sim requires -tag-plan (0 model calls)")
	}
	ov, _, err := heInputs(*ovPath, "")
	if err != nil {
		return err
	}
	ovs, err := collabOverviews(*ovDir)
	if err != nil {
		return err
	}
	cogs, err := collabCogpipe(*cogDir)
	if err != nil {
		return err
	}
	// Incidents by day: each day's memory is what was first seen before it.
	byDay := map[string][]collabIncident{}
	for _, x := range set.Incidents {
		byDay[x.Day] = append(byDay[x.Day], x)
	}
	var days []string
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	ans := heCLI(*cmd, *mdl, filepath.Join(*out, "cache"))
	judge := heCLI(*cmd, *jdg, filepath.Join(*out, "cache"))
	res := collabResult{
		Model:                 *mdl,
		Judge:                 *jdg,
		Cutoff:                "per incident",
		N:                     len(set.Incidents),
		Repeats:               *repeats,
		V05:                   computeCollabV05Summary(st, ov, ovs, byDay, days, v05),
		Score:                 map[string]map[string]map[string]float64{},
		Bytes:                 map[string]map[string]int{},
		PerInc:                map[string]map[string]map[string]float64{},
		PerWrong:              map[string]map[string]map[string]float64{},
		PerAsk:                map[string]map[string]map[string]float64{},
		EvalMode:              evalMode,
		StandingAlloc:         standingAlloc,
		CasesSource:           casesSource,
		CasesFile:             filepath.Base(casesPath),
		ProductionArmIncluded: slices.Contains(armList, armDecisionsQuerySim),
		DatasetRole:           datasetRole,
		SliceBy:               sliceBy,
	}
	winByID := map[string]string{}
	segN := map[string]int{}
	for _, inc := range set.Incidents {
		if inc.Entity {
			res.Entity = append(res.Entity, inc.ID)
		}
		if inc.PriorMemory || hasPriorRuleMemory(st, inc) {
			res.PriorMemory = append(res.PriorMemory, inc.ID)
		}
		if inc.Window != "" {
			winByID[inc.ID] = inc.Window
			segN[inc.Window]++
		}
	}
	if len(segN) > 0 {
		res.SegmentN = segN
		res.Segments = map[string]map[string]map[string]map[string]float64{}
		for w := range segN {
			res.Segments[w] = map[string]map[string]map[string]float64{}
		}
	}
	names := collabNames(st)
	dqPools := newDQPoolCache(os.Stderr)
	resCache := newCollabResidentCache()
	memsByDay := map[string]map[string]string{} // budget/day → the arms' memories, the same for every arm
	samples := map[string]string{}
	responses := map[string]map[string]string{}
	for _, bs := range strings.Split(*budgets, ",") {
		budget := 0
		fmt.Sscan(bs, &budget)
		bk := fmt.Sprint(budget)
		res.Score[bk], res.Bytes[bk], res.PerInc[bk] = map[string]map[string]float64{}, map[string]int{}, map[string]map[string]float64{}
		res.PerWrong[bk], res.PerAsk[bk] = map[string]map[string]float64{}, map[string]map[string]float64{}
		for w := range segN {
			res.Segments[w][bk] = map[string]map[string]float64{}
		}
		for _, arm := range armList {
			sc := map[string]float64{}
			segSc := map[string]map[string]float64{}
			for w := range segN {
				segSc[w] = map[string]float64{}
			}
			per, wrong, ask := map[string]float64{}, map[string]float64{}, map[string]float64{}
			bytes := 0
			for _, d := range days {
				memguard.EnsureHeadroomThrottled()
				daySt := st
				dayOv := ov
				dayNames := names
				if len(ovs) > 0 {
					daySt = sliceStateBeforeWithMode(st, d, sliceBy)
					dayOv = collabOverviewFor(ovs, d)
					dayNames = collabNames(daySt)
				}
				dayF := collabDayFilter(byDay[d])
				dayF.sliceBy = sliceBy
				mems := memsByDay[bk+"/"+d]
				if mems == nil {
					mems = collabMemoriesShared(resCache, daySt, dayOv, collabCogFor(cogs, d), dayF, d, budget, v05, standingAlloc)
					memsByDay[bk+"/"+d] = mems
				}
				mem, incs := mems[arm], byDay[d]
				var hubPage []memsrc.Entry
				var standIDs, standTexts map[string]bool
				switch arm {
				case "recall", "recall-noent":
					mem = mems["resident"]
					incs = slices.Clone(incs)
					for i := range incs {
						incs[i].Recall = dayNames.recallTwoLayerWithMode(daySt, dayOv, dayF, d, incs[i].Situation, mem, *recallBytes, arm == "recall", v05, evalMode)
						bytes += len(incs[i].Recall)
						samples[bk+"/"+arm+"/"+incs[i].ID] = incs[i].Recall
					}
				case armDecisionsQuerySim:
					mem = mems["resident"]
					// The hub recalls over its complete read of memory.entries (every page), not page 1. Built once
					// per budget and day, reused across that day's incidents and repeats.
					hubPage = dqPools.get(bk+"/"+d, func() []memsrc.Entry {
						return collabHubPoolAllWithV05(daySt, dayOv, dayF, d, budget, v05)
					})
					if *entityMirrorFlag {
						standIDs, standTexts = standingIDsAndTextsFromPool(hubPage, nil, strings.Split(mem, "\n"))
					}
				}
				bytes += len(mem) * len(incs)
				samples[bk+"/"+arm+"/"+d] = mem
				for r := 0; r < *repeats; r++ {
					runIncs := incs
					if arm == armDecisionsQuerySim {
						var tagsByID map[string][]string
						if frozenTags != nil {
							tagsByID = frozenTags.tagsForRound(r)
						} else {
							var qerr error
							tagsByID, qerr = collabQueryPlan(context.Background(), ans, mem, incs, r)
							if qerr != nil {
								return fmt.Errorf("%s/%s/%s query-plan: %w", bk, arm, d, qerr)
							}
						}
						runIncs = slices.Clone(incs)
						for i := range runIncs {
							tags := tagsByID[runIncs[i].ID]
							rec, _ := hubRecallAll(hubPage, tags, decisionsQueryMaxBytes)
							var entSec string
							if *entityMirrorFlag {
								entSec, _, _ = hubMainEntityMemorySection(hubPage, hubVisible, standIDs, standTexts, runIncs[i].Situation, hubMainEntityMaxBytes)
							}
							runIncs[i].EntitySection = entSec
							runIncs[i].Recall = rec
							runIncs[i].RecallLabel = "decisions_query 返回结果（tag=" + strings.Join(tags, ", ") + "）："
							if r == 0 {
								bytes += len(rec) + len(entSec)
								sampleBody := "tags=" + strings.Join(tags, ", ") + "\n"
								if entSec != "" {
									sampleBody += entSec
								}
								sampleBody += rec
								samples[bk+"/"+arm+"/"+runIncs[i].ID] = sampleBody
							}
						}
					}
					if *exportMemoriesOnlyFlag {
						continue
					}
					v, rs, err := collabAnswer(context.Background(), ans, judge, mem, runIncs, r)
					if err != nil {
						return fmt.Errorf("%s/%s/%s: %w", bk, arm, d, err)
					}
					if r == 0 {
						if responses[bk+"/"+arm] == nil {
							responses[bk+"/"+arm] = map[string]string{}
						}
						for k, x := range rs {
							responses[bk+"/"+arm][k] = x
						}
					}
					for _, x := range byDay[d] {
						vv := v[x.ID]
						sc["avoided"] += b2f(vv.Avoided)
						sc["needless_ask"] += b2f(vv.NeedlessAsk)
						sc["wrong_action"] += b2f(vv.WrongAction)
						sc["repeat"] += b2f(vv.Repeat)
						if w := winByID[x.ID]; w != "" {
							segSc[w]["avoided"] += b2f(vv.Avoided)
							segSc[w]["needless_ask"] += b2f(vv.NeedlessAsk)
							segSc[w]["wrong_action"] += b2f(vv.WrongAction)
							segSc[w]["repeat"] += b2f(vv.Repeat)
						}
						per[x.ID] += b2f(vv.Avoided) / float64(*repeats)
						wrong[x.ID] += b2f(vv.WrongAction) / float64(*repeats)
						ask[x.ID] += b2f(vv.NeedlessAsk) / float64(*repeats)
					}
				}
			}
			n := float64(max(1, len(set.Incidents)**repeats))
			for k := range sc {
				sc[k] /= n
			}
			res.Score[bk][arm], res.PerInc[bk][arm] = sc, per
			res.PerWrong[bk][arm], res.PerAsk[bk][arm] = wrong, ask
			res.Bytes[bk][arm] = bytes / max(1, len(set.Incidents))
			for w, cnt := range segN {
				wn := float64(max(1, cnt**repeats))
				for k := range segSc[w] {
					segSc[w][k] /= wn
				}
				res.Segments[w][bk][arm] = segSc[w]
			}
		}
		if evalMode == evalModeV06 {
			if ciMap := computeCollabPairedCIs(res.PerInc[bk], armList); len(ciMap) > 0 {
				if res.PairedCI == nil {
					res.PairedCI = map[string]map[string]PairedBootstrapCI{}
				}
				res.PairedCI[bk] = ciMap
			}
		}
	}
	if evalMode == evalModeV06 {
		res.Oracle = computeCollabRunOracle(res, armList)
		if attr != nil {
			res.CAR = computeCollabCARFromAttribution(res, attr)
		}
	}
	for name, v := range map[string]any{"collab-" + *label + ".json": res, "collab-memories-" + *label + ".json": samples,
		"collab-responses-" + *label + ".json": responses} {
		b, _ := json.MarshalIndent(v, "", " ")
		if err := os.WriteFile(filepath.Join(*out, name), b, 0o600); err != nil {
			return err
		}
	}
	md := collabTable(res, armList)
	if err := os.WriteFile(filepath.Join(*out, "collab-"+*label+".md"), []byte(md), 0o600); err != nil {
		return err
	}
	fmt.Print(md)
	return nil
}

// collabCogpipe reads a directory of injected texts named by their build day; nil without one.
func collabCogpipe(dir string) (map[string][]string, error) {
	if dir == "" {
		return nil, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var ls []string
		for _, l := range strings.Split(string(b), "\n") {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "<!--") { // its build notes are not memory
				ls = append(ls, l)
			}
		}
		out[strings.TrimSuffix(filepath.Base(f), ".md")] = ls
	}
	return out, nil
}

// collabCogFor is the last build before day.
func collabCogFor(cogs map[string][]string, day string) []string {
	best := ""
	for d := range cogs {
		if d < day && d > best {
			best = d
		}
	}
	return cogs[best]
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// collabTable: per budget, each arm's share avoided and of needless asks, wrong actions and repeats (over incidents
// and repeats), and per incident against the new standing set (resident): win/tie/loss for it by the share avoided.
func collabTable(r collabResult, arms []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "collaboration evaluation, answer %s, judge %s, memory per incident (the day before), %d incidents × %d repeats\n",
		r.Model, r.Judge, r.N, r.Repeats)
	if r.EvalMode != "" || r.StandingAlloc != "" || r.CasesSource != "" {
		extra := ""
		if r.DatasetRole != "" {
			extra += " | role=" + r.DatasetRole
		}
		if r.SliceBy != "" && r.SliceBy != sliceByFirstSeen {
			extra += " | slice_by=" + r.SliceBy
		}
		fmt.Fprintf(&b, "evaluator: mode=%s | standing_alloc=%s | cases=%s | production_arm=%v%s\n",
			r.EvalMode, r.StandingAlloc, r.CasesSource, r.ProductionArmIncluded, extra)
	}
	if r.V05 != nil {
		v := r.V05
		ledInfo := "false"
		if v.LedgerLoaded {
			ledInfo = fmt.Sprintf("true (total %d, effective %d-%d/day, mean %d)", v.LedgerTotal, v.LedgerActiveMin, v.LedgerActiveMax, v.LedgerActiveMean)
		}
		ptInfo := "false"
		if v.PortraitLoaded {
			mode := v.PortraitMode
			if mode == "" {
				mode = "unknown"
			}
			ptInfo = fmt.Sprintf("true (mode=%s, total %d, effective %d-%d/day, mean %d)", mode, v.PortraitClaimsTotal, v.PortraitEffectiveMin, v.PortraitEffectiveMax, v.PortraitEffectiveMean)
		}
		ppInfo := "false"
		if v.PeoplePortraitsEnabled {
			ppInfo = fmt.Sprintf("true (mean %d/day)", v.PeoplePortraitsMean)
		}
		fmt.Fprintf(&b, "v0.5 inputs: ledger=%s | portrait=%s | people_portraits=%s\n", ledInfo, ptInfo, ppInfo)
	}
	var bks []string
	for bk := range r.Score {
		bks = append(bks, bk)
	}
	sort.Slice(bks, func(i, j int) bool { return len(bks[i]) < len(bks[j]) || len(bks[i]) == len(bks[j]) && bks[i] < bks[j] })
	for _, bk := range bks {
		fmt.Fprintf(&b, "\n### budget %s bytes\n\n| arm | bytes | avoided | needless asks | wrong actions | user repeats | vs resident (win/tie/loss for resident) | entity incidents avoided (%d) |\n|---|---|---|---|---|---|---|---|\n", bk, len(r.Entity))
		for _, arm := range arms {
			s := r.Score[bk][arm]
			w, t, l := 0, 0, 0
			for id, v := range r.PerInc[bk][arm] {
				rv := r.PerInc[bk]["resident"][id]
				switch {
				case rv == v:
					t++
				case rv > v:
					w++
				default:
					l++
				}
			}
			ent := "-"
			if len(r.Entity) > 0 {
				sum := 0.0
				for _, id := range r.Entity {
					sum += r.PerInc[bk][arm][id]
				}
				ent = fmt.Sprintf("%.0f%%", 100*sum/float64(len(r.Entity)))
			}
			fmt.Fprintf(&b, "| %s | %d | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %d/%d/%d | %s |\n", arm, r.Bytes[bk][arm], 100*s["avoided"],
				100*s["needless_ask"], 100*s["wrong_action"], 100*s["repeat"], w, t, l, ent)
		}
		if len(r.PriorMemory) > 0 && len(r.PriorMemory) < r.N {
			fmt.Fprintf(&b, "\n#### prior-memory recurrences (%d/%d incidents)\n\n| arm | avoided | needless asks | wrong actions | vs resident (win/tie/loss for resident) |\n|---|---|---|---|---|\n", len(r.PriorMemory), r.N)
			for _, arm := range arms {
				avSum, askSum, wrongSum := 0.0, 0.0, 0.0
				w, t, l := 0, 0, 0
				for _, id := range r.PriorMemory {
					v := r.PerInc[bk][arm][id]
					avSum += v
					askSum += r.PerAsk[bk][arm][id]
					wrongSum += r.PerWrong[bk][arm][id]
					rv := r.PerInc[bk]["resident"][id]
					switch {
					case rv == v:
						t++
					case rv > v:
						w++
					default:
						l++
					}
				}
				pn := float64(len(r.PriorMemory))
				fmt.Fprintf(&b, "| %s | %.0f%% | %.0f%% | %.0f%% | %d/%d/%d |\n", arm,
					100*avSum/pn, 100*askSum/pn, 100*wrongSum/pn, w, t, l)
			}
		}
		if len(r.Segments) > 0 {
			var wins []string
			for w := range r.Segments {
				wins = append(wins, w)
			}
			sort.Strings(wins)
			for _, w := range wins {
				fmt.Fprintf(&b, "\n#### segment %s (%d incidents)\n\n| arm | avoided | needless asks | wrong actions | user repeats |\n|---|---|---|---|---|\n", w, r.SegmentN[w])
				for _, arm := range arms {
					s := r.Segments[w][bk][arm]
					fmt.Fprintf(&b, "| %s | %.0f%% | %.0f%% | %.0f%% | %.0f%% |\n", arm, 100*s["avoided"],
						100*s["needless_ask"], 100*s["wrong_action"], 100*s["repeat"])
				}
			}
		}
		if cis := r.PairedCI[bk]; len(cis) > 0 {
			var keys []string
			for k := range cis {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fmt.Fprintf(&b, "\n#### paired bootstrap 95%% CI (budget %s bytes)\n\n| comparison | n | delta | 95%% CI | sig |\n|---|---|---|---|---|\n", bk)
			for _, k := range keys {
				ci := cis[k]
				sig := "neutral"
				if ci.SignificantUp {
					sig = "up"
				} else if ci.SignificantDn {
					sig = "down"
				}
				fmt.Fprintf(&b, "| %s | %d | %+.1fpp | [%+.1fpp, %+.1fpp] | %s |\n",
					k, ci.N, 100*ci.MeanDelta, 100*ci.CILow, 100*ci.CIHigh, sig)
			}
		}
	}
	if len(r.CAR) > 0 || (r.Oracle != nil && r.Oracle.Overall.CellCount > 0) {
		b.WriteString(formatCARAndOracleMarkdown(r.DatasetRole, r.CAR, r.Oracle))
	}
	return b.String()
}

// hasPriorRuleMemory reports whether st already contained a non-sensitive, pool-eligible rule or principle entry
// strictly before inc.Day (excluding inc.Leak and inc.Units) whose wording or principle overlaps inc.Want.
// This is computed purely from pre-incident memory (never from arm scores) to separate solvable recurrences from
// first-time novel mistakes.
func hasPriorRuleMemory(st *store.State, inc collabIncident) bool {
	if st == nil || strings.TrimSpace(inc.Want) == "" || inc.Day == "" {
		return false
	}
	f := collabDayFilter([]collabIncident{inc})
	for _, e := range st.Entries {
		if e == nil || !memsrc.Pool(st, e) || e.Inferred || len(e.Cats()) > 0 || e.OriginSpace != "" {
			continue
		}
		if entry.KindOf(e) == "" || f.entryOut(st, e, inc.Day) {
			continue
		}
		if norm.Jaccard(e.Shown(), inc.Want) >= 0.14 {
			return true
		}
		if p := e.Principle(); p != "" && norm.Jaccard(p, inc.Want) >= 0.16 {
			return true
		}
	}
	return false
}

// heInputs reads the overview's backtest patterns and the external injected text, either optional.
func heInputs(ovPath, cogPath string) (*overview.State, []string, error) {
	var ov *overview.State
	if ovPath != "" {
		b, err := os.ReadFile(ovPath)
		if err != nil {
			return nil, nil, err
		}
		ov = &overview.State{}
		if err := json.Unmarshal(b, ov); err != nil {
			return nil, nil, err
		}
	}
	var cog []string
	if cogPath != "" {
		b, err := os.ReadFile(cogPath)
		if err != nil {
			return nil, nil, err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) != "" {
				cog = append(cog, l)
			}
		}
	}
	return ov, cog, nil
}

// collabNameIndex maps the names entries can be recalled by (memsrc.Subjects: a card's person, the object, the
// person or project a rule is for, the scopes) to the entries, for the recall arms.
type collabNameIndex map[string][]*entry.Entry

func collabNames(st *store.State) collabNameIndex {
	idx := collabNameIndex{}
	for _, e := range st.Entries {
		if !memsrc.Pageable(st, e) || len(e.Cats()) > 0 || e.OriginSpace != "" || e.Inferred {
			continue
		}
		for _, n := range memsrc.Subjects(st, e) {
			if r := []rune(n); len(r) < 2 || (len(n) == len(r) && len(r) < 3) || collabGeneric[n] {
				continue
			}
			idx[n] = append(idx[n], e)
		}
	}
	// A name behind very many entries ("Persona", a word for the user) names nothing in particular: the hub's recall
	// would not bring all of them in by it either.
	for n, es := range idx {
		if len(es) > collabNameMost {
			delete(idx, n)
		}
	}
	return idx
}

// collabGeneric are words for the user and the assistant, never a subject to recall by.
var collabGeneric = map[string]bool{"用户": true, "助手": true, "我": true, "the user": true, "user": true, "assistant": true, "AI": true}

// collabIdent is an identifier-like name in a situation (a repository, a service, a tool): long enough to name one.
var collabIdent = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.]*-[A-Za-z0-9_.-]{3,}|[A-Za-z][A-Za-z0-9_]{7,}`)

// collabNameMost is the most entries one name may bring in before it counts as too common to name anything.
const collabNameMost = 150

// collabQueryIdent matches ASCII tool/command/host/service tokens (>=3 chars) in an incident situation.
var collabQueryIdent = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.-]{2,}`)

func collabBigrams(s string) map[string]bool {
	r := []rune(norm.Q(s))
	out := make(map[string]bool, max(0, len(r)-1))
	for i := 0; i+1 < len(r); i++ {
		out[string(r[i:i+2])] = true
	}
	return out
}

func collabExtractIdents(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range collabQueryIdent.FindAllString(s, -1) {
		m = strings.ToLower(strings.Trim(m, ".-_"))
		if len(m) < 3 || seen[m] {
			continue
		}
		hasLetter := false
		for i := 0; i < len(m); i++ {
			if m[i] >= 'a' && m[i] <= 'z' {
				hasLetter = true
				break
			}
		}
		if !hasLetter {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// recallNonStandingL1 retrieves the most situation-relevant non-standing verbatim UserOwned rules/principles and
// pure-behavior L1 contracts/principles (strictly pre-cutoff and leak-filtered), keeping both handwritten rules and
// the ~60 L1 rules outside the 4096 B standing budget reachable on demand.
func recallNonStandingL1(st *store.State, ov *overview.State, f heFilter, day, situation, standing string, budget int) []string {
	if budget <= 0 || strings.TrimSpace(situation) == "" {
		return nil
	}
	sitLow := strings.ToLower(situation)
	sitIdents := collabExtractIdents(situation)
	sitBi := collabBigrams(situation)
	type scoredRule struct {
		id    string
		line  string
		body  string
		score float64
		owned bool
		sc    int
	}
	scoreText := func(head, exc string, subjs []string) float64 {
		txtLow := strings.ToLower(head + " " + exc)
		s := 0.0
		for _, idt := range sitIdents {
			if strings.Contains(txtLow, idt) {
				s += 5.0
				continue
			}
			for _, sb := range subjs {
				if strings.Contains(strings.ToLower(sb), idt) {
					s += 4.0
					break
				}
			}
		}
		for _, sb := range subjs {
			sb = strings.TrimSpace(sb)
			if len([]rune(sb)) < 2 || collabGeneric[sb] {
				continue
			}
			if strings.Contains(sitLow, strings.ToLower(sb)) {
				s += 2.5
			}
		}
		ovl := 0
		for bi := range collabBigrams(head) {
			if sitBi[bi] {
				ovl++
			}
		}
		s += 0.35 * float64(ovl)
		return s
	}

	var cands []scoredRule
	if st != nil {
		for _, e := range st.Entries {
			if e == nil || f.entryOut(st, e, day) || !entry.IsTrueUserOwned(e) || !e.Live() || !memsrc.Pool(st, e) {
				continue
			}
			head := strings.TrimSpace(recall.Head(e))
			if head == "" || strings.Contains(standing, heClip(head, 24)) {
				continue
			}
			s := scoreText(head, e.Exception, memsrc.Subjects(st, e))
			if s >= 5.0 {
				txt := memsrc.ResidentText(e)
				cands = append(cands, scoredRule{
					id:    e.ID,
					line:  "- " + heClip(txt, 240),
					body:  txt,
					score: s,
					owned: true,
					sc:    st.EntryScore(e),
				})
			}
		}
	}
	if ov != nil {
		for _, p := range ov.Patterns {
			if p == nil || !p.Used() || len(p.Categories) > 0 || p.OriginSpace != "" || f.patternOut(st, p, day) {
				continue
			}
			head := strings.TrimSpace(p.Text)
			if head == "" || strings.Contains(standing, heClip(head, 24)) {
				continue
			}
			s := scoreText(head, p.Exception, overview.EnrichSubjects(p))
			if s >= 5.0 {
				cands = append(cands, scoredRule{
					id:    p.ID,
					line:  "- " + heClip(overview.Text(p), 240),
					body:  head,
					score: s,
					sc:    overview.Score(p),
				})
			}
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].owned != cands[j].owned {
			return cands[i].owned
		}
		if cands[i].sc != cands[j].sc {
			return cands[i].sc > cands[j].sc
		}
		return cands[i].id < cands[j].id
	})
	var lines []string
	var keptBodies []string
	used := 0
	for _, c := range cands {
		if len(lines) >= 4 {
			break
		}
		if slices.ContainsFunc(keptBodies, func(b string) bool { return norm.Jaccard(b, c.body) >= 0.45 }) {
			continue
		}
		if used+len(c.line)+1 > budget {
			continue
		}
		lines = append(lines, c.line)
		keptBodies = append(keptBodies, c.body)
		used += len(c.line) + 1
	}
	return lines
}

// collabEntityNoiseStop filters generic common nouns and short ASCII tokens out of entity-slot recall queries,
// and collabEphemeralFact filters one-off PR/ticket status lines out of the persistent entity supplement slot.
var collabEntityNoiseStop = map[string]bool{
	"文档": true, "系统": true, "模型": true, "任务": true, "测试": true, "配置": true, "工具": true,
	"方案": true, "项目": true, "用户": true, "助手": true, "实验": true, "报告": true, "笔记": true,
	"推送": true, "代码": true, "文件": true, "目录": true, "接口": true, "服务": true, "机器": true,
	"launch": true, "push": true, "status": true, "config": true, "agent": true, "task": true,
	"test": true, "doc": true, "docs": true, "file": true, "code": true, "repo": true,
	"prompt": true, "session": true, "review": true, "model": true, "user": true, "system": true,
}

var collabEphemeralFact = regexp.MustCompile(`(?i)\bPR\s*#\d+|#\d{3,}|答应.*再看|临时计划|打算把.*挪到`)

func collabIsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// collabContainsEntity matches n inside situation using whole-word boundaries for pure-ASCII names
// (preventing "Launch" from matching "launcher" or "ST" from matching "datastore").
func collabContainsEntity(situation, name string) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	nq := norm.Q(n)
	if nq == "" || collabEntityNoiseStop[nq] || collabGeneric[n] {
		return false
	}
	if collabIsASCII(n) {
		if len(n) < 3 {
			return false
		}
		lowSit := strings.ToLower(situation)
		lowN := strings.ToLower(n)
		isWord := func(b byte) bool {
			return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
		}
		for off := 0; off < len(lowSit); {
			i := strings.Index(lowSit[off:], lowN)
			if i < 0 {
				return false
			}
			pos := off + i
			leftOK := pos == 0 || !isWord(lowSit[pos-1])
			end := pos + len(lowN)
			rightOK := end == len(lowSit) || !isWord(lowSit[end])
			if leftOK && rightOK {
				return true
			}
			off = pos + 1
		}
		return false
	}
	return len([]rune(n)) >= 2 && strings.Contains(situation, n)
}

// collabStripRecallPrefix removes bullet and semantic tier prefixes so cross-pass Jaccard deduplication catches
// near-identical rules emitted by standing, UserOwned, L1, local recall, and 1-hop entity expansion.
func collabStripRecallPrefix(ln string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "-"))
	s = memsrc.StripStandingTag(s)
	if strings.HasPrefix(s, "跨事模式（") {
		if i := strings.Index(s, "）："); i >= 0 {
			s = s[i+len("）："):]
		}
	}
	return strings.TrimSpace(s)
}

// recallEntityFacts retrieves persistent high-IDF World/People facts directly naming entities in situation
// (strictly World/People, whole-word ASCII matched, excluding ephemeral PR/ticket noise).
func (idx collabNameIndex) recallEntityFacts(st *store.State, f heFilter, day, situation, standing string, budget int) []string {
	if st == nil || budget <= 0 {
		return nil
	}
	hits := map[string]float64{}
	total := float64(max(1, len(st.Entries)))
	idf := func(df int) float64 { return math.Log(total / float64(1+df)) }
	var cands []*entry.Entry
	seen := map[string]bool{}
	add := func(e *entry.Entry, w float64) {
		if e == nil || (e.Facet != entry.World && e.Facet != entry.People) {
			return
		}
		if !seen[e.ID] {
			seen[e.ID] = true
			cands = append(cands, e)
		}
		hits[e.ID] += w
	}
	for n, es := range idx {
		if !collabContainsEntity(situation, n) {
			continue
		}
		w := idf(len(es))
		for _, e := range es {
			if (e.Facet != entry.World && e.Facet != entry.People) || f.entryOut(st, e, day) {
				continue
			}
			add(e, w)
		}
	}
	names := map[string]bool{}
	for n := range idx {
		if collabContainsEntity(situation, n) && len([]rune(n)) >= 4 {
			names[n] = true
		}
	}
	for _, n := range collabIdent.FindAllString(situation, -1) {
		if collabContainsEntity(situation, n) {
			names[n] = true
		}
	}
	for n := range names {
		var found []*entry.Entry
		for _, e := range st.Entries {
			if (e.Facet == entry.World || e.Facet == entry.People) && strings.Contains(e.Shown(), n) {
				found = append(found, e)
			}
		}
		w := idf(len(found))
		for _, e := range found {
			if !memsrc.Pageable(st, e) || len(e.Cats()) > 0 || e.OriginSpace != "" || e.Inferred || f.entryOut(st, e, day) {
				continue
			}
			add(e, w)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if hits[a.ID] != hits[b.ID] {
			return hits[a.ID] > hits[b.ID]
		}
		if ra, rb := memsrc.RankInState(st, a), memsrc.RankInState(st, b); ra != rb {
			return ra > rb
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		return a.ID < b.ID
	})
	var out []string
	used := 0
	for _, e := range cands {
		if len(out) >= 16 {
			break
		}
		t := heClip(e.Shown(), 200)
		if t == "" || collabEphemeralFact.MatchString(t) || strings.Contains(standing, t) {
			continue
		}
		ln := "- " + t
		if used+len(ln)+1 > budget {
			continue
		}
		out = append(out, ln)
		used += len(ln) + 1
	}
	return out
}

var (
	heSelfEndpointNames = map[string]bool{
		"self": true, "me": true, "myself": true, "user": true, "用户": true, "我": true, "本人": true, "自己": true,
	}
	heSelfCollabNoiseRe = regexp.MustCompile(`(?i)(?:(?:和|与|跟|同)\s*(?:self|me|用户|本人)\s*(?:合作|协作|共事)|(?:self|me|用户|本人)\s*(?:和|与|跟|同).{1,24}(?:合作|协作|共事)|\bcollaborates?\s+with\s+(?:self|me|user)\b|\bworks?\s+with\s+(?:self|me|user)\b)`)
	heCollabFillerRe    = regexp.MustCompile(`(?i)(?:合作关系|一起合作|共同合作|合作|协作|共事|一起工作|一起|工作|和|与|跟|同|有|在|的|进行|\bcollaborates?\b|\bworks?\b|\bworking\b|\bwith\b|\band\b)`)
)

func heIsSelfEndpoint(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, p := range []string{"person:", "people:", "object:", "project:", "system:"} {
		s = strings.TrimPrefix(s, p)
	}
	return heSelfEndpointNames[strings.TrimSpace(s)]
}

// heIsWeakRecallEntry mirrors internal/recall's v0.5 denoising gate (weak/stale relation triples, bare/self
// collaborates_with noise, expired ephemeral entries, and generic people noise) evaluated strictly as of today.
func heIsWeakRecallEntry(st *store.State, e *entry.Entry, today string) bool {
	if e == nil {
		return true
	}
	if today != "" && entry.EphemeralExpiredRecall(e, today) {
		return true
	}
	if e.Pinned || e.User != nil {
		return false
	}
	if e.Facet == entry.People {
		cn := ""
		if st != nil && e.Person != "" {
			if ct := st.Contacts[e.Person]; ct != nil && ct.Manual != "removed" {
				cn = graph.CanonicalName(ct.Name, "person")
			}
		}
		if entry.IsGenericPeopleNoise(e, cn) {
			return true
		}
	}
	if e.Facet == entry.World && strings.TrimSpace(e.Predicate) != "" {
		p := strings.ToLower(strings.TrimSpace(e.Predicate))
		if p == "about" || p == "same_circle" || graph.IsStoppedPredicate(p) {
			return true
		}
		if p == "allocated" || p == "blocked_by" || p == "serves" || p == "waiting_on" {
			if today != "" && e.Last != "" {
				tNow, err1 := time.Parse("2006-01-02", today)
				tLast, err2 := time.Parse("2006-01-02", e.Last)
				if err1 == nil && err2 == nil && tNow.Sub(tLast) > 14*24*time.Hour {
					return true
				}
			}
			return false
		}
		if p == "collaborates_with" {
			if heIsSelfEndpoint(e.Subject) || heIsSelfEndpoint(e.Target) {
				return true
			}
			line := strings.TrimSpace(recall.Line(e))
			if heSelfCollabNoiseRe.MatchString(line) {
				return true
			}
			rem := line
			for _, ep := range []string{graph.CanonicalName(e.Subject, ""), graph.CanonicalName(e.Target, ""), e.Subject, e.Target} {
				ep = strings.TrimSpace(ep)
				if ep != "" {
					rem = strings.ReplaceAll(rem, ep, " ")
					rem = strings.ReplaceAll(strings.ToLower(rem), strings.ToLower(ep), " ")
				}
			}
			rem = heCollabFillerRe.ReplaceAllString(rem, " ")
			if utf8.RuneCountInString(norm.Q(rem)) < 4 {
				return true
			}
		}
	}
	return false
}

// recallNonStandingV05 retrieves situation-relevant non-standing v0.5 ledger rules, non-sensitive general portrait
// claims, UserOwned rules, and L1 overview patterns (all strictly time-clean and leak-filtered).
func recallNonStandingV05(fullSt, cleanSt *store.State, ov *overview.State, bundle heV05DayBundle, f heFilter, day, situation, standing string, budget int) []string {
	if budget <= 0 || strings.TrimSpace(situation) == "" {
		return nil
	}
	sitLow := strings.ToLower(situation)
	sitIdents := collabExtractIdents(situation)
	sitBi := collabBigrams(situation)
	type scoredRule struct {
		id    string
		line  string
		body  string
		score float64
		owned bool
		sc    int
	}
	scoreText := func(head, exc string, subjs []string) float64 {
		txtLow := strings.ToLower(head + " " + exc)
		s := 0.0
		for _, idt := range sitIdents {
			if strings.Contains(txtLow, idt) {
				s += 5.0
				continue
			}
			for _, sb := range subjs {
				if strings.Contains(strings.ToLower(sb), idt) {
					s += 4.0
					break
				}
			}
		}
		for _, sb := range subjs {
			sb = strings.TrimSpace(sb)
			if len([]rune(sb)) < 2 || collabGeneric[sb] {
				continue
			}
			if strings.Contains(sitLow, strings.ToLower(sb)) {
				s += 2.5
			}
		}
		ovl := 0
		for bi := range collabBigrams(head) {
			if sitBi[bi] {
				ovl++
			}
		}
		s += 0.35 * float64(ovl)
		return s
	}

	var cands []scoredRule

	// 1. Non-standing active/hard ledger rules (including project/runtime-scoped rules, excluding sensitive/space-gated).
	for _, lr := range bundle.ledgerItems {
		if !lr.GuardrailExempt && (len(lr.Categories) > 0 || strings.TrimSpace(lr.OriginSpace) != "") {
			continue
		}
		head := strings.TrimSpace(lr.EffectiveText())
		if head == "" || strings.Contains(standing, heClip(head, 24)) {
			continue
		}
		subjs := slices.Clone(lr.Subjects)
		if sc := strings.TrimSpace(lr.Scope); sc != "" && !strings.EqualFold(sc, "global") {
			for _, p := range []string{"project:", "runtime:", "object:"} {
				sc = strings.TrimPrefix(sc, p)
			}
			if sc != "" {
				subjs = append(subjs, sc)
			}
		}
		if s := scoreText(head, lr.Exception, subjs); s >= 5.0 {
			txt := head
			if ex := strings.TrimRight(strings.TrimSpace(lr.Exception), "。.；;"); ex != "" && !strings.Contains(head, ex) {
				txt += "（例外：" + ex + "）"
			}
			owned := lr.UserEdited || strings.EqualFold(lr.Status, entry.LedgerStatusHard) ||
				strings.EqualFold(lr.Origin, "user_authored") || strings.EqualFold(lr.Origin, "seed_confirmed")
			sc := 90 + lr.ViolationCount*5 + lr.EvidenceCount*2
			if strings.EqualFold(lr.Status, entry.LedgerStatusHard) {
				sc += 40
			}
			cands = append(cands, scoredRule{
				id:    lr.ID,
				line:  "- " + heClip(txt, 240),
				body:  head,
				score: s,
				owned: owned,
				sc:    sc,
			})
		}
	}

	// 2. Non-standing confirmed general portrait claims (e.g. values_beliefs, thinking_decision, non_work_interests).
	if bundle.portrait != nil {
		for _, sec := range bundle.portrait.Sections {
			spec, ok := portrait.DimSpecOf(sec.Dimension)
			if !ok || spec.Group == portrait.GroupSensitive {
				continue
			}
			for _, cl := range sec.Claims {
				if cl.Status != entry.PortraitStatusConfirmed {
					continue
				}
				head := strings.TrimSpace(cl.Shown())
				if head == "" || strings.Contains(standing, heClip(head, 24)) {
					continue
				}
				subjs := append([]string{"我的画像", spec.TitleZH, spec.Key}, cl.Subjects...)
				if s := scoreText(head, "", subjs); s >= 5.0 {
					cands = append(cands, scoredRule{
						id:    cl.ID,
						line:  "- [画] " + heClip(head, 240),
						body:  head,
						score: s,
						owned: cl.SourceKind == portrait.SourceUserEdited || cl.SourceKind == portrait.SourceSelfStatement || cl.SourceKind == portrait.SourceSeedConfirmed,
						sc:    110,
					})
				}
			}
		}
	}

	// 3. Non-standing UserOwned L0 entries and L1 overview patterns.
	if cleanSt != nil {
		for _, e := range cleanSt.Entries {
			if e == nil || f.entryOut(cleanSt, e, day) || !entry.IsTrueUserOwned(e) || !e.Live() || !memsrc.Pool(cleanSt, e) {
				continue
			}
			if cats, space, _ := memsrc.Tags(cleanSt, e); len(cats) > 0 || space != "" {
				continue
			}
			head := strings.TrimSpace(recall.Head(e))
			if head == "" || strings.Contains(standing, heClip(head, 24)) {
				continue
			}
			s := scoreText(head, e.Exception, memsrc.Subjects(cleanSt, e))
			if s >= 5.0 {
				txt := memsrc.ResidentText(e)
				cands = append(cands, scoredRule{
					id:    e.ID,
					line:  "- " + heClip(txt, 240),
					body:  txt,
					score: s,
					owned: true,
					sc:    cleanSt.EntryScore(e),
				})
			}
		}
	}
	if ov != nil {
		refSt := fullSt
		if refSt == nil {
			refSt = cleanSt
		}
		for _, p := range ov.Patterns {
			if p == nil || !p.Used() || len(p.Categories) > 0 || p.OriginSpace != "" || f.patternOut(refSt, p, day) {
				continue
			}
			head := strings.TrimSpace(p.Text)
			if head == "" || strings.Contains(standing, heClip(head, 24)) {
				continue
			}
			s := scoreText(head, p.Exception, overview.EnrichSubjects(p))
			if s >= 5.0 {
				cands = append(cands, scoredRule{
					id:    p.ID,
					line:  "- " + heClip(overview.Text(p), 240),
					body:  head,
					score: s,
					sc:    overview.Score(p),
				})
			}
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].owned != cands[j].owned {
			return cands[i].owned
		}
		if cands[i].sc != cands[j].sc {
			return cands[i].sc > cands[j].sc
		}
		return cands[i].id < cands[j].id
	})
	var lines []string
	var keptBodies []string
	used := 0
	for _, c := range cands {
		if len(lines) >= 6 {
			break
		}
		if slices.ContainsFunc(keptBodies, func(b string) bool { return norm.Jaccard(b, c.body) >= 0.45 }) {
			continue
		}
		if used+len(c.line)+1 > budget {
			continue
		}
		lines = append(lines, c.line)
		keptBodies = append(keptBodies, c.body)
		used += len(c.line) + 1
	}
	return lines
}

func formatFocusPersonRecallLines(pp entry.PersonPortraitExport) []string {
	tier := strings.ToLower(strings.TrimSpace(pp.PortraitTier))
	if tier == entry.PortraitTierExcluded {
		return nil
	}
	name := strings.TrimSpace(pp.Name)
	if name == "" {
		name = strings.TrimPrefix(strings.TrimSpace(pp.Person), "person:")
	}
	if name == "" {
		return nil
	}
	var lines []string
	var factParts []string
	if len(pp.Facts) > 0 {
		factParts = append(factParts, "客观事实："+strings.Join(pp.Facts, "；"))
	}
	if len(pp.Commitments) > 0 {
		factParts = append(factParts, "约定："+strings.Join(pp.Commitments, "；"))
	}
	if adv := strings.TrimSpace(pp.Advice); adv != "" {
		factParts = append(factParts, "沟通建议："+adv)
	}
	if len(factParts) > 0 {
		lines = append(lines, "- 人物客观信息（"+name+"）："+heClip(strings.Join(factParts, " | "), 220))
	}
	if tier == "" || tier == entry.PortraitTierFocus {
		var portParts []string
		if sum := strings.TrimSpace(pp.PortraitSummary); sum != "" {
			portParts = append(portParts, "画像总览："+sum)
		}
		if len(pp.Inferred) > 0 {
			portParts = append(portParts, "风格（仅供参考）："+strings.Join(pp.Inferred, "；"))
		}
		if len(pp.UserEvals) > 0 {
			portParts = append(portParts, "用户评价："+strings.Join(pp.UserEvals, "；"))
		}
		if len(pp.ReportedMentions) > 0 {
			portParts = append(portParts, "他人转述："+strings.Join(pp.ReportedMentions, "；"))
		}
		if len(portParts) > 0 {
			lines = append(lines, "- 人物画像（"+name+"）："+heClip(strings.Join(portParts, " | "), 260))
		}
	}
	return lines
}

func focusPersonMentioned(situation string, pp entry.PersonPortraitExport) bool {
	return focusPersonMentionedWithMode(situation, pp, evalModeLegacy)
}

func focusPersonMentionedWithMode(situation string, pp entry.PersonPortraitExport, evalMode string) bool {
	if collabContainsEntity(situation, pp.Name) {
		return true
	}
	for _, al := range pp.Aliases {
		if collabContainsEntity(situation, al) {
			return true
		}
	}
	if evalMode == evalModeV06 {
		for _, da := range pp.DerivedAliases {
			if collabContainsEntity(situation, da.Token) {
				return true
			}
		}
	}
	return false
}

// recallTwoLayer implements two-layer contextual recall within budget bytes:
//   - Unified cross-pass semantic deduplication (norm.Jaccard >= 0.45) initialized from standing so no rule is
//     repeated across standing, verbatim UserOwned/L1 recall, local rule recall, and 1-hop entity expansion;
//   - Main rule slot (~70%, <= 1400 B for recall; 100% for recall-noent): high-precision non-standing UserOwned/L1
//     rules (score >= 5.0, <= 650 B) + high-IDF non-entity local rules;
//   - Controlled entity supplement slot (remaining ~30%, >= 648 B when entities=true): concise 1-hop [实体骨架]
//     edges (<= 2/entity, <= 220 B) + persistent high-IDF World/People entity facts FIRST (never evicted by
//     duplicate general rules) + deduplicated 1-hop neighbor rules in any remaining room;
//   - Zero-waste backfill: when an incident has few/no entity facts, unused entity-slot bytes flow back to remaining
//     non-entity local rules so non-entity scenes never lose budget relative to recall-noent.
func (idx collabNameIndex) recallTwoLayer(st *store.State, ov *overview.State, f heFilter, day, situation, standing string, budget int, entities bool) string {
	return idx.recallTwoLayerWithV05(st, ov, f, day, situation, standing, budget, entities, heV05Options{})
}

// recallTwoLayerWithV05 extends recallTwoLayer with v0.5 extras (ledger, portrait, Focus people dual-channel) and
// v0.5 recall denoising (near-duplicate folding, 0.4x decision supersede demotion, weak-relation and expired-ephemeral
// filtering via recall.Search with Today=day-1). Zero v05 preserves exact legacy recallTwoLayer behavior.
func (idx collabNameIndex) recallTwoLayerWithV05(st *store.State, ov *overview.State, f heFilter, day, situation, standing string, budget int, entities bool, v05 heV05Options) string {
	return idx.recallTwoLayerWithMode(st, ov, f, day, situation, standing, budget, entities, v05, evalModeLegacy)
}

// recallTwoLayerWithMode runs either the frozen legacy (f0c6cbb3) offline recall arm or the frozen v06 offline
// recall arm. In v06 mode it fixes the legacy drop of non-World/People recall.Search hits and orders the entity
// supplement slot into four tiers:
//   - Tier 1: entity-anchored actionable rules and procedures (non-World/People hits + 1-hop ec.Rules);
//   - Tier 2: Focus people dual-channel lines (including read-only DerivedAliases) + denoised World/People facts;
//   - Tier 3: bounded 1-hop [实体骨架] skeleton edges (<= 2/entity, <= 220 B);
//   - Tier 4: zero-waste backfill (Tier 1 overflow -> remaining non-entity local rules).
func (idx collabNameIndex) recallTwoLayerWithMode(st *store.State, ov *overview.State, f heFilter, day, situation, standing string, budget int, entities bool, v05 heV05Options, evalMode string) string {
	if evalMode == "" {
		evalMode = evalModeLegacy
	}
	if evalMode == evalModeLegacy && !v05.enabled() {
		return idx.recallTwoLayerLegacy(st, ov, f, day, situation, standing, budget, entities)
	}
	if budget <= 0 {
		return ""
	}
	fullSt := v05.SourceState
	if fullSt == nil {
		fullSt = st
	}
	bundle := buildHeV05DayBundle(st, ov, f, day, asOfDayForCutoff(st, day), v05)
	cleanSt := bundle.daySt
	today := bundle.asOfDay

	var out []string
	seen := map[string]bool{}
	var keptBodies []string
	for _, sl := range strings.Split(standing, "\n") {
		if b := collabStripRecallPrefix(sl); b != "" {
			keptBodies = append(keptBodies, b)
		}
	}
	used := 0
	addLine := func(ln string, capBytes int, dedupSemantic bool) bool {
		ln = strings.TrimSpace(ln)
		if ln == "" || seen[ln] {
			return false
		}
		if used+len(ln)+1 > capBytes || used+len(ln)+1 > budget {
			return false
		}
		body := collabStripRecallPrefix(ln)
		if dedupSemantic && body != "" {
			if slices.ContainsFunc(keptBodies, func(prev string) bool { return norm.Jaccard(prev, body) >= 0.45 }) {
				return false
			}
		}
		seen[ln] = true
		if dedupSemantic && body != "" {
			keptBodies = append(keptBodies, body)
		}
		out = append(out, ln)
		used += len(ln) + 1
		return true
	}

	// Pass 1: Main rule slot (v0.5 ledger + portrait general claims + UserOwned + L1 + denoised local rules).
	mainCap := min(1400, budget*70/100)
	if !entities {
		mainCap = budget
	}
	l1Budget := min(750, mainCap*50/100)
	for _, ln := range recallNonStandingV05(fullSt, cleanSt, ov, bundle, f, day, situation, standing, l1Budget) {
		addLine(ln, mainCap, true)
	}
	var nonEntLines []string
	if budget-used > 40 {
		for _, ln := range strings.Split(idx.recallDenoised(cleanSt, f, day, today, situation, standing, budget, false), "\n") {
			if ln = strings.TrimSpace(ln); ln != "" {
				nonEntLines = append(nonEntLines, ln)
			}
		}
		for _, ln := range nonEntLines {
			addLine(ln, mainCap, true)
		}
	}
	if !entities {
		return strings.Join(out, "\n")
	}

	// Build prioritized entity query list (in v06 mode also resolves read-only DerivedAliases).
	type entQ struct {
		name string
		df   int
	}
	var qs []entQ
	if cleanSt != nil && budget-used > 40 {
		aliasToCanonical := map[string]string{}
		for _, pp := range bundle.personPortraits {
			if pp.Name == "" {
				continue
			}
			for _, al := range pp.Aliases {
				if al = strings.TrimSpace(al); al != "" {
					aliasToCanonical[al] = pp.Name
				}
			}
			if evalMode == evalModeV06 {
				for _, da := range pp.DerivedAliases {
					if tok := strings.TrimSpace(da.Token); tok != "" {
						aliasToCanonical[tok] = pp.Name
					}
				}
			}
		}
		seenQ := map[string]bool{}
		addQ := func(name string, df int) {
			if canon, ok := aliasToCanonical[name]; ok {
				name = canon
			}
			if name == "" || seenQ[name] {
				return
			}
			seenQ[name] = true
			qs = append(qs, entQ{name: name, df: df})
		}
		for n, es := range idx {
			if collabContainsEntity(situation, n) {
				addQ(n, len(es))
			}
		}
		for _, idt := range collabIdent.FindAllString(situation, -1) {
			if collabContainsEntity(situation, idt) {
				addQ(idt, 1)
			}
		}
		for _, pp := range bundle.personPortraits {
			if focusPersonMentionedWithMode(situation, pp, evalMode) {
				addQ(pp.Name, 1)
			}
		}
		sort.SliceStable(qs, func(i, j int) bool {
			if qs[i].df != qs[j].df {
				return qs[i].df < qs[j].df
			}
			return len(qs[i].name) > len(qs[j].name)
		})
		if len(qs) > 3 {
			qs = qs[:3]
		}
	}

	if evalMode == evalModeV06 {
		// Pass 2 (v06 4-tier entity slot): retain non-World/People entity-anchored rules instead of dropping them.
		var tier1EntityRules []string
		var tier2EntityFacts []string
		var tier3Skeleton []string
		if cleanSt != nil && len(qs) > 0 && budget-used > 40 {
			for _, q := range qs {
				sr := recall.Search(cleanSt, recall.Query{Text: q.name, Limit: 8, Today: today})
				for _, ec := range sr.Entities {
					skelAdded := 0
					for _, edge := range ec.Skeleton {
						if skelAdded >= 2 {
							break
						}
						tier3Skeleton = append(tier3Skeleton, fmt.Sprintf("- [实体骨架] %s --%s--> %s", edge.From, edge.Predicate, edge.To))
						skelAdded++
					}
					for i, rule := range ec.Rules {
						if i >= 2 {
							break
						}
						t := heClip(rule.Text, 200)
						if t == "" || collabEphemeralFact.MatchString(t) || strings.Contains(standing, t) {
							continue
						}
						tier1EntityRules = append(tier1EntityRules, "- "+t)
					}
				}
				for _, h := range sr.Hits {
					if e := cleanSt.Entries[h.ID]; e != nil && e.EffectiveMemoryClass() == entry.ClassEphemeral {
						continue
					}
					t := heClip(h.Text, 200)
					if t == "" || collabEphemeralFact.MatchString(t) || strings.Contains(standing, t) {
						continue
					}
					if h.Facet == entry.World || h.Facet == entry.People {
						tier2EntityFacts = append(tier2EntityFacts, "- "+t)
					} else {
						tier1EntityRules = append(tier1EntityRules, "- "+t)
					}
				}
			}
		}

		// Tier 1: Entity-anchored actionable rules & procedures (capped so Tier 2 facts/people are never starved).
		var tier1Overflow []string
		if budget-used > 40 && len(tier1EntityRules) > 0 {
			tier1Cap := min(budget, used+max(280, (budget-used)*45/100))
			for _, ln := range tier1EntityRules {
				if !addLine(ln, tier1Cap, true) {
					tier1Overflow = append(tier1Overflow, ln)
				}
			}
		}

		// Tier 2: Focus people dual-channel exports + denoised World/People entity hits & facts.
		if v05.IncludePeoplePortraits && len(bundle.personPortraits) > 0 && budget-used > 40 {
			for _, pp := range bundle.personPortraits {
				if !focusPersonMentionedWithMode(situation, pp, evalModeV06) {
					continue
				}
				for _, ln := range formatFocusPersonRecallLines(pp) {
					addLine(ln, budget, true)
				}
			}
		}
		if budget-used > 40 {
			for _, ln := range tier2EntityFacts {
				addLine(ln, budget, true)
			}
		}
		if rem := budget - used; rem > 40 {
			for _, ln := range idx.recallEntityFactsDenoised(cleanSt, f, day, today, situation, standing, rem*2) {
				addLine(ln, budget, true)
			}
		}

		// Tier 3: Bounded 1-hop entity skeleton edges (never crowds out Tier 1 rules or Tier 2 facts).
		if budget-used > 40 && len(tier3Skeleton) > 0 {
			skelCap := min(budget, used+220)
			for _, ln := range tier3Skeleton {
				addLine(ln, skelCap, false)
			}
		}

		// Tier 4: Zero-waste backfill (Tier 1 overflow first, then remaining non-entity local rules).
		if budget-used > 40 {
			for _, ln := range tier1Overflow {
				addLine(ln, budget, true)
			}
		}
		if budget-used > 40 {
			for _, ln := range nonEntLines {
				addLine(ln, budget, true)
			}
		}
		return strings.Join(out, "\n")
	}

	// Pass 2 (legacy f0c6cbb3 exact parity): controlled entity supplement slot.
	var hopRules []string
	var denoisedEntHits []string
	if cleanSt != nil && len(qs) > 0 && budget-used > 40 {
		skelCap := min(budget, used+220)
		for _, q := range qs {
			sr := recall.Search(cleanSt, recall.Query{Text: q.name, Limit: 6, Today: today})
			for _, ec := range sr.Entities {
				skelAdded := 0
				for _, edge := range ec.Skeleton {
					if skelAdded >= 2 {
						break
					}
					if addLine(fmt.Sprintf("- [实体骨架] %s --%s--> %s", edge.From, edge.Predicate, edge.To), skelCap, false) {
						skelAdded++
					}
				}
				for i, rule := range ec.Rules {
					if i >= 2 {
						break
					}
					t := heClip(rule.Text, 200)
					if t == "" || collabEphemeralFact.MatchString(t) {
						continue
					}
					hopRules = append(hopRules, "- "+t)
				}
			}
			for _, h := range sr.Hits {
				if h.Facet != entry.World && h.Facet != entry.People {
					continue
				}
				t := heClip(h.Text, 200)
				if t == "" || collabEphemeralFact.MatchString(t) || strings.Contains(standing, t) {
					continue
				}
				denoisedEntHits = append(denoisedEntHits, "- "+t)
			}
		}
	}

	// 2b: Focus people dual-channel exports (person:fact + person:portrait) for Focus contacts mentioned in situation.
	if v05.IncludePeoplePortraits && len(bundle.personPortraits) > 0 && budget-used > 40 {
		for _, pp := range bundle.personPortraits {
			if !focusPersonMentioned(situation, pp) {
				continue
			}
			for _, ln := range formatFocusPersonRecallLines(pp) {
				addLine(ln, budget, true)
			}
		}
	}

	// 2c: Denoised World/People entity hits from recall.Search (newer decisions outrank superseded facts, near-dups folded),
	// followed by denoised high-IDF World/People entity facts backfill.
	if budget-used > 40 {
		for _, ln := range denoisedEntHits {
			addLine(ln, budget, true)
		}
	}
	if rem := budget - used; rem > 40 {
		for _, ln := range idx.recallEntityFactsDenoised(cleanSt, f, day, today, situation, standing, rem*2) {
			addLine(ln, budget, true)
		}
	}

	// 2d: Deduplicated 1-hop neighbor rules in any remaining entity-slot room.
	if budget-used > 40 {
		for _, ln := range hopRules {
			addLine(ln, budget, true)
		}
	}

	// Pass 3: Zero-waste backfill — return unused entity-slot bytes to remaining non-entity rules.
	if budget-used > 40 {
		for _, ln := range nonEntLines {
			addLine(ln, budget, true)
		}
	}
	return strings.Join(out, "\n")
}

func (idx collabNameIndex) recallTwoLayerLegacy(st *store.State, ov *overview.State, f heFilter, day, situation, standing string, budget int, entities bool) string {
	if budget <= 0 {
		return ""
	}
	var out []string
	seen := map[string]bool{}
	var keptBodies []string
	for _, sl := range strings.Split(standing, "\n") {
		if b := collabStripRecallPrefix(sl); b != "" {
			keptBodies = append(keptBodies, b)
		}
	}
	used := 0
	addLine := func(ln string, capBytes int, dedupSemantic bool) bool {
		ln = strings.TrimSpace(ln)
		if ln == "" || seen[ln] {
			return false
		}
		if used+len(ln)+1 > capBytes || used+len(ln)+1 > budget {
			return false
		}
		body := collabStripRecallPrefix(ln)
		if dedupSemantic && body != "" {
			if slices.ContainsFunc(keptBodies, func(prev string) bool { return norm.Jaccard(prev, body) >= 0.45 }) {
				return false
			}
		}
		seen[ln] = true
		if dedupSemantic && body != "" {
			keptBodies = append(keptBodies, body)
		}
		out = append(out, ln)
		used += len(ln) + 1
		return true
	}

	// Pass 1: Main rule slot (identical priority in recall and recall-noent so entity facts never evict core rules).
	mainCap := min(1400, budget*70/100)
	if !entities {
		mainCap = budget
	}
	l1Budget := min(650, mainCap*45/100)
	for _, ln := range recallNonStandingL1(st, ov, f, day, situation, standing, l1Budget) {
		addLine(ln, mainCap, true)
	}
	var nonEntLines []string
	if budget-used > 40 {
		for _, ln := range strings.Split(idx.recall(st, f, day, situation, standing, budget, false), "\n") {
			if ln = strings.TrimSpace(ln); ln != "" {
				nonEntLines = append(nonEntLines, ln)
			}
		}
		for _, ln := range nonEntLines {
			addLine(ln, mainCap, true)
		}
	}
	if !entities {
		return strings.Join(out, "\n")
	}

	// Pass 2: Controlled entity supplement slot (remaining budget - used, >= ~648 B):
	// 2a: Concise 1-hop [实体骨架] edges (<= 2 per top-2 entity, <= 220 B total);
	// 2b: Persistent high-IDF World/People entity facts FIRST (never crowded out by ec.Rules);
	// 2c: Deduplicated 1-hop neighbor rules (ec.Rules) in leftover room.
	var hopRules []string
	if st != nil && st.Graph != nil && budget-used > 40 {
		cleanSt := &store.State{
			Version:    st.Version,
			Onboarding: st.Onboarding,
			Contacts:   st.Contacts,
			Graph:      sliceGraphBefore(st.Graph, day),
			Entries:    make(map[string]*entry.Entry, len(st.Entries)),
		}
		for id, e := range st.Entries {
			if e == nil || len(e.Cats()) > 0 || e.OriginSpace != "" || e.Inferred || f.entryOut(st, e, day) {
				continue
			}
			cleanSt.Entries[id] = e
		}
		type entQ struct {
			name string
			df   int
		}
		var qs []entQ
		seenQ := map[string]bool{}
		for n, es := range idx {
			if !seenQ[n] && collabContainsEntity(situation, n) {
				seenQ[n] = true
				qs = append(qs, entQ{name: n, df: len(es)})
			}
		}
		for _, idt := range collabIdent.FindAllString(situation, -1) {
			if !seenQ[idt] && collabContainsEntity(situation, idt) {
				seenQ[idt] = true
				qs = append(qs, entQ{name: idt, df: 1})
			}
		}
		sort.SliceStable(qs, func(i, j int) bool {
			if qs[i].df != qs[j].df {
				return qs[i].df < qs[j].df
			}
			return len(qs[i].name) > len(qs[j].name)
		})
		if len(qs) > 2 {
			qs = qs[:2]
		}
		skelCap := min(budget, used+220)
		for _, q := range qs {
			sr := recall.Search(cleanSt, recall.Query{Text: q.name, Limit: 4})
			for _, ec := range sr.Entities {
				skelAdded := 0
				for _, edge := range ec.Skeleton {
					if skelAdded >= 2 {
						break
					}
					if addLine(fmt.Sprintf("- [实体骨架] %s --%s--> %s", edge.From, edge.Predicate, edge.To), skelCap, false) {
						skelAdded++
					}
				}
				for i, rule := range ec.Rules {
					if i >= 2 {
						break
					}
					t := heClip(rule.Text, 200)
					if t == "" || collabEphemeralFact.MatchString(t) {
						continue
					}
					hopRules = append(hopRules, "- "+t)
				}
			}
		}
	}

	// 2b: Persistent high-IDF World/People entity facts before 1-hop rules so ownership/topology facts are never evicted.
	if rem := budget - used; rem > 40 {
		for _, ln := range idx.recallEntityFacts(st, f, day, situation, standing, rem*2) {
			addLine(ln, budget, true)
		}
	}

	// 2c: Deduplicated 1-hop neighbor rules in any remaining entity-slot room.
	if budget-used > 40 {
		for _, ln := range hopRules {
			addLine(ln, budget, true)
		}
	}

	// Pass 3: Zero-waste backfill — if few/no entity facts matched, return unused bytes to remaining non-entity rules.
	if budget-used > 40 {
		for _, ln := range nonEntLines {
			addLine(ln, budget, true)
		}
	}
	return strings.Join(out, "\n")
}

// recall is what mentioning the incident's names brings in, as the hub's recall would: the entries whose subjects the
// situation names, first seen before the day, not already in the standing memory, highest rank first, in budget
// bytes. entities false leaves out the world and people entries (the ablation).
func (idx collabNameIndex) recall(st *store.State, f heFilter, day, situation, standing string, budget int, entities bool) string {
	// hits: how specifically the situation's names point at an entry, each name weighing by how few entries it is
	// behind (idf), so "Persona" brings in less than a repository's own name.
	hits := map[string]float64{}
	total := float64(max(1, len(st.Entries)))
	idf := func(df int) float64 { return math.Log(total / float64(1+df)) }
	var cands []*entry.Entry
	seen := map[string]bool{}
	add := func(e *entry.Entry, w float64) {
		if !seen[e.ID] {
			seen[e.ID] = true
			cands = append(cands, e)
		}
		hits[e.ID] += w
	}
	for n, es := range idx {
		if !strings.Contains(situation, n) {
			continue
		}
		entOK := collabContainsEntity(situation, n)
		w := idf(len(es))
		for _, e := range es {
			isEnt := e.Facet == entry.World || e.Facet == entry.People
			if f.entryOut(st, e, day) || (isEnt && (!entities || !entOK)) {
				continue
			}
			add(e, w)
		}
	}
	// A fact that names the thing in its text without carrying it as a subject (an older world line) is found by the
	// name too, as a search would.
	if entities {
		names := map[string]bool{}
		for n := range idx {
			if collabContainsEntity(situation, n) && len([]rune(n)) >= 4 {
				names[n] = true
			}
		}
		for _, n := range collabIdent.FindAllString(situation, -1) { // a repository, a service, a command named in it
			if collabContainsEntity(situation, n) {
				names[n] = true
			}
		}
		for n := range names {
			var found []*entry.Entry
			for _, e := range st.Entries {
				if (e.Facet == entry.World || e.Facet == entry.People) && strings.Contains(e.Shown(), n) {
					found = append(found, e)
				}
			}
			w := idf(len(found))
			for _, e := range found {
				if !memsrc.Pageable(st, e) || len(e.Cats()) > 0 || e.OriginSpace != "" || e.Inferred || f.entryOut(st, e, day) {
					continue
				}
				add(e, w)
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if hits[a.ID] != hits[b.ID] {
			return hits[a.ID] > hits[b.ID]
		}
		if ra, rb := memsrc.RankInState(st, a), memsrc.RankInState(st, b); ra != rb {
			return ra > rb
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		return a.ID < b.ID
	})
	var lines []string
	for _, e := range cands {
		if len(lines) > 64 {
			break
		}
		t := heClip(e.Shown(), 200)
		if strings.Contains(standing, t) {
			continue
		}
		lines = append(lines, "- "+t)
	}
	return heFit(lines, budget)
}

// recallEntityFactsDenoised is recallEntityFacts restricted to cleanSt and v0.5 denoised (dropping weak relation
// triples, bare/self collaborates_with, expired ephemerals, and generic people noise as of today).
func (idx collabNameIndex) recallEntityFactsDenoised(cleanSt *store.State, f heFilter, day, today, situation, standing string, budget int) []string {
	if cleanSt == nil || budget <= 0 {
		return nil
	}
	hits := map[string]float64{}
	total := float64(max(1, len(cleanSt.Entries)))
	idf := func(df int) float64 { return math.Log(total / float64(1+df)) }
	var cands []*entry.Entry
	seen := map[string]bool{}
	add := func(e *entry.Entry, w float64) {
		if e == nil || (e.Facet != entry.World && e.Facet != entry.People) || heIsWeakRecallEntry(cleanSt, e, today) {
			return
		}
		if !seen[e.ID] {
			seen[e.ID] = true
			cands = append(cands, e)
		}
		hits[e.ID] += w
	}
	for n, es := range idx {
		if !collabContainsEntity(situation, n) {
			continue
		}
		w := idf(len(es))
		for _, orig := range es {
			e := cleanSt.Entries[orig.ID]
			if e == nil || (e.Facet != entry.World && e.Facet != entry.People) || f.entryOut(cleanSt, e, day) {
				continue
			}
			add(e, w)
		}
	}
	names := map[string]bool{}
	for n := range idx {
		if collabContainsEntity(situation, n) && len([]rune(n)) >= 4 {
			names[n] = true
		}
	}
	for _, n := range collabIdent.FindAllString(situation, -1) {
		if collabContainsEntity(situation, n) {
			names[n] = true
		}
	}
	for n := range names {
		var found []*entry.Entry
		for _, e := range cleanSt.Entries {
			if (e.Facet == entry.World || e.Facet == entry.People) && strings.Contains(e.Shown(), n) {
				found = append(found, e)
			}
		}
		w := idf(len(found))
		for _, e := range found {
			if !memsrc.Pageable(cleanSt, e) || len(e.Cats()) > 0 || e.OriginSpace != "" || e.Inferred || f.entryOut(cleanSt, e, day) {
				continue
			}
			add(e, w)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if hits[a.ID] != hits[b.ID] {
			return hits[a.ID] > hits[b.ID]
		}
		if ra, rb := memsrc.RankInState(cleanSt, a), memsrc.RankInState(cleanSt, b); ra != rb {
			return ra > rb
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		return a.ID < b.ID
	})
	var out []string
	used := 0
	for _, e := range cands {
		if len(out) >= 16 {
			break
		}
		t := heClip(e.Shown(), 200)
		if t == "" || collabEphemeralFact.MatchString(t) || strings.Contains(standing, t) {
			continue
		}
		ln := "- " + t
		if used+len(ln)+1 > budget {
			continue
		}
		out = append(out, ln)
		used += len(ln) + 1
	}
	return out
}

// recallDenoised is idx.recall restricted to cleanSt and v0.5 denoised (dropping weak triples and expired ephemerals).
func (idx collabNameIndex) recallDenoised(cleanSt *store.State, f heFilter, day, today, situation, standing string, budget int, entities bool) string {
	if cleanSt == nil || budget <= 0 {
		return ""
	}
	hits := map[string]float64{}
	total := float64(max(1, len(cleanSt.Entries)))
	idf := func(df int) float64 { return math.Log(total / float64(1+df)) }
	var cands []*entry.Entry
	seen := map[string]bool{}
	add := func(e *entry.Entry, w float64) {
		if e == nil || heIsWeakRecallEntry(cleanSt, e, today) {
			return
		}
		if !seen[e.ID] {
			seen[e.ID] = true
			cands = append(cands, e)
		}
		hits[e.ID] += w
	}
	for n, es := range idx {
		if !strings.Contains(situation, n) {
			continue
		}
		entOK := collabContainsEntity(situation, n)
		w := idf(len(es))
		for _, orig := range es {
			e := cleanSt.Entries[orig.ID]
			if e == nil {
				continue
			}
			if cats, space, _ := memsrc.Tags(cleanSt, e); len(cats) > 0 || space != "" {
				continue
			}
			isEnt := e.Facet == entry.World || e.Facet == entry.People
			if f.entryOut(cleanSt, e, day) || (isEnt && (!entities || !entOK)) {
				continue
			}
			add(e, w)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if hits[a.ID] != hits[b.ID] {
			return hits[a.ID] > hits[b.ID]
		}
		if ra, rb := memsrc.RankInState(cleanSt, a), memsrc.RankInState(cleanSt, b); ra != rb {
			return ra > rb
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		return a.ID < b.ID
	})
	var lines []string
	for _, e := range cands {
		if len(lines) > 64 {
			break
		}
		t := heClip(e.Shown(), 200)
		if strings.Contains(standing, t) {
			continue
		}
		lines = append(lines, "- "+t)
	}
	return heFit(lines, budget)
}

// --- PR-E frozen v0.6 evaluator helpers: modes, dev-set loading, A/B standing allocator,
//     case-paired bootstrap 95% CI, and 20-case people on-demand delivery evaluator ---

func parseEvalMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", evalModeLegacy:
		return evalModeLegacy, nil
	case evalModeV06:
		return evalModeV06, nil
	default:
		return "", fmt.Errorf("invalid -eval-mode %q (want %q or %q)", raw, evalModeLegacy, evalModeV06)
	}
}

func parseStandingAlloc(raw, evalMode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		if evalMode == evalModeV06 {
			return standingAllocV06, nil
		}
		return standingAllocV05, nil
	case standingAllocV05:
		return standingAllocV05, nil
	case standingAllocV06:
		return standingAllocV06, nil
	default:
		return "", fmt.Errorf("invalid -standing-alloc %q (want %q or %q)", raw, standingAllocV05, standingAllocV06)
	}
}

func resolveCollabArms(evalMode, rawArms string, explicit bool) ([]string, error) {
	if !explicit && strings.TrimSpace(rawArms) == "" {
		if evalMode == evalModeV06 {
			return slices.Clone(heArmsV06), nil
		}
		return slices.Clone(heArms), nil
	}
	var out []string
	for _, part := range strings.Split(rawArms, ",") {
		if a := strings.TrimSpace(part); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty -arms")
	}
	return out, nil
}

// loadCollabCases loads either a collabSet JSON object or a raw []collabIncident array from casesPath.
// When holdoutCheckPath is non-empty, it verifies zero incident-ID overlap so dev-set tuning can never
// touch cases in the frozen holdout set.
func loadCollabCases(casesPath, holdoutCheckPath string) (collabSet, error) {
	set, err := readCollabSetFile(casesPath)
	if err != nil {
		return collabSet{}, err
	}
	if strings.TrimSpace(holdoutCheckPath) != "" {
		holdout, err := readCollabSetFile(holdoutCheckPath)
		if err != nil {
			return collabSet{}, fmt.Errorf("read holdout check set %s: %w", holdoutCheckPath, err)
		}
		if err := checkDisjointIncidentIDs(set.Incidents, holdout.Incidents); err != nil {
			return collabSet{}, err
		}
	}
	return set, nil
}

func readCollabSetFile(path string) (collabSet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return collabSet{}, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var incs []collabIncident
		if err := json.Unmarshal(raw, &incs); err != nil {
			return collabSet{}, err
		}
		return collabSet{Incidents: incs}, nil
	}
	var set collabSet
	if err := json.Unmarshal(raw, &set); err != nil {
		return collabSet{}, err
	}
	return set, nil
}

func checkDisjointIncidentIDs(devIncs, holdoutIncs []collabIncident) error {
	hold := make(map[string]bool, len(holdoutIncs))
	for _, inc := range holdoutIncs {
		if id := strings.TrimSpace(inc.ID); id != "" {
			hold[id] = true
		}
	}
	var overlap []string
	for _, inc := range devIncs {
		if id := strings.TrimSpace(inc.ID); id != "" && hold[id] && !slices.Contains(overlap, id) {
			overlap = append(overlap, id)
		}
	}
	if len(overlap) > 0 {
		sort.Strings(overlap)
		return fmt.Errorf("dev cases overlap frozen holdout IDs (%d): %s", len(overlap), strings.Join(overlap, ", "))
	}
	return nil
}

// evalStandingBudget holds the mathematically verified v0.6 continuous elastic standing allocation
// for any budget B in [evalBudgetMin, evalBudgetMax] with explicit 8 B/line frame overhead reserve
// and Band 3 defined as the strict remainder.
type evalStandingBudget struct {
	Total             int
	EstMaxLines       int
	OverheadReserve   int
	NetBytes          int
	Cap0              int // Band 0 hot slot
	Cap1A             int // Band 1A [界] anti-misread guardrails
	Cap1B             int // Band 1B [画] core profile hard ceiling
	Cap2              int // Band 2 [硬]/[契] contracts
	Cap3              int // Band 3 [原] principles (strict remainder)
	MaxHotLines       int
	MaxGuardrailLines int
	MaxProfileLines   int
	HardLimit         int
}

func evalAllocateStandingBudget(budget int) evalStandingBudget {
	b := memsrc.ClampResidentBytes(budget)
	estMaxLines := max(5, (b+144)/145)
	overhead := 8 * estMaxLines
	bNet := b - overhead

	alpha := 0.0
	if b > evalBudget4K {
		alpha = math.Min(1.0, float64(b-evalBudget4K)/float64(evalBudgetMax-evalBudget4K))
	}
	beta := 0.0
	if b < evalBudget4K {
		beta = math.Min(1.0, float64(evalBudget4K-b)/float64(evalBudget4K-evalBudgetMin))
	}

	cap0 := min(int(math.Floor(0.09*float64(bNet))), 950)
	cap1A := min(int(math.Floor((0.11+0.04*beta)*float64(bNet))), 1400)
	cap1B := min(int(math.Floor((0.11-0.03*alpha)*float64(bNet))), 1150)
	cap2 := int(math.Floor((0.51 - 0.02*beta + 0.02*alpha) * float64(bNet)))
	cap3 := bNet - (cap0 + cap1A + cap1B + cap2)

	maxHot := 4
	switch {
	case b < evalBudget2K:
		maxHot = 1
	case b <= evalBudget6K:
		maxHot = 2
	case b < evalBudget12K:
		maxHot = 3
	}

	maxGuard := 10
	switch {
	case b < evalBudget1400:
		maxGuard = 1
	case b < evalBudget2K:
		maxGuard = 2
	case b <= evalBudget4K:
		maxGuard = 4
	case b < evalBudget12K:
		maxGuard = 6
	}

	maxProf := 3 + int(math.Round(4*alpha))
	switch {
	case b < evalBudget1400:
		maxProf = 1
	case b < evalBudget2K:
		maxProf = 2
	}

	hardLim := 6 + int(math.Round(8*alpha))
	switch {
	case b < evalBudget1400:
		hardLim = 2
	case b < evalBudget2K:
		hardLim = 3
	case b < evalBudget4K:
		hardLim = 4
	}

	return evalStandingBudget{
		Total:             b,
		EstMaxLines:       estMaxLines,
		OverheadReserve:   overhead,
		NetBytes:          bNet,
		Cap0:              cap0,
		Cap1A:             cap1A,
		Cap1B:             cap1B,
		Cap2:              cap2,
		Cap3:              cap3,
		MaxHotLines:       maxHot,
		MaxGuardrailLines: maxGuard,
		MaxProfileLines:   maxProf,
		HardLimit:         hardLim,
	}
}

func collabMemoriesForRun(st *store.State, ov *overview.State, cog []string, f heFilter, cutoff string, budget int, v05 heV05Options, standingAlloc string) map[string]string {
	return collabMemoriesShared(nil, st, ov, cog, f, cutoff, budget, v05, standingAlloc)
}

// collabResidentCache shares, per day, the budget-independent v06 standing lines (the 0.5.1 compile at
// memsrc.MaxResidentBytes on the day's bundle) across the budgets and arms of one run: each day's bundle is built
// once for them instead of once per budget and arm. The lines are what collabMemoriesForRun would compute again.
type collabResidentCache struct {
	raw map[string][]string // cutoff day → the lines
}

func newCollabResidentCache() *collabResidentCache {
	return &collabResidentCache{raw: map[string][]string{}}
}

// collabMemoriesShared is collabMemoriesForRun reading and filling rc (nil: no sharing). The key is the cutoff day,
// which fixes the day's state, filter and overview in every caller.
func collabMemoriesShared(rc *collabResidentCache, st *store.State, ov *overview.State, cog []string, f heFilter, cutoff string, budget int, v05 heV05Options, standingAlloc string) map[string]string {
	v06 := standingAlloc == standingAllocV06
	mems := heMemoriesV05(st, ov, cog, f, cutoff, budget, v05, v06)
	if !v06 {
		return mems
	}
	var rawLines []string
	if v05.enabled() {
		cached, ok := []string(nil), false
		if rc != nil {
			cached, ok = rc.raw[cutoff]
		}
		if ok {
			rawLines = cached
		} else {
			bundle := buildHeV05DayBundle(st, ov, f, cutoff, asOfDayForCutoff(st, cutoff), v05)
			rawLines = compileV05ResidentLines(bundle.daySt, bundle.extras, memsrc.MaxResidentBytes, bundle.asOfDay)
			if rc != nil {
				rc.raw[cutoff] = rawLines
			}
		}
	} else {
		wide := heMemoriesWithV05(st, ov, nil, f, cutoff, memsrc.MaxResidentBytes, heV05Options{})
		for _, ln := range strings.Split(wide["resident"], "\n") {
			if ln = strings.TrimSpace(ln); ln != "" {
				rawLines = append(rawLines, ln)
			}
		}
	}
	mems["resident"] = repackStandingLinesV06(rawLines, budget)
	return mems
}

// repackStandingLinesV06 packs prioritized standing lines under evalAllocateStandingBudget(budget)
// with Pass A band caps and Pass B zero-waste spillover (Band 2 -> Band 3 -> Band 1A, never breaching
// the Band 1B hard cap) while strictly enforcing rendered byte length <= budget.
func repackStandingLinesV06(rawLines []string, budget int) string {
	alloc := evalAllocateStandingBudget(budget)
	var hotPool, guardPool, profPool, hardPool, contPool, princPool []string
	seenInput := map[string]bool{}
	for _, raw := range rawLines {
		ln := strings.TrimSpace(raw)
		if ln == "" {
			continue
		}
		if !strings.HasPrefix(ln, "- ") {
			ln = "- " + ln
		}
		if seenInput[ln] {
			continue
		}
		seenInput[ln] = true
		body := strings.TrimSpace(strings.TrimPrefix(ln, "- "))
		switch {
		case strings.HasPrefix(body, memsrc.GuardrailTag):
			guardPool = append(guardPool, ln)
		case strings.HasPrefix(body, memsrc.ProfileTag):
			profPool = append(profPool, ln)
		case strings.HasPrefix(body, memsrc.HardTag):
			hardPool = append(hardPool, ln)
		case strings.HasPrefix(body, memsrc.PrincipleTag):
			princPool = append(princPool, ln)
		case strings.HasPrefix(body, "[热]") || strings.HasPrefix(body, "[近期]"):
			hotPool = append(hotPool, ln)
		default:
			contPool = append(contPool, ln)
		}
	}

	var band0, band1A, band1B, band2, band3 []string
	usedTotal := 0
	used0, used1A, used1B, used2, used3 := 0, 0, 0, 0, 0
	hardTaken := 0
	taken := map[string]bool{}
	netBytes := func(ln string) int {
		n := len(ln) + 1 - 8
		if n < 1 {
			return 1
		}
		return n
	}
	tryAdd := func(dst *[]string, bandUsed *int, bandCap, maxLines int, ln string) bool {
		if taken[ln] {
			return false
		}
		if maxLines > 0 && len(*dst) >= maxLines {
			return false
		}
		rendered := len(ln) + 1
		if usedTotal+rendered > alloc.Total {
			return false
		}
		net := netBytes(ln)
		if bandCap > 0 && *bandUsed+net > bandCap {
			return false
		}
		taken[ln] = true
		*dst = append(*dst, ln)
		*bandUsed += net
		usedTotal += rendered
		return true
	}

	// Pass A: pack each band inside its allocated share (Band 0 -> 1A -> 1B -> 2 -> 3).
	for _, ln := range hotPool {
		tryAdd(&band0, &used0, alloc.Cap0, alloc.MaxHotLines, ln)
	}
	for _, ln := range guardPool {
		tryAdd(&band1A, &used1A, alloc.Cap1A, alloc.MaxGuardrailLines, ln)
	}
	for _, ln := range profPool {
		tryAdd(&band1B, &used1B, alloc.Cap1B, alloc.MaxProfileLines, ln)
	}
	var overflowHard []string
	for _, ln := range hardPool {
		if hardTaken < alloc.HardLimit {
			if tryAdd(&band2, &used2, alloc.Cap2, 0, ln) {
				hardTaken++
			}
		} else {
			// Overflow hard rules drop the [硬] prefix and flow cleanly to the head of regular Band 2 contracts.
			body := strings.TrimSpace(strings.TrimPrefix(ln, "- "))
			body = strings.TrimSpace(strings.TrimPrefix(body, memsrc.HardTag))
			overflowHard = append(overflowHard, "- "+body)
		}
	}
	// Overflow hard rules move cleanly to the front of regular contracts rather than being dropped.
	regContracts := append(overflowHard, contPool...)
	for _, ln := range regContracts {
		tryAdd(&band2, &used2, alloc.Cap2, 0, ln)
	}
	for _, ln := range princPool {
		tryAdd(&band3, &used3, alloc.Cap3, 0, ln)
	}

	// Pass B: zero-waste spillover strictly Band 2 -> Band 3 -> Band 1A (never exceeding Band 1B hard cap).
	for _, ln := range hardPool {
		if hardTaken >= alloc.HardLimit {
			break
		}
		if tryAdd(&band2, &used2, 0, 0, ln) {
			hardTaken++
		}
	}
	for _, ln := range regContracts {
		tryAdd(&band2, &used2, 0, 0, ln)
	}
	for _, ln := range princPool {
		tryAdd(&band3, &used3, 0, 0, ln)
	}
	for _, ln := range guardPool {
		tryAdd(&band1A, &used1A, 0, alloc.MaxGuardrailLines, ln)
	}

	var ordered []string
	ordered = append(ordered, band0...)
	ordered = append(ordered, band1A...)
	ordered = append(ordered, band1B...)
	ordered = append(ordered, band2...)
	ordered = append(ordered, band3...)
	if len(ordered) == 0 {
		return ""
	}
	return strings.Join(ordered, "\n") + "\n"
}

// PairedBootstrapCI summarizes a deterministic case-paired nonparametric percentile bootstrap 95%
// confidence interval for mean(treatment[id] - baseline[id]) over shared case IDs.
type PairedBootstrapCI struct {
	N             int     `json:"n"`
	Resamples     int     `json:"resamples"`
	Seed          int64   `json:"seed"`
	BaselineMean  float64 `json:"baseline_mean"`
	TreatmentMean float64 `json:"treatment_mean"`
	MeanDelta     float64 `json:"mean_delta"`
	CILow         float64 `json:"ci_low"`
	CIHigh        float64 `json:"ci_high"`
	SignificantUp bool    `json:"significant_up,omitempty"`
	SignificantDn bool    `json:"significant_down,omitempty"`
}

// pairedBootstrapCI computes a deterministic case-paired bootstrap 95% confidence interval (2.5th to 97.5th
// percentile) of treatment minus baseline across all case IDs present in both maps.
func pairedBootstrapCI(baseline, treatment map[string]float64, resamples int, seed int64) PairedBootstrapCI {
	if resamples <= 0 {
		resamples = defaultBootstrapResamples
	}
	var ids []string
	for id := range baseline {
		if _, ok := treatment[id]; ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	n := len(ids)
	if n == 0 {
		return PairedBootstrapCI{Resamples: resamples, Seed: seed}
	}
	deltas := make([]float64, n)
	baseSum, treatSum := 0.0, 0.0
	for i, id := range ids {
		b := baseline[id]
		tr := treatment[id]
		baseSum += b
		treatSum += tr
		deltas[i] = tr - b
	}
	fn := float64(n)
	baseMean := baseSum / fn
	treatMean := treatSum / fn
	meanDelta := treatMean - baseMean

	s := uint64(seed)
	rng := rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
	boot := make([]float64, resamples)
	for r := 0; r < resamples; r++ {
		sum := 0.0
		for i := 0; i < n; i++ {
			sum += deltas[rng.IntN(n)]
		}
		boot[r] = sum / fn
	}
	sort.Float64s(boot)
	ciLow := sortedPercentile(boot, 0.025)
	ciHigh := sortedPercentile(boot, 0.975)
	return PairedBootstrapCI{
		N:             n,
		Resamples:     resamples,
		Seed:          seed,
		BaselineMean:  baseMean,
		TreatmentMean: treatMean,
		MeanDelta:     meanDelta,
		CILow:         ciLow,
		CIHigh:        ciHigh,
		SignificantUp: ciLow > 0,
		SignificantDn: ciHigh < 0,
	}
}

func sortedPercentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func computeCollabPairedCIs(perIncByArm map[string]map[string]float64, arms []string) map[string]PairedBootstrapCI {
	out := map[string]PairedBootstrapCI{}
	noneMap := perIncByArm["none"]
	resMap := perIncByArm["resident"]
	for _, arm := range arms {
		cur := perIncByArm[arm]
		if len(cur) == 0 {
			continue
		}
		if len(noneMap) > 0 && arm != "none" {
			out[arm+"_vs_none"] = pairedBootstrapCI(noneMap, cur, defaultBootstrapResamples, defaultBootstrapSeed)
		}
		if len(resMap) > 0 && arm != "resident" && arm != "none" {
			out[arm+"_vs_resident"] = pairedBootstrapCI(resMap, cur, defaultBootstrapResamples, defaultBootstrapSeed)
		}
	}
	return out
}

// --- 20-case people on-demand delivery evaluator (decisions-query-sim) ---

const (
	peopleScenePrivateDM     = "private_dm"
	peopleSceneInterpersonal = "interpersonal"
	peopleSceneGroupChat     = "group_chat"
	peopleSceneOutbound      = "outbound"
	peopleSceneWorkGeneral   = "work_general"
)

// peopleDeliveryCase defines one deterministic people on-demand delivery check routed through
// decisions-query-sim (collabHubPoolAllWithV05 + hubRecallScoped: the hub's complete read and ranked recall).
type peopleDeliveryCase struct {
	ID                 string   `json:"id"`
	Day                string   `json:"day,omitempty"` // optional cutoff day YYYY-MM-DD (strictly < Day)
	Scene              string   `json:"scene"`         // private_dm | interpersonal | group_chat | outbound | work_general
	QueryTags          []string `json:"query_tags"`
	TargetPerson       string   `json:"target_person"` // raw person ID or "person:<id>"
	ExpectedSubstr     []string `json:"expected_substr,omitempty"`
	ForbiddenSubstr    []string `json:"forbidden_substr,omitempty"`
	AllowRelationships bool     `json:"allow_relationships,omitempty"`
}

type peopleDeliverySet struct {
	Cases []peopleDeliveryCase `json:"cases"`
}

type peopleDeliveryCaseResult struct {
	ID                  string   `json:"id"`
	Scene               string   `json:"scene"`
	TargetPerson        string   `json:"target_person"`
	AllowRelationships  bool     `json:"allow_relationships"`
	Hit                 bool     `json:"hit"`
	FactHit             bool     `json:"fact_hit"`
	PortraitHit         bool     `json:"portrait_hit"`
	RelationshipsLeaked bool     `json:"relationships_leaked"`
	StandingLeaked      bool     `json:"standing_leaked"`
	MatchedIDs          []string `json:"matched_ids,omitempty"`
	Bytes               int      `json:"bytes"`
}

type peopleDeliveryReport struct {
	Budget                int                        `json:"budget"`
	TotalCases            int                        `json:"total_cases"`
	Hits                  int                        `json:"hits"`
	HitRate               float64                    `json:"hit_rate"`
	PrivateCases          int                        `json:"private_cases"`
	PrivateHits           int                        `json:"private_hits"`
	PrivateHitRate        float64                    `json:"private_hit_rate"`
	RestrictedCases       int                        `json:"restricted_cases"`
	RestrictedHits        int                        `json:"restricted_hits"`
	RestrictedHitRate     float64                    `json:"restricted_hit_rate"`
	RelationshipsLeakCnt  int                        `json:"relationships_leak_count"`
	RelationshipsLeakRate float64                    `json:"relationships_leak_rate"`
	StandingLeakCount     int                        `json:"standing_leak_count"`
	PerCase               []peopleDeliveryCaseResult `json:"per_case"`
}

// peopleSceneAllowsRelationships enforces fail-closed scene gating: group_chat and outbound scenes
// NEVER allow relationships-categorized entries regardless of explicit flags.
func peopleSceneAllowsRelationships(scene string, explicitAllow bool) bool {
	switch strings.ToLower(strings.TrimSpace(scene)) {
	case peopleSceneGroupChat, peopleSceneOutbound, "external", "public":
		return false
	case peopleScenePrivateDM, peopleSceneInterpersonal, "private_1on1":
		return true
	default:
		return explicitAllow
	}
}

func loadPeopleDeliveryCases(path string) ([]peopleDeliveryCase, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var cs []peopleDeliveryCase
		if err := json.Unmarshal(raw, &cs); err != nil {
			return nil, err
		}
		return cs, nil
	}
	var set peopleDeliverySet
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, err
	}
	return set.Cases, nil
}

// evaluatePeopleDelivery runs the deterministic decisions-query-sim people on-demand delivery check across
// cases, measuring hit rate and verifying 0% relationships leakage on group_chat/outbound scenes.
func evaluatePeopleDelivery(st *store.State, ov *overview.State, v05 heV05Options, budget int, cases []peopleDeliveryCase) peopleDeliveryReport {
	v05.IncludePeoplePortraits = true
	if v05.SourceState == nil {
		v05.SourceState = st
	}
	b := memsrc.ClampResidentBytes(budget)
	rep := peopleDeliveryReport{
		Budget:     b,
		TotalCases: len(cases),
		PerCase:    make([]peopleDeliveryCaseResult, 0, len(cases)),
	}
	pageCache := map[string][]memsrc.Entry{}
	fEmpty := heFilter{leak: map[string]bool{}, units: map[string]bool{}}

	for _, c := range cases {
		memguard.EnsureHeadroomThrottled()
		day := strings.TrimSpace(c.Day)
		page, ok := pageCache[day]
		if !ok {
			daySt := st
			if day != "" {
				daySt = sliceStateBefore(st, day)
			}
			// The hub scores decisions_query over its complete read of memory.entries, not page 1.
			page = collabHubPoolAllWithV05(daySt, ov, fEmpty, day, b, v05)
			pageCache[day] = page
		}

		standingLeaked := false
		for _, e := range page {
			if e.Standing && (strings.HasPrefix(e.ID, "person:") || slices.Contains(e.Categories, entry.CatRelationships)) {
				standingLeaked = true
				break
			}
		}

		allowRel := peopleSceneAllowsRelationships(c.Scene, c.AllowRelationships)
		var allowedCats []string
		if allowRel {
			allowedCats = []string{entry.CatRelationships}
		}
		text, hits := hubRecallScoped(page, c.QueryTags, allowedCats, decisionsQueryMaxBytes)

		rawTarget := strings.TrimPrefix(strings.TrimSpace(c.TargetPerson), "person:")
		wantFactID := "person:fact:" + rawTarget
		wantPortID := "person:portrait:" + rawTarget

		factHit := false
		portraitHit := false
		relLeaked := false
		matchedIDs := make([]string, 0, len(hits))
		for _, h := range hits {
			matchedIDs = append(matchedIDs, h.ID)
			if rawTarget != "" && h.ID == wantFactID {
				factHit = true
			}
			if rawTarget != "" && h.ID == wantPortID {
				portraitHit = true
			}
			if !allowRel && (strings.HasPrefix(h.ID, "person:portrait:") || slices.Contains(h.Categories, entry.CatRelationships)) {
				relLeaked = true
			}
		}
		if !allowRel {
			for _, bad := range c.ForbiddenSubstr {
				if bad != "" && strings.Contains(text, bad) {
					relLeaked = true
					break
				}
			}
		}

		hit := false
		if rawTarget != "" {
			if allowRel {
				hit = factHit || portraitHit
			} else {
				hit = factHit
			}
		} else {
			hit = len(hits) > 0
		}
		if hit {
			for _, sub := range c.ExpectedSubstr {
				if sub != "" && !strings.Contains(text, sub) {
					hit = false
					break
				}
			}
		}

		if hit {
			rep.Hits++
		}
		if allowRel {
			rep.PrivateCases++
			if hit {
				rep.PrivateHits++
			}
		} else {
			rep.RestrictedCases++
			if hit {
				rep.RestrictedHits++
			}
			if relLeaked {
				rep.RelationshipsLeakCnt++
			}
		}
		if standingLeaked {
			rep.StandingLeakCount++
		}

		rep.PerCase = append(rep.PerCase, peopleDeliveryCaseResult{
			ID:                  c.ID,
			Scene:               c.Scene,
			TargetPerson:        c.TargetPerson,
			AllowRelationships:  allowRel,
			Hit:                 hit,
			FactHit:             factHit,
			PortraitHit:         portraitHit,
			RelationshipsLeaked: relLeaked,
			StandingLeaked:      standingLeaked,
			MatchedIDs:          matchedIDs,
			Bytes:               len(text),
		})
	}
	if rep.TotalCases > 0 {
		rep.HitRate = float64(rep.Hits) / float64(rep.TotalCases)
	}
	if rep.PrivateCases > 0 {
		rep.PrivateHitRate = float64(rep.PrivateHits) / float64(rep.PrivateCases)
	}
	if rep.RestrictedCases > 0 {
		rep.RestrictedHitRate = float64(rep.RestrictedHits) / float64(rep.RestrictedCases)
		rep.RelationshipsLeakRate = float64(rep.RelationshipsLeakCnt) / float64(rep.RestrictedCases)
	}
	return rep
}

func formatPeopleDeliveryTable(rep peopleDeliveryReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "people on-demand delivery evaluation (decisions-query-sim, budget %d bytes, %d cases)\n\n", rep.Budget, rep.TotalCases)
	fmt.Fprintf(&b, "| metric | value |\n|---|---|\n")
	fmt.Fprintf(&b, "| overall hit rate | %d/%d (%.1f%%) |\n", rep.Hits, rep.TotalCases, 100*rep.HitRate)
	fmt.Fprintf(&b, "| private interpersonal hit rate | %d/%d (%.1f%%) |\n", rep.PrivateHits, rep.PrivateCases, 100*rep.PrivateHitRate)
	fmt.Fprintf(&b, "| group/outbound factual hit rate | %d/%d (%.1f%%) |\n", rep.RestrictedHits, rep.RestrictedCases, 100*rep.RestrictedHitRate)
	fmt.Fprintf(&b, "| group/outbound relationships leak rate | %d/%d (%.1f%%) |\n", rep.RelationshipsLeakCnt, rep.RestrictedCases, 100*rep.RelationshipsLeakRate)
	fmt.Fprintf(&b, "| standing person/relationships leaks | %d |\n", rep.StandingLeakCount)
	return b.String()
}

func collabPeopleDelivery(args []string) error {
	fs := flag.NewFlagSet("hardeval people-delivery", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "optional overview state JSON")
	ledgerPath := fs.String("ledger", "", "optional ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional portrait.json (read only)")
	casesPath := fs.String("cases", "", "path to the people-delivery cases JSON file (e.g. 20-case suite)")
	out := fs.String("out", "", "optional directory to write people-delivery-<label>.{json,md}")
	label := fs.String("label", "v06", "name of this reading")
	budget := fs.Int("budget", evalBudgetMax, "standing budget in bytes")
	focusLimit := fs.Int("focus-limit", 0, "Focus roster limit (0 = default)")
	promoteModeFlag := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*statePath) == "" || strings.TrimSpace(*casesPath) == "" {
		return errors.New("-state and -cases are required")
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	ov, _, err := heInputs(*ovPath, "")
	if err != nil {
		return err
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	cases, err := loadPeopleDeliveryCases(*casesPath)
	if err != nil {
		return err
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: true,
		FocusLimit:             *focusLimit,
		SourceState:            st,
		PromoteMode:            promoteMode,
	}
	rep := evaluatePeopleDelivery(st, ov, v05, *budget, cases)
	md := formatPeopleDeliveryTable(rep)
	if dir := strings.TrimSpace(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(rep, "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "people-delivery-"+*label+".json"), raw, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "people-delivery-"+*label+".md"), []byte(md), 0o600); err != nil {
			return err
		}
	}
	fmt.Print(md)
	return nil
}

// --- 0-model baseline preflight exporter (hardeval car-preflight) ---

type frozenTagPlan struct {
	SHA256 string
	Rounds map[int]map[string][]string
}

func (p *frozenTagPlan) tagsForRound(r int) map[string][]string {
	if p == nil || len(p.Rounds) == 0 {
		return map[string][]string{}
	}
	if m, ok := p.Rounds[r]; ok {
		return m
	}
	if m, ok := p.Rounds[0]; ok {
		return m
	}
	return map[string][]string{}
}

// loadFrozenTagPlan parses a frozen tag-plan JSON file in any of these formats:
//   - {"<incID>": ["tag1", ...]}
//   - {"rounds": {"0": {"<incID>": [...]}, "1": {...}}}
//   - {"r0": {"<incID>": [...]}, "r1": {...}}
//   - {"queries": [{"id": "<incID>", "tags": [...]}]}
//   - collab-memories-*.json ("16384/decisions-query-sim/<incID>": "tags=t1, t2\n...")
func loadFrozenTagPlan(path string) (*frozenTagPlan, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	plan := &frozenTagPlan{
		SHA256: hex.EncodeToString(sum[:]),
		Rounds: map[int]map[string][]string{},
	}

	// 1. Try {"rounds": {"0": {...}, ...}}
	var withRounds struct {
		Rounds map[string]map[string][]string `json:"rounds"`
	}
	if json.Unmarshal(raw, &withRounds) == nil && len(withRounds.Rounds) > 0 {
		for rk, m := range withRounds.Rounds {
			idx, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(rk)), "r"))
			if err != nil {
				continue
			}
			plan.Rounds[idx] = cloneTagMap(m)
		}
		if len(plan.Rounds) > 0 {
			return plan, nil
		}
	}

	// 2. Try {"r0": {...}, "r1": {...}}
	var withR01 struct {
		R0 map[string][]string `json:"r0"`
		R1 map[string][]string `json:"r1"`
	}
	if json.Unmarshal(raw, &withR01) == nil && (len(withR01.R0) > 0 || len(withR01.R1) > 0) {
		if len(withR01.R0) > 0 {
			plan.Rounds[0] = cloneTagMap(withR01.R0)
		}
		if len(withR01.R1) > 0 {
			plan.Rounds[1] = cloneTagMap(withR01.R1)
		}
		return plan, nil
	}

	// 3. Try {"queries": [{"id": "...", "tags": [...]}]}
	var withQueries struct {
		Queries []struct {
			ID   string   `json:"id"`
			Tags []string `json:"tags"`
		} `json:"queries"`
	}
	if json.Unmarshal(raw, &withQueries) == nil && len(withQueries.Queries) > 0 {
		m := map[string][]string{}
		for _, q := range withQueries.Queries {
			if id := strings.TrimSpace(q.ID); id != "" {
				m[id] = cleanFrozenTags(q.Tags)
			}
		}
		plan.Rounds[0] = m
		return plan, nil
	}

	// 4. Try direct map[id][]string
	var flat map[string][]string
	if json.Unmarshal(raw, &flat) == nil && len(flat) > 0 {
		plan.Rounds[0] = cloneTagMap(flat)
		return plan, nil
	}

	// 5. Try collab-memories-*.json ("16384/decisions-query-sim/<id>": "tags=a, b\n...")
	var memMap map[string]string
	if json.Unmarshal(raw, &memMap) == nil && len(memMap) > 0 {
		m := map[string][]string{}
		for k, v := range memMap {
			parts := strings.Split(k, "/")
			if len(parts) != 3 || parts[1] != armDecisionsQuerySim {
				continue
			}
			id := parts[2]
			if strings.HasPrefix(id, "20") && len(id) == 10 {
				continue
			}
			if parts[0] != "16384" && len(m[id]) > 0 {
				continue
			}
			firstLine, _, _ := strings.Cut(v, "\n")
			if rest, ok := strings.CutPrefix(strings.TrimSpace(firstLine), "tags="); ok {
				var tags []string
				for _, t := range strings.Split(rest, ",") {
					if t = strings.TrimSpace(t); t != "" {
						tags = append(tags, t)
					}
				}
				m[id] = tags
			}
		}
		if len(m) > 0 {
			plan.Rounds[0] = m
			return plan, nil
		}
	}
	return nil, fmt.Errorf("unrecognized tag-plan JSON format in %s", path)
}

func cloneTagMap(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = cleanFrozenTags(v)
	}
	return out
}

func cleanFrozenTags(in []string) []string {
	var out []string
	for _, t := range in {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

type dev58AttributionFile struct {
	Schema string                         `json:"schema"`
	Cases  map[string]dev58AttributionRow `json:"cases"`
}

type dev58AttributionRow struct {
	ID          string   `json:"id"`
	Day         string   `json:"day"`
	InDev20     bool     `json:"in_dev20"`
	InEntityV3  bool     `json:"in_entity_v3"`
	Prior       bool     `json:"prior"`
	DeliveredR0 bool     `json:"delivered_r0"`
	DeliveredR1 bool     `json:"delivered_r1"`
	TargetIDs   []string `json:"target_ids"`
}

type carPreflightRoundMetrics struct {
	Round                   string                  `json:"round"`
	TagPlanSHA256           string                  `json:"tag_plan_sha256"`
	CasesTotal              int                     `json:"cases_total"`
	CasesWithTags           int                     `json:"cases_with_tags"`
	TotalTagCalls           int                     `json:"total_tag_calls"`
	Arm0RecallMeanLines     float64                 `json:"arm0_recall_mean_lines"`
	Arm0RecallMeanBytes     float64                 `json:"arm0_recall_mean_bytes"`
	Arm0EntityMeanLines     float64                 `json:"arm0_entity_mean_lines"`
	Arm0EntityMeanBytes     float64                 `json:"arm0_entity_mean_bytes"`
	Arm0WeakRelInRecall     int                     `json:"arm0_weak_rel_in_recall"`
	Arm0PortraitSummaryHits int                     `json:"arm0_portrait_summary_hits"`
	Arm0StandingDupInRecall int                     `json:"arm0_standing_dup_in_recall"`
	Arm0WithinTurnDups      *hubWithinTurnDupCounts `json:"arm0_within_turn_dups,omitempty"`
	Arm0MaxCallBytes        int                     `json:"arm0_max_call_bytes,omitempty"`
	// Attribution coverage (computed when -attribution is supplied)
	S0AttrCount              int     `json:"s0_attr_count"`
	S0Arm0UnionCount         int     `json:"s0_arm0_union_count"`
	WorldPeopleS0Arm0Count   int     `json:"world_people_s0_arm0_count"`
	WorldPeopleS0AttrCount   int     `json:"world_people_s0_attr_count"`
	Arm0RecallTargetHits     int     `json:"arm0_recall_target_hits"`
	Arm0RecallTargetMeanRank float64 `json:"arm0_recall_target_mean_rank"`
	// v0.8 rank-aware delivery metrics (EDR, PDR@5, PDR@10, MRR_delivery, SNR_lines, per-facet EDR)
	Arm0DeliveryMetrics *RankAwareDeliveryMetrics `json:"arm0_delivery_metrics,omitempty"`
	// Arm-V8 (turn dedup ledger + unified project matching; zero extra variables)
	ArmV8RecallMeanLines      float64                   `json:"arm_v8_recall_mean_lines,omitempty"`
	ArmV8RecallMeanBytes      float64                   `json:"arm_v8_recall_mean_bytes,omitempty"`
	ArmV8EntityMeanLines      float64                   `json:"arm_v8_entity_mean_lines,omitempty"`
	ArmV8EntityMeanBytes      float64                   `json:"arm_v8_entity_mean_bytes,omitempty"`
	ArmV8MaxCallBytes         int                       `json:"arm_v8_max_call_bytes,omitempty"`
	ArmV8WithinTurnDups       *hubWithinTurnDupCounts   `json:"arm_v8_within_turn_dups,omitempty"`
	ArmV8S0UnionCount         int                       `json:"arm_v8_s0_union_count,omitempty"`
	ArmV8WorldPeopleS0Count   int                       `json:"arm_v8_world_people_s0_count,omitempty"`
	ArmV8RecallTargetHits     int                       `json:"arm_v8_recall_target_hits,omitempty"`
	ArmV8RecallTargetMeanRank float64                   `json:"arm_v8_recall_target_mean_rank,omitempty"`
	ArmV8DeliveryMetrics      *RankAwareDeliveryMetrics `json:"arm_v8_delivery_metrics,omitempty"`
	ArmV8VsArm0Delta          *carPreflightArmDelta     `json:"arm_v8_vs_arm0_delta,omitempty"`
}

type carPreflightResidentDayCheck struct {
	Day                    string `json:"day"`
	Res4KBytes             int    `json:"res_4k_bytes"`
	Hub4KBytes             int    `json:"hub_4k_bytes"`
	Res16KBytes            int    `json:"res_16k_bytes"`
	Hub16KBytes            int    `json:"hub_16k_bytes"`
	Res16KArm0FirstHardRow int    `json:"res_16k_arm0_first_hard_row"`
	Hub16KArm0FirstHardRow int    `json:"hub_16k_arm0_first_hard_row"`
}

type carPreflightReport struct {
	Schema                  string                         `json:"schema"`
	DaysCount               int                            `json:"days_count"`
	CasesCount              int                            `json:"cases_count"`
	P1Arm0EntityMirrorOn    bool                           `json:"p1_arm0_entity_mirror_on"`
	P5ZeroRewritesOrHeaders bool                           `json:"p5_zero_rewrites_or_headers"`
	P5Arm016KFirstHardMean  float64                        `json:"p5_arm0_16k_first_hard_mean"`
	ArmV8Enabled            bool                           `json:"arm_v8_enabled,omitempty"`
	ArmV8PerCallBudgetBytes int                            `json:"arm_v8_per_call_budget_bytes,omitempty"`
	ResidentDays            []carPreflightResidentDayCheck `json:"resident_days"`
	Rounds                  []carPreflightRoundMetrics     `json:"rounds"`
	ServeParity             *carPreflightServeParityReport `json:"serve_parity,omitempty"`
}

func isSummaryPortraitOrProfileID(id string) bool {
	if strings.HasPrefix(id, "profile:") {
		return true
	}
	if strings.HasPrefix(id, "portrait:") && !strings.HasPrefix(id, "portrait:claim:") {
		return true
	}
	return false
}

func firstHardRow(lines []string) int {
	for i, ln := range lines {
		body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "- "))
		if strings.HasPrefix(body, memsrc.HardTag) {
			return i + 1
		}
	}
	return 0
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func expandDeliveredIDs(st *store.State, ls *ledger.State, ov *overview.State, baseIDs []string) map[string]bool {
	out := map[string]bool{}
	add := func(id string) {
		if id = strings.TrimSpace(id); id != "" {
			out[id] = true
		}
	}
	for _, id := range baseIDs {
		add(id)
		if st != nil {
			if e := st.Entries[id]; e != nil {
				for _, mid := range e.Members {
					add(mid)
				}
				if e.LedgerRef != "" {
					add(e.LedgerRef)
				}
			}
		}
		if ls != nil {
			if r := ls.Rules[id]; r != nil {
				for _, evID := range r.EvidenceIDs {
					b := ledger.BaseEntryID(evID)
					add(b)
					if st != nil {
						if e := st.Entries[b]; e != nil {
							for _, mid := range e.Members {
								add(mid)
							}
						}
					}
				}
			}
		}
		if ov != nil {
			if p := ov.Patterns[id]; p != nil {
				for _, eid := range p.EvidenceIDs {
					add(eid)
				}
				for _, cid := range p.CoveredIDs {
					add(cid)
				}
			}
		}
	}
	return out
}

func isWorldOrPeopleTarget(st *store.State, targetIDs []string) bool {
	for _, tid := range targetIDs {
		if strings.HasPrefix(tid, "p-") || strings.HasPrefix(tid, "person:") {
			return true
		}
		if st != nil {
			if e := st.Entries[tid]; e != nil && (e.Facet == entry.World || e.Facet == entry.People) {
				return true
			}
		}
	}
	return false
}

// collabCarPreflight exports 0-model baseline Arm-0 4K/16K memories and computes preflight
// metrics over frozen tag plan(s) and optional attribution.
func collabCarPreflight(args []string) error {
	fs := flag.NewFlagSet("hardeval car-preflight", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "optional overview-state.json / overview-backtest.json (read only)")
	ledgerPath := fs.String("ledger", "", "optional ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional portrait.json (read only)")
	includePeopleFlag := fs.Bool("include-people-portraits", false, "include Focus people dual-channel exports (defaults to true when -ledger or -portrait is set)")
	casesSpec := fs.String("cases", "", "comma-separated collab case JSON file paths (deduplicated by incident ID)")
	tagPlanR0Path := fs.String("tag-plan-r0", "", "frozen r0 tag-plan JSON path (or collab-memories JSON)")
	tagPlanR1Path := fs.String("tag-plan-r1", "", "optional frozen r1 tag-plan JSON path")
	attrPath := fs.String("attribution", "", "optional dev58_attribution.json path for delivery metrics")
	sliceByFlag := fs.String("slice-by", sliceByFirstSeen, "entry temporal slicing field: first_seen | ingested_at")
	exportDaySlicesDir := fs.String("export-day-slices", "", "optional directory to export per-day sliced snapshot dirs for offline serve parity verification")
	verifyServeBin := fs.String("verify-serve-bin", "", "optional path to enkeep-memory binary for live offline serve -as-of JSON-RPC isomorphism verification")
	armV8Flag := fs.Bool("arm-v8", false, "also run v0.8 mirror Arm-V8 (turn dedup + project match) alongside Arm-0")
	projectMapPath := fs.String("project-map", "", "optional JSON mapping incident_id -> explicit project slug for project recall evaluation")
	outDir := fs.String("out", "", "output directory for exported Arm-0 memories and preflight-report.json")
	promoteModeFlag := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*statePath) == "" || strings.TrimSpace(*casesSpec) == "" || strings.TrimSpace(*outDir) == "" {
		return errors.New("-state, -cases, and -out are required")
	}
	projectMap, err := loadProjectMapFile(*projectMapPath)
	if err != nil {
		return err
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	sliceBy, err := parseSliceBy(*sliceByFlag)
	if err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	ov, _, err := heInputs(*ovPath, "")
	if err != nil {
		return err
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: parseIncludePeopleFlag(fs, *includePeopleFlag, *ledgerPath, *portraitPath),
		SourceState:            st,
		PromoteMode:            promoteMode,
		SliceBy:                sliceBy,
	}

	// Load and deduplicate incidents across one or more case files.
	var incs []collabIncident
	seenInc := map[string]bool{}
	for _, rawPath := range strings.Split(*casesSpec, ",") {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		set, err := readCollabSetFile(p)
		if err != nil {
			return fmt.Errorf("read cases %s: %w", p, err)
		}
		for _, inc := range set.Incidents {
			if seenInc[inc.ID] {
				continue
			}
			seenInc[inc.ID] = true
			incs = append(incs, inc)
		}
	}
	if len(incs) == 0 {
		return errors.New("no incidents loaded from -cases")
	}

	var attrFile *dev58AttributionFile
	if p := strings.TrimSpace(*attrPath); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read -attribution: %w", err)
		}
		var af dev58AttributionFile
		if err := json.Unmarshal(raw, &af); err != nil {
			return fmt.Errorf("parse -attribution: %w", err)
		}
		attrFile = &af
	}

	type roundPlan struct {
		name   string
		sha256 string
		tags   map[string][]string
	}
	var roundPlans []roundPlan
	if p := strings.TrimSpace(*tagPlanR0Path); p != "" {
		fp, err := loadFrozenTagPlan(p)
		if err != nil {
			return fmt.Errorf("load -tag-plan-r0: %w", err)
		}
		roundPlans = append(roundPlans, roundPlan{name: "r0", sha256: fp.SHA256, tags: fp.tagsForRound(0)})
		if strings.TrimSpace(*tagPlanR1Path) == "" {
			if m1, ok := fp.Rounds[1]; ok && len(m1) > 0 {
				roundPlans = append(roundPlans, roundPlan{name: "r1", sha256: fp.SHA256, tags: m1})
			}
		}
	}
	if p := strings.TrimSpace(*tagPlanR1Path); p != "" {
		fp, err := loadFrozenTagPlan(p)
		if err != nil {
			return fmt.Errorf("load -tag-plan-r1: %w", err)
		}
		roundPlans = append(roundPlans, roundPlan{name: "r1", sha256: fp.SHA256, tags: fp.tagsForRound(0)})
	}
	if len(roundPlans) == 0 {
		roundPlans = append(roundPlans, roundPlan{name: "r0", tags: map[string][]string{}})
	}

	byDay := map[string][]collabIncident{}
	for _, inc := range incs {
		byDay[inc.Day] = append(byDay[inc.Day], inc)
	}
	var days []string
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)

	if err := os.MkdirAll(*outDir, 0o700); err != nil {
		return err
	}

	report := carPreflightReport{
		Schema:                  "car-preflight-v1",
		DaysCount:               len(days),
		CasesCount:              len(incs),
		P1Arm0EntityMirrorOn:    true,
		P5ZeroRewritesOrHeaders: true,
		ArmV8Enabled:            *armV8Flag,
	}
	if *armV8Flag {
		report.ArmV8PerCallBudgetBytes = hubRecallMaxBytes
	}

	// Build per-day standing sets & Hub pools once and reuse across rounds (1 day in RAM at a time).
	arm0MemByRound := make([]map[string]string, len(roundPlans))
	arm0EntByRound := make([]map[string]string, len(roundPlans))
	armV8MemByRound := make([]map[string]string, len(roundPlans))
	armV8EntByRound := make([]map[string]string, len(roundPlans))
	roundMetrics := make([]carPreflightRoundMetrics, len(roundPlans))
	arm0RecallRankSum := make([]int, len(roundPlans))
	arm0RecallLinesSum := make([]int, len(roundPlans))
	arm0RecallBytesSum := make([]int, len(roundPlans))
	arm0EntLinesSum := make([]int, len(roundPlans))
	arm0EntBytesSum := make([]int, len(roundPlans))
	arm0RankCases := make([][]DeliveryRankCaseInput, len(roundPlans))
	arm0DupsByRound := make([]hubWithinTurnDupCounts, len(roundPlans))
	armV8RecallRankSum := make([]int, len(roundPlans))
	armV8RecallLinesSum := make([]int, len(roundPlans))
	armV8RecallBytesSum := make([]int, len(roundPlans))
	armV8EntLinesSum := make([]int, len(roundPlans))
	armV8EntBytesSum := make([]int, len(roundPlans))
	armV8RankCases := make([][]DeliveryRankCaseInput, len(roundPlans))
	armV8DupsByRound := make([]hubWithinTurnDupCounts, len(roundPlans))

	for ri, rp := range roundPlans {
		arm0MemByRound[ri] = map[string]string{}
		arm0EntByRound[ri] = map[string]string{}
		if *armV8Flag {
			armV8MemByRound[ri] = map[string]string{}
			armV8EntByRound[ri] = map[string]string{}
		}
		roundMetrics[ri] = carPreflightRoundMetrics{
			Round:         rp.name,
			TagPlanSHA256: rp.sha256,
			CasesTotal:    len(incs),
		}
	}

	var serveParity *carPreflightServeParityReport
	var arm0ParityJaccSum float64
	if strings.TrimSpace(*verifyServeBin) != "" {
		serveParity = &carPreflightServeParityReport{}
	}

	arm0FirstHardSum, firstHardDays := 0, 0
	for _, d := range days {
		memguard.EnsureHeadroomThrottled()
		dayIncs := byDay[d]
		dayF := collabDayFilter(dayIncs)
		dayF.sliceBy = sliceBy

		// 4K and 16K resident compilation via both repackStandingLinesV06 and direct memsrc.HubPageWith.
		// Build a single full tagged day bundle per day (matching online memory_source.go)
		// and reuse it across standing compilation and Hub recall pools.
		bundle := buildHeV05DayBundle(st, ov, dayF, d, asOfDayForCutoff(st, d), v05)
		if sliceRoot := strings.TrimSpace(*exportDaySlicesDir); sliceRoot != "" {
			if err := writeCarPreflightDaySliceDir(filepath.Join(sliceRoot, d), *statePath, d, bundle); err != nil {
				return fmt.Errorf("export day slice %s: %w", d, err)
			}
		}
		hub4A0 := strings.Join(compileV05ResidentLines(bundle.daySt, bundle.extras, evalBudget4K, bundle.asOfDay), "\n")
		hub16A0Lines := compileV05ResidentLines(bundle.daySt, bundle.extras, evalBudgetMax, bundle.asOfDay)

		var res4A0, res16A0 string
		if v05.enabled() {
			res4A0 = repackStandingLinesV06(hub16A0Lines, evalBudget4K)
			res16A0 = repackStandingLinesV06(hub16A0Lines, evalBudgetMax)
		} else {
			res4A0 = collabMemoriesForRun(st, ov, nil, dayF, d, evalBudget4K, v05, standingAllocV06)["resident"]
			res16A0 = collabMemoriesForRun(st, ov, nil, dayF, d, evalBudgetMax, v05, standingAllocV06)["resident"]
		}

		res16A0Lines := splitNonEmptyLines(res16A0)

		dc := carPreflightResidentDayCheck{
			Day:                    d,
			Res4KBytes:             len(res4A0),
			Hub4KBytes:             len(hub4A0),
			Res16KBytes:            len(res16A0),
			Hub16KBytes:            len(strings.Join(hub16A0Lines, "\n")),
			Res16KArm0FirstHardRow: firstHardRow(res16A0Lines),
			Hub16KArm0FirstHardRow: firstHardRow(hub16A0Lines),
		}
		if dc.Res16KArm0FirstHardRow > 0 {
			arm0FirstHardSum += dc.Res16KArm0FirstHardRow
			firstHardDays++
		}
		report.ResidentDays = append(report.ResidentDays, dc)

		// Build day Hub pool once (Arm-0) from the exact same single-source day bundle.
		var poolA0 []memsrc.Entry
		if v05.enabled() {
			poolA0 = collabHubPoolFromBundle(bundle, evalBudgetMax)
		} else {
			poolA0 = collabHubPoolAllWithV05(st, ov, dayF, d, evalBudgetMax, v05)
		}

		standIDsA0, standTextsA0 := standingIDsAndTextsFromPool(poolA0, nil, res16A0Lines)
		var standListA0 []string
		for id := range standIDsA0 {
			standListA0 = append(standListA0, id)
		}
		standCovA0 := expandDeliveredIDs(st, ls, ov, standListA0)

		if serveParity != nil {
			if err := verifyDayServeParity(
				strings.TrimSpace(*verifyServeBin), *statePath, d, promoteMode,
				bundle, hub4A0, poolA0,
				standIDsA0, standTextsA0,
				dayIncs, roundPlans[0].tags,
				serveParity, &arm0ParityJaccSum,
			); err != nil {
				return fmt.Errorf("verify-serve-bin parity failed on %s: %w", d, err)
			}
		}

		for ri, rp := range roundPlans {
			arm0MemByRound[ri]["4096/resident/"+d] = res4A0
			arm0MemByRound[ri]["16384/resident/"+d] = res16A0
			arm0MemByRound[ri]["16384/"+armDecisionsQuerySim+"/"+d] = res16A0
			if *armV8Flag {
				armV8MemByRound[ri]["4096/resident/"+d] = res4A0
				armV8MemByRound[ri]["16384/resident/"+d] = res16A0
				armV8MemByRound[ri]["16384/"+armDecisionsQuerySim+"/"+d] = res16A0
			}

			for _, inc := range dayIncs {
				tags := rp.tags[inc.ID]
				if len(tags) > 0 {
					roundMetrics[ri].CasesWithTags++
				}
				roundMetrics[ri].TotalTagCalls += len(tags)

				// Arm-0: baseline Hub recall + Hub mainEntityMemorySection mirror.
				recA0, hitsA0 := hubRecallAll(poolA0, tags, decisionsQueryMaxBytes)
				entSecA0, entHitsA0, entBytesA0 := hubMainEntityMemorySection(poolA0, hubVisible, standIDsA0, standTextsA0, inc.Situation, hubMainEntityMaxBytes)
				arm0RecallLinesSum[ri] += len(hitsA0)
				for _, h := range hitsA0 {
					arm0RecallBytesSum[ri] += len(strings.TrimSpace(h.Text))
					if standIDsA0[h.ID] || standTextsA0[normalizeHubMemoryLine(h.Text)] {
						roundMetrics[ri].Arm0StandingDupInRecall++
					}
					if orig := st.Entries[h.ID]; orig != nil && memsrc.IsWeakRelation(orig) {
						roundMetrics[ri].Arm0WeakRelInRecall++
					}
					if isSummaryPortraitOrProfileID(h.ID) {
						roundMetrics[ri].Arm0PortraitSummaryHits++
					}
				}
				arm0EntLinesSum[ri] += len(entHitsA0)
				arm0EntBytesSum[ri] += entBytesA0
				arm0MemByRound[ri]["16384/"+armDecisionsQuerySim+"/"+inc.ID] = "tags=" + strings.Join(tags, ", ") + "\n" + entSecA0 + recA0
				arm0EntByRound[ri][inc.ID] = entSecA0

				var v8Res hubArmV8TurnResult
				if *armV8Flag {
					a0Dup, a0MaxCall := hubRecallArm0PerCallStats(poolA0, tags, hubVisible, standIDsA0, standTextsA0, entHitsA0, decisionsQueryMaxBytes)
					arm0DupsByRound[ri].Add(a0Dup)
					if a0MaxCall > roundMetrics[ri].Arm0MaxCallBytes {
						roundMetrics[ri].Arm0MaxCallBytes = a0MaxCall
					}
					expProj := ""
					if projectMap != nil {
						expProj = projectMap[inc.ID]
					}
					v8Res = hubReplayTurnArmV8(
						fmt.Sprintf("car-%s-%s", rp.name, inc.ID),
						poolA0,
						hubVisible,
						nil,
						res16A0Lines,
						inc.Situation,
						tags,
						expProj,
						nil,
						hubRecallMaxBytes,
					)
					armV8RecallLinesSum[ri] += len(v8Res.RecallHits)
					armV8RecallBytesSum[ri] += v8Res.RecallBytes
					armV8EntLinesSum[ri] += len(v8Res.Context.EntityEntries)
					armV8EntBytesSum[ri] += v8Res.Context.EntityBytes
					if v8Res.MaxCallBytes > roundMetrics[ri].ArmV8MaxCallBytes {
						roundMetrics[ri].ArmV8MaxCallBytes = v8Res.MaxCallBytes
					}
					armV8DupsByRound[ri].Add(v8Res.DupCounts)

					armV8MemByRound[ri]["16384/"+armDecisionsQuerySim+"/"+inc.ID] = "tags=" + strings.Join(tags, ", ") + "\n" +
						v8Res.Context.EntitySection + v8Res.RecallText
					armV8EntByRound[ri][inc.ID] = v8Res.Context.EntitySection
				}

				// Delivery coverage, target rank, and v0.8 rank-aware delivery metrics (EDR, PDR@5, PDR@10, MRR_delivery, SNR_lines, per-facet EDR).
				var caseTargetIDs []string
				var attrRow *dev58AttributionRow
				if attrFile != nil {
					if arow, ok := attrFile.Cases[inc.ID]; ok && len(arow.TargetIDs) > 0 {
						rCopy := arow
						attrRow = &rCopy
						caseTargetIDs = arow.TargetIDs
					}
				}
				if len(caseTargetIDs) > 0 {
					facets := resolveTargetFacets(st, ls, ov, caseTargetIDs)
					arm0RankCases[ri] = append(arm0RankCases[ri], DeliveryRankCaseInput{
						CaseID:          inc.ID,
						Facets:          facets,
						TargetIDs:       caseTargetIDs,
						StandingCovered: standCovA0,
						EntityLines:     expandEntryLineCoverage(st, ls, ov, entHitsA0),
						RecallLines:     expandEntryLineCoverage(st, ls, ov, hitsA0),
					})
					if *armV8Flag {
						armV8RankCases[ri] = append(armV8RankCases[ri], DeliveryRankCaseInput{
							CaseID:          inc.ID,
							Facets:          facets,
							TargetIDs:       caseTargetIDs,
							StandingCovered: standCovA0,
							EntityLines:     expandEntryLineCoverage(st, ls, ov, v8Res.Context.EntityEntries),
							RecallLines:     expandEntryLineCoverage(st, ls, ov, v8Res.RecallHits),
						})
					}
				}
				if attrRow != nil {
					arow := *attrRow
					if len(arow.TargetIDs) > 0 {
						tset := map[string]bool{}
						for _, tid := range arow.TargetIDs {
							tset[tid] = true
						}
						collectIDs := func(entries []memsrc.Entry) []string {
							out := make([]string, 0, len(entries))
							for _, e := range entries {
								out = append(out, e.ID)
							}
							return out
						}
						hitAny := func(cov map[string]bool) bool {
							for tid := range tset {
								if cov[tid] {
									return true
								}
							}
							return false
						}
						unionCov := func(standCov map[string]bool, sets ...[]memsrc.Entry) map[string]bool {
							var ids []string
							for _, s := range sets {
								ids = append(ids, collectIDs(s)...)
							}
							cov := expandDeliveredIDs(st, ls, ov, ids)
							for k := range standCov {
								cov[k] = true
							}
							return cov
						}
						covA0 := unionCov(standCovA0, hitsA0, entHitsA0)

						inS0Arm0 := hitAny(covA0)
						inS0Attr := arow.DeliveredR0
						if rp.name == "r1" {
							inS0Attr = arow.DeliveredR1
						}
						isWP := isWorldOrPeopleTarget(st, arow.TargetIDs)

						if inS0Arm0 {
							roundMetrics[ri].S0Arm0UnionCount++
							if isWP {
								roundMetrics[ri].WorldPeopleS0Arm0Count++
							}
						}
						if inS0Attr {
							roundMetrics[ri].S0AttrCount++
							if isWP {
								roundMetrics[ri].WorldPeopleS0AttrCount++
							}
						}

						// 1-based rank of every matched target hit inside recall.
						for pos, h := range hitsA0 {
							hcov := expandDeliveredIDs(st, ls, ov, []string{h.ID})
							if hitAny(hcov) {
								roundMetrics[ri].Arm0RecallTargetHits++
								arm0RecallRankSum[ri] += pos + 1
							}
						}

						if *armV8Flag {
							covV8 := unionCov(standCovA0, v8Res.Context.EntityEntries, v8Res.RecallHits)
							if hitAny(covV8) {
								roundMetrics[ri].ArmV8S0UnionCount++
								if isWP {
									roundMetrics[ri].ArmV8WorldPeopleS0Count++
								}
							}
							for pos, h := range v8Res.RecallHits {
								hcov := expandDeliveredIDs(st, ls, ov, []string{h.ID})
								if hitAny(hcov) {
									roundMetrics[ri].ArmV8RecallTargetHits++
									armV8RecallRankSum[ri] += pos + 1
								}
							}
						}
					}
				}
			}
		}
		memsrc.ClearPagePoolCache()
	}

	if firstHardDays > 0 {
		report.P5Arm016KFirstHardMean = float64(arm0FirstHardSum) / float64(firstHardDays)
	}

	nCases := float64(max(1, len(incs)))
	for ri, rp := range roundPlans {
		m := &roundMetrics[ri]
		nTagged := float64(max(1, m.CasesWithTags))
		m.Arm0RecallMeanLines = float64(arm0RecallLinesSum[ri]) / nTagged
		m.Arm0RecallMeanBytes = float64(arm0RecallBytesSum[ri]) / nTagged
		m.Arm0EntityMeanLines = float64(arm0EntLinesSum[ri]) / nCases
		m.Arm0EntityMeanBytes = float64(arm0EntBytesSum[ri]) / nCases
		if m.Arm0RecallTargetHits > 0 {
			m.Arm0RecallTargetMeanRank = float64(arm0RecallRankSum[ri]) / float64(m.Arm0RecallTargetHits)
		}
		if len(arm0RankCases[ri]) > 0 {
			dm0 := computeRankAwareDeliveryMetrics(arm0RankCases[ri])
			m.Arm0DeliveryMetrics = &dm0
		}
		if *armV8Flag {
			d0 := arm0DupsByRound[ri]
			m.Arm0WithinTurnDups = &d0
			d8 := armV8DupsByRound[ri]
			m.ArmV8WithinTurnDups = &d8
			m.ArmV8RecallMeanLines = float64(armV8RecallLinesSum[ri]) / nTagged
			m.ArmV8RecallMeanBytes = float64(armV8RecallBytesSum[ri]) / nTagged
			m.ArmV8EntityMeanLines = float64(armV8EntLinesSum[ri]) / nCases
			m.ArmV8EntityMeanBytes = float64(armV8EntBytesSum[ri]) / nCases
			if m.ArmV8RecallTargetHits > 0 {
				m.ArmV8RecallTargetMeanRank = float64(armV8RecallRankSum[ri]) / float64(m.ArmV8RecallTargetHits)
			}
			if len(armV8RankCases[ri]) > 0 {
				dm8 := computeRankAwareDeliveryMetrics(armV8RankCases[ri])
				m.ArmV8DeliveryMetrics = &dm8
			}
			m.ArmV8VsArm0Delta = computeCarPreflightArmDelta(m.Arm0DeliveryMetrics, m.ArmV8DeliveryMetrics, m.Arm0WithinTurnDups, m.ArmV8WithinTurnDups)
		}
		report.Rounds = append(report.Rounds, *m)

		exports := map[string]any{
			fmt.Sprintf("arm0-%s-memories.json", rp.name):        arm0MemByRound[ri],
			fmt.Sprintf("arm0-%s-entity-sections.json", rp.name): arm0EntByRound[ri],
		}
		if *armV8Flag {
			exports[fmt.Sprintf("armv8-%s-memories.json", rp.name)] = armV8MemByRound[ri]
			exports[fmt.Sprintf("armv8-%s-entity-sections.json", rp.name)] = armV8EntByRound[ri]
		}
		for fn, payload := range exports {
			raw, err := json.MarshalIndent(payload, "", " ")
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(*outDir, fn), raw, 0o600); err != nil {
				return err
			}
		}
	}

	if serveParity != nil {
		if serveParity.Arm0CallsTotal > 0 {
			serveParity.Arm0Jaccard = arm0ParityJaccSum / float64(serveParity.Arm0CallsTotal)
		} else {
			serveParity.Arm0Jaccard = 1.0
		}
		serveParity.FullIsomorphismPass = serveParity.DaysTotal > 0 &&
			serveParity.Days4KStandingExact == serveParity.DaysTotal &&
			serveParity.DaysArm0PoolExact == serveParity.DaysTotal &&
			serveParity.Arm0CasesExact == serveParity.CasesTotal &&
			serveParity.Arm0Jaccard == 1.0
		report.ServeParity = serveParity
	}

	rawRep, err := json.MarshalIndent(report, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*outDir, "preflight-report.json"), rawRep, 0o600); err != nil {
		return err
	}
	fmt.Println(string(rawRep))
	return nil
}

// writeCarPreflightDaySliceDir writes a self-contained, time-clean day snapshot directory matching bundle
// so offline `enkeep-memory serve -as-of <bundle.asOfDay>` can be verified directly against car-preflight.
func writeCarPreflightDaySliceDir(dayDir, srcStatePath, day string, bundle heV05DayBundle) error {
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		return err
	}
	writeJSON := func(name string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", name, err)
		}
		return os.WriteFile(filepath.Join(dayDir, name), b, 0o600)
	}
	if bundle.daySt != nil {
		if err := writeJSON("state.json", bundle.daySt); err != nil {
			return err
		}
	}
	if bundle.dayLedger != nil {
		if err := writeJSON(ledger.File, bundle.dayLedger); err != nil {
			return err
		}
	}
	if bundle.portrait != nil {
		if err := writeJSON(portrait.FileName, bundle.portrait); err != nil {
			return err
		}
	}
	if bundle.dayOv != nil {
		if err := writeJSON(overview.File, bundle.dayOv); err != nil {
			return err
		}
	}
	// Match hardeval's sum == nil by keeping an empty profile-summary.json (source_count == 0 -> no profileItems).
	if err := os.WriteFile(filepath.Join(dayDir, "profile-summary.json"), []byte(`{"source_count":0}`), 0o600); err != nil {
		return err
	}
	if err := writeJSON("slice-meta.json", map[string]string{"day": day, "as_of_day": bundle.asOfDay}); err != nil {
		return err
	}
	if srcStatePath != "" {
		srcQuotes := filepath.Join(filepath.Dir(srcStatePath), store.QuotesSidecarFile)
		if fi, err := os.Stat(srcQuotes); err == nil && !fi.IsDir() {
			dstQuotes := filepath.Join(dayDir, store.QuotesSidecarFile)
			_ = os.Remove(dstQuotes)
			if err := os.Link(srcQuotes, dstQuotes); err != nil {
				raw, rerr := os.ReadFile(srcQuotes)
				if rerr != nil {
					return rerr
				}
				if werr := os.WriteFile(dstQuotes, raw, 0o600); werr != nil {
					return werr
				}
			}
		}
	}
	return nil
}
