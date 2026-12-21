// Package repository checks repository metadata for the assistant. Its shared
// identity and task binding contract remains available through type aliases.
package repository

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Identity = repositorywire.Identity

var ErrRemote = repositorywire.ErrRemote

const ReferenceProvider = repositorywire.ReferenceProvider

func Parse(remote, provider string) (Identity, error) { return repositorywire.Parse(remote, provider) }

func ParseReference(remote string) (Identity, error) { return repositorywire.ParseReference(remote) }

// ValidAgentCheckURL validates a link the user can open as evidence. No server request is made to it.
func ValidAgentCheckURL(raw string) bool {
	if len(raw) > 2048 || strings.Contains(raw, "\\") || strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") != strings.Contains(host, ":") ||
		(strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	// A fragment can carry credentials too, for example an OAuth access token. Ordinary anchors are allowed.
	for _, part := range []string{u.RawQuery, u.EscapedFragment()} {
		params, err := url.ParseQuery(part)
		if err != nil {
			return false
		}
		for key := range params {
			key = strings.ToLower(key)
			if slices.Contains(credentialKeys, key) {
				return false
			}
			switch key {
			case "sig", "auth_token", "client_secret", "x-amz-credential", "x-amz-signature", "x-amz-security-token", "x-goog-signature":
				return false
			}
		}
	}
	return true
}

// CanonicalBindingOrigin normalizes a repository binding's instance URL and path to lowercase host/path.
func CanonicalBindingOrigin(instanceURL, repoPath string) string {
	u, err := url.Parse(strings.TrimSpace(instanceURL))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		host = net.JoinHostPort(host, port)
	}
	cleanPath := strings.TrimSuffix(strings.Trim(strings.TrimSpace(repoPath), "/"), ".git")
	if cleanPath == "" {
		return ""
	}
	return strings.ToLower(host + "/" + cleanPath)
}

// MatchBindingOriginIndex returns the index of the first binding matching origin, or -1 if none matches.
func MatchBindingOriginIndex(origin string, count int, at func(i int) (instanceURL, repoPath string)) int {
	origin = strings.ToLower(strings.TrimSpace(origin))
	if origin == "" || strings.HasPrefix(origin, "file:") || strings.Contains(origin, "@") {
		return -1
	}
	for i := range count {
		if CanonicalBindingOrigin(at(i)) == origin {
			return i
		}
	}
	return -1
}

// SingleAutomaticTaskRepository returns the unique automatic repository in repos, or (nil, false) if 0 or 2+.
func SingleAutomaticTaskRepository(repos []TaskRepository, isAuto func(TaskRepository) bool) (*TaskRepository, bool) {
	var chosen *TaskRepository
	for i := range repos {
		if !isAuto(repos[i]) {
			continue
		}
		if chosen != nil {
			return nil, false
		}
		chosen = &repos[i]
	}
	return chosen, chosen != nil
}

// SharedBranchContainerRepoIDs returns the automatic repository IDs when at least two are present,
// at least one opts into shared_branch, and none opts into isolated.
func SharedBranchContainerRepoIDs(repos []TaskRepository, isAuto func(TaskRepository) bool, workflowOf func(TaskRepository) string) []string {
	hasShared := false
	ids := make([]string, 0, len(repos))
	for _, row := range repos {
		if !isAuto(row) {
			continue
		}
		ids = append(ids, row.RepoID)
		switch workflowOf(row) {
		case TaskWorkflowSharedBranch:
			hasShared = true
		case TaskWorkflowIsolated:
			return nil
		}
	}
	if !hasShared || len(ids) < 2 {
		return nil
	}
	return ids
}

// ValidMetadataText reports whether value is valid UTF-8 within maxRunes and free of control/format runes.
func ValidMetadataText(value string, maxRunes int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= maxRunes && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf)
	})
}

// PathName extracts the trailing path segment clipped to maxLen bytes.
func PathName(path string, maxLen int) string {
	name := path[strings.LastIndex(path, "/")+1:]
	return name[:min(len(name), maxLen)]
}

// ResolveBindingIdentity parses rawURL/provider and resolves its clone URL and default name.
func ResolveBindingIdentity(rawURL, provider string, cloneURL *string, reference bool, name string, maxName int) (Identity, string, string, string) {
	var id Identity
	var err error
	if reference {
		id, err = ParseReference(rawURL)
		if err != nil || provider != "" && provider != ReferenceProvider {
			return Identity{}, "", "", "remote"
		}
	} else {
		id, err = Parse(rawURL, provider)
		if err != nil {
			return Identity{}, "", "", "remote"
		}
	}
	clone := ""
	if cloneURL != nil {
		transport, cerr := CloneTransport(*cloneURL, id)
		if cerr != nil {
			return Identity{}, "", "", "remote"
		}
		clone = transport
	} else if reference && rawURL != id.CanonicalURL {
		clone = rawURL
	}
	if reference && strings.TrimSpace(name) == "" {
		name = PathName(id.Path, maxName)
	}
	return id, clone, name, ""
}

// ValidateBindingDetails trims and validates repository name, purpose, aliases, task workflow, and agent check URL.
func ValidateBindingDetails(name, purpose string, aliases []string, taskWorkflow, agentCheckURL string, maxName int) (string, string, []string, string, string) {
	name, purpose = strings.TrimSpace(name), strings.TrimSpace(purpose)
	if !ValidMetadataText(name, maxName) || !ValidMetadataText(purpose, 500) || len(aliases) > 10 {
		return "", "", nil, "", "metadata"
	}
	var outAliases []string
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" || !ValidMetadataText(alias, 80) {
			return "", "", nil, "", "metadata"
		}
		if !slices.ContainsFunc(outAliases, func(v string) bool { return strings.EqualFold(v, alias) }) {
			outAliases = append(outAliases, alias)
		}
	}
	wf, wfErr := NormalizeTaskWorkflow(taskWorkflow)
	if wfErr != "" {
		return "", "", nil, "", "metadata"
	}
	if agentCheckURL != "" && !ValidAgentCheckURL(agentCheckURL) {
		return "", "", nil, "", "agent_check_url"
	}
	return name, purpose, outAliases, wf, ""
}

// ProblemHTTPStatus maps a repository problem code to its HTTP status (or 0 when unknown).
func ProblemHTTPStatus(code string) int {
	switch code {
	case "store":
		return http.StatusServiceUnavailable
	case "remote", "metadata", "agent_check_url":
		return http.StatusBadRequest
	case "duplicate", "conflict", "full":
		return http.StatusConflict
	case "not_found":
		return http.StatusNotFound
	case "readonly":
		return http.StatusForbidden
	default:
		return 0
	}
}

// DecodeStrictBody decodes one bounded strict JSON object (no unknown fields, no trailing values).
func DecodeStrictBody(w http.ResponseWriter, r *http.Request, out any, maxBytes int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return false
	}
	return d.Decode(new(any)) == io.EOF
}

// PreserveBindingFields carries forward verification, clone URL, and agent check URL across matching updates.
func PreserveBindingFields(prevID, curID Identity, prevVerified, curVerified time.Time, prevClone, curClone, prevCheck, curCheck string) (time.Time, string, string) {
	if prevID == curID {
		if !prevVerified.IsZero() {
			curVerified = prevVerified
		}
		if curClone == "" {
			curClone = prevClone
		}
	}
	if prevID.CanonicalURL != curID.CanonicalURL {
		curCheck = ""
	} else if curCheck == "" {
		curCheck = prevCheck
	}
	return curVerified, curClone, curCheck
}

// HasSharedBranchWorkflow reports whether any repository entry at index 0..count-1 uses shared_branch.
func HasSharedBranchWorkflow(count int, workflowAt func(i int) string) bool {
	for i := range count {
		if workflowAt(i) == TaskWorkflowSharedBranch {
			return true
		}
	}
	return false
}

// FindTaskRepositoryBindingIndex matches row by repo ID first, then by repository identity equality.
func FindTaskRepositoryBindingIndex(count int, idAt func(i int) string, sameAt func(i int) bool, repoID string) int {
	for i := range count {
		if idAt(i) == repoID {
			return i
		}
	}
	for i := range count {
		if sameAt(i) {
			return i
		}
	}
	return -1
}

// NormalizeProviderError wraps err as a ProviderError naming the provider (its own words,
// else saved, else the contribution id), capping Why to 200 runes.
func NormalizeProviderError(err error, provider, saved string) *ProviderError {
	var out ProviderError
	var pe *ProviderError
	var answer *AnswerError
	switch {
	case errors.As(err, &pe):
		out = *pe
	case errors.As(err, &answer):
		out = ProviderError{Code: "failed", Why: "an answer Persona refused: " + answer.Why}
	default:
		out = ProviderError{Code: "failed", Why: err.Error()}
	}
	if id, node := repositorywire.SplitNodeAdapterProvider(provider); node {
		out.SourceKind = repositorywire.ProviderSourceNodeAdapter
		if out.Provider == "" || out.Provider == id {
			out.Provider = cmp.Or(saved, id)
		}
	}
	if out.Provider == "" {
		out.Provider = saved
	}
	if out.Provider == "" {
		_, out.Provider, _ = SplitExtensionProvider(provider)
	}
	if utf8.RuneCountInString(out.Why) > 200 {
		out.Why = string([]rune(out.Why)[:199]) + "…"
	}
	return &out
}

// ProviderErrorCode maps a ProviderError code to the catalog / task-repository code namespace.
func ProviderErrorCode(pe *ProviderError, providersStartingCode string) string {
	switch pe.Code {
	case "no_provider", "provider_off", providersStartingCode:
		return pe.Code
	case "not_found", "not_signed_in", "refused":
		return "provider_" + pe.Code
	}
	return "provider_failed"
}

// ProviderErrorMessageCode selects node-specific guidance while preserving existing API codes.
func ProviderErrorMessageCode(pe *ProviderError, code string) string {
	if pe.SourceKind == repositorywire.ProviderSourceNodeAdapter {
		switch code {
		case "no_provider", "provider_off", "provider_not_signed_in":
			return "node_" + code
		}
	}
	return code
}

// SortCustomProviders sorts custom providers (after Builtins()) by case-insensitive name, name, and ID.
func SortCustomProviders(out []ProviderInfo) {
	n := len(Builtins())
	if len(out) <= n {
		return
	}
	slices.SortStableFunc(out[n:], func(a, b ProviderInfo) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
}

// IsCustomProviderAddress reports whether a custom provider may claim (provider, rawURL).
func IsCustomProviderAddress(provider, rawURL string) bool {
	if provider != "" {
		return IsCustomProvider(provider)
	}
	host, ok := RemoteHost(rawURL)
	return ok && !slices.Contains(BuiltinHosts, host)
}
