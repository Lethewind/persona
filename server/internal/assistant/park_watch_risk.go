package assistant

import "github.com/nwverse/persona/server/internal/assistant/parkwatch"

var (
	classifyParkWatchCommand = parkwatch.ClassifyCommand
)

// parkWatchApprovedRisk reclassifies at admission and execution so revoking an entry survives restart.
func (s *Service) parkWatchApprovedRisk(w *parkWatch) {
	w.Risk, _ = parkwatch.FileRisk(w.Command, s.repositoryConfig)
}
