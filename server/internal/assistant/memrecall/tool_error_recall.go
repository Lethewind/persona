package memrecall

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ToolErrorAntidoteMaxBytes is the hard UTF-8 byte ceiling for one
	// first-error antidote returned on a local shell/CLI tool failure.
	ToolErrorAntidoteMaxBytes = 256
	// ToolErrorRecallTimeout keeps PostToolUseFailure strictly non-blocking.
	ToolErrorRecallTimeout = 150 * time.Millisecond
)

// ToolErrorInput holds the verified session context and normalized error
// coordinates for one local shell/CLI tool_error recall request.
type ToolErrorInput struct {
	enabled     bool
	sessionID   wire.MemoryBriefSessionID
	toolScope   string
	errorSig    string
	projects    []string
	ownership   SpaceOwnership
	timeout     time.Duration
	itemAllowed func(context.Context, string, wire.MemoryRecallItemID) bool
}

// NewToolErrorInput constructs a ToolErrorInput for one PostToolUseFailure
// recall attempt.
func NewToolErrorInput(enabled bool, sessionID wire.MemoryBriefSessionID, toolScope, errorSig string, ownership SpaceOwnership) ToolErrorInput {
	return ToolErrorInput{
		enabled:   enabled,
		sessionID: sessionID,
		toolScope: toolScope,
		errorSig:  errorSig,
		ownership: ownership,
	}
}

func (in ToolErrorInput) WithProjects(v []string) ToolErrorInput {
	in.projects = slices.Clone(v)
	return in
}
func (in ToolErrorInput) WithTimeout(v time.Duration) ToolErrorInput { in.timeout = v; return in }

// WithItemAllowed attaches a server-side item admission predicate evaluated
// with the authenticated recall provider ID and item ID before rendering or
// session deduplication accounting.
func (in ToolErrorInput) WithItemAllowed(fn func(context.Context, string, wire.MemoryRecallItemID) bool) ToolErrorInput {
	in.itemAllowed = fn
	return in
}

// ExecuteToolErrorRecall invokes O(1) memory.recall(trigger="tool_error"),
// returning at most one <= 256 B antidote deduplicated once per (session_id, item_id).
// Any timeout, extension error, unsupported method or disabled switch fails open
// with an empty reply.
func ExecuteToolErrorRecall(
	ctx context.Context,
	caller RecallCaller,
	ledger *TurnRecallLedger,
	in ToolErrorInput,
) assistantwire.ToolErrorRecallReply {
	if !in.enabled || caller == nil {
		return assistantwire.ToolErrorRecallReply{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session := strings.TrimSpace(string(in.sessionID))
	scope := strings.TrimSpace(in.toolScope)
	sig := strings.TrimSpace(in.errorSig)
	if session == "" || scope == "" || sig == "" {
		return assistantwire.ToolErrorRecallReply{}
	}
	projects := MergeRecallProjects(in.projects, "")
	ownership := in.ownership.withProjects(projects)
	domain, ok := ResolveRecallDomainFor(ownership)
	if !ok {
		return assistantwire.ToolErrorRecallReply{}
	}
	callerScene := ResolveCallerScene(ownership)
	authTiers := sceneuse.NormalizeAuthorizedTiers(callerScene, ownership.authorizedTiers)
	isPrivate := IsOwnerPrivateSpace(ownership)

	timeout := ToolErrorRecallTimeout
	if in.timeout > 0 {
		timeout = in.timeout
	}
	budgetMS := int(timeout / time.Millisecond)
	if budgetMS < 1 {
		budgetMS = 1
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	excludeIDs := ledger.ToolErrorSeenIDs(session)
	params := wire.MemoryRecallParams{
		SessionID:           in.sessionID,
		Trigger:             wire.MemoryRecallTriggerToolError,
		Domain:              domain,
		Space:               strings.TrimSpace(in.ownership.space),
		IsOwnerPrivateSpace: isPrivate,
		CallerScene:         callerScene,
		AuthorizedTiers:     authTiers,
		Projects:            projects,
		ToolScopes:          []string{scope},
		ErrorSig:            sig,
		ExcludeIds:          excludeIDs,
		MaxBytes:            ToolErrorAntidoteMaxBytes,
		BudgetMs:            budgetMS,
	}

	var (
		res   wire.MemoryRecallResult
		extID string
		err   error
	)
	if pc, ok := caller.(RecallProviderCaller); ok {
		res, extID, err = pc.MemoryRecallWithProvider(callCtx, "", params)
	} else {
		res, err = caller.MemoryRecall(callCtx, "", params)
	}
	if err != nil || len(res.Items) == 0 {
		return assistantwire.ToolErrorRecallReply{}
	}
	source := strings.TrimSpace(extID)
	for _, it := range res.Items {
		if !recallItemAllowedForScene(it, callerScene, strings.TrimSpace(in.ownership.space), string(domain), authTiers) {
			continue
		}
		if in.itemAllowed != nil && !in.itemAllowed(callCtx, source, it.ID) {
			continue
		}
		antidote := collapseSingleLine(it.DoInstead)
		if antidote == "" {
			antidote = collapseSingleLine(it.Text)
		}
		antidote = TruncateUTF8Bytes(antidote, ToolErrorAntidoteMaxBytes)
		if antidote == "" {
			continue
		}
		itemID := wire.MemoryRecallItemID(strings.TrimSpace(string(it.ID)))
		if itemID == "" {
			itemID = wire.MemoryRecallItemID(scope + ":" + sig)
		}
		if !ledger.TryMarkToolErrorSeen(session, itemID) {
			continue
		}
		return assistantwire.ToolErrorRecallReply{
			ItemID:   assistantwire.ToolErrorRecallItemID(itemID),
			Antidote: antidote,
		}
	}
	return assistantwire.ToolErrorRecallReply{}
}
