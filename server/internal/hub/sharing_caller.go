package hub

import (
	"context"
	"crypto/rand"
	"net/http"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Clarification/trusted-submission context keys and node-call envelope assembly stay in root (SHARE-1).

type trustedSubmissionKey struct{}
type clarificationRequestProofKey struct{}
type verifiedClarificationKey struct{}
type contentTaintAttestedKey struct{}

func contentTaintAttested(ctx context.Context) bool {
	_, mgr := callerOf(ctx)
	ok, _ := ctx.Value(contentTaintAttestedKey{}).(bool)
	return mgr || ok
}

func withClarificationRequestProof(r *http.Request, token string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), clarificationRequestProofKey{}, token))
}

func clarificationRequestProof(ctx context.Context) string {
	token, _ := ctx.Value(clarificationRequestProofKey{}).(string)
	return token
}

func withVerifiedClarification(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, verifiedClarificationKey{}, devicewire.Submission{
		ID: devicewire.SubmissionID(rand.Text()), Kind: devicewire.SubmissionApprovalClarification, OriginalText: text,
	})
}

// captureHumanSubmission runs the moved admission through the sharing service.
func (h *Hub) captureHumanSubmission(r *http.Request, text string) *http.Request {
	return h.sharing().CaptureHumanSubmission(r, text)
}

// captureOwnerAnswer reuses full-device admission, without carrying a human
// message submission. Owner-only operations also check the enrolled device binding.
func (h *Hub) captureOwnerAnswer(r *http.Request) *http.Request {
	return h.sharing().CaptureOwnerAnswer(r)
}

// attachNodeCaller excludes manager-originated device.call, regardless of any
// principal retained on a tool's transport. Reserved fields live in the envelope.
func attachNodeCaller(ctx context.Context, p *devicewire.NodeCall) {
	p.LegacyTodoStart, p.AllowTodoCreationID, p.ContentTaintAttested = isLegacyTodoStart(ctx), isAllowTodoCreationID(ctx), contentTaintAttested(ctx)
	if v, ok := verifiedDelegatedShareOf(ctx); ok && devicewire.IsSessionStart(p.Method) {
		caller, authority := v.Caller, v.Authority
		p.Caller, p.Authority, p.ShareMode, p.Submission = &caller, &authority, v.Mode, nil
		return
	}
	caller := devicewire.Caller{Kind: devicewire.CallerKindSystem}
	if _, manager := callerOf(ctx); !manager {
		if c := devicewire.CallerOf(ctx); c.Kind == devicewire.CallerKindDevice {
			caller = c
		}
	}
	p.Caller = &caller
	if submission, ok := ctx.Value(trustedSubmissionKey{}).(devicewire.Submission); caller.Kind == devicewire.CallerKindDevice && ok {
		p.Submission = &submission
	}
	if submission, ok := ctx.Value(verifiedClarificationKey{}).(devicewire.Submission); ok {
		p.Submission = &submission
	}
}
