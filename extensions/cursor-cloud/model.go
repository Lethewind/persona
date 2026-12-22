package main

// Shapes of the Cursor Cloud Agents API v1 (https://cursor.com/docs/cloud-agents-openapi.yaml). v1 separates a durable
// agent (ACTIVE or ARCHIVED) from its runs: every prompt creates a run, and execution status lives on the run.

// meInfo is ApiKeyInfo (GET /v1/me). userId and the owner's names are omitted for service account keys.
type meInfo struct {
	APIKeyName    string `json:"apiKeyName"`
	CreatedAt     string `json:"createdAt"`
	UserID        *int64 `json:"userId"`
	UserEmail     string `json:"userEmail"`
	UserFirstName string `json:"userFirstName"`
	UserLastName  string `json:"userLastName"`
}

// modelParam is a {id, value} pair of ModelRef.params and ModelVariant.params.
type modelParam struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

type modelParamDef struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Values      []struct {
		Value       string `json:"value"`
		DisplayName string `json:"displayName"`
	} `json:"values"`
}

type modelVariant struct {
	Params      []modelParam `json:"params"`
	DisplayName string       `json:"displayName"`
	Description string       `json:"description"`
	IsDefault   bool         `json:"isDefault"`
}

// modelItem is ModelListItem (GET /v1/models items).
type modelItem struct {
	ID          string          `json:"id"`
	DisplayName string          `json:"displayName"`
	Description string          `json:"description"`
	Aliases     []string        `json:"aliases"`
	Parameters  []modelParamDef `json:"parameters"`
	Variants    []modelVariant  `json:"variants"`
}

// repository is Repository (GET /v1/repositories items).
type repository struct {
	URL string `json:"url"`
}

type agentEnv struct {
	Type string `json:"type,omitempty"`
	Name string `json:"name,omitempty"`
}

// repoConfig is RepoConfig: url is required on every entry, also with prUrl.
type repoConfig struct {
	URL         string `json:"url"`
	StartingRef string `json:"startingRef,omitempty"`
	PRURL       string `json:"prUrl,omitempty"`
}

// agent is Agent, a superset of AgentSummary (GET /v1/agents items carry only the summary fields).
type agent struct {
	ID                  string       `json:"id"`
	Name                string       `json:"name"`
	Status              string       `json:"status"` // ACTIVE or ARCHIVED
	Env                 agentEnv     `json:"env"`
	URL                 string       `json:"url"`
	CreatedAt           string       `json:"createdAt"`
	UpdatedAt           string       `json:"updatedAt"`
	LatestRunID         string       `json:"latestRunId"`
	Repos               []repoConfig `json:"repos"`
	WorkOnCurrentBranch *bool        `json:"workOnCurrentBranch"`
	AutoCreatePR        *bool        `json:"autoCreatePR"`
	SkipReviewerRequest *bool        `json:"skipReviewerRequest"`
}

type gitBranch struct {
	RepoURL string `json:"repoUrl"`
	Branch  string `json:"branch"`
	PRURL   string `json:"prUrl"`
}

type runGit struct {
	Branches []gitBranch `json:"branches"`
}

// run is Run (GET /v1/agents/{id}/runs/{runId}).
type run struct {
	ID         string  `json:"id"`
	AgentID    string  `json:"agentId"`
	Status     string  `json:"status"`
	CreatedAt  string  `json:"createdAt"`
	UpdatedAt  string  `json:"updatedAt"`
	DurationMs *int64  `json:"durationMs"`
	Result     string  `json:"result"`
	Git        *runGit `json:"git"`
}

// agentPage is ListAgentsResponse.
type agentPage struct {
	Items      []agent `json:"items"`
	NextCursor string  `json:"nextCursor"`
}

// artifact is Artifact: path is relative to the workspace's artifacts/ directory.
type artifact struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	UpdatedAt string `json:"updatedAt"`
}

type artifactLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expiresAt"`
}

type modelRef struct {
	ID string `json:"id"`
}

type promptBody struct {
	Text string `json:"text"`
}

// launchBody is the CreateAgentRequest subset this extension sends (POST /v1/agents).
type launchBody struct {
	Prompt              promptBody   `json:"prompt"`
	Model               *modelRef    `json:"model,omitempty"`
	Name                string       `json:"name,omitempty"`
	Repos               []repoConfig `json:"repos"`
	WorkOnCurrentBranch *bool        `json:"workOnCurrentBranch,omitempty"`
	AutoCreatePR        *bool        `json:"autoCreatePR,omitempty"`
	SkipReviewerRequest *bool        `json:"skipReviewerRequest,omitempty"`
}

// launched is CreateAgentResponse.
type launched struct {
	Agent agent `json:"agent"`
	Run   run   `json:"run"`
}

// runStatusGroup buckets the run statuses: CREATING, RUNNING and WAITING_FOR_BACKGROUND_WORK are active; FINISHED,
// ERROR, CANCELLED and EXPIRED have ended.
func runStatusGroup(status string) string {
	switch status {
	case "CREATING", "RUNNING", "WAITING_FOR_BACKGROUND_WORK":
		return "running"
	case "FINISHED":
		return "finished"
	case "ERROR", "EXPIRED":
		return "attention"
	case "CANCELLED":
		return "cancelled"
	}
	return "other"
}

func runActive(status string) bool { return runStatusGroup(status) == "running" }
