// supervisorwait.go classifies an Agent self-service wait_until whose reason is really an internal
// collaboration action (the supervisor merging, approving or ruling) rather than an observable
// external event. Such a wait used to be stamped next_actor=external and parked silently, so the
// supervisor never received a review/decide signal (upstream #33716 covered only the supervisor
// task_review path). The root package calls AgentWaitAdmission from the Agent wait_until path and
// stays line-neutral by delegating classification, the shared parkwatch gate and the copy here.
//
// The match tables are prose data compared against Agent-written reason/target/wake strings, never
// displayed; the CJK rows carry the same i18n-ignore annotation as guard.go. The rule stays generic
// for the public repository: no internal service or person name appears here.
//
//persona:layer library
package parkwaitguard

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
)

// supervisorActors name the unambiguous internal orchestration role whose action the wait is on.
// External collaborators (reviewers, maintainers, repository owners) and the human task owner are
// deliberately absent: in the public product they are outside systems the Agent may observe with a
// bound PR/card condition, and owner cards already pass parkwatch.Admission via ownerHasCard.
var supervisorActors = []string{
	"supervisor", "the supervisor", "supervising",
	"主管", "督办", "负责人", "领导", // i18n-ignore: literal match data
}

// supervisorActions name the internal action the named supervisor takes. Merge of a prepared change
// and an approval/ruling are the F2 shapes.
var supervisorActions = []string{
	"merge", "merging", "merged", "land the", "approve", "approval", "approved", "sign off",
	"sign-off", "signoff", "ruling", "rule on", "decide", "decision", "call on",
	"合并", "合入", "审批", "批准", "核准", "签批", "裁定", "裁决", "拍板", "定夺", // i18n-ignore: literal match data
	"决策", "决定", // i18n-ignore: literal match data
}

// decisionActions are the strongest person-owned outcomes. A bare "waiting for approval/ruling"
// without any observable object is the silent-park shape even when no role is named. A bare merge is
// deliberately absent: an objective PR merge is a first-class wait_until condition.
var decisionActions = []string{
	"approval", "approve", "approved", "sign off", "sign-off", "signoff", "ruling", "rule on",
	"decision", "decide",
	"审批", "批准", "核准", "签批", "裁定", "裁决", "拍板", "定夺", // i18n-ignore: literal match data
}

// externalMarkers name observable outside systems, objects and workflow bindings. A bare approval or
// decision inside such a frame is that system's own workflow (a ticket/permission platform, an
// objective pull request, an owner confirmation card), not the Persona supervisor's action. Latin
// tokens match on boundaries; multi-word phrases match as substrings.
var externalMarkers = []string{
	"ci", "cd", "hive", "hadoop", "spark", "flink", "yarn", "dorado", "airflow", "jenkins",
	"github actions", "gitlab ci", "circleci", "teamcity", "buildkite", "pipeline", "workflow",
	"deploy", "deployment", "release", "build", "batch", "job", "ticket", "jira", "servicenow",
	"platform", "webhook", "external", "registry", "rollout", "staging", "pr", "mr", "issue",
	"pull request", "merge request", "github", "gitlab", "git", "http", "url", "permission",
	"access", "grant", "quota", "pid", "receipt", "reviewer", "maintainer", "card",
	"工单", "平台", "流水线", "部署", "发布", "构建", "编译", "跑批", "批处理", "作业", // i18n-ignore: literal match data
	"系统", "外部", "网关", "集群", "实例", "订单", "审批流", "权限", "授权", "申请单", // i18n-ignore: literal match data
	"审批单", "回执", "预发", "环境", "卡片", "确认卡", "生产", "路由", "评审人", "评审", // i18n-ignore: literal match data
}

// supWaitMarkers frame the action as the thing still waited for. A sentence that merely plans
// ("I will merge once CI is green") has no wait frame and stays the Agent's own work.
var supWaitMarkers = []string{
	"wait for", "waiting for", "waited for", "awaiting", "await ", "blocked on", "blocked by",
	"pending", "waiting on", "wait until", "waiting until", "wait till", "waiting to",
	"等待", "等", "待", "等候", "等到", // i18n-ignore: literal match data
}

// SupervisorWaitRefusalError marks a refused Agent wait whose guidance must reach the Agent
// verbatim instead of being augmented with generic condition examples.
type SupervisorWaitRefusalError struct{ guidance string }

func (e *SupervisorWaitRefusalError) Error() string { return e.guidance }

// IsSupervisorWaitRefusal reports whether err is the supervisor-collaboration refusal.
func IsSupervisorWaitRefusal(err error) bool {
	var target *SupervisorWaitRefusalError
	return errors.As(err, &target)
}

// AgentWaitAdmission is the Agent self-service wait_until gate. The stamped evidence always says
// next_actor=external, which is exactly how an internal supervisor merge/approval/ruling masquerades;
// the prose classifier recovers the real actor. That actor is then run through the SAME
// parkwatch.Admission rule the supervisor task_review path uses, so the two admission paths cannot
// drift: a classified internal actor is refused by the shared gate and translated into the
// Agent-facing report guidance, while a genuine external wait keeps the object/clock admission.
// externalObject reports whether the stamped evidence names an observable object
// (watch/URL/PR/deploy/...); the root computes it from the built evidence.
func AgentWaitAdmission(reason, target, wake string, externalObject bool) error {
	actor := "external"
	if AgentSupervisorWaitRefusal(reason, target, wake) != "" {
		actor = "internal"
	}
	if err := parkwatch.Admission(actor, externalObject, false); err != nil {
		if actor == "internal" {
			return &SupervisorWaitRefusalError{guidance: SupervisorWaitGuidance()}
		}
		return err
	}
	return nil
}

// AgentSupervisorWaitRefusal returns the refusal guidance when the supplied prose fields describe a
// wait on an internal supervisor collaboration action, and "" for genuine external waits.
func AgentSupervisorWaitRefusal(parts ...string) string {
	text := strings.ToLower(strings.Join(parts, "\n"))
	if strings.TrimSpace(text) == "" {
		return ""
	}
	for _, clause := range splitClauses(text) {
		if clauseIsSupervisorActionWait(clause) {
			return SupervisorWaitGuidance()
		}
	}
	// A bare person decision with no named supervisor is only refused when the whole description
	// lacks any observable external frame; otherwise it is an external platform/PR/card workflow.
	if clauseIsBareDecisionWait(text) && !containsMarker(text, externalMarkers) {
		return SupervisorWaitGuidance()
	}
	return ""
}

func clauseIsSupervisorActionWait(clause string) bool {
	return containsMarker(clause, supWaitMarkers) &&
		containsMarker(clause, supervisorActors) &&
		containsMarker(clause, supervisorActions)
}

func clauseIsBareDecisionWait(text string) bool {
	for _, clause := range splitClauses(text) {
		if containsMarker(clause, supWaitMarkers) && containsMarker(clause, decisionActions) {
			return true
		}
	}
	return false
}

// containsMarker matches CJK markers by substring. Latin markers of at least four letters and
// multi-word phrases match as substrings so dotted hosts ("github.com") and phrases work; short
// Latin tokens ("ci", "pr", "mr", "cd") match on token boundaries so "ci" does not hit "decision".
// guard.go's containsAny is substring-only and unsuitable for these tables.
func containsMarker(text string, markers []string) bool {
	tokens := latinTokens(text)
	for _, marker := range markers {
		switch {
		case isCJK(marker):
			if strings.Contains(text, marker) {
				return true
			}
		case strings.ContainsAny(marker, " "), len(marker) >= 4:
			if strings.Contains(text, marker) {
				return true
			}
		default:
			if tokens[marker] {
				return true
			}
		}
	}
	return false
}

// SupervisorWaitGuidance is the executable refusal copy. It names report_to_supervisor as the path
// that actually signals the supervisor, and keeps a bound objective condition as the legitimate
// alternative once the supervisor owns the action.
func SupervisorWaitGuidance() string {
	return "wait_until is refused: the reason waits on an internal collaboration action " +
		"(the supervisor merging a change, approving a request, or ruling on a decision), " +
		"not on an observable external event. Parking here would be a silent self-park: the " +
		"supervisor would receive no review or decision signal. Use report_to_supervisor now and " +
		"name the exact change/request and the action needed (merge, approve or decide), then end " +
		"this turn. If the supervisor already owns that action and you only need to observe an " +
		"objective result, register a bound external condition instead: a URL with pr_event " +
		"(merged/terminal/terminal_or_review), deploy_contains, or a runnable watch on CI, the " +
		"pipeline or the deploy status."
}
