package parkwatch

import "fmt"

// HealthText renders the owner-facing snapshot health line of a parked task. The wording matches the assistant's
// Chinese snapshot style; untilText is the caller-formatted local deadline.
func HealthText(waitingOn, untilText, reason string, coveredBy bool) string {
	if coveredBy {
		return "由另一个在跑的任务承接，等它结束后回看" // i18n-ignore: the snapshot is the assistant's prompt
	}
	label := map[string]string{
		"owner_priority": "等用户定优先级", "someone_else": "等别人", "external_event": "等外部的事", // i18n-ignore: the snapshot is the assistant's prompt
		"date": "等到时间", "todo_handoff": "等另一条待办回传结果", // i18n-ignore: the snapshot is the assistant's prompt
	}[waitingOn]
	return fmt.Sprintf("已搁置到 %s（%s）：%s", untilText, label, reason) // i18n-ignore: the snapshot is the assistant's prompt
}
