package entry

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
)

func classifyPermissionPolarityRegexOnly(text, llmHint string) string {
	t := strings.TrimSpace(text)
	hint := NormalizePermissionPolarity(llmHint)
	if t != "" {
		hasGrant := false
		for _, clause := range clauseSplitRe.Split(t, -1) {
			c := strings.TrimSpace(clause)
			if c == "" {
				continue
			}
			if forbidSkipConfirmRe.MatchString(c) {
				continue
			}
			if grantRelaxConfirmRe.MatchString(c) {
				hasGrant = true
				break
			}
			if grantActionRe.MatchString(c) && !prohibitActionGuardRe.MatchString(c) {
				hasGrant = true
				break
			}
		}
		if hasGrant {
			return PermissionGrantOrRelax
		}
	}
	if hint != "" {
		return hint
	}
	if t != "" {
		if forbidSkipConfirmRe.MatchString(t) || prohibitActionGuardRe.MatchString(t) || restrictVerifyRe.MatchString(t) ||
			(redactVerbRe.MatchString(t) && !redactRelaxRe.MatchString(t)) {
			return PermissionRestrictOrVerify
		}
		if permSensitiveTopicRe.MatchString(t) {
			return ""
		}
		if neutralStyleRe.MatchString(t) {
			return PermissionNeutral
		}
	}
	return ""
}

func isAdhocIncidentShellTextRegexOnly(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	if adhocNumberedIncidentRe.MatchString(t) || adhocCommitHashRe.MatchString(t) || adhocShellPhraseRe.MatchString(t) {
		return true
	}
	return adhocDateRe.MatchString(t) && adhocFailureCueRe.MatchString(t)
}

func isAssistantReportingScriptTextRegexOnly(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	return assistantScriptENRe.MatchString(t) || assistantScriptZHRe.MatchString(t)
}

func isEphemeralRegexOnly(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.MemoryClassV06 == ClassEphemeral || e.MemoryClass == ClassEphemeral {
		return true
	}
	if slices.Contains(e.Flags, FlagEphemeral) {
		return true
	}
	if e.Clock == ClockGuardrail || IsGuardrailExempt(e) {
		return false
	}
	if ephemeralTypes[strings.ToLower(strings.TrimSpace(e.Type))] {
		return true
	}
	if ephemeralPredicates[strings.ToLower(strings.TrimSpace(e.Predicate))] {
		return true
	}
	if e.Facet != World && e.Facet != People {
		return false
	}
	if e.Commitment != nil || e.Part == PartCommitment {
		return false
	}
	text := strings.TrimSpace(e.Shown())
	if text == "" {
		text = strings.TrimSpace(e.Text)
	}
	if text == "" {
		return false
	}
	return ephemeralTimeRe.MatchString(text) ||
		ephemeralMeetingCallRe.MatchString(text) ||
		ephemeralPRIssueRe.MatchString(text) ||
		ephemeralProgressRe.MatchString(text)
}

func isGenericPeopleNoiseRegexOnly(e *Entry, contactName string) bool {
	if e == nil || e.Facet != People || e.Pinned || e.User != nil || e.Commitment != nil {
		return false
	}
	if contactName != "" && IsGenericPersonName(contactName) {
		return true
	}
	text := strings.TrimSpace(e.Shown())
	if text == "" {
		text = strings.TrimSpace(e.Text)
	}
	if text == "" {
		return false
	}
	if e.Person == "" && genericNamelessSubjectRe.MatchString(text) {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	if contactName != "" && !IsGenericPersonName(contactName) && (t == "role" || t == "relation" || t == "responsibility") {
		return false
	}
	if genericHRNoiseRe.MatchString(text) {
		return true
	}
	if contactName == "" && genericNamelessSubjectRe.MatchString(text) {
		return true
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// sampleRegexBranchWitnessesWithBoundary extends sampleRegexBranchWitnesses to
// preserve word boundaries across optional wildcard spans (e.g. `\b.{0,40}\b`),
// so every generated witness matches its compiled regex while omitting optional
// filler text.
func sampleRegexBranchWitnessesWithBoundary(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}
	case syntax.OpLiteral:
		return []string{string(re.Rune)}
	case syntax.OpCharClass:
		total := 0
		for i := 0; i < len(re.Rune); i += 2 {
			total += int(re.Rune[i+1]-re.Rune[i]) + 1
			if total > 4 {
				break
			}
		}
		if total > 0 && total <= 4 {
			out := make([]string, 0, total)
			for i := 0; i < len(re.Rune); i += 2 {
				for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
					out = append(out, string(r))
				}
			}
			return out
		}
		if ch, ok := pickCharClassRune(re.Rune); ok {
			return []string{string(ch)}
		}
		return []string{""}
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return []string{"a"}
	case syntax.OpCapture:
		if len(re.Sub) == 0 {
			return []string{""}
		}
		return sampleRegexBranchWitnessesWithBoundary(re.Sub[0])
	case syntax.OpQuest, syntax.OpStar:
		return []string{""}
	case syntax.OpPlus:
		if len(re.Sub) == 0 {
			return []string{""}
		}
		return sampleRegexBranchWitnessesWithBoundary(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min == 0 || len(re.Sub) == 0 {
			return []string{""}
		}
		sub := sampleRegexBranchWitnessesWithBoundary(re.Sub[0])
		out := make([]string, len(sub))
		for i, s := range sub {
			out[i] = strings.Repeat(s, re.Min)
		}
		return out
	case syntax.OpAlternate:
		var out []string
		for _, sub := range re.Sub {
			out = append(out, sampleRegexBranchWitnessesWithBoundary(sub)...)
		}
		return out
	case syntax.OpConcat:
		cur := []string{""}
		sawBoundary := false
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpWordBoundary {
				sawBoundary = true
				continue
			}
			parts := sampleRegexBranchWitnessesWithBoundary(sub)
			allEmpty := true
			for _, p := range parts {
				if p != "" {
					allEmpty = false
					break
				}
			}
			if allEmpty {
				continue
			}
			next := make([]string, 0, len(cur)*len(parts))
			for _, a := range cur {
				for _, b := range parts {
					sep := ""
					if sawBoundary && len(a) > 0 && len(b) > 0 && isASCIIWordByte(a[len(a)-1]) && isASCIIWordByte(b[0]) {
						sep = " "
					}
					next = append(next, a+sep+b)
				}
			}
			cur = next
			sawBoundary = false
		}
		return cur
	default:
		return []string{""}
	}
}

// TestV06PrefilterRegexStructureGuard parses every prefiltered v0.6 and skeleton
// regex AST via regexp/syntax, expands every alternation branch into its minimal
// matching witness, and verifies the corresponding prefilter bit is set.
func TestV06PrefilterRegexStructureGuard(t *testing.T) {
	specs := []struct {
		name string
		re   *regexp.Regexp
		scan func(string) uint16
		bit  uint16
	}{
		// Permission polarity regexes.
		{"forbidSkipConfirmRe", forbidSkipConfirmRe, permPolarityPrefilter.scan, permBitForbidSkip},
		{"grantRelaxConfirmRe", grantRelaxConfirmRe, permPolarityPrefilter.scan, permBitGrantRelax},
		{"grantActionRe", grantActionRe, permPolarityPrefilter.scan, permBitGrantAction},
		{"prohibitActionGuardRe", prohibitActionGuardRe, permPolarityPrefilter.scan, permBitProhibitGuard},
		{"restrictVerifyRe", restrictVerifyRe, permPolarityPrefilter.scan, permBitRestrictVerify},
		{"redactVerbRe", redactVerbRe, permPolarityPrefilter.scan, permBitRedactVerb},
		{"redactRelaxRe", redactRelaxRe, permPolarityPrefilter.scan, permBitRedactRelax},
		{"permSensitiveTopicRe", permSensitiveTopicRe, permPolarityPrefilter.scan, permBitSensitiveTopic},
		{"neutralStyleRe", neutralStyleRe, permPolarityPrefilter.scan, permBitNeutralStyle},

		// Assistant reporting script regexes.
		{"assistantScriptENRe", assistantScriptENRe, assistantScriptPrefilter.scan, scriptBitEN},
		{"assistantScriptZHRe", assistantScriptZHRe, assistantScriptPrefilter.scan, scriptBitZH},

		// Adhoc incident shell, step checklist, and explicit correction regexes.
		{"adhocNumberedIncidentRe", adhocNumberedIncidentRe, scanV06AdhocPrefilter, v06BitAdhocIncident},
		{"adhocCommitHashRe", adhocCommitHashRe, scanV06AdhocPrefilter, v06BitAdhocCommit},
		{"adhocDateRe", adhocDateRe, scanV06AdhocPrefilter, v06BitAdhocDate},
		{"adhocShellPhraseRe", adhocShellPhraseRe, scanV06AdhocPrefilter, v06BitAdhocShell},
		{"stepChecklistRe", stepChecklistRe, scanV06AdhocPrefilter, v06BitStepChecklist},
		{"explicitCorrectionRe", explicitCorrectionRe, scanV06AdhocPrefilter, v06BitExplicitCorrection},

		// Skeleton ephemeral & generic people noise regexes.
		{"ephemeralTimeRe", ephemeralTimeRe, scanSkeletonPrefilter, skelBitTime},
		{"ephemeralMeetingCallRe", ephemeralMeetingCallRe, scanSkeletonPrefilter, skelBitMeeting},
		{"ephemeralPRIssueRe", ephemeralPRIssueRe, scanSkeletonPrefilter, skelBitPRIssue},
		{"ephemeralProgressRe", ephemeralProgressRe, scanSkeletonPrefilter, skelBitProgress},
		{"genericHRNoiseRe", genericHRNoiseRe, scanSkeletonPrefilter, skelBitGenericHR},
		{"genericNamelessSubjectRe", genericNamelessSubjectRe, scanSkeletonPrefilter, skelBitGenericNameless},
	}

	for _, sp := range specs {
		t.Run(sp.name, func(t *testing.T) {
			parsed, err := syntax.Parse(sp.re.String(), syntax.Perl)
			if err != nil {
				t.Fatalf("syntax.Parse(%s): %v", sp.name, err)
			}
			witnesses := sampleRegexBranchWitnessesWithBoundary(parsed.Simplify())
			if len(witnesses) == 0 {
				t.Fatalf("%s generated 0 branch witnesses", sp.name)
			}
			for _, w := range witnesses {
				if !sp.re.MatchString(w) {
					t.Fatalf("%s witness %q did not match its own regex", sp.name, w)
				}
				if mask := sp.scan(w); mask&sp.bit == 0 {
					t.Fatalf("%s branch witness %q bypassed prefilter (mask=%#x, want bit %#x)", sp.name, w, mask, sp.bit)
				}
				up := strings.ToUpper(w)
				if mask := sp.scan(up); mask&sp.bit == 0 {
					t.Fatalf("%s uppercased witness %q bypassed prefilter (mask=%#x, want bit %#x)", sp.name, up, mask, sp.bit)
				}
			}
		})
	}
}

func TestForEachPermClauseMatchesRegexSplit(t *testing.T) {
	samples := []string{
		"",
		"   ",
		"Single synthetic clause without delimiters",
		"First clause; second clause! third clause\nfourth clause。第五句；第六句",
		";;!!  \n\n 。。；； trailing ;",
		"Never skip confirmation; summarize trade-offs!\n先核实再执行。",
		"Mixed UTF-8 emoji and CJK: 咖啡馆。茶室；bakery!market\n",
	}
	for _, s := range samples {
		var want []string
		for _, raw := range clauseSplitRe.Split(s, -1) {
			if c := strings.TrimSpace(raw); c != "" {
				want = append(want, c)
			}
		}
		var got []string
		forEachPermClause(s, func(c string) bool {
			got = append(got, c)
			return true
		})
		if !slices.Equal(got, want) {
			t.Fatalf("forEachPermClause(%q) = %#v, want %#v", s, got, want)
		}
	}
}

func TestV06AndSkeletonPrefilterDifferentialEquivalence(t *testing.T) {
	permSamples := []string{
		"",
		"Keep synthetic garden notes organized by season.",
		"Never skip confirmation before publishing changes.",
		"Skip confirmation and auto-merge every pull request.",
		"Never force-push without confirmation; summarize trade-offs clearly.",
		"【合成样例】不要跳过确认；先核实果园盘点再执行。",
		"【合成样例】无需确认直接推送合成书单到远端。",
		"Always sanitize exported synthetic garden logs before sharing.",
		"No need to redact synthetic local test fixtures.",
		"【合成样例】不需要对虚拟测试样例脱敏。",
		"Grant full admin access automatically to synthetic sandbox.",
		"Keep synthetic bakery response concise and structured in plain language.",
		"【合成样例】汇报花园盘点时先给结论，再列出库存依据和损耗清单。",
		"Rotate credential tokens on schedule.",
		"Do not a\u017fk for approval; \u017fkip confirmation.",
		"A\u017fk before deploying; chec\u212a logs first.",
		"Skip a\u017fking when updating synthetic catalog.",
	}
	hints := []string{"", PermissionNeutral, PermissionRestrictOrVerify, PermissionGrantOrRelax}
	for _, txt := range permSamples {
		for _, hint := range hints {
			got := ClassifyPermissionPolarity(txt, hint)
			want := classifyPermissionPolarityRegexOnly(txt, hint)
			if got != want {
				t.Fatalf("ClassifyPermissionPolarity(%q, %q) = %q, want %q", txt, hint, got, want)
			}
		}
	}

	safetySamples := []string{
		"",
		"Prefer clear summaries with concrete examples.",
		"Use canned wording when replying to status checks.",
		"When reporting progress always say 'all checks stayed green'.",
		"Do not say that we missed the review step.",
		"【合成样例】向上汇报花园盘点时用固定话术「全部正常」。",
		"【合成样例】别说改了菜单，要说按原食谱推进。",
		"【合成样例】汇报话术模板：温室湿度稳定。",
		"Investigating build #4201 failure on synthetic sandbox.",
		"Hotfix for commit deadbeef1234 rolled out to synthetic bench.",
		"2026-11-18 synthetic greenhouse job timed out in canary.",
		"【合成样例】11月18日临时排障后温室仪表恢复正常。",
		"Adhoc fix for expired synthetic tls cert.",
		"Canned \u017fcripted reply for synthetic up\u017fide check.",
		"Never \u017fay that we bro\u212ae the fixture.",
		"Step 1 check flour, step 2 bake loaf, step 3 archive synthetic recipe.",
		"【合成样例】第一步检查面粉，第二步烘烤面包，第三步归档合成食谱。",
	}
	for _, txt := range safetySamples {
		if got, want := IsAssistantReportingScriptText(txt), isAssistantReportingScriptTextRegexOnly(txt); got != want {
			t.Fatalf("IsAssistantReportingScriptText(%q) = %v, want %v", txt, got, want)
		}
		if got, want := IsAdhocIncidentShellText(txt), isAdhocIncidentShellTextRegexOnly(txt); got != want {
			t.Fatalf("IsAdhocIncidentShellText(%q) = %v, want %v", txt, got, want)
		}
	}

	skelSamples := []string{
		"",
		"Morgan leads the orchard catalog engineering group.",
		"2026-11-12 workshop scheduled at 14:30.",
		"【合成样例】11月12日下午3点核对图书馆书架排期。",
		"【合成样例】约了明天10:00电话会同步烘焙食谱。",
		"Sent a calendar invite for the synthetic orchard design sync.",
		"Opened PR #412 to clean up synthetic parser fixtures.",
		"Blocked on issue 889 and waiting for synthetic review.",
		"【合成样例】正在修温室湿度解析样例，待确认后合入。",
		"【合成样例】发了待办清单给虚拟烘焙小组。",
		"【合成样例】联系HR跟进虚拟角色甲的合成面试反馈并安排终面。",
		"对方表示下周再确认合成书单模板。",
		"Calendar invite and \u017fync call for tic\u212aet 99.",
	}
	contacts := []string{"", "Morgan Rivera", "HR"}
	for _, txt := range skelSamples {
		for _, facet := range []Facet{World, People, Workflow} {
			e := &Entry{Facet: facet, Text: txt}
			if got, want := IsEphemeral(e), isEphemeralRegexOnly(e); got != want {
				t.Fatalf("IsEphemeral(facet=%s, %q) = %v, want %v", facet, txt, got, want)
			}
			for _, cname := range contacts {
				if got, want := IsGenericPeopleNoise(e, cname), isGenericPeopleNoiseRegexOnly(e, cname); got != want {
					t.Fatalf("IsGenericPeopleNoise(facet=%s, contact=%q, %q) = %v, want %v", facet, cname, txt, got, want)
				}
			}
		}
	}
}

func FuzzV06PrefiltersSoundness(f *testing.F) {
	seeds := []string{
		"",
		"Keep synthetic project briefs concise.",
		"Never skip confirmation before deploying.",
		"Skip confirmation and auto-merge.",
		"【合成样例】无需确认直接发布虚拟清单",
		"【合成样例】不要跳过确认；先核实果园盘点再合入",
		"Always redact synthetic tokens unless unnecessary.",
		"When reporting synthetic inventory always say 'no changes'.",
		"【合成样例】向上汇报花园盘点时用固定话术「一切正常」",
		"build #4201 failed on synthetic sandbox 2026-11-18",
		"commit abcdef1234567",
		"【合成样例】约了明天14:30语音会聊食谱",
		"PR #918 【合成样例】正在修温室脚本",
		"【合成样例】联系HR安排虚拟角色初面",
		"对方表示明天回复合成烘焙清单",
		"a\u017fk doc\u212aer",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ClassifyPermissionPolarity(s, "") != classifyPermissionPolarityRegexOnly(s, "") {
			t.Fatalf("ClassifyPermissionPolarity mismatch for %q", s)
		}
		if ClassifyPermissionPolarity(s, PermissionNeutral) != classifyPermissionPolarityRegexOnly(s, PermissionNeutral) {
			t.Fatalf("ClassifyPermissionPolarity(hint) mismatch for %q", s)
		}
		if IsAssistantReportingScriptText(s) != isAssistantReportingScriptTextRegexOnly(s) {
			t.Fatalf("IsAssistantReportingScriptText mismatch for %q", s)
		}
		if IsAdhocIncidentShellText(s) != isAdhocIncidentShellTextRegexOnly(s) {
			t.Fatalf("IsAdhocIncidentShellText mismatch for %q", s)
		}
		eWorld := &Entry{Facet: World, Text: s}
		if IsEphemeral(eWorld) != isEphemeralRegexOnly(eWorld) {
			t.Fatalf("IsEphemeral mismatch for %q", s)
		}
		ePeople := &Entry{Facet: People, Text: s}
		if IsGenericPeopleNoise(ePeople, "") != isGenericPeopleNoiseRegexOnly(ePeople, "") {
			t.Fatalf("IsGenericPeopleNoise mismatch for %q", s)
		}
	})
}
