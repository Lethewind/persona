package history

import (
	"regexp"
	"strings"
)

// Life-event vocabulary priority scanner. This is a pure, deterministic,
// zero-model component:
//
//   - a curated table of generic, neutral milestone trigger words covering
//     career/work, education, migration/location, family/relationship and life
//     events, in English and Chinese; the table is product vocabulary only and
//     contains no personal names, organizations or deployment identifiers;
//   - a first-person subject detector and a date/year regex;
//   - a correction/conflict cue scan and a core-slot vacancy cue matcher used
//     by the four-level queue ranker (priority.go).
//
// The scanner NEVER produces memory entries and never calls a model. Its only
// output is queue ordering signal for the history lane executor. Turning the
// priority switch off returns the queue to the plain uniform sweep order.

// Event word categories (generic, stable contract vocabulary).
const (
	EventCategoryCareer    = "career"
	EventCategoryEducation = "education"
	EventCategoryMigration = "migration"
	EventCategoryFamily    = "family"
	EventCategoryLife      = "life"
)

// EventWord is one generic milestone trigger surface. Latin surfaces match on
// ASCII word/phrase boundaries case-insensitively (matched by the manual
// boundary counter below because Go's RE2 has no lookahead); CJK surfaces
// match as substrings.
type EventWord struct {
	Surface  string `json:"surface"`
	Language string `json:"language"` // "en" | "zh"
	Category string `json:"category"`
	cjk      bool
}

// isLatinWordByte reports whether b is an ASCII word character for boundary
// purposes (letters, digits, underscore and hyphen), mirroring the curate
// layer's latinTokenMatch boundary rule.
func isLatinWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

// countLatinSurface counts non-overlapping case-insensitive occurrences of
// surface in text with ASCII word boundaries at both ends. A multibyte UTF-8
// byte adjacent to the surface is treated as a boundary (e.g. a CJK character
// next to an English trigger).
func countLatinSurface(text, surface string) int {
	if surface == "" {
		return 0
	}
	t := strings.ToLower(text)
	s := strings.ToLower(surface)
	n, idx := 0, 0
	for {
		i := strings.Index(t[idx:], s)
		if i < 0 {
			break
		}
		start := idx + i
		end := start + len(s)
		beforeOK := start == 0 || !isLatinWordByte(t[start-1])
		afterOK := end >= len(t) || !isLatinWordByte(t[end])
		if beforeOK && afterOK {
			n++
		}
		idx = end
	}
	return n
}

// ew builds one lexicon entry.
func ew(surface, language, category string) EventWord {
	return EventWord{Surface: surface, Language: language, Category: category, cjk: language == "zh"}
}

// eventLexicon is the locked generic vocabulary (about 60+ trigger words and
// phrases across the five milestone families). It is static contract data:
// extending it only changes queue ordering, never extraction or entries.
var eventLexicon = []EventWord{
	// Career / work milestones.
	ew("job", "en", EventCategoryCareer),
	ew("career", "en", EventCategoryCareer),
	ew("employer", "en", EventCategoryCareer),
	ew("company", "en", EventCategoryCareer),
	ew("position", "en", EventCategoryCareer),
	ew("job title", "en", EventCategoryCareer),
	ew("role", "en", EventCategoryCareer),
	ew("promotion", "en", EventCategoryCareer),
	ew("promoted", "en", EventCategoryCareer),
	ew("interview", "en", EventCategoryCareer),
	ew("job offer", "en", EventCategoryCareer),
	ew("offer letter", "en", EventCategoryCareer),
	ew("onboarding", "en", EventCategoryCareer),
	ew("onboarded", "en", EventCategoryCareer),
	ew("joined the company", "en", EventCategoryCareer),
	ew("resignation", "en", EventCategoryCareer),
	ew("resigned", "en", EventCategoryCareer),
	ew("quit my job", "en", EventCategoryCareer),
	ew("quitting", "en", EventCategoryCareer),
	ew("fired", "en", EventCategoryCareer),
	ew("laid off", "en", EventCategoryCareer),
	ew("layoff", "en", EventCategoryCareer),
	ew("layoffs", "en", EventCategoryCareer),
	ew("redundancy", "en", EventCategoryCareer),
	ew("job transfer", "en", EventCategoryCareer),
	ew("transferred", "en", EventCategoryCareer),
	ew("internship", "en", EventCategoryCareer),
	ew("intern", "en", EventCategoryCareer),
	ew("apprenticeship", "en", EventCategoryCareer),
	ew("retirement", "en", EventCategoryCareer),
	ew("retired", "en", EventCategoryCareer),
	ew("跳槽", "zh", EventCategoryCareer),
	ew("入职", "zh", EventCategoryCareer),
	ew("离职", "zh", EventCategoryCareer),
	ew("辞职", "zh", EventCategoryCareer),
	ew("升职", "zh", EventCategoryCareer),
	ew("晋升", "zh", EventCategoryCareer),
	ew("面试", "zh", EventCategoryCareer),
	ew("录用", "zh", EventCategoryCareer),
	ew("转正", "zh", EventCategoryCareer),
	ew("调岗", "zh", EventCategoryCareer),
	ew("转岗", "zh", EventCategoryCareer),
	ew("外派", "zh", EventCategoryCareer),
	ew("退休", "zh", EventCategoryCareer),
	ew("实习", "zh", EventCategoryCareer),
	ew("裁员", "zh", EventCategoryCareer),
	ew("解雇", "zh", EventCategoryCareer),

	// Education milestones.
	ew("school", "en", EventCategoryEducation),
	ew("university", "en", EventCategoryEducation),
	ew("college", "en", EventCategoryEducation),
	ew("graduated", "en", EventCategoryEducation),
	ew("graduation", "en", EventCategoryEducation),
	ew("graduate school", "en", EventCategoryEducation),
	ew("degree", "en", EventCategoryEducation),
	ew("bachelor", "en", EventCategoryEducation),
	ew("master's degree", "en", EventCategoryEducation),
	ew("phd", "en", EventCategoryEducation),
	ew("doctorate", "en", EventCategoryEducation),
	ew("enrolled", "en", EventCategoryEducation),
	ew("admission", "en", EventCategoryEducation),
	ew("accepted to", "en", EventCategoryEducation),
	ew("entrance exam", "en", EventCategoryEducation),
	ew("thesis defense", "en", EventCategoryEducation),
	ew("scholarship", "en", EventCategoryEducation),
	ew("major in", "en", EventCategoryEducation),
	ew("semester", "en", EventCategoryEducation),
	ew("毕业", "zh", EventCategoryEducation),
	ew("入学", "zh", EventCategoryEducation),
	ew("考上", "zh", EventCategoryEducation),
	ew("录取", "zh", EventCategoryEducation),
	ew("学位", "zh", EventCategoryEducation),
	ew("本科", "zh", EventCategoryEducation),
	ew("硕士", "zh", EventCategoryEducation),
	ew("博士", "zh", EventCategoryEducation),
	ew("考研", "zh", EventCategoryEducation),
	ew("高考", "zh", EventCategoryEducation),
	ew("论文答辩", "zh", EventCategoryEducation),
	ew("奖学金", "zh", EventCategoryEducation),
	ew("专业", "zh", EventCategoryEducation),
	ew("留学", "zh", EventCategoryEducation),

	// Migration / location milestones.
	ew("moved to", "en", EventCategoryMigration),
	ew("move to a new city", "en", EventCategoryMigration),
	ew("relocated", "en", EventCategoryMigration),
	ew("relocation", "en", EventCategoryMigration),
	ew("migration", "en", EventCategoryMigration),
	ew("immigrated", "en", EventCategoryMigration),
	ew("immigration", "en", EventCategoryMigration),
	ew("emigrated", "en", EventCategoryMigration),
	ew("visa", "en", EventCategoryMigration),
	ew("passport", "en", EventCategoryMigration),
	ew("abroad", "en", EventCategoryMigration),
	ew("overseas", "en", EventCategoryMigration),
	ew("hometown", "en", EventCategoryMigration),
	ew("settled in", "en", EventCategoryMigration),
	ew("new address", "en", EventCategoryMigration),
	ew("搬家", "zh", EventCategoryMigration),
	ew("搬迁", "zh", EventCategoryMigration),
	ew("迁移", "zh", EventCategoryMigration),
	ew("移民", "zh", EventCategoryMigration),
	ew("移居", "zh", EventCategoryMigration),
	ew("签证", "zh", EventCategoryMigration),
	ew("护照", "zh", EventCategoryMigration),
	ew("出国", "zh", EventCategoryMigration),
	ew("海外", "zh", EventCategoryMigration),
	ew("回老家", "zh", EventCategoryMigration),
	ew("定居", "zh", EventCategoryMigration),
	ew("落户", "zh", EventCategoryMigration),

	// Family / relationship milestones.
	ew("got married", "en", EventCategoryFamily),
	ew("marriage", "en", EventCategoryFamily),
	ew("wedding", "en", EventCategoryFamily),
	ew("divorce", "en", EventCategoryFamily),
	ew("divorced", "en", EventCategoryFamily),
	ew("engagement", "en", EventCategoryFamily),
	ew("engaged", "en", EventCategoryFamily),
	ew("partner", "en", EventCategoryFamily),
	ew("girlfriend", "en", EventCategoryFamily),
	ew("boyfriend", "en", EventCategoryFamily),
	ew("spouse", "en", EventCategoryFamily),
	ew("husband", "en", EventCategoryFamily),
	ew("wife", "en", EventCategoryFamily),
	ew("pregnant", "en", EventCategoryFamily),
	ew("pregnancy", "en", EventCategoryFamily),
	ew("baby was born", "en", EventCategoryFamily),
	ew("gave birth", "en", EventCategoryFamily),
	ew("newborn", "en", EventCategoryFamily),
	ew("my son", "en", EventCategoryFamily),
	ew("my daughter", "en", EventCategoryFamily),
	ew("adoption", "en", EventCategoryFamily),
	ew("adopted a child", "en", EventCategoryFamily),
	ew("结婚", "zh", EventCategoryFamily),
	ew("婚礼", "zh", EventCategoryFamily),
	ew("离婚", "zh", EventCategoryFamily),
	ew("订婚", "zh", EventCategoryFamily),
	ew("恋爱", "zh", EventCategoryFamily),
	ew("女朋友", "zh", EventCategoryFamily),
	ew("男朋友", "zh", EventCategoryFamily),
	ew("伴侣", "zh", EventCategoryFamily),
	ew("丈夫", "zh", EventCategoryFamily),
	ew("妻子", "zh", EventCategoryFamily),
	ew("怀孕", "zh", EventCategoryFamily),
	ew("生孩子", "zh", EventCategoryFamily),
	ew("出生", "zh", EventCategoryFamily),
	ew("儿子", "zh", EventCategoryFamily),
	ew("女儿", "zh", EventCategoryFamily),
	ew("领养", "zh", EventCategoryFamily),
	ew("备孕", "zh", EventCategoryFamily),

	// Other neutral life milestones.
	ew("birthday", "en", EventCategoryLife),
	ew("anniversary", "en", EventCategoryLife),
	ew("bought a house", "en", EventCategoryLife),
	ew("house purchase", "en", EventCategoryLife),
	ew("mortgage", "en", EventCategoryLife),
	ew("bought a car", "en", EventCategoryLife),
	ew("road trip", "en", EventCategoryLife),
	ew("long trip", "en", EventCategoryLife),
	ew("hospital stay", "en", EventCategoryLife),
	ew("surgery", "en", EventCategoryLife),
	ew("diagnosed with", "en", EventCategoryLife),
	ew("recovery", "en", EventCategoryLife),
	ew("funeral", "en", EventCategoryLife),
	ew("passed away", "en", EventCategoryLife),
	ew("died", "en", EventCategoryLife),
	ew("生日", "zh", EventCategoryLife),
	ew("周年", "zh", EventCategoryLife),
	ew("买房", "zh", EventCategoryLife),
	ew("购房", "zh", EventCategoryLife),
	ew("房贷", "zh", EventCategoryLife),
	ew("买车", "zh", EventCategoryLife),
	ew("旅行", "zh", EventCategoryLife),
	ew("旅游", "zh", EventCategoryLife),
	ew("住院", "zh", EventCategoryLife),
	ew("手术", "zh", EventCategoryLife),
	ew("确诊", "zh", EventCategoryLife),
	ew("康复", "zh", EventCategoryLife),
	ew("葬礼", "zh", EventCategoryLife),
	ew("去世", "zh", EventCategoryLife),
	ew("逝世", "zh", EventCategoryLife),
}

// First-person subject detectors (generic; the scanner only uses these as
// ordering signal, never as a speaker-resolution authority).
var (
	firstPersonENRe = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(i|me|my|myself|we|our|us|ourselves)(?:[^A-Za-z0-9]|$)`)
	firstPersonZHRe = regexp.MustCompile(`我|俺|本人|自己`)
	// Date/year patterns: four-digit years, YYYY-MM-DD / YYYY/MM/DD, and
	// Chinese 年月日 forms.
	dateYearRe   = regexp.MustCompile(`(?:19|20)[0-9]{2}`)
	dateFullRe   = regexp.MustCompile(`(?:19|20)[0-9]{2}[-/年][0-9]{1,2}(?:[-/月][0-9]{1,2}日?)?`)
	dateZHFullRe = regexp.MustCompile(`(?:19|20)[0-9]{2}年[0-9]{1,2}月(?:[0-9]{1,2}日)?`)
)

// EventHit is one lexicon surface matched in a unit.
type EventHit struct {
	Word     string `json:"word"`
	Language string `json:"language"`
	Category string `json:"category"`
	Count    int    `json:"count"`
}

// EventSignals is the deterministic scan result for one queue unit's text.
type EventSignals struct {
	Hits        []EventHit `json:"hits"`
	HitWords    []string   `json:"hit_words"`
	HitCount    int        `json:"hit_count"`
	FirstPerson bool       `json:"first_person"`
	HasDate     bool       `json:"has_date"`
	// Strong is true when at least one event word co-occurs with a first-person
	// subject or a date/year: the milestone is plausibly the unit owner's own
	// dated life event rather than a generic mention.
	Strong bool `json:"strong"`
}

// matchCount returns the number of matches of w in text.
func (w EventWord) matchCount(text string) int {
	if w.cjk {
		return strings.Count(text, w.Surface)
	}
	return countLatinSurface(text, w.Surface)
}

// ScanEventSignals runs the full deterministic priority scan over one unit's
// joined text. It is pure: same text always yields the same signals.
func ScanEventSignals(text string) EventSignals {
	sig := EventSignals{Hits: []EventHit{}, HitWords: []string{}}
	for _, w := range eventLexicon {
		n := w.matchCount(text)
		if n == 0 {
			continue
		}
		sig.Hits = append(sig.Hits, EventHit{Word: w.Surface, Language: w.Language, Category: w.Category, Count: n})
		sig.HitWords = append(sig.HitWords, w.Surface)
		sig.HitCount += n
	}
	sig.FirstPerson = firstPersonENRe.MatchString(text) || firstPersonZHRe.MatchString(text)
	sig.HasDate = dateFullRe.MatchString(text) || dateZHFullRe.MatchString(text) || dateYearRe.MatchString(text)
	sig.Strong = sig.HitCount > 0 && (sig.FirstPerson || sig.HasDate)
	return sig
}

// ScanDayEventSignals scans the canonical lines of one KB day.
func ScanDayEventSignals(day KBDay) EventSignals {
	return ScanEventSignals(strings.Join(CanonicalDayLines(day.Messages), "\n"))
}

// correctionCueRe detects correction/conflict-related units for queue tier ①.
// The cues are generic and bilingual; ordering only, so conservative recall
// is acceptable (a false positive only moves a unit earlier).
var correctionCueRe = regexp.MustCompile(`(?i)` +
	`(?:\bnot\s+(?:that|this|the|it|what|anymore|now)\b|` +
	`\bno[,.]?\s+(?:that|this|it|the|i\s+mean)\b|` +
	`\bwrong\b|\bincorrect\b|\bcorrection\b|\bcorrect\s+that\b|\bactually\b|` +
	`\binstead\b|\bchanged\s+(?:from|to)\b|\bused\s+to\b|\bi\s+meant\b|` +
	`\bshould\s+be\b|\bmy\s+mistake\b|\bcontradict\w*\b|\bconflict\b|\bdisagree\b|` +
	`\breconsider\b|\bupdate:\b|\bcorrection:\b|` +
	`不对|不是这样|搞错了?|弄错了?|说错了?|纠正|更正|修正|其实|应该是|我是说|` +
	`改成|改为|变更为|矛盾|冲突|不一致|反驳|更正一下)`)

// ScanCorrectionConflict reports whether the unit text carries a generic
// correction or conflict cue (priority tier ①).
func ScanCorrectionConflict(text string) bool {
	return correctionCueRe.MatchString(text)
}

// textCue is one deterministic surface cue for a core slot.
type textCue struct {
	surface string
	cjk     bool
}

func newTextCue(surface string) textCue {
	return textCue{surface: surface, cjk: isCJKSurface(surface)}
}

func (c textCue) matches(text string) bool {
	if c.cjk {
		return strings.Contains(text, c.surface)
	}
	return countLatinSurface(text, c.surface) > 0
}

func isCJKSurface(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

// slotCueGroup binds one bare core slot name to its high-precision priority
// cues. This table is queue-ordering signal only: it never writes
// entries and never settles slots; the authoritative slot inference for
// persisted entries stays in the curate/settle layer.
type slotCueGroup struct {
	Slot string
	Cues []string
}

var coreSlotPriorityCues = []slotCueGroup{
	{Slot: "identity.name", Cues: []string{"my name is", "real name", "姓名", "全名", "真实姓名"}},
	{Slot: "identity.aliases", Cues: []string{"nickname", "alias", "曾用名", "昵称", "别名", "英文名"}},
	{Slot: "bio.birth_year", Cues: []string{"birth year", "born in", "出生年", "出生于", "出生年月"}},
	{Slot: "bio.hometown", Cues: []string{"hometown", "老家", "家乡", "籍贯", "故乡"}},
	{Slot: "edu.highest", Cues: []string{"highest education", "education level", "degree in", "graduated from", "学历", "最高学历", "学位", "毕业于"}},
	{Slot: "career.employer", Cues: []string{"employer", "work for", "joined the company", "就职公司", "所在公司", "任职公司", "入职"}},
	{Slot: "career.level", Cues: []string{"job level", "career level", "promoted to", "职级", "级别", "职称", "晋升", "升职"}},
	{Slot: "career.role", Cues: []string{"job title", "current role", "岗位", "职位", "职务"}},
	{Slot: "career.team", Cues: []string{"my team", "current team", "department", "所在团队", "所在部门", "团队"}},
	{Slot: "loc.city", Cues: []string{"live in", "based in", "moved to", "所在城市", "居住城市", "现居", "住在"}},
	{Slot: "lang.primary", Cues: []string{"native language", "primary language", "mother tongue", "母语", "主要语言", "第一语言"}},
	{Slot: "family.partner_status", Cues: []string{"partner status", "marital status", "got married", "married", "婚姻状态", "已婚", "未婚", "结婚", "离婚"}},
	{Slot: "family.dependents", Cues: []string{"dependents", "my children", "my kids", "子女", "孩子", "儿子", "女儿"}},
	{Slot: "work.primary_project", Cues: []string{"primary project", "main project", "核心项目", "主要项目", "主项目"}},
	{Slot: "contact.primary_channel", Cues: []string{"primary channel", "contact channel", "主要联系渠道", "联系渠道", "常用联系方式"}},
}

var coreSlotCueMatchers = func() map[string][]textCue {
	out := make(map[string][]textCue, len(coreSlotPriorityCues))
	for _, g := range coreSlotPriorityCues {
		cues := make([]textCue, 0, len(g.Cues))
		for _, c := range g.Cues {
			cues = append(cues, newTextCue(c))
		}
		out[g.Slot] = cues
	}
	return out
}()

// UnitCoreVacancy reports whether the unit text mentions a core slot that the
// deployment reports as currently empty (priority tier ②). vacant keys are bare
// slot names ("career.level"); fully-qualified "self|career.level" keys are
// accepted and stripped. A nil/empty vacancy set matches nothing.
func UnitCoreVacancy(text string, vacant map[string]bool) bool {
	if len(vacant) == 0 {
		return false
	}
	for bare, cues := range coreSlotCueMatchers {
		if !vacant[bare] && !vacant["self|"+bare] {
			continue
		}
		for _, c := range cues {
			if c.matches(text) {
				return true
			}
		}
	}
	return false
}
