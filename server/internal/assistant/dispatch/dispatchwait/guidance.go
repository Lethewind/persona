package dispatchwait

// Guidance codes returned in RegisterResult.Code / the hub's wait answer. They are stable machine codes; the
// hub localizes them and renders the Agent-facing instruction. The guidance exists so a repeated status query or
// re-registration tells the worker to end its turn instead of polling.
const (
	GuidanceEndTurn        = "end_turn_no_poll"
	GuidanceAlreadyWaiting = "already_waiting_end_turn"
	GuidanceSatisfied      = "condition_already_met_resume"
	GuidanceRejected       = "wait_rejected_fallback"
)

// GuidanceFor maps a result code to the hub-facing guidance code. Unknown codes fall back to the generic end-turn
// instruction so the Agent never starts a model-driven poll loop.
func GuidanceFor(code string) string {
	switch code {
	case CodeAlreadyWaiting:
		return GuidanceAlreadyWaiting
	case CodeSatisfied:
		return GuidanceSatisfied
	case CodeRejected:
		return GuidanceRejected
	case CodeWaiting, "":
		return GuidanceEndTurn
	default:
		return GuidanceEndTurn
	}
}

// Instruction is the English fallback instruction the hub may embed when it does not localize. It contains no
// model-call suggestion and explicitly forbids polling; localized copies live in the hub i18n catalog.
func Instruction(code string) string {
	switch GuidanceFor(code) {
	case GuidanceAlreadyWaiting:
		return "This condition wait is already registered. End this turn; do not poll or repeat status queries. The hub resumes this task when the condition is met or at the timeout."
	case GuidanceSatisfied:
		return "The waited condition is already met. Resume the task now; do not register another wait."
	case GuidanceRejected:
		return "The condition is not a permitted or observable wait object. Continue with independent work or report to the supervisor; do not poll."
	default:
		return "Wait registered. End this turn now; do not poll or repeat status commands. The hub resumes this task when the condition is met or at the timeout."
	}
}
