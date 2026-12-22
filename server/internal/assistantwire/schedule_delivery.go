package assistantwire

// TaskDelivery sends a scheduled result to a group instead of the owner's DM.
// Without a thread ID each run starts a new card in the group.
type TaskDelivery struct {
	Channel  string         `json:"channel"`
	ChatID   FeishuChatID   `json:"chat_id"`
	ThreadID FeishuThreadID `json:"thread_id,omitempty"`
}
