package projection

import "encoding/json"

// ReviewBlockedNewRound: the task's agent started a round of work that has not been judged yet, so accepted is refused.
const ReviewBlockedNewRound = "new_round_pending"

// ReviewStateOf is the review object task_get adds for an open supervised task before the model calls task_review
// (#36515): supervisor is the conversation that supervises it, here says the asking conversation may review it, and
// newRound says an accepted review would be refused for the agent's unjudged new round. A refusal the model can see
// coming costs no failed call.
func ReviewStateOf(supervisor string, here, newRound bool) json.RawMessage {
	st := struct {
		Supervisor        string   `json:"supervisor"`
		Here              bool     `json:"here"`
		AcceptedBlockedBy []string `json:"accepted_blocked_by,omitempty"`
		Next              string   `json:"next,omitempty"`
	}{Supervisor: supervisor, Here: here}
	switch {
	case !here:
		st.Next = "Only the supervising conversation reviews this task: send what you found there with conversation_send, or leave it."
	case newRound:
		st.Next = "accepted is refused until the agent's new round is judged; wait for the next supervision message."
	}
	if newRound {
		st.AcceptedBlockedBy = []string{ReviewBlockedNewRound}
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return nil
	}
	return raw
}
