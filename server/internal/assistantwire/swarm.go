package assistantwire

// RouteConversationSwarm is the read-only Swarm Board route for a Persona assistant conversation.
const RouteConversationSwarm = "GET /api/v1/assistant/conversations/{id}/swarm"

func init() { Routes = append(Routes, RouteConversationSwarm) }
