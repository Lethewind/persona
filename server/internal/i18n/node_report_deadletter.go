package i18n

// DeadLetterAlertText renders the owner-facing notification for a dead-lettered
// worker report in lang (en / zh-Hans / ja). Only the closed rejection class and
// task/report IDs enter the message; report text and rejection reasons never do.
func DeadLetterAlertText(lang Lang, class, todoID, reportID string) (title, body string) {
	causeKey := "node-report-deadletter.cause_arguments"
	switch class {
	case "delivery_pr":
		causeKey = "node-report-deadletter.cause_delivery_pr"
	case "criterion_pr_artifact":
		causeKey = "node-report-deadletter.cause_pr_artifact"
	}
	body = T(lang, "node-report-deadletter.body", Args{"cause": T(lang, causeKey)})
	if todoID != "" {
		body += T(lang, "node-report-deadletter.task_suffix", Args{"todo": todoID})
	}
	if reportID != "" {
		body += T(lang, "node-report-deadletter.report_suffix", Args{"report": reportID})
	}
	return T(lang, "node-report-deadletter.title"), body
}
