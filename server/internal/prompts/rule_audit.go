package prompts

// RenderRuleAudit is the isolated evaluator's system instruction.
func RenderRuleAudit() string { return render("assistant/rule_audit", nil) }

// RenderRuleCorrection takes JSON containing only a trusted ledger rule ID and its count.
func RenderRuleCorrection(record string) string {
	return render("assistant/rule_correction", record)
}
