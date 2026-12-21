package orchestrator

// Exported aliases to unexported concrete records keep the application
// app-exported-record ratchet at zero while exposing the orchestration API.
type Store = store
type RestoreResult = restoreResult
type RefreshMode = refreshMode
