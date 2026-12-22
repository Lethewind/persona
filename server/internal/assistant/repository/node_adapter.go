package repository

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func (r Registry) nodeRepoGet(ctx context.Context, info ProviderInfo, remote string, check bool) (Parsed, error) {
	host, _ := RemoteHost(remote) // ParseProvider checked the remote against the provider.
	out, _, err := callNodeAdapter[repositorywire.AdapterRepoGetResult](ctx, r.NodeAdapters, info.ID, []string{host}, repositorywire.AdapterOpRepoGet,
		repositorywire.AdapterRepoGetParams{URL: remote, Check: check})
	if err != nil {
		return Parsed{}, err
	}
	parsed := Parsed{
		Identity:     Identity{Provider: info.ID, InstanceURL: out.InstanceURL, Path: out.Path, CanonicalURL: out.CanonicalURL},
		ProviderName: info.Name,
		DisplayName:  out.DisplayName,
	}
	if out.CloneURL != out.CanonicalURL {
		parsed.CloneURL = out.CloneURL
	}
	return parsed, nil
}

func (r Registry) nodeLinkResolve(ctx context.Context, repo Identity, in LinkInput) (repositorywire.AdapterLinkResolveResult, repositorywire.AdapterInfo, error) {
	if err := CheckLinkInput(in); err != nil {
		return repositorywire.AdapterLinkResolveResult{}, repositorywire.AdapterInfo{}, err
	}
	info, _, err := r.Provider(ctx, "", repo.Provider)
	if err != nil {
		return repositorywire.AdapterLinkResolveResult{}, repositorywire.AdapterInfo{}, err
	}
	if _, err := CheckParseAnswer(info, ParseAnswer{InstanceURL: repo.InstanceURL, Path: repo.Path, CanonicalURL: repo.CanonicalURL}); err != nil {
		return repositorywire.AdapterLinkResolveResult{}, repositorywire.AdapterInfo{}, Problem("link_repository_mismatch")
	}
	host, _ := RemoteHost(repo.InstanceURL)
	hosts := []string{host}
	if in.URL != "" {
		if err := CheckProviderRemote(info, in.URL); err != nil {
			return repositorywire.AdapterLinkResolveResult{}, repositorywire.AdapterInfo{}, Problem("link_repository_mismatch")
		}
		if linkHost, _ := RemoteHost(in.URL); linkHost != host {
			hosts = append(hosts, linkHost)
		}
	}
	return callNodeAdapter[repositorywire.AdapterLinkResolveResult](ctx, r.NodeAdapters, info.ID, hosts, repositorywire.AdapterOpLinkResolve,
		repositorywire.AdapterLinkResolveParams{Repo: repo, URL: in.URL, Kind: repositorywire.AdapterLinkKind(in.Kind), Number: in.Number})
}

// NodeReviewStatus reads a resolved review on a Node adapter. Capabilities belong to the registration that
// answered link.resolve, since machines sharing an adapter ID can advertise different operations.
func (r Registry) NodeReviewStatus(ctx context.Context, repo Identity, url string) (ReviewStatus, error) {
	link, registration, err := r.nodeLinkResolve(ctx, repo, LinkInput{URL: url})
	if err != nil {
		return ReviewStatus{}, err
	}
	if link.Kind != repositorywire.AdapterLinkPullRequest {
		return ReviewStatus{}, ErrNotReviewRequest
	}
	if !registration.Allows(repositorywire.AdapterOpPRGet) {
		if link.State == "" {
			return ReviewStatus{Repository: repo, CanonicalURL: link.CanonicalURL}, ErrReviewUnsupported
		}
		return ReviewStatus{State: string(link.State), Title: link.Title, Repository: repo, CanonicalURL: link.CanonicalURL}, nil
	}
	host, _ := RemoteHost(repo.InstanceURL)
	detail, _, err := callNodeAdapter[repositorywire.AdapterPRGetResult](ctx, r.NodeAdapters, repo.Provider, []string{host}, repositorywire.AdapterOpPRGet,
		repositorywire.AdapterPRGetParams{Repo: repo, URL: link.CanonicalURL, Number: link.Number})
	if err != nil {
		return ReviewStatus{}, err
	}
	status, err := CheckPRStatusAnswer(PRStatusAnswer{
		State: string(detail.State), MergeCommit: detail.MergeCommit, HeadSHA: detail.HeadSHA, HeadRef: detail.HeadRef,
		BaseRef: detail.BaseRef, Author: detail.Author, ViewerIsAuthor: &detail.ViewerIsAuthor,
	})
	if err != nil {
		return ReviewStatus{}, err
	}
	status.Title = cmp.Or(ObservedLinkTitle(detail.Title), link.Title)
	status.Repository, status.CanonicalURL = repo, link.CanonicalURL
	status.Draft, status.Mergeable = detail.Draft, detail.Mergeable
	status.ReviewState, status.CIState = detail.ReviewState, detail.CIState
	status.UpdatedAt, _ = time.Parse(time.RFC3339, detail.UpdatedAt)
	if status.Merged() {
		status.TerminalAt, _ = time.Parse(time.RFC3339, detail.MergedAt)
		if detail.CanonicalURL == link.CanonicalURL && detail.Number == link.Number {
			proof := taskworkspace.MergeProof{Repository: repo, PRURL: detail.CanonicalURL, HeadOID: repositorywire.CommitOID(detail.HeadSHA), ResultOID: repositorywire.CommitOID(detail.MergeCommit), MergedAt: status.TerminalAt}
			if proof.Valid() {
				status.MergeProof = &proof
			}
		}
	}
	return status, nil
}

func callNodeAdapter[Result, Params any](ctx context.Context, nodes NodeAdapters, provider string, hosts []string, op repositorywire.AdapterOp, params Params) (Result, repositorywire.AdapterInfo, error) {
	var out Result
	if nodes == nil {
		return out, repositorywire.AdapterInfo{}, missingProvider(provider)
	}
	id, _ := repositorywire.SplitNodeAdapterProvider(provider)
	encoded, err := json.Marshal(params)
	if err != nil {
		return out, repositorywire.AdapterInfo{}, err
	}
	req := repositorywire.AdapterCallRequest{AdapterID: repositorywire.AdapterID(id), Op: op, Params: encoded}
	registration, reply, err := nodes.CallAdapter(ctx, hosts, req)
	if err != nil {
		return out, registration, err
	}
	if !reply.OK {
		if reply.Error == nil || !reply.Error.Code.Valid() || len(reply.Data) != 0 {
			return out, registration, &AnswerError{Why: "invalid adapter error response"}
		}
		return out, registration, nodeAdapterError(registration.Name, *reply.Error)
	}
	if reply.Error != nil {
		return out, registration, &AnswerError{Why: "adapter success also contains an error"}
	}
	data, err := repositorywire.CheckAdapterData(registration, req, reply.Data)
	if err != nil {
		return out, registration, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, registration, &AnswerError{Why: "invalid adapter result"}
	}
	return out, registration, nil
}

func nodeAdapterError(name string, err repositorywire.AdapterError) *ProviderError {
	code := "failed"
	switch err.Code {
	case repositorywire.AdapterErrorNotFound, repositorywire.AdapterErrorNotSignedIn, repositorywire.AdapterErrorRefused:
		code = string(err.Code)
	}
	return &ProviderError{Code: code, Provider: name, Why: repositorywire.OneLine(err.Message, 200), SourceKind: repositorywire.ProviderSourceNodeAdapter}
}
